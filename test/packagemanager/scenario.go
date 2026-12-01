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
	"context"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/spf13/afero"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"

	pkgv1alpha1 "github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	pkgcontroller "github.com/crossplane/crossplane/v2/internal/controller/pkg/controller"
)

// A Classification says what a scenario expects of each controller set.
type Classification string

// Classifications.
const (
	// Keep means both controller sets must behave as the scenario wants.
	Keep Classification = "Keep"

	// DeliberateChange means the LockRevision package manager behaves as the
	// scenario wants, and the current package manager behaves differently on
	// purpose. Its divergence says how.
	DeliberateChange Classification = "DeliberateChange"

	// CurrentBug means the scenario wants the correct behaviour, and the
	// current package manager doesn't do it. Its divergence is known.
	CurrentBug Classification = "CurrentBug"
)

// A Scenario is a sequence of changes to a control plane, and the state the
// package manager should leave it in.
type Scenario struct {
	// Reason the scenario matters, in a sentence.
	Reason string

	// Classification of the behaviour the scenario covers.
	Classification Classification

	// Evidence for the classification, such as a section of the design or
	// an issue.
	Evidence string

	// Question that needs answering before anyone can say what the scenario
	// should want. A scenario with a question runs its steps, logs the state
	// it reaches, and skips.
	Question string

	// Registry maps references to the fixture images they start out pointing
	// at.
	Registry map[string]string

	// Features to enable in addition to Crossplane's defaults.
	Features []feature.Flag

	// Version of Crossplane the package manager reports. Defaults to
	// DefaultVersion.
	Version string

	// ActivationDeadline by which a LockRevision's runtimes must become
	// ready. Defaults to DefaultActivationDeadline.
	ActivationDeadline time.Duration

	// ReadyFor is how long the LockRevision package manager waits for a
	// runtime to stay healthy. Defaults to ReadyFor.
	ReadyFor time.Duration

	// PackageRuntime runs package runtimes. Defaults to Deployments.
	PackageRuntime pkgcontroller.PackageRuntime

	// RBAC runs the RBAC manager's role controller, and compares the APIs
	// it grants each provider.
	RBAC bool

	// Fields of CRD schemas to observe, as <crd>/<version>/<path>, like
	// nopresources.nop.crossplane.io/v1alpha1/spec.providerRef. The state
	// lists those that exist. A field that ends in #<keyword>, like
	// status.conditions#x-kubernetes-list-type, observes a keyword of the
	// field's schema. The state lists it with =<value> appended, if the
	// field sets the keyword.
	Fields []string

	// Pods runs a pod for each runtime Deployment, so a runtime takes time
	// to stop, and observes providers that ran pods of two revisions at
	// once.
	Pods bool

	// Steps to run, in order.
	Steps []Step

	// Want is the state the package manager should reach.
	Want State

	// Undecided parts of the state, which the scenario doesn't compare.
	Undecided []Undecided

	// Divergences are known differences from Want, by controller set.
	Divergences map[string]Divergence

	// ExpectedFailures are controller sets known to fail the scenario,
	// because of a bug nobody has fixed yet.
	ExpectedFailures map[string]ExpectedFailure
}

// An ExpectedFailure marks a scenario a controller set fails because of a known
// bug. The scenario still runs. If it fails the test passes, and logs how it
// failed. If it passes the test fails, so whoever fixes the bug removes the
// marker.
type ExpectedFailure struct {
	// Finding that explains the failure, like a review finding or an issue.
	Finding string

	// Reason the controller set fails, in a sentence.
	Reason string

	// Differs lists the fields of State, like Packages or LockRevisions,
	// that the bug makes differ from what the scenario wants. Every other
	// field must match, so the scenario still catches other regressions
	// while the bug is open. A step that fails, such as one that waits for
	// the control plane to settle, fails the scenario without comparing
	// fields, and counts as the expected failure.
	Differs []string
}

// Undecided is part of a scenario's state whose behaviour nobody has decided.
type Undecided struct {
	// Question that needs answering.
	Question string

	// Redact removes the undecided part from a state.
	Redact func(State) State
}

// A Divergence is a controller set's known difference from what a scenario
// wants.
type Divergence struct {
	// Reason the controller set diverges.
	Reason string

	// Differs lists the fields of State, like Lock or Revisions, that a
	// current bug makes differ from what the scenario wants. Every other field
	// must match, which catches a mistake in the rest of the scenario's Want
	// even before anyone fixes the bug.
	Differs []string

	// Want is the state the controller set reaches instead, for a
	// deliberate change. It's nil for a current bug. The controller set must
	// still fail to reach the scenario's state, so fixing the bug fails the
	// scenario until someone removes the divergence.
	Want *State
}

