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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"

	xpv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

var errBoom = errors.New("boom")

// t0 is when each test starts.
var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

const (
	ns = "crossplane-system"

	// Activation timings in tests. A test advances its clock by tick
	// between reconciles.
	deadline = time.Minute
	readyFor = 20 * time.Second
	tick     = 5 * time.Second

	fin = v1alpha1.FinalizerActivation

	// hold is a finalizer that keeps a deleted LockRevision around after
	// activation releases it, so a test can see what activation did to it.
	hold = "example.org/hold"
)

// Locked packages. Provider a upgrades from 1 to 2. Providers b and c are
// members of a family that upgrade with it.
var (
	providerA1 = locked(plan.KindProvider, "provider-a", "1", v1alpha1.InstalledByUser)
	providerA2 = locked(plan.KindProvider, "provider-a", "2", v1alpha1.InstalledByUser)
	providerB0 = locked(plan.KindProvider, "provider-b", "0", v1alpha1.InstalledByPackageManager)
	providerB1 = locked(plan.KindProvider, "provider-b", "1", v1alpha1.InstalledByPackageManager)
	providerB2 = locked(plan.KindProvider, "provider-b", "2", v1alpha1.InstalledByPackageManager)
	providerC1 = locked(plan.KindProvider, "provider-c", "1", v1alpha1.InstalledByPackageManager)
	providerC2 = locked(plan.KindProvider, "provider-c", "2", v1alpha1.InstalledByPackageManager)
	providerD1 = locked(plan.KindProvider, "provider-d", "1", v1alpha1.InstalledByPackageManager)
	providerD2 = locked(plan.KindProvider, "provider-d", "2", v1alpha1.InstalledByPackageManager)
	functionF1 = locked(plan.KindFunction, "function-f", "1", v1alpha1.InstalledByUser)
	configC1   = locked(plan.KindConfiguration, "config-c", "1", v1alpha1.InstalledByUser)
	configC2   = locked(plan.KindConfiguration, "config-c", "2", v1alpha1.InstalledByUser)
)

func locked(kind, name, version string, by v1alpha1.InstalledBy) v1alpha1.LockedPackage {
	return v1alpha1.LockedPackage{
		APIVersion:  plan.APIVersion,
		Kind:        kind,
		Name:        name,
		InstalledBy: by,
		Source:      "xpkg.example.org/" + name,
		Version:     "v" + version,
		Digest:      "sha256:" + name + version,
		Revision:    name + "-" + version,
	}
}

// ref returns the reference activation fetches a locked package at.
func ref(p v1alpha1.LockedPackage) string { return plan.Ref(p.Source, p.Digest) }

type lrModifier func(lr *v1alpha1.LockRevision)

func lockRevision(name string, revision int64, ms ...lrModifier) *v1alpha1.LockRevision {
	lr := &v1alpha1.LockRevision{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name)},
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

func withBase(name string) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Base = name }
}

func withChanges(cs ...v1alpha1.PackageChange) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Changes = cs }
}

func withOrigin(o v1alpha1.LockRevisionOrigin) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Origin = o }
}

func withDesiredState(s v1alpha1.LockRevisionDesiredState) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.DesiredState = s }
}

// withActive sets the Active condition, as it was set at t0.
func withActive(c xpv2.Condition) lrModifier {
	return func(lr *v1alpha1.LockRevision) {
		c.LastTransitionTime = metav1.NewTime(t0)
		lr.SetConditions(c)
	}
}

func withPhase(p v1alpha1.ActivationPhase) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Phase = p }
}

// withProgress records that activation last made progress at the supplied
// time.
func withProgress(at time.Time) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.ProgressTime = &metav1.Time{Time: at} }
}

func withOnFailure(a v1alpha1.FailureAction) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.OnFailure = a }
}

func withHandOffs(hos ...v1alpha1.HandOff) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.HandOffs = hos }
}

func withFinalizers(fs ...string) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.SetFinalizers(fs) }
}

