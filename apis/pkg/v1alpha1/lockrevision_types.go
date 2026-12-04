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

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
)

const (
	// LabelInstalledBy records who installed a package. The package manager
	// sets it to PackageManager on packages it installs to satisfy a
	// dependency. A package without the label was installed by a user.
	LabelInstalledBy = "pkg.crossplane.io/installed-by"

	// AnnotationApproveBreakingChanges approves, in advance, breaking schema
	// changes caused by moving the annotated package to a version or digest.
	// Its value is the version or digest it approves.
	AnnotationApproveBreakingChanges = "pkg.crossplane.io/approve-breaking-changes"
)

// InstalledBy is who installed a package.
// +kubebuilder:validation:Enum=User;PackageManager
type InstalledBy string

// Who installed a package.
const (
	// InstalledByUser packages were created by a user.
	InstalledByUser InstalledBy = "User"

	// InstalledByPackageManager packages were created by the package manager
	// to satisfy a dependency.
	InstalledByPackageManager InstalledBy = "PackageManager"
)

// MatchedBy is how an installed package satisfies a dependency.
// +kubebuilder:validation:Enum=Repository;API
type MatchedBy string

// How an installed package satisfies a dependency.
const (
	// MatchedByRepository dependencies are satisfied by a package from the
	// dependency's repository, ignoring its registry.
	MatchedByRepository MatchedBy = "Repository"

	// MatchedByAPI dependencies are satisfied by a package from another
	// repository that defines every API the dependency defines.
	MatchedByAPI MatchedBy = "API"
)

// ConstraintCheck is whether the package manager checked a dependency's
// version constraints against the package that satisfies it.
// +kubebuilder:validation:Enum=Satisfied;Unchecked
type ConstraintCheck string

// Whether a dependency's constraints were checked.
const (
	// ConstraintSatisfied dependencies are satisfied by a version that meets
	// their constraints.
	ConstraintSatisfied ConstraintCheck = "Satisfied"

	// ConstraintUnchecked dependencies are satisfied by a package whose
	// version the package manager can't check against their constraints:
	// one that matched by API, or one installed by digest alone.
	ConstraintUnchecked ConstraintCheck = "Unchecked"
)

// LockRevisionDesiredState is the desired state of a LockRevision.
// +kubebuilder:validation:Enum=Active;Inactive
type LockRevisionDesiredState string

// Desired states of a LockRevision.
const (
	// LockRevisionActive LockRevisions should be activated, or stay active.
	LockRevisionActive LockRevisionDesiredState = "Active"

	// LockRevisionInactive LockRevisions shouldn't be activated. A
	// LockRevision that awaits approval is Inactive.
	LockRevisionInactive LockRevisionDesiredState = "Inactive"
)

// LockRevisionOrigin is how the package manager came to create a
// LockRevision.
// +kubebuilder:validation:Enum=Planned;Adopted
type LockRevisionOrigin string

// Origins of a LockRevision.
const (
	// LockRevisionPlanned LockRevisions change the packages the control
	// plane runs.
	LockRevisionPlanned LockRevisionOrigin = "Planned"

	// LockRevisionAdopted LockRevisions lock the packages the control plane
	// already ran when it started using LockRevisions. Their revisions ran
	// before they activated, so there's nothing to restore if activating
	// one fails.
	LockRevisionAdopted LockRevisionOrigin = "Adopted"
)

