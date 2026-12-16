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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	framework "github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/apimachinery/pkg/util/wait"
	cr "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

const (
	rhoaiPhaseEnv         = "MCPLO_UPGRADE_PHASE"
	rhoaiPrePhase         = "pre"
	rhoaiPostPhase        = "post"
	platformConfigName    = "odh-mcplifecycleoperator-config"
	rhoaiPreflightTimeout = 10 * time.Minute
)

var (
	moduleGVK = schema.GroupVersionKind{
		Group: "components.platform.opendatahub.io", Version: "v1alpha1", Kind: "MCPLifecycleOperator",
	}
	majorMinorVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
)

// rhoaiHook holds the packaged policy. A nil hook selects the upstream lifecycle.
type rhoaiHook struct {
	phase       string
	resultsPath string
}

func resolveRHOAIHook(mode string) (*rhoaiHook, error) {
	phase := os.Getenv(rhoaiPhaseEnv)
	switch {
	case phase == "":
		return nil, nil
	case phase == rhoaiPrePhase && mode == ModePreUpgrade, phase == rhoaiPostPhase && mode == ModePostUpgrade:
		return &rhoaiHook{phase: phase, resultsPath: os.Getenv("MCPLO_UPGRADE_RESULTS_PATH")}, nil
	default:
		return nil, fmt.Errorf("MCPLO_UPGRADE_PHASE=%q does not select the %q hook", phase, mode)
	}
}

func (h *rhoaiHook) preflight(t *testing.T, cfg *envconf.Config, ctx context.Context) bool {
	t.Helper()
	if h == nil {
		return true
	}
	completed := false
	feature := features.New("RHOAI platform preflight").
		Assess("verify active release, managed MCPLO, and served APIs", func(ctx context.Context, t *testing.T, cfg *envconf.Config) context.Context {
			if err := h.checkPlatform(ctx, t, cfg); err != nil {
				t.Fatal(err)
			}
			completed = true
			return ctx
		}).Feature()
	return t.Run("RHOAI platform preflight", func(t *testing.T) {
		runFeatureWithContext(t, cfg, feature, ctx)
		if !completed && !t.Failed() {
			t.Error("required RHOAI platform preflight did not execute")
		}
	})
}