// withDeletion marks a LockRevision deleted at t0. The fake API server needs
// a finalizer to keep it.
func withDeletion() lrModifier {
	return func(lr *v1alpha1.LockRevision) {
		lr.SetDeletionTimestamp(&metav1.Time{Time: t0})
		if len(lr.GetFinalizers()) == 0 {
			lr.SetFinalizers([]string{hold})
		}
	}
}

// committed is a LockRevision that committed at t0, locking the supplied
// packages.
func committed(name string, revision int64, ps ...v1alpha1.LockedPackage) *v1alpha1.LockRevision {
	return lockRevision(name, revision, withPackages(ps...), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin))
}

// handOff returns a hand-off of a package from a revision of a package.
func handOff(to v1alpha1.LockedPackage, from *v1alpha1.LockedPackage) v1alpha1.HandOff {
	ho := v1alpha1.HandOff{Kind: to.Kind, Name: to.Name}
	if from != nil {
		ho.From = &v1alpha1.HandOffRevision{Package: from.Name, Revision: from.Revision}
	}
	return ho
}

// pkgObject returns the package a locked package names.
func pkgObject(p v1alpha1.LockedPackage) client.Object {
	var o client.Object
	switch p.Kind {
	case plan.KindProvider:
		o = &v1.Provider{}
	case plan.KindFunction:
		o = &v1.Function{}
	case plan.KindConfiguration:
		o = &v1.Configuration{}
	}
	o.SetName(p.Name)
	o.SetUID(types.UID(p.Name))
	return o
}

// revision returns the revision a locked package names, controlled by its
// package, with the supplied desired state. Its revision controller has
// validated it.
func revision(p v1alpha1.LockedPackage, ds v1.PackageRevisionDesiredState, cs ...xpv2.Condition) v1.PackageRevision {
	var r v1.PackageRevision
	switch p.Kind {
	case plan.KindProvider:
		r = &v1.ProviderRevision{}
	case plan.KindFunction:
		r = &v1.FunctionRevision{}
	case plan.KindConfiguration:
		r = &v1.ConfigurationRevision{}
	}
	r.SetName(p.Revision)
	r.SetUID(types.UID(p.Revision))
	r.SetGeneration(1)
	r.SetLabels(map[string]string{v1.LabelParentPackage: p.Name})
	r.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: plan.APIVersion, Kind: p.Kind, Name: p.Name, UID: types.UID(p.Name), Controller: new(true)}})
	r.GetPackageRevisionSpec().Package = p.Source + ":" + p.Version
	r.GetPackageRevisionSpec().DesiredState = ds
	r.SetConditions(append([]xpv2.Condition{v1.RevisionHealthy()}, cs...)...)
	return r
}

// withRefs records the objects a revision installs, as the revision
// controller would.
func withRefs(r v1.PackageRevision, objs ...*unstructured.Unstructured) v1.PackageRevision {
	for _, o := range objs {
		r.GetPackageRevisionStatus().ObjectRefs = append(r.GetPackageRevisionStatus().ObjectRefs, xpv2.TypedReference{APIVersion: o.GetAPIVersion(), Kind: o.GetKind(), Name: o.GetName()})
	}
	return r
}

func healthy(since time.Time) xpv2.Condition {
	c := v1.RuntimeHealthy().WithObservedGeneration(1)
	c.LastTransitionTime = metav1.NewTime(since)
	return c
}

func stopped() xpv2.Condition {
	return v1.RuntimeStopped().WithObservedGeneration(1)
}

// service returns the Service of a provider, selecting a revision.
func service(provider, rev string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       ns,
			Name:            provider,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: provider, UID: types.UID(provider), Controller: new(true)}},
		},
		Spec: corev1.ServiceSpec{Selector: map[string]string{v1.LabelRevision: rev}},
	}
}

// crd returns the CRD a provider installs, serving the supplied versions.
func crd(name string, vs ...map[string]any) *unstructured.Unstructured {
	versions := make([]any, 0, len(vs))
	for _, v := range vs {
		versions = append(versions, v)
	}
	plural, group, _ := strings.Cut(name, ".")
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"group":    group,
			"names":    map[string]any{"kind": "Widget", "listKind": "WidgetList", "plural": plural, "singular": plural[:len(plural)-1]},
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
			"type":       "object",
			"properties": map[string]any{"spec": map[string]any{"type": "object", "properties": props}},
		}},
	}
}

