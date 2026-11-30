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

// Package manager plans changes to a control plane's packages. It turns the
// Providers, Configurations, and Functions users install into LockRevisions,
// creates the PackageRevisions and dependencies those LockRevisions need,
// reports each package's status, and mirrors the active LockRevision to the
// Lock.
package manager

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/version"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

const (
	timeout = 5 * time.Minute

	// FieldOwner is the field manager the package manager writes packages
	// and revisions with.
	FieldOwner = "pkg.crossplane.io/package-manager"

	// retained is how many LockRevisions the package manager keeps, not
	// counting failed ones a root is held back by.
	retained = 10

	// Planning retries roots it held back with backoff, from minBackoff
	// up to maxBackoff.
	minBackoff = 5 * time.Second
	maxBackoff = 5 * time.Minute
)

// A Reconciler plans changes to a control plane's packages. It reconciles the
// whole control plane at once.
type Reconciler struct {
	client    client.Client
	fetcher   Fetcher
	apply     *apply.Applier
	versioner version.Operations
	namespace string
	poll      time.Duration

	log    logging.Logger
	record event.Recorder
	now    func() time.Time

	mu sync.Mutex
	// backoff holds back roots planning couldn't plan, until their spec
	// changes or their backoff expires.
	backoff map[plan.Key]*backoff
	// refreshed is when planning last resolved each Always root's tag.
	refreshed map[plan.Key]time.Time

	// checkedAdoption is true once the package manager has checked whether
	// it needs to adopt the packages the control plane runs.
	checkedAdoption bool
}

type backoff struct {
	spec   string
	reason string
	until  time.Time
	delay  time.Duration
}

// NewReconciler returns a package manager Reconciler.
func NewReconciler(c client.Client, f Fetcher, v version.Operations, namespace string, poll time.Duration, log logging.Logger, record event.Recorder) *Reconciler {
	return &Reconciler{
		client:    c,
		fetcher:   f,
		apply:     apply.New(c, namespace),
		versioner: v,
		namespace: namespace,
		poll:      poll,
		log:       log,
		record:    record,
		now:       time.Now,
		backoff:   map[plan.Key]*backoff{},
		refreshed: map[plan.Key]time.Time{},
	}
}

// A snapshot of a control plane's packages.
type snapshot struct {
	packages  []v1.Package
	revisions []v1.PackageRevision
	lrs       []v1alpha1.LockRevision
}

func (s *snapshot) pkg(k plan.Key) v1.Package {
	for _, p := range s.packages {
		if kindOf(p) == k.Kind && p.GetName() == k.Name {
			return p
		}
	}
	return nil
}

func (s *snapshot) revision(kind, name string) v1.PackageRevision {
	for _, r := range s.revisions {
		if revisionKind(r) == kind && r.GetName() == name {
			return r
		}
	}
	return nil
}

func revisionKind(r v1.PackageRevision) string {
	switch r.(type) {
	case *v1.ProviderRevision:
		return plan.KindProvider
	case *v1.ConfigurationRevision:
		return plan.KindConfiguration
	case *v1.FunctionRevision:
		return plan.KindFunction
	}
	return ""
}

// Reconcile the control plane's packages.
func (r *Reconciler) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	s, err := r.observe(ctx)
	if err != nil {
		return reconcile.Result{}, err
	}

	adopted, err := r.adopt(ctx, s)
	if err != nil {
		return reconcile.Result{}, errors.Wrap(err, "cannot adopt packages installed without LockRevisions")
	}
	if adopted {
		// Plan relative to the LockRevision we just created.
		return reconcile.Result{Requeue: true}, nil
	}
	if err := r.release(ctx, s); err != nil {
		return reconcile.Result{}, err
	}

	held := map[plan.Key]string{}
	if err := r.discardUnrecorded(ctx, s); err != nil {
		return reconcile.Result{}, err
	}

	// Only one LockRevision activates at a time. Planning waits until none
	// is activating or about to, so it always plans relative to the active
	// one.
	if history.Activating(s.lrs) == nil && history.Next(s.lrs) == nil {
		var err error
		if held, err = r.plan(ctx, s); err != nil {
			r.log.Debug("Cannot plan", "error", err)
			return reconcile.Result{}, err
		}
		if s, err = r.observe(ctx); err != nil {
			return reconcile.Result{}, err
		}
	}

	if err := r.ensureRevisions(ctx, s); err != nil {
		return reconcile.Result{}, err
	}
	if err := r.status(ctx, s, held); err != nil {
		return reconcile.Result{}, err
	}
	if err := r.mirror(ctx, s, held); err != nil {
		return reconcile.Result{}, err
	}
	if err := r.collect(ctx, s); err != nil {
		return reconcile.Result{}, err
	}
	return reconcile.Result{RequeueAfter: r.requeue()}, nil
}

