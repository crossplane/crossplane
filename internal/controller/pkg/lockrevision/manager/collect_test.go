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
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestGarbage(t *testing.T) {
	type args struct {
		cp      *ControlPlane
		holding map[string]bool
	}
	type want struct {
		lockRevisions []string
		revs          []string
	}

	// many returns LockRevisions one to n, each superseded but the last,
	// which is active.
	many := func(n int64, pkgs ...v1alpha1.LockedPackage) []v1alpha1.LockRevision {
		out := make([]v1alpha1.LockRevision, 0, n)
		for i := int64(1); i < n; i++ {
			out = append(out, lockRevision(i, withPackages(pkgs...), superseded()))
		}
		return append(out, lockRevision(n, withPackages(pkgs...), committed()))
	}

	nop040 := provider("provider-nop", nop+":v0.4.0")
	nopKeepAll := provider("provider-nop", nop+":v0.4.0", withRevisionHistoryLimit(0))

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"KeepsTenAndActive": {
			reason: "The package manager keeps the active LockRevision and the ten newest others.",
			args:   args{cp: &ControlPlane{LockRevisions: many(13, lNop040)}},
			want:   want{lockRevisions: []string{"lock-2", "lock-1"}},
		},
		"KeepsFailedWhileHolding": {
			reason: "A failed LockRevision that holds back a change is kept beyond the ten newest. One that holds nothing back is like any other.",
			args: args{
				cp: &ControlPlane{LockRevisions: append(many(13, lNop040)[:12],
					lockRevision(13, withPackages(lNop040), failed("crashloop")),
					lockRevision(14, withPackages(lNop040), failed("crashloop")),
					lockRevision(15, withPackages(lNop040), committed()),
				)},
				holding: map[string]bool{"lock-1": true},
			},
			want: want{lockRevisions: []string{"lock-4", "lock-3", "lock-2"}},
		},
		"KeepsUnstarted": {
			reason: "A LockRevision that hasn't started is kept, however old.",
			args: args{cp: &ControlPlane{LockRevisions: append([]v1alpha1.LockRevision{lockRevision(1, withPackages(lNop040), inactive())},
				many(14, lNop040)[1:]...)}},
			want: want{lockRevisions: []string{"lock-3", "lock-2"}},
		},
		"RevisionsBeyondHistoryLimit": {
			reason: "A package keeps as many inactive revisions as its revisionHistoryLimit says, newest first, besides the ones LockRevisions it keeps lock, and the active one.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{nop040},
				Revisions: []v1.PackageRevision{
					providerRevision(nop040, "provider-nop-1", nop+":v0.1.0", 1),
					providerRevision(nop040, "provider-nop-2", nop+":v0.2.0", 2),
					providerRevision(nop040, "provider-nop-3", nop+":v0.3.0", 3),
					providerRevision(nop040, rNop040, nop+":v0.4.0", 4, activeRev()),
					providerRevision(nop040, "provider-nop-5", nop+":v0.5.0", 5),
				},
				LockRevisions: []v1alpha1.LockRevision{
					lockRevision(1, withPackages(locked("Provider", "provider-nop", v1alpha1.InstalledByUser, nop, "v0.1.0", dNop030, "provider-nop-1", runtimeDefaults)), superseded()),
					lockRevision(2, withPackages(lNop040), committed()),
				},
			}},
			want: want{revs: []string{"provider-nop-3", "provider-nop-2"}},
		},
		"HistoryLimitZero": {
			reason: "A revisionHistoryLimit of zero keeps every revision.",
			args: args{cp: &ControlPlane{
				Packages: []v1.Package{nopKeepAll},
				Revisions: []v1.PackageRevision{
					providerRevision(nopKeepAll, "provider-nop-1", nop+":v0.1.0", 1),
					providerRevision(nopKeepAll, "provider-nop-2", nop+":v0.2.0", 2),
					providerRevision(nopKeepAll, rNop040, nop+":v0.4.0", 4, activeRev()),
				},
			}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lockRevisions, revs := Garbage(tc.args.cp, tc.args.holding)
			gotLRs := make([]string, 0, len(lockRevisions))
			gotRevs := make([]string, 0, len(revs))
			for _, lr := range lockRevisions {
				gotLRs = append(gotLRs, lr.GetName())
			}
			for _, r := range revs {
				gotRevs = append(gotRevs, r.GetName())
			}
			if diff := cmp.Diff(tc.want.lockRevisions, gotLRs, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nGarbage(...): -want LockRevisions, +got LockRevisions:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.revs, gotRevs, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nGarbage(...): -want revisions, +got revisions:\n%s", tc.reason, diff)
			}
		})
	}
}
