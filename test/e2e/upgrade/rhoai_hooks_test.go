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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	framework "github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestMidstreamRHOAIReleaseTransition(t *testing.T) {
	dscGVK := framework.DataScienceClusterGVK()
	dsc := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "default-dsc", "generation": int64(2)},
		"spec": map[string]any{"components": map[string]any{
			"mcplifecycleoperator": map[string]any{"managementState": "Managed"},
		}},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "MCPLifecycleOperatorReady", "status": "True"}},
			"release":    map[string]any{"version": "3.6.1"},
		},
	}}
	dsc.SetGroupVersionKind(dscGVK)
	module := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "default"},
		"status": map[string]any{
			"distribution": map[string]any{"version": "3.6.1"},
			"releases": []any{
				map[string]any{"name": "platform", "version": "3.6.1"},
				map[string]any{"name": "mcplifecycleoperator", "version": "0.9.8"},
			},
		},
	}}
	module.SetGroupVersionKind(moduleGVK)
	cm := &corev1.ConfigMap{
		Namespace: "module-system", Name: platformConfigName,
		Data: map[string]string{"distribution.version": "3.6.1", "platformVersion": "3.7.0"},
	}
	deployment := &appsv1.Deployment{
		Namespace: cm.Namespace, Name: "module",
		Labels: map[string]string{"app.kubernetes.io/name": "mcp-lifecycle-module-operator", "control-plane": "controller-manager"}}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{moduleGVK.GroupVersion()})
	mapper.Add(moduleGVK, meta.RESTScopeRoot)
	cl := fake.NewClientBuilder().WithRESTMapper(mapper).WithObjects(dsc, module, cm, deployment).Build()
	ctx := t.Context()

	check := func(wanted, wantErr string) {
		t.Helper()
		expected, err := parsePlatformVersion(wanted)
		if err != nil {
			t.Fatal(err)
		}
		observed, err := readRHOAIRelease(ctx, cl)
		if err != nil {
			t.Fatal(err)
		}
		err = observed.check(expected)
		if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
			t.Fatalf("release = %+v, error = %v, want error containing %q", observed, err, wantErr)
		}
	}
	check("3.6", "")
	check("3.6.1", "")
	check("3.6.10", "expected 3.6.10")
	check("3.7", "module status.distribution.version")

	delete(cm.Data, "distribution.version")
	if err := cl.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	// The desired target arrived before the DSC and module committed it.
	check("3.6", "desired ConfigMap version")
	check("3.7", "DSC status.release.version")

	update := func(obj *unstructured.Unstructured, value any, path ...string) {
		t.Helper()
		if err := unstructured.SetNestedField(obj.Object, value, path...); err != nil {
			t.Fatal(err)
		}
		if err := cl.Update(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	update(dsc, "3.7.0", "status", "release", "version")
	update(module, "3.7.0", "status", "distribution", "version")
	check("3.7", "module status.releases[platform].version")
	expected, err := parsePlatformVersion("3.7")
	if err != nil {
		t.Fatal(err)
	}
	pollCtx, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := waitForRHOAIRelease(pollCtx, cl, expected, time.Second); !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "module status.releases[platform].version") {
		t.Fatalf("expected bounded wait with the last release mismatch, got %v", err)
	}

	update(module, []any{
		map[string]any{"name": "platform", "version": "3.7.0"},
		map[string]any{"name": "mcplifecycleoperator", "version": "0.10.0"},
	}, "status", "releases")
	check("3.7", "")
	update(module, []any{map[string]any{"name": "platform", "version": "3.7.0"}}, "status", "releases")
	check("3.7", "mcplifecycleoperator has no version")
	update(module, []any{
		map[string]any{"name": "platform", "version": "3.7.0"},
		map[string]any{"name": "mcplifecycleoperator", "version": "0.10.0"},
	}, "status", "releases")
	update(dsc, []any{map[string]any{
		"type": "MCPLifecycleOperatorReady", "status": "True", "observedGeneration": int64(1),
	}}, "status", "conditions")
	check("3.7", "MCPLifecycleOperatorReady=True")
	update(dsc, []any{map[string]any{
		"type": "MCPLifecycleOperatorReady", "status": "True", "observedGeneration": int64(2),
	}}, "status", "conditions")
	check("3.7", "")
	update(dsc, "Removed", "spec", "components", "mcplifecycleoperator", "managementState")
	check("3.7", "managementState=Managed")
	update(dsc, "Managed", "spec", "components", "mcplifecycleoperator", "managementState")
	update(dsc, "3.7garbage", "status", "release", "version")
	check("3.7", "illegal version")
	update(dsc, "3.7", "status", "release", "version")
	check("3.7.0", "expected 3.7.0")

	other := &unstructured.Unstructured{}
	other.SetGroupVersionKind(dscGVK)
	other.SetName("other")
	if err := cl.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := readRHOAIRelease(ctx, cl); err == nil || !strings.Contains(err.Error(), "found 2") {
		t.Fatalf("ambiguous platform state: %v", err)
	}
	if err := cl.DeleteAllOf(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := readRHOAIRelease(ctx, cl); err == nil || !strings.Contains(err.Error(), "singleton is absent") {
		t.Fatalf("absent platform state: %v", err)
	}
}

func TestMidstreamPostRequiresStoredBaseline(t *testing.T) {
	client := clientfake.NewSimpleClientset()
	if _, err := LoadState(t.Context(), client, "completed-pilot"); !apierrors.IsNotFound(err) {
		t.Fatalf("post without a saved baseline should fail with NotFound, got %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("unexpected action while reading missing baseline: %v", action)
		}
	}
}

func TestMidstreamUpgradeArtifact(t *testing.T) {
	dir := t.TempDir()
	state := State{Namespace: "mcp-upgrade-example", NamespaceUID: "abc", RunID: "pilot"}
	if err := writeRHOAIUpgradeArtifact(dir, state); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "mcplo-upgrade.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got["namespace"] != state.Namespace || got["namespaceUID"] != state.NamespaceUID || got["runID"] != state.RunID {
		t.Fatalf("unexpected ownership artifact: %s", data)
	}
}

