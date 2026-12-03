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

package manager

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

const namespace = "crossplane-system"

// crd returns a CRD whose spec has the supplied properties.
func crd(name string, props map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"group": "nop.crossplane.io",
			"scope": "Cluster",
			"names": map[string]any{"kind": "NopResource", "plural": "nopresources"},
			"versions": []any{map[string]any{
				"name": "v1alpha1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"spec": map[string]any{"type": "object", "properties": props}},
				}},
			}},
		},
	}}
}

// xrd returns an XRD that defines XWidgets.
func xrd() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v2",
		"kind":       "CompositeResourceDefinition",
		"metadata":   map[string]any{"name": "xwidgets.example.org"},
		"spec": map[string]any{
			"group": "example.org",
			"names": map[string]any{"kind": "XWidget", "plural": "xwidgets"},
			"versions": []any{map[string]any{
				"name": "v1alpha1", "served": true, "referenceable": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"spec": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}}},
				}},
			}},
		},
	}}
}

func object(apiVersion, kind, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
	}}
}

// byKind returns a get function that gets objects of each kind with the
// supplied function, and finds no object of any other kind.
func byKind(fns map[string]test.MockGetFn) test.MockGetFn {
	return func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
		if fn, ok := fns[obj.GetObjectKind().GroupVersionKind().Kind]; ok {
			return fn(ctx, key, obj)
		}
		return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
}

// mrd returns an MRD whose spec has the supplied properties.
func mrd(name string, props map[string]any) *unstructured.Unstructured {
	u := crd(name, props)
	u.SetAPIVersion("apiextensions.crossplane.io/v1alpha1")
	u.SetKind("ManagedResourceDefinition")
	return u
}

// withState returns an MRD with the supplied state.
func withState(u *unstructured.Unstructured, state string) *unstructured.Unstructured {
	_ = unstructured.SetNestedField(u.Object, state, "spec", "state")
	return u
}

// withKept returns a copy of a CRD that also serves v1alpha0, a version an
// earlier LockRevision didn't contract.
func withKept(u *unstructured.Unstructured) *unstructured.Unstructured {
	out := u.DeepCopy()
	vs, _, _ := unstructured.NestedSlice(out.Object, "spec", "versions")
	vs = append(vs, map[string]any{"name": "v1alpha0", "served": true, "storage": false})
	_ = unstructured.SetNestedSlice(out.Object, vs, "spec", "versions")
	return out
}

// serves returns true if a CRD serves the supplied version.
func serves(u *unstructured.Unstructured, version string) bool {
	vs, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	for _, v := range vs {
		if name, _, _ := unstructured.NestedString(v.(map[string]any), "name"); name == version {
			return true
		}
	}
	return false
}

// A dryRunner records what it dry-runs. It fails to dry-run objects of the
// supplied kind, and, like the API server, schemas that don't serve the
// version objects are stored at, and MRDs that would become inactive.
type dryRunner struct {
	fail   string
	stored string
	active bool
	runs   []string
}

func (d *dryRunner) DryRun(_ context.Context, o *unstructured.Unstructured) error {
	d.runs = append(d.runs, o.GetKind()+"/"+o.GetName())
	if o.GetKind() == d.fail || d.stored != "" && !serves(o, d.stored) || d.active && o.GetKind() == "ManagedResourceDefinition" && !apply.IsActiveMRD(o) {
		return errBoom
	}
	return nil
}

// A fetcher fails to fetch every package with the supplied error.
type fetcher struct{ err error }

func (f fetcher) Fetch(_ context.Context, _ string, _ ...string) (*content.Package, error) {
	return nil, f.err
}

func (f fetcher) Versions(_ context.Context, _ string, _ ...string) ([]string, error) {
	return nil, f.err
}

