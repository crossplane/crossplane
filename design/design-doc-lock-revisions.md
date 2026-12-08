# Lock Revisions

* Owner: Nic Cope (@negz)
* Reviewers: Crossplane Maintainers
* Status: Draft

## Summary

Crossplane's package manager changes a control plane one package at a time.
When you upgrade a provider it stops the running version before it knows
whether the new version can install, and nothing restores the old version if
the new one can't. A dependency the package manager can't install holds up
every other package waiting for a dependency. A provider installed under
another name, or from another registry, can end up installed twice, with one
copy unable to take control of the CRDs it needs.

I propose the package manager compute the complete set of packages a control
plane should run, pinned to digests, and validate the whole set before changing
anything. Planning holds back a change that fails to plan, and lets the rest
proceed. The package manager records each set as an immutable LockRevision,
then activates it in phases, updating schemas before the controllers that serve
them. It identifies a package by its repository rather than its name or
registry, so it installs each provider once. If a new controller never becomes
ready, the package manager restores the old one and holds back the change,
unless the LockRevision added a field to an existing schema, which an old
controller would erase. Most provider upgrades add fields, so a failed provider
upgrade usually finishes anyway, and the package manager marks the LockRevision
`Degraded`.

Users keep installing Providers, Configurations, and Functions the way they do
today. The package manager gains one type, LockRevision, and the existing Lock
becomes a mirror of the active LockRevision.

```console
$ kubectl get lockrevisions
NAME     REVISION   ACTIVE   STATE        AGE
lock-7   7          False    Superseded   3d
lock-8   8          True     Committed    2m
```

LockRevision 8 upgraded a Configuration and the provider it depends on in one
step. LockRevision 7 contains the set from before the upgrade. Reverting the
Configuration, with no other root changed since, plans LockRevision 9 with
LockRevision 7's packages, provider included.

## Background

### The Package Manager Today

A user installs a package by creating a Provider, Configuration, or Function.
The package manager's controllers then cooperate through the API server:

* The package controller resolves the package's tag to a digest and creates a
  PackageRevision for it. It marks the new revision active and every other
  revision of the package inactive.
* The revision controller fetches the package again, resolving its tag itself,
  and appends the revision to the Lock, one cluster-scoped object listing every
  active revision and the dependencies it declares. Once the revision's
  dependencies are in the Lock, it installs the package's CRDs, XRDs, and
  Compositions and takes control of them.
* The runtime controller runs a Deployment for each active provider or function
  revision once the revision has installed its objects, and deletes the
  Deployment of each inactive one. The Deployment pulls the package's image by
  tag.
* The Lock controller builds a dependency graph from the Lock. When a dependency
  is missing it creates a package for it, named after its OCI repository. A
  dependency on `xpkg.crossplane.io/crossplane-contrib/provider-family-aws`
  becomes a Provider named `crossplane-contrib-provider-family-aws`. It creates
  one missing dependency per reconcile, at the newest version that satisfies
  the dependency's constraint.

The Lock is the only record of the whole control plane. It lists each package's
source, version, and dependencies.

### How It Got Here

The package manager's design dates from [Packages v2][packages-v2], in 2020.
Back then the typical case was a Configuration that installs a few providers.
That design resolved dependencies by installing the latest version within a
constraint, and anticipated "that most Crossplane packages will likely have one
or very few levels of dependencies". A controller per package, coordinating
through a shared Lock, suits that case well.

Control planes now depend on it far more. [Provider
families][smaller-providers] split each of the largest providers into a
provider per service, and every one of those depends on its family provider.
Dependency resolution went from something a Configuration occasionally needed
to something almost every provider install goes through. An upgrade now spans a
family provider, the service providers in it, and the Configurations that use
them, often changed together in one Git commit. Packages also move. Users pull
from mirrors and private registries, and move between Upbound's and Crossplane
Contrib's builds of the same providers, which define the same CRDs from
different repositories.

### What Goes Wrong