// DefaultVersion of Crossplane the package manager reports.
const DefaultVersion = "v2.5.0"

// Run the scenario against the supplied controller set.
func (sc Scenario) Run(t *testing.T, f *Fixtures, set ControllerSet, log bool) {
	t.Helper()

	if err := sc.validate(set); err != nil {
		t.Fatal(err)
	}

	failure, unexpected := sc.run(t, f, set, log)

	xf, expected := sc.ExpectedFailures[set.Name]
	switch {
	case unexpected != "":
		t.Error(unexpected)
	case !expected && failure != "":
		t.Error(failure)
	case expected && failure != "":
		t.Logf("Expected failure (%s: %s):%s", xf.Finding, xf.Reason, failure)
	case expected:
		t.Errorf("\n%s\n%s package manager no longer fails (%s: %s). Remove the expected failure.", sc.Reason, set.Name, xf.Finding, xf.Reason)
	}
}

// run the scenario against the supplied controller set. It returns why the
// controller set failed the scenario, or an empty string if it passed. If the
// controller set is expected to fail, but its state differs in fields the
// expected failure doesn't list, it returns why as unexpected.
func (sc Scenario) run(t *testing.T, f *Fixtures, set ControllerSet, log bool) (failure, unexpected string) {
	t.Helper()

	v := sc.Version
	if v == "" {
		v = DefaultVersion
	}

	h := Start(t, f, Config{Set: set, Features: sc.Features, Version: v, ActivationDeadline: sc.ActivationDeadline, ReadyFor: sc.ReadyFor, PackageRuntime: sc.PackageRuntime, RBAC: sc.RBAC, Fields: sc.Fields, Pods: sc.Pods, Log: log})
	ctx := t.Context()

	for ref, img := range sc.Registry {
		if err := h.Registry.Push(ctx, ref, img); err != nil {
			t.Fatal(err)
		}
	}

	for i, s := range sc.Steps {
		if err := s.Run(ctx, t, h); err != nil {
			got, _ := h.Observe(ctx)
			return fmt.Sprintf("\n%s\n%s package manager: step %d (%T): %v\n\nState:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, i, s, err, toYAML(got), h.Explain(ctx)), ""
		}
	}

	got, err := h.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if sc.Question != "" {
		t.Logf("State:\n%s\n\nConditions:\n%s", toYAML(got), h.Explain(ctx))
		t.Skipf("Undecided: %s", sc.Question)
	}

	// Report the whole state, but compare only what's decided.
	raw := got
	want := sc.Want
	for _, u := range sc.Undecided {
		t.Logf("Not compared, because it's undecided: %s", u.Question)
		want, got = u.Redact(want), u.Redact(got)
	}

	// A scenario's Want is what the LockRevision package manager reaches.
	// A controller set may differ from it everywhere in ways that are
	// deliberate, which it derives from the Want. The controller set that
	// ends the scenario, which a Switch step may have changed, reached the
	// state.
	for _, dc := range h.cfg.Set.Deliberate {
		want = dc.Derive(want)
	}

	d, diverges := sc.Divergences[set.Name]
	switch {
	case !diverges:
		diff := cmp.Diff(want, got, cmpopts.EquateEmpty())
		if diff == "" {
			break
		}
		failure = fmt.Sprintf("\n%s\n%s package manager: -want, +got:\n%s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, diff, toYAML(raw), h.Explain(ctx))
		// An expected failure may say which fields its bug makes
		// differ. The others must match.
		if xf, ok := sc.ExpectedFailures[set.Name]; ok && len(xf.Differs) > 0 {
			if diff := cmp.Diff(want, got, cmpopts.EquateEmpty(), ignoreFields(xf.Differs)); diff != "" {
				return failure, fmt.Sprintf("\n%s\n%s package manager fails in fields the expected failure (%s: %s) doesn't list: -want, +got:\n%s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, xf.Finding, xf.Reason, diff, toYAML(raw), h.Explain(ctx))
			}
		}
		return failure, ""
	case d.Want != nil:
		dw := *d.Want
		for _, u := range sc.Undecided {
			dw = u.Redact(dw)
		}
		if diff := cmp.Diff(dw, got, cmpopts.EquateEmpty()); diff != "" {
			return fmt.Sprintf("\n%s\n%s package manager (deliberate change: %s): -want, +got:\n%s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, d.Reason, diff, toYAML(raw), h.Explain(ctx)), ""
		}
	default:
		diff := cmp.Diff(want, got, cmpopts.EquateEmpty())
		if diff == "" {
			return fmt.Sprintf("\n%s\n%s package manager no longer diverges (%s). Remove the known divergence.", sc.Reason, set.Name, d.Reason), ""
		}
		if diff := cmp.Diff(want, got, cmpopts.EquateEmpty(), ignoreFields(d.Differs)); diff != "" {
			return fmt.Sprintf("\n%s\n%s package manager diverges in fields the known divergence (%s) doesn't list: -want, +got:\n%s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, d.Reason, diff, toYAML(raw), h.Explain(ctx)), ""
		}
		t.Logf("Known divergence (%s): -want, +got:\n%s\n\nConditions:\n%s", d.Reason, diff, h.Explain(ctx))
	}

	return "", ""
}

func (sc Scenario) validate(set ControllerSet) error {
	if sc.Evidence == "" {
		return errors.New("a scenario must cite evidence for its classification")
	}

	for name, xf := range sc.ExpectedFailures {
		if !slices.ContainsFunc(ControllerSets, func(cs ControllerSet) bool { return cs.Name == name }) {
			return errors.Errorf("an expected failure names unknown controller set %q", name)
		}
		if xf.Finding == "" || xf.Reason == "" || len(xf.Differs) == 0 {
			return errors.Errorf("the expected failure for the %s package manager needs a finding, a reason, and the fields it differs in", name)
		}
		if err := stateFields(xf.Differs); err != nil {
			return errors.Wrap(err, "invalid expected failure")
		}
		// A divergence already says how a controller set fails to reach
		// the scenario's state.
		if _, ok := sc.Divergences[name]; ok {
			return errors.Errorf("the %s package manager can't both diverge and be expected to fail", name)
		}
	}

	// A scenario with an open question doesn't compare state, so it needs no
	// divergences.
	if sc.Question != "" {
		return nil
	}

	d, diverges := sc.Divergences[set.Name]

	switch sc.Classification {
	case Keep:
		if len(sc.Divergences) > 0 {
			return errors.New("a scenario the package managers must both keep can't have divergences")
		}
	case DeliberateChange:
		if set.Name == CurrentPackageManager && (!diverges || d.Want == nil) {
			return errors.New("a deliberate change needs a divergence for the current package manager that says what it wants")
		}
	case CurrentBug:
		if set.Name == CurrentPackageManager && (!diverges || d.Want != nil || len(d.Differs) == 0) {
			return errors.New("a current bug needs a divergence for the current package manager that lists the fields it differs in, without a Want")
		}
		if err := stateFields(d.Differs); err != nil {
			return errors.Wrap(err, "invalid divergence")
		}
	default:
		return errors.Errorf("unknown classification %q", sc.Classification)
	}

	return nil
}

func toYAML(s State) string {
	b, err := yaml.Marshal(s)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// A Step changes the control plane, or waits for it to change.
type Step interface {
	Run(ctx context.Context, t *testing.T, h *Harness) error
}

// Apply server-side applies YAML manifests, separated by ---.
type Apply string

// Run the step.
func (s Apply) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	d := kyaml.NewYAMLOrJSONDecoder(strings.NewReader(string(s)), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := d.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return errors.Wrap(err, "cannot decode manifest")
		}
		if len(u.Object) == 0 {
			continue
		}
		if err := h.client.Patch(ctx, u, client.Apply, client.FieldOwner("harness"), client.ForceOwnership); err != nil { //nolint:staticcheck // We want to apply unstructured YAML.
			return errors.Wrapf(err, "cannot apply %s %s", u.GetKind(), u.GetName())
		}
	}
}

// ApplyTogether applies YAML manifests like Apply, while the package manager
// is stopped, then starts it again. The package manager sees every change at
// once, as it would if they arrived between two of its reconciles. Apply
// applies one manifest at a time, so the package manager may plan between
// them.
type ApplyTogether string

// Run the step.
func (s ApplyTogether) Run(ctx context.Context, t *testing.T, h *Harness) error {
	t.Helper()
	h.stop()

	// Cleanup calls stop again, so make it a no-op until start succeeds.
	h.stop = func() {}

	if err := Apply(s).Run(ctx, t, h); err != nil {
		return err
	}
	return h.start(ctx, t)
}

// Approve every LockRevision that awaits approval, by setting its
// desiredState to Active. It does nothing for a package manager that doesn't
// use LockRevisions.
type Approve struct{}

// Run the step.
func (s Approve) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	l := &pkgv1alpha1.LockRevisionList{}
	if err := h.client.List(ctx, l); err != nil {
		return errors.Wrap(err, "cannot list LockRevisions")
	}
	for i := range l.Items {
		lr := &l.Items[i]
		if lr.Spec.DesiredState == pkgv1alpha1.LockRevisionActive || lr.Status.Phase != "" {
			continue
		}
		lr.Spec.DesiredState = pkgv1alpha1.LockRevisionActive
		if err := h.client.Update(ctx, lr); err != nil {
			return errors.Wrapf(err, "cannot approve LockRevision %s", lr.GetName())
		}
	}
	return nil
}

// Delete deletes the objects YAML manifests identify, separated by ---.
type Delete string

// Run the step.
func (s Delete) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	d := kyaml.NewYAMLOrJSONDecoder(strings.NewReader(string(s)), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := d.Decode(&u.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return errors.Wrap(err, "cannot decode manifest")
		}
		if len(u.Object) == 0 {
			continue
		}
		if err := h.client.Delete(ctx, u); err != nil {
			return errors.Wrapf(err, "cannot delete %s %s", u.GetKind(), u.GetName())
		}
	}
}

// Push points a reference at a fixture image. Pushing to an existing tag moves
// it.
type Push struct {
	Ref   string
	Image string
}

// Run the step.
func (s Push) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	return h.Registry.Push(ctx, s.Ref, s.Image)
}

// PushVariant points a reference at a variant of a fixture image: its
// linux/amd64 manifest with annotations added, which gives it a digest of its
// own.
type PushVariant struct {
	Ref         string
	Image       string
	Annotations map[string]string
}

// Run the step.
func (s PushVariant) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	return h.Registry.PushVariant(ctx, s.Ref, s.Image, s.Annotations)
}

