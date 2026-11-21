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

package packagemanager

import (
	"flag"
	"net/http"
	"testing"

	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"

	"github.com/crossplane/crossplane/v2/internal/features"
)

var debug = flag.Bool("debug", false, "Log the package manager's output.")

func TestScenarios(t *testing.T) {
	t.Parallel()

	f, err := LoadFixtures(FixturesDir)
	if err != nil {
		t.Fatal(err)
	}

	for name, sc := range scenarios {
		for _, set := range ControllerSets {
			t.Run(name+"/"+set.Name, func(t *testing.T) {
				t.Parallel()
				sc.Run(t, f, set, *debug)
			})
		}
	}
}

// Questions the design doesn't answer. Scenarios that touch them don't compare
// the parts of the state they affect.
const (
	qHeldBackRevision        = "Does planning create a PackageRevision for a root it holds back, or one awaiting approval, and if so with what desiredState?"
	qHeldBackHealthy         = "What does Healthy report for a root whose change is held back or awaiting approval: the health of the version still running, or something else?"
	qHeldBackCurrentRevision = "What does status.currentRevision name while a root's change is held back, awaiting approval, or activating: the running revision, the requested one, or neither?"
	qLockConditions          = "Does the Lock, as a mirror of the active LockRevision, report ResolutionFailed while planning holds a root back?"
	qLockDuringActivation    = "While a LockRevision activates, does the Lock mirror it, or the LockRevision it will supersede?"
	qSkipDependencyLock      = "Does a root with skipDependencyResolution appear in the Lock? The current package manager leaves it out."
	qRuntimeImage            = "Does a runtime Deployment run the digest the package manager pinned, or the tag the package was installed from? A tag that moves changes what a new pod runs."
	qFetchByDigest           = "May the package manager fetch a package it already pinned by digest, for example to refill its cache after a restart? The decided list only rules out resolving the tag again."
)

var scenarios = map[string]Scenario{
	"InstallProvider": {
		Reason:         "Installing a provider installs its objects, runs it, and records it in the Lock.",
		Classification: Keep,
		Evidence:       "Background: The Package Manager Today.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: ProviderRevision/provider-nop@v0.4.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.4.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.4.0}
`),
	},
	"InstallConfigurationWithDependency": {
		Reason:         "Installing a configuration installs the provider it depends on, under a name derived from the provider's repository.",
		Classification: Keep,
		Evidence:       "Background: The Package Manager Today. Package Identity.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
`),
	},
	"UpgradeProvider": {
		Reason:         "Upgrading a provider moves control of its objects and its runtime to the new revision, and stops the old one.",
		Classification: Keep,
		Evidence:       "Activating a Lock Revision.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: ProviderRevision/provider-nop@v0.4.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.4.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.4.0}
`),
	},
	"UpgradeFunction": {
		Reason:         "Upgrading a function runs the new revision, and stops the old one once the new one is healthy.",
		Classification: Keep,
		Evidence:       "Activating a Lock Revision: each function revision has its own Deployment and Service, and the old revision stops after the LockRevision commits.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.1
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
`),
	},
	"TagMovesWithIfNotPresent": {
		Reason:         "A package pulled with IfNotPresent stays on the digest it first resolved to, and the package manager doesn't ask the registry about it again.",
		Classification: CurrentBug,
		Evidence:       "Decided: packagePullPolicy IfNotPresent sending a registry HEAD on every reconcile is a bug. Other Package Features: only Always checks a tag for a new digest.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:stable": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  packagePullPolicy: IfNotPresent
`),
			Settle{},
			Push{Ref: "xpkg.crossplane.io/crossplane-contrib/provider-nop:stable", Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"},
			Record{},
			Restart{},
			Settle{},
		},
		// The registry serves no requests after the provider installs.
		Want: MustParseState(`
lock:
- name: provider-nop@stable
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: stable
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@stable
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable}
deployments:
- name: provider-nop@stable
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  replicas: 1
  controller: ProviderRevision/provider-nop@stable
