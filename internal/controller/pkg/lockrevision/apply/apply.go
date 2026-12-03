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

// Package apply applies the objects packages install, with server-side
// apply, as the one writer of those objects.
package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/ssa"
)

// FieldOwner is the field manager the LockRevision package manager applies a
// package's objects with.
const FieldOwner = "pkg.crossplane.io/lock-revision"

// servicePort is the port a provider's Service serves webhooks on.
const servicePort = 9443

// An Applier applies the objects a package installs.
type Applier struct {
	client    client.Client
	upgrader  ssa.ManagedFieldsUpgrader
	owner     string
	namespace string
}

// An Option configures an Applier.
type Option func(a *Applier)

// WithManagedFieldsUpgrader takes over the fields of existing objects with the
// supplied upgrader. By default the Applier takes them over for its field
// owner.
func WithManagedFieldsUpgrader(u ssa.ManagedFieldsUpgrader) Option {
	return func(a *Applier) {
		a.upgrader = u
	}
}

// WithFieldOwner applies objects as the supplied field manager. By default the
// Applier applies them as FieldOwner.
func WithFieldOwner(owner string) Option {
	return func(a *Applier) {
		a.owner = owner
	}
}

// Namespace returns the namespace package runtimes run in.
func (a *Applier) Namespace() string { return a.namespace }

// New returns an Applier that runs package runtimes in the supplied namespace.
func New(c client.Client, namespace string, o ...Option) *Applier {
	a := &Applier{client: c, owner: FieldOwner, namespace: namespace}
	for _, fn := range o {
		fn(a)
	}
	if a.upgrader == nil {
		a.upgrader = ssa.NewPatchingManagedFieldsUpgrader(c, ssa.ExactMatch(a.owner))
	}
	return a
}

// Desired returns the object a revision should apply: the supplied object,
// controlled by the revision and owned by its package, with any webhook
// pointed at the Service the package controls.
func (a *Applier) Desired(ctx context.Context, o *unstructured.Unstructured, rev v1.PackageRevision, pkg client.Object) (*unstructured.Unstructured, error) {
	out := o.DeepCopy()

	ctrl := meta.AsController(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))
	owner := meta.AsOwner(meta.TypedReferenceTo(pkg, pkg.GetObjectKind().GroupVersionKind()))
	out.SetOwnerReferences([]metav1.OwnerReference{ctrl, owner})

	if out.GroupVersionKind().GroupKind() == content.MRD && !IsActiveMRD(out) {
		live := &extv1alpha1.ManagedResourceDefinition{}
		err := a.client.Get(ctx, types.NamespacedName{Name: out.GetName()}, live)
		if resource.IgnoreNotFound(err) != nil {
			return nil, errors.Wrapf(err, "cannot get ManagedResourceDefinition %s", out.GetName())
		}
		SetMRDState(out, err == nil && live.Spec.State.IsActive())
	}

	if !NeedsCA(out) {
		return out, nil
	}
	ca, err := a.webhookCA(ctx, pkg.GetName())
	if err != nil {
		return nil, err
	}

	// A provider's runtime config may name its Service, so we point
	// webhooks at the Service the provider controls rather than one named
	// after it. The runtime controller creates that Service before the TLS
	// certificate we just read. A provider controls no Service when an
	// external controller runs its runtime, and that controller must serve
	// webhooks at the Service named after the provider.
	svcs, err := ProviderServices(ctx, a.client, a.namespace, pkg.GetName())
	if err != nil {
		return nil, err
	}
	svc := pkg.GetName()
	if len(svcs) > 0 {
		svc = svcs[0].GetName()
	}
	kind := pkg.GetObjectKind().GroupVersionKind().Kind
	if err := InjectWebhook(out, ca, kind, pkg.GetName(), svc, a.namespace); err != nil {
		return nil, err
	}
	return out, nil
}

// IsActiveMRD returns true if an MRD's state is Active.
func IsActiveMRD(o *unstructured.Unstructured) bool {
	s, _, _ := unstructured.NestedString(o.Object, "spec", "state")
	return s == string(extv1alpha1.ManagedResourceDefinitionActive)
}

