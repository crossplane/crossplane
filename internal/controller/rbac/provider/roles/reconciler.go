/*
Copyright 2020 The Crossplane Authors.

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

// Package roles implements the RBAC manager's support for providers.
package roles

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-containerregistry/pkg/name"
	rbacv1 "k8s.io/api/rbac/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/controller"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/grant"
)

const (
	timeout = 2 * time.Minute

	errGetPR     = "cannot get ProviderRevision"
	errListPRs   = "cannot list ProviderRevisions"
	errApplyRole = "cannot apply ClusterRole"
)

// Event reasons.
const (
	reasonApplyRoles        event.Reason = "ApplyClusterRoles"
	reasonGrantDependencies event.Reason = "GrantDependencyAccess"
)

// A ClusterRoleRenderer renders ClusterRoles for the given resources.
type ClusterRoleRenderer interface {
	// RenderClusterRoles for the supplied resources.
	RenderClusterRoles(pr *v1.ProviderRevision, rs []Resource) []rbacv1.ClusterRole
}

// A ClusterRoleRenderFn renders ClusterRoles for the supplied resources.
type ClusterRoleRenderFn func(pr *v1.ProviderRevision, rs []Resource) []rbacv1.ClusterRole

// RenderClusterRoles renders ClusterRoles for the supplied CRDs.
func (fn ClusterRoleRenderFn) RenderClusterRoles(pr *v1.ProviderRevision, rs []Resource) []rbacv1.ClusterRole {
	return fn(pr, rs)
}

// Setup adds a controller that reconciles a ProviderRevision by creating a
// series of opinionated ClusterRoles that may be bound to allow access to the
// resources it defines.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	name := "rbac-roles/" + strings.ToLower(v1.ProviderRevisionGroupKind)
	sfh := &EnqueueRequestForAllRevisionsInFamily{client: mgr.GetClient()}

	opts := []ReconcilerOption{
		WithLogger(o.Logger.WithValues("controller", name)),
		WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name), o.EventFilterFunctions...)),
	}
	if o.LockRevisions {
		opts = append(opts, WithLockRevisions())
	}
	r := NewReconciler(mgr, opts...)

	b := ctrl.NewControllerManagedBy(mgr).
		Named(name).
		For(&v1.ProviderRevision{}).
		Owns(&rbacv1.ClusterRole{}).
		Watches(grant.CRDMetadata(), handler.EnqueueRequestsFromMapFunc(sfh.ForCRD)).
		Watches(&v1.ProviderRevision{}, sfh)

	// A revision a LockRevision locks may use the APIs of the providers
	// the LockRevision says it depends on, or shares a dependency with. A
	// revision no LockRevision locks still uses its family's.
	if o.LockRevisions {
		users := &EnqueueRequestForUsers{client: mgr.GetClient()}
		b = b.Watches(grant.CRDMetadata(), handler.EnqueueRequestsFromMapFunc(users.ForCRD)).
			Watches(&v1.ProviderRevision{}, handler.EnqueueRequestsFromMapFunc(users.ForProviderRevision)).
			Watches(&v1alpha1.LockRevision{}, handler.EnqueueRequestsFromMapFunc(users.ForLockRevision))
	}

	return b.WithOptions(o.ForControllerRuntime()).
		Complete(errors.WithSilentRequeueOnConflict(r))
}

// ReconcilerOption is used to configure the Reconciler.
type ReconcilerOption func(*Reconciler)

// WithLogger specifies how the Reconciler should log messages.
func WithLogger(log logging.Logger) ReconcilerOption {
	return func(r *Reconciler) {
		r.log = log
	}
}

// WithRecorder specifies how the Reconciler should record Kubernetes events.
func WithRecorder(er event.Recorder) ReconcilerOption {
	return func(r *Reconciler) {
		r.record = er
	}
}

// WithClientApplicator specifies how the Reconciler should interact with the
// Kubernetes API.
func WithClientApplicator(ca resource.ClientApplicator) ReconcilerOption {
	return func(r *Reconciler) {
		r.client = ca
	}
}

// WithLockRevisions grants each provider revision a LockRevision locks the
// resources of the providers it depends on, and read access to those of the
// providers it shares a dependency with, rather than those of its provider
// family.
func WithLockRevisions() ReconcilerOption {
	return func(r *Reconciler) {
		r.lockRevisions = true
	}
}

// WithClusterRoleRenderer specifies how the Reconciler should render RBAC
// ClusterRoles.
func WithClusterRoleRenderer(rr ClusterRoleRenderer) ReconcilerOption {
	return func(r *Reconciler) {
		r.rbac.ClusterRoleRenderer = rr
	}
}

// NewReconciler returns a Reconciler of ProviderRevisions.
func NewReconciler(mgr manager.Manager, opts ...ReconcilerOption) *Reconciler {
	r := &Reconciler{
		// TODO(negz): Is Updating appropriate here? Probably.
		client: resource.ClientApplicator{
			Client:     mgr.GetClient(),
			Applicator: resource.NewAPIUpdatingApplicator(mgr.GetClient()),
		},

		rbac: rbac{
			ClusterRoleRenderer: ClusterRoleRenderFn(RenderClusterRoles),
		},

		log:    logging.NewNopLogger(),
		record: event.NewNopRecorder(),
	}

	for _, f := range opts {
		f(r)
	}

	return r
}

type rbac struct {
	ClusterRoleRenderer
}

// A Reconciler reconciles ProviderRevisions.
type Reconciler struct {
	client resource.ClientApplicator
	rbac   rbac
	org    OrgDiffer

	// lockRevisions grants access to the APIs of the providers a revision
	// depends on or shares a dependency with, rather than to those of its
	// family.
	lockRevisions bool

	log    logging.Logger
	record event.Recorder
}

// Reconcile a ProviderRevision by creating a series of opinionated ClusterRoles
// that may be bound to allow access to the resources it defines.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	log := r.log.WithValues("request", req)
	log.Debug("Reconciling")

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	pr := &v1.ProviderRevision{}
	if err := r.client.Get(ctx, req.NamespacedName, pr); err != nil {
		// In case object is not found, most likely the object was deleted and
		// then disappeared while the event was in the processing queue. We
		// don't need to take any action in that case.
		log.Debug(errGetPR, "error", err)
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), errGetPR)
	}

	log = log.WithValues(
		"uid", pr.GetUID(),
		"version", pr.GetResourceVersion(),
		"name", pr.GetName(),
	)

	// Check the pause annotation and return if it has the value "true"
	// after logging, publishing an event and updating the SYNC status condition
	if meta.IsPaused(pr) {
		return reconcile.Result{}, nil
	}

	if meta.WasDeleted(pr) {
		// There's nothing to do if our PR is being deleted. Any ClusterRoles
		// we created will be garbage collected by Kubernetes.
		return reconcile.Result{Requeue: false}, nil
	}

	resources, err := r.definedResources(ctx, pr)
	if err != nil {
		if kerrors.IsConflict(err) {
			return reconcile.Result{Requeue: true}, nil
		}
		// Discovery reads the cache, so failures are transient. Retry quietly.
		log.Debug("Cannot discover owned CustomResourceDefinitions", "error", err)
		return reconcile.Result{}, err
	}

	applied := make([]string, 0)

	for _, cr := range r.rbac.RenderClusterRoles(pr, resources) {
		log := log.WithValues("role-name", cr.GetName())
		origRV := ""

		err := r.client.Applicator.Apply(ctx, &cr,
			resource.MustBeControllableBy(pr.GetUID()),
			resource.AllowUpdateIf(ClusterRolesDiffer),
			resource.StoreCurrentRV(&origRV),
		)
		if resource.IsNotAllowed(err) {
			log.Debug("Skipped no-op RBAC ClusterRole apply")
			continue
		}

		if err != nil {
			if kerrors.IsConflict(err) {
				return reconcile.Result{Requeue: true}, nil
			}

			err = errors.Wrap(err, errApplyRole)
			r.record.Event(pr, event.Warning(reasonApplyRoles, err))

			return reconcile.Result{}, err
		}

		if cr.GetResourceVersion() != origRV {
			log.Debug("Applied RBAC ClusterRole")

			applied = append(applied, cr.GetName())
		}
	}

	if len(applied) > 0 {
		r.record.Event(pr, event.Normal(reasonApplyRoles, fmt.Sprintf("Applied RBAC ClusterRoles: %s", resource.StableNAndSomeMore(resource.DefaultFirstN, applied))))
	}

	// TODO(negz): Add a condition that indicates the RBAC manager is
	// managing cluster roles for this ProviderRevision?

	// There's no need to requeue explicitly. We watch everything that
	// changes which resources a revision may use.
	return reconcile.Result{Requeue: false}, nil
}

// definedResources discovers the CRDs owned by this revision, and by its family
// or the providers whose APIs it may use.
func (r *Reconciler) definedResources(ctx context.Context, pr *v1.ProviderRevision) ([]Resource, error) {
	crds, err := grant.OwnedCRDs(ctx, r.client, pr, v1.ProviderRevisionGroupVersionKind.GroupKind())
	if err != nil {
		return nil, err
	}
	resources := DefinedResources(crds)

	if r.lockRevisions {
		lrs := &v1alpha1.LockRevisionList{}
		if err := r.client.List(ctx, lrs); err != nil {
			return nil, errors.Wrap(err, "cannot list LockRevisions")
		}

		// A revision no running LockRevision locks falls back to its
		// family's APIs below. This happens while the package manager
		// adopts the revisions it finds when LockRevisions turn on, and
		// when core Crossplane doesn't use LockRevisions. So does one
		// that depends on a provider no running LockRevision locks, for
		// example because adoption couldn't fetch it. Without LockRevisions
		// it could use its family's APIs, and it would lose them for as
		// long as the dependency stays unresolved.
		//
		// TODO(negz): Delete the family code below with the old package
		// manager.
		running := Running(lrs.Items)

		// A revision may use the APIs the running LockRevisions say it
		// defines, as well as those it owns. Activation makes a new
		// revision the controller of the APIs it shares with the old
		// one before the old runtime hands over, so the old one may own
		// none of them.
		defines := Defines(running)
		own, err := r.definedBy(ctx, defines[pr.GetName()])
		if err != nil {
			return nil, err
		}
		resources = append(resources, own...)

		if a, ok := Accesses(running)[pr.GetName()]; ok {
			others, err := r.accessibleResources(ctx, pr, a, defines)
			if err != nil {
				return nil, err
			}
			resources = append(resources, others...)
			if !a.Unresolved {
				return resources, nil
			}
		}
	}

	// If this revision is part of a provider family we consider it to 'own' all
	// of the family's CRDs (despite it not actually being an owner reference).
	// This allows the revision to use core types installed by another provider,
	// e.g. ProviderConfigs. It also allows the provider to cross-resource
	// reference resources from other providers within its family.
	//
	// TODO(negz): Once generic cross-resource references are implemented we can
	// reduce this to only allowing access to core types, like ProviderConfig.
	// https://github.com/crossplane/crossplane/issues/1770
	if family := pr.GetLabels()[v1.LabelProviderFamily]; family != "" {
		// TODO(negz): Get active revisions in family.
		prs := &v1.ProviderRevisionList{}
		if err := r.client.List(ctx, prs, client.MatchingLabels{v1.LabelProviderFamily: family}); err != nil {
			return nil, errors.Wrap(err, errListPRs)
		}

		// TODO(negz): Should we filter down to only active revisions? I don't
		// think there's any benefit. If the revision is inactive and never
		// created any CRDs there will be no CRDs to grant permissions for. If
		// it's inactive but did create (or would share) CRDs then this provider
		// might try use them, and we should let it.
		for _, member := range prs.Items {
			// We already added our own resources.
			if member.GetUID() == pr.GetUID() {
				continue
			}

			// We only allow packages in the same OCI registry and org to be
			// part of the same family. This prevents a malicious provider from
			// declaring itself part of a family and thus being granted RBAC
			// access to its types.
			// TODO(negz): Consider using package signing here in future.
			if r.org.Differs(pr.Spec.Package, member.Spec.Package) {
				continue
			}

			crds, err := grant.OwnedCRDs(ctx, r.client, &member, v1.ProviderRevisionGroupVersionKind.GroupKind())
			if err != nil {
				return nil, err
			}
			resources = append(resources, DefinedResources(crds)...)
		}
	}

	return resources, nil
}

// accessibleResources returns the resources of the other providers a revision
// may use, as LockRevisions record them. It may only read some of them.
func (r *Reconciler) accessibleResources(ctx context.Context, pr *v1.ProviderRevision, a Access, defines map[string][]string) ([]Resource, error) {
	// Planning can satisfy a dependency with a provider from another
	// registry. Without an event the provider would only see Forbidden
	// errors when it uses its APIs.
	if len(a.Excluded) > 0 {
		r.record.Event(pr, event.Warning(reasonGrantDependencies, errors.Errorf("cannot grant access to the APIs of dependencies from another registry or org: %s", strings.Join(a.Excluded, ", "))))
	}
	write, err := r.revisionResources(ctx, a.Write, defines)
	if err != nil {
		return nil, err
	}
	read, err := r.revisionResources(ctx, a.Read, defines)
	if err != nil {
		return nil, err
	}
	for i := range read {
		read[i].ReadOnly = true
	}
	return slices.Concat(write, read), nil
}

// revisionResources returns the resources defined by the CRDs the named
// provider revisions own, or that LockRevisions say they define. A revision
// that doesn't exist owns nothing, but the CRDs a LockRevision says it defines
// may. For example another package manager may have replaced the revision
// while LockRevisions were off. Watching ProviderRevisions reconciles a
// revision again once one that doesn't exist yet does.
func (r *Reconciler) revisionResources(ctx context.Context, names []string, defines map[string][]string) ([]Resource, error) {
	var out []Resource
	for _, name := range names {
		defined, err := r.definedBy(ctx, defines[name])
		if err != nil {
			return nil, err
		}
		out = append(out, defined...)

		pr := &v1.ProviderRevision{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: name}, pr); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return nil, errors.Wrap(err, errGetPR)
		}
		crds, err := grant.OwnedCRDs(ctx, r.client, pr, v1.ProviderRevisionGroupVersionKind.GroupKind())
		if err != nil {
			return nil, err
		}
		out = append(out, DefinedResources(crds)...)
	}
	return out, nil
}

// definedBy returns the resources the named CRDs define, if they exist. A
// provider's MRD that isn't active yet defines no CRD.
func (r *Reconciler) definedBy(ctx context.Context, apis []string) ([]Resource, error) {
	crds := make([]metav1.PartialObjectMetadata, 0, len(apis))
	for _, api := range apis {
		crd := grant.CRDMetadata()
		if err := r.client.Get(ctx, types.NamespacedName{Name: api}, crd); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return nil, errors.Wrapf(err, "cannot get CustomResourceDefinition %s", api)
		}
		crds = append(crds, *crd)
	}
	return DefinedResources(crds), nil
}

// DefinedResources returns the resources defined by existing CRDs. Kubernetes
// validates that each CRD is named <spec.names.plural>.<spec.group>.
func DefinedResources(crds []metav1.PartialObjectMetadata) []Resource {
	out := make([]Resource, 0, len(crds))
	for _, crd := range crds {
		p, g, valid := strings.Cut(crd.Name, ".")
		if !valid {
			// This shouldn't be possible - CRDs must be named <plural>.<group>.
			continue
		}

		out = append(out, Resource{Group: g, Plural: p})
	}

	return out
}

// ClusterRolesDiffer returns true if the supplied objects are different
// ClusterRoles. We consider ClusterRoles to be different if their labels and
// rules do not match.
func ClusterRolesDiffer(current, desired runtime.Object) bool {
	// Calling this with anything but ClusterRoles is a programming error. If it
	// happens, we probably do want to panic.
	c := current.(*rbacv1.ClusterRole) //nolint:forcetypeassert // See above.
	d := desired.(*rbacv1.ClusterRole) //nolint:forcetypeassert // See above.

	return !cmp.Equal(c.GetLabels(), d.GetLabels()) || !cmp.Equal(c.Rules, d.Rules)
}

// An OrgDiffer determines whether two references are part of the same org. In
// this context we consider an org to consist of:
//
//   - The registry (e.g. xpkg.crossplane.io or index.docker.io).
//   - The part of the repository path before the first slash (e.g. crossplane
//     in crossplane/provider-aws).
type OrgDiffer struct{}

// Differs returns true if the supplied references are not part of the same OCI
// registry and org.
func (d OrgDiffer) Differs(a, b string) bool {
	// If we can't parse either reference we can't compare them. Safest thing to
	// do is to assume they're not part of the same org.
	ra, err := name.ParseReference(a, name.WithDefaultRegistry(""))
	if err != nil {
		return true
	}

	rb, err := name.ParseReference(b, name.WithDefaultRegistry(""))
	if err != nil {
		return true
	}

	ca := ra.Context()
	cb := rb.Context()

	// If the registries (e.g. xpkg.crossplane.io) don't match they're not in the
	// same org.
	if ca.RegistryStr() != cb.RegistryStr() {
		return true
	}

	oa := strings.Split(ca.RepositoryStr(), "/")[0]
	ob := strings.Split(cb.RepositoryStr(), "/")[0]

	return oa != ob
}
