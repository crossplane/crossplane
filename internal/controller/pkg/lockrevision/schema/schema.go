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

// Package schema stages changes to the schemas of CRDs, MRDs, and XRDs, and
// compares schemas to find what a change does.
//
// A schema change happens in three stages around the handoff from an old
// runtime to a new one:
//
//   - Expand, before the handoff, adds new fields to existing versions.
//   - Promote, once the new runtime serves, adds new versions, tightens
//     validation, and switches the storage version.
//   - Contract, after the change commits, removes fields and versions. The
//     caller must first migrate stored objects to the storage version.
//
// CRDs, MRDs, and XRDs all keep their versions at spec.versions, each with a
// schema at schema.openAPIV3Schema. They differ only in the field that marks a
// version as the one objects are stored at: storage for CRDs and MRDs,
// referenceable for XRDs.
package schema

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

// storageField returns the field that marks an object's storage version.
func storageField(u *unstructured.Unstructured) string {
	if u.GetKind() == "CompositeResourceDefinition" {
		return "referenceable"
	}
	return "storage"
}

// versions returns an object's versions, by name, and their order.
func versions(u *unstructured.Unstructured) (map[string]map[string]any, []string) {
	vs, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	out := make(map[string]map[string]any, len(vs))
	order := make([]string, 0, len(vs))
	for _, v := range vs {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		out[name] = m
		order = append(order, name)
	}
	return out, order
}

func openAPI(v map[string]any) map[string]any {
	s, _, _ := unstructured.NestedMap(v, "schema", "openAPIV3Schema")
	return s
}

func setOpenAPI(v map[string]any, s map[string]any) {
	if s == nil {
		return
	}
	_ = unstructured.SetNestedMap(v, s, "schema", "openAPIV3Schema")
}

// StorageVersion returns the name of an object's storage version.
func StorageVersion(u *unstructured.Unstructured) string {
	vs, order := versions(u)
	f := storageField(u)
	for _, name := range order {
		if b, _ := vs[name][f].(bool); b {
			return name
		}
	}
	return ""
}

// Expand returns the old object, with each of its versions given the fields
// the new object adds to that version. It changes nothing else.
func Expand(old, nu *unstructured.Unstructured) *unstructured.Unstructured {
	if old == nil {
		return nu.DeepCopy()
	}
	out := old.DeepCopy()
	ovs, order := versions(out)
	nvs, _ := versions(nu)

	result := make([]any, 0, len(order))
	for _, name := range order {
		v := ovs[name]
		if n, ok := nvs[name]; ok {
			setOpenAPI(v, addFields(openAPI(v), openAPI(n)))
		}
		result = append(result, v)
	}
	_ = unstructured.SetNestedSlice(out.Object, result, "spec", "versions")
	return out
}

// Promote returns the new object, with the old object's versions and fields
// that the new object removes kept, so a later contract can remove them once
// stored objects have migrated.
func Promote(old, nu *unstructured.Unstructured) *unstructured.Unstructured {
	out := nu.DeepCopy()
	if old == nil {
		return out
	}
	ovs, oorder := versions(old)
	nvs, norder := versions(out)
	f := storageField(out)

	result := make([]any, 0, len(norder)+len(oorder))
	for _, name := range norder {
		v := nvs[name]
		if o, ok := ovs[name]; ok {
			setOpenAPI(v, keepFields(openAPI(v), openAPI(o)))
		}
		result = append(result, v)
	}
	for _, name := range oorder {
		if _, ok := nvs[name]; ok {
			continue
		}
		v := ovs[name]
		v[f] = false
		result = append(result, v)
	}
	_ = unstructured.SetNestedSlice(out.Object, result, "spec", "versions")
	return out
}

// Contracts returns true if contracting from the old object to the new one
// removes anything, which means stored objects must migrate first.
func Contracts(old, nu *unstructured.Unstructured) bool {
	if old == nil {
		return false
	}
	return !reflect.DeepEqual(Promote(old, nu).Object, nu.Object)
}

