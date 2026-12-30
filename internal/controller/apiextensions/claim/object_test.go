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

package claim

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestWithoutReservedK8sEntries(t *testing.T) {
	in := map[string]string{
		"kubernetes.io/some-anno":            "filter-me-out",
		"kubectl.kubernetes.io/last-applied": "filter-me-out",
		"k8s.io/some-label":                  "filter-me-out",
		"app.k8s.io/name":                    "filter-me-out",
		"notkubernetes.io/team":              "keep-me",
		"fakek8s.io/team":                    "keep-me",
		"example.com/team":                   "keep-me",
		"team":                               "keep-me",
	}

	want := map[string]string{
		"notkubernetes.io/team": "keep-me",
		"fakek8s.io/team":       "keep-me",
		"example.com/team":      "keep-me",
		"team":                  "keep-me",
	}

	if diff := cmp.Diff(want, withoutReservedK8sEntries(in)); diff != "" {
		t.Errorf("withoutReservedK8sEntries(...): -want, +got:\n%s", diff)
	}
}
