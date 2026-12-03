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
	"fmt"
	"maps"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// A TrackedHold is a change planning held back.
type TrackedHold struct {
	plan.Hold

	// Due is true once planning should try the change again.
	Due bool
}

// A HoldTracker remembers the changes planning held back, so the package
// manager reports them while it isn't planning, and retries them with backoff
// rather than asking the registry again on every reconcile.
type HoldTracker interface {
	// Holds returns the changes planning held back whose packages' specs
	// haven't changed since.
	Holds(pkgs []plan.Package) map[plan.Key]TrackedHold

	// Hold records that planning held back a package's change.
	Hold(p plan.Package, h plan.Hold)

	// Forget a package's held change, because planning made it.
	Forget(k plan.Key)
}

// A NopHoldTracker remembers nothing. Planning retries every change it held
// back each time it plans.
type NopHoldTracker struct{}

// Holds returns nothing.
func (NopHoldTracker) Holds(_ []plan.Package) map[plan.Key]TrackedHold { return nil }

// Hold does nothing.
func (NopHoldTracker) Hold(_ plan.Package, _ plan.Hold) {}

// Forget does nothing.
func (NopHoldTracker) Forget(_ plan.Key) {}

// A BackoffTracker remembers held changes in memory, and retries each with
// exponential backoff. A restarted package manager retries them at once.
type BackoffTracker struct {
	min, max time.Duration
	now      func() time.Time

	mu   sync.Mutex
	held map[plan.Key]*backoff
}

type backoff struct {
	ref      string
	settings v1alpha1.PackageSettings
	hold     plan.Hold
	delay    time.Duration
	until    time.Time
}

// NewBackoffTracker returns a BackoffTracker that waits min to retry a change
// the first time planning holds it back, doubling each time up to max.
func NewBackoffTracker(minDelay, maxDelay time.Duration) *BackoffTracker {
	return &BackoffTracker{min: minDelay, max: maxDelay, now: time.Now, held: map[plan.Key]*backoff{}}
}

// Holds returns the changes planning held back whose packages' specs haven't
// changed since.
func (t *BackoffTracker) Holds(pkgs []plan.Package) map[plan.Key]TrackedHold {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := map[plan.Key]TrackedHold{}
	for _, p := range pkgs {
		b, ok := t.held[p.Key()]
		if !ok {
			continue
		}
		if !b.holds(p) {
			delete(t.held, p.Key())
			continue
		}
		out[p.Key()] = TrackedHold{Hold: b.hold, Due: !t.now().Before(b.until)}
	}
	return out
}

// Hold records that planning held back a package's change.
func (t *BackoffTracker) Hold(p plan.Package, h plan.Hold) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Planning decides whether a hold on digests applies each time it
	// plans, so the hold doesn't back off.
	b, ok := t.held[p.Key()]
	if !ok || !b.holds(p) || len(b.hold.Digests) > 0 {
		b = &backoff{ref: p.Ref, settings: p.Settings, delay: t.min / 2}
		t.held[p.Key()] = b
	}
	b.hold = h
	b.delay = min(b.delay*2, t.max)
	b.until = t.now().Add(b.delay)
}

// Forget a package's held change.
func (t *BackoffTracker) Forget(k plan.Key) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.held, k)
}

// holds returns true if a hold is for a package's spec as it is now.
func (b *backoff) holds(p plan.Package) bool {
	return b.ref == p.Ref && plan.SameSettings(b.settings, p.Settings)
}

// A Refresher decides when to resolve the tag of a package whose pull policy
// is Always again.
type Refresher interface {
	// Refresh returns true if it's time to resolve a package's tag again,
	// and if so records that planning is about to.
	Refresh(k plan.Key) bool
}

// A RefresherFn decides when to resolve a package's tag again.
type RefresherFn func(k plan.Key) bool