// PushAfter points a reference at a fixture image once the registry has served
// the reference's manifest Pulls times.
type PushAfter struct {
	Ref   string
	Image string
	Pulls int
}

// Run the step.
func (s PushAfter) Run(_ context.Context, _ *testing.T, h *Harness) error {
	return h.Registry.PushAfter(s.Ref, s.Image, s.Pulls)
}

// Fail requests for a repository's manifests and tags with an HTTP status,
// after letting the first After through. If Reference is set, only requests
// for that tag or digest count and fail.
type Fail struct {
	Repository string
	Reference  string
	Status     int
	After      int
}

// Run the step.
func (s Fail) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Registry.Fail(s.Repository, s.Reference, s.Status, s.After)
	return nil
}

// Restore requests for a repository.
type Restore struct {
	Repository string
}

// Run the step.
func (s Restore) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Registry.Restore(s.Repository)
	return nil
}

// RequireAuth makes the registry require basic auth credentials for a
// repository.
type RequireAuth struct {
	Repository string
	Username   string
	Password   string
}

// Run the step.
func (s RequireAuth) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Registry.RequireAuth(s.Repository, s.Username, s.Password)
	return nil
}

// Roll sets how rollouts of Deployments running an image go.
type Roll struct {
	Image   string
	Rollout Rollout
}

