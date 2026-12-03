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

package history

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

type option func(lr *v1alpha1.LockRevision)

// lockRevision returns a LockRevision that's approved, but hasn't started.
func lockRevision(name string, rev int64, opts ...option) v1alpha1.LockRevision {
	lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: v1alpha1.LockRevisionActive}}
	lr.SetName(name)
	for _, o := range opts {
		o(&lr)
	}
	return lr
}

func withActive(status corev1.ConditionStatus, reason xpv2.ConditionReason) option {
	return func(lr *v1alpha1.LockRevision) {
		lr.SetConditions(xpv2.Condition{Type: v1alpha1.TypeActive, Status: status, Reason: reason})
	}
}

func withPhase(p v1alpha1.ActivationPhase) option {
	return func(lr *v1alpha1.LockRevision) { lr.Status.Phase = p }
}

func withDesiredState(s v1alpha1.LockRevisionDesiredState) option {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.DesiredState = s }
}

func withDeleted() option {
	return func(lr *v1alpha1.LockRevision) {
		now := metav1.Now()
		lr.SetDeletionTimestamp(&now)
	}
}

func withOrigin(o v1alpha1.LockRevisionOrigin) option {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Origin = o }
}

func withBase(name string) option {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Base = name }
}

func withPackages(pkgs ...v1alpha1.LockedPackage) option {
	return func(lr *v1alpha1.LockRevision) { lr.Spec.Packages = pkgs }
}

// committed, degraded, activating, failed, and superseded return options
// that set the Active condition and phase as activation leaves them.
func committed() []option {
	return []option{withPhase(v1alpha1.PhaseDone), withActive(corev1.ConditionTrue, v1alpha1.ReasonCommitted)}
}

func degraded() []option {
	return []option{withPhase(v1alpha1.PhaseDone), withActive(corev1.ConditionTrue, v1alpha1.ReasonDegraded)}
}

func activating(p v1alpha1.ActivationPhase) []option {
	return []option{withPhase(p), withActive(corev1.ConditionFalse, v1alpha1.ReasonActivating)}
}

func failed() []option {
	return []option{withPhase(v1alpha1.PhaseHandOff), withActive(corev1.ConditionFalse, v1alpha1.ReasonFailed)}
}

func superseded() []option {
	return []option{withPhase(v1alpha1.PhaseDone), withActive(corev1.ConditionFalse, v1alpha1.ReasonSuperseded)}
}

func names(lockRevisions []v1alpha1.LockRevision) []string {
	out := make([]string, 0, len(lockRevisions))
	for _, lr := range lockRevisions {
		out = append(out, lr.GetName())
	}
	return out
}

// name returns the name of a LockRevision, or "" for nil.
func name(lr *v1alpha1.LockRevision) string {
	if lr == nil {
		return ""
	}
	return lr.GetName()
}