// Refresh returns true if it's time to resolve a package's tag again.
func (fn RefresherFn) Refresh(k plan.Key) bool { return fn(k) }

// An IntervalRefresher resolves each tag again at most once per interval.
type IntervalRefresher struct {
	interval time.Duration
	now      func() time.Time

	mu   sync.Mutex
	last map[plan.Key]time.Time
}

// NewIntervalRefresher returns a Refresher that resolves each tag again at
// most once per interval.
func NewIntervalRefresher(interval time.Duration) *IntervalRefresher {
	return &IntervalRefresher{interval: interval, now: time.Now, last: map[plan.Key]time.Time{}}
}

// Refresh returns true if the interval has passed since the package's tag
// was last resolved.
func (r *IntervalRefresher) Refresh(k plan.Key) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now().Before(r.last[k].Add(r.interval)) {
		return false
	}
	r.last[k] = r.now()
	return true
}

// Holds returns the changes held back: those planning must hold back, and
// those to report while the package manager isn't planning. It also returns
// the names of the failed LockRevisions that hold any back.
//
// A failed LockRevision holds back the changes that introduced the packages
// that failed. Planning holds back changes it can't make, and the supplied
// tracker remembers them, so they're reported while the package manager isn't
// planning, and planning retries them with backoff.
//
// A hold on the digest a root's tag moved to applies only while the tag
// resolves to that digest, which only planning knows. So a failed
// LockRevision's hold on digests goes to planning, and is reported as
// planning last decided it, which the tracker remembers. The tracker's holds
// on digests are only reported. The failed LockRevisions they came from may no
// longer hold them.
func Holds(cp *ControlPlane, pkgs []plan.Package, t HoldTracker) (withheld, reported map[plan.Key]plan.Hold, holding map[string]bool) {
	withheld, holding = FailedHolds(cp.LockRevisions, cp.Packages)
	reported = maps.Clone(withheld)
	maps.DeleteFunc(reported, func(_ plan.Key, h plan.Hold) bool { return len(h.Digests) > 0 })
	for k, th := range t.Holds(pkgs) {
		if _, ok := reported[k]; ok {
			continue
		}
		reported[k] = th.Hold
		if !th.Due && len(th.Digests) == 0 {
			withheld[k] = th.Hold
		}
	}
	return withheld, reported, holding
}

// Track records in the supplied tracker the changes planning held back, and
// forgets those it made, given the holds it was told to apply. Planning didn't
// try a change it was told to hold back, unless the hold was on digests, which
// planning decides whether to apply.
func Track(t HoldTracker, pkgs []plan.Package, withheld, held map[plan.Key]plan.Hold) {
	for _, p := range pkgs {
		if h, ok := withheld[p.Key()]; ok && len(h.Digests) == 0 {
			continue
		}
		if h, ok := held[p.Key()]; ok {
			t.Hold(p, h)
			continue
		}
		t.Forget(p.Key())
	}
}

