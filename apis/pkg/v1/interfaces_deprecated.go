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

package v1

import (
	corev1 "k8s.io/api/core/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

// GetSource of this Provider.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (p *Provider) GetSource() string {
	return p.GetPackageSpec().Package
}

// SetSource of this Provider.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (p *Provider) SetSource(s string) {
	p.GetPackageSpec().Package = s
}

// GetActivationPolicy of this Provider.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (p *Provider) GetActivationPolicy() *RevisionActivationPolicy {
	return p.GetPackageSpec().RevisionActivationPolicy
}

// SetActivationPolicy of this Provider.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (p *Provider) SetActivationPolicy(a *RevisionActivationPolicy) {
	p.GetPackageSpec().RevisionActivationPolicy = a
}

// GetPackagePullSecrets of this Provider.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (p *Provider) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return p.GetPackageSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this Provider.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (p *Provider) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	p.GetPackageSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this Provider.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (p *Provider) GetPackagePullPolicy() *corev1.PullPolicy {
	return p.GetPackageSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this Provider.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (p *Provider) SetPackagePullPolicy(i *corev1.PullPolicy) {
	p.GetPackageSpec().PackagePullPolicy = i
}

// GetRevisionHistoryLimit of this Provider.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (p *Provider) GetRevisionHistoryLimit() *int64 {
	return p.GetPackageSpec().RevisionHistoryLimit
}

// SetRevisionHistoryLimit of this Provider.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (p *Provider) SetRevisionHistoryLimit(l *int64) {
	p.GetPackageSpec().RevisionHistoryLimit = l
}

// GetIgnoreCrossplaneConstraints of this Provider.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (p *Provider) GetIgnoreCrossplaneConstraints() *bool {
	return p.GetPackageSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this Provider.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (p *Provider) SetIgnoreCrossplaneConstraints(b *bool) {
	p.GetPackageSpec().IgnoreCrossplaneConstraints = b
}

// GetRuntimeConfigRef of this Provider.
//
// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
func (p *Provider) GetRuntimeConfigRef() *RuntimeConfigReference {
	return p.GetPackageRuntimeSpec().RuntimeConfigReference
}

// SetRuntimeConfigRef of this Provider.
//
// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
func (p *Provider) SetRuntimeConfigRef(r *RuntimeConfigReference) {
	p.GetPackageRuntimeSpec().RuntimeConfigReference = r
}

// GetCurrentRevision of this Provider.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (p *Provider) GetCurrentRevision() string {
	return p.GetPackageStatus().CurrentRevision
}

// SetCurrentRevision of this Provider.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (p *Provider) SetCurrentRevision(s string) {
	p.GetPackageStatus().CurrentRevision = s
}

// GetSkipDependencyResolution of this Provider.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (p *Provider) GetSkipDependencyResolution() *bool {
	return p.GetPackageSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this Provider.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (p *Provider) SetSkipDependencyResolution(b *bool) {
	p.GetPackageSpec().SkipDependencyResolution = b
}

// GetCurrentIdentifier of this Provider.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (p *Provider) GetCurrentIdentifier() string {
	return p.GetPackageStatus().CurrentIdentifier
}

// SetCurrentIdentifier of this Provider.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (p *Provider) SetCurrentIdentifier(s string) {
	p.GetPackageStatus().CurrentIdentifier = s
}

// GetCommonLabels of this Provider.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (p *Provider) GetCommonLabels() map[string]string {
	return p.GetPackageSpec().CommonLabels
}

// SetCommonLabels of this Provider.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (p *Provider) SetCommonLabels(l map[string]string) {
	p.GetPackageSpec().CommonLabels = l
}

// GetCommonAnnotations of this Provider.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (p *Provider) GetCommonAnnotations() map[string]string {
	return p.GetPackageSpec().CommonAnnotations
}

// SetCommonAnnotations of this Provider.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (p *Provider) SetCommonAnnotations(a map[string]string) {
	p.GetPackageSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this Provider.
