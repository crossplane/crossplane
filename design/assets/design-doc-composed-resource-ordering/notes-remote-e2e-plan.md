# Remote e2e plan: composed resource ordering

> **History.** This note predates the prototype being squashed onto main with
> function-controlled deletion
> ([#8000](https://github.com/crossplane/crossplane/pull/8000)). The runbook
> still applies, but the build it names is a `v2.5.0-ordering` release; use the
> current build from the [testing
> guide](notes-testing-composed-resource-ordering.md) instead. The commit hashes
> it cites are on the prototype's earlier history, kept on
> [`composed-resource-ordering-prototype-history`](https://github.com/stevendborrelli/crossplane/commits/composed-resource-ordering-prototype-history)
> and, for the earliest runs,
> [`composed-resource-ordering-release`](https://github.com/stevendborrelli/crossplane/commits/composed-resource-ordering-release).

A runbook for validating composed resource ordering on a Linux VM, where
there's enough memory to run the full Modelplane stack. Written so a future
session can execute it without rediscovering how the pieces fit.

Two phases, cheapest first. Phase 1 tests the feature in isolation with
Crossplane's own e2e suite. Phase 2 tests it against a real platform —
Modelplane's serving stack, whose ordering was rewritten from `Usage`s to
declared dependencies.

Stop after phase 1 if it fails. Phase 2 can't pass if phase 1 doesn't.

## What's being validated

The feature lets a composition function return ordering constraints, and
Crossplane sequences creation and deletion from them. Phase 2 is the
interesting test: it's the first real platform to depend on it, and it
replaced a working mechanism (`Usage`s) rather than adding a new one.

Specifically, whether:

- a composed resource is created only once what it depends on is Ready;
- a dependency is deleted only once its dependents are gone;
- a stack that used to converge by retrying now converges by ordering, with
  no `Usage` left in the picture.

## State of the code

| Repo | Branch | Where |
|---|---|---|
| crossplane | `composed-resource-ordering-prototype` | pushed, `sb` remote (`github.com/stevendborrelli/crossplane`), at `1f8da79a6` |
| function-sdk-python | `composed-resource-dependencies` | pushed, `origin` = fork (`github.com/stevendborrelli/function-sdk-python`), at `78346f4` |
| modelplane | `composed-resource-ordering` | pushed, `sb` remote (`github.com/stevendborrelli/modelplane`), at `12ff4e32`, nine commits off upstream `main` (`0ee6ab4`) |

Everything needed is pushed; the VM clones all three.

Note the remotes differ per repo: in the crossplane and modelplane checkouts
`origin` is upstream and `sb` is the fork; in function-sdk-python `origin`
*is* the fork. Check `git remote -v` rather than assuming.

## The VM

The last run (2026-10-17) used a fresh VM:

```bash
gcloud compute ssh instance-20261017-174742 \
  --project=crossplane-playground --zone=us-central1-b --tunnel-through-iap
```

`e2-highmem-4` (4 vCPU, 31 GB RAM), Debian 13, 200 GB disk, passwordless
sudo, and both repos cloned under `~/code`. The runs before it used
`borrelli-modelplane` (`c4-standard-8`, 8 vCPU, `us-central1-c`). Either way
the box is set up with:

- Docker CE 29.8.1 from Docker's apt repository, with `docker-ce`,
  `docker-ce-cli` and `containerd.io` held.
- Nix 2.35.2, multi-user, with flakes enabled and the login user trusted.
- kind v0.32 and helm v4.3 on the default Nix profile
  (`/nix/var/nix/profiles/default/bin`), and kubectl from `pkgs.k8s.io`.
- `crossplane-graph` installed into `~/bin`, which survives a stop where `/tmp`
  does not. The quickest route is to cross-compile it on a laptop
  (`GOOS=linux GOARCH=amd64 go build`) and `gcloud compute scp` the binary
  over.
  `~/.profile` puts `~/bin` and the Nix profile on `PATH` for login shells.
- inotify limits raised in `/etc/sysctl.d/99-kind.conf`
  (`max_user_instances=8192`, `max_user_watches=1048576`), so the scale
  cluster and both Modelplane clusters can run at once.

Both VMs sit on a VPC network named `borrelli-modelplane`, whose only
ingress rules allow SSH. Connect through IAP, with `--tunnel-through-iap`, which
`borrelli-modelplane-allow-iap-ssh` admits from Google's IAP range and which
works from any network. `borrelli-modelplane-allow-ssh-home` allows direct SSH
from one IP address only, so it stops working whenever that address changes.

A new VM on that network can't be reached until the IAP rule exists. IAP
connects, then fails with `failed to connect to backend: port 22`. If the
rule is gone, recreate it:

```bash
gcloud compute firewall-rules create borrelli-modelplane-allow-iap-ssh \
  --project=crossplane-playground --network=borrelli-modelplane \
  --direction=INGRESS --action=ALLOW --rules=tcp:22 \
  --source-ranges=35.235.240.0/20 \
  --description="SSH via IAP TCP forwarding only"
```

**Don't `apt-get install kind`.** kind is already on the Nix profile, and
Debian's package depends on `docker.io`, which conflicts with Docker CE: apt
stops Docker, which takes every kind cluster down with it, and swaps the
engine. Purging `docker.io` afterwards deletes `/var/lib/docker`, and with it
every container. The holds above stop apt from replacing the engine again.

**Use `nix run` directly on this VM, not `./nix.sh`.** The wrapper exists so
a Mac needn't install Nix, and it runs Docker-in-Docker: a fresh container
per invocation with its own `dockerd`, and the host socket deliberately not
mounted. On this VM that would break the run in two ways — the wrapper
forwards a fixed list of `-e` flags that doesn't include `CROSSPLANE_IMAGE`
or `CROSSPLANE_ARGS`, so phase 2 would silently install released Crossplane
and hit the function's fatal; and the kind clusters would live inside that
container, out of reach of the host `kubectl` the verification steps use.
Native Nix means the commands below work as written. Substitute `nix run`
wherever this document says `./nix.sh run`.

One quirk when driving the VM over `ssh --command`: the ssh environment
carries `__ETC_PROFILE_NIX_SOURCED=1`, which makes `/etc/profile.d/nix.sh`
return early without extending `PATH`, so `nix` looks missing even under
`bash -lc`. Prefix commands with:

```bash
export PATH=/nix/var/nix/profiles/default/bin:$PATH
```

An interactive login shell is unaffected.

Phase 2's `--verify` takes about 15 minutes on the 8 vCPU box once images are
cached. On the 4 vCPU box, the last run spent 10 minutes in `--clean`,
mostly rebuilding the function images after a pull. `--verify` then took 24
minutes: 16 to bring up both clusters and apply Modelplane, and 8 in the
tests themselves. `--teardown` took 10 minutes, nearly all of it a Nix
rebuild. Phase 1 took 14 minutes on the same box.

## VM requirements (if building a different box)

- x86_64 Linux, Docker installed, user in the `docker` group.
- **≥ 16 GB RAM** and ~100 GB disk. Phase 2 runs two kind clusters, 13
  provider packages, and the serving stack (cert-manager, Envoy Gateway,
  kube-prometheus-stack, NFD, the DRA driver). A full disk shows up as `no
  space left on device`; memory pressure shows up as pods stuck Pending.
  Phase 1 alone is much lighter — one kind cluster, ~8 GB is fine.
- Outbound network: Docker Hub, `charts.crossplane.io`, `xpkg.upbound.io`,
  ghcr, GitHub.
- Nix is not required on the host. Both repos carry `./nix.sh`, which runs
  Nix inside Docker. Installing Nix natively is faster if the VM will be
  reused, but `./nix.sh` is the tested path.

Watch for Docker Hub anonymous pull limits — several images come from there,
including the phase 1 function package. `docker login` first if the VM has no
pull-through cache.

## Phase 1: Crossplane's own ordering suite

This builds Crossplane from the branch, stands up a kind cluster, and runs
the e2e tests written for the feature.

```bash
git clone -b composed-resource-ordering-prototype \
  https://github.com/stevendborrelli/crossplane.git
cd crossplane
git rev-parse --short HEAD    # expect 1f8da79a6

./nix.sh run .#e2e -- --test-suite=composed-resource-ordering
```

The nix app already passes `-test.v`, so pass only the suite selector. The
suite is registered in `test/e2e/apiextensions_ordering_test.go`, and
installs Crossplane with the feature flag already set
(`--set args={--debug,--enable-composed-resource-ordering}`). Phase 2 is where
you have to pass it yourself.

Ten tests cover:

- creation ordering;
- teardown ordering, including on a legacy XR, inside a nested XR, and across
  a Crossplane restart;
- a blocked teardown;
- create-before-destroy;
- removal from a live XR whose function drops the edges too;
- a dependency on a required (rather than composed) resource;
- a contradiction between the graph and desired state.

**Dependency to check first.** The suite installs a Function package from
`ghcr.io/stevendborrelli/function-ordering-test:dependency-test.7`
(`test/e2e/manifests/apiextensions/composition/ordering/setup/functions.yaml`).
If that tag is gone or private, rebuild and push it with
`test/e2e/functions/ordering/build.sh <registry>/function-ordering-test:<tag>`,
then update the manifest to the new reference. It's the test function written
for this feature, and it lives in this repository. The `function-ordering`
repository is now a fork of `function-sequencer`, and isn't what the suite
installs.

**Note:** the project `CLAUDE.md` says `./nix.sh run .#streamImage`. The real
attribute is `stream-image`; the documented spelling errors out.

## Optional: publish the build to your own registry

Not needed for either phase — both build locally and `kind load`. Worth doing
to install this Crossplane on a cluster that isn't kind, or to hand the build
to someone else.

```bash
# Images: multi-arch, tagged v<version>, manifest included.
./nix.sh run .#push-images -- ghcr.io/stevendborrelli/crossplane

# Chart: pushed as <namespace>/crossplane:<version>, no leading v.
./nix.sh run .#push-chart -- oci://ghcr.io/stevendborrelli/charts
```

Then anywhere with cluster access:

```bash
helm install crossplane \
  oci://ghcr.io/stevendborrelli/charts/crossplane --version <version> \
  -n crossplane-system --create-namespace \
  --set image.repository=ghcr.io/stevendborrelli/crossplane \
  --set args={--debug,--enable-composed-resource-ordering}
```

Only `image.repository` needs overriding: the chart's default tag is `v` +
`appVersion`, which is exactly how `push-images` tags what it pushes, so chart
and image stay in lockstep with the commit.

Three things to know before trying:

- The GitHub token needs the **`write:packages`** scope. The usual `repo,
  workflow, read:org, gist` set is not enough for ghcr, and both pushes fail
  without it: `gh auth refresh -s write:packages`, then `docker login ghcr.io`
  and `helm registry login ghcr.io`.
- ghcr packages are **private** on first push, so a cluster pulling them needs
  a pull secret until they're made public.
- Both apps use the ambient Docker daemon and Helm credentials. Under
  `./nix.sh` those are the ones *inside* the Nix container, which starts its
  own dockerd — so log in inside that container, or run these two with a
  native Nix install on the VM.

This does **not** remove the `CROSSPLANE_IMAGE` step from phase 2.
`crossplane project run` resolves its chart from `charts.crossplane.io` by
version and takes no flag for a chart repo, so a chart of your own can't be
installed through the CLI.

## Phase 2: Modelplane's e2e against local builds

Modelplane's serving stack used to sequence teardown with `Usage`s and gate
installs by re-composing only what it had already observed. Both were replaced
by dependency edges. This is the test that the replacement actually works.

### Build and load the Crossplane image

```bash
cd crossplane
./nix.sh run .#stream-image | docker load     # prints the tag it loaded
```

The tag looks like `crossplane/crossplane:v0.0.0-<epoch>-<sha>`, with `<sha>`
matching the branch HEAD. Confirm it carries the feature before going further
— a stale image is the most confusing possible failure:

```bash
cid=$(docker create crossplane/crossplane:<tag>)
docker export "$cid" | strings | grep -c CAPABILITY_DEPENDENCIES   # expect ≥1
docker rm -f "$cid"
```

### Run it

```bash
git clone -b composed-resource-ordering \
  https://github.com/stevendborrelli/modelplane.git
cd modelplane

CROSSPLANE_IMAGE=crossplane/crossplane:<tag> \
  CROSSPLANE_ARGS='--enable-composed-resource-ordering' \
  ./nix.sh run .#e2e -- --verify
```

Both variables are required, for different reasons:

- `CROSSPLANE_IMAGE` — `crossplane project run` installs Crossplane from
  `charts.crossplane.io` by version, so a branch build can't come in through
  the CLI. Bring-up (`e2e/environment.py`) loads the image into the
  control-plane cluster and repoints both Crossplane Deployments after the
  chart lands, before any Modelplane manifest is applied.
- `CROSSPLANE_ARGS` — ordering is an **alpha feature, off by default**.
  Without `--enable-composed-resource-ordering` Crossplane doesn't advertise
  `CAPABILITY_DEPENDENCIES`, and `compose-serving-stack` and
  `compose-inference-cluster` deliberately fail the pipeline, through the
  SDK's `require_capabilities`, rather than composing a stack whose ordering
  nothing will enforce.

  Leave the circuit breaker at its defaults. The ServingStack converges over
  five waves, and before the prototype exempted the events that release a
  wave, the breaker opened partway through and each later wave waited for a
  periodic probe. Earlier runs raised `--circuit-breaker-burst=100000` to
  avoid that; it's no longer needed. Bring-up splits `CROSSPLANE_ARGS` on
  whitespace and appends each flag separately, so extra flags go in the same
  variable.

Bring-up also waits for provider-helm and provider-kubernetes to roll out
onto their DeploymentRuntimeConfigs before applying anything. It logs that
wait as `Done after <n>s`; it took 99s on the 4 vCPU box. Without that wait,
the old provider-helm pod can be killed partway through a `helm install
--wait`, and the release sticks at `pending-install` (see "If it fails").

The functions need no flag: they resolve the branch SDK from `uv.lock`, which
points at the `function-sdk-python` rev above.

`--verify` waits for readiness and asserts a live 200 from the mock engine.
Budget 30-45 minutes for a first run on a cold VM; on the warm 8 vCPU box it
took about 15.

The last full pass (2026-10-17) was phase 1 green across all ten ordering
tests, at `1f8da79a6` for `RemovalIsOrdered` and `d1bd20b7d` for the rest.
Phase 2 passed `--verify` and `--teardown` on
`crossplane/crossplane:v0.0.0-1792261451-20fd96e` with Modelplane at
`12ff4e32`. Results are in
[notes-remote-e2e-results.md](notes-remote-e2e-results.md).

### Reading the graph

[crossplane-graph](https://github.com/stevendborrelli/crossplane-graph) prints
the ordering graph off a live composite, with each
resource's state beside the edges. It answers "did the edges reach the XR"
and "what is this waiting for" in one command, which is most of what the
checks below do by hand:

```bash
cd ~/code/crossplane && GOBIN=~/bin nix develop -c go install github.com/stevendborrelli/crossplane-graph@latest

~/bin/crossplane-graph inferencegateway/local                       # cluster scoped
~/bin/crossplane-graph servingstack/<name> -n modelplane-system     # namespaced
~/bin/crossplane-graph xordering/ordered -n default --dot           # Graphviz
```

`kubectl` points at the workload cluster until `crossplane project run`
finishes, so pass `--context kind-modelplane-e2e-local` before then.

Its readiness is a best-effort read of each composed resource: Crossplane's
own view comes from the function's response, which isn't persisted. A CRD
reporting Established, or a GatewayClass reporting Accepted, counts as
ready, because that is almost certainly what the function told Crossplane.

### What to check beyond a green run

`--verify` proves the stack converged. It does not prove it converged *in
order* — a stack that races and retries can still end up healthy. Check the
ordering directly, on the control-plane cluster
(`kubectl --context kind-modelplane-e2e-local`):

   The ServingStack lives in `modelplane-system`, not `ml-team` - `ml-team`
   holds the ModelDeployment and ModelService.

1. **One Usage, and it isn't for ordering.** All three composing functions
   now declare edges, so the only Usage left should be the `ClusterUsage`
   that protects the InferenceCluster while ModelReplicas are scheduled to
   it. It guards one XR against another, which a graph can't replace:
   `kubectl get usages.protection.crossplane.io,clusterusages.protection.crossplane.io -A`.
2. **Edges reached the XR.** The composed resource references should carry
   `dependsOn`:
   `kubectl get servingstack -n modelplane-system -o json | jq
   '.items[0].spec.crossplane.resourceRefs[] | select(.dependsOn)'`. Expect
   every resource but the two ProviderConfigs to have one. If nothing does,
   Crossplane ignored the dependencies - check the flag landed:
   `kubectl -n crossplane-system get deploy crossplane -o
   jsonpath='{.spec.template.spec.containers[0].args}'`.
3. **Creation ran in waves.** Sort composed resources by creation timestamp
   and confirm the ProviderConfigs precede everything, cert-manager precedes
   the Envoy Gateway release, and the GatewayClass follows it. Timestamps have
   one-second granularity, so treat ties as inconclusive rather than as
   failures.
4. **Teardown runs in reverse.** This is the part `Usage`s used to do, so
   it's the real regression risk. `nix run .#e2e -- --teardown` automates
   it: it deletes from the top with a plain `kubectl delete`, watches every
   composed resource, nested XRs included, and fails if anything starts
   deleting while a dependent still exists, if an XR goes before what it
   composed, or if anything is left. It prints `OK` and one line per object
   with when it started deleting and when it was gone.

   To do it by hand instead: don't delete the ServingStack directly - it is
   composed by `InferenceCluster/local` and would just be recomposed. Delete
   from the top, and delete the model layer first or the ClusterUsage
   refuses:

   ```bash
   kubectl delete modelservice,modeldeployment --all -A --wait=false
   kubectl delete inferencecluster local --wait=false
   ```

   Then watch which composed resources get a deletion timestamp, and when.
   Expect the leaves first, each dependency starting only once its dependents
   are gone, and the ProviderConfigs last. A `ProviderConfig` deleted while a
   Release still exists is the specific failure the `Usage`s used to prevent.

   The reference shape, from `--teardown` on the last run (seconds from the
   start of teardown; the InferenceCluster started deleting at +18s):

   ```
   +22s   gateway-ca-bundle, gateway-serving-certificate, gateway-proxy,
          gateway-class gone
   +26s   gateway-ca-issuer gone; trust-manager, envoy-gateway start deleting
   +30s   gateway-ca-certificate, trust-manager, envoy-gateway gone
   +35s   gateway-selfsigned-issuer gone; cert-manager starts deleting
   +38s   cert-manager, provider-config-helm gone
   +40s   provider-config-kubernetes, InferenceCluster, ServingStack gone
   ```

   Each controller's release (cert-manager, trust-manager, envoy-gateway)
   should start deleting only once the objects it finalizes are gone.

## If it fails

- **Pipeline fatal, "does not support composed resource dependencies"** —
  `CROSSPLANE_ARGS` didn't take, or the image is a release build. Check the
  deployment args and image, per step 2 above.
- **Nothing is created at all** — everything waits on the ProviderConfigs,
  which are marked Ready only once *observed*. If they never appear as
  observed, the whole graph stays blocked. Check they exist and reconcile.
- **A resource never gets created** — a cycle, or a dependency that never
  reports Ready. Crossplane logs name the resources it's holding back;
  `--debug` is already on.
- **Teardown hangs** — expected when something can't delete; that's the
  blocked-teardown case phase 1 covers. Confirm the blocker is a real stuck
  resource rather than a cycle.
- **Serving stack never goes Ready** — most likely resource exhaustion, not
  ordering. Check for Pending pods and disk before suspecting the feature.
- **A Release reports `another operation (install/upgrade/rollback) is in
  progress`** — provider-helm was restarted partway through installing it,
  and Helm left the release at `pending-install`. Nothing recovers it,
  because Modelplane's Releases don't set `spec.rollbackLimit`. Everything
  that depends on the release stays held, so the test times out. Check
  with `helm list -A --pending` on the workload cluster. To unstick a run,
  delete the release's record, the
  `sh.helm.release.v1.<release>.v1` Secret in its namespace; provider-helm
  then installs it again. Bring-up's provider rollout wait stops this
  happening in the harness. A provider-helm restart from any other cause
  can still do it.

Collect on failure: `kubectl -n crossplane-system logs deploy/crossplane`,
the XR's status and `resourceRefs`, and the function pod's logs from
`crossplane-system`.

## Known gaps

- Ordering only constrains deletes **Crossplane itself** performs. A
  `kubectl delete` of a ProviderConfig out from under a live Release is no
  longer refused — a `Usage` used to reject it. Don't read that as a
  regression in the run; it's a known trade of the change.
- The image swap replaces the image and args only. This branch changes no
  CRDs, so nothing else is needed today; a future build that changes
  `cluster/crds` would need them applied alongside.
- The git SDK source makes Nix build the SDK from source rather than take a
  wheel, which needs its `hatchling` backend named in `nix/checks.nix`. That
  override and the git source come out together when the SDK releases.
