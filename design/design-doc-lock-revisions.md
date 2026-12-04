# Lock Revisions

* Owner: Nic Cope (@negz)
* Reviewers: Crossplane Maintainers
* Status: Draft

## Summary

Crossplane's package manager changes a control plane one package at a time.
When you upgrade a provider it deactivates the running version before it knows
whether the new version can install. It discovers missing dependencies one per
reconcile, and it can lose track of which dependencies are already installed.
Many open bug reports about the package manager trace back to these choices. A
provider stops running partway through an upgrade, or two copies of a provider
fight over the same CRDs. One unresolvable dependency can block every other
package in the cluster.

I propose the package manager compute the complete set of packages a control
plane should run, pinned to digests, and validate the whole set before changing
anything. It records each set as an immutable LockRevision, then activates
it in phases, updating schemas before the controllers that serve them. A
provider that supports handoff starts its new controller before the old one
stops. If no change in a LockRevision adds a field to an existing schema and
a new controller never becomes ready, the package manager restores the old
controller and holds back the change that introduced it, while other changes
proceed. If any change adds one, an old controller would drop that field from
objects it updates. The package manager then finishes every change in the
LockRevision, leaves the new controllers running, and marks the LockRevision
`Degraded`. It holds back no change. Most provider upgrades add fields, and most
failed provider upgrades end this way, along with any change planned with them.

Users keep installing Providers, Configurations, and Functions the way they do
today, and package metadata doesn't change. The package manager gains one type,
LockRevision. The existing Lock becomes a mirror of the active LockRevision.
Turning the feature on locks the revision each package runs, as it is, and
planning waits until it has.

```console
$ kubectl get lockrevisions
NAME     REVISION   ACTIVE   STATE        AGE
lock-7   7          False    Superseded   3d
lock-8   8          True     Committed    2m
```

LockRevision 8 upgraded a Configuration and the provider it depends on in one
step. LockRevision 7 contains the set from before the upgrade. Reverting the
Configuration plans LockRevision 9 with LockRevision 7's packages, provider
included. If LockRevision 8 added fields, removing them again is a breaking
change, so LockRevision 9 waits for approval.

## Background

### The Package Manager Today

A user installs a package by creating a Provider, Configuration, or Function.
The package manager's controllers then cooperate through the API server:

* The package controller fetches the package and creates a PackageRevision for
  its current digest. It marks the new revision active and every other revision
  of the package inactive.
* The revision controller fetches the package again and appends the revision to
  the Lock, one cluster-scoped object listing every active revision and the
  dependencies it declares. Once the revision's dependencies are in the Lock, it
  installs the package's CRDs, XRDs, and Compositions and takes control of them.
* The runtime controller runs a Deployment for each active provider or function
  revision, and deletes the Deployment of each inactive one.
* The Lock controller builds a dependency graph from the Lock. When a dependency
  is missing it creates a package for it, named after its OCI repository. A
  dependency on `xpkg.crossplane.io/crossplane-contrib/provider-family-aws`
  becomes a Provider named `crossplane-contrib-provider-family-aws`. It creates
  one missing dependency per reconcile.

This design handles installing a Configuration and getting the providers it
needs. It struggles as control planes grow, upgrade more often, and pull
packages from more places.

### What Goes Wrong

Upgrades break before they make. The package controller deactivates the old
revision in the same reconcile that creates the new one, and the runtime
controller deletes the old revision's Deployment. The new revision checks its
dependencies before installing anything. If a provider's new version needs a
newer dependency, nothing reconciles its managed resources until that
dependency catches up, and nothing rolls the provider back.

Every package shares one failure domain. The Lock controller reconciles one
object, the Lock, and acts on the first missing dependency it finds. A
dependency that fails to download blocks every other missing dependency in the
cluster. Any error building the graph stops resolution for every package.

Package identity depends on names and timing. By default the Lock controller
looks for each dependency in the Lock by its full source, registry included. A
revision leaves the Lock while it's inactive, which happens during its own
upgrade. If the Lock controller runs then, it creates the dependency under a
derived name and treats "already exists" as success. When the user installed
that provider under another name, the cluster ends up with two copies. A
provider installed from another registry or mirror never matches at all. Only
one package can control a CRD. The second copy never finishes installing.
Moving from Upbound's provider packages to Crossplane Contrib's hits the same
problem. The package manager installs a second family provider, which can't take
control of the CRDs until a user deactivates and deletes the old one by hand.

The package manager doesn't plan changes across packages, or record enough to
undo them. Each revision validates its own objects, but a user can't preview
what a package change will do, and conflicts appear after some packages have
already changed. The Lock records each package's source, version, and
dependencies, but not its pull secrets or runtime configuration, so it doesn't
contain enough to restore the previous state.

Dependencies don't move unless someone moves them. When a Configuration's new
version needs a newer provider than the one installed, the package manager
reports the dependency as unsatisfied. Upgrading the provider automatically
requires an alpha feature flag.

### Prior Art

The [Operator Lifecycle Manager (OLM)][olm-design] removed in-cluster dependency
resolution in its second version, citing confusing choices among competing
dependencies and dependencies that were never uninstalled. OLM v0 resolved the
subscriptions in a namespace [as one set][olm-v0], so one unresolvable
subscription failed them all. OLM v1's [experimental runtime][olm-cos] applies
each version as an immutable revision in phases, and keeps the old revision
active until the new one finishes rolling out.

This design takes the generation from [NixOS], which builds each system
configuration as an immutable whole and rolls back by activating the previous
one. It takes from Kubernetes Deployments the reuse of an existing ReplicaSet
when a rollout returns to an earlier pod template. From [Gateway API][gw-crds]
it takes the rule that CRDs only move forward.

## Goals

* Change nothing until the whole change validates.
* Keep running controllers in place until their replacements have started,
  for providers that support it.
* Let users preview and approve a change.
* Contain a broken package's failure to the change that introduced it, when
  restoring the old controller is safe.
* Install each provider once, whatever name or registry a user installs it with.
* Upgrade a dependency when a package that depends on it needs a newer version,
  and roll it back with that package.
* Keep today's Provider, Configuration, and Function APIs and package metadata
  working.

It's not a goal to remove packages nothing depends on.

## Proposal

### Lock Revisions

I propose the package manager treat each Provider, Configuration, and Function a
user creates as a root. From the roots it computes the complete set of packages
the control plane should run: every root and every direct or transitive
dependency, each pinned to a digest. It records that set as a LockRevision.

In this LockRevision the user installed two roots, an example Configuration
named `platform-storage` and the `provider-family-aws` provider. The package
manager installed `provider-aws-s3` because the Configuration depends on it.

