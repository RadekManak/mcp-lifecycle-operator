//go:build e2e

/*
Copyright 2026 The Kubernetes Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
 distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package upgrade

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"
)

const (
	signalAborted          = "aborted"
	signalFinished         = "finished"
	signalStopRequested    = "stopRequested"
	signalReady            = "ready"
	signalTargetReady      = "targetReady"
	signalTrue             = "true"
	signalFalse            = "false"
	observerConfigMap      = "mcplo-availability"
	stableSampleInterval   = time.Second
	observerSampleTimeout  = 30 * time.Second
	observerStartTimeout   = 4 * time.Minute
	observerLifetime       = 55 * time.Minute
	observerCleanupTimeout = 45 * time.Second
	observerSignalTimeout  = 5 * time.Second
	observerMaxGap         = 2*stableSampleInterval + observerSampleTimeout + observerSignalTimeout
)

type observerSignal struct {
	client                          coreclient.ConfigMapInterface
	uid                             types.UID
	runID, namespaceUID, observerID string
}

func (s *observerSignal) create(ctx context.Context) error {
	cm, err := s.client.Create(ctx, &corev1.ConfigMap{
		Name: observerConfigMap,
		Data: map[string]string{
			"runID": s.runID, "namespaceUID": s.namespaceUID, "observerID": s.observerID,
			signalReady: signalFalse, signalTargetReady: signalFalse, signalStopRequested: signalFalse, signalFinished: signalFalse, signalAborted: signalFalse,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("claim one observer for the upgrade run: %w", err)
	}
	s.uid = cm.UID
	return nil
}

func (s observerSignal) read(ctx context.Context) (*corev1.ConfigMap, error) {
	cm, err := s.client.Get(ctx, observerConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read availability signal: %w", err)
	}
	if cm.UID != s.uid || cm.Data["runID"] != s.runID || cm.Data["namespaceUID"] != s.namespaceUID || cm.Data["observerID"] != s.observerID {
		return nil, errors.New("availability signal identity changed")
	}
	for _, key := range []string{signalReady, signalTargetReady, signalStopRequested, signalFinished, signalAborted} {
		if cm.Data[key] != signalFalse && cm.Data[key] != signalTrue {
			return nil, fmt.Errorf("availability signal %s must be a string true or false", key)
		}
	}
	if cm.Data[signalAborted] == signalTrue && cm.Data[signalStopRequested] != signalTrue {
		return nil, errors.New("availability abort requires a stop request")
	}
	return cm, nil
}

func (s observerSignal) set(ctx context.Context, key string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		cm, err := s.read(ctx)
		if err != nil {
			return err
		}
		if (key == signalReady || key == signalTargetReady) && (cm.Data[signalStopRequested] == signalTrue || cm.Data[signalFinished] == signalTrue) {
			return errors.New("availability observation stopped before readiness")
		}
		cm.Data[key] = signalTrue
		_, err = s.client.Update(ctx, cm, metav1.UpdateOptions{})
		return err
	})
}

func observeAvailability(ctx, startCtx context.Context, signal observerSignal, sample func(context.Context, string) error, checkTarget func(context.Context) (string, error), recordTarget func(string), logf func(string, ...any)) error {
	if err := startCtx.Err(); err != nil {
		return err
	}
	if err := sample(startCtx, "initial"); err != nil {
		return fmt.Errorf("initial availability sample: %w", err)
	}
	if err := startCtx.Err(); err != nil {
		return err
	}
	readyCtx, cancelReady := context.WithTimeout(startCtx, observerSignalTimeout)
	err := signal.set(readyCtx, signalReady)
	cancelReady()
	if err != nil {
		return fmt.Errorf("publish availability readiness: %w", err)
	}

	targetCtx, cancelTarget := context.WithCancel(ctx)
	targetDone := make(chan struct{})
	go func() {
		defer close(targetDone)
		publishObserverTarget(targetCtx, signal, checkTarget, logf)
	}()
	defer func() {
		cancelTarget()
		<-targetDone
	}()

	ticker := time.NewTicker(stableSampleInterval)
	defer ticker.Stop()
	var observationErr error
	periodicSamples := 0
	for {
		select {
		case <-ctx.Done():
			return errors.Join(observationErr, fmt.Errorf("availability observation ended before stop: %w", ctx.Err()))
		case <-ticker.C:
		}
		readCtx, cancel := context.WithTimeout(ctx, observerSignalTimeout)
		cm, err := signal.read(readCtx)
		cancel()
		if err != nil {
			return errors.Join(observationErr, err)
		}
		if cm.Data[signalReady] != signalTrue || cm.Data[signalFinished] != signalFalse {
			return errors.Join(observationErr, errors.New("availability readiness or completion changed during observation"))
		}
		if cm.Data[signalStopRequested] == signalTrue {
			finalErr := sample(ctx, "final")
			if cm.Data[signalAborted] == signalTrue {
				return errors.Join(observationErr, finalErr, errors.New("upgrade aborted during availability observation"))
			}
			if periodicSamples == 0 {
				return errors.Join(finalErr, errors.New("upgrade stopped before any periodic availability sample"))
			}
			if cm.Data[signalTargetReady] != signalTrue {
				return errors.Join(observationErr, finalErr, errors.New("upgrade stopped before target convergence"))
			}
			checkCtx, cancelCheck := context.WithTimeout(ctx, observerSampleTimeout)
			defer cancelCheck()
			image, err := checkTarget(checkCtx)
			recordTarget(image)
			return errors.Join(observationErr, finalErr, err, checkCtx.Err())
		}
		periodicSamples++
		if err := sample(ctx, "periodic"); err != nil && observationErr == nil {
			observationErr = fmt.Errorf("periodic availability sample: %w", err)
		}
	}
}

// Target discovery and publication must not consume the sampling loop's budget.
func publishObserverTarget(ctx context.Context, signal observerSignal, check func(context.Context) (string, error), logf func(string, ...any)) {
	var lastMessage string
	_ = wait.PollUntilContextCancel(ctx, observerSignalTimeout, true, func(ctx context.Context) (bool, error) {
		checkCtx, cancelCheck := context.WithTimeout(ctx, observerSampleTimeout)
		image, err := check(checkCtx)
		err = errors.Join(err, checkCtx.Err())
		cancelCheck()
		if err == nil {
			publishCtx, cancelPublish := context.WithTimeout(ctx, observerSignalTimeout)
			err = signal.set(publishCtx, signalTargetReady)
			cancelPublish()
		}
		if err == nil {
			logf("availability target ready: operator image %s", image)
			return true, nil
		}
		if ctx.Err() == nil && err.Error() != lastMessage {
			lastMessage = err.Error()
			logf("availability waiting for target: %v", err)
		}
		return false, nil
	})
}
