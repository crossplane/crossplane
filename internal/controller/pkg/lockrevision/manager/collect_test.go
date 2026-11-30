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

package manager

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// supersededLRs returns superseded LockRevisions lock-<from> to lock-<to>,
// with the supplied revision numbers.
func supersededLRs(from, to int64) []v1alpha1.LockRevision {
	var out []v1alpha1.LockRevision
	for i := from; i <= to; i++ {
		out = append(out, lockRevision(fmt.Sprintf("lock-%d", i), i, superseded()))
	}
	return out
}

func deleted(lrs ...v1alpha1.LockRevision) []write {
	out := make([]write, 0, len(lrs))
	for i := range lrs {
		out = append(out, write{Verb: "Delete", Object: &lrs[i]})
	}
	return out
}

func TestCollect(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		s *snapshot
	}
	type want struct {
		err    error
		writes []write
	}

	// Twelve LockRevisions, none of them active.
	twelve := supersededLRs(1, 12)

	nopPkg := provider("provider-nop", nop+":v0.4.0")
	inactiveRev := func(owner v1.Package, name string, n int64, mods ...revMod) v1.PackageRevision {
		return providerRevision(owner, name, nop+":v0.4.0", n, mods...)
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"RetainsTen": {
			reason: "The ten most recent LockRevisions are kept, and older ones deleted, newest first.",
			args:   args{s: &snapshot{lrs: twelve}},
			want:   want{writes: deleted(twelve[1], twelve[0])},
		},
		"RetainsActive": {
			reason: "The active LockRevision is kept, and doesn't count towards the ten, even if it's older than them.",
			args: args{s: &snapshot{lrs: append(
				[]v1alpha1.LockRevision{lockRevision("lock-1", 1, committed())},
				supersededLRs(2, 12)...)}},
			want: want{writes: deleted(lockRevision("lock-2", 2, superseded()))},
		},
		"RetainsActivatingAndWaiting": {
			reason: "A LockRevision that's activating, or hasn't started, is kept, and doesn't count towards the ten.",
			args: args{s: &snapshot{lrs: append(
				[]v1alpha1.LockRevision{lockRevision("lock-1", 1, activating()), lockRevision("lock-2", 2, awaitingApproval()), lockRevision("lock-3", 3, pending())},
				supersededLRs(4, 14)...)}},
			want: want{writes: deleted(lockRevision("lock-4", 4, superseded()))},
		},
		"RetainsFailedThatHolds": {
			reason: "A failed LockRevision that holds a root back is kept, and doesn't count towards the ten. One that holds nothing back does.",
			args: args{s: &snapshot{lrs: append(
				[]v1alpha1.LockRevision{
					lockRevision("lock-1", 1, failed("boom"), withPackages(lNop040), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-nop", To: nop + ":v0.4.0"})),
					lockRevision("lock-2", 2, failed("boom")),
				},
				supersededLRs(3, 12)...)}},
			want: want{writes: deleted(lockRevision("lock-2", 2, failed("boom")))},
		},
		"DeleteNotFound": {
			reason: "A LockRevision that's already gone is fine.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(kerrors.NewNotFound(schema.GroupResource{}, ""))}},
			args:   args{s: &snapshot{lrs: twelve}},
			want:   want{writes: deleted(twelve[1], twelve[0])},
		},
		"DeleteLockRevisionError": {
			reason: "We should return an error if we can't delete a LockRevision.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(errBoom)}},
			args:   args{s: &snapshot{lrs: twelve}},
			want: want{
				err:    errors.Wrap(errBoom, "cannot delete LockRevision lock-2"),
				writes: deleted(twelve[1]),
			},
		},
		"RevisionHistoryLimit": {
			reason: "A package keeps its newest inactive revision by default. Active revisions, those a retained LockRevision references, and those another package controls don't count.",
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{
					inactiveRev(nopPkg, "rev-1", 1),
					inactiveRev(nopPkg, "rev-3", 3),
					inactiveRev(nopPkg, "rev-2", 2),
					inactiveRev(nopPkg, "rev-4", 4),
					inactiveRev(nopPkg, "rev-5", 5, activeRev()),
					inactiveRev(nopPkg, "rev-6", 6, notControlled()),
					configurationRevision(nopPkg, "rev-7", nop+":v0.4.0", 7),
					inactiveRev(provider("other", nop+":v0.4.0"), "rev-8", 8),
				},
				lrs: []v1alpha1.LockRevision{
					lockRevision("lock-1", 1, committed(), withPackages(locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, "rev-4"))),
					lockRevision("lock-0", 0, superseded(), withPackages(locked(plan.KindConfiguration, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, "rev-2"))),
				},
			}},
			want: want{writes: []write{
				{Verb: "Delete", Object: inactiveRev(nopPkg, "rev-2", 2)},
				{Verb: "Delete", Object: inactiveRev(nopPkg, "rev-1", 1)},
			}},
		},
		"RevisionHistoryLimitTwo": {
			reason: "A package keeps as many inactive revisions as its revisionHistoryLimit says.",
			args: args{s: &snapshot{
				packages: []v1.Package{provider("provider-nop", nop+":v0.4.0", withRevisionHistoryLimit(2))},
				revisions: []v1.PackageRevision{
					inactiveRev(nopPkg, "rev-1", 1),
					inactiveRev(nopPkg, "rev-2", 2),
					inactiveRev(nopPkg, "rev-3", 3),
				},
			}},
			want: want{writes: []write{{Verb: "Delete", Object: inactiveRev(nopPkg, "rev-1", 1)}}},
		},
		"RevisionHistoryLimitZero": {
			reason: "A revisionHistoryLimit of zero keeps every revision.",
			args: args{s: &snapshot{
				packages: []v1.Package{provider("provider-nop", nop+":v0.4.0", withRevisionHistoryLimit(0))},
				revisions: []v1.PackageRevision{
					inactiveRev(nopPkg, "rev-1", 1),
					inactiveRev(nopPkg, "rev-2", 2),
				},
			}},
		},
		"DeletedLockRevisionReleasesRevisions": {
			reason: "A revision only a deleted LockRevision referenced can be collected.",
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{
					inactiveRev(nopPkg, "rev-1", 1),
					inactiveRev(nopPkg, "rev-2", 2),
				},
				lrs: append(supersededLRs(2, 11), lockRevision("lock-1", 1, superseded(), withPackages(
					locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, "rev-1")))),
			}},
			want: want{writes: []write{
				{Verb: "Delete", Object: new(lockRevision("lock-1", 1, superseded(), withPackages(
					locked(plan.KindProvider, "provider-nop", v1alpha1.InstalledByUser, nop, "v0.4.0", dNop040, "rev-1"))))},
				{Verb: "Delete", Object: inactiveRev(nopPkg, "rev-1", 1)},
			}},
		},
		"DeleteRevisionError": {
			reason: "We should return an error if we can't delete a revision.",
			params: params{client: test.MockClient{MockDelete: test.NewMockDeleteFn(errBoom)}},
			args: args{s: &snapshot{
				packages: []v1.Package{nopPkg},
				revisions: []v1.PackageRevision{
					inactiveRev(nopPkg, "rev-1", 1),
					inactiveRev(nopPkg, "rev-2", 2),
				},
			}},
			want: want{
				err:    errors.Wrap(errBoom, "cannot delete revision rev-1"),
				writes: []write{{Verb: "Delete", Object: inactiveRev(nopPkg, "rev-1", 1)}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.collect(context.Background(), tc.args.s)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.collect(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.collect(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}
