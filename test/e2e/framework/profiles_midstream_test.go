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
	"reflect"
	"testing"

	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/scope"
	"github.com/kubernetes-sigs/mcp-lifecycle-operator/test/e2e/framework/labels/speed"
)

func TestUpgradeSmokeProfile(t *testing.T) {
	profile, ok := LookupProfile("upgrade-smoke")
	want := map[string][]string{speed.Label: {speed.Fast, speed.Moderate}}
	if !ok || !reflect.DeepEqual(profile.Labels, want) {
		t.Fatalf("upgrade-smoke profile = %+v, want labels %v", profile, want)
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