services:
- {name: provider-nop, selects: provider-nop@stable, controller: ProviderRevision/provider-nop@stable}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@stable}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@stable}
`),
		Undecided: []Undecided{
			{Question: qRuntimeImage, Redact: WithoutDeploymentImages},
			{Question: qFetchByDigest, Redact: WithoutDigestRequests},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "resolves the tag again on every reconcile, and follows it", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Requests"}},
		},
	},
	"TagMovesWithAlways": {
		Reason:         "A package pulled with Always follows its tag to a new digest.",
		Classification: Keep,
		Evidence:       "Other Package Features: with packagePullPolicy Always the package manager checks the package's tag for a new digest.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:stable": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  packagePullPolicy: Always
`),
			Settle{},
			Push{Ref: "xpkg.crossplane.io/crossplane-contrib/provider-nop:stable", Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0"},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@stable#2
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: stable
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable#2
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@stable
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@stable#2
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable#2}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable#2}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable#2}
deployments:
- name: provider-nop@stable#2
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  replicas: 1
  controller: ProviderRevision/provider-nop@stable#2
services:
- {name: provider-nop, selects: provider-nop@stable#2, controller: ProviderRevision/provider-nop@stable#2}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@stable#2}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@stable#2}
`),
		Undecided: []Undecided{
			{Question: qRuntimeImage, Redact: WithoutDeploymentImages},
		},
	},
	"TagMovesMidChange": {
		Reason:         "A tag that moves while a package installs doesn't change what the package installs. The package manager pins the digest it first resolved.",
		Classification: CurrentBug,
		Evidence:       "Lock Revisions: each package is pinned to a digest. Decided: IfNotPresent sending a HEAD on every reconcile is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:stable": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			// The first pull of the tag sees v0.3.1. Every later pull sees
			// v0.4.0.
			PushAfter{Ref: "xpkg.crossplane.io/crossplane-contrib/provider-nop:stable", Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Pulls: 1},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@stable
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: stable
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@stable
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable}
deployments:
- name: provider-nop@stable
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  replicas: 1
  controller: ProviderRevision/provider-nop@stable
services:
- {name: provider-nop, selects: provider-nop@stable, controller: ProviderRevision/provider-nop@stable}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@stable}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@stable}
`),
		Undecided: []Undecided{
			{Question: qRuntimeImage, Redact: WithoutDeploymentImages},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "the package and revision controllers resolve the tag separately, so the revision named for one digest installs another, then a second revision replaces it", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
		},
	},
	"UnresolvableDependencyDoesNotBlockOtherRoots": {
		Reason:         "A dependency that can't be pulled holds back only the root that needs it. Other roots still get their dependencies.",
		Classification: CurrentBug,
		Evidence:       "Decided: one unresolvable dependency blocking resolution for the whole cluster is a bug. Goals: contain a broken package's failure to the change that introduced it.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-transitive-config1:v0.0.1":      "xpkg.crossplane.io/crossplane/e2e-transitive-config1:v0.0.1",
			"xpkg.crossplane.io/crossplane/e2e-transitive-dep1:v0.0.1":         "xpkg.crossplane.io/crossplane/e2e-transitive-dep1:v0.0.1",
			"xpkg.crossplane.io/crossplane/e2e-transitive-transitive:v0.0.1":   "xpkg.crossplane.io/crossplane/e2e-transitive-transitive:v0.0.1",
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Fail{Repository: "xpkg.crossplane.io/crossplane/e2e-transitive-dep1", Status: http.StatusForbidden},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: config-1
spec:
  package: xpkg.crossplane.io/crossplane/e2e-transitive-config1:v0.0.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Settle{},
		},
		// config-1 can't resolve its dependency, so planning holds it back.
		// It's new, so it doesn't install.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
