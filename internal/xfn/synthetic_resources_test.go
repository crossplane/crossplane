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

package xfn

import (
	"context"
	"testing"

	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	fnv1 "github.com/crossplane/crossplane/v2/proto/fn/v1"
)

func TestFetchSyntheticResourceByName(t *testing.T) {
	r := &kunstructured.Unstructured{}
	r.SetAPIVersion("v1")
	r.SetKind("ConfigMap")
	r.SetNamespace("default")
	r.SetName("deleted")
	r.SetResourceVersion("synthetic-deleted")
	ctx := ContextWithSyntheticResource(context.Background(), r)

	f := NewExistingRequiredResourcesFetcher(nil)
	rs := &fnv1.ResourceSelector{
		ApiVersion: "v1",
		Kind:       "ConfigMap",
		Namespace:  "default",
		Match: &fnv1.ResourceSelector_MatchName{
			MatchName: "deleted",
		},
	}

	resources, err := f.Fetch(ctx, rs)
	if err != nil {
		t.Fatalf("Fetch() returned an error: %v", err)
	}
	if len(resources.GetItems()) != 1 {
		t.Fatalf("expected one resource, got %d", len(resources.GetItems()))
	}

	metadata := resources.GetItems()[0].GetResource().GetFields()["metadata"].GetStructValue().GetFields()
	if metadata["name"].GetStringValue() != "deleted" {
		t.Fatalf("unexpected resource name: %v", metadata["name"])
	}
	if metadata["resourceVersion"].GetStringValue() != "synthetic-deleted" {
		t.Fatalf("unexpected resource version: %v", metadata["resourceVersion"])
	}
}
