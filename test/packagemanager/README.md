# Package Manager Scenarios

This directory tests Crossplane's package manager against scenarios: a
sequence of changes to a control plane, and the state the package manager
should leave it in. Each scenario runs against every set of package manager
controllers in `ControllerSets`: the current package manager, and the
LockRevision package manager that `--enable-lock-revisions` turns on.

A scenario runs against:

* A real API server and etcd, started with controller-runtime's envtest. It
  doesn't run any controllers of its own, so nothing garbage collects
  objects and no kubelet runs pods. Test behaviour that depends on garbage collection in
  `test/e2e`.
* The package manager's controllers, started in-process through `pkg.Setup`,
  with the controllers it relies on: the MRD, activation policy, XRD,
  Composition, and CompositionRevision controllers. A scenario that sets
  `RBAC` also runs the RBAC manager's role controller.
* An in-process OCI registry that answers for every host, so a package's
  published source resolves to it. It serves real packages, copied byte for
  byte from their registries into `testdata/registry`.
* A stand-in kubelet that makes Deployments available, crashlooping, or never
  ready, and optionally runs a pod for each.

## Running

```shell
# Runs the scenarios with the rest of the unit tests.
nix run .#test

# Runs one scenario. The dev shell sets KUBEBUILDER_ASSETS.
nix develop -c go test ./test/packagemanager -run 'TestScenarios/UpgradeProvider'

# Logs the package manager's output.
nix develop -c go test ./test/packagemanager -run 'TestScenarios/UpgradeProvider' -v -debug
```

`nix flake check` runs the scenarios as the `test-package-manager` check, and
CI runs that check in the `package-manager-tests` job. Without
`KUBEBUILDER_ASSETS`, pointing at a directory holding `kube-apiserver` and
`etcd`, the scenarios skip.

The scenarios spend most of their time waiting for the control plane to
settle, so they run two per CPU unless `-parallel` says otherwise. A run takes
about 7 minutes on 8 CPUs, and about 16 on 4.

## Adding a Scenario

Add an entry to `scenarios` in `scenarios_test.go`. A scenario has:

* `Registry`: the references the registry starts with, and the fixture image
  each points at.
* `Steps`: what happens, in order. `Apply` server-side applies manifests,
  one at a time. `ApplyTogether` applies them while the package manager is
  stopped, so it sees them as one change.
  `Push` points a tag at an image, which moves an existing tag. `Fail` and
  `Restore` break and fix pulls from a repository, and `RequireAuth` makes it
  private. `PushAfter` moves a tag once the package manager has pulled it a
  number of times. `Roll` sets how Deployments running an image roll out,
  and `StopAfter` how long their pods take to stop.
  `Record` starts recording registry requests. `Restart` restarts the
  package manager, optionally with an empty package cache, as if its pod
  moved, as another Crossplane version, or after staying down a while.
  `Switch` restarts it as another controller set, as turning
  `--enable-lock-revisions` on or off does.
  `Approve` approves every LockRevision that awaits approval,
  `AwaitLockRevision` waits for a LockRevision, optionally one that locks
  given revisions, to reach a state, and
  `DeleteLockRevisions` deletes those in a state. `AwaitHealthyRuntime`
  waits for a package's runtime to report it's healthy. `Delete` deletes
  objects.
  `Settle` waits until the state stops changing. The harness resyncs every
  five seconds, so a controller waiting out a backoff retries within the
  quiet period.
* `Want`: the state the LockRevision package manager should reach, in YAML.
  `State` in `state.go` says what that covers and how it's normalised.
  Revision names become `<package>@<tag or digest>`, like
  `provider-nop@v0.4.0`. `starts` counts the revisions the package manager
  started more than once, such as one an aborted upgrade restored, so a
  scenario sees a change that's retried, or a runtime that's stopped and
  started again. The current package manager runs tags rather than
  digests, its provider revisions control their provider's Service and
  Secrets, and it has no LockRevisions. It derives the state it reaches from
  `Want` in those ways, so scenarios don't list them as divergences.