// SetMRDState sets the state an MRD a package installs applies with. The
// activation policy controller decides whether an MRD is active, so the
// package only ever activates one. An MRD can't become inactive once it's
// active, so we keep the state of one that's live and active. Staging the live
// MRD may have applied that state, and applying the MRD without it would
// remove it.
func SetMRDState(o *unstructured.Unstructured, liveActive bool) {
	if IsActiveMRD(o) {
		return
	}
	unstructured.RemoveNestedField(o.Object, "spec", "state")
	if liveActive {
		_ = unstructured.SetNestedField(o.Object, string(extv1alpha1.ManagedResourceDefinitionActive), "spec", "state")
	}
}

// ProviderServices returns the Services in the supplied namespace that the
// named provider controls, sorted by name. The runtime controller creates
// them, named after the provider unless its runtime config names them.
func ProviderServices(ctx context.Context, c client.Reader, namespace, provider string) ([]corev1.Service, error) {
	l := &corev1.ServiceList{}
	if err := c.List(ctx, l, client.InNamespace(namespace)); err != nil {
		return nil, errors.Wrapf(err, "cannot list the Services of %s", provider)
	}
	var out []corev1.Service
	for _, svc := range l.Items {
		ref := metav1.GetControllerOf(&svc)
		if ref == nil || ref.Name != provider || schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).GroupKind() != v1.ProviderGroupVersionKind.GroupKind() {
			continue
		}
		out = append(out, svc)
	}
	slices.SortFunc(out, func(a, b corev1.Service) int { return strings.Compare(a.GetName(), b.GetName()) })
	return out, nil
}

// NeedsCA returns true if an object calls a webhook the package serves.
func NeedsCA(o *unstructured.Unstructured) bool {
	switch o.GetKind() {
	case "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration":
		return true
	case content.CRD.Kind, content.MRD.Kind:
		s, _, _ := unstructured.NestedString(o.Object, "spec", "conversion", "strategy")
		return s == string(extv1.WebhookConverter)
	}
	return false
}

// webhookCA returns the certificate of a provider's webhook server.
func (a *Applier) webhookCA(ctx context.Context, pkg string) ([]byte, error) {
	s := &corev1.Secret{}
	if err := a.client.Get(ctx, types.NamespacedName{Namespace: a.namespace, Name: pkg + v1.TLSServerSecretNameSuffix}, s); err != nil {
		return nil, errors.Wrapf(err, "cannot get the webhook TLS certificate of %s", pkg)
	}
	if len(s.Data["tls.crt"]) == 0 {
		return nil, errors.Errorf("the webhook TLS certificate of %s is empty", pkg)
	}
	return s.Data["tls.crt"], nil
}

// InjectWebhook points the webhooks an object calls at the supplied Service of
// the package of the supplied kind and name, and trusts the supplied
// certificate.
func InjectWebhook(o *unstructured.Unstructured, ca []byte, kind, name, service, namespace string) error {
	svc := map[string]any{"name": service, "namespace": namespace, "port": int64(servicePort)}
	bundle := encodeCA(ca)

	switch o.GetKind() {
	case "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration":
		o.SetName(WebhookConfigurationName(kind, name))
		whs, _, _ := unstructured.NestedSlice(o.Object, "webhooks")
		for i := range whs {
			wh, ok := whs[i].(map[string]any)
			if !ok {
				continue
			}
			cc, _, _ := unstructured.NestedMap(wh, "clientConfig")
			if cc == nil {
				cc = map[string]any{}
			}
			s, _, _ := unstructured.NestedMap(cc, "service")
			if s == nil {
				s = map[string]any{}
			}
			maps.Copy(s, svc)
			cc["service"] = s
			if len(ca) > 0 {
				cc["caBundle"] = bundle
			}
			wh["clientConfig"] = cc
			whs[i] = wh
		}
		return unstructured.SetNestedSlice(o.Object, whs, "webhooks")
	default:
		path := []string{"spec", "conversion", "webhook", "clientConfig"}
		cc, _, _ := unstructured.NestedMap(o.Object, path...)
		if cc == nil {
			cc = map[string]any{}
		}
		s, _, _ := unstructured.NestedMap(cc, "service")
		if s == nil {
			s = map[string]any{}
		}
		maps.Copy(s, svc)
		cc["service"] = s
		if len(ca) > 0 {
			cc["caBundle"] = bundle
		}
		return unstructured.SetNestedMap(o.Object, cc, path...)
	}
}

