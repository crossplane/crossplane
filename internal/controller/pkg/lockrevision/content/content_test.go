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

package content

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/parser"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

var errBoom = errors.New("boom")

const (
	metaProvider = `
apiVersion: meta.pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  crossplane:
    version: ">=v2.0.0"
  dependsOn:
  - provider: xpkg.crossplane.io/crossplane-contrib/provider-family
    version: ">=v1.0.0"
`
	metaSafeStartProvider = `
apiVersion: meta.pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  capabilities:
  - SafeStart
`
	metaConfiguration = `
apiVersion: meta.pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: configuration-nop
`
	metaFunction = `
apiVersion: meta.pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-nop
`
	managedCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: nops.nop.crossplane.io
spec:
  group: nop.crossplane.io
  names:
    kind: Nop
    plural: nops
  scope: Cluster
  versions:
  - name: v1alpha1
    served: true
    storage: true
    schema:
      openAPIV3Schema:
        type: object
`
	providerConfigCRD = `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: providerconfigs.nop.crossplane.io
spec:
  group: nop.crossplane.io
  names:
    kind: ProviderConfig
    plural: providerconfigs
  scope: Cluster
  versions:
  - name: v1alpha1
    served: true
    storage: true
`
	webhook = `
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: validating-webhook-configuration
`
	xrd = `
apiVersion: apiextensions.crossplane.io/v2
kind: CompositeResourceDefinition
metadata:
  name: xnops.nop.example.org
spec:
  group: nop.example.org
  names:
    kind: XNop
    plural: xnops
  versions:
  - name: v1
    served: true
    referenceable: true
`
	composition = `
apiVersion: apiextensions.crossplane.io/v1
kind: Composition
metadata:
  name: nop
spec:
  compositeTypeRef:
    apiVersion: nop.example.org/v1
    kind: XNop
`
	mrap = `
apiVersion: apiextensions.crossplane.io/v1alpha1
kind: ManagedResourceActivationPolicy
metadata:
  name: nop
`
	cronOperation = `
apiVersion: ops.crossplane.io/v1alpha1
kind: CronOperation
metadata:
  name: nop
spec:
  schedule: "* * * * *"
  operationTemplate:
    spec:
      mode: Pipeline
      pipeline:
      - step: nop
        functionRef:
          name: function-nop
`
)

// parse parses a package from YAML documents, as a package client does.
func parse(t *testing.T, docs ...string) *parser.Package {
	t.Helper()
	meta, err := xpkg.BuildMetaScheme()
	if err != nil {
		t.Fatal(err)
	}
	objs, err := xpkg.BuildObjectScheme()
	if err != nil {
		t.Fatal(err)
	}
	return parseWith(t, meta, objs, docs...)
}

func parseWith(t *testing.T, meta, objs parser.ObjectCreaterTyper, docs ...string) *parser.Package {
	t.Helper()
	p, err := parser.New(meta, objs).Parse(context.Background(), io.NopCloser(strings.NewReader(strings.Join(docs, "\n---\n"))))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestInstalls(t *testing.T) {
	cases := map[string]struct {
		reason string
		kind   string
		want   map[schema.GroupKind]bool
	}{
		"Provider": {
			reason: "A provider installs the APIs it reconciles, and the webhooks that guard them.",
			kind:   plan.KindProvider,
			want: map[schema.GroupKind]bool{
				CRD: true,
				MRD: true,
				{Group: "admissionregistration.k8s.io", Kind: "ValidatingWebhookConfiguration"}: true,
				{Group: "admissionregistration.k8s.io", Kind: "MutatingWebhookConfiguration"}:   true,
			},
		},
		"Configuration": {
			reason: "A configuration installs XRDs, Compositions, activation policies, and operations.",
			kind:   plan.KindConfiguration,
			want: map[schema.GroupKind]bool{
				XRD: true,
				{Group: "apiextensions.crossplane.io", Kind: "Composition"}:                     true,
				{Group: "apiextensions.crossplane.io", Kind: "ManagedResourceActivationPolicy"}: true,
				{Group: "ops.crossplane.io", Kind: "Operation"}:                                 true,
				{Group: "ops.crossplane.io", Kind: "CronOperation"}:                             true,
				{Group: "ops.crossplane.io", Kind: "WatchOperation"}:                            true,
			},
		},
		"Function": {
			reason: "A function's CRDs describe its input, so it installs nothing.",
			kind:   plan.KindFunction,
			want:   nil,
		},
		"Unknown": {
			reason: "An unknown kind of package installs nothing.",
			kind:   "Widget",
			want:   nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Installs(tc.kind)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nInstalls(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestIsSchema(t *testing.T) {
	cases := map[string]struct {
		reason string
		gk     schema.GroupKind
		want   bool
	}{
		"CRD":         {reason: "A CRD defines an API.", gk: CRD, want: true},
		"MRD":         {reason: "An MRD defines an API.", gk: MRD, want: true},
		"XRD":         {reason: "An XRD defines an API.", gk: XRD, want: true},
		"Composition": {reason: "A Composition uses an API, but doesn't define one.", gk: schema.GroupKind{Group: "apiextensions.crossplane.io", Kind: "Composition"}, want: false},
		"OtherGroup":  {reason: "A kind named like a CRD in another group isn't a CRD.", gk: schema.GroupKind{Group: "example.org", Kind: "CustomResourceDefinition"}, want: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := IsSchema(tc.gk)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nIsSchema(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPackageKind(t *testing.T) {
	cases := map[string]struct {
		reason string
		meta   pkgmetav1.Pkg
		want   string
	}{
		"Provider":      {reason: "Provider metadata describes a provider.", meta: &pkgmetav1.Provider{}, want: plan.KindProvider},
		"Configuration": {reason: "Configuration metadata describes a configuration.", meta: &pkgmetav1.Configuration{}, want: plan.KindConfiguration},
		"Function":      {reason: "Function metadata describes a function.", meta: &pkgmetav1.Function{}, want: plan.KindFunction},
		"None":          {reason: "A package without metadata has no kind.", meta: nil, want: ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := (&Package{Meta: tc.meta}).Kind()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nKind(): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func object(apiVersion, kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
	}}
	if spec != nil {
		u.Object["spec"] = spec
	}
	return u
}

func TestPackageAPIs(t *testing.T) {
	cases := map[string]struct {
		reason string
		objs   []*unstructured.Unstructured
		want   []string
	}{
		"APIs": {
			reason: "A package defines the CRDs its CRDs, MRDs, and XRDs define, including an XRD's claim, sorted by name.",
			objs: []*unstructured.Unstructured{
				object("apiextensions.crossplane.io/v1", "CompositeResourceDefinition", "xnops.nop.example.org", map[string]any{
					"group":      "nop.example.org",
					"claimNames": map[string]any{"kind": "Nop", "plural": "nops"},
				}),
				object("apiextensions.crossplane.io/v2", "CompositeResourceDefinition", "xwidgets.nop.example.org", map[string]any{"group": "nop.example.org"}),
				object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "providerconfigs.nop.crossplane.io", nil),
				object("apiextensions.crossplane.io/v1alpha1", "ManagedResourceDefinition", "buckets.nop.crossplane.io", nil),
				object("apiextensions.crossplane.io/v1", "Composition", "nop", nil),
			},
			want: []string{
				"buckets.nop.crossplane.io",
				"nops.nop.example.org",
				"providerconfigs.nop.crossplane.io",
				"xnops.nop.example.org",
				"xwidgets.nop.example.org",
			},
		},
		"NoAPIs": {
			reason: "A package that defines no APIs has none.",
			objs:   []*unstructured.Unstructured{object("apiextensions.crossplane.io/v1", "Composition", "nop", nil)},
			want:   nil,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := (&Package{Objects: tc.objs}).APIs()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nAPIs(): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPackageContents(t *testing.T) {
	deps := []pkgmetav1.Dependency{{Provider: new("xpkg.crossplane.io/crossplane-contrib/provider-family"), Version: ">=v1.0.0"}}

	cases := map[string]struct {
		reason string
		pkg    *Package
		want   plan.Contents
	}{
		"Contents": {
			reason: "The planner learns a package's digest, kind, Crossplane constraint, dependencies, APIs, and objects.",
			pkg: &Package{
				Digest: "sha256:abc",
				Meta: &pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
					Crossplane: &pkgmetav1.CrossplaneConstraints{Version: ">=v2.0.0"},
					DependsOn:  deps,
				}}},
				Objects: []*unstructured.Unstructured{object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "nops.nop.crossplane.io", nil)},
			},
			want: plan.Contents{
				Digest:       "sha256:abc",
				Kind:         plan.KindProvider,
				Crossplane:   ">=v2.0.0",
				Dependencies: deps,
				APIs:         []string{"nops.nop.crossplane.io"},
				Objects:      []*unstructured.Unstructured{object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "nops.nop.crossplane.io", nil)},
			},
		},
		"NoConstraint": {
			reason: "A package without a Crossplane constraint has an empty one.",
			pkg:    &Package{Digest: "sha256:abc", Meta: &pkgmetav1.Function{}},
			want:   plan.Contents{Digest: "sha256:abc", Kind: plan.KindFunction},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := tc.pkg.Contents()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nContents(): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// MRDs and CRDs as Fetch returns them.
func fetchedMRD(state string) *unstructured.Unstructured {
	spec := map[string]any{
		"group": "nop.crossplane.io",
		"names": map[string]any{"kind": "Nop", "plural": "nops"},
		"scope": "Cluster",
		"versions": []any{map[string]any{
			"name": "v1alpha1", "served": true, "storage": true,
			"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}},
		}},
	}
	if state != "" {
		spec["state"] = state
	}
	return object("apiextensions.crossplane.io/v1alpha1", "ManagedResourceDefinition", "nops.nop.crossplane.io", spec)
}

func fetchedProviderConfigCRD() *unstructured.Unstructured {
	return object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "providerconfigs.nop.crossplane.io", map[string]any{
		"group":    "nop.crossplane.io",
		"names":    map[string]any{"kind": "ProviderConfig", "plural": "providerconfigs"},
		"scope":    "Cluster",
		"versions": []any{map[string]any{"name": "v1alpha1", "served": true, "storage": true}},
	})
}

func TestFetch(t *testing.T) {
	meta := func(m pkgmetav1.Pkg, gvk schema.GroupVersionKind, name string) pkgmetav1.Pkg {
		m.GetObjectKind().SetGroupVersionKind(gvk)
		m.(metav1.Object).SetName(name)
		return m
	}
	nopProvider := meta(&pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
		Crossplane: &pkgmetav1.CrossplaneConstraints{Version: ">=v2.0.0"},
		DependsOn:  []pkgmetav1.Dependency{{Provider: new("xpkg.crossplane.io/crossplane-contrib/provider-family"), Version: ">=v1.0.0"}},
	}}}, pkgmetav1.ProviderGroupVersionKind, "provider-nop")
	safeStartProvider := meta(&pkgmetav1.Provider{Spec: pkgmetav1.ProviderSpec{MetaSpec: pkgmetav1.MetaSpec{
		Capabilities: []string{"SafeStart"},
	}}}, pkgmetav1.ProviderGroupVersionKind, "provider-nop")

	// A meta scheme that knows a kind that isn't package metadata.
	unknownMeta := runtime.NewScheme()
	if err := corev1.AddToScheme(unknownMeta); err != nil {
		t.Fatal(err)
	}
	objs, err := xpkg.BuildObjectScheme()
	if err != nil {
		t.Fatal(err)
	}

	type args struct {
		get         func(ctx context.Context, ref string, opts ...xpkg.GetOption) (*xpkg.Package, error)
		pullSecrets []string
	}
	type want struct {
		pkg *Package
		err error
	}

	pkg := func(p *parser.Package) func(context.Context, string, ...xpkg.GetOption) (*xpkg.Package, error) {
		return func(context.Context, string, ...xpkg.GetOption) (*xpkg.Package, error) {
			return &xpkg.Package{
				Package:             p,
				Digest:              "sha256:abc",
				ResolvedSource:      "registry.example.org/nop",
				AppliedImageConfigs: []xpkg.ImageConfig{{Name: "mirror", Reason: xpkg.ImageConfigReasonRewrite}},
			}, nil
		}
	}
	fetched := func(m pkgmetav1.Pkg, objs ...*unstructured.Unstructured) *Package {
		if objs == nil {
			objs = []*unstructured.Unstructured{}
		}
		return &Package{
			Digest:              "sha256:abc",
			ResolvedSource:      "registry.example.org/nop",
			AppliedImageConfigs: []xpkg.ImageConfig{{Name: "mirror", Reason: xpkg.ImageConfigReasonRewrite}},
			Meta:                m,
			Objects:             objs,
		}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"GetError": {
			reason: "We should return an error if we can't get the package.",
			args: args{get: func(context.Context, string, ...xpkg.GetOption) (*xpkg.Package, error) {
				return nil, errBoom
			}},
			want: want{err: errBoom},
		},
		"NoMetadata": {
			reason: "A package must have metadata.",
			args:   args{get: pkg(parse(t, managedCRD))},
			want:   want{err: errors.Errorf("package %s must have exactly one metadata object", "registry.example.org/nop@sha256:abc")},
		},
		"TwoMetadata": {
			reason: "A package can't have more than one metadata object.",
			args:   args{get: pkg(parse(t, metaProvider, metaConfiguration))},
			want:   want{err: errors.Errorf("package %s must have exactly one metadata object", "registry.example.org/nop@sha256:abc")},
		},
		"UnknownMetadata": {
			reason: "A package's metadata must describe a provider, configuration, or function.",
			args:   args{get: pkg(parseWith(t, unknownMeta, objs, "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: nop\n"))},
			want:   want{err: errors.Errorf("package %s has unknown metadata", "registry.example.org/nop@sha256:abc")},
		},
		"Provider": {
			reason: "A provider's managed resource CRDs become active MRDs. It keeps its other CRDs and webhooks, and installs nothing else.",
			args:   args{get: pkg(parse(t, metaProvider, managedCRD, providerConfigCRD, webhook, composition)), pullSecrets: []string{"secret"}},
			want: want{pkg: fetched(nopProvider,
				fetchedMRD("Active"),
				fetchedProviderConfigCRD(),
				object("admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", "validating-webhook-configuration", nil),
			)},
		},
		"SafeStartProvider": {
			reason: "A provider that can start before its MRDs are active installs them without activating them.",
			args:   args{get: pkg(parse(t, metaSafeStartProvider, managedCRD))},
			want:   want{pkg: fetched(safeStartProvider, fetchedMRD(""))},
		},
		"Configuration": {
			reason: "A configuration installs its XRDs, Compositions, activation policies and operations, but not CRDs.",
			args:   args{get: pkg(parse(t, metaConfiguration, xrd, composition, mrap, cronOperation, providerConfigCRD))},
			want: want{pkg: fetched(meta(&pkgmetav1.Configuration{}, pkgmetav1.ConfigurationGroupVersionKind, "configuration-nop"),
				object("apiextensions.crossplane.io/v2", "CompositeResourceDefinition", "xnops.nop.example.org", map[string]any{
					"group":    "nop.example.org",
					"names":    map[string]any{"kind": "XNop", "plural": "xnops"},
					"versions": []any{map[string]any{"name": "v1", "served": true, "referenceable": true}},
				}),
				object("apiextensions.crossplane.io/v1", "Composition", "nop", map[string]any{
					"compositeTypeRef": map[string]any{"apiVersion": "nop.example.org/v1", "kind": "XNop"},
				}),
				object("apiextensions.crossplane.io/v1alpha1", "ManagedResourceActivationPolicy", "nop", map[string]any{"activate": nil}),
				object("ops.crossplane.io/v1alpha1", "CronOperation", "nop", map[string]any{
					"schedule": "* * * * *",
					"operationTemplate": map[string]any{
						// The typed template's metadata isn't a
						// pointer, so it's always set.
						"metadata": map[string]any{},
						"spec": map[string]any{
							"mode":     "Pipeline",
							"pipeline": []any{map[string]any{"step": "nop", "functionRef": map[string]any{"name": "function-nop"}}},
						},
					},
				}),
			)},
		},
		"Function": {
			reason: "A function's CRDs describe its input, so it installs nothing.",
			args:   args{get: pkg(parse(t, metaFunction, providerConfigCRD))},
			want:   want{pkg: fetched(meta(&pkgmetav1.Function{}, pkgmetav1.FunctionGroupVersionKind, "function-nop"))},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var opts xpkg.GetConfig
			c := &xpkgfake.MockClient{MockGet: func(ctx context.Context, ref string, o ...xpkg.GetOption) (*xpkg.Package, error) {
				for _, fn := range o {
					fn(&opts)
				}
				return tc.args.get(ctx, ref, o...)
			}}

			got, err := NewFetcher(c).Fetch(context.Background(), "registry.example.org/nop@sha256:abc", tc.args.pullSecrets...)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nFetch(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.pkg, got); diff != "" {
				t.Errorf("\n%s\nFetch(...): -want, +got:\n%s", tc.reason, diff)
			}
			var want xpkg.GetConfig
			xpkg.WithPullSecrets(tc.args.pullSecrets...)(&want)
			if diff := cmp.Diff(want, opts, cmp.AllowUnexported(xpkg.GetConfig{})); diff != "" {
				t.Errorf("\n%s\nFetch(...): -want get options, +got get options:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestVersions(t *testing.T) {
	type want struct {
		versions []string
		secrets  xpkg.GetConfig
		err      error
	}
	withSecrets := func(s ...string) xpkg.GetConfig {
		c := xpkg.GetConfig{}
		xpkg.WithPullSecrets(s...)(&c)
		return c
	}

	cases := map[string]struct {
		reason string
		list   func(ctx context.Context, source string, opts ...xpkg.GetOption) ([]string, error)
		want   want
	}{
		"Versions": {
			reason: "We should return the repository's tags, listed with the supplied pull secrets.",
			list: func(_ context.Context, source string, _ ...xpkg.GetOption) ([]string, error) {
				return []string{source + ":v1.0.0"}, nil
			},
			want: want{versions: []string{"registry.example.org/nop:v1.0.0"}, secrets: withSecrets("secret")},
		},
		"Error": {
			reason: "We should return an error if we can't list the repository's tags.",
			list: func(context.Context, string, ...xpkg.GetOption) ([]string, error) {
				return nil, errBoom
			},
			want: want{err: errBoom, secrets: withSecrets("secret")},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var opts xpkg.GetConfig
			c := &xpkgfake.MockClient{MockListVersions: func(ctx context.Context, source string, o ...xpkg.GetOption) ([]string, error) {
				for _, fn := range o {
					fn(&opts)
				}
				return tc.list(ctx, source, o...)
			}}

			got, err := NewFetcher(c).Versions(context.Background(), "registry.example.org/nop", "secret")
			if diff := cmp.Diff(tc.want, want{versions: got, secrets: opts, err: err}, test.EquateErrors(), cmp.AllowUnexported(want{}, xpkg.GetConfig{})); diff != "" {
				t.Errorf("\n%s\nVersions(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestToUnstructured(t *testing.T) {
	typed := func(conversion *extv1.CustomResourceConversion) *extv1.CustomResourceDefinition {
		c := &extv1.CustomResourceDefinition{}
		c.SetGroupVersionKind(extv1.SchemeGroupVersion.WithKind("CustomResourceDefinition"))
		c.SetName("nops.nop.crossplane.io")
		c.SetCreationTimestamp(metav1.Now())
		c.Spec.Group = "nop.crossplane.io"
		c.Spec.Names = extv1.CustomResourceDefinitionNames{Kind: "Nop", Plural: "nops"}
		c.Spec.Scope = extv1.ClusterScoped
		c.Spec.Conversion = conversion
		c.Status.StoredVersions = []string{"v1alpha1"}
		return c
	}
	want := func(conversion map[string]any) *unstructured.Unstructured {
		spec := map[string]any{
			"group":    "nop.crossplane.io",
			"names":    map[string]any{"kind": "Nop", "plural": "nops"},
			"scope":    "Cluster",
			"versions": nil,
		}
		if conversion != nil {
			spec["conversion"] = conversion
		}
		return object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "nops.nop.crossplane.io", spec)
	}

	cases := map[string]struct {
		reason string
		o      runtime.Object
		want   *unstructured.Unstructured
	}{
		"CRD": {
			reason: "Converting a CRD keeps only the fields the package sets: no status, and no creation timestamp.",
			o:      typed(nil),
			want:   want(nil),
		},
		"CRDWithConversion": {
			reason: "A conversion the package sets is kept.",
			o:      typed(&extv1.CustomResourceConversion{Strategy: extv1.NoneConverter}),
			want:   want(map[string]any{"strategy": "None"}),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ToUnstructured(tc.o)
			if diff := cmp.Diff(nil, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nToUnstructured(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nToUnstructured(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// rendered is the part of a rendered CRD that RenderCRDs, rather than the
// renderer it calls, is responsible for.
type rendered struct {
	APIVersion string
	Kind       string
	Name       string
	Scope      string
	Status     bool
	Created    bool
}

func summarise(crds []*unstructured.Unstructured) []rendered {
	if crds == nil {
		return nil
	}
	out := make([]rendered, 0, len(crds))
	for _, c := range crds {
		scope, _, _ := unstructured.NestedString(c.Object, "spec", "scope")
		_, status := c.Object["status"]
		_, created, _ := unstructured.NestedFieldNoCopy(c.Object, "metadata", "creationTimestamp")
		out = append(out, rendered{APIVersion: c.GetAPIVersion(), Kind: c.GetKind(), Name: c.GetName(), Scope: scope, Status: status, Created: created})
	}
	return out
}

func TestRenderCRDs(t *testing.T) {
	xrdV1 := object("apiextensions.crossplane.io/v1", "CompositeResourceDefinition", "xnops.nop.example.org", map[string]any{
		"group":      "nop.example.org",
		"names":      map[string]any{"kind": "XNop", "plural": "xnops"},
		"claimNames": map[string]any{"kind": "Nop", "plural": "nops"},
		"versions": []any{map[string]any{
			"name": "v1", "served": true, "referenceable": true,
			"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}},
		}},
	})
	xrdV2 := func(scope string) *unstructured.Unstructured {
		u := object("apiextensions.crossplane.io/v2", "CompositeResourceDefinition", "xnops.nop.example.org", map[string]any{
			"group": "nop.example.org",
			"names": map[string]any{"kind": "XNop", "plural": "xnops"},
			"versions": []any{map[string]any{
				"name": "v1", "served": true, "referenceable": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}},
			}},
		})
		if scope != "" {
			_ = unstructured.SetNestedField(u.Object, scope, "spec", "scope")
		}
		return u
	}
	crd := func(name, scope string) rendered {
		return rendered{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: name, Scope: scope}
	}

	type want struct {
		crds []rendered
		err  error
	}

	cases := map[string]struct {
		reason string
		o      *unstructured.Unstructured
		want   want
	}{
		"CRD": {
			reason: "A CRD defines itself.",
			o:      object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "nops.nop.crossplane.io", map[string]any{"scope": "Cluster"}),
			want:   want{crds: []rendered{crd("nops.nop.crossplane.io", "Cluster")}},
		},
		"MRD": {
			reason: "An MRD defines one CRD, of the same name.",
			o:      fetchedMRD("Active"),
			want:   want{crds: []rendered{crd("nops.nop.crossplane.io", "Cluster")}},
		},
		"InvalidMRD": {
			reason: "We should return an error if we can't read an MRD.",
			o:      object("apiextensions.crossplane.io/v1alpha1", "ManagedResourceDefinition", "nops.nop.crossplane.io", map[string]any{"versions": "nonsense"}),
			want:   want{err: cmpopts.AnyError},
		},
		"XRDWithClaim": {
			reason: "A v1 XRD that offers a claim defines a cluster scoped CRD for its composite resource, and a namespaced CRD for its claim.",
			o:      xrdV1,
			want:   want{crds: []rendered{crd("xnops.nop.example.org", "Cluster"), crd("nops.nop.example.org", "Namespaced")}},
		},
		"V2XRDDefaultScope": {
			reason: "A v2 XRD that doesn't set its scope is namespaced, as the API server would default it.",
			o:      xrdV2(""),
			want:   want{crds: []rendered{crd("xnops.nop.example.org", "Namespaced")}},
		},
		"V2XRDClusterScope": {
			reason: "A v2 XRD's scope is respected.",
			o:      xrdV2("Cluster"),
			want:   want{crds: []rendered{crd("xnops.nop.example.org", "Cluster")}},
		},
		"InvalidXRD": {
			reason: "We should return an error if we can't read an XRD.",
			o:      object("apiextensions.crossplane.io/v1", "CompositeResourceDefinition", "xnops.nop.example.org", map[string]any{"versions": "nonsense"}),
			want:   want{err: cmpopts.AnyError},
		},
		"NotASchema": {
			reason: "We should return an error if asked to render an object that defines no API.",
			o:      object("apiextensions.crossplane.io/v1", "Composition", "nop", nil),
			want:   want{err: cmpopts.AnyError},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := RenderCRDs(tc.o)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRenderCRDs(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.crds, summarise(got)); diff != "" {
				t.Errorf("\n%s\nRenderCRDs(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRenderCRDsMRD(t *testing.T) {
	got, err := RenderCRDs(fetchedMRD("Active"))
	if err != nil {
		t.Fatal(err)
	}
	want := []*unstructured.Unstructured{object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "nops.nop.crossplane.io", map[string]any{
		"group": "nop.crossplane.io",
		"names": map[string]any{"kind": "Nop", "plural": "nops"},
		"scope": "Cluster",
		"versions": []any{map[string]any{
			"name": "v1alpha1", "served": true, "storage": true,
			"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}},
		}},
	})}
	want[0].SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "apiextensions.crossplane.io/v1alpha1",
		Kind:       "ManagedResourceDefinition",
		Name:       "nops.nop.crossplane.io",
	}})
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("\nAn MRD defines the CRD its spec describes, owned by the MRD.\nRenderCRDs(...): -want, +got:\n%s", diff)
	}
}
