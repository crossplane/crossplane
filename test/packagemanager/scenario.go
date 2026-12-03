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
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/feature"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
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

	// ExpectedFailures are known bugs that make a controller set fail the
	// scenario, by controller set. Each says how its bug makes the
	// controller set fail, so the scenario still catches other regressions
	// while the bugs are open.
	ExpectedFailures map[string][]ExpectedFailure
}

// An ExpectedFailure marks a scenario a controller set fails because of a known
// bug. The scenario still runs. If it fails only as its expected failures say,
// the test passes and logs how it failed. If it fails any other way, or would
// pass without one of its expected failures, the test fails, so whoever fixes a
// bug removes its marker.
//
// An expected failure says how its bug makes the controller set fail in exactly
// one of these ways: the fields it makes differ, the part of the state it
// changes, the state it reaches, or the step it makes fail.
type ExpectedFailure struct {
	// Finding that explains the failure, like a review finding or an issue.
	Finding string

	// Reason the controller set fails, in a sentence.
	Reason string

	// Differs lists the fields of State, like Packages or LockRevisions,
	// that the bug makes differ from what the scenario wants. Every other
	// field must match. Use it for a bug whose state varies between runs.
	Differs []string

	// Redact removes the part of a state the bug changes, like one
	// package's currentRevision. The scenario compares the rest.
	Redact func(State) State

	// Got is the state the bug makes the controller set reach. Any other
	// state that isn't the one the scenario wants fails the scenario. Where
	// another expected failure redacts part of the state, Got holds what
	// the scenario wants there, so each expected failure describes only
	// its own bug.
	Got *State

	// Step is the index of a step the bug makes fail, such as a Settle that
	// never settles. Any other step that fails, fails the scenario.
	Step *int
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
	// even before anyone fixes the bug. Use it for a bug whose state varies
	// between runs, and Want for any other.
	Differs []string

	// Want is the state the controller set reaches instead. A deliberate
	// change always says it. A current bug says it, or lists the fields it
	// Differs in. The controller set must reach exactly this state, which
	// isn't the scenario's, so fixing a bug fails the scenario until someone
	// removes the divergence.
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

	xfs := sc.ExpectedFailures[set.Name]
	switch {
	case unexpected != "":
		t.Error(unexpected)
	case len(xfs) == 0 && failure != "":
		t.Error(failure)
	case failure != "":
		t.Logf("Expected failure (%s):%s", findings(xfs), failure)
	case len(xfs) > 0:
		t.Errorf("\n%s\n%s package manager no longer fails (%s). Remove the expected failures.", sc.Reason, set.Name, findings(xfs))
	}
}

// findings describes expected failures by their findings and reasons.
func findings(xfs []ExpectedFailure) string {
	out := make([]string, len(xfs))
	for i, xf := range xfs {
		out[i] = xf.Finding + ": " + xf.Reason
	}
	return strings.Join(out, "; ")
}