// requeue returns when to plan again: when the next held back root's backoff
// expires, or when the next Always root's tag is due to be resolved.
func (r *Reconciler) requeue() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.poll
	for _, b := range r.backoff {
		if d := b.until.Sub(r.now()); d > 0 && d < out {
			out = d
		}
	}
	return out
}

func (r *Reconciler) observe(ctx context.Context) (*snapshot, error) {
	s := &snapshot{}
	for _, l := range []v1.PackageList{&v1.ProviderList{}, &v1.ConfigurationList{}, &v1.FunctionList{}} {
		if err := r.client.List(ctx, l); err != nil {
			return nil, errors.Wrap(err, "cannot list packages")
		}
		s.packages = append(s.packages, l.GetPackages()...)
	}
	for _, l := range []v1.PackageRevisionList{&v1.ProviderRevisionList{}, &v1.ConfigurationRevisionList{}, &v1.FunctionRevisionList{}} {
		if err := r.client.List(ctx, l); err != nil {
			return nil, errors.Wrap(err, "cannot list package revisions")
		}
		s.revisions = append(s.revisions, l.GetRevisions()...)
	}
	l := &v1alpha1.LockRevisionList{}
	if err := r.client.List(ctx, l); err != nil {
		return nil, errors.Wrap(err, "cannot list LockRevisions")
	}
	s.lrs = l.Items
	return s, nil
}

// plan the next LockRevisions, and create them and the packages they need.
// It returns the roots it held back, and why.
func (r *Reconciler) plan(ctx context.Context, s *snapshot) (map[plan.Key]string, error) {
	active := history.Active(s.lrs)
	var installed []v1alpha1.LockedPackage
	settings := map[plan.Key]plan.Settings{}
	if active != nil {
		installed = active.Spec.Packages
		for _, p := range installed {
			if rev := s.revision(p.Kind, p.Revision); rev != nil {
				settings[plan.KeyOf(p)] = RevisionSettingsOf(rev)
			}
		}
	}

	var pkgs []plan.Package
	var sourced []v1.Package
	for _, p := range s.packages {
		if p.GetPackageSpec().Package == "" || p.GetDeletionTimestamp() != nil {
			continue
		}
		sourced = append(sourced, p)
		pkgs = append(pkgs, planPackage(p, r.refresh(plan.Key{Kind: kindOf(p), Name: p.GetName()})))
	}

	secrets := secretsBySource(sourced)
	in := plan.Input{
		Packages:          pkgs,
		Installed:         installed,
		InstalledSettings: settings,
		Holds:             r.holds(s, pkgs),
		Registry:          &Registry{ctx: ctx, fetcher: r.fetcher, secrets: secrets},
		Crossplane:        r.versioner,
		Validator:         &Validator{ctx: ctx, client: r.client, fetcher: r.fetcher, apply: r.apply, secrets: secrets},
	}

	if lr, ok := r.reusable(s, in); ok {
		return in.Holds, r.reuse(ctx, s, lr)
	}

	p := plan.Compute(in)
	r.remember(pkgs, p.Held, in.Holds)

	if err := r.ensure(ctx, s, active, p); err != nil {
		return p.Held, err
	}
	return p.Held, nil
}

// refresh returns true if it's time to resolve an Always root's tag again.
func (r *Reconciler) refresh(k plan.Key) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.now().Before(r.refreshed[k].Add(r.poll)) {
		return false
	}
	r.refreshed[k] = r.now()
	return true
}