func composition(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v1",
		"kind":       "Composition",
		"metadata":   map[string]any{"name": name},
		"spec":       map[string]any{"compositeTypeRef": map[string]any{"apiVersion": "example.org/v1", "kind": "XWidget"}},
	}}
}

func pkg(objs ...*unstructured.Unstructured) *content.Package {
	return &content.Package{Objects: objs}
}

// Schemas of the widgets API provider a installs. Moving from widgetsV1 to
// each of the others is a different kind of schema change.
func widgetsV1() *unstructured.Unstructured {
	return crd("widgets.example.org", version("v1", true, "a"))
}

// widgetsV1AddsField adds a field to v1.
func widgetsV1AddsField() *unstructured.Unstructured {
	return crd("widgets.example.org", version("v1", true, "a", "b"))
}

// widgetsV2 replaces v1 with v2, which contracting removes.
func widgetsV2() *unstructured.Unstructured {
	return crd("widgets.example.org", version("v2", true, "a"))
}

// owned returns a copy of an object as activation applies it: controlled by a
// revision, and owned by a package.
func owned(o *unstructured.Unstructured, rev, pkg v1alpha1.LockedPackage) *unstructured.Unstructured {
	out := o.DeepCopy()
	out.SetOwnerReferences([]metav1.OwnerReference{
		{APIVersion: v1.SchemeGroupVersion.String(), Kind: rev.Kind + "Revision", Name: rev.Revision, UID: types.UID(rev.Revision), Controller: new(true), BlockOwnerDeletion: new(true)},
		{APIVersion: v1.SchemeGroupVersion.String(), Kind: pkg.Kind, Name: pkg.Name, UID: types.UID(pkg.Name)},
	})
	return out
}

func newScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, extv1.AddToScheme, xpv1.AddToScheme, extv1alpha1.AddToScheme, v1.AddToScheme, v1alpha1.AddToScheme, v1beta1.AddToScheme} {
		if err := add(s); err != nil {
			panic(err)
		}
	}
	return s
}

// newServer returns a fake API server that stores the supplied objects.
//
// The fake API server doesn't know the schemas of Crossplane's types, so it
// can't merge a server-side apply of part of one. Activation only applies the
// desired state of a revision, so we treat that apply as a merge patch.
func newServer(objs ...client.Object) client.WithWatch {
	server := fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(objs...).
		WithStatusSubresource(&v1alpha1.LockRevision{}, &extv1.CustomResourceDefinition{}, &v1.ProviderRevision{}, &v1.FunctionRevision{}, &v1.ConfigurationRevision{}).
		Build()
	return interceptor.NewClient(server, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if patch.Type() != types.ApplyPatchType || !strings.HasSuffix(obj.GetObjectKind().GroupVersionKind().Kind, "Revision") {
				return c.Patch(ctx, obj, patch, opts...)
			}
			b, err := json.Marshal(obj)
			if err != nil {
				return err
			}
			return c.Patch(ctx, obj, client.RawPatch(types.MergePatchType, b))
		},
	})
}

// A fakeApplier applies objects by writing what activation applies over
// whatever the fake API server has, as server-side apply does for its only
// writer. It computes desired objects as activation does, and records what
// it applies.
type fakeApplier struct {
	*apply.Applier

	client  client.Client
	applied []applied
	err     map[string]error
	ready   map[string]string
}

func newFakeApplier(c client.Client) *fakeApplier {
	return &fakeApplier{Applier: apply.New(c, ns), client: c, err: map[string]error{}, ready: map[string]string{}}
}

func (a *fakeApplier) Apply(ctx context.Context, o *unstructured.Unstructured) error {
	s := summarise(o)
	if err := a.err[s.Controller]; err != nil {
		return err
	}
	a.applied = append(a.applied, s)
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(o.GroupVersionKind())
	err := a.client.Get(ctx, types.NamespacedName{Name: o.GetName()}, live)
	if kerrors.IsNotFound(err) {
		return a.client.Create(ctx, o.DeepCopy())
	}
	if err != nil {
		return err
	}
	live.SetLabels(o.GetLabels())
	live.SetAnnotations(o.GetAnnotations())
	live.SetOwnerReferences(o.GetOwnerReferences())
	live.Object["spec"] = o.Object["spec"]
	return a.client.Update(ctx, live)
}