* `RBAC` observes the verbs the RBAC manager grants each provider on each
  API, and `Fields` observes whether CRD schemas have the listed fields.
  `ActivationDeadline` shortens the LockRevision package manager's deadline
  for a runtime to become ready, and `ReadyFor` sets how long a runtime must
  stay healthy to count as ready. `PackageRuntime: External` runs no
  runtimes, and runs a stand-in for the external controller that would.
  `Pods` runs a pod for each runtime Deployment, and observes any provider
  that ran pods of two revisions at once. Each pod reports the digest its
  image pointed to when it started, as a kubelet reports a container's image
  ID. The LockRevision package manager
  hands over two runtimes at once, so a scenario that changes three spans
  more than one batch.
* `Classification`, and `Evidence` for it:
  * `Keep`: both controller sets must reach `Want`.
  * `DeliberateChange`: the LockRevision package manager reaches `Want`, and
    the current one does something else on purpose.
  * `CurrentBug`: `Want` is correct, and the current package manager has a
    bug.
* `Divergences`: what a controller set does instead. A deliberate change says
  what state the current package manager reaches. So does a current bug,
  unless that state varies between runs, when it lists the fields it differs
  in instead. Either way the scenario fails if the current package manager
  stops diverging, or diverges in any other way.

A controller set that fails a scenario because of a bug nobody has fixed yet
gets an entry in `ExpectedFailures` for each bug, naming the finding or issue
that explains the failure and saying how the bug makes it fail, in one of
four ways:

* `Got`: the state the bug reaches. Prefer this. Any other state fails.
* `Redact`: the part of the state the bug changes, like one package's
  `currentRevision`. The rest is compared.
* `Differs`: the fields of `State` the bug makes differ. Use it for a bug
  whose state varies between runs.
* `Step`: the step the bug makes fail, such as a `Settle` that never settles.
  Any other step that fails, fails the test.

The scenario still runs. If the controller set fails only as its entries say,
the test passes and logs how. If it fails any other way, passes, or would pass
without one of its entries, the test fails, and someone updates or removes the
entry. A divergence is for a difference nobody means to fix in that controller
set. An expected failure is for a bug someone will.

When the design doesn't say what should happen, don't decide. Set `Question`
to skip the whole scenario, or add an `Undecided` entry whose `Redact`
function removes the undecided part of the state from both sides of the
comparison.

To see the state a scenario ends in, set its `Want` to an empty `State{}` and
run it. The failure prints the whole state. Work out what the state should be
from the design rather than copying it.

A scenario that sets a short `ActivationDeadline` or a long `ReadyFor` must
pass on a loaded CI runner, where every step takes longer but the deadline
doesn't. Give a correct package manager a wide margin: leave a runtime that
must become ready at least 18 seconds, besides `ReadyFor`, before its
deadline. Wait for what the scenario needs rather than for a fixed time.
Activation can go quiet for longer than a quiet period while a runtime stays
ready, so `AwaitLockRevision` for the change's LockRevision to commit or fail
before `Settle`, rather than lengthen the quiet period. `Locks` tells that
LockRevision from the committed one before it.

## Adding Fixtures

Fixtures are real packages. Copy more with:

```shell
cd test/packagemanager
go run ./cmd/fetch-fixtures xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.6.0
```

The command copies each package's manifests, config, and base layer, and
skips its other layers, which the package manager never reads.

## Adding a Controller Set

`pkg.Setup` chooses which controller set to start from its feature flags.
Add the set to `ControllerSets` in `harness.go`, with the flags that choose
it, and every scenario runs against it. If the set waits before it acts, such
as for a runtime to stay available for a minute, give it a `Quiet` period
longer than that wait. Then give scenarios divergences for
it where it's expected to differ.
