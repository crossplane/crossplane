/*
Copyright 2023 The Crossplane Authors.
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

// Package config contains the e2e test configuration.
package config

import (
	"flag"
	"fmt"
	"os"
	"sort"

	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
	"sigs.k8s.io/e2e-framework/third_party/helm"

	"github.com/crossplane/crossplane/v2/test/e2e/funcs"
)

// LabelTestSuite is used to define the suite each test should be part of.
const LabelTestSuite = "test-suite"

// TestSuiteDefault is the default suite's key and value for LabelTestSuite.
const TestSuiteDefault = "base"

const testSuiteFlag = "test-suite"

// LabelPackageManager marks a feature that only one of Crossplane's two
// package managers should pass. Features without the label should pass against
// both. Each feature with the label says why in a comment: either the
// LockRevision package manager deliberately behaves differently, or the
// feature asserts the correct behaviour and the current package manager is a
// known divergence because of a bug.
const LabelPackageManager = "package-manager"

const (
	// PackageManagerCurrent is the value of LabelPackageManager for features
	// only the current package manager should pass.
	PackageManagerCurrent = "current"

	// PackageManagerLockRevisions is the value of LabelPackageManager for
	// features only the LockRevision package manager, enabled by
	// --enable-lock-revisions, should pass.
	PackageManagerLockRevisions = "lock-revisions"
)

// Environment is these e2e test configuration, wraps the e2e-framework
// environment.
type Environment struct {
	env.Environment

	createKindCluster      *bool
	destroyKindCluster     *bool
	preinstallCrossplane   *bool
	loadImagesKindCluster  *bool
	priorCrossplaneVersion *string
	kindClusterName        *string
	kindLogsLocation       *string
	crossplaneImage        *string

	selectedTestSuite *selectedTestSuite

	specificTestSelected *bool
	suites               map[string]testSuite
}

// selectedTestSuite implements the flag.Value interface. To be able to
// distinguish between empty string and an unset value.
type selectedTestSuite struct {
	name string
	set  bool
}

func (s *selectedTestSuite) String() string {
	if !s.set {
		return TestSuiteDefault
	}

	return s.name
}

func (s *selectedTestSuite) Set(v string) error {
	log.Log.Info("Setting test suite", "value", v)
	s.name = v
	s.set = true

	return nil
}

// testSuite is a test suite, allows to specify a set of options to be used
// for a suite, by default all options will include the base suite
// "SuiteDefault".
type testSuite struct {
	excludeBaseSuite     bool
	helmInstallOpts      []helm.Option
	additionalSetupFuncs []conditionalSetupFunc
	labelsToSelect       features.Labels
	packageManager       string
}

// conditionalSetupFunc wraps a list of env.Func and a condition that will be
// evaluated to decide whether the provided functions should be used or not.
type conditionalSetupFunc struct {
	condition func() bool
	f         []env.Func
}

// NewEnvironmentFromFlags creates a new e2e test configuration, setting up the flags, but
// not parsing them yet, which is left to the caller to do.
func NewEnvironmentFromFlags() Environment {
	c := Environment{
		suites: map[string]testSuite{},
	}
	c.kindClusterName = flag.String("kind-cluster-name", "", "name of the kind cluster to use")
	c.kindLogsLocation = flag.String("kind-logs-location", "", "destination of the kind cluster logs on failure")
	c.createKindCluster = flag.Bool("create-kind-cluster", true, "create a kind cluster (and deploy Crossplane) before running tests, if the cluster does not already exist with the same name")
	c.destroyKindCluster = flag.Bool("destroy-kind-cluster", true, "destroy the kind cluster when tests complete")
	c.preinstallCrossplane = flag.Bool("preinstall-crossplane", true, "install Crossplane before running tests")
	c.priorCrossplaneVersion = flag.String("prior-crossplane-version", "", "prior Crossplane version to test upgrade from")
	c.loadImagesKindCluster = flag.Bool("load-images-kind-cluster", true, "load Crossplane images into the kind cluster before running tests")
	c.crossplaneImage = flag.String("crossplane-image", "crossplane-e2e/crossplane:latest", "Crossplane image to use for the tests, if not set, the default image will be used")
	c.selectedTestSuite = &selectedTestSuite{}
	flag.Var(c.selectedTestSuite, testSuiteFlag, "test suite defining environment setup and tests to run")
	// Need to override the default usage message to allow setting the available
	// suites at runtime.
	flag.Usage = func() {
		if f := flag.Lookup(testSuiteFlag); f != nil {
			f.Usage = fmt.Sprintf("%s. Available options: %+v", f.Usage, c.getAvailableSuitesOptions())
		}

		_, _ = fmt.Fprintf(flag.CommandLine.Output(), "Usage of %s:\n", os.Args[0])
		flag.PrintDefaults()
	}

	return c
}

func (e *Environment) getAvailableSuitesOptions() (opts []string) {
	for s := range e.suites {
		opts = append(opts, s)
	}

	sort.Strings(opts)

	return
}

// GetKindClusterName returns the name of the kind cluster, returns empty string
// if it's not a kind cluster.
func (e *Environment) GetKindClusterName() string {
	if !e.IsKindCluster() {
		return ""
	}

	if *e.kindClusterName == "" {
		name := envconf.RandomName("crossplane-e2e", 32)
		e.kindClusterName = &name
	}

	return *e.kindClusterName
}

// GetCrossplaneImage returns the image to use when running crossplane for these tests.
func (e *Environment) GetCrossplaneImage() string {
	return *e.crossplaneImage
}

// GetKindClusterLogsLocation returns the location of the kind cluster logs.
func (e *Environment) GetKindClusterLogsLocation() string {
	return *e.kindLogsLocation
}

// SetEnvironment sets the environment to be used by the e2e test configuration.
func (e *Environment) SetEnvironment(env env.Environment) {
	e.Environment = env
}

// IsKindCluster returns true if the test is running against a kind cluster.
func (e *Environment) IsKindCluster() bool {
	return *e.createKindCluster || *e.kindClusterName != ""
}

// ShouldCollectKindLogsOnFailure returns true if the test should collect the kind
// cluster logs on failure.
func (e *Environment) ShouldCollectKindLogsOnFailure() bool {
	return *e.kindLogsLocation != "" && e.IsKindCluster()
}

// ShouldLoadImages returns true if the test should load images into the kind
// cluster.
func (e *Environment) ShouldLoadImages() bool {
	return *e.loadImagesKindCluster && e.IsKindCluster()
}

// HelmUpgradeCrossplaneToSuite returns a features.Func that upgrades crossplane using
// the specified suite's helm install options.
func (e *Environment) HelmUpgradeCrossplaneToSuite(suite string, extra ...helm.Option) env.Func {
	return funcs.HelmUpgrade(e.getSuiteInstallOpts(suite, extra...)...)
}

// HelmUpgradeCrossplaneToBase returns a features.Func that upgrades crossplane using
// the specified suite's helm install options.
func (e *Environment) HelmUpgradeCrossplaneToBase(extra ...helm.Option) env.Func {
	return e.HelmUpgradeCrossplaneToSuite(e.selectedTestSuite.String(), extra...)
}

// HelmInstallBaseCrossplane returns a features.Func that installs crossplane using
// the default suite's helm install options.
func (e *Environment) HelmInstallBaseCrossplane() env.Func {
	return funcs.HelmInstall(e.getSuiteInstallOpts(e.selectedTestSuite.String())...)
}

// HelmInstallPriorCrossplane returns a features.Func that installs prior
// Crossplane version from the stable Helm chart repository.
func (e *Environment) HelmInstallPriorCrossplane(namespace, release string) env.Func {
	return funcs.EnvFuncs(
		funcs.HelmRepo(
			helm.WithArgs("add"),
			helm.WithArgs("crossplane-stable"),
			helm.WithArgs("https://charts.crossplane.io/stable"),
		),
		funcs.HelmInstall(e.helmOptionsForPriorCrossplane(namespace, release)...),
	)
}

// HelmUpgradePriorCrossplane returns a features.Func that upgrades to prior
// Crossplane version from the stable Helm chart repository.
func (e *Environment) HelmUpgradePriorCrossplane(namespace, release string) env.Func {
	// We need to reset the values to ensure that the values from the
	// chart are used. Otherwise, the values from the previous install
	// will be used which overrides the image with the one from the
	// current build since we don't have any overrides here.
	// https://medium.com/@kcatstack/understand-helm-upgrade-flags-reset-values-reuse-values-6e58ac8f127e
	opts := append(e.helmOptionsForPriorCrossplane(namespace, release), helm.WithArgs("--reset-values"))

	return funcs.EnvFuncs(
		funcs.HelmRepo(
			helm.WithArgs("add"),
			helm.WithArgs("crossplane-stable"),
			helm.WithArgs("https://charts.crossplane.io/stable"),
		),
		funcs.HelmUpgrade(opts...),
	)
}

// helmOptionsForPriorCrossplane returns the helm install/upgrade options for
// the prior Crossplane version.
func (e *Environment) helmOptionsForPriorCrossplane(namespace, release string) []helm.Option {
	opts := []helm.Option{
		helm.WithNamespace(namespace),
		helm.WithName(release),
		helm.WithChart("crossplane-stable/crossplane"),
		helm.WithArgs(
			"--create-namespace",
			"--wait",
		),
	}
	if e.priorCrossplaneVersion != nil && *e.priorCrossplaneVersion != "" {
		opts = append(opts, helm.WithArgs("--version", *e.priorCrossplaneVersion))
	}

	return opts
}

// getSuiteInstallOpts returns the helm install options for the specified
// suite, appending additional specified ones.
func (e *Environment) getSuiteInstallOpts(suite string, extra ...helm.Option) []helm.Option {
	p, ok := e.suites[suite]
	if !ok {
		panic(fmt.Sprintf("The selected suite %q does not exist", suite))
	}

	opts := p.helmInstallOpts
	if !p.excludeBaseSuite {
		opts = append(e.suites[TestSuiteDefault].helmInstallOpts, opts...)
	}

	return append(opts, extra...)
}

// GetSelectedSuiteInstallOpts returns the helm install options for the
// selected suite, appending additional specified ones.
func (e *Environment) GetSelectedSuiteInstallOpts(extra ...helm.Option) []helm.Option {
	return e.getSuiteInstallOpts(e.selectedTestSuite.String(), extra...)
}

// AddTestSuite adds a new test suite, panics if already defined.
func (e *Environment) AddTestSuite(name string, opts ...TestSuiteOpt) {
	if _, ok := e.suites[name]; ok {
		panic(fmt.Sprintf("suite already defined: %s", name))
	}

	o := testSuite{}
	for _, opt := range opts {
		opt(&o)
	}

	e.suites[name] = o
}

// AddDefaultTestSuite adds the default suite, panics if already defined.
func (e *Environment) AddDefaultTestSuite(opts ...TestSuiteOpt) {
	e.AddTestSuite(TestSuiteDefault, append([]TestSuiteOpt{WithoutBaseDefaultTestSuite()}, opts...)...)
}

// TestSuiteOpt is an option to midify a testSuite.
type TestSuiteOpt func(*testSuite)

// WithoutBaseDefaultTestSuite sets the provided testSuite to not include the base
// one.
func WithoutBaseDefaultTestSuite() TestSuiteOpt {
	return func(suite *testSuite) {
		suite.excludeBaseSuite = true
	}
}

// WithPackageManager sets the package manager a suite installs, as a value of
// LabelPackageManager. The suite skips features only the other package manager
// should pass. Suites install the current package manager by default.
func WithPackageManager(pm string) TestSuiteOpt {
	return func(suite *testSuite) {
		suite.packageManager = pm
	}
}

// WithLabelsToSelect sets the provided testSuite to include the provided
// labels, if not already specified by the user.
func WithLabelsToSelect(labels features.Labels) TestSuiteOpt {
	return func(suite *testSuite) {
		suite.labelsToSelect = labels
	}
}

// WithHelmInstallOpts sets the provided testSuite to include the provided
// helm install options.
func WithHelmInstallOpts(opts ...helm.Option) TestSuiteOpt {
	return func(suite *testSuite) {
		suite.helmInstallOpts = append(suite.helmInstallOpts, opts...)
	}
}

// WithConditionalEnvSetupFuncs sets the provided testSuite to include the
// provided env setup funcs, if the condition is true, when evaluated.
func WithConditionalEnvSetupFuncs(condition func() bool, funcs ...env.Func) TestSuiteOpt {
	return func(suite *testSuite) {
		suite.additionalSetupFuncs = append(suite.additionalSetupFuncs, conditionalSetupFunc{condition, funcs})
	}
}

// HelmOptions valid for installing and upgrading the Crossplane Helm chart.
// Used to install Crossplane before any test starts, but some tests also use
// these options - for example to reinstall Crossplane with a feature flag
// enabled.
func (e *Environment) HelmOptions(extra ...helm.Option) []helm.Option {
	return append(e.GetSelectedSuiteInstallOpts(), extra...)
}

// HelmOptionsToSuite returns the Helm options for the specified suite,
// appending additional specified ones.
func (e *Environment) HelmOptionsToSuite(suite string, extra ...helm.Option) []helm.Option {
	return append(e.getSuiteInstallOpts(suite), extra...)
}

// ShouldInstallCrossplane returns true if the test should install Crossplane
// before starting.
func (e *Environment) ShouldInstallCrossplane() bool {
	return *e.preinstallCrossplane
}

// ShouldDestroyKindCluster returns true if the test should destroy the kind
// cluster after finishing.
func (e *Environment) ShouldDestroyKindCluster() bool {
	return *e.destroyKindCluster && e.IsKindCluster()
}

// GetSelectedSuiteLabels returns the labels to select for the selected suite.
func (e *Environment) getSelectedSuiteLabels() features.Labels {
	if !e.selectedTestSuite.set {
		return nil
	}

	return e.suites[e.selectedTestSuite.String()].labelsToSelect
}

// GetSelectedSuiteAdditionalEnvSetup returns the additional env setup funcs
// for the selected suite, to be run before installing Crossplane, if required.
func (e *Environment) GetSelectedSuiteAdditionalEnvSetup() (out []env.Func) {
	selectedTestSuite := e.selectedTestSuite.String()
	for _, s := range e.suites[selectedTestSuite].additionalSetupFuncs {
		if s.condition() {
			out = append(out, s.f...)
		}
	}

	if selectedTestSuite == TestSuiteDefault {
		for name, suite := range e.suites {
			if name == TestSuiteDefault {
				continue
			}

			for _, setupFunc := range suite.additionalSetupFuncs {
				if setupFunc.condition() {
					out = append(out, setupFunc.f...)
				}
			}
		}
	}

	return out
}

// EnrichLabels returns the provided labels enriched with the selected suite
// labels, preserving user-specified ones in case of key conflicts.
func (e *Environment) EnrichLabels(labels features.Labels) features.Labels {
	if e.isSelectingTests() {
		return labels
	}

	if labels == nil {
		labels = make(features.Labels)
	}

	for k, v := range e.getSelectedSuiteLabels() {
		if _, ok := labels[k]; ok {
			continue
		}

		labels[k] = v
	}

	return labels
}

// EnrichSkipLabels returns the provided skip labels enriched to skip features
// that only the package manager the selected suite doesn't install should
// pass. A user who sets their own LabelPackageManager skip label, for example
// -skip-labels package-manager=none, overrides this to run those features
// anyway.
func (e *Environment) EnrichSkipLabels(labels features.Labels) features.Labels {
	if labels == nil {
		labels = make(features.Labels)
	}

	if _, ok := labels[LabelPackageManager]; !ok {
		skip := PackageManagerLockRevisions
		if s, ok := e.suites[e.selectedTestSuite.String()]; ok && s.packageManager == PackageManagerLockRevisions {
			skip = PackageManagerCurrent
		}
		labels[LabelPackageManager] = []string{skip}
	}

	return labels
}

func (e *Environment) isSelectingTests() bool {
	if e.specificTestSelected == nil {
		f := flag.Lookup("test.run")
		e.specificTestSelected = new(f != nil && f.Value.String() != "")
	}

	return *e.specificTestSelected
}
