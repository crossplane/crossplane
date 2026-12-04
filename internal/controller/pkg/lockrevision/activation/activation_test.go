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
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// TestActivation drives activation through many reconciles, as its controller
// would, while a stand-in runtime controller runs and stops runtimes, and a
// clock advances. Each case compares the world it ends with.
func TestActivation(t *testing.T) {
	type args struct {
		objects  []client.Object
		packages map[string]*content.Package
		rollouts map[string]Rollout
		external bool
		handoffs int

		// at changes the world before the reconciles at the supplied
		// time since the test started.
		at map[time.Duration]func(t *testing.T, c client.Client, a *fakeApplier)

		// confirm is how activation reads packages and revisions its
		// cache doesn't have. Defaults to its client.
		cache func(c client.WithWatch) client.Client

		// down is when nothing reconciles LockRevisions, as if Crossplane
		// were down. Runtimes keep running.
		down [2]time.Duration

		// until is how long the test runs.
		until time.Duration
	}
	type want struct {
		world world

		// handingOver is the most runtimes activation handed over at
		// once.
		handingOver int
	}

	// Provider a upgrades from 1 to 2, in lock-2. lock-1 is active.
	upgradeA := func(ms ...lrModifier) []client.Object {
		return []client.Object{
			committed("lock-1", 1, providerA1),
			lockRevision("lock-2", 2, append([]lrModifier{withPackages(providerA2), withBase("lock-1")}, ms...)...),
			pkgObject(providerA1),
			withRefs(revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))), widgetsV1()),
			revision(providerA2, v1.PackageRevisionInactive),
			service("provider-a", providerA1.Revision),
			crdObject(owned(widgetsV1(), providerA1, providerA1)),
		}
	}

	// Providers a, b, and c upgrade from 1 to 2 together, in lock-2.
	upgradeABC := func(ms ...lrModifier) []client.Object {
		return []client.Object{
			committed("lock-1", 1, providerA1, providerB1, providerC1),
			lockRevision("lock-2", 2, append([]lrModifier{withPackages(providerA2, providerB2, providerC2), withBase("lock-1")}, ms...)...),
			pkgObject(providerA1), pkgObject(providerB1), pkgObject(providerC1),
			revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
			revision(providerB1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
			revision(providerC1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
			revision(providerA2, v1.PackageRevisionInactive),
			revision(providerB2, v1.PackageRevisionInactive),
			revision(providerC2, v1.PackageRevisionInactive),
			service("provider-a", providerA1.Revision),
			service("provider-b", providerB1.Revision),
			service("provider-c", providerC1.Revision),
		}
	}
	abc := map[string]*content.Package{
		ref(providerA2): pkg(), ref(providerB2): pkg(), ref(providerC2): pkg(),
	}

	// Providers a, b, c, and d upgrade from 1 to 2 together, in lock-2.
	// Provider b has no Service if noServiceB is true.
	upgradeABCD := func(noServiceB bool, ms ...lrModifier) []client.Object {
		objs := []client.Object{
			committed("lock-1", 1, providerA1, providerB1, providerC1, providerD1),
			lockRevision("lock-2", 2, append([]lrModifier{withPackages(providerA2, providerB2, providerC2, providerD2), withBase("lock-1")}, ms...)...),
		}
		for _, p := range [][2]v1alpha1.LockedPackage{{providerA1, providerA2}, {providerB1, providerB2}, {providerC1, providerC2}, {providerD1, providerD2}} {
			objs = append(objs, pkgObject(p[0]), revision(p[0], v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))), revision(p[1], v1.PackageRevisionInactive))
			if p[0].Name != "provider-b" || !noServiceB {
				objs = append(objs, service(p[0].Name, p[0].Revision))
			}
		}
		return objs
	}
	abcd := map[string]*content.Package{
		ref(providerA2): pkg(), ref(providerB2): pkg(), ref(providerC2): pkg(), ref(providerD2): pkg(),
	}
	breaking := withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", NeedsApproval: v1alpha1.ApprovalBreakingSchemaChange})

	// flaky is a registry a case can stop serving packages from.
	flaky := map[string]*content.Package{ref(configC2): pkg()}

	// failGets makes the reconciler's client fail to get objects of the
	// supplied kind once a case breaks it.
	broken := map[string]bool{}

	// deleted is a revision a case deleted, which a lagging cache may still
	// show.
	var deleted *v1.ProviderRevision
	failGets := func(kind string) func(c client.WithWatch) client.Client {
		return func(c client.WithWatch) client.Client {
			return interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if broken[kind] && obj.GetObjectKind().GroupVersionKind().Kind == kind {
					return errBoom
				}
				return c.Get(ctx, key, obj, opts...)
			}})
		}
	}
	breakGets := func(kind string) func(*testing.T, client.Client, *fakeApplier) {
		return func(*testing.T, client.Client, *fakeApplier) { broken[kind] = true }
	}

	deleteLR := func(name string) func(t *testing.T, c client.Client, _ *fakeApplier) {
		return func(t *testing.T, c client.Client, _ *fakeApplier) {
			t.Helper()
			lr := &v1alpha1.LockRevision{}
			lr.SetName(name)
			if err := c.Delete(context.Background(), lr); err != nil {
				t.Fatalf("cannot delete LockRevision %s: %v", name, err)
			}
		}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Upgrade": {
			reason: "An upgrade whose new runtime becomes ready commits. It supersedes the LockRevision it built on, which activation then lets go, and keeps the new one.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
		"UpgradeRemovesDroppedAPI": {
			reason: "An upgrade whose new package no longer installs an API contracts once it commits, deleting the API because it stores no objects.",
			args: args{
				objects: func() []client.Object {
					a1, a2 := providerA1, providerA2
					a1.APIs = []string{"gadgets.example.org", "widgets.example.org"}
					a2.APIs = []string{"widgets.example.org"}
					return []client.Object{
						committed("lock-1", 1, a1),
						lockRevision("lock-2", 2, withPackages(a2), withBase("lock-1"), withChanges(v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-a", Schema: v1alpha1.SchemaBreaking})),
						pkgObject(providerA1),
						withRefs(revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))), widgetsV1()),
						revision(providerA2, v1.PackageRevisionInactive),
						service("provider-a", providerA1.Revision),
						crdObject(owned(widgetsV1(), providerA1, providerA1)),
						crdObject(owned(crd("gadgets.example.org", version("v1", true, "a")), providerA1, providerA1)),
					}
				}(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
		"ReinstallsDeletedPackage": {
			reason: "While nothing activates, the active LockRevision installs again a package it locks that runs nothing, as when someone deletes a package another needs and the package manager creates it again. It leaves a package that runs another revision, which the next LockRevision that changes it hands over from.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1, providerB1, configC1),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive),
					service("provider-a", ""),
					pkgObject(providerB1),
					revision(providerB1, v1.PackageRevisionInactive, stopped()),
					revision(providerB0, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					pkgObject(configC1),
					revision(configC1, v1.PackageRevisionActive),
				},
				packages: map[string]*content.Package{ref(providerA1): pkg(widgetsV1())},
				until:    time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive,
						"provider-b-0": v1.PackageRevisionActive, "provider-b-1": v1.PackageRevisionInactive,
						"config-c-1": v1.PackageRevisionActive,
					},
					Selectors:   map[string]string{"provider-a": "provider-a-1"},
					Controllers: map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:      map[string][]string{"widgets.example.org": {"a"}},
					Versions:    map[string][]string{"widgets.example.org": {"v1"}},
				},
			},
		},
		"AdoptedChangesNothing": {
			reason: "An adopted LockRevision locks what another package manager installed. It applies none of its package's schemas, which may not be the live ones if a tag moved, and only points the provider's Service at the revision that runs.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1"), withOrigin(v1alpha1.LockRevisionAdopted)),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionInactive, stopped()),
					withRefs(revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))), widgetsV1()),
					service("provider-a", providerA1.Revision),
					crdObject(owned(widgetsV1(), providerA2, providerA2)),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1AddsField())},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 0,
			},
		},
		"AbortStopsNewRuntimeBeforeRestoringOld": {
			reason: "An upgrade whose new runtime isn't ready by its deadline aborts. Aborting stops the new runtime, and starts the old one again only once the new one has stopped, so the two never run at once. The old revision gets back control of its schemas.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				rollouts: map[string]Rollout{
					"provider-a-1": {StopsAfter: 10 * time.Second},
					"provider-a-2": {Crashloops: true, StopsAfter: 10 * time.Second},
				},
				until: 3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-a"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
					Starts:        map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"AbortLeavesWaitingRuntimesRunning": {
			reason: "Aborting doesn't stop and start again the runtimes still waiting their turn to hand over.",
			args: args{
				objects:  upgradeABC(),
				packages: abc,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				handoffs: 1,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-a"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-1", "provider-b": "provider-b-1", "provider-c": "provider-c-1"},
					Starts:    map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"AbortDoesntStartWaitingRuntime": {
			reason: "Activation decides to abort before it takes another step, so a runtime whose turn comes in the reconcile in which another runtime misses its deadline doesn't start handing over only to be restored.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1, providerB1, providerC1, providerD1),
					// Providers c and d hand over first. Provider a
					// takes d's turn, and b takes a's.
					lockRevision("lock-2", 2, withPackages(providerC2, providerD2, providerA2, providerB2), withBase("lock-1")),
					pkgObject(providerA1), pkgObject(providerB1), pkgObject(providerC1), pkgObject(providerD1),
					revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerB1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerC1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerD1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerA2, v1.PackageRevisionInactive),
					revision(providerB2, v1.PackageRevisionInactive),
					revision(providerC2, v1.PackageRevisionInactive),
					revision(providerD2, v1.PackageRevisionInactive),
					service("provider-a", providerA1.Revision),
					service("provider-b", providerB1.Revision),
					service("provider-c", providerC1.Revision),
					service("provider-d", providerD1.Revision),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(), ref(providerB2): pkg(), ref(providerC2): pkg(), ref(providerD2): pkg()},
				rollouts: map[string]Rollout{
					// Provider a's new runtime becomes ready in the
					// reconcile in which c's deadline passes.
					"provider-a-1": {StopsAfter: 15 * time.Second},
					"provider-c-2": {Crashloops: true},
				},
				handoffs: 2,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-c"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
						"provider-d-1": v1.PackageRevisionActive, "provider-d-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-1", "provider-b": "provider-b-1", "provider-c": "provider-c-1", "provider-d": "provider-d-1"},
					Starts:    map[string]int{"provider-a-1": 2, "provider-c-1": 2, "provider-d-1": 2},
				},
				handingOver: 2,
			},
		},
		"EachRuntimeHasItsOwnDeadline": {
			reason: "Activation hands over at most the configured number of runtimes at once. Each runtime has the deadline to become ready from when its own hand-off starts, so an upgrade that takes longer than the deadline in all commits.",
			args: args{
				objects:  upgradeABC(),
				packages: abc,
				rollouts: map[string]Rollout{
					"provider-a-1": {StopsAfter: 15 * time.Second},
					"provider-b-1": {StopsAfter: 15 * time.Second},
					"provider-c-1": {StopsAfter: 15 * time.Second},
				},
				handoffs: 2,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2"},
				},
				handingOver: 2,
			},
		},
		"HandsOverOneAtATime": {
			reason: "Activation honours a concurrency of one, handing over each runtime only once the one before it is ready.",
			args: args{
				objects:  upgradeABC(),
				packages: abc,
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2"},
				},
				handingOver: 1,
			},
		},
		"FailingHandOffKeepsItsTurn": {
			reason: "A runtime whose hand-off keeps failing, here because activation can't start its new revision, keeps its turn, so the runtimes waiting theirs don't start handing over only to be restored when activation aborts.",
			args: args{
				objects:  upgradeABC(),
				packages: abc,
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if obj.GetName() == providerB2.Revision {
							return errBoom
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				handoffs: 1,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-b"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-1", "provider-b": "provider-b-1", "provider-c": "provider-c-1"},
					Starts:    map[string]int{"provider-a-1": 2, "provider-b-1": 2},
				},
				handingOver: 1,
			},
		},
		"LaterRuntimeMissesItsDeadline": {
			reason: "A runtime that hands over after others and never becomes ready aborts the activation once its own deadline passes, restoring every old runtime.",
			args: args{
				objects:  upgradeABC(),
				packages: abc,
				rollouts: map[string]Rollout{"provider-c-2": {Crashloops: true}},
				handoffs: 2,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-c"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-1", "provider-b": "provider-b-1", "provider-c": "provider-c-1"},
					Starts:    map[string]int{"provider-a-1": 2, "provider-b-1": 2, "provider-c-1": 2},
				},
				handingOver: 2,
			},
		},
		"RuntimeReadyWhileActivationWasDown": {
			reason: "A runtime that became ready after its deadline passed, while nothing reconciled the LockRevision, didn't fail. Only the runtime that still isn't ready is blamed.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1, providerB1),
					lockRevision("lock-2", 2, withPackages(providerA2, providerB2), withBase("lock-1")),
					pkgObject(providerA1), pkgObject(providerB1),
					revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerB1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerA2, v1.PackageRevisionInactive),
					revision(providerB2, v1.PackageRevisionInactive),
					service("provider-a", providerA1.Revision),
					service("provider-b", providerB1.Revision),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(), ref(providerB2): pkg()},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				down:     [2]time.Duration{20 * time.Second, 90 * time.Second},
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-a"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-1", "provider-b": "provider-b-1"},
					Starts:    map[string]int{"provider-a-1": 2, "provider-b-1": 2},
				},
				handingOver: 2,
			},
		},
		"SafeHandoff": {
			reason: "A provider whose old and new revisions can both hand off safely starts its new runtime beside the old one, and stops the old one once the new one has started.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1")),
					pkgObject(providerA1),
					safe(revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour)))),
					safe(revision(providerA2, v1.PackageRevisionInactive)),
					service("provider-a", providerA1.Revision),
					&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
				},
				packages: map[string]*content.Package{ref(providerA2): pkg()},
				rollouts: map[string]Rollout{"provider-a-1": {StopsAfter: 10 * time.Second}},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Overlaps:      []string{"provider-a"},
				},
				handingOver: 1,
			},
		},
		"FetchErrorAbortsAtDeadline": {
			reason: "An activation that can't fetch a package it needs still aborts at its deadline, and restores the old runtime.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseExpand, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"LockRevision/lock-2"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
			},
		},
		"ReadErrorAbortsAtDeadline": {
			reason: "An error reading the live schemas, here to tell whether expanding them adds fields, aborts activation at its deadline. Aborting gives up restoring control of the schemas at its own deadline, and fails.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				cache:    failGets("CustomResourceDefinition"),
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){0: breakGets("CustomResourceDefinition")},
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseExpand, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"LockRevision/lock-2"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
			},
		},
		"LoadErrorAbortsAtDeadline": {
			reason: "An error loading the packages a LockRevision changes, here because the API server fails to get a package, aborts activation at its deadline, then fails it at abort's deadline. Nothing was handed over yet.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				cache:    failGets(plan.KindProvider),
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){10 * time.Second: breakGets(plan.KindProvider)},
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"LockRevision/lock-2"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
			},
		},
		"LoadErrorRollsForwardAtDeadline": {
			reason: "A LockRevision that can only roll forward, and can't load the packages it changes, gives up at the deadline and commits as Degraded, so it doesn't block the package manager.",
			args: args{
				objects:  upgradeA(breaking),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				cache:    failGets(plan.KindProvider),
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){10 * time.Second: breakGets(plan.KindProvider)},
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"LockRevision/lock-2", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
			},
		},
		"DeletingActivatingLockRevisionRestores": {
			reason: "Deleting a LockRevision while it activates aborts it, restoring the old runtime, then lets the deletion finish.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){30 * time.Second: deleteLR("lock-2")},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
					Starts:        map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"DeletingNewRevisionRestores": {
			reason: "Deleting the new revision a LockRevision locks aborts it, and aborting still restores the old runtime and gives it back control of its schemas.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){30 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
					t.Helper()
					rev := &v1.ProviderRevision{}
					rev.SetName(providerA2.Revision)
					if err := c.Delete(context.Background(), rev); err != nil {
						t.Fatalf("cannot delete revision: %v", err)
					}
				}},
				until: 2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-a"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
					Starts:        map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"DeletingRollForwardOnlyActivationKeepsIt": {
			reason: "Deleting a LockRevision that can only roll forward rolls it forward at once. It becomes active as Degraded, supersedes the one it built on, and stays until a newer one supersedes it, so one is always active.",
			args: args{
				objects:  upgradeA(breaking),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){30 * time.Second: deleteLR("lock-2")},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"LockRevision/lock-2"}, Finalizer: true, Deleting: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
		"DeletingActiveLockRevisionMidActivation": {
			reason: "Deleting the active LockRevision while another activates doesn't delete it. Aborting restores what it locks from what activation recorded, and it stays active.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at:       map[time.Duration]func(*testing.T, client.Client, *fakeApplier){30 * time.Second: deleteLR("lock-1")},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true, Deleting: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"Provider/provider-a"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Selectors:     map[string]string{"provider-a": "provider-a-1"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
					Starts:        map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"RollForwardStopsOldRuntimeBeforeStartingNew": {
			reason: "Rolling forward hands the runtimes still waiting their turn over without waiting for them to become ready, but still stops each old runtime before it starts the new one.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{
					"provider-a-2": {Crashloops: true},
					"provider-b-1": {StopsAfter: 15 * time.Second},
					"provider-c-1": {StopsAfter: 15 * time.Second},
				},
				handoffs: 1,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2"},
				},
				handingOver: 1,
			},
		},
		"RollForwardGivesUpOnErrors": {
			reason: "Rolling forward gives up on a phase that keeps failing once it has made no progress for the deadline, records why, and commits as Degraded.",
			args: args{
				objects:  upgradeA(breaking),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1AndV2())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){
					// Once expanded, nothing more applies.
					10 * time.Second: func(_ *testing.T, _ client.Client, a *fakeApplier) { a.err["provider-a-2"] = errBoom },
				},
				until: 4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
		"RollForwardHandsOverEveryRuntime": {
			reason: "Rolling forward hands each runtime over in turn, however long that takes in all. Each runtime that starts or finishes handing over is progress, so the deadline doesn't cut off the ones still waiting their turn.",
			args: args{
				objects:  upgradeABCD(false, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{
					"provider-a-2": {Crashloops: true},
					"provider-a-1": {StopsAfter: 25 * time.Second},
					"provider-b-1": {StopsAfter: 25 * time.Second},
					"provider-c-1": {StopsAfter: 25 * time.Second},
					"provider-d-1": {StopsAfter: 25 * time.Second},
				},
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2", "provider-d": "provider-d-2"},
				},
				handingOver: 1,
			},
		},
		"RollForwardStartsRuntimeWhoseOldOneWontStop": {
			reason: "Rolling forward starts a new runtime without waiting for its old one to stop once the deadline has passed since its own hand-off started, then hands the runtimes waiting their turn over as usual, stopping each old runtime first. The old runtime that wouldn't stop is still stopping while the next one hands over.",
			args: args{
				objects:  upgradeABCD(false, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{
					"provider-a-2": {Crashloops: true},
					"provider-c-1": {StopsAfter: 3 * time.Minute},
					"provider-d-1": {StopsAfter: 25 * time.Second},
				},
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2", "provider-d": "provider-d-2"},
					Overlaps:  []string{"provider-c"},
				},
				handingOver: 2,
			},
		},
		"RollForwardGivesUpOnStuckHandOff": {
			reason: "Rolling forward gives up once handing over makes no progress for the deadline, here because provider b's Service never appears. It then hands every runtime left over at once, whatever the concurrency limit, starting each new runtime without waiting for the old one to stop, so every provider runs its new runtime.",
			args: args{
				objects:  upgradeABCD(true, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{
					"provider-a-2": {Crashloops: true},
					"provider-c-1": {StopsAfter: 15 * time.Second},
					"provider-d-1": {StopsAfter: 15 * time.Second},
				},
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-c": "provider-c-2", "provider-d": "provider-d-2"},
					Overlaps:  []string{"provider-c", "provider-d"},
				},
				handingOver: 2,
			},
		},
		"RollForwardFinishesHandOffsAfterErrors": {
			reason: "Errors while giving up on handing over, here failing once to stop one old runtime and for a while to start another new one, don't leave a provider running two runtimes or none. Committing finishes each hand-off, retrying until it can.",
			args: args{
				objects:  upgradeABCD(true, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					failures := map[string]int{providerC2.Revision: 5, providerD1.Revision: 1}
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if failures[obj.GetName()] > 0 {
							failures[obj.GetName()]--
							return errBoom
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-c": "provider-c-2", "provider-d": "provider-d-2"},
				},
				handingOver: 1,
			},
		},
		"RollForwardRestoresRuntimeWhoseNewRevisionIsGone": {
			reason: "Rolling forward carries on without a package whose new revision someone deleted mid hand-off, and committing runs its old revision again, so the provider isn't left without a runtime. Provider c hands over while provider b's old runtime is still stopping.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{
					"provider-a-2": {Crashloops: true},
					"provider-b-1": {StopsAfter: time.Minute},
				},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){90 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
					t.Helper()
					rev := &v1.ProviderRevision{}
					rev.SetName(providerB2.Revision)
					if err := c.Delete(context.Background(), rev); err != nil {
						t.Fatalf("cannot delete revision: %v", err)
					}
				}},
				handoffs: 1,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "Provider/provider-b"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-1", "provider-c": "provider-c-2"},
				},
				handingOver: 2,
			},
		},
		"RollForwardRestartsRuntimeItCantReplace": {
			reason: "A provider whose new runtime can't start after its old one stopped gets its old one back when rolling forward commits, rather than run nothing. An error handing one runtime over doesn't hold up the others.",
			args: args{
				objects:  upgradeABCD(false, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if obj.GetName() == providerC2.Revision {
							return errBoom
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				until: 4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "Provider/provider-c", "LockRevision/lock-2", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-1", "provider-d": "provider-d-2"},
					Starts:    map[string]int{"provider-c-1": 2},
				},
				handingOver: 4,
			},
		},
		"RollForwardStartsRecreatedRevision": {
			reason: "A new revision someone deleted after its hand-off finished, and the package manager created again, inactive, runs when rolling forward commits, rather than leave the provider running nothing.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){70 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
					t.Helper()
					recreate(t, c, providerB2)
				}},
				until: 3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2"},
					Starts:    map[string]int{"provider-b-2": 2},
				},
				handingOver: 3,
			},
		},
		"RollForwardRestartsRuntimeWhenRecreatedRevisionWontStart": {
			reason: "A new revision someone deleted after its hand-off finished, and the package manager created again but activation can't start, gets its old runtime back when rolling forward commits, and its Service points there again.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if broken[providerB2.Revision] && obj.GetName() == providerB2.Revision {
							return errBoom
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){70 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
					t.Helper()
					recreate(t, c, providerB2)
					broken[providerB2.Revision] = true
				}},
				until: 4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionActive, "provider-b-2": v1.PackageRevisionInactive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-1", "provider-c": "provider-c-2"},
					Starts:    map[string]int{"provider-b-1": 2},
				},
				handingOver: 3,
			},
		},
		"RollForwardDoesntRestartRuntimeItJustReplaced": {
			reason: "Committing in the reconcile in which the last runtime finishes handing over doesn't start that runtime again, so an error doing so can't start its old runtime beside it.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					patches := 0
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if obj.GetName() == providerC2.Revision {
							if patches++; patches == 2 {
								return errBoom
							}
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				handoffs: 1,
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-2", "provider-c": "provider-c-2"},
				},
				handingOver: 1,
			},
		},
		"RollForwardRestoresRuntimeWhenCacheLagsDeletion": {
			reason: "A new revision someone deleted after its hand-off finished, which activation's cache still shows, gets its old runtime back when rolling forward commits, because committing reads the revision from the API server.",
			args: args{
				objects:  upgradeABC(breaking),
				packages: abc,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if stale, ok := obj.(*v1.ProviderRevision); ok && key.Name == providerB2.Revision && deleted != nil {
							deleted.DeepCopyInto(stale)
							return nil
						}
						return c.Get(ctx, key, obj, opts...)
					}})
				},
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){70 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
					t.Helper()
					rev := &v1.ProviderRevision{}
					if err := c.Get(context.Background(), types.NamespacedName{Name: providerB2.Revision}, rev); err != nil {
						t.Fatalf("cannot get revision: %v", err)
					}
					if err := c.Delete(context.Background(), rev); err != nil {
						t.Fatalf("cannot delete revision: %v", err)
					}
					deleted = rev
				}},
				until: 4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionInactive, "provider-c-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-b": "provider-b-1", "provider-c": "provider-c-2"},
					Starts:    map[string]int{"provider-b-1": 2},
				},
				handingOver: 3,
			},
		},
		"RollForwardLeavesRuntimeItCantStart": {
			reason: "A runtime rolling forward can't start stays as it was. Giving up on handing over, then on committing, leaves its old runtime running and serving its Service, rather than leave the provider with no runtime.",
			args: args{
				objects:  upgradeABCD(true, breaking),
				packages: abcd,
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if obj.GetName() == providerC2.Revision {
							return errBoom
						}
						return c.Patch(ctx, obj, patch, opts...)
					}})
				},
				handoffs: 1,
				until:    4 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a", "LockRevision/lock-2", "LockRevision/lock-2"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive,
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
						"provider-d-1": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-2", "provider-c": "provider-c-1", "provider-d": "provider-d-2"},
				},
				handingOver: 1,
			},
		},
		"HandsOverFromRuntimeLeftRunning": {
			reason: "A LockRevision that gave up rolling forward may leave an old runtime running instead of the revision it locks. The next LockRevision hands over from the runtime that's running, so it doesn't run beside the new one.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Degraded()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin)),
					lockRevision("lock-3", 3, withPackages(providerA3), withBase("lock-2")),
					pkgObject(providerA2),
					revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerA2, v1.PackageRevisionInactive, stopped()),
					revision(providerA3, v1.PackageRevisionInactive),
					service("provider-a", providerA1.Revision),
				},
				packages: map[string]*content.Package{ref(providerA3): pkg()},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-2": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-3": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive, "provider-a-3": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-3"},
				},
				handingOver: 1,
			},
		},
		"ReplacementHandsOverFromRuntimeLeftRunning": {
			reason: "A package that replaces one whose locked revision doesn't run hands over from the replaced package's revision that does, so it doesn't run beside it.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerB2), withActive(v1alpha1.Degraded()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin)),
					lockRevision("lock-3", 3, withPackages(providerD2), withBase("lock-2"), withChanges(
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-d", Replaces: "provider-b"},
						v1alpha1.PackageChange{Kind: plan.KindProvider, Name: "provider-b", ReplacedBy: "provider-d"},
					)),
					pkgObject(providerB2), pkgObject(providerD2),
					revision(providerB1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerB2, v1.PackageRevisionInactive, stopped()),
					revision(providerD2, v1.PackageRevisionInactive),
					service("provider-b", providerB1.Revision),
					service("provider-d", ""),
				},
				packages: map[string]*content.Package{ref(providerD2): pkg()},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-2": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-3": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-b-1": v1.PackageRevisionInactive, "provider-b-2": v1.PackageRevisionInactive, "provider-d-2": v1.PackageRevisionActive,
					},
					Selectors: map[string]string{"provider-b": "provider-b-1", "provider-d": "provider-d-2"},
				},
				handingOver: 2,
			},
		},
		"LaterLockRevisionLeavesServiceOfRuntimeLeftRunning": {
			reason: "A LockRevision that doesn't change a provider whose locked revision doesn't run, because an earlier one rolled forward and couldn't start it, leaves its Service pointing at the revision that runs.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2, providerC2), withActive(v1alpha1.Degraded()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin)),
					lockRevision("lock-3", 3, withPackages(providerA3, providerC2), withBase("lock-2")),
					pkgObject(providerA2), pkgObject(providerC2),
					revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerA3, v1.PackageRevisionInactive),
					revision(providerC1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerC2, v1.PackageRevisionInactive, stopped()),
					service("provider-a", providerA2.Revision),
					service("provider-c", providerC1.Revision),
				},
				packages: map[string]*content.Package{ref(providerA3): pkg()},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-2": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-3": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{
						"provider-a-2": v1.PackageRevisionInactive, "provider-a-3": v1.PackageRevisionActive,
						"provider-c-1": v1.PackageRevisionActive, "provider-c-2": v1.PackageRevisionInactive,
					},
					Selectors: map[string]string{"provider-a": "provider-a-3", "provider-c": "provider-c-1"},
				},
				handingOver: 1,
			},
		},
		"WaitingForServiceAbortsAtDeadline": {
			reason: "An activation that makes no progress for the deadline aborts, even once the new runtime is ready. Here the runtime controller never creates the provider's Service.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1")),
					pkgObject(providerA1),
					withRefs(revision(providerA1, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))), widgetsV1()),
					revision(providerA2, v1.PackageRevisionInactive),
					crdObject(owned(widgetsV1(), providerA1, providerA1)),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				until:    3 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Committed", Phase: v1alpha1.PhaseDone, Finalizer: true},
						"lock-2": {Active: "Failed", Phase: v1alpha1.PhaseHandOff, OnFailure: v1alpha1.FailureActionAbort, Failures: []string{"LockRevision/lock-2"}},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-1"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
					Starts:        map[string]int{"provider-a-1": 2},
				},
				handingOver: 1,
			},
		},
		"AddingFieldsMeansRollForward": {
			reason: "Expanding a schema with new fields means an old runtime would drop them, so activation records that it can only roll forward before it expands, then rolls forward when the new runtime isn't ready.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1AddsField())},
				rollouts: map[string]Rollout{"provider-a-2": {Crashloops: true}},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Degraded", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Failures: []string{"Provider/provider-a"}, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a", "b"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
		"ExternalRuntime": {
			reason: "With an external controller running runtimes, activation trusts the health it reports, doesn't wait for it to say an old runtime stopped, and points no Services.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, providerA1),
					lockRevision("lock-2", 2, withPackages(providerA2), withBase("lock-1")),
					pkgObject(providerA1),
					revision(providerA1, v1.PackageRevisionActive, v1.RuntimeHealthy()),
					revision(providerA2, v1.PackageRevisionInactive),
				},
				packages: map[string]*content.Package{ref(providerA2): pkg()},
				external: true,
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
				},
				handingOver: 1,
			},
		},
		"ConfigurationUpgrade": {
			reason: "Upgrading a configuration applies its new objects, controlled by its new revision, deletes the objects its old revision installed that the new one doesn't, and leaves its schemas alone.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, configC1),
					lockRevision("lock-2", 2, withPackages(configC2), withBase("lock-1")),
					pkgObject(configC1),
					withRefs(revision(configC1, v1.PackageRevisionActive), composition("comp-a"), composition("comp-b")),
					revision(configC2, v1.PackageRevisionInactive),
					compositionObject(owned(composition("comp-a"), configC1, configC1)),
					compositionObject(owned(composition("comp-b"), configC1, configC1)),
				},
				packages: map[string]*content.Package{ref(configC2): pkg(composition("comp-a"))},
				until:    time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"config-c-1": v1.PackageRevisionInactive, "config-c-2": v1.PackageRevisionActive},
					Controllers:   map[string]string{"Composition/comp-a": "config-c-2"},
				},
			},
		},
		"CommitSurvivesFetchError": {
			reason: "An error while committing, here fetching the package to tell whether its schemas need contracting, leaves the LockRevision committing, so it commits once the error clears.",
			args: args{
				objects: []client.Object{
					committed("lock-1", 1, configC1),
					lockRevision("lock-2", 2, withPackages(configC2), withBase("lock-1")),
					pkgObject(configC1),
					revision(configC1, v1.PackageRevisionActive),
					// The revision controller is still checking the new
					// revision, so committing waits for it.
					revision(configC2, v1.PackageRevisionInactive, v1.RevisionUnknownHealth()),
				},
				packages: flaky,
				at: map[time.Duration]func(*testing.T, client.Client, *fakeApplier){
					10 * time.Second: func(_ *testing.T, _ client.Client, _ *fakeApplier) { delete(flaky, ref(configC2)) },
					20 * time.Second: func(t *testing.T, c client.Client, _ *fakeApplier) {
						t.Helper()
						rev := &v1.ConfigurationRevision{}
						if err := c.Get(context.Background(), types.NamespacedName{Name: configC2.Revision}, rev); err != nil {
							t.Fatalf("cannot get revision: %v", err)
						}
						rev.SetConditions(v1.RevisionHealthy())
						if err := c.Status().Update(context.Background(), rev); err != nil {
							t.Fatalf("cannot update revision: %v", err)
						}
					},
					40 * time.Second: func(_ *testing.T, _ client.Client, _ *fakeApplier) { flaky[ref(configC2)] = pkg() },
				},
				until: time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"config-c-1": v1.PackageRevisionInactive, "config-c-2": v1.PackageRevisionActive},
				},
			},
		},
		"LaterLockRevisionContractsWhatDegradedKept": {
			reason: "A LockRevision that rolled forward as Degraded doesn't contract its schemas, so the live schema keeps a version the new package removed. The next LockRevision that changes the package stages its schemas against the live ones, so it migrates the objects stored at that version and contracts it, even though its old and new packages define the same schema.",
			args: args{
				objects: []client.Object{
					lockRevision("lock-2", 2, withPackages(providerA2), withActive(v1alpha1.Degraded()), withPhase(v1alpha1.PhaseDone), withProgress(t0), withFinalizers(fin)),
					lockRevision("lock-3", 3, withPackages(providerA3), withBase("lock-2")),
					pkgObject(providerA2),
					revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-time.Hour))),
					revision(providerA3, v1.PackageRevisionInactive),
					service("provider-a", providerA2.Revision),
					crdObject(owned(crd("widgets.example.org", version("v2", true, "a"), version("v1", false, "a")), providerA2, providerA2), "v1", "v2"),
				},
				packages: map[string]*content.Package{ref(providerA3): pkg(widgetsV2())},
				until:    2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-2": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-3": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionInactive, "provider-a-3": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-3"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-3"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v2"}},
				},
				handingOver: 1,
			},
		},
		"PackageMissingFromCache": {
			reason: "The package manager creates a package just before the LockRevision that needs it, so activation's cache may not have it yet. Activation reads it from the API server rather than abort.",
			args: args{
				objects:  upgradeA(),
				packages: map[string]*content.Package{ref(providerA2): pkg(widgetsV1())},
				cache: func(c client.WithWatch) client.Client {
					return interceptor.NewClient(c, interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if obj.GetObjectKind().GroupVersionKind().Kind == plan.KindProvider {
							return kerrors.NewNotFound(schema.GroupResource{Group: v1.Group, Resource: "providers"}, key.Name)
						}
						return c.Get(ctx, key, obj, opts...)
					}})
				},
				until: 2 * time.Minute,
			},
			want: want{
				world: world{
					LockRevisions: map[string]summary{
						"lock-1": {Active: "Superseded", Phase: v1alpha1.PhaseDone},
						"lock-2": {Active: "Committed", Phase: v1alpha1.PhaseDone, OnFailure: v1alpha1.FailureActionRollForward, Finalizer: true},
					},
					DesiredStates: map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
					Selectors:     map[string]string{"provider-a": "provider-a-2"},
					Controllers:   map[string]string{"CustomResourceDefinition/widgets.example.org": "provider-a-2"},
					Fields:        map[string][]string{"widgets.example.org": {"a"}},
					Versions:      map[string][]string{"widgets.example.org": {"v1"}},
				},
				handingOver: 1,
			},
		},
	}

	// Status records times to the second, so we run each case starting on a
	// second and part way through one. Neither may change how it ends.
	for name, tc := range cases {
		for _, offset := range []time.Duration{0, 500 * time.Millisecond} {
			t.Run(fmt.Sprintf("%s/StartsAt+%s", name, offset), func(t *testing.T) {
				clear(broken)
				deleted = nil
				server := newServer(tc.args.objects...)
				var c client.Client = server
				if tc.args.cache != nil {
					c = tc.args.cache(server)
				}
				rt := newRuntimes(tc.args.rollouts)
				rt.external = tc.args.external
				rt.observe(t, server)
				a := newFakeApplier(server)
				start := t0.Add(offset)
				clk := &clock{now: start}
				o := Options{
					Namespace:             ns,
					Deadline:              deadline,
					ReadyFor:              readyFor,
					MaxConcurrentHandoffs: 5,
					External:              map[string]bool{plan.KindProvider: tc.args.external, plan.KindFunction: tc.args.external},
				}
				if tc.args.handoffs > 0 {
					o.MaxConcurrentHandoffs = tc.args.handoffs
				}
				r := NewReconciler(c, o,
					WithAPIReader(server),
					WithFetcher(fetcher(tc.args.packages)),
					WithApplier(a),
					WithImageConfigStore(imageConfigs()),
					WithClock(clk.Now),
				)

				handingOver := 0
				for ; !clk.now.After(start.Add(tc.args.until)); clk.now = clk.now.Add(tick) {
					if fn := tc.args.at[clk.now.Sub(start)]; fn != nil {
						fn(t, server, a)
					}
					m := mode(t, server)
					if since := clk.now.Sub(start); since < tc.args.down[0] || since >= tc.args.down[1] {
						_ = reconcileAll(t, r, c)
					}
					rt.step(t, server, clk.now)
					handingOver = max(handingOver, rt.handingOver(t, server, clk.now, m))
				}

				if diff := cmp.Diff(tc.want.world, observe(t, server, rt), cmpopts.EquateEmpty()); diff != "" {
					t.Errorf("\n%s\nReconcile(...) until %s: -want world, +got world:\n%s", tc.reason, tc.args.until, diff)
				}
				if diff := cmp.Diff(tc.want.handingOver, handingOver); diff != "" {
					t.Errorf("\n%s\nReconcile(...) until %s: -want most runtimes handed over at once, +got:\n%s", tc.reason, tc.args.until, diff)
				}
			})
		}
	}
}

