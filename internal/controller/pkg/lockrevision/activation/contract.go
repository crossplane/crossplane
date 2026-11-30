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
	"slices"
	"strings"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// migratePageSize is how many stored objects contract migrates per list call.
const migratePageSize = 500

// contract removes the fields and versions a committed LockRevision's schemas
// no longer define. It first migrates every stored object to its CRD's storage
// version, then drops the old versions from the CRD's stored versions, which
// lets the API server accept their removal.
func (r *Reconciler) contract(ctx context.Context, a *activation) (bool, string, error) {
	var waiting []string
	for _, c := range a.changes {
		for _, o := range c.toPkg.Objects {
			if !content.IsSchema(o.GroupVersionKind().GroupKind()) || !schema.Contracts(find(c.fromPkg, o), o) {
				continue
			}
			crds, err := content.RenderCRDs(o)
			if err != nil {
				return false, "", err
			}
			for _, crd := range crds {
				if err := r.migrate(ctx, crd); err != nil {
					return false, "", err
				}
			}
			d, err := r.apply.Desired(ctx, o, c.toRev, c.pkg)
			if err != nil {
				return false, "", err
			}
			if err := r.apply.Apply(ctx, d); err != nil {
				return false, "", err
			}
			ok, msg, err := r.apply.Ready(ctx, d)
			if err != nil {
				return false, "", err
			}
			if !ok {
				waiting = append(waiting, msg)
			}
		}
	}
	return len(waiting) == 0, strings.Join(waiting, "; "), nil
}

// migrate rewrites every object a CRD stores, so the API server stores each at
// the CRD's storage version, then records that only the storage version holds
// objects.
func (r *Reconciler) migrate(ctx context.Context, want *unstructured.Unstructured) error {
	crd := &extv1.CustomResourceDefinition{}
	if err := r.client.Get(ctx, types.NamespacedName{Name: want.GetName()}, crd); err != nil {
		if resource.IgnoreNotFound(err) == nil {
			// An inactive MRD has no CRD, and stores nothing.
			return nil
		}
		return errors.Wrapf(err, "cannot get CustomResourceDefinition %s", want.GetName())
	}
	storage := ""
	for _, v := range crd.Spec.Versions {
		if v.Storage {
			storage = v.Name
		}
	}
	if slices.Equal(crd.Status.StoredVersions, []string{storage}) {
		return nil
	}

	cont := ""
	for {
		l := &unstructured.UnstructuredList{}
		l.SetAPIVersion(crd.Spec.Group + "/" + storage)
		l.SetKind(crd.Spec.Names.ListKind)
		if err := r.client.List(ctx, l, client.Limit(migratePageSize), client.Continue(cont)); err != nil {
			return errors.Wrapf(err, "cannot list %s to migrate them", crd.GetName())
		}
		for i := range l.Items {
			// An update that changes nothing still rewrites the object at
			// the storage version. A conflict means someone else just
			// rewrote it.
			err := r.client.Update(ctx, &l.Items[i])
			if kerrors.IsConflict(err) {
				continue
			}
			if resource.IgnoreNotFound(err) != nil {
				return errors.Wrapf(err, "cannot migrate %s %s", crd.Spec.Names.Kind, l.Items[i].GetName())
			}
		}
		if cont = l.GetContinue(); cont == "" {
			break
		}
	}

	crd.Status.StoredVersions = []string{storage}
	return errors.Wrapf(r.client.Status().Update(ctx, crd), "cannot update the stored versions of %s", crd.GetName())
}
