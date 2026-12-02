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
	"encoding/json"
	"flag"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"

	pkgcontroller "github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
`),
	},
	"DeleteProviderWaitsForObjects": {
		Reason:         "Deleting a provider whose APIs still hold objects leaves the provider running until they're gone.",
		Classification: DeliberateChange,
		Evidence:       "Decided: deleting a package waits, via a finalizer, until the CRDs it controls are empty.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Apply(`
apiVersion: nop.crossplane.io/v1alpha1
kind: NopResource
metadata:
  name: example
spec:
  forProvider: {}
`),
			Delete(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
`),
			Settle{},
		},
		Want: MustParseState(`
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the provider at once", Want: new(MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: ProviderRevision/provider-nop@v0.2.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.2.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.2.1}
`))},
		},
	},
	"DeleteProviderOnceObjectsAreGone": {
		Reason:         "Deleting a provider finishes once its APIs hold no objects.",
		Classification: DeliberateChange,
		Evidence:       "Decided: deleting a package waits, via a finalizer, until the CRDs it controls are empty.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Apply(`
apiVersion: nop.crossplane.io/v1alpha1
kind: NopResource
metadata:
  name: example
spec:
  forProvider: {}
`),
			Delete(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
`),
			Settle{},
			Delete(`
apiVersion: nop.crossplane.io/v1alpha1
kind: NopResource
metadata:
  name: example
`),
			Settle{},
		},
		Want: MustParseState(`
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed}
`),
		Divergences: map[string]Divergence{
			// The harness runs no garbage collector, so the deleted
			// provider's revision outlives it.
			CurrentPackageManager: {Reason: "keeps a revision in the Lock until the revision is deleted, rather than mirroring the packages that are installed", Want: new(MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: ProviderRevision/provider-nop@v0.2.1}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.2.1}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.2.1}
`))},
		},
	},
	"ProviderUsesItsDependenciesAPIs": {
		Reason:         "A provider may use the APIs of the providers it depends on, like its family provider's ProviderConfig.",
		Classification: DeliberateChange,
		Evidence:       "Decided: RBAC comes from LockRevision dependency edges, rather than from provider families.",
		RBAC:           true,
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
		},
		Steps: []Step{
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
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
grants:
- revision: crossplane-contrib-provider-family-aws@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - clusterproviderconfigs.aws.m.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-account@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-family-aws@v2.9.0, provider-aws-account@v2.9.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "grants every provider in a family the APIs of every other", Want: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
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
grants:
- revision: crossplane-contrib-provider-family-aws@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-account@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
`))},
		},
	},
	"ProviderReadsItsSiblingsAPIs": {
		Reason:         "A provider may read the APIs of the providers that share a dependency with it, so a family member can reference another member's resources. It may write only its own APIs and those of the providers it depends on.",
		Classification: DeliberateChange,
		Evidence:       "Decided, Amendment 1: a provider gets the APIs of the providers it depends on, and read access to the APIs of packages that share a dependency with it. Review findings H3 and R1.",
		RBAC:           true,
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0":     "xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
`),
			Settle{},
			// A sibling that arrives later grants provider-aws-account read
			// access to its APIs too.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sqs
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
`),
			Settle{},
		},
		// The family provider depends on nothing, and shares no dependency,
		// so it may use only its own APIs.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sqs@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sqs
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  currentRevision: provider-aws-sqs@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sqs@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
deployments:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: provider-aws-sqs@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0@sha256:f82996dc5587765aae43f636fe98faf044eeb71026960caa625dc5aba86b04ae
  replicas: 1
  controller: ProviderRevision/provider-aws-sqs@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs, selects: provider-aws-sqs@v2.9.0, controller: Provider/provider-aws-sqs}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs-tls-client, controller: Provider/provider-aws-sqs}
- {name: provider-aws-sqs-tls-server, controller: Provider/provider-aws-sqs}
grants:
- revision: crossplane-contrib-provider-family-aws@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - clusterproviderconfigs.aws.m.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-account@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
- revision: provider-aws-sqs@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - clusterproviderconfigs.aws.m.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - customresourcedefinitions.apiextensions.k8s.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-sqs@v2.9.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "grants every provider in a family the APIs of every other, to write", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sqs@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sqs
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  currentRevision: provider-aws-sqs@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sqs@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
deployments:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: provider-aws-sqs@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0@sha256:f82996dc5587765aae43f636fe98faf044eeb71026960caa625dc5aba86b04ae
  replicas: 1
  controller: ProviderRevision/provider-aws-sqs@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs, selects: provider-aws-sqs@v2.9.0, controller: Provider/provider-aws-sqs}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs-tls-client, controller: Provider/provider-aws-sqs}
- {name: provider-aws-sqs-tls-server, controller: Provider/provider-aws-sqs}
grants:
- revision: crossplane-contrib-provider-family-aws@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-account@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-sqs@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: create,get,list,patch,update,watch
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: get,list,watch
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
`))))},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "R1", Reason: "grants a provider the APIs of the providers it depends on, but not read access to its siblings' APIs", Got: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sqs@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sqs
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  currentRevision: provider-aws-sqs@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sqs@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queuepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredriveallowpolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queueredrivepolicies.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/queues.sqs.aws.upbound.io, controller: ProviderRevision/provider-aws-sqs@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
deployments:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: provider-aws-sqs@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sqs:v2.9.0@sha256:f82996dc5587765aae43f636fe98faf044eeb71026960caa625dc5aba86b04ae
  replicas: 1
  controller: ProviderRevision/provider-aws-sqs@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs, selects: provider-aws-sqs@v2.9.0, controller: Provider/provider-aws-sqs}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-sqs-tls-client, controller: Provider/provider-aws-sqs}
- {name: provider-aws-sqs-tls-server, controller: Provider/provider-aws-sqs}
grants:
- revision: crossplane-contrib-provider-family-aws@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: 'create,get,list,patch,update,watch'
    apis:
    - clusterproviderconfigs.aws.m.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
  - verbs: 'get,list,watch'
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-account@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: 'create,get,list,patch,update,watch'
    apis:
    - alternatecontacts.account.aws.m.upbound.io
    - alternatecontacts.account.aws.upbound.io
    - clusterproviderconfigs.aws.m.upbound.io
    - primarycontacts.account.aws.m.upbound.io
    - primarycontacts.account.aws.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - regions.account.aws.m.upbound.io
    - regions.account.aws.upbound.io
  - verbs: 'get,list,watch'
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
- revision: provider-aws-sqs@v2.9.0
  rules:
  - verbs: '*'
    apis:
    - configmaps
    - configmaps.coordination.k8s.io
    - configmaps.events.k8s.io
    - events
    - events.coordination.k8s.io
    - events.events.k8s.io
    - leases
    - leases.coordination.k8s.io
    - leases.events.k8s.io
    - secrets
    - secrets.coordination.k8s.io
    - secrets.events.k8s.io
  - verbs: 'create,get,list,patch,update,watch'
    apis:
    - clusterproviderconfigs.aws.m.upbound.io
    - providerconfigs.aws.m.upbound.io
    - providerconfigs.aws.upbound.io
    - providerconfigusages.aws.m.upbound.io
    - providerconfigusages.aws.upbound.io
    - queuepolicies.sqs.aws.m.upbound.io
    - queuepolicies.sqs.aws.upbound.io
    - queueredriveallowpolicies.sqs.aws.m.upbound.io
    - queueredriveallowpolicies.sqs.aws.upbound.io
    - queueredrivepolicies.sqs.aws.m.upbound.io
    - queueredrivepolicies.sqs.aws.upbound.io
    - queues.sqs.aws.m.upbound.io
    - queues.sqs.aws.upbound.io
  - verbs: 'get,list,watch'
    apis:
    - customresourcedefinitions.apiextensions.k8s.io
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-sqs@v2.9.0]}
`))}},
		},
	},
	"BreakingUpgradeAwaitsApproval": {
		Reason:         "An upgrade that removes a field from an API waits for approval, and the running version keeps running.",
		Classification: DeliberateChange,
		Evidence:       "Approval and Rollback: a LockRevision that makes a breaking schema change needs approval.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			// v0.3.0 makes conditions a map list, keyed by type, which Promote
			// applies and Expand doesn't.
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			// v0.3.0 removes spec.providerRef.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: AwaitingApproval}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.2.1]}
- {desiredState: Inactive, active: "False", reason: AwaitingApproval, locks: [provider-nop@v0.3.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "upgrades at once", Want: new(MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: ProviderRevision/provider-nop@v0.3.0}
secrets:
- {name: provider-nop-tls-client, controller: ProviderRevision/provider-nop@v0.3.0}
- {name: provider-nop-tls-server, controller: ProviderRevision/provider-nop@v0.3.0}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
`))},
		},
	},
	"ApprovedBreakingUpgrade": {
		Reason:         "Approving a LockRevision that removes a field from an API activates it, and the field goes.",
		Classification: Keep,
		Evidence:       "Approval and Rollback: a user approves a LockRevision by setting its desiredState to Active.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			// v0.3.0 makes conditions a map list, keyed by type, which Promote
			// applies and Expand doesn't.
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
			Approve{},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.0]}
`),
	},
	"ApprovedBreakingUpgradeRollsForward": {
		Reason:         "An approved upgrade that removes a field rolls forward when its runtime never becomes ready, rather than restoring a runtime its schema no longer fits. It keeps the removed field, because its runtime may need to convert objects that use it.",
		Classification: DeliberateChange,
		Evidence:       "Activating a Lock Revision: a LockRevision with approved breaking schema changes only rolls forward. If it fails it becomes active with the reason Degraded.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			// v0.3.0 makes conditions a map list, keyed by type, which Promote
			// applies and Expand doesn't.
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0", Rollout: RolloutNeverReady},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			AwaitLockRevision{Reason: "Degraded"},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "True", reason: Degraded, locks: [provider-nop@v0.3.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "replaces the schema at once, removing the field", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
`))))},
		},
	},
	"SchemaStaysExpandedDuringHandOff": {
		Reason:         "While a new runtime isn't ready yet, the API serves both the old version's fields and the new version's, with the old version's validation, so neither runtime's objects become invalid.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: activation expands each schema to serve both versions before handing runtimes over, and promotes the new schema only once the new runtime is ready.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			// v0.3.0 makes conditions a map list, keyed by type, which Promote
			// applies and Expand doesn't.
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0", Rollout: RolloutCrashlooping},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.2.1]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.3.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "replaces the schema and the runtime at once", Differs: []string{"Lock", "Controllers", "Fields"}},
		},
	},
	"ApprovedBreakingUpgradeWaitsForDeadline": {
		Reason:         "An approved upgrade that removes a field keeps waiting for a runtime that reports its rollout failed until the activation deadline, rather than rolling forward at once.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision, or rolls it forward if it can't abort. Review finding H1: no scenario showed the deadline being honoured.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		// Long enough that the scenario settles well before the deadline.
		ActivationDeadline: 2 * time.Minute,
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			// The new runtime's Deployment reports ProgressDeadlineExceeded
			// at once. That's the Deployment's deadline, not activation's.
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0", Rollout: RolloutNeverReady},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.2.1]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.3.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "replaces the schema and the runtime at once", Differs: []string{"Lock", "Controllers", "Fields"}},
		},
	},
	"RollbackReusesLockRevision": {
		Reason:         "Returning a package to the version it ran before returns to the earlier LockRevision, without resolving its tag again.",
		Classification: DeliberateChange,
		Evidence:       "Approval and Rollback: when the roots match an earlier LockRevision, the package manager activates it again.",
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
			Record{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
requests: []
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "resolves the tag again", Want: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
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
requests:
- "HEAD xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1"
`))},
		},
	},
	"ReplaceUpboundFamilyWithContrib": {
		Reason:         "Moving a provider from Upbound's repository to Crossplane Contrib's replaces the Upbound family provider it depended on with Crossplane Contrib's.",
		Classification: CurrentBug,
		Evidence:       "Moving From Upbound to Crossplane Contrib.",
		Registry: map[string]string{
			"xpkg.upbound.io/upbound/provider-aws-account:v2.9.0":               "xpkg.upbound.io/upbound/provider-aws-account:v2.9.0",
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":                "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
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
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0#2
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0#2
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0#2
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0#2}
deployments:
- name: crossplane-contrib-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0#2
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0#2
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0#2, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: Provider/upbound-provider-family-aws}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws-tls-client, controller: Provider/upbound-provider-family-aws}
- {name: upbound-provider-family-aws-tls-server, controller: Provider/upbound-provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-family-aws@v2.9.0, provider-aws-account@v2.9.0#2]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "installs Crossplane Contrib's family provider beside Upbound's, which keeps the family's APIs", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments"}},
		},
	},
	"ReturnFromContribToUpbound": {
		Reason:         "Moving a provider back from Crossplane Contrib's repository to Upbound's replaces Crossplane Contrib's family provider with Upbound's again, and stops Crossplane Contrib's.",
		Classification: CurrentBug,
		Evidence:       "Moving From Upbound to Crossplane Contrib. Replacement moves control of the installed package's CRDs to the dependency, and hands the runtimes over.",
		Registry: map[string]string{
			"xpkg.upbound.io/upbound/provider-aws-account:v2.9.0":               "xpkg.upbound.io/upbound/provider-aws-account:v2.9.0",
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":                "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":  "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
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
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/upbound/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.upbound.io/upbound/provider-family-aws, constraints: v2.9.0, type: Provider}
- name: upbound-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/upbound/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-aws-account
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0#2
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.upbound.io/upbound/provider-aws-account:v2.9.0@sha256:c553c998eeb1e36417a4cf40baf2837d143c8ca04bc96325873233189e4e2a65
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  image: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0@sha256:5457f69a027d65ecdcd1bfdd3fe1c1be9863e3548198173aea9da71bf7068062
  replicas: 1
  controller: ProviderRevision/upbound-provider-family-aws@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: Provider/upbound-provider-family-aws}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws-tls-client, controller: Provider/upbound-provider-family-aws}