packages:
- kind: Configuration
  name: config-1
  package: xpkg.crossplane.io/crossplane/e2e-transitive-config1:v0.0.1
  conditions:
  - {type: Installed, status: "False"}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevisionsOf("config-1")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Configuration", "config-1", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Configuration", "config-1")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "the Lock controller only tries the first missing dependency, so the unpullable one blocks the rest", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
		},
	},
	"FamilyProviderLeavesLockMidUpgrade": {
		Reason:         "Upgrading a provider family and a member in one step, where the user named the family provider something other than the name the package manager derives, doesn't install a second family provider.",
		Classification: CurrentBug,
		Evidence:       "Decided: duplicate providers and treating AlreadyExists as success are bugs. Issue 7880. Package Identity: identity ignores the name of the Provider.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.8.1":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: upbound-provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.8.1
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
`),
			Settle{},
			// Let the first request to resolve the new family provider's tag
			// through, then fail the rest for a while. In the current
			// package manager the package controller's request creates the
			// new family revision, and the revision controller's fails, so
			// the new revision can't take the old one's place in the Lock.
			Fail{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-family-aws", Reference: "v2.9.0", Status: http.StatusForbidden, After: 1},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: upbound-provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
`),
			Settle{},
			Restore{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-family-aws"},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: upbound-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-aws-account@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
deployments:
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  replicas: 1
  controller: ProviderRevision/upbound-provider-family-aws@v2.9.0
services:
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
secrets:
- {name: provider-aws-account-tls-client, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {name: provider-aws-account-tls-server, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {name: upbound-provider-family-aws-tls-client, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {name: upbound-provider-family-aws-tls-server, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
`),
		Divergences: map[string]Divergence{
			// Which of the two family providers wins control of the
			// family's CRDs, and so runs, is a race.
			CurrentPackageManager: {Reason: "the Lock controller sees the family missing from the Lock and installs it again under the derived name", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
		},
	},
	"DerivedNameTakenByAnotherRepository": {
		Reason:         "A dependency is satisfied by an installed package from another repository that defines every API the dependency defines, even when that package has the dependency's derived name.",
		Classification: CurrentBug,
		Evidence:       "Decided: the resolver treating AlreadyExists as success is a bug. Package Identity: a package from another repository that defines every API the dependency defines satisfies it.",
		Registry: map[string]string{
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":                "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: crossplane-contrib-provider-family-aws
spec:
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
`),
			Settle{},
		},
		// The Upbound family provider defines every API the Crossplane
		// Contrib family provider defines, so it satisfies the dependency.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/upbound/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
deployments:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  image: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: ProviderRevision/provider-aws-account@v2.9.0}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {name: provider-aws-account-tls-client, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {name: provider-aws-account-tls-server, controller: ProviderRevision/provider-aws-account@v2.9.0}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "the Lock controller tries to create the dependency, treats AlreadyExists as success, and the dependency is never satisfied", Differs: []string{"Packages", "Revisions", "Controllers", "Deployments"}},
		},
	},
	"TwoPackagesDefineSameAPI": {
		Reason:         "Installing a second package that defines the same APIs as an installed one is a conflict. The installed package keeps running and keeps control of its APIs.",
		Classification: CurrentBug,
		Evidence:       "Package Identity: two user-installed packages that define the same API conflict. Planning a Change: Installed is False while planning holds a change back. Decided: Installed staying True while a requested version is held back is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":               "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: upbound-provider-family-aws
spec:
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
`),
			Settle{},
		},
		// Planning holds back the Upbound family provider. It's new, so it
		// doesn't install, and has no runtime.
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False"}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: ProviderRevision/provider-family-aws@v2.9.0}
secrets:
- {name: provider-family-aws-tls-client, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {name: provider-family-aws-tls-server, controller: ProviderRevision/provider-family-aws@v2.9.0}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevisionsOf("upbound-provider-family-aws")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Provider", "upbound-provider-family-aws", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Provider", "upbound-provider-family-aws")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "installs the second package's revision, which can't take control of the APIs, and reports it Installed", Differs: []string{"Lock", "Packages", "Services", "Secrets"}},
		},
	},
	"FunctionRuntimeCrashloopsDuringUpgrade": {
		Reason:         "When an upgraded function's new runtime doesn't become ready, the old runtime keeps running.",
		Classification: CurrentBug,
		Evidence:       "Decided: tearing down the running revision before the new one works is a bug. Activating a Lock Revision: composite resources call the newest active function revision that reports Healthy, and the old revision stops after the LockRevision commits.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1", Rollout: RolloutCrashlooping},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
`),
			Settle{},
		},
		// The new runtime crashloops well within the ten minute deadline, so
		// the LockRevision is still activating: both revisions are active,
		// and the old one keeps serving.
		Want: MustParseState(`
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  conditions:
  - {type: Installed, status: "True"}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "False"}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
`),
		Undecided: []Undecided{
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Function", "function-dummy", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Function", "function-dummy")},
			{Question: qLockDuringActivation, Redact: WithoutLockEntriesOf("function-dummy")},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the old revision and deletes its Deployment as soon as the new revision exists", Differs: []string{"Revisions", "Deployments", "Services", "Secrets"}},
		},
	},
	"ProviderRuntimeNeverReady": {
		Question:       "The design aborts a LockRevision whose changed runtime isn't ready within ten minutes. The harness's stand-in kubelet reports a Deployment that will never be ready by setting Progressing to False with reason ProgressDeadlineExceeded at once. Should the LockRevision package manager treat that as the deadline, or expose its deadline so the harness can shorten it?",
		Reason:         "When an upgraded provider's new runtime never becomes ready, the package manager restores the old runtime and holds the change back.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready within ten minutes, the controller aborts the LockRevision and restores the old runtimes. Decided: tearing down the running revision before the new one works is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
`),
			Settle{},
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Rollout: RolloutNeverReady},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime and never restores it"},
		},
	},
	"UpgradeThatCannotApplyKeepsRunningRevision": {
		Reason:         "An upgrade whose objects the API server would reject is held back before anything changes. The running revision keeps running, and keeps control of its objects.",
		Classification: CurrentBug,
		Evidence:       "Planning a Change: planning dry-runs a server-side apply of every object a new package installs. Goals: change nothing until the whole change validates. Decided: tearing down the running revision before the new one works is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.5.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.5.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
			// v0.5.0 makes NopResource namespaced. A resource's scope is
			// immutable, so the API server rejects the new MRD.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.5.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.5.0
  conditions:
  - {type: Installed, status: "False"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: ProviderRevision/provider-nop@v0.4.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.4.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.4.0}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevision("provider-nop@v0.5.0")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Provider", "provider-nop", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Provider", "provider-nop")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the running revision, deletes its runtime, and leaves the provider's objects with no controller when the new revision can't apply them", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
		},
	},
	"DigestPinnedDependency": {
		Reason:         "A dependency pinned to a digest installs that digest.",
		Classification: Keep,
		Evidence:       "Choosing Versions: only the pinned digest satisfies a dependency pinned to a digest.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0": "xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0":  "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":  "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-digest
spec:
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
`),
			Settle{},
		},
		// The pinned digest is the one v0.2.0 points at.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