// WebhookConfigurationName returns the name of a webhook configuration the
// package of the supplied kind and name installs. Providers generate webhook
// configurations with a fixed name, so we name them after the package.
func WebhookConfigurationName(kind, name string) string {
	return fmt.Sprintf("crossplane-%s-%s", strings.ToLower(kind), name)
}

func encodeCA(ca []byte) string {
	b, _ := json.Marshal(ca) //nolint:errchkjson // Marshalling bytes can't fail.
	return strings.Trim(string(b), `"`)
}

// Get the live copy of an object. It reads kinds the client's scheme knows as
// their Go types, which the client caches, and other kinds as unstructured
// objects, which it reads from the API server.
func Get(ctx context.Context, c client.Client, o *unstructured.Unstructured) (client.Object, error) {
	var live client.Object = &unstructured.Unstructured{}
	if obj, err := c.Scheme().New(o.GroupVersionKind()); err == nil {
		if co, ok := obj.(client.Object); ok {
			live = co
		}
	}
	live.GetObjectKind().SetGroupVersionKind(o.GroupVersionKind())
	return live, c.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, live)
}

// Live returns the live copy of an object as an object we could apply: its
// name, labels, annotations, owner references, and spec, without what the API
// server records about it. It returns nil if the object doesn't exist.
func Live(ctx context.Context, c client.Client, o *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	live, err := Get(ctx, c, o)
	if kerrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // An object that doesn't exist isn't an error.
	}
	if err != nil {
		return nil, errors.Wrapf(err, "cannot get %s %s", o.GetKind(), o.GetName())
	}
	u, err := content.ToUnstructured(live)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot read %s %s", o.GetKind(), o.GetName())
	}
	out := &unstructured.Unstructured{Object: map[string]any{}}
	out.SetGroupVersionKind(o.GroupVersionKind())
	out.SetName(u.GetName())
	out.SetLabels(u.GetLabels())
	out.SetAnnotations(u.GetAnnotations())
	out.SetOwnerReferences(u.GetOwnerReferences())
	if spec, ok := u.Object["spec"]; ok {
		out.Object["spec"] = spec
	}
	return out, nil
}

// Apply an object with server-side apply. It first takes over fields an
// earlier controller wrote with client-side apply or updates, so applying
// can remove them, and demotes any other controller.
func (a *Applier) Apply(ctx context.Context, o *unstructured.Unstructured) error {
	_, err := a.apply(ctx, o)
	return err
}

// ApplyObject applies an object as Apply does, and updates it with the
// applied object.
func (a *Applier) ApplyObject(ctx context.Context, o client.Object) error {
	u, err := content.ToUnstructured(o)
	if err != nil {
		return errors.Wrapf(err, "cannot read %s %s", o.GetObjectKind().GroupVersionKind().Kind, o.GetName())
	}
	applied, err := a.apply(ctx, u)
	if err != nil {
		return err
	}
	return errors.Wrapf(runtime.DefaultUnstructuredConverter.FromUnstructured(applied.Object, o), "cannot read applied %s %s", u.GetKind(), u.GetName())
}

func (a *Applier) apply(ctx context.Context, o *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	live, err := Get(ctx, a.client, o)
	if resource.IgnoreNotFound(err) != nil {
		return nil, errors.Wrapf(err, "cannot get %s %s", o.GetKind(), o.GetName())
	}
	if err == nil {
		if err := a.upgrader.Upgrade(ctx, live); err != nil {
			return nil, errors.Wrapf(err, "cannot take over the fields of %s %s", o.GetKind(), o.GetName())
		}
		if err := Demote(ctx, a.client, live, metav1.GetControllerOf(o)); err != nil {
			return nil, err
		}
	}
	desired := o.DeepCopy()
	desired.SetResourceVersion("")
	desired.SetManagedFields(nil)
	//nolint:staticcheck // Applying with client.Apply needs typed apply configurations, which Crossplane's APIs don't have.
	err = a.client.Patch(ctx, desired, client.Apply, client.FieldOwner(a.owner), client.ForceOwnership)
	return desired, errors.Wrapf(err, "cannot apply %s %s", o.GetKind(), o.GetName())
}

