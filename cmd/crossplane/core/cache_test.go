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
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/cache"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
)

const lastAppliedConfigAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

func TestTransformSlimObjectMeta(t *testing.T) {
	now := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	fields := &metav1.FieldsV1{Raw: []byte(`{"f:metadata":{"f:labels":{}}}`)}

	entries := func(withFields bool) []metav1.ManagedFieldsEntry {
		e := []metav1.ManagedFieldsEntry{
			{
				Manager:     "crossplane",
				Operation:   metav1.ManagedFieldsOperationApply,
				APIVersion:  "v1",
				Time:        &now,
				FieldsType:  "FieldsV1",
				Subresource: "",
			},
			{
				Manager:     "kubectl",
				Operation:   metav1.ManagedFieldsOperationUpdate,
				APIVersion:  "v1",
				Time:        &now,
				FieldsType:  "FieldsV1",
				Subresource: "status",
			},
		}
		if withFields {
			for i := range e {
				e[i].FieldsV1 = fields
			}
		}

		return e
	}

	type want struct {
		annotations   map[string]string
		managedFields []metav1.ManagedFieldsEntry
	}

	cases := map[string]struct {
		reason string
		in     any
		want   want
	}{
		"ClearsFieldsV1PreservesAnnotations": {
			reason: "Should clear each entry's FieldsV1 and preserve all annotations, including last-applied-configuration.",
			in: &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Name: "cm",
				Annotations: map[string]string{
					lastAppliedConfigAnnotation: `{"big":"blob"}`,
					"keep":                      "me",
				},
				ManagedFields: entries(true),
			}},
			want: want{
				annotations: map[string]string{
					lastAppliedConfigAnnotation: `{"big":"blob"}`,
					"keep":                      "me",
				},
				managedFields: entries(false),
			},
		},
		"NoAnnotationsOrManagedFields": {
			reason: "Should leave objects with nothing to slim untouched.",
			in:     &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm"}},
			want:   want{},
		},
		"Unstructured": {
			reason: "Should also clear FieldsV1 on unstructured objects and preserve annotations.",
			in: &kunstructured.Unstructured{Object: map[string]any{
				"apiVersion": "example.org/v1",
				"kind":       "Thing",
				"metadata": map[string]any{
					"name": "thing",
					"annotations": map[string]any{
						lastAppliedConfigAnnotation: "blob",
						"keep":                      "me",
					},
					"managedFields": []any{
						map[string]any{
							"manager":    "crossplane",
							"operation":  "Apply",
							"apiVersion": "example.org/v1",
							"fieldsType": "FieldsV1",
							"fieldsV1":   map[string]any{"f:spec": map[string]any{}},
						},
					},
				},
			}},
			want: want{
				annotations: map[string]string{
					lastAppliedConfigAnnotation: "blob",
					"keep":                      "me",
				},
				managedFields: []metav1.ManagedFieldsEntry{{
					Manager:    "crossplane",
					Operation:  metav1.ManagedFieldsOperationApply,
					APIVersion: "example.org/v1",
					FieldsType: "FieldsV1",
				}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := transformSlimObjectMeta(tc.in)
			if err != nil {
				t.Fatalf("\n%s\ntransformSlimObjectMeta(...): unexpected error: %v", tc.reason, err)
			}

			obj, ok := got.(metav1.Object)
			if !ok {
				t.Fatalf("unexpected type %T", got)
			}

			if diff := cmp.Diff(tc.want.annotations, obj.GetAnnotations()); diff != "" {
				t.Errorf("\n%s\ntransformSlimObjectMeta(...): -want annotations, +got annotations:\n%s", tc.reason, diff)
			}

			if diff := cmp.Diff(tc.want.managedFields, obj.GetManagedFields()); diff != "" {
				t.Errorf("\n%s\ntransformSlimObjectMeta(...): -want managed fields, +got managed fields:\n%s", tc.reason, diff)
			}
		})
	}

	t.Run("UnknownType", func(t *testing.T) {
		got, err := transformSlimObjectMeta("not an object")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		if diff := cmp.Diff("not an object", got); diff != "" {
			t.Errorf("-want, +got:\n%s", diff)
		}
	})
}

func TestCoreCacheByObject(t *testing.T) {
	const ns = "crossplane-system"

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s",
			Annotations: map[string]string{
				lastAppliedConfigAnnotation: `{"data":{"password":"c2VjcmV0"}}`,
			},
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

				if bo.Transform == nil {
					t.Errorf("\n%s\n%s: want a transform, since ByObject overrides DefaultTransform", tc.reason, key)
					continue
				}

				in := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "x", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{}`)}}},
				}}
				out, err := bo.Transform(in)
				if err != nil {
					t.Fatalf("%s: unexpected error: %v", key, err)
				}

				mf := out.(*corev1.ConfigMap).ManagedFields
				if len(mf) != 1 || mf[0].Manager != "x" || mf[0].FieldsV1 != nil {
					t.Errorf("\n%s\n%s: want managed fields to be slimmed, got %v", tc.reason, key, mf)
				}

				if _, isSecret := obj.(*corev1.Secret); isSecret {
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
			}

			for k, seen := range wantTypes {
				if !seen {
					t.Errorf("\n%s\nmissing ByObject entry for %s", tc.reason, k)
				}
			}
		})
	}
}

func TestCRDTransformChain(t *testing.T) {
	crd := &extv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "things.example.org",
			Annotations: map[string]string{lastAppliedConfigAnnotation: "blob"},
			ManagedFields: []metav1.ManagedFieldsEntry{
				{Manager: "crossplane", Operation: metav1.ManagedFieldsOperationApply, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{}`)}},
			},
		},
		Spec: extv1.CustomResourceDefinitionSpec{
			Versions: []extv1.CustomResourceDefinitionVersion{{
				Name:   "v1",
				Schema: &extv1.CustomResourceValidation{OpenAPIV3Schema: &extv1.JSONSchemaProps{Type: "object"}},
			}},
		},
	}

	got, err := transformChain(transformSlimObjectMeta, customresourcesgate.TransformStripCRDSchema)(crd)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := got.(*extv1.CustomResourceDefinition)

	if out.Spec.Versions[0].Schema != nil {
		t.Errorf("want schema to be stripped")
	}

	if len(out.Annotations) != 0 {
		t.Errorf("want last-applied annotation to be stripped by the CRD transform, got %v", out.Annotations)
	}

	for _, e := range out.ManagedFields {
		if e.FieldsV1 != nil {
			t.Errorf("want FieldsV1 to be cleared, got %v", out.ManagedFields)
		}
	}
}

func TestTransformChainError(t *testing.T) {
	errBoom := errors.New("boom")
	called := false

	_, err := transformChain(
		func(any) (any, error) { return nil, errBoom },
		func(in any) (any, error) { called = true; return in, nil },
	)(&corev1.ConfigMap{})

	if !errors.Is(err, errBoom) {
		t.Errorf("want %v, got %v", errBoom, err)
	}

	if called {
		t.Errorf("want chain to stop at the first error")
	}
}