func (h *rhoaiHook) checkPlatform(ctx context.Context, t *testing.T, cfg *envconf.Config) error {
	t.Helper()
	if strings.TrimSpace(os.Getenv("UPGRADE_TEST_RUN_ID")) == "" {
		return fmt.Errorf("UPGRADE_TEST_RUN_ID is required")
	}
	source, err := parsePlatformVersion(os.Getenv("MCPLO_SOURCE_VERSION"))
	if err != nil {
		return fmt.Errorf("MCPLO_SOURCE_VERSION: %w", err)
	}
	target, err := parsePlatformVersion(os.Getenv("MCPLO_TARGET_VERSION"))
	if err != nil {
		return fmt.Errorf("MCPLO_TARGET_VERSION: %w", err)
	}
	expected := source
	if h.phase == rhoaiPostPhase {
		expected = target
	} else if h.resultsPath == "" {
		return fmt.Errorf("packaged pre hook requires the runner results path")
	}

	cl, err := cr.New(cfg.Client().RESTConfig(), cr.Options{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, rhoaiPreflightTimeout)
	defer cancel()

	observed, err := waitForRHOAIRelease(ctx, cl, expected, 5*time.Second)
	if err != nil {
		return err
	}
	t.Logf("active RHOAI %s: %+v", expected, observed)

	versions := []string{"v1beta1"}
	if h.phase == rhoaiPostPhase {
		versions = append(versions, "v1")
	}
	for _, apiVersion := range versions {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(schema.GroupVersionKind{Group: "mcp.x-k8s.io", Version: apiVersion, Kind: "MCPServerList"})
		if err := cl.List(ctx, list, cr.Limit(1)); err != nil {
			return fmt.Errorf("list MCPServers via %s: %w", apiVersion, err)
		}
		t.Logf("MCPServer %s serves list requests", apiVersion)
	}
	return nil
}

func waitForRHOAIRelease(ctx context.Context, cl cr.Client, expected *version.Version, interval time.Duration) (rhoaiRelease, error) {
	var observed rhoaiRelease
	var lastErr error
	err := wait.PollUntilContextCancel(ctx, interval, true, func(ctx context.Context) (bool, error) {
		observed, lastErr = readRHOAIRelease(ctx, cl)
		if lastErr == nil {
			lastErr = observed.check(expected)
		}
		return lastErr == nil, nil
	})
	if err != nil {
		return observed, fmt.Errorf("wait for active RHOAI %s: %w; last observation %+v: %v", expected, err, observed, lastErr)
	}
	return observed, nil
}

func (h *rhoaiHook) recordPre(t *testing.T, state State) {
	t.Helper()
	if h == nil {
		return
	}
	if err := writeRHOAIUpgradeArtifact(h.resultsPath, state); err != nil {
		t.Fatalf("write packaged upgrade artifact: %v", err)
	}
	t.Logf("baseline operator image=%s namespaceUID=%s stableUID=%s mutableUID=%s replicas=2",
		state.OperatorImage, state.NamespaceUID, state.Stable.MCPServerUID, state.Mutable.MCPServerUID)
}

func (h *rhoaiHook) recordPostImage(t *testing.T, state State, image string) {
	t.Helper()
	if h != nil {
		t.Logf("operator image transition %s -> %s namespaceUID=%s stableUID=%s mutableUID=%s",
			state.OperatorImage, image, state.NamespaceUID, state.Stable.MCPServerUID, state.Mutable.MCPServerUID)
	}
}

type rhoaiRelease struct {
	DSC, ModuleNamespace, ManagementState, Ready, ReadyMessage                      string
	DSCVersion, DistributionVersion, PlatformVersion, ModuleVersion, DesiredVersion string
}

func readRHOAIRelease(ctx context.Context, cl cr.Client) (rhoaiRelease, error) {
	var observed rhoaiRelease
	name, found, err := framework.FindUniqueDataScienceCluster(ctx, cl)
	if err != nil {
		return observed, err
	}
	if !found {
		return observed, fmt.Errorf("DataScienceCluster singleton is absent")
	}
	observed.DSC = name
	dsc := &unstructured.Unstructured{}
	dsc.SetGroupVersionKind(framework.DataScienceClusterGVK())
	if err := cl.Get(ctx, cr.ObjectKey{Name: name}, dsc); err != nil {
		return observed, err
	}
	if dsc.GetDeletionTimestamp() != nil {
		return observed, fmt.Errorf("DataScienceCluster %q is deleting", name)
	}
	observed.ManagementState, _, _ = unstructured.NestedString(dsc.Object, "spec", "components", framework.DSCComponentMCPLO, "managementState")
	observed.Ready, observed.ReadyMessage = framework.MCPLOReadyCondition(dsc)
	observed.DSCVersion, _, _ = unstructured.NestedString(dsc.Object, "status", "release", "version")

	// Listing through this GVK verifies v1alpha1 is served. The REST mapping
	// also distinguishes the cluster-scoped module from any namespaced resource.
	module := &unstructured.Unstructured{}
	module.SetGroupVersionKind(moduleGVK)
	namespaced, err := cl.IsObjectNamespaced(module)
	if err != nil {
		return observed, fmt.Errorf("discover served module %s: %w", moduleGVK, err)
	}
	if namespaced {
		return observed, fmt.Errorf("expected cluster-scoped %s", moduleGVK)
	}
	modules := &unstructured.UnstructuredList{}
	modules.SetGroupVersionKind(moduleGVK.GroupVersion().WithKind(moduleGVK.Kind + "List"))
	if err := cl.List(ctx, modules, cr.Limit(2)); err != nil {
		return observed, fmt.Errorf("list module %s: %w", moduleGVK, err)
	}
	if len(modules.Items) != 1 || modules.Items[0].GetName() != "default" || modules.GetContinue() != "" {
		return observed, fmt.Errorf("expected singleton MCPLifecycleOperator/default, found %d list entries", len(modules.Items))
	}
	module = &modules.Items[0]
	if module.GetDeletionTimestamp() != nil {
		return observed, fmt.Errorf("MCPLifecycleOperator/default is deleting")
	}
	observed.DistributionVersion, _, _ = unstructured.NestedString(module.Object, "status", "distribution", "version")
	if err := observed.readModuleReleases(module); err != nil {
		return observed, err
	}

	deployments := &appsv1.DeploymentList{}
	if err := cl.List(ctx, deployments, cr.MatchingLabels{"app.kubernetes.io/name": "mcp-lifecycle-module-operator", "control-plane": "controller-manager"}); err != nil {
		return observed, fmt.Errorf("discover module Deployment: %w", err)
	}
	if len(deployments.Items) != 1 || deployments.Items[0].Namespace == "" {
		return observed, fmt.Errorf("expected one module Deployment with a namespace, found %d", len(deployments.Items))
	}
	observed.ModuleNamespace = deployments.Items[0].Namespace
	cm := &corev1.ConfigMap{}
	if err := cl.Get(ctx, cr.ObjectKey{Namespace: observed.ModuleNamespace, Name: platformConfigName}, cm); err != nil {
		return observed, fmt.Errorf("read desired platform ConfigMap: %w", err)
	}
	// Follow the module controller: distribution.version takes precedence over
	// the legacy platformVersion key, even when the two disagree.
	observed.DesiredVersion = cm.Data["distribution.version"]
	if observed.DesiredVersion == "" {
		observed.DesiredVersion = cm.Data["platformVersion"]
	}
	return observed, nil
}

func (r *rhoaiRelease) readModuleReleases(module *unstructured.Unstructured) error {
	releases, _, err := unstructured.NestedSlice(module.Object, "status", "releases")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, raw := range releases {
		entry, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("invalid MCPLifecycleOperator status.releases entry: %T", raw)
		}
		name, _, _ := unstructured.NestedString(entry, "name")
		if name != "platform" && name != framework.DSCComponentMCPLO {
			continue
		}
		if seen[name] {
			return fmt.Errorf("duplicate module status.releases entry %q", name)
		}
		seen[name] = true
		value, _, _ := unstructured.NestedString(entry, "version")
		if name == "platform" {
			r.PlatformVersion = value
		} else {
			r.ModuleVersion = value
		}
	}
	return nil
}

