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

package framework

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"

	cr "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/types"
)

const (
	dscKind                  = "DataScienceCluster"
	dscGroup                 = "datasciencecluster.opendatahub.io"
	dscDefaultName           = "default-dsc"
	componentPath            = "mcplifecycleoperator"
	stateManaged             = "Managed"
	stateRemoved             = "Removed"
	dscReadyWait             = 10 * time.Minute
	condMCPLifecycleOperator = "MCPLifecycleOperatorReady"
)

// LifecycleEnvironment is the subset of env.Environment needed by
// RegisterDSCLifecycle. Satisfied by env.Environment and test spies.
type LifecycleEnvironment interface {
	Setup(...types.EnvFunc) types.Environment
	Finish(...types.EnvFunc) types.Environment
}

type DSCState struct {
	Found         bool
	OriginalState string
	DSCName       string
}

// RegisterDSCLifecycle registers Setup/Finish hooks on the given environment
// to manage the DSC mcplifecycleoperator component state. No-op when
// E2E_MANAGE_DSC=false.
func RegisterDSCLifecycle(testenv LifecycleEnvironment) {
	if os.Getenv("E2E_MANAGE_DSC") == "false" {
		return
	}
	var state DSCState
	testenv.Setup(func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		cl, err := cr.New(cfg.Client().RESTConfig(), cr.Options{})
		if err != nil {
			return ctx, fmt.Errorf("failed to create controller-runtime client: %w", err)
		}
		state, err = MaybeEnsureDSCManaged(ctx, cl)
		if err != nil {
			return ctx, fmt.Errorf("DSC setup failed: %w", err)
		}
		return ctx, nil
	})
	testenv.Finish(func(ctx context.Context, cfg *envconf.Config) (context.Context, error) {
		cl, err := cr.New(cfg.Client().RESTConfig(), cr.Options{})
		if err != nil {
			return ctx, fmt.Errorf("failed to create controller-runtime client: %w", err)
		}
		if err := MaybeRestoreDSCState(ctx, cl, state); err != nil {
			return ctx, fmt.Errorf("DSC restore failed: %w", err)
		}
		return ctx, nil
	})
}

// MaybeEnsureDSCManaged checks the DataScienceCluster resource and, if the
// mcplifecycleoperator component is Removed, patches it to Managed and
// waits for the MCPLifecycleOperatorReady condition.
//
// Returns DSCState for later restoration. If the DSC CRD does not exist
// (standalone deployment), returns a zero DSCState with Found=false (skip).
func MaybeEnsureDSCManaged(ctx context.Context, cl cr.Client) (DSCState, error) {
	state := DSCState{DSCName: dscDefaultName}

	dsc := &unstructured.Unstructured{}
	dsc.SetGroupVersionKind(DataScienceClusterGVK())

	// DSC is cluster-scoped, so no namespace.
	err := cl.Get(ctx, cr.ObjectKey{Name: dscDefaultName}, dsc)
	if err != nil {
		if apimeta.IsNoMatchError(err) {
			log.Printf("[e2e-dsc] DataScienceCluster CRD not found, skipping DSC management (standalone mode)")
			return state, nil
		}
		return state, fmt.Errorf("failed to get DataScienceCluster %q: %w", dscDefaultName, err)
	}
	state.Found = true

	currentState, _, _ := unstructured.NestedString(
		dsc.Object,
		"spec", "components", componentPath, "managementState",
	)
	state.OriginalState = currentState
	log.Printf("[e2e-dsc] observed mcplifecycleoperator.managementState = %q on %q before tests", currentState, dscDefaultName)

	if currentState != stateManaged {
		log.Printf("[e2e-dsc] enabling mcplifecycleoperator (setting to %q); will restore to %q after tests", stateManaged, currentState)
		if err := setManagementState(ctx, cl, dscDefaultName, stateManaged); err != nil {
			return state, fmt.Errorf("failed to patch DataScienceCluster to Managed: %w", err)
		}
		log.Printf("[e2e-dsc] mcplifecycleoperator set to Managed")
	} else {
		log.Printf("[e2e-dsc] mcplifecycleoperator already Managed before tests; leaving as-is and will not restore")
	}

	log.Printf("[e2e-dsc] waiting for %s condition (timeout %s)", condMCPLifecycleOperator, dscReadyWait)
	if err := waitForDSCCondition(ctx, cl, dscDefaultName, condMCPLifecycleOperator, dscReadyWait); err != nil {
		return state, err
	}
	log.Printf("[e2e-dsc] DSC reports %s=True", condMCPLifecycleOperator)
	return state, nil
}