- name: depends-on-digest@v0.1.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.upbound.io/crossplane/e2e-depends-on-digest
  version: v0.1.0
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: 'sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48', type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  currentRevision: depends-on-digest@v0.1.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  currentRevision: crossplane-contrib-provider-nop@sha256:552a394a8acc
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.0
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
deployments:
- name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  image: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@sha256:552a394a8acc, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
`),
	},
	"DigestPinSatisfiesVersionConstraint": {
		Question: "When one root pins a dependency to a digest and another constrains it to a version, does the pinned digest satisfy the version constraint if the constraint's tag points at that digest? Here the digest is the one v0.2.1 points at, and the constraint is v0.2.1.",
		Reason:   "Two roots constrain the same dependency, one by digest and one by version.",
		Evidence: "Choosing Versions only says that only the pinned digest satisfies a dependency pinned to a digest.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1":          "xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1",
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-digest
spec:
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Settle{},
		},
	},
	"DigestPinExcludedByVersionConstraint": {
		Question: "Can a dependency the package manager installed by digest satisfy another root's version constraint? 'A root installed by digest alone has no version to check against' could mean it satisfies any constraint, as a package matched by API does, or none. Here the digest is the one v0.2.0 points at, and the constraint is >v0.2.0.",
		Reason:   "Two roots constrain the same dependency, one by digest and one by a version range that excludes the tag pointing at that digest.",
		Evidence: "Choosing Versions: only the pinned digest satisfies a dependency pinned to a digest, and a root installed by digest alone has no version to check against.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0":             "xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0",
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-digest
spec:
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
`),
			Settle{},
			// This version depends on provider-nop >v0.2.0. The pinned
			// digest is v0.2.0.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
`),
			Settle{},
		},
	},
	"ImageConfigRewrite": {
		Reason:         "An ImageConfig rewrite pulls a package and its dependencies from another registry, while the Lock and the packages keep their original sources.",
		Classification: Keep,
		Evidence:       "Planning a Change: the package manager fetches packages applying ImageConfigs. Keep: the Lock's format and contents.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-rewrite:v0.1.0":          "xpkg.crossplane.io/crossplane/e2e-rewrite:v0.1.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1beta1
kind: ImageConfig
metadata:
  name: rewrite
spec:
  matchImages:
  - prefix: registry.example.com
  rewriteImage:
    prefix: xpkg.crossplane.io
`),
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: e2e-rewrite
spec:
  package: registry.example.com/crossplane/e2e-rewrite:v0.1.0
