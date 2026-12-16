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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	framework "github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilnet "k8s.io/apimachinery/pkg/util/net"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	cr "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
)

func validateObserverInvocation(config *envconf.Config) (*version.Version, error) {
	if profile := flag.Lookup("profile"); profile != nil && profile.Value.String() != "" {
		return nil, errors.New("availability observer requires an empty profile")
	}
	if err := validateObserverFlags(config); err != nil {
		return nil, err
	}
	for _, name := range []string{"UPGRADE_TEST_RUN_ID", "MCPLO_OBSERVER_ID"} {
		if strings.TrimSpace(os.Getenv(name)) == "" {
			return nil, fmt.Errorf("availability observer requires %s", name)
		}
	}
	if _, err := parsePlatformVersion(os.Getenv("MCPLO_SOURCE_VERSION")); err != nil {
		return nil, fmt.Errorf("MCPLO_SOURCE_VERSION: %w", err)
	}
	target, err := parsePlatformVersion(os.Getenv("MCPLO_TARGET_VERSION"))
	if err != nil {
		return nil, fmt.Errorf("MCPLO_TARGET_VERSION: %w", err)
	}
	return target, nil
}

func runAvailabilityObserver(ctx context.Context, cfg *envconf.Config, target *version.Version, summary *availabilitySummary, logf func(string, ...any)) (result error) {
	startCtx, cancelStart := context.WithTimeout(ctx, observerStartTimeout)
	defer cancelStart()

	scoped, err := newScenarioConfig(cfg)
	if err != nil {
		return err
	}
	client, err := kubernetes.NewForConfig(scoped.Client().RESTConfig())
	if err != nil {
		return err
	}
	platformClient, err := cr.New(scoped.Client().RESTConfig(), cr.Options{})
	if err != nil {
		return err
	}
	state, err := LoadState(startCtx, client, summary.RunID)
	if err != nil {
		return err
	}
	if err := verifyOwnedNamespace(startCtx, client, state); err != nil {
		return err
	}
	stable := state.Stable
	summary.Namespace, summary.NamespaceUID = state.Namespace, state.NamespaceUID
	summary.Workload, summary.WorkloadUID = stable.Name, stable.MCPServerUID
	logf("observe stable MCPServer %s/%s UID=%s DeploymentUID=%s ServiceUID=%s cadence=%s",
		stable.Namespace, stable.Name, stable.MCPServerUID, stable.DeploymentUID, stable.ServiceUID, stableSampleInterval)
	coordination := observerSignal{
		client: client.CoreV1().ConfigMaps(state.Namespace), runID: state.RunID,
		namespaceUID: state.NamespaceUID, observerID: summary.ObserverID,
	}
	if err := coordination.create(startCtx); err != nil {
		return err
	}
	var probe *mcpProbe
	defer func() {
		cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), observerCleanupTimeout)
		defer cancelCleanup()
		result = errors.Join(result, finishObservation(cleanupCtx, coordination, func(ctx context.Context) error {
			return removeObserverProbe(ctx, probe)
		}))
	}()

	sourceImage, err := ObserveOperatorImage(startCtx, scoped)
	if err != nil {
		return fmt.Errorf("observe source operator: %w", err)
	}
	if sourceImage != state.OperatorImage {
		return fmt.Errorf("source operator image %q differs from saved baseline %q", sourceImage, state.OperatorImage)
	}
	summary.SourceImage = sourceImage
	reader, err := newScenarioReader(scoped.Client().RESTConfig())
	if err != nil {
		return err
	}
	probe, err = createProbePod(startCtx, scoped, stable.Namespace, randomScenarioName("mcp-upgrade-observer-probe"))
	if err != nil {
		return err
	}

	return observeAvailability(ctx, startCtx, coordination, func(parent context.Context, phase string) error {
		sampleCtx, cancelSample := context.WithTimeout(parent, observerSampleTimeout)
		defer cancelSample()
		started := time.Now()
		err := framework.CheckUpgradeSample(sampleCtx, reader, stable, func(ctx context.Context) error {
			return probeMCP(ctx, probe, stable.Namespace, stable.Name)
		})
		err = errors.Join(err, sampleCtx.Err())
		duration := time.Since(started)
		gap, err := summary.record(started, duration, err)
		logf("availability sample=%d phase=%s start=%s end=%s duration=%s startGap=%s error=%v",
			summary.Samples, phase, started.UTC().Format(time.RFC3339Nano),
			started.Add(duration).UTC().Format(time.RFC3339Nano), duration, gap, err)
		return err
	}, func(ctx context.Context) (string, error) {
		release, err := readRHOAIRelease(ctx, platformClient)
		if err != nil {
			return "", err
		}
		if err := release.check(target); err != nil {
			return "", err
		}
		image, err := ObserveOperatorImage(ctx, scoped)
		if err != nil {
			return "", fmt.Errorf("observe target operator: %w", err)
		}
		return image, ValidateImageTransition(sourceImage, image)
	}, func(image string) {
		summary.TargetImage = image
	}, logf)
}