- {name: upbound-provider-family-aws-tls-server, controller: Provider/upbound-provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-aws-account@v2.9.0, upbound-provider-family-aws@v2.9.0]}
starts: {provider-aws-account@v2.9.0: 2, upbound-provider-family-aws@v2.9.0: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "installs Crossplane Contrib's family provider beside Upbound's, and leaves both running", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
	},
	"TurnOnLockRevisions": {
		Reason:         "Turning LockRevisions on adopts what runs, then upgrades as usual. TurnOnLockRevisionsAdopts covers the state between.",
		Classification: Keep,
		Evidence:       "Migration: the package manager creates the first LockRevision from the active PackageRevisions, then upgrades as usual.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Switch{To: CurrentPackageManager},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Switch{To: LockRevisionsPackageManager},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.1]}
`),
	},
	"TurnOnLockRevisionsAdopts": {
		Reason:         "Turning LockRevisions on adopts what runs. Each package keeps the revision it runs, and each runtime restarts once to run its pinned digest.",
		Classification: Keep,
		Evidence:       "Migration: the package manager creates the first LockRevision from the active PackageRevisions. Each package keeps the revision it runs. Until a root changes, the package manager leaves packages as they are, though each runtime restarts once to run its pinned digest.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
		},
		Steps: []Step{
			Switch{To: CurrentPackageManager},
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
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Switch{To: LockRevisionsPackageManager},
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
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.0]}
`),
	},
	"TurnOffLockRevisions": {
		Reason:         "Turning LockRevisions off returns control to the package manager that ran before, which keeps running what LockRevisions installed, then upgrades as usual.",
		Classification: Keep,
		Evidence:       "Migration: turning the flag off returns control to the existing controllers, which find the Lock and the Deployments they expect.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Switch{To: LockRevisionsPackageManager},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Switch{To: CurrentPackageManager},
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
		// The current package manager names revisions differently, so it
		// replaces each revision with one that runs the same package. No
		// LockRevision keeps a finalizer, which nothing would remove now
		// (decision H-5).
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.2.1#2
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
- name: depends-on-provider-nop@v0.2.1#2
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1#2
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1#2
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Inactive
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1#2
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1#2
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1#2}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1#2}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1#2
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1#2
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1#2, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
`),
	},
	"TurnLockRevisionsOnOffOn": {
		Reason:         "Turning LockRevisions on again adopts what the package manager that ran in between changed.",
		Classification: Keep,
		Evidence:       "Migration: the package manager creates a LockRevision from the active PackageRevisions and the Lock.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Switch{To: CurrentPackageManager},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Switch{To: LockRevisionsPackageManager},
			Settle{},
			Switch{To: CurrentPackageManager},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
`),
			Settle{},
			Switch{To: LockRevisionsPackageManager},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
`),
	},
	"UpgradeStopsOldRuntimeBeforeStartingNew": {
		Reason:         "Upgrading a provider stops its old runtime before it starts the new one, so two copies of the provider never run at once, even when the old one is slow to stop.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: when either revision lacks the SafeHandoff capability, the controller stops the old Deployment before starting the new one. Neither provider-nop revision has it.",
		Pods:           true,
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
			StopAfter{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1", After: 5 * time.Second},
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
		// No overlaps: provider-nop never ran two revisions at once.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime and creates the new one at once, so they run together while the old one stops", Differs: []string{"Overlaps"}},
		},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@stable
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable}
deployments:
- name: provider-nop@stable
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@stable
services:
- {name: provider-nop, selects: provider-nop@stable, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@stable]}
`),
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable#2
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable#2}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable#2}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable#2}
deployments:
- name: provider-nop@stable#2
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@stable#2
services:
- {name: provider-nop, selects: provider-nop@stable#2, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@stable#2]}
`),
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  currentRevision: provider-nop@stable
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@stable
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@stable}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@stable}
deployments:
- name: provider-nop@stable
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:stable@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@stable
services:
- {name: provider-nop, selects: provider-nop@stable, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@stable]}
`),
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: config-1
  package: xpkg.crossplane.io/crossplane/e2e-transitive-config1:v0.0.1
  conditions:
  - {type: Installed, status: "False", reason: UnpackingPackage}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "the Lock controller only tries the first missing dependency, so the unpullable one blocks the rest", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "decision H-1", Reason: "reports the held back root's Installed reason as Conflict rather than UnpackingPackage, because only the root's own fetch failure counts as unpacking", Redact: redact(func(s *State) { withoutConditionReason(s, "Configuration", "config-1", "Installed") })}},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/upbound-provider-family-aws@v2.9.0