Upgrades break before they make. The package controller deactivates the old
revision in the same reconcile that creates the new one, and the runtime
controller deletes the old revision's Deployment. The new revision only starts
once it finds its dependencies in the Lock and installs its objects. If a
provider's new version needs a newer dependency, nothing reconciles its managed
resources until that dependency catches up. Without an alpha feature flag, that
means until a user upgrades it.

Every package waiting on a dependency shares one failure domain. The Lock
controller reconciles one object, the Lock, and acts on the first missing
dependency it finds. A dependency that fails to download blocks every other
missing dependency in the cluster. An error building the graph, such as a
dependency cycle, stops resolution for every package.

Package identity depends on names and timing. The Lock controller looks for a
dependency in the Lock by its full source, registry included. A revision leaves
the Lock while it's inactive, as it is during its own upgrade. If the Lock
controller runs in that window, it creates the dependency under its derived
name and treats "already exists" as success. When a user installed that
provider under another name, the cluster ends up with a second copy. Whichever
copy takes control of the provider's CRDs first runs. The other can't take
control of them, and stays unhealthy.

Matching by exact source also breaks when packages move. A package installed
from a mirror doesn't satisfy a dependency on the original registry, unless an
ImageConfig rewrites the original registry to the mirror. Moving from Upbound's
provider packages to Crossplane Contrib's installs a second family provider,
which can't take control of the CRDs until a user deactivates and deletes the
old one by hand.

The Lock doesn't record who installed a package: a user, or the package manager
as a dependency. With automatic dependency upgrades on, the package manager can
upgrade a provider a user deliberately pinned.

Tags move underneath it. The package controller and the revision controller
each resolve a package's tag to a digest, and the runtime's Deployment pulls the
tag. If the tag moves while a package installs, a revision named for one digest
installs another. If it moves later, a pod that restarts on another node can run
a different package from the one the revision installed.

The package manager neither plans a change nor records enough to undo one. Each
revision dry-runs its own objects before it installs them, but a user can't
preview what a package change will do. An upgrade that removes a field or
changes a storage version installs without warning, and conflicts surface after
some packages have already changed. Because the Lock omits settings such as pull
secrets and which runtime configuration a package uses, it can't restore a
previous state either.

Most of these share a cause. The package and revision controllers each handle
one package, and the Lock controller handles one missing dependency at a time.
The Lock, the only view of the whole set, lists what's installed without
planning or recording changes to it. A change that spans a Configuration and
its providers happens piecemeal, as each controller reacts to the last.

### Replacing a Running Provider

The obvious fix for broken upgrades is to keep the old version running until the
new one is ready, as a Deployment rollout does. Providers make that harder.

A provider's old and new versions can't both reconcile the same managed
resources, because both would write to the same external resources. One has to
stop before the other starts, or the two need a way to hand over.

They also disagree about schemas. A controller reads an object into the types
compiled into it, and writes those types back when it updates the object. An
older controller's types lack the fields a newer version added, and it drops
them. Installing the new schema while the old provider runs lets the old
provider erase the new fields from every managed resource it updates. Yet if
the new provider starts first, the API server prunes any field it writes that
the old schema doesn't define. Upjet providers add fields to existing APIs in
most releases, so this is the common case.

### What We've Tried

Several of these problems have had a fix in the controller where they showed up.
Behind alpha feature flags, the Lock controller can upgrade a dependency when a
dependent needs a newer version, and [downgrade][downgrades] one when a
dependent needs an older version. With upgrades on, it also ignores outdated
entries that used to block upgrades of shared dependencies. ImageConfigs can
rewrite a package's registry, so a package pulled from a mirror keeps its
identity. Maintainers have fixed the handover of control between a package's
revisions several times. Each fix helps, but none gives any controller a view of
the whole change.

In 2025 I prototyped a package manager built around transactions. Each package
change created a Transaction, which took exclusive access to the Lock, resolved
and validated the change, then installed it. It taught me three things:

* Undoing a change needs a record of everything it replaced, which the Lock
  isn't. The prototype couldn't roll back, and relied on validating each change
  before it installed anything.