// addFields returns the old schema with every property the new schema adds. A
// schema that starts preserving unknown fields adds them all.
func addFields(old, nu map[string]any) map[string]any {
	if old == nil || nu == nil || changesType(old, nu) {
		return old
	}
	out := maps.Clone(old)
	if p, _ := nu[keyPreserveUnknownFields].(bool); p {
		out[keyPreserveUnknownFields] = true
	}
	op, _ := old["properties"].(map[string]any)
	np, _ := nu["properties"].(map[string]any)
	if np != nil {
		props := maps.Clone(op)
		if props == nil {
			props = map[string]any{}
		}
		for k, nv := range np {
			ov, ok := props[k]
			if !ok {
				props[k] = nv
				continue
			}
			om, _ := ov.(map[string]any)
			nm, _ := nv.(map[string]any)
			props[k] = addFields(om, nm)
		}
		out["properties"] = props
	}
	for _, k := range []string{"items", "additionalProperties"} {
		if oi, ok := old[k].(map[string]any); ok {
			if ni, ok := nu[k].(map[string]any); ok {
				out[k] = addFields(oi, ni)
			}
		}
	}
	return out
}

// keepFields returns the new schema with every property the old schema has
// that the new one removes. A schema that stops preserving unknown fields keeps
// preserving them.
func keepFields(nu, old map[string]any) map[string]any {
	if nu == nil || old == nil || changesType(old, nu) {
		return nu
	}
	out := maps.Clone(nu)
	if p, _ := old[keyPreserveUnknownFields].(bool); p {
		out[keyPreserveUnknownFields] = true
	}
	np, _ := nu["properties"].(map[string]any)
	op, _ := old["properties"].(map[string]any)
	if op != nil {
		props := maps.Clone(np)
		if props == nil {
			props = map[string]any{}
		}
		for k, ov := range op {
			nv, ok := props[k]
			if !ok {
				props[k] = ov
				continue
			}
			nm, _ := nv.(map[string]any)
			om, _ := ov.(map[string]any)
			props[k] = keepFields(nm, om)
		}
		out["properties"] = props
	}
	for _, k := range []string{"items", "additionalProperties"} {
		if ni, ok := nu[k].(map[string]any); ok {
			if oi, ok := old[k].(map[string]any); ok {
				out[k] = keepFields(ni, oi)
			}
		}
	}
	return out
}

// Diff returns the changes from an old CRD to a new one. Callers render MRDs
// and XRDs to CRDs before comparing them.
func Diff(api string, old, nu *unstructured.Unstructured) []v1alpha1.SchemaChange {
	if old == nil {
		return []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIAdded, API: api}}
	}
	if nu == nil {
		return []v1alpha1.SchemaChange{{Type: v1alpha1.SchemaAPIRemoved, API: api}}
	}

	var out []v1alpha1.SchemaChange
	ovs, oorder := versions(old)
	nvs, norder := versions(nu)

	for _, name := range norder {
		if _, ok := ovs[name]; !ok {
			out = append(out, v1alpha1.SchemaChange{Type: v1alpha1.SchemaVersionAdded, API: api, Version: name})
		}
	}
	for _, name := range oorder {
		n, ok := nvs[name]
		if !ok {
			out = append(out, v1alpha1.SchemaChange{Type: v1alpha1.SchemaVersionRemoved, API: api, Version: name})
			continue
		}
		out = append(out, diffSchema(api, name, "", openAPI(ovs[name]), openAPI(n))...)
	}
	if o, n := StorageVersion(old), StorageVersion(nu); o != n {
		out = append(out, v1alpha1.SchemaChange{Type: v1alpha1.SchemaStorageVersionChanged, API: api, Version: n})
	}

	slices.SortStableFunc(out, func(a, b v1alpha1.SchemaChange) int {
		if c := strings.Compare(a.Version, b.Version); c != 0 {
			return c
		}
		if c := strings.Compare(a.Field, b.Field); c != 0 {
			return c
		}
		return strings.Compare(string(a.Type), string(b.Type))
	})
	return out
}