// Ready reports the API server serves every schema, except those ready
// names, for which it says what it waits for.
func (a *fakeApplier) Ready(_ context.Context, o *unstructured.Unstructured) (bool, string, error) {
	if msg, ok := a.ready[o.GetName()]; ok {
		return false, msg, nil
	}
	return true, "", nil
}

// An applied object, summarised as what activation chooses about it: which
// object, which revision controls it, which package owns it, and for a schema
// which versions it serves and which fields its first version has.
type applied struct {
	Kind       string
	Name       string
	Controller string
	Owner      string
	Versions   []string
	Fields     []string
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
	for i, v := range vs {
		name, _, _ := unstructured.NestedString(v.(map[string]any), "name")
		s.Versions = append(s.Versions, name)
		if i > 0 {
			continue
		}
		props, _, _ := unstructured.NestedMap(v.(map[string]any), "schema", "openAPIV3Schema", "properties", "spec", "properties")
		s.Fields = slices.Sorted(maps.Keys(props))
	}
	return s
}

// A recorder records events.
type recorder struct {
	events []event.Event
}

func (r *recorder) Event(_ runtime.Object, e event.Event)      { r.events = append(r.events, e) }
func (r *recorder) WithAnnotations(_ ...string) event.Recorder { return r }

// reconcileAll reconciles every LockRevision once, oldest first, as their
// controller would when something they wait on changes.
func reconcileAll(t *testing.T, r *Reconciler, c client.Client) []error {
	t.Helper()
	l := &v1alpha1.LockRevisionList{}
	if err := c.List(context.Background(), l); err != nil {
		t.Fatalf("cannot list LockRevisions: %v", err)
	}
	slices.SortFunc(l.Items, func(a, b v1alpha1.LockRevision) int { return int(a.Spec.Revision - b.Spec.Revision) })
	var errs []error
	for _, lr := range l.Items {
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: lr.GetName()}}); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// A Rollout is how a revision's runtime behaves.
type Rollout struct {
	// Crashloops is true if the runtime never becomes healthy.
	Crashloops bool

	// StopsAfter is how long the runtime takes to stop once its revision
	// is inactive.
	StopsAfter time.Duration
}

// A runtimes controller stands in for the runtime and revision controllers.
// It runs each active revision's runtime, reports its health, and stops each
// inactive revision's runtime. It records which revisions it started, and
// any provider that ran two revisions at once.
type runtimes struct {
	rollouts map[string]Rollout
	external bool

	// stopping is when each inactive revision's runtime stops.
	stopping map[string]time.Time

	// running are the revisions whose runtimes run, and uids the UID of the
	// revision each runs for.
	running map[string]bool
	uids    map[string]types.UID

	starts   map[string]int
	overlaps map[string]bool
}

func newRuntimes(rollouts map[string]Rollout) *runtimes {
	return &runtimes{rollouts: rollouts, stopping: map[string]time.Time{}, running: map[string]bool{}, uids: map[string]types.UID{}, starts: map[string]int{}, overlaps: map[string]bool{}}
}

// observe the runtimes that run when the world starts. Each has started once.
func (rt *runtimes) observe(t *testing.T, c client.Client) {
	t.Helper()
	for _, rev := range revisions(t, c) {
		if _, ok := rev.(v1.PackageRevisionWithRuntime); ok && rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			rt.running[rev.GetName()] = true
			rt.uids[rev.GetName()] = rev.GetUID()
			rt.starts[rev.GetName()] = 1
		}
	}
}

