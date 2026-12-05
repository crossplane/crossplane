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

package operation

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane/crossplane/apis/v2/ops/v1alpha1"
)

func TestSyntheticWatchedResource(t *testing.T) {
	op := &v1alpha1.Operation{}
	op.SetCreationTimestamp(metav1.Now())
	op.SetAnnotations(map[string]string{
		v1alpha1.AnnotationWatchedResourceAPIVersion:      "v1",
		v1alpha1.AnnotationWatchedResourceKind:            "ConfigMap",
		v1alpha1.AnnotationWatchedResourceName:            "deleted",
		v1alpha1.AnnotationWatchedResourceNamespace:       "default",
		v1alpha1.AnnotationWatchedResourceResourceVersion: v1alpha1.SyntheticResourceVersionDeleted,
	})

	r := syntheticWatchedResource(op)
	if r == nil {
		t.Fatal("expected a synthetic watched resource")
	}
	if r.GetAPIVersion() != "v1" || r.GetKind() != "ConfigMap" || r.GetName() != "deleted" || r.GetNamespace() != "default" {
		t.Fatalf("unexpected resource identity: %s %s %s/%s", r.GetAPIVersion(), r.GetKind(), r.GetNamespace(), r.GetName())
	}
	if r.GetResourceVersion() != v1alpha1.SyntheticResourceVersionDeleted {
		t.Fatalf("unexpected resource version: %s", r.GetResourceVersion())
	}
	if r.GetDeletionTimestamp() == nil {
		t.Fatal("expected a deletion timestamp")
	}

	op.GetAnnotations()[v1alpha1.AnnotationWatchedResourceResourceVersion] = ""
	if r := syntheticWatchedResource(op); r != nil {
		t.Fatal("expected no synthetic resource for a live watched resource")
	}

	op.GetAnnotations()[v1alpha1.AnnotationWatchedResourceResourceVersion] = v1alpha1.SyntheticResourceVersionDeleted
	delete(op.GetAnnotations(), v1alpha1.AnnotationWatchedResourceName)
	if r := syntheticWatchedResource(op); r != nil {
		t.Fatal("expected no synthetic resource when identity annotations are incomplete")
	}
}
