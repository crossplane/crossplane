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
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

var (
	_ Fetcher        = &MockFetcher{}
	_ Applier        = &MockApplier{}
	_ event.Recorder = &MockRecorder{}
)

type MockFetcher struct {
	MockFetch func(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error)
}

func (m *MockFetcher) Fetch(ctx context.Context, ref string, pullSecrets ...string) (*content.Package, error) {
	return m.MockFetch(ctx, ref, pullSecrets...)
}

// NewMockFetchFn returns a fetch function that serves the supplied packages by
// reference, and fails to fetch any other.
func NewMockFetchFn(pkgs map[string]*content.Package) func(context.Context, string, ...string) (*content.Package, error) {
	return func(_ context.Context, ref string, _ ...string) (*content.Package, error) {
		if p, ok := pkgs[ref]; ok {
			return p, nil
		}
		return nil, errBoom
	}
}

// MockApplier computes desired objects with the real Applier, but mocks
// applying them and checking whether the API server serves them.
type MockApplier struct {
	*apply.Applier

	MockApply func(ctx context.Context, o *unstructured.Unstructured) error
	MockReady func(ctx context.Context, o *unstructured.Unstructured) (bool, string, error)
}

func (m *MockApplier) Apply(ctx context.Context, o *unstructured.Unstructured) error {
	return m.MockApply(ctx, o)
}

func (m *MockApplier) Ready(ctx context.Context, o *unstructured.Unstructured) (bool, string, error) {
	return m.MockReady(ctx, o)
}

// NewMockApplyFn returns an apply function that records a summary of each
// object it's asked to apply. It fails to apply objects controlled by the
// revisions errs names.
func NewMockApplyFn(got *[]applied, errs map[string]error) func(context.Context, *unstructured.Unstructured) error {
	return func(_ context.Context, o *unstructured.Unstructured) error {
		s := summarise(o)
		*got = append(*got, s)
		return errs[s.Controller]
	}
}

// NewMockReadyFn returns a ready function that reports the objects notReady
// names as not ready, with the supplied message, and any other as ready.
func NewMockReadyFn(notReady map[string]string) func(context.Context, *unstructured.Unstructured) (bool, string, error) {
	return func(_ context.Context, o *unstructured.Unstructured) (bool, string, error) {
		if msg, ok := notReady[o.GetName()]; ok {
			return false, msg, nil
		}
		return true, "", nil
	}
}

type MockRecorder struct {
	Events []event.Event
}

func (r *MockRecorder) Event(_ runtime.Object, e event.Event) {
	r.Events = append(r.Events, e)
}

func (r *MockRecorder) WithAnnotations(_ ...string) event.Recorder {
	return r
}

// An applied object, summarised as what activation chooses about it: which
// object, which revision controls it, and for a schema which versions it
// serves.
type applied struct {
	Kind       string
	Name       string
	Controller string
	Owner      string
	Versions   []string
}

func summarise(o *unstructured.Unstructured) applied {
	s := applied{Kind: o.GetKind(), Name: o.GetName()}
	for _, ref := range o.GetOwnerReferences() {
		if ref.Controller != nil && *ref.Controller {
			s.Controller = ref.Name
			continue
		}
		s.Owner = ref.Name
	}
	vs, _, _ := unstructured.NestedSlice(o.Object, "spec", "versions")
	for _, v := range vs {
		name, _, _ := unstructured.NestedString(v.(map[string]any), "name")
		s.Versions = append(s.Versions, name)
	}
	return s
}

var errBoom = errors.New("boom")

// t0 is when each test runs.
var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

const (
	ns       = "crossplane-system"
	deadline = 10 * time.Minute
	readyFor = time.Minute
	handoffs = 5

	// hold is a finalizer that keeps a deleted LockRevision around after
	// activation releases it, so a test can see what activation did to it.
	hold = "example.org/hold"
)

var (
	providerA1 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-a", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/provider-a", Version: "v1.0.0", Digest: "sha256:a1", Revision: "provider-a-1"}
	providerA2 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-a", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/provider-a", Version: "v2.0.0", Digest: "sha256:a2", Revision: "provider-a-2"}
	providerB1 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-b", InstalledBy: v1alpha1.InstalledByPackageManager, Source: "xpkg.example.org/provider-b", Version: "v1.0.0", Digest: "sha256:b1", Revision: "provider-b-1"}
	providerD1 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-d", InstalledBy: v1alpha1.InstalledByPackageManager, Source: "xpkg.example.org/provider-d", Version: "v1.0.0", Digest: "sha256:d1", Revision: "provider-d-1"}
	functionF1 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindFunction, Name: "function-f", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/function-f", Version: "v1.0.0", Digest: "sha256:f1", Revision: "function-f-1"}
	functionF2 = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindFunction, Name: "function-f", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/function-f", Version: "v2.0.0", Digest: "sha256:f2", Revision: "function-f-2"}
	configC1   = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "config-c", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/config-c", Version: "v1.0.0", Digest: "sha256:c1", Revision: "config-c-1"}
	configC2   = v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "config-c", InstalledBy: v1alpha1.InstalledByUser, Source: "xpkg.example.org/config-c", Version: "v2.0.0", Digest: "sha256:c2", Revision: "config-c-2"}
)

const (
	refA1 = "xpkg.example.org/provider-a@sha256:a1"
	refA2 = "xpkg.example.org/provider-a@sha256:a2"
	refB1 = "xpkg.example.org/provider-b@sha256:b1"
	refC1 = "xpkg.example.org/config-c@sha256:c1"
	refC2 = "xpkg.example.org/config-c@sha256:c2"
)

// installedBy returns a copy of a locked package with a different installer.
func installedBy(p v1alpha1.LockedPackage, by v1alpha1.InstalledBy) v1alpha1.LockedPackage {
	p.InstalledBy = by
	return p
}

type lrModifier func(lr *v1alpha1.LockRevision)

func lockRevision(name string, revision int64, ms ...lrModifier) *v1alpha1.LockRevision {
	lr := &v1alpha1.LockRevision{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1alpha1.LockRevisionSpec{Revision: revision, DesiredState: v1alpha1.LockRevisionActive},
	}
	for _, m := range ms {
		m(lr)
	}
	return lr
}

func withPackages(ps ...v1alpha1.LockedPackage) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Packages = ps }
}

func withDesiredState(s v1alpha1.LockRevisionDesiredState) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.DesiredState = s }
}

// withActive sets the Active condition, as it was set at the supplied time.
func withActive(c xpv2.Condition, at time.Time) lrModifier {
	return func(lr *v1alpha1.LockRevision) {
		c.LastTransitionTime = metav1.NewTime(at)
		lr.SetConditions(c)
	}
}

func withPhase(p v1alpha1.ActivationPhase) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Phase = p }
}

func withPrevious(name string) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Previous = name }
}

func withFailures(fs ...v1alpha1.PackageFailure) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Failures = fs }
}

func withChanges(cs ...v1alpha1.PackageChange) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Changes = cs }
}

// fromB is the hand-off of a package that replaces provider-b.
var fromB = v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-b", FromRevision: "provider-b-1", FromSource: "xpkg.example.org/provider-b", FromVersion: "v1.0.0", FromDigest: "sha256:b1"}

func withHandOffs(hos ...v1alpha1.HandOff) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.HandOffs = hos }
}

func withFinalizers(fs ...string) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.SetFinalizers(fs) }
}

func withOrigin(o v1alpha1.LockRevisionOrigin) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Origin = o }
}

func withBase(name string) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Base = name }
}

// withDeletion marks a LockRevision deleted a minute ago.
func withDeletion() lrModifier {
	return func(lr *v1alpha1.LockRevision) {
		t := metav1.NewTime(t0.Add(-time.Minute))
		lr.SetDeletionTimestamp(&t)
	}
}

func provider(name string, finalizers ...string) *v1.Provider {
	return &v1.Provider{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Finalizers: finalizers}}
}

// deletedProvider returns a Provider that's being deleted.
func deletedProvider(name string) *v1.Provider {
	p := provider(name, hold)
	t := metav1.NewTime(t0.Add(-time.Minute))
	p.SetDeletionTimestamp(&t)
	return p
}

func configuration(name string) *v1.Configuration {
	return &v1.Configuration{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name)}}
}

// Each revision is at generation 1, and its UID is its name.

func providerRevision(name string, ds v1.PackageRevisionDesiredState, cs ...xpv2.Condition) *v1.ProviderRevision {
	r := &v1.ProviderRevision{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Generation: 1}}
	r.Spec.DesiredState = ds
	r.SetConditions(cs...)
	return r
}

func functionRevision(name string, ds v1.PackageRevisionDesiredState, cs ...xpv2.Condition) *v1.FunctionRevision {
	r := &v1.FunctionRevision{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Generation: 1}}
	r.Spec.DesiredState = ds
	r.SetConditions(cs...)
	return r
}

func configurationRevision(name string, ds v1.PackageRevisionDesiredState, cs ...xpv2.Condition) *v1.ConfigurationRevision {
	r := &v1.ConfigurationRevision{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Generation: 1}}
	r.Spec.DesiredState = ds
	r.SetConditions(cs...)
	return r
}