services:
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: Provider/upbound-provider-family-aws}
secrets:
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: upbound-provider-family-aws-tls-client, controller: Provider/upbound-provider-family-aws}
- {name: upbound-provider-family-aws-tls-server, controller: Provider/upbound-provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-aws-account@v2.9.0, upbound-provider-family-aws@v2.9.0]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: crossplane-contrib-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: crossplane-contrib-provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: crossplane-contrib-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0@sha256:5457f69a027d65ecdcd1bfdd3fe1c1be9863e3548198173aea9da71bf7068062
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
services:
- {name: crossplane-contrib-provider-family-aws, selects: crossplane-contrib-provider-family-aws@v2.9.0, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
secrets:
- {name: crossplane-contrib-provider-family-aws-tls-client, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: crossplane-contrib-provider-family-aws-tls-server, controller: Provider/crossplane-contrib-provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-family-aws@v2.9.0, provider-aws-account@v2.9.0]}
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "installs the second package's revision, which can't take control of the APIs, and reports it Installed", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Services", "Secrets"}},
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
		Want: MustParseState(`lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [function-dummy@v0.4.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the old revision and deletes its Deployment as soon as the new revision exists", Differs: []string{"Lock", "Packages", "Revisions", "Deployments", "Services", "Secrets"}},
		},
	},
	"ProviderRuntimeNeverReady": {
		Reason:         "When an upgraded provider's new runtime never becomes ready, the package manager restores the old runtime and holds the change back.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready within ten minutes, the controller aborts the LockRevision and restores the old runtimes. Decided: tearing down the running revision before the new one works is a bug.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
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
			AwaitLockRevision{Reason: "Failed"},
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
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		// currentRevision names the revision for the package's spec once one
		// exists, even though activating it failed.
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-nop") })}},
		},
	},
	"ProviderRuntimeWaitsForDeadline": {
		Reason:         "An upgraded provider whose new runtime reports its rollout failed keeps activating until the activation deadline, rather than aborting at once.",
		Classification: DeliberateChange,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision. Review finding H1: no scenario showed the deadline being honoured.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		// Long enough that the scenario settles well before the deadline.
		ActivationDeadline: 2 * time.Minute,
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
			// The new runtime's Deployment reports ProgressDeadlineExceeded
			// at once. That's the Deployment's deadline, not activation's.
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
		// Neither revision declares SafeHandoff, so the old runtime has
		// stopped. The webhook configuration is one of the objects activation
		// applies after the handoff, so the old revision still controls it.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.4.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "has no activation to wait for. It records the new revision in the Lock and moves every object to it at once", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: provider-nop@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
`))))},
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.5.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the running revision, deletes its runtime, and leaves the provider's objects with no controller when the new revision can't apply them", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets"}},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  currentRevision: depends-on-digest@v0.1.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  currentRevision: crossplane-contrib-provider-nop@sha256:552a394a8acc
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.0
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
deployments:
- name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  image: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@sha256:552a394a8acc, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@sha256:552a394a8acc, depends-on-digest@v0.1.0]}
`),
	},
	"DigestPinSatisfiesVersionConstraint": {
		Classification: DeliberateChange,
		Reason:         "Two roots constrain the same dependency, one by digest and one by version.",
		Evidence:       "Choosing Versions: only the pinned digest satisfies a dependency pinned to a digest. Decided: a dependency installed by digest alone satisfies version constraints without checking them.",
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
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
- name: depends-on-digest@v0.1.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.upbound.io/crossplane/e2e-depends-on-digest
  version: v0.1.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904, type: Provider}
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1
  currentRevision: depends-on-digest@v0.1.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  currentRevision: crossplane-contrib-provider-nop@sha256:ecc25c121431
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.1
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
deployments:
- name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  image: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@sha256:ecc25c121431, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@sha256:ecc25c121431, depends-on-digest@v0.1.1, depends-on-provider-nop@v0.2.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "reports the dependent unhealthy, because it checks the version constraint against a dependency installed by digest",
				Want: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
- name: depends-on-digest@v0.1.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.upbound.io/crossplane/e2e-depends-on-digest
  version: v0.1.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904, type: Provider}
- name: depends-on-provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.2.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1
  currentRevision: depends-on-digest@v0.1.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  currentRevision: crossplane-contrib-provider-nop@sha256:ecc25c121431
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.1
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
deployments:
- name: crossplane-contrib-provider-nop@sha256:ecc25c121431
  image: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@sha256:ecc25c121431, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
- {name: crossplane-contrib-provider-nop-tls-server, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:ecc25c121431}
`)),
			},
		},
	},
	"DigestPinExcludedByVersionConstraint": {
		Classification: DeliberateChange,
		Reason:         "Two roots constrain the same dependency, one by digest and one by a version range that excludes the tag pointing at that digest.",
		Evidence:       "Choosing Versions: only the pinned digest satisfies a dependency pinned to a digest, and a root installed by digest alone has no version to check against. Decided: a dependency installed by digest alone satisfies version constraints without checking them.",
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
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48, type: Provider}
- name: depends-on-provider-nop@v0.2.0-gt
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.0-gt
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: '>v0.2.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  currentRevision: depends-on-digest@v0.1.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  currentRevision: depends-on-provider-nop@v0.2.0-gt
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  currentRevision: crossplane-contrib-provider-nop@sha256:552a394a8acc
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.0
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.0-gt
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc}
deployments:
- name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  image: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@sha256:552a394a8acc
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@sha256:552a394a8acc, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@sha256:552a394a8acc, depends-on-digest@v0.1.0, depends-on-provider-nop@v0.2.0-gt]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason: "reports the dependent unhealthy, because it checks the version constraint against a dependency installed by digest",
				Want: new(MustParseState(`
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
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48, type: Provider}
- name: depends-on-provider-nop@v0.2.0-gt
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.0-gt
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: '>v0.2.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-digest
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  currentRevision: depends-on-digest@v0.1.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  currentRevision: depends-on-provider-nop@v0.2.0-gt
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  currentRevision: crossplane-contrib-provider-nop@sha256:552a394a8acc
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-digest@v0.1.0
  package: xpkg.upbound.io/crossplane/e2e-depends-on-digest:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.0-gt
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@sha256:552a394a8acc
  package: xpkg.upbound.io/crossplane-contrib/provider-nop@sha256:552a394a8accd2b4d37fc5858abe93d311e727eafb3c00636e11c72572873e48
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
`)),
			},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: e2e-rewrite
  package: registry.example.com/crossplane/e2e-rewrite:v0.1.0
  currentRevision: e2e-rewrite@v0.1.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: registry.example.com/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: crossplane-contrib-provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: e2e-rewrite@v0.1.0
  package: registry.example.com/crossplane/e2e-rewrite:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.4.0
  package: registry.example.com/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0}
deployments:
- name: crossplane-contrib-provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.4.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.4.0, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.4.0, e2e-rewrite@v0.1.0]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  pullSecrets: [upbound-pull-secret]
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  currentRevision: composition-function-upgrade@v0.2.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Function
  name: crossplane-contrib-function-dummy
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: CustomResourceDefinition/upgradefns.example.org, controller: CompositeResourceDefinition/upgradefns.example.org}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [composition-function-upgrade@v0.2.0]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  currentRevision: composition-function-upgrade@v0.2.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Function
  name: crossplane-contrib-function-dummy
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.2.0}
- {object: CustomResourceDefinition/upgradefns.example.org, controller: CompositeResourceDefinition/upgradefns.example.org}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  currentRevision: composition-function-upgrade@v0.1.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Function
  name: crossplane-contrib-function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: crossplane-contrib-function-dummy@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.1.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Inactive
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: CustomResourceDefinition/upgradefns.example.org, controller: CompositeResourceDefinition/upgradefns.example.org}
deployments:
- name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb
- name: crossplane-contrib-function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0
services:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, selects: crossplane-contrib-function-dummy@sha256:b8a8590f61fb, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0, selects: crossplane-contrib-function-dummy@v0.4.0, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
secrets:
- {name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@sha256:b8a8590f61fb}
- {name: crossplane-contrib-function-dummy@v0.4.0-tls-server, controller: FunctionRevision/crossplane-contrib-function-dummy@v0.4.0}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [composition-function-upgrade@v0.1.0, crossplane-contrib-function-dummy@v0.4.0]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: composition-function-upgrade
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  currentRevision: composition-function-upgrade@v0.1.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Function
  name: crossplane-contrib-function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: crossplane-contrib-function-dummy@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.1.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.1.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: composition-function-upgrade@v0.2.0
  package: xpkg.crossplane.io/crossplane/e2e-composition-function-upgrade:v0.2.0
  desiredState: Inactive
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@sha256:b8a8590f61fb
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: crossplane-contrib-function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CompositeResourceDefinition/upgradefns.example.org, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: Composition/upgradefn-composition, controller: ConfigurationRevision/composition-function-upgrade@v0.1.0}
- {object: CustomResourceDefinition/upgradefns.example.org, controller: CompositeResourceDefinition/upgradefns.example.org}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  currentRevision: upgrade-dependency-version@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: crossplane-contrib-provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.3.1, upgrade-dependency-version@v0.3.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  currentRevision: upgrade-dependency-version@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: crossplane-contrib-provider-nop@v0.3.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: crossplane-contrib-provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.3.1, depends-on-provider-nop@v0.3.1]}
`),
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
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: cool-provider
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: cool-provider@v0.3.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: cool-provider@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/cool-provider@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-cool-provider, controller: ProviderRevision/cool-provider@v0.3.0}
deployments:
- name: cool-provider@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/cool-provider@v0.3.0
services:
- {name: cool-provider, selects: cool-provider@v0.3.0, controller: Provider/cool-provider}
secrets:
- {name: cool-provider-tls-client, controller: Provider/cool-provider}
- {name: cool-provider-tls-server, controller: Provider/cool-provider}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [cool-provider@v0.3.0]}
`),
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
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: upgrade-dependency-version
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  currentRevision: upgrade-dependency-version@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: cool-provider
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: cool-provider@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
starts: {provider-nop@v0.4.0: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "derives revision names from the generation, so the revert creates a third revision",
				Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "False", reason: AwaitingApproval}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Inactive, active: "False", reason: AwaitingApproval, locks: [provider-nop@v0.4.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "deactivates the running revision as soon as the new revision exists, whatever the activation policy, and records the inactive new revision in the Lock",
				Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments"},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Synced, status: "False", reason: ReconcilePaused}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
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
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [depends-on-provider-nop@v0.2.1]}
`),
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
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {
				Reason:  "installs a revision that reports the incompatibility, starts its runtime's Service, and reports the package Installed",
				Differs: []string{"LockConditions", "Packages", "Revisions", "Services", "Secrets"},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0]}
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
			// v0.3.0 removes a field from v0.2.1's schema, so the
			// LockRevision package manager needs the change approved.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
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
		Classification: Keep,
		Evidence:       "Decided: package cache key collisions are a bug. The cache used to key a package by its source and the first twelve characters of its digest, which include the sha256: prefix, so two digests that share five hex digits shared a key. It now keys a package by its full digest.",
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
  annotations:
    # v2.0.0 removes a field from v1.0.0's schema.
    pkg.crossplane.io/approve-breaking-changes: v2.0.0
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/acme/provider-nop:v2.0.0
  currentRevision: provider-nop@v2.0.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v2.0.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v2.0.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v2.0.0}
deployments:
- name: provider-nop@v2.0.0
  image: xpkg.crossplane.io/acme/provider-nop:v2.0.0@sha256:716d4acb3eedb82578b204f58d5e76c9d76b6016cd2170fc1bf74e698bce696e
  replicas: 1
  controller: ProviderRevision/provider-nop@v2.0.0
services:
- {name: provider-nop, selects: provider-nop@v2.0.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v2.0.0]}
`),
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.1]}
`),
	},
	"InstalledPackageNoLongerServed": {
		Reason:         "An installed package the registry no longer serves doesn't hold back changes to other roots, and still reports that it's installed.",
		Classification: CurrentBug,
		Evidence:       "Goals: contain a broken package's failure to the change that introduced it. Planning a Change: Installed is False while planning holds a change back. Decided: packagePullPolicy IfNotPresent sending a registry HEAD on every reconcile is a bug. Review finding P1: an installed digest the registry stops serving, for example because of a retention policy, while the package cache is empty after Crossplane's pod moves.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1":   "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Fail{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-nop", Status: http.StatusNotFound},
			Restart{EmptyCache: true},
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
		// provider-nop keeps running (decision H-11). Only its health is
		// undecided.
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.1
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.1
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1, provider-nop@v0.3.1]}
`),
		Undecided: []Undecided{{
			Question: "What health does a running revision report when the registry no longer serves its package, so the package manager can't fetch it to check what it installed?",
			Redact: redact(func(s *State) {
				withoutConditions(s, "ProviderRevision", "provider-nop@v0.3.1")
				withoutCondition(s, "Provider", "provider-nop", "Healthy")
			}),
		}},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "asks the registry about the installed package again, and reports it unpacking when the registry doesn't serve it", Differs: []string{"Packages"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P1", Reason: "fetches and checks every installed package again whenever it plans, and holds back every change when one fails", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-nop@v0.3.1]}
`))}},
		},
	},
	"CrossplaneVersionChangeExcludesInstalledPackage": {
		Reason:         "A Crossplane version that an installed package's constraint excludes doesn't hold back changes to other roots.",
		Classification: Keep,
		Evidence:       "Goals: contain a broken package's failure to the change that introduced it. Review finding P1: a Crossplane upgrade an installed package's constraint excludes.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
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
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Restart{Version: "v1.11.0"},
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
		// The family provider keeps running (decision H-11). Only its health is
		// undecided.
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.1
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.1
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1, provider-family-aws@v2.9.0]}
`),
		Undecided: []Undecided{{
			Question: "What health does a running revision, and its runtime, report once Crossplane no longer satisfies its package's constraint?",
			Redact: redact(func(s *State) {
				withoutConditions(s, "ProviderRevision", "provider-family-aws@v2.9.0")
				withoutCondition(s, "Provider", "provider-family-aws", "Healthy")
			}),
		}},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P1", Reason: "checks every installed package's Crossplane constraint again whenever it plans, and holds back every change when one fails", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-family-aws@v2.9.0]}
