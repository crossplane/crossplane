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

package composite

import (
	"context"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"

	"github.com/crossplane/crossplane/v2/internal/features"
	"github.com/crossplane/crossplane/v2/internal/render/rendertest"
	fnv1 "github.com/crossplane/crossplane/v2/proto/fn/v1"
	renderv1alpha1 "github.com/crossplane/crossplane/v2/proto/render/v1alpha1"
)

// orderingFunctionServer composes two ConfigMaps, and declares that b depends
// on a. It records whether it was told dependencies are supported.
type orderingFunctionServer struct {
	fnv1.UnimplementedFunctionRunnerServiceServer

	mu        sync.Mutex
	supported bool
}

func (s *orderingFunctionServer) RunFunction(_ context.Context, req *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error) {
	s.mu.Lock()
	s.supported = slices.Contains(req.GetMeta().GetCapabilities(), fnv1.Capability_CAPABILITY_DEPENDENCIES)
	s.mu.Unlock()

	cm := func(name string) *fnv1.Resource {
		return &fnv1.Resource{Resource: mustStruct(map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   map[string]any{"name": name, "namespace": "default"},
			"data":       map[string]any{"name": name},
		})}
	}

	return &fnv1.RunFunctionResponse{
		Desired: &fnv1.State{
			Composite: req.GetDesired().GetComposite(),
			Resources: map[string]*fnv1.Resource{"a": cm("a"), "b": cm("b")},
		},
		Dependencies: &fnv1.Dependencies{Items: []*fnv1.Dependency{{
			Resource:  "b",
			DependsOn: &fnv1.Dependency_ComposedResource{ComposedResource: "a"},
		}}},
	}, nil
}

func (s *orderingFunctionServer) wasSupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.supported
}

// orderingInput renders a namespaced XR with a v2 XRD, so it reports what
// ordering holds back under status.crossplane.
func orderingInput(addr string) *renderv1alpha1.CompositeInput {
	return &renderv1alpha1.CompositeInput{
		CompositeResource: mustStruct(map[string]any{
			"apiVersion": "example.org/v1alpha1",
			"kind":       "XOrdered",
			"metadata":   map[string]any{"name": "ordered", "namespace": "default"},
		}),
		Composition: mustStruct(map[string]any{
			"metadata": map[string]any{"name": "ordered"},
			"spec": map[string]any{
				"compositeTypeRef": map[string]any{"apiVersion": "example.org/v1alpha1", "kind": "XOrdered"},
				"mode":             "Pipeline",
				"pipeline": []any{
					map[string]any{"step": "compose", "functionRef": map[string]any{"name": "function-ordering"}},
				},
			},
		}),
		CompositeResourceDefinition: mustStruct(map[string]any{
			"apiVersion": "apiextensions.crossplane.io/v2",
			"kind":       "CompositeResourceDefinition",
			"metadata":   map[string]any{"name": "xordereds.example.org"},
			"spec": map[string]any{
				"group":    "example.org",
				"scope":    "Namespaced",
				"names":    map[string]any{"kind": "XOrdered", "plural": "xordereds"},
				"versions": []any{map[string]any{"name": "v1alpha1", "served": true, "referenceable": true}},
			},
		}),
		Functions: []*renderv1alpha1.FunctionInput{{Name: "function-ordering", Address: addr}},
	}
}

