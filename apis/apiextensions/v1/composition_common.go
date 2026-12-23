/*
Copyright 2020 The Crossplane Authors.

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

package v1

import (
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

/*
	NOTE(negz): This file contains types that are shared between the Composition
	and CompositionRevision types. It exists so we can copy these types to the
	apiextensions/v1beta1 package without copying the entire Composition type.
	Once we no longer support v1beta1 CompositionRevisions it can be merged back
	into composition_revision_types.go.
*/

// A CompositionMode determines what mode of Composition is used.
type CompositionMode string

const (
	// CompositionModePipeline indicates that a Composition specifies a
	// pipeline of functions, each of which is responsible for producing
	// composed resources that Crossplane should create or update.
	CompositionModePipeline CompositionMode = "Pipeline"
)

// A CompositionDeletionPolicy determines how a Composition handles the deletion
// of its composite resources.
type CompositionDeletionPolicy string

const (
	// CompositionDeletionPolicyBackground means Crossplane stops managing a
	// composite resource as soon as it's deleted. Kubernetes deletes its
	// composed resources once the composite resource is gone.
	CompositionDeletionPolicyBackground CompositionDeletionPolicy = "Background"

	// CompositionDeletionPolicyForeground means Crossplane deletes a composite
	// resource's composed resources, and keeps the composite resource until
	// they're gone. The function pipeline doesn't run.
	CompositionDeletionPolicyForeground CompositionDeletionPolicy = "Foreground"

	// CompositionDeletionPolicyPipeline is like Foreground, but Crossplane keeps
	// running the function pipeline while the composite resource is deleted.
	// Functions decide when each composed resource may be deleted by removing
	// it from their desired state, and can compose resources that do work
	// first, like taking a backup. Crossplane keeps the composite resource
	// until all its composed resources are gone.
	CompositionDeletionPolicyPipeline CompositionDeletionPolicy = "Pipeline"
)

// TypeReference is used to refer to a type for declaring compatibility.
type TypeReference struct {
	// APIVersion of the type.
	APIVersion string `json:"apiVersion"`

	// Kind of the type.
	Kind string `json:"kind"`
}

// TypeReferenceTo returns a reference to the supplied GroupVersionKind.
func TypeReferenceTo(gvk schema.GroupVersionKind) TypeReference {
	return TypeReference{APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind}
}

