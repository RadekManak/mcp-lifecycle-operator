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
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestObserverSampling(t *testing.T) {
	for _, tc := range []struct {
		name, wantErr                                                                                string
		initialFailure, canceled, sampleFailure, abort, timeout, immediateStop, unchanged, earlyStop bool
		wantPhases                                                                                   []string
	}{
		{name: "stop without convergence", earlyStop: true, wantErr: "before target convergence", wantPhases: []string{"initial", "periodic", "final"}},
		{name: "transition", wantPhases: []string{"initial", "periodic", "final"}},
		{name: "startup failure", initialFailure: true, wantErr: "initial availability sample", wantPhases: []string{"initial"}},
		{name: "startup canceled", canceled: true, wantErr: "context canceled"},
		{name: "sticky outage with recovery", sampleFailure: true, wantErr: "periodic availability sample", wantPhases: []string{"initial", "periodic", "periodic", "final"}},
		{name: "abort", abort: true, wantErr: "upgrade aborted", wantPhases: []string{"initial", "periodic", "final"}},
		{name: "lifetime expires", timeout: true, wantErr: "context deadline exceeded", wantPhases: []string{"initial", "periodic"}},
		{name: "no midstream sample", immediateStop: true, wantErr: "before any periodic", wantPhases: []string{"initial", "final"}},
		{name: "unchanged operator", unchanged: true, wantErr: "operator image did not change", wantPhases: []string{"initial", "periodic", "final"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				signal := newTestObserverSignal(t, fake.NewSimpleClientset())
				parent, cancel := context.WithCancel(t.Context())
				defer cancel()
				lifetime := 10 * time.Second
				if tc.timeout {
					lifetime = 1500 * time.Millisecond
				}
				ctx, cancelTimeout := context.WithTimeout(parent, lifetime)
				defer cancelTimeout()
				if tc.canceled {
					cancel()
				}
				var phases []string
				started := time.Now()
				err := observeAvailability(ctx, ctx, signal, func(ctx context.Context, phase string) error {
					phases = append(phases, phase)
					cm, err := signal.read(ctx)
					if err != nil {
						return err
					}
					switch phase {
					case "initial":
						if cm.Data["ready"] != "false" {
							return errors.New("ready before first sample")
						}
						if tc.initialFailure {
							return errors.New("source service unavailable")
						}
						if tc.immediateStop {
							go func() {
								time.Sleep(stableSampleInterval / 2)
								patchObserverStop(t, ctx, signal, false)
							}()
						}
					case "periodic":
						if cm.Data["ready"] != "true" {
							return errors.New("sampled before readiness")
						}
						if tc.timeout {
							break
						}
						if tc.sampleFailure && len(phases) == 2 {
							return errors.New("MCP initialize failed")
						}
						// Jenkins can request stop while the latest request is in flight.
						patchObserverStop(t, ctx, signal, tc.abort)
					case "final":
						if cm.Data["stopRequested"] != "true" || cm.Data["finished"] != "false" {
							return errors.New("final sample ran outside stop and teardown")
						}
					}
					return nil
				}, func(ctx context.Context) (string, error) {
					if tc.earlyStop || tc.timeout {
						return "", errors.New("target module is still reconciling")
					}
					targetImage := "target"
					if tc.unchanged && time.Since(started) >= stableSampleInterval {
						targetImage = "source"
					}
					return targetImage, ValidateImageTransition("source", targetImage)
				}, func(string) {}, t.Logf)
				if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
					t.Fatalf("observation error = %v, want %q", err, tc.wantErr)
				}
				if !slices.Equal(phases, tc.wantPhases) {
					t.Fatalf("phases = %v, want %v", phases, tc.wantPhases)
				}
				cm, err := signal.read(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				wantReady := fmt.Sprint(!tc.initialFailure && !tc.canceled)
				if cm.Data["ready"] != wantReady {
					t.Fatalf("ready = %s, want %s", cm.Data["ready"], wantReady)
				}
			})
		})
	}
}

