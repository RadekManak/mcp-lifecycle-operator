//go:build e2e && openshift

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

package kuadrant

import (
	"context"
	"errors"
	"fmt"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	cr "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
)

func TestOSSMReinstallsWithStaleGatewayClasses(t *testing.T) {
	t.Parallel()
	class := acceptedIstioClass(openshiftGatewayClass, "shared-istio", openshiftGatewayController)
	remote := acceptedIstioClass("istio-remote", "shared-remote", "istio.io/unmanaged-gateway")
	r := newOSSMApiserver(t, class, remote)
	for range 2 {
		var lifecycle ossmLifecycle
		if err := lifecycle.setup(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		assertFixtureUID(t, r, class.DeepCopy(), class.UID)
		if err := lifecycle.deleteAll(t.Context(), r); err != nil {
			t.Fatal(err)
		}
		assertFixtureUID(t, r, class.DeepCopy(), class.UID)
		assertFixtureUID(t, r, remote.DeepCopy(), remote.UID)
		assertNoFixture(t, r, sailResource("Istio", istioNamespace))
		assertNoFixture(t, r, readyIstiod(istioNamespace))
	}
	if r.istiosCreated != 2 {
		t.Fatalf("expected both runs to install Istio, got %d installations", r.istiosCreated)
	}
}

func TestOSSMReusesReadySharedControlPlane(t *testing.T) {
	t.Parallel()
	class := acceptedIstioClass(openshiftGatewayClass, "shared-class", openshiftGatewayController)
	deployment := readyIstiod("shared-mesh")
	r := newOSSMApiserver(t, class, deployment)
	var lifecycle ossmLifecycle
	if err := lifecycle.setup(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.deleteAll(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if r.nextUID != 0 {
		t.Fatalf("shared mesh reuse created %d fixtures", r.nextUID)
	}
	assertFixtureUID(t, r, class.DeepCopy(), class.UID)
	assertFixtureUID(t, r, deployment.DeepCopy(), deployment.UID)
}

func TestOSSMOwnsOnlyGatewayClassItCreated(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		name := "delete owned class"
		if replace {
			name = "preserve replacement class"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOSSMApiserver(t)
			var lifecycle ossmLifecycle
			if err := lifecycle.setup(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			class := &gatewayv1.GatewayClass{Name: openshiftGatewayClass}
			if err := r.Get(t.Context(), class.Name, "", class); err != nil {
				t.Fatal(err)
			}
			assertNoFixture(t, r, &gatewayv1.GatewayClass{Name: "istio-remote"})
			if replace {
				if err := r.Client.Delete(t.Context(), class); err != nil {
					t.Fatal(err)
				}
				class = acceptedIstioClass(openshiftGatewayClass, "replacement", openshiftGatewayController)
				if err := r.Client.Create(t.Context(), class); err != nil {
					t.Fatal(err)
				}
			}
			if err := lifecycle.deleteAll(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			if replace {
				assertFixtureUID(t, r, class.DeepCopy(), class.UID)
			} else {
				assertNoFixture(t, r, class)
			}
		})
	}
}

func TestOSSMRollsBackAfterReadinessError(t *testing.T) {
	t.Parallel()
	r := newOSSMApiserver(t)
	readinessErr := errors.New("cannot read GatewayClass")
	r.classReadError = readinessErr
	var lifecycle ossmLifecycle
	if err := lifecycle.setup(t.Context(), r); !errors.Is(err, readinessErr) {
		t.Fatalf("expected setup error %v, got %v", readinessErr, err)
	}
	assertNoFixture(t, r, &gatewayv1.GatewayClass{Name: openshiftGatewayClass})
	assertNoFixture(t, r, sailResource("Istio", istioNamespace))
	assertNoFixture(t, r, sailResource("IstioCNI", istioCNINamespace))
	assertNoFixture(t, r, &corev1.Namespace{Name: istioNamespace})
	assertNoFixture(t, r, &corev1.Namespace{Name: istioCNINamespace})
}

func TestOSSMIstiodReadiness(t *testing.T) {
	t.Parallel()
	deployment := readyIstiod("shared-mesh")
	deployment.Status.ObservedGeneration = deployment.Generation - 1
	r := newOSSMApiserver(t, deployment)
	present, ready, err := istiodState(t.Context(), r, "")
	if err != nil || !present || ready {
		t.Fatalf("deployment with stale status: present=%t, ready=%t, err=%v", present, ready, err)
	}
	present, ready, err = istiodState(t.Context(), r, istioNamespace)
	if err != nil || present || ready {
		t.Fatalf("deployment in another namespace: present=%t, ready=%t, err=%v", present, ready, err)
	}
}

func assertFixtureUID(t *testing.T, r *ossmApiserver, obj k8s.Object, uid types.UID) {
	t.Helper()
	if err := r.Get(t.Context(), obj.GetName(), obj.GetNamespace(), obj); err != nil {
		t.Fatal(err)
	}
	if obj.GetUID() != uid {
		t.Fatalf("%T %s UID = %q, want %q", obj, obj.GetName(), obj.GetUID(), uid)
	}
}

func assertNoFixture(t *testing.T, r *ossmApiserver, obj k8s.Object) {
	t.Helper()
	if err := r.Get(t.Context(), obj.GetName(), obj.GetNamespace(), obj); !apierrors.IsNotFound(err) {
		t.Fatalf("expected %T %s to be absent, got %v", obj, obj.GetName(), err)
	}
}

func acceptedIstioClass(name string, uid types.UID, controller gatewayv1.GatewayController) *gatewayv1.GatewayClass {
	return &gatewayv1.GatewayClass{
		Name: name,
		UID:  uid,
		Spec: gatewayv1.GatewayClassSpec{ControllerName: controller},
		Status: gatewayv1.GatewayClassStatus{Conditions: []metav1.Condition{{
			Type: string(gatewayv1.GatewayClassConditionStatusAccepted), Status: metav1.ConditionTrue,
		}}},
	}
}

func readyIstiod(namespace string) *appsv1.Deployment {
	return &appsv1.Deployment{
		Name:       "istiod",
		Namespace:  namespace,
		UID:        "istiod-uid",
		Generation: 1,
		Labels:     map[string]string{"app": "istiod"},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, AvailableReplicas: 1},
	}
}

type ossmApiserver struct {
	cr.Client
	nextUID        int
	istiosCreated  int
	classReadError error
}

func newOSSMApiserver(t *testing.T, objects ...cr.Object) *ossmApiserver {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{appsv1.AddToScheme, corev1.AddToScheme, gatewayv1.Install} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	// Use a shared, already-installed OSSM operator and simulate Sail's
	// control-plane deployment when the test creates its own Istio resource.
	subscription := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"name": ossmOLMPackage}, "status": map[string]any{"installedCSV": "ossm-csv"},
	}}
	subscription.SetGroupVersionKind(olmV1alpha1.WithKind("Subscription"))
	subscription.SetName(ossmOLMPackage)
	subscription.SetNamespace(ossmNamespace)
	csv := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"phase": "Succeeded"}}}
	csv.SetGroupVersionKind(olmV1alpha1.WithKind("ClusterServiceVersion"))
	csv.SetName("ossm-csv")
	csv.SetNamespace(ossmNamespace)
	return &ossmApiserver{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, subscription, csv)...).Build()}
}

