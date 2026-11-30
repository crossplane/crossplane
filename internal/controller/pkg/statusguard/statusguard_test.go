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

package statusguard

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

func TestSnapshot(t *testing.T) {
	healthy := func() *v1.ProviderRevision {
		pr := &v1.ProviderRevision{}
		pr.SetConditions(v1.RevisionHealthy())
		pr.SetObjects([]xpv2.TypedReference{{Kind: "CustomResourceDefinition", Name: "a"}})

		return pr
	}

	cases := map[string]struct {
		reason string
		mutate func(pr *v1.ProviderRevision)
		want   bool
	}{
		"NoChange": {
			reason: "Leaving the status alone is not a change.",
			mutate: func(_ *v1.ProviderRevision) {},
		},
		"MetadataOnlyChange": {
			reason: "Changes outside status are not a status change.",
			mutate: func(pr *v1.ProviderRevision) {
				pr.SetLabels(map[string]string{"a": "b"})
				pr.SetFinalizers([]string{"f"})
			},
		},
		"SameConditionAgain": {
			reason: "Re-marking an identical condition is not a change.",
			mutate: func(pr *v1.ProviderRevision) {
				c := pr.GetCondition(v1.TypeRevisionHealthy)
				pr.SetConditions(c)
			},
		},
		"SameTimeDifferentInstance": {
			reason: "Equal times are not a change.",
			mutate: func(pr *v1.ProviderRevision) {
				c := pr.GetCondition(v1.TypeRevisionHealthy)
				c.LastTransitionTime = metav1.NewTime(c.LastTransitionTime.Time)
				pr.SetConditions(c)
			},
		},
		"ConditionChanged": {
			reason: "A different condition is a change.",
			mutate: func(pr *v1.ProviderRevision) {
				pr.SetConditions(v1.RevisionUnhealthy().WithMessage("boom"))
			},
			want: true,
		},
		"ConditionTransitionTimeChanged": {
			reason: "A newer transition time is a change.",
			mutate: func(pr *v1.ProviderRevision) {
				c := pr.GetCondition(v1.TypeRevisionHealthy)
				c.LastTransitionTime = metav1.NewTime(c.LastTransitionTime.Add(time.Hour))
				pr.Status.Conditions = []xpv2.Condition{c}
			},
			want: true,
		},
		"ObjectsChanged": {
			reason: "Different object references are a change.",
			mutate: func(pr *v1.ProviderRevision) {
				pr.SetObjects(nil)
			},
			want: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			pr := healthy()
			snap := Take(pr)

			tc.mutate(pr)

			if got := snap.Changed(pr); got != tc.want {
				t.Errorf("\n%s\nChanged(...): want %t, got %t", tc.reason, tc.want, got)
			}
		})
	}
}

func TestSnapshotLock(t *testing.T) {
	l := &v1beta1.Lock{}
	snap := Take(l)

	if snap.Changed(l) {
		t.Errorf("an untouched Lock must not report a status change")
	}

	l.Packages = []v1beta1.LockPackage{{Name: "a"}}
	if snap.Changed(l) {
		t.Errorf("Lock packages are not status")
	}

	l.SetConditions(v1beta1.ResolutionSucceeded())
	if !snap.Changed(l) {
		t.Errorf("a new Lock condition must report a status change")
	}
}

func TestSnapshotNoStatus(t *testing.T) {
	s := &corev1.Secret{}
	snap := Take(s)

	if snap.Changed(s) {
		t.Errorf("an object without status must not report a change")
	}

	if !(Snapshot{}).Changed(s) {
		t.Errorf("a zero Snapshot must report a change")
	}
}