func TestIsAdopted(t *testing.T) {
	cases := map[string]struct {
		reason string
		lr     v1alpha1.LockRevision
		want   bool
	}{
		"Adopted": {
			reason: "A LockRevision adoption created locks packages the control plane already ran.",
			lr:     lockRevision("a", 1, withOrigin(v1alpha1.LockRevisionAdopted)),
			want:   true,
		},
		"Planned": {
			reason: "A LockRevision the package manager planned isn't adopted.",
			lr:     lockRevision("a", 1, withOrigin(v1alpha1.LockRevisionPlanned)),
			want:   false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := IsAdopted(&tc.lr)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nIsAdopted(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPredicates(t *testing.T) {
	type want struct {
		Activating bool
		Failed     bool
		Started    bool
	}
	cases := map[string]struct {
		reason string
		lr     v1alpha1.LockRevision
		want   want
	}{
		"Pending": {
			reason: "A LockRevision that hasn't started is neither activating nor failed.",
			lr:     lockRevision("a", 1, withActive(corev1.ConditionFalse, v1alpha1.ReasonPending)),
			want:   want{},
		},
		"AwaitingApproval": {
			reason: "A LockRevision that awaits approval hasn't started.",
			lr:     lockRevision("a", 1, withDesiredState(v1alpha1.LockRevisionInactive), withActive(corev1.ConditionFalse, v1alpha1.ReasonAwaitingApproval)),
			want:   want{},
		},
		"Activating": {
			reason: "A LockRevision with a phase whose Active condition says it's activating is activating.",
			lr:     lockRevision("a", 1, activating(v1alpha1.PhaseExpand)...),
			want:   want{Activating: true, Started: true},
		},
		"ActivatingWithoutPhase": {
			reason: "A LockRevision with no phase hasn't started, whatever its Active condition says.",
			lr:     lockRevision("a", 1, withActive(corev1.ConditionFalse, v1alpha1.ReasonActivating)),
			want:   want{},
		},
		"Committed": {
			reason: "A committed LockRevision started and is no longer activating.",
			lr:     lockRevision("a", 1, committed()...),
			want:   want{Started: true},
		},
		"Failed": {
			reason: "An aborted LockRevision started and failed.",
			lr:     lockRevision("a", 1, failed()...),
			want:   want{Failed: true, Started: true},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := want{Activating: IsActivating(&tc.lr), Failed: IsFailed(&tc.lr), Started: IsStarted(&tc.lr)}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nIsActivating, IsFailed, IsStarted: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestContracting(t *testing.T) {
	cases := map[string]struct {
		reason        string
		lockRevisions []v1alpha1.LockRevision
		want          string
	}{
		"Contracting": {
			reason: "The LockRevision in the contract phase is contracting.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("old", 1, superseded()...),
				lockRevision("contracting", 2, withPhase(v1alpha1.PhaseContract), withActive(corev1.ConditionTrue, v1alpha1.ReasonCommitted)),
				lockRevision("next", 3),
			},
			want: "contracting",
		},
		"NoneContracting": {
			reason: "No LockRevision is contracting unless one is in the contract phase.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("active", 1, committed()...),
				lockRevision("activating", 2, activating(v1alpha1.PhaseCommit)...),
			},
			want: "",
		},
		"Empty": {
			reason: "A control plane with no LockRevisions has none contracting.",
			want:   "",
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := name(Contracting(tc.lockRevisions))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nContracting(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestActive(t *testing.T) {
	cases := map[string]struct {
		reason        string
		lockRevisions []v1alpha1.LockRevision
		want          string
	}{
		"NewestCommitted": {
			reason: "The newest committed LockRevision is active, wherever it is in the list.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("three", 3, committed()...),
				lockRevision("two", 2, committed()...),
			},
			want: "three",
		},
		"Degraded": {
			reason: "A LockRevision that rolled forward degraded is active.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, superseded()...),
				lockRevision("two", 2, degraded()...),
			},
			want: "two",
		},
		"IgnoresUncommitted": {
			reason: "A newer LockRevision that's activating, failed, or waiting doesn't displace the active one.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, failed()...),
				lockRevision("three", 3, activating(v1alpha1.PhaseHandOff)...),
				lockRevision("four", 4),
			},
			want: "one",
		},
		"NoneActive": {
			reason: "There's no active LockRevision until one commits.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, activating(v1alpha1.PhaseExpand)...),
			},
			want: "",
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := name(Active(tc.lockRevisions))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nActive(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestActivating(t *testing.T) {
	cases := map[string]struct {
		reason        string
		lockRevisions []v1alpha1.LockRevision
		want          string
	}{
		"Activating": {
			reason: "The LockRevision that started and hasn't committed or failed is activating.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("active", 1, committed()...),
				lockRevision("failed", 2, failed()...),
				lockRevision("activating", 3, activating(v1alpha1.PhasePromote)...),
				lockRevision("next", 4),
			},
			want: "activating",
		},
		"Aborting": {
			reason: "A LockRevision that's aborting is still activating: it's restoring the runtimes that ran before it.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("active", 1, committed()...),
				lockRevision("aborting", 2, withPhase(v1alpha1.PhaseHandOff), withActive(corev1.ConditionFalse, v1alpha1.ReasonAborting)),
			},
			want: "aborting",
		},
		"RollingForward": {
			reason: "A LockRevision that's rolling forward is still activating.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("active", 1, committed()...),
				lockRevision("rolling", 2, withPhase(v1alpha1.PhasePromote), withActive(corev1.ConditionFalse, v1alpha1.ReasonRollingForward)),
			},
			want: "rolling",
		},
		"NoneActivating": {
			reason: "No LockRevision is activating while the next one waits to start.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("active", 1, committed()...),
				lockRevision("next", 2, withActive(corev1.ConditionFalse, v1alpha1.ReasonPending)),
			},
			want: "",
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := name(Activating(tc.lockRevisions))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nActivating(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNext(t *testing.T) {
	cases := map[string]struct {
		reason        string
		lockRevisions []v1alpha1.LockRevision
		want          string
	}{
		"OldestWaiting": {
			reason: "The oldest approved LockRevision that builds on the active one activates next, wherever it is in the list.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("four", 4, withBase("one")),
				lockRevision("one", 1, committed()...),
				lockRevision("three", 3, withBase("one")),
			},
			want: "three",
		},
		"NoActive": {
			reason: "With no active LockRevision, the oldest approved one with no base activates next.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("two", 2),
				lockRevision("one", 1),
			},
			want: "one",
		},
		"OlderThanActive": {
			reason: "A LockRevision no newer than the active one never activates, even if it never started.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1),
				lockRevision("two", 2, committed()...),
			},
			want: "",
		},
		"SkipsStarted": {
			reason: "A LockRevision that started, including one that failed, doesn't activate again.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, append(failed(), withBase("one"))...),
				lockRevision("three", 3, append(activating(v1alpha1.PhaseExpand), withBase("one"))...),
				lockRevision("four", 4, withBase("one")),
			},
			want: "four",
		},
		"SkipsUnapproved": {
			reason: "A LockRevision that awaits approval doesn't activate.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, withBase("one"), withDesiredState(v1alpha1.LockRevisionInactive)),
				lockRevision("three", 3, withBase("one")),
			},
			want: "three",
		},
		"SkipsDeleted": {
			reason: "A LockRevision that's being deleted doesn't activate.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, withBase("one"), withDeleted()),
				lockRevision("three", 3, withBase("one")),
			},
			want: "three",
		},
		"WaitsForBase": {
			reason: "A LockRevision that builds on one that hasn't activated yet waits for it.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, append(activating(v1alpha1.PhaseHandOff), withBase("one"))...),
				lockRevision("three", 3, withBase("two")),
			},
			want: "",
		},
		"NeverOnFailedBase": {
			reason: "A LockRevision that builds on one that failed never activates. It would make the change that failed again.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
				lockRevision("two", 2, append(failed(), withBase("one"))...),
				lockRevision("three", 3, withBase("two")),
			},
			want: "",
		},
		"NoneWaiting": {
			reason: "Nothing activates next once every LockRevision has started.",
			lockRevisions: []v1alpha1.LockRevision{
				lockRevision("one", 1, committed()...),
			},
			want: "",
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := name(Next(tc.lockRevisions))
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nNext(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNewest(t *testing.T) {
	in := []v1alpha1.LockRevision{lockRevision("two", 2), lockRevision("three", 3), lockRevision("one", 1)}

	got := Newest(in)
	if diff := cmp.Diff([]string{"three", "two", "one"}, names(got)); diff != "" {
		t.Errorf("\nNewest sorts LockRevisions from the highest revision to the lowest.\nNewest(...): -want, +got:\n%s", diff)
	}
	if diff := cmp.Diff([]string{"two", "three", "one"}, names(in)); diff != "" {
		t.Errorf("\nNewest doesn't reorder the LockRevisions it's passed.\nNewest(...): -want, +got:\n%s", diff)
	}
}

func TestMaxRevision(t *testing.T) {
	cases := map[string]struct {
		reason        string
		lockRevisions []v1alpha1.LockRevision
		want          int64
	}{
		"Highest": {
			reason:        "The highest revision of any LockRevision, wherever it is in the list.",
			lockRevisions: []v1alpha1.LockRevision{lockRevision("two", 2), lockRevision("five", 5), lockRevision("one", 1)},
			want:          5,
		},
		"Empty": {
			reason: "A control plane with no LockRevisions has revision zero, so the first is revision one.",
			want:   0,
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := MaxRevision(tc.lockRevisions)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nMaxRevision(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestName(t *testing.T) {
	cases := map[string]struct {
		reason   string
		revision int64
		want     string
	}{
		"Revision": {
			reason:   "A LockRevision is named for its revision number, so two package managers can't both create the next one.",
			revision: 7,
			want:     "lock-7",
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := Name(tc.revision)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nName(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPackages(t *testing.T) {
	provider := v1alpha1.LockedPackage{Kind: plan.KindProvider, Name: "nop", Revision: "nop-1"}
	function := v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "nop", Revision: "nop-2"}

	cases := map[string]struct {
		reason string
		lr     *v1alpha1.LockRevision
		want   map[plan.Key]v1alpha1.LockedPackage
	}{
		"ByKindAndName": {
			reason: "Packages of different kinds may share a name.",
			lr:     new(lockRevision("a", 1, withPackages(provider, function))),
			want: map[plan.Key]v1alpha1.LockedPackage{
				{Kind: plan.KindProvider, Name: "nop"}: provider,
				{Kind: plan.KindFunction, Name: "nop"}: function,
			},
		},
		"Nil": {
			reason: "A missing LockRevision installs no packages.",
			lr:     nil,
			want:   map[plan.Key]v1alpha1.LockedPackage{},
		},
	}
	for n, tc := range cases {
		t.Run(n, func(t *testing.T) {
			got := Packages(tc.lr)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nPackages(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