func waitForDSCCondition(ctx context.Context, cl cr.Client, name, condType string, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, 10*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		dsc := &unstructured.Unstructured{}
		dsc.SetGroupVersionKind(DataScienceClusterGVK())
		if err := cl.Get(ctx, cr.ObjectKey{Name: name}, dsc); err != nil {
			return false, fmt.Errorf("failed to get DSC while waiting for %s: %w", condType, err)
		}

		status, msg := findCondition(dsc, condType, false)
		if status == "True" {
			return true, nil
		}

		log.Printf("[e2e-dsc] %s=%s: %s", condType, status, msg)
		return false, nil
	})
}

func findCondition(dsc *unstructured.Unstructured, condType string, requireCurrent bool) (status, message string) {
	conditions, ok, _ := unstructured.NestedSlice(dsc.Object, "status", "conditions")
	if !ok {
		return "", "no status.conditions"
	}
	for _, raw := range conditions {
		c, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cType, _, _ := unstructured.NestedString(c, "type")
		if cType == condType {
			if requireCurrent {
				generation, _, err := unstructured.NestedInt64(c, "observedGeneration")
				if err != nil || generation != 0 && generation != dsc.GetGeneration() {
					return "", fmt.Sprintf("condition observedGeneration=%d, DSC generation=%d (read error: %v)", generation, dsc.GetGeneration(), err)
				}
			}
			s, _, _ := unstructured.NestedString(c, "status")
			m, _, _ := unstructured.NestedString(c, "message")
			return s, m
		}
	}
	return "", "condition not yet present"
}

// MaybeRestoreDSCState restores the mcplifecycleoperator managementState to its
// original value. No-op if DSC was not found or state was already Managed.
func MaybeRestoreDSCState(ctx context.Context, cl cr.Client, state DSCState) error {
	if !state.Found {
		return nil
	}
	if state.OriginalState == stateManaged {
		// Was already Managed before tests, nothing to restore.
		log.Printf("[e2e-dsc] mcplifecycleoperator was already Managed before tests; nothing to restore")
		return nil
	}

	restoreState := state.OriginalState
	if restoreState == "" {
		restoreState = stateRemoved
	}

	if err := setManagementState(ctx, cl, state.DSCName, restoreState); err != nil {
		return fmt.Errorf("failed to restore DataScienceCluster state to %q: %w", restoreState, err)
	}
	log.Printf("[e2e-dsc] restored mcplifecycleoperator to %q", restoreState)
	return nil
}

// setManagementState patches the mcplifecycleoperator managementState to the
// desired value. It retries on optimistic-concurrency conflicts by re-fetching
// the latest DataScienceCluster before each attempt, so a concurrent writer
// updating default-dsc between our Get and Update does not fail the whole run.
func setManagementState(ctx context.Context, cl cr.Client, name, desired string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		dsc := &unstructured.Unstructured{}
		dsc.SetGroupVersionKind(DataScienceClusterGVK())
		if err := cl.Get(ctx, cr.ObjectKey{Name: name}, dsc); err != nil {
			return err
		}
		if err := unstructured.SetNestedField(
			dsc.Object, desired,
			"spec", "components", componentPath, "managementState",
		); err != nil {
			return err
		}
		return cl.Update(ctx, dsc)
	})
}

// DataScienceClusterGVK is the served API used by the DSC helpers.
func DataScienceClusterGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{
		Group:   dscGroup,
		Version: "v2",
		Kind:    dscKind,
	}
}

