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

// Package runtime runs package revisions' runtimes as Deployments. It's the
// only code in the LockRevision package manager that builds runtimes. It runs
// every active provider and function revision, including revisions no
// LockRevision installs, like those a Composition creates for a function it
// references by OCI reference. It stops every inactive revision's runtime.
package runtime

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/conditions"
	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/revision"
	"github.com/crossplane/crossplane/v2/internal/initializer"
)

const (
	timeout = 2 * time.Minute

	// FieldOwner is the field manager runtimes are applied with.
	FieldOwner = "pkg.crossplane.io/runtime"
)

// How often to check a runtime that isn't healthy.
const unhealthyWait = 10 * time.Second

// A Reconciler runs or stops the runtime of package revisions of one kind.
type Reconciler struct {
	client client.Client

	// pods reads a runtime's pods without caching every pod in the
	// cluster.
	pods client.Reader

	config             xpkg.ConfigStore
	namespace          string
	coreServiceAccount string
	newRev             func() v1.PackageRevisionWithRuntime

	conditions conditions.Manager
	log        logging.Logger
}

// NewReconciler returns a runtime Reconciler.
func NewReconciler(c client.Client, pods client.Reader, cs xpkg.ConfigStore, namespace, coreServiceAccount string, newRev func() v1.PackageRevisionWithRuntime, log logging.Logger) *Reconciler {
	return &Reconciler{
		client:             c,
		pods:               pods,
		config:             cs,
		namespace:          namespace,
		coreServiceAccount: coreServiceAccount,
		newRev:             newRev,
		conditions:         conditions.ObservedGenerationPropagationManager{},
		log:                log,
	}
}

// Reconcile a package revision's runtime.
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rev := r.newRev()
	if err := r.client.Get(ctx, req.NamespacedName, rev); err != nil {
		return reconcile.Result{}, errors.Wrap(resource.IgnoreNotFound(err), "cannot get package revision")
	}
	if meta.IsPaused(rev) || meta.WasDeleted(rev) {
		return reconcile.Result{}, nil
	}

	inactive := rev.GetPackageRevisionSpec().DesiredState != v1.PackageRevisionActive
	rc, err := r.runtimeConfig(ctx, rev)
	switch {
	case err != nil && inactive:
		// Stop the runtime anyway. Without its runtime config we find
		// its objects by their default names.
		rc = &v1beta1.DeploymentRuntimeConfig{}
	case err != nil:
		r.conditions.For(rev).MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		return reconcile.Result{}, errors.Join(err, r.updateStatus(ctx, rev))
	}

	r.nameSecrets(rev)

	if inactive {
		stopped, err := r.stop(ctx, rev, rc)
		if err != nil {
			return reconcile.Result{}, err
		}
		if !stopped {
			// Nothing watches the runtime's pods, which may outlive
			// its Deployment.
			return reconcile.Result{RequeueAfter: unhealthyWait}, r.updateStatus(ctx, rev)
		}
		r.conditions.For(rev).MarkConditions(v1alpha1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"))
		return reconcile.Result{}, r.updateStatus(ctx, rev)
	}

	if err := r.run(ctx, rev, rc); err != nil {
		r.log.Debug("Cannot run package runtime", "error", err, "revision", rev.GetName())
		r.conditions.For(rev).MarkConditions(v1.RuntimeUnhealthy().WithMessage(err.Error()))
		return reconcile.Result{}, errors.Join(err, r.updateStatus(ctx, rev))
	}
	if err := r.updateStatus(ctx, rev); err != nil {
		return reconcile.Result{}, err
	}
	if rev.GetCondition(v1.TypeRuntimeHealthy).Status != corev1.ConditionTrue {
		// Nothing watches the runtime's pods, which decide whether it's
		// on standby.
		return reconcile.Result{RequeueAfter: unhealthyWait}, nil
	}
	return reconcile.Result{}, nil
}