// holds returns the roots planning can't plan yet: those a failed LockRevision
// changed, and those planning couldn't plan, whose backoff hasn't expired.
// Either lasts only as long as the root's spec stays the same.
func (r *Reconciler) holds(s *snapshot, pkgs []plan.Package) map[plan.Key]string {
	out := map[plan.Key]string{}
	byKey := map[plan.Key]plan.Package{}
	for _, p := range pkgs {
		byKey[p.Key()] = p
	}

	for _, lr := range s.lrs {
		if !history.IsFailed(&lr) || lr.GetDeletionTimestamp() != nil {
			continue
		}
		for _, k := range failedRoots(&lr) {
			p, ok := byKey[k]
			if !ok {
				continue
			}
			l := history.Packages(&lr)[k]
			src, ver, err := plan.ParseRef(p.Ref)
			if err != nil || src != l.Source || ver != l.Version || plan.RevisionName(p.Name, l.Digest, p.Settings) != l.Revision {
				continue
			}
			out[k] = fmt.Sprintf("LockRevision %s failed: %s", lr.GetName(), lr.GetCondition(v1alpha1.TypeActive).Message)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for k, b := range r.backoff {
		p, ok := byKey[k]
		if !ok || specOf(p) != b.spec {
			delete(r.backoff, k)
			continue
		}
		if r.now().Before(b.until) {
			if _, ok := out[k]; !ok {
				out[k] = b.reason
			}
		}
	}
	return out
}

// failedRoots returns the user-installed roots a failed LockRevision changed
// whose dependencies include a package that failed.
func failedRoots(lr *v1alpha1.LockRevision) []plan.Key {
	failed := map[plan.Key]bool{}
	for _, f := range lr.Status.Failures {
		failed[plan.Key{Kind: f.Kind, Name: f.Name}] = true
	}
	pkgs := history.Packages(lr)
	changed := map[plan.Key]bool{}
	for _, c := range lr.Status.Changes {
		if c.To != "" {
			changed[plan.Key{Kind: c.Kind, Name: c.Name}] = true
		}
	}

	// A failure we can't pin on a package, like a deadline, implicates
	// every change.
	blameAll := len(failed) == 0 || slices.ContainsFunc(lr.Status.Failures, func(f v1alpha1.PackageFailure) bool { return f.Kind == v1alpha1.LockRevisionKind })

	var reaches func(k plan.Key, seen map[plan.Key]bool) bool
	reaches = func(k plan.Key, seen map[plan.Key]bool) bool {
		if failed[k] {
			return true
		}
		if seen[k] {
			return false
		}
		seen[k] = true
		for _, d := range pkgs[k].Dependencies {
			if d.SatisfiedBy == "" {
				continue
			}
			kind := ""
			switch {
			case d.Kind != nil:
				kind = *d.Kind
			case d.Type != nil:
				kind = *d.Type
			}
			if reaches(plan.Key{Kind: kind, Name: d.SatisfiedBy}, seen) {
				return true
			}
		}
		return false
	}

	var out []plan.Key
	for k := range changed {
		if pkgs[k].InstalledBy != v1alpha1.InstalledByUser {
			continue
		}
		if blameAll || reaches(k, map[plan.Key]bool{}) {
			out = append(out, k)
		}
	}
	return out
}

func specOf(p plan.Package) string {
	return p.Ref + "/" + plan.RevisionName(p.Name, "", p.Settings)
}

// remember the roots planning held back, so it retries them with backoff.
func (r *Reconciler) remember(pkgs []plan.Package, held, holds map[plan.Key]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range pkgs {
		k := p.Key()
		why, ok := held[k]
		if !ok {
			delete(r.backoff, k)
			continue
		}
		if _, ok := holds[k]; ok {
			// Already held, by a failed LockRevision or a backoff.
			continue
		}
		b := r.backoff[k]
		if b == nil || b.spec != specOf(p) {
			b = &backoff{spec: specOf(p), delay: minBackoff / 2}
			r.backoff[k] = b
		}
		b.delay = min(b.delay*2, maxBackoff)
		b.until = r.now().Add(b.delay)
		b.reason = why
	}
}

// reusable returns a retained LockRevision whose roots match the roots as
// they are now, at the same digests with the same settings, and that isn't
// active. Returning to it reuses it, dependencies included.
func (r *Reconciler) reusable(s *snapshot, in plan.Input) (*v1alpha1.LockRevision, bool) {
	active := history.Active(s.lrs)
	roots := map[plan.Key]plan.Package{}
	for _, p := range in.Packages {
		if p.InstalledBy == v1alpha1.InstalledByUser && !p.Frozen {
			roots[p.Key()] = p
		}
	}
	if len(roots) == 0 {
		return nil, false
	}
	if active == nil || matches(roots, active, nil) {
		// Nothing changed, so there's nothing to return to.
		return nil, false
	}
	for _, p := range roots {
		// The tag of an Always root may have moved since an earlier
		// LockRevision pinned it. Resolve it again instead.
		if p.Settings.PullPolicy == string(corev1.PullAlways) {
			return nil, false
		}
	}
	for _, lr := range history.Newest(s.lrs) {
		if lr.GetName() == active.GetName() || lr.GetCondition(v1alpha1.TypeActive).Reason != v1alpha1.ReasonSuperseded {
			continue
		}
		if !matches(roots, &lr, active) {
			continue
		}
		if _, err := in.Validator.Validate(in.Installed, lr.Spec.Packages); err != nil {
			r.log.Debug("Cannot reuse LockRevision", "name", lr.GetName(), "error", err)
			continue
		}
		return &lr, true
	}
	return nil, false
}

// matches returns true if a LockRevision's roots are the supplied roots. A
// root whose spec matches the active LockRevision must also keep the revision
// it has there, so returning to an earlier LockRevision changes only the roots
// the user changed.
func matches(roots map[plan.Key]plan.Package, lr, active *v1alpha1.LockRevision) bool {
	running := history.Packages(active)
	n := 0
	for _, l := range lr.Spec.Packages {
		if l.InstalledBy != v1alpha1.InstalledByUser {
			continue
		}
		n++
		p, ok := roots[plan.KeyOf(l)]
		if !ok || !specMatches(p, l) {
			return false
		}
		if a, ok := running[plan.KeyOf(l)]; ok && a.InstalledBy == v1alpha1.InstalledByUser && specMatches(p, a) && a.Revision != l.Revision {
			return false
		}
	}
	return n == len(roots)
}

// specMatches returns true if a root's spec is what a locked package records.
func specMatches(p plan.Package, l v1alpha1.LockedPackage) bool {
	src, ver, err := plan.ParseRef(p.Ref)
	return err == nil && src == l.Source && ver == l.Version && plan.RevisionName(p.Name, l.Digest, p.Settings) == l.Revision
}

// reuse a LockRevision: give it the next revision number and activate it
// again.
func (r *Reconciler) reuse(ctx context.Context, s *snapshot, lr *v1alpha1.LockRevision) error {
	if err := r.ensurePackages(ctx, s, lr.Spec.Packages, nil); err != nil {
		return err
	}
	lr.Spec.Revision = history.MaxRevision(s.lrs) + 1
	lr.Spec.DesiredState = v1alpha1.LockRevisionActive
	// Returning to an adopted LockRevision changes what runs, so it can
	// abort like any other.
	meta.RemoveAnnotations(lr, history.AnnotationAdopted)
	if err := r.client.Update(ctx, lr); err != nil {
		return errors.Wrapf(err, "cannot reuse LockRevision %s", lr.GetName())
	}
	lr.Status = v1alpha1.LockRevisionStatus{Changes: changesFrom(history.Active(s.lrs), lr)}
	lr.SetConditions(v1alpha1.Pending())
	r.record.Event(lr, event.Normal("Plan", "Reusing LockRevision to return to an earlier set of packages"))
	return errors.Wrapf(r.client.Status().Update(ctx, lr), "cannot reset the status of LockRevision %s", lr.GetName())
}

// changesFrom summarises the changes a reused LockRevision makes. It doesn't
// record schema changes, because planning didn't diff them.
func changesFrom(from, to *v1alpha1.LockRevision) []v1alpha1.PackageChange {
	before := history.Packages(from)
	after := history.Packages(to)
	var out []v1alpha1.PackageChange
	for k, a := range after {
		b, ok := before[k]
		if ok && b.Revision == a.Revision {
			continue
		}
		c := v1alpha1.PackageChange{Kind: k.Kind, Name: k.Name, To: plan.Ref(a.Source, a.Version)}
		if ok {
			c.From = plan.Ref(b.Source, b.Version)
		}
		out = append(out, c)
	}
	for k, b := range before {
		if _, ok := after[k]; !ok {
			out = append(out, v1alpha1.PackageChange{Kind: k.Kind, Name: k.Name, From: plan.Ref(b.Source, b.Version)})
		}
	}
	slices.SortFunc(out, func(a, b v1alpha1.PackageChange) int {
		return strings.Compare(a.Kind+"/"+a.Name, b.Kind+"/"+b.Name)
	})
	return out
}

// ensure the LockRevisions a plan wants exist.
func (r *Reconciler) ensure(ctx context.Context, s *snapshot, active *v1alpha1.LockRevision, p plan.Plan) error {
	var activePkgs []v1alpha1.LockedPackage
	if active != nil {
		activePkgs = active.Spec.Packages
	}

	want := map[string]bool{}
	rev := history.MaxRevision(s.lrs)
	if !equalPackages(p.Packages, activePkgs) {
		name := history.Name(p.Packages)
		want[name] = true
		rev++
		if err := r.ensurePackages(ctx, s, p.Packages, p.Changes); err != nil {
			return err
		}
		if err := r.ensureLR(ctx, s, name, rev, v1alpha1.LockRevisionActive, p.Packages, p.Changes, false); err != nil {
			return err
		}
	}
	if p.Approval != nil {
		name := history.Name(p.Approval)
		want[name] = true
		rev++
		if err := r.ensurePackages(ctx, s, p.Approval, p.ApprovalChanges); err != nil {
			return err
		}
		if err := r.ensureLR(ctx, s, name, rev, v1alpha1.LockRevisionInactive, p.Approval, p.ApprovalChanges, false); err != nil {
			return err
		}
	}

	// A LockRevision awaiting approval that the plan no longer wants was
	// superseded before it activated.
	for _, lr := range s.lrs {
		if want[lr.GetName()] || history.IsStarted(&lr) || lr.Spec.DesiredState != v1alpha1.LockRevisionInactive {
			continue
		}
		if active != nil && lr.GetName() == active.GetName() {
			continue
		}
		if err := r.client.Delete(ctx, &lr); client.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete superseded LockRevision %s", lr.GetName())
		}
	}
	return nil
}

func equalPackages(a, b []v1alpha1.LockedPackage) bool {
	return history.Name(a) == history.Name(b)
}

// ensureLR creates or reuses a LockRevision.
func (r *Reconciler) ensureLR(ctx context.Context, s *snapshot, name string, rev int64, ds v1alpha1.LockRevisionDesiredState, pkgs []v1alpha1.LockedPackage, changes []v1alpha1.PackageChange, adopted bool) error {
	for i := range s.lrs {
		lr := &s.lrs[i]
		if lr.GetName() != name {
			continue
		}
		if !history.IsStarted(lr) && lr.Spec.Revision > history.MaxRevision(withoutLR(s.lrs, name)) {
			// It's waiting already. Keep its approval, but make sure it
			// records the plan, in case recording it failed.
			if equality.Semantic.DeepEqual(lr.Status.Changes, changes) && lr.GetCondition(v1alpha1.TypeActive).Reason != "" {
				return nil
			}
			lr.Status.Changes = changes
			if lr.GetCondition(v1alpha1.TypeActive).Reason == "" {
				lr.SetConditions(planned(lr.Spec.DesiredState))
			}
			return errors.Wrapf(r.client.Status().Update(ctx, lr), "cannot record the plan of LockRevision %s", name)
		}
		// An earlier LockRevision with the same packages. Reuse it.
		lr.Spec.Revision = rev
		lr.Spec.DesiredState = ds
		if adopted {
			meta.AddAnnotations(lr, map[string]string{history.AnnotationAdopted: "true"})
		} else {
			meta.RemoveAnnotations(lr, history.AnnotationAdopted)
		}
		if err := r.client.Update(ctx, lr); err != nil {
			return errors.Wrapf(err, "cannot reuse LockRevision %s", name)
		}
		lr.Status = v1alpha1.LockRevisionStatus{Changes: changes}
		lr.SetConditions(planned(ds))
		return errors.Wrapf(r.client.Status().Update(ctx, lr), "cannot reset LockRevision %s", name)
	}

	lr := &v1alpha1.LockRevision{}
	lr.SetName(name)
	lr.Spec = v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: ds, Packages: pkgs}
	if adopted {
		lr.SetAnnotations(map[string]string{history.AnnotationAdopted: "true"})
	}
	if err := r.client.Create(ctx, lr, client.FieldOwner(FieldOwner)); err != nil {
		return errors.Wrapf(err, "cannot create LockRevision %s", name)
	}
	r.record.Event(lr, event.Normal("Plan", fmt.Sprintf("Planned LockRevision %d", rev)))
	// Record the plan on the LockRevision we just created. Only if that
	// conflicts, get it again: the cache may not have seen it yet.
	first := true
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if !first {
			if err := r.client.Get(ctx, types.NamespacedName{Name: name}, lr); err != nil {
				return err
			}
		}
		first = false
		lr.Status.Changes = changes
		lr.SetConditions(planned(ds))
		return r.client.Status().Update(ctx, lr)
	})
	return errors.Wrapf(err, "cannot record the plan of LockRevision %s", name)
}