`))}},
		},
	},
	"UnservedPackageCanBeUpgraded": {
		Reason:         "An installed package whose digest the registry no longer serves can still be upgraded to one it does.",
		Classification: Keep,
		Evidence:       "Goals: contain a broken package's failure to the change that introduced it. Review finding P1: one installed package that can't be planned blocks every change, including its own fix.",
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
			// The registry stops serving v0.3.1's digest, and Crossplane's
			// pod moves, emptying the package cache.
			Fail{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-nop", Reference: "sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6", Status: http.StatusNotFound},
			Restart{EmptyCache: true},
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
`),
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P1", Reason: "fetches every installed package again whenever it plans, and holds back every change when one fails, including the upgrade away from it", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "False", reason: UnpackingPackage}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
`))}},
		},
	},
	"ExcludedPackageCanIgnoreCrossplaneConstraints": {
		Reason:         "An installed package whose Crossplane constraint a Crossplane upgrade excludes can be told to ignore the constraint.",
		Classification: Keep,
		Evidence:       "Goals: contain a broken package's failure to the change that introduced it. Lock Revisions: a PackageRevision's name hashes the digest and the settings it records, so a change of settings is a new revision. Review finding P1: setting ignoreCrossplaneConstraints on the package is itself held back.",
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
			Restart{Version: "v1.11.0"},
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
		// The new setting is a new revision of the same package, which
		// the second revision's name, provider-family-aws@v2.9.0#2, is.
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0#2
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0#2
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0#2
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0#2}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0#2}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0#2}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0#2}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0#2}
deployments:
- name: provider-family-aws@v2.9.0#2
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0#2
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0#2, controller: Provider/provider-family-aws}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0#2]}
`),
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P1", Reason: "plans what's installed with the settings it was installed with, so it checks the package's constraint again and holds back the change that ignores it", Got: new(MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0]}
`))}},
		},
	},
	"AdoptedDuplicateDoesNotBlockChanges": {
		Reason:         "Turning LockRevisions on where two packages from different repositories define the same APIs doesn't hold back changes to other roots. The copy that doesn't control the APIs reports a conflict.",
		Classification: Keep,
		Evidence:       "Migration: where the cluster already has two copies of a provider, dependencies resolve to the copy that controls the CRDs, while the other copy reports a conflict. Goals: contain a broken package's failure to the change that introduced it. Review finding P1: adoption locks both copies.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":               "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Switch{To: CurrentPackageManager},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			// The current package manager installs this copy too, but it
			// can't take control of the family's CRDs.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: upbound-provider-family-aws
spec:
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
`),
			Settle{},
			Switch{To: LockRevisionsPackageManager},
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
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1, provider-family-aws@v2.9.0]}
`),
		Undecided: []Undecided{{
			Question: "Does the copy of a provider that doesn't control its APIs keep running after LockRevisions adopt the other copy, and what health does it report?",
			Redact: redact(func(s *State) {
				for i := range s.Revisions {
					if s.Revisions[i].Name == "upbound-provider-family-aws@v2.9.0" {
						s.Revisions[i].DesiredState = ""
					}
				}
				withoutConditions(s, "ProviderRevision", "upbound-provider-family-aws@v2.9.0")
				withoutCondition(s, "Provider", "upbound-provider-family-aws", "Healthy")
				withoutRuntime(s, "upbound-provider-family-aws")
			}),
		}},
		// Both runs end with the LockRevision package manager.
		ExpectedFailures: map[string][]ExpectedFailure{
			CurrentPackageManager: {{Finding: "P1", Reason: "adoption locks both copies, so planning fails for every change", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/upbound/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  image: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0@sha256:5457f69a027d65ecdcd1bfdd3fe1c1be9863e3548198173aea9da71bf7068062
  replicas: 1
  controller: ProviderRevision/upbound-provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: Provider/upbound-provider-family-aws}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
- {name: upbound-provider-family-aws-tls-client, controller: Provider/upbound-provider-family-aws}
- {name: upbound-provider-family-aws-tls-server, controller: Provider/upbound-provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-family-aws@v2.9.0, upbound-provider-family-aws@v2.9.0]}
`))}},
			LockRevisionsPackageManager: {{Finding: "P1", Reason: "adoption locks both copies, so planning fails for every change", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/upbound/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  currentRevision: upbound-provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: upbound-provider-family-aws@v2.9.0
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/upbound-provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
- name: upbound-provider-family-aws@v2.9.0
  image: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0@sha256:5457f69a027d65ecdcd1bfdd3fe1c1be9863e3548198173aea9da71bf7068062
  replicas: 1
  controller: ProviderRevision/upbound-provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
- {name: upbound-provider-family-aws, selects: upbound-provider-family-aws@v2.9.0, controller: Provider/upbound-provider-family-aws}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
- {name: upbound-provider-family-aws-tls-client, controller: Provider/upbound-provider-family-aws}
- {name: upbound-provider-family-aws-tls-server, controller: Provider/upbound-provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-family-aws@v2.9.0, upbound-provider-family-aws@v2.9.0]}
`))}},
		},
	},
	"HeldBackRootStaysHeldWhileAnotherActivates": {
		Reason:         "A root planning held back keeps reporting why while another root's change activates.",
		Classification: CurrentBug,
		Evidence:       "Planning a Change: Installed is False while planning holds a change back. API Changes: the Lock reports ResolutionFailed while planning holds back any root. Review finding P4.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.upbound.io/upbound/provider-family-aws:v2.9.0":               "xpkg.upbound.io/upbound/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			// Defines the same APIs as the installed family provider.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: upbound-provider-family-aws
spec:
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
`),
			Settle{},
			// Keep the function's LockRevision activating, well within the
			// deadline.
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
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False", reason: Conflict}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-family-aws@v2.9.0]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [function-dummy@v0.4.1, provider-family-aws@v2.9.0]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "installs the second family provider's revision, which can't take control of the APIs, and deletes the old function runtime as soon as the new revision exists", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Deployments", "Services", "Secrets"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P4", Reason: "only knows which roots it held back while it plans, so during activation the held back root reports it's waiting to be planned and the Lock reports resolution succeeded", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: upbound-provider-family-aws
  package: xpkg.upbound.io/upbound/provider-family-aws:v2.9.0
  conditions:
  - {type: Installed, status: "False", reason: UnpackingPackage}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-family-aws@v2.9.0]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [function-dummy@v0.4.1, provider-family-aws@v2.9.0]}