func (r *ossmApiserver) Get(ctx context.Context, name, namespace string, obj k8s.Object) error {
	if _, ok := obj.(*gatewayv1.GatewayClass); ok && r.classReadError != nil {
		err := r.classReadError
		r.classReadError = nil
		return err
	}
	return r.Client.Get(ctx, cr.ObjectKey{Name: name, Namespace: namespace}, obj)
}

func (r *ossmApiserver) List(ctx context.Context, list k8s.ObjectList, opts ...resources.ListOption) error {
	options := &metav1.ListOptions{}
	for _, opt := range opts {
		opt(options)
	}
	selector, err := labels.Parse(options.LabelSelector)
	if err != nil {
		return err
	}
	return r.Client.List(ctx, list, cr.MatchingLabelsSelector{Selector: selector})
}

func (r *ossmApiserver) Create(ctx context.Context, obj k8s.Object, _ ...resources.CreateOption) error {
	r.nextUID++
	obj.SetUID(types.UID(fmt.Sprintf("fixture-%d", r.nextUID)))
	if class, ok := obj.(*gatewayv1.GatewayClass); ok {
		class.Status = acceptedIstioClass(class.Name, class.UID, class.Spec.ControllerName).Status
	}
	if err := r.Client.Create(ctx, obj); err != nil {
		return err
	}
	if resource, ok := obj.(*unstructured.Unstructured); ok && resource.GetKind() == "Istio" {
		setting, _, err := unstructured.NestedString(resource.Object, "spec", "values", "pilot", "env", "PILOT_ENABLE_GATEWAY_API_GATEWAYCLASS_CONTROLLER")
		if err != nil || setting != "false" {
			return fmt.Errorf("test control plane must disable automatic GatewayClass creation, got %q: %v", setting, err)
		}
		r.istiosCreated++
		return r.Client.Create(ctx, readyIstiod(istioNamespace))
	}
	return nil
}

func (r *ossmApiserver) Delete(ctx context.Context, obj k8s.Object, opts ...resources.DeleteOption) error {
	options := &metav1.DeleteOptions{}
	for _, opt := range opts {
		opt(options)
	}
	if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != obj.GetUID() {
		return errors.New("fixture deletion must use a UID precondition")
	}
	if err := r.Client.Delete(ctx, obj); err != nil {
		return err
	}
	if resource, ok := obj.(*unstructured.Unstructured); ok && resource.GetKind() == "Istio" {
		return r.Client.Delete(ctx, readyIstiod(istioNamespace))
	}
	return nil
}
