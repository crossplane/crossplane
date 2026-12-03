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
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// atGeneration returns a revision at the supplied generation.
func atGeneration(r v1.PackageRevision, gen int64) v1.PackageRevision {
	r.SetGeneration(gen)
	return r
}

func TestRuntimeStates(t *testing.T) {
	type want struct {
		ready   bool
		started bool
		stopped bool
	}

	cases := map[string]struct {
		reason   string
		rev      v1.PackageRevision
		external bool
		want     want
	}{
		"HealthyLongEnough": {
			reason: "A runtime that has been healthy for long enough is ready.",
			rev:    revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-readyFor))),
			want:   want{ready: true, started: true},
		},
		"HealthyNotLongEnough": {
			reason: "A runtime that just became healthy has started, but isn't ready.",
			rev:    revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-time.Second))),
			want:   want{started: true},
		},
		"Inactive": {
			reason: "An inactive revision's runtime isn't ready, whatever its condition says.",
			rev:    revision(providerA2, v1.PackageRevisionInactive, healthy(t0.Add(-readyFor))),
			want:   want{started: true},
		},
		"Standby": {
			reason: "A runtime on standby has started, and waits to take over.",
			rev:    revision(providerA2, v1.PackageRevisionActive, v1.RuntimeStandby().WithObservedGeneration(1)),
			want:   want{started: true},
		},
		"Stopped": {
			reason: "A runtime the runtime controller says has stopped has stopped.",
			rev:    revision(providerA2, v1.PackageRevisionInactive, stopped()),
			want:   want{stopped: true},
		},
		"StaleGeneration": {
			reason: "A condition about an earlier generation of the revision says nothing about its runtime now.",
			rev:    atGeneration(revision(providerA2, v1.PackageRevisionActive, healthy(t0.Add(-readyFor))), 2),
			want:   want{},
		},
		"StaleStopped": {
			reason: "A runtime that stopped at an earlier generation of the revision may have started again.",
			rev:    atGeneration(revision(providerA2, v1.PackageRevisionInactive, stopped()), 2),
			want:   want{},
		},
		"External": {
			reason: "An external controller doesn't say which generation its condition is about, nor that a runtime stopped, so we take its word.",
			rev: atGeneration(revision(providerA2, v1.PackageRevisionActive, func() xpv2.Condition {
				c := v1.RuntimeHealthy()
				c.LastTransitionTime = metav1.NewTime(t0.Add(-readyFor))
				return c
			}()), 2),
			external: true,
			want:     want{ready: true, started: true, stopped: true},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := want{
				ready:   Ready(tc.rev, t0, readyFor, tc.external),
				started: Started(tc.rev, tc.external),
				stopped: Stopped(tc.rev, tc.external),
			}
			if diff := cmp.Diff(tc.want, got, cmp.AllowUnexported(want{})); diff != "" {
				t.Errorf("\n%s\nReady, Started, Stopped(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSafeHandoff(t *testing.T) {
	capable := func(r v1.PackageRevision, drc string) v1.PackageRevision {
		r.GetPackageRevisionStatus().Capabilities = []string{pkgmetav1.ProviderCapabilitySafeHandoff}
		r.(v1.PackageRevisionWithRuntime).GetPackageRevisionRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: drc}
		return r
	}
	drc := func(name string, deployment *string) *v1beta1.DeploymentRuntimeConfig {
		return &v1beta1.DeploymentRuntimeConfig{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec:       v1beta1.DeploymentRuntimeConfigSpec{DeploymentTemplate: &v1beta1.DeploymentTemplate{Metadata: &v1beta1.ObjectMeta{Name: deployment}}},
		}
	}

	type args struct {
		objects  []client.Object
		from, to v1.PackageRevision
	}
	type want struct {
		safe bool
		err  error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"BothCapable": {
			reason: "Two revisions that can hand off safely, and whose Deployments are named for them, can run side by side.",
			args: args{
				objects: []client.Object{drc("default", nil)},
				from:    capable(revision(providerA1, v1.PackageRevisionActive), "default"),
				to:      capable(revision(providerA2, v1.PackageRevisionInactive), "default"),
			},
			want: want{safe: true},
		},
		"OneCapable": {
			reason: "Both revisions must be able to hand off safely.",
			args: args{
				from: revision(providerA1, v1.PackageRevisionActive),
				to:   capable(revision(providerA2, v1.PackageRevisionInactive), "default"),
			},
			want: want{safe: false},
		},
		"FixedDeploymentName": {
			reason: "A runtime config that names the Deployment means both revisions would share one Deployment, whose selector can't change.",
			args: args{
				objects: []client.Object{drc("default", nil), drc("fixed", new("provider-a"))},
				from:    capable(revision(providerA1, v1.PackageRevisionActive), "default"),
				to:      capable(revision(providerA2, v1.PackageRevisionInactive), "fixed"),
			},
			want: want{safe: false},
		},
		"MissingRuntimeConfig": {
			reason: "We should return an error rather than guess whether revisions whose runtime config doesn't exist can run side by side.",
			args: args{
				from: capable(revision(providerA1, v1.PackageRevisionActive), "default"),
				to:   capable(revision(providerA2, v1.PackageRevisionInactive), "default"),
			},
			want: want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := SafeHandoff(context.Background(), newServer(tc.args.objects...), imageConfigs(), tc.args.from, tc.args.to)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nSafeHandoff(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.safe, got); diff != "" {
				t.Errorf("\n%s\nSafeHandoff(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