`),
			Settle{},
		},
		// Nothing is published to registry.example.com. Everything comes from
		// xpkg.crossplane.io.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: registry.example.com/crossplane-contrib/provider-nop
  version: v0.4.0
- name: e2e-rewrite@v0.1.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: registry.example.com/crossplane/e2e-rewrite
  version: v0.1.0
  dependencies:
  - {package: registry.example.com/crossplane-contrib/provider-nop, constraints: v0.4.0, type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: e2e-rewrite
  package: registry.example.com/crossplane/e2e-rewrite:v0.1.0
  currentRevision: e2e-rewrite@v0.1.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: registry.example.com/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: crossplane-contrib-provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: e2e-rewrite@v0.1.0
  package: registry.example.com/crossplane/e2e-rewrite:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.4.0
  package: registry.example.com/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
deployments:
- name: crossplane-contrib-provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.4.0, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
`),
	},
	"ImageConfigPullSecret": {
		Reason:         "An ImageConfig pull secret lets the package manager pull a private dependency, and the dependency's runtime pull it too.",
		Classification: Keep,
		Evidence:       "Planning a Change: the package manager fetches packages applying ImageConfigs.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			RequireAuth{Repository: "xpkg.upbound.io/crossplane-contrib/provider-nop", Username: "harness", Password: "secret"},
			Apply(`
apiVersion: v1
kind: Secret
metadata:
  namespace: crossplane-system
  name: upbound-pull-secret
type: kubernetes.io/dockerconfigjson
stringData:
  .dockerconfigjson: '{"auths":{"xpkg.upbound.io":{"auth":"aGFybmVzczpzZWNyZXQ="}}}'
---
apiVersion: pkg.crossplane.io/v1beta1
kind: ImageConfig
metadata:
  name: upbound
spec:
  matchImages:
  - prefix: xpkg.upbound.io/crossplane-contrib
  registry:
    authentication:
      pullSecretRef:
        name: upbound-pull-secret
`),
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  pullSecrets: [upbound-pull-secret]
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
`),
	},
	"ExternalFunctionRevision": {
		Reason:         "A Composition that references a function by OCI reference gets a FunctionRevision and a Function with no source. Neither is a root, so the Lock doesn't record them.",
		Classification: DeliberateChange,
		Evidence:       "Other Package Features: a Function without spec.package isn't a root, and the revisions a Composition creates for it aren't part of any LockRevision. The Lock mirrors the active LockRevision.",
		Features:       []feature.Flag{features.EnableAlphaPipelineOCIReferences},
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0": "xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":           "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: composition-function-upgrade
spec:
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: composition-function-upgrade@v0.2.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade
  version: v0.2.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  currentRevision: composition-function-upgrade@v0.2.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Function
  name: crossplane-contrib-function-dummy
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "records the external FunctionRevision in the Lock",
				Want: new(MustParseState(`
lock:
- name: composition-function-upgrade@v0.2.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade
  version: v0.2.0
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  currentRevision: composition-function-upgrade@v0.2.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Function
  name: crossplane-contrib-function-dummy
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
`)),
			},
		},
	},
	"ExternalFunctionAdoptedByDependency": {
		Reason:         "A Function with the derived name and no source, created for a Composition, is adopted when a package later depends on it. The Lock records only the revision the package manager installed.",
		Classification: DeliberateChange,
		Evidence:       "Package Identity: a Function with the derived name and no spec.package gets adopted, as it does today. Other Package Features: the revisions a Composition creates aren't part of any LockRevision, and the Lock mirrors the active LockRevision.",
		Features:       []feature.Flag{features.EnableAlphaPipelineOCIReferences},
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0": "xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0",
			"xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0": "xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":           "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":           "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			// v0.2.0's Composition references function-dummy by OCI
			// reference.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: composition-function-upgrade
spec:
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
`),
			Settle{},
			// v0.1.0 depends on function-dummy v0.4.0, and its Composition
			// references the Function by name.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: composition-function-upgrade
spec:
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
`),
			Settle{},
		},
		// The Function keeps the external revision the v0.2.0 Composition
		// created, because the CompositionRevision that owns it remains.
		Want: MustParseState(`
lock:
- name: composition-function-upgrade@v0.1.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade
  version: v0.1.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/function-dummy, constraints: v0.4.0, apiVersion: pkg.crossplane.io/v1, kind: Function}
