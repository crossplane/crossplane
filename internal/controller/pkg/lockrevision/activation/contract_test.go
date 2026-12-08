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
	"maps"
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

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// widgetPages serves the widgets a CRD stores two at a time, as an API server
// does when asked for a page. Continuing from "stale" or "stale-at-2" fails
// because the continue token expired. For "stale-at-2" the API server says to
// continue from "2" instead. It records the widgets it's asked to update.
func widgetPages(updated *[]string, listErr, updateErr error) interceptor.Funcs {
	widget := func(name string) unstructured.Unstructured {
		u := unstructured.Unstructured{}
		u.SetAPIVersion("example.org/v2")
		u.SetKind("Widget")
		u.SetName(name)
		return u
	}
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			l, ok := list.(*unstructured.UnstructuredList)
			if !ok || l.GetKind() != "WidgetList" {
				return c.List(ctx, list, opts...)
			}
			if listErr != nil {
				return listErr
			}
			o := &client.ListOptions{}
			o.ApplyOptions(opts)
			switch o.Continue {
			case "":
				l.Items = []unstructured.Unstructured{widget("w1"), widget("w2")}
				l.SetContinue("2")
			case "2":
				l.Items = []unstructured.Unstructured{widget("w3")}
			case "stale":
				return kerrors.NewResourceExpired("continue token expired")
			case "stale-at-2":
				err := kerrors.NewResourceExpired("continue token expired")
				err.ErrStatus.Continue = "2"
				return err
			}
			return nil
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			if obj.GetObjectKind().GroupVersionKind().Kind != "Widget" {
				return c.Update(ctx, obj, opts...)
			}
			*updated = append(*updated, obj.GetName())
			return updateErr
		},
	}
}

func TestMigrate(t *testing.T) {
	// all migrates every page, and one migrates a page at a time.
	all := func() bool { return true }
	one := func() bool { return false }
	stores := func(stored ...string) *extv1.CustomResourceDefinition {
		return crdObject(widgetsV1AndV2(), stored...)
	}

	type args struct {
		objects   []client.Object
		from      string
		more      func() bool
		listErr   error
		updateErr error
	}
	type want struct {
		next    string
		done    bool
		err     error
		updated []string
		stored  []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoCRD": {
			reason: "An inactive MRD has no CRD, so nothing to migrate.",
			args:   args{more: all},
			want:   want{done: true},
		},
		"AlreadyMigrated": {
			reason: "A CRD that only stores objects at its storage version needs no migration.",
			args:   args{objects: []client.Object{stores("v2")}, more: all},
			want:   want{done: true, stored: []string{"v2"}},
		},
		"MigratesEveryPage": {
			reason: "Migrating rewrites every stored object, then records that the CRD only stores objects at its storage version.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, more: all},
			want:   want{done: true, updated: []string{"w1", "w2", "w3"}, stored: []string{"v2"}},
		},
		"StopsAfterPages": {
			reason: "Migrating migrates at least one page, then stops once it's told to migrate no more, and says where to continue.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, more: one},
			want:   want{next: "2", updated: []string{"w1", "w2"}, stored: []string{"v1", "v2"}},
		},
		"Continues": {
			reason: "Migrating continues where it left off.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, from: "2", more: one},
			want:   want{done: true, updated: []string{"w3"}, stored: []string{"v2"}},
		},
		"ExpiredContinueCarriesOn": {
			reason: "Migrating carries on from where the API server says to when it no longer accepts a continue token, so a migration that outlives the API server's list snapshot still finishes.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, from: "stale-at-2", more: one},
			want:   want{done: true, updated: []string{"w3"}, stored: []string{"v2"}},
		},
		"ExpiredContinueStartsAgain": {
			reason: "A continue token the API server no longer accepts, without one to carry on from, makes migrating start again from the first page.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, from: "stale", more: one},
			want:   want{next: "2", updated: []string{"w1", "w2"}, stored: []string{"v1", "v2"}},
		},
		"ConflictIsMigrated": {
			reason: "An object someone else rewrites as we do is stored at the storage version.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, more: all, updateErr: kerrors.NewConflict(schema.GroupResource{Resource: "widgets"}, "w", errBoom)},
			want:   want{done: true, updated: []string{"w1", "w2", "w3"}, stored: []string{"v2"}},
		},
		"ListError": {
			reason: "We should return an error if we can't list stored objects, and where to continue from.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, from: "2", more: all, listErr: errBoom},
			want:   want{next: "2", err: cmpopts.AnyError, stored: []string{"v1", "v2"}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't rewrite a stored object.",
			args:   args{objects: []client.Object{stores("v1", "v2")}, more: all, updateErr: errBoom},
			want:   want{err: cmpopts.AnyError, updated: []string{"w1"}, stored: []string{"v1", "v2"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var updated []string
			server := newServer(tc.args.objects...)
			c := interceptor.NewClient(server, widgetPages(&updated, tc.args.listErr, tc.args.updateErr))

			next, done, err := Migrate(context.Background(), c, "widgets.example.org", tc.args.from, tc.args.more)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nMigrate(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.next, next); diff != "" {
				t.Errorf("\n%s\nMigrate(...): -want continue, +got continue:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.done, done); diff != "" {
				t.Errorf("\n%s\nMigrate(...): -want done, +got done:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.updated, updated, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nMigrate(...): -want updated, +got updated:\n%s", tc.reason, diff)
			}
			var stored []string
			crd := &extv1.CustomResourceDefinition{}
			if err := server.Get(context.Background(), types.NamespacedName{Name: "widgets.example.org"}, crd); err == nil {
				stored = crd.Status.StoredVersions
			}
			if diff := cmp.Diff(tc.want.stored, stored, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nMigrate(...): -want stored versions, +got stored versions:\n%s", tc.reason, diff)
			}
		})
	}
}

// storesGadgets serves the supplied number of gadgets.
func storesGadgets(n int) interceptor.Funcs {
	return interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			l, ok := list.(*unstructured.UnstructuredList)
			if !ok || l.GetKind() != "GadgetList" {
				return c.List(ctx, list, opts...)
			}
			for range n {
				u := unstructured.Unstructured{}
				u.SetAPIVersion("example.org/v1")
				u.SetKind("Gadget")
				l.Items = append(l.Items, u)
			}
			return nil
		},
	}
}