// Run the step.
func (s Roll) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Kubelet.Roll(s.Image, s.Rollout)
	return nil
}

// Record starts recording the registry requests the package manager makes.
type Record struct{}

// Run the step.
func (s Record) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Registry.Record()
	return nil
}

// Restart the package manager, as if Crossplane's container restarted. The
// package cache survives, as an emptyDir survives a container restart.
type Restart struct {
	// EmptyCache restarts with an empty package cache, as if Crossplane's
	// pod moved to another node.
	EmptyCache bool

	// Version of Crossplane to restart as, as if someone upgraded or
	// downgraded Crossplane. Defaults to the version it ran as before.
	Version string
}

// Run the step.
func (s Restart) Run(ctx context.Context, t *testing.T, h *Harness) error {
	t.Helper()
	if s.EmptyCache {
		h.cache = afero.NewMemMapFs()
	}
	if s.Version != "" {
		h.cfg.Version = s.Version
	}
	return h.Restart(ctx, t)
}

// AwaitLockRevision waits until a LockRevision's Active condition has a
// reason, such as AwaitingApproval. It does nothing for a package manager that
// doesn't use LockRevisions.
type AwaitLockRevision struct {
	Reason string
}

// Run the step.
func (s AwaitLockRevision) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	if !h.cfg.Set.LockRevisions {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		l := &pkgv1alpha1.LockRevisionList{}
		if err := h.client.List(ctx, l); err != nil {
			return errors.Wrap(err, "cannot list LockRevisions")
		}
		for _, lr := range l.Items {
			if string(lr.GetCondition(pkgv1alpha1.TypeActive).Reason) == s.Reason {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errors.Errorf("no LockRevision became %s", s.Reason)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// DeleteLockRevisions deletes every LockRevision whose Active condition has a
// reason, such as Activating. It does nothing for a package manager that
// doesn't use LockRevisions.
type DeleteLockRevisions struct {
	Reason string
}

// Run the step.
func (s DeleteLockRevisions) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	if !h.cfg.Set.LockRevisions {
		return nil
	}
	l := &pkgv1alpha1.LockRevisionList{}
	if err := h.client.List(ctx, l); err != nil {
		return errors.Wrap(err, "cannot list LockRevisions")
	}
	deleted := 0
	for i := range l.Items {
		lr := &l.Items[i]
		if string(lr.GetCondition(pkgv1alpha1.TypeActive).Reason) != s.Reason {
			continue
		}
		if err := h.client.Delete(ctx, lr); client.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete LockRevision %s", lr.GetName())
		}
		deleted++
	}
	if deleted == 0 {
		return errors.Errorf("no LockRevision is %s", s.Reason)
	}
	return nil
}

// Switch the package manager to another controller set, as if Crossplane
// restarted with different feature flags.
type Switch struct {
	// To is the name of the controller set to switch to.
	To string
}

// Run the step.
func (s Switch) Run(ctx context.Context, t *testing.T, h *Harness) error {
	t.Helper()
	for _, set := range ControllerSets {
		if set.Name == s.To {
			h.cfg.Set = set
			return h.Restart(ctx, t)
		}
	}
	return errors.Errorf("unknown controller set %q", s.To)
}

// DefaultQuiet is how long the control plane must go unchanged to settle. It's
// twice the harness's resync period, so every controller reconciles every
// object it watches at least once while the control plane is quiet.
const DefaultQuiet = 10 * time.Second

// Settle waits until the package manager's state, as Observe reports it, stops
// changing.
type Settle struct {
	// Quiet is how long the package manager's state must go unchanged.
	// Defaults to the controller set's quiet period.
	Quiet time.Duration
}

// Run the step.
func (s Settle) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	quiet := s.Quiet
	if quiet == 0 {
		quiet = h.cfg.Set.Quiet
	}
	if quiet == 0 {
		quiet = DefaultQuiet
	}

	ctx, cancel := context.WithTimeout(ctx, quiet+3*time.Minute)
	defer cancel()

	var last State
	var diff string
	since := time.Now()

	for {
		s, err := h.Observe(ctx)
		if err != nil {
			return err
		}

		if d := cmp.Diff(last, s); d != "" {
			diff = d
			last = s
			since = time.Now()
		}

		if time.Since(since) >= quiet {
			return nil
		}

		select {
		case <-ctx.Done():
			return errors.Errorf("control plane didn't settle. It last changed like this: -before, +after:\n%s", diff)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// MustParseState parses a State from YAML, rejecting unknown fields. It panics
// if it can't, so a malformed scenario fails the whole test binary at once.
func MustParseState(s string) State {
	st := State{}
	if err := yaml.UnmarshalStrict([]byte(s), &st); err != nil {
		panic(fmt.Sprintf("cannot parse State: %v\n%s", err, s))
	}
	sortState(&st)
	return st
}

// ignoreFields ignores the named fields of State.
func ignoreFields(fields []string) cmp.Option {
	return cmpopts.IgnoreFields(State{}, fields...)
}

// StopAfter sets how long the pods of Deployments running an image take to
// stop once their Deployment goes. It only matters to a scenario that runs
// pods.
type StopAfter struct {
	Image string
	After time.Duration
}

// Run the step.
func (s StopAfter) Run(_ context.Context, _ *testing.T, h *Harness) error {
	h.Kubelet.StopAfter(s.Image, s.After)
	return nil
}

// stateFields returns an error if any of the supplied names isn't a field of
// State.
func stateFields(names []string) error {
	for _, n := range names {
		if _, ok := reflect.TypeFor[State]().FieldByName(n); !ok {
			return errors.Errorf("%q isn't a field of State", n)
		}
	}
	return nil
}
