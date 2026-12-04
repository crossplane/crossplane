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
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

const (
	// LabelParentPackage is used as key for the owner package label we add to the
	// revisions. Its corresponding value should be the name of the owner package.
	LabelParentPackage = "pkg.crossplane.io/package"

	// TODO(negz): Should we propagate the family label up from revision to
	// provider? It could potentially change over time, for example if the
	// active revision's label changed for some reason. There's no technical
	// reason to need it, but being able to list provider.pkg by family seems
	// convenient.

	// LabelProviderFamily is used as key for the provider family label. This
	// label is added to any provider that rolls up to a larger 'family', such
	// as 'family-aws'. It is propagated from provider metadata to provider
	// revisions, and can be used to select all provider revisions that belong
	// to a particular family. It is not added to providers, only revisions.
	LabelProviderFamily = "pkg.crossplane.io/provider-family"

	// LabelProvider is used as the key for the provider name label.
	LabelProvider = "pkg.crossplane.io/provider"

	// LabelFunction is used as the key for the function name label.
	LabelFunction = "pkg.crossplane.io/function"

	// LabelRevision is used as the key for the package revision name label.
	LabelRevision = "pkg.crossplane.io/revision"
)

var (
	// AutomaticActivation indicates that package should automatically activate
	// package revisions.
	AutomaticActivation RevisionActivationPolicy = "Automatic"
	// ManualActivation indicates that a user will manually activate package
	// revisions.
	ManualActivation RevisionActivationPolicy = "Manual"
)

// RefNames converts a slice of LocalObjectReferences to a slice of strings.
func RefNames(refs []corev1.LocalObjectReference) []string {
	stringRefs := make([]string, len(refs))
	for i, ref := range refs {
		stringRefs[i] = ref.Name
	}

	return stringRefs
}

// TODO(negz): Move these interfaces out of the apis package and closer to where
// they're consumed. This'll probably require internal duplicates of some of the
// returned types. We could generate converters from the public API types to the
// internal types, like we do for the Usage types.

// PackageWithRuntime is the interface satisfied by packages with runtime types.
// +k8s:deepcopy-gen=false
type PackageWithRuntime interface {
	Package

	GetPackageRuntimeSpec() *PackageRuntimeSpec

	// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
	GetRuntimeConfigRef() *RuntimeConfigReference
	// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
	SetRuntimeConfigRef(r *RuntimeConfigReference)
}

// PackageWithExternalRevisions is the interface satisfied by packages whose
// revisions may be managed externally, rather than by the package manager.
// +k8s:deepcopy-gen=false
type PackageWithExternalRevisions interface {
	Package

	GetExternalRevisionRefs() []corev1.LocalObjectReference
	SetExternalRevisionRefs(refs []corev1.LocalObjectReference)
}

// SetAppliedImageConfigRefs sets applied image config refs, replacing any
// existing refs with the same reason.
func (s *PackageStatus) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	for _, ref := range refs {
		exists := false

		for i, existing := range s.AppliedImageConfigRefs {
			if existing.Reason != ref.Reason {
				continue
			}

			s.AppliedImageConfigRefs[i] = ref
			exists = true
		}

		if !exists {
			s.AppliedImageConfigRefs = append(s.AppliedImageConfigRefs, ref)
		}
	}
}

// ClearAppliedImageConfigRef removes the applied image config ref with the
// given reason.
func (s *PackageStatus) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	for i, ref := range s.AppliedImageConfigRefs {
		if ref.Reason == reason {
			// There should only be one ref with the given reason; remove it and
			// return.
			s.AppliedImageConfigRefs = slices.Delete(s.AppliedImageConfigRefs, i, i+1)
			break
		}
	}
}

