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
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

func TestSettingsOf(t *testing.T) {
	type args struct {
		p v1.Package
	}
	type want struct {
		s plan.Settings
	}

	all := func(p v1.Package) {
		withPullSecrets("b", "a")(p)
		withPullPolicy(corev1.PullAlways)(p)
		p.GetPackageSpec().IgnoreCrossplaneConstraints = new(true)
		p.GetPackageSpec().SkipDependencyResolution = new(true)
		p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
		p.GetPackageSpec().CommonAnnotations = map[string]string{"note": "b"}
	}
	allSettings := plan.Settings{
		PullSecrets: []string{"b", "a"}, PullPolicy: "Always", IgnoreCrossplaneConstraints: true, SkipDependencyResolution: true,
		CommonLabels: map[string]string{"team": "a"}, CommonAnnotations: map[string]string{"note": "b"},
	}
	withRuntime := func(s plan.Settings, rc string) plan.Settings {
		s.RuntimeConfig = rc
		return s
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ProviderDefaults": {
			reason: "A provider without settings has the defaults the API server would set, including the default runtime config.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0")},
			want:   want{s: runtimeDefaults},
		},
		"Provider": {
			reason: "A provider's settings are copied from its spec.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", all, withRuntimeConfig("custom"))},
			want:   want{s: withRuntime(allSettings, "custom")},
		},
		"ProviderUnnamedRuntimeConfig": {
			reason: "A runtime config reference without a name means the default runtime config.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", withRuntimeConfig(""))},
			want:   want{s: runtimeDefaults},
		},
		"Configuration": {
			reason: "A configuration has no runtime config.",
			args:   args{p: configuration("platform", platform+":v1.0.0", all)},
			want:   want{s: allSettings},
		},
		"Function": {
			reason: "A function has a runtime config.",
			args:   args{p: function("function-dummy", dummy+":v0.4.0", withRuntimeConfig("custom"))},
			want:   want{s: plan.Settings{PullPolicy: "IfNotPresent", RuntimeConfig: "custom"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := SettingsOf(tc.args.p)
			if diff := cmp.Diff(tc.want.s, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nSettingsOf(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRevisionSettingsOf(t *testing.T) {
	type args struct {
		r v1.PackageRevision
	}
	type want struct {
		s plan.Settings
	}

	all := func(r v1.PackageRevision) {
		s := r.GetPackageRevisionSpec()
		s.PackagePullSecrets = []corev1.LocalObjectReference{{Name: "b"}, {Name: "a"}}
		s.PackagePullPolicy = new(corev1.PullAlways)
		s.IgnoreCrossplaneConstraints = new(true)
		s.SkipDependencyResolution = new(true)
		s.CommonLabels = map[string]string{"team": "a"}
		s.CommonAnnotations = map[string]string{"note": "b"}
	}
	allSettings := plan.Settings{
		PullSecrets: []string{"b", "a"}, PullPolicy: "Always", IgnoreCrossplaneConstraints: true, SkipDependencyResolution: true,
		CommonLabels: map[string]string{"team": "a"}, CommonAnnotations: map[string]string{"note": "b"},
	}
	nopPkg := provider("provider-nop", nop+":v0.4.0")
	platformPkg := configuration("platform", platform+":v1.0.0")
	dummyPkg := function("function-dummy", dummy+":v0.4.0")

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ProviderDefaults": {
			reason: "A provider revision without settings has the defaults the API server would set, including the default runtime config.",
			args:   args{r: providerRevision(nopPkg, rNop040, nop+":v0.4.0", 1)},
			want:   want{s: runtimeDefaults},
		},
		"Provider": {
			reason: "A provider revision's settings are copied from its spec.",
			args:   args{r: providerRevision(nopPkg, rNop040, nop+":v0.4.0", 1, all, withRevRuntimeConfig("custom"))},
			want: want{s: func() plan.Settings {
				s := allSettings
				s.RuntimeConfig = "custom"
				return s
			}()},
		},
		"ProviderUnnamedRuntimeConfig": {
			reason: "A runtime config reference without a name means the default runtime config.",
			args:   args{r: providerRevision(nopPkg, rNop040, nop+":v0.4.0", 1, withRevRuntimeConfig(""))},
			want:   want{s: runtimeDefaults},
		},
		"Configuration": {
			reason: "A configuration revision has no runtime config.",
			args:   args{r: configurationRevision(platformPkg, rPlatform100, platform+":v1.0.0", 1, all)},
			want:   want{s: allSettings},
		},
		"Function": {
			reason: "A function revision has a runtime config.",
			args:   args{r: functionRevision(dummyPkg, rDummy, dummy+":v0.4.0", 1)},
			want:   want{s: runtimeDefaults},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := RevisionSettingsOf(tc.args.r)
			if diff := cmp.Diff(tc.want.s, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nRevisionSettingsOf(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPlanPackage(t *testing.T) {
	type args struct {
		p       v1.Package
		refresh bool
	}
	type want struct {
		p plan.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"UserInstalled": {
			reason: "A package without the installed-by label was installed by a user.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0"), refresh: true},
			want: want{p: plan.Package{
				Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults,
			}},
		},
		"PackageManagerInstalled": {
			reason: "A package with the installed-by label was installed by the package manager.",
			args:   args{p: configuration("platform", platform+":v1.0.0", installedByPM(platform+":v1.0.0"))},
			want: want{p: plan.Package{
				Kind: plan.KindConfiguration, Name: "platform", Ref: platform + ":v1.0.0", InstalledBy: v1alpha1.InstalledByPackageManager, Settings: configDefaults,
			}},
		},
		"Manual": {
			reason: "A package with a manual activation policy needs approval, and its approved breaking changes are read from its annotation.",
			args: args{p: provider("provider-nop", nop+":v0.4.0",
				withPkgAnnotations(map[string]string{v1alpha1.AnnotationApproveBreakingChanges: "v0.4.0"}),
				func(p v1.Package) { p.GetPackageSpec().RevisionActivationPolicy = new(v1.ManualActivation) })},
			want: want{p: plan.Package{
				Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults,
				Manual: true, ApproveBreakingChanges: "v0.4.0",
			}},
		},
		"Refresh": {
			reason: "A package that pulls Always is refreshed when it's due.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", withPullPolicy(corev1.PullAlways)), refresh: true},
			want: want{p: plan.Package{
				Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeAlways, Refresh: true,
			}},
		},
		"NotDue": {
			reason: "A package that pulls Always isn't refreshed when it's not due.",
			args:   args{p: provider("provider-nop", nop+":v0.4.0", withPullPolicy(corev1.PullAlways)), refresh: false},
			want: want{p: plan.Package{
				Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeAlways,
			}},
		},
		"Paused": {
			reason: "A paused package is frozen.",
			args:   args{p: function("function-dummy", dummy+":v0.4.0", paused())},
			want: want{p: plan.Package{
				Kind: plan.KindFunction, Name: "function-dummy", Ref: dummy + ":v0.4.0", InstalledBy: v1alpha1.InstalledByUser, Settings: runtimeDefaults, Frozen: true,
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := planPackage(tc.args.p, tc.args.refresh)
			if diff := cmp.Diff(tc.want.p, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nplanPackage(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSecretsBySource(t *testing.T) {
	type args struct {
		pkgs []v1.Package
	}
	type want struct {
		secrets map[string][]string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"BySource": {
			reason: "Each source's pull secrets are those of every package from it, without duplicates, in order.",
			args: args{pkgs: []v1.Package{
				provider("provider-nop", nop+":v0.4.0", withPullSecrets("a", "b")),
				provider(ccNop, nop+":v0.3.0", withPullSecrets("b", "c")),
				configuration("platform", platform+":v1.0.0", withPullSecrets("d")),
				function("function-dummy", dummy+":v0.4.0"),
			}},
			want: want{secrets: map[string][]string{
				nop:      {"a", "b", "c"},
				platform: {"d"},
			}},
		},
		"InvalidRef": {
			reason: "A package with no valid source has no pull secrets.",
			args: args{pkgs: []v1.Package{
				function("function-dummy", "", withPullSecrets("a")),
				provider("provider-nop", "not a ref", withPullSecrets("a")),
			}},
			want: want{secrets: map[string][]string{}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := secretsBySource(tc.args.pkgs)
			if diff := cmp.Diff(tc.want.secrets, got); diff != "" {
				t.Errorf("\n%s\nsecretsBySource(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// fetchingWith returns a fetcher that serves the supplied package at the
// supplied reference, and only with the supplied pull secrets.
func fetchingWith(ref string, secrets []string, p *content.Package) *MockFetcher {
	return &MockFetcher{
		MockFetch: func(_ context.Context, got string, s ...string) (*content.Package, error) {
			if got != ref {
				return nil, errors.Errorf("%s: not found", got)
			}
			if !cmp.Equal(secrets, s, cmpopts.EquateEmpty()) {
				return nil, errors.Errorf("%s: wrong pull secrets %v", got, s)
			}
			return p, nil
		},
		MockVersions: func(_ context.Context, source string, s ...string) ([]string, error) {
			if !cmp.Equal(secrets, s, cmpopts.EquateEmpty()) {
				return nil, errors.Errorf("%s: wrong pull secrets %v", source, s)
			}
			return []string{"v0.3.0", "v0.4.0"}, nil
		},
	}
}

func TestRegistryGet(t *testing.T) {
	type params struct {
		fetcher Fetcher
		secrets map[string][]string
	}
	type args struct {
		ref string
	}
	type want struct {
		c   plan.Contents
		err error
	}

	nopMeta := &pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
		Crossplane: &pkgmetav1.CrossplaneConstraints{Version: ">=v2.0.0"},
		DependsOn:  []pkgmetav1.Dependency{{Function: new(dummy), Version: "v0.4.0"}},
	}}}
	_, _, errInvalidRef := plan.ParseRef("not a ref")
	crd := &unstructured.Unstructured{}
	crd.SetAPIVersion("apiextensions.k8s.io/v1")
	crd.SetKind("CustomResourceDefinition")
	crd.SetName("nopresources.nop.crossplane.io")

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Get": {
			reason: "A package is fetched with its source's pull secrets, and its contents returned.",
			params: params{
				fetcher: fetchingWith(nop+":v0.4.0", []string{"secret"}, &content.Package{Digest: dNop040, Meta: nopMeta, Objects: []*unstructured.Unstructured{crd}}),
				secrets: map[string][]string{nop: {"secret"}},
			},
			args: args{ref: nop + ":v0.4.0"},
			want: want{c: plan.Contents{
				Digest: dNop040, Kind: plan.KindProvider, Crossplane: ">=v2.0.0",
				Dependencies: []pkgmetav1.Dependency{{Function: new(dummy), Version: "v0.4.0"}},
				APIs:         []string{"nopresources.nop.crossplane.io"},
			}},
		},
		"InvalidRef": {
			reason: "We should return an error if the reference is invalid.",
			params: params{fetcher: &MockFetcher{}},
			args:   args{ref: "not a ref"},
			want:   want{err: errInvalidRef},
		},
		"FetchError": {
			reason: "We should return an error if we can't fetch the package.",
			params: params{fetcher: fetchingWith(nop+":v0.4.0", []string{"secret"}, nil)},
			args:   args{ref: nop + ":v0.4.0"},
			want:   want{err: errors.New(nop + ":v0.4.0: wrong pull secrets []")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := &Registry{ctx: context.Background(), fetcher: tc.params.fetcher, secrets: tc.params.secrets}

			got, err := r.Get(tc.args.ref)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Get(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.c, got); diff != "" {
				t.Errorf("\n%s\nr.Get(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRegistryVersions(t *testing.T) {
	type params struct {
		secrets map[string][]string
	}
	type args struct {
		source string
	}
	type want struct {
		versions []string
		err      error
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Versions": {
			reason: "A repository's tags are listed with its pull secrets.",
			params: params{secrets: map[string][]string{nop: {"secret"}}},
			args:   args{source: nop},
			want:   want{versions: []string{"v0.3.0", "v0.4.0"}},
		},
		"WrongSecrets": {
			reason: "Another source's pull secrets aren't used.",
			params: params{secrets: map[string][]string{platform: {"secret"}}},
			args:   args{source: nop},
			want:   want{err: errors.New(nop + ": wrong pull secrets []")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := &Registry{ctx: context.Background(), fetcher: fetchingWith("", []string{"secret"}, nil), secrets: tc.params.secrets}

			got, err := r.Versions(tc.args.source)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Versions(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.versions, got); diff != "" {
				t.Errorf("\n%s\nr.Versions(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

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

// withConversionWebhook returns a CRD that converts with a webhook.
func withConversionWebhook(u *unstructured.Unstructured) *unstructured.Unstructured {
	_ = unstructured.SetNestedField(u.Object, "Webhook", "spec", "conversion", "strategy")
	return u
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

// A dryRun is a write, summarised.
type dryRun struct {
	Verb   string
	Kind   string
	Name   string
	Owner  string
	DryRun bool
}

func TestValidatorValidate(t *testing.T) {
	type params struct {
		client  test.MockClient
		fetcher Fetcher
	}
	type args struct {
		base      []v1alpha1.LockedPackage
		candidate []v1alpha1.LockedPackage
	}
	type want struct {
		v      plan.Validation
		err    error
		writes []dryRun
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}
	crdName := "nopresources.nop.crossplane.io"
	str := map[string]any{"type": "string"}
	nopPkg := func(objs ...*unstructured.Unstructured) *content.Package {
		return &content.Package{Meta: &pkgmetav1.Provider{}, Objects: objs}
	}
	// fetching serves packages by reference, with nop's pull secrets.
	fetching := func(pkgs map[string]*content.Package) *MockFetcher {
		return &MockFetcher{MockFetch: func(_ context.Context, ref string, s ...string) (*content.Package, error) {
			src, _, _ := plan.ParseRef(ref)
			if src == nop && !cmp.Equal([]string{"secret"}, s) {
				return nil, errors.Errorf("%s: wrong pull secrets %v", ref, s)
			}
			p, ok := pkgs[ref]
			if !ok {
				return nil, errBoom
			}
			return p, nil
		}}
	}
	webhook := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingWebhookConfiguration",
		"metadata":   map[string]any{"name": "provider-nop"},
	}}
	// getXWidgets gets the CRD an XRD generated.
	getXWidgets := test.NewMockGetFn(nil, func(o client.Object) error {
		o.SetName("xwidgets.example.org")
		o.SetResourceVersion("1")
		return nil
	})
	schemaDryRuns := func(kind, name string) []dryRun {
		return []dryRun{
			{Verb: "Patch", Kind: kind, Name: name, Owner: apply.FieldOwner, DryRun: true},
			{Verb: "Patch", Kind: kind, Name: name, Owner: apply.FieldOwner, DryRun: true},
		}
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Unchanged": {
			reason: "A package at the same revision changes nothing, so it isn't fetched.",
			params: params{fetcher: fetching(nil)},
			args:   args{base: []v1alpha1.LockedPackage{lNop040}, candidate: []v1alpha1.LockedPackage{lNop040}},
			want:   want{v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{}}},
		},
		"SettingsOnly": {
			reason: "A package at the same digest with other settings installs nothing differently, so it isn't fetched.",
			params: params{fetcher: fetching(nil)},
			args: args{
				base:      []v1alpha1.LockedPackage{lNop030},
				candidate: []v1alpha1.LockedPackage{locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.3.0", dNop030, rNopCustom030)},
			},
			want: want{v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{}}},
		},
		"NewPackage": {
			reason: "A new package's schemas are dry-run as each stage of activation applies them, and reported as new APIs. Other objects aren't dry-run.",
			params: params{fetcher: fetching(map[string]*content.Package{
				nop + "@" + dNop040: nopPkg(crd(crdName, map[string]any{"a": str}), webhook),
			})},
			args: args{candidate: []v1alpha1.LockedPackage{lNop040}},
			want: want{
				v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{
					nopKey: {{Type: v1alpha1.SchemaAPIAdded, API: crdName}},
				}},
				writes: schemaDryRuns("CustomResourceDefinition", crdName),
			},
		},
		"RemovesField": {
			reason: "A package that removes a field from a schema reports the removal.",
			params: params{fetcher: fetching(map[string]*content.Package{
				nop + "@" + dNop030: nopPkg(crd(crdName, map[string]any{"a": str, "old": str})),
				nop + "@" + dNop040: nopPkg(crd(crdName, map[string]any{"a": str})),
			})},
			args: args{base: []v1alpha1.LockedPackage{lNop030}, candidate: []v1alpha1.LockedPackage{lNop040}},
			want: want{
				v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{
					nopKey: {{Type: v1alpha1.SchemaFieldRemoved, API: crdName, Version: "v1alpha1", Field: "spec.old"}},
				}},
				writes: schemaDryRuns("CustomResourceDefinition", crdName),
			},
		},
		"UnchangedSchema": {
			reason: "A package whose schemas don't change reports no changes.",
			params: params{fetcher: fetching(map[string]*content.Package{
				nop + "@" + dNop030: nopPkg(crd(crdName, map[string]any{"a": str})),
				nop + "@" + dNop040: nopPkg(crd(crdName, map[string]any{"a": str})),
			})},
			args: args{base: []v1alpha1.LockedPackage{lNop030}, candidate: []v1alpha1.LockedPackage{lNop040}},
			want: want{
				v:      plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{}},
				writes: schemaDryRuns("CustomResourceDefinition", crdName),
			},
		},
		"FetchError": {
			reason: "We should return an error if we can't fetch a changed package.",
			params: params{fetcher: fetching(nil)},
			args:   args{candidate: []v1alpha1.LockedPackage{lNop040}},
			want:   want{err: errors.Wrap(errBoom, "cannot fetch Provider provider-nop")},
		},
		"FetchInstalledError": {
			reason: "We should return an error if we can't fetch the installed version of a changed package.",
			params: params{fetcher: fetching(map[string]*content.Package{nop + "@" + dNop040: nopPkg()})},
			args:   args{base: []v1alpha1.LockedPackage{lNop030}, candidate: []v1alpha1.LockedPackage{lNop040}},
			want:   want{err: errors.Wrap(errBoom, "cannot fetch installed Provider provider-nop")},
		},
		"DryRunRejected": {
			reason: "We should return an error if the API server would reject a schema.",
			params: params{
				client:  test.MockClient{MockPatch: test.NewMockPatchFn(errBoom)},
				fetcher: fetching(map[string]*content.Package{nop + "@" + dNop040: nopPkg(crd(crdName, map[string]any{"a": str}))}),
			},
			args: args{candidate: []v1alpha1.LockedPackage{lNop040}},
			want: want{
				err:    errors.Wrap(errBoom, "Provider provider-nop would install an invalid CustomResourceDefinition"),
				writes: schemaDryRuns("CustomResourceDefinition", crdName)[:1],
			},
		},
		"GeneratedCRD": {
			reason: "The CRD an XRD generates is dry-run too, as a create when it doesn't exist.",
			params: params{fetcher: fetching(map[string]*content.Package{platform + "@" + dPlatform100: {Meta: &pkgmetav1.Configuration{}, Objects: []*unstructured.Unstructured{xrd()}}})},
			args:   args{candidate: []v1alpha1.LockedPackage{lPlatform100}},
			want: want{
				v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{
					platformKey: {{Type: v1alpha1.SchemaAPIAdded, API: "xwidgets.example.org"}},
				}},
				writes: append(schemaDryRuns("CompositeResourceDefinition", "xwidgets.example.org"),
					dryRun{Verb: "Patch", Kind: "CustomResourceDefinition", Name: "xwidgets.example.org", Owner: apply.FieldOwner, DryRun: true}),
			},
		},
		"GeneratedCRDExists": {
			reason: "The CRD an XRD generates is dry-run as an update when it exists, so the API server checks the change against what's stored.",
			params: params{
				client:  test.MockClient{MockGet: getXWidgets},
				fetcher: fetching(map[string]*content.Package{platform + "@" + dPlatform100: {Meta: &pkgmetav1.Configuration{}, Objects: []*unstructured.Unstructured{xrd()}}}),
			},
			args: args{candidate: []v1alpha1.LockedPackage{lPlatform100}},
			want: want{
				v: plan.Validation{SchemaChanges: map[plan.Key][]v1alpha1.SchemaChange{
					platformKey: {{Type: v1alpha1.SchemaAPIAdded, API: "xwidgets.example.org"}},
				}},
				writes: append(schemaDryRuns("CompositeResourceDefinition", "xwidgets.example.org"),
					dryRun{Verb: "Update", Kind: "CustomResourceDefinition", Name: "xwidgets.example.org", DryRun: true}),
			},
		},
		"GeneratedCRDRejected": {
			reason: "We should return an error if the API server would reject the CRD an XRD generates.",
			params: params{
				client: test.MockClient{
					MockGet:    getXWidgets,
					MockUpdate: test.NewMockUpdateFn(errBoom),
				},
				fetcher: fetching(map[string]*content.Package{platform + "@" + dPlatform100: {Meta: &pkgmetav1.Configuration{}, Objects: []*unstructured.Unstructured{xrd()}}}),
			},
			args: args{candidate: []v1alpha1.LockedPackage{lPlatform100}},
			want: want{
				err: errors.Wrap(errBoom, "Configuration platform would generate an invalid CustomResourceDefinition xwidgets.example.org"),
				writes: append(schemaDryRuns("CompositeResourceDefinition", "xwidgets.example.org"),
					dryRun{Verb: "Update", Kind: "CustomResourceDefinition", Name: "xwidgets.example.org", DryRun: true}),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			v := &Validator{
				ctx:     context.Background(),
				client:  c,
				fetcher: tc.params.fetcher,
				apply:   apply.New(c, namespace),
				secrets: map[string][]string{nop: {"secret"}},
			}

			got, err := v.Validate(tc.args.base, tc.args.candidate)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nv.Validate(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.v, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nv.Validate(...): -want, +got:\n%s", tc.reason, diff)
			}
			writes := make([]dryRun, 0, len(c.writes))
			for _, w := range c.writes {
				writes = append(writes, dryRun{Verb: w.Verb, Kind: w.Object.GetObjectKind().GroupVersionKind().Kind, Name: w.Object.GetName(), Owner: w.Owner, DryRun: w.DryRun})
			}
			if diff := cmp.Diff(tc.want.writes, writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nv.Validate(...): -want dry runs, +got dry runs:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestValidatorWithWebhook(t *testing.T) {
	type args struct {
		k plan.Key
		o *unstructured.Unstructured
	}
	type want struct {
		o   *unstructured.Unstructured
		in  *unstructured.Unstructured
		err error
	}

	nopKey := plan.Key{Kind: plan.KindProvider, Name: "provider-nop"}
	service := map[string]any{"name": "provider-nop", "namespace": namespace, "port": int64(9443)}
	webhookConfig := func(name string, cc map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "admissionregistration.k8s.io/v1",
			"kind":       "ValidatingWebhookConfiguration",
			"metadata":   map[string]any{"name": name},
			"webhooks":   []any{map[string]any{"name": "nop.crossplane.io", "clientConfig": cc}},
		}}
	}
	converted := func() *unstructured.Unstructured {
		u := withConversionWebhook(crd("nopresources.nop.crossplane.io", nil))
		_ = unstructured.SetNestedMap(u.Object, map[string]any{"service": service}, "spec", "conversion", "webhook", "clientConfig")
		return u
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Nil": {
			reason: "No object needs no webhook.",
			args:   args{k: nopKey},
		},
		"NoWebhook": {
			reason: "An object that calls no webhook is returned as is.",
			args:   args{k: nopKey, o: crd("nopresources.nop.crossplane.io", nil)},
			want: want{
				o:  crd("nopresources.nop.crossplane.io", nil),
				in: crd("nopresources.nop.crossplane.io", nil),
			},
		},
		"ConversionWebhook": {
			reason: "A CRD that converts with a webhook calls the package's Service, in the namespace runtimes run in. The supplied object isn't changed.",
			args:   args{k: nopKey, o: withConversionWebhook(crd("nopresources.nop.crossplane.io", nil))},
			want: want{
				o:  converted(),
				in: withConversionWebhook(crd("nopresources.nop.crossplane.io", nil)),
			},
		},
		"WebhookConfiguration": {
			reason: "A webhook configuration is named after the package, and calls the package's Service.",
			args:   args{k: nopKey, o: webhookConfig("provider-nop-webhooks", map[string]any{})},
			want: want{
				o:  webhookConfig("crossplane-provider-provider-nop", map[string]any{"service": service}),
				in: webhookConfig("provider-nop-webhooks", map[string]any{}),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			v := &Validator{apply: apply.New(&recorder{}, namespace)}

			got, err := v.withWebhook(tc.args.k, tc.args.o)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nv.withWebhook(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.o, got); diff != "" {
				t.Errorf("\n%s\nv.withWebhook(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.in, tc.args.o); diff != "" {
				t.Errorf("\n%s\nv.withWebhook(...): -want input, +got input:\n%s", tc.reason, diff)
			}
		})
	}
}
