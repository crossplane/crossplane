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

package revision

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
	admv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	"github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

const (
	errAssertResourceObj            = "cannot assert object to resource.Object"
	errAssertClientObj              = "cannot assert object to client.Object"
	errConversionWithNoWebhookCA    = "cannot deploy a CRD with webhook conversion strategy without having a TLS bundle"
	errGetWebhookTLSSecret          = "cannot get webhook tls secret"
	errWebhookSecretNotPresent      = "waiting for package runtime controller to set revision's webhook TLS secret"
	errWebhookSecretWithoutCABundle = "the value for the key tls.crt cannot be empty"
	errFmtGetOwnedObject            = "cannot get owned object: %s/%s"
	errFmtUpdateOwnedObject         = "cannot update owned object: %s/%s"
	errFmtGetControllingRevision    = "cannot get %s %q that currently controls this object"
	errFmtGetMRDForCRD              = "cannot get ManagedResourceDefinition %q for CustomResourceDefinition"
	errFmtDeleteStaleMRD            = "cannot delete stale ManagedResourceDefinition %q"
)

const (
	// ServicePort is the port number used by package services for webhook communication.
	ServicePort = 9443
)

// An Establisher establishes control or ownership of a set of resources in the
// API server by checking that control or ownership can be established for all
// resources and then establishing it.
type Establisher interface {
	Establish(ctx context.Context, objects []runtime.Object, parent v1.PackageRevision, control bool) ([]xpv2.TypedReference, error)
	ReleaseObjects(ctx context.Context, parent v1.PackageRevision) error
}

// NewNopEstablisher returns a new NopEstablisher.
func NewNopEstablisher() *NopEstablisher {
	return &NopEstablisher{}
}

// NopEstablisher does nothing.
type NopEstablisher struct{}

// Establish does nothing.
func (*NopEstablisher) Establish(_ context.Context, _ []runtime.Object, _ v1.PackageRevision, _ bool) ([]xpv2.TypedReference, error) {
	return nil, nil
}

// ReleaseObjects does nothing.
func (*NopEstablisher) ReleaseObjects(_ context.Context, _ v1.PackageRevision) error {
	return nil
}

// APIEstablisher establishes control or ownership of resources in the API
// server for a parent.
type APIEstablisher struct {
	client                           client.Client
	namespace                        string
	newPackageRevision               func() v1.PackageRevision
	MaxConcurrentPackageEstablishers int
}

// NewAPIEstablisher creates a new APIEstablisher.
func NewAPIEstablisher(client client.Client, namespace string, newPackageRevision func() v1.PackageRevision, maxConcurrentPackageEstablishers int) *APIEstablisher {
	return &APIEstablisher{
		client:                           client,
		namespace:                        namespace,
		newPackageRevision:               newPackageRevision,
		MaxConcurrentPackageEstablishers: maxConcurrentPackageEstablishers,
	}
}

// currentDesired caches resources while checking for control or ownership so
// that they do not have to be fetched from the API server again when control or
// ownership is established.
type currentDesired struct {
	Current resource.Object
	Desired resource.Object
	Exists  bool
}

// Establish checks that control or ownership of resources can be established by
// parent, then establishes it.
func (e *APIEstablisher) Establish(ctx context.Context, objs []runtime.Object, parent v1.PackageRevision, control bool) ([]xpv2.TypedReference, error) {
	err := e.addLabels(objs, parent)
	if err != nil {
		return nil, err
	}

	err = e.addAnnotations(objs, parent)
	if err != nil {
		return nil, err
	}

	allObjs, err := e.validate(ctx, objs, parent, control)
	if err != nil {
		return nil, err
	}

	resourceRefs, err := e.establish(ctx, allObjs, parent, control)
	if err != nil {
		return nil, err
	}

	return resourceRefs, nil
}