- name: crossplane-contrib-function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  currentRevision: composition-function-upgrade@v0.1.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Function
  name: crossplane-contrib-function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: crossplane-contrib-function-dummy@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.1.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Inactive
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
- name: crossplane-contrib-function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0, selects: crossplane-contrib-function-dummy@v0.4.0, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "records the external FunctionRevision in the Lock",
				Want: new(MustParseState(`
lock:
- name: composition-function-upgrade@v0.1.0
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade
  version: v0.1.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/function-dummy, constraints: v0.4.0, apiVersion: pkg.crossplane.io/v1, kind: Function}
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
- name: crossplane-contrib-function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  currentRevision: composition-function-upgrade@v0.1.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Function
  name: crossplane-contrib-function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: crossplane-contrib-function-dummy@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.1.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Inactive
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
- name: crossplane-contrib-function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0, selects: crossplane-contrib-function-dummy@v0.4.0, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
`)),
			},
		},
	},
	"DependencyUpgradedAutomatically": {
		Reason:         "When a root's new version needs a newer version of a dependency the package manager installed, the package manager upgrades the dependency to the lowest version that satisfies it.",
		Classification: DeliberateChange,
		Evidence:       "Choosing Versions: when a constraint excludes an installed dependency, it moves to the lowest newer version that satisfies every constraint. API Changes: dependency upgrades become the default.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.0": "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.0",
			"xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1": "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: upgrade-dependency-version
spec:
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: upgrade-dependency-version
spec:
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
- name: upgrade-dependency-version@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version
  version: v0.3.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.3.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  currentRevision: upgrade-dependency-version@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: crossplane-contrib-provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.0
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.0
  desiredState: Inactive
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "only upgrades dependencies with an alpha feature flag, so the configuration's new revision can't resolve its dependency",
				Want: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
- name: upgrade-dependency-version@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version
  version: v0.3.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.3.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  currentRevision: upgrade-dependency-version@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "False"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: crossplane-contrib-provider-nop@v0.3.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.0
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.0
  desiredState: Inactive
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.0, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
`)),
			},
		},
	},
	"DependencyNotDowngraded": {
		Reason:         "A root whose new version needs an older version of an installed dependency waits for a user to change the dependency. The package manager doesn't downgrade it.",
		Classification: DeliberateChange,
		Evidence:       "Choosing Versions: the package manager never downgrades a dependency except during a rollback; a root that needs an older version waits until a user changes that dependency. Decided: automatic dependency downgrades are a deliberate change.",
		Features:       []feature.Flag{features.EnableAlphaDependencyVersionUpgrades, features.EnableAlphaDependencyVersionDowngrades},
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			// Depends on provider-nop =v0.3.1.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1
`),
			Settle{},
			// Depends on provider-nop v0.2.1.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Settle{},
		},
		// Planning holds back the configuration's change, so v0.3.1 keeps
		// running.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
- name: depends-on-provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.3.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: =v0.3.1, apiVersion: pkg.crossplane.io/v1, kind: Provider}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  conditions:
  - {type: Installed, status: "False"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: crossplane-contrib-provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevision("depends-on-provider-nop@v0.2.1")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Configuration", "depends-on-provider-nop", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Configuration", "depends-on-provider-nop")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "downgrades the dependency when the downgrade feature flag is on",
				// The downgrade leaves the webhook configuration v0.3.1
				// added, which v0.2.1 doesn't have, with no controller.
				Want: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  conditions:
  - {type: Installed, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1
  desiredState: Inactive
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
`)),
			},
		},
	},
	"UserInstalledDependencyNotUpgraded": {
		Reason:         "A root that needs another version of a package the user installed conflicts with it. The package manager doesn't change the user's package.",
		Classification: DeliberateChange,
		Evidence:       "Choosing Versions: the package manager never changes the version of a user-installed package; a dependent that needs a version it doesn't satisfy is a conflict. Decided: the resolver rewriting spec.package on packages the user installed.",
		Features:       []feature.Flag{features.EnableAlphaDependencyVersionUpgrades},
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1": "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: cool-provider
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
			// Depends on provider-nop v0.3.1.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: upgrade-dependency-version
spec:
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
`),
			Settle{},
		},
		// The new root conflicts with the user's provider, so planning holds
		// it back. It's new, so it doesn't install.
		Want: MustParseState(`
lock:
- name: cool-provider@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  conditions:
  - {type: Installed, status: "False"}
- kind: Provider
  name: cool-provider
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: cool-provider@v0.3.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: cool-provider@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-cool-provider, controller: ProviderRevision/cool-provider@v0.3.0}
deployments:
- name: cool-provider@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  replicas: 1
  controller: ProviderRevision/cool-provider@v0.3.0
services:
- {name: cool-provider, selects: cool-provider@v0.3.0, controller: ProviderRevision/cool-provider@v0.3.0}
secrets:
- {name: cool-provider-tls-client, controller: ProviderRevision/cool-provider@v0.3.0}
- {name: cool-provider-tls-server, controller: ProviderRevision/cool-provider@v0.3.0}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevisionsOf("upgrade-dependency-version")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Configuration", "upgrade-dependency-version", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Configuration", "upgrade-dependency-version")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "rewrites the user's Provider to the version the dependent needs when the upgrade feature flag is on",
				Want: new(MustParseState(`
lock:
- name: cool-provider@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
- name: upgrade-dependency-version@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version
  version: v0.3.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.3.1, type: Provider}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  conditions:
  - {type: Installed, status: "True"}