func TestObserverDelayedTargetDoesNotBlockSampling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signal := newTestObserverSignal(t, fake.NewSimpleClientset())
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		started := time.Now()
		var samplesDuringRollout int
		var finalImage string
		err := observeAvailability(ctx, ctx, signal, func(ctx context.Context, phase string) error {
			if phase != "periodic" {
				return nil
			}
			cm, err := signal.read(ctx)
			if err != nil {
				return err
			}
			if cm.Data["targetReady"] == "false" {
				samplesDuringRollout++
				return nil
			}
			patchObserverStop(t, ctx, signal, false)
			return nil
		}, func(ctx context.Context) (string, error) {
			if time.Since(started) < time.Second {
				return "", errors.New("operator rollout is not settled")
			}
			select {
			case <-time.After(2500 * time.Millisecond):
				return "target-image", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}, func(image string) {
			finalImage = image
		}, t.Logf)
		if err != nil || samplesDuringRollout < 7 || finalImage != "target-image" {
			t.Fatalf("observation err=%v samples during rollout=%d final image=%q", err, samplesDuringRollout, finalImage)
		}
	})
}

func TestObserverRejectsStaleSignals(t *testing.T) {
	for _, field := range []string{"runID", "namespaceUID", "observerID", "UID", "aborted", "targetReady"} {
		t.Run(field, func(t *testing.T) {
			ctx := t.Context()
			signal := newTestObserverSignal(t, fake.NewSimpleClientset())
			if err := signal.create(ctx); !apierrors.IsAlreadyExists(err) {
				t.Fatalf("duplicate claim error = %v", err)
			}
			cm, err := signal.read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if field == "UID" {
				cm.UID = "replacement"
			} else {
				cm.Data[field] = "stale"
			}
			if _, err := signal.client.Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := signal.set(ctx, "ready"); err == nil {
				t.Fatal("published readiness on a stale or invalid signal")
			}
		})
	}
}

func TestObserverTeardownPreservesConcurrentStop(t *testing.T) {
	ctx := t.Context()
	client := fake.NewSimpleClientset()
	signal := newTestObserverSignal(t, client)
	if err := finishObservation(ctx, signal, func(context.Context) error {
		return errors.New("delete failed")
	}); err == nil {
		t.Fatal("teardown accepted a cleanup error")
	}
	cm, err := signal.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if cm.Data["finished"] != "false" {
		t.Fatal("published completion before cleanup")
	}
	client.PrependReactor("update", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
		if cm.Data["stopRequested"] == "true" {
			return false, nil, nil
		}
		cm.Data["stopRequested"], cm.Data["aborted"] = "true", "true"
		if err := client.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), cm, "ns"); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, cm.Name, errors.New("concurrent Jenkins patch"))
	})
	if err := finishObservation(ctx, signal, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	cm, err = signal.read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"finished", "stopRequested", "aborted"} {
		if cm.Data[field] != "true" {
			t.Errorf("%s = %q, want true", field, cm.Data[field])
		}
	}
}

func newTestObserverSignal(t *testing.T, client *fake.Clientset) observerSignal {
	t.Helper()
	signal := observerSignal{client: client.CoreV1().ConfigMaps("ns"), runID: "run", namespaceUID: "ns-uid", observerID: "observer"}
	if err := signal.create(t.Context()); err != nil {
		t.Fatal(err)
	}
	return signal
}

func patchObserverStop(t *testing.T, ctx context.Context, signal observerSignal, abort bool) {
	t.Helper()
	patch := []byte(`{"data":{"stopRequested":"true"}}`)
	if abort {
		patch = []byte(`{"data":{"stopRequested":"true","aborted":"true"}}`)
	}
	if _, err := signal.client.Patch(ctx, observerConfigMap, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		t.Error(err)
	}
}