// Demote makes an object's controller a plain owner, unless it's the supplied
// controller. Server-side apply only removes owner references the applier
// owns, so a controller reference another controller wrote, such as an older
// package manager, would survive an apply that sets a new controller, and the
// API server rejects an object with two.
func Demote(ctx context.Context, c client.Client, live client.Object, want *metav1.OwnerReference) error {
	got := metav1.GetControllerOf(live)
	if got == nil || (want != nil && got.UID == want.UID) {
		return nil
	}
	refs := live.GetOwnerReferences()
	for i := range refs {
		if refs[i].UID == got.UID {
			refs[i].Controller = new(false)
		}
	}
	live.SetOwnerReferences(refs)
	return errors.Wrapf(c.Update(ctx, live), "cannot demote the controller of %s", live.GetName())
}

// DryRun applies an object without persisting it.
func (a *Applier) DryRun(ctx context.Context, o *unstructured.Unstructured) error {
	desired := o.DeepCopy()
	desired.SetResourceVersion("")
	//nolint:staticcheck // See Apply.
	return a.client.Patch(ctx, desired, client.Apply, client.FieldOwner(a.owner), client.ForceOwnership, client.DryRunAll)
}

// Ready returns true once the API server serves the schema an applied CRD,
// MRD, or XRD defines. For an MRD or XRD that means the CRD it generates
// matches it and is established. An inactive MRD generates no CRD.
func (a *Applier) Ready(ctx context.Context, o *unstructured.Unstructured) (bool, string, error) {
	gk := o.GroupVersionKind().GroupKind()
	if gk == content.MRD {
		mrd := &extv1alpha1.ManagedResourceDefinition{}
		if err := a.client.Get(ctx, types.NamespacedName{Name: o.GetName()}, mrd); err != nil {
			return false, "", errors.Wrapf(err, "cannot get ManagedResourceDefinition %s", o.GetName())
		}
		if !mrd.Spec.State.IsActive() {
			return true, "", nil
		}
		// Render the CRD from the MRD as it is, with the state the
		// activation policy controller gave it.
		live, err := content.ToUnstructured(mrd)
		if err != nil {
			return false, "", errors.Wrapf(err, "cannot read ManagedResourceDefinition %s", o.GetName())
		}
		live.SetGroupVersionKind(o.GroupVersionKind())
		o = live
	}

	crds, err := content.RenderCRDs(o)
	if err != nil {
		return false, "", err
	}
	for _, want := range crds {
		got := &extv1.CustomResourceDefinition{}
		if err := a.client.Get(ctx, types.NamespacedName{Name: want.GetName()}, got); err != nil {
			if resource.IgnoreNotFound(err) == nil {
				return false, fmt.Sprintf("waiting for CustomResourceDefinition %s to exist", want.GetName()), nil
			}
			return false, "", errors.Wrapf(err, "cannot get CustomResourceDefinition %s", want.GetName())
		}
		u, err := content.ToUnstructured(got)
		if err != nil {
			return false, "", err
		}
		wv, _, _ := unstructured.NestedSlice(want.Object, "spec", "versions")
		gv, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
		if !Contains(gv, wv) {
			return false, fmt.Sprintf("waiting for CustomResourceDefinition %s to serve the new schema", want.GetName()), nil
		}
		if !xcrd.IsEstablished(got.Status) {
			return false, fmt.Sprintf("waiting for CustomResourceDefinition %s to be established", want.GetName()), nil
		}
	}
	return true, "", nil
}

// Contains returns true if every field the want value sets is set to the same
// value in got. The API server defaults fields we don't set, so applied
// objects contain what we applied rather than equal it.
func Contains(got, want any) bool {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return false
		}
		for k, wv := range w {
			if !Contains(g[k], wv) {
				return false
			}
		}
		return true
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for i := range w {
			if !Contains(g[i], w[i]) {
				return false
			}
		}
		return true
	default:
		wj, _ := json.Marshal(want) //nolint:errchkjson // Values came from JSON.
		gj, _ := json.Marshal(got)  //nolint:errchkjson // Values came from JSON.
		return bytes.Equal(wj, gj)
	}
}