- kind: Provider
  name: cool-provider
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: cool-provider@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: cool-provider@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: cool-provider@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-cool-provider, controller: ProviderRevision/cool-provider@v0.3.1}
deployments:
- name: cool-provider@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/cool-provider@v0.3.1
services:
- {name: cool-provider, selects: cool-provider@v0.3.1, controller: ProviderRevision/cool-provider@v0.3.1}
secrets:
- {name: cool-provider-tls-client, controller: ProviderRevision/cool-provider@v0.3.1}
- {name: cool-provider-tls-server, controller: ProviderRevision/cool-provider@v0.3.1}
`)),
			},
		},
	},
	"RevertedSpecReusesRevision": {
		Reason:         "Reverting a package's spec returns to the revision it had before, rather than creating a new one.",
		Classification: CurrentBug,
		Evidence:       "Amendment 4: revision names hash the digest plus the package spec, not the generation. Decided: revision names that hash the generation are a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: custom
spec: {}
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  revisionHistoryLimit: 0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  runtimeConfigRef:
    name: custom
  revisionHistoryLimit: 0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  runtimeConfigRef:
    name: default
  revisionHistoryLimit: 0
`),
			Settle{},
		},
		// A revisionHistoryLimit of zero keeps every revision, so the state
		// shows whether the revert created a new one.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: ProviderRevision
  name: provider-nop@v0.4.0+custom
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: ProviderRevision/provider-nop@v0.4.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.4.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.4.0}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "derives revision names from the generation, so the revert creates a third revision",
				Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"},
			},
		},
	},
	"ManualUpgradeKeepsRunningRevision": {
		Reason:         "Upgrading a package whose activation policy is Manual keeps the running revision until someone approves the new one, and reports Installed False meanwhile.",
		Classification: CurrentBug,
		Evidence:       "Approval and Rollback: a change to a package whose revisionActivationPolicy is Manual waits for approval. Planning a Change: Installed is False while the change awaits approval. Decided: tearing down the running revision before the new one works is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  revisionActivationPolicy: Manual
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  conditions:
  - {type: Installed, status: "False"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: ProviderRevision/provider-nop@v0.3.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.3.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.3.1}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevision("provider-nop@v0.4.0")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Provider", "provider-nop", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Provider", "provider-nop")},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "deactivates the running revision as soon as the new revision exists, whatever the activation policy, and records the inactive new revision in the Lock",
				Differs: []string{"Lock", "Revisions", "Controllers", "Deployments", "Services", "Secrets"},
			},
		},
	},
	"PausedPackage": {
		Reason:         "Changing a paused package changes nothing until it's unpaused.",
		Classification: Keep,
		Evidence:       "Keep: the crossplane.io/paused annotation is a convention every Crossplane controller honours, and the design doesn't change it.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    crossplane.io/paused: "true"
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
  - {type: Synced, status: "False"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: ProviderRevision/provider-nop@v0.3.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.3.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.3.1}
`),
	},
	"SkipDependencyResolution": {
		Reason:         "A root that skips dependency resolution installs without its dependencies.",
		Classification: Keep,
		Evidence:       "Other Package Features: a package with skipDependencyResolution is a root whose dependencies the package manager neither installs nor checks.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  skipDependencyResolution: true
`),
			Settle{},
		},
		Want: MustParseState(`
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
`),
		Undecided: []Undecided{
			{Question: qSkipDependencyLock, Redact: WithoutLockEntriesOf("depends-on-provider-nop")},
			{Question: qSkipDependencyLock, Redact: WithoutLockConditions},
		},
	},
	"CrossplaneVersionConstraintHoldsBackPackage": {
		Reason:         "A package whose Crossplane version constraint the running Crossplane doesn't satisfy is held back.",
		Classification: CurrentBug,
		Evidence:       "Planning a Change: planning checks each package's Crossplane version constraint, and Installed is False while planning holds a change back. Decided: Installed staying True while a requested version is held back is a bug.",
		Version:        "v1.11.0",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
		},
		Steps: []Step{
			// The family provider needs Crossplane >=v1.12.1-0.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
`),
			Settle{},
		},
		// Planning holds the provider back. It's new, so it doesn't install,
		// and has no runtime.
		Want: MustParseState(`
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False"}
`),
		Undecided: []Undecided{
			{Question: qHeldBackRevision, Redact: WithoutRevisionsOf("provider-family-aws")},
			{Question: qHeldBackHealthy, Redact: WithoutPackageCondition("Provider", "provider-family-aws", "Healthy")},
			{Question: qHeldBackCurrentRevision, Redact: WithoutCurrentRevision("Provider", "provider-family-aws")},
			{Question: qLockConditions, Redact: WithoutLockConditions},
		},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "installs a revision that reports the incompatibility, starts its runtime's Service, and reports the package Installed",
				Differs: []string{"Packages", "Services", "Secrets"},
			},
		},
	},
	"IgnoreCrossplaneConstraints": {
		Reason:         "A package that ignores Crossplane version constraints installs even when the running Crossplane doesn't satisfy its constraint.",
		Classification: Keep,
		Evidence:       "Package API: ignoreCrossplaneConstraints. The design doesn't change it.",
		Version:        "v1.11.0",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  ignoreCrossplaneConstraints: true
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: ProviderRevision/provider-family-aws@v2.9.0}
secrets:
- {name: provider-family-aws-tls-client, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {name: provider-family-aws-tls-server, controller: ProviderRevision/provider-family-aws@v2.9.0}
`),
	},
	"RevisionHistoryLimit": {
		Reason:         "Upgrading a package beyond its revision history limit keeps the revisions a retained LockRevision references.",
		Classification: DeliberateChange,
		Evidence:       "API Changes: revisionHistoryLimit doesn't remove revisions a retained LockRevision references. Lock Revisions: the package manager keeps the ten most recent LockRevisions.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  revisionHistoryLimit: 1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  revisionHistoryLimit: 1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  revisionHistoryLimit: 1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: ProviderRevision/provider-nop@v0.3.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.3.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.3.1}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "garbage collects the oldest revision beyond the limit",
				Want: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: ProviderRevision/provider-nop@v0.3.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.3.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.3.1}