// Exported DSC primitives, reused by disruptive tests so there is a single
// implementation of DataScienceCluster access in this repository.
const (
	// StateManaged / StateRemoved are the two DSC component management states.
	StateManaged = stateManaged
	StateRemoved = stateRemoved

	// DSCComponentMCPLO is the mcplifecycleoperator component/stanza key under
	// the DataScienceCluster spec and status.
	DSCComponentMCPLO = componentPath

	// ConditionMCPLOReady is the DataScienceCluster status.conditions type that
	// reports the mcplifecycleoperator component as ready. The ODH module sets it
	// True only once the operand deployment is Available, so it is the
	// customer-facing readiness signal (and implies the conversion webhook is
	// serving).
	ConditionMCPLOReady = condMCPLifecycleOperator
)

// FindDataScienceCluster returns the name of the singleton DataScienceCluster
// and true, or ("", false) when the DSC CRD is absent or no instance exists
// (i.e. a non-ODH/RHOAI cluster). Callers should skip in that case.
func FindDataScienceCluster(ctx context.Context, cl cr.Client) (string, bool, error) {
	return findDataScienceCluster(ctx, cl, false)
}

// FindUniqueDataScienceCluster rejects ambiguous platform state.
func FindUniqueDataScienceCluster(ctx context.Context, cl cr.Client) (string, bool, error) {
	return findDataScienceCluster(ctx, cl, true)
}

func findDataScienceCluster(ctx context.Context, cl cr.Client, requireUnique bool) (string, bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(DataScienceClusterGVK().GroupVersion().WithKind(dscKind + "List"))
	if err := cl.List(ctx, list); err != nil {
		if apimeta.IsNoMatchError(err) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("failed to list DataScienceClusters: %w", err)
	}
	if len(list.Items) == 0 {
		return "", false, nil
	}
	if requireUnique && len(list.Items) != 1 {
		return "", false, fmt.Errorf("expected one DataScienceCluster, found %d", len(list.Items))
	}
	return list.Items[0].GetName(), true, nil
}

// MCPLOReadyCondition reads the same readiness signal as WaitForMCPLOReady
// and rejects a nonzero observedGeneration that differs from the DSC generation.
// Missing or zero observedGeneration is accepted for releases that omit it.
func MCPLOReadyCondition(dsc *unstructured.Unstructured) (status, message string) {
	return findCondition(dsc, condMCPLifecycleOperator, true)
}

// WaitForMCPLOReady polls until the DataScienceCluster reports the
// MCPLifecycleOperatorReady condition (ConditionMCPLOReady) as True. This is the
// customer-facing readiness signal for the mcplifecycleoperator component: the
// ODH module reports it only after the operand deployment is Available, so it
// also implies the operator's conversion webhook endpoints are serving. It reuses
// the same condition wait as the e2e suite's DSC bring-up (MaybeEnsureDSCManaged).
func WaitForMCPLOReady(ctx context.Context, cl cr.Client, dscName string, timeout time.Duration) error {
	return waitForDSCCondition(ctx, cl, dscName, condMCPLifecycleOperator, timeout)
}

// SetMCPLOManagementState patches the mcplifecycleoperator managementState on
// the named DataScienceCluster, retrying on optimistic-concurrency conflicts.
// Exported wrapper around the internal setManagementState so disruptive tests
// reuse the same patch logic rather than reimplementing it.
func SetMCPLOManagementState(ctx context.Context, cl cr.Client, dscName, desired string) error {
	return setManagementState(ctx, cl, dscName, desired)
}

// WaitForDSCComponentManagementState polls until the DataScienceCluster
// status.components.mcplifecycleoperator.managementState equals expected. The
// status field is reconciled by the ODH operator and is an oracle independent of
// the spec field a caller patches. When expecting Removed, an absent component
// entry in status is also accepted: depending on the ODH release the operator
// may either set managementState to Removed or drop the component from status
// entirely; both mean "removed".
func WaitForDSCComponentManagementState(ctx context.Context, cl cr.Client, dscName, expected string, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, 3*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		dsc := &unstructured.Unstructured{}
		dsc.SetGroupVersionKind(DataScienceClusterGVK())
		if err := cl.Get(ctx, cr.ObjectKey{Name: dscName}, dsc); err != nil {
			return false, err
		}
		got, found, err := unstructured.NestedString(dsc.Object, "status", "components", componentPath, "managementState")
		if err != nil {
			return false, err
		}
		if got == expected {
			return true, nil
		}
		if expected == stateRemoved && !found {
			return true, nil
		}
		return false, nil
	})
}