* Changes that arrive together need planning together. If two Configurations
  each require exactly v2.2.0 of a provider, neither can move to a version that
  requires exactly v2.3.0 on its own, because whichever moves first conflicts
  with the other.
* Validation has to cover everything activation does. The prototype checked
  dependencies and schemas before it started, but still failed partway through
  installing, because another revision already controlled one of the CRDs.

### Prior Art

The [Operator Lifecycle Manager (OLM)][olm-design] removed in-cluster dependency
resolution in its second version. Among its reasons were confusing choices
among competing dependencies, and dependencies that were never uninstalled. OLM
v0 resolved the subscriptions in a namespace [as one set][olm-v0], so one
unresolvable subscription failed them all. OLM v1's [experimental
runtime][olm-cos] applies each version as an immutable revision in phases, and
keeps the old revision active until the new one finishes rolling out. This
design keeps dependency resolution in the cluster, but holds back a root that
fails rather than failing them all, and activates in phases as OLM v1 does.

[NixOS] builds each system configuration as an immutable whole, called a
generation, that the system can return to. A LockRevision is a generation of
the packages a control plane runs. This design also takes from Kubernetes
Deployments the reuse of an existing ReplicaSet when a rollout returns to an
earlier pod template. It changes schemas in the [expand and
contract][parallel-change] pattern familiar from database migrations, adding
what the new version needs before moving over to it, and removing what only the
old version needed afterwards.

## Goals

* Change nothing until the whole change validates.
* Keep a running controller in place until its replacement starts, for
  providers that support handing over.
* Let users preview and approve a change.
* Hold back a change that fails to plan, without holding up unrelated changes.
* Restore the old controllers when a failed activation can do so safely, and
  otherwise finish the activation and report it as degraded.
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
    from: xpkg.example.org/acme/platform-storage:v1.0.0
    to: xpkg.example.org/acme/platform-storage:v1.1.0
    schema: Compatible
  - kind: Provider
    name: crossplane-contrib-provider-aws-s3
    from: xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.8.1
    to: xpkg.crossplane.io/crossplane-contrib/provider-aws-s3:v2.9.0
    schema: Unchanged
status:
  conditions:
  - type: Active
    status: "True"
    reason: Committed