// ConfigName returns the name of the DeploymentRuntimeConfig a package's
// runtime uses, and of the ImageConfig that selects it, if any. An ImageConfig
// that matches the resolved package overrides the runtime config the package
// references.
func ConfigName(ctx context.Context, cs xpkg.ConfigStore, ref *v1.RuntimeConfigReference, resolved string) (name, imageConfig string, err error) {
	name = "default"
	if ref != nil && ref.Name != "" {
		name = ref.Name
	}
	if resolved == "" {
		return name, "", nil
	}
	cfg, ic, err := cs.RuntimeConfigFor(ctx, resolved)
	if err != nil {
		return "", "", errors.Wrapf(err, "cannot look up the runtime ImageConfig for %s", resolved)
	}
	if ic == nil || ic.ConfigReference == nil {
		return name, "", nil
	}
	return ic.ConfigReference.Name, cfg, nil
}

// runtimeConfig returns the DeploymentRuntimeConfig for a revision. An
// ImageConfig may override the one the revision names.
func (r *Reconciler) runtimeConfig(ctx context.Context, rev v1.PackageRevisionWithRuntime) (*v1beta1.DeploymentRuntimeConfig, error) {
	st := rev.GetPackageRevisionStatus()
	name, cfg, err := ConfigName(ctx, r.config, rev.GetPackageRevisionRuntimeSpec().RuntimeConfigReference, st.ResolvedPackage)
	if err != nil {
		return nil, err
	}
	// Update the runtime ImageConfig in place, so neither this controller
	// nor the revision controller reorders the other's.
	if cfg != "" {
		st.SetAppliedImageConfigRefs(v1.ImageConfigRef{Name: cfg, Reason: v1.ImageConfigReasonRuntime})
	} else {
		st.ClearAppliedImageConfigRef(v1.ImageConfigReasonRuntime)
	}
	drc := &v1beta1.DeploymentRuntimeConfig{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: name}, drc); err != nil {
		return nil, errors.Wrapf(err, "cannot get DeploymentRuntimeConfig %s", name)
	}
	return drc, nil
}

// nameSecrets records the names of the Secrets that hold a revision's TLS
// certificates. A provider's are its package's, which every revision of the
// provider shares. A function's are its revision's own.
func (r *Reconciler) nameSecrets(rev v1.PackageRevisionWithRuntime) {
	spec, st := rev.GetPackageRevisionRuntimeSpec(), rev.GetPackageRevisionRuntimeStatus()
	base := rev.GetName()
	if _, ok := rev.(*v1.ProviderRevision); ok {
		base = rev.GetLabels()[v1.LabelParentPackage]
		st.TLSClientSecretName = v1.GetSecretNameWithSuffix(base, v1.TLSClientSecretNameSuffix)
		if spec.TLSClientSecretName != nil {
			st.TLSClientSecretName = spec.TLSClientSecretName
		}
	}
	st.TLSServerSecretName = v1.GetSecretNameWithSuffix(base, v1.TLSServerSecretNameSuffix)
	if spec.TLSServerSecretName != nil {
		st.TLSServerSecretName = spec.TLSServerSecretName
	}
}

// image returns the image a revision's runtime runs: the digest the package
// manager pinned, at the location after ImageConfig rewriting.
func image(rev v1.PackageRevisionWithRuntime) (string, error) {
	src, _, err := plan.ParseRef(rev.GetPackageRevisionStatus().ResolvedPackage)
	if err != nil {
		return "", errors.Wrap(err, "cannot parse the revision's resolved package")
	}
	_, ver, err := plan.ParseRef(rev.GetPackageRevisionSpec().Package)
	if err != nil {
		return "", errors.Wrap(err, "cannot parse the revision's package")
	}
	d := revision.Digest(rev)
	if ver == d {
		return plan.Ref(src, ver), nil
	}
	return plan.Ref(src, ver) + "@" + d, nil
}

