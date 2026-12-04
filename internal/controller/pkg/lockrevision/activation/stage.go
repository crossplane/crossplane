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
	"iter"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// A StageFn returns the object that stages a change from the live schema to
// a new one, like schema.Expand or schema.Promote. The live schema is nil if
// the API doesn't exist yet.
type StageFn func(live, nu *unstructured.Unstructured) *unstructured.Unstructured

// An OwnerFn returns the package that owns a change's schemas while they're
// staged.
type OwnerFn func(c Change) client.Object

// ExpandOwner returns the package that owns a change's expanded schemas: the
// package it hands over from, whose runtime serves any conversion webhook
// until the hand-off.
func ExpandOwner(c Change) client.Object {
	if c.FromOwner != nil {
		return c.FromOwner
	}
	return c.Package
}

// PromoteOwner returns the package that owns a change's promoted schemas: the
// package itself.
func PromoteOwner(c Change) client.Object { return c.Package }

// A Schema is a CRD, MRD, or XRD a changed package installs.
type Schema struct {
	// Change whose package installs the schema.
	Change Change

	// New schema, as the package installs it, or nil if the package no
	// longer installs it.
	New *unstructured.Unstructured

	// Live schema the API server serves, or nil if the API doesn't exist
	// yet.
	Live *unstructured.Unstructured
}

// Schemas yields each CRD, MRD, and XRD each changed package installs, with
// the live schema it changes. It stops after the first error reading a live
// schema.
func Schemas(ctx context.Context, c client.Client, cs []Change, pkgs map[plan.Key]*content.Package) iter.Seq2[Schema, error] {
	return func(yield func(Schema, error) bool) {
		for _, ch := range cs {
			for _, o := range pkgs[ch.Key()].Objects {
				if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
					continue
				}
				live, err := apply.Live(ctx, c, o)
				if !yield(Schema{Change: ch, New: o, Live: live}, err) || err != nil {
					return
				}
			}
		}
	}
}

// Stage applies a stage of the schemas each changed package installs,
// controlled by its new revision, and returns what the API server doesn't
// serve yet.
//
// We stage each schema from the live one, not from what the old revision's
// package installed. The live schema may keep fields and versions an earlier
// LockRevision didn't contract, which we must keep until we migrate the
// objects stored at them. And we needn't fetch the old package, which the
// registry may no longer serve.
//
// Applying a schema is expensive for a large provider. A stage that only adds
// to the live schema, as expanding does, skips a schema the live one already
// contains. Any other stage always applies, because containing what it applies
// doesn't mean the live schema lacks what it removes, like validation the new
// schema drops.
func Stage(ctx context.Context, c client.Client, a Applier, cs []Change, pkgs map[plan.Key]*content.Package, stage StageFn, owner OwnerFn, additive bool) ([]string, error) {
	var waiting []string
	for s, err := range Schemas(ctx, c, cs, pkgs) {
		if err != nil {
			return nil, err
		}
		d, err := a.Desired(ctx, stage(s.Live, s.New), s.Change.Revision, owner(s.Change))
		if err != nil {
			return nil, err
		}
		if !additive || s.Live == nil || !apply.Contains(s.Live.Object, d.Object) {
			if err := a.Apply(ctx, d); err != nil {
				return nil, err
			}
		}
		ok, msg, err := a.Ready(ctx, d)
		if err != nil {
			return nil, err
		}
		if !ok {
			waiting = append(waiting, msg)
		}
	}
	return waiting, nil
}

// AddsFields returns true if expanding any changed package's schemas adds
// fields to the live ones. A new API adds no fields an old runtime could drop.
func AddsFields(ctx context.Context, c client.Client, cs []Change, pkgs map[plan.Key]*content.Package) (bool, error) {
	for s, err := range Schemas(ctx, c, cs, pkgs) {
		if err != nil {
			return false, err
		}
		if schema.AddsFields(s.Live, s.New) {
			return true, nil
		}
	}
	return false, nil
}

// Compose applies the objects each changed package installs that don't define
// APIs, controlled by its new revision, and activates each changed
// configuration's new revision. We apply every one, because a package may
// remove a field from an object as well as add one.
func Compose(ctx context.Context, c client.Client, a Applier, cs []Change, pkgs map[plan.Key]*content.Package) error {
	for _, ch := range cs {
		for _, o := range pkgs[ch.Key()].Objects {
			if content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			d, err := a.Desired(ctx, o, ch.Revision, ch.Package)
			if err != nil {
				return err
			}
			if err := a.Apply(ctx, d); err != nil {
				return err
			}
		}
		if ch.HandOff.Kind == plan.KindConfiguration {
			if err := SetDesiredState(ctx, c, ch.Revision, v1.PackageRevisionActive); err != nil {
				return err
			}
		}
	}
	return nil
}