func TestContract(t *testing.T) {
	// all migrates every page, and one migrates a page at a time.
	all := func() bool { return true }
	one := func() bool { return false }
	// The live CRD keeps v1, which provider a's new package removes.
	live := func() client.Object {
		return crdObject(owned(crd("widgets.example.org", version("v2", true, "a"), version("v1", false, "a", "b")), providerA2, providerA2), "v1", "v2")
	}
	changes := func() []Change {
		return []Change{{
			HandOff:  handOff(providerA2, &providerA1),
			Locked:   providerA2,
			Package:  pkgObject(providerA2),
			Revision: revision(providerA2, "Active"),
		}}
	}
	// The gadgets API, controlled by the supplied revision and owned by the
	// supplied package.
	gadgets := func(rev, pkg v1alpha1.LockedPackage) client.Object {
		u := crd("gadgets.example.org", version("v1", true, "a"))
		_ = unstructured.SetNestedField(u.Object, "GadgetList", "spec", "names", "listKind")
		return crdObject(owned(u, rev, pkg))
	}
	removedGadgets := map[string]bool{"gadgets.example.org": true}

	type args struct {
		objects  []client.Object
		packages map[plan.Key]*content.Package
		m        *v1alpha1.Migration
		more     func() bool
		notReady map[string]string
		removed  map[string]bool
		gadgets  int
	}
	type want struct {
		m        *v1alpha1.Migration
		waiting  []string
		err      error
		versions []string
		fields   []string
		gadgets  string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Contracts": {
			reason: "Contracting migrates stored objects to the storage version, then applies the new schema whole, removing the versions and fields it doesn't define.",
			args: args{
				objects:  []client.Object{live()},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}},
		},
		"MidMigration": {
			reason: "Contracting says where migrating stored objects got to, and doesn't remove anything until it's done.",
			args: args{
				objects:  []client.Object{live()},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     one,
			},
			want: want{
				m:        &v1alpha1.Migration{API: "widgets.example.org", Continue: "2"},
				waiting:  []string{"migrating the objects widgets.example.org stores to its storage version"},
				versions: []string{"v2", "v1"},
				fields:   []string{"a"},
			},
		},
		"ContinuesMigration": {
			reason: "Contracting continues migrating from where it left off.",
			args: args{
				objects:  []client.Object{live()},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				m:        &v1alpha1.Migration{API: "widgets.example.org", Continue: "2"},
				more:     one,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}},
		},
		"NothingToContract": {
			reason: "A live schema the new one defines whole has nothing to contract.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v1", "v2")},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}},
		},
		"RemovesDroppedAPI": {
			reason: "Contracting deletes an API the package no longer installs if it stores no objects.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v2"), gadgets(providerA1, providerA1)},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
				removed:  removedGadgets,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}},
		},
		"KeepsDroppedAPIThatStoresObjects": {
			reason: "Contracting keeps an API the package no longer installs while it stores objects, and gives the new revision control of it so deleting the package waits for it.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v2"), gadgets(providerA1, providerA1)},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
				removed:  removedGadgets,
				gadgets:  1,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}, gadgets: providerA2.Revision},
		},
		"KeepsAnotherPackagesAPI": {
			reason: "Contracting leaves an API another package owns.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v2"), gadgets(providerB1, providerB1)},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
				removed:  removedGadgets,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}, gadgets: providerB1.Revision},
		},
		"KeepsAPIPlanningDidntRemove": {
			reason: "Contracting leaves an API the package owns but doesn't install if planning didn't record removing it, for example a CRD the previous package manager installed that an MRD of the same name now defines.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v2"), gadgets(providerA1, providerA1)},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
			},
			want: want{versions: []string{"v2"}, fields: []string{"a"}, gadgets: providerA1.Revision},
		},
		"WaitsForSchema": {
			reason: "Contracting says what the API server doesn't serve yet.",
			args: args{
				objects:  []client.Object{crdObject(owned(widgetsV2(), providerA2, providerA2), "v2")},
				packages: map[plan.Key]*content.Package{plan.KeyOf(providerA2): pkg(widgetsV2())},
				more:     all,
				notReady: map[string]string{"widgets.example.org": "waiting for widgets"},
			},
			want: want{waiting: []string{"waiting for widgets"}, versions: []string{"v2"}, fields: []string{"a"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var updated []string
			server := newServer(tc.args.objects...)
			c := interceptor.NewClient(interceptor.NewClient(server, widgetPages(&updated, nil, nil)), storesGadgets(tc.args.gadgets))
			a := newFakeApplier(server)
			a.ready = map[string]string{}
			maps.Copy(a.ready, tc.args.notReady)

			m, waiting, err := Contract(context.Background(), c, a, changes(), tc.args.packages, tc.args.removed, tc.args.m, tc.args.more)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nContract(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.m, m); diff != "" {
				t.Errorf("\n%s\nContract(...): -want migration, +got migration:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.waiting, waiting, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nContract(...): -want waiting, +got waiting:\n%s", tc.reason, diff)
			}
			w := observe(t, server, nil)
			if diff := cmp.Diff(tc.want.versions, w.Versions["widgets.example.org"]); diff != "" {
				t.Errorf("\n%s\nContract(...): -want versions, +got versions:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.fields, w.Fields["widgets.example.org"]); diff != "" {
				t.Errorf("\n%s\nContract(...): -want fields, +got fields:\n%s", tc.reason, diff)
			}
			// We say who controls the gadgets API, if it exists.
			gadgets := ""
			if _, ok := w.Versions["gadgets.example.org"]; ok {
				gadgets = "uncontrolled"
				if ctrl, ok := w.Controllers["CustomResourceDefinition/gadgets.example.org"]; ok {
					gadgets = ctrl
				}
			}
			if diff := cmp.Diff(tc.want.gadgets, gadgets); diff != "" {
				t.Errorf("\n%s\nContract(...): -want gadgets controller, +got gadgets controller:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRemovedAPIs(t *testing.T) {
	withAPIs := func(l v1alpha1.LockedPackage, apis ...string) v1alpha1.LockedPackage {
		l.APIs = apis
		return l
	}
	changesA := withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a"})

	type args struct {
		all []v1alpha1.LockRevision
		lr  *v1alpha1.LockRevision
	}

	cases := map[string]struct {
		reason string
		args   args
		want   map[string]bool
	}{
		"Removed": {
			reason: "An API a changed package defined in the base LockRevision that no package defines now is removed.",
			args: args{
				all: []v1alpha1.LockRevision{*committed("lock-1", 1, withAPIs(providerA1, "gadgets.example.org", "widgets.example.org"))},
				lr:  lockRevision("lock-2", 2, withBase("lock-1"), withPackages(withAPIs(providerA2, "widgets.example.org")), changesA),
			},
			want: map[string]bool{"gadgets.example.org": true},
		},
		"MovedToAnotherPackage": {
			reason: "An API another package now defines isn't removed.",
			args: args{
				all: []v1alpha1.LockRevision{*committed("lock-1", 1, withAPIs(providerA1, "gadgets.example.org"))},
				lr:  lockRevision("lock-2", 2, withBase("lock-1"), withPackages(withAPIs(providerA2), withAPIs(providerB1, "gadgets.example.org")), changesA),
			},
			want: map[string]bool{},
		},
		"UnchangedPackage": {
			reason: "An unchanged package removes nothing.",
			args: args{
				all: []v1alpha1.LockRevision{*committed("lock-1", 1, withAPIs(providerA1, "gadgets.example.org"))},
				lr:  lockRevision("lock-2", 2, withBase("lock-1"), withPackages(withAPIs(providerA1))),
			},
			want: map[string]bool{},
		},
		"BaseGone": {
			reason: "Without its base LockRevision we can't tell what a LockRevision removes, so it removes nothing.",
			args: args{
				lr: lockRevision("lock-2", 2, withBase("lock-1"), withPackages(withAPIs(providerA2)), changesA),
			},
			want: map[string]bool{},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := RemovedAPIs(tc.args.all, tc.args.lr)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nRemovedAPIs(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