```

Each entry under `spec.packages` records who installed the package, the digest
and settings the package manager pinned it to, the APIs it defines, and the
PackageRevision that installs it. Each dependency records which package
satisfies it, and how it matched. `spec.changes` is the plan. It lists what this
LockRevision changes relative to `spec.base`, including changes to CRD, MRD, and
XRD schemas. The base is the LockRevision that was active when the package
manager planned this one, or for a LockRevision awaiting approval, the one
planned to activate before it.

The package manager writes the spec when it creates a LockRevision, and only
`spec.desiredState` changes afterwards. A LockRevision activates only while its
base is active. That way a plan only ever applies to the packages the package
manager planned it against. A LockRevision lists a bounded number of schema
changes for each package and counts the rest, so it grows with the control
plane rather than with the change. One that records every AWS, Azure, and GCP
Upjet family provider, about 330 providers defining 5,000 APIs, is about
560 KB, within etcd's default 1.5 MiB request limit.

A LockRevision locks one PackageRevision for each package. The package manager
creates each PackageRevision, and each package it installs, from the digest and
settings the LockRevision pins. It doesn't pin the
DeploymentRuntimeConfigs, ImageConfigs, or Secrets those settings refer to, so
returning to a LockRevision doesn't undo an edit to one of them. A
PackageRevision's name hashes the package's name, digest, and settings, so a
package that returns to an earlier digest and settings returns to the same
revision. The package manager keeps the ten most recent LockRevisions, plus any
it still needs, and never deletes a PackageRevision while one it keeps locks it.

### Package Identity

I propose the package manager identify a package by its repository path without
its registry. `xpkg.crossplane.io/crossplane-contrib/provider-family-aws` and
`xpkg.upbound.io/crossplane-contrib/provider-family-aws` are the same package.
Identity ignores the name of the Provider or Configuration object.

A package also defines APIs: the CRDs and MRDs a provider installs, or the XRDs
a configuration installs. Crossplane lets only one package control each of these
objects, so only one installed package can serve any API. To learn which APIs a
dependency defines, the package manager fetches the version it would install,
which it must do anyway.

Dependencies on providers and configurations resolve by the first row that
applies:

| Installed | Result |
|---|---|
| A package with the dependency's repository | It satisfies the dependency if its version meets the constraint. If the package manager installed it, the package manager upgrades it when needed. |
| A package the package manager installed, from another repository, that nothing else depends on, and whose APIs the dependency all defines | The dependency replaces it. |
| A package from another repository that defines every API the dependency defines | It satisfies the dependency, whatever its version. |
| A package from another repository that defines some of the APIs the dependency defines | Conflict. |
| More than one package with the dependency's repository | Conflict. |
| Two user-installed packages that define the same API | Conflict. |
| None of these | The package manager installs the dependency. |

The Upbound and Crossplane Contrib family providers come from different
repositories, but both define the same five CRDs: ProviderConfigs and
ProviderConfigUsages in both the cluster scoped and namespaced API groups, and a
ClusterProviderConfig. A user-installed copy of either satisfies a dependency
on the other. A package
matched by API has its own version history, so the package manager can't check
the dependency's version constraint against it. Matching by API, or across
registries, keeps one copy of each provider, but [Provider
Permissions](#provider-permissions) only lets a provider use the APIs of
providers from its own registry and org.

Replacement moves control of the replaced package's CRDs to the dependency in
one LockRevision, and the CRDs and the objects stored in them stay in place. The
replacement inherits the replaced package's settings, such as its
`runtimeConfigRef` and pull secrets.

When the package manager installs a provider or configuration whose derived name
belongs to a package from another repository, it adds a short hash to the name.
Functions define no APIs, and Compositions refer to them by name, so only a
Function with the dependency's repository and derived name satisfies a
dependency on a function. Another repository's Function with that name is a
conflict. Compositions that refer to a function by OCI reference don't need a
dependency on it.

Packages the package manager installs have the label
`pkg.crossplane.io/installed-by: PackageManager`, and each LockRevision records
it. When it upgrades one of these packages it keeps the package's registry, so a
dependency can't redirect a shared provider to another registry. Editing such a
package's `spec.package` makes it user-installed, and the package manager
removes the label.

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
    to: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.10.0
    replaces: upbound-provider-family-aws
    schema: Unchanged
  - kind: Provider
    name: upbound-provider-family-aws
    from: xpkg.upbound.io/upbound/provider-family-aws:v2.9.4
    replacedBy: crossplane-contrib-provider-family-aws
```

The new family provider inherits the `runtimeConfigRef`. Activation moves
control of the five family CRDs to it and hands both runtimes over. The package
manager deletes `upbound-provider-family-aws` once the LockRevision commits.

### Choosing Versions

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
* Only the pinned digest satisfies a dependency pinned to a digest. Moving an
  installed dependency to a digest a dependent pins is a conflict, because a
  digest doesn't say whether it's a downgrade.
* A root installed as `repo:tag@digest` uses its tag for version constraints. A
  package installed by digest alone satisfies any version constraint, as a
  package matched by API does. A tag that isn't a semantic version satisfies
  none.
* If dependents' constraints move a dependency back to a version it already
  left, that's a conflict.

### Planning a Change

The package manager plans each changed root before it creates a LockRevision. A
root changes when its `spec.package` or settings differ from what the active
LockRevision records. A package the package manager installed changes when a
user edits its settings. Planning reads unchanged packages from the active
LockRevision, and doesn't fetch, check, or resolve them again until they change.
One broken installed package only holds back changes that need it to change.
To plan a root the package manager resolves the root's dependencies against the
other roots, then:

1. Fetches every new or changed package, applying ImageConfigs and verifying
   signatures.
2. Checks each fetched package's Crossplane version constraint.
3. Dry-runs a server-side apply of every object the fetched packages install,
   including the CRDs that MRDs and XRDs generate, at each stage activation
   will apply them. This catches anything the API server would reject, such as
   an invalid CEL validation rule.
