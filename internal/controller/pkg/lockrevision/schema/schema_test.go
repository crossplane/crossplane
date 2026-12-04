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

package schema

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func load(t *testing.T, name string) *unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(b, &u.Object); err != nil {
		t.Fatal(err)
	}
	return u
}

func TestStages(t *testing.T) {
	type args struct {
		stage    func(old, nu *unstructured.Unstructured) *unstructured.Unstructured
		old, new string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   string
	}{
		"ExpandAddsFieldsOnly": {
			reason: "Expanding adds the new object's fields to the old object's versions, including in array items, and changes nothing else: no new versions, no tightened validation, no storage switch, no removed fields.",
			args:   args{stage: Expand, old: "v1.yaml", new: "v2.yaml"},
			want:   "expand-v1-v2.yaml",
		},
		"ExpandNewAPI": {
			reason: "Expanding to an API that didn't exist installs it whole.",
			args:   args{stage: Expand, new: "v2.yaml"},
			want:   "v2.yaml",
		},
		"PromoteKeepsRemovedFields": {
			reason: "Promoting adds new versions, tightens validation, and switches the storage version, but keeps fields the new object removes.",
			args:   args{stage: Promote, old: "v1.yaml", new: "v2.yaml"},
			want:   "promote-v1-v2.yaml",
		},
		"PromoteKeepsRemovedVersions": {
			reason: "Promoting keeps versions the new object removes, as served versions that objects aren't stored at. A field whose type changes takes its new type.",
			args:   args{stage: Promote, old: "v2.yaml", new: "v3.yaml"},
			want:   "promote-v2-v3.yaml",
		},
		"ExpandMapsAndUnknownFields": {
			reason: "Expanding adds the fields a map's values gain, and starts preserving unknown fields. It doesn't turn an object into a map.",
			args:   args{stage: Expand, old: "map-v1.yaml", new: "map-v2.yaml"},
			want:   "expand-map-v1-v2.yaml",
		},
		"PromoteMapsAndUnknownFields": {
			reason: "Promoting keeps the fields a map's values lose, and keeps preserving unknown fields. An object that becomes a map takes its new type.",
			args:   args{stage: Promote, old: "map-v1.yaml", new: "map-v2.yaml"},
			want:   "promote-map-v1-v2.yaml",
		},
		"PromoteXRD": {
			reason: "An XRD marks its storage version as referenceable.",
			args:   args{stage: Promote, old: "xrd-v1.yaml", new: "xrd-v2.yaml"},
			want:   "xrd-promote-v1-v2.yaml",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var old *unstructured.Unstructured
			if tc.args.old != "" {
				old = load(t, tc.args.old)
			}
			got := tc.args.stage(old, load(t, tc.args.new))
			if diff := cmp.Diff(load(t, tc.want).Object, got.Object); diff != "" {
				t.Errorf("\n%s\nstage(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDiff(t *testing.T) {
	const api = "widgets.example.org"

	cases := map[string]struct {
		reason   string
		old, new string
		want     []v1alpha1.SchemaChange
	}{
		"Unchanged": {
			reason: "An unchanged schema has no changes.",
			old:    "v1.yaml",
			new:    "v1.yaml",
		},
		"AddVersionAndSwitchStorage": {
			reason: "Diff reports added fields and versions, tightened validation, removed fields, and a storage version switch.",
			old:    "v1.yaml",
			new:    "v2.yaml",
			want: []v1alpha1.SchemaChange{
				{Type: v1alpha1.SchemaValidationChanged, API: api, Version: "v1alpha1", Field: "spec.a"},
				{Type: v1alpha1.SchemaFieldAdded, API: api, Version: "v1alpha1", Field: "spec.b"},
				{Type: v1alpha1.SchemaFieldRemoved, API: api, Version: "v1alpha1", Field: "spec.old"},
				{Type: v1alpha1.SchemaFieldAdded, API: api, Version: "v1alpha1", Field: "spec.tags[*].value"},
				{Type: v1alpha1.SchemaStorageVersionChanged, API: api, Version: "v1beta1"},
				{Type: v1alpha1.SchemaVersionAdded, API: api, Version: "v1beta1"},
			},
		},
		"RemoveVersionAndChangeType": {
			reason: "Diff reports removed versions and changed field types.",
			old:    "v2.yaml",
			new:    "v3.yaml",
			want: []v1alpha1.SchemaChange{
				{Type: v1alpha1.SchemaVersionRemoved, API: api, Version: "v1alpha1"},
				{Type: v1alpha1.SchemaFieldTypeChanged, API: api, Version: "v1beta1", Field: "spec.a"},
			},
		},
		"MapsAndUnknownFields": {
			reason: "Diff reports fields a map's values gain and lose, an object becoming a map as a type change, and starting or stopping preserving unknown fields as adding or removing them.",
			old:    "map-v1.yaml",
			new:    "map-v2.yaml",
			want: []v1alpha1.SchemaChange{
				{Type: v1alpha1.SchemaFieldRemoved, API: api, Version: "v1alpha1", Field: "spec.config.*"},
				{Type: v1alpha1.SchemaFieldAdded, API: api, Version: "v1alpha1", Field: "spec.extra.*"},
				{Type: v1alpha1.SchemaFieldAdded, API: api, Version: "v1alpha1", Field: "spec.labels.*.added"},
				{Type: v1alpha1.SchemaFieldRemoved, API: api, Version: "v1alpha1", Field: "spec.labels.*.old"},
				{Type: v1alpha1.SchemaFieldTypeChanged, API: api, Version: "v1alpha1", Field: "spec.settings"},
			},
		},
		"NewAPI": {
			reason: "An API that didn't exist is added.",
			new:    "v1.yaml",
			want: []v1alpha1.SchemaChange{
				{Type: v1alpha1.SchemaAPIAdded, API: api},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var old *unstructured.Unstructured
			if tc.old != "" {
				old = load(t, tc.old)
			}
			got := Diff(api, old, load(t, tc.new))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nDiff(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestContracts(t *testing.T) {
	cases := map[string]struct {
		reason   string
		old, new string
		want     bool
	}{
		"RemovesFields": {
			reason: "A change that removes a field contracts.",
			old:    "v1.yaml",
			new:    "v2.yaml",
			want:   true,
		},
		"RemovesVersions": {
			reason: "A change that removes a version contracts.",
			old:    "v2.yaml",
			new:    "v3.yaml",
			want:   true,
		},
		"StopsPreservingUnknownFields": {
			reason: "A change that stops preserving unknown fields, or removes a field from a map's values, contracts.",
			old:    "map-v1.yaml",
			new:    "map-v2.yaml",
			want:   true,
		},
		"OnlyAdds": {
			reason: "A change that only adds doesn't contract.",
			old:    "expand-v1-v2.yaml",
			new:    "expand-v1-v2.yaml",
			want:   false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, Contracts(load(t, tc.old), load(t, tc.new))); diff != "" {
				t.Errorf("\n%s\nContracts(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestAddsFields(t *testing.T) {
	cases := map[string]struct {
		reason   string
		old, new string
		want     bool
	}{
		"AddsFields": {
			reason: "Expanding v1 to v2 adds fields.",
			old:    "v1.yaml",
			new:    "v2.yaml",
			want:   true,
		},
		"OnlyRemoves": {
			reason: "Expanding to a schema that only removes and retypes fields adds nothing.",
			old:    "v2.yaml",
			new:    "v3.yaml",
			want:   false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, AddsFields(load(t, tc.old), load(t, tc.new))); diff != "" {
				t.Errorf("\n%s\nAddsFields(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
