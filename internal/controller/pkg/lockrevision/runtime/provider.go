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

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

// Event reasons.
const (
	reasonRunShared event.Reason = "RunSharedRuntime"
)

// ProviderService returns the Service that fronts the webhooks of a provider's
// runtime, which every revision of the provider shares. The runtime config the
// provider's runtime uses, which an ImageConfig may choose, configures it, and
// may name it.
func ProviderService(ctx context.Context, c client.Reader, cs ImageConfigStore, namespace string, p *v1.Provider) (*corev1.Service, error) {
	name, _, err := ConfigName(ctx, cs, p.Spec.RuntimeConfigReference, p.Status.ResolvedPackage)
	if err != nil {
		return nil, err
	}
	rc := &v1beta1.DeploymentRuntimeConfig{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, rc); err != nil {
		return nil, errors.Wrapf(err, "cannot get DeploymentRuntimeConfig %s", name)
	}
	return deployment.ProviderPackageService(p, rc, namespace), nil
}

// A ProviderReconcilerOption configures a ProviderReconciler.
type ProviderReconcilerOption func(*ProviderReconciler)

// WithProviderLogger specifies how the ProviderReconciler logs.
func WithProviderLogger(l logging.Logger) ProviderReconcilerOption {
	return func(r *ProviderReconciler) {
		r.log = l
	}
}

// WithProviderRecorder specifies how the ProviderReconciler records events.
func WithProviderRecorder(er event.Recorder) ProviderReconcilerOption {
	return func(r *ProviderReconciler) {
		r.record = er
	}
}

// WithProviderImageConfigStore specifies where the ProviderReconciler finds
// ImageConfigs.
func WithProviderImageConfigStore(cs ImageConfigStore) ProviderReconcilerOption {
	return func(r *ProviderReconciler) {
		r.config = cs
	}
}

// WithProviderApplier specifies how the ProviderReconciler applies runtime
// objects.
func WithProviderApplier(a Applier) ProviderReconcilerOption {
	return func(r *ProviderReconciler) {
		r.apply = a
	}
}

// WithProviderNamespace specifies the namespace runtimes run in.
func WithProviderNamespace(n string) ProviderReconcilerOption {
	return func(r *ProviderReconciler) {
		r.namespace = n
	}
}

// A ProviderReconciler runs the parts of a provider's runtime that every
// revision of the provider shares: the Service that fronts its webhooks, and
// the Secrets that hold its TLS certificates. The provider controls them. The
// LockRevision package manager points the Service at the revision that serves.
type ProviderReconciler struct {
	client    client.Client
	config    ImageConfigStore
	apply     Applier
	namespace string

	log    logging.Logger
	record event.Recorder
}

// NewProviderReconciler returns a ProviderReconciler. By default it applies
// nothing.
func NewProviderReconciler(c client.Client, opts ...ProviderReconcilerOption) *ProviderReconciler {
	r := &ProviderReconciler{
		client:    c,
		config:    NopImageConfigStore{},
		apply:     ApplyFn(func(context.Context, client.Object) error { return nil }),
		namespace: "crossplane-system",
		log:       logging.NewNopLogger(),
		record:    event.NewNopRecorder(),
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

// Reconcile a provider's shared runtime objects.
func (r *ProviderReconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	p := &v1.Provider{}
	if err := r.client.Get(ctx, req.NamespacedName, p); err != nil {
		log.Debug("Cannot get Provider", "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get Provider")
	}

	// Kubernetes garbage collects a deleted provider's runtime objects.
	if meta.WasDeleted(p) || p.Spec.Package == "" {
		return reconcile.Result{}, nil
	}

	// A provider that has never been planned, for example because planning
	// held it back, runs nothing.
	revs := &v1.ProviderRevisionList{}
	if err := r.client.List(ctx, revs, client.MatchingLabels{v1.LabelParentPackage: p.GetName()}); err != nil {
		err = errors.Wrap(err, "cannot list ProviderRevisions")
		r.record.Event(p, event.Warning(reasonRunShared, err))
		return reconcile.Result{}, err
	}
	if len(revs.Items) == 0 {
		return reconcile.Result{}, nil
	}

	// The Service has no selector. Activation points it at the revision
	// that serves, with its own field manager.
	svc, err := ProviderService(ctx, r.client, r.config, r.namespace, p)
	if err != nil {
		err = errors.Wrap(err, "cannot build provider Service")
		r.record.Event(p, event.Warning(reasonRunShared, err))
		return reconcile.Result{}, err
	}
	if err := r.apply.Apply(ctx, svc); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{}, err
		}
		err = errors.Wrap(err, "cannot apply provider Service")
		r.record.Event(p, event.Warning(reasonRunShared, err))
		return reconcile.Result{}, err
	}

	owner := []metav1.OwnerReference{meta.AsController(meta.TypedReferenceTo(p, v1.ProviderGroupVersionKind))}
	server := v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSServerSecretNameSuffix)
	clientSecret := v1.GetSecretNameWithSuffix(p.GetName(), v1.TLSClientSecretNameSuffix)
	if err := initializer.NewTLSCertificateGenerator(r.namespace, initializer.RootCACertSecretName,
		initializer.TLSCertificateGeneratorWithOwner(owner),
		initializer.TLSCertificateGeneratorWithServerSecretName(*server, initializer.DNSNamesForService(svc.GetName(), svc.GetNamespace())),
		initializer.TLSCertificateGeneratorWithClientSecretName(*clientSecret, []string{p.GetName()})).Run(ctx, r.client); err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{}, err
		}
		err = errors.Wrap(err, "cannot generate TLS certificates")
		r.record.Event(p, event.Warning(reasonRunShared, err))
		return reconcile.Result{}, err
	}

	// Secrets an older package manager created belong to a revision. We
	// hand them to the provider, so they outlive the revision.
	for _, n := range []string{*server, *clientSecret} {
		s := &corev1.Secret{}
		if err := r.client.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: n}, s); err != nil {
			err = errors.Wrapf(err, "cannot get Secret %s", n)
			r.record.Event(p, event.Warning(reasonRunShared, err))
			return reconcile.Result{}, err
		}
		if metav1.IsControlledBy(s, p) {
			continue
		}
		s.SetOwnerReferences(owner)
		if err := r.client.Update(ctx, s); err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{}, err
			}
			err = errors.Wrapf(err, "cannot make the Provider control Secret %s", n)
			r.record.Event(p, event.Warning(reasonRunShared, err))
			return reconcile.Result{}, err
		}
	}
	return reconcile.Result{}, nil
}