// Package is the interface satisfied by package types.
// +k8s:deepcopy-gen=false
type Package interface { //nolint:interfacebloat // TODO(negz): Could we break this up into smaller, composable interfaces?
	metav1.Object
	runtime.Object

	SetConditions(c ...xpv2.Condition)
	GetCondition(ct xpv2.ConditionType) xpv2.Condition
	CleanConditions()

	GetPackageSpec() *PackageSpec
	GetPackageStatus() *PackageStatus

	// Deprecated: Use GetPackageSpec().Package instead.
	GetSource() string
	// Deprecated: Use GetPackageSpec().Package instead.
	SetSource(s string)

	// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
	GetActivationPolicy() *RevisionActivationPolicy
	// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
	SetActivationPolicy(a *RevisionActivationPolicy)

	// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
	GetPackagePullSecrets() []corev1.LocalObjectReference
	// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
	SetPackagePullSecrets(s []corev1.LocalObjectReference)

	// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
	GetPackagePullPolicy() *corev1.PullPolicy
	// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
	SetPackagePullPolicy(i *corev1.PullPolicy)

	// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
	GetRevisionHistoryLimit() *int64
	// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
	SetRevisionHistoryLimit(l *int64)

	// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
	GetIgnoreCrossplaneConstraints() *bool
	// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
	SetIgnoreCrossplaneConstraints(b *bool)

	// Deprecated: Use GetPackageStatus().CurrentRevision instead.
	GetCurrentRevision() string
	// Deprecated: Use GetPackageStatus().CurrentRevision instead.
	SetCurrentRevision(r string)

	// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
	GetCurrentIdentifier() string
	// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
	SetCurrentIdentifier(r string)

	// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
	GetSkipDependencyResolution() *bool
	// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
	SetSkipDependencyResolution(skip *bool)

	// Deprecated: Use GetPackageSpec().CommonLabels instead.
	GetCommonLabels() map[string]string
	// Deprecated: Use GetPackageSpec().CommonLabels instead.
	SetCommonLabels(l map[string]string)

	// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
	GetCommonAnnotations() map[string]string
	// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
	SetCommonAnnotations(a map[string]string)

	// Deprecated: Use GetPackageStatus().AppliedImageConfigRefs instead.
	GetAppliedImageConfigRefs() []ImageConfigRef
	// Deprecated: Use GetPackageStatus().SetAppliedImageConfigRefs instead.
	SetAppliedImageConfigRefs(refs ...ImageConfigRef)
	// Deprecated: Use GetPackageStatus().ClearAppliedImageConfigRef instead.
	ClearAppliedImageConfigRef(reason ImageConfigRefReason)

	// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
	GetResolvedSource() string
	// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
	SetResolvedSource(s string)
}

// GetCondition of this Provider.
func (p *Provider) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return p.Status.GetCondition(ct)
}

// SetConditions of this Provider.
func (p *Provider) SetConditions(c ...xpv2.Condition) {
	p.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (p *Provider) CleanConditions() {
	p.Status.Conditions = []xpv2.Condition{}
}

// GetPackageSpec of this Provider.
func (p *Provider) GetPackageSpec() *PackageSpec {
	return &p.Spec.PackageSpec
}

// GetPackageRuntimeSpec of this Provider.
func (p *Provider) GetPackageRuntimeSpec() *PackageRuntimeSpec {
	return &p.Spec.PackageRuntimeSpec
}

// GetPackageStatus of this Provider.
func (p *Provider) GetPackageStatus() *PackageStatus {
	return &p.Status.PackageStatus
}

// GetCondition of this Configuration.
func (p *Configuration) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return p.Status.GetCondition(ct)
}