`))}},
		},
	},
	"RollbackOfManualPackageAwaitsApproval": {
		Reason:         "Returning a package whose activation policy is Manual to an earlier version waits for approval, like any other change to it.",
		Classification: CurrentBug,
		Evidence:       "Approval and Rollback: a LockRevision waits for approval when it changes a package whose revisionActivationPolicy is Manual. Review finding P5.",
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
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  revisionActivationPolicy: Manual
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: AwaitingApproval}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0]}
- {desiredState: Inactive, active: "False", reason: AwaitingApproval, locks: [provider-nop@v0.3.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the running revision as soon as the package's spec changes, whatever the activation policy", Differs: []string{"Lock", "Packages", "Revisions", "Controllers", "Deployments"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P5", Reason: "reuses the earlier LockRevision as approved without checking the package's activation policy", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
starts: {provider-nop@v0.3.1: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
`))}},
		},
	},
	"RollbackPastBreakingChangeAwaitsApproval": {
		Reason:         "Returning a package to a version from before an approved breaking schema change waits for approval again.",
		Classification: DeliberateChange,
		Evidence:       "Approval and Rollback: rolling back past an approved breaking change needs approval again. The approve-breaking-changes annotation approves breaking changes caused by moving the root to the version it names. Review finding P5.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			// v0.3.0 removes spec.providerRef.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
			// v0.2.1 doesn't have spec.managementPolicies. The annotation
			// still approves only moving to v0.3.0.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: AwaitingApproval}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.0]}
- {desiredState: Inactive, active: "False", reason: AwaitingApproval, locks: [provider-nop@v0.2.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "has no approval, so it rolls back at once and replaces the schema with the old version's", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
`))))},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P5", Reason: "reuses the earlier LockRevision as approved, and records no schema changes for it, so nothing needs approval", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
deployments:
- name: provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.2.1
services:
- {name: provider-nop, selects: provider-nop@v0.2.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
starts: {provider-nop@v0.2.1: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.2.1]}
`))}},
		},
	},
	"DeletingRootKeepsDependencyVersion": {
		Reason:         "Deleting a root that needed a newer version of a dependency leaves the dependency at that version, rather than returning to the LockRevision from before the root was installed.",
		Classification: DeliberateChange,
		Evidence:       "Other Package Features: dependencies remain installed after the roots that needed them go away. Choosing Versions: the package manager never downgrades a dependency except during a rollback. Review finding P6.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt",
			"xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1": "xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0":              "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Steps: []Step{
			// Depends on provider-nop >v0.2.0. The newest is v0.3.0.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
`),
			Settle{},
			// Depends on provider-nop v0.3.1, which moves the dependency.
			Push{Ref: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1", Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1"},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: upgrade-dependency-version
spec:
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
`),
			Settle{},
			Delete(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: upgrade-dependency-version
`),
			Settle{},
		},
		// The harness runs no garbage collector, so the deleted
		// configuration's revision outlives it.
		Want: MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
- name: depends-on-provider-nop@v0.2.0-gt
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.0-gt
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: '>v0.2.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  currentRevision: depends-on-provider-nop@v0.2.0-gt
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: crossplane-contrib-provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.0-gt
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Inactive
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.3.1, depends-on-provider-nop@v0.2.0-gt]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "only upgrades dependencies with an alpha feature flag, so it never moves the dependency, and keeps the deleted configuration's revision in the Lock until the revision is deleted", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
- name: depends-on-provider-nop@v0.2.0-gt
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.0-gt
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: '>v0.2.0', type: Provider}
- name: upgrade-dependency-version@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version
  version: v0.3.1
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: v0.3.1, type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  currentRevision: depends-on-provider-nop@v0.2.0-gt
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: crossplane-contrib-provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.0-gt
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.0, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
`))))},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P6", Reason: "ignores the deleted root when it looks for a LockRevision to return to, so it reuses the one from before the root was installed and downgrades the dependency", Got: new(MustParseState(`
lock:
- name: crossplane-contrib-provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
- name: depends-on-provider-nop@v0.2.0-gt
  apiVersion: pkg.crossplane.io/v1
  kind: Configuration
  source: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop
  version: v0.2.0-gt
  dependencies:
  - {package: xpkg.upbound.io/crossplane-contrib/provider-nop, constraints: '>v0.2.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  currentRevision: depends-on-provider-nop@v0.2.0-gt
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: crossplane-contrib-provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.0-gt
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.0-gt
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ConfigurationRevision
  name: upgrade-dependency-version@v0.3.1
  package: xpkg.crossplane.io/crossplane/e2e-upgrade-dependency-version:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.3.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-crossplane-contrib-provider-nop, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0}
deployments:
- name: crossplane-contrib-provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.3.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.3.0, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
starts: {crossplane-contrib-provider-nop@v0.3.0: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.3.0, depends-on-provider-nop@v0.2.0-gt]}
`))}},
		},
	},
	"FailedChangeToInstalledDependencyIsHeldBack": {
		Reason:         "When a change to a package the package manager installed fails to activate, the package manager restores it and holds the change back, rather than retrying it forever.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision, restores the old runtimes, and holds back the change that introduced the failing packages. Review finding P3.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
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
			// The package manager installed this provider. Editing its
			// runtimeConfigRef leaves it installed by the package manager.
			// Nothing can run it with a runtime config that doesn't exist.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: crossplane-contrib-provider-nop
spec:
  runtimeConfigRef:
    name: does-not-exist
`),
			AwaitLockRevision{Reason: "Failed"},
			// Longer than several retries with backoff would take, so the
			// scenario can tell a change that's held back from one that's
			// retried slowly.
			Settle{Quiet: 60 * time.Second},
		},
		// The old runtime starts twice: when it's installed, and when the
		// package manager restores it. It starts again each time the
		// package manager retries the change.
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
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: crossplane-contrib-provider-nop@v0.2.1+does-not-exist
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1+does-not-exist
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: crossplane-contrib-provider-nop@v0.2.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1@sha256:ecc25c121431dfc7058754427f97c034ecde26d4aafa0da16d258090e0443904
  replicas: 1
  controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [crossplane-contrib-provider-nop@v0.2.1+does-not-exist, depends-on-provider-nop@v0.2.1]}
starts: {crossplane-contrib-provider-nop@v0.2.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deactivates the running revision as soon as the new one exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "P3", Reason: "only holds back roots a user installed, so it plans the same change again, and the control plane never settles because the failed activation repeats", Step: new(4)}},
		},
	},
	"LoadErrorPastDeadlineAborts": {
		Reason:         "An activation that can't fetch a package it needs still aborts at its deadline, and restores the old runtime.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision and restores the old runtimes. Review finding A1: a digest the registry stops serving while the package cache is empty.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		// Long enough that the control plane settles before the deadline,
		// while the LockRevision activates.
		ActivationDeadline: time.Minute,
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
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Rollout: RolloutCrashlooping},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
			// The registry stops serving v0.4.0's digest, and Crossplane's
			// pod moves, emptying the package cache.
			Fail{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-nop", Reference: "sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331", Status: http.StatusNotFound},
			Restart{EmptyCache: true},
			// Longer than the rest of the deadline.
			Settle{Quiet: 70 * time.Second},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "A1", Reason: "waits without a deadline when it can't load the packages it activates", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.4.0]}