// step runs and stops runtimes as their revisions' desired states say.
func (rt *runtimes) step(t *testing.T, c client.Client, now time.Time) {
	t.Helper()
	ctx := context.Background()
	revs := revisions(t, c)

	// Deleting a revision deletes its runtime, even if someone creates the
	// revision again.
	for name := range rt.running {
		if !slices.ContainsFunc(revs, func(r v1.PackageRevision) bool { return r.GetName() == name && r.GetUID() == rt.uids[name] }) {
			delete(rt.running, name)
			delete(rt.stopping, name)
		}
	}

	for _, rev := range revs {
		if _, ok := rev.(v1.PackageRevisionWithRuntime); !ok {
			continue
		}
		name := rev.GetName()
		r := rt.rollouts[name]
		cur := rev.GetCondition(v1.TypeRuntimeHealthy)
		var want xpv2.Condition
		switch {
		case rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive:
			delete(rt.stopping, name)
			if !rt.running[name] {
				rt.running[name] = true
				rt.uids[name] = rev.GetUID()
				rt.starts[name]++
			}
			want = v1.RuntimeHealthy()
			if r.Crashloops {
				want = v1.RuntimeUnhealthy().WithMessage("crashlooping")
			}
		case rt.running[name]:
			if _, ok := rt.stopping[name]; !ok {
				rt.stopping[name] = now.Add(r.StopsAfter)
			}
			if now.Before(rt.stopping[name]) {
				continue
			}
			delete(rt.running, name)
			want = v1.RuntimeStopped()
		default:
			want = v1.RuntimeStopped()
		}
		if rt.external {
			// An external controller reports nothing about an
			// inactive revision, nor which generation it reports on.
			if want.Reason == v1.ReasonRuntimeStopped {
				continue
			}
		} else {
			want = want.WithObservedGeneration(rev.GetGeneration())
		}
		if cur.Equal(want) {
			continue
		}
		want.LastTransitionTime = metav1.NewTime(now)
		rev.SetConditions(want)
		if err := c.Status().Update(ctx, rev); err != nil {
			t.Fatalf("cannot update the status of revision %s: %v", name, err)
		}
	}

	// A provider whose revisions both run overlaps.
	running := map[string]int{}
	for name := range rt.running {
		running[name[:strings.LastIndex(name, "-")]]++
	}
	for p, n := range running {
		if n > 1 {
			rt.overlaps[p] = true
		}
	}
}

func revisions(t *testing.T, c client.Client) []v1.PackageRevision {
	t.Helper()
	var out []v1.PackageRevision
	for _, l := range []v1.PackageRevisionList{&v1.ProviderRevisionList{}, &v1.FunctionRevisionList{}, &v1.ConfigurationRevisionList{}} {
		if err := c.List(context.Background(), l); err != nil {
			t.Fatalf("cannot list revisions: %v", err)
		}
		out = append(out, l.GetRevisions()...)
	}
	return out
}

// A world is what activation changes, summarised.
type world struct {
	// LockRevisions are each LockRevision's state.
	LockRevisions map[string]summary

	// DesiredStates of each revision.
	DesiredStates map[string]v1.PackageRevisionDesiredState

	// Selectors are which revision each provider's Service selects.
	Selectors map[string]string

	// Controllers are which revision controls each object activation
	// applied.
	Controllers map[string]string

	// Fields are the fields of the first version of each CRD activation
	// applied, and Versions its versions.
	Fields   map[string][]string
	Versions map[string][]string

	// Starts are how many times each revision's runtime started, for
	// those that started more than once, and Overlaps the providers whose
	// runtimes ran two revisions at once.
	Starts   map[string]int
	Overlaps []string
}

// A summary of a LockRevision's state.
type summary struct {
	Active    string
	Phase     v1alpha1.ActivationPhase
	OnFailure v1alpha1.FailureAction
	Failures  []string
	Finalizer bool
	Deleting  bool
}