//
// Deprecated: Use GetPackageStatus().AppliedImageConfigRefs instead.
func (p *Provider) GetAppliedImageConfigRefs() []ImageConfigRef {
	return p.GetPackageStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this Provider.
//
// Deprecated: Use GetPackageStatus().SetAppliedImageConfigRefs instead.
func (p *Provider) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	p.GetPackageStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this Provider.
//
// Deprecated: Use GetPackageStatus().ClearAppliedImageConfigRef instead.
func (p *Provider) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	p.GetPackageStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this Provider.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (p *Provider) GetResolvedSource() string {
	return p.GetPackageStatus().ResolvedPackage
}

// SetResolvedSource of this Provider.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (p *Provider) SetResolvedSource(s string) {
	p.GetPackageStatus().ResolvedPackage = s
}

// GetSource of this Configuration.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (p *Configuration) GetSource() string {
	return p.GetPackageSpec().Package
}

// SetSource of this Configuration.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (p *Configuration) SetSource(s string) {
	p.GetPackageSpec().Package = s
}

// GetActivationPolicy of this Configuration.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (p *Configuration) GetActivationPolicy() *RevisionActivationPolicy {
	return p.GetPackageSpec().RevisionActivationPolicy
}

// SetActivationPolicy of this Configuration.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (p *Configuration) SetActivationPolicy(a *RevisionActivationPolicy) {
	p.GetPackageSpec().RevisionActivationPolicy = a
}

// GetPackagePullSecrets of this Configuration.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (p *Configuration) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return p.GetPackageSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this Configuration.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (p *Configuration) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	p.GetPackageSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this Configuration.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (p *Configuration) GetPackagePullPolicy() *corev1.PullPolicy {
	return p.GetPackageSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this Configuration.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (p *Configuration) SetPackagePullPolicy(i *corev1.PullPolicy) {
	p.GetPackageSpec().PackagePullPolicy = i
}

// GetRevisionHistoryLimit of this Configuration.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (p *Configuration) GetRevisionHistoryLimit() *int64 {
	return p.GetPackageSpec().RevisionHistoryLimit
}

// SetRevisionHistoryLimit of this Configuration.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (p *Configuration) SetRevisionHistoryLimit(l *int64) {
	p.GetPackageSpec().RevisionHistoryLimit = l
}

// GetIgnoreCrossplaneConstraints of this Configuration.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (p *Configuration) GetIgnoreCrossplaneConstraints() *bool {
	return p.GetPackageSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this Configuration.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (p *Configuration) SetIgnoreCrossplaneConstraints(b *bool) {
	p.GetPackageSpec().IgnoreCrossplaneConstraints = b
}

// GetCurrentRevision of this Configuration.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (p *Configuration) GetCurrentRevision() string {
	return p.GetPackageStatus().CurrentRevision
}

// SetCurrentRevision of this Configuration.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (p *Configuration) SetCurrentRevision(s string) {
	p.GetPackageStatus().CurrentRevision = s
}

// GetSkipDependencyResolution of this Configuration.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (p *Configuration) GetSkipDependencyResolution() *bool {
	return p.GetPackageSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this Configuration.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (p *Configuration) SetSkipDependencyResolution(b *bool) {
	p.GetPackageSpec().SkipDependencyResolution = b
}

// GetCurrentIdentifier of this Configuration.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (p *Configuration) GetCurrentIdentifier() string {
	return p.GetPackageStatus().CurrentIdentifier
}

// SetCurrentIdentifier of this Configuration.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (p *Configuration) SetCurrentIdentifier(s string) {
	p.GetPackageStatus().CurrentIdentifier = s
}

// GetCommonLabels of this Configuration.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (p *Configuration) GetCommonLabels() map[string]string {
	return p.GetPackageSpec().CommonLabels
}

// SetCommonLabels of this Configuration.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (p *Configuration) SetCommonLabels(l map[string]string) {
	p.GetPackageSpec().CommonLabels = l
}

// GetCommonAnnotations of this Configuration.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (p *Configuration) GetCommonAnnotations() map[string]string {
	return p.GetPackageSpec().CommonAnnotations
}

// SetCommonAnnotations of this Configuration.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (p *Configuration) SetCommonAnnotations(a map[string]string) {
	p.GetPackageSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this Configuration.
