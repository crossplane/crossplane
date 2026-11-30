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
	"strings"

	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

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
	namespace string
}

// Namespace returns the namespace package runtimes run in.
func (a *Applier) Namespace() string { return a.namespace }

// New returns an Applier.
func New(c client.Client, namespace string) *Applier {
	return &Applier{client: c, upgrader: ssa.NewPatchingManagedFieldsUpgrader(c, ssa.ExactMatch(FieldOwner)), namespace: namespace}
}

// Desired returns the object a revision should apply: the supplied object,
// controlled by the revision and owned by its package, with any webhook
// pointed at the package's Service.
func (a *Applier) Desired(ctx context.Context, o *unstructured.Unstructured, rev v1.PackageRevision, pkg client.Object) (*unstructured.Unstructured, error) {
	out := o.DeepCopy()

	ctrl := meta.AsController(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))
	owner := meta.AsOwner(meta.TypedReferenceTo(pkg, pkg.GetObjectKind().GroupVersionKind()))
	out.SetOwnerReferences([]metav1.OwnerReference{ctrl, owner})

	if out.GroupVersionKind().GroupKind() == content.MRD {
		// The activation policy controller decides whether an MRD is
		// active, so the package only ever activates one.
		if s, _, _ := unstructured.NestedString(out.Object, "spec", "state"); s != "Active" {
			unstructured.RemoveNestedField(out.Object, "spec", "state")
		}
	}

	if !NeedsCA(out) {
		return out, nil
	}
	ca, err := a.webhookCA(ctx, pkg.GetName())
	if err != nil {
		return nil, err
	}
	if err := InjectWebhook(out, ca, pkg.GetObjectKind().GroupVersionKind().Kind, pkg.GetName(), a.namespace); err != nil {
		return nil, err
	}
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

// InjectWebhook points the webhooks an object calls at the Service of the
// package of the supplied kind and name, and trusts the supplied certificate.
func InjectWebhook(o *unstructured.Unstructured, ca []byte, kind, name, namespace string) error {
	svc := map[string]any{"name": name, "namespace": namespace, "port": int64(servicePort)}
	bundle := encodeCA(ca)

	switch o.GetKind() {
	case "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration":
		// Providers generate webhook configurations with a fixed name, so
		// name them after the package.
		o.SetName(fmt.Sprintf("crossplane-%s-%s", strings.ToLower(kind), name))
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

func encodeCA(ca []byte) string {
	b, _ := json.Marshal(ca) //nolint:errchkjson // Marshalling bytes can't fail.
	return strings.Trim(string(b), `"`)
}

// Apply an object with server-side apply. It first takes over fields an
// earlier controller wrote with client-side apply or updates, so applying
// can remove them.
func (a *Applier) Apply(ctx context.Context, o *unstructured.Unstructured) error {
	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(o.GroupVersionKind())
	err := a.client.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, live)
	if resource.IgnoreNotFound(err) != nil {
		return errors.Wrapf(err, "cannot get %s %s", o.GetKind(), o.GetName())
	}
	if err == nil {
		if err := a.upgrader.Upgrade(ctx, live); err != nil {
			return errors.Wrapf(err, "cannot take over the fields of %s %s", o.GetKind(), o.GetName())
		}
		if err := Demote(ctx, a.client, live, metav1.GetControllerOf(o)); err != nil {
			return err
		}
	}
	desired := o.DeepCopy()
	desired.SetResourceVersion("")
	desired.SetManagedFields(nil)
	//nolint:staticcheck // client.Apply with unstructured objects is how this repo applies today.
	return errors.Wrapf(a.client.Patch(ctx, desired, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership), "cannot apply %s %s", o.GetKind(), o.GetName())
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
	return a.client.Patch(ctx, desired, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership, client.DryRunAll)
}

// Ready returns true once the API server serves the schema an applied CRD,
// MRD, or XRD defines. For an MRD or XRD that means the CRD it generates
// matches it and is established. An inactive MRD generates no CRD.
func (a *Applier) Ready(ctx context.Context, o *unstructured.Unstructured) (bool, string, error) {
	gk := o.GroupVersionKind().GroupKind()
	if gk == content.MRD {
		live := &unstructured.Unstructured{}
		live.SetGroupVersionKind(o.GroupVersionKind())
		if err := a.client.Get(ctx, types.NamespacedName{Name: o.GetName()}, live); err != nil {
			return false, "", errors.Wrapf(err, "cannot get ManagedResourceDefinition %s", o.GetName())
		}
		if s, _, _ := unstructured.NestedString(live.Object, "spec", "state"); s != "Active" {
			return true, "", nil
		}
		// Render the CRD from the MRD as it is, with the state the
		// activation policy controller gave it.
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