4. Compares each changed CRD, MRD, and XRD schema with the installed one, using
   checks like those [crdify] runs. Planning compares a package that replaces
   another with the package it replaces.

Planning treats these schema changes as breaking:

* Removing a field, including from a map's values, or no longer preserving
  unknown fields.
* Changing a field's type, including turning an object into a map.
* Removing a version.
* Removing an API, unless another package in the plan now defines it.
* Changing the storage version.

Other changes, such as new fields or tightened validation, appear in the plan
without blocking it.

The package manager first tries to plan every changed root together. When that
fails it adds changed roots to the plan one at a time, in name order, holding
back any that fail to plan alongside those already in it. It then tries the
held back roots again until no more fit. Planning leaves each held back root at
its previous version, or doesn't install it if it's new, and lets every other
root proceed. It retries held back roots with backoff. While a LockRevision
activates, planning waits, so it always plans against the active one.

A package's `Installed` condition is `False` while planning holds its change
back, with reason `Conflict` or `ActivationFailed`, or while the change awaits
approval, with reason `AwaitingApproval`. The message says why. As today, a
package is unpacking while its change fails to fetch, and a new package is
unpacking until planning reaches it. Otherwise `Installed` is `True`, including
while the earlier version runs and the change waits for planning. `Healthy`
describes the revision that's running.

If the user had installed `provider-aws-s3` themselves at v2.8.1, planning
would hold back the Configuration's upgrade:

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
validates its package and reports its health.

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

Activation runs in phases, and each phase waits for the one before it:

1. **Expand.** The controller adds the fields each changed CRD, MRD, and XRD
   gains to its existing versions, and creates the APIs that are new. The new
   revision controls each from then on.
2. **Hand off.** The controller replaces the old revision's runtime with the
   new revision's for each changed provider and function, a few at a time. A
   runtime is ready once it has reported `RuntimeHealthy` for a minute.
3. **Promote.** The controller applies each new schema in full, including its
   new versions, validation, and storage version, but keeps the fields and
   versions the new schema removes.
4. **Compose.** The controller applies the Compositions and other objects of
   new and upgraded packages.
5. **Commit.** Once every package the LockRevision changes reports `Healthy`,
   the controller deactivates the old revisions. It deletes the packages the
   LockRevision replaced, and anything other than a schema that an old revision
   installed and its new revision doesn't. The LockRevision then supersedes the
   previous one. A failing package the LockRevision didn't change doesn't block
   the commit.
6. **Contract.** The controller migrates stored objects to the storage version
   of their API, then removes the fields and versions the new schema doesn't
   define. It deletes a schema that defines only APIs the plan removed if it
   doesn't store any objects, and otherwise leaves it to the package's new
   revision. The next LockRevision waits until Contract finishes.