func TestObserverProbeCleanup(t *testing.T) {
	podResource := schema.GroupResource{Resource: "pods"}
	notFound := apierrors.NewNotFound(podResource, "probe")
	temporary := apierrors.NewServiceUnavailable("temporary read failure")
	forbidden := apierrors.NewForbidden(podResource, "probe", errors.New("forbidden read"))
	for _, tc := range []struct {
		name                   string
		reads                  []error
		replaced               bool
		wantReads, wantDeletes int
		wantErrs               []error
	}{
		{name: "temporary failure after delete", reads: []error{nil, temporary, notFound}, wantReads: 3, wantDeletes: 1},
		{name: "terminal read", reads: []error{nil, forbidden}, wantReads: 2, wantDeletes: 1, wantErrs: []error{forbidden}},
		{name: "replacement UID", reads: []error{nil, nil}, replaced: true, wantReads: 2, wantDeletes: 1},
		{name: "persistent temporary failure", reads: []error{nil, temporary}, wantReads: 3, wantDeletes: 1, wantErrs: []error{context.DeadlineExceeded, temporary}},
		{name: "original remains past deadline", reads: []error{nil}, wantReads: 3, wantDeletes: 1, wantErrs: []error{context.DeadlineExceeded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client := fake.NewSimpleClientset()
				signal := newTestObserverSignal(t, client)
				reads, deletes := 0, 0
				client.PrependReactor("get", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
					err := tc.reads[min(reads, len(tc.reads)-1)]
					reads++
					uid := types.UID("probe-uid")
					if tc.replaced && reads > 1 {
						uid = "replacement"
					}
					return true, &corev1.Pod{Name: "probe", Namespace: "ns", UID: uid}, err
				})
				client.PrependReactor("delete", "pods", func(action clienttesting.Action) (bool, runtime.Object, error) {
					deletes++
					opts := action.(clienttesting.DeleteAction).GetDeleteOptions()
					if opts.Preconditions == nil || opts.Preconditions.UID == nil || *opts.Preconditions.UID != "probe-uid" ||
						opts.GracePeriodSeconds == nil || *opts.GracePeriodSeconds != 5 {
						t.Errorf("unsafe delete options: %+v", opts)
					}
					return true, nil, nil
				})
				ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
				defer cancel()
				probe := &mcpProbe{client: client, ns: "ns", pod: "probe", uid: "probe-uid"}
				err := finishObservation(ctx, signal, func(ctx context.Context) error {
					return removeObserverProbe(ctx, probe)
				})
				if len(tc.wantErrs) == 0 && err != nil {
					t.Fatalf("cleanup failed: %v", err)
				}
				for _, want := range tc.wantErrs {
					if !errors.Is(err, want) {
						t.Errorf("cleanup error %v does not wrap %v", err, want)
					}
				}
				cm, readErr := signal.read(t.Context())
				if readErr != nil {
					t.Fatal(readErr)
				}
				if reads != tc.wantReads || deletes != tc.wantDeletes || cm.Data["finished"] != fmt.Sprint(len(tc.wantErrs) == 0) {
					t.Errorf("reads=%d deletes=%d finished=%s", reads, deletes, cm.Data["finished"])
				}
			})
		})
	}
}

func TestObserverGapAccounting(t *testing.T) {
	for _, tc := range []struct {
		name        string
		gap         time.Duration
		sampleErr   error
		wantFailure bool
	}{
		{name: "bounded signal latency", gap: observerMaxGap},
		{name: "gap fails the sample", gap: observerMaxGap + time.Millisecond, wantFailure: true},
		{name: "failed sample within gap budget", gap: observerMaxGap, sampleErr: errors.New("MCP unavailable"), wantFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var summary availabilitySummary
			start := time.Now()
			_, _ = summary.record(start, time.Second, nil)
			gap, err := summary.record(start.Add(tc.gap), time.Second, tc.sampleErr)
			if gap != tc.gap || (err != nil) != tc.wantFailure || (summary.Failures == 1) != tc.wantFailure {
				t.Fatalf("reported gap=%s err=%v summary=%+v", gap, err, summary)
			}
		})
	}
}