// SetConditions of this Configuration.
func (p *Configuration) SetConditions(c ...xpv2.Condition) {
	p.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (p *Configuration) CleanConditions() {
	p.Status.Conditions = []xpv2.Condition{}
}

// GetPackageSpec of this Configuration.
func (p *Configuration) GetPackageSpec() *PackageSpec {
	return &p.Spec.PackageSpec
}

// GetPackageStatus of this Configuration.
func (p *Configuration) GetPackageStatus() *PackageStatus {
	return &p.Status.PackageStatus
}

// PackageRevisionWithRuntime is the interface satisfied by revision of packages
// with runtime types.
// +k8s:deepcopy-gen=false
type PackageRevisionWithRuntime interface { //nolint:interfacebloat // TODO(negz): Could this be composed of smaller interfaces?
	PackageRevision

	GetPackageRevisionRuntimeSpec() *PackageRevisionRuntimeSpec
	GetPackageRevisionRuntimeStatus() *PackageRevisionRuntimeStatus

	// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
	GetRuntimeConfigRef() *RuntimeConfigReference
	// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
	SetRuntimeConfigRef(r *RuntimeConfigReference)

	// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
	GetTLSServerSecretName() *string
	// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
	SetTLSServerSecretName(n *string)

	// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
	GetObservedTLSServerSecretName() *string
	// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
	SetObservedTLSServerSecretName(n *string)

	// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
	GetTLSClientSecretName() *string
	// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
	SetTLSClientSecretName(n *string)

	// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
	GetObservedTLSClientSecretName() *string
	// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
	SetObservedTLSClientSecretName(n *string)
}

// SetAppliedImageConfigRefs sets applied image config refs, replacing any
// existing refs with the same reason.
func (s *PackageRevisionStatus) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	for _, ref := range refs {
		exists := false

		for i, existing := range s.AppliedImageConfigRefs {
			if existing.Reason != ref.Reason {
				continue
			}

			s.AppliedImageConfigRefs[i] = ref
			exists = true
		}

		if !exists {
			s.AppliedImageConfigRefs = append(s.AppliedImageConfigRefs, ref)
		}
	}
}

// ClearAppliedImageConfigRef removes the applied image config ref with the
// given reason.
func (s *PackageRevisionStatus) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	for i, ref := range s.AppliedImageConfigRefs {
		if ref.Reason == reason {
			// There should only be one ref with the given reason; remove it and
			// return.
			s.AppliedImageConfigRefs = slices.Delete(s.AppliedImageConfigRefs, i, i+1)
			break
		}
	}
}

// PackageRevision is the interface satisfied by package revision types.
// +k8s:deepcopy-gen=false
type PackageRevision interface { //nolint:interfacebloat // TODO(negz): Could we break this up into smaller, composable interfaces?
	metav1.Object
	runtime.Object

	SetConditions(c ...xpv2.Condition)
	GetCondition(ct xpv2.ConditionType) xpv2.Condition
	CleanConditions()

	GetPackageRevisionSpec() *PackageRevisionSpec
	GetPackageRevisionStatus() *PackageRevisionStatus

	// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
	GetObjects() []xpv2.TypedReference
	// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
	SetObjects(c []xpv2.TypedReference)

	// Deprecated: Use GetPackageRevisionSpec().Package instead.
	GetSource() string
	// Deprecated: Use GetPackageRevisionSpec().Package instead.
	SetSource(s string)

	// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
	GetPackagePullSecrets() []corev1.LocalObjectReference
	// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
	SetPackagePullSecrets(s []corev1.LocalObjectReference)

	// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
	GetPackagePullPolicy() *corev1.PullPolicy
	// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
	SetPackagePullPolicy(i *corev1.PullPolicy)

	// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
	GetDesiredState() PackageRevisionDesiredState
	// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
	SetDesiredState(d PackageRevisionDesiredState)

	// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
	GetIgnoreCrossplaneConstraints() *bool
	// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
	SetIgnoreCrossplaneConstraints(b *bool)

	// Deprecated: Use GetPackageRevisionSpec().Revision instead.
	GetRevision() int64
	// Deprecated: Use GetPackageRevisionSpec().Revision instead.
	SetRevision(r int64)

	// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
	GetSkipDependencyResolution() *bool
	// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
	SetSkipDependencyResolution(skip *bool)

	// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
	GetDependencyStatus() (found, installed, invalid int64)
	// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
	SetDependencyStatus(found, installed, invalid int64)

	// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
	GetCommonLabels() map[string]string
	// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
	SetCommonLabels(l map[string]string)

	// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
	GetCommonAnnotations() map[string]string
	// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
	SetCommonAnnotations(a map[string]string)

	// Deprecated: Use GetPackageRevisionStatus().AppliedImageConfigRefs instead.
	GetAppliedImageConfigRefs() []ImageConfigRef
	// Deprecated: Use GetPackageRevisionStatus().SetAppliedImageConfigRefs instead.
	SetAppliedImageConfigRefs(refs ...ImageConfigRef)
	// Deprecated: Use GetPackageRevisionStatus().ClearAppliedImageConfigRef instead.
	ClearAppliedImageConfigRef(reason ImageConfigRefReason)

	// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
	GetResolvedSource() string
	// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
	SetResolvedSource(s string)

	// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
	GetCapabilities() []string
	// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
	SetCapabilities(caps []string)
}

