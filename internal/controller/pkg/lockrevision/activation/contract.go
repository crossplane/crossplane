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
	"fmt"
	"slices"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// migratePageSize is how many stored objects we migrate per list call.
const migratePageSize = 500

// Contracts returns true if contracting any changed package's schemas would
// remove fields or versions from the live ones.
func Contracts(ctx context.Context, c client.Client, cs []Change, pkgs map[plan.Key]*content.Package) (bool, error) {
	for _, ch := range cs {
		for _, o := range pkgs[ch.Key()].Objects {
			if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			live, err := apply.Live(ctx, c, o)
			if err != nil {
				return false, err
			}
			if schema.Contracts(live, o) {
				return true, nil
			}
		}
	}
	return false, nil
}

// Contract takes a step to remove the fields and versions each changed
// package's live schemas have that its new schemas don't. It first migrates
// every object an API stores to the API's storage version, then removes old
// versions from what the CRD records it stores, which lets the API server
// accept their removal.
//
// It migrates stored objects a page at a time while the supplied function says
// to migrate more, starting where the supplied migration left off. It returns
// where it left off, which is nil once it's not migrating, and what it waits
// for.
func Contract(ctx context.Context, c client.Client, a Applier, cs []Change, pkgs map[plan.Key]*content.Package, m *v1alpha1.Migration, more func() bool) (*v1alpha1.Migration, []string, error) {
	var waiting []string
	for _, ch := range cs {
		for _, o := range pkgs[ch.Key()].Objects {
			if !content.IsSchema(o.GroupVersionKind().GroupKind()) {
				continue
			}
			d, err := a.Desired(ctx, o, ch.Revision, ch.Package)
			if err != nil {
				return m, nil, err
			}
			var done bool
			m, done, err = ContractSchema(ctx, c, a, o, d, m, more)
			if err != nil {
				return m, nil, err
			}
			if !done {
				return m, []string{fmt.Sprintf("migrating the objects %s stores to its storage version", m.API)}, nil
			}
			ok, msg, err := a.Ready(ctx, d)
			if err != nil {
				return m, nil, err
			}
			if !ok {
				waiting = append(waiting, msg)
			}
		}
	}
	return m, waiting, nil
}

// ContractSchema contracts a CRD, MRD, or XRD whose live schema has fields or
// versions the supplied new one doesn't. It migrates the objects stored at
// each CRD the schema defines, continuing the supplied migration if it's of
// one of them, then applies the supplied desired schema. It returns true once
// it has applied it, or if the schema needs no contracting. Otherwise it
// returns where migrating left off.
func ContractSchema(ctx context.Context, c client.Client, a Applier, nu, desired *unstructured.Unstructured, m *v1alpha1.Migration, more func() bool) (*v1alpha1.Migration, bool, error) {
	live, err := apply.Live(ctx, c, nu)
	if err != nil {
		return m, false, err
	}
	if !schema.Contracts(live, nu) {
		return m, true, nil
	}
	crds, err := content.RenderCRDs(nu)
	if err != nil {
		return m, false, err
	}
	for _, crd := range crds {
		from := ""
		if m != nil && m.API == crd.GetName() {
			from = m.Continue
		}
		next, done, err := Migrate(ctx, c, crd.GetName(), from, more)
		if err != nil {
			// We keep any progress we made before the error.
			if next != from {
				m = &v1alpha1.Migration{API: crd.GetName(), Continue: next}
			}
			return m, false, err
		}
		if !done {
			return &v1alpha1.Migration{API: crd.GetName(), Continue: next}, false, nil
		}
		m = nil
	}
	return m, true, a.Apply(ctx, desired)
}

// Migrate rewrites the objects a CRD stores, a page at a time from the supplied
// continue token, so the API server stores each at the CRD's storage version.
// It migrates at least one page, and starts another only while the supplied
// function says to migrate more. Once it has rewritten every object it records
// that the CRD only stores objects at its storage version, and returns true.
// Otherwise it returns the continue token of the next page.
func Migrate(ctx context.Context, c client.Client, name, from string, more func() bool) (string, bool, error) {
	crd := &extv1.CustomResourceDefinition{}
	if err := c.Get(ctx, types.NamespacedName{Name: name}, crd); err != nil {
		if resource.IgnoreNotFound(err) == nil {
			// An inactive MRD has no CRD, and stores nothing.
			return "", true, nil
		}
		return from, false, errors.Wrapf(err, "cannot get CustomResourceDefinition %s", name)
	}
	storage := ""
	for _, v := range crd.Spec.Versions {
		if v.Storage {
			storage = v.Name
		}
	}
	if slices.Equal(crd.Status.StoredVersions, []string{storage}) {
		return "", true, nil
	}

	cont := from
	for first := true; first || more(); first = false {
		l := &unstructured.UnstructuredList{}
		l.SetAPIVersion(crd.Spec.Group + "/" + storage)
		l.SetKind(crd.Spec.Names.ListKind)
		err := c.List(ctx, l, client.Limit(migratePageSize), client.Continue(cont))
		if kerrors.IsResourceExpired(err) {
			// The continue token is older than the list snapshot the
			// API server keeps. It returns a token that continues
			// from the same place in a newer snapshot. That's fine
			// for migrating, because the API server stores an object
			// written since at the storage version. Without one we
			// start again. Rewriting an object that's already at the
			// storage version changes nothing.
			cont = ""
			if s := kerrors.APIStatus(nil); errors.As(err, &s) {
				cont = s.Status().Continue
			}
			err = c.List(ctx, l, client.Limit(migratePageSize), client.Continue(cont))
		}
		if err != nil {
			return cont, false, errors.Wrapf(err, "cannot list %s to migrate them", name)
		}
		for i := range l.Items {
			// An update that changes nothing still rewrites the object at
			// the storage version. A conflict means someone else just
			// rewrote it.
			err := c.Update(ctx, &l.Items[i])
			if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return cont, false, errors.Wrapf(err, "cannot migrate %s %s", crd.Spec.Names.Kind, l.Items[i].GetName())
			}
		}
		if cont = l.GetContinue(); cont == "" {
			crd.Status.StoredVersions = []string{storage}
			if err := c.Status().Update(ctx, crd); err != nil {
				return "", false, errors.Wrapf(err, "cannot update the stored versions of %s", name)
			}
			return "", true, nil
		}
	}
	return cont, false, nil
}