//
// Deprecated: Use GetPackageStatus().AppliedImageConfigRefs instead.
func (p *Configuration) GetAppliedImageConfigRefs() []ImageConfigRef {
	return p.GetPackageStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this Configuration.
//
// Deprecated: Use GetPackageStatus().SetAppliedImageConfigRefs instead.
func (p *Configuration) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	p.GetPackageStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this Configuration.
//
// Deprecated: Use GetPackageStatus().ClearAppliedImageConfigRef instead.
func (p *Configuration) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	p.GetPackageStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this Configuration.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (p *Configuration) GetResolvedSource() string {
	return p.GetPackageStatus().ResolvedPackage
}

// SetResolvedSource of this Configuration.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (p *Configuration) SetResolvedSource(s string) {
	p.GetPackageStatus().ResolvedPackage = s
}

// GetObjects of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (p *ProviderRevision) GetObjects() []xpv2.TypedReference {
	return p.GetPackageRevisionStatus().ObjectRefs
}

// SetObjects of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (p *ProviderRevision) SetObjects(c []xpv2.TypedReference) {
	p.GetPackageRevisionStatus().ObjectRefs = c
}

// GetSource of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (p *ProviderRevision) GetSource() string {
	return p.GetPackageRevisionSpec().Package
}

// SetSource of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (p *ProviderRevision) SetSource(s string) {
	p.GetPackageRevisionSpec().Package = s
}

// GetPackagePullSecrets of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (p *ProviderRevision) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return p.GetPackageRevisionSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (p *ProviderRevision) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	p.GetPackageRevisionSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (p *ProviderRevision) GetPackagePullPolicy() *corev1.PullPolicy {
	return p.GetPackageRevisionSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (p *ProviderRevision) SetPackagePullPolicy(i *corev1.PullPolicy) {
	p.GetPackageRevisionSpec().PackagePullPolicy = i
}

// GetDesiredState of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (p *ProviderRevision) GetDesiredState() PackageRevisionDesiredState {
	return p.GetPackageRevisionSpec().DesiredState
}

// SetDesiredState of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (p *ProviderRevision) SetDesiredState(s PackageRevisionDesiredState) {
	p.GetPackageRevisionSpec().DesiredState = s
}

// GetRevision of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (p *ProviderRevision) GetRevision() int64 {
	return p.GetPackageRevisionSpec().Revision
}

// SetRevision of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (p *ProviderRevision) SetRevision(r int64) {
	p.GetPackageRevisionSpec().Revision = r
}

// GetDependencyStatus of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (p *ProviderRevision) GetDependencyStatus() (found, installed, invalid int64) {
	s := p.GetPackageRevisionStatus()
	return s.FoundDependencies, s.InstalledDependencies, s.InvalidDependencies
}

// SetDependencyStatus of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (p *ProviderRevision) SetDependencyStatus(found, installed, invalid int64) {
	s := p.GetPackageRevisionStatus()
	s.FoundDependencies = found
	s.InstalledDependencies = installed
	s.InvalidDependencies = invalid
}

// GetIgnoreCrossplaneConstraints of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (p *ProviderRevision) GetIgnoreCrossplaneConstraints() *bool {
	return p.GetPackageRevisionSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (p *ProviderRevision) SetIgnoreCrossplaneConstraints(b *bool) {
	p.GetPackageRevisionSpec().IgnoreCrossplaneConstraints = b
}

// GetRuntimeConfigRef of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
func (p *ProviderRevision) GetRuntimeConfigRef() *RuntimeConfigReference {
	return p.GetPackageRevisionRuntimeSpec().RuntimeConfigReference
}

// SetRuntimeConfigRef of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
func (p *ProviderRevision) SetRuntimeConfigRef(r *RuntimeConfigReference) {
	p.GetPackageRevisionRuntimeSpec().RuntimeConfigReference = r
}

// GetSkipDependencyResolution of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (p *ProviderRevision) GetSkipDependencyResolution() *bool {
	return p.GetPackageRevisionSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (p *ProviderRevision) SetSkipDependencyResolution(b *bool) {
	p.GetPackageRevisionSpec().SkipDependencyResolution = b
}

// GetTLSServerSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
func (p *ProviderRevision) GetTLSServerSecretName() *string {
	return p.GetPackageRevisionRuntimeSpec().TLSServerSecretName
}

// SetTLSServerSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
func (p *ProviderRevision) SetTLSServerSecretName(s *string) {
	p.GetPackageRevisionRuntimeSpec().TLSServerSecretName = s
}

// GetObservedTLSServerSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
func (p *ProviderRevision) GetObservedTLSServerSecretName() *string {
	return p.GetPackageRevisionRuntimeStatus().TLSServerSecretName
}

// SetObservedTLSServerSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
func (p *ProviderRevision) SetObservedTLSServerSecretName(s *string) {
	p.GetPackageRevisionRuntimeStatus().TLSServerSecretName = s
}

// GetTLSClientSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
func (p *ProviderRevision) GetTLSClientSecretName() *string {
	return p.GetPackageRevisionRuntimeSpec().TLSClientSecretName
}

// SetTLSClientSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
func (p *ProviderRevision) SetTLSClientSecretName(s *string) {
	p.GetPackageRevisionRuntimeSpec().TLSClientSecretName = s
}

// GetObservedTLSClientSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
func (p *ProviderRevision) GetObservedTLSClientSecretName() *string {
	return p.GetPackageRevisionRuntimeStatus().TLSClientSecretName
}

// SetObservedTLSClientSecretName of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
func (p *ProviderRevision) SetObservedTLSClientSecretName(s *string) {
	p.GetPackageRevisionRuntimeStatus().TLSClientSecretName = s
}

// GetCommonLabels of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (p *ProviderRevision) GetCommonLabels() map[string]string {
	return p.GetPackageRevisionSpec().CommonLabels
}

// SetCommonLabels of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (p *ProviderRevision) SetCommonLabels(l map[string]string) {
	p.GetPackageRevisionSpec().CommonLabels = l
}

// GetCommonAnnotations of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (p *ProviderRevision) GetCommonAnnotations() map[string]string {
	return p.GetPackageRevisionSpec().CommonAnnotations
}

// SetCommonAnnotations of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (p *ProviderRevision) SetCommonAnnotations(a map[string]string) {
	p.GetPackageRevisionSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().AppliedImageConfigRefs instead.
func (p *ProviderRevision) GetAppliedImageConfigRefs() []ImageConfigRef {
	return p.GetPackageRevisionStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().SetAppliedImageConfigRefs instead.
func (p *ProviderRevision) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	p.GetPackageRevisionStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ClearAppliedImageConfigRef instead.
func (p *ProviderRevision) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	p.GetPackageRevisionStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (p *ProviderRevision) GetResolvedSource() string {
	return p.GetPackageRevisionStatus().ResolvedPackage
}

// SetResolvedSource of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (p *ProviderRevision) SetResolvedSource(s string) {
	p.GetPackageRevisionStatus().ResolvedPackage = s
}

// GetCapabilities of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (p *ProviderRevision) GetCapabilities() []string {
	return p.GetPackageRevisionStatus().Capabilities
}

// SetCapabilities of this ProviderRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (p *ProviderRevision) SetCapabilities(caps []string) {
	p.GetPackageRevisionStatus().Capabilities = caps
}

// GetObjects of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (p *ConfigurationRevision) GetObjects() []xpv2.TypedReference {
	return p.GetPackageRevisionStatus().ObjectRefs
}

// SetObjects of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (p *ConfigurationRevision) SetObjects(c []xpv2.TypedReference) {
	p.GetPackageRevisionStatus().ObjectRefs = c
}

// GetSource of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (p *ConfigurationRevision) GetSource() string {
	return p.GetPackageRevisionSpec().Package
}

// SetSource of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (p *ConfigurationRevision) SetSource(s string) {
	p.GetPackageRevisionSpec().Package = s
}

// GetPackagePullSecrets of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (p *ConfigurationRevision) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return p.GetPackageRevisionSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (p *ConfigurationRevision) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	p.GetPackageRevisionSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (p *ConfigurationRevision) GetPackagePullPolicy() *corev1.PullPolicy {
	return p.GetPackageRevisionSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (p *ConfigurationRevision) SetPackagePullPolicy(i *corev1.PullPolicy) {
	p.GetPackageRevisionSpec().PackagePullPolicy = i
}

// GetDesiredState of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (p *ConfigurationRevision) GetDesiredState() PackageRevisionDesiredState {
	return p.GetPackageRevisionSpec().DesiredState
}

// SetDesiredState of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (p *ConfigurationRevision) SetDesiredState(s PackageRevisionDesiredState) {
	p.GetPackageRevisionSpec().DesiredState = s
}