// run applies a revision's runtime, and reports its health.
func (r *Reconciler) run(ctx context.Context, rev v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	if rev.GetPackageRevisionStatus().ResolvedPackage == "" {
		r.conditions.For(rev).MarkConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package"))
		return nil
	}
	if revision.Digest(rev) == "" {
		// Never run a tag. Leave any runtime another package manager
		// started alone until the package manager pins a digest.
		r.conditions.For(rev).MarkConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for the package manager to pin the revision to a digest"))
		return nil
	}

	img, err := image(rev)
	if err != nil {
		return err
	}
	saSecrets, err := r.corePullSecrets(ctx)
	if err != nil {
		return err
	}
	pullSecrets, err := r.imageConfigPullSecrets(ctx, rev)
	if err != nil {
		return err
	}

	var d *appsv1.Deployment
	awaiting := false
	sa := deployment.ServiceAccount(rev, rc, r.namespace, saSecrets)
	switch rev.(type) {
	case *v1.ProviderRevision:
		if awaiting, err = r.awaitingActivation(ctx, rev); err != nil {
			return err
		}
		d = deployment.ProviderDeployment(rev, rc, r.namespace, sa.Name, img, pullSecrets, awaiting)
	case *v1.FunctionRevision:
		if err := r.functionPrerequisites(ctx, rev, rc); err != nil {
			return err
		}
		d = deployment.FunctionDeployment(rev, rc, r.namespace, sa.Name, img, pullSecrets)
	}

	// Apply the ServiceAccount only if the Deployment uses it. A
	// DeploymentRuntimeConfig can name one a user manages instead.
	if sa.Name == d.Spec.Template.Spec.ServiceAccountName {
		if err := r.applyServiceAccount(ctx, rev, sa); err != nil {
			return err
		}
	}
	if err := r.apply(ctx, d); err != nil {
		return errors.Wrap(err, "cannot apply runtime Deployment")
	}

	r.health(ctx, rev, d, awaiting)
	return nil
}

// health reports a runtime's health, from its Deployment's Available
// condition. A provider that can hand off safely, whose pods have started but
// aren't ready because they wait for a lease, is on standby.
func (r *Reconciler) health(ctx context.Context, rev v1.PackageRevisionWithRuntime, d *appsv1.Deployment, awaiting bool) {
	status := r.conditions.For(rev)
	for _, c := range d.Status.Conditions {
		if c.Type != appsv1.DeploymentAvailable {
			continue
		}
		if c.Status == corev1.ConditionTrue && d.Status.ObservedGeneration >= d.Generation {
			if awaiting {
				status.MarkConditions(v1.RuntimeHealthy(), v1.RuntimeAwaitingActivation().WithMessage("Package runtime is scaled to zero; awaiting the first ManagedResourceDefinition to be activated"))
			} else {
				status.MarkConditions(v1.RuntimeHealthy(), v1.RuntimeActive())
			}
			return
		}
		if r.standby(ctx, rev, d) {
			status.MarkConditions(v1alpha1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over"))
			return
		}
		status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(fmt.Sprintf("Deployment %s is unavailable: %s", d.GetName(), c.Message)))
		return
	}
	status.MarkConditions(v1.RuntimeUnhealthy().WithMessage(fmt.Sprintf("Deployment %s has no Available condition yet", d.GetName())))
}

// standby returns true if a provider revision with the SafeHandoff capability
// has pods whose containers have all started.
func (r *Reconciler) standby(ctx context.Context, rev v1.PackageRevisionWithRuntime, d *appsv1.Deployment) bool {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeHandoff) {
		return false
	}
	pods := &corev1.PodList{}
	if err := r.pods.List(ctx, pods, client.InNamespace(r.namespace), client.MatchingLabels(d.Spec.Selector.MatchLabels)); err != nil || len(pods.Items) == 0 {
		return false
	}
	for _, p := range pods.Items {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.State.Running == nil {
				return false
			}
		}
	}
	return true
}

// awaitingActivation returns true if a provider with the safe-start
// capability installs MRDs, none of which is active, and its runtime has never
// been active. Its runtime is scaled to zero until one is.
func (r *Reconciler) awaitingActivation(ctx context.Context, rev v1.PackageRevisionWithRuntime) (bool, error) {
	if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetPackageRevisionStatus().Capabilities, pkgmetav1.ProviderCapabilitySafeStart) {
		return false, nil
	}
	if rev.GetCondition(v1.TypeRuntimeActive).Reason == v1.ReasonActiveRuntime {
		return false, nil
	}
	mrds := &extv1alpha1.ManagedResourceDefinitionList{}
	if err := r.client.List(ctx, mrds); err != nil {
		return false, errors.Wrap(err, "cannot list ManagedResourceDefinitions")
	}
	owned := false
	for i := range mrds.Items {
		if !metav1.IsControlledBy(&mrds.Items[i], rev) {
			continue
		}
		owned = true
		if mrds.Items[i].Spec.State.IsActive() {
			return false, nil
		}
	}
	return owned, nil
}