// PackageSettings are the settings of a package that its PackageRevision
// copies. Two revisions of a package at the same digest with the same
// settings are the same revision: a revision's name hashes these settings as
// JSON. A new field must be omitted when it's empty, and empty by default, or
// adding it renames every revision, restarting every runtime.
type PackageSettings struct {
	// PackagePullSecrets are the names of the Secrets, in Crossplane's
	// namespace, the package is pulled with.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MaxLength=253
	// +listType=atomic
	// +optional
	PackagePullSecrets []string `json:"packagePullSecrets,omitempty"`

	// PackagePullPolicy is when the package is pulled.
	// +kubebuilder:validation:Enum=Always;IfNotPresent;Never
	PackagePullPolicy corev1.PullPolicy `json:"packagePullPolicy"`

	// IgnoreCrossplaneConstraints is true if the package installs whatever
	// Crossplane version its metadata says it needs.
	// +optional
	IgnoreCrossplaneConstraints bool `json:"ignoreCrossplaneConstraints,omitempty"`

	// SkipDependencyResolution is true if the package manager neither
	// installs nor checks the package's dependencies.
	// +optional
	SkipDependencyResolution bool `json:"skipDependencyResolution,omitempty"`

	// CommonLabels added to the objects the package installs.
	// +kubebuilder:validation:MaxProperties=256
	// +optional
	CommonLabels map[string]string `json:"commonLabels,omitempty"`

	// CommonAnnotations added to the objects the package installs.
	// +kubebuilder:validation:MaxProperties=256
	// +optional
	CommonAnnotations map[string]string `json:"commonAnnotations,omitempty"`

	// RuntimeConfigName is the name of the DeploymentRuntimeConfig the
	// package's runtime uses. It's empty for a Configuration, which has no
	// runtime.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	RuntimeConfigName string `json:"runtimeConfigName,omitempty"`
}

// A LockedDependency is a dependency of a locked package, and the package that
// satisfies it.
type LockedDependency struct {
	// Package is the OCI repository of the dependency, without a tag or
	// digest, as the dependent declares it.
	// +kubebuilder:validation:MaxLength=512
	Package string `json:"package"`

	// APIVersion of the dependency, as the dependent declares it.
	// +kubebuilder:validation:MaxLength=128
	// +optional
	APIVersion *string `json:"apiVersion,omitempty"`

	// Kind of the dependency, as the dependent declares it.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Kind *string `json:"kind,omitempty"`

	// Type of the dependency, if the dependent declares it in the
	// deprecated form that names the kind of package as a field.
	// +kubebuilder:validation:Enum=Configuration;Provider;Function
	// +optional
	Type *string `json:"type,omitempty"`

	// Constraints is a semantic version range or a digest the dependency
	// must satisfy.
	// +kubebuilder:validation:MaxLength=256
	Constraints string `json:"constraints"`

	// SatisfiedBy is the name of the locked package that satisfies the
	// dependency. It's empty if the dependent skips dependency resolution.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	SatisfiedBy string `json:"satisfiedBy,omitempty"`

	// MatchedBy is how the package that satisfies the dependency matched it.
	// +optional
	MatchedBy MatchedBy `json:"matchedBy,omitempty"`

	// ConstraintCheck is whether the package that satisfies the dependency
	// was checked against its constraints.
	// +optional
	ConstraintCheck ConstraintCheck `json:"constraintCheck,omitempty"`
}

// Limits on what a LockRevision records that packages and their metadata
// decide. Each matches the validation markers of the fields it limits.
const (
	// MaxPackages a LockRevision locks.
	MaxPackages = 1024

	// MaxChanges a LockRevision makes.
	MaxChanges = 1024

	// MaxAPIs a locked package records.
	MaxAPIs = 4096

	// MaxDependencies a locked package records.
	MaxDependencies = 256

	// MaxSourceLength of a locked package's source, or a dependency's
	// package.
	MaxSourceLength = 512

	// MaxDependencyAPIVersionLength of a dependency's apiVersion.
	MaxDependencyAPIVersionLength = 128

	// MaxDependencyKindLength of a dependency's kind.
	MaxDependencyKindLength = 63

	// MaxConstraintsLength of a dependency's constraints.
	MaxConstraintsLength = 256

	// MaxPullSecrets a locked package's settings name.
	MaxPullSecrets = 64

	// MaxCommonMetadata is the most common labels, or common annotations,
	// a locked package's settings record.
	MaxCommonMetadata = 256
)

