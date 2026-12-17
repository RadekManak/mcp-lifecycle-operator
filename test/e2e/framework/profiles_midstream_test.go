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
	"reflect"
	"testing"

	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/category"
	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/scope"
	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/speed"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/e2e-framework/klient"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

func TestUpgradeSmokeProfile(t *testing.T) {
	profile, ok := LookupProfile("upgrade-smoke")
	want := map[string][]string{speed.Label: {speed.Fast, speed.Moderate}}
	if !ok || !reflect.DeepEqual(profile.Labels, want) {
		t.Fatalf("upgrade-smoke profile = %+v, want labels %v", profile, want)
	}

	client := fake.NewClientBuilder().WithScheme(runtime.NewScheme()).Build()
	cfg := envconf.New().WithClient(klient.NewFromCRClient(client)).WithLabels(profile.Labels)

	tests := []struct {
		name     string
		category string
		speed    string
	}{
		{name: "fast lifecycle", category: category.Lifecycle, speed: speed.Fast},
		{name: "moderate configuration", category: category.Configuration, speed: speed.Moderate},
		{name: "fast networking", category: category.Networking, speed: speed.Fast},
		{name: "moderate networking", category: category.Networking, speed: speed.Moderate},
		{name: "slow networking", category: category.Networking, speed: speed.Slow},
	}
	var entered []string
	assessments := make([]features.Feature, 0, len(tests))
	for _, test := range tests {
		assessments = append(assessments, features.New(test.name).
			WithLabel(category.Label, test.category).
			WithLabel(speed.Label, test.speed).
			Assess("selected assessment", func(ctx context.Context, _ *testing.T, _ *envconf.Config) context.Context {
				entered = append(entered, test.name)
				return ctx
			}).Feature())
	}
	env.NewWithConfig(cfg).Test(t, assessments...)
	wantEntered := []string{"fast lifecycle", "moderate configuration", "fast networking", "moderate networking"}
	if !reflect.DeepEqual(entered, wantEntered) {
		t.Errorf("entered %v, want %v", entered, wantEntered)
	}

	// The packaged Kuadrant provider is gated on its package labels before setup.
	providerLabels := map[string][]string{
		scope.Label: {scope.GatewayConformance, scope.Kuadrant},
		speed.Label: {speed.Slow},
	}
	if labelsIntersect(profile.Labels, providerLabels) {
		t.Fatal("upgrade-smoke must skip Kuadrant provider setup")
	}
}
