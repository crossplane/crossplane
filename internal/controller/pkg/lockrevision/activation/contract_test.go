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
	"strconv"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

func TestContract(t *testing.T) {
	pkgObj := &unstructured.Unstructured{}
	pkgObj.SetAPIVersion(plan.APIVersion)
	pkgObj.SetKind(plan.KindProvider)
	pkgObj.SetName("provider-a")
	toRev := providerRevision("provider-a-2", v1.PackageRevisionActive)
	toRev.SetGroupVersionKind(v1.ProviderRevisionGroupVersionKind)

	type args struct {
		objects   []client.Object
		fns       interceptor.Funcs
		changes   []*change
		notReady  map[string]string
		applyErrs map[string]error
	}
	type want struct {
		done    bool
		msg     string
		err     error
		applied []applied
		stored  []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NothingToContract": {
			reason: "A schema change that removes nothing has nothing to contract.",
			args: args{
				objects: liveWidgets(),
				changes: []*change{{key: plan.KeyOf(providerA2), pkg: pkgObj, toRev: toRev, fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2(), composition("comp-c"))}},
			},
			want: want{done: true, stored: []string{"v1", "v2"}},
		},
		"Contracts": {
			reason: "Contracting migrates stored objects to the storage version, then applies the new schema whole, controlled by the new revision.",
			args: args{
				objects: liveWidgets(),
				changes: []*change{{key: plan.KeyOf(providerA2), pkg: pkgObj, toRev: toRev, fromPkg: pkg(v1Only()), toPkg: pkg(v2Only())}},
			},
			want: want{
				done:    true,
				applied: []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				stored:  []string{"v2"},
			},
		},
		"WaitsForSchemas": {
			reason: "Contracting isn't done until the API server serves the contracted schemas.",
			args: args{
				objects:  liveWidgets(),
				changes:  []*change{{key: plan.KeyOf(providerA2), pkg: pkgObj, toRev: toRev, fromPkg: pkg(v1Only()), toPkg: pkg(v2Only())}},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to serve the new schema"},
			},
			want: want{
				msg:     "waiting for CustomResourceDefinition widgets.example.org to serve the new schema",
				applied: []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				stored:  []string{"v2"},
			},
		},
		"MigrateError": {
			reason: "We should return an error, and not remove versions, if we can't migrate stored objects.",
			args: args{
				objects: liveWidgets(),
				fns: interceptor.Funcs{List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
					return errBoom
				}},
				changes: []*change{{key: plan.KeyOf(providerA2), pkg: pkgObj, toRev: toRev, fromPkg: pkg(v1Only()), toPkg: pkg(v2Only())}},
			},
			want: want{
				err:    errors.Wrap(errBoom, "cannot list widgets.example.org to migrate them"),
				stored: []string{"v1", "v2"},
			},
		},
		"ApplyError": {
			reason: "We should return an error if we can't apply a contracted schema.",
			args: args{
				objects:   liveWidgets(),
				changes:   []*change{{key: plan.KeyOf(providerA2), pkg: pkgObj, toRev: toRev, fromPkg: pkg(v1Only()), toPkg: pkg(v2Only())}},
				applyErrs: map[string]error{"provider-a-2": errBoom},
			},
			want: want{
				err:     errBoom,
				applied: []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				stored:  []string{"v2"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(tc.args.fns, tc.args.objects...)
			var got []applied
			a := &MockApplier{
				Applier:   apply.New(c, ns),
				MockApply: NewMockApplyFn(&got, tc.args.applyErrs),
				MockReady: NewMockReadyFn(tc.args.notReady),
			}
			r := newReconciler(c, nil, a, nil)
			done, msg, err := r.contract(context.Background(), &activation{changes: tc.args.changes})

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.contract(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.done, done); diff != "" {
				t.Errorf("\n%s\nr.contract(...): -want done, +got done:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.msg, msg); diff != "" {
				t.Errorf("\n%s\nr.contract(...): -want message, +got message:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.applied, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.contract(...): -want applied, +got applied:\n%s", tc.reason, diff)
			}
			crd := &extv1.CustomResourceDefinition{}
			if err := server.Get(context.Background(), types.NamespacedName{Name: "widgets.example.org"}, crd); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want.stored, crd.Status.StoredVersions); diff != "" {
				t.Errorf("\n%s\nr.contract(...): -want stored versions, +got stored versions:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestMigrate(t *testing.T) {
	type args struct {
		objects []client.Object

		// paged makes the API server list one object per page.
		paged bool

		// Errors the API server returns.
		getErr, listErr, updateErr, statusErr error
	}
	type want struct {
		err       error
		rewritten []string
		stored    []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoCRD": {
			reason: "An inactive MRD has no CRD, and stores nothing to migrate.",
		},
		"AlreadyMigrated": {
			reason: "A CRD that only stores objects at its storage version has nothing to migrate.",
			args: args{
				objects: func() []client.Object {
					objs := liveWidgets()
					objs[0].(*extv1.CustomResourceDefinition).Status.StoredVersions = []string{"v2"}
					return objs
				}(),
				listErr: errBoom,
			},
			want: want{stored: []string{"v2"}},
		},
		"Migrates": {
			reason: "Migrating rewrites every stored object at the storage version, then records that only the storage version stores objects.",
			args: args{
				objects: liveWidgets(),
			},
			want: want{rewritten: []string{"cool-widget"}, stored: []string{"v2"}},
		},
		"MigratesEveryPage": {
			reason: "Migrating rewrites stored objects on every page the API server lists.",
			args: args{
				objects: append(liveWidgets(), widget("other-widget")),
				paged:   true,
			},
			want: want{rewritten: []string{"cool-widget", "other-widget"}, stored: []string{"v2"}},
		},
		"ObjectDeletedWhileMigrating": {
			reason: "An object deleted while we migrate needs no migrating.",
			args: args{
				objects:   liveWidgets(),
				updateErr: kerrors.NewNotFound(schema.GroupResource{Group: "example.org", Resource: "widgets"}, "cool-widget"),
			},
			want: want{rewritten: []string{"cool-widget"}, stored: []string{"v2"}},
		},
		"ObjectConflictWhileMigrating": {
			reason: "A conflict rewriting an object means someone else just rewrote it at the storage version, so it needs no migrating.",
			args: args{
				objects:   liveWidgets(),
				updateErr: kerrors.NewConflict(schema.GroupResource{Group: "example.org", Resource: "widgets"}, "cool-widget", errBoom),
			},
			want: want{rewritten: []string{"cool-widget"}, stored: []string{"v2"}},
		},
		"GetError": {
			reason: "We should return an error if we can't get the CRD.",
			args: args{
				objects: liveWidgets(),
				getErr:  errBoom,
			},
			want: want{
				err:    errors.Wrap(errBoom, "cannot get CustomResourceDefinition widgets.example.org"),
				stored: []string{"v1", "v2"},
			},
		},
		"ListError": {
			reason: "We should return an error if we can't list stored objects.",
			args: args{
				objects: liveWidgets(),
				listErr: errBoom,
			},
			want: want{
				err:    errors.Wrap(errBoom, "cannot list widgets.example.org to migrate them"),
				stored: []string{"v1", "v2"},
			},
		},
		"UpdateError": {
			reason: "We should return an error, and not record the migration, if we can't rewrite a stored object.",
			args: args{
				objects:   liveWidgets(),
				updateErr: errBoom,
			},
			want: want{
				err:       errors.Wrap(errBoom, "cannot migrate Widget cool-widget"),
				rewritten: []string{"cool-widget"},
				stored:    []string{"v1", "v2"},
			},
		},
		"StatusUpdateError": {
			reason: "We should return an error if we can't record the migration.",
			args: args{
				objects:   liveWidgets(),
				statusErr: errBoom,
			},
			want: want{
				err:       errors.Wrap(errBoom, "cannot update the stored versions of widgets.example.org"),
				rewritten: []string{"cool-widget"},
				stored:    []string{"v1", "v2"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var rewritten []string
			server, c := newClient(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if tc.args.getErr != nil {
						return tc.args.getErr
					}
					return c.Get(ctx, key, obj, opts...)
				},
				List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if tc.args.listErr != nil {
						return tc.args.listErr
					}
					if err := c.List(ctx, l, opts...); err != nil || !tc.args.paged {
						return err
					}
					return onePage(l, opts...)
				},
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					rewritten = append(rewritten, obj.GetName())
					if tc.args.updateErr != nil {
						return tc.args.updateErr
					}
					return c.Update(ctx, obj, opts...)
				},
				SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					if tc.args.statusErr != nil {
						return tc.args.statusErr
					}
					return c.SubResource(sub).Update(ctx, obj, opts...)
				},
			}, tc.args.objects...)
			r := newReconciler(c, nil, nil, nil)
			err := r.migrate(context.Background(), v2Only())

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.migrate(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.rewritten, rewritten); diff != "" {
				t.Errorf("\n%s\nr.migrate(...): -want rewritten objects, +got rewritten objects:\n%s", tc.reason, diff)
			}
			crds := &extv1.CustomResourceDefinitionList{}
			if err := server.List(context.Background(), crds); err != nil {
				t.Fatal(err)
			}
			var stored []string
			for _, crd := range crds.Items {
				stored = append(stored, crd.Status.StoredVersions...)
			}
			if diff := cmp.Diff(tc.want.stored, stored); diff != "" {
				t.Errorf("\n%s\nr.migrate(...): -want stored versions, +got stored versions:\n%s", tc.reason, diff)
			}
		})
	}
}

func widget(name string) *unstructured.Unstructured {
	w := &unstructured.Unstructured{}
	w.SetAPIVersion("example.org/v2")
	w.SetKind("Widget")
	w.SetNamespace("default")
	w.SetName(name)
	return w
}

// onePage trims a list the fake client returned whole to the single object
// the list options' continue token points to, the way an API server that
// returns one object per page would.
func onePage(l client.ObjectList, opts ...client.ListOption) error {
	lo := &client.ListOptions{}
	lo.ApplyOptions(opts)
	ul, ok := l.(*unstructured.UnstructuredList)
	if !ok {
		return nil
	}
	i := 0
	if lo.Continue != "" {
		var err error
		if i, err = strconv.Atoi(lo.Continue); err != nil {
			return err
		}
	}
	items := ul.Items
	ul.Items = items[i : i+1]
	ul.SetContinue("")
	if i+1 < len(items) {
		ul.SetContinue(strconv.Itoa(i + 1))
	}
	return nil
}