// A LockedPackage is a package a LockRevision installs, pinned to a digest.
type LockedPackage struct {
	// APIVersion of the package.
	// +kubebuilder:validation:MaxLength=128
	APIVersion string `json:"apiVersion"`

	// Kind of the package.
	// +kubebuilder:validation:Enum=Provider;Configuration;Function
	Kind string `json:"kind"`

	// Name of the package.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// InstalledBy is who installed the package.
	InstalledBy InstalledBy `json:"installedBy"`

	// Source is the OCI repository of the package, without a tag or digest.
	// +kubebuilder:validation:MaxLength=512
	Source string `json:"source"`

	// Version is the tag or digest the package was installed at.
	// +kubebuilder:validation:MaxLength=256
	Version string `json:"version"`

	// Digest the package manager pinned the package to.
	// +kubebuilder:validation:MaxLength=128
	Digest string `json:"digest"`

	// Revision is the name of the PackageRevision that installs the package
	// at its digest, with its settings.
	// +kubebuilder:validation:MaxLength=253
	Revision string `json:"revision"`

	// Settings the package's revision copies.
	Settings PackageSettings `json:"settings"`

	// APIs the package defines: the names of the CRDs its CRDs, MRDs, and
	// XRDs define. Planning reads them to match dependencies by API, and
	// to find conflicts, without fetching the package again.
	// +kubebuilder:validation:MaxItems=4096
	// +kubebuilder:validation:items:MaxLength=253
	// +listType=atomic
	// +optional
	APIs []string `json:"apis,omitempty"`

	// Dependencies of the package, and the packages that satisfy them.
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	// +optional
	Dependencies []LockedDependency `json:"dependencies,omitempty"`
}

// LockRevisionSpec specifies the packages a control plane should run, and
// how they change the packages it ran before. The package manager writes it
// when it creates the LockRevision. Only desiredState changes afterwards.
// +kubebuilder:validation:XValidation:rule="has(self.base) == has(oldSelf.base)",message="base is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.packages) == has(oldSelf.packages)",message="packages is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.changes) == has(oldSelf.changes)",message="changes is immutable"
type LockRevisionSpec struct {
	// Revision number. The LockRevision with the highest revision is the
	// newest.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="revision is immutable"
	Revision int64 `json:"revision"`

	// DesiredState of the LockRevision. A LockRevision that needs approval is
	// created Inactive. Set it to Active to approve it.
	DesiredState LockRevisionDesiredState `json:"desiredState"`

	// Origin is how the package manager came to create the LockRevision.
	// +kubebuilder:default=Planned
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="origin is immutable"
	// +optional
	Origin LockRevisionOrigin `json:"origin,omitempty"`

	// Base is the name of the LockRevision whose packages this one's changes
	// are relative to: the one that was active when it was planned, or the
	// one that activates before it. A LockRevision only activates on top of
	// its base, so it never activates on top of one that failed. It's empty
	// if no LockRevision was active.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="base is immutable"
	// +optional
	Base string `json:"base,omitempty"`

	// Packages the control plane should run: every root package, and every
	// package they depend on, directly or transitively.
	// +kubebuilder:validation:MaxItems=1024
	// +listType=map
	// +listMapKey=kind
	// +listMapKey=name
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="packages is immutable"
	// +optional
	Packages []LockedPackage `json:"packages,omitempty"`

	// Changes this LockRevision makes relative to its base. They're the
	// plan a user approves.
	// +kubebuilder:validation:MaxItems=1024
	// +listType=atomic
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="changes is immutable"
	// +optional
	Changes []PackageChange `json:"changes,omitempty"`
}

// SchemaChangeType is a type of change to a CRD, MRD, or XRD schema.
// +kubebuilder:validation:Enum=FieldAdded;FieldRemoved;FieldTypeChanged;ValidationChanged;VersionAdded;VersionRemoved;StorageVersionChanged;APIAdded;APIRemoved
type SchemaChangeType string

// Types of schema change.
const (
	SchemaFieldAdded            SchemaChangeType = "FieldAdded"
	SchemaFieldRemoved          SchemaChangeType = "FieldRemoved"
	SchemaFieldTypeChanged      SchemaChangeType = "FieldTypeChanged"
	SchemaValidationChanged     SchemaChangeType = "ValidationChanged"
	SchemaVersionAdded          SchemaChangeType = "VersionAdded"
	SchemaVersionRemoved        SchemaChangeType = "VersionRemoved"
	SchemaStorageVersionChanged SchemaChangeType = "StorageVersionChanged"
	SchemaAPIAdded              SchemaChangeType = "APIAdded"
	SchemaAPIRemoved            SchemaChangeType = "APIRemoved"
)

