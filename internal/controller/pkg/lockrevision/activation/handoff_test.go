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
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/apply"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// capable returns a revision with the supplied capabilities.
func capable(r *v1.ProviderRevision, caps ...string) *v1.ProviderRevision {
	r.Status.Capabilities = caps
	return r
}

// configuredBy returns a revision whose runtime the named
// DeploymentRuntimeConfig configures.
func configuredBy(r *v1.ProviderRevision, drc string) *v1.ProviderRevision {
	r.Spec.RuntimeConfigReference = &v1.RuntimeConfigReference{Name: drc}
	return r
}

func resolved(r *v1.ProviderRevision) *v1.ProviderRevision {
	r.Status.ResolvedPackage = "xpkg.example.io/org/provider-a@sha256:abc"
	return r
}

func runtimeConfig(name string, deployment *string) *v1beta1.DeploymentRuntimeConfig {
	return &v1beta1.DeploymentRuntimeConfig{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1beta1.DeploymentRuntimeConfigSpec{
			DeploymentTemplate: &v1beta1.DeploymentTemplate{Metadata: &v1beta1.ObjectMeta{Name: deployment}},
		},
	}
}

func TestHandOff(t *testing.T) {
	safe := pkgmetav1.ProviderCapabilitySafeHandoff

	type args struct {
		objects []client.Object
		changes []*change
	}
	type want struct {
		done      bool
		msg       string
		err       error
		desired   map[string]v1.PackageRevisionDesiredState
		selectors map[string]map[string]string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"ConfigurationsHaveNoRuntime": {
			reason: "A configuration has no runtime to hand over.",
			args: args{
				objects: []client.Object{
					configurationRevision("config-c-1", v1.PackageRevisionActive, validated()),
					configurationRevision("config-c-2", v1.PackageRevisionInactive, validated()),
				},
				changes: []*change{{key: plan.KeyOf(configC2), from: new(configC1), fromRev: configurationRevision("config-c-1", v1.PackageRevisionActive), to: configC2}},
			},
			want: want{
				done:    true,
				desired: map[string]v1.PackageRevisionDesiredState{"config-c-1": v1.PackageRevisionActive, "config-c-2": v1.PackageRevisionInactive},
			},
		},
		"Ready": {
			reason: "A runtime that has been healthy for long enough has handed over.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-readyFor))),
					service("provider-a", selecting("provider-a-2")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				done:      true,
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"NotHealthyForLongEnough": {
			reason: "A runtime isn't ready until it has been healthy for long enough.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-readyFor+time.Second))),
					service("provider-a", selecting("provider-a-2")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to be ready: ",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"NotValidated": {
			reason: "We can't tell how to hand over to a revision whose package the revision controller hasn't read, because we don't know its capabilities.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to be validated",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionInactive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"UnsafeStopsOldRuntimeFirst": {
			reason: "Two providers without SafeHandoff could fight if both wrote at once, so the old runtime stops before the new one starts.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "stopping provider-a-1",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"UnsafeWaitsForOldRuntimeToStop": {
			reason: "The new runtime doesn't start until the old one has stopped.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-1 to stop",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"UnsafeStartsNewRuntimeOnceOldStops": {
			reason: "Once the old runtime stops, the new one starts, and the provider's Service points at it.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to be ready: The revision is inactive, and its runtime has stopped",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"SafeStartsNewRuntimeBesideOld": {
			reason: "When both revisions have SafeHandoff, the new runtime starts beside the old one, which keeps serving.",
			args: args{
				objects: []client.Object{
					capable(providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))), safe),
					capable(providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()), safe),
					runtimeConfig("default", nil),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "starting provider-a-2",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"SafeWaitsForNewRuntimeToStart": {
			reason: "The old runtime keeps serving until the new one has started.",
			args: args{
				objects: []client.Object{
					capable(providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))), safe),
					capable(providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeUnhealthy("pulling image")), safe),
					runtimeConfig("default", nil),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to start",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionActive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"SafeStopsOldRuntimeOnceNewStarts": {
			reason: "Once the new runtime has started and waits to take over, the old one stops, and the provider's Service points at the new one.",
			args: args{
				objects: []client.Object{
					capable(providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))), safe),
					capable(providerRevision("provider-a-2", v1.PackageRevisionActive, validated(), runtimeStandby()), safe),
					runtimeConfig("default", nil),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to be ready",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"SafeWithFixedDeploymentNameIsUnsafe": {
			reason: "Two runtimes can't run side by side if a DeploymentRuntimeConfig fixes their Deployment's name, so the old one stops first even with SafeHandoff.",
			args: args{
				objects: []client.Object{
					capable(providerRevision("provider-a-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))), safe),
					configuredBy(capable(providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()), safe), "fixed"),
					runtimeConfig("fixed", new("provider-a")),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				msg:       "stopping provider-a-1",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-1": v1.PackageRevisionInactive, "provider-a-2": v1.PackageRevisionInactive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
		"FunctionStartsBesideOld": {
			reason: "A function's new runtime starts beside the old one, which keeps serving until the LockRevision commits.",
			args: args{
				objects: []client.Object{
					functionRevision("function-f-1", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					functionRevision("function-f-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
				changes: []*change{{key: plan.KeyOf(functionF2), from: new(functionF1), fromRev: functionRevision("function-f-1", v1.PackageRevisionActive), to: functionF2}},
			},
			want: want{
				msg:     "waiting for function-f-2 to be ready: The revision is inactive, and its runtime has stopped",
				desired: map[string]v1.PackageRevisionDesiredState{"function-f-1": v1.PackageRevisionActive, "function-f-2": v1.PackageRevisionActive},
			},
		},
		"NewProvider": {
			reason: "A new provider has nothing to stop first, so its runtime starts and its Service points at it.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					service("provider-a", selecting("provider-a-0")),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), to: providerA2}},
			},
			want: want{
				msg:       "waiting for provider-a-2 to be ready: The revision is inactive, and its runtime has stopped",
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"LimitsHandOffsAtOnce": {
			reason: "Only a few runtimes hand over at once. Runtimes that are already ready don't count.",
			args: args{
				objects: []client.Object{
					functionRevision("function-0-2", v1.PackageRevisionActive, validated(), runtimeHealthy(t0.Add(-time.Hour))),
					functionRevision("function-1-2", v1.PackageRevisionInactive, validated()),
					functionRevision("function-2-2", v1.PackageRevisionInactive, validated()),
					functionRevision("function-3-2", v1.PackageRevisionInactive, validated()),
					functionRevision("function-4-2", v1.PackageRevisionInactive, validated()),
					functionRevision("function-5-2", v1.PackageRevisionInactive, validated()),
					functionRevision("function-6-2", v1.PackageRevisionInactive, validated()),
				},
				changes: []*change{
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-0"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-0", Revision: "function-0-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-1"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-1", Revision: "function-1-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-2"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-2", Revision: "function-2-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-3"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-3", Revision: "function-3-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-4"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-4", Revision: "function-4-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-5"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-5", Revision: "function-5-2"}},
					{key: plan.Key{Kind: plan.KindFunction, Name: "function-6"}, to: v1alpha1.LockedPackage{Kind: plan.KindFunction, Name: "function-6", Revision: "function-6-2"}},
				},
			},
			want: want{
				msg: "waiting for function-1-2 to be ready: ; " +
					"waiting for function-2-2 to be ready: ; " +
					"waiting for function-3-2 to be ready: ; " +
					"waiting for function-4-2 to be ready: ; " +
					"waiting for function-5-2 to be ready: ; " +
					"Function function-6 waits to hand over",
				desired: map[string]v1.PackageRevisionDesiredState{
					"function-0-2": v1.PackageRevisionActive,
					"function-1-2": v1.PackageRevisionActive,
					"function-2-2": v1.PackageRevisionActive,
					"function-3-2": v1.PackageRevisionActive,
					"function-4-2": v1.PackageRevisionActive,
					"function-5-2": v1.PackageRevisionActive,
					"function-6-2": v1.PackageRevisionInactive,
				},
			},
		},
		"GetNewRevisionError": {
			reason: "We should return an error if we can't get a new revision.",
			args: args{
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				err: errors.Wrap(errors.New(`providerrevisions.pkg.crossplane.io "provider-a-2" not found`), "cannot get Provider revision provider-a-2"),
			},
		},
		"GetOldRevisionError": {
			reason: "We should return an error if we can't get an old revision.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), from: new(providerA1), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), to: providerA2}},
			},
			want: want{
				err:     errors.Wrap(errors.New(`providerrevisions.pkg.crossplane.io "provider-a-1" not found`), "cannot get Provider revision provider-a-1"),
				desired: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionInactive},
			},
		},
		"NoServiceYet": {
			reason: "We should return an error if a provider's Service doesn't exist yet, having started its runtime.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionInactive, validated(), runtimeStopped()),
					provider("provider-a"),
					runtimeConfig("default", nil),
				},
				changes: []*change{{key: plan.KeyOf(providerA2), to: providerA2}},
			},
			want: want{
				err:     errors.Wrap(kerrors.NewNotFound(corev1.Resource("services"), "provider-a"), "cannot find the Service of provider-a"),
				desired: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionActive},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, nil, apply.New(c, ns), nil)
			done, msg, err := r.handOff(context.Background(), &activation{changes: tc.args.changes})

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.handOff(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.done, done); diff != "" {
				t.Errorf("\n%s\nr.handOff(...): -want done, +got done:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.msg, msg); diff != "" {
				t.Errorf("\n%s\nr.handOff(...): -want message, +got message:\n%s", tc.reason, diff)
			}
			w := observe(t, server)
			if diff := cmp.Diff(tc.want.desired, w.DesiredStates, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.handOff(...): -want desired states, +got desired states:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.selectors, w.Selectors, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.handOff(...): -want Service selectors, +got Service selectors:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestHandOverAll(t *testing.T) {
	type args struct {
		objects []client.Object
		changes []*change
	}
	type want struct {
		err       error
		desired   map[string]v1.PackageRevisionDesiredState
		selectors map[string]map[string]string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"HandsOverEveryRuntime": {
			reason: "A LockRevision that rolls forward starts every new runtime at once without waiting. Old providers stop, old functions keep serving, and configurations have no runtime.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-1", v1.PackageRevisionActive),
					providerRevision("provider-a-2", v1.PackageRevisionInactive),
					functionRevision("function-f-1", v1.PackageRevisionActive),
					functionRevision("function-f-2", v1.PackageRevisionInactive),
					configurationRevision("config-c-1", v1.PackageRevisionActive),
					configurationRevision("config-c-2", v1.PackageRevisionInactive),
					service("provider-a", selecting("provider-a-1")),
				},
				changes: []*change{
					{key: plan.KeyOf(configC2), fromRev: configurationRevision("config-c-1", v1.PackageRevisionActive), toRev: configurationRevision("config-c-2", v1.PackageRevisionInactive)},
					{key: plan.KeyOf(functionF2), fromRev: functionRevision("function-f-1", v1.PackageRevisionActive), toRev: functionRevision("function-f-2", v1.PackageRevisionInactive)},
					{key: plan.KeyOf(providerA2), fromRev: providerRevision("provider-a-1", v1.PackageRevisionActive), toRev: providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				},
			},
			want: want{
				desired: map[string]v1.PackageRevisionDesiredState{
					"provider-a-1": v1.PackageRevisionInactive,
					"provider-a-2": v1.PackageRevisionActive,
					"function-f-1": v1.PackageRevisionActive,
					"function-f-2": v1.PackageRevisionActive,
					"config-c-1":   v1.PackageRevisionActive,
					"config-c-2":   v1.PackageRevisionInactive,
				},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"NewProvider": {
			reason: "A new provider has no old runtime to stop.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionInactive),
					service("provider-a", selecting("provider-a-0")),
				},
				changes: []*change{
					{key: plan.KeyOf(providerA2), toRev: providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				},
			},
			want: want{
				desired:   map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionActive},
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")},
			},
		},
		"NoService": {
			reason: "We should return an error if we can't point a provider's Service at its new runtime.",
			args: args{
				objects: []client.Object{
					providerRevision("provider-a-2", v1.PackageRevisionInactive),
					provider("provider-a"),
					runtimeConfig("default", nil),
				},
				changes: []*change{
					{key: plan.KeyOf(providerA2), toRev: providerRevision("provider-a-2", v1.PackageRevisionInactive)},
				},
			},
			want: want{
				err:     errors.Wrap(kerrors.NewNotFound(corev1.Resource("services"), "provider-a"), "cannot find the Service of provider-a"),
				desired: map[string]v1.PackageRevisionDesiredState{"provider-a-2": v1.PackageRevisionActive},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, nil, apply.New(c, ns), nil)
			err := r.handOverAll(context.Background(), &activation{changes: tc.args.changes})

			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.handOverAll(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			w := observe(t, server)
			if diff := cmp.Diff(tc.want.desired, w.DesiredStates, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.handOverAll(...): -want desired states, +got desired states:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.selectors, w.Selectors, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.handOverAll(...): -want Service selectors, +got Service selectors:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestReady(t *testing.T) {
	cases := map[string]struct {
		reason string
		rev    v1.PackageRevision
		want   bool
	}{
		"Inactive": {
			reason: "An inactive revision's runtime isn't ready, whatever it last reported.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionInactive, runtimeHealthy(t0.Add(-time.Hour))),
		},
		"Unhealthy": {
			reason: "An unhealthy runtime isn't ready.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeUnhealthy("crashloop")),
		},
		"Standby": {
			reason: "A runtime that has started but waits to take over isn't ready.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeStandby()),
		},
		"StaleGeneration": {
			reason: "A runtime's health only counts if it's about the revision's current generation.",
			rev: func() v1.PackageRevision {
				r := providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeHealthy(t0.Add(-time.Hour)))
				r.SetGeneration(2)
				return r
			}(),
		},
		"NotHealthyForLongEnough": {
			reason: "A runtime that hasn't been healthy for long enough isn't ready.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeHealthy(t0.Add(-readyFor+time.Second))),
		},
		"HealthyForExactlyLongEnough": {
			reason: "A runtime that has been healthy for exactly long enough is ready.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeHealthy(t0.Add(-readyFor))),
			want:   true,
		},
		"HealthyForLongEnough": {
			reason: "A runtime that has been healthy for long enough is ready.",
			rev:    functionRevision("function-f-2", v1.PackageRevisionActive, runtimeHealthy(t0.Add(-time.Hour))),
			want:   true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newReconciler(nil, nil, nil, nil)
			got := r.ready(tc.rev)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nr.ready(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestStarted(t *testing.T) {
	cases := map[string]struct {
		reason string
		rev    v1.PackageRevision
		want   bool
	}{
		"Healthy": {
			reason: "A healthy runtime has started.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeHealthy(t0)),
			want:   true,
		},
		"Standby": {
			reason: "A runtime that waits to take over has started.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeStandby()),
			want:   true,
		},
		"Unhealthy": {
			reason: "An unhealthy runtime hasn't started.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeUnhealthy("pulling image")),
		},
		"Unknown": {
			reason: "A runtime that hasn't reported hasn't started.",
			rev:    providerRevision("provider-a-2", v1.PackageRevisionActive),
		},
		"StaleGeneration": {
			reason: "A runtime's report only counts if it's about the revision's current generation.",
			rev: func() v1.PackageRevision {
				r := providerRevision("provider-a-2", v1.PackageRevisionActive, runtimeStandby())
				r.SetGeneration(2)
				return r
			}(),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := started(tc.rev)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nstarted(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestStopped(t *testing.T) {
	cases := map[string]struct {
		reason string
		rev    v1.PackageRevision
		want   bool
	}{
		"Stopped": {
			reason: "A runtime that reports it stopped has stopped.",
			rev:    providerRevision("provider-a-1", v1.PackageRevisionInactive, runtimeStopped()),
			want:   true,
		},
		"Running": {
			reason: "A healthy runtime hasn't stopped.",
			rev:    providerRevision("provider-a-1", v1.PackageRevisionInactive, runtimeHealthy(t0)),
		},
		"Unhealthy": {
			reason: "An unhealthy runtime may still be running.",
			rev:    providerRevision("provider-a-1", v1.PackageRevisionInactive, runtimeUnhealthy("crashloop")),
		},
		"StaleGeneration": {
			reason: "A runtime that stopped at an earlier generation may have started again since.",
			rev: func() v1.PackageRevision {
				r := providerRevision("provider-a-1", v1.PackageRevisionInactive, runtimeStopped())
				r.SetGeneration(2)
				return r
			}(),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := stopped(tc.rev)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nstopped(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSafeHandoff(t *testing.T) {
	safe := pkgmetav1.ProviderCapabilitySafeHandoff

	type args struct {
		objects  []client.Object
		config   xpkg.ConfigStore
		from, to v1.PackageRevision
	}

	cases := map[string]struct {
		reason string
		args   args
		want   bool
	}{
		"BothCapable": {
			reason: "Runtimes can run side by side when both revisions have SafeHandoff.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil)},
				from:    capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe),
				to:      capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe),
			},
			want: true,
		},
		"FuzzyCapability": {
			reason: "Capabilities match ignoring case and punctuation.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil)},
				from:    capable(providerRevision("provider-a-1", v1.PackageRevisionActive), "SafeHandoff"),
				to:      capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), "safe_handoff"),
			},
			want: true,
		},
		"OldNotCapable": {
			reason: "Both revisions must have SafeHandoff.",
			args: args{
				from: capable(providerRevision("provider-a-1", v1.PackageRevisionActive), "safe-start"),
				to:   capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe),
			},
		},
		"NewNotCapable": {
			reason: "Both revisions must have SafeHandoff.",
			args: args{
				from: capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe),
				to:   providerRevision("provider-a-2", v1.PackageRevisionInactive),
			},
		},
		"RuntimeConfigWithoutDeploymentName": {
			reason: "A DeploymentRuntimeConfig that doesn't fix the Deployment's name lets runtimes run side by side.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil)},
				from:    configuredBy(capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe), "default"),
				to:      configuredBy(capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe), "default"),
			},
			want: true,
		},
		"RuntimeConfigFixesDeploymentName": {
			reason: "A Deployment's selector is immutable, so two runtimes can't share a fixed Deployment name.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil), runtimeConfig("fixed", new("provider-a"))},
				from:    configuredBy(capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe), "fixed"),
				to:      configuredBy(capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe), "default"),
			},
		},
		"DefaultRuntimeConfigFixesDeploymentName": {
			reason: "A revision that names no DeploymentRuntimeConfig uses the default one, which may fix the Deployment's name.",
			args: args{
				objects: []client.Object{runtimeConfig("default", new("provider-a"))},
				from:    capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe),
				to:      capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe),
			},
		},
		"ImageConfigRuntimeConfigFixesDeploymentName": {
			reason: "An ImageConfig may select a DeploymentRuntimeConfig that fixes the Deployment's name, overriding the one the revision names.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil), runtimeConfig("fixed", new("provider-a"))},
				config:  &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "fixed"}}, nil)},
				from:    resolved(capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe)),
				to:      resolved(capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe)),
			},
		},
		"ImageConfigError": {
			reason: "We can't tell whether runtimes can run side by side if we can't look up their ImageConfig.",
			args: args{
				objects: []client.Object{runtimeConfig("default", nil)},
				config:  &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)},
				from:    resolved(capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe)),
				to:      resolved(capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe)),
			},
		},
		"RuntimeConfigMissing": {
			reason: "We can't tell whether runtimes can run side by side if we can't read their DeploymentRuntimeConfig.",
			args: args{
				from: configuredBy(capable(providerRevision("provider-a-1", v1.PackageRevisionActive), safe), "default"),
				to:   capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe),
			},
		},
		"NoRuntime": {
			reason: "Only revisions with a runtime can hand off safely, whatever capabilities they declare.",
			args: args{
				from: func() v1.PackageRevision {
					r := configurationRevision("config-c-1", v1.PackageRevisionActive)
					r.Status.Capabilities = []string{safe}
					return r
				}(),
				to: capable(providerRevision("provider-a-2", v1.PackageRevisionInactive), safe),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, c := newClient(interceptor.Funcs{}, tc.args.objects...)
			r := newReconciler(c, nil, nil, nil)
			if tc.args.config != nil {
				r.config = tc.args.config
			}
			got := r.safeHandoff(context.Background(), tc.args.from, tc.args.to)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nr.safeHandoff(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestSelectRevision(t *testing.T) {
	type args struct {
		objects []client.Object
		fns     interceptor.Funcs
		pkg     string
		rev     string
	}
	type want struct {
		err       error
		selectors map[string]map[string]string
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"PointsAtRevision": {
			reason: "We should point a provider's Service at the supplied revision.",
			args: args{
				objects: []client.Object{service("provider-a", selecting("provider-a-1"))},
				pkg:     "provider-a",
				rev:     "provider-a-2",
			},
			want: want{selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")}},
		},
		"CustomNamedService": {
			reason: "We should point a Service the provider controls at the supplied revision, whatever its runtime config names it.",
			args: args{
				objects: []client.Object{namedService("webhooks", "provider-a", selecting("provider-a-1"))},
				pkg:     "provider-a",
				rev:     "provider-a-2",
			},
			want: want{selectors: map[string]map[string]string{"webhooks": selecting("provider-a-2")}},
		},
		"OtherProvidersService": {
			reason: "We shouldn't touch a Service another provider controls, even if it's named after this one.",
			args: args{
				objects: []client.Object{namedService("provider-a", "provider-b", selecting("provider-b-1"))},
				pkg:     "provider-a",
				rev:     "provider-a-2",
			},
			want: want{
				err:       errors.Wrap(kerrors.NewNotFound(corev1.Resource("services"), "provider-a"), "cannot find the Service of provider-a"),
				selectors: map[string]map[string]string{"provider-a": selecting("provider-b-1")},
			},
		},
		"SelectsOnlyRevision": {
			reason: "The Service should select only the revision's pods.",
			args: args{
				objects: []client.Object{service("provider-a", map[string]string{v1.LabelRevision: "provider-a-2", "app": "provider-a"})},
				pkg:     "provider-a",
				rev:     "provider-a-2",
			},
			want: want{selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")}},
		},
		"AlreadySelected": {
			reason: "We shouldn't patch a Service that already selects only the revision.",
			args: args{
				objects: []client.Object{service("provider-a", selecting("provider-a-2"))},
				fns: interceptor.Funcs{Patch: func(_ context.Context, _ client.WithWatch, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
					return errBoom
				}},
				pkg: "provider-a",
				rev: "provider-a-2",
			},
			want: want{selectors: map[string]map[string]string{"provider-a": selecting("provider-a-2")}},
		},
		"NoService": {
			reason: "We should return a not found error if the runtime controller hasn't created the Service yet.",
			args: args{
				objects: []client.Object{provider("provider-a")},
				pkg:     "provider-a",
				rev:     "provider-a-2",
			},
			want: want{err: errors.Wrap(kerrors.NewNotFound(corev1.Resource("services"), "provider-a"), "cannot find the Service of provider-a")},
		},
		"PatchError": {
			reason: "We should return an error if we can't point the Service at the revision.",
			args: args{
				objects: []client.Object{service("provider-a", selecting("provider-a-1"))},
				fns: interceptor.Funcs{Patch: func(_ context.Context, _ client.WithWatch, _ client.Object, _ client.Patch, _ ...client.PatchOption) error {
					return errBoom
				}},
				pkg: "provider-a",
				rev: "provider-a-2",
			},
			want: want{
				err:       errors.Wrap(errBoom, "cannot point Service provider-a of provider-a at provider-a-2"),
				selectors: map[string]map[string]string{"provider-a": selecting("provider-a-1")},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server, c := newClient(tc.args.fns, tc.args.objects...)
			r := newReconciler(c, nil, apply.New(c, ns), nil)
			err := r.selectRevision(context.Background(), tc.args.pkg, tc.args.rev)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.selectRevision(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.selectors, observe(t, server).Selectors, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.selectRevision(...): -want Service selectors, +got Service selectors:\n%s", tc.reason, diff)
			}
		})
	}
}
