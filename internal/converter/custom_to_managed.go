/*
Copyright 2025 The Crossplane Authors.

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

// Package converter holds resource converter helpers.
package converter

import (
	"encoding/json"
	"reflect"
	"slices"

	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"

	"github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
)

// CustomResourceDefinition type metadata.
//
//nolint:gochecknoglobals // These should be globals.
var (
	customResourceDefinition     = reflect.TypeFor[extv1.CustomResourceDefinition]().Name()
	customResourceDefinitionKind = extv1.SchemeGroupVersion.WithKind(customResourceDefinition)
)

// Non-managed resource kinds that should not be converted to MRDs.
const (
	kindProviderConfig             = "ProviderConfig"
	kindClusterProviderConfig      = "ClusterProviderConfig"
	kindProviderConfigUsage        = "ProviderConfigUsage"
	kindClusterProviderConfigUsage = "ClusterProviderConfigUsage"
)

// CustomToManagedResourceDefinitions converts managed resource CRDs to MRDs
// while leaving other CRDs (like ProviderConfig) unchanged. The returned
// slice contains a mix of converted MRDs and unchanged CRDs.
func CustomToManagedResourceDefinitions(defaultActive bool, objects ...runtime.Object) ([]runtime.Object, error) {
	var errs []error

	extv1.Kind(customResourceDefinition)
	for i, obj := range objects {
		if obj.GetObjectKind().GroupVersionKind() != customResourceDefinitionKind {
			continue
		}

		// The object has to be either an unstructured.Unstructured object or a
		// CustomResourceDefinition. To convert, all we need to worry about is
		// the metadata and spec.state.
		if crd, ok := obj.(*extv1.CustomResourceDefinition); ok {
			if !isManagedResourceKind(crd.Spec.Names.Kind) {
				// Keep non-managed resources (like ProviderConfig) as regular CRDs.
				// Don't mutate the original object just in-case it is used elsewhere.
				objects[i] = crd.DeepCopy()
				continue
			}

			mrd, err := typedCRDToMRD(defaultActive, crd)
			if err != nil {
				errs = append(errs, err)
				continue
			}

			objects[i] = mrd

			continue
		}

		// Don't mutate the original object just in-case it is used elsewhere.
		obj := obj.DeepCopyObject()

		switch o := obj.(type) {
		case *unstructured.Unstructured:
			if !isManagedResource(o.Object) {
				// Keep non-managed resources (like ProviderConfig) as regular CRDs
				objects[i] = obj
				continue
			}
			mrdObject, err := convertCRDToMRD(defaultActive, o.Object)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			objects[i] = mrdObject
		default:
			b, err := json.Marshal(o)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			u := &unstructured.Unstructured{}
			if err := json.Unmarshal(b, u); err != nil {
				errs = append(errs, err)
				continue
			}
			if !isManagedResource(u.Object) {
				// Keep non-managed resources (like ProviderConfig) as regular CRDs
				objects[i] = obj
				continue
			}
			mrdObject, err := convertCRDToMRD(defaultActive, u.Object)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			objects[i] = mrdObject
		}
	}
	return objects, errors.Join(errs...)
}

// isManagedResource checks if a CRD represents a managed resource that should
// be converted to an MRD. Returns false for provider configuration types and
// other non-managed resource types.
func isManagedResource(crd map[string]any) bool {
	paved := fieldpath.Pave(crd)

	kind, err := paved.GetString("spec.names.kind")
	if err != nil {
		return true // Default to treating as managed resource if kind cannot be retrieved
	}

	return isManagedResourceKind(kind)
}

func isManagedResourceKind(kind string) bool {
	switch kind {
	case kindProviderConfig, kindClusterProviderConfig, kindProviderConfigUsage, kindClusterProviderConfigUsage:
		return false // These are not managed resources
	default:
		return true // Everything else is assumed to be a managed resource
	}
}

// typedCRDToMRD converts a typed CRD to an MRD that shares no memory with the CRD.
func typedCRDToMRD(defaultActive bool, crd *extv1.CustomResourceDefinition) (*v1alpha1.ManagedResourceDefinition, error) {
	mrd := &v1alpha1.ManagedResourceDefinition{
		TypeMeta: metav1.TypeMeta{
			APIVersion: v1alpha1.SchemeGroupVersion.String(),
			Kind:       v1alpha1.ManagedResourceDefinitionKind,
		},
		ObjectMeta: *crd.ObjectMeta.DeepCopy(),
		Spec: v1alpha1.ManagedResourceDefinitionSpec{
			CustomResourceDefinitionSpec: v1alpha1.CustomResourceDefinitionSpec{
				Group:                 crd.Spec.Group,
				Names:                 *crd.Spec.Names.DeepCopy(),
				Scope:                 crd.Spec.Scope,
				Conversion:            crd.Spec.Conversion.DeepCopy(),
				PreserveUnknownFields: crd.Spec.PreserveUnknownFields,
			},
		},
	}

	if len(mrd.Spec.Names.ShortNames) == 0 {
		mrd.Spec.Names.ShortNames = nil
	}

	if len(mrd.Spec.Names.Categories) == 0 {
		mrd.Spec.Names.Categories = nil
	}

	if crd.Spec.Versions != nil {
		mrd.Spec.Versions = make([]v1alpha1.CustomResourceDefinitionVersion, len(crd.Spec.Versions))
	}

	for i := range crd.Spec.Versions {
		in := &crd.Spec.Versions[i]
		out := v1alpha1.CustomResourceDefinitionVersion{
			Name:         in.Name,
			Served:       in.Served,
			Storage:      in.Storage,
			Deprecated:   in.Deprecated,
			Subresources: in.Subresources.DeepCopy(),
		}

		if in.DeprecationWarning != nil {
			out.DeprecationWarning = ptr.To(*in.DeprecationWarning)
		}

		if len(in.AdditionalPrinterColumns) > 0 {
			out.AdditionalPrinterColumns = slices.Clone(in.AdditionalPrinterColumns)
		}

		if len(in.SelectableFields) > 0 {
			out.SelectableFields = slices.Clone(in.SelectableFields)
		}

		if in.Schema != nil {
			out.Schema = &v1alpha1.CustomResourceValidation{}

			if in.Schema.OpenAPIV3Schema != nil {
				raw, err := json.Marshal(in.Schema.OpenAPIV3Schema)
				if err != nil {
					return nil, errors.Wrapf(err, "failed converting CRD to MRD: cannot marshal schema of version %q", in.Name)
				}

				out.Schema.OpenAPIV3Schema = runtime.RawExtension{Raw: raw}
			}
		}

		mrd.Spec.Versions[i] = out
	}

	if defaultActive {
		mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
	}

	return mrd, nil
}

func convertCRDToMRD(defaultActive bool, in map[string]any) (*v1alpha1.ManagedResourceDefinition, error) {
	in["apiVersion"] = v1alpha1.SchemeGroupVersion.String()
	in["kind"] = v1alpha1.ManagedResourceDefinitionKind

	var mrd v1alpha1.ManagedResourceDefinition

	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(in, &mrd); err != nil {
		return nil, errors.Wrap(err, "failed converting CRD to MRD")
	}
	if defaultActive {
		mrd.Spec.State = v1alpha1.ManagedResourceDefinitionActive
	}
	return &mrd, nil
}
