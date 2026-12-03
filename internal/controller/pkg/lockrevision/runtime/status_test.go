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
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/revision"
)

// TestApplyStatusAPIServer checks, against a real API server, that the runtime
// and revision controllers each keep the status fields they own when the other
// writes, and that applying status built from a stale read conflicts rather
// than removing what the controller wrote since. It runs only where
// KUBEBUILDER_ASSETS points at an API server, as it does in the development
// shell and in nix flake check on Linux.
func TestApplyStatusAPIServer(t *testing.T) {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("set KUBEBUILDER_ASSETS to run against an API server")
	}
	env := &envtest.Environment{
		BinaryAssetsDirectory: assets,
		CRDDirectoryPaths:     []string{"../../../../../cluster/crds/pkg.crossplane.io_providerrevisions.yaml"},
		ErrorIfCRDPathMissing: true,
	}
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
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	rev := &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: "rev-1"}}
	rev.Spec.Package = "xpkg.example.io/org/provider-a:v1.0.0"
	rev.Spec.DesiredState = v1.PackageRevisionActive
	rev.Spec.Revision = 1
	if err := c.Create(ctx, rev); err != nil {
		t.Fatal(err)
	}
	get := func() *v1.ProviderRevision {
		t.Helper()
		got := &v1.ProviderRevision{}
		if err := c.Get(ctx, types.NamespacedName{Name: "rev-1"}, got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	stale := get()

	// The revision controller reports health and where the package comes
	// from. Then the runtime controller reports its health.
	health := get()
	health.SetConditions(v1.RevisionHealthy())
	health.Status.ResolvedPackage = "xpkg.example.io/org/provider-a:v1.0.0"
	if err := revision.ApplyStatus(ctx, c, health); err != nil {
		t.Fatalf("revision.ApplyStatus(...): %v", err)
	}
	rt := get()
	rt.SetConditions(v1.RuntimeHealthy(), v1.RuntimeActive())
	if err := ApplyStatus(ctx, c, rt); err != nil {
		t.Fatalf("ApplyStatus(...): %v", err)
	}

	// Each controller writes again from the revision as it was before
	// either wrote, as a stale cache would supply it.
	staleRuntime := stale.DeepCopy()
	staleRuntime.SetConditions(v1.RuntimeHealthy())
	if err := ApplyStatus(ctx, c, staleRuntime); !kerrors.IsConflict(err) {
		t.Errorf("ApplyStatus(...) from a stale read: want a conflict, got %v", err)
	}
	staleHealth := stale.DeepCopy()
	staleHealth.SetConditions(v1.RevisionHealthy())
	if err := revision.ApplyStatus(ctx, c, staleHealth); !kerrors.IsConflict(err) {
		t.Errorf("revision.ApplyStatus(...) from a stale read: want a conflict, got %v", err)
	}

	type status struct {
		Conditions map[xpv2.ConditionType]corev1.ConditionStatus
		Resolved   string
	}
	got := get()
	gotStatus := status{Conditions: map[xpv2.ConditionType]corev1.ConditionStatus{}, Resolved: got.Status.ResolvedPackage}
	for _, cd := range got.Status.Conditions {
		gotStatus.Conditions[cd.Type] = cd.Status
	}
	want := status{
		Conditions: map[xpv2.ConditionType]corev1.ConditionStatus{
			v1.TypeRevisionHealthy: corev1.ConditionTrue,
			v1.TypeRuntimeHealthy:  corev1.ConditionTrue,
			v1.TypeRuntimeActive:   corev1.ConditionTrue,
		},
		Resolved: "xpkg.example.io/org/provider-a:v1.0.0",
	}
	if diff := cmp.Diff(want, gotStatus); diff != "" {
		t.Errorf("revision status: -want, +got:\n%s", diff)
	}
}