func TestRegistryGet(t *testing.T) {
	cases := map[string]struct {
		reason    string
		err       error
		notServed bool
	}{
		"NotServed": {
			reason:    "A registry that says a package doesn't exist doesn't serve it.",
			err:       errors.Wrap(&transport.Error{StatusCode: http.StatusNotFound}, "cannot fetch package"),
			notServed: true,
		},
		"Forbidden": {
			reason: "A registry that won't let us fetch a package may serve it.",
			err:    errors.Wrap(&transport.Error{StatusCode: http.StatusForbidden}, "cannot fetch package"),
		},
		"OtherError": {
			reason: "Any other error says nothing about whether the registry serves a package.",
			err:    errBoom,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := NewRegistry(fetcher{err: tc.err}).Get(t.Context(), "xpkg.example.org/provider-nop@sha256:abc")
			if diff := cmp.Diff(tc.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nGet(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.notServed, errors.Is(err, plan.ErrNotServed)); diff != "" {
				t.Errorf("\n%s\nerrors.Is(Get(...), plan.ErrNotServed): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestValidatorValidate(t *testing.T) {
	s := runtime.NewScheme()
	if err := extv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	type params struct {
		client *test.MockClient
		fail   string
		stored string
		active bool
	}
	type args struct {
		k        plan.Key
		from, to *plan.Contents
	}
	type want struct {
		sc   []v1alpha1.SchemaChange
		err  error
		runs []string
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}
	crdName := "nopresources.nop.crossplane.io"
	str := map[string]any{"type": "string"}
	contents := func(objs ...*unstructured.Unstructured) *plan.Contents {
		return &plan.Contents{Objects: objs}
	}
	notFound := test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, ""))
	// getXWidgets gets the CRD an XRD generated. The XRD isn't installed.
	getXWidgets := byKind(map[string]test.MockGetFn{"CustomResourceDefinition": test.NewMockGetFn(nil, func(o client.Object) error {
		o.SetName("xwidgets.example.org")
		o.SetResourceVersion("1")
		return nil
	})})
	// getLive gets the supplied installed CRD.
	getLive := func(u *unstructured.Unstructured) test.MockGetFn {
		return test.NewMockGetFn(nil, func(o client.Object) error {
			if uo, ok := o.(*unstructured.Unstructured); ok {
				uo.Object = u.DeepCopy().Object
				return nil
			}
			return runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, o)
		})
	}
	// getXWidgetsKept gets the CRD an XRD generated, which serves a version
	// an earlier LockRevision didn't contract.
	getXWidgetsKept := byKind(map[string]test.MockGetFn{"CustomResourceDefinition": test.NewMockGetFn(nil, func(o client.Object) error {
		u := withKept(&unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}})
		u.SetName("xwidgets.example.org")
		u.SetResourceVersion("1")
		o.(*unstructured.Unstructured).Object = u.Object
		return nil
	})})
	// keepsV1alpha0 rejects a dry-run update of a CRD that doesn't serve
	// v1alpha0, as the API server would if objects were stored at it.
	keepsV1alpha0 := func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
		if !serves(obj.(*unstructured.Unstructured), "v1alpha0") {
			return errBoom
		}
		return nil
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"NewPackage": {
			reason: "A new package's schemas are dry-run as each stage of activation applies them, and reported as new APIs. Every other object it installs is dry-run as activation will apply it.",
			args: args{
				k:  nopKey,
				to: contents(crd(crdName, map[string]any{"a": str}), object("admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", "provider-nop")),
			},
			want: want{
				sc: []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIAdded, API: crdName}},
				runs: []string{
					"CustomResourceDefinition/" + crdName,
					"CustomResourceDefinition/" + crdName,
					"ValidatingWebhookConfiguration/crossplane-provider-provider-nop",
				},
			},
		},
		"RemovesField": {
			reason: "A package that removes a field from a schema reports the removal.",
			args: args{
				k:    nopKey,
				from: contents(crd(crdName, map[string]any{"a": str, "old": str})),
				to:   contents(crd(crdName, map[string]any{"a": str})),
			},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: crdName, Version: "v1alpha1", Field: "spec.old"}},
				runs: []string{"CustomResourceDefinition/" + crdName, "CustomResourceDefinition/" + crdName},
			},
		},
		"Replacement": {
			reason: "A package that replaces another is compared with the package it replaces, which defined the same APIs.",
			args: args{
				k:    plan.Key{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop"},
				from: contents(crd(crdName, map[string]any{"a": str, "old": str})),
				to:   contents(crd(crdName, map[string]any{"a": str})),
			},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: crdName, Version: "v1alpha1", Field: "spec.old"}},
				runs: []string{"CustomResourceDefinition/" + crdName, "CustomResourceDefinition/" + crdName},
			},
		},
		"InstalledVersionUnavailable": {
			reason: "A package that changes from a version the registry no longer serves is compared with the schemas the API server serves.",
			params: params{client: &test.MockClient{MockGet: getLive(crd(crdName, map[string]any{"a": str, "old": str}))}},
			args: args{
				k:  nopKey,
				to: contents(crd(crdName, map[string]any{"a": str})),
			},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldRemoved, API: crdName, Version: "v1alpha1", Field: "spec.old"}},
				runs: []string{"CustomResourceDefinition/" + crdName, "CustomResourceDefinition/" + crdName},
			},
		},
		"StagesFromLiveSchema": {
			reason: "Activation stages each schema from the one the API server serves, which may keep a version an earlier LockRevision didn't contract. Each stage keeps that version, so the API server accepts it. The change reported is from the package the change is from.",
			params: params{client: &test.MockClient{MockGet: getLive(withKept(crd(crdName, map[string]any{"a": str})))}, stored: "v1alpha0"},
			args: args{
				k:    nopKey,
				from: contents(crd(crdName, map[string]any{"a": str})),
				to:   contents(crd(crdName, map[string]any{"a": str, "b": str})),
			},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldAdded, API: crdName, Version: "v1alpha1", Field: "spec.b"}},
				runs: []string{"CustomResourceDefinition/" + crdName, "CustomResourceDefinition/" + crdName},
			},
		},
		"KeepsActiveMRDState": {
			reason: "Each stage keeps an MRD the activation policy controller activated active, as activation applies it, so the API server doesn't reject it for becoming inactive.",
			params: params{
				client: &test.MockClient{MockGet: byKind(map[string]test.MockGetFn{"ManagedResourceDefinition": getLive(withState(mrd(crdName, map[string]any{"a": str}), "Active"))})},
				active: true,
			},
			args: args{
				k:    nopKey,
				from: contents(mrd(crdName, map[string]any{"a": str})),
				to:   contents(mrd(crdName, map[string]any{"a": str, "b": str})),
			},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaFieldAdded, API: crdName, Version: "v1alpha1", Field: "spec.b"}},
				runs: []string{"ManagedResourceDefinition/" + crdName, "ManagedResourceDefinition/" + crdName, "CustomResourceDefinition/" + crdName},
			},
		},
		"SchemaRejected": {
			reason: "We should return an error if the API server would reject a schema.",
			params: params{fail: "CustomResourceDefinition"},
			args:   args{k: nopKey, to: contents(crd(crdName, map[string]any{"a": str}))},
			want: want{
				err:  cmpopts.AnyError,
				runs: []string{"CustomResourceDefinition/" + crdName},
			},
		},
		"CompositionRejected": {
			reason: "We should return an error if the API server would reject a Composition, which activation applies once it can no longer abort.",
			params: params{fail: "Composition"},
			args:   args{k: platformKey, to: contents(object("apiextensions.crossplane.io/v1", "Composition", "widgets"))},
			want: want{
				err:  cmpopts.AnyError,
				runs: []string{"Composition/widgets"},
			},
		},
		"GeneratedCRD": {
			reason: "The CRD an XRD generates is dry-run too, as a create when it doesn't exist.",
			params: params{client: &test.MockClient{MockGet: notFound}},
			args:   args{k: platformKey, to: contents(xrd())},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIAdded, API: "xwidgets.example.org"}},
				runs: []string{"CompositeResourceDefinition/xwidgets.example.org", "CompositeResourceDefinition/xwidgets.example.org", "CustomResourceDefinition/xwidgets.example.org"},
			},
		},
		"GeneratedCRDExists": {
			reason: "The CRD an XRD generates is dry-run as an update when it exists, so the API server checks the change against what's stored.",
			params: params{client: &test.MockClient{MockGet: getXWidgets, MockUpdate: test.NewMockUpdateFn(nil)}},
			args:   args{k: platformKey, to: contents(xrd())},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIAdded, API: "xwidgets.example.org"}},
				runs: []string{"CompositeResourceDefinition/xwidgets.example.org", "CompositeResourceDefinition/xwidgets.example.org"},
			},
		},
		"GeneratedCRDKeepsLiveVersions": {
			reason: "The CRD an XRD generates is promoted from the live CRD, so it keeps a version an earlier LockRevision didn't contract, and the API server accepts it.",
			params: params{client: &test.MockClient{MockGet: getXWidgetsKept, MockUpdate: keepsV1alpha0}},
			args:   args{k: platformKey, to: contents(xrd())},
			want: want{
				sc:   []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIAdded, API: "xwidgets.example.org"}},
				runs: []string{"CompositeResourceDefinition/xwidgets.example.org", "CompositeResourceDefinition/xwidgets.example.org"},
			},
		},
		"GeneratedCRDRejected": {
			reason: "We should return an error if the API server would reject the CRD an XRD generates.",
			params: params{client: &test.MockClient{MockGet: getXWidgets, MockUpdate: test.NewMockUpdateFn(errBoom)}},
			args:   args{k: platformKey, to: contents(xrd())},
			want: want{
				err:  cmpopts.AnyError,
				runs: []string{"CompositeResourceDefinition/xwidgets.example.org", "CompositeResourceDefinition/xwidgets.example.org"},
			},
		},
		"GetGeneratedCRDError": {
			reason: "We should return an error if we can't tell whether the CRD an XRD generates exists.",
			params: params{client: &test.MockClient{MockGet: byKind(map[string]test.MockGetFn{"CustomResourceDefinition": test.NewMockGetFn(errBoom)})}},
			args:   args{k: platformKey, to: contents(xrd())},
			want: want{
				err:  cmpopts.AnyError,
				runs: []string{"CompositeResourceDefinition/xwidgets.example.org", "CompositeResourceDefinition/xwidgets.example.org"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := tc.params.client
			if c == nil {
				c = &test.MockClient{MockGet: notFound}
			}
			c.MockScheme = func() *runtime.Scheme { return s }
			d := &dryRunner{fail: tc.params.fail, stored: tc.params.stored, active: tc.params.active}
			got, err := NewValidator(c, d, namespace).Validate(t.Context(), tc.args.k, tc.args.from, tc.args.to)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nValidate(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.sc, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nValidate(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.runs, d.runs, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nValidate(...): -want dry runs, +got dry runs:\n%s", tc.reason, diff)
			}
		})
	}
}