// functionPrerequisites applies a function revision's own Service and TLS
// server certificate, and records the endpoint composite resources call it at.
func (r *Reconciler) functionPrerequisites(ctx context.Context, rev v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) error {
	svc := deployment.FunctionService(rev, rc, r.namespace)
	if err := r.apply(ctx, svc); err != nil {
		return errors.Wrap(err, "cannot apply function Service")
	}
	if fr, ok := rev.(*v1.FunctionRevision); ok {
		fr.Status.Endpoint = fmt.Sprintf(deployment.ServiceEndpointFmt, svc.Name, svc.Namespace, deployment.GRPCPort)
	}
	sec := deployment.TLSServerSecret(rev, r.namespace)
	owner := []metav1.OwnerReference{meta.AsController(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))}
	return errors.Wrapf(initializer.NewTLSCertificateGenerator(r.namespace, initializer.RootCACertSecretName,
		initializer.TLSCertificateGeneratorWithServerSecretName(sec.GetName(), initializer.DNSNamesForService(svc.Name, svc.Namespace)),
		initializer.TLSCertificateGeneratorWithOwner(owner)).Run(ctx, r.client), "cannot generate TLS certificates for %s", rev.GetName())
}

// stop deletes an inactive revision's runtime, and returns true once it's
// gone. A function revision's own Service and TLS Secret go too.
func (r *Reconciler) stop(ctx context.Context, rev v1.PackageRevisionWithRuntime, rc *v1beta1.DeploymentRuntimeConfig) (bool, error) {
	sa := deployment.ServiceAccount(rev, rc, r.namespace, nil)
	objs := []client.Object{}
	switch rev.(type) {
	case *v1.ProviderRevision:
		objs = append(objs, deployment.ProviderDeployment(rev, rc, r.namespace, sa.Name, "", nil, false))
	case *v1.FunctionRevision:
		objs = append(objs, deployment.FunctionDeployment(rev, rc, r.namespace, sa.Name, "", nil), deployment.FunctionService(rev, rc, r.namespace), deployment.TLSServerSecret(rev, r.namespace))
	}
	stopped := true
	for _, o := range objs {
		gone, err := r.deleteControlled(ctx, rev, o)
		if err != nil {
			return false, err
		}
		stopped = stopped && gone
	}
	if !stopped {
		return false, nil
	}
	// Deleting a Deployment doesn't wait for its pods. A runtime has
	// stopped once its pods are gone too.
	pods := &corev1.PodList{}
	sel := deployment.ProviderDeployment(rev, rc, r.namespace, sa.Name, "", nil, false).Spec.Selector.MatchLabels
	if _, ok := rev.(*v1.FunctionRevision); ok {
		sel = deployment.FunctionDeployment(rev, rc, r.namespace, sa.Name, "", nil).Spec.Selector.MatchLabels
	}
	if err := r.pods.List(ctx, pods, client.InNamespace(r.namespace), client.MatchingLabels(sel)); err != nil {
		return false, errors.Wrap(err, "cannot list runtime pods")
	}
	return len(pods.Items) == 0, nil
}

// deleteControlled deletes an object if the revision controls it, and returns
// true once the revision controls no such object.
func (r *Reconciler) deleteControlled(ctx context.Context, rev v1.PackageRevisionWithRuntime, o client.Object) (bool, error) {
	live, ok := o.DeepCopyObject().(client.Object)
	if !ok {
		return false, errors.Errorf("cannot copy %T", o)
	}
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, live); err != nil {
		return kerrors.IsNotFound(err), resource.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(live, rev) {
		return true, nil
	}
	if err := r.client.Delete(ctx, live); resource.IgnoreNotFound(err) != nil {
		return false, errors.Wrapf(err, "cannot delete %s %s", live.GetObjectKind().GroupVersionKind().Kind, live.GetName())
	}
	return false, nil
}