func TestMidstreamPreflightFailureStopsHooks(t *testing.T) {
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	const config = `apiVersion: v1
kind: Config
clusters:
- name: fixture
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: fixture
  context:
    cluster: fixture
    user: fixture
current-context: fixture
users:
- name: fixture
  user: {}
`
	if err := os.WriteFile(kubeconfig, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []struct{ phase, test string }{{"pre", "TestPreUpgrade"}, {"post", "TestPostUpgrade"}} {
		t.Run(hook.phase, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+hook.test+"$", "-test.v", "-test.timeout=30s",
				"-profile="+hook.phase+"-upgrade", "-kubeconfig="+kubeconfig)
			cmd.Env = append(os.Environ(), "MCPLO_UPGRADE_PHASE="+hook.phase, "E2E_COUNT=1",
				"UPGRADE_TEST_RUN_ID=run", "MCPLO_SOURCE_VERSION=invalid", "MCPLO_TARGET_VERSION=3.7")
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "MCPLO_SOURCE_VERSION") ||
				!strings.Contains(string(out), "RHOAI_platform_preflight") || strings.Contains(string(out), "prepare_fixtures") ||
				strings.Contains(string(out), "post-upgrade_checks") || strings.Contains(string(out), "=== SKIP") {
				t.Fatalf("unexpected hook result: %v\n%s", err, out)
			}
		})
	}
}

func TestMidstreamPackagedReportWrappers(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{baselineCheckReport, "baseline_transition"},
		{postCheckReport, "post-upgrade_checks"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, segment, _ := strings.Cut(t.Name(), "/"); segment != tc.want {
				t.Fatalf("JUnit wrapper segment = %q, want %q", segment, tc.want)
			}
		})
	}
}

func TestMidstreamPlatformReleasePrecision(t *testing.T) {
	got := rhoaiRelease{ManagementState: "Managed", Ready: "True", ModuleVersion: "1.0.0",
		DSCVersion: "3.7.0-ea.1", DistributionVersion: "3.7.0-ea.1", PlatformVersion: "3.7.0-ea.1", DesiredVersion: "3.7.0-ea.1"}
	for _, tc := range []struct {
		version string
		matches bool
	}{{"3.7", true}, {"3.7.0-ea.1", true}, {"3.7.0", false}} {
		want, err := parsePlatformVersion(tc.version)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.check(want); (err == nil) != tc.matches {
			t.Errorf("version %s: matches=%t, error=%v", tc.version, tc.matches, err)
		}
	}
}

func TestMidstreamUpgradeJSONPreservesExistingRecordOnEncodeFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "artifact.json")
	if err := writeUpgradeJSON(path, "prior"); err != nil {
		t.Fatal(err)
	}
	if err := writeUpgradeJSON(path, make(chan int)); err == nil {
		t.Fatal("expected encoding failure")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "\"prior\"\n" {
		t.Fatalf("existing record changed: %q, %v", got, err)
	}
}

func TestMidstreamPackagedFlagRejection(t *testing.T) {
	for _, tc := range []struct {
		phase, want string
		args        []string
	}{
		{"pre", "does not select", []string{"-test.timeout=1m"}},
		{"post", "does not select", []string{"-profile=pre-upgrade", "-test.run=^TestPreUpgrade$", "-test.timeout=1m"}},
		{"observe", "requires -test.run", []string{"-test.timeout=1m"}},
		{"observe", "requires -test.run", []string{"-test.run=^TestUpgradeAvailabilityObserver$"}},
		{"observe", "positive -test.timeout", []string{"-test.run=^TestUpgradeAvailabilityObserver$", "-test.timeout=0"}},
	} {
		assertPackagedFlagRejected(t, tc.phase, tc.want, tc.args...)
	}
	for _, tc := range []struct{ arg, want string }{
		{"-test.skip=.*", "test.skip"}, {"-test.count=2", "exactly one"},
		{"-test.cpu=1,2", "test.cpu"}, {"-test.short", "test.short"}, {"-test.failfast", "test.failfast"},
		{"-feature=partial", "rejects feature"},
	} {
		assertPackagedFlagRejected(t, "observe", tc.want, "-test.run=^TestUpgradeAvailabilityObserver$", "-test.timeout=1m", tc.arg)
	}
}

func assertPackagedFlagRejected(t *testing.T, phase, want string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = append(os.Environ(), rhoaiPhaseEnv+"="+phase, "E2E_COUNT=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), want) {
		t.Errorf("phase %s args %v: expected %q, got %v\n%s", phase, args, want, err, out)
	}
}
