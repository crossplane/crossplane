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

package composite

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func TestIgnoreMetadataChurn(t *testing.T) {
	base := func() *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "example.org/v1",
			"kind":       "Thing",
			"metadata": map[string]any{
				"name":            "a",
				"resourceVersion": "1",
				"generation":      int64(3),
				"labels":          map[string]any{"x": "y"},
				"managedFields":   []any{map[string]any{"manager": "provider", "time": "t1"}},
			},
			"spec":   map[string]any{"size": "small"},
			"status": map[string]any{"atProvider": map[string]any{"id": "1"}},
		}}
	}

	cases := map[string]struct {
		reason string
		mutate func(o *unstructured.Unstructured)
		want   bool
	}{
		"OnlyResourceVersionAndManagedFields": {
			reason: "A write that only bumps managed field times must not reconcile composites.",
			mutate: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "2", "metadata", "resourceVersion")
				_ = unstructured.SetNestedSlice(o.Object, []any{map[string]any{"manager": "provider", "time": "t2"}}, "metadata", "managedFields")
			},
			want: false,
		},
		"SpecChanged": {
			reason: "A spec change must reconcile.",
			mutate: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "large", "spec", "size")
			},
			want: true,
		},
		"StatusChanged": {
			reason: "A status change, for example readiness, must reconcile.",
			mutate: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "2", "status", "atProvider", "id")
			},
			want: true,
		},
		"LabelChanged": {
			reason: "A metadata change other than resourceVersion and managedFields must reconcile.",
			mutate: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "z", "metadata", "labels", "x")
			},
			want: true,
		},
		"DeletionTimestampAdded": {
			reason: "A deletion must reconcile.",
			mutate: func(o *unstructured.Unstructured) {
				_ = unstructured.SetNestedField(o.Object, "2026-01-01T00:00:00Z", "metadata", "deletionTimestamp")
			},
			want: true,
		},
	}

	p := IgnoreMetadataChurn()

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			oldObj, newObj := base(), base()
			tc.mutate(newObj)

			got := p.Update(event.UpdateEvent{ObjectOld: client.Object(oldObj), ObjectNew: client.Object(newObj)})
			if got != tc.want {
				t.Errorf("\n%s\nUpdate(...): want %t, got %t", tc.reason, tc.want, got)
			}
		})
	}

	if !p.Create(event.CreateEvent{Object: base()}) {
		t.Error("Create events must pass.")
	}

	if !p.Delete(event.DeleteEvent{Object: base()}) {
		t.Error("Delete events must pass.")
	}
}
