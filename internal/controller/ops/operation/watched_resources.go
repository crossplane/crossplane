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
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/crossplane/crossplane/apis/v2/ops/v1alpha1"
)

func syntheticWatchedResource(op *v1alpha1.Operation) *kunstructured.Unstructured {
	a := op.GetAnnotations()
	if a[v1alpha1.AnnotationWatchedResourceResourceVersion] != v1alpha1.SyntheticResourceVersionDeleted {
		return nil
	}

	apiVersion := a[v1alpha1.AnnotationWatchedResourceAPIVersion]
	kind := a[v1alpha1.AnnotationWatchedResourceKind]
	name := a[v1alpha1.AnnotationWatchedResourceName]
	if apiVersion == "" || kind == "" || name == "" {
		return nil
	}

	r := &kunstructured.Unstructured{}
	r.SetAPIVersion(apiVersion)
	r.SetKind(kind)
	r.SetName(name)
	r.SetNamespace(a[v1alpha1.AnnotationWatchedResourceNamespace])
	r.SetResourceVersion(v1alpha1.SyntheticResourceVersionDeleted)
	// The original deletion timestamp is not stored in the annotations. Use
	// the Operation creation time as the deletion event timestamp.
	deletionTimestamp := op.GetCreationTimestamp()
	r.SetDeletionTimestamp(&deletionTimestamp)
	return r
}