`))}},
		},
	},
	"DeletingActivatingLockRevisionRestoresRuntime": {
		Reason:         "Deleting a LockRevision while it activates aborts it and restores the old runtime, even when activation can't fetch a package it needs.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: deleting a LockRevision that's activating aborts it. Aborting restores the old runtimes. Planning retries the roots it changes once a user deletes it. Planning a Change: a package that fails to fetch is still unpacking. Review finding A1.",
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
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Rollout: RolloutCrashlooping},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			Settle{},
			// The registry stops serving v0.4.0's digest, and Crossplane's
			// pod moves, emptying the package cache.
			Fail{Repository: "xpkg.crossplane.io/crossplane-contrib/provider-nop", Reference: "sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331", Status: http.StatusNotFound},
			Restart{EmptyCache: true},
			DeleteLockRevisions{Reason: "Activating"},
			Settle{},
		},
		// Planning tries v0.4.0 again once the LockRevision is gone, and
		// can't fetch it.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: UnpackingPackage}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {
				{Finding: "A1", Reason: "marks a deleted LockRevision it can't load as failed and releases it without restoring the old runtime", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "False", reason: UnpackingPackage}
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
  - {type: RevisionHealthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0
services:
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
`))},
				{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-nop") })},
			},
		},
	},
	"DeletingIrreversibleActivationKeepsOneActive": {
		Reason:         "Deleting a LockRevision that can only roll forward finishes its activation, and leaves it active. At least one LockRevision is always active.",
		Classification: DeliberateChange,
		Evidence:       "Activating a Lock Revision: a LockRevision with approved breaking schema changes only rolls forward, and if it fails becomes active with the reason Degraded. Decision H-5: the active LockRevision isn't deleted until a newer one supersedes it. Review finding A3.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0", Rollout: RolloutCrashlooping},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			Settle{},
			DeleteLockRevisions{Reason: "Activating"},
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.providerRef
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "True", reason: Degraded, locks: [provider-nop@v0.3.0], deleting: true}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "replaces the schema at once, removing the field", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: provider-nop@v0.3.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Healthy, status: "False", reason: UnhealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
`))))},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "A3", Reason: "rolls the deleted LockRevision forward and supersedes the previous one, then lets the deletion finish, leaving no LockRevision active", Got: new(MustParseState(`
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  currentRevision: provider-nop@v0.3.0
  conditions:
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "False", reason: UnhealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.0}
deployments:
- name: provider-nop@v0.3.0
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0@sha256:37f3300ebfa7c0b5efae15008e2ff05d94fdc3bdbd1ebc43d33cd0f488fa257f
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.0
services:
- {name: provider-nop, selects: provider-nop@v0.3.0, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.3.0]}
`))}},
		},
	},
	"DeletingPreviousLockRevisionMidActivation": {
		Reason:         "Deleting the active LockRevision while another activates doesn't stop the activation restoring it, and leaves it active until a later change supersedes it.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: aborting restores the old runtimes. Decision H-5: the active LockRevision isn't deleted until a newer one supersedes it. Review finding A4.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1":   "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0":   "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
		},
		// Long enough that the control plane settles before the deadline,
		// while the LockRevision activates.
		ActivationDeadline: time.Minute,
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
			DeleteLockRevisions{Reason: "Committed"},
			// Longer than the rest of the deadline.
			Settle{Quiet: 70 * time.Second},
			// A later change commits, and supersedes the LockRevision
			// someone deleted, which then goes.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
		},
		// provider-nop's upgrade stays held back, so the later change locks
		// the revision it restored.
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-nop@v0.3.1]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "A4", Reason: "lets someone delete the active LockRevision, then treats the missing LockRevision as nothing to restore", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  conditions:
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop, selects: provider-nop@v0.4.0, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0]}
`))}},
		},
	},
	"UpgradeAfterDegradedRemovesKeptField": {
		Reason:         "Upgrading a package whose last change rolled forward as Degraded leaves its schema as the upgrade defines it, without the field the Degraded LockRevision kept.",
		Classification: DeliberateChange,
		Evidence:       "Activating a Lock Revision: a Degraded LockRevision is active, and later changes build on it. Promote applies each new schema, and Contract removes the fields the new schema doesn't define. API Changes: revisionHistoryLimit doesn't remove revisions a retained LockRevision references. Review finding A7 covers the case where nothing changes the package again.",
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1",
		},
		Fields: []string{
			"nopresources.nop.crossplane.io/v1alpha1/spec.providerRef",
			"nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies",
			"nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
			// v0.3.0 removes spec.providerRef. Its runtime never becomes
			// ready, so the LockRevision rolls forward as Degraded.
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0", Rollout: RolloutNeverReady},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
  annotations:
    pkg.crossplane.io/approve-breaking-changes: v0.3.0
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.0
`),
			AwaitLockRevision{Reason: "Degraded"},
			Settle{},
			// v0.3.1 has the same schema as v0.3.0.
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "garbage collects the oldest inactive revision beyond the revision history limit, which a retained LockRevision would keep", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1
  currentRevision: provider-nop@v0.3.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
fields:
- nopresources.nop.crossplane.io/v1alpha1/spec.managementPolicies
- nopresources.nop.crossplane.io/v1alpha1/status.conditions#x-kubernetes-list-type=map
`))))},
		},
	},
	"CustomServiceName": {
		Reason:         "Upgrading a provider whose runtime config names its Service points that Service at the new revision.",
		Classification: Keep,
		Evidence:       "Activating a Lock Revision: the controller points the provider's Service at the revision that serves. DeploymentRuntimeConfig's serviceTemplate names the Service. Review finding R6.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: custom
spec:
  serviceTemplate:
    metadata:
      name: nop-webhooks
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  runtimeConfigRef:
    name: custom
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
`),
			Settle{},
		},
		Want: MustParseState(`
lock:
- name: provider-nop@v0.4.0+custom
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0+custom
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1+custom
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.4.0+custom
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0+custom}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0+custom}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0+custom}
deployments:
- name: provider-nop@v0.4.0+custom
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0+custom
services:
- {name: nop-webhooks, selects: provider-nop@v0.4.0+custom, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0+custom]}
`),
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "R6", Reason: "looks the Service up by the provider's name, and the provider controller clears its selector", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.4.0+custom
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0+custom
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1+custom
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.4.0+custom
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0+custom}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.4.0+custom}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.4.0+custom}
deployments:
- name: provider-nop@v0.4.0+custom
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0@sha256:a52ba8a7a0548d8b709c53462a135affaf5b277c5738053c38d5d7ddfcfb1331
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.4.0+custom
services:
- {name: nop-webhooks, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.4.0+custom]}
`))}},
		},
	},
	"ApprovedChangeBuiltOnFailedChange": {
		Reason:         "When a change that needs no approval fails after someone approves a change planned on top of it, the approved change activates without the failed one, and the failure is blamed on the change that failed.",
		Classification: CurrentBug,
		Evidence:       "Approval and Rollback: changes that need approval go into their own LockRevision, planned after the changes that don't. A newer LockRevision keeps the approval as long as its changes that need approval are the same. Activating a Lock Revision: an abort holds back the roots whose changes introduced the failing packages. Decision H-9. Review finding P8.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1":   "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0":   "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1": "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		// Long enough to approve the function's change while the provider's
		// activates.
		ActivationDeadline: 20 * time.Second,
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
`),
			Settle{},
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Rollout: RolloutNeverReady},
			// The provider's change needs no approval. The function's does.
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
---
apiVersion: pkg.crossplane.io/v1
kind: Function
metadata:
  name: function-dummy
spec:
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  revisionActivationPolicy: Manual
`),
			AwaitLockRevision{Reason: "AwaitingApproval"},
			// Approve while the provider's change is still activating, so
			// it fails after the approval.
			AwaitLockRevision{Reason: "Activating"},
			Approve{},
			// Longer than the deadline.
			Settle{Quiet: 30 * time.Second},
		},
		Want: MustParseState(`
lock:
- name: function-dummy@v0.4.1
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.1
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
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
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [function-dummy@v0.4.0, provider-nop@v0.4.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1, provider-nop@v0.3.1]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old provider runtime as soon as the new revision exists, and deactivates the running function revision whatever its activation policy", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {
				{Finding: "P8", Reason: "activates the approved LockRevision with the failed change in it, and blames its failure on the function", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: AwaitingApproval}
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
starts: {provider-nop@v0.3.1: 3, provider-nop@v0.4.0: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0, provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [function-dummy@v0.4.0, provider-nop@v0.4.0]}
- {desiredState: Active, active: "False", reason: Failed, locks: [function-dummy@v0.4.1, provider-nop@v0.4.0]}
- {desiredState: Inactive, active: "False", reason: AwaitingApproval, locks: [function-dummy@v0.4.1, provider-nop@v0.3.1]}
`))},
				{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-nop") })},
			},
		},
	},
	"LeftoverDependencyDoesNotBlockOtherRoots": {
		Reason:         "A dependency the package manager created for a change that failed to activate doesn't hold back changes to other roots, even when the registry stops serving it.",
		Classification: DeliberateChange,
		Evidence:       "Goals: contain a broken package's failure to the change that introduced it. Activating a Lock Revision: an abort holds back the roots whose changes introduced the failing packages. Review finding P2.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1": "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1":           "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0",
			"xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1":      "xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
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
			// The configuration's dependency never becomes ready, so its
			// LockRevision fails. The provider the package manager created
			// for it stays behind.
			Roll{Image: "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1", Rollout: RolloutNeverReady},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Configuration
metadata:
  name: depends-on-provider-nop
spec:
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
`),
			AwaitLockRevision{Reason: "Failed"},
			Settle{},
			Fail{Repository: "xpkg.upbound.io/crossplane-contrib/provider-nop", Status: http.StatusForbidden},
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
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.1]}
`),
		Undecided: []Undecided{{
			Question: "What happens to a package, and what it installed, when the package manager created it for a LockRevision that failed to activate?",
			Redact: redact(func(s *State) {
				s.Packages = slices.DeleteFunc(s.Packages, func(p Package) bool { return p.Name == "crossplane-contrib-provider-nop" })
				s.Revisions = slices.DeleteFunc(s.Revisions, func(r Revision) bool {
					return strings.HasPrefix(r.Name, "crossplane-contrib-provider-nop@")
				})
				s.Controllers = slices.DeleteFunc(s.Controllers, func(c Controlled) bool { return strings.HasSuffix(c.Object, "/nopresources.nop.crossplane.io") })
				withoutRuntime(s, "crossplane-contrib-provider-nop")
			}),
		}},
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "has no activation deadline, so it installs the configuration although its dependency's runtime never becomes ready", Want: new(RevisionControlsProviderRuntime(TagImages(MustParseState(`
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
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.1
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
deployments:
- name: function-dummy@v0.4.1
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1@sha256:b8a8590f61fb002115313d8f5f756675aa6b55ef6c31568ebcbcf65d1f17a727
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.1
services:
- {name: function-dummy@v0.4.1, selects: function-dummy@v0.4.1, controller: FunctionRevision/function-dummy@v0.4.1}
secrets:
- {name: function-dummy@v0.4.1-tls-server, controller: FunctionRevision/function-dummy@v0.4.1}
`))))},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {
				{Finding: "P2", Reason: "plans every package it installed that the active LockRevision doesn't lock, so the leftover provider's unresolvable tag holds back the function", Got: new(MustParseState(`
lock:
- name: function-dummy@v0.4.0
  apiVersion: pkg.crossplane.io/v1
  kind: Function
  source: xpkg.crossplane.io/crossplane-contrib/function-dummy
  version: v0.4.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Configuration
  name: depends-on-provider-nop
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  currentRevision: depends-on-provider-nop@v0.2.1
  conditions:
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Function
  name: function-dummy
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.1
  currentRevision: function-dummy@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: Conflict}
- kind: Provider
  name: crossplane-contrib-provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  conditions:
  - {type: Installed, status: "False", reason: UnpackingPackage}
revisions:
- kind: ConfigurationRevision
  name: depends-on-provider-nop@v0.2.1
  package: xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop:v0.2.1
  desiredState: Inactive
- kind: FunctionRevision
  name: function-dummy@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: crossplane-contrib-provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/crossplane-contrib-provider-nop@v0.2.1}
deployments:
- name: function-dummy@v0.4.0
  image: xpkg.crossplane.io/crossplane-contrib/function-dummy:v0.4.0@sha256:4f653679708df928c0b150700786339ec9ecb23bbb87210813b97ec7280e64ae
  replicas: 1
  controller: FunctionRevision/function-dummy@v0.4.0
services:
- {name: crossplane-contrib-provider-nop, selects: crossplane-contrib-provider-nop@v0.2.1, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.0, selects: function-dummy@v0.4.0, controller: FunctionRevision/function-dummy@v0.4.0}
secrets:
- {name: crossplane-contrib-provider-nop-tls-client, controller: Provider/crossplane-contrib-provider-nop}
- {name: crossplane-contrib-provider-nop-tls-server, controller: Provider/crossplane-contrib-provider-nop}
- {name: function-dummy@v0.4.0-tls-server, controller: FunctionRevision/function-dummy@v0.4.0}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [function-dummy@v0.4.0]}
- {desiredState: Active, active: "False", reason: Failed, locks: [crossplane-contrib-provider-nop@v0.2.1, depends-on-provider-nop@v0.2.1, function-dummy@v0.4.0]}
`))},
				{Finding: "H5", Reason: "names no currentRevision for the configuration it held back, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Configuration", "depends-on-provider-nop") })},
			},
		},
	},
	"ExternalRuntimeUpgrade": {
		Reason:         "With an external controller running package runtimes, upgrading a provider commits once that controller reports the new runtime healthy.",
		Classification: Keep,
		Evidence:       "Keep: --package-runtime=External defers runtimes to an external controller, which reports runtime health on each revision. The design doesn't change it. Decision H-10. Review finding A9.",
		PackageRuntime: pkgcontroller.PackageRuntimeExternal,
		Registry: map[string]string{
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0",
			"xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1": "xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1",
		},
		// Neither version has webhooks, whose TLS Secrets the external
		// controller would provide.
		Steps: []Step{
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0
`),
			Settle{},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
`),
			Settle{},
		},
		// Crossplane runs no runtimes, so there are no Deployments, Services,
		// or TLS Secrets.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.2.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.upbound.io/crossplane-contrib/provider-nop
  version: v0.2.1
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  currentRevision: provider-nop@v0.2.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-nop@v0.2.1
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.1}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.2.1]}
`),
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "A9", Reason: "waits for the runtime controller to report the new runtime's generation and the old runtime stopped, which an external controller doesn't", Got: new(MustParseState(`
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.1
  conditions:
  - {type: Installed, status: "False", reason: UnpackingPackage}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.2.0
  package: xpkg.upbound.io/crossplane-contrib/provider-nop:v0.2.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.0}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.2.0}