// ReleaseObjects removes control of owned resources in the API server for a
// package revision.
func (e *APIEstablisher) ReleaseObjects(ctx context.Context, parent v1.PackageRevision) error { //nolint:gocognit // complexity coming from parallelism.
	// Note(turkenh): We rely on status.objectRefs to get the list of objects
	// that are controlled by the package revision. Relying on the status is
	// not ideal as it might get lost (e.g. if the status subresource is
	// not properly restored after a backup/restore operation). However, we will
	// handle this by conditionally fetching/parsing package if there is no
	// referenced resources available and rebuilding the status.
	// In the next reconciliation loop, and we will be able to remove the
	// control/ownership of the objects using the new status.
	allObjs := parent.GetObjects()
	if len(allObjs) == 0 {
		return nil
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(e.MaxConcurrentPackageEstablishers)

	for _, ref := range allObjs {
		g.Go(func() error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}

			u := unstructured.Unstructured{}
			u.SetAPIVersion(ref.APIVersion)
			u.SetKind(ref.Kind)
			u.SetName(ref.Name)

			if err := e.client.Get(ctx, types.NamespacedName{Name: u.GetName()}, &u); err != nil {
				if kerrors.IsNotFound(err) {
					// This is not expected, but still not an error for releasing objects.
					return nil
				}

				return errors.Wrapf(err, errFmtGetOwnedObject, u.GetKind(), u.GetName())
			}

			ors := u.GetOwnerReferences()
			changed := false

			for i := range ors {
				if ors[i].UID == parent.GetUID() {
					if ors[i].Controller != nil && *ors[i].Controller {
						ors[i].Controller = new(false)
						changed = true
					}

					break
				}
			}

			// Only release existing control here.
			if changed {
				u.SetOwnerReferences(ors)

				if err := e.client.Update(ctx, &u); err != nil {
					return errors.Wrapf(err, errFmtUpdateOwnedObject, u.GetKind(), u.GetName())
				}
			}

			return nil
		})
	}

	return g.Wait()
}

func (e *APIEstablisher) addLabels(objs []runtime.Object, parent v1.PackageRevision) error {
	commonLabels := parent.GetCommonLabels()

	for _, obj := range objs {
		// convert to resource.Object to be able to access metadata
		d, ok := obj.(resource.Object)
		if !ok {
			return errors.New(errConfResourceObject)
		}

		labels := d.GetLabels()
		if labels != nil {
			maps.Copy(labels, commonLabels)
		} else {
			d.SetLabels(commonLabels)
		}
	}

	return nil
}

func (e *APIEstablisher) addAnnotations(objs []runtime.Object, parent v1.PackageRevision) error {
	commonAnnotations := parent.GetCommonAnnotations()

	for _, obj := range objs {
		// convert to resource.Object to be able to access metadata
		d, ok := obj.(resource.Object)
		if !ok {
			return errors.New(errConfResourceObject)
		}

		annotations := d.GetAnnotations()
		if annotations != nil {
			maps.Copy(annotations, commonAnnotations)
		} else {
			d.SetAnnotations(commonAnnotations)
		}
	}

	return nil
}