// Breaking returns true if the schema change needs approval. Changing the
// storage version is breaking because contracting the schema rewrites every
// object the API stores at the new version, which can't be undone. Removing an
// API is breaking because nothing reconciles the objects it stores any more.
func (t SchemaChangeType) Breaking() bool {
	switch t {
	case SchemaFieldRemoved, SchemaFieldTypeChanged, SchemaVersionRemoved, SchemaStorageVersionChanged, SchemaAPIRemoved:
		return true
	case SchemaFieldAdded, SchemaValidationChanged, SchemaVersionAdded, SchemaAPIAdded:
		return false
	}
	return false
}

// A SchemaChange is a change to the schema of an API a package defines.
type SchemaChange struct {
	// Type of change.
	Type SchemaChangeType `json:"type"`

	// API that changes, as the name of its CRD.
	// +kubebuilder:validation:MaxLength=253
	API string `json:"api"`

	// Version of the API that changes, if the change is to one version.
	// +kubebuilder:validation:MaxLength=63
	// +optional
	Version string `json:"version,omitempty"`

	// Field that changes, as a path like spec.forProvider.region.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	Field string `json:"field,omitempty"`
}

// SchemaSummary summarises a package's schema changes.
// +kubebuilder:validation:Enum=Unchanged;Compatible;Breaking
type SchemaSummary string

// Schema summaries.
const (
	// SchemaUnchanged packages don't change any schema.
	SchemaUnchanged SchemaSummary = "Unchanged"

	// SchemaCompatible packages change schemas without needing approval.
	SchemaCompatible SchemaSummary = "Compatible"

	// SchemaBreaking packages make schema changes that need approval.
	SchemaBreaking SchemaSummary = "Breaking"
)

// ApprovalReason is why a change needs approval.
// +kubebuilder:validation:Enum=ManualActivationPolicy;BreakingSchemaChange
type ApprovalReason string

// Reasons a change needs approval.
const (
	// ApprovalManualActivationPolicy changes are to a package whose
	// revisionActivationPolicy is Manual.
	ApprovalManualActivationPolicy ApprovalReason = "ManualActivationPolicy"

	// ApprovalBreakingSchemaChange changes remove a field, change a field's
	// type, or remove a version, and weren't approved in advance.
	ApprovalBreakingSchemaChange ApprovalReason = "BreakingSchemaChange"
)

// MaxSchemaChanges is how many schema changes a PackageChange lists.
const MaxSchemaChanges = 16

// MaxListedSchemaChanges is how many schema changes a LockRevision lists across
// all its changes. It bounds the space schema changes take in a LockRevision,
// however many fields an upgrade changes.
const MaxListedSchemaChanges = 256

// A PackageChange is a change a LockRevision makes relative to its base.
type PackageChange struct {
	// Kind of the package.
	// +kubebuilder:validation:Enum=Provider;Configuration;Function
	Kind string `json:"kind"`

	// Name of the package.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// From is the package reference the package changes from. It's empty
	// for a new package.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	From string `json:"from,omitempty"`

	// To is the package reference the package changes to. It's empty for a
	// package the LockRevision removes.
	// +kubebuilder:validation:MaxLength=1024
	// +optional
	To string `json:"to,omitempty"`

	// Replaces is the name of the package this package replaces.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	Replaces string `json:"replaces,omitempty"`

	// ReplacedBy is the name of the package that replaces this one.
	// +kubebuilder:validation:MaxLength=253
	// +optional
	ReplacedBy string `json:"replacedBy,omitempty"`

	// Schema summarises the change's schema changes.
	// +optional
	Schema SchemaSummary `json:"schema,omitempty"`

	// SchemaChanges are the changes to the schemas of the APIs the package
	// defines. A large upgrade can change thousands of fields, so a change
	// lists at most 16, and a LockRevision at most 256 across all its
	// changes, breaking changes first. omittedSchemaChanges counts the rest.
	// +kubebuilder:validation:MaxItems=16
	// +listType=atomic
	// +optional
	SchemaChanges []SchemaChange `json:"schemaChanges,omitempty"`

	// OmittedSchemaChanges is how many schema changes schemaChanges omits.
	// +kubebuilder:validation:Minimum=0
	// +optional
	OmittedSchemaChanges int64 `json:"omittedSchemaChanges,omitempty"`

	// NeedsApproval is why the change needs approval, if it does.
	// +optional
	NeedsApproval ApprovalReason `json:"needsApproval,omitempty"`
}