// unrecorded is how long a LockRevision may go without the package manager
// recording its plan before the package manager discards it. Recording the
// plan follows creating the LockRevision at once, but a cache may lag behind.
const unrecorded = 30 * time.Second

// discardUnrecorded deletes a LockRevision whose plan the package manager
// failed to record, so planning creates it again. Activation never starts it.
func (r *Reconciler) discardUnrecorded(ctx context.Context, s *snapshot) error {
	for i := range s.lrs {
		lr := &s.lrs[i]
		if history.IsStarted(lr) || lr.GetCondition(v1alpha1.TypeActive).Reason != "" || r.now().Before(lr.GetCreationTimestamp().Add(unrecorded)) {
			continue
		}
		if err := r.client.Delete(ctx, lr); client.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, "cannot delete LockRevision %s, whose plan wasn't recorded", lr.GetName())
		}
		if history.IsAdopted(lr) {
			r.checkedAdoption = false
		}
	}
	return nil
}

// planned returns the condition of a LockRevision whose plan the package
// manager recorded. Activation doesn't start a LockRevision until it has one.
func planned(ds v1alpha1.LockRevisionDesiredState) xpv2.Condition {
	if ds == v1alpha1.LockRevisionInactive {
		return v1alpha1.AwaitingApproval()
	}
	return v1alpha1.Pending()
}