// controlledBy makes a package a revision's controller, and pins the revision
// to a digest unless the digest is empty.
func controlledBy[T v1.PackageRevision](rev T, pkg client.Object, ref, digest string) T {
	rev.SetOwnerReferences([]metav1.OwnerReference{{Name: pkg.GetName(), UID: pkg.GetUID(), Controller: new(true)}})
	rev.SetLabels(map[string]string{v1.LabelParentPackage: pkg.GetName()})
	rev.GetPackageRevisionSpec().Package = ref
	if digest != "" {
		rev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: digest})
	}
	return rev
}

// validated is the condition of a revision whose package the revision
// controller validated.
func validated() xpv2.Condition { return v1.RevisionHealthy() }

func invalid(msg string) xpv2.Condition { return v1.RevisionUnhealthy().WithMessage(msg) }

// runtimeHealthy is the condition of a revision whose runtime has been healthy
// since the supplied time.
func runtimeHealthy(since time.Time) xpv2.Condition {
	c := v1.RuntimeHealthy().WithObservedGeneration(1)
	c.LastTransitionTime = metav1.NewTime(since)
	return c
}

func runtimeUnhealthy(msg string) xpv2.Condition {
	return v1.RuntimeUnhealthy().WithMessage(msg).WithObservedGeneration(1)
}

func runtimeStopped() xpv2.Condition {
	return v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped").WithObservedGeneration(1)
}

func runtimeStandby() xpv2.Condition {
	return v1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over").WithObservedGeneration(1)
}

// service returns the Service of the provider with the supplied name, selecting
// the supplied labels.
func service(name string, selector map[string]string) *corev1.Service {
	return namedService(name, name, selector)
}

// namedService returns a Service with the supplied name, which the supplied
// provider controls.
func namedService(name, provider string, selector map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            name,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: provider, UID: types.UID(provider), Controller: new(true)}},
		},
		Spec: corev1.ServiceSpec{Selector: selector},
	}
}

func selecting(rev string) map[string]string {
	return map[string]string{v1.LabelRevision: rev}
}

// widgets returns a CRD that serves the supplied versions.
func widgets(vs ...map[string]any) *unstructured.Unstructured {
	versions := make([]any, 0, len(vs))
	for _, v := range vs {
		versions = append(versions, v)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": "widgets.example.org"},
		"spec": map[string]any{
			"group":    "example.org",
			"names":    map[string]any{"kind": "Widget", "listKind": "WidgetList", "plural": "widgets", "singular": "widget"},
			"scope":    "Namespaced",
			"versions": versions,
		},
	}}
}

// version returns a version of a CRD whose spec has the supplied string
// fields.
func version(name string, storage bool, fields ...string) map[string]any {
	props := map[string]any{}
	for _, f := range fields {
		props[f] = map[string]any{"type": "string"}
	}
	return map[string]any{
		"name":    name,
		"served":  true,
		"storage": storage,
		"schema": map[string]any{"openAPIV3Schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"spec": map[string]any{"type": "object", "properties": props},
			},
		}},
	}
}

func composition(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v1",
		"kind":       "Composition",
		"metadata":   map[string]any{"name": name},
	}}
}

func pkg(objs ...*unstructured.Unstructured) *content.Package {
	return &content.Package{Objects: objs}
}

// Versions of the widgets CRD that provider-a installs. Moving from v1Only to
// each of the others is a different kind of schema change.

// v1Only serves v1.
func v1Only() *unstructured.Unstructured { return widgets(version("v1", true, "a")) }

// v1AndV2 adds v2 and stores objects at it. It doesn't add fields to v1, and
// removes nothing.
func v1AndV2() *unstructured.Unstructured {
	return widgets(version("v1", false, "a"), version("v2", true, "a"))
}

// v1AddsField adds a field to v1.
func v1AddsField() *unstructured.Unstructured { return widgets(version("v1", true, "a", "b")) }

// v2Only replaces v1 with v2, which contracting removes.
func v2Only() *unstructured.Unstructured { return widgets(version("v2", true, "a")) }

// liveWidgets is the CRD the API server serves once activation promotes
// v2Only over v1Only, and its stored objects.
func liveWidgets() []client.Object {
	crd := &extv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.org"},
		Spec: extv1.CustomResourceDefinitionSpec{
			Group: "example.org",
			Names: extv1.CustomResourceDefinitionNames{Kind: "Widget", ListKind: "WidgetList", Plural: "widgets", Singular: "widget"},
			Scope: extv1.NamespaceScoped,
			Versions: []extv1.CustomResourceDefinitionVersion{
				{Name: "v2", Served: true, Storage: true},
				{Name: "v1", Served: true, Storage: false},
			},
		},
		Status: extv1.CustomResourceDefinitionStatus{StoredVersions: []string{"v1", "v2"}},
	}
	w := &unstructured.Unstructured{}
	w.SetAPIVersion("example.org/v2")
	w.SetKind("Widget")
	w.SetNamespace("default")
	w.SetName("cool-widget")
	return []client.Object{crd, w}
}

func newScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, extv1.AddToScheme, v1.AddToScheme, v1alpha1.AddToScheme, v1beta1.AddToScheme} {
		if err := add(s); err != nil {
			panic(err)
		}
	}
	return s
}

// newClient returns a fake API server that stores the supplied objects, and a
// client of it that the supplied functions intercept.
func newClient(fns interceptor.Funcs, objs ...client.Object) (client.WithWatch, client.Client) {
	server := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.LockRevision{}, &extv1.CustomResourceDefinition{}).
		Build()
	return server, interceptor.NewClient(server, fns)
}

func newReconciler(c client.Client, f Fetcher, a Applier, rec event.Recorder) *Reconciler {
	return &Reconciler{
		client:   c,
		fetcher:  f,
		apply:    a,
		config:   &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
		deadline: deadline,
		readyFor: readyFor,
		handoffs: handoffs,
		log:      logging.NewNopLogger(),
		record:   rec,
		now:      func() time.Time { return t0 },
	}
}

// A world is what activation changes: LockRevisions, which revisions should
// run, which revision each provider's Service selects, what activation
// applied, and the events it recorded.
type world struct {
	LockRevisions map[string]*v1alpha1.LockRevision
	DesiredStates map[string]v1.PackageRevisionDesiredState
	Selectors     map[string]map[string]string
	Applied       []applied
	Events        []event.Event
}

// observe what the API server stores of the world.
func observe(t *testing.T, c client.Client) world {
	t.Helper()
	ctx := context.Background()
	w := world{
		LockRevisions: map[string]*v1alpha1.LockRevision{},
		DesiredStates: map[string]v1.PackageRevisionDesiredState{},
		Selectors:     map[string]map[string]string{},
	}

	lrs := &v1alpha1.LockRevisionList{}
	if err := c.List(ctx, lrs); err != nil {
		t.Fatalf("cannot list LockRevisions: %v", err)
	}
	for i := range lrs.Items {
		w.LockRevisions[lrs.Items[i].GetName()] = &lrs.Items[i]
	}

	for _, l := range []v1.PackageRevisionList{&v1.ProviderRevisionList{}, &v1.FunctionRevisionList{}, &v1.ConfigurationRevisionList{}} {
		if err := c.List(ctx, l); err != nil {
			t.Fatalf("cannot list revisions: %v", err)
		}
		for _, r := range l.GetRevisions() {
			w.DesiredStates[r.GetName()] = r.GetPackageRevisionSpec().DesiredState
		}
	}

	svcs := &corev1.ServiceList{}
	if err := c.List(ctx, svcs, client.InNamespace(ns)); err != nil {
		t.Fatalf("cannot list Services: %v", err)
	}
	for _, s := range svcs.Items {
		w.Selectors[s.GetName()] = s.Spec.Selector
	}
	return w
}

// worldOpts compare worlds.
func worldOpts() []cmp.Option {
	return []cmp.Option{
		cmpopts.EquateEmpty(),
		// The API server sets these, and they mean nothing to activation.
		cmpopts.IgnoreFields(metav1.ObjectMeta{}, "ResourceVersion"),
		cmpopts.IgnoreTypes(metav1.TypeMeta{}),
		// Activation stamps a condition with the time it sets it.
		cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime"),
	}
}

