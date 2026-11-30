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

// Package statusguard helps package controllers avoid no-op writes to the
// status subresource.
package statusguard

import (
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/runtime"
)

// A Snapshot is a copy of an object's status at a point in time.
type Snapshot struct {
	status any
	ok     bool
}

// Take a Snapshot of the supplied object's status.
func Take(obj runtime.Object) Snapshot {
	s, ok := status(obj)
	return Snapshot{status: s, ok: ok}
}

// Changed returns true if the status differs semantically, or can't be determined.
func (s Snapshot) Changed(obj runtime.Object) bool {
	if !s.ok {
		return true
	}

	now, ok := status(obj)
	if !ok {
		return true
	}

	return !equality.Semantic.DeepEqual(s.status, now)
}

// status returns a copy of the object's status, so mutating obj later doesn't
// change it.
func status(obj runtime.Object) (any, bool) {
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, false
	}

	return u["status"], true
}
