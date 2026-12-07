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
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composite"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/reference"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	"github.com/crossplane/crossplane/v2/internal/features"
)

// warningRecorder records the messages of the warning events it's asked to
// emit.
type warningRecorder struct {
	warnings []string
}

func (r *warningRecorder) Event(_ runtime.Object, e event.Event) {
	if e.Type == event.TypeWarning {
		r.warnings = append(r.warnings, e.Message)
	}
}

func (r *warningRecorder) WithAnnotations(_ ...string) event.Recorder { return r }

// TestReconcileDeleteWithOrderingFollowsDeletionPolicy covers how ordered
// teardown composes with Composition deletion policies. The persisted graph is
// the floor under every policy: Background and Foreground XRs tear down in
// graph waves, and Pipeline XRs keep running their pipeline, where the
// composer enforces the graph (see TestFunctionComposeOrderingDuringPipelineDeletion).
func TestReconcileDeleteWithOrderingFollowsDeletionPolicy(t *testing.T) {
	now := metav1.Now()

	// first <- second: second depends on first, so it goes first.
	graph := []reference.Composed{
		{APIVersion: "example.org/v1", Kind: "Thing", Name: "xr-first", ResourceName: "first"},
		{APIVersion: "example.org/v1", Kind: "Thing", Name: "xr-second", ResourceName: "second", DependsOn: []string{"first"}},
	}
	noGraph := []reference.Composed{
		{APIVersion: "example.org/v1", Kind: "Thing", Name: "xr-first", ResourceName: "first"},
		{APIVersion: "example.org/v1", Kind: "Thing", Name: "xr-second", ResourceName: "second"},
	}
	both := []string{"first", "second"}

	type args struct {
		finalizers []string
		recorded   v1.CompositionDeletionPolicy
		policy     v1.CompositionDeletionPolicy
		fcdOff     bool // Is function-controlled deletion disabled?
		refs       []reference.Composed
		observed   []string
	}

	type want struct {
		ranPipeline      bool
		deleted          []string
		removedFinalizer bool
		requeue          bool
		warning          string // A substring of the one warning we expect, if any.
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"BackgroundTearsDownInOrder": {
			reason: "With ordering the Background policy doesn't drop the finalizer and cascade. The XR deletes its composed resources leaves first and keeps its finalizer until they're gone.",
			args:   args{recorded: v1.CompositionDeletionPolicyBackground, refs: graph, observed: both},
			want:   want{deleted: []string{"second"}, requeue: true},
		},
		"ForegroundTearsDownInOrder": {
			reason: "With ordering the Foreground policy deletes composed resources in graph waves rather than all at once.",
			args:   args{recorded: v1.CompositionDeletionPolicyForeground, refs: graph, observed: both},
			want:   want{deleted: []string{"second"}, requeue: true},
		},
		"PipelineRunsThePipeline": {
			reason: "With ordering the Pipeline policy still runs the pipeline rather than tearing down from the graph. The composer enforces the graph as the floor.",
			args:   args{recorded: v1.CompositionDeletionPolicyPipeline, policy: v1.CompositionDeletionPolicyPipeline, refs: graph, observed: both},
			want:   want{ranPipeline: true, requeue: true},
		},
		"PipelineWithoutFunctionControlledDeletion": {
			reason: "Without function-controlled deletion a recorded Pipeline policy means nothing, so the XR tears down from the graph.",
			args:   args{recorded: v1.CompositionDeletionPolicyPipeline, fcdOff: true, refs: graph, observed: both},
			want:   want{deleted: []string{"second"}, requeue: true},
		},
		"NoGraphIsOneWave": {
			reason: "With ordering an XR whose references record no graph still holds its finalizer, so a nested XR goes only after everything it composed, and deletes everything in one wave.",
			args:   args{refs: noGraph, observed: both},
			want:   want{deleted: both, requeue: true},
		},
		"NothingLeftFinishes": {
			reason: "Once its composed resources are gone the XR finishes deleting.",
			args:   args{recorded: v1.CompositionDeletionPolicyForeground, refs: graph},
			want:   want{removedFinalizer: true},
		},
		"ForegroundPropagationWarnsAboutTheGraph": {
			reason: "Kubernetes deletes everything at once for an XR deleted with foreground propagation, so Crossplane defers to it and warns that ordering is ignored.",
			args:   args{finalizers: []string{metav1.FinalizerDeleteDependents}, refs: graph, observed: both},
			want:   want{removedFinalizer: true, warning: "ignoring composed resource ordering"},
		},
		"ForegroundPropagationWithoutAGraph": {
			reason: "With no graph there's no ordering to ignore, so foreground propagation proceeds without a warning.",
			args:   args{finalizers: []string{metav1.FinalizerDeleteDependents}, refs: noGraph, observed: both},
			want:   want{removedFinalizer: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			xr := NewComposite(func(cr *composite.Unstructured) {
				cr.SetUID(xrUID)
				cr.SetDeletionTimestamp(&now)
				cr.SetFinalizers(tc.args.finalizers)
				cr.SetDeletionPolicy(tc.args.recorded)
				cr.SetComposedResourceReferences(tc.args.refs)
				meta.AddFinalizer(cr, Finalizer)
			})

			f := &feature.Flags{}
			f.Enable(features.EnableAlphaComposedResourceOrdering)
			if !tc.args.fcdOff {
				f.Enable(features.EnableAlphaFunctionControlledDeletion)
			}

			got := want{}
			rec := &warningRecorder{}

			c := &test.MockClient{
				MockGet:          WithComposite(t, xr),
				MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
			}

			rev := func() (*v1.CompositionRevision, error) {
				rev := NewCompositionRevision()
				rev.Spec.DeletionPolicy = tc.args.policy

				return rev, nil
			}

			compose := ComposerFn(func(_ context.Context, _ *composite.Unstructured, _ CompositionRequest) (CompositionResult, error) {
				got.ranPipeline = true
				return CompositionResult{Existing: len(tc.args.observed)}, nil
			})

			r := newDeletionPolicyReconciler(c, f, rev, compose,
				WithRecorder(rec),
				WithCompositeFinalizer(resource.FinalizerFns{
					RemoveFinalizerFn: func(_ context.Context, _ resource.Object) error {
						got.removedFinalizer = true
						return nil
					},
				}),
				WithOrderedTeardown(
					ComposedResourceObserverFn(func(_ context.Context, _ resource.Composite) (ComposedResourceStates, error) {
						out := ComposedResourceStates{}
						for _, n := range tc.args.observed {
							out[ResourceName(n)] = state("Thing", "xr-"+n)
						}

						return out, nil
					}),
					ComposedResourceGarbageCollectorFn(func(_ context.Context, _ metav1.Object, observed, _ ComposedResourceStates) error {
						for n := range observed {
							got.deleted = append(got.deleted, string(n))
						}

						return nil
					}),
				),
			)

			res, err := r.Reconcile(context.Background(), reconcile.Request{})
			if err != nil {
				t.Fatalf("\n%s\nReconcile(...): unexpected error: %v", tc.reason, err)
			}

			got.requeue = !res.IsZero()
			slices.Sort(got.deleted)

			for _, w := range rec.warnings {
				if tc.want.warning != "" && strings.Contains(w, tc.want.warning) {
					got.warning = tc.want.warning
					continue
				}

				t.Errorf("\n%s\nReconcile(...): unexpected warning: %s", tc.reason, w)
			}

			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(want{}), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