func finishObservation(ctx context.Context, coordination observerSignal, cleanup func(context.Context) error) error {
	if err := cleanup(ctx); err != nil {
		return fmt.Errorf("remove availability probe: %w", err)
	}
	if err := coordination.set(ctx, signalFinished); err != nil {
		return fmt.Errorf("publish availability completion: %w", err)
	}
	return nil
}

func removeObserverProbe(ctx context.Context, probe *mcpProbe) error {
	if probe == nil {
		return nil
	}
	if probe.uid == "" {
		return errors.New("cannot clean up availability probe without its UID")
	}
	pods := probe.client.CoreV1().Pods(probe.ns)
	var deleteAccepted bool
	var lastErr, deleteConflict error
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		pod, err := pods.Get(ctx, probe.pod, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err == nil {
			if pod.UID != probe.uid {
				return true, nil
			}
			if deleteConflict != nil {
				return false, deleteConflict
			}
			if deleteAccepted || pod.DeletionTimestamp != nil {
				return false, nil
			}
			err = pods.Delete(ctx, probe.pod, metav1.DeleteOptions{
				Preconditions:      &metav1.Preconditions{UID: &probe.uid},
				GracePeriodSeconds: new(int64(5)),
			})
			if err == nil || apierrors.IsNotFound(err) {
				deleteAccepted = true
				return false, nil
			}
			// A replacement may have appeared between the GET and the UID-guarded DELETE.
			if apierrors.IsConflict(err) {
				deleteConflict = err
				return false, nil
			}
		}
		if apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) || apierrors.IsServiceUnavailable(err) ||
			apierrors.IsTooManyRequests(err) || apierrors.IsInternalError(err) || utilnet.IsProbableEOF(err) {
			lastErr = err
			return false, nil
		}
		return false, err
	})
	if err != nil && ctx.Err() != nil {
		return errors.Join(err, lastErr)
	}
	return err
}

type availabilitySummary struct {
	RunID        string    `json:"runID"`
	ObserverID   string    `json:"observerID"`
	Namespace    string    `json:"namespace"`
	NamespaceUID string    `json:"namespaceUID"`
	Workload     string    `json:"workload"`
	WorkloadUID  string    `json:"workloadUID"`
	SourceImage  string    `json:"sourceImage"`
	TargetImage  string    `json:"targetImage"`
	Interval     string    `json:"configuredInterval"`
	FirstSample  time.Time `json:"firstSampleStart"`
	LastSample   time.Time `json:"lastSampleEnd"`
	Samples      int       `json:"samples"`
	Failures     int       `json:"failedSamples"`
	MaxGap       string    `json:"largestStartGap"`
	P95          string    `json:"p95SampleDuration"`

	lastStart time.Time
	maxGap    time.Duration
	durations []time.Duration
}

func (s *availabilitySummary) record(start time.Time, duration time.Duration, err error) (time.Duration, error) {
	var gap time.Duration
	if s.Samples == 0 {
		s.FirstSample = start.UTC()
	} else {
		gap = start.Sub(s.lastStart)
		s.maxGap = max(s.maxGap, gap)
		if gap > observerMaxGap {
			err = errors.Join(err, fmt.Errorf("availability observation gap %s exceeded %s", gap, observerMaxGap))
		}
	}
	s.Samples++
	if err != nil {
		s.Failures++
	}
	s.lastStart = start
	s.LastSample = start.Add(duration).UTC()
	s.durations = append(s.durations, duration)
	return gap, err
}

func (s *availabilitySummary) write(logf func(string, ...any)) error {
	s.MaxGap = s.maxGap.String()
	if s.Samples > 0 {
		slices.Sort(s.durations)
		s.P95 = s.durations[(95*s.Samples+99)/100-1].String()
	}
	encoded, err := json.Marshal(s)
	if err != nil {
		return err
	}
	logf("availability summary %s", encoded)
	dir := os.Getenv("MCPLO_UPGRADE_RESULTS_PATH")
	if dir == "" {
		return nil
	}
	return writeUpgradeJSON(filepath.Join(dir, "availability-summary.json"), s)
}