lockRevisions:
- {desiredState: Active, active: "False", reason: Activating, phase: HandOff, locks: [provider-nop@v0.2.0]}
`))}},
		},
	},
	"FamilyUpgradeLargerThanOneHandOffBatch": {
		Reason:         "Upgrading more providers at once than activation hands over together still commits when each new runtime becomes ready promptly.",
		Classification: Keep,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision. Decision H-8: the deadline bounds how long each changed runtime takes to become ready, not the whole activation. Review finding A2.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":    "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0",
		},
		// Activation hands over two runtimes at once, and waits for each new
		// runtime to stay ready for ReadyFor, checking every five seconds.
		// The third runtime hands over once one of the first two is ready, so
		// the activation takes about twice ReadyFor, longer than the
		// deadline, while each runtime is ready well within it. A large
		// family fits fewer batches in the default ten minute deadline than
		// it needs in the same way.
		ReadyFor:           30 * time.Second,
		ActivationDeadline: 54 * time.Second,
		Steps: []Step{
			// Install no more runtimes at once than activation hands over
			// together. Install the family provider with the first member,
			// so the member's dependency on it is already satisfied.
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
`),
			Settle{Quiet: 45 * time.Second},
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
`),
			Settle{Quiet: 45 * time.Second},
			// Three providers change, more than one batch.
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
`),
			Settle{Quiet: 45 * time.Second},
		},
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-scheduler@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sfn@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "True", reason: DependencyResolutionSucceeded}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-scheduler
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  currentRevision: provider-aws-scheduler@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sfn
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  currentRevision: provider-aws-sfn@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sfn@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-sfn@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: provider-aws-scheduler@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0@sha256:95a70d3ca3141966c99b4f45b8a3929ce047f32c1662bece22c57197f9ce16a0
  replicas: 1
  controller: ProviderRevision/provider-aws-scheduler@v2.9.0
- name: provider-aws-sfn@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0@sha256:3a5634af58ec5e138b98f7f69e087867bf6bb72785cdfd4d6b809532944ec2fb
  replicas: 1
  controller: ProviderRevision/provider-aws-sfn@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler, selects: provider-aws-scheduler@v2.9.0, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn, selects: provider-aws-sfn@v2.9.0, controller: Provider/provider-aws-sfn}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler-tls-client, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-scheduler-tls-server, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn-tls-client, controller: Provider/provider-aws-sfn}
- {name: provider-aws-sfn-tls-server, controller: Provider/provider-aws-sfn}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.9.0]}
`),
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "A2", Reason: "applies one deadline to the whole activation, so the runtime that hands over second runs out of time", Got: new(MustParseState(`
lock:
- name: provider-aws-account@v2.8.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.8.1
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-scheduler@v2.8.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler
  version: v2.8.1
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sfn@v2.8.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn
  version: v2.8.1
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.8.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Provider
  name: provider-aws-scheduler
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  currentRevision: provider-aws-scheduler@v2.8.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Provider
  name: provider-aws-sfn
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  currentRevision: provider-aws-sfn@v2.8.1
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-aws-account@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-sfn@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sfn@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: CustomResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: CustomResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: CustomResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.8.1}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
deployments:
- name: provider-aws-account@v2.8.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1@sha256:5da29979ecc1c5e59b6cfb628a0e92c166910254d78a81608ae2dae30df4b0f6
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.8.1
- name: provider-aws-scheduler@v2.8.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1@sha256:ad4f1899f8f32928e1cff1c6497cefe01d8ffa96f176e5ea8cbbe1d6eebd9c1d
  replicas: 1
  controller: ProviderRevision/provider-aws-scheduler@v2.8.1
- name: provider-aws-sfn@v2.8.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1@sha256:f98d487c4a88198de3d723833787112a4e49bae9298656933b802574c9d01fd8
  replicas: 1
  controller: ProviderRevision/provider-aws-sfn@v2.8.1
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
services:
- {name: provider-aws-account, selects: provider-aws-account@v2.8.1, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler, selects: provider-aws-scheduler@v2.8.1, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn, selects: provider-aws-sfn@v2.8.1, controller: Provider/provider-aws-sfn}
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
secrets:
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler-tls-client, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-scheduler-tls-server, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn-tls-client, controller: Provider/provider-aws-sfn}
- {name: provider-aws-sfn-tls-server, controller: Provider/provider-aws-sfn}
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
starts: {provider-aws-account@v2.8.1: 2, provider-aws-scheduler@v2.8.1: 2, provider-aws-sfn@v2.8.1: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-aws-account@v2.8.1, provider-aws-scheduler@v2.8.1, provider-aws-sfn@v2.8.1, provider-family-aws@v2.9.0]}
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-aws-account@v2.9.0, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.9.0, provider-family-aws@v2.9.0]}
`))}},
		},
	},
	"FamilyUpgradeAbortsLaterBatchAtItsDeadline": {
		Reason:         "A runtime that hands over after the first batch, and never becomes ready, still makes the package manager abort once its own deadline passes. The package manager restores the old runtimes, holds back that provider's upgrade, and upgrades the others.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision, restores the old runtimes, and holds back the roots whose changes introduced the failing packages. Decision H-8: the deadline bounds how long each changed runtime takes to become ready. Review finding A2.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":    "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0",
		},
		// As in FamilyUpgradeLargerThanOneHandOffBatch, but the runtime
		// that hands over third never becomes ready.
		ReadyFor:           30 * time.Second,
		ActivationDeadline: 54 * time.Second,
		Steps: []Step{
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
`),
			Settle{Quiet: 45 * time.Second},
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
`),
			Settle{Quiet: 45 * time.Second},
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0", Rollout: RolloutCrashlooping},
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
`),
			// The control plane is quiet for longer than a quiet period
			// while it waits for the last runtime, so wait for the abort
			// before settling.
			AwaitLockRevision{Reason: "Failed", Within: 3 * time.Minute},
			Settle{Quiet: 45 * time.Second},
		},
		// Aborting restarts the old runtime of every provider that had
		// handed over. The package manager plans the upgrades it didn't
		// hold back again, in a new LockRevision, which starts their new
		// runtimes again.
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-scheduler@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sfn@v2.8.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn
  version: v2.8.1
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-scheduler
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  currentRevision: provider-aws-scheduler@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sfn
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  currentRevision: provider-aws-sfn@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sfn@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sfn@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.9.0}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: CustomResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.8.1}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
- name: provider-aws-account@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0@sha256:24daad64969e7a0663ecad46c4d04f280ec7c32d039dae7eaf3af47aaa4d8ef9
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.9.0
- name: provider-aws-scheduler@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0@sha256:95a70d3ca3141966c99b4f45b8a3929ce047f32c1662bece22c57197f9ce16a0
  replicas: 1
  controller: ProviderRevision/provider-aws-scheduler@v2.9.0
- name: provider-aws-sfn@v2.8.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1@sha256:f98d487c4a88198de3d723833787112a4e49bae9298656933b802574c9d01fd8
  replicas: 1
  controller: ProviderRevision/provider-aws-sfn@v2.8.1
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.9.0, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler, selects: provider-aws-scheduler@v2.9.0, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn, selects: provider-aws-sfn@v2.8.1, controller: Provider/provider-aws-sfn}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler-tls-client, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-scheduler-tls-server, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn-tls-client, controller: Provider/provider-aws-sfn}
- {name: provider-aws-sfn-tls-server, controller: Provider/provider-aws-sfn}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.9.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.8.1]}
starts: {provider-aws-account@v2.8.1: 2, provider-aws-account@v2.9.0: 2, provider-aws-scheduler@v2.8.1: 2, provider-aws-scheduler@v2.9.0: 2, provider-aws-sfn@v2.8.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-aws-sfn") })}},
		},
	},
	"AbortLeavesWaitingRuntimeRunning": {
		Reason:         "Aborting an upgrade at its deadline doesn't stop and restart a provider whose runtime was still waiting its turn to hand over.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: if a changed runtime isn't ready by a deadline, the controller aborts the LockRevision, restores the old runtimes, and holds back the roots whose changes introduced the failing packages. Review finding A5: at the deadline, activation hands over the next runtime waiting its turn, then aborting restarts it.",
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0":    "xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0":   "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0": "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0":       "xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0",
		},
		ReadyFor:           10 * time.Second,
		ActivationDeadline: 20 * time.Second,
		Steps: []Step{
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-family-aws
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
`),
			Settle{Quiet: 20 * time.Second},
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
`),
			Settle{Quiet: 20 * time.Second},
			// Activation hands over provider-aws-account and
			// provider-aws-scheduler first, and provider-aws-sfn once one
			// of them is ready. provider-aws-account never is.
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0", Rollout: RolloutCrashlooping},
			ApplyTogether(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-account
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-scheduler
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
---
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-aws-sfn
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
`),
			AwaitHealthyRuntime{Package: "xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0"},
			// Crossplane stays down until the deadline has passed, and
			// provider-aws-scheduler's new runtime has been healthy for
			// ReadyFor. When it starts again, activation first sees the
			// deadline passed in the same reconcile it sees a hand-off
			// free up for provider-aws-sfn.
			Restart{Down: 30 * time.Second},
			AwaitLockRevision{Reason: "Failed"},
			Settle{Quiet: 20 * time.Second},
		},
		// The package manager holds back provider-aws-account, and upgrades
		// the others in a new LockRevision. Aborting restarts the old
		// runtimes of the providers that had handed over, but not
		// provider-aws-sfn's.
		Want: MustParseState(`
lock:
- name: provider-family-aws@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-family-aws
  version: v2.9.0
- name: provider-aws-account@v2.8.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-account
  version: v2.8.1
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-scheduler@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
- name: provider-aws-sfn@v2.9.0
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn
  version: v2.9.0
  dependencies:
  - {package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws, constraints: '>= 0.0.0', type: Provider}
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-family-aws
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  currentRevision: provider-family-aws@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-account
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  currentRevision: provider-aws-account@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
- kind: Provider
  name: provider-aws-scheduler
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  currentRevision: provider-aws-scheduler@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
- kind: Provider
  name: provider-aws-sfn
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  currentRevision: provider-aws-sfn@v2.9.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "True", reason: ActivePackageRevision}
revisions:
- kind: ProviderRevision
  name: provider-family-aws@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-account@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.9.0
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-scheduler@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-aws-sfn@v2.8.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.8.1
  desiredState: Inactive
- kind: ProviderRevision
  name: provider-aws-sfn@v2.9.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