// A HandOff is how a package a LockRevision changes hands over from the
// revision that ran it before: its runtime, and control of the objects it
// installs. Activation records a hand-off for every package the LockRevision
// changes when it starts, so it never needs to read the LockRevision that was
// active before.
type HandOff struct {
	// Kind of the package that changes.
	// +kubebuilder:validation:Enum=Provider;Configuration;Function
	Kind string `json:"kind"`

	// Name of the package that changes.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// From is the revision the package hands over from. It's unset for a
	// package nothing ran before.
	// +optional
	From *HandOffRevision `json:"from,omitempty"`

	// StartTime is when activation started handing the package's runtime
	// over. The activation deadline bounds how long the runtime may take to
	// become ready from then. It's unset until activation starts the
	// hand-off, and for a configuration, which has no runtime.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`

	// FinishTime is when activation finished handing the package's runtime
	// over: when the new runtime became ready, or, if activation rolls
	// forward, when it started the new runtime.
	// +optional
	FinishTime *metav1.Time `json:"finishTime,omitempty"`
}

// A HandOffRevision is a revision a package hands over from. It's usually
// the revision the LockRevision that was active before locked. It's the
// revision of another package when this package replaces that package, or a
// revision that ran although no LockRevision locked it.
type HandOffRevision struct {
	// Package is the name of the package that controls the revision. It's
	// another package's name when this package replaces it.
	// +kubebuilder:validation:MaxLength=253
	Package string `json:"package"`

	// Revision is the name of the revision.
	// +kubebuilder:validation:MaxLength=253
	Revision string `json:"revision"`
}

// FailureAction is what activation does if a LockRevision fails before it
// commits.
// +kubebuilder:validation:Enum=Abort;RollForward
type FailureAction string

// What activation does if a LockRevision fails.
const (
	// FailureActionAbort LockRevisions restore the runtimes and controller
	// references of the LockRevision that was active before them.
	FailureActionAbort FailureAction = "Abort"

	// FailureActionRollForward LockRevisions finish activating without
	// waiting for their runtimes to become ready, and become active as
	// Degraded.
	FailureActionRollForward FailureAction = "RollForward"
)

// A Migration is how far activation has migrated the objects an API stores to
// the API's storage version.
type Migration struct {
	// API is the name of the CustomResourceDefinition whose objects
	// activation is migrating.
	// +kubebuilder:validation:MaxLength=253
	API string `json:"api"`

	// Continue is the continue token of the next page of objects to
	// migrate.
	// +kubebuilder:validation:MaxLength=4096
	Continue string `json:"continue"`
}

// ActivationPhase is how far a LockRevision's activation has progressed.
// +kubebuilder:validation:Enum=Expand;HandOff;Promote;Compose;Commit;Contract;Done
type ActivationPhase string

// Activation phases, in order.
const (
	// PhaseExpand adds new fields to installed schemas, and installs new
	// schemas.
	PhaseExpand ActivationPhase = "Expand"

	// PhaseHandOff hands each changed runtime over to its new revision.
	PhaseHandOff ActivationPhase = "HandOff"

	// PhasePromote adds new versions, tightens validation, and switches
	// storage versions.
	PhasePromote ActivationPhase = "Promote"

	// PhaseCompose applies the Compositions and other objects of new and
	// upgraded configurations.
	PhaseCompose ActivationPhase = "Compose"

	// PhaseCommit waits for every changed package to report Healthy.
	PhaseCommit ActivationPhase = "Commit"

	// PhaseContract migrates stored objects to new storage versions and
	// removes old versions and fields, after the LockRevision commits.
	PhaseContract ActivationPhase = "Contract"

	// PhaseDone LockRevisions have finished activating.
	PhaseDone ActivationPhase = "Done"
)