// GetRevision of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (p *ConfigurationRevision) GetRevision() int64 {
	return p.GetPackageRevisionSpec().Revision
}

// SetRevision of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (p *ConfigurationRevision) SetRevision(r int64) {
	p.GetPackageRevisionSpec().Revision = r
}

// GetDependencyStatus of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (p *ConfigurationRevision) GetDependencyStatus() (found, installed, invalid int64) {
	s := p.GetPackageRevisionStatus()
	return s.FoundDependencies, s.InstalledDependencies, s.InvalidDependencies
}

// SetDependencyStatus of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (p *ConfigurationRevision) SetDependencyStatus(found, installed, invalid int64) {
	s := p.GetPackageRevisionStatus()
	s.FoundDependencies = found
	s.InstalledDependencies = installed
	s.InvalidDependencies = invalid
}

// GetIgnoreCrossplaneConstraints of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (p *ConfigurationRevision) GetIgnoreCrossplaneConstraints() *bool {
	return p.GetPackageRevisionSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (p *ConfigurationRevision) SetIgnoreCrossplaneConstraints(b *bool) {
	p.GetPackageRevisionSpec().IgnoreCrossplaneConstraints = b
}

// GetSkipDependencyResolution of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (p *ConfigurationRevision) GetSkipDependencyResolution() *bool {
	return p.GetPackageRevisionSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (p *ConfigurationRevision) SetSkipDependencyResolution(b *bool) {
	p.GetPackageRevisionSpec().SkipDependencyResolution = b
}

// GetCommonLabels of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (p *ConfigurationRevision) GetCommonLabels() map[string]string {
	return p.GetPackageRevisionSpec().CommonLabels
}

// SetCommonLabels of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (p *ConfigurationRevision) SetCommonLabels(l map[string]string) {
	p.GetPackageRevisionSpec().CommonLabels = l
}

// GetCommonAnnotations of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (p *ConfigurationRevision) GetCommonAnnotations() map[string]string {
	return p.GetPackageRevisionSpec().CommonAnnotations
}

// SetCommonAnnotations of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (p *ConfigurationRevision) SetCommonAnnotations(a map[string]string) {
	p.GetPackageRevisionSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().AppliedImageConfigRefs instead.
func (p *ConfigurationRevision) GetAppliedImageConfigRefs() []ImageConfigRef {
	return p.GetPackageRevisionStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().SetAppliedImageConfigRefs instead.
func (p *ConfigurationRevision) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	p.GetPackageRevisionStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ClearAppliedImageConfigRef instead.
func (p *ConfigurationRevision) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	p.GetPackageRevisionStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (p *ConfigurationRevision) GetResolvedSource() string {
	return p.GetPackageRevisionStatus().ResolvedPackage
}

// SetResolvedSource of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (p *ConfigurationRevision) SetResolvedSource(s string) {
	p.GetPackageRevisionStatus().ResolvedPackage = s
}

// GetCapabilities of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (p *ConfigurationRevision) GetCapabilities() []string {
	return p.GetPackageRevisionStatus().Capabilities
}

// SetCapabilities of this ConfigurationRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (p *ConfigurationRevision) SetCapabilities(caps []string) {
	p.GetPackageRevisionStatus().Capabilities = caps
}

// GetSource of this Function.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (f *Function) GetSource() string {
	return f.GetPackageSpec().Package
}

// SetSource of this Function.
//
// Deprecated: Use GetPackageSpec().Package instead.
func (f *Function) SetSource(s string) {
	f.GetPackageSpec().Package = s
}

// GetActivationPolicy of this Function.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (f *Function) GetActivationPolicy() *RevisionActivationPolicy {
	return f.GetPackageSpec().RevisionActivationPolicy
}

// SetActivationPolicy of this Function.
//
// Deprecated: Use GetPackageSpec().RevisionActivationPolicy instead.
func (f *Function) SetActivationPolicy(a *RevisionActivationPolicy) {
	f.GetPackageSpec().RevisionActivationPolicy = a
}

