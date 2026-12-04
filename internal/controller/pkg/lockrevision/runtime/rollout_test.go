/*
Copyright 2026 The Crossplane Authors.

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

package runtime

import (
	"context"
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
)

// TestRecreateAPIServer checks, against a real API server, that the runtime
// controller can recreate a Deployment the other package manager created,
// and still takes over every field the other package manager set, so a field
// a DeploymentRuntimeConfig stops setting goes. It runs only where
// KUBEBUILDER_ASSETS points at an API server, as it does in the development
// shell.
func TestRecreateAPIServer(t *testing.T) {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run against an API server")
	}
	env := &envtest.Environment{BinaryAssetsDirectory: assets}
	// Without an advertise address the API server derives one from the
	// default route, which the Nix build sandbox doesn't have.
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	deploy := func(strategy appsv1.DeploymentStrategy, env ...corev1.EnvVar) *appsv1.Deployment {
		return &appsv1.Deployment{
			TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "rev-1"},
			Spec: appsv1.DeploymentSpec{
				Strategy: strategy,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "rev-1"}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "rev-1"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "package-runtime", Image: "example.org/p:v1", Env: env}}},
				},
			},
		}
	}
	recreate := appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}
	foo := corev1.EnvVar{Name: "FOO", Value: "bar"}

	// The other package manager applies the Deployment with an environment
	// variable a DeploymentRuntimeConfig sets, and no strategy, so the API
	// server defaults a rolling update.
	if err := c.Patch(ctx, deploy(appsv1.DeploymentStrategy{}, foo), client.Apply, client.FieldOwner("pkg.crossplane.io/runtime"), client.ForceOwnership); err != nil { //nolint:staticcheck // We're testing what the other package manager does.
		t.Fatal(err)
	}

	// The runtime controller recreates it, then the DeploymentRuntimeConfig
	// stops setting the variable. Taking over the other package manager's
	// fields takes two applies.
	a := apply.New(c, "default", apply.WithFieldOwner(FieldOwner))
	for _, d := range []*appsv1.Deployment{deploy(recreate, foo), deploy(recreate, foo), deploy(recreate), deploy(recreate)} {
		if err := ClearRollingUpdate(ctx, c, d); err != nil {
			t.Fatalf("ClearRollingUpdate(...): %v", err)
		}
		if err := a.ApplyObject(ctx, d); err != nil {
			t.Fatalf("ApplyObject(...): %v", err)
		}
	}

	got := &appsv1.Deployment{}
	if err := c.Get(ctx, types.NamespacedName{Namespace: "default", Name: "rev-1"}, got); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(recreate, got.Spec.Strategy); diff != "" {
		t.Errorf("ClearRollingUpdate(...): -want strategy, +got strategy:\n%s", diff)
	}
	if diff := cmp.Diff([]corev1.EnvVar(nil), got.Spec.Template.Spec.Containers[0].Env); diff != "" {
		t.Errorf("ClearRollingUpdate(...): -want environment, +got environment:\n%s", diff)
	}
}
