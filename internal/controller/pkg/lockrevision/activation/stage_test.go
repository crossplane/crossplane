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

package activation

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

func TestStage(t *testing.T) {
	type args struct {
		stage    StageFn
		owner    OwnerFn
		additive bool
	}
	type want struct {
		applied   []applied
		maxLength bool
	}

	// The live widgets CRD, as expanding left it: controlled by the new
	// revision, and limiting field a's length. The new package doesn't.
	maxLength := crd("widgets.example.org", version("v1", true, "a"))
	vs, _, _ := unstructured.NestedSlice(maxLength.Object, "spec", "versions")
	_ = unstructured.SetNestedField(vs[0].(map[string]any), int64(3), "schema", "openAPIV3Schema", "properties", "spec", "properties", "a", "maxLength")
	_ = unstructured.SetNestedSlice(maxLength.Object, vs, "spec", "versions")

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ExpandSkipsContainedSchema": {
			reason: "Expanding only adds to the live schema, so it skips a schema the live one already contains.",
			args:   args{stage: schema.Expand, owner: ExpandOwner, additive: true},
			want:   want{maxLength: true},
		},
		"PromoteAppliesRemovals": {
			reason: "Promoting removes validation the new schema drops, so it applies a schema the live one already contains.",
			args:   args{stage: schema.Promote, owner: PromoteOwner},
			want: want{
				applied: []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}, Fields: []string{"a"}}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := newServer(
				pkgObject(providerA2),
				revision(providerA2, v1.PackageRevisionActive),
				crdObject(owned(maxLength, providerA2, providerA2)),
			)
			a := newFakeApplier(server)
			ch := Change{
				HandOff: v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a"},
				Locked:  providerA2,
			}
			var err error
			if ch.Package, err = GetPackage(context.Background(), server, ch.Key()); err != nil {
				t.Fatalf("cannot get package: %v", err)
			}
			if ch.Revision, err = GetRevision(context.Background(), server, providerA2.Kind, providerA2.Revision); err != nil {
				t.Fatalf("cannot get revision: %v", err)
			}
			pkgs := map[plan.Key]*content.Package{ch.Key(): pkg(widgetsV1())}

			waiting, err := Stage(context.Background(), server, a, []Change{ch}, pkgs, tc.args.stage, tc.args.owner, tc.args.additive)
			if err != nil {
				t.Fatalf("Stage(...): %v", err)
			}
			if len(waiting) > 0 {
				t.Errorf("\n%s\nStage(...): unexpectedly waiting: %v", tc.reason, waiting)
			}
			if diff := cmp.Diff(tc.want.applied, a.applied, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nStage(...): -want applied, +got applied:\n%s", tc.reason, diff)
			}

			got := &extv1.CustomResourceDefinition{}
			if err := server.Get(context.Background(), types.NamespacedName{Name: "widgets.example.org"}, got); err != nil {
				t.Fatalf("cannot get CRD: %v", err)
			}
			has := got.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["a"].MaxLength != nil
			if diff := cmp.Diff(tc.want.maxLength, has); diff != "" {
				t.Errorf("\n%s\nStage(...): -want maxLength, +got maxLength:\n%s", tc.reason, diff)
			}
		})
	}
}