// GetPackagePullSecrets of this Function.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (f *Function) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return f.GetPackageSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this Function.
//
// Deprecated: Use GetPackageSpec().PackagePullSecrets instead.
func (f *Function) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	f.GetPackageSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this Function.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (f *Function) GetPackagePullPolicy() *corev1.PullPolicy {
	return f.GetPackageSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this Function.
//
// Deprecated: Use GetPackageSpec().PackagePullPolicy instead.
func (f *Function) SetPackagePullPolicy(i *corev1.PullPolicy) {
	f.GetPackageSpec().PackagePullPolicy = i
}

// GetRevisionHistoryLimit of this Function.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (f *Function) GetRevisionHistoryLimit() *int64 {
	return f.GetPackageSpec().RevisionHistoryLimit
}

// SetRevisionHistoryLimit of this Function.
//
// Deprecated: Use GetPackageSpec().RevisionHistoryLimit instead.
func (f *Function) SetRevisionHistoryLimit(l *int64) {
	f.GetPackageSpec().RevisionHistoryLimit = l
}

// GetIgnoreCrossplaneConstraints of this Function.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (f *Function) GetIgnoreCrossplaneConstraints() *bool {
	return f.GetPackageSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this Function.
//
// Deprecated: Use GetPackageSpec().IgnoreCrossplaneConstraints instead.
func (f *Function) SetIgnoreCrossplaneConstraints(b *bool) {
	f.GetPackageSpec().IgnoreCrossplaneConstraints = b
}

// GetRuntimeConfigRef of this Function.
//
// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
func (f *Function) GetRuntimeConfigRef() *RuntimeConfigReference {
	return f.GetPackageRuntimeSpec().RuntimeConfigReference
}

// SetRuntimeConfigRef of this Function.
//
// Deprecated: Use GetPackageRuntimeSpec().RuntimeConfigReference instead.
func (f *Function) SetRuntimeConfigRef(r *RuntimeConfigReference) {
	f.GetPackageRuntimeSpec().RuntimeConfigReference = r
}

// GetCurrentRevision of this Function.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (f *Function) GetCurrentRevision() string {
	return f.GetPackageStatus().CurrentRevision
}

// SetCurrentRevision of this Function.
//
// Deprecated: Use GetPackageStatus().CurrentRevision instead.
func (f *Function) SetCurrentRevision(s string) {
	f.GetPackageStatus().CurrentRevision = s
}

// GetSkipDependencyResolution of this Function.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (f *Function) GetSkipDependencyResolution() *bool {
	return f.GetPackageSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this Function.
//
// Deprecated: Use GetPackageSpec().SkipDependencyResolution instead.
func (f *Function) SetSkipDependencyResolution(b *bool) {
	f.GetPackageSpec().SkipDependencyResolution = b
}

// GetCurrentIdentifier of this Function.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (f *Function) GetCurrentIdentifier() string {
	return f.GetPackageStatus().CurrentIdentifier
}

// SetCurrentIdentifier of this Function.
//
// Deprecated: Use GetPackageStatus().CurrentIdentifier instead.
func (f *Function) SetCurrentIdentifier(s string) {
	f.GetPackageStatus().CurrentIdentifier = s
}

// GetCommonLabels of this Function.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (f *Function) GetCommonLabels() map[string]string {
	return f.GetPackageSpec().CommonLabels
}

// SetCommonLabels of this Function.
//
// Deprecated: Use GetPackageSpec().CommonLabels instead.
func (f *Function) SetCommonLabels(l map[string]string) {
	f.GetPackageSpec().CommonLabels = l
}

// GetCommonAnnotations of this Function.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (f *Function) GetCommonAnnotations() map[string]string {
	return f.GetPackageSpec().CommonAnnotations
}

// SetCommonAnnotations of this Function.
//
// Deprecated: Use GetPackageSpec().CommonAnnotations instead.
func (f *Function) SetCommonAnnotations(a map[string]string) {
	f.GetPackageSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this Function.
//
// Deprecated: Use GetPackageStatus().AppliedImageConfigRefs instead.
func (f *Function) GetAppliedImageConfigRefs() []ImageConfigRef {
	return f.GetPackageStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this Function.
//
// Deprecated: Use GetPackageStatus().SetAppliedImageConfigRefs instead.
func (f *Function) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	f.GetPackageStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this Function.
//
// Deprecated: Use GetPackageStatus().ClearAppliedImageConfigRef instead.
func (f *Function) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	f.GetPackageStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this Function.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (f *Function) GetResolvedSource() string {
	return f.GetPackageStatus().ResolvedPackage
}

// SetResolvedSource of this Function.
//
// Deprecated: Use GetPackageStatus().ResolvedPackage instead.
func (f *Function) SetResolvedSource(s string) {
	f.GetPackageStatus().ResolvedPackage = s
}

// GetObjects of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (r *FunctionRevision) GetObjects() []xpv2.TypedReference {
	return r.GetPackageRevisionStatus().ObjectRefs
}

// SetObjects of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ObjectRefs instead.
func (r *FunctionRevision) SetObjects(c []xpv2.TypedReference) {
	r.GetPackageRevisionStatus().ObjectRefs = c
}

// GetSource of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (r *FunctionRevision) GetSource() string {
	return r.GetPackageRevisionSpec().Package
}