func TestRenderComposedResourceOrdering(t *testing.T) {
	type want struct {
		supported bool
		composed  []string
		pending   []string
	}

	cases := map[string]struct {
		reason string
		ff     *feature.Flags
		want   want
	}{
		"Enabled": {
			reason: "With ordering enabled, render should tell the function dependencies are supported, render only what the graph lets through, and report what it holds back, as a Crossplane with the feature on would.",
			ff:     enabled(features.EnableAlphaComposedResourceOrdering),
			want:   want{supported: true, composed: []string{"a"}, pending: []string{"b"}},
		},
		"Disabled": {
			reason: "With ordering off, render should neither advertise dependencies nor honor them, as a Crossplane with the feature off doesn't.",
			want:   want{supported: false, composed: []string{"a", "b"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fn := &orderingFunctionServer{}
			addr := rendertest.StartFunctionServer(t, fn)

			out, err := Render(t.Context(), logging.NewNopLogger(), tc.ff, orderingInput(addr))
			if err != nil {
				t.Fatalf("\n%s\nRender(...): %v", tc.reason, err)
			}

			if diff := cmp.Diff(tc.want.supported, fn.wasSupported()); diff != "" {
				t.Errorf("\n%s\nCAPABILITY_DEPENDENCIES advertised: -want, +got:\n%s", tc.reason, diff)
			}

			composed := make([]string, 0, len(out.GetComposedResources()))
			for _, r := range out.GetComposedResources() {
				composed = append(composed, r.GetFields()["metadata"].GetStructValue().GetFields()["name"].GetStringValue())
			}
			sort.Strings(composed)
			if diff := cmp.Diff(tc.want.composed, composed); diff != "" {
				t.Errorf("\n%s\nRender(...) composed resources: -want, +got:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.pending, pendingNames(out.GetCompositeResource())); diff != "" {
				t.Errorf("\n%s\nRender(...) status.crossplane.pendingResources: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// enabled returns feature flags with the supplied flags enabled.
func enabled(flags ...feature.Flag) *feature.Flags {
	ff := &feature.Flags{}
	for _, f := range flags {
		ff.Enable(f)
	}

	return ff
}

// pendingNames returns the resource names in an XR's
// status.crossplane.pendingResources, or nil if it has none.
func pendingNames(xr *structpb.Struct) []string {
	pending := xr.GetFields()["status"].GetStructValue().GetFields()["crossplane"].GetStructValue().GetFields()["pendingResources"].GetListValue().GetValues()
	if len(pending) == 0 {
		return nil
	}
	names := make([]string, 0, len(pending))
	for _, p := range pending {
		names = append(names, p.GetStructValue().GetFields()["resourceName"].GetStringValue())
	}
	return names
}

// TestRenderOrderedDeletion renders one reconcile of a deleting XR whose
// references record second -> first, and checks what that reconcile deletes.
// With ordering the persisted graph is the floor under every deletion policy.
func TestRenderOrderedDeletion(t *testing.T) {
	desires := func(names ...string) string {
		rs := map[string]*fnv1.Resource{}
		for _, n := range names {
			rs[n] = &fnv1.Resource{Resource: mustStruct(map[string]any{
				"apiVersion": "v1",
				"kind":       "ConfigMap",
				"metadata":   map[string]any{"name": n, "namespace": "default"},
			})}
		}

		return rendertest.StartFunctionServer(t, &rendertest.StaticFunctionServer{
			Response: &fnv1.RunFunctionResponse{Desired: &fnv1.State{Resources: rs}},
		})
	}

	xr := mustStruct(map[string]any{
		"apiVersion": "example.org/v1alpha1",
		"kind":       "XThing",
		"metadata": map[string]any{
			"name":              "my-xr",
			"namespace":         "default",
			"uid":               "xr-uid",
			"deletionTimestamp": "2026-11-02T00:00:00Z",
		},
		"spec": map[string]any{"crossplane": map[string]any{"resourceRefs": []any{
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "first", "resourceName": "first"},
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "second", "resourceName": "second", "dependsOn": []any{"first"}},
		}}},
	})
	composition := func(policy string) *structpb.Struct {
		return mustStruct(map[string]any{
			"metadata": map[string]any{"name": "things"},
			"spec": map[string]any{
				"compositeTypeRef": map[string]any{"apiVersion": "example.org/v1alpha1", "kind": "XThing"},
				"mode":             "Pipeline",
				"deletionPolicy":   policy,
				"pipeline": []any{map[string]any{
					"step":        "teardown",
					"functionRef": map[string]any{"name": "function-teardown"},
				}},
			},
		})
	}
	composed := func(name string) *structpb.Struct {
		return mustStruct(map[string]any{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]any{
				"name":        name,
				"namespace":   "default",
				"annotations": map[string]any{"crossplane.io/composition-resource-name": name},
				"ownerReferences": []any{map[string]any{
					"apiVersion":         "example.org/v1alpha1",
					"kind":               "XThing",
					"name":               "my-xr",
					"uid":                "xr-uid",
					"controller":         true,
					"blockOwnerDeletion": true,
				}},
			},
		})
	}

	both := enabled(features.EnableAlphaFunctionControlledDeletion, features.EnableAlphaComposedResourceOrdering)

	cases := map[string]struct {
		reason  string
		ff      *feature.Flags
		policy  string
		fn      string
		deleted []string
	}{
		"Background": {
			reason:  "With ordering a Background XR tears down in graph waves: second goes first.",
			ff:      both,
			policy:  "Background",
			fn:      desires(),
			deleted: []string{"second"},
		},
		"Foreground": {
			reason:  "With ordering a Foreground XR deletes in graph waves rather than all at once.",
			ff:      both,
			policy:  "Foreground",
			fn:      desires(),
			deleted: []string{"second"},
		},
		"ForegroundWithoutOrdering": {
			reason:  "Without ordering a Foreground XR deletes everything at once.",
			ff:      enabled(features.EnableAlphaFunctionControlledDeletion),
			policy:  "Foreground",
			fn:      desires(),
			deleted: []string{"first", "second"},
		},
		"PipelineDesiringNothing": {
			reason:  "A Pipeline XR whose function desires nothing still deletes in graph order.",
			ff:      both,
			policy:  "Pipeline",
			fn:      desires(),
			deleted: []string{"second"},
		},
		"PipelineDropsTheDependencyFirst": {
			reason:  "A Pipeline XR whose function keeps second and drops first, which second depends on, deletes nothing: the graph holds first until second is gone.",
			ff:      both,
			policy:  "Pipeline",
			fn:      desires("second"),
			deleted: nil,
		},
		"PipelineAgreesWithTheGraph": {
			reason:  "A Pipeline XR whose function keeps first and drops second deletes second, as the graph would.",
			ff:      both,
			policy:  "Pipeline",
			fn:      desires("first"),
			deleted: []string{"second"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			out, err := Render(t.Context(), logging.NewNopLogger(), tc.ff, &renderv1alpha1.CompositeInput{
				CompositeResource: xr,
				Composition:       composition(tc.policy),
				ObservedResources: []*structpb.Struct{composed("first"), composed("second")},
				Functions:         []*renderv1alpha1.FunctionInput{{Name: "function-teardown", Address: tc.fn}},
			})
			if err != nil {
				t.Fatalf("\n%s\nRender(...): %v", tc.reason, err)
			}

			deleted := make([]string, 0, len(out.GetDeletedResources()))
			for _, r := range out.GetDeletedResources() {
				deleted = append(deleted, r.GetFields()["metadata"].GetStructValue().GetFields()["name"].GetStringValue())
			}
			sort.Strings(deleted)

			if diff := cmp.Diff(tc.deleted, deleted, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRender(...) deleted resources: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