controllers:
- {object: CustomResourceDefinition/clusterproviderconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigs.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.m.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/providerconfigusages.aws.upbound.io, controller: ProviderRevision/provider-family-aws@v2.9.0}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/alternatecontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/primarycontacts.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/regions.account.aws.m.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: ManagedResourceDefinition/regions.account.aws.upbound.io, controller: ProviderRevision/provider-aws-account@v2.8.1}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedulegroups.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.m.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: ManagedResourceDefinition/schedules.scheduler.aws.upbound.io, controller: ProviderRevision/provider-aws-scheduler@v2.9.0}
- {object: CustomResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/activities.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/activities.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.m.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: CustomResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
- {object: ManagedResourceDefinition/statemachines.sfn.aws.upbound.io, controller: ProviderRevision/provider-aws-sfn@v2.9.0}
deployments:
- name: provider-family-aws@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-family-aws:v2.9.0@sha256:4b426b75d6c2b5cbc3270b4c2423c81cfd0ce7e7a7f5f02d2af305ba76944505
  replicas: 1
  controller: ProviderRevision/provider-family-aws@v2.9.0
- name: provider-aws-account@v2.8.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-account:v2.8.1@sha256:5da29979ecc1c5e59b6cfb628a0e92c166910254d78a81608ae2dae30df4b0f6
  replicas: 1
  controller: ProviderRevision/provider-aws-account@v2.8.1
- name: provider-aws-scheduler@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-scheduler:v2.9.0@sha256:95a70d3ca3141966c99b4f45b8a3929ce047f32c1662bece22c57197f9ce16a0
  replicas: 1
  controller: ProviderRevision/provider-aws-scheduler@v2.9.0
- name: provider-aws-sfn@v2.9.0
  image: xpkg.crossplane.io/crossplane-contrib/provider-aws-sfn:v2.9.0@sha256:3a5634af58ec5e138b98f7f69e087867bf6bb72785cdfd4d6b809532944ec2fb
  replicas: 1
  controller: ProviderRevision/provider-aws-sfn@v2.9.0
services:
- {name: provider-family-aws, selects: provider-family-aws@v2.9.0, controller: Provider/provider-family-aws}
- {name: provider-aws-account, selects: provider-aws-account@v2.8.1, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler, selects: provider-aws-scheduler@v2.9.0, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn, selects: provider-aws-sfn@v2.9.0, controller: Provider/provider-aws-sfn}
secrets:
- {name: provider-family-aws-tls-client, controller: Provider/provider-family-aws}
- {name: provider-family-aws-tls-server, controller: Provider/provider-family-aws}
- {name: provider-aws-account-tls-client, controller: Provider/provider-aws-account}
- {name: provider-aws-account-tls-server, controller: Provider/provider-aws-account}
- {name: provider-aws-scheduler-tls-client, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-scheduler-tls-server, controller: Provider/provider-aws-scheduler}
- {name: provider-aws-sfn-tls-client, controller: Provider/provider-aws-sfn}
- {name: provider-aws-sfn-tls-server, controller: Provider/provider-aws-sfn}
lockRevisions:
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-family-aws@v2.9.0, provider-aws-account@v2.9.0, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.9.0]}
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-family-aws@v2.9.0, provider-aws-account@v2.8.1, provider-aws-scheduler@v2.9.0, provider-aws-sfn@v2.9.0]}
starts: {provider-aws-account@v2.8.1: 2, provider-aws-scheduler@v2.8.1: 2, provider-aws-scheduler@v2.9.0: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {
				{Finding: "A5", Reason: "hands the waiting runtime over before it checks the deadline, then aborting starts its old runtime again", Redact: redact(func(s *State) { delete(s.Starts, "provider-aws-sfn@v2.8.1") })},
				{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-aws-account") })},
			},
		},
	},
	"AbortStopsNewRuntimeBeforeRestoringOld": {
		Reason:         "Aborting an upgrade stops the new runtime before it starts the old one again, so two copies of a provider never run at once.",
		Classification: CurrentBug,
		Evidence:       "Activating a Lock Revision: when either revision lacks the SafeHandoff capability, the controller stops the old Deployment before starting the new one. Aborting restores the old runtimes. Review finding A5.",
		Pods:           true,
		Registry: map[string]string{
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1",
			"xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0": "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0",
		},
		// Shorter than the time the control plane must stay unchanged to
		// settle, so the scenario settles after the deadline.
		ActivationDeadline: 8 * time.Second,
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
			// The new runtime never becomes ready. Both runtimes take a
			// while to stop, so the scenario sees an overlap in either
			// direction.
			Roll{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", Rollout: RolloutCrashlooping},
			StopAfter{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1", After: 5 * time.Second},
			StopAfter{Image: "xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0", After: 5 * time.Second},
			Apply(`
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-nop
spec:
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
`),
			AwaitLockRevision{Reason: "Failed"},
			Settle{},
		},
		// No overlaps: provider-nop never ran two revisions at once. The old
		// runtime starts twice: when it's installed, and when the package
		// manager restores it.
		Want: MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
starts: {provider-nop@v0.3.1: 2}
`),
		Divergences: map[string]Divergence{
			CurrentPackageManager: {Reason: "deletes the old runtime as soon as the new revision exists, and never restores it", Differs: []string{"Lock", "LockConditions", "Packages", "Revisions", "Controllers", "Deployments", "Services", "Secrets", "Overlaps", "Starts"}},
		},
		ExpectedFailures: map[string][]ExpectedFailure{
			LockRevisionsPackageManager: {
				{Finding: "A5", Reason: "starts the old runtime again in the same step it stops the new one, so they run at once while the new one stops", Got: new(MustParseState(`
lock:
- name: provider-nop@v0.3.1
  apiVersion: pkg.crossplane.io/v1
  kind: Provider
  source: xpkg.crossplane.io/crossplane-contrib/provider-nop
  version: v0.3.1
lockConditions:
- {type: Resolved, status: "False", reason: DependencyResolutionFailed}
packages:
- kind: Provider
  name: provider-nop
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  currentRevision: provider-nop@v0.4.0
  conditions:
  - {type: Healthy, status: "True", reason: HealthyPackageRevision}
  - {type: Installed, status: "False", reason: ActivationFailed}
revisions:
- kind: ProviderRevision
  name: provider-nop@v0.3.1
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1
  desiredState: Active
  conditions:
  - {type: RevisionHealthy, status: "True", reason: HealthyPackageRevision}
  - {type: RuntimeHealthy, status: "True", reason: HealthyPackageRevision}
- kind: ProviderRevision
  name: provider-nop@v0.4.0
  package: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0
  desiredState: Inactive
controllers:
- {object: CustomResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ManagedResourceDefinition/nopresources.nop.crossplane.io, controller: ProviderRevision/provider-nop@v0.3.1}
- {object: ValidatingWebhookConfiguration/crossplane-provider-provider-nop, controller: ProviderRevision/provider-nop@v0.3.1}
deployments:
- name: provider-nop@v0.3.1
  image: xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.3.1@sha256:761d51fed1281d3a272ac88a96f105a99899cfb6798ce380f06fd729a28f40c6
  replicas: 1
  controller: ProviderRevision/provider-nop@v0.3.1
services:
- {name: provider-nop, selects: provider-nop@v0.3.1, controller: Provider/provider-nop}
secrets:
- {name: provider-nop-tls-client, controller: Provider/provider-nop}
- {name: provider-nop-tls-server, controller: Provider/provider-nop}
overlaps: [provider-nop]
starts: {provider-nop@v0.3.1: 2}
lockRevisions:
- {desiredState: Active, active: "True", reason: Committed, locks: [provider-nop@v0.3.1]}
- {desiredState: Active, active: "False", reason: Failed, locks: [provider-nop@v0.4.0]}
`))},
				{Finding: "H5", Reason: "names the running revision as currentRevision, because it ignores failed LockRevisions when it looks for the revision for the package's spec", Redact: redact(func(s *State) { withoutCurrentRevision(s, "Provider", "provider-nop") })},
			},
		},
	},
}

// redact returns a function that redacts the undecided part of a state by
// editing a copy of it.
func redact(edit func(s *State)) func(State) State {
	return func(s State) State {
		b, err := json.Marshal(s)
		if err != nil {
			panic(err)
		}
		cp := State{}
		if err := json.Unmarshal(b, &cp); err != nil {
			panic(err)
		}
		edit(&cp)
		return cp
	}
}

// withoutConditions removes the conditions of a package or revision.
func withoutConditions(s *State, kind, name string) {
	for i := range s.Packages {
		if s.Packages[i].Kind == kind && s.Packages[i].Name == name {
			s.Packages[i].Conditions = nil
		}
	}
	for i := range s.Revisions {
		if s.Revisions[i].Kind == kind && s.Revisions[i].Name == name {
			s.Revisions[i].Conditions = nil
		}
	}
}

// withoutCondition removes a condition of a package.
func withoutCondition(s *State, kind, name, condition string) {
	for i := range s.Packages {
		if s.Packages[i].Kind == kind && s.Packages[i].Name == name {
			s.Packages[i].Conditions = slices.DeleteFunc(s.Packages[i].Conditions, func(c Condition) bool { return c.Type == condition })
		}
	}
}

// withoutConditionReason removes the reason of a package's condition, but keeps
// its status.
func withoutConditionReason(s *State, kind, name, condition string) {
	for i := range s.Packages {
		if s.Packages[i].Kind != kind || s.Packages[i].Name != name {
			continue
		}
		for j := range s.Packages[i].Conditions {
			if s.Packages[i].Conditions[j].Type == condition {
				s.Packages[i].Conditions[j].Reason = ""
			}
		}
	}
}

// withoutCurrentRevision removes a package's currentRevision.
func withoutCurrentRevision(s *State, kind, name string) {
	for i := range s.Packages {
		if s.Packages[i].Kind == kind && s.Packages[i].Name == name {
			s.Packages[i].CurrentRevision = ""
		}
	}
}

// withoutRuntime removes a provider's Deployments, Service, and TLS Secrets.
func withoutRuntime(s *State, provider string) {
	s.Deployments = slices.DeleteFunc(s.Deployments, func(d Deployment) bool { return strings.HasPrefix(d.Name, provider+"@") })
	s.Services = slices.DeleteFunc(s.Services, func(svc Service) bool { return svc.Name == provider })
	s.Secrets = slices.DeleteFunc(s.Secrets, func(sec Secret) bool { return strings.HasPrefix(sec.Name, provider+"-tls-") })
}