func TestReconcile(t *testing.T) {
	fin := v1alpha1.FinalizerActivation

	type args struct {
		// lr is the name of the LockRevision to reconcile.
		lr       string
		objects  []client.Object
		packages map[string]*content.Package

		// notReady names the schemas the API server doesn't serve yet,
		// and says why.
		notReady map[string]string

		// applyErrs are errors applying objects controlled by the named
		// revisions.
		applyErrs map[string]error

		fns interceptor.Funcs
	}
	type want struct {
		r     reconcile.Result
		err   error
		world world
	}

	cases := map[string]struct {
		reason string
		// skip says why a case that exposes a suspected bug is skipped.
		skip string
		args args
		want want
	}{
		"LockRevisionNotFound": {
			reason: "We should return without error if the LockRevision doesn't exist.",
			args:   args{lr: "lock-2"},
			want:   want{r: reconcile.Result{}},
		},
		"GetLockRevisionError": {
			reason: "We should return an error if we can't get the LockRevision.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
				},
				fns: interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					if _, ok := obj.(*v1alpha1.LockRevision); ok {
						return errBoom
					}
					return c.Get(ctx, key, obj, opts...)
				}},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot get LockRevision"),
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"ListLockRevisionsError": {
			reason: "We should return an error if we can't list LockRevisions.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
				},
				fns: interceptor.Funcs{List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
					return errBoom
				}},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot list LockRevisions"),
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},

		// Starting.
		"AwaitingApproval": {
			reason: "A LockRevision whose desired state isn't Active awaits approval.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					lockRevision("lock-1", 1, withDesiredState(v1alpha1.LockRevisionInactive), withActive(v1alpha1.Pending(), t0)),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withDesiredState(v1alpha1.LockRevisionInactive), withActive(v1alpha1.AwaitingApproval(), t0)),
				}},
			},
		},
		"SupersededBeforeStarting": {
			reason: "A LockRevision no newer than the active one is superseded, and never starts.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-3", 3, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-3": lockRevision("lock-3", 3, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Superseded(), t0)),
				}},
			},
		},
		"PendingBehindActivating": {
			reason: "A LockRevision waits while another activates, and checks back because nothing watches for that to finish.",
			args: args{
				lr: "lock-3",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withActive(v1alpha1.Activating(), t0), withPhase(v1alpha1.PhaseHandOff)),
					lockRevision("lock-3", 3, withActive(v1alpha1.AwaitingApproval(), t0)),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Activating(), t0), withPhase(v1alpha1.PhaseHandOff)),
					"lock-3": lockRevision("lock-3", 3, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"PendingBehindContracting": {
			reason: "A LockRevision waits while another contracts the schemas it changed.",
			args: args{
				lr: "lock-3",
				objects: []client.Object{
					lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseContract)),
					lockRevision("lock-3", 3, withActive(v1alpha1.AwaitingApproval(), t0)),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseContract)),
					"lock-3": lockRevision("lock-3", 3, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"PendingBehindOlder": {
			reason: "A LockRevision waits for an older approved one to activate first.",
			args: args{
				lr: "lock-3",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
					lockRevision("lock-3", 3, withActive(v1alpha1.AwaitingApproval(), t0)),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Pending(), t0)),
					"lock-3": lockRevision("lock-3", 3, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"StartsFirst": {
			reason: "The first LockRevision starts expanding, with nothing before it to restore, and holds a finalizer so deleting it aborts it.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Pending(), t0)),
				},
			},
			want: want{
				r: reconcile.Result{Requeue: true},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withFinalizers(fin), withActive(v1alpha1.Activating(), t0), withPhase(v1alpha1.PhaseExpand)),
					},
					Events: []event.Event{event.Normal("Activate", "Started activating")},
				},
			},
		},
		"StartsOnActive": {
			reason: "A LockRevision that starts records the active one as what aborting restores, and forgets failures from an earlier activation.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withBase("lock-1"), withActive(v1alpha1.Pending(), t0), withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
				},
			},
			want: want{
				r: reconcile.Result{Requeue: true},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withBase("lock-1"), withFinalizers(fin), withActive(v1alpha1.Activating(), t0), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					Events: []event.Event{event.Normal("Activate", "Started activating")},
				},
			},
		},
		"StartsRecordsHandOffs": {
			reason: "A LockRevision that starts records what each package hands over from, other than the revision the previous LockRevision locks, so activation never loses track of it.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withBase("lock-1"), withPackages(providerA2), withActive(v1alpha1.Pending(), t0), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", Replaces: "provider-b"})),
					provider("provider-a"),
					provider("provider-b"),
					providerRevision("provider-b-1", v1.PackageRevisionActive),
					providerRevision("provider-a-2", v1.PackageRevisionInactive),
				},
			},
			want: want{
				r: reconcile.Result{Requeue: true},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withBase("lock-1"), withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", Replaces: "provider-b"}), withHandOffs(fromB)),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-b-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Events:        []event.Event{event.Normal("Activate", "Started activating")},
				},
			},
		},
		"AddFinalizerError": {
			reason: "We should return an error, and not start, if we can't add the finalizer that lets deletion abort activation.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Pending(), t0)),
				},
				fns: interceptor.Funcs{Update: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.UpdateOption) error {
					return errBoom
				}},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot add finalizer"),
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"DeletedBeforeStarting": {
			reason: "A LockRevision deleted before it starts has nothing to abort, so we should release it.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					lockRevision("lock-1", 1, withDeletion(), withFinalizers(fin, hold), withActive(v1alpha1.Pending(), t0)),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withDeletion(), withFinalizers(hold), withActive(v1alpha1.Pending(), t0)),
				}},
			},
		},
		"FailedReleases": {
			reason: "We should release a LockRevision that failed, in case releasing it when it failed didn't work.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withFinalizers(fin), withActive(v1alpha1.Failed(), t0), withPhase(v1alpha1.PhaseHandOff)),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Failed(), t0), withPhase(v1alpha1.PhaseHandOff)),
				}},
			},
		},
		"SupersededReleases": {
			reason: "We should release a LockRevision that was superseded.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withFinalizers(fin), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
				}},
			},
		},

		// Activating.
		"ExpandAppliesExpandedSchemas": {
			reason: "Expanding applies each changed schema as the old schema plus the fields the new one adds, controlled by the new revision, and waits for the API server to serve it.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}}},
				},
			},
		},
		"PreviousLockRevisionDeleted": {
			reason: "If someone deleted the LockRevision this one builds on, its packages have nothing to hand over from, so expanding installs each new schema whole.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
				},
			},
		},
		"OldRevisionDeleted": {
			reason: "If another package manager deleted a package's old revision, there's nothing to hand over from, so expanding installs each new schema whole.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
				packages: map[string]*content.Package{refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionInactive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
				},
			},
		},
		"StrayHandsOver": {
			reason: "A revision of the package that runs although no LockRevision locks it, for example because adoption couldn't fetch it, hands over like an old revision. Without a digest we can't tell what it installs, so the new schemas go in whole.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					controlledBy(providerRevision("provider-a-legacy", v1.PackageRevisionActive, validated()), provider("provider-a"), "xpkg.example.org/provider-a:v1.0.0", ""),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()), provider("provider-a"), "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
					service("provider-a", selecting("provider-a-legacy")),
				},
				packages: map[string]*content.Package{refA2: pkg(v1AndV2())},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-legacy": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-legacy")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
				},
			},
		},
		"StrayWithDigestStagesSchemas": {
			reason: "A stray revision pinned to a digest, for example one whose LockRevision someone deleted, hands over like an old revision, schemas staged.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-1", FromSource: "xpkg.example.org/provider-a", FromVersion: "v1.0.0", FromDigest: "sha256:a1"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					controlledBy(providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))), provider("provider-a"), "xpkg.example.org/provider-a:v1.0.0", "sha256:a1"),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()), provider("provider-a"), "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-1", FromSource: "xpkg.example.org/provider-a", FromVersion: "v1.0.0", FromDigest: "sha256:a1"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}}},
				},
			},
		},
		"StrayWaitsToStop": {
			reason: "A stray revision activation stopped stays what it hands over from, so the new runtime waits until the stray's runtime has stopped.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					controlledBy(providerRevision("provider-a-legacy", v1.PackageRevisionInactive, validated(), runtimeHealthy(t0.Add(-time.Hour))), provider("provider-a"), "xpkg.example.org/provider-a:v1.0.0", ""),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()), provider("provider-a"), "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
					service("provider-a", selecting("provider-a-legacy")),
				},
				packages: map[string]*content.Package{refA2: pkg(v1AndV2())},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-legacy": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-legacy")},
				},
			},
		},
		"StrayWithoutDigestRollsForward": {
			reason: "A LockRevision that hands over from a stray revision without a digest can't restore it, so missing the deadline rolls it forward.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					controlledBy(providerRevision("provider-a-legacy", v1.PackageRevisionInactive, validated(), runtimeStopped()), provider("provider-a"), "xpkg.example.org/provider-a:v1.0.0", ""),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")), provider("provider-a"), "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}), withFinalizers(fin),
							withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)),
							withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-legacy": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
				},
			},
		},
		"ReplacementContractsAfterCommit": {
			reason: "Commit deletes the replaced package, but contract still removes the versions the replaced package's schemas defined and the new ones don't.",
			args: args{
				lr: "lock-2",
				objects: append([]client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
				}, liveWidgets()...),
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v2Only())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				},
			},
		},
		"ExpandThenHandOffStopsOldRuntime": {
			reason: "Once the API server serves the expanded schemas, activation hands off. A provider without SafeHandoff stops its old runtime first.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}}},
				},
			},
		},
		"ReplacementExpandStagesSchemas": {
			reason: "A package that replaces another takes control of its schemas the way an upgrade does, applying the old schema plus the fields the new one adds.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					provider("provider-b"),
					providerRevision("provider-b-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-b", selecting("provider-b-1")),
				},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-b-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-b": selecting("provider-b-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-b", Versions: []string{"v1"}}},
				},
			},
		},
		"ReplacementHandOffStopsReplacedRuntime": {
			reason: "A package that replaces another hands over from its runtime. Without SafeHandoff the replaced runtime stops first, so two providers never reconcile the same APIs at once.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					provider("provider-b"),
					providerRevision("provider-b-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-b", selecting("provider-b-1")),
				},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-b-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-b": selecting("provider-b-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-b", Versions: []string{"v1"}}},
				},
			},
		},
		"ReplacementAbortRestoresReplaced": {
			reason: "Aborting a replacement restores the replaced package's runtime, points its Service back at it, and gives it back control of its schemas.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					provider("provider-b"),
					providerRevision("provider-b-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
					service("provider-b", selecting("provider-b-1")),
				},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB),
							withActive(v1alpha1.Failed().WithMessage(`Provider provider-a: Package runtime health is "False" with message: crashloop`), t0),
							withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-b-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2"), "provider-b": selecting("provider-b-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-b-1", Owner: "provider-b", Versions: []string{"v1"}}},
					Events:        []event.Event{event.Warning("Activate", errors.New(`Provider provider-a: Package runtime health is "False" with message: crashloop`))},
				},
			},
		},
		"ReplacementCommitStopsReplaced": {
			reason: "Committing a replacement leaves the replaced runtime stopped. Its package is deleted.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					provider("provider-b"),
					providerRevision("provider-b-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerB1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withHandOffs(fromB), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-b-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Committed")},
				},
			},
		},
		"HandOffThroughCommit": {
			reason: "Once every new runtime is ready, activation promotes schemas, composes, and commits once every changed package is healthy. Committing supersedes the previous LockRevision and releases this one.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Committed")},
				},
			},
		},
		"CommitWaitsForHealthyPackages": {
			reason: "Activation doesn't commit until every package it changes is healthy.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
				},
			},
		},
		"CommitPointsEveryProviderServiceAtItsRevision": {
			reason: "Committing points every provider's Service at the revision the LockRevision locks, including providers it didn't change, and ignores a provider with no Service.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1, providerB1, providerD1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2, providerB1, providerD1), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
					service("provider-b", map[string]string{v1.LabelRevision: "provider-b-0", "app": "provider-b"}),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1, providerB1, providerD1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2, providerB1, providerD1), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors: map[string]map[string]string{
						"provider-a": selecting("provider-a-2"),
						"provider-b": selecting("provider-b-1"),
					},
					Events: []event.Event{event.Normal("Activate", "Activation finished: Committed")},
				},
			},
		},
		"CommitLeavesSchemasToContract": {
			reason: "A LockRevision whose schemas drop versions commits, supersedes the previous LockRevision, then contracts. It keeps its finalizer until it finishes contracting.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Committed")},
				},
			},
		},
		"ComposeActivatesConfigurations": {
			reason: "Composing applies the objects of changed packages that don't define APIs, controlled by the new revision, and activates new configuration revisions. Committing deactivates the old ones.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(configC1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(configC2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCompose), withPrevious("lock-1")),
					configuration("config-c"),
					configurationRevision("config-c-1", v1.PackageRevisionActive, validated()),
					configurationRevision("config-c-2", v1.PackageRevisionInactive, validated()),
				},
				packages: map[string]*content.Package{refC1: pkg(composition("comp-c")), refC2: pkg(composition("comp-c"))},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(configC1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(configC2), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"config-c-1": v1.PackageRevisionInactive, "config-c-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "Composition", Name: "comp-c", Controller: "config-c-2", Owner: "config-c"}},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Committed")},
				},
			},
		},
		"DeadlineAbortsReversibleActivation": {
			reason: "A runtime that isn't ready by the deadline aborts a LockRevision that can abort. Aborting restores the old runtime, points the Service back at it, gives the old revision back control of its schemas, and releases the LockRevision.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Failed().WithMessage(`Provider provider-a: Package runtime health is "False" with message: crashloop`), t0),
							withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-1", Owner: "provider-a", Versions: []string{"v1"}}},
					Events:        []event.Event{event.Warning("Activate", errors.New(`Provider provider-a: Package runtime health is "False" with message: crashloop`))},
				},
			},
		},
		"DeadlineAbortsWithMissingRuntimeConfig": {
			reason: "Aborting mustn't depend on the runtime config the failing change references. A provider whose runtime config doesn't exist still aborts, and its Service points back at the old runtime.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					func() *v1.Provider {
						p := provider("provider-a")
						p.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: "does-not-exist"}
						return p
					}(),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Failed().WithMessage(`Provider provider-a: Package runtime health is "False" with message: crashloop`), t0),
							withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-1", Owner: "provider-a", Versions: []string{"v1"}}},
					Events:        []event.Event{event.Warning("Activate", errors.New(`Provider provider-a: Package runtime health is "False" with message: crashloop`))},
				},
			},
		},
		"DeadlineRollsIrreversibleActivationForward": {
			reason: "A LockRevision whose expanded schemas added fields can't abort, because the old runtime would drop them. Missing the deadline records why, and rolls it forward.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AddsField())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin),
							withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)),
							withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
				},
			},
		},
		"RollingForwardFinishesDegraded": {
			reason: "A LockRevision that rolls forward hands every runtime over at once, then commits without waiting for its packages to be healthy, and becomes active as Degraded.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseHandOff), withPrevious("lock-1"),
						withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Degraded().WithMessage("Provider provider-a: crashloop"), t0),
							withPhase(v1alpha1.PhaseDone), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Degraded")},
				},
			},
		},
		"RollingForwardLeavesOldVersions": {
			reason: "A LockRevision that rolled forward may run runtimes that can't convert what's stored, so it doesn't contract its schemas.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1"),
						withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Degraded().WithMessage("Provider provider-a: crashloop"), t0),
							withPhase(v1alpha1.PhaseDone), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Degraded")},
				},
			},
		},
		"DeadlineAbortsOnError": {
			reason: "An error past the deadline aborts a LockRevision that can abort. When no changed package is unhealthy, the LockRevision itself takes the blame.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(configC1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(configC2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					configuration("config-c"),
					configurationRevision("config-c-1", v1.PackageRevisionActive, validated()),
					configurationRevision("config-c-2", v1.PackageRevisionInactive, validated()),
				},
				packages:  map[string]*content.Package{refC1: pkg(v1Only()), refC2: pkg(v1AndV2())},
				applyErrs: map[string]error{"config-c-2": errBoom},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(configC1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(configC2),
							withActive(v1alpha1.Failed().WithMessage("LockRevision lock-2: boom"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "boom"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"config-c-1": v1.PackageRevisionActive, "config-c-2": v1.PackageRevisionInactive},
					Applied: []applied{
						{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "config-c-2", Owner: "config-c", Versions: []string{"v1"}},
						{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "config-c-1", Owner: "config-c", Versions: []string{"v1"}},
					},
					Events: []event.Event{event.Warning("Activate", errors.New("LockRevision lock-2: boom"))},
				},
			},
		},
		"ErrorWhileRollingForwardWaits": {
			reason: "A LockRevision that's already rolling forward keeps retrying an error past the deadline.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
						withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages:  map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				applyErrs: map[string]error{"provider-a-2": errBoom},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}}},
				},
			},
		},
		"DeadlineBeforeHandOffBlamesTheStage": {
			reason: "A LockRevision that misses its deadline while expanding should blame what expanding waits for. Its new runtimes haven't started, so they aren't why it failed.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Failed().WithMessage("LockRevision lock-2: waiting for CustomResourceDefinition widgets.example.org to be established"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "waiting for CustomResourceDefinition widgets.example.org to be established"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied: []applied{
						{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}},
						{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-1", Owner: "provider-a", Versions: []string{"v1"}},
					},
					Events: []event.Event{event.Warning("Activate", errors.New("LockRevision lock-2: waiting for CustomResourceDefinition widgets.example.org to be established"))},
				},
			},
		},
		"DeletionAbortsReversibleActivation": {
			reason: "Deleting a LockRevision that can abort aborts it, and releases it so the deletion finishes.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(fin, hold), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(hold),
							withActive(v1alpha1.Failed().WithMessage("LockRevision lock-2: the LockRevision was deleted"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "the LockRevision was deleted"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-1", Owner: "provider-a", Versions: []string{"v1"}}},
					Events:        []event.Event{event.Warning("Activate", errors.New("LockRevision lock-2: the LockRevision was deleted"))},
				},
			},
		},
		"DeletionRollsIrreversibleActivationForward": {
			reason: "Deleting a LockRevision that has promoted schemas can't abort it, so it finishes activating without waiting, and becomes active as Degraded.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(fin, hold), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhasePromote), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(hold),
							withActive(v1alpha1.Degraded().WithMessage("LockRevision lock-2: the LockRevision was deleted"), t0),
							withPhase(v1alpha1.PhaseDone), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "the LockRevision was deleted"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1", "v2"}}},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Degraded")},
				},
			},
		},
		"DeletionWhileRollingForward": {
			reason: "Deleting a LockRevision that's already rolling forward lets it finish, and keeps the failures that made it roll forward.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(fin, hold), withActive(v1alpha1.Activating(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1"),
						withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(hold),
							withActive(v1alpha1.Degraded().WithMessage("Provider provider-a: crashloop"), t0),
							withPhase(v1alpha1.PhaseDone), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-2")},
					Events:        []event.Event{event.Normal("Activate", "Activation finished: Degraded")},
				},
			},
		},
		"RootDeletionAborts": {
			reason: "Deleting a root package the LockRevision changes aborts it.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					deletedProvider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Failed().WithMessage("LockRevision lock-2: Provider provider-a was deleted"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "Provider provider-a was deleted"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-1", Owner: "provider-a", Versions: []string{"v1"}}},
					Events:        []event.Event{event.Warning("Activate", errors.New("LockRevision lock-2: Provider provider-a was deleted"))},
				},
			},
		},
		"DependencyDeletionDoesNotAbort": {
			reason: "Deleting a package the package manager installed as a dependency doesn't abort the LockRevision.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(installedBy(providerA1, v1alpha1.InstalledByPackageManager)), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(installedBy(providerA2, v1alpha1.InstalledByPackageManager)), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					deletedProvider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to be established"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(installedBy(providerA1, v1alpha1.InstalledByPackageManager)), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(installedBy(providerA2, v1alpha1.InstalledByPackageManager)), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v1"}}},
				},
			},
		},
		"MissingRevisionAborts": {
			reason: "A LockRevision aborts if a revision it changes to doesn't exist, for example because a user deleted it.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					service("provider-a", selecting("provider-a-1")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2),
							withActive(v1alpha1.Failed().WithMessage("LockRevision lock-2: Provider provider-a or its revision doesn't exist"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "Provider provider-a or its revision doesn't exist"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive},
					Selectors:     map[string]map[string]string{"provider-a": selecting("provider-a-1")},
					Events:        []event.Event{event.Warning("Activate", errors.New("LockRevision lock-2: Provider provider-a or its revision doesn't exist"))},
				},
			},
		},
		"LoadErrorWaits": {
			reason: "Activation waits if it can't load what a LockRevision changes, for example because it can't fetch a package.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
				},
			},
		},
		"LoadErrorAfterDeletionFails": {
			reason: "A deleted LockRevision whose changes can't be loaded can't tell what to restore, so it fails and lets the deletion finish.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(fin, hold), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withDeletion(), withFinalizers(hold),
							withActive(v1alpha1.Failed().WithMessage("cannot fetch Provider provider-a: boom"), t0),
							withPhase(v1alpha1.PhaseExpand), withPrevious("lock-1"),
							withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "the LockRevision was deleted"})),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
				},
			},
		},
		"UnknownPhase": {
			reason: "We should return an error for a phase we don't know.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase("Bogus"), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: want{
				err: errors.New(`unknown activation phase "Bogus"`),
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-time.Minute)), withPhase("Bogus"), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
				},
			},
		},

		// Finishing.
		"CommittedSupersedesPrevious": {
			reason: "A committed LockRevision supersedes the one it built on, in case committing failed to, then releases its finalizer.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withFinalizers(fin), withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Superseded(), t0), withPhase(v1alpha1.PhaseDone)),
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
				}},
			},
		},
		"CommittedLeavesNewerPrevious": {
			reason: "A committed LockRevision doesn't supersede the one it built on if that one has since been reused, and is newer.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-1", 3, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-2")),
					lockRevision("lock-2", 2, withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
				},
			},
			want: want{
				world: world{LockRevisions: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 3, withActive(v1alpha1.Committed(), t0), withPhase(v1alpha1.PhaseDone), withPrevious("lock-2")),
					"lock-2": lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
				}},
			},
		},
		"ContractWaits": {
			reason: "Contracting migrates stored objects, applies the new schemas whole, and waits for the API server to serve them.",
			args: args{
				lr: "lock-2",
				objects: append([]client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
				}, liveWidgets()...),
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to serve the new schema"},
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				},
			},
		},
		"ContractFinishes": {
			reason: "Once the API server serves the contracted schemas, the LockRevision is done, and releases its finalizer.",
			args: args{
				lr: "lock-2",
				objects: append([]client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
				}, liveWidgets()...),
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Committed(), t0.Add(-time.Minute)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
				},
			},
		},
		"ContractGivesUpAfterDeadline": {
			reason: "Contracting only removes what the new schemas no longer use, so past the deadline the LockRevision gives up rather than block the next one, and says why.",
			args: args{
				lr: "lock-2",
				objects: append([]client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
				}, liveWidgets()...),
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
				notReady: map[string]string{"widgets.example.org": "waiting for CustomResourceDefinition widgets.example.org to serve the new schema"},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Committed(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
					Events:        []event.Event{event.Warning("Contract", errors.New("cannot finish contracting schemas: waiting for CustomResourceDefinition widgets.example.org to serve the new schema"))},
				},
			},
		},
		"ContractGivesUpOnErrorAfterDeadline": {
			reason: "Past the deadline, an error contracting gives up too, and the warning says what the error was.",
			args: args{
				lr: "lock-2",
				objects: append([]client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Committed(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseContract), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
				}, liveWidgets()...),
				packages:  map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
				applyErrs: map[string]error{"provider-a-2": errBoom},
			},
			want: want{
				world: world{
					LockRevisions: map[string]*v1alpha1.LockRevision{
						"lock-1": lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Superseded(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone)),
						"lock-2": lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Committed(), t0.Add(-11*time.Minute)), withPhase(v1alpha1.PhaseDone), withPrevious("lock-1")),
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Applied:       []applied{{Kind: "CustomResourceDefinition", Name: "widgets.example.org", Controller: "provider-a-2", Owner: "provider-a", Versions: []string{"v2"}}},
					Events:        []event.Event{event.Warning("Contract", errors.New("cannot finish contracting schemas: boom"))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			server, c := newClient(tc.args.fns, tc.args.objects...)
			var got []applied
			a := &MockApplier{
				Applier:   apply.New(c, ns),
				MockApply: NewMockApplyFn(&got, tc.args.applyErrs),
				MockReady: NewMockReadyFn(tc.args.notReady),
			}
			rec := &MockRecorder{}
			r := newReconciler(c, &MockFetcher{MockFetch: NewMockFetchFn(tc.args.packages)}, a, rec)

			res, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: tc.args.lr}})

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, res); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want, +got:\n%s", tc.reason, diff)
			}
			w := observe(t, server)
			w.Applied = got
			w.Events = rec.Events
			if diff := cmp.Diff(tc.want.world, w, worldOpts()...); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want world, +got world:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestCommitOrder(t *testing.T) {
	fin := v1alpha1.FinalizerActivation

	type args struct {
		objects  []client.Object
		packages map[string]*content.Package
	}

	cases := map[string]struct {
		reason string
		args   args
		want   []string
	}{
		"CommitThenSupersedeThenRelease": {
			reason: "Committing must record that the LockRevision committed before superseding the previous one, so one is always active. It releases its finalizer last.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v1AndV2())},
			},
			want: []string{
				"status lock-2: Committed, phase Done",
				"status lock-1: Superseded, phase Done",
				"update lock-2: finalizers []",
			},
		},
		"ContractingKeepsFinalizer": {
			reason: "A LockRevision that has schemas to contract commits and supersedes the previous one, but keeps its finalizer.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed(), t0.Add(-time.Hour)), withPhase(v1alpha1.PhaseDone)),
					lockRevision("lock-2", 2, withPackages(providerA2), withFinalizers(fin), withActive(v1alpha1.Activating(), t0.Add(-5*time.Minute)), withPhase(v1alpha1.PhaseCommit), withPrevious("lock-1")),
					provider("provider-a"),
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-2*time.Minute))),
					service("provider-a", selecting("provider-a-2")),
				},
				packages: map[string]*content.Package{refA1: pkg(v1Only()), refA2: pkg(v2Only())},
			},
			want: []string{
				"status lock-2: Committed, phase Contract",
				"status lock-1: Superseded, phase Done",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var writes []string
			_, c := newClient(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if lr, ok := obj.(*v1alpha1.LockRevision); ok {
						writes = append(writes, fmt.Sprintf("update %s: finalizers %v", lr.GetName(), lr.GetFinalizers()))
					}
					return c.Update(ctx, obj, opts...)
				},
				SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					if lr, ok := obj.(*v1alpha1.LockRevision); ok {
						writes = append(writes, fmt.Sprintf("status %s: %s, phase %s", lr.GetName(), lr.GetCondition(v1alpha1.TypeActive).Reason, lr.Status.Phase))
					}
					return c.SubResource(sub).Update(ctx, obj, opts...)
				},
			}, tc.args.objects...)
			var got []applied
			a := &MockApplier{
				Applier:   apply.New(c, ns),
				MockApply: NewMockApplyFn(&got, nil),
				MockReady: NewMockReadyFn(nil),
			}
			r := newReconciler(c, &MockFetcher{MockFetch: NewMockFetchFn(tc.args.packages)}, a, &MockRecorder{})

			if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "lock-2"}}); err != nil {
				t.Fatalf("r.Reconcile(...): %v", err)
			}
			if diff := cmp.Diff(tc.want, writes); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNext(t *testing.T) {
	cases := map[string]struct {
		reason string
		p      v1alpha1.ActivationPhase
		want   v1alpha1.ActivationPhase
	}{
		"Expand":   {reason: "Handing off follows expanding.", p: v1alpha1.PhaseExpand, want: v1alpha1.PhaseHandOff},
		"HandOff":  {reason: "Promoting follows handing off.", p: v1alpha1.PhaseHandOff, want: v1alpha1.PhasePromote},
		"Promote":  {reason: "Composing follows promoting.", p: v1alpha1.PhasePromote, want: v1alpha1.PhaseCompose},
		"Compose":  {reason: "Committing follows composing.", p: v1alpha1.PhaseCompose, want: v1alpha1.PhaseCommit},
		"Commit":   {reason: "Contracting follows committing.", p: v1alpha1.PhaseCommit, want: v1alpha1.PhaseContract},
		"Contract": {reason: "Done follows contracting.", p: v1alpha1.PhaseContract, want: v1alpha1.PhaseDone},
		"Done":     {reason: "Done is the last phase.", p: v1alpha1.PhaseDone, want: v1alpha1.PhaseDone},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := next(tc.p)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nnext(%q): -want, +got:\n%s", tc.reason, tc.p, diff)
			}
		})
	}
}