`)),
			},
		},
	},
	"PackageCacheKeyCollision": {
		Reason:         "Upgrading to a package whose digest shares a prefix with the installed one installs the new package, not the cached old one.",
		Classification: CurrentBug,
		Evidence:       "Decided: package cache key collisions are a bug. The cache keys a package by its source and the first twelve characters of its digest, which include the sha256: prefix, so two digests that share five hex digits share a key.",
		Steps: []Step{
			// These variants were found with the find-cache-collision
			// command. Both digests start with sha256:716d4. v1.0.0 is
			// provider-nop v0.2.1, which has no webhook. v2.0.0 is
			// provider-nop v0.4.0, which does.
			PushVariant{
				Ref:         "xpkg.crossplane.io/acme/provider-nop:v1.0.0",
				Image:       "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
				Annotations: map[string]string{"harness.crossplane.io/variant": "329735"},
			},
			PushVariant{
				Ref:   "xpkg.crossplane.io/acme/provider-nop:v2.0.0",
				Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
			},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/acme/provider-nop:v1.0.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/acme/provider-nop:v2.0.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v2.0.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/acme/provider-nop
  version: v2.0.0
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/acme/provider-nop:v2.0.0
  currentRevision: provider-nop@v2.0.0
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ProviderRevision
  name: provider-nop@v1.0.0
  package: xpkg.crossplane.io/acme/provider-nop:v1.0.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v2.0.0
  package: xpkg.crossplane.io/acme/provider-nop:v2.0.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v2.0.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v2.0.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v2.0.0}
deployments:
- name: provider-nop@v2.0.0
  image: xpkg.crossplane.io/acme/provider-nop:v2.0.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v2.0.0
services:
- {name: provider-nop, selects: provider-nop@v2.0.0, controller: ProviderRevision/provider-nop@v2.0.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v2.0.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v2.0.0}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "finds v1.0.0's package in its cache under v2.0.0's key, and installs it again",
				Differs: []string{"Controllers"},
			},
		},
	},
	"RestartChangesNothing": {
		Reason:         "A restarted package manager resumes where it left off, and changes nothing that was settled.",
		Classification: Keep,
		Evidence:       "Other Package Features: a restarted Crossplane resumes where it left off.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
`),
			Settle{},
			Restart{},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
- name: function-dummy@v0.4.1
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.1
lockConditions:
- {type: Resolved, status: "True"}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True"}
  - {type: Healthy, status: "True"}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True"}
  - {type: RuntimeHealthy, status: "True"}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
`),
	},
}