// FailedHolds returns the changes failed LockRevisions hold back, and the
// names of the LockRevisions that hold them.
//
// A failed LockRevision holds back each change it made that introduced a
// package that failed: a change to a root, or to the settings of a package the
// package manager installed, whose package depends on a failed package or is
// one. A failure that isn't any one package's, like the LockRevision being
// deleted, holds back every change it made. It holds a change back only while
// the package's spec is what the LockRevision installs and the active one
// doesn't. A dependency whose version changed because a root's did isn't a
// change anyone made, so the root's change is held back instead. A package
// created after the LockRevision isn't the package it failed to change, but
// another with the same name, for example one someone deleted and created
// again.
//
// A root whose pull policy is Always changes without its spec changing, when
// its tag moves to another digest. Each failed LockRevision whose base is still
// active holds back the digest it moved the tag to. Planning decides whether
// such a hold applies, because only it knows where the tag points.
func FailedHolds(all []v1alpha1.LockRevision, pkgs []v1.Package) (map[plan.Key]plan.Hold, map[string]bool) {
	active := history.Active(all)
	installed := history.Packages(active)
	base := ""
	if active != nil {
		base = active.GetName()
	}
	created := map[plan.Key]metav1.Time{}
	for _, p := range pkgs {
		created[KeyOf(p)] = p.GetCreationTimestamp()
	}
	holds := map[plan.Key]plan.Hold{}
	holding := map[string]bool{}
	for _, lr := range history.Newest(all) {
		if !history.IsFailed(&lr) || lr.GetDeletionTimestamp() != nil {
			continue
		}
		locked := history.Packages(&lr)
		for _, p := range Plannable(pkgs) {
			if p.Frozen {
				// Planning never changes a paused package, so there's
				// nothing to hold back.
				continue
			}
			if c, lc := created[p.Key()], lr.GetCreationTimestamp(); lc.Before(&c) {
				continue
			}
			h, ok := failedHold(&lr, locked, base, installed, p)
			if !ok {
				continue
			}
			holding[lr.GetName()] = true
			e, ok := holds[p.Key()]
			if !ok {
				holds[p.Key()] = h
				continue
			}
			// An older failed LockRevision may have moved the tag to
			// another digest.
			for d, msg := range h.Digests {
				if _, ok := e.Digests[d]; !ok && e.Digests != nil {
					e.Digests[d] = msg
				}
			}
		}
	}
	return holds, holding
}

// failedHold returns the hold a failed LockRevision puts on a package's
// change, if it holds it back. The failed LockRevision locks the locked
// packages, and the active one, named active, the installed packages.
func failedHold(lr *v1alpha1.LockRevision, locked map[plan.Key]v1alpha1.LockedPackage, active string, installed map[plan.Key]v1alpha1.LockedPackage, p plan.Package) (plan.Hold, bool) {
	l, ok := locked[p.Key()]
	if !ok || !plan.Installs(l, p) {
		return plan.Hold{}, false
	}
	h := plan.Hold{
		Reason:  plan.HoldActivationFailed,
		Message: fmt.Sprintf("LockRevision %s failed: %s", lr.GetName(), lr.GetCondition(v1alpha1.TypeActive).Message),
	}
	a, ok := installed[p.Key()]
	switch {
	case ok && plan.Installs(a, p) && p.InstalledBy == v1alpha1.InstalledByUser && a.Digest != l.Digest && lr.Spec.Base == active:
		// The LockRevision moved a root's tag.
		h.Digests = map[string]string{l.Digest: h.Message}
	case ok && plan.Installs(a, p), !ok && p.InstalledBy != v1alpha1.InstalledByUser:
		return plan.Hold{}, false
	}
	return h, introduced(lr, p.Key())
}

// introduced returns true if a failed LockRevision's change to a package
// introduced a package that failed: the package depends on one, or is one.
func introduced(lr *v1alpha1.LockRevision, k plan.Key) bool {
	pkgs := history.Packages(lr)
	failed := map[plan.Key]bool{}
	for _, f := range lr.Status.Failures {
		k := plan.Key{Kind: f.Kind, Name: f.Name}
		if _, ok := pkgs[k]; !ok {
			// A failure we can't pin on a package the LockRevision
			// locks, like a deadline, implicates every change.
			// Otherwise nothing might hold its changes back, and
			// planning would make the same LockRevision again.
			return true
		}
		failed[k] = true
	}
	if len(failed) == 0 {
		return true
	}

	seen := map[plan.Key]bool{}
	var reaches func(k plan.Key) bool
	reaches = func(k plan.Key) bool {
		if failed[k] {
			return true
		}
		if seen[k] {
			return false
		}
		seen[k] = true
		for _, d := range pkgs[k].Dependencies {
			if d.SatisfiedBy != "" && reaches(plan.SatisfiedBy(d)) {
				return true
			}
		}
		return false
	}
	return reaches(k)
}
