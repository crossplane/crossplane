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
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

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

// coreCacheByObject returns the per-object cache options for the manager's cache.
func coreCacheByObject(namespace string, watchCacheNamespaced bool) map[client.Object]cache.ByObject {
	scope := func(bo cache.ByObject) cache.ByObject {
		// DefaultNamespaces already scopes these when the cache is namespaced.
		if !watchCacheNamespaced {
			bo.Namespaces = map[string]cache.Config{namespace: {}}
		}

		return bo
	}

	return map[client.Object]cache.ByObject{
		&corev1.Secret{}:         scope(cache.ByObject{Transform: transformStripSecret}),
		&appsv1.Deployment{}:     scope(cache.ByObject{}),
		&corev1.Service{}:        scope(cache.ByObject{}),
		&corev1.ServiceAccount{}: scope(cache.ByObject{}),
	}
}