// LockRevisionStatus is the observed state of a LockRevision.
type LockRevisionStatus struct {
	xpv2.ConditionedStatus `json:",inline"`

	// Phase is the furthest phase activation has reached. Activation never
	// returns to an earlier phase. Aborting leaves the phase where it was.
	// +optional
	Phase ActivationPhase `json:"phase,omitempty"`

	// ProgressTime is when activation last made progress: when it started
	// its current phase, started to abort or roll forward, or migrated a
	// page of stored objects while it contracted schemas. Activation gives
	// up waiting for anything but a runtime once it has made no progress
	// for the activation deadline.
	// +optional
	ProgressTime *metav1.Time `json:"progressTime,omitempty"`

	// OnFailure is what activation does if the LockRevision fails before it
	// commits. Activation decides when it starts, and changes it to
	// RollForward once restoring the runtimes that ran before would do more
	// harm than the failure: when expanding schemas adds fields, which an
	// old runtime would drop, and once it promotes schemas.
	// +optional
	OnFailure FailureAction `json:"onFailure,omitempty"`

	// HandOffs are how each package the LockRevision changes hands over
	// from the revision that ran it before. Activation records them when it
	// starts.
	// +kubebuilder:validation:MaxItems=1024
	// +listType=map
	// +listMapKey=kind
	// +listMapKey=name
	// +optional
	HandOffs []HandOff `json:"handOffs,omitempty"`

	// Migration is how far activation has migrated stored objects while it
	// contracts schemas.
	// +optional
	Migration *Migration `json:"migration,omitempty"`

	// Failures are the packages that failed to become ready, if the
	// LockRevision failed or is degraded.
	// +kubebuilder:validation:MaxItems=1024
	// +listType=atomic
	// +optional
	Failures []PackageFailure `json:"failures,omitempty"`
}

// +kubebuilder:object:root=true
// +genclient
// +genclient:nonNamespaced

// A LockRevision is an immutable record of the packages a control plane should
// run, each pinned to a digest. The package manager plans a LockRevision when
// packages change, then activates it.
// +kubebuilder:subresource:status
// +kubebuilder:storageversion
// +kubebuilder:printcolumn:name="REVISION",type="string",JSONPath=".spec.revision"
// +kubebuilder:printcolumn:name="ACTIVE",type="string",JSONPath=".status.conditions[?(@.type=='Active')].status"
// +kubebuilder:printcolumn:name="STATE",type="string",JSONPath=".status.conditions[?(@.type=='Active')].reason"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:resource:scope=Cluster,categories={crossplane,pkg}
type LockRevision struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   LockRevisionSpec   `json:"spec"`
	Status LockRevisionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// LockRevisionList contains a list of LockRevisions.
type LockRevisionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []LockRevision `json:"items"`
}

// GetCondition of this LockRevision.
func (l *LockRevision) GetCondition(ct xpv2.ConditionType) xpv2.Condition {
	return l.Status.GetCondition(ct)
}

// SetConditions of this LockRevision.
func (l *LockRevision) SetConditions(c ...xpv2.Condition) {
	l.Status.SetConditions(c...)
}

// AnnotationDigest records the digest a PackageRevision installs. The
// LockRevision package manager pins each package to a digest when it plans,
// and the revision's spec.package keeps the tag the user installed it with.
const AnnotationDigest = "pkg.crossplane.io/digest"

// FinalizerActivation is the finalizer the LockRevision package manager adds
// to a LockRevision while it activates and while it's active. Deleting an
// activating LockRevision aborts it, or rolls it forward if it can't abort.
// An active LockRevision isn't deleted until a newer one supersedes it, so
// one LockRevision is always active.
const FinalizerActivation = "pkg.crossplane.io/activation"

// A PackageFailure is a package that failed to become ready while a
// LockRevision activated.
type PackageFailure struct {
	// Kind of the package. A failure of kind LockRevision isn't any one
	// package's, for example because the LockRevision was deleted while it
	// activated, and blames every root the LockRevision changes.
	// +kubebuilder:validation:Enum=Provider;Configuration;Function;LockRevision
	Kind string `json:"kind"`

	// Name of the package, or of the LockRevision.
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// Message says why the package failed.
	// +kubebuilder:validation:MaxLength=4096
	Message string `json:"message"`
}