func (r rhoaiRelease) check(expected *version.Version) error {
	var failures []error
	if r.ManagementState != framework.StateManaged || r.Ready != "True" {
		failures = append(failures, fmt.Errorf("DSC requires managementState=Managed and %s=True", framework.ConditionMCPLOReady))
	}
	if strings.TrimSpace(r.ModuleVersion) == "" {
		failures = append(failures, fmt.Errorf("module release mcplifecycleoperator has no version"))
	}
	for _, field := range []struct{ name, value string }{
		{"DSC status.release.version", r.DSCVersion},
		{"module status.distribution.version", r.DistributionVersion},
		{"module status.releases[platform].version", r.PlatformVersion},
		{"desired ConfigMap version", r.DesiredVersion},
	} {
		actual, err := parsePlatformVersion(field.value)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", field.name, err))
			continue
		}
		matches := len(actual.Components()) == len(expected.Components()) && actual.EqualTo(expected)
		if len(expected.Components()) == 2 {
			matches = actual.Major() == expected.Major() && actual.Minor() == expected.Minor()
		}
		if !matches {
			failures = append(failures, fmt.Errorf("%s is %q, expected %s", field.name, field.value, expected))
		}
	}
	return errors.Join(failures...)
}

func parsePlatformVersion(value string) (*version.Version, error) {
	if majorMinorVersion.MatchString(value) {
		return version.ParseGeneric(value)
	}
	return version.ParseSemantic(value)
}

func writeRHOAIUpgradeArtifact(resultsPath string, state State) error {
	record := struct {
		Namespace    string `json:"namespace"`
		NamespaceUID string `json:"namespaceUID"`
		RunID        string `json:"runID"`
	}{state.Namespace, state.NamespaceUID, state.RunID}
	return writeUpgradeJSON(filepath.Join(resultsPath, "mcplo-upgrade.json"), record)
}

// writeUpgradeJSON replaces the destination only after the complete record is written.
func writeUpgradeJSON(path string, value any) error {
	staged, err := os.CreateTemp(filepath.Dir(path), ".upgrade-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(staged.Name()) }()
	if err := staged.Chmod(0o644); err != nil {
		_ = staged.Close()
		return err
	}
	if err := errors.Join(json.NewEncoder(staged).Encode(value), staged.Close()); err != nil {
		return err
	}
	return os.Rename(staged.Name(), path)
}