// GetCondition of this ProviderRevision.
func (p *ProviderRevision) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return p.Status.GetCondition(ct)
}

// SetConditions of this ProviderRevision.
func (p *ProviderRevision) SetConditions(c ...xpv2.Condition) {
	p.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (p *ProviderRevision) CleanConditions() {
	p.Status.Conditions = []xpv2.Condition{}
}

// GetPackageRevisionSpec of this ProviderRevision.
func (p *ProviderRevision) GetPackageRevisionSpec() *PackageRevisionSpec {
	return &p.Spec.PackageRevisionSpec
}

// GetPackageRevisionRuntimeSpec of this ProviderRevision.
func (p *ProviderRevision) GetPackageRevisionRuntimeSpec() *PackageRevisionRuntimeSpec {
	return &p.Spec.PackageRevisionRuntimeSpec
}

// GetPackageRevisionStatus of this ProviderRevision.
func (p *ProviderRevision) GetPackageRevisionStatus() *PackageRevisionStatus {
	return &p.Status.PackageRevisionStatus
}

// GetPackageRevisionRuntimeStatus of this ProviderRevision.
func (p *ProviderRevision) GetPackageRevisionRuntimeStatus() *PackageRevisionRuntimeStatus {
	return &p.Status.PackageRevisionRuntimeStatus
}

// GetCondition of this ConfigurationRevision.
func (p *ConfigurationRevision) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return p.Status.GetCondition(ct)
}

// SetConditions of this ConfigurationRevision.
func (p *ConfigurationRevision) SetConditions(c ...xpv2.Condition) {
	p.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (p *ConfigurationRevision) CleanConditions() {
	p.Status.Conditions = []xpv2.Condition{}
}

// GetPackageRevisionSpec of this ConfigurationRevision.
func (p *ConfigurationRevision) GetPackageRevisionSpec() *PackageRevisionSpec {
	return &p.Spec
}

// GetPackageRevisionStatus of this ConfigurationRevision.
func (p *ConfigurationRevision) GetPackageRevisionStatus() *PackageRevisionStatus {
	return &p.Status
}

// PackageList is the interface satisfied by package list types.
// +k8s:deepcopy-gen=false
type PackageList interface {
	client.ObjectList

	// GetPackages gets the list of Packages in a PackageList.
	// This is a costly operation, but allows for treating different package
	// list types as a single interface. If causing a performance bottleneck in
	// a shared reconciler, consider refactoring the controller to use a
	// reconciler for the specific type.
	GetPackages() []Package
}

// PackageRevisionList is the interface satisfied by package revision list
// types.
// +k8s:deepcopy-gen=false
type PackageRevisionList interface {
	client.ObjectList

	// GetRevisions gets the list of PackageRevisions in a PackageRevisionList.
	// This is a costly operation, but allows for treating different revision
	// list types as a single interface. If causing a performance bottleneck in
	// a shared reconciler, consider refactoring the controller to use a
	// reconciler for the specific type.
	GetRevisions() []PackageRevision
}

// GetRevisions of this ProviderRevisionList.
func (p *ProviderRevisionList) GetRevisions() []PackageRevision {
	prs := make([]PackageRevision, len(p.Items))
	for i, r := range p.Items {
		prs[i] = &r
	}

	return prs
}

// GetRevisions of this ConfigurationRevisionList.
func (p *ConfigurationRevisionList) GetRevisions() []PackageRevision {
	prs := make([]PackageRevision, len(p.Items))
	for i, r := range p.Items {
		prs[i] = &r
	}

	return prs
}

const (
	// TLSServerSecretNameSuffix is the suffix added to the name of a secret that
	// contains TLS server certificates.
	TLSServerSecretNameSuffix = "-tls-server"
	// TLSClientSecretNameSuffix is the suffix added to the name of a secret that
	// contains TLS client certificates.
	TLSClientSecretNameSuffix = "-tls-client"
)

// GetSecretNameWithSuffix returns a secret name with the given suffix.
// K8s secret names can be at most 253 characters long, so we truncate the
// name if necessary.
func GetSecretNameWithSuffix(name, suffix string) *string {
	if len(name) > 253-len(suffix) {
		name = name[0 : 253-len(suffix)]
	}

	s := name + suffix

	return &s
}

// GetCondition of this Function.
func (f *Function) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return f.Status.GetCondition(ct)
}