func withoutLR(lrs []v1alpha1.LockRevision, name string) []v1alpha1.LockRevision {
	return slices.DeleteFunc(slices.Clone(lrs), func(lr v1alpha1.LockRevision) bool { return lr.GetName() == name })
}

// lrsInstalling returns the LockRevisions whose packages need revisions: the
// active one, and any that haven't finished activating or await approval.
func lrsInstalling(lrs []v1alpha1.LockRevision) []*v1alpha1.LockRevision {
	var out []*v1alpha1.LockRevision
	active := history.Active(lrs)
	for i := range lrs {
		lr := &lrs[i]
		if lr == active || history.IsActivating(lr) || (!history.IsStarted(lr) && lr.GetDeletionTimestamp() == nil) {
			out = append(out, lr)
		}
	}
	return out
}

// ensureRevisions creates the PackageRevision each package in each relevant
// LockRevision installs, if it doesn't exist. A new revision is inactive until
// activation activates it.
func (r *Reconciler) ensureRevisions(ctx context.Context, s *snapshot) error {
	for _, lr := range lrsInstalling(s.lrs) {
		for _, l := range lr.Spec.Packages {
			if s.revision(l.Kind, l.Revision) != nil {
				continue
			}
			p := s.pkg(plan.KeyOf(l))
			if p == nil {
				// The package manager hasn't created it yet, or a user
				// deleted it.
				continue
			}
			rev := newRevision(p, l, nextRevision(s, l.Kind, l.Name))
			if err := r.client.Create(ctx, rev, client.FieldOwner(FieldOwner)); err != nil && !kerrors.IsAlreadyExists(err) {
				return errors.Wrapf(err, "cannot create revision %s", l.Revision)
			}
			s.revisions = append(s.revisions, rev)
		}
	}
	return nil
}