// A PipelineStep in a function pipeline.
//
// +kubebuilder:validation:XValidation:rule="(has(self.functionRef) && !has(self.__function__)) || (has(self.__function__) && !has(self.functionRef))",message="exactly one of functionRef or function must be provided"
type PipelineStep struct {
	// Step name. Must be unique within its Pipeline.
	Step string `json:"step"`

	// FunctionRef is a reference to the function this step should
	// execute.
	// +optional
	FunctionRef *FunctionReference `json:"functionRef,omitempty"`

	// Function is a fully-qualified OCI reference to the function package this
	// step should execute. The package must be specified by digest.
	// +optional
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?(\\\\.[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?)*(:[0-9]+)?(\\\\/[a-z0-9]+((\\\\.|_|__|-+)[a-z0-9]+)*)+(:[a-zA-Z0-9_][a-zA-Z0-9._-]{0,127})?@[a-z0-9]+:[a-f0-9]+$')",message="must be a fully qualified OCI reference specified by digest, including the registry and repository. For example, 'registry.example.com/repo/package@sha256:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef'."
	Function string `json:"function,omitempty"`

	// Input is an optional, arbitrary Kubernetes resource (i.e. a resource
	// with an apiVersion and kind) that will be passed to the function as
	// the 'input' of its RunFunctionRequest.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:EmbeddedResource
	Input *runtime.RawExtension `json:"input,omitempty"`

	// Credentials are optional credentials that the function needs.
	// +optional
	// +listType=map
	// +listMapKey=name
	Credentials []FunctionCredentials `json:"credentials,omitempty"`

	// Requirements are resource requirements that will be satisfied before
	// this pipeline step is called for the first time. This allows
	// pre-populating required resources without requiring a function to
	// request them first.
	// +optional
	Requirements *FunctionRequirements `json:"requirements,omitempty"`
}

// A FunctionReference references a function that may be used in a
// Composition pipeline.
type FunctionReference struct {
	// Name of the referenced Function.
	Name string `json:"name"`
}

// FunctionCredentials specifies credentials that a function needs to run.
// Credentials are typically sourced from Kubernetes secrets and passed to
// functions during pipeline execution.
//
// Credentials can be marked as optional, allowing functions to run even when
// the referenced secret does not exist. This is useful for functions that can
// operate with or without certain credentials, or during initial setup when
// secrets may not yet be provisioned.
//
// +kubebuilder:validation:XValidation:rule="self.source == 'Secret' && has(self.secretRef)",message="the Secret source requires a secretRef"
type FunctionCredentials struct {
	// Name of this set of credentials.
	Name string `json:"name"`

	// Source of the function credentials.
	// +kubebuilder:validation:Enum=None;Secret
	Source FunctionCredentialsSource `json:"source"`

	// A SecretRef is a reference to a secret containing credentials that should
	// be supplied to the function.
	// +optional
	SecretRef *xpv2.SecretReference `json:"secretRef,omitempty"`

	// ResolvePolicy specifies how to handle missing credentials. When set to
	// "Optional", if the referenced secret does not exist, the function will be
	// called without these credentials rather than failing the pipeline step.
	// When set to "Required" or unspecified, missing credentials will cause
	// the pipeline step to fail with an error.
	//
	// Note that only "not found" errors are handled gracefully when ResolvePolicy
	// is "Optional". Permission errors (forbidden, unauthorized) will still cause
	// the pipeline step to fail regardless of this setting. Similarly, if the
	// secret exists but the referenced key is missing, the pipeline step will fail.
	//
	// When an optional secret is not found, an informational event is recorded
	// on the composite resource, but reconciliation continues normally.
	// +optional
	// +kubebuilder:validation:Enum=Required;Optional
	// +kubebuilder:default=Required
	ResolvePolicy *CredentialResolvePolicy `json:"resolvePolicy,omitempty"`
}

// A FunctionCredentialsSource is a source from which function
// credentials may be acquired.
type FunctionCredentialsSource string

const (
	// FunctionCredentialsSourceNone indicates that a function does not require
	// credentials.
	FunctionCredentialsSourceNone FunctionCredentialsSource = "None"

	// FunctionCredentialsSourceSecret indicates that a function should acquire
	// credentials from a secret.
	FunctionCredentialsSourceSecret FunctionCredentialsSource = "Secret"
)

// A CredentialResolvePolicy specifies how to handle missing credentials.
type CredentialResolvePolicy string

const (
	// CredentialResolvePolicyRequired indicates that missing credentials should
	// cause the pipeline step to fail. This is the default behavior.
	CredentialResolvePolicyRequired CredentialResolvePolicy = "Required"

	// CredentialResolvePolicyOptional indicates that missing credentials should
	// be skipped, allowing the pipeline to continue without the credential.
	CredentialResolvePolicyOptional CredentialResolvePolicy = "Optional"
)

// FunctionRequirements define requirements that a function may need to
// satisfy.
type FunctionRequirements struct {
	// RequiredResources is a list of resources that must be fetched before
	// this function is called.
	// +optional
	// +listType=map
	// +listMapKey=requirementName
	RequiredResources []RequiredResourceSelector `json:"requiredResources,omitempty"`

	// RequiredSchemas is a list of OpenAPI schemas that must be fetched before
	// this function is called.
	// +optional
	// +listType=map
	// +listMapKey=requirementName
	RequiredSchemas []RequiredSchemaSelector `json:"requiredSchemas,omitempty"`
}

// RequiredResourceSelector selects a required resource.
//
// +kubebuilder:validation:XValidation:rule="!(has(self.name) && has(self.matchLabels))",message="name and matchLabels are mutually exclusive"
type RequiredResourceSelector struct {
	// RequirementName is the unique name to identify this required resource
	// in the Required Resources map in the function request.
	RequirementName string `json:"requirementName"`

	// APIVersion of the required resource.
	APIVersion string `json:"apiVersion"`

	// Kind of the required resource.
	Kind string `json:"kind"`

	// Namespace of the required resource if it is namespaced.
	// +optional
	Namespace *string `json:"namespace,omitempty"`

	// Name of the required resource.
	// +optional
	Name *string `json:"name,omitempty"`

	// MatchLabels specifies the set of labels to match for finding the
	// required resource. When specified, Name is ignored.
	// +optional
	MatchLabels map[string]string `json:"matchLabels,omitempty"`
}

// GetRequirementName returns the requirement name.
func (r *RequiredResourceSelector) GetRequirementName() string {
	return r.RequirementName
}

// GetAPIVersion returns the API version.
func (r *RequiredResourceSelector) GetAPIVersion() string {
	return r.APIVersion
}

// GetKind returns the kind.
func (r *RequiredResourceSelector) GetKind() string {
	return r.Kind
}

// GetName returns the name.
func (r *RequiredResourceSelector) GetName() *string {
	return r.Name
}

// GetMatchLabels returns the match labels.
func (r *RequiredResourceSelector) GetMatchLabels() map[string]string {
	return r.MatchLabels
}

// GetNamespace returns the namespace.
func (r *RequiredResourceSelector) GetNamespace() *string {
	return r.Namespace
}

// RequiredSchemaSelector selects a required OpenAPI schema.
type RequiredSchemaSelector struct {
	// RequirementName is the unique name to identify this required schema
	// in the Required Schemas map in the function request.
	RequirementName string `json:"requirementName"`

	// APIVersion of the resource kind whose schema is required, e.g. "example.org/v1".
	APIVersion string `json:"apiVersion"`

	// Kind of resource whose schema is required, e.g. "MyResource".
	Kind string `json:"kind"`
}

// GetRequirementName returns the requirement name.
func (r *RequiredSchemaSelector) GetRequirementName() string {
	return r.RequirementName
}

// GetAPIVersion returns the API version.
func (r *RequiredSchemaSelector) GetAPIVersion() string {
	return r.APIVersion
}

// GetKind returns the kind.
func (r *RequiredSchemaSelector) GetKind() string {
	return r.Kind
}