// providerA3 is a third version of provider a.
var providerA3 = locked(plan.KindProvider, "provider-a", "3", v1alpha1.InstalledByUser)

// crdObject returns a CRD as the API server stores it, which records the
// versions it stores objects at.
func crdObject(u *unstructured.Unstructured, stored ...string) *extv1.CustomResourceDefinition {
	out := &extv1.CustomResourceDefinition{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, out); err != nil {
		panic(err)
	}
	if len(stored) == 0 {
		stored = []string{out.Spec.Versions[0].Name}
	}
	out.Status.StoredVersions = stored
	out.SetUID(types.UID(out.GetName()))
	return out
}

func compositionObject(u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetUID(types.UID(u.GetName()))
	return u
}

// mode returns whether a LockRevision activates or rolls forward, or an empty
// reason if none does.
func mode(t *testing.T, c client.Client) xpv2.ConditionReason {
	t.Helper()
	l := &v1alpha1.LockRevisionList{}
	if err := c.List(context.Background(), l); err != nil {
		t.Fatalf("cannot list LockRevisions: %v", err)
	}
	for _, lr := range l.Items {
		if r := lr.GetCondition(v1alpha1.TypeActive).Reason; r == v1alpha1.ReasonActivating || r == v1alpha1.ReasonRollingForward {
			return r
		}
	}
	return ""
}