// Retire stops each revision a LockRevision handed over from, and deletes the
// packages it replaced. If prune is true it also deletes the objects each old
// revision installed that its new revision doesn't. CRDs, MRDs, and XRDs stay,
// because an API only moves forward.
//
// A LockRevision that gave up rolling forward may not have handed every
// runtime over. The old runtime may then be the only one its package runs, so
// we leave it, and the package it replaced.
func Retire(ctx context.Context, c client.Client, lr *v1alpha1.LockRevision, cs []Change, prune bool) error {
	unfinished := Unfinished(lr)
	for _, ch := range cs {
		if ch.From == nil || unfinished[ch.Key()] {
			continue
		}
		if err := SetDesiredState(ctx, c, ch.From, v1.PackageRevisionInactive); err != nil {
			return err
		}
		// Deleting a package this one replaced garbage collects what its
		// revision installed.
		if !prune || ch.HandOff.From.Package != ch.HandOff.Name {
			continue
		}
		if err := Prune(ctx, c, ch.From, ch.HandOff.Kind, ch.HandOff.From.Package); err != nil {
			return err
		}
	}
	for _, pc := range lr.Spec.Changes {
		if pc.ReplacedBy == "" || unfinished[plan.Key{Kind: pc.Kind, Name: pc.ReplacedBy}] {
			continue
		}
		p, err := GetPackage(ctx, c, plan.Key{Kind: pc.Kind, Name: pc.Name})
		if resource.IgnoreNotFound(err) != nil {
			return err
		}
		if err != nil {
			continue
		}
		if err := c.Delete(ctx, p); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete replaced %s %s", pc.Kind, pc.Name)
		}
	}
	return nil
}

// Unfinished returns the packages whose runtimes a LockRevision didn't finish
// handing over.
func Unfinished(lr *v1alpha1.LockRevision) map[plan.Key]bool {
	out := map[plan.Key]bool{}
	for _, ho := range lr.Status.HandOffs {
		if ch := (Change{HandOff: ho}); ch.HasRuntime() && ho.FinishTime == nil {
			out[ch.Key()] = true
		}
	}
	return out
}

// Prune deletes the objects an old revision of the package of the supplied kind
// and name installed that it still controls, other than CRDs, MRDs, and XRDs.
// Composing applies every object the new revision installs, controlled by it,
// so the old revision controls only what the new one doesn't install. The
// revision controller records what a revision installs in its status.
func Prune(ctx context.Context, c client.Client, rev v1.PackageRevision, kind, pkg string) error {
	for _, ref := range rev.GetPackageRevisionStatus().ObjectRefs {
		gvk := kschema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
		if content.IsSchema(gvk.GroupKind()) {
			continue
		}
		name := ref.Name
		if ref.Kind == "ValidatingWebhookConfiguration" || ref.Kind == "MutatingWebhookConfiguration" {
			name = apply.WebhookConfigurationName(kind, pkg)
		}
		live := &unstructured.Unstructured{}
		live.SetGroupVersionKind(gvk)
		if err := c.Get(ctx, types.NamespacedName{Name: name}, live); err != nil {
			if resource.IgnoreNotFound(err) == nil {
				continue
			}
			return errors.Wrapf(err, "cannot get %s %s", ref.Kind, name)
		}
		if !metav1.IsControlledBy(live, rev) {
			continue
		}
		if err := c.Delete(ctx, live); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete %s %s", ref.Kind, name)
		}
	}
	return nil
}

// RestoreControl gives a change's old revision back control of the schemas it
// installed, which expanding them gave to the new revision. It applies each
// schema as it is, because aborting is only possible until expanding schemas
// adds fields. The revision controller records what a revision installs in
// its status. We find what the new revision controls by its name, because
// someone may have deleted it.
func RestoreControl(ctx context.Context, c client.Client, a Applier, ch Change) error {
	for _, ref := range ch.From.GetPackageRevisionStatus().ObjectRefs {
		gvk := kschema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
		if !content.IsSchema(gvk.GroupKind()) {
			continue
		}
		o := &unstructured.Unstructured{}
		o.SetGroupVersionKind(gvk)
		o.SetName(ref.Name)
		live, err := apply.Live(ctx, c, o)
		if err != nil {
			return err
		}
		if live == nil {
			continue
		}
		if ref := metav1.GetControllerOf(live); ref == nil || ref.Kind != ch.HandOff.Kind+"Revision" || ref.Name != ch.Locked.Revision {
			continue
		}
		d, err := a.Desired(ctx, live, ch.From, ch.FromOwner)
		if err != nil {
			return err
		}
		if err := a.Apply(ctx, d); err != nil {
			return err
		}
	}
	return nil
}