// keyPreserveUnknownFields is the schema keyword that keeps fields a schema
// doesn't define, rather than pruning them.
const keyPreserveUnknownFields = "x-kubernetes-preserve-unknown-fields"

// validation returns the parts of a schema node that validate it: everything
// but its description, its children, its type, and whether it keeps unknown
// fields.
func validation(s map[string]any) map[string]any {
	out := maps.Clone(s)
	for _, k := range []string{"description", "properties", "items", "type", "additionalProperties", keyPreserveUnknownFields} {
		delete(out, k)
	}
	return out
}

func diffSchema(api, version, path string, old, nu map[string]any) []v1alpha1.SchemaChange {
	if old == nil || nu == nil {
		return nil
	}
	change := func(t v1alpha1.SchemaChangeType, field string) v1alpha1.SchemaChange {
		return v1alpha1.SchemaChange{Type: t, API: api, Version: version, Field: field}
	}

	if changesType(old, nu) {
		return []v1alpha1.SchemaChange{change(v1alpha1.SchemaFieldTypeChanged, path)}
	}

	var out []v1alpha1.SchemaChange
	if !equal(validation(old), validation(nu)) {
		out = append(out, change(v1alpha1.SchemaValidationChanged, path))
	}

	// The API server prunes the fields a schema doesn't define unless it
	// preserves them, so no longer preserving them removes them.
	unknown := strings.TrimPrefix(path+".*", ".")
	oKeep, _ := old[keyPreserveUnknownFields].(bool)
	nKeep, _ := nu[keyPreserveUnknownFields].(bool)
	switch {
	case oKeep && !nKeep:
		out = append(out, change(v1alpha1.SchemaFieldRemoved, unknown))
	case !oKeep && nKeep:
		out = append(out, change(v1alpha1.SchemaFieldAdded, unknown))
	}
	oa, _ := old["additionalProperties"].(map[string]any)
	na, _ := nu["additionalProperties"].(map[string]any)
	out = append(out, diffSchema(api, version, unknown, oa, na)...)

	op, _ := old["properties"].(map[string]any)
	np, _ := nu["properties"].(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(op)) {
		child := strings.TrimPrefix(path+"."+k, ".")
		nv, ok := np[k]
		if !ok {
			out = append(out, change(v1alpha1.SchemaFieldRemoved, child))
			continue
		}
		om, _ := op[k].(map[string]any)
		nm, _ := nv.(map[string]any)
		out = append(out, diffSchema(api, version, child, om, nm)...)
	}
	for _, k := range slices.Sorted(maps.Keys(np)) {
		if _, ok := op[k]; !ok {
			out = append(out, change(v1alpha1.SchemaFieldAdded, strings.TrimPrefix(path+"."+k, ".")))
		}
	}

	oi, _ := old["items"].(map[string]any)
	ni, _ := nu["items"].(map[string]any)
	out = append(out, diffSchema(api, version, path+"[*]", oi, ni)...)
	return out
}

// changesType returns true if a schema node's type changes. A map's values
// have a schema, under additionalProperties, so an object that becomes a map,
// or stops being one, changes its type too.
func changesType(old, nu map[string]any) bool {
	_, oMap := old["additionalProperties"].(map[string]any)
	_, nMap := nu["additionalProperties"].(map[string]any)
	return old["type"] != nu["type"] || oMap != nMap
}

// equal compares two JSON values, ignoring the difference between number
// types that JSON round trips introduce.
func equal(a, b any) bool {
	ja, _ := json.Marshal(a) //nolint:errchkjson // Values came from JSON.
	jb, _ := json.Marshal(b) //nolint:errchkjson // Values came from JSON.
	return bytes.Equal(ja, jb)
}

// AddsFields returns true if expanding from the old object to the new one adds
// any fields.
func AddsFields(old, nu *unstructured.Unstructured) bool {
	if old == nil {
		return false
	}
	return !equal(Expand(old, nu).Object, old.Object)
}
