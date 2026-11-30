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

package runtime

import (
	"context"
	"encoding/json"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

// A ProviderReconciler runs the parts of a provider's runtime that every
// revision of the provider shares: the Service that fronts its webhooks, and
// the Secrets that hold its TLS certificates. The provider controls them. The
// LockRevision package manager points the Service at the revision that serves.
type ProviderReconciler struct {
	client    client.Client
	config    xpkg.ConfigStore
	namespace string
}

// NewProviderReconciler returns a ProviderReconciler.
func NewProviderReconciler(c client.Client, cs xpkg.ConfigStore, namespace string) *ProviderReconciler {
	return &ProviderReconciler{client: c, config: cs, namespace: namespace}
}

// Reconcile a provider's shared runtime objects.
func (r *ProviderReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	p := &v1.Provider{}
	if err := r.client.Get(ctx, req.NamespacedName, p); err != nil {
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get Provider")
	}
	if meta.WasDeleted(p) || p.Spec.Package == "" {
		return reconcile.Result{}, nil
	}

	// A provider that has never been planned, for example because planning
	// held it back, runs nothing.
	revs := &v1.ProviderRevisionList{}
	if err := r.client.List(ctx, revs, client.MatchingLabels{v1.LabelParentPackage: p.GetName()}); err != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot list ProviderRevisions")
	}
	if len(revs.Items) == 0 {
		return reconcile.Result{}, nil
	}

	// Use the runtime config the provider's runtime uses, which an
	// ImageConfig may override.
	name, _, err := ConfigName(ctx, r.config, p.Spec.RuntimeConfigReference, p.Status.ResolvedPackage)
	if err != nil {
		return reconcile.Result{}, err
	}
	rc := &v1beta1.DeploymentRuntimeConfig{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, rc); err != nil {
		return reconcile.Result{}, errors.Wrapf(err, "cannot get DeploymentRuntimeConfig %s", name)
	}

	// The builders build objects for a revision. These belong to the
	// provider, so build them for a stand-in revision with the provider's
	// name, then make the provider their controller.
	rev := &v1.ProviderRevision{}
	rev.SetName(p.GetName())
	rev.SetLabels(map[string]string{v1.LabelParentPackage: p.GetName()})
	owner := []metav1.OwnerReference{meta.AsController(meta.TypedReferenceTo(p, v1.ProviderGroupVersionKind))}

	svc := deployment.ProviderService(rev, rc, r.namespace)
	svc.SetOwnerReferences(owner)
	// The activation controller owns the selector. The current package
	// manager applied it with this controller's field manager, so keep
	// it until activation takes it over, or applying would remove it.
	svc.Spec.Selector = nil
	live := &corev1.Service{}
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: svc.GetName()}, live); resource.IgnoreNotFound(err) != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot get provider Service")
	}
	if ownsSelector(live, FieldOwner) {
		svc.Spec.Selector = live.Spec.Selector
	}
	if err := (&Reconciler{client: r.client}).apply(ctx, svc); err != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot apply provider Service")
	}

	server := v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSServerSecretNameSuffix)
	clientSecret := v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSClientSecretNameSuffix)
	if err := initializer.NewTLSCertificateGenerator(r.namespace, initializer.RootCACertSecretName,
		initializer.TLSCertificateGeneratorWithOwner(owner),
		initializer.TLSCertificateGeneratorWithServerSecretName(*server, initializer.DNSNamesForService(svc.GetName(), svc.GetNamespace())),
		initializer.TLSCertificateGeneratorWithClientSecretName(*clientSecret, []string{p.GetName()})).Run(ctx, r.client); err != nil {
		return reconcile.Result{}, errors.Wrapf(err, "cannot generate TLS certificates for %s", p.GetName())
	}

	// Secrets an older package manager created belong to a revision. Hand
	// them to the provider, so they outlive the revision.
	for _, n := range []string{*server, *clientSecret} {
		s := &corev1.Secret{}
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: n}, s); err != nil {
			return reconcile.Result{}, errors.Wrapf(err, "cannot get Secret %s", n)
		}
		if metav1.IsControlledBy(s, p) {
			continue
		}
		s.SetOwnerReferences(owner)
		if err := r.client.Update(ctx, s); err != nil {
			return reconcile.Result{}, errors.Wrapf(err, "cannot make Provider %s control Secret %s", p.GetName(), n)
		}
	}
	return reconcile.Result{}, nil
}

// ownsSelector returns true if the supplied field manager owns a Service's
// selector.
func ownsSelector(svc *corev1.Service, manager string) bool {
	for _, mf := range svc.GetManagedFields() {
		if mf.Manager != manager || mf.FieldsV1 == nil {
			continue
		}
		fields := map[string]any{}
		if err := json.Unmarshal(mf.FieldsV1.GetRawBytes(), &fields); err != nil {
			continue
		}
		spec, _ := fields["f:spec"].(map[string]any)
		if _, ok := spec["f:selector"]; ok {
			return true
		}
	}
	return false
}
