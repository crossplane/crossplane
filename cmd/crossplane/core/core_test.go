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
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/customresourcesgate"
)

// The API extensions cache strips schemas from CRDs. Functions can require
// CRDs, which they read from the same cache as unstructured objects. This test
// guards that the transform leaves unstructured CRDs intact.
func TestTransformStripCRDSchema(t *testing.T) {
	schema := &extv1.CustomResourceValidation{OpenAPIV3Schema: &extv1.JSONSchemaProps{Type: "object"}}
	crd := func() *extv1.CustomResourceDefinition {
		return &extv1.CustomResourceDefinition{
			APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition",
			Spec: extv1.CustomResourceDefinitionSpec{
				Versions: []extv1.CustomResourceDefinitionVersion{{Name: "v1", Schema: schema}},
			},
		}
	}

	cases := map[string]struct {
		reason string
		obj    func(t *testing.T) any
		want   bool
	}{
		"TypedCRD": {
			reason: "Typed CRDs, read by the informer garbage collector and the OpenAPI cache invalidation, should have their schemas stripped.",
			obj:    func(_ *testing.T) any { return crd() },
			want:   false,
		},
		"UnstructuredCRD": {
			reason: "Unstructured CRDs, read by functions that require them, should keep their schemas.",
			obj: func(t *testing.T) any {
				t.Helper()
				u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(crd())
				if err != nil {
					t.Fatal(err)
				}
				return &kunstructured.Unstructured{Object: u}
			},
			want: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := customresourcesgate.TransformStripCRDSchema(tc.obj(t))
			if err != nil {
				t.Fatalf("\n%s\nTransformStripCRDSchema(...): unexpected error: %v", tc.reason, err)
			}

			if diff := cmp.Diff(tc.want, hasSchema(t, got)); diff != "" {
				t.Errorf("\n%s\nTransformStripCRDSchema(...): -want schema, +got schema:\n%s", tc.reason, diff)
			}
		})
	}
}

func hasSchema(t *testing.T, obj any) bool {
	t.Helper()

	switch o := obj.(type) {
	case *extv1.CustomResourceDefinition:
		return o.Spec.Versions[0].Schema != nil
	case *kunstructured.Unstructured:
		versions, _, err := kunstructured.NestedSlice(o.Object, "spec", "versions")
		if err != nil {
			t.Fatal(err)
		}
		_, ok := versions[0].(map[string]any)["schema"]
		return ok
	default:
		t.Fatalf("unexpected type %T", obj)
		return false
	}
}

func TestRestrictNamespacedEventFilter(t *testing.T) {
	cases := map[string]struct {
		reason       string
		obj          runtime.Object
		wantFiltered bool
		wantEmitted  bool
	}{
		"ClusterScopedResource": {
			reason: "Events for cluster-scoped resources should be filtered out to avoid emitting into the default namespace.",
			obj: &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name: "node-1",
				},
			},
			wantFiltered: true,
			wantEmitted:  false,
		},
		"DefaultNamespaceResource": {
			reason: "Events for resources in the default namespace should be filtered out.",
			obj: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cm-default",
					Namespace: corev1.NamespaceDefault,
				},
			},
			wantFiltered: true,
			wantEmitted:  false,
		},
		"NamespacedResource": {
			reason: "Events for resources in a non-default namespace should be emitted.",
			obj: &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cm-app",
					Namespace: "crossplane-system",
				},
			},
			wantFiltered: false,
			wantEmitted:  true,
		},
		"NonMetaObject": {
			reason:       "Events for objects without Kubernetes object metadata should be filtered out.",
			obj:          &runtime.Unknown{},
			wantFiltered: true,
			wantEmitted:  false,
		},
		"NilObject": {
			reason:       "Events for nil objects should be filtered out.",
			obj:          nil,
			wantFiltered: true,
			wantEmitted:  false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ev := event.Normal("TestReason", "test message")
			gotFiltered := restrictNamespacedEventFilter(tc.obj, ev)
			if diff := cmp.Diff(tc.wantFiltered, gotFiltered); diff != "" {
				t.Errorf("\n%s\nrestrictNamespacedEventFilter(...): -want, +got:\n%s", tc.reason, diff)
			}

			fakeRecorder := record.NewFakeRecorder(1)
			recorder := event.NewAPIRecorder(fakeRecorder, restrictNamespacedEventFilter)
			recorder.Event(tc.obj, ev)
			gotEmitted := len(fakeRecorder.Events) > 0
			if diff := cmp.Diff(tc.wantEmitted, gotEmitted); diff != "" {
				t.Errorf("\n%s\nAPIRecorder.Event(...): -want emitted, +got emitted:\n%s", tc.reason, diff)
			}
		})
	}
}
