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
	"reflect"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// IgnoreMetadataChurn skips no-op updates that some providers emit on every poll.
func IgnoreMetadataChurn() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return !equalIgnoringMetadataChurn(e.ObjectOld, e.ObjectNew)
		},
	}
}

type unstructuredContent interface {
	UnstructuredContent() map[string]any
}

// Returns false when unsure so the event is processed.
func equalIgnoringMetadataChurn(a, b client.Object) bool {
	ua, ok := a.(unstructuredContent)
	if !ok {
		return false
	}

	ub, ok := b.(unstructuredContent)
	if !ok {
		return false
	}

	ca, cb := ua.UnstructuredContent(), ub.UnstructuredContent()
	if len(ca) != len(cb) {
		return false
	}

	for k, va := range ca {
		vb, ok := cb[k]
		if !ok {
			return false
		}

		if k == "metadata" {
			if !equalMetadata(va, vb) {
				return false
			}

			continue
		}

		if !reflect.DeepEqual(va, vb) {
			return false
		}
	}

	return true
}

func equalMetadata(a, b any) bool {
	ma, ok := a.(map[string]any)
	if !ok {
		return false
	}

	mb, ok := b.(map[string]any)
	if !ok {
		return false
	}

	ignored := func(k string) bool { return k == "resourceVersion" || k == "managedFields" }

	count := func(m map[string]any) int {
		n := 0

		for k := range m {
			if !ignored(k) {
				n++
			}
		}

		return n
	}

	if count(ma) != count(mb) {
		return false
	}

	for k, va := range ma {
		if ignored(k) {
			continue
		}

		vb, ok := mb[k]
		if !ok || !reflect.DeepEqual(va, vb) {
			return false
		}
	}

	return true
}
