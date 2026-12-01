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
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/cache"
)

func TestCoreCacheByObject(t *testing.T) {
	const ns = "crossplane-system"

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:          "s",
			Annotations:   map[string]string{"a": "b"},
			ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "x", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{}`)}}},
		},
		Data:       map[string][]byte{"password": []byte("secret")},
		StringData: map[string]string{"password": "secret"},
	}

	cases := map[string]struct {
		reason     string
		namespaced bool
		wantNS     map[string]cache.Config
	}{
		"ClusterWide": {
			reason: "Without a namespaced default cache, informers must be restricted to Crossplane's namespace.",
			wantNS: map[string]cache.Config{ns: {}},
		},
		"WatchCacheNamespaced": {
			reason:     "With a namespaced default cache, DefaultNamespaces already restricts informers.",
			namespaced: true,
			wantNS:     nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := coreCacheByObject(ns, tc.namespaced)

			wantTypes := map[string]bool{"*v1.Secret": false, "*v1.Deployment": false, "*v1.Service": false, "*v1.ServiceAccount": false}

			for obj, bo := range got {
				key := fmt.Sprintf("%T", obj)
				if _, ok := wantTypes[key]; !ok {
					t.Errorf("\n%s\nunexpected ByObject entry for %s", tc.reason, key)
					continue
				}

				wantTypes[key] = true

				if diff := cmp.Diff(tc.wantNS, bo.Namespaces); diff != "" {
					t.Errorf("\n%s\n%s: -want namespaces, +got namespaces:\n%s", tc.reason, key, diff)
				}

				if _, isSecret := obj.(*corev1.Secret); !isSecret {
					if bo.Transform != nil {
						t.Errorf("\n%s\n%s: want no transform, objects must stay complete in the cache", tc.reason, key)
					}

					continue
				}

				out, err := bo.Transform(secret.DeepCopy())
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				want := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
					Name:        "s",
					Annotations: secret.Annotations,
				}}
				if diff := cmp.Diff(want, out); diff != "" {
					t.Errorf("\n%s\nSecret transform: -want, +got:\n%s", tc.reason, diff)
				}
			}

			for k, seen := range wantTypes {
				if !seen {
					t.Errorf("\n%s\nmissing ByObject entry for %s", tc.reason, k)
				}
			}
		})
	}
}