func (e *APIEstablisher) validate(ctx context.Context, objs []runtime.Object, parent v1.PackageRevision, control bool) (allObjs []currentDesired, err error) { //nolint:gocognit // TODO(negz): Refactor this to break up complexity.
	var webhookTLSCert []byte
	if parentWithRuntime, ok := parent.(v1.PackageRevisionWithRuntime); ok && control {
		webhookTLSCert, err = e.getWebhookTLSCert(ctx, parentWithRuntime)
		if err != nil {
			return nil, err
		}
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(e.MaxConcurrentPackageEstablishers)

	out := make(chan currentDesired, len(objs))
	for _, res := range objs {
		g.Go(func() error {
			// Assert desired object to resource.Object so that we can access its
			// metadata.
			desired, ok := res.(resource.Object)
			if !ok {
				return errors.New(errAssertResourceObj)
			}

			if control {
				if err := e.enrichControlledResource(res, webhookTLSCert, parent); err != nil {
					return err
				}
			}

			// Make a copy of the desired object to be populated with existing
			// object, if it exists.
			resCopy := res.DeepCopyObject()

			current, ok := resCopy.(client.Object)
			if !ok {
				return errors.New(errAssertClientObj)
			}

			err := e.client.Get(ctx, types.NamespacedName{Name: desired.GetName(), Namespace: desired.GetNamespace()}, current)
			if resource.IgnoreNotFound(err) != nil {
				return err
			}

			// If resource does not already exist, we must attempt to dry run create
			// it.
			if kerrors.IsNotFound(err) {
				// We will not create a resource if we are not going to control it,
				// so we don't need to check with dry run.
				if control {
					if err := e.create(ctx, desired, parent, client.DryRunAll); err != nil {
						return err
					}
				}
				// Add to objects as not existing.
				select {
				case out <- currentDesired{Desired: desired, Current: nil, Exists: false}:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}

			if err := e.update(ctx, current, desired, parent, control, client.DryRunAll); err != nil {
				return err
			}
			// Add to objects as existing.
			select {
			case out <- currentDesired{Desired: desired, Current: current, Exists: true}:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	close(out)

	for obj := range out {
		allObjs = append(allObjs, obj)
	}

	return allObjs, nil
}

func (e *APIEstablisher) enrichControlledResource(res runtime.Object, webhookTLSCert []byte, parent v1.PackageRevision) error { //nolint:gocognit // just a switch
	// The generated webhook configurations have a static hard-coded name
	// that the developers of the providers can't affect. Here, we make sure
	// to distinguish one from the other by setting the name to the parent
	// since there is always a single ValidatingWebhookConfiguration and/or
	// single MutatingWebhookConfiguration object in a provider package.
	// See https://github.com/kubernetes-sigs/controller-tools/issues/658
	switch conf := res.(type) {
	case *admv1.ValidatingWebhookConfiguration:
		if len(webhookTLSCert) == 0 {
			return nil
		}

		if pkgRef, ok := GetPackageOwnerReference(parent); ok {
			conf.SetName(fmt.Sprintf("crossplane-%s-%s", strings.ToLower(pkgRef.Kind), pkgRef.Name))
		}

		for i := range conf.Webhooks {
			conf.Webhooks[i].ClientConfig.CABundle = webhookTLSCert
			if conf.Webhooks[i].ClientConfig.Service == nil {
				conf.Webhooks[i].ClientConfig.Service = &admv1.ServiceReference{}
			}

			conf.Webhooks[i].ClientConfig.Service.Name = parent.GetLabels()[v1.LabelParentPackage]
			conf.Webhooks[i].ClientConfig.Service.Namespace = e.namespace
			conf.Webhooks[i].ClientConfig.Service.Port = ptr.To[int32](ServicePort)
		}
	case *admv1.MutatingWebhookConfiguration:
		if len(webhookTLSCert) == 0 {
			return nil
		}

		if pkgRef, ok := GetPackageOwnerReference(parent); ok {
			conf.SetName(fmt.Sprintf("crossplane-%s-%s", strings.ToLower(pkgRef.Kind), pkgRef.Name))
		}

		for i := range conf.Webhooks {
			conf.Webhooks[i].ClientConfig.CABundle = webhookTLSCert
			if conf.Webhooks[i].ClientConfig.Service == nil {
				conf.Webhooks[i].ClientConfig.Service = &admv1.ServiceReference{}
			}

			conf.Webhooks[i].ClientConfig.Service.Name = parent.GetLabels()[v1.LabelParentPackage]
			conf.Webhooks[i].ClientConfig.Service.Namespace = e.namespace
			conf.Webhooks[i].ClientConfig.Service.Port = ptr.To[int32](ServicePort)
		}
	case *extv1.CustomResourceDefinition:
		if conf.Spec.Conversion != nil && conf.Spec.Conversion.Strategy == extv1.WebhookConverter {
			if len(webhookTLSCert) == 0 {
				return errors.New(errConversionWithNoWebhookCA)
			}

			if conf.Spec.Conversion.Webhook == nil {
				conf.Spec.Conversion.Webhook = &extv1.WebhookConversion{}
			}

			if conf.Spec.Conversion.Webhook.ClientConfig == nil {
				conf.Spec.Conversion.Webhook.ClientConfig = &extv1.WebhookClientConfig{}
			}

			if conf.Spec.Conversion.Webhook.ClientConfig.Service == nil {
				conf.Spec.Conversion.Webhook.ClientConfig.Service = &extv1.ServiceReference{}
			}

			conf.Spec.Conversion.Webhook.ClientConfig.CABundle = webhookTLSCert
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Name = parent.GetLabels()[v1.LabelParentPackage]
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Namespace = e.namespace
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Port = ptr.To[int32](ServicePort)
		}
	case *v1alpha1.ManagedResourceDefinition:
		if conf.Spec.Conversion != nil && conf.Spec.Conversion.Strategy == extv1.WebhookConverter {
			if len(webhookTLSCert) == 0 {
				return errors.New(errConversionWithNoWebhookCA)
			}

			if conf.Spec.Conversion.Webhook == nil {
				conf.Spec.Conversion.Webhook = &extv1.WebhookConversion{}
			}

			if conf.Spec.Conversion.Webhook.ClientConfig == nil {
				conf.Spec.Conversion.Webhook.ClientConfig = &extv1.WebhookClientConfig{}
			}

			if conf.Spec.Conversion.Webhook.ClientConfig.Service == nil {
				conf.Spec.Conversion.Webhook.ClientConfig.Service = &extv1.ServiceReference{}
			}

			conf.Spec.Conversion.Webhook.ClientConfig.CABundle = webhookTLSCert
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Name = parent.GetLabels()[v1.LabelParentPackage]
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Namespace = e.namespace
			conf.Spec.Conversion.Webhook.ClientConfig.Service.Port = ptr.To[int32](ServicePort)
		}
	}

	return nil
}

// getWebhookTLSCert returns the TLS certificate of the webhook server if the
// revision has a TLS server secret name.
func (e *APIEstablisher) getWebhookTLSCert(ctx context.Context, parentWithRuntime v1.PackageRevisionWithRuntime) (webhookTLSCert []byte, err error) {
	tlsServerSecretName := parentWithRuntime.GetObservedTLSServerSecretName()
	if tlsServerSecretName == nil {
		return nil, errors.New(errWebhookSecretNotPresent)
	}

	s := &corev1.Secret{}
	nn := types.NamespacedName{Name: *tlsServerSecretName, Namespace: e.namespace}

	err = e.client.Get(ctx, nn, s)
	if err != nil {
		return nil, errors.Wrap(err, errGetWebhookTLSSecret)
	}

	if len(s.Data["tls.crt"]) == 0 {
		return nil, errors.New(errWebhookSecretWithoutCABundle)
	}

	webhookTLSCert = s.Data["tls.crt"]

	return webhookTLSCert, nil
}

func (e *APIEstablisher) establish(ctx context.Context, allObjs []currentDesired, parent client.Object, control bool) ([]xpv2.TypedReference, error) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(e.MaxConcurrentPackageEstablishers)

	out := make(chan xpv2.TypedReference, len(allObjs))
	for _, cd := range allObjs {
		g.Go(func() error {
			if control {
				if err := e.deleteStaleMRD(ctx, cd.Desired, parent); err != nil {
					return err
				}
			}

			if cd.Exists {
				if err := e.update(ctx, cd.Current, cd.Desired, parent, control); err != nil {
					return err
				}
			} else if control {
				// Inactive revisions must not race to create missing resources.
				if err := e.create(ctx, cd.Desired, parent); err != nil {
					return err
				}
			}

			if control {
				if err := e.establishMRDCRDOwnership(ctx, cd.Desired, parent); err != nil {
					return err
				}
			}

			select {
			case out <- *meta.TypedReferenceTo(cd.Desired, cd.Desired.GetObjectKind().GroupVersionKind()):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	close(out)

	resourceRefs := []xpv2.TypedReference{}
	for ref := range out {
		resourceRefs = append(resourceRefs, ref)
	}

	return resourceRefs, nil
}

func (e *APIEstablisher) create(ctx context.Context, obj resource.Object, parent resource.Object, opts ...client.CreateOption) error {
	// Typed creates can clear TypeMeta. Preserve it for the status references
	// used to release control when a revision is deactivated.
	gvk := obj.GetObjectKind().GroupVersionKind()
	defer obj.GetObjectKind().SetGroupVersionKind(gvk)

	refs := []metav1.OwnerReference{
		meta.AsController(meta.TypedReferenceTo(parent, parent.GetObjectKind().GroupVersionKind())),
	}
	// We add the parent as `owner` of the resources so that the resource doesn't
	// get deleted when the new revision doesn't include it in order not to lose
	// user data, such as custom resources of an old CRD.
	if pkgRef, ok := GetPackageOwnerReference(parent); ok {
		pkgRef.Controller = new(false)
		refs = append(refs, pkgRef)
	}
	// Overwrite any owner references on the desired object.
	obj.SetOwnerReferences(refs)

	return e.client.Create(ctx, obj, opts...)
}

func (e *APIEstablisher) update(ctx context.Context, current, desired resource.Object, parent resource.Object, control bool, opts ...client.UpdateOption) error {
	// We add the parent as `owner` of the resources so that the resource doesn't
	// get deleted when the new revision doesn't include it in order not to lose
	// user data, such as custom resources of an old CRD.
	if pkgRef, ok := GetPackageOwnerReference(parent); ok {
		pkgRef.Controller = new(false)
		meta.AddOwnerReference(current, pkgRef)
	}

	if !control {
		meta.AddOwnerReference(current, meta.AsOwner(meta.TypedReferenceTo(parent, parent.GetObjectKind().GroupVersionKind())))
		return e.client.Update(ctx, current, opts...)
	}

	// If desire is to control object, we attempt to update the object by
	// setting the desired owner references equal to that of the current, adding
	// a controller reference to the parent, and setting the desired resource
	// version to that of the current.
	desired.SetOwnerReferences(current.GetOwnerReferences())

	ctrlRef := meta.AsController(meta.TypedReferenceTo(parent, parent.GetObjectKind().GroupVersionKind()))

	// A revision we're replacing may still be the object's controller, because
	// it hasn't relinquished control yet or because it was replaced or deleted
	// before it could. Demote it to be just an owner, so the hand-off doesn't depend on
	// the order in which the two revisions reconcile.
	if err := e.demoteOldController(ctx, desired, parent, ctrlRef); err != nil {
		return err
	}

	if err := meta.AddControllerReference(desired, ctrlRef); err != nil {
		return err
	}

	desired.SetResourceVersion(current.GetResourceVersion())

	// We need to attempt a merge here for known types.
	if err := e.merge(ctx, current, desired); err != nil {
		return err
	}

	// This should be a server side apply?
	return e.client.Update(ctx, desired, opts...)
}

// demoteOldController demotes obj's controller owner reference to a plain owner
// reference, so that want's owner can become the controller instead. It only
// does so when the current controller is a revision this parent may take over
// from: another revision of the same package, or a revision that no longer
// exists.
//
// We only get here for a revision whose desired state is active, and a package
// has at most one active revision, so taking control from a sibling revision is
// safe. It's what lets a package upgrade complete even if the outgoing revision
// never relinquishes control, e.g. because it was deleted, replaced, or paused.
func (e *APIEstablisher) demoteOldController(ctx context.Context, obj, parent resource.Object, want metav1.OwnerReference) error {
	c := metav1.GetControllerOf(obj)
	if c == nil || c.UID == want.UID {
		return nil
	}

	// Only ever take control from the same kind of revision we are. We compare
	// group and kind rather than the whole API version, so that we still
	// recognise a controller reference written through another version of our
	// own type, which the API server may well still serve.
	got := schema.FromAPIVersionAndKind(c.APIVersion, c.Kind).GroupKind()
	ours := schema.FromAPIVersionAndKind(want.APIVersion, want.Kind).GroupKind()

	if got != ours {
		return nil
	}

	ok, err := e.controlledByReplacedRevision(ctx, *c, parent)
	if err != nil {
		return err
	}

	if !ok {
		// Leave the current controller in place. AddControllerReference then
		// fails with the same error it always has, which is what we want for
		// an object that belongs to something else.
		return nil
	}

	// Keep the old revision as a plain owner rather than dropping it, so we
	// don't change when the object gets garbage collected.
	refs := slices.Clone(obj.GetOwnerReferences())
	for i := range refs {
		if refs[i].UID == c.UID {
			refs[i].Controller = new(false)
			break
		}
	}

	obj.SetOwnerReferences(refs)

	return nil
}

// deleteStaleMRD deletes a ManagedResourceDefinition that a replaced revision
// of the package established for a CRD that the package now ships as a plain
// CRD. Older versions of Crossplane converted kinds like ClusterProviderConfigUsage
// into MRDs, and the converter stopped doing so without removing the MRDs it
// had already created. Left in place, the stale MRD keeps deriving its own
// version of the CRD, and the MRD controller and this establisher overwrite each
// other's changes on every reconcile.
//
// The MRD is deleted with orphan propagation, so the CRD and its custom
// resources are kept. Only an MRD that our package owns, and that a replaced
// revision of the package controls, is ever deleted.
func (e *APIEstablisher) deleteStaleMRD(ctx context.Context, desired, parent resource.Object) error {
	if _, ok := desired.(*extv1.CustomResourceDefinition); !ok {
		return nil
	}

	mrd := &metav1.PartialObjectMetadata{}
	mrd.SetGroupVersionKind(v1alpha1.ManagedResourceDefinitionGroupVersionKind)

	if err := e.client.Get(ctx, types.NamespacedName{Name: desired.GetName()}, mrd); err != nil {
		return errors.Wrapf(resource.IgnoreNotFound(err), errFmtGetMRDForCRD, desired.GetName())
	}

	c := metav1.GetControllerOf(mrd)
	if c == nil {
		return nil
	}

	// Only ever delete an MRD controlled by the same kind of revision we are.
	if schema.FromAPIVersionAndKind(c.APIVersion, c.Kind).GroupKind() != parent.GetObjectKind().GroupVersionKind().GroupKind() {
		return nil
	}

	// Once the controlling revision is gone, its owner reference no longer says
	// which package the MRD belongs to, so check that the MRD is owned by our
	// package too. Every object a revision establishes carries its package as
	// an owner.
	pkgRef, ok := GetPackageOwnerReference(parent)
	if !ok || !hasOwner(mrd, pkgRef) {
		return nil
	}

	ok, err := e.controlledByReplacedRevision(ctx, *c, parent)
	if err != nil {
		return err
	}

	if !ok {
		return nil
	}

	// Only delete the MRD we just checked. If another revision adopts it in
	// the meantime the delete fails and we try again on the next reconcile.
	uid, rv := mrd.GetUID(), mrd.GetResourceVersion()

	return errors.Wrapf(resource.IgnoreNotFound(e.client.Delete(ctx, mrd,
		client.PropagationPolicy(metav1.DeletePropagationOrphan),
		client.Preconditions{UID: &uid, ResourceVersion: &rv},
	)), errFmtDeleteStaleMRD, mrd.GetName())
}

// controlledByReplacedRevision returns true if the supplied controller owner
// reference belongs to a revision of the same package as parent, or to a
// revision that no longer exists. Either way it will never relinquish control
// of the objects it established.
func (e *APIEstablisher) controlledByReplacedRevision(ctx context.Context, c metav1.OwnerReference, parent resource.Object) (bool, error) {
	pkg := parent.GetLabels()[v1.LabelParentPackage]
	if pkg == "" {
		// We can't tell what package we belong to, so we can't tell whether the
		// controller is a revision of it.
		return false, nil
	}

	// The controller is a revision of our own kind, so this is the type we need
	// to read it into.
	rev := e.newPackageRevision()

	err := e.client.Get(ctx, types.NamespacedName{Name: c.Name}, rev)
	if kerrors.IsNotFound(err) {
		// The revision that took control is gone. The API server garbage
		// collects the dangling owner reference eventually, but we don't want to
		// wait for it.
		return true, nil
	}

	if err != nil {
		return false, errors.Wrapf(err, errFmtGetControllingRevision, c.Kind, c.Name)
	}

	// A revision with the same name but a different UID replaced the one that
	// took control, so the original is gone too.
	if rev.GetUID() != c.UID {
		return true, nil
	}

	// Only take control from a revision of our own package.
	if rev.GetLabels()[v1.LabelParentPackage] != pkg {
		return false, nil
	}

	// Only take control from a revision that is on its way out. An active
	// revision should keep control of its objects, and taking it from one would
	// let a stale reconcile of a revision that was just deactivated take control
	// back from the revision that replaced it, and flap between the two.
	return rev.GetDesiredState() == v1.PackageRevisionInactive, nil
}

func (e *APIEstablisher) merge(_ context.Context, c, d resource.Object) error {
	if current, ok := c.(*v1alpha1.ManagedResourceDefinition); ok {
		desired, ok := d.(*v1alpha1.ManagedResourceDefinition)
		if !ok {
			return errors.Errorf("expected desired object to be *v1alpha1.ManagedResourceDefinition, got %T", d)
		}
		// Managed Resource Definitions' spec.state is controlled outside the APIEstablisher.
		if !desired.Spec.State.IsActive() {
			desired.Spec.State = current.Spec.State
		}
	}

	return nil
}

// GetPackageOwnerReference returns the owner reference that points to the owner
// package of given revision, if it can find one.
func GetPackageOwnerReference(rev resource.Object) (metav1.OwnerReference, bool) {
	name := rev.GetLabels()[v1.LabelParentPackage]
	for _, owner := range rev.GetOwnerReferences() {
		if owner.Name == name {
			return owner, true
		}
	}

	return metav1.OwnerReference{}, false
}

// FilteringEstablisher wraps another establisher, but filters the objects that
// get passed to it so that only certain kinds are allowed.
type FilteringEstablisher struct {
	wrap Establisher
	gks  []schema.GroupKind
}

// NewFilteringEstablisher creates a new FilteringEstablisher.
func NewFilteringEstablisher(wrap Establisher, gks ...schema.GroupKind) *FilteringEstablisher {
	return &FilteringEstablisher{
		wrap: wrap,
		gks:  gks,
	}
}

// Establish filters objects, then uses the wrapped establisher to establish
// them.
func (e *FilteringEstablisher) Establish(ctx context.Context, objects []runtime.Object, parent v1.PackageRevision, control bool) ([]xpv2.TypedReference, error) {
	filtered := make([]runtime.Object, 0, len(objects))
	for _, obj := range objects {
		if slices.Contains(e.gks, obj.GetObjectKind().GroupVersionKind().GroupKind()) {
			filtered = append(filtered, obj)
		}
	}

	return e.wrap.Establish(ctx, filtered, parent, control)
}

// ReleaseObjects uses the wrapped establisher to release objects.
func (e *FilteringEstablisher) ReleaseObjects(ctx context.Context, parent v1.PackageRevision) error {
	return e.wrap.ReleaseObjects(ctx, parent)
}