```yaml
apiVersion: pkg.crossplane.io/v1alpha1
kind: LockRevision
metadata:
  name: lock-8
spec:
  revision: 8
  desiredState: Active
  base: lock-7
  packages:
  - apiVersion: pkg.crossplane.io/v1
    kind: Configuration
    name: platform-storage
    installedBy: User
    # An example package. The others are real.
    source: xpkg.example.org/acme/platform-storage
    version: v1.1.0
    digest: sha256:0e3b52a2d0c7f1e4c8a6b9d1f2e3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1
    revision: platform-storage-2b7d0c41a9e3
    settings:
      packagePullPolicy: IfNotPresent
    apis:
    - xbuckets.storage.example.org
    dependencies:
    - package: xpkg.crossplane.io/crossplane-contrib/provider-aws-s3
      constraints: ">=v2.9.0"
      satisfiedBy: crossplane-contrib-provider-aws-s3
      matchedBy: Repository
  - apiVersion: pkg.crossplane.io/v1
    kind: Provider
    name: crossplane-contrib-provider-aws-s3
    installedBy: PackageManager
    source: xpkg.crossplane.io/crossplane-contrib/provider-aws-s3
    version: v2.9.0
    digest: sha256:6440c4f796517174438ac55a693e244936c4d24c41e38cbad98365e7ff6b893c
    revision: crossplane-contrib-provider-aws-s3-1e0d6f3b8c52
    settings:
      packagePullPolicy: IfNotPresent
      runtimeConfigName: default
    apis:
    - buckets.s3.aws.m.upbound.io
    # And the provider's other CRDs.
    dependencies:
    - package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
      constraints: ">= 0.0.0"
      satisfiedBy: provider-family-aws
      matchedBy: Repository
  - apiVersion: pkg.crossplane.io/v1
    kind: Provider
    name: provider-family-aws
    installedBy: User
    source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
    version: v2.9.0
    digest: sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
    revision: provider-family-aws-8a3f1c09d2e7
    settings:
      packagePullPolicy: IfNotPresent
      runtimeConfigName: aws-credentials
    apis:
    - providerconfigs.aws.upbound.io
    # And the family's other CRDs.
  changes:
  - kind: Configuration
    name: platform-storage
    from: v1.0.0
    to: v1.1.0
    schema: Compatible
  - kind: Provider
    name: crossplane-contrib-provider-aws-s3
    from: v2.8.1
    to: v2.9.0
    schema: Unchanged
status:
  conditions:
  - type: Active
    status: "True"
    reason: Committed
```

