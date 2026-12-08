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

package activation

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/event"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// TestReconcile reconciles a LockRevision once, and compares the LockRevision
// it leaves.
func TestReconcile(t *testing.T) {
	type args struct {
		lr       string
		objects  []client.Object
		packages map[string]*content.Package
		fetch    content.Fetcher
		fns      interceptor.Funcs

		// ended is true if the reconcile's context has ended, as if a step
		// used up its timeout.
		ended bool

		// clock tells the reconciler the time. It defaults to t0.
		clock func() time.Time
	}
	type want struct {
		r      reconcile.Result
		err    error
		lr     *v1alpha1.LockRevision
		events []event.Event
	}

	activating := func(ms ...lrModifier) *v1alpha1.LockRevision {
		return lockRevision("lock-2", 2, append([]lrModifier{
			withPackages(providerA2), withBase("lock-1"), withFinalizers(fin),
			withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionAbort),
			withHandOffs(handOff(providerA2, &providerA1)),
		}, ms...)...)
	}
	synced := func(ms ...lrModifier) []lrModifier {
		return append(ms, withActive(xpv2.ReconcileSuccess()))
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"NotFound": {
			reason: "We should return without error if the LockRevision doesn't exist.",
			args:   args{lr: "lock-2"},
			want:   want{},
		},
		"GetError": {
			reason: "We should return an error if we can't get the LockRevision.",
			args: args{
				lr:      "lock-2",
				objects: []client.Object{lockRevision("lock-2", 2)},
				fns: interceptor.Funcs{Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
					return errBoom
				}},
			},
			want: want{err: cmpopts.AnyError, lr: lockRevision("lock-2", 2)},
		},
		"ListError": {
			reason: "We should report that we can't list LockRevisions with an event and the Synced condition, and return the error.",
			args: args{
				lr:      "lock-2",
				objects: []client.Object{lockRevision("lock-2", 2)},
				fns: interceptor.Funcs{List: func(_ context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
					return errBoom
				}},
			},
			want: want{
				err:    cmpopts.AnyError,
				lr:     lockRevision("lock-2", 2, withActive(xpv2.ReconcileError(errBoom))),
				events: []event.Event{{Type: event.TypeWarning, Reason: reasonActivate}},
			},
		},
		"AwaitingApproval": {
			reason: "A LockRevision whose desired state isn't Active awaits approval.",
			args: args{
				lr:      "lock-1",
				objects: []client.Object{lockRevision("lock-1", 1, withDesiredState(v1alpha1.LockRevisionInactive))},
			},
			want: want{lr: lockRevision("lock-1", 1, synced(withDesiredState(v1alpha1.LockRevisionInactive), withActive(v1alpha1.AwaitingApproval()))...)},
		},
		"SupersededBeforeStarting": {
			reason: "A LockRevision no newer than the active one never starts.",
			args: args{
				lr:      "lock-2",
				objects: []client.Object{committed("lock-3", 3), lockRevision("lock-2", 2)},
			},
			want: want{lr: lockRevision("lock-2", 2, synced(withActive(v1alpha1.Superseded()))...)},
		},
		"PendingBehindActivating": {
			reason: "A LockRevision waits while another activates, says so, and checks back because nothing watches for that to finish.",
			args: args{
				lr:      "lock-3",
				objects: []client.Object{committed("lock-1", 1), activating(), lockRevision("lock-3", 3, withBase("lock-2"))},
			},
			want: want{
				r:  reconcile.Result{RequeueAfter: wait},
				lr: lockRevision("lock-3", 3, synced(withBase("lock-2"), withActive(v1alpha1.Pending().WithMessage("Waiting for LockRevision lock-2 to finish activating")))...),
			},
		},
		"PendingOnBase": {
			reason: "A LockRevision only activates on top of the LockRevision it was planned on.",
			args: args{
				lr:      "lock-3",
				objects: []client.Object{committed("lock-1", 1), lockRevision("lock-3", 3, withBase("lock-2"))},
			},
			want: want{
				r:  reconcile.Result{RequeueAfter: wait},
				lr: lockRevision("lock-3", 3, synced(withBase("lock-2"), withActive(v1alpha1.Pending().WithMessage("Waiting for its base LockRevision lock-2 to be active")))...),
			},
		},
		"DeletedBeforeStarting": {
			reason: "A LockRevision someone deletes before it starts has nothing to undo, and no finalizer to remove.",
			args: args{
				lr:      "lock-2",
				objects: []client.Object{committed("lock-1", 1), lockRevision("lock-2", 2, withBase("lock-1"), withDeletion())},
			},
			want: want{lr: lockRevision("lock-2", 2, withBase("lock-1"), withDeletion())},
		},
		"Start": {
			reason: "Starting records the revision each changed package hands over from, and that activation can abort, then protects the LockRevision with a finalizer.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1, functionF1),
					lockRevision("lock-2", 2, withPackages(providerA2, functionF1, configC1), withBase("lock-1")),
					revision(providerA1, v1.PackageRevisionActive),
				},
			},
			want: want{
				lr: lockRevision("lock-2", 2, synced(
					withPackages(providerA2, functionF1, configC1), withBase("lock-1"), withFinalizers(fin),
					withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionAbort),
					withHandOffs(handOff(providerA2, &providerA1), handOff(configC1, nil)),
				)...),
				events: []event.Event{{Type: event.TypeNormal, Reason: reasonActivate}},
			},
		},
		"StartReplacement": {
			reason: "A package that replaces another hands over from the replaced package's revision.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerB1),
					lockRevision("lock-2", 2, withPackages(providerD2), withBase("lock-1"), withChanges(
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-d", Replaces: "provider-b"},
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-b", ReplacedBy: "provider-d"},
					)),
					revision(providerB1, v1.PackageRevisionActive),
				},
			},
			want: want{
				lr: lockRevision("lock-2", 2, synced(
					withPackages(providerD2), withBase("lock-1"), withFinalizers(fin), withChanges(
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-d", Replaces: "provider-b"},
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-b", ReplacedBy: "provider-d"},
					),
					withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionAbort),
					withHandOffs(handOff(providerD2, &providerB1)),
				)...),
				events: []event.Event{{Type: event.TypeNormal, Reason: reasonActivate}},
			},
		},
		"StartFromUnpinnedRevision": {
			reason: "A package whose revision the active LockRevision locks no longer exists hands over from another active revision of it. Nothing pins that revision's digest, so the runtime controller won't run it again, and activation can only roll forward.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1")),
					pkgObject(providerA1),
					revision(locked(plan.KindProvider, "provider-a", "0", v1alpha1.InstalledByUser), v1.PackageRevisionActive),
					revision(providerA2, v1.PackageRevisionInactive),
				},
			},
			want: want{
				lr: lockRevision("lock-2", 2, synced(
					withPackages(providerA2), withBase("lock-1"), withFinalizers(fin),
					withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionRollForward),
					withHandOffs(v1alpha1.HandOff{Kind: plan.KindProvider, Name: "provider-a", From: &v1alpha1.HandOffRevision{Package: "provider-a", Revision: "provider-a-0"}}),
				)...),
				events: []event.Event{{Type: event.TypeNormal, Reason: reasonActivate}},
			},
		},
		"StartAdopted": {
			reason: "The revisions an adopted LockRevision locks ran before it activated, so there's nothing to restore, and activation can only roll forward.",
			args: args{
				lr:      "lock-1",
				objects: []client.Object{lockRevision("lock-1", 1, withPackages(providerA1), withOrigin(v1alpha1.LockRevisionAdopted))},
			},
			want: want{
				lr: lockRevision("lock-1", 1, synced(
					withPackages(providerA1), withOrigin(v1alpha1.LockRevisionAdopted), withFinalizers(fin),
					withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionRollForward),
					withHandOffs(handOff(providerA1, nil)),
				)...),
				events: []event.Event{{Type: event.TypeNormal, Reason: reasonActivate}},
			},
		},
		"StartBreaking": {
			reason: "A user who approves a breaking schema change approves that an old runtime may not handle the new schemas, so activation can only roll forward.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1"), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange})),
					revision(providerA1, v1.PackageRevisionActive),
				},
			},
			want: want{
				lr: lockRevision("lock-2", 2, synced(
					withPackages(providerA2), withBase("lock-1"), withFinalizers(fin),
					withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange}),
					withActive(v1alpha1.Activating()), withPhase(v1alpha1.PhaseExpand), withProgress(t0), withOnFailure(v1alpha1.FailureActionRollForward),
					withHandOffs(handOff(providerA2, &providerA1)),
				)...),
				events: []event.Event{{Type: event.TypeNormal, Reason: reasonActivate}},
			},
		},
		"FetchError": {
			reason: "We should report that we can't fetch a package with an event and the Synced condition, and return the error. The LockRevision keeps activating until its deadline.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1), activating(),
					pkgObject(providerA1), revision(providerA1, v1.PackageRevisionActive), revision(providerA2, v1.PackageRevisionInactive),
				},
			},
			want: want{
				err:    cmpopts.AnyError,
				lr:     activating(withActive(xpv2.ReconcileError(errBoom))),
				events: []event.Event{{Type: event.TypeWarning, Reason: reasonActivate}},
			},
		},
		"StepOutlastsReconcile": {
			reason: "A step that uses up the reconcile's context, here fetching from a registry that stalls, still stops activating once it has made no progress for the deadline. Recording that doesn't need the context the step used up.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1), activating(withProgress(t0.Add(-2 * deadline))),
					pkgObject(providerA1), revision(providerA1, v1.PackageRevisionActive), revision(providerA2, v1.PackageRevisionInactive),
				},
				fetch: content.FetcherFn(func(ctx context.Context, _ string, _ ...string) (*content.Package, error) {
					return nil, ctx.Err()
				}),
				fns: interceptor.Funcs{SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
					// The API server gives up when the context does.
					if err := ctx.Err(); err != nil {
						return err
					}
					return c.SubResource(sub).Update(ctx, obj, opts...)
				}},
				ended: true,
			},
			want: want{
				lr: activating(synced(
					withProgress(t0),
					withActive(v1alpha1.Aborting().WithMessage("LockRevision lock-2: phase Expand made no progress within 1m0s: cannot fetch Provider provider-a: context canceled")),
					withFailures(v1alpha1.PackageFailure{Kind: v1alpha1.LockRevisionKind, Name: "lock-2", Message: "phase Expand made no progress within 1m0s: cannot fetch Provider provider-a: context canceled"}),
				)...),
				events: []event.Event{{Type: event.TypeWarning, Reason: reasonAbort}},
			},
		},
		"ContractRecordsMigrationProgress": {
			reason: "Contracting migrates stored objects for a while, then records where it got to, so the next reconcile carries on rather than start again.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseContract), withProgress(t0), withFinalizers(fin), withHandOffs(handOff(providerA2, &providerA1))),
					pkgObject(providerA2), revision(providerA2, v1.PackageRevisionActive),
					crdObject(owned(crd("widgets.example.org", version("v2", true, "a"), version("v1", false, "a")), providerA2, providerA2), "v1", "v2"),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV2())},
				fns:      widgetPages(new([]string), nil, nil),
				// The time for migrating passes each time the
				// reconciler asks the time.
				clock: func() func() time.Time {
					calls := 0
					return func() time.Time {
						calls++
						return t0.Add(time.Duration(calls-1) * migrateFor)
					}
				}(),
			},
			want: want{
				r: reconcile.Result{RequeueAfter: wait},
				lr: lockRevision("lock-2", 2, synced(
					withPackages(providerA2), withActive(v1alpha1.Committed().WithMessage("Contracting schemas: migrating the objects widgets.example.org stores to its storage version")),
					withPhase(v1alpha1.PhaseContract), withFinalizers(fin), withHandOffs(handOff(providerA2, &providerA1)),
					withProgress(t0), withMigration(&v1alpha1.Migration{API: "widgets.example.org", Continue: "2"}),
				)...),
			},
		},
		"WaitForSchemas": {
			reason: "While activation waits for the API server to serve the schemas it applied, its Active condition says so.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1), activating(),
					pkgObject(providerA1), revision(providerA1, v1.PackageRevisionActive), revision(providerA2, v1.PackageRevisionInactive),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
			},
			want: want{
				r:  reconcile.Result{RequeueAfter: wait},
				lr: activating(synced(withActive(v1alpha1.Activating().WithMessage("Phase Expand: waiting for widgets.example.org")))...),
			},
		},
		"UnknownPhase": {
			reason: "We should return an error rather than guess where an activation in a phase we don't know is.",
			args: args{
				lr: "lock-2",
				objects: []client.Object{
					committed("lock-1", 1, providerA1), activating(withPhase("Wat")),
					pkgObject(providerA1), revision(providerA1, v1.PackageRevisionActive), revision(providerA2, v1.PackageRevisionInactive),
				},
			},
			want: want{
				err:    cmpopts.AnyError,
				lr:     activating(withPhase("Wat"), withActive(xpv2.ReconcileError(errBoom))),
				events: []event.Event{{Type: event.TypeWarning, Reason: reasonActivate}},
			},
		},
		"CommittedKeepsFinalizer": {
			reason: "The active LockRevision isn't deleted until a newer one supersedes it, so activation protects one that has no finalizer, for example one an earlier Crossplane committed.",
			args: args{
				lr:      "lock-1",
				objects: []client.Object{lockRevision("lock-1", 1, withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone))},
			},
			want: want{lr: lockRevision("lock-1", 1, synced(withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withFinalizers(fin))...)},
		},
		"ReinstallWaitsForActivation": {
			reason: "The active LockRevision doesn't install again a package that runs nothing while another LockRevision activates, so only one applies objects at a time.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					activating(),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive),
				},
			},
			want: want{lr: lockRevision("lock-1", 1, synced(withPackages(providerA1), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin))...)},
		},
		"ReinstallWaitsForUncachedActivation": {
			reason: "The active LockRevision doesn't install again a package that runs nothing if the API server says another LockRevision activates, though its cache doesn't show it yet.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					activating(),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive),
					service("provider-a", ""),
				},
				packages: map[string]*content.Package{ref(providerA1): pkg()},
				fns: interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, l client.ObjectList, opts ...client.ListOption) error {
					if err := c.List(ctx, l, opts...); err != nil {
						return err
					}
					if lrs, ok := l.(*v1alpha1.LockRevisionList); ok {
						lrs.Items = slices.DeleteFunc(lrs.Items, func(lr v1alpha1.LockRevision) bool { return lr.GetName() == "lock-2" })
					}
					return nil
				}},
			},
			want: want{
				r:  reconcile.Result{RequeueAfter: wait},
				lr: lockRevision("lock-1", 1, synced(withPackages(providerA1), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin))...),
			},
		},
		"ReinstallFetchError": {
			reason: "We should report that we can't fetch a package we install again with an event and the Synced condition, and return the error.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive),
				},
			},
			want: want{
				err:    cmpopts.AnyError,
				lr:     lockRevision("lock-1", 1, withPackages(providerA1), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin), withActive(xpv2.ReconcileError(errBoom))),
				events: []event.Event{{Type: event.TypeWarning, Reason: reasonReinstall}},
			},
		},
		"ReinstallWaitsForSchemas": {
			reason: "Installing a package again waits for the API server to serve the schemas it applies, before it starts the package's runtime.",
			args: args{
				lr: "lock-1",
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive),
				},
				packages: map[string]*content.Package{ref(providerA1): pkg(widgetsV1())},
			},
			want: want{
				r:  reconcile.Result{RequeueAfter: wait},
				lr: lockRevision("lock-1", 1, synced(withPackages(providerA1), withActive(v1alpha1.Committed()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin))...),
			},
		},
		"FailedReleasesFinalizer": {
			reason: "Nothing activates a failed LockRevision again, so activation lets it be deleted.",
			args: args{
				lr:      "lock-2",
				objects: []client.Object{lockRevision("lock-2", 2, withActive(v1alpha1.Failed()), withPhase(v1alpha1.PhaseHandOff), withFinalizers(fin, hold))},
			},
			want: want{lr: lockRevision("lock-2", 2, withActive(v1alpha1.Failed()), withPhase(v1alpha1.PhaseHandOff), withFinalizers(hold))},
		},
		"SupersededReleasesFinalizer": {
			reason: "Once a newer LockRevision supersedes the active one, activation lets it be deleted.",
			args: args{
				lr:      "lock-1",
				objects: []client.Object{lockRevision("lock-1", 1, withActive(v1alpha1.Superseded()), withPhase(v1alpha1.PhaseDone), withFinalizers(fin, hold))},
			},
			want: want{lr: lockRevision("lock-1", 1, withActive(v1alpha1.Superseded()), withPhase(v1alpha1.PhaseDone), withFinalizers(hold))},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := newServer(tc.args.objects...)
			c := interceptor.NewClient(server, tc.args.fns)
			a := newFakeApplier(server)
			a.ready["widgets.example.org"] = "waiting for widgets.example.org"
			rec := &recorder{}
			f := tc.args.fetch
			if f == nil {
				f = fetcher(tc.args.packages)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.args.ended {
				cancel()
			}
			clk := tc.args.clock
			if clk == nil {
				clk = func() time.Time { return t0 }
			}
			r := NewReconciler(c, Options{Namespace: ns, Deadline: deadline, ReadyFor: readyFor, MaxConcurrentHandoffs: 5},
				WithFetcher(f),
				WithApplier(a),
				WithImageConfigStore(imageConfigs()),
				WithClock(clk),
				WithRecorder(rec),
				WithAPIReader(server),
			)

			got, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: tc.args.lr}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.r, got); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want, +got:\n%s", tc.reason, diff)
			}

			var lr *v1alpha1.LockRevision
			if o := (&v1alpha1.LockRevision{}); server.Get(context.Background(), types.NamespacedName{Name: tc.args.lr}, o) == nil {
				lr = o
			} else if err := server.Get(context.Background(), types.NamespacedName{Name: tc.args.lr}, o); !kerrors.IsNotFound(err) {
				t.Fatalf("cannot get LockRevision: %v", err)
			}
			if diff := cmp.Diff(tc.want.lr, lr,
				cmpopts.EquateEmpty(),
				cmpopts.IgnoreFields(metav1.ObjectMeta{}, "ResourceVersion"),
				cmpopts.IgnoreTypes(metav1.TypeMeta{}),
				cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime"),
				// The Synced condition carries the error, which the cases
				// don't spell out.
				cmp.Transformer("WithoutSyncedMessage", func(c xpv2.Condition) xpv2.Condition {
					if c.Type == xpv2.TypeSynced {
						c.Message = ""
					}
					return c
				}),
			); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want LockRevision, +got LockRevision:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.events, rec.events, cmpopts.EquateEmpty(), cmpopts.IgnoreFields(event.Event{}, "Message", "Annotations")); diff != "" {
				t.Errorf("\n%s\nReconcile(...): -want events, +got events:\n%s", tc.reason, diff)
			}
		})
	}
}