func nextRevision(s *snapshot, kind, pkg string) int64 {
	var out int64
	for _, r := range s.revisions {
		if revisionKind(r) == kind && r.GetLabels()[v1.LabelParentPackage] == pkg {
			out = max(out, r.GetPackageRevisionSpec().Revision)
		}
	}
	return out + 1
}

// newRevision returns the revision that installs a locked package, with the
// settings of its package.
func newRevision(p v1.Package, l v1alpha1.LockedPackage, n int64) v1.PackageRevision {
	var rev v1.PackageRevision
	switch l.Kind {
	case plan.KindProvider:
		rev = &v1.ProviderRevision{}
	case plan.KindConfiguration:
		rev = &v1.ConfigurationRevision{}
	default:
		rev = &v1.FunctionRevision{}
	}
	rev.SetName(l.Revision)
	rev.SetLabels(map[string]string{v1.LabelParentPackage: p.GetName()})
	rev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: l.Digest})
	ref := ownerRef(p)
	rev.SetOwnerReferences([]metav1.OwnerReference{ref})

	spec := p.GetPackageSpec()
	rs := rev.GetPackageRevisionSpec()
	rs.Package = plan.Ref(l.Source, l.Version)
	if src, ver, err := plan.ParseRef(spec.Package); err == nil && src == l.Source && ver == l.Version {
		rs.Package = spec.Package
	}
	rs.DesiredState = v1.PackageRevisionInactive
	rs.Revision = n
	rs.PackagePullSecrets = spec.PackagePullSecrets
	rs.PackagePullPolicy = spec.PackagePullPolicy
	rs.IgnoreCrossplaneConstraints = spec.IgnoreCrossplaneConstraints
	rs.SkipDependencyResolution = spec.SkipDependencyResolution
	rs.CommonLabels = spec.CommonLabels
	rs.CommonAnnotations = spec.CommonAnnotations
	if pr, ok := p.(v1.PackageWithRuntime); ok {
		if rr, ok := rev.(v1.PackageRevisionWithRuntime); ok {
			rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference = pr.GetPackageRuntimeSpec().RuntimeConfigReference
		}
	}
	return rev
}

// ensurePackages creates or updates the packages the package manager installs
// for a set of locked packages. A package that replaces another inherits its
// settings.
func (r *Reconciler) ensurePackages(ctx context.Context, s *snapshot, pkgs []v1alpha1.LockedPackage, changes []v1alpha1.PackageChange) error {
	replaces := map[plan.Key]plan.Key{}
	for _, c := range changes {
		if c.Replaces != "" {
			replaces[plan.Key{Kind: c.Kind, Name: c.Name}] = plan.Key{Kind: c.Kind, Name: c.Replaces}
		}
	}
	for _, l := range pkgs {
		if l.InstalledBy != v1alpha1.InstalledByPackageManager {
			continue
		}
		k := plan.KeyOf(l)
		existing := s.pkg(k)
		var from v1.Package
		if old, ok := replaces[k]; ok {
			from = s.pkg(old)
		}
		if err := r.ensurePackage(ctx, existing, k, plan.Ref(l.Source, l.Version), from); err != nil {
			return err
		}
	}
	return nil
}