Each entry under `spec.packages` names a package, who installed it, the digest
the package manager pinned it to, the settings its PackageRevision copies, the
APIs it defines, and the PackageRevision that installs it. Each dependency
records which package satisfies it, and whether that package matched by
repository or by API. `spec.changes` is the plan: what this LockRevision changes
relative to `spec.base`, including changes to CRD, MRD, and XRD schemas. The
base is the LockRevision that was active when the package manager planned it,
or, for a LockRevision that awaits approval, the one planned to activate before
it. A change that replaces one package with another lists the other under
`replaces` or `replacedBy`. The reason on the `Active` condition shows where a
LockRevision is in its lifecycle. [When Activation
Fails](#when-activation-fails) lists the reasons.

A LockRevision lists at most 16 schema changes for each change, and at
most 256 in all, breaking changes first, and each change counts the rest
in `omittedSchemaChanges`. So schema changes add at most about 360 KB to
a LockRevision, however large the upgrade. The rest grows with the control
plane it records, not the change: an upgrade of 330 providers that define
5,000 APIs, as all of the AWS, Azure, and GCP Upjet families do, makes
a LockRevision of about 560 KB, within the API server's 1.5 MiB limit. A
LockRevision records at most 1,024 packages and 1,024 changes, and each
package at most 4,096 APIs and 256 dependencies. Planning holds back a change
that would exceed one of these limits, with reason `Conflict`, and the other
changes proceed.

The package manager writes the spec when it creates a LockRevision, and only
`spec.desiredState` changes afterwards. Each LockRevision is named for its
revision. A LockRevision activates only while its base is active, so a plan
never applies to packages it wasn't planned against. Turning the feature on
creates the first LockRevision from what the control plane runs, which
[Migration](#migration) calls adoption. That LockRevision has `spec.origin:
Adopted`, and the rest are `Planned`.

A LockRevision pins each package's digest and settings, such as pull secrets and
the runtime configuration's name. The package manager creates each
PackageRevision, and each package it installs, from these. It doesn't pin the
DeploymentRuntimeConfigs, ImageConfigs, or Secrets those settings refer to, so
restoring a LockRevision doesn't undo an edit to one of them. A PackageRevision's
name hashes the package's name, digest, and settings, so a package that returns
to an earlier digest and settings returns to the same revision.

A LockRevision locks one PackageRevision for each package. Besides the active
LockRevision, any that's activating or hasn't started, and any that failed
while it still holds a change back, the package manager keeps the ten most
recent LockRevisions. It never deletes a PackageRevision that a LockRevision it
keeps locks.

```mermaid
flowchart TD
  C[Roots change] --> PL[Plan each changed root]
  PL -->|fails| HB[Hold the root back, report why]
  PL --> LR[Create a LockRevision]
  LR -->|needs approval| AP[Await approval]
  AP --> EX
  LR --> EX[Expand schemas]
  EX --> RT[Hand off runtimes]
  RT --> PR[Promote schemas]
  PR --> CF[Apply compositions]
  CF --> OK[Commit]
  OK --> CT[Contract schemas]
  EX & RT -->|fails while it can abort| AB[Abort: restore runtimes]
  AB -->|hold back the changes that caused it| PL
  EX & RT & PR & CF & OK -->|fails once it can't abort| RF[Roll forward]
  RF --> DG[Commit as Degraded]
```

Activation can abort only if it adds no field to an existing schema, and
only until it promotes schemas. Some LockRevisions can't abort at all. [When
Activation Fails](#when-activation-fails) says which.

### Package Identity

I propose the package manager identify a package by its repository path without
its registry. `xpkg.crossplane.io/crossplane-contrib/provider-family-aws` and
`xpkg.upbound.io/crossplane-contrib/provider-family-aws` are the same package.
Identity ignores the name of the Provider or Configuration object.

A package also defines APIs: the CRDs and MRDs a provider installs, or the XRDs
a configuration installs. Crossplane lets only one package control each of these
objects, so at most one installed package defines any API. To learn which APIs a
dependency defines, the package manager fetches the version it would install,
which it must do anyway.

Dependencies on providers and configurations resolve this way:

| Installed | Result |
|---|---|
| A package with the dependency's repository | It satisfies the dependency if its version meets the constraint. If the package manager installed it, the package manager upgrades it when needed. |
| A package from another repository that defines every API the dependency defines | It satisfies the dependency, whatever its version. |
| A package from another repository that defines some of the APIs the dependency defines | Conflict. |
| More than one package with the dependency's repository | Conflict. |
| Two user-installed packages that define the same API | Conflict. |
| None of these | The package manager installs the dependency. |

The Upbound and Crossplane Contrib family providers come from different
repositories, but both define the same five CRDs: ProviderConfigs,
ClusterProviderConfigs, and ProviderConfigUsages, cluster scoped and namespaced.
Either satisfies a dependency on the other. A package matched by API has its own
version history, so the package manager can't check the dependency's version
constraint against it.

The package manager replaces a package it installed, rather than reporting a
conflict or matching by API, when two things hold: the dependency defines every
API the installed package defines, and the installed package's repository has
no remaining dependents. Replacement moves control of the installed package's
CRDs to the dependency in one LockRevision, and the CRDs and the objects stored
in them stay in place. The replacement inherits the replaced package's settings,
such as its `runtimeConfigRef` and pull secrets.

When the package manager installs a provider or configuration whose derived name
belongs to a package from another repository, it adds a short hash to the name.
Functions are different. They define no APIs, and Compositions refer to them by
name. Only a Function with the dependency's repository and the derived name
satisfies a dependency on a function. The package manager reports a conflict
when another repository's Function has the derived name. A Function with the
derived name and no `spec.package` gets adopted, as it does today. Compositions
that refer to a function by OCI reference avoid all of this, because they don't
need a dependency on it.

Packages the package manager installs have the label
`pkg.crossplane.io/installed-by: PackageManager`, and each LockRevision records
it. When it upgrades one of these packages it keeps the package's registry, so a
dependency can't redirect a shared provider to another registry. Editing such a
package's `spec.package` makes it user-installed, and the package manager
removes the label. When the active LockRevision doesn't lock a labelled
package, for example because the package manager created it for a LockRevision
that never activated, a dependency with its derived name and repository takes
it over and keeps its settings.

### Choosing Versions

Versions follow these rules:

* A new dependency gets the newest version that satisfies every constraint on
  it.
* An installed dependency keeps its version for as long as the constraints
  allow. When a constraint excludes it, it moves to the lowest newer version
  that satisfies every constraint.
* The package manager never downgrades a dependency except during a rollback.
  A root that needs an older version of an installed dependency waits until a
  user changes that dependency.
* The package manager never changes the version of a user-installed package. If
  a dependent needs a version the user-installed package doesn't satisfy, that's
  a conflict.
* Only the pinned digest satisfies a dependency pinned to a digest. The package
  manager never moves an installed dependency to a digest a dependent pins,
  because it can't tell whether that's a downgrade, so that's a conflict. A
  root installed as `repo:tag@digest` uses its tag for version constraints. A
  package installed by digest alone has no version to check against, so it
  satisfies any version constraint, as a package matched by API does. A tag
  that isn't a semantic version satisfies none.
* If dependents' constraints move a dependency back to a version it already
  left, that's a conflict.

### Planning a Change

The package manager plans each changed root before it creates a LockRevision. A
root changes when its `spec.package` or settings differ from what the active
LockRevision records. A root whose pull policy is `Always` and whose
`spec.package` is a plain tag also changes when its tag moves. A package the
package manager installed changes when a user edits its settings. Planning
ignores a paused package's changes. Planning reads everything it
needs to know about unchanged packages from the active LockRevision, so it
doesn't fetch them or check them again. Nor does it resolve their dependencies
again, even one nothing satisfies, until the package that declares it changes.
So one broken installed package only holds back changes that need it to change.
To plan a root it resolves the root's dependencies against the other roots,
then:

1. Fetches every new or changed package, applying ImageConfigs and verifying
   signatures.
2. Checks each fetched package's Crossplane version constraint.
3. Dry-runs a server-side apply of every object the fetched packages install,
   including the CRDs that MRDs and XRDs generate. It dry-runs each schema as
   activation stages it, keeping any version the new one drops, so this catches
   anything the API server would reject, such as an invalid CEL validation
   rule.
4. Compares each changed CRD, MRD, and XRD schema with the installed one, using
   checks like those [crdify] runs. A package that replaces another is compared
   with the package it replaces. A package whose installed version the registry
   no longer serves is compared with the schemas the API server serves.

Planning treats these schema changes as breaking:

* Removing a field, including from a map's values, or no longer preserving
  unknown fields.
* Changing a field's type, including turning an object into a map.
* Removing a version.
* Removing an API, unless another package in the plan now defines it.
* Changing the storage version.

Other changes, such as new fields or tightened validation, appear in the plan
without blocking it.

Unchanged roots keep their versions. The package manager first tries to accept
every changed root together. When that fails it accepts changed roots one at a
time, in name order, and holds back each root that fails to plan alongside the
roots it already accepted. It then tries the held back roots again, until it
accepts no more. A held back root keeps its previous version, or doesn't
install if it's new, and every other root proceeds. Planning retries held back
roots with backoff, from five seconds up to five minutes, checked at least once
per poll interval. Planning waits while
a LockRevision activates, so it always plans against the active one.

A package's `Installed` condition turns `True` once a LockRevision that's
active, activating, or approved to activate installs its spec. It means a
LockRevision will install the change, not that the change runs. It's `False`
while planning holds the change back or the change awaits approval, with a
reason and message saying why. That matches what `Installed` reports today
for a revision awaiting manual activation. The new reasons are `Conflict`,
`AwaitingApproval`, and `ActivationFailed`, which means planning holds the
change back because its activation failed. A package that fails to fetch
is still unpacking, as it is today, and so is a root whose dependency
fails to fetch. A change waiting to be planned, for example while another
LockRevision activates, leaves `Installed` `True` while the package's earlier
version runs. `Healthy` describes the revision that's running, which for a
package a LockRevision is still activating is the revision from before that
LockRevision. `currentRevision` names the revision for the package's spec
once one exists, and the revision that's running until then.

```yaml
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: platform-storage
spec:
  package: xpkg.example.org/acme/platform-storage:v1.1.0
status:
  conditions:
  - type: Installed
    status: "False"
    reason: Conflict
    message: >-
      dependency xpkg.crossplane.io/crossplane-contrib/provider-aws-s3
      (>=v2.9.0) conflicts with user-installed Provider provider-aws-s3 at
      v2.8.1. Change Provider provider-aws-s3 to a version that satisfies it.
      xpkg.example.org/acme/platform-storage:v1.0.0 is still running.
```

### Activating a Lock Revision

The LockRevision controller activates a LockRevision. It, rather than the
revision controller, applies each package's objects and moves controller
references from old revisions to new ones. The revision controller fetches and
validates its package and reports its health. Because no revision controller
applies objects, an older revision can't write an older schema over a newer one.

Activation runs in phases, and each phase waits for the one before it:

1. **Expand.** The controller adds the fields each changed CRD, MRD, and XRD
   gains to its existing versions, and creates the APIs that are new. The new
   revision controls each from then on. Expand changes nothing else.
2. **Hand off.** The controller replaces the old revision's runtime with the
   new revision's for each changed provider and function, five at a time, as
   described below. A runtime is ready once its revision has reported
   `RuntimeHealthy` for a minute. An error reconciling a runtime that's already
   healthy leaves it healthy, so a passing error doesn't restart that minute.
3. **Promote.** The controller applies each new schema, including its new
   versions, validation, and storage version. It keeps the fields and versions
   the new schema removes.
4. **Compose.** The controller applies the Compositions and other objects of
   new and upgraded packages.
5. **Commit.** Once every package the LockRevision changes reports `Healthy`,
   the controller stops the old revisions, deletes the objects they installed
   that the new revisions don't, other than CRDs, MRDs, and XRDs, and deletes
   the packages the LockRevision replaced. The LockRevision then supersedes the
   previous one. A failing package that the LockRevision didn't change doesn't
   block the commit.
6. **Contract.** The controller migrates stored objects to the storage version
   of their API, a page at a time, then removes the fields and versions the new
   schema doesn't define. It deletes each CRD, MRD, and XRD a changed package
   owns that defines only APIs the plan removed, if they store no objects. It
   keeps one that stores objects, controlled by the package's new revision, so
   deleting the package still waits until it's empty. The next LockRevision
   waits until Contract finishes.

Until the handoff, the old runtime runs against its own fields and validation,
plus the new fields. It drops the new fields from objects it updates.

The controller stages each schema from the one the API server serves, rather
than from the package the old revision installed. So it keeps any field or
version an earlier LockRevision kept, until it migrates the objects stored at
it, and it never needs the old package, which the registry may no longer serve.

A package that replaces another hands over from the replaced package's revision,
as an upgrade does. When the revision the active LockRevision locks isn't the
one that runs, such as when adoption couldn't fetch it or a LockRevision that
rolled forward couldn't start it, the package hands over from the one that
runs. When activation starts, the controller records in the LockRevision's
`status.handOffs` the revision each package it changes hands over from, so it
never needs the LockRevision that was active before.

Each runtime Deployment runs the digest the LockRevision pins, at the location
an ImageConfig rewrites it to, so a pod that restarts after a tag moves runs
the same package. A DeploymentRuntimeConfig that sets the runtime's image
overrides this, and its image runs as written. The revision and runtime
controllers read that digest from the LockRevisions that lock a revision,
whose packages can't change, so updating a locked revision can't change what
it runs. Crossplane doesn't start a runtime for a revision no LockRevision
locks, unless its package reference pins a digest. It leaves any runtime such
a revision already has as it is. A revision activation hasn't activated yet
has `spec.desiredState: Inactive`. Unless its runtime configuration sets a
strategy, a provider's Deployment is recreated when it rolls out, for example
when adoption pins its digest: every old pod stops before a new one starts.

A provider's Service and TLS Secrets belong to the Provider rather than a
revision, and the controller points the Services the Provider controls at the
revision that serves. Its webhook configurations and conversion webhooks call
the Service the Provider controls, which the provider's runtime configuration
may name. An external controller that runs runtimes must serve them at the
Service named after the provider, with the certificate in the Secret
`<provider>-tls-server`. Each revision that runs with a ServiceAccount a
DeploymentRuntimeConfig's ServiceAccount template names becomes one of its
owners, without controlling it.

A provider that declares the new `SafeHandoff` capability uses leader election
by default, with a lease name that's the same across versions. It stops writing
before it releases its lease, and reports ready only while it holds the lease.
The controller starts its new revision's Deployment beside the old one, waits
for the new pod to start, then stops the old Deployment and points the
provider's Service at the new revision. The new pod takes the lease as soon as
the old one releases it, so the gap is about as long as a pod takes to shut
down.

```mermaid
sequenceDiagram
  participant LR as LockRevision controller
  participant Old as Old revision's pod
  participant New as New revision's pod
  LR->>New: Start Deployment
  Note over Old: Holds lease, reconciling
  Note over New: Started, waiting for lease
  LR->>Old: Stop Deployment
  Old->>Old: Stop writing, release lease
  New->>New: Take lease, start reconciling
  LR->>LR: Ready for a minute, continue
```

No provider declares `SafeHandoff` today. Upjet providers already use a lease
name per provider that doesn't change between versions, but they'd also need
leader election on by default and to stop their asynchronous operations before
releasing the lease. When either revision lacks the capability, or either
revision's DeploymentRuntimeConfig fixes its Deployment's name, the controller
stops the old Deployment, waits for its pods to stop, then starts the new one.
Reconciliation pauses briefly, but only after the whole change validates.

Each function revision has its own Deployment and Service. The controller starts
the new revision's Deployment, and composite resources and Operations call the
newest active function revision that reports `Healthy`, or the newest active
one if none does. The old revision stops after the LockRevision commits.

Activation records in a LockRevision's status only what it can't observe, such
as the revision each changed package hands over from. A restarted Crossplane
resumes activating where it left off.

### When Activation Fails

The controller gives up on anything it waits for that takes longer than a
deadline, ten minutes unless `--package-activation-deadline` says otherwise. A
changed runtime has the deadline to become ready from when its own handoff
starts, so an upgrade of more runtimes than hand over at once isn't cut short.
Activation as a whole has the deadline to make progress, by finishing a phase
or by starting or finishing a runtime's handoff. So the deadline bounds any
other wait, such as the API server serving a schema or a package reporting
`Healthy`. An error leaves activation where it was, and the deadline bounds it
too, such as a package the registry no longer serves. The controller checks
progress after each step, so an activation that resumes after Crossplane was
down for longer than the deadline carries on if its next step succeeds.

A LockRevision fails when a changed runtime isn't ready within its deadline,
when activation stalls for the deadline, when someone deletes it or a root it
changes, or when a package or revision it changes ceases to exist. What happens
next depends on `status.onFailure`, which the controller records before it
would matter.

A LockRevision starts with `Abort`. It starts with `RollForward` instead if
adoption created it, if it waited for approval because of a breaking schema
change, or if it hands over from a revision whose digest nothing pins, which
can't run again. Before Expand adds a field to an existing schema the
controller switches to `RollForward`, because an old runtime would drop that
field from any object it updates. It does the same on entering Promote,
because an old runtime may not handle the new schemas. Restoring the old
runtimes could then do more harm than the failure. That leaves abort for a
LockRevision that fails during Expand or Hand off without adding a field to a
CRD, MRD, or XRD that already existed. Upjet providers add fields to existing
APIs in most releases, and a failed upgrade of one usually rolls forward,
along with every change planned with it.

A LockRevision that aborts stops each new runtime it started, and waits for
it to stop. It then starts each old runtime again, points its Services at
it, and gives the old revision back control of its schemas. It leaves every
schema where it is, including APIs Expand created. It doesn't touch runtimes
still waiting their turn to hand over. The LockRevision is then `Failed`.

The package manager holds back the changes that introduced the packages a
`Failed` LockRevision names, and plans the rest again. Those are changes to
roots, and edits to the settings of packages the package manager installed. A
failure the controller can't pin on a package the LockRevision locks holds back
every change it made. Planning retries a held back change once its package's
spec changes, once a user deletes the package and creates it again, or once a
user deletes the failed LockRevision. A root whose pull policy is `Always` also
changes when its tag moves. Each failed LockRevision holds back the digest it
moved the tag to, while its base is still active, and planning follows the tag
again once it moves elsewhere.

A LockRevision that rolls forward finishes activating without waiting for
runtimes to become ready or packages to report `Healthy`. A provider keeps
its new runtime even if it never becomes ready. It still stops each old runtime
before it starts the new one. It records anything else it can't finish within
the deadline in `status.failures`, and skips it. When handing over stalls for
the deadline, it hands every runtime left over at once, whatever the
concurrency limit. Committing finishes any handoff an error interrupted. If it
can't start a new runtime it starts the old one again, as it does for a package
whose new revision someone deletes. It becomes active with the reason
`Degraded`, and doesn't hold back any change. Later changes build on it. A user
undoes it by reverting the root, as [Approval and
Rollback](#approval-and-rollback) describes. A `Degraded` LockRevision doesn't
contract its schemas, because its runtimes may not convert what's stored, and
doesn't delete the objects its old revisions installed. Planning and
activating the next LockRevision that changes those packages stage their
schemas from the live ones, so it contracts what the `Degraded` one kept.

Stop-then-start has two exceptions. An external controller that runs package
runtimes, under `--package-runtime=External`, doesn't say when an old
runtime has stopped. The controller starts the new runtime without waiting
and takes the health it reports as given. It doesn't point Services at it,
because Crossplane runs none. And so that it finishes, a LockRevision that
aborts starts the old runtimes if the new ones haven't stopped within the
deadline. One that rolls forward starts a new runtime before its old one has
stopped once the deadline has passed since its handoff started, or once it
gives up on handing over.

A LockRevision's `Active` condition says where it is:

| Reason | Active | Meaning |
|---|---|---|
| `AwaitingApproval` | `False` | It was created `Inactive`, and waits for a user to approve it. |
| `Pending` | `False` | It waits for another LockRevision that's activating, contracting, or ahead of it, or for its base to be active. |
| `Activating` | `False` | It's activating. `status.phase` says which phase it's in, and the condition's message what it waits for. |
| `Aborting` | `False` | It failed, and the controller is restoring the runtimes that ran before it. |
| `RollingForward` | `False` | It failed, and only rolls forward, so the controller is finishing activating it. |
| `Failed` | `False` | It aborted. `status.failures` says why. |
| `Committed` | `True` | It's active. It contracts its schemas in phase `Contract`, if they need it, and the condition's message says if it gave up. |
| `Degraded` | `True` | It's active, but a package it changed failed after it could only roll forward. |
| `Superseded` | `False` | A newer LockRevision committed. |

The controller keeps a finalizer on a LockRevision from when it starts
activating until it's `Failed` or `Superseded`. Deleting an activating
LockRevision aborts it or rolls it forward, and deleting the active one waits
until a newer one supersedes it, so once a LockRevision has committed one stays
active, unless someone removes the finalizer. While a step of activation fails,
the LockRevision's `Synced` condition is `False` with the error.

### Approval and Rollback

A LockRevision waits for approval when a user changes a package whose
`revisionActivationPolicy` is `Manual`, or when it contains a breaking schema
change. That doesn't include moving a dependency's version because another
package needs it, whatever the dependency's policy. Changes that need approval
go into their own LockRevision, planned after the changes that don't, so the
others don't wait. A rollback that needs approval is the exception: all of its
changes wait together. The package manager creates the LockRevision with
`spec.desiredState: Inactive`, and a user approves it by setting
`spec.desiredState: Active`. If a newer change supersedes it before activation,
the new LockRevision keeps the approval as long as its changes that need
approval are the same. The package manager plans the changes again each time it
plans, so a new LockRevision replaces one awaiting approval whenever the plan
changes. That includes when a registry briefly can't serve a package it
changes, which holds the change back until the registry can, and when a
dependency it installs releases a newer version.

A user can approve breaking changes in advance, such as from Git, by annotating
a root with `pkg.crossplane.io/approve-breaking-changes`, set to the version or
digest they approve. The annotation approves breaking changes caused by moving
that root to that version.

Users roll back by reverting the roots, usually by reverting a Git commit. When
every changed root matches how a retained LockRevision that committed
installed it, at the same tag or pinned digest with the same settings, and
that LockRevision installed the other roots as they are now and no others, the
package manager plans a new LockRevision with that LockRevision's packages,
dependencies included, rather than resolving them again. A dependency
the reverted change added keeps running, but no LockRevision locks it. It
doesn't return to an earlier LockRevision if a changed root's pull policy is
`Always`, because its tag may have moved since, or if the earlier LockRevision
installed a package the package manager installed with settings a user has
since edited. It validates the plan as it would any other, comparing each
schema with the one installed now. The new LockRevision records schema changes
and replacements. Rolling back an upgrade that added a field, a version, or an
API removes it, which is a breaking change. The rollback needs approval unless
it returns one root, whose `approve-breaking-changes` annotation names the
version it returns to. Activation keeps the newer fields and versions until
the rollback commits, then contracts them, migrating stored objects to the
older storage version first. An older provider drops fields it doesn't know
from the managed resources it updates. If the package manager can't validate
the plan, for example because the older package needs another Crossplane
version or the registry can't serve it, it plans the changed roots as it
would without the earlier LockRevision, which keeps dependencies at their
newer versions. Deleting a root isn't a rollback.

### Other Package Features

A package with `skipDependencyResolution: true` is a root whose dependencies
the package manager neither installs nor checks, and which the Lock leaves
out, as it does today. A Function without `spec.package` isn't a root, and the
revisions a Composition creates for it aren't part of any LockRevision. With
`packagePullPolicy: Always` the package manager checks a root's tag for a new
digest once per poll interval, plans with the digest it found until it checks
again, and plans a new LockRevision when the tag moves. An edit to such a
package's settings keeps its digest if the package manager can't resolve the
tag. Planning ignores edits to a package with the `crossplane.io/paused`
annotation, doesn't follow its tag, and doesn't hold it back, though a
dependent's change can still move a paused dependency's version. Its `Synced`
condition says it's paused. The revision and runtime controllers leave a
paused revision alone.

Deleting a root removes it from the next LockRevision. A finalizer delays
deleting a provider or configuration until the APIs it defines are empty,
which keeps a provider running until it has deleted the external resources its
managed resources represent. Kubernetes then garbage collects its revisions
and objects as it does today. Dependencies remain installed after the roots
that needed them go away, until a user deletes them. A user who deletes a
dependency another package still needs gets it back once its APIs are empty
and it's gone: the package manager creates it again as the active LockRevision
locks it, and the active one installs it and starts its runtime once no other
LockRevision activates, contracts, or is next. A package that depended on
a root someone deleted keeps its record, and the package manager installs
the dependency again only once that package changes.

A provider's ServiceAccount may use the APIs its own revision defines and
those of the providers it depends on directly, and may read the APIs of the
providers that share a dependency with it. So each member of a provider family
may use all of the family provider's APIs, including its ProviderConfigs. It
may read the other members' resources to resolve references to them. The RBAC
manager reads which provider satisfies each dependency from the active and
activating LockRevisions, rather than granting every member of a provider
family the APIs of every other to write. It also reads from them which APIs
each revision defines, rather than only which CRDs it owns, because activation
makes a new revision the controller of the schemas it changes before the
old runtime hands over. A revision a LockRevision hands over from may use
the APIs of the revision it hands over to, whether or not a LockRevision
locks it, and whatever its org, for as long as that LockRevision is active
or activating. A provider that skips dependency resolution depends on the
locked provider from each repository it declares a dependency on.

Any package can declare a dependency on any provider. As it does for a provider
family today, the RBAC manager only grants a provider access to the APIs of
providers from the same registry and org, so a package can't gain access
to another org's APIs by depending on them. A provider that depends on a
provider from another org, for example one that satisfies the dependency by
API, can't use its APIs. Neither can one whose dependency planning satisfies
with a provider from another registry, though planning matches a dependency's
repository whatever its registry. The RBAC manager says so with a warning event
on the provider's revision. A revision no active or activating LockRevision
locks, for example while the package manager adopts the revisions it finds,
gets its family's APIs as it would without LockRevisions. A revision with a
provider dependency that resolves to no provider those LockRevisions lock,
for example because adoption couldn't fetch its family provider, gets its
family's APIs on top of what its LockRevision grants.

### API Changes

This table lists every API change:

| API | Change |
|---|---|
| Provider, Configuration, and Function | No schema change. `Installed` is `True` once an approved LockRevision installs the package's spec, and `False`, with a reason, while planning holds a change back or the change awaits approval. A paused package's `Synced` condition is `False` with reason `ReconcilePaused`. The `pkg.crossplane.io/installed-by` label and `pkg.crossplane.io/approve-breaking-changes` annotation are new. The package manager records the `spec.package` it set on a package it installed in the `pkg.crossplane.io/installed-package` annotation, to tell when a user edits it. The `pkg.crossplane.io/wait-for-empty-apis` finalizer delays deleting a provider or configuration. |
| ProviderRevision, ConfigurationRevision, and FunctionRevision | No schema change. The package manager creates each revision `Inactive`, and activation sets its `spec.desiredState` after that. A package can have two active revisions during a handoff. `revisionHistoryLimit` doesn't remove revisions a retained LockRevision locks. The `pkg.crossplane.io/digest` annotation records the digest a revision installs. `RuntimeHealthy` has two new reasons: `Standby`, for a runtime that has started and waits to take over, and `Stopped`, for an inactive revision's runtime that has stopped. |
| Lock | No schema change. A mirror of the active LockRevision, in today's format, which the package manager overwrites. Its `Resolved` condition is `False`, with reason `DependencyResolutionFailed`, while planning holds back any change. While a step of the package manager fails, including adoption, a `Synced` condition is `False` with the error; otherwise it has no `Synced` condition, as today. Deprecated. |
| LockRevision | New, `pkg.crossplane.io/v1alpha1`, cluster scoped. See below. Activation adds the `pkg.crossplane.io/activation` finalizer to a LockRevision while it activates and while it's active. |
| Package metadata | No schema change. New provider capability, `SafeHandoff`. |
| Composite resources and Operations | Call the newest active function revision that reports `Healthy`, or the newest active one if none does. |
| Field managers | `pkg.crossplane.io/package-manager` writes packages and the Lock, and creates revisions and LockRevisions. `pkg.crossplane.io/lock-revision` applies the objects packages install, revisions' `spec.desiredState`, and the selectors of provider Services. `pkg.crossplane.io/lock-revision-runtime` applies runtime objects and the runtime's part of revision status, and `pkg.crossplane.io/lock-revision-runtime-strategy` sets the strategy of a provider's Deployment. `pkg.crossplane.io/lock-revision-health` applies the rest of revision status. |
| Feature flags | New alpha flag, `--enable-lock-revisions`, for both core Crossplane and the RBAC manager. New `--package-activation-deadline` flag. The dependency upgrade and downgrade flags and provider deletion protection have no effect with LockRevisions. DeploymentRuntimeConfigs graduate: `--enable-deployment-runtime-configs` is hidden, and Crossplane refuses to start if it's `false`. The RBAC manager's `--provider-clusterrole` flag is hidden and has no effect. |
| Helm chart | The `lockRevisions.enabled` value passes `--enable-lock-revisions` to Crossplane and the RBAC manager, and creates a Role and RoleBinding that let Crossplane list pods in the namespace package runtimes run in. The chart refuses to render if `args` or `rbacManager.args` sets `--enable-lock-revisions`, so the value is the only way to turn LockRevisions on. The RBAC manager's ClusterRole may read LockRevisions. The chart no longer creates the `allowed-provider-permissions` ClusterRole or passes `--provider-clusterrole`, whether or not LockRevisions are on. |

A LockRevision has these fields. Every field of the spec except
`desiredState` is immutable.

| Field | Meaning |
|---|---|
| `spec.revision` | The LockRevision's number. The highest is the newest. The LockRevision is named `lock-<revision>`. |
| `spec.desiredState` | `Active` or `Inactive`. A LockRevision that needs approval is created `Inactive`, and a user approves it by setting `Active`. |
| `spec.origin` | `Adopted` for the LockRevision adoption creates, otherwise `Planned`. An adopted LockRevision's revisions ran before it activated, so activating it has nothing to restore, and applies no objects. |
| `spec.base` | The LockRevision `spec.changes` is relative to. The LockRevision activates only while its base is active. |
| `spec.packages[]` | Each package the control plane runs, at most 1,024: `apiVersion`, `kind`, `name`, `installedBy`, `source`, `version`, `digest`, `revision`, `settings`, `apis`, and `dependencies`. |
| `spec.packages[].settings` | What the package's PackageRevision copies: `packagePullSecrets`, `packagePullPolicy`, `ignoreCrossplaneConstraints`, `skipDependencyResolution`, `commonLabels`, `commonAnnotations`, and `runtimeConfigName`. |
| `spec.packages[].apis` | The names of the CRDs the package's CRDs, MRDs, and XRDs define. |
| `spec.packages[].dependencies[]` | Each dependency as declared (`package`, `apiVersion`, `kind`, or the deprecated `type`, and `constraints`), the package that `satisfiedBy` it, how it `matchedBy` (`Repository` or `API`), and its `constraintCheck`. |
| `spec.changes[]` | The plan: each package's `kind`, `name`, `from`, `to`, `replaces`, `replacedBy`, `schema` summary, up to 16 `schemaChanges` (256 across the LockRevision), `omittedSchemaChanges`, and `needsApproval`. |
| `status.conditions` | `Active`, whose reason says where the LockRevision is, and `Synced`, which is `False` while a step of activation fails. |
| `status.phase` | The furthest phase activation has reached: `Expand`, `HandOff`, `Promote`, `Compose`, `Commit`, `Contract`, or `Done` once it has finished. |
| `status.onFailure` | `Abort` or `RollForward`: what activation does if the LockRevision fails before it commits. |
| `status.progressTime` | When activation last made progress, including migrating a page of stored objects while it contracts. The deadline runs from it. |
| `status.handOffs[]` | For each package the LockRevision changes, the revision it hands over `from`, and when its runtime's handoff started and finished. |
| `status.migration` | Which API's stored objects activation is migrating while it contracts schemas, and where it got to. |
| `status.failures[]` | Each package that failed, if the LockRevision failed or became `Degraded`. A failure the controller can't pin on a package, such as a stalled phase or a deletion, names the LockRevision itself. |

Some of these changes break existing workflows. Users who activate revisions by
hand approve LockRevisions instead, and approve several manual packages that
change together in one step. Dependency upgrades, alpha today, become the
default, and the package manager no longer downgrades dependencies on its own.
Only one LockRevision activates or contracts at a time. A slow activation
delays other changes until it finishes or misses a deadline. One that rolls
forward carries on past deadlines. If old runtimes never stop, handing over
takes about one deadline for every five providers, because each waits out its
own before its new runtime starts.

### Moving From Upbound to Crossplane Contrib

This example shows replacement. A user installed
`xpkg.upbound.io/upbound/provider-aws-s3:v2.9.4` as a Provider named
`provider-aws-s3`. It depends on `xpkg.upbound.io/upbound/provider-family-aws`
at `v2.9.4`, so the package manager installed `upbound-provider-family-aws`.
The user set a `runtimeConfigRef` on the family provider to configure its
credentials. Later the user changes `provider-aws-s3`'s package to
`xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.9.0`.

The new version depends on `crossplane-contrib/provider-family-aws`. No
installed package has that repository, but `upbound-provider-family-aws` defines
the same five CRDs. The package manager installed it, nothing else depends on
its repository, and the new family provider defines every API it defines. The
package manager replaces it, with this plan:

```yaml
spec:
  changes:
  - kind: Provider
    name: provider-aws-s3
    from: xpkg.upbound.io/upbound/provider-aws-s3:v2.9.4
    to: xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.9.0
    schema: Unchanged
  - kind: Provider
    name: crossplane-contrib-provider-family-aws
    to: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
    replaces: upbound-provider-family-aws
    schema: Unchanged
  - kind: Provider
    name: upbound-provider-family-aws
    from: xpkg.upbound.io/upbound/provider-family-aws:v2.9.4
    replacedBy: crossplane-contrib-provider-family-aws
```

The new family provider inherits the `runtimeConfigRef`. Activation moves
control of the five family CRDs to it and hands both runtimes over, stopping
each old Deployment before starting the new one, since neither revision declares
`SafeHandoff`. The package manager deletes `upbound-provider-family-aws` once
the LockRevision commits.

### Migration

The `--enable-lock-revisions` flag enables this design while it's alpha. When
a user turns it on, adoption creates the first LockRevision from the active
PackageRevisions. If no package runs, there's nothing to adopt, and the
first LockRevision is the first one planning creates. Each package keeps the
revision it runs, pinned to the digest its runtime's pods run. The existing
controllers record no digest, and a tag may have moved since they pulled it. A
configuration, or a runtime whose pods don't say, pins the digest its tag
resolves to. Pods don't say if they disagree, if their runtime container runs
another image than the revision's package, as a DeploymentRuntimeConfig may say
it does, or if the kubelet reports an image ID that isn't a registry digest.
The image ID's form is up to the container runtime. One that reports a
platform's manifest digest rather than the index's would pin that manifest,
which nodes of another architecture can't run.

Adoption labels a package as installed by the package manager if its name
matches the name the package manager would derive for it, and another active
package depends on it. Users can remove the label from any package it gets
wrong. Where the cluster already has two copies of a provider, adoption locks
the copy that controls the CRDs, and the other copy reports a conflict.
Adoption links each dependency to the locked package that satisfies it,
as planning would: the package from the dependency's repository, if its
version meets the constraint, or, if there's none and the dependency isn't
a function, one that defines every API the dependency does. It leaves a
dependency unresolved if nothing locked satisfies it, or if it can't fetch
the dependency to learn its APIs, and planning resolves it once the package
that declares it changes.

Activating the LockRevision adoption creates applies no schemas or other
objects, so a tag that moved can't change them. Until a root changes, the
package manager leaves packages as they are, though each runtime restarts once
to run its pinned digest. Each time Crossplane starts with the flag on, the
package manager also locks any revision the existing controllers activated
while the flag was off. It doesn't plan until it has locked what the control
plane runs. While it can't, for example because the registry is down, the
Lock's `Synced` condition says why. The exceptions are a package whose running
version the registry no longer serves, which no retry would fetch, and a
package whose reference or dependencies aren't valid. Its revision keeps
running, unlocked. If it's a root, planning installs it as if it were new. Any
other error, including package contents it can't read, blocks planning until
it clears.

Turning the flag off returns control to the existing controllers, which find
the Lock they expect. Their revision names differ, so they replace each revision
with one that runs the same package, and each runtime restarts once. A provider
Deployment the existing controllers keep, such as an adopted revision's,
stays recreated when it rolls out. Crossplane removes the deletion finalizer
from every package, and the activation finalizer from every LockRevision,
when it starts with the flag off. It also deletes each LockRevision that's
activating or hasn't started, marks those that were activating failed in
case another finalizer keeps them, and stops contracting schemas, because
the existing controllers will change the packages those LockRevisions were
planned against. Turning the flag on again adopts what they ran, unless no
LockRevision ever became active. A user who approved a LockRevision that
hadn't started approves its replacement again.

### Known Limitations

The package manager this design describes doesn't yet handle these:

* The `crossplane` CLI finds a package's dependencies in the Lock by exact
  registry and repository. It doesn't find a dependency matched by API, or one
  installed from another registry.
* Planning keeps its hold backoff and the digests followed tags resolve to in
  memory. A restarted Crossplane retries held back changes at once, and
  resolves followed tags again.
* A `Degraded` LockRevision keeps the fields, versions, and objects its changes
  removed. A package that never changes again keeps them. It keeps the APIs
  its changes removed even if the package changes again.
* A healthy runtime keeps reporting healthy through errors reconciling it,
  with only a warning event. If someone deletes its Deployment and the
  controller can't create it again, it and its package report healthy with
  nothing running.
* With `--package-runtime=External`, old and new runtimes can run at once.
* Adoption pins a configuration, or a runtime whose pods don't say which digest
  they run, to the digest its tag resolves to, which may not be what installed
  its schemas. Planning compares the next upgrade's schemas with that digest's
  rather than the live ones, so it may miss a breaking change.
* A package the package manager creates for a LockRevision that never
  activates, such as one awaiting approval that a newer plan replaces, stays
  until a dependency takes it over or a user deletes it.
* Planning doesn't check a LockRevision's total size, and adoption checks no
  limits. A LockRevision the API server refuses stops every LockRevision being
  created, and only the Lock says why.

## Future Improvements

The package manager could resolve dependencies when someone builds a package
rather than when a control plane installs it. `crossplane project build` could
write the resolved, digest-pinned dependency set into a Configuration package,
the way `Chart.lock` pins a Helm chart's dependencies. CI could validate a
control plane's whole package set against a scratch cluster before merge, and
two control planes would install the same versions.

Once schemas move independently of controllers, two revisions of a provider
could each reconcile a subset of managed resources at once. This would let users
canary a provider upgrade.

## Alternatives Considered

### Improve the Existing Controllers

Many bugs in the package manager have local fixes. The Lock controller could
report "already exists" as a conflict, and match dependencies against installed
packages by repository rather than against the Lock by full source. It could try
every missing dependency rather than only the first. The package controller
could keep the old revision active until the new one is ready.

These fixes don't add a plan, a way to roll back, or a point where the package
manager can validate a change before making it. Each controller would still see
one package, so an upgrade that spans a configuration and its providers would
still happen piecemeal. I'd make some of these fixes now, since they help users
before this design is ready, but they don't replace it.

### Transactions

Each package change could create a Transaction. The Transaction would take
exclusive access to the Lock, then resolve and validate the change before
applying it. This gives the package manager a plan and up-front validation.

A Transaction describes a change to the installed set, where a LockRevision
describes the whole set. Comparing two LockRevisions shows what changed, and
reusing an earlier one is a rollback. To undo a Transaction the package manager
must record everything it replaced. Transactions also apply package changes one
at a time, where a LockRevision plans every change that arrives together.

### No Dependency Resolution in the Cluster

The package manager could check dependencies without installing them, as OLM v1
does. A Configuration would wait until a user installs the providers it needs.

Every AWS service provider depends on the AWS family provider, and many users
rely on the package manager to install it. Removing dependency installation
would break their control planes. The failures that motivate this design come
from how the package manager resolves dependencies, not from resolving them at
all.

### Dependencies on APIs Alone

Package metadata could declare the APIs a package requires, and the package
manager could satisfy each requirement with whichever package defines the API.
A package reference would only say what to install when nothing does.

API versions change less often than the packages that serve them. An Upjet
provider adds fields to a `v1beta1` API across many releases, so a configuration
that uses a new field needs a minimum provider version, which an API requirement
can't express. It would also need new package metadata that every author adopts.
Matching by repository first keeps version constraints for the common case, and
matching by API catches the mirrors and forks that cause duplicates.

### Minimal Version Selection

Go modules select the highest of the minimum versions that dependents require.
The result depends only on the declared constraints, never on which versions
exist when the package manager resolves them.

Crossplane packages write loose constraints. `provider-aws-s3` depends on
`provider-family-aws` at `>= 0.0.0`, so minimal version selection would install
v1.20.1, the oldest family provider on `xpkg.crossplane.io`. Installing the
newest matching version, then keeping it until a constraint requires a change,
fits how packages declare dependencies today.

### Blue/Green Control Planes

Users could upgrade by creating a new control plane with the new package set and
migrating their resources to it, never upgrading in place. A failed upgrade
would leave the old control plane untouched.

A control plane holds state that neither its packages nor a user's GitOps
repository can recreate, such as external names the cloud provider assigned and
secrets generated once at creation. Moving it safely means stopping the old
control plane writing to external systems while the new one takes over.
Crossplane can pause or observe one managed resource at a time, but has no way
to put a whole provider in a read-only standby. I think blue/green belongs
alongside in-place upgrades, for changes that aren't safe to make in place,
rather than instead of them. A provider standby mode would be the first step.

[olm-design]: https://operator-framework.github.io/operator-controller/project/olmv1_design_decisions/
[olm-v0]: https://olm.operatorframework.io/docs/troubleshooting/subscription/
[olm-cos]: https://operator-framework.github.io/operator-controller/draft/concepts/clusterobjectsets/
[NixOS]: https://nixos.org/manual/nixos/stable/
[gw-crds]: https://gateway-api.sigs.k8s.io/guides/crd-management/
[crdify]: https://github.com/kubernetes-sigs/crdify