// handingOver returns how many packages are handing their runtimes over after
// a reconcile of a LockRevision that was activating or rolling forward, as
// the runtimes stand-in sees them. A package is handing over unless it runs
// exactly one runtime, of the revision it should run, and while activating
// that runtime is ready. Aborting restores every runtime at once, so we don't
// count while a LockRevision aborts.
func (rt *runtimes) handingOver(t *testing.T, c client.Client, now time.Time, reason xpv2.ConditionReason) int {
	t.Helper()
	if reason == "" {
		return 0
	}

	pkgs := map[string]bool{}
	running := map[string][]string{}
	active := map[string][]v1.PackageRevision{}
	for _, rev := range revisions(t, c) {
		if _, ok := rev.(v1.PackageRevisionWithRuntime); !ok {
			continue
		}
		p := rev.GetLabels()[v1.LabelParentPackage]
		pkgs[p] = true
		if rt.running[rev.GetName()] {
			running[p] = append(running[p], rev.GetName())
		}
		if rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			active[p] = append(active[p], rev)
		}
	}
	n := 0
	for p := range pkgs {
		settled := len(active[p]) == 1 && len(running[p]) == 1 && running[p][0] == active[p][0].GetName() &&
			(reason == v1alpha1.ReasonRollingForward || Ready(active[p][0], now, readyFor, rt.external))
		if !settled {
			n++
		}
	}
	return n
}

// recreate deletes a locked package's revision and creates it again, inactive,
// as the package manager would.
func recreate(t *testing.T, c client.Client, p v1alpha1.LockedPackage) {
	t.Helper()
	old := revision(p, v1.PackageRevisionInactive)
	if err := c.Delete(context.Background(), old); err != nil {
		t.Fatalf("cannot delete revision %s: %v", p.Revision, err)
	}
	nu := revision(p, v1.PackageRevisionInactive)
	nu.SetUID(old.GetUID() + "-again")
	if err := c.Create(context.Background(), nu); err != nil {
		t.Fatalf("cannot create revision %s: %v", p.Revision, err)
	}
}