// applyServiceAccount applies a revision's ServiceAccount. A ServiceAccount
// named after the revision is controlled by it. One a DeploymentRuntimeConfig
// names may be shared by several revisions, so each revision owns it, but none
// controls it. The ServiceAccount keeps pull secrets other controllers add.
func (r *Reconciler) applyServiceAccount(ctx context.Context, rev v1.PackageRevisionWithRuntime, sa *corev1.ServiceAccount) error {
	if sa.GetName() != rev.GetName() {
		sa.SetOwnerReferences([]metav1.OwnerReference{meta.AsOwner(meta.TypedReferenceTo(rev, rev.GetObjectKind().GroupVersionKind()))})
	}
	live := &corev1.ServiceAccount{}
	err := r.client.Get(ctx, types.NamespacedName{Namespace: sa.GetNamespace(), Name: sa.GetName()}, live)
	if resource.IgnoreNotFound(err) != nil {
		return errors.Wrap(err, "cannot get runtime ServiceAccount")
	}
	if kerrors.IsNotFound(err) {
		return errors.Wrap(r.client.Create(ctx, sa, client.FieldOwner(FieldOwner)), "cannot create runtime ServiceAccount")
	}

	// Keep labels, annotations, and pull secrets other controllers add.
	want := live.DeepCopy()
	if want.Labels == nil && len(sa.Labels) > 0 {
		want.Labels = map[string]string{}
	}
	maps.Copy(want.Labels, sa.Labels)
	if want.Annotations == nil && len(sa.Annotations) > 0 {
		want.Annotations = map[string]string{}
	}
	maps.Copy(want.Annotations, sa.Annotations)
	for _, s := range sa.ImagePullSecrets {
		if !slices.Contains(want.ImagePullSecrets, s) {
			want.ImagePullSecrets = append(want.ImagePullSecrets, s)
		}
	}
	for _, ref := range sa.GetOwnerReferences() {
		if !slices.ContainsFunc(want.OwnerReferences, func(o metav1.OwnerReference) bool { return o.UID == ref.UID }) {
			want.OwnerReferences = append(want.OwnerReferences, ref)
		}
	}
	if equality.Semantic.DeepEqual(live, want) {
		return nil
	}
	return errors.Wrap(r.client.Update(ctx, want, client.FieldOwner(FieldOwner)), "cannot update runtime ServiceAccount")
}

func (r *Reconciler) apply(ctx context.Context, o client.Object) error {
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
	if err != nil {
		return err
	}
	delete(u, "status")
	if md, ok := u["metadata"].(map[string]any); ok {
		delete(md, "creationTimestamp")
	}
	obj := &unstructured.Unstructured{Object: u}
	live := obj.DeepCopy()
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: o.GetNamespace(), Name: o.GetName()}, live); err == nil {
		if err := apply.Demote(ctx, r.client, live, metav1.GetControllerOf(o)); err != nil {
			return err
		}
	}
	//nolint:staticcheck // client.Apply with unstructured objects is how this repo applies today.
	if err := r.client.Patch(ctx, obj, client.Apply, client.FieldOwner(FieldOwner), client.ForceOwnership); err != nil {
		return err
	}
	return runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, o)
}

func (r *Reconciler) corePullSecrets(ctx context.Context) ([]corev1.LocalObjectReference, error) {
	sa := &corev1.ServiceAccount{}
	if err := r.client.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: r.coreServiceAccount}, sa); err != nil {
		return nil, errors.Wrap(err, "cannot get Crossplane's ServiceAccount")
	}
	return sa.ImagePullSecrets, nil
}

// imageConfigPullSecrets returns the pull secret the ImageConfig the revision
// controller applied gave the revision, if any.
func (r *Reconciler) imageConfigPullSecrets(ctx context.Context, rev v1.PackageRevisionWithRuntime) ([]string, error) {
	for _, icr := range rev.GetPackageRevisionStatus().AppliedImageConfigRefs {
		if icr.Reason != v1.ImageConfigReasonSetPullSecret {
			continue
		}
		ic := &v1beta1.ImageConfig{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: icr.Name}, ic); err != nil {
			return nil, errors.Wrap(err, "cannot get ImageConfig")
		}
		if ic.Spec.Registry == nil || ic.Spec.Registry.Authentication == nil || ic.Spec.Registry.Authentication.PullSecretRef.Name == "" {
			return nil, nil
		}
		return []string{ic.Spec.Registry.Authentication.PullSecretRef.Name}, nil
	}
	return nil, nil
}

func (r *Reconciler) updateStatus(ctx context.Context, rev v1.PackageRevisionWithRuntime) error {
	err := r.client.Status().Update(ctx, rev)
	if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
		return nil
	}
	return errors.Wrap(err, "cannot update package revision status")
}