// run the scenario against the supplied controller set. It returns why the
// controller set failed the scenario, or an empty string if it passed. If the
// controller set fails in a way its expected failures don't say, or would pass
// without one of them, it returns why as unexpected.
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

	xfs := sc.ExpectedFailures[set.Name]

	for i, s := range sc.Steps {
		if err := s.Run(ctx, t, h); err != nil {
			got, _ := h.Observe(ctx)
			failure := fmt.Sprintf("\n%s\n%s package manager: step %d (%T): %v\n\nState:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, i, s, err, toYAML(got), h.Explain(ctx))
			// A step that fails compares nothing, so it's only the
			// expected failure if one says its bug makes this step
			// fail.
			if len(xfs) > 0 && !expectsStep(xfs, i) {
				return failure, fmt.Sprintf("%s\n\nNo expected failure (%s) says step %d fails.", failure, findings(xfs), i)
			}
			return failure, ""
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
	for _, u := range sc.Undecided {
		t.Logf("Not compared, because it's undecided: %s", u.Question)
	}
	raw := got
	want, got := sc.decided(sc.Want), sc.decided(got)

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
		if len(xfs) == 0 {
			return failure, ""
		}

		if why := unexpectedFailure(xfs, want, got, sc.decided); why != "" {
			return failure, fmt.Sprintf("\n%s\n%s package manager %s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, why, toYAML(raw), h.Explain(ctx))
		}
		return failure, ""
	case d.Want != nil:
		dw := sc.decided(*d.Want)
		if cmp.Diff(want, dw, cmpopts.EquateEmpty()) == "" {
			return fmt.Sprintf("\n%s\n%s package manager's known divergence (%s) wants the state the scenario wants. Remove the known divergence.", sc.Reason, set.Name, d.Reason), ""
		}
		if diff := cmp.Diff(dw, got, cmpopts.EquateEmpty()); diff != "" {
			return fmt.Sprintf("\n%s\n%s package manager (known divergence: %s): -want, +got:\n%s\n\nGot:\n%s\n\nConditions:\n%s", sc.Reason, set.Name, d.Reason, diff, toYAML(raw), h.Explain(ctx)), ""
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

// decided returns a state without the parts the scenario leaves undecided.
func (sc Scenario) decided(s State) State {
	for _, u := range sc.Undecided {
		s = u.Redact(s)
	}
	return s
}

// expectsStep returns true if an expected failure says its bug makes the step
// at the supplied index fail.
func expectsStep(xfs []ExpectedFailure, step int) bool {
	return slices.ContainsFunc(xfs, func(xf ExpectedFailure) bool { return xf.Step != nil && *xf.Step == step })
}

func (sc Scenario) validate(set ControllerSet) error {
	if sc.Evidence == "" {
		return errors.New("a scenario must cite evidence for its classification")
	}

	for name, xfs := range sc.ExpectedFailures {
		if !slices.ContainsFunc(ControllerSets, func(cs ControllerSet) bool { return cs.Name == name }) {
			return errors.Errorf("an expected failure names unknown controller set %q", name)
		}
		for _, xf := range xfs {
			if err := xf.validate(len(sc.Steps)); err != nil {
				return errors.Wrapf(err, "invalid expected failure for the %s package manager", name)
			}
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
		if set.Name == CurrentPackageManager && (!diverges || (d.Want != nil) == (len(d.Differs) > 0)) {
			return errors.New("a current bug needs a divergence for the current package manager that either says the state it reaches or lists the fields it differs in")
		}
		if err := stateFields(d.Differs); err != nil {
			return errors.Wrap(err, "invalid divergence")
		}
	default:
		return errors.Errorf("unknown classification %q", sc.Classification)
	}

	return nil
}

// validate an expected failure of a scenario with the supplied number of steps.
func (xf ExpectedFailure) validate(steps int) error {
	if xf.Finding == "" || xf.Reason == "" {
		return errors.New("an expected failure needs a finding and a reason")
	}
	ways := 0
	for _, given := range []bool{len(xf.Differs) > 0, xf.Redact != nil, xf.Got != nil, xf.Step != nil} {
		if given {
			ways++
		}
	}
	if ways != 1 {
		return errors.Errorf("%s: an expected failure must say how it fails in exactly one way: the fields it differs in, what to redact, the state it reaches, or the step that fails", xf.Finding)
	}
	if xf.Step != nil && (*xf.Step < 0 || *xf.Step >= steps) {
		return errors.Errorf("%s: step %d doesn't exist", xf.Finding, *xf.Step)
	}
	return errors.Wrap(stateFields(xf.Differs), xf.Finding)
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
//
// Starting the package manager again is a restart. It forgets what it keeps
// in memory, such as backoffs, and checks again whether to adopt what's
// installed. A scenario that uses ApplyTogether covers a restart too.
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

	// Down is how long the package manager stays stopped, as if
	// Crossplane's pod took that long to start again. Runtimes keep running
	// while it's down.
	Down time.Duration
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
	return h.Restart(ctx, t, s.Down)
}

// AwaitLockRevision waits until a LockRevision's Active condition has a
// reason, such as AwaitingApproval. It does nothing for a package manager that
// doesn't use LockRevisions.
type AwaitLockRevision struct {
	Reason string

	// Locks are revisions the LockRevision must lock, named as State names
	// them, like provider-nop@v0.4.0. Only a LockRevision that locks all of
	// them counts, so a scenario can wait for a change to commit while an
	// earlier LockRevision is still committed.
	Locks []string

	// Within is how long to wait. Defaults to two minutes.
	Within time.Duration
}

// Run the step.
func (s AwaitLockRevision) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	if !h.cfg.Set.LockRevisions {
		return nil
	}
	within := s.Within
	if within == 0 {
		within = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	timedOut := errors.Errorf("no LockRevision became %s", s.Reason)
	if len(s.Locks) > 0 {
		timedOut = errors.Errorf("no LockRevision that locks %s became %s", strings.Join(s.Locks, ", "), s.Reason)
	}
	for {
		var lrs []LockRevision
		revs, err := h.revisions(ctx)
		if err == nil {
			lrs, err = h.lockRevisions(ctx, revisionNames(revs).normalise)
		}
		// A request the timeout cut short failed because we waited too
		// long, not because the API server failed.
		if ctx.Err() != nil {
			return timedOut
		}
		if err != nil {
			return err
		}
		for _, lr := range lrs {
			if lr.Reason == s.Reason && !slices.ContainsFunc(s.Locks, func(r string) bool { return !slices.Contains(lr.Locks, r) }) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return timedOut
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// AwaitHealthyRuntime waits until an active revision of a package reports its
// runtime healthy.
type AwaitHealthyRuntime struct {
	// Package the revision installs, like
	// xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0.
	Package string
}

// Run the step.
func (s AwaitHealthyRuntime) Run(ctx context.Context, _ *testing.T, h *Harness) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	timedOut := errors.Errorf("no active revision of %s reported its runtime healthy", s.Package)
	for {
		revs, err := h.revisions(ctx)
		if ctx.Err() != nil {
			return timedOut
		}
		if err != nil {
			return err
		}
		for _, r := range revs {
			if r.GetPackageRevisionSpec().Package == s.Package && r.GetPackageRevisionSpec().DesiredState == pkgv1.PackageRevisionActive && r.GetCondition(pkgv1.TypeRuntimeHealthy).Status == corev1.ConditionTrue {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return timedOut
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
			return h.Restart(ctx, t, 0)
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
	unsettled := func() error {
		return errors.Errorf("control plane didn't settle. It last changed like this: -before, +after:\n%s", diff)
	}

	for {
		s, err := h.Observe(ctx)
		if ctx.Err() != nil {
			return unsettled()
		}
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
			return unsettled()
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

// unexpectedFailure returns why a state that differs from the one a scenario
// wants isn't how the supplied expected failures say, or an empty string if it
// is. The state must differ only as they say, and differ as it does because of
// all of them. The decided function removes whatever the scenario leaves
// undecided from a state an expected failure pins.
func unexpectedFailure(xfs []ExpectedFailure, want, got State, decided func(State) State) string {
	if diff := expectedDiff(xfs, -1, want, got, decided); diff != "" {
		return fmt.Sprintf("fails in a way its expected failures (%s) don't say:\n%s", findings(xfs), diff)
	}
	var fixed []ExpectedFailure
	for i, xf := range xfs {
		if expectedDiff(xfs, i, want, got, decided) == "" {
			fixed = append(fixed, xf)
		}
	}
	if len(fixed) > 0 {
		return fmt.Sprintf("no longer fails because of some of its expected failures (%s). Remove them.\n\n-want, +got:\n%s", findings(fixed), cmp.Diff(want, got, cmpopts.EquateEmpty()))
	}
	return ""
}

// expectedDiff compares a state with the one a scenario wants, as the supplied
// expected failures say the controller set fails, except the one at index skip.
// It returns an empty string if the state is one the expected failures allow,
// or how it differs from each state they allow. The decided function removes
// whatever the scenario leaves undecided from a state an expected failure pins.
func expectedDiff(xfs []ExpectedFailure, skip int, want, got State, decided func(State) State) string {
	var ignore []string
	var pinned []State
	for i, xf := range xfs {
		if i == skip {
			continue
		}
		ignore = append(ignore, xf.Differs...)
		if xf.Got != nil {
			pinned = append(pinned, decided(*xf.Got))
		}
	}
	for i, xf := range xfs {
		if i == skip || xf.Redact == nil {
			continue
		}
		want, got = xf.Redact(want), xf.Redact(got)
		for j := range pinned {
			pinned[j] = xf.Redact(pinned[j])
		}
	}

	opts := []cmp.Option{cmpopts.EquateEmpty(), ignoreFields(ignore)}
	diff := cmp.Diff(want, got, opts...)
	if diff == "" {
		return ""
	}
	out := &strings.Builder{}
	out.WriteString("Compared with the state the scenario wants: -want, +got:\n" + diff)
	for _, p := range pinned {
		pd := cmp.Diff(p, got, opts...)
		if pd == "" {
			return ""
		}
		out.WriteString("\nCompared with the state an expected failure reaches: -expected failure, +got:\n" + pd)
	}
	return out.String()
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