// observe the world.
func observe(t *testing.T, c client.Client, rt *runtimes) world {
	t.Helper()
	ctx := context.Background()
	w := world{
		LockRevisions: map[string]summary{},
		DesiredStates: map[string]v1.PackageRevisionDesiredState{},
		Selectors:     map[string]string{},
		Controllers:   map[string]string{},
		Fields:        map[string][]string{},
		Versions:      map[string][]string{},
		Starts:        map[string]int{},
	}

	l := &v1alpha1.LockRevisionList{}
	if err := c.List(ctx, l); err != nil {
		t.Fatalf("cannot list LockRevisions: %v", err)
	}
	for _, lr := range l.Items {
		s := summary{
			Active:    string(lr.GetCondition(v1alpha1.TypeActive).Reason),
			Phase:     lr.Status.Phase,
			OnFailure: lr.Status.OnFailure,
			Finalizer: meta.FinalizerExists(&lr, fin),
			Deleting:  meta.WasDeleted(&lr),
		}
		for _, f := range lr.Status.Failures {
			s.Failures = append(s.Failures, f.Kind+"/"+f.Name)
		}
		w.LockRevisions[lr.GetName()] = s
	}

	for _, rev := range revisions(t, c) {
		w.DesiredStates[rev.GetName()] = rev.GetPackageRevisionSpec().DesiredState
	}

	svcs := &corev1.ServiceList{}
	if err := c.List(ctx, svcs, client.InNamespace(ns)); err != nil {
		t.Fatalf("cannot list Services: %v", err)
	}
	for _, s := range svcs.Items {
		w.Selectors[s.GetName()] = s.Spec.Selector[v1.LabelRevision]
	}

	crds := &extv1.CustomResourceDefinitionList{}
	if err := c.List(ctx, crds); err != nil {
		t.Fatalf("cannot list CRDs: %v", err)
	}
	for _, crd := range crds.Items {
		if ref := metav1.GetControllerOf(&crd); ref != nil {
			w.Controllers["CustomResourceDefinition/"+crd.GetName()] = ref.Name
		}
		for i, v := range crd.Spec.Versions {
			w.Versions[crd.GetName()] = append(w.Versions[crd.GetName()], v.Name)
			if i == 0 && v.Schema != nil && v.Schema.OpenAPIV3Schema != nil {
				w.Fields[crd.GetName()] = slices.Sorted(maps.Keys(v.Schema.OpenAPIV3Schema.Properties["spec"].Properties))
			}
		}
	}
	comps := &unstructured.UnstructuredList{}
	comps.SetAPIVersion("apiextensions.crossplane.io/v1")
	comps.SetKind("CompositionList")
	if err := c.List(ctx, comps); err != nil {
		t.Fatalf("cannot list Compositions: %v", err)
	}
	for _, comp := range comps.Items {
		if ref := metav1.GetControllerOf(&comp); ref != nil {
			w.Controllers["Composition/"+comp.GetName()] = ref.Name
		}
	}

	if rt != nil {
		for name, n := range rt.starts {
			if n > 1 {
				w.Starts[name] = n
			}
		}
		w.Overlaps = slices.Sorted(maps.Keys(rt.overlaps))
	}
	return w
}

// fetcher serves the supplied packages by reference, and fails to fetch any
// other.
func fetcher(pkgs map[string]*content.Package) content.Fetcher {
	return content.FetcherFn(func(_ context.Context, ref string, _ ...string) (*content.Package, error) {
		if p, ok := pkgs[ref]; ok {
			return p, nil
		}
		return nil, errors.Errorf("cannot fetch %s: %v", ref, errBoom)
	})
}

// clock is a clock a test advances.
type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func (c *clock) String() string { return fmt.Sprint(c.now.Sub(t0)) }

// imageConfigs finds no ImageConfigs.
func imageConfigs() *xpkgfake.MockConfigStore {
	return &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)}
}

// widgetsV1AndV2 adds v2, and stores objects at it. It adds no fields to v1.
func widgetsV1AndV2() *unstructured.Unstructured {
	return crd("widgets.example.org", version("v1", false, "a"), version("v2", true, "a"))
}

// safe returns a provider revision that can hand off safely.
func safe(r v1.PackageRevision) v1.PackageRevision {
	r.GetPackageRevisionStatus().Capabilities = []string{pkgmetav1.ProviderCapabilitySafeHandoff}
	return r
}

func withFailures(fs ...v1alpha1.PackageFailure) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Failures = fs }
}

func withMigration(m *v1alpha1.Migration) lrModifier {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Migration = m }
}