func TestReversible(t *testing.T) {
	cases := map[string]struct {
		reason string
		a      *activation
		want   bool
	}{
		"Expanding": {
			reason: "A LockRevision that's expanding without adding fields can abort.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand)),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
			want: true,
		},
		"HandingOff": {
			reason: "A LockRevision that's handing off without adding fields can abort.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseHandOff)),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
			want: true,
		},
		"NewAPI": {
			reason: "Installing an API that didn't exist adds no fields to an existing one, so the LockRevision can abort.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand)),
				changes: []*change{{toPkg: pkg(v1AndV2())}},
			},
			want: true,
		},
		"StrayWithoutDigest": {
			reason: "A LockRevision that hands over from a revision nobody pinned to a digest can't restore it, so it only rolls forward.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand), withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"})),
				changes: []*change{{toPkg: pkg(v1AndV2())}},
			},
		},
		"Promoting": {
			reason: "A LockRevision that has started promoting schemas only rolls forward.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhasePromote)),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
		},
		"Composing": {
			reason: "A LockRevision that has started applying Compositions only rolls forward.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseCompose)),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
		},
		"Committing": {
			reason: "A LockRevision that's committing only rolls forward.",
			a: &activation{
				lr: lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseCommit)),
			},
		},
		"Adopted": {
			reason: "An adopted LockRevision's revisions ran before it activated, so there's nothing to restore.",
			a: &activation{
				lr:      lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand), withOrigin(v1alpha1.LockRevisionAdopted)),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
		},
		"ApprovedBreakingChange": {
			reason: "A LockRevision with approved breaking schema changes only rolls forward.",
			a: &activation{
				lr: lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand),
					withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange})),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
		},
		"ApprovedManualActivation": {
			reason: "Approving a change because its package activates manually doesn't stop a LockRevision aborting.",
			a: &activation{
				lr: lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand),
					withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", NeedsApproval: v1alpha1.ApprovalManualActivationPolicy})),
				changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}},
			},
			want: true,
		},
		"AddsFields": {
			reason: "Once expanding adds fields, an old runtime would drop them when it writes, so the LockRevision only rolls forward.",
			a: &activation{
				lr: lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseExpand)),
				changes: []*change{
					{toPkg: pkg(composition("comp-c"))},
					{fromPkg: pkg(v1Only()), toPkg: pkg(v1AddsField())},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := reversible(tc.a)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nreversible(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRollingForward(t *testing.T) {
	cases := map[string]struct {
		reason string
		lr     *v1alpha1.LockRevision
		want   bool
	}{
		"NoFailures": {
			reason: "A LockRevision without failures isn't rolling forward.",
			lr:     lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseHandOff)),
		},
		"Failures": {
			reason: "A LockRevision with failures that's still activating is rolling forward.",
			lr:     lockRevision("lock-2", 2, withPhase(v1alpha1.PhaseHandOff), withFailures(v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"})),
			want:   true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := rollingForward(tc.lr)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nrollingForward(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestCommitted(t *testing.T) {
	cases := map[string]struct {
		reason string
		lr     *v1alpha1.LockRevision
		want   xpv2.Condition
	}{
		"Committed": {
			reason: "A LockRevision that finished activating without failures committed.",
			lr:     lockRevision("lock-2", 2),
			want:   v1alpha1.Committed(),
		},
		"Degraded": {
			reason: "A LockRevision that rolled forward is Degraded, and says which packages failed.",
			lr: lockRevision("lock-2", 2, withFailures(
				v1alpha1.PackageFailure{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"},
				v1alpha1.PackageFailure{Kind: plan.KindFunction, Name: "function-f", Message: "oomkilled"},
			)),
			want: v1alpha1.Degraded().WithMessage("Provider provider-a: crashloop; Function function-f: oomkilled"),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := committed(tc.lr)
			if diff := cmp.Diff(tc.want, got, cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime")); diff != "" {
				t.Errorf("\n%s\ncommitted(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestContracts(t *testing.T) {
	cases := map[string]struct {
		reason string
		a      *activation
		want   bool
	}{
		"RemovesVersion": {
			reason: "A changed schema that drops a version needs contracting.",
			a:      &activation{changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v2Only())}}},
			want:   true,
		},
		"AddsVersion": {
			reason: "A changed schema that only adds a version removes nothing.",
			a:      &activation{changes: []*change{{fromPkg: pkg(v1Only()), toPkg: pkg(v1AndV2())}}},
		},
		"NewAPI": {
			reason: "A new API has nothing to contract.",
			a:      &activation{changes: []*change{{toPkg: pkg(v2Only())}}},
		},
		"NotASchema": {
			reason: "Only schemas contract.",
			a:      &activation{changes: []*change{{fromPkg: pkg(composition("comp-c"), composition("comp-old")), toPkg: pkg(composition("comp-c"))}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := contracts(tc.a)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\ncontracts(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestFind(t *testing.T) {
	xrd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v2",
		"kind":       "CompositeResourceDefinition",
		"metadata":   map[string]any{"name": "widgets.example.org"},
	}}

	type args struct {
		p *content.Package
		o *unstructured.Unstructured
	}

	cases := map[string]struct {
		reason string
		args   args
		want   *unstructured.Unstructured
	}{
		"NoPackage": {
			reason: "There's nothing to find in a package that doesn't exist.",
			args:   args{o: v1Only()},
		},
		"SameKindAndName": {
			reason: "We should find an object of the same kind and name, whatever its version.",
			args:   args{p: pkg(composition("comp-c"), v1Only()), o: v2Only()},
			want:   v1Only(),
		},
		"DifferentKind": {
			reason: "An object of the same name but a different kind isn't the same object.",
			args:   args{p: pkg(xrd), o: v1Only()},
		},
		"DifferentName": {
			reason: "An object of the same kind but a different name isn't the same object.",
			args:   args{p: pkg(composition("comp-c")), o: composition("comp-old")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := find(tc.args.p, tc.args.o)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nfind(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDescribe(t *testing.T) {
	cases := map[string]struct {
		reason string
		fs     []v1alpha1.PackageFailure
		want   string
	}{
		"None": {
			reason: "No failures describe as nothing.",
			want:   "",
		},
		"Several": {
			reason: "Each failure is described by its kind, name, and message, separated by semicolons.",
			fs: []v1alpha1.PackageFailure{
				{Kind: plan.KindProvider, Name: "provider-a", Message: "crashloop"},
				{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "the LockRevision was deleted"},
			},
			want: "Provider provider-a: crashloop; LockRevision lock-2: the LockRevision was deleted",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := describe(tc.fs)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\ndescribe(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestExpired(t *testing.T) {
	cases := map[string]struct {
		reason string
		lr     *v1alpha1.LockRevision
		want   bool
	}{
		"BeforeDeadline": {
			reason: "A LockRevision that started activating less than the deadline ago hasn't expired.",
			lr:     lockRevision("lock-2", 2, withActive(v1alpha1.Activating(), t0.Add(-deadline+time.Second))),
		},
		"AtDeadline": {
			reason: "A LockRevision expires only once the deadline has passed.",
			lr:     lockRevision("lock-2", 2, withActive(v1alpha1.Activating(), t0.Add(-deadline))),
		},
		"AfterDeadline": {
			reason: "A LockRevision that started activating more than the deadline ago has expired.",
			lr:     lockRevision("lock-2", 2, withActive(v1alpha1.Activating(), t0.Add(-deadline-time.Second))),
			want:   true,
		},
		"SinceCommitting": {
			reason: "A committed LockRevision's deadline to contract runs from when it committed.",
			lr:     lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0.Add(-time.Minute))),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(nil, nil, nil, nil)
			got := r.expired(tc.lr)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nr.expired(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestShouldAbort(t *testing.T) {
	deleted := metav1.NewTime(t0)
	deletedPkg := &unstructured.Unstructured{}
	deletedPkg.SetDeletionTimestamp(&deleted)

	cases := map[string]struct {
		reason string
		a      *activation
		want   string
	}{
		"Activating": {
			reason: "A LockRevision whose packages exist and that nobody deleted shouldn't abort.",
			a: &activation{
				lr:      lockRevision("lock-2", 2),
				changes: []*change{{key: plan.KeyOf(providerA2), to: providerA2, pkg: &unstructured.Unstructured{}}},
			},
		},
		"Deleted": {
			reason: "Deleting a LockRevision aborts it.",
			a:      &activation{lr: lockRevision("lock-2", 2, withDeletion())},
			want:   "the LockRevision was deleted",
		},
		"Missing": {
			reason: "A package or revision the LockRevision changes going missing aborts it.",
			a: &activation{
				lr:      lockRevision("lock-2", 2),
				missing: []plan.Key{plan.KeyOf(functionF2), plan.KeyOf(providerA2)},
			},
			want: "Function function-f or its revision doesn't exist",
		},
		"RootDeleted": {
			reason: "Deleting a root the LockRevision changes aborts it.",
			a: &activation{
				lr:      lockRevision("lock-2", 2),
				changes: []*change{{key: plan.KeyOf(providerA2), to: providerA2, pkg: deletedPkg}},
			},
			want: "Provider provider-a was deleted",
		},
		"DependencyDeleted": {
			reason: "Deleting a dependency the package manager installed doesn't abort the LockRevision.",
			a: &activation{
				lr:      lockRevision("lock-2", 2),
				changes: []*change{{key: plan.KeyOf(providerB1), to: providerB1, pkg: deletedPkg}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(nil, nil, nil, nil)
			got := r.shouldAbort(tc.a)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nr.shouldAbort(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestFailures(t *testing.T) {
	type args struct {
		objects []client.Object
		a       *activation
		msg     string
	}
	type want struct {
		fs  []v1alpha1.PackageFailure
		err error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"UnhealthyPackages": {
			reason: "Each changed package whose new revision isn't healthy failed.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("crashloop")),
					functionRevision("function-f-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0)),
					configurationRevision("config-c-2", v1.PackageRevisionActive, invalid("bad package")),
				},
				a: &activation{
					lr: lockRevision("lock-2", 2),
					changes: []*change{
						{key: plan.KeyOf(configC2), to: configC2},
						{key: plan.KeyOf(functionF2), to: functionF2},
						{key: plan.KeyOf(providerA2), to: providerA2},
					},
				},
				msg: "waiting for provider-a-2 to be ready",
			},
			want: want{fs: []v1alpha1.PackageFailure{
				{Kind: plan.KindConfiguration, Name: "config-c", Message: `Package revision health is "False" with message: bad package`},
				{Kind: plan.KindProvider, Name: "provider-a", Message: `Package runtime health is "False" with message: crashloop`},
			}},
		},
		"NoUnhealthyPackages": {
			reason: "When every changed package is healthy, the LockRevision itself failed, for the supplied reason.",
			args: args{
				objects: []client.Object{
					functionRevision("function-f-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0)),
				},
				a: &activation{
					lr:      lockRevision("lock-2", 2),
					changes: []*change{{key: plan.KeyOf(functionF2), to: functionF2}},
				},
				msg: "waiting for CustomResourceDefinition widgets.example.org to be established",
			},
			want: want{fs: []v1alpha1.PackageFailure{
				{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "waiting for CustomResourceDefinition widgets.example.org to be established"},
			}},
		},
		"GetRevisionError": {
			reason: "We should return an error if we can't get a changed package's new revision.",
			args: args{
				a: &activation{
					lr:      lockRevision("lock-2", 2),
					changes: []*change{{key: plan.KeyOf(functionF2), to: functionF2}},
				},
			},
			want: want{err: errors.Wrap(errors.New(`functionrevisions.pkg.crossplane.io "function-f-2" not found`), "cannot get Function revision function-f-2")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, nil, nil, nil)
			got, err := r.failures(context.Background(), tc.args.a, tc.args.msg)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.failures(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.fs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.failures(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSupersede(t *testing.T) {
	type args struct {
		objects []client.Object
		fns     interceptor.Funcs
		lr      *v1alpha1.LockRevision
	}
	type want struct {
		err error
		lrs map[string]*v1alpha1.LockRevision
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoPrevious": {
			reason: "A LockRevision that didn't build on another has nothing to supersede.",
			args: args{
				lr: lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0)),
			},
		},
		"PreviousDeleted": {
			reason: "A previous LockRevision that someone deleted has nothing to supersede.",
			args: args{
				lr: lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPrevious("lock-1")),
			},
		},
		"GetPreviousError": {
			reason: "We should return an error if we can't get the previous LockRevision.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0)),
				},
				fns: interceptor.Funcs{Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
					return errBoom
				}},
				lr: lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPrevious("lock-1")),
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot get previous LockRevision lock-1"),
				lrs: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Committed(), t0)),
				},
			},
		},
		"Supersedes": {
			reason: "We should supersede the active LockRevision a committed one built on.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 1, withActive(v1alpha1.Degraded(), t0)),
				},
				lr: lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPrevious("lock-1")),
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 1, withActive(v1alpha1.Superseded(), t0)),
			}},
		},
		"PreviousNotActive": {
			reason: "We shouldn't supersede a previous LockRevision that isn't active, for example because it was reused and awaits approval.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 3, withActive(v1alpha1.AwaitingApproval(), t0)),
				},
				lr: lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPrevious("lock-1")),
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 3, withActive(v1alpha1.AwaitingApproval(), t0)),
			}},
		},
		"PreviousNewer": {
			reason: "We shouldn't supersede a previous LockRevision that was reused, and is now newer.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-1", 3, withActive(v1alpha1.Committed(), t0)),
				},
				lr: lockRevision("lock-2", 2, withActive(v1alpha1.Committed(), t0), withPrevious("lock-1")),
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 3, withActive(v1alpha1.Committed(), t0)),
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(tc.args.fns, tc.args.objects...)
			r := newReconciler(c, nil, nil, nil)
			err := r.supersede(context.Background(), tc.args.lr)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.supersede(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			got := observe(t, server).LockRevisions
			if diff := cmp.Diff(tc.want.lrs, got, worldOpts()...); diff != "" {
				t.Errorf("\n%s\nr.supersede(...): -want LockRevisions, +got LockRevisions:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRemoveReplaced(t *testing.T) {
	type args struct {
		objects []client.Object
		lr      *v1alpha1.LockRevision
	}
	type want struct {
		err      error
		packages []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"HandedOverFromReplaced": {
			reason: "A package whose runtime another package took over is deleted.",
			args: args{
				objects: []client.Object{provider("provider-a"), provider("provider-b")},
				lr:      lockRevision("lock-2", 2, withHandOffs(fromB)),
			},
			want: want{packages: []string{"provider-a"}},
		},
		"PlannedReplacement": {
			reason: "A package the package manager planned to replace is deleted, even if it had no runtime to hand over from.",
			args: args{
				objects: []client.Object{provider("provider-a"), provider("provider-b")},
				lr:      lockRevision("lock-2", 2, withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-b", ReplacedBy: "provider-a"})),
			},
			want: want{packages: []string{"provider-a"}},
		},
		"HandedOverFromStray": {
			reason: "A package that hands over from its own stray revision stays.",
			args: args{
				objects: []client.Object{provider("provider-a")},
				lr:      lockRevision("lock-2", 2, withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"})),
			},
			want: want{packages: []string{"provider-a"}},
		},
		"ReplacedAlreadyGone": {
			reason: "A replaced package that was already deleted is fine.",
			args: args{
				objects: []client.Object{provider("provider-a")},
				lr:      lockRevision("lock-2", 2, withHandOffs(fromB)),
			},
			want: want{packages: []string{"provider-a"}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, nil, nil, nil)
			err := r.removeReplaced(context.Background(), &activation{lr: tc.args.lr})
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.removeReplaced(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			ps := &v1.ProviderList{}
			if err := server.List(context.Background(), ps); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(ps.Items))
			for _, p := range ps.Items {
				got = append(got, p.GetName())
			}
			if diff := cmp.Diff(tc.want.packages, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.removeReplaced(...): -want Providers, +got Providers:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestHandOffs(t *testing.T) {
	gadgets := func() *unstructured.Unstructured {
		o := widgets(version("v1", true, "a"))
		o.SetName("gadgets.example.org")
		return o
	}
	pa := provider("provider-a")
	replaces := withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", To: "xpkg.example.org/provider-a:v2.0.0", Replaces: "provider-b"})

	type args struct {
		objects  []client.Object
		packages map[string]*content.Package
		lr       *v1alpha1.LockRevision
		previous *v1alpha1.LockRevision
	}
	type want struct {
		err      error
		handOffs []v1alpha1.HandOff
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Upgrade": {
			reason: "A package whose old revision the previous LockRevision locks hands over from it, so there's nothing to record.",
			args: args{
				objects:  []client.Object{pa, providerRevision("provider-a-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerA1)),
			},
		},
		"PlannedReplacement": {
			reason: "A package the package manager planned to replace another hands over from the replaced package's revision, without fetching either package.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2), replaces),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
			want: want{handOffs: []v1alpha1.HandOff{fromB}},
		},
		"PlannedReplacementGone": {
			reason: "A replaced package that no longer exists has no runtime to hand over from.",
			args: args{
				objects:  []client.Object{pa, providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2), replaces),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
		},
		"UnrecordedReplacement": {
			reason: "A LockRevision reused for a rollback doesn't record replacements, so a new package that defines an API of a removed package the package manager installed replaces it.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
			want: want{handOffs: []v1alpha1.HandOff{fromB}},
		},
		"UnrecordedReplacementOfUserPackage": {
			reason: "A package a user installed is never replaced, so a user can remove one package and install another that defines the same API.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				packages: map[string]*content.Package{refB1: pkg(v1Only()), refA2: pkg(v1AndV2())},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(installedBy(providerB1, v1alpha1.InstalledByUser))),
			},
		},
		"NoSharedAPI": {
			reason: "A removed package that defines none of a new package's APIs isn't replaced by it.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				packages: map[string]*content.Package{refB1: pkg(gadgets()), refA2: pkg(v1AndV2())},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
		},
		"RemovedPackageUnfetchable": {
			reason: "A removed package we can't fetch isn't replaced, rather than blocking activation.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				packages: map[string]*content.Package{refA2: pkg(v1AndV2())},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
		},
		"NewPackageUnfetchable": {
			reason: "We should return an error if we can't fetch a new package to tell whether it replaces a removed one.",
			args: args{
				objects:  []client.Object{pa, provider("provider-b"), providerRevision("provider-b-1", v1.PackageRevisionActive), providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				packages: map[string]*content.Package{refB1: pkg(v1Only())},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerB1)),
			},
			want: want{err: cmpopts.AnyError},
		},
		"Stray": {
			reason: "A new package hands over from an active revision its package controls that no LockRevision locks. Without a digest, nothing records what it runs.",
			args: args{
				objects: []client.Object{
					pa,
					controlledBy(providerRevision("provider-a-legacy", v1.PackageRevisionActive), pa, "xpkg.example.org/provider-a:v1.0.0", ""),
					controlledBy(providerRevision("provider-a-other", v1.PackageRevisionInactive), pa, "xpkg.example.org/provider-a:v0.9.0", ""),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionInactive), pa, "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
					providerRevision("provider-a-uncontrolled", v1.PackageRevisionActive),
				},
				lr: lockRevision("lock-2", 2, withPackages(providerA2)),
			},
			want: want{handOffs: []v1alpha1.HandOff{{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-legacy"}}},
		},
		"StrayWithDigest": {
			reason: "A package whose locked old revision no longer exists hands over from a stray revision, recording the digest it's pinned to.",
			args: args{
				objects: []client.Object{
					pa,
					controlledBy(providerRevision("provider-a-0", v1.PackageRevisionActive), pa, "xpkg.example.org/provider-a:v1.0.0", "sha256:a0"),
					controlledBy(providerRevision("provider-a-2", v1.PackageRevisionInactive), pa, "xpkg.example.org/provider-a:v2.0.0", "sha256:a2"),
				},
				lr:       lockRevision("lock-2", 2, withPackages(providerA2)),
				previous: lockRevision("lock-1", 1, withPackages(providerA1)),
			},
			want: want{handOffs: []v1alpha1.HandOff{{Kind: plan.KindProvider, Name: "provider-a", FromPackage: "provider-a", FromRevision: "provider-a-0", FromSource: "xpkg.example.org/provider-a", FromVersion: "v1.0.0", FromDigest: "sha256:a0"}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, &MockFetcher{MockFetch: NewMockFetchFn(tc.args.packages)}, nil, nil)
			got, err := r.handOffs(context.Background(), tc.args.lr, tc.args.previous)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.handOffs(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.handOffs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.handOffs(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPrune(t *testing.T) {
	controlledBy := func(name, rev string) *unstructured.Unstructured {
		o := composition(name)
		o.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "pkg.crossplane.io/v1", Kind: "ConfigurationRevision", Name: rev, UID: types.UID(rev), Controller: new(true)}})
		return o
	}
	webhook := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingWebhookConfiguration",
		"metadata":   map[string]any{"name": "webhooks"},
	}}
	pkgObj := &unstructured.Unstructured{}
	pkgObj.SetAPIVersion(plan.APIVersion)
	pkgObj.SetKind(plan.KindConfiguration)
	pkgObj.SetName("config-c")
	pkgObj.SetUID("config-c")
	fromRev := configurationRevision("config-c-1", v1.PackageRevisionActive)
	fromRev.SetGroupVersionKind(v1.ConfigurationRevisionGroupVersionKind)

	type args struct {
		objects []client.Object
		fns     interceptor.Funcs
		c       *change
	}
	type want struct {
		err  error
		left []string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NewPackage": {
			reason: "A package that didn't exist before has nothing to prune.",
			args: args{
				objects: []client.Object{controlledBy("comp-c", "config-c-1")},
				c:       &change{toPkg: pkg(composition("comp-c"))},
			},
			want: want{left: []string{"comp-c"}},
		},
		"Prunes": {
			reason: "Objects the old revision installed and controls, that the new revision doesn't install, are deleted. Objects the new revision installs, objects another controller controls, schemas, and objects we can't name stay.",
			args: args{
				objects: []client.Object{
					controlledBy("comp-c", "config-c-1"),
					controlledBy("comp-old", "config-c-1"),
					controlledBy("comp-taken", "config-c-9"),
				},
				c: &change{
					pkg:     pkgObj,
					fromRev: fromRev,
					fromPkg: pkg(v1Only(), webhook, composition("comp-c"), composition("comp-old"), composition("comp-taken"), composition("comp-gone")),
					toPkg:   pkg(composition("comp-c")),
				},
			},
			want: want{left: []string{"comp-c", "comp-taken"}},
		},
		"GetError": {
			reason: "We should return an error if we can't get an object to prune.",
			args: args{
				objects: []client.Object{controlledBy("comp-old", "config-c-1")},
				fns: interceptor.Funcs{Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
					return errBoom
				}},
				c: &change{
					pkg:     pkgObj,
					fromRev: fromRev,
					fromPkg: pkg(composition("comp-old")),
					toPkg:   pkg(),
				},
			},
			want: want{
				err:  errors.Wrap(errBoom, "cannot get Composition comp-old"),
				left: []string{"comp-old"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(tc.args.fns, tc.args.objects...)
			r := newReconciler(c, nil, apply.New(c, ns), nil)
			err := r.prune(context.Background(), tc.args.c)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.prune(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			l := &unstructured.UnstructuredList{}
			l.SetAPIVersion("apiextensions.crossplane.io/v1")
			l.SetKind("CompositionList")
			if err := server.List(context.Background(), l); err != nil {
				t.Fatal(err)
			}
			left := make([]string, 0, len(l.Items))
			for _, o := range l.Items {
				left = append(left, o.GetName())
			}
			if diff := cmp.Diff(tc.want.left, left, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.prune(...): -want remaining Compositions, +got remaining Compositions:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRelease(t *testing.T) {
	fin := v1alpha1.FinalizerActivation

	type args struct {
		lr  *v1alpha1.LockRevision
		fns interceptor.Funcs
	}
	type want struct {
		err error
		lrs map[string]*v1alpha1.LockRevision
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NoFinalizer": {
			reason: "A LockRevision without the finalizer needs no update.",
			args: args{
				lr: lockRevision("lock-1", 1, withFinalizers(hold)),
				fns: interceptor.Funcs{Update: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.UpdateOption) error {
					return errBoom
				}},
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 1, withFinalizers(hold)),
			}},
		},
		"Releases": {
			reason: "We should remove only the activation finalizer.",
			args: args{
				lr: lockRevision("lock-1", 1, withFinalizers(hold, fin)),
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 1, withFinalizers(hold)),
			}},
		},
		"AlreadyGone": {
			reason: "A LockRevision the API server says is gone is released.",
			args: args{
				lr: lockRevision("lock-1", 1, withFinalizers(fin)),
				fns: interceptor.Funcs{Update: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.UpdateOption) error {
					return kerrors.NewNotFound(schema.GroupResource{}, "lock-1")
				}},
			},
			want: want{lrs: map[string]*v1alpha1.LockRevision{
				"lock-1": lockRevision("lock-1", 1, withFinalizers(fin)),
			}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't remove the finalizer.",
			args: args{
				lr: lockRevision("lock-1", 1, withFinalizers(fin)),
				fns: interceptor.Funcs{Update: func(_ context.Context, _ client.WithWatch, _ client.Object, _ ...client.UpdateOption) error {
					return errBoom
				}},
			},
			want: want{
				err: errors.Wrap(errBoom, "cannot remove finalizer"),
				lrs: map[string]*v1alpha1.LockRevision{
					"lock-1": lockRevision("lock-1", 1, withFinalizers(fin)),
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(tc.args.fns, tc.args.lr)
			r := newReconciler(c, nil, nil, nil)
			err := r.release(context.Background(), tc.args.lr)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.release(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.lrs, observe(t, server).LockRevisions, worldOpts()...); diff != "" {
				t.Errorf("\n%s\nr.release(...): -want LockRevisions, +got LockRevisions:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSetDesiredState(t *testing.T) {
	type args struct {
		rev v1.PackageRevision
		s   v1.PackageRevisionDesiredState
		err error
	}
	type want struct {
		err   error
		patch string
		typ   types.PatchType
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"PatchesWhateverTheCopySays": {
			reason: "We should patch the desired state even if our copy of the revision already has it, because our copy may be stale.",
			args: args{
				rev: providerRevision("provider-a-1", v1.PackageRevisionInactive),
				s:   v1.PackageRevisionInactive,
			},
			want: want{patch: `{"spec":{"desiredState":"Inactive"}}`, typ: types.MergePatchType},
		},
		"Activates": {
			reason: "We should merge patch only the desired state.",
			args: args{
				rev: functionRevision("function-f-2", v1.PackageRevisionInactive),
				s:   v1.PackageRevisionActive,
			},
			want: want{patch: `{"spec":{"desiredState":"Active"}}`, typ: types.MergePatchType},
		},
		"PatchError": {
			reason: "We should return an error if we can't patch the revision.",
			args: args{
				rev: functionRevision("function-f-2", v1.PackageRevisionInactive),
				s:   v1.PackageRevisionActive,
				err: errBoom,
			},
			want: want{
				err:   errors.Wrap(errBoom, "cannot set function-f-2 to Active"),
				patch: `{"spec":{"desiredState":"Active"}}`,
				typ:   types.MergePatchType,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var patch string
			var typ types.PatchType
			c := &test.MockClient{MockPatch: func(_ context.Context, obj client.Object, p client.Patch, _ ...client.PatchOption) error {
				b, err := p.Data(obj)
				if err != nil {
					t.Fatal(err)
				}
				patch, typ = string(b), p.Type()
				return tc.args.err
			}}
			r := newReconciler(c, nil, nil, nil)
			err := r.setDesiredState(context.Background(), tc.args.rev, tc.args.s)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.setDesiredState(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.patch, patch); diff != "" {
				t.Errorf("\n%s\nr.setDesiredState(...): -want patch, +got patch:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.typ, typ); diff != "" {
				t.Errorf("\n%s\nr.setDesiredState(...): -want patch type, +got patch type:\n%s", tc.reason, diff)
			}
		})
	}
}