Between Expand and the handoff, an old runtime drops the new fields from objects
it updates, as [Replacing a Running Provider](#replacing-a-running-provider)
describes. Hand off follows Expand straight away, so that window lasts only as
long as the handoff. The controller stages each schema from the one the API
server serves, so it doesn't need the old package. Only one LockRevision
activates or contracts at a time. A slow activation, or a Contract that
migrates many objects, delays later changes until it finishes.

Each runtime Deployment runs the digest the LockRevision pins, at the location
an ImageConfig rewrites it to, so a pod that restarts after a tag moves runs the
same package. A DeploymentRuntimeConfig that sets the runtime's image overrides
this.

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
Reconciliation pauses until the new pod starts.

With `--package-runtime=External`, an external controller runs provider and
function runtimes. It doesn't report when an old runtime has stopped. The
LockRevision controller starts the new runtime without waiting, and takes the
health the new revision reports as given.

Each function revision has its own Deployment and Service. The controller starts
the new revision's Deployment, and composite resources and Operations call the
newest active function revision that reports `Healthy`, or the newest active
one if none does. The old revision stops after the LockRevision commits.

A restarted Crossplane resumes activating where it left off.

### When Activation Fails

When activation fails, the package manager either aborts, restoring the
runtimes that ran before, or rolls forward, finishing the LockRevision with the
runtimes it has. Aborting puts the old runtimes back indefinitely, so it's only
safe while they can serve the schemas as they stand. Once Expand adds a field
to an existing API, a restored old runtime erases that field's value from every
object it updates. Once Promote applies new validation and storage versions, an
old runtime may not be able to write the object at all. A provider that rolls
forward and never becomes ready stops reconciling, and its package says so. A
user can then move it to a version that works. Reverting it removes the new
fields too, but as a breaking change the user approves, whereas aborting would
erase their values without asking. I'd rather leave a provider visibly broken
than lose data silently.

So a LockRevision can abort until Expand adds a field to an existing API or
activation reaches Promote, whichever happens first. `status.onFailure` records
whether it still can. Some LockRevisions roll forward from the start. One that
adoption created has nothing to restore, as [Migration](#migration) describes.
When a LockRevision waited for approval of a breaking schema change, the user
approved it knowing the old runtimes may not handle the new schemas.
And one that hands over from a revision activation can't run again as it was,
such as one that ran a tag rather than a pinned digest, has nothing safe to
restore.

Activation fails when a changed runtime isn't ready within ten minutes of its
handoff starting, or when it doesn't progress for ten minutes. It also fails
when someone deletes the LockRevision or a root it changes, or when a package or
revision it changes ceases to exist. The `--package-activation-deadline` flag
sets the ten minutes.

To abort, the controller stops each new runtime it started and waits for it to
stop, then starts the old runtime again and gives the old revision back control
of its schemas. Schemas stay as they are. The LockRevision is then `Failed`, and
`status.failures` names the packages that failed. Planning holds back the
changes that introduced them, or every change in the LockRevision if the failure
isn't one package's, and plans the rest again. It retries a held back change
once its package changes, or once a user deletes the failed LockRevision.

To roll forward, the controller finishes activating without waiting for
runtimes to become ready or packages to report `Healthy`. It still stops each
old runtime before it starts the new one, and keeps the new runtime even if it
never becomes ready. The LockRevision becomes active with the reason
`Degraded`, and `status.failures` names what failed. Planning holds back no
change, and later changes build on it. A `Degraded` LockRevision doesn't
contract its schemas, because its runtimes may not convert what's stored. The
next LockRevision that changes those packages contracts the fields and versions
it kept.

A LockRevision's `Active` condition says where it is:

| Reason | Active | Meaning |
|---|---|---|
| `AwaitingApproval` | `False` | It waits for a user to approve it. |
| `Pending` | `False` | It waits for another LockRevision, or for its base to be active. |
| `Activating` | `False` | It's activating. `status.phase` says which phase it's in. |
| `Aborting` | `False` | It failed, and the controller is restoring the runtimes that ran before it. |
| `RollingForward` | `False` | It failed once it could no longer abort, and the controller is finishing activating it. |
| `Failed` | `False` | It aborted. `status.failures` says why. |
| `Committed` | `True` | It's active. |
| `Degraded` | `True` | It's active, but a package it changed failed once it could no longer abort. |
| `Superseded` | `False` | A newer LockRevision committed. |

Deleting an activating LockRevision aborts it or rolls it forward. Deleting the
active one waits until a newer one supersedes it, so once a LockRevision has
committed, one always stays active.

### Approval and Rollback

A LockRevision waits for approval when a user changes a package whose
`revisionActivationPolicy` is `Manual`, or when it contains a breaking schema
change. Moving a dependency's version because another package needs it doesn't
need approval, whatever the dependency's policy. Changes that need approval go
into their own LockRevision, planned after the changes that don't, so the others
don't wait. The package manager creates it with `spec.desiredState: Inactive`,
and a user approves it by setting `spec.desiredState: Active`. Planning already
creates the packages and inactive revisions it would install, so they're
visible while it waits. When the plan changes before activation, such as when a
dependency releases a newer version, a new LockRevision replaces the one
awaiting approval. The replacement keeps the approval as long as its changes
that need approval are the same.

A user can approve breaking changes in advance, such as from Git, by annotating
a root with `pkg.crossplane.io/approve-breaking-changes`, set to the version or
digest they approve. The annotation approves breaking changes caused by moving
that root to that version.

Users roll back by reverting the roots, usually by reverting a Git commit. When
every root matches how a retained LockRevision that committed installed it, at
the same tag or digest with the same settings, the package manager plans a new
LockRevision with that LockRevision's packages, dependencies included. It
validates the plan as it would any other, comparing each schema with the one
installed now.

Rolling back an upgrade that added a field, a version, or an API removes it,
which is a breaking change. All of the rollback's changes then wait for approval
together, unless it returns one root whose `approve-breaking-changes`
annotation names the version it returns to. Activation keeps the newer fields
and versions until the rollback commits, then contracts them, migrating stored
objects to the older storage version first.

The package manager doesn't return to an earlier LockRevision if a reverted
root's pull policy is `Always`, because its tag may have moved. Nor does it if a
user has since edited the settings of a package the package manager installed,
or if the earlier packages no longer validate, such as when the registry no
longer serves them. It plans the reverted roots as new changes instead, keeping
dependencies at their newer versions. A dependency the reverted change added
keeps running, but no LockRevision locks it.

### Deleting Packages

Deleting a root removes it from the next LockRevision. A finalizer delays
deleting a provider or configuration until the APIs it defines are empty, which
keeps a provider running until it has deleted the external resources its
managed resources represent. Kubernetes then garbage collects its revisions and
objects as it does today. Dependencies stay installed after the roots that
needed them go away, until a user deletes them. A dependency a user deletes
while another package still needs it comes back, once its APIs are empty and
it's gone.

### Other Package Features

A package with `skipDependencyResolution: true` is a root whose dependencies the
package manager neither installs nor checks, and which the Lock leaves out, as
it does today. A Function without `spec.package` isn't a root, and the revisions
a Composition creates for it aren't part of any LockRevision.

With `packagePullPolicy: Always`, the package manager checks a root's tag for a
new digest once per poll interval, and plans a new LockRevision when the tag
moves. A failed LockRevision holds back the digest it moved the tag to, until
the tag moves again.

Planning ignores edits to a package with the `crossplane.io/paused` annotation,
and doesn't follow its tag. A dependent's change can still move a paused
dependency's version. The revision and runtime controllers leave a paused
revision alone.

### Provider Permissions

Today the RBAC manager lets every member of a provider family use the APIs of
every other, so that each can use the ProviderConfigs its family provider
defines. Any package can claim membership of a family with a label, so the RBAC
manager only trusts members from the same registry and org. LockRevisions
record which provider satisfies each of a provider's dependencies, so the RBAC
manager can grant access from those instead. It has to change anyway, because
activation makes a new revision control the schemas it changes before the old
runtime hands over, so access can't follow schema ownership alone.

A provider's ServiceAccount may use the APIs its own revision defines and those
of the providers it depends on directly. It may read the APIs of the providers
that share a dependency with it, to resolve references to their resources. The
RBAC manager reads which provider satisfies each dependency, and which APIs each
revision defines, from the active and activating LockRevisions. While a revision
waits to hand over, it may still use the APIs its successor now controls.

As it does for families today, the RBAC manager only grants a provider access to
the APIs of providers from the same registry and org. A package can't gain
access to another org's APIs by depending on them. A warning event on the
provider's revision says when the RBAC manager withholds access to a dependency
this way. A revision no LockRevision locks, or whose provider dependency
doesn't resolve, also gets its family's access, as it would today.

### API Changes

This table lists the API changes:

| API | Change |
|---|---|
| LockRevision | New, `pkg.crossplane.io/v1alpha1`, cluster scoped. |
| Provider, Configuration, and Function | New `Installed` reasons: `Conflict`, `ActivationFailed`, and `AwaitingApproval`. New `pkg.crossplane.io/installed-by` label, `pkg.crossplane.io/approve-breaking-changes` annotation, and `pkg.crossplane.io/wait-for-empty-apis` finalizer. |
| ProviderRevision, ConfigurationRevision, and FunctionRevision | Created `Inactive`, and activated by the LockRevision controller. A package can have two active revisions during a handoff. New `RuntimeHealthy` reasons: `Standby`, for a runtime that has started and waits to take over, and `Stopped`. |
| Lock | A mirror of the active LockRevision, in today's format. Deprecated. |
| Package metadata | New provider capability, `SafeHandoff`. |
| Feature flags | New alpha flag, `--enable-lock-revisions`, for core Crossplane and the RBAC manager. New `--package-activation-deadline` flag. |

### Migration

The `--enable-lock-revisions` flag enables this design while it's alpha.
Turning it on creates the first LockRevision from the active PackageRevisions,
with `spec.origin: Adopted`, in a step I call adoption. Adoption pins each
package to the digest its runtime's pods run. When no pods say which digest
they run, as for a configuration, it pins the digest the tag resolves to now,
which may not be the one that installed the package's schemas. Activation
leaves an adopted package's schemas and other objects as they are, though each
runtime restarts once to run its pinned digest. Everything else stays as it is
until a root changes.

Adoption labels a package as installed by the package manager if its name is
the one the package manager would derive for it, and another active package
depends on it. Users can remove the label where it's wrong. Where the cluster
already has two copies of a provider, adoption locks the copy that controls the
CRDs, and the other copy reports a conflict. Planning waits until adoption has
locked what the control plane runs. While it can't, such as when the registry
is down, the Lock's `Synced` condition says why.

Some workflows change:

* Users who activate revisions by hand approve LockRevisions instead, and
  approve several manual packages that change together in one step.
* Dependency upgrades, alpha today, become the default. The dependency upgrade
  and downgrade flags have no effect, and the package manager no longer
  downgrades dependencies on its own.
* Provider deletion protection, which refuses to delete a provider whose APIs
  are in use, has no effect. The `wait-for-empty-apis` finalizer accepts the
  delete instead, and waits for those APIs to empty.
* Tools that read the Lock, such as the `crossplane` CLI, find a dependency by
  its exact source. They don't find one matched by API or installed from
  another registry.

Turning the flag off returns control to the existing controllers, which find the
Lock they expect. They name revisions differently and replace each revision with
one that runs the same package, restarting each runtime once. Turning the flag
on again adopts what the existing controllers ran.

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

Each package change could create a Transaction, as in the prototype
[What We've Tried](#what-weve-tried) describes. A Transaction serializes package
changes and validates each before applying it, which gives the package manager
a plan without changing how it records what's installed.

A Transaction records one change and the Lock it would produce, where a
LockRevision records the whole set with each package's settings. Comparing two
LockRevisions shows what changed, and an earlier one records what the package
manager needs to plan a return to it. Transactions also apply package changes
one at a time, where a LockRevision plans every change that arrives together.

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
matching by API catches forks, such as Upbound's and Crossplane Contrib's builds
of the same provider.

### Minimal Version Selection

Go modules select the highest of the minimum versions that dependents require.
The result depends only on the declared constraints, never on which versions
exist when the package manager resolves them.

Crossplane packages write loose constraints. `provider-aws-s3` depends on
`provider-family-aws` at `>= 0.0.0`. With no v0.0.0 published, the closest
minimal version selection could come is v1.20.1, the oldest family provider on
`xpkg.crossplane.io`. Installing the newest matching version, then keeping it
until a constraint requires a change, fits how packages declare dependencies
today.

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

[packages-v2]: design-doc-packages-v2.md
[smaller-providers]: design-doc-smaller-providers.md
[downgrades]: one-pager-automatic-dependency-downgrades.md
[olm-design]: https://operator-framework.github.io/operator-controller/project/olmv1_design_decisions/
[olm-v0]: https://olm.operatorframework.io/docs/troubleshooting/subscription/
[olm-cos]: https://operator-framework.github.io/operator-controller/draft/concepts/clusterobjectsets/
[NixOS]: https://nixos.org/manual/nixos/stable/
[parallel-change]: https://martinfowler.com/bliki/ParallelChange.html
[crdify]: https://github.com/kubernetes-sigs/crdify