// SetSource of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Package instead.
func (r *FunctionRevision) SetSource(s string) {
	r.GetPackageRevisionSpec().Package = s
}

// GetPackagePullSecrets of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (r *FunctionRevision) GetPackagePullSecrets() []corev1.LocalObjectReference {
	return r.GetPackageRevisionSpec().PackagePullSecrets
}

// SetPackagePullSecrets of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullSecrets instead.
func (r *FunctionRevision) SetPackagePullSecrets(s []corev1.LocalObjectReference) {
	r.GetPackageRevisionSpec().PackagePullSecrets = s
}

// GetPackagePullPolicy of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (r *FunctionRevision) GetPackagePullPolicy() *corev1.PullPolicy {
	return r.GetPackageRevisionSpec().PackagePullPolicy
}

// SetPackagePullPolicy of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().PackagePullPolicy instead.
func (r *FunctionRevision) SetPackagePullPolicy(i *corev1.PullPolicy) {
	r.GetPackageRevisionSpec().PackagePullPolicy = i
}

// GetDesiredState of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (r *FunctionRevision) GetDesiredState() PackageRevisionDesiredState {
	return r.GetPackageRevisionSpec().DesiredState
}

// SetDesiredState of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().DesiredState instead.
func (r *FunctionRevision) SetDesiredState(s PackageRevisionDesiredState) {
	r.GetPackageRevisionSpec().DesiredState = s
}

// GetRevision of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (r *FunctionRevision) GetRevision() int64 {
	return r.GetPackageRevisionSpec().Revision
}

// SetRevision of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().Revision instead.
func (r *FunctionRevision) SetRevision(rev int64) {
	r.GetPackageRevisionSpec().Revision = rev
}

// GetDependencyStatus of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (r *FunctionRevision) GetDependencyStatus() (found, installed, invalid int64) {
	s := r.GetPackageRevisionStatus()
	return s.FoundDependencies, s.InstalledDependencies, s.InvalidDependencies
}

// SetDependencyStatus of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().FoundDependencies, InstalledDependencies, and InvalidDependencies instead.
func (r *FunctionRevision) SetDependencyStatus(found, installed, invalid int64) {
	s := r.GetPackageRevisionStatus()
	s.FoundDependencies = found
	s.InstalledDependencies = installed
	s.InvalidDependencies = invalid
}

// GetIgnoreCrossplaneConstraints of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (r *FunctionRevision) GetIgnoreCrossplaneConstraints() *bool {
	return r.GetPackageRevisionSpec().IgnoreCrossplaneConstraints
}

// SetIgnoreCrossplaneConstraints of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().IgnoreCrossplaneConstraints instead.
func (r *FunctionRevision) SetIgnoreCrossplaneConstraints(b *bool) {
	r.GetPackageRevisionSpec().IgnoreCrossplaneConstraints = b
}

// GetRuntimeConfigRef of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
func (r *FunctionRevision) GetRuntimeConfigRef() *RuntimeConfigReference {
	return r.GetPackageRevisionRuntimeSpec().RuntimeConfigReference
}

// SetRuntimeConfigRef of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().RuntimeConfigReference instead.
func (r *FunctionRevision) SetRuntimeConfigRef(ref *RuntimeConfigReference) {
	r.GetPackageRevisionRuntimeSpec().RuntimeConfigReference = ref
}

// GetSkipDependencyResolution of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (r *FunctionRevision) GetSkipDependencyResolution() *bool {
	return r.GetPackageRevisionSpec().SkipDependencyResolution
}

