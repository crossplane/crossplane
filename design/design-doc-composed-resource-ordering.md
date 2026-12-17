# Composed Resource Ordering <!-- omit in toc -->

* Owner: Steven Borrelli (@stevendborrelli)
* Reviewers: Crossplane Maintainers
* Status: Draft

## Table of Contents <!-- omit in toc -->

* [Background](#background)
* [Prototype](#prototype)
* [Proposal](#proposal)
* [Goals](#goals)
* [Non-Goals](#non-goals)
* [Proposed Implementation](#proposed-implementation)
  * [Updates to `RunFunctionRequest` and `RunFunctionResponse`](#updates-to-runfunctionrequest-and-runfunctionresponse)
    * [Add a `Dependencies` Message](#add-a-dependencies-message)
    * [Support the Ability to Depend on a Required Resource in the gRPC Message](#support-the-ability-to-depend-on-a-required-resource-in-the-grpc-message)
    * [Dependency Lifecycle: create-before-destroy](#dependency-lifecycle-create-before-destroy)
    * [Dependencies Accumulate like Desired Resources](#dependencies-accumulate-like-desired-resources)
  * [Backward Compatibility for Functions](#backward-compatibility-for-functions)
    * [When Crossplane Doesn't Order](#when-crossplane-doesnt-order)
  * [Validation in the Core Engine for Valid and Acyclic Graphs](#validation-in-the-core-engine-for-valid-and-acyclic-graphs)
  * [Using the Graph to Order Creation and Deletion](#using-the-graph-to-order-creation-and-deletion)
    * [Resources Leaving Desired State](#resources-leaving-desired-state)
    * [Foreground Deletion](#foreground-deletion)
    * [Dealing With Contradictions in the Graph](#dealing-with-contradictions-in-the-graph)
    * [Determining Readiness](#determining-readiness)
  * [Representing Graph State in `spec` and `status`](#representing-graph-state-in-spec-and-status)
    * [Persisting Dependencies in `spec.crossplane.resourceRefs`](#persisting-dependencies-in-speccrossplaneresourcerefs)
    * [Resources Pending Deletion](#resources-pending-deletion)
    * [Reporting on Pending Resources](#reporting-on-pending-resources)
    * [`PendingResource` Example](#pendingresource-example)
* [Performance Considerations](#performance-considerations)
  * [Graph Performance](#graph-performance)
  * [Performance in a Cluster](#performance-in-a-cluster)
  * [Interaction with the Realtime Compositions Circuit Breaker](#interaction-with-the-realtime-compositions-circuit-breaker)
  * [Compared with `function-sequencer`](#compared-with-function-sequencer)
* [Enabling Adoption with `function-ordering`](#enabling-adoption-with-function-ordering)
  * [How It Works](#how-it-works)
* [API Impact and Capabilities](#api-impact-and-capabilities)
* [Relationship to Function Ordered Deletion](#relationship-to-function-ordered-deletion)
* [Alternatives Considered](#alternatives-considered)
* [Future Work](#future-work)

## Background

See
[assets/design-doc-composed-resource-ordering/background.md](assets/design-doc-composed-resource-ordering/background.md)
for the background that led to this proposal.

## Prototype

The proposal is implemented as an alpha prototype in
[#7842](https://github.com/crossplane/crossplane/pull/7842), behind
`--enable-composed-resource-ordering`. It is built on a main that includes
function-controlled deletion, and implements how the two compose as described
in [Relationship to Function Ordered Deletion](#relationship-to-function-ordered-deletion).
The evidence this document draws on is kept alongside it:

* [Scale findings](assets/design-doc-composed-resource-ordering/notes-scale-findings.md),
  and the [harness](assets/design-doc-composed-resource-ordering/scale/) that
  produced them.
* [Results](assets/design-doc-composed-resource-ordering/notes-remote-e2e-results.md)
  of running Modelplane's e2e suite against the prototype, and the
  [plan](assets/design-doc-composed-resource-ordering/notes-remote-e2e-plan.md)
  they followed.

A [testing guide](https://github.com/stevendborrelli/crossplane/blob/composed-resource-ordering-prototype/design/assets/design-doc-composed-resource-ordering/notes-testing-composed-resource-ordering.md)
for trying the feature in a kind cluster, from a published Helm chart, lives
with the prototype in #7842, since it tracks the prototype's build.

## Proposal

Implement a directed resource graph in order to enable the ordered creation and
deletion of Composed Resources. This will be accomplished by having the function
pipeline define dependency pairs with core Crossplane managing the graph and
applying resources based on graph order.

## Goals

* Enable Crossplane's reconciler to sequence creation and deletion of resources.
* Make dependency a first-class representation in the function protocol, so that
  "this resource is waiting" is distinguishable from "this resource is not
  wanted."
* Make it easy for Composition Authors to define dependencies between resources.
* Let Crossplane report accurately when an XR's composition is incomplete
  because a resource is blocked.
* Enable a composed resource's creation to depend on a required resource, so
  that it can depend on a resource outside the XR.
* Maintain consistency with Crossplane patterns: dependencies are accumulated in
  the pipeline, ordering is managed by controllers in the core.
* Stay backward compatible with functions built with previous SDK versions, and
  enable tooling to adopt dependencies in legacy Compositions.
* Represent dependencies on the XR so external tools can read the graph: the
  edges of resources that exist in `resourceRefs`, and the edges of resources
  waiting to be created in `pendingResources`.
* Represent pending resources and the reason they are pending in the XR so
  external tools know the state of all resources in the composition.
* Enable ordering policies: for example, create a resource before another is
  deleted.

## Non-Goals

* Ordering the deletion of resources that belong to different Composite
  Resources. Deletion ordering is scoped to a single XR.
* Changing how a provider determines a managed resource's readiness. For
  composed resources this proposal consumes the readiness verdict the pipeline
  already produces.
* Making the function pipeline run during XR deletion. Function-controlled
  deletion does that: proposed in
  [#7242](https://github.com/crossplane/crossplane/pull/7242) and implemented in
  [#8000](https://github.com/crossplane/crossplane/pull/8000), a Composition's
  `deletionPolicy: Pipeline` keeps the pipeline running while its XRs are
  deleted. Ordering on teardown is driven by the graph persisted on the XR, so
  it does not need the pipeline to run, and when the pipeline does run the graph
  is the floor under it. See
  [Relationship to Function Ordered Deletion](#relationship-to-function-ordered-deletion)
  for how the two combine.

## Proposed Implementation

The tasks to implement ordered creation and deletion are roughly:

* Update the gRPC messages to support the accumulation of dependency pairs.
* Update XR types in Crossplane runtime to support composition name and
  `dependsOn` in `spec.crossplane.resourceRefs`. Add a
  `status.crossplane.pendingResources` field for expressing the state of objects
  to be applied in the future.
* Implement a directed graph in the core composition engine.
* Gate the composer's apply and garbage collection steps on the graph's
  decisions.

### Updates to `RunFunctionRequest` and `RunFunctionResponse`

#### Add a `Dependencies` Message

A dependency is a pair of resources that must be created and deleted in order. A
Subnet cannot be created until the Network exists, and the Subnet must be
deleted before the Network.

```text
Subnet dependsOn Network
```

This is enabled in the function pipeline by adding a top-level `dependencies`
field to `RunFunctionRequest` and `RunFunctionResponse`, alongside `desired`,
`observed`, and `context`:

```protobuf
message Dependency {
  // Name of the composed resource that has the dependency.
  // A key into State.resources.
  string resource = 1;

  // Name of the composed resource it depends on.
  // A key into State.resources.
  string depends_on = 2;

  // How this dependency constrains the order its endpoints are created and
  // deleted. Defaults to symmetric ordering. See "Dependency Lifecycle" below.
  DependencyLifecycle lifecycle = 3;
}

enum DependencyLifecycle {
  // Create `depends_on` first, delete it last. The default.
  DEPENDENCY_LIFECYCLE_UNSPECIFIED = 0;

  // `resource` may be created without waiting for `depends_on` to be deleted.
  // It must still exist and be Ready before `depends_on` is deleted.
  DEPENDENCY_LIFECYCLE_CREATE_BEFORE_DESTROY = 1;
}

// Wrapped in a message, not a bare repeated field, so that unset can be told
// apart from empty.
message Dependencies {
  repeated Dependency items = 1;
}

message RunFunctionRequest {
  // ...existing fields: meta = 1, observed = 2, desired = 3, input = 4,
  // context = 5, extra_resources = 6 [deprecated], credentials = 7,
  // required_resources = 8, required_schemas = 9...
  Dependencies dependencies = 10; // next unused field number
}

message RunFunctionResponse {
  // ...existing fields: meta = 1, desired = 2, results = 3, context = 4,
  // requirements = 5, conditions = 6, output = 7...
  Dependencies dependencies = 8; // next unused field number
}
```

In a `Dependency`, `resource` and `depends_on` are the same string keys already
used in `State.Resources`, reducing the overhead of the feature. In graph terms,
each dependency is a directed edge from `resource` to `depends_on`. The
accumulated edges form a directed acyclic graph, where targets are created first
and deleted last. The Function pipeline accumulates the list of dependencies
alongside desired state:

```text
[ // (resource, depends_on)
  (subnet-a, vpc),
  (subnet-b, vpc),
  (route-table-a, vpc),
  (route-a, route-table-a)
]
```

This model separates responsibility; the Function is responsible for returning
dependency pairs, leaving the processing of the graph to Crossplane itself.

#### Support the Ability to Depend on a Required Resource in the gRPC Message

Another proposed feature is creating dependencies on resources outside of the
Composite resource to support use cases where creation depends on the existence
of a centralized Configuration or a resource like a shared VPC.

Crossplane already supports external lookups using Required Resources. A
Function declares `requirements.resources`, Crossplane fetches the matching
objects and returns them in `RunFunctionRequest.required_resources`.

To enable this feature the target of a `Dependency` edge becomes a `oneof`. This
definition replaces the `Dependency` message above:

```protobuf
message Dependency {
  // Name of the composed resource that has the dependency.
  // A key into State.resources.
  string resource = 1;

  // What `resource` depends on.
  oneof depends_on {
    // Name of another composed resource. A key into State.resources.
    string composed_resource = 2;

    // A resource the pipeline required, rather than composed.
    RequiredResourceDependency required_resource = 4;
  }

  // How this dependency constrains the order its endpoints are created and
  // deleted. Only DEPENDENCY_LIFECYCLE_UNSPECIFIED is valid when depends_on
  // is a required resource.
  DependencyLifecycle lifecycle = 3;
}

message RequiredResourceDependency {
  // The requirement name. A key into RunFunctionRequest.required_resources,
  // and into a RunFunctionResponse's requirements.resources.
  string requirement_name = 1;

  // Optional name of a single resource within the set the requirement
  // matched. If unset, every matched resource must be ready.
  optional string name = 2;

  // Namespace of name for a namespaced resource. Leave unset for a
  // cluster-scoped resource.
  optional string namespace = 3;
}
```

A requirement can match objects in more than one namespace, so `name` on its own
is not necessarily unique. Naming a namespaced resource therefore requires
`namespace` as well; an edge that sets `name` without it, where the matched
resources are namespaced, is rejected by the validation below rather than
resolved arbitrarily. `namespace` stays unset for cluster-scoped resources,
where `name` is unique on its own.

The same pair notation extends to required resources. An edge naming only the
requirement waits on every object that requirement matched; adding `name`
narrows it to a single one of them, and `namespace` qualifies that name when the
resource is namespaced:

```text
[ // (resource, depends_on)
  (subnet-a, required(shared-vpc)),
  (subnet-b, required(shared-vpc)),
  (route-table-a, required(shared-vpc, name=vpc-prod)),
  (database, required(platform-config, name=prod, namespace=platform))
]
```

Because the XR does not own the lifecycle of a Required resource, the effect of
a dependency differs from one within the composition:

* **It only supports Creation ordering.** Any `lifecycle` other than
  `DEPENDENCY_LIFECYCLE_UNSPECIFIED` should be rejected by the core engine.
* **Missing/Multiple requirements affect the graph.** Crossplane returns an
  empty `Resources` message when a requirement matched no objects, which will
  block the creation of Composed resources. When a requirement matches several
  objects and `name` is unset, all of them must be ready to unblock creation.
* **Readiness is read from the object.** A required resource is ready when it
  has a `Ready: True` status condition. One with no `Ready` condition at all is
  ready as soon as it exists, which is right for kinds that never report one,
  like a ConfigMap or a Secret. This is a heuristic, and it is worth being
  plain about its limit: Crossplane checks the object, not its kind, and cannot
  tell a kind that never sets `Ready` from an object that hasn't set it yet. A
  managed resource created moments ago has no conditions until its provider
  first reconciles it, and counts as ready in that window, so its dependents
  can be released a reconcile early. Narrow an edge with `name` where you can,
  so it waits on the object that matters rather than whatever the selector
  matched, and treat an edge on a freshly created managed resource as weaker
  than one on a composed resource, whose readiness comes from the pipeline.
  Letting an edge say what ready means for it is [future work](#future-work).

One more validation is needed when depending on a Required Resource:
`requirement_name` must correspond to a requirement the pipeline actually
declared, so the graph does not depend on a resource that can never be present
in the XR.

Depending on a Required Resource allows Composition authors to order creation of
resources that depend on objects outside the XR. Sequencing the deletion of
resources across XR boundaries is out of scope, as this use case is already
handled by Crossplane
[`Usages`](https://docs.crossplane.io/latest/managed-resources/usages/).

#### Dependency Lifecycle: create-before-destroy

The default for every edge is symmetric: forward order for create, strict
reverse for delete. That covers the common cases, like a VPC before a subnet, or
a subnet before an instance. Some replacements need the opposite on the way out,
where the new resource should exist before the old one is torn down, as in a
Kubernetes node pool.

Rather than introduce a second edge type, each edge carries a `lifecycle` enum,
whose `DEPENDENCY_LIFECYCLE_CREATE_BEFORE_DESTROY` value mirrors Terraform's
`create_before_destroy`. When set, the reconciler may create `resource` without
waiting for `depends_on` to be deleted first, but must still wait for `resource`
to exist and be ready before deleting `depends_on`. This keeps the graph a
single, simple structure: the value changes only which side of a transition may
proceed early, not the topology.

The function owns a create-before-destroy edge for as long as it matters. It
declares `new -> old` from when it adds `new` until `old` is gone, including
the reconciles after it has dropped `old` from desired state. Crossplane keeps
the edges of resources that are leaving (see
[Resources Leaving Desired State](#resources-leaving-desired-state)), but `new`
is still desired, so its edge is not one of them.

Using an enum enables the API to include other lifecycle policies in the future,
like Pulumi's
[`deletedWith`](https://www.pulumi.com/docs/iac/concepts/resources/options/deletedwith/).

#### Dependencies Accumulate like Desired Resources

Every function receives the full `dependencies` list accumulated so far and
returns the full list it wants going forward, the same way `desired` already
works. A function with no ordering opinion copies `request.dependencies` into
`response.dependencies` unchanged. SDKs should make this the default behavior of
their request and response builders, so unaware function code doesn't have to do
anything special to avoid dropping edges it doesn't understand.

A function also doesn't have to go on declaring edges for resources it has
dropped. Crossplane keeps those itself until the resources are gone; see
[Resources Leaving Desired State](#resources-leaving-desired-state).

### Backward Compatibility for Functions

This proposed feature is designed to have minimal impact on existing Crossplane
environments. The initial implementation will be turned off by default and gated
behind an alpha flag. The feature is advertised as a Capability
`CAPABILITY_DEPENDENCIES` to the function pipeline, so that function authors can
check for support and transition their code over time.

When ordering is disabled in Crossplane, the Composition engine will function as
it does today. Function pipelines that do not accumulate any dependency pairs
will work as they do today.

Functions compiled against SDK versions that predate the implementation will
have no way to know they are expected to carry forward the `dependencies` field,
like they do with desired state. In the proposal a `Dependencies` message is
used to wrap a repeated field. By using this pattern (which is also used by the
`State` message) there is a clear difference between a function returning no
data and one returning an empty list of dependencies.

When building the request for pipeline step N+1, Crossplane will default
`dependencies` to what step N received if step N's response left the field
unset. "Unset" means "unchanged," never "empty." A function only needs to touch
`dependencies` when it actually has an opinion about ordering. In this way
functions can be upgraded over time without affecting the overall dependency
graph.

By convention many Function SDKs implement a `to()` function that sets the
response at the start of a pipeline. SDKs should be updated to include the
dependencies from previous functions in the pipeline as an additional
improvement.

#### When Crossplane Doesn't Order

A function can return `dependencies` to a Crossplane that won't honor them, and
the three layers handle it differently:

* **A Crossplane that predates the field** drops it while decoding the response,
  without a trace. Nothing in core can report it.
* **A Crossplane with ordering disabled** knows the field but doesn't advertise
  `CAPABILITY_DEPENDENCIES` or send `dependencies`, so a function that returns
  some anyway didn't check. Crossplane ignores them and emits a warning event on
  the XR naming the step and how many edges it ignored. It doesn't fail the
  pipeline: some edges only save retries, and composing unordered is what that
  Composition did before.
* **The function** is the only layer that knows whether its ordering is required
  for correctness, and the only one whose check works against every Crossplane
  version. A function that requires ordering should require the capability, and
  fail when it's absent. The SDKs provide a helper that fails with one fatal
  result naming every missing capability:

    ```python
    if not request.require_capabilities(req, rsp, fnv1.CAPABILITY_DEPENDENCIES):
        return rsp
    ```

  Modelplane's serving stack does this: a stack created all at once into
  ProviderConfigs that don't exist yet, and torn down in no particular order, is
  harder to diagnose than a Composition that reports why it won't reconcile.

### Validation in the Core Engine for Valid and Acyclic Graphs

After the pipeline has finished, validation runs once against the graph the
whole pipeline accumulated. It cannot run per response: dependencies accumulate,
so a function is free to declare an edge whose endpoint a later function adds,
or a step can request a Required Resource that will be used in later steps of
the pipeline.

There are a number of graph validation checks that will be required:

* Edges must have targets: `a dependsOn(null)` is invalid.
* An edge cannot depend on itself `a dependsOn(a)`.
* Graph cycles are invalid `a dependsOn(b), b dependsOn(a)`, including
  transitive dependencies.
* A required resource edge must name a requirement that some function in the
  pipeline declared.

Before validation, edges naming a composed resource that is in neither `desired`
nor `observed` state are pruned rather than rejected. A function with a fixed
rule set goes on declaring edges for resources it has finished deleting, and
Crossplane cannot tell that apart from a typo, so rejecting them would fail
composition permanently. Crossplane emits an event naming the pruned edges
instead. An edge whose resource is only in `observed` is kept: the resource has
been dropped from desired state, and the edge is what blocks its deletion until
its dependents are gone. Crossplane adds edges like these back itself when the
pipeline stops declaring them, after validation and only where they can't fail
it; see [Resources Leaving Desired State](#resources-leaving-desired-state).

A violation is reported the way Crossplane reports other invalid function
output: the pipeline run fails, and Crossplane records a warning event and a
`Synced: False` condition on the XR. The error names the pipeline step that
first declared the offending edge, or the steps, for a cycle assembled by more
than one. Doing these checks in Crossplane means every SDK doesn't need to
separately implement validation.

### Using the Graph to Order Creation and Deletion

Once a valid graph has been created, Crossplane will use it to order the
creation and deletion of resources. For every resource in the graph Crossplane
creates a Decision, and based on the decision composes resources.

For example, any resource that has a `blocked` decision due to a dependency is
filtered from garbage collection, even if it is no longer in desired state.

The following flowchart documents the prototype's behavior.

```mermaid
flowchart TD
    A["Edges accumulated across the pipeline"]
    A --> B["Prune: drop edges naming resources that are<br/>neither desired nor observed"]
    B --> C{"Validate: endpoints known, one target per edge,<br/>requirement declared, acyclic"}
    C -- invalid --> X["Fail the reconcile:<br/>Synced=False, warning naming the function step"]
    C -- valid --> K["Keep: add back edges whose dependent has left<br/>desired state, unless they would close a cycle.<br/>While the XR is deleted: every edge between<br/>resources that still exist"]
    K --> D{"For each composed resource:<br/>is it desired? is it observed?"}

    D -- "desired, already exists" --> AP["Apply"]
    D -- "desired, not created yet" --> G1{"Is everything it depends on ready?"}
    D -- "not desired, still exists" --> G2{"Has everything that depends on it gone?"}
    D -- "neither" --> Z["Nothing to do"]

    G1 -- yes --> AP
    G1 -- "no, still coming up" --> W1["Blocked from creation"]
    G1 -- "no, dependency is being deleted" --> DL["Deadlocked"]

    G2 -- yes --> DE["Delete"]
    G2 -- "no, dependent still exists" --> W2["Blocked from deletion"]
    G2 -- "no, dependent is still desired" --> DL

    AP --> PATCH["Applier patches the resource"]
    DE --> GC["Garbage collector deletes it"]
    W2 --> HIDE["Hidden from the garbage collector"]

    AP --> REFS["spec.crossplane.resourceRefs:<br/>what exists, plus what is about to be applied"]
    W2 --> REFS
    W1 -. "excluded on purpose:<br/>it was never created" .-> REFS

    W1 --> PEND["status.crossplane.pendingResources:<br/>what is held back, its edges, and why"]
    W2 --> PEND
    DL --> PEND

    W1 --> SYNC["XR reports Synced=False,<br/>naming the resource and the reason"]
    W2 --> SYNC
    DL --> SYNC
    DL --> WARN["Warning event, and readiness withheld so the<br/>XR cannot report Available while permanently stuck"]
```

A resource blocked this reconcile is picked up on a later pass, so no new
scheduling primitive is needed. With realtime compositions enabled the
reconciler does not requeue on a fixed interval; a dependency becoming ready is
itself the event that unblocks its dependents.

Deletion ordering does not depend on the function pipeline. While the XR is
live, the pipeline decides what to drop from desired state, and the graph
decides when it goes. That graph is what the pipeline declares now, plus the
persisted edges Crossplane keeps for resources on their way out (see
[Resources Leaving Desired State](#resources-leaving-desired-state)). When the
XR itself is deleted, what runs depends on its Composition's deletion policy
(see [Relationship to Function Ordered Deletion](#relationship-to-function-ordered-deletion)).
With the `Background` and `Foreground` policies, and whenever function-controlled
deletion is off, the pipeline does not run at all, and the reconciler rebuilds
the graph from `spec.crossplane.resourceRefs`. With the `Pipeline` policy the
pipeline keeps running, and the graph applies to what it drops as it does on a
live XR, except that the persisted edges are binding. Either way, deletion
proceeds in waves:

1. A resource leaves desired state, or the XR is being deleted.
2. If something that depends on it still exists, the graph hides it from
   Crossplane's composed resource garbage collector. Otherwise the garbage
   collector deletes it, which sets its `deletionTimestamp`.
3. The provider, or the API server for resources without one, finishes the
   deletion, and the resource leaves observed state.
4. The next reconcile recomputes the graph, and resources that were waiting on
   it are released to the garbage collector.

#### Resources Leaving Desired State

The pipeline declares its edges afresh on every run, and a function naturally
declares edges over the resources it wants. When it stops wanting a resource it
usually stops declaring that resource's edges in the same response, and those
are exactly the edges deleting it needs. If `a` depends on `b` and a function
drops both along with `a -> b`, nothing the pipeline returns says `a` must go
first, and the two would be deleted in one wave. Worse, the XR's references are
rewritten from what the pipeline declared, so the persisted graph would lose
the edge too, and an XR deleted partway through would tear down out of order.

Crossplane keeps those edges itself. The candidates are the graph persisted on
the XR's references and every edge any step declared during the run. After the
pipeline runs and its edges are validated, Crossplane adds back each candidate
edge the pipeline no longer declares whose *dependent* has left desired state
but still exists, and whose dependency still exists. The kept edges are
written back to the dependent's reference, so the persisted graph holds them
until the dependent is gone.

The rule is narrow on purpose: history orders the exit; it never blocks the
present.

* **An edge is kept only when its dependent is leaving.** If `r` is still
  desired and the pipeline stops declaring `r -> t`, Crossplane takes that at
  its word: `r` no longer depends on `t`, and `t` may go. A function retracting
  an edge and a function forgetting one look the same from here, and treating
  history as binding would turn every deliberate retraction into a deadlock
  that no one can see by reading the pipeline. When `t` is leaving, Crossplane
  emits a warning event instead, naming `t` and the still-desired `r` that
  declared a dependency on it and saying the dependency no longer holds back
  the deletion, so an accidental omission is visible without stopping
  anything.
* **On a live XR, only what the pipeline declares now can deadlock a
  resource.** A resource is deadlocked when the current pipeline says something
  still desired depends on it, never because of an edge it once declared.
* **History never fails a reconcile.** Kept edges are added after validation,
  and only when they don't close a cycle with what the pipeline declares or
  with edges already kept, so they are valid by construction. Where history
  and the present disagree, the declared edges win and the kept edge is
  dropped.

XR teardown is the same rule with nothing desired: every resource is leaving,
so every persisted edge applies. It is also how Terraform behaves, where
configuration decides what remains and the dependencies recorded in state order
only what is destroyed.

The exception is an XR whose pipeline keeps running while it is deleted, under
the `Pipeline` deletion policy. There is no present left to block - the whole
composition is on its way out - so while the XR is being deleted the persisted
graph is binding. Crossplane keeps every candidate edge between resources that
still exist: one whose dependent the pipeline still desires, and one between
two resources the pipeline still desires, so that a later reconcile can't drop
the dependency first with nothing left to hold it. If the function drops `t`
while it still desires `r`, which depends on `t`, then `t` is held back,
reported deadlocked, and Crossplane emits a warning event naming both, until
the function drops `r` too. Deleting `t` with a warning, as on a live XR, would
delete a dependency while its dependent still exists, at the moment that is
most likely to happen: a function deleting resources in an order of its own. A
function that reverses an edge during deletion still wins, because a kept edge
that would close a cycle with the declared edges is dropped.

Create-before-destroy is outside the rule by design. A replacement is still
desired, so its edge to the resource it replaces is not kept, and the function
declares it for as long as it matters (see
[Dependency Lifecycle](#dependency-lifecycle-create-before-destroy)).
Persisted edges don't record lifecycle, so Crossplane could not keep one as
create-before-destroy anyway.

#### Foreground Deletion

Ordered teardown relies on the XR's finalizer: while the XR holds it,
Kubernetes doesn't cascade to the composed resources, and Crossplane deletes
them a wave at a time. Foreground deletion works differently. Once an owner
has a deletion timestamp and the `foregroundDeletion` finalizer, the
Kubernetes garbage collector deletes all of its dependents at once, whatever
finalizers the owner holds. The graph can't order deletes that Crossplane
doesn't issue.

That happens in three places:

1. **A user deletes an XR with `kubectl delete --cascade=foreground`.** Every
   composed resource is deleted at once, and ordered teardown finds nothing
   left to order. Crossplane can't prevent this. Only an admission webhook
   can refuse a delete, which is what a `Usage` does, so this is a limitation
   the proposal inherits rather than one it can fix. Crossplane defers to the
   cascade, as function-controlled deletion does for a policy it can't follow,
   and emits a warning event when it ignores a graph.
2. **A legacy claim with `compositeDeletePolicy: Foreground`.** The claim
   deletes its XR with foreground propagation, with the same effect as the
   first case. Unlike the first case, that delete is Crossplane's own.
3. **Nested XRs.** Without ordering, Crossplane deletes composed resources with
   foreground propagation, so that a nested XR is deleted bottom up.
   Function-controlled deletion makes one exception: a nested XR whose policy is
   `Foreground` or `Pipeline` deletes its own composed resources, so Crossplane
   deletes it with background propagation. Without that exception, ordered
   teardown would delete each wave with foreground propagation too. The
   parent's order holds, and a child XR isn't gone until everything under it
   is, so the parent's next wave waits for the whole subtree. But inside the
   child, the garbage collector deletes everything at once and the child's own
   graph is ignored.

The second and third cases are Crossplane's own choice, so the prototype fixes
them. With ordering enabled:

* An XR being deleted keeps its finalizer until the composed resources it
  controls are gone, even when it has no graph, and deletes them all in a
  single wave. This holds whatever its Composition's deletion policy: with
  ordering, `Background` behaves like `Foreground`. Without ordering, a
  `Background` XR drops its finalizer at once and lets Kubernetes cascade.
* Crossplane deletes composed resources with background propagation instead
  of foreground, both during teardown and when a resource leaves desired
  state. The child's finalizer then gives the bottom-up guarantee that
  foreground propagation gave, and the child orders its own teardown.
* A claim with `compositeDeletePolicy: Foreground` deletes its XR with
  background propagation. The claim already waits for its XR to be gone before
  it removes its own finalizer, so it still isn't deleted before what it
  composed, which is what the policy promises. The XR's finalizer holds its
  composed resources, and the XR orders its own teardown.

An end-to-end test, `TeardownIsOrderedInNestedXR`, covers it. Before the fix,
the parent deleted its child XR first, as its graph said, but all three of the
child's composed resources were marked for deletion at once. With the fix they
go a level at a time, and the parent deletes what the child depended on only
once the child is gone.

#### Dealing With Contradictions in the Graph

A resource is deadlocked when the graph contradicts the desired state, for
example when the pipeline drops a resource from desired state while another
resource that depends on it stays desired. Waiting cannot resolve a deadlock, so
Crossplane reports it as `deadlocked: true` in
`status.crossplane.pendingResources`, with a warning event and `Synced: False`
on the XR.

On a live XR, only edges the pipeline declares now can deadlock a resource. The
edges Crossplane keeps for resources on their way out order deletions but never
contradict desired state, because their dependent is already leaving it. The
exception is an XR being deleted with the `Pipeline` policy, where the kept edges
are binding: a function that drops a dependency before its dependent deadlocks
it (see [Resources Leaving Desired State](#resources-leaving-desired-state)).

#### Determining Readiness

When ordering resources, it is important to know when to create dependent
resources and when to remove a resource. A Subnet needs to wait for a VPC, and
we don't want to delete an EKS cluster until all workloads on it have been
removed. (This is a possible future enhancement: a Lifecycle for items like
provider-helm Releases where we don't care to track deletion if the Cluster it
is running on is also being torn down).

Crossplane already provides the readiness signal creation ordering needs.
Dependent resources are created when the resources they depend on reach the
`Ready` state returned at the end of a pipeline run. A required resource has no
pipeline verdict, so its readiness is read from the object itself, using the
heuristic described under
[depending on a Required Resource](#support-the-ability-to-depend-on-a-required-resource-in-the-grpc-message).

A benefit of this approach is the XR's state now accurately represents the
complete state of all composed resources, avoiding workarounds like
function-sequencer's
[`resetCompositeReadiness`](https://github.com/crossplane-contrib/function-sequencer#composite-readiness)
flag.

### Representing Graph State in `spec` and `status`

This proposal significantly improves the observability of Composite resources.
The XR will represent the graph edges and pending resources. Crossplane users
can watch the XR for updates and have visibility into resources that will be
created in the future, or are waiting to be deleted.

#### Persisting Dependencies in `spec.crossplane.resourceRefs`

In a Composite Resource, resources are tracked in
`spec.crossplane.resourceRefs`. We propose to persist edges using two new fields
`resourceName` and `dependsOn`. These additional fields will require
Crossplane-runtime schemas to be updated:

```yaml
spec:
  crossplane:
    resourceRefs:
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: Subnet
      name: my-xr-subnet-a-p4m9x
      resourceName: subnet-a       # composition resource name
      dependsOn: [vpc]             # composition resource names
```

`resourceName` is what makes `dependsOn` resolvable: that name lives only in the
`crossplane.io/composition-resource-name` annotation today, so recording it here
also answers "which reference is which template" without reading every composed
resource.

`dependsOn` records the edge but deliberately not its `lifecycle`. The only
non-default lifecycle today is `create-before-destroy`, which governs a
replacement while the XR is live and the function declaring it is running.
During teardown every edge is symmetric, so nothing is lost. A future lifecycle
that does constrain teardown, like `deletedWith`, would have to be persisted,
and that means replacing the list of names with a list of objects. While the
field is alpha that is an ordinary breaking change to it; after that, it would
be a new sibling field written alongside `dependsOn` for a release before
`dependsOn` is retired.

Existing XRs that do not have any dependencies will not populate these fields,
retaining backwards compatibility. Once a Function pipeline has been updated,
the graph will be created on the next pipeline run, and the fields populated,
enabling a transition to the ordering feature.

This does limit downgrading Crossplane. The schema fields are added whether or
not ordering is enabled, so turning the feature flag off keeps them. An XR
restored to, or downgraded onto, a Crossplane version that predates these fields
has them pruned, and loses the graph it needs for ordered teardown. Creation
recovers once Crossplane is upgraded again, because the next pipeline run
declares the edges again. Teardown does not: it never runs the pipeline, so an
XR whose teardown is in progress when Crossplane is downgraded loses its order
for the rest of that teardown. Don't downgrade while ordered XRs are being
deleted.

The XR grows with the number of edges rather than the number of resources, so
the cost is set by how interconnected a composition is and not by how large it
is. Compositions are mostly shallow: a thousand resources hanging off one `VPC`
is 999 edges, and the resources in a realistic graph depend on a handful of
things each. A deliberately dense test graph - 400 resources with 7,600 edges
between them - put `dependsOn` at 69KB of a 132KB XR, which is well inside
etcd's 1.5MiB object limit at a density no real composition approaches.

The budget has to count `status.crossplane.pendingResources` too, because both
fields are at their largest at the same moment: the start of a teardown, when
every resource is still referenced and most are held back with a reason naming
what they wait on. That hasn't been measured on the dense graph. It is bounded
by the same edges, so expect it to be of the same order as `dependsOn`, which
still leaves the dense graph's XR at a fraction of the limit. Status is written
only when it changes, so it is this peak, not the steady state, that matters.

The graph becomes readable by any tool with a `GET` on the XR, so
`crossplane resource trace` and dashboards can render it without replaying a
pipeline. Because the edges are written only when the pipeline succeeds, an XR
deleted while its pipeline is failing tears down by the last graph that
succeeded, which describes what was actually built.

End users and tools can read the graph straight from the XR. A preview tool such
as the proposed `crossplane simulate` could use it to show the order in which
changes would be applied. For example, to list each resource's dependencies:

```shell
kubectl get network prod -n team-a -o jsonpath='{range .spec.crossplane.resourceRefs[*]}{.resourceName}{" <- "}{.dependsOn}{"\n"}{end}'
```

#### Resources Pending Deletion

Deferred deletes must stay in `spec.crossplane.resourceRefs`. Crossplane
rebuilds the XR's `spec.crossplane.resourceRefs` from desired state, and
observes composed resources next reconcile by reading it. A resource whose
deletion the graph defers is by definition not in desired state, so it would
drop out of the references array and become invisible on the next pass.
Therefore, references must be the union of desired state and the resources still
present in observed state.

#### Reporting on Pending Resources

`spec.crossplane.resourceRefs` lists the objects that exist or are about to be
applied. With ordering, a resource can be desired but held back from creation,
so it has no reference at all. Or it can be dropped from desired state but held
back from deletion, so its reference says nothing about why it still exists.

A proposed `status.crossplane.pendingResources` will store this information,
allowing platform consumers to understand pending changes and any issues in the
graph. As the XR converges, `pendingResources` will converge to zero items as
resources either migrate to `resourceRefs` during creation or are removed during
teardown.

Together the two fields hold the graph. The edges of a resource that exists are
on its reference; the edges of a resource waiting to be created are on its
`pendingResources` entry, because it has no reference yet. A tool drawing the
whole graph reads both. Edges to required resources appear only on pending
entries: they order creation and nothing else, so once a resource exists they
have nothing left to say and are not persisted.

Each entry in `status.crossplane.pendingResources` has:

| Field | Meaning |
| --- | --- |
| `apiVersion`, `kind` | The composed resource's type. Always set. |
| `resourceName` | The composition resource name, the key a function uses and the name edges refer to. Always set. |
| `operation` | `Create` or `Delete`, the change being held back. Always set. |
| `name` | The composed object's name. Set only for `Delete`, because only then does the object exist. |
| `namespace` | The composed object's own namespace, not the XR's. Recorded only for cluster-scoped XRs, whose composed resources may live in any namespace. A namespaced XR composes only into its own namespace, so there is nothing to record. |
| `dependsOn` | Every edge of a pending creation. Each entry has a `type` of `ComposedResource` (the default, with `resourceName`) or `RequiredResource` (with `requirement.requirementName`, and optionally `requirement.name` and `requirement.namespace`, mirroring the protocol's `RequiredResourceDependency`). |

The names follow one rule everywhere on the XR: `resourceName` is a composition
resource name, the key a function uses, and `name` is an object's name in the
API server. A composed edge names a composition resource, so it uses
`resourceName`; a requirement edge names a requirement and, optionally, one
object it matched, so it uses `requirementName` and `name`.
| `reason` | Why, in words meant for a person. |
| `deadlocked` | `true` when waiting cannot resolve it and someone has to act. |

#### `PendingResource` Example

A namespaced `Network` XR composes a VPC, subnets, a NAT gateway and a database.
The database also depends on a `platform-config` resource that the pipeline
requires but does not compose. Partway through a change, the pipeline has
dropped the NAT gateway, its route and a legacy security group. The VPC exists
and is not ready yet, and nothing matches `platform-config`. The XR reads:

```yaml
apiVersion: example.crossplane.io/v1
kind: Network
metadata:
  name: prod
  namespace: team-a
spec:
  crossplane:
    resourceRefs:
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: VPC
      name: prod-vpc-8d2kq
      resourceName: vpc
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: NATGateway
      name: prod-nat-gateway-x7c4m
      resourceName: nat-gateway
      dependsOn: [vpc]
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: Route
      name: prod-route-private-b2n9t
      resourceName: route-private
      dependsOn: [nat-gateway]
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: SecurityGroup
      name: prod-legacy-sg-q4w8e
      resourceName: legacy-sg
      dependsOn: [vpc]
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: Instance
      name: prod-bastion-z5r1p
      resourceName: bastion
      dependsOn: [legacy-sg]
status:
  crossplane:
    pendingResources:
    - apiVersion: rds.aws.m.upbound.io/v1beta1
      kind: Instance
      resourceName: database
      operation: Create
      dependsOn:
      - resourceName: subnet-a
      - type: RequiredResource
        requirement:
          requirementName: platform-config
          name: prod
          namespace: platform
      reason: waiting for [subnet-a] to be ready; waiting for [requirement platform-config] to match a resource
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: SecurityGroup
      name: prod-legacy-sg-q4w8e
      resourceName: legacy-sg
      operation: Delete
      reason: 'cannot be satisfied: the pipeline still wants [bastion], which depends on it'
      deadlocked: true
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: NATGateway
      name: prod-nat-gateway-x7c4m
      resourceName: nat-gateway
      operation: Delete
      reason: waiting for [route-private] to be deleted
    - apiVersion: ec2.aws.m.upbound.io/v1beta1
      kind: Subnet
      resourceName: subnet-a
      operation: Create
      dependsOn:
      - resourceName: vpc
      reason: waiting for [vpc] to be ready
```

Read together, the two lists account for every composed resource:

* **`subnet-a` and `database` are waiting to be created.** Neither has a
  reference, because neither exists. Their entries are the only place they
  appear, so each carries its own edges and no `name`. `database` waits on both
  a composed resource and a required one, and the typed `dependsOn` tells them
  apart. Without `type`, a composition waiting on a Secret someone else has to
  create would look like one waiting on a resource it composes.
* **`route-private` is being deleted and is not listed.** Nothing depends on it,
  so nothing holds it back. Once it leaves observed state, `nat-gateway` is
  released and its entry disappears.
* **`nat-gateway` is waiting to be deleted.** It still exists, so it keeps its
  reference and its edges stay there. The entry adds its `name` and the reason,
  which names the dependent it waits on. The pipeline no longer declares
  `route-private -> nat-gateway`, having dropped both; Crossplane kept the edge
  because `route-private` is on its way out, and that is what holds
  `nat-gateway` back.
* **`legacy-sg` is deadlocked.** The pipeline dropped it but still wants
  `bastion`, and still declares that `bastion` depends on it, so no amount of
  waiting deletes it. This is a mistake in the composition, and
  `deadlocked: true` is what an alert matches on, not the wording of the
  reason. Had the pipeline also stopped declaring `bastion -> legacy-sg`,
  Crossplane would have taken that as the edge being retracted, deleted
  `legacy-sg`, and emitted a warning event naming `bastion`.
* **`vpc` and `bastion` are not listed.** They exist and are desired, so
  ordering is not holding back any change to them.

Entries are sorted by `resourceName`, so the same situation always produces the
same status. Tools can read the field directly:

```shell
kubectl get network prod -n team-a -o jsonpath='{range .status.crossplane.pendingResources[*]}{.operation}{" "}{.resourceName}{": "}{.reason}{"\n"}{end}'
```

The XR's `Synced` condition and events still say ordering is holding resources
back. The field holds the details, which the event cuts off after the first few
resources.

**Both directions, from one place.** A resource that cannot be created yet and
one that cannot be deleted yet are the same decision seen from either side, and
the engine already reports them through a single path. Splitting them — a field
for one, a formatted string for the other — is how the two drift apart.

**It is never authoritative for ordering.** Teardown reads
`spec.crossplane.resourceRefs`, which is where the graph that survives a
restart lives, and no ordering decision reads this field. The one decision it
informs is whether a watch event may wake the XR past the circuit breaker (see
[Interaction with the Realtime Compositions Circuit Breaker](#interaction-with-the-realtime-compositions-circuit-breaker));
correctness does not depend on it. If the field is lost or stale, the exemption
doesn't fire and the XR converges at the breaker's pace until the next
reconcile writes it again: slower, never out of order. Otherwise losing it costs
visibility until the next reconcile and nothing more. That is what keeps it
free: it is derived from the same decisions the engine has already made.

**It sits under `status.crossplane`.** Modern XRs configure their Crossplane
machinery under `spec.crossplane`, and report it under `status.crossplane` to
match — someone who knows where `resourceRefs` lives can guess where this does.
Legacy v1 XRs still order their resources: their references carry the same
`resourceName` and `dependsOn` fields, kept at `spec.resourceRefs` rather than
`spec.crossplane.resourceRefs`. They don't report pending resources, though, and
their status schema gains no new field. Claims don't report it either: a claim
composes nothing, so it has nothing to hold back.

**Reasons must hold still.** Crossplane skips the status write when status has
not changed, so `pendingResources` costs a write only on the passes where the
set actually changes — roughly one per wave, against the several reconciles a
wave provokes. A reason containing an elapsed time or a counter would move on
its own and make every reconcile a write, and every write a watch event on the
XR. How long something has been waiting belongs in a condition's
`lastTransitionTime`, which records it for free.

Teardown populates the field itself. It rebuilds the graph from the XR's own
references and runs the same decision, so no function has to have run — the
property this path exists to have. Without that, a deleting XR keeps whatever
the last pipeline run left, and reports resources as waiting to be created while
they are being deleted.

On Modelplane's serving stack, 18 composed resources over 5 waves, the field
tracks a full rebuild:

```text
deleting  holding back  7  Delete:ai-gateway-crds, Delete:cert-manager, ...
deleting  holding back  1  Delete:provider-config-helm
alive     holding back 16  Create:ai-gateway, Create:ai-gateway-crds, ...
alive     holding back  4  Create:ai-gateway, Create:envoy-gateway, ...
alive     holding back  0
```

Deletions draining in reverse dependency order, the ProviderConfigs last, then
creations released wave by wave. None of those resources appeared anywhere in
the API before this field existed.

## Performance Considerations

### Graph Performance

It is not unusual to come across a Crossplane environment where hundreds of
resources are managed in a Composite Resource, so the cost of processing the
graph matters.

Ordering issues no extra API calls, adds no watches, and stores nothing beyond
the two fields on `spec.crossplane.resourceRefs` and
`status.crossplane.pendingResources`, which is written only when its contents
change. The concern is one pass over the graph per reconcile, and the fact that
reconciles are most frequent exactly when a large graph is converging. With
realtime compositions every composed resource that changes wakes its XR, so
creating or tearing down `n` resources costs on the order of `n` passes.

A pass is `O(n+m)` in `n` composed resources and `m` edges. The prototype
indexes the graph's adjacency once when it is built — outgoing edges by
resource, dependents by target, the lifecycle by the pair it belongs to — so
every question the decision logic asks is a map lookup.

That was not the first implementation. The graph was originally a flat edge list
scanned on every question, which made a pass quadratic in the size of the
composition, and worse with width than with depth: finding a resource's
dependents walked every edge, and then each dependent's lifecycle walked them
again. Measured per pass on an M-series laptop:

| Graph | Scanning | Indexed |
| --- | --- | --- |
| 500-resource chain | 1.06 ms | 0.18 ms |
| 1000-resource chain | 4.08 ms | 0.37 ms |
| 2000-resource chain | 14.19 ms | 0.74 ms |
| 500 resources, 980 edges, ten levels | 2.31 ms | 0.65 ms |
| 1000 resources, 1980 edges, ten levels | 8.92 ms | 1.48 ms |
| 500 resources, ten edges each | 22.98 ms | 0.50 ms |
| 1000 resources, ten edges each | 103.10 ms | 1.13 ms |

Growth is now linear in both dimensions: doubling the resource count doubles the
cost, where it previously quadrupled. The worst shape measured — a thousand
resources with ten dependencies each, denser than compositions normally are —
costs about a millisecond per pass, against a function pipeline that takes 1–100
ms and the API round trips that dominate any reconcile of that size.

The benchmarks live in `internal/xfn/ordering/decide_bench_test.go` and cover
chains, dense fan-in and the layered shape a wide composition of independent
branches actually takes, so a regression to quadratic behavior shows up as a
benchmark result rather than as a production incident.

### Performance in a Cluster

The prototype was run end-to-end on an 8-vCPU GCP VM running kind on Linux.
ConfigMaps were used as the Composed Resource, so what is measured is Crossplane
rather than a provider's reconcile rate. The control for each run is the same
resources composed with no edges at all.

| Run | Creation | Reconciles | Core CPU | Mean reconcile |
| --- | --- | --- | --- | --- |
| fanout-500 ordered | 6s | 2 | 3.7s | 1842ms |
| fanout-500 unordered | 5s | 1 | 3.4s | 3389ms |
| fanout-100 ordered | 3s | 6 | 2.9s | 478ms |
| fanout-100 unordered | 3s | 5 | 2.7s | 550ms |
| chain-100 ordered | 32s | 104 | 31.5s | 303ms |
| chain-100 unordered | 3s | 5 | 2.7s | 547ms |
| chain-50 ordered | 10s | 54 | 9.8s | 182ms |
| chain-50 unordered | 3s | 10 | 3.0s | 295ms |
| fanout-1000 ordered | 9s | 2 | 7.2s | 3585ms |
| fanout-1000 unordered | 9s | 4 | 11.5s | 2887ms |
| layered-200, 6400 edges, 5 waves | 5s | 12 | 4.6s | 382ms |
| layered-200 unordered | 3s | 4 | 3.2s | 801ms |
| layered-500, 9600 edges, 25 waves | 43s | 31 | 41.8s | 1348ms |
| layered-500 unordered | 6s | 5 | 7.5s | 1500ms |

A flat graph is essentially free. Ordering a 1000-wide fanout costs no extra
reconciles over composing the same 1000 resources at once, and in that run used
less core CPU than the unordered control. The 100- and 500-wide fanouts used
7–9% more.

A dense graph is close to free. `layered-200` is 6,400 edges over 200 resources
— 32 dependencies each, far denser than a real composition — and converges in 5s
against a 3s unordered control.

Depth is what costs, at one pass per wave, which is not an implementation
choice: a hundred waves cannot be released in fewer than a hundred passes. A
pass runs from 180ms to 1.3s here and scales with how many resources the wave
applies, not with how many edges the graph holds. `layered-500` is the clearest
case — 43s for 25 waves of 20 resources, against `chain-100`'s 32s for 100 waves
of one. Its 9,600 edges cost nothing; its 25 levels cost everything.

The mean reconcile is *lower* ordered than unordered in every pair except
`fanout-1000`, because an ordered pass applies a slice of the resources rather
than all of them. The graph work does not register as a per-pass cost at this
scale, which is what the microbenchmarks above predict. What ordering costs is
passes, not the cost of a pass.

At scale performance is more likely to be degraded outside the graph: the XR
circuit breaker tripping (see below), provider performance at
scale, and processing time for function pipelines.

The harness is in [`scale/`](assets/design-doc-composed-resource-ordering/scale/).

### Interaction with the Realtime Compositions Circuit Breaker

The measurements above raise `--circuit-breaker-burst` far above any run's event
count, so that what is measured is the ordering. At the shipped defaults —
`burst=100`, `refill-rate=1/s`, a 5m cooldown and a 30s half-open probe — a deep
graph does not converge:

| chain of ConfigMaps | Breaker raised | Breaker at defaults |
| --- | --- | --- |
| 50 | 10s | 49/50, still going at 601s |
| 100 | 32s | 73/100, still going at 901s |

`chain-50` opened the breaker twice and dropped 133 of 339 events; `chain-100`
opened it five times and dropped 325.

Ordering converges over many reconciles by design, one per wave, and each pass
applies resources whose updates are themselves watch events — so a chain
generates events superlinearly in its depth while spending exactly the budget
the breaker meters. The breaker is doing its job: an XR reconciling a hundred
times in thirty seconds is the runaway it exists to stop, and on its own it
cannot tell that apart from a graph converging normally.

But ordering can tell it which events matter. A wave is released by one event,
a dependency changing — usually becoming ready — and nothing else will wake the
XR, so dropping that event is what stalls the graph until the next half-open
probe. The XR already records what it is waiting for in
`status.crossplane.pendingResources`. So the dependants watch exempts an event
from the breaker when its source is a composed resource that a pending creation
depends on. Each source may wake a given XR that way at most once every two
seconds, the breaker's sustained rate for Update events, so a dependency that
flaps without becoming ready is still metered. Every other event is metered as
before, and once the dependent exists its dependency's events are metered too.
Legacy XRs report no pending resources, so nothing about them changes.

This is the one place `pendingResources` informs a decision, and it only ever
decides whether an event may skip the breaker. A lost or stale field means the
exemption doesn't fire, and the XR is metered like any other. The exemption
also reads the XR from the informer cache for every event from a composed
resource, before the rate limit applies: a cache read rather than an API call,
but on the watch path. Checking first whether the breaker is open at all, or
memoizing the pending set per XR, is left for scale testing at beta.

Measured against the prototype without it, with the same harness and the
breaker at its defaults:

| chain of ConfigMaps | Without the exemption | With the exemption |
| --- | --- | --- |
| 50 | 50/50 in 599s | 50/50 in 7s |
| 100 | 96/100, timed out at 1201s | 100/100 in 15s |

The breaker still opened on `chain-100` and dropped 505 events, but no wave
waited more than a second after its dependencies were ready. Core spent the same
time reconciling either way — 15.0s over 100 reconciles against 14.1s over 96 —
so the difference is all waiting. Layered and fanout shapes have not been
measured with the exemption. The measurements are in
[`notes-scale-findings.md`](assets/design-doc-composed-resource-ordering/notes-scale-findings.md), and the change is in
the prototype, in `internal/controller/apiextensions/definition/ordering_exemption.go`
([#7842](https://github.com/crossplane/crossplane/pull/7842)).

### Compared with `function-sequencer`

The mechanism this proposal replaces can be measured directly: compose the same
resources, then order them with `function-sequencer` instead of with edges.
Creation only — `function-sequencer` orders deletion with Usages, which this
proposal does not propose to replace.

| 20 resources, readiness taking 2s | Creation | Reconciles |
| --- | --- | --- |
| chain, graph | 192s | 100 |
| chain, `function-sequencer` | 192s | 105 |
| fanout, graph | 3s | 6 |
| fanout, `function-sequencer` | 192s | 101 |

For a chain the two are the same, and a chain of ConfigMaps is likewise 3s
either way. That is worth stating plainly: **the graph does not create faster
than `function-sequencer`, and the case for it is not creation throughput.**

The difference is what each can express. `function-sequencer` takes an ordered
list, and a list can say "after" but cannot say "these are unrelated", so
flattening a graph into one adds every constraint the graph deliberately left
out — nineteen independent leaves become nineteen serial steps, and the
sequencer takes exactly as long on a fanout as on a chain. The chain rows are
the control: where the graph really is a list, the two agree.

## Enabling Adoption with `function-ordering`

If we required every function author to adopt a new SDK version and emit
`dependencies`, the feature would arrive slowly and unevenly.

Thanks to the accumulation of state in Crossplane functions, we can place a
function at the end of the pipeline that defines dependency pairs.

[**`function-ordering`**](https://github.com/stevendborrelli/function-ordering)
is a fork of **`function-sequencer`** that keeps its input schema and its
user-facing behavior but emits `dependencies` edges. It is a prototype,
published as `ghcr.io/stevendborrelli/function-ordering`, and builds against a
[`function-sdk-go` branch](https://github.com/stevendborrelli/function-sdk-go/tree/composed-resource-dependencies)
that carries the new protocol messages.

### How It Works

The fork reads the same `rules` block Composition authors already write, and
translates it into edges over composed resource names:

```yaml
  - step: order-resources
    functionRef:
      name: function-ordering
    input:
      apiVersion: sequencer.fn.crossplane.io/v1beta1
      kind: Input
      rules:
        - sequence: [vpc, subnet, security-group]
```

becomes the edge set `subnet -> vpc`, `security-group -> vpc`,
`security-group -> subnet`. Note that this is every predecessor pair, not just
adjacent ones, matching `function-sequencer`'s existing semantics: a resource at
position *i* waits on all of `sequence[:i]`, not only on `sequence[i-1]`.

The input keeps `function-sequencer`'s API group, so the rules an author
already wrote work unchanged. Nothing is removed from desired state, so
Crossplane can report what it is holding back, and no `Usage`s are composed:
Crossplane orders deletion from the same edges, including when the XR itself is
deleted, without a foreground cascade.

One case keeps `function-sequencer`'s behavior even against a Crossplane that
orders resources. When a sequence entry matches no resource at all,
`function-sequencer` holds its successors back until one exists. An edge
naming a resource Crossplane doesn't know about is pruned, which would let
them through, so the fork holds those successors back by omission instead.

Three properties make this the right shape for adoption:

* **No other function has to change.** The shim is a pipeline step operating on
  composed resource names in accumulated state. Whatever produced those
  resources — a templating function, a general-purpose function, a function
  compiled years before this proposal — is unaffected and unaware. A Composition
  adopts the graph by changing one `functionRef`.
* **Pattern matching stays out of the protocol.** `function-sequencer`'s regex
  rules expand against the names present in desired and observed state at
  translation time, so the wire format can stay exact-name-only while authors
  keep writing `first-subresource-.*`. Expansion is a user-experience concern;
  edges are the interchange format. This is a better split than teaching core to
  match patterns.
* **It degrades to today's behavior.** If Crossplane doesn't advertise the
  dependencies capability, the fork does exactly what `function-sequencer` does
  now — hold resources back by omission, compose `Usage` objects for teardown,
  and set `resetCompositeReadiness` if configured. One function works against
  old and new cores, and the same Composition keeps working through an upgrade.

In graph mode `resetCompositeReadiness` becomes unnecessary for anything
expressed as an edge: core knows a resource is blocked and reports it, which is
the whole point of moving the signal into the protocol. It still applies to
resources held back by omission.

Two of `function-sequencer`'s inputs have no equivalent in a symmetric edge. Its
per-rule `deleteOnly` and `createOnly` modifiers decouple the create and delete
directions of a sequence, and its per-rule CEL `condition` disables creation
sequencing while deliberately keeping teardown order. Rather than grow the
protocol a lifecycle knob per case, the fork keeps those rules on the legacy
path: a rule that sets any of the three is evaluated the way
`function-sequencer` evaluates it today, and only plain rules become edges. A
Composition can mix both in one step, and nothing an author already wrote stops
working. If demand for asymmetric edges turns out to be real, it is an additive
field later — but the evidence for it is one contrib function's options, not a
constraint the graph cannot otherwise meet.

## API Impact and Capabilities

This proposal changes a wire protocol that every installed Composition Function
and every running Crossplane core already depends on, so its compatibility
impact needs to stand on its own rather than be inferred from the rest of this
document.

**No new API version is required.** Adding a field with a previously-unused
number is wire-compatible by construction. `proto/fn/v1/run_function.proto` has
already grown this way several times without ever moving to a `v2` package:
`required_resources` shipped in Crossplane v1.15, `credentials` in v1.16,
`conditions` in v1.17, and `required_schemas` alongside the `capabilities`
mechanism itself in v2.2.

**Runtime behavior compatibility is handled by the existing capability
mechanism, extended by one value.** `RequestMeta.capabilities` already exists so
a function can tell "this core doesn't support X" apart from "this core predates
capability advertising entirely" — which is what the `CAPABILITY_CAPABILITIES`
value itself is for. Without a capability flag here, a function talking to an
older core would have its `dependencies` silently accepted on the wire, because
protobuf servers don't reject fields they don't recognize, but never enforced,
with nothing telling the function that happened. A new capability value closes
that gap the same way it is already closed for every other optional feature in
this protocol.

At a glance, the concrete additions to `proto/fn/v1/run_function.proto` and
where they land:

* **`Dependency`** and **`RequiredResourceDependency`** — new top-level
  messages. No existing message changes shape.
* **`RunFunctionRequest.dependencies`**, field `10`. Additive; unset on old
  clients, and carried forward by the runtime rather than by the function.
* **`RunFunctionResponse.dependencies`**, field `8`. Additive; unset means "no
  opinion," not "empty."
* **`CAPABILITY_DEPENDENCIES`**, `Capability` enum value `6`. Additive; lets a
  function detect an older core that will accept the field without enforcing it.

Functions should treat the capability's absence as "this core will not enforce
ordering," not as an error, the same graceful-degradation posture the protocol
already expects for every other optional capability.

Two additions land outside the protocol, in the schema `crossplane-runtime`
generates for every XR:

* **`spec.crossplane.resourceRefs[].resourceName`** and **`.dependsOn`** — what
  makes the graph rebuildable without a pipeline run.
* **`status.crossplane.pendingResources`** — what ordering is holding back.
  Additive and never read to make an ordering decision, so an XR that predates
  it, or one whose status is lost in a restore, tears down exactly as it would
  have. Only the circuit breaker exemption reads it, and without it the XR is
  merely metered like any other.

Neither appears on a Claim: a claim composes nothing, so it has no graph and
nothing to hold back.

One addition lands in tooling. `crossplane render` runs Crossplane's own
composer, so it orders composed resources only when it runs with the feature
on, the way Crossplane does. Without that, a Composition that relies on
ordering renders differently from how it runs: a function that checks for
`CAPABILITY_DEPENDENCIES` takes its fallback, and dependencies declared
anyway are ignored, so everything renders at once. `crossplane internal
render` takes `--enable-composed-resource-ordering`, which `crossplane
composition render` passes through when asked. Rendering then shows one
reconcile's worth - the first wave composed, the rest in
`status.crossplane.pendingResources`.

## Relationship to Function Ordered Deletion

Function-ordered deletion was proposed in
[#7242](https://github.com/crossplane/crossplane/pull/7242) and landed in
[#8000](https://github.com/crossplane/crossplane/pull/8000) as Composition
deletion policies, an alpha feature behind
`--enable-function-controlled-deletion`. A Composition's `deletionPolicy`
decides how its XRs are deleted, and each XR records the policy while it's live:

* `Background`, the default: Crossplane drops its finalizer and Kubernetes
  garbage collects the composed resources.
* `Foreground`: Crossplane deletes the composed resources itself and keeps the
  XR until they're gone.
* `Pipeline`: the pipeline keeps running, and Crossplane deletes each composed
  resource once the pipeline stops desiring it.

The two features complement each other. Ordering gives core a graph it can act
on with nothing but the XR. Function-controlled deletion lets a function take
part in deletion while its pipeline is available, for decisions a static edge
can't express. When both are enabled, the persisted graph is the floor: a
composed resource is deleted only once the pipeline no longer desires it and
nothing the persisted graph knows depends on it. Neither can make the other
delete sooner; either can make a resource wait.

| Deletion | Ordering off | Ordering on |
|---|---|---|
| `Background` | Finalizer dropped, Kubernetes cascades | Finalizer held, graph waves |
| `Foreground` | Everything deleted at once, XR waits | Graph waves, XR waits |
| `Pipeline` | The pipeline decides | The pipeline decides, and the graph holds back anything something still depends on |
| `--cascade=foreground`, any policy | Kubernetes cascades | Kubernetes cascades, with a warning that ordering was ignored |

The `Pipeline` policy is where the two can disagree. While the XR is being
deleted the persisted edges are binding (see
[Resources Leaving Desired State](#resources-leaving-desired-state)):

* A function that drops everything at once still sees its resources deleted in
  graph order.
* A function that drops a dependency while it still desires the dependent has
  the dependency held back, reported `deadlocked` in `pendingResources`, with a
  warning event, until the function drops the dependent too.
* A function that reverses an edge wins: the persisted edge would close a cycle
  with the declared one, so it isn't kept.
* A function that keeps desiring a resource keeps it. The graph never deletes
  anything on its own.

The prototype covers each of these with unit tests, and the end-to-end tests
`PipelineDeletionIsOrdered` and `PipelineDeletionHoldsADependency` cover the
first two against a real cluster.

When the pipeline can't run, because the function package is gone, its image
can't be pulled, or the Composition was deleted before its XRs,
function-controlled deletion holds a `Pipeline` XR rather than guess. Ordering
doesn't change that. With the `Background` and `Foreground` policies no function is
ever called, and switching a stuck XR's Composition to one of them, which needs
no working pipeline, lets teardown proceed from the graph alone rather than all
at once. Falling back to the graph automatically is
[future work](#future-work).

What the persisted graph adds is that ordered teardown needs no pipeline run at
all. The graph is persisted on the XR in
`spec.crossplane.resourceRefs[].dependsOn`, so the reconciler rebuilds it from
the XR's own references, observes what is left, and deletes a wave at a time.
Functions are never called. The `TeardownSurvivesRestart` end-to-end test passes
for this reason: Crossplane is killed mid-teardown and the replacement process
finishes in order, having never run the pipeline for that XR.

Under function-ordered-deletion, teardown ordering is a property of the pipeline
running, and deleting an XR is often part of decommissioning the very
configuration that defined it. The Function package may be uninstalled, its
image unpullable, its endpoint down. lsviben's proof of concept, discussed on
[#7242](https://github.com/crossplane/crossplane/pull/7242), raises exactly this
case: a Composition deleted before its XRs, which is easy to do by deleting a
Configuration, and which leaves those XRs unable to be torn down in order at
all. The discussion there settled on holding such an XR until someone
intervenes, and #8000 does. A persisted graph holds through all of it, because
core needs nothing but the XR — which is the state every XR reaches eventually.
With ordering, the intervention - switching the XR's Composition to
`Foreground` - tears it down in graph order rather than all at once.

Declaring edges also covers ground that function-controlled deletion, on its
own, leaves to each function:

* Gating is still handled by the functions, which increases complexity and the
  probability of bugs. This Modelplane branch shows the code that moving the DAG
  into Crossplane removes. Multiple gating `if` statements and the
  `compose-usages` functions are removed
  <https://github.com/modelplaneai/modelplane/compare/main...stevendborrelli:modelplane:composed-resource-ordering?expand=1>.
* Dependency information is hidden from Crossplane and any consumers. In this
  proposal Crossplane knows which resources have yet to exist, so we don't have
  to hack the XR's Synced status as function-sequencer does. The composition
  engine emits events:

    ```text
    Normal   ComposeResources        28m                defined/compositeresourcedefinition.apiextensions.crossplane.io  Ordering is holding back 4 composed resource(s): gateway waiting for [gateway-class] to be ready; gateway-class waiting for [traefik] to be ready; metallb-l2 waiting for [metallb] to be ready; metallb-pool waiting for [metallb] to be ready. Function pipeline took 549ms.
    ```

* The graph architecture has a clear separation of concerns. Functions emit
  edges, the Graph is managed by Crossplane. With function-controlled deletion
  alone, functions must manage graph state.
* With function-controlled deletion alone, every function in a pipeline needs
  to be updated before deletion is ordered, which slows adoption. Here a single
  function (like function-sequencer) can emit edges, and existing functions
  that don't support ordering have no impact on the graph.
* Edges open a path to deprecating Managed Resource References, by having SDKs
  create edges from implicit references. That is
  [future work](#future-work).
* Since this proposal supports required resources, Managed Resource References
  where `matchControllerRef: false` can be replaced with a required resource
  dependency. The Modelplane fork above demonstrates this pattern as a
  real-world example
  <https://github.com/stevendborrelli/modelplane/blob/ea0b8f62092403169d4f4c908a4c3010f9c02678/functions/compose-inference-cluster/function/fn.py#L710>.
* Testability: it is difficult to surmise the state of dependencies from desired
  state gating and Usages. With graph edges represented in the XR, testing can
  be extended to the graph edges emitted from the pipeline.
* Integration with tooling: with graph edges represented in the XR, external
  tools can visualize dependencies and state.
* Reduction of API errors. Managed Resource Refs emit resources that generate
  Kubernetes API errors until the dependency is resolved. Usages block deletion,
  triggering errors and exponential backoff.

## Alternatives Considered

* **Leaving ordering to `function-sequencer` as it exists today.** The status
  quo already covers the common case: declarative rules, pattern matching, works
  with any upstream function, ships now, no core changes. This proposal aims to
  move ordering into Crossplane instead of using delayed rendering and Usages.
* **Composing `Usage` resources instead of declaring edges.** The mechanism
  `function-sequencer` and `function-deletion-protection` both use. Usage
  enforcement at the Kubernetes API level applies even when there is a deletion
  attempt on the XR itself. There are several problems with using Usages for
  ordering. Each Usage is an extra resource on the cluster and it is not
  symmetric with creation. It can be difficult to generate complex dependency
  graphs using Usages. With ordering moved to the core the role of Usage is
  clarified to protecting deletion of critical resources.
* **Leaving ordering to observed-state gating written by hand in each
  function.** Possible today, and not rejected — it remains the right mechanism
  for anything conditional on more than existence and readiness, such as waiting
  for a Job to report success. Rejected as the *only* mechanism because it
  requires every function to implement a per-resource state machine, which is
  why `function-sequencer` exists at all.
* **Expressing ordering entirely through patches.** Piping a value from one
  resource's status into another's spec forces an implicit order, and is how
  many Compositions sequence resources today. Rejected as the sole mechanism
  because it can only express an order that coincides with a data dependency.

## Future Work

* **A pathway for deprecating Managed Resource References.** Edges let SDKs
  create a dependency from an implicit reference: if a Subnet sets a field like
  `vpcId: ref(vpc.externalName())`, the SDK can declare `subnet -> vpc` without
  the author writing it. The Python SDK does this in
  [function-sdk-python#241](https://github.com/crossplane/function-sdk-python/pull/241),
  and the Modelplane fork uses it to build an inference cluster's backend from
  the Secrets the cluster publishes. This proposal doesn't design implicit
  edges; it is an SDK convention so far, and a deprecation path for MR
  references would need its own design.
* **Per-edge readiness for required resources.** Readiness of a required
  resource is a heuristic today: `Ready: True`, or existence when the object
  has no `Ready` condition. An edge could say what ready means for it, as a
  `readiness` field on `Dependency` holding a `oneof` of `exists` or a
  condition match (`type`, `status`), valid only on required-resource edges.
  It would order creation only, so nothing would be persisted, and an unset
  field would keep today's default. This is deferred until the feature sees
  real use: it is worth revisiting if users hit the heuristic's early-release
  window, or need to wait on conditions like a Deployment's `Available` or a
  Job's `Complete`.
* **Falling back to the graph when a `Pipeline` XR's pipeline can't run.**
  Function-controlled deletion holds such an XR until someone switches its
  Composition's policy. With a persisted graph, Crossplane could tear it down
  in graph order on its own after the pipeline has failed for long enough. That
  needs a definition of "long enough" that doesn't delete resources a briefly
  unavailable function would have kept, so it is deferred.
* **Persisted lifecycle.** See
  [Persisting Dependencies](#persisting-dependencies-in-speccrossplaneresourcerefs)
  for what persisting a teardown-affecting lifecycle would take.