// SetConditions of this Function.
func (f *Function) SetConditions(c ...xpv2.Condition) {
	f.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (f *Function) CleanConditions() {
	f.Status.Conditions = []xpv2.Condition{}
}

// GetPackageSpec of this Function.
func (f *Function) GetPackageSpec() *PackageSpec {
	return &f.Spec.PackageSpec
}

// GetPackageRuntimeSpec of this Function.
func (f *Function) GetPackageRuntimeSpec() *PackageRuntimeSpec {
	return &f.Spec.PackageRuntimeSpec
}

// GetPackageStatus of this Function.
func (f *Function) GetPackageStatus() *PackageStatus {
	return &f.Status.PackageStatus
}

// GetExternalRevisionRefs of this Function.
func (f *Function) GetExternalRevisionRefs() []corev1.LocalObjectReference {
	return f.Status.ExternalRevisionRefs
}

// SetExternalRevisionRefs of this Function.
func (f *Function) SetExternalRevisionRefs(refs []corev1.LocalObjectReference) {
	f.Status.ExternalRevisionRefs = refs
}

// GetCondition of this FunctionRevision.
func (r *FunctionRevision) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return r.Status.GetCondition(ct)
}

// SetConditions of this FunctionRevision.
func (r *FunctionRevision) SetConditions(c ...xpv2.Condition) {
	r.Status.SetConditions(c...)
}

// CleanConditions removes all conditions.
func (r *FunctionRevision) CleanConditions() {
	r.Status.Conditions = []xpv2.Condition{}
}

// GetPackageRevisionSpec of this FunctionRevision.
func (r *FunctionRevision) GetPackageRevisionSpec() *PackageRevisionSpec {
	return &r.Spec.PackageRevisionSpec
}

// GetPackageRevisionRuntimeSpec of this FunctionRevision.
func (r *FunctionRevision) GetPackageRevisionRuntimeSpec() *PackageRevisionRuntimeSpec {
	return &r.Spec.PackageRevisionRuntimeSpec
}

// GetPackageRevisionStatus of this FunctionRevision.
func (r *FunctionRevision) GetPackageRevisionStatus() *PackageRevisionStatus {
	return &r.Status.PackageRevisionStatus
}

// GetPackageRevisionRuntimeStatus of this FunctionRevision.
func (r *FunctionRevision) GetPackageRevisionRuntimeStatus() *PackageRevisionRuntimeStatus {
	return &r.Status.PackageRevisionRuntimeStatus
}

// GetRevisions of this ConfigurationRevisionList.
func (p *FunctionRevisionList) GetRevisions() []PackageRevision {
	prs := make([]PackageRevision, len(p.Items))
	for i, r := range p.Items {
		prs[i] = &r
	}

	return prs
}

// GetPackages of this ProviderList.
func (p *ProviderList) GetPackages() []Package {
	pkgs := make([]Package, len(p.Items))
	for i, pkg := range p.Items {
		pkgs[i] = &pkg
	}
	return pkgs
}

// GetPackages of this ConfigurationList.
func (p *ConfigurationList) GetPackages() []Package {
	pkgs := make([]Package, len(p.Items))
	for i, pkg := range p.Items {
		pkgs[i] = &pkg
	}
	return pkgs
}

// GetPackages of this FunctionList.
func (p *FunctionList) GetPackages() []Package {
	pkgs := make([]Package, len(p.Items))
	for i, pkg := range p.Items {
		pkgs[i] = &pkg
	}
	return pkgs
}