// SetSkipDependencyResolution of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().SkipDependencyResolution instead.
func (r *FunctionRevision) SetSkipDependencyResolution(b *bool) {
	r.GetPackageRevisionSpec().SkipDependencyResolution = b
}

// GetTLSServerSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
func (r *FunctionRevision) GetTLSServerSecretName() *string {
	return r.GetPackageRevisionRuntimeSpec().TLSServerSecretName
}

// SetTLSServerSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSServerSecretName instead.
func (r *FunctionRevision) SetTLSServerSecretName(s *string) {
	r.GetPackageRevisionRuntimeSpec().TLSServerSecretName = s
}

// GetObservedTLSServerSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
func (r *FunctionRevision) GetObservedTLSServerSecretName() *string {
	return r.GetPackageRevisionRuntimeStatus().TLSServerSecretName
}

// SetObservedTLSServerSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSServerSecretName instead.
func (r *FunctionRevision) SetObservedTLSServerSecretName(s *string) {
	r.GetPackageRevisionRuntimeStatus().TLSServerSecretName = s
}

// GetTLSClientSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
func (r *FunctionRevision) GetTLSClientSecretName() *string {
	return r.GetPackageRevisionRuntimeSpec().TLSClientSecretName
}

// SetObservedTLSClientSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
func (r *FunctionRevision) SetObservedTLSClientSecretName(s *string) {
	r.GetPackageRevisionRuntimeStatus().TLSClientSecretName = s
}

// GetObservedTLSClientSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeStatus().TLSClientSecretName instead.
func (r *FunctionRevision) GetObservedTLSClientSecretName() *string {
	return r.GetPackageRevisionRuntimeStatus().TLSClientSecretName
}

// SetTLSClientSecretName of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionRuntimeSpec().TLSClientSecretName instead.
func (r *FunctionRevision) SetTLSClientSecretName(s *string) {
	r.GetPackageRevisionRuntimeSpec().TLSClientSecretName = s
}

// GetCommonLabels of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (r *FunctionRevision) GetCommonLabels() map[string]string {
	return r.GetPackageRevisionSpec().CommonLabels
}

// SetCommonLabels of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonLabels instead.
func (r *FunctionRevision) SetCommonLabels(l map[string]string) {
	r.GetPackageRevisionSpec().CommonLabels = l
}

// GetCommonAnnotations of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (r *FunctionRevision) GetCommonAnnotations() map[string]string {
	return r.GetPackageRevisionSpec().CommonAnnotations
}

// SetCommonAnnotations of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionSpec().CommonAnnotations instead.
func (r *FunctionRevision) SetCommonAnnotations(a map[string]string) {
	r.GetPackageRevisionSpec().CommonAnnotations = a
}

// GetAppliedImageConfigRefs of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().AppliedImageConfigRefs instead.
func (r *FunctionRevision) GetAppliedImageConfigRefs() []ImageConfigRef {
	return r.GetPackageRevisionStatus().AppliedImageConfigRefs
}

// SetAppliedImageConfigRefs of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().SetAppliedImageConfigRefs instead.
func (r *FunctionRevision) SetAppliedImageConfigRefs(refs ...ImageConfigRef) {
	r.GetPackageRevisionStatus().SetAppliedImageConfigRefs(refs...)
}

// ClearAppliedImageConfigRef of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ClearAppliedImageConfigRef instead.
func (r *FunctionRevision) ClearAppliedImageConfigRef(reason ImageConfigRefReason) {
	r.GetPackageRevisionStatus().ClearAppliedImageConfigRef(reason)
}

// GetResolvedSource of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (r *FunctionRevision) GetResolvedSource() string {
	return r.GetPackageRevisionStatus().ResolvedPackage
}

// SetResolvedSource of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().ResolvedPackage instead.
func (r *FunctionRevision) SetResolvedSource(s string) {
	r.GetPackageRevisionStatus().ResolvedPackage = s
}

// GetCapabilities of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (r *FunctionRevision) GetCapabilities() []string {
	return r.GetPackageRevisionStatus().Capabilities
}

// SetCapabilities of this FunctionRevision.
//
// Deprecated: Use GetPackageRevisionStatus().Capabilities instead.
func (r *FunctionRevision) SetCapabilities(caps []string) {
	r.GetPackageRevisionStatus().Capabilities = caps
}
