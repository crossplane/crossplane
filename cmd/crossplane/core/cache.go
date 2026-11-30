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

package core

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	kcache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const lastAppliedConfigAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// transformSlimObjectMeta keeps managed fields entries, since internal/ssa reads
// their managers.
func transformSlimObjectMeta(in any) (any, error) {
	obj, err := kmeta.Accessor(in)
	if err != nil {
		return in, nil //nolint:nilerr // Transforms must not fail on unknown types.
	}

	if a := obj.GetAnnotations(); a != nil {
		if _, ok := a[lastAppliedConfigAnnotation]; ok {
			// Mutating in place is safe because the cache owns the object.
			delete(a, lastAppliedConfigAnnotation)

			if len(a) == 0 {
				a = nil
			}

			obj.SetAnnotations(a)
		}
	}

	if mf := obj.GetManagedFields(); mf != nil {
		for i := range mf {
			mf[i].FieldsV1 = nil
		}

		obj.SetManagedFields(mf)
	}

	return in, nil
}

func transformChain(fns ...kcache.TransformFunc) kcache.TransformFunc {
	return func(in any) (any, error) {
		var err error

		for _, fn := range fns {
			if in, err = fn(in); err != nil {
				return nil, err
			}
		}

		return in, nil
	}
}

// transformStripSecret is safe only because Crossplane reads Secrets through an
// uncached client.
func transformStripSecret(in any) (any, error) {
	s, ok := in.(*corev1.Secret)
	if !ok {
		return in, nil
	}

	s.Data = nil
	s.StringData = nil
	s.ManagedFields = nil

	return s, nil
}

// coreCacheByObject returns the per-object cache options for the manager's
// cache. Per-object transforms replace DefaultTransform, so each entry includes
// the slimming transform.
func coreCacheByObject(namespace string, watchCacheNamespaced bool) map[client.Object]cache.ByObject {
	slim := kcache.TransformFunc(transformSlimObjectMeta)

	scope := func(bo cache.ByObject) cache.ByObject {
		// DefaultNamespaces already scopes these when the cache is namespaced.
		if !watchCacheNamespaced {
			bo.Namespaces = map[string]cache.Config{namespace: {}}
		}

		return bo
	}

	return map[client.Object]cache.ByObject{
		&corev1.Secret{}:         scope(cache.ByObject{Transform: transformChain(slim, transformStripSecret)}),
		&appsv1.Deployment{}:     scope(cache.ByObject{Transform: slim}),
		&corev1.Service{}:        scope(cache.ByObject{Transform: slim}),
		&corev1.ServiceAccount{}: scope(cache.ByObject{Transform: slim}),
	}
}
