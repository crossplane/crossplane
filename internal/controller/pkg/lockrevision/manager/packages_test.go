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
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// withoutUID removes the UID the test package constructors set, for packages
// the package manager creates.
func withoutUID() pkgMod {
	return func(p v1.Package) { p.SetUID("") }
}

func TestEnsurePackage(t *testing.T) {
	type params struct {
		client test.MockClient
	}
	type args struct {
		existing v1.Package
		k        plan.Key
		ref      string
		from     v1.Package
	}
	type want struct {
		err    error
		writes []write
	}

	ccNopKey := plan.Key{Kind: plan.KindProvider, Name: ccNop}
	ref030, ref040 := nop+":v0.3.0", nop+":v0.4.0"
	platformKey := plan.Key{Kind: plan.KindConfiguration, Name: "platform"}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Create": {
			reason: "A package that doesn't exist is created, labelled as installed by the package manager, and annotated with its spec.package.",
			args:   args{k: ccNopKey, ref: ref030},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: provider(ccNop, ref030, installedByPM(ref030), withoutUID())},
			}},
		},
		"CreateInherits": {
			reason: "A configuration that replaces another inherits its settings.",
			args: args{
				k:   platformKey,
				ref: platform + ":v1.0.0",
				from: configuration("acme-platform", "xpkg.example.org/other/platform:v1.0.0", withPullSecrets("secret"), withRevisionHistoryLimit(3),
					func(p v1.Package) { p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"} }),
			},
			want: want{writes: []write{
				{Verb: "Create", Owner: FieldOwner, Object: configuration("platform", platform+":v1.0.0", installedByPM(platform+":v1.0.0"), withoutUID(),
					withPullSecrets("secret"), withRevisionHistoryLimit(3),
					func(p v1.Package) { p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"} })},
			}},
		},
		"UpToDate": {
			reason: "A package the package manager installed at the reference isn't changed.",
			args:   args{existing: provider(ccNop, ref030, installedByPM(ref030)), k: ccNopKey, ref: ref030},
		},
		"Upgrade": {
			reason: "A package the package manager installed at another reference is changed to the reference.",
			args:   args{existing: provider(ccNop, ref030, installedByPM(ref030)), k: ccNopKey, ref: ref040},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, ref040, installedByPM(ref040))},
			}},
		},
		"MissingAnnotation": {
			reason: "A package the package manager installed without recording its spec.package records it.",
			args: args{
				existing: provider(ccNop, ref030, withPkgLabels(map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)})),
				k:        ccNopKey,
				ref:      ref030,
			},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, ref030, installedByPM(ref030))},
			}},
		},
		"UserInstalled": {
			reason: "Planning never installs over a user's package.",
			args:   args{existing: provider(ccNop, ref030), k: ccNopKey, ref: ref040},
		},
		"AdoptSourcelessFunction": {
			reason: "A Function with no source, which a Composition created, is adopted.",
			args:   args{existing: function("function-dummy", ""), k: plan.Key{Kind: plan.KindFunction, Name: "function-dummy"}, ref: dummy + ":v0.4.0"},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: function("function-dummy", dummy+":v0.4.0", installedByPM(dummy+":v0.4.0"))},
			}},
		},
		"CreateError": {
			reason: "We should return an error if we can't create a package.",
			params: params{client: test.MockClient{MockCreate: test.NewMockCreateFn(errBoom)}},
			args:   args{k: ccNopKey, ref: ref030},
			want: want{
				err: errors.Wrapf(errBoom, "cannot create Provider %s", ccNop),
				writes: []write{
					{Verb: "Create", Owner: FieldOwner, Object: provider(ccNop, ref030, installedByPM(ref030), withoutUID())},
				},
			},
		},
		"PatchError": {
			reason: "We should return an error if we can't update a package.",
			params: params{client: test.MockClient{MockPatch: test.NewMockPatchFn(errBoom)}},
			args:   args{existing: provider(ccNop, ref030, installedByPM(ref030)), k: ccNopKey, ref: ref040},
			want: want{
				err: errors.Wrapf(errBoom, "cannot update Provider %s", ccNop),
				writes: []write{
					{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, ref040, installedByPM(ref040))},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.ensurePackage(context.Background(), tc.args.existing, tc.args.k, tc.args.ref, tc.args.from)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.ensurePackage(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.ensurePackage(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestInherit(t *testing.T) {
	type args struct {
		to   v1.Package
		from v1.Package
	}
	type want struct {
		to v1.Package
	}

	settings := func(p v1.Package) {
		withPullSecrets("secret")(p)
		withPullPolicy(corev1.PullAlways)(p)
		withRevisionHistoryLimit(3)(p)
		p.GetPackageSpec().IgnoreCrossplaneConstraints = new(true)
		p.GetPackageSpec().SkipDependencyResolution = new(true)
		p.GetPackageSpec().CommonLabels = map[string]string{"team": "a"}
		p.GetPackageSpec().CommonAnnotations = map[string]string{"note": "b"}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Provider": {
			reason: "A provider inherits every setting its revisions copy, its revision history limit, and its runtime config. Its spec.package is its own.",
			args: args{
				to:   provider(ccNop, nop+":v0.3.0"),
				from: provider("upbound-provider-nop", "xpkg.upbound.io/upbound/provider-nop:v0.3.0", settings, withRuntimeConfig("custom")),
			},
			want: want{to: provider(ccNop, nop+":v0.3.0", settings, withRuntimeConfig("custom"))},
		},
		"Configuration": {
			reason: "A configuration inherits every setting its revisions copy, and its revision history limit.",
			args: args{
				to:   configuration("platform", platform+":v1.0.0"),
				from: configuration("other-platform", "xpkg.example.org/other/platform:v1.0.0", settings),
			},
			want: want{to: configuration("platform", platform+":v1.0.0", settings)},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			inherit(tc.args.to, tc.args.from)
			if diff := cmp.Diff(tc.want.to, tc.args.to); diff != "" {
				t.Errorf("\n%s\ninherit(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRelease(t *testing.T) {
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

	ref030, ref040 := nop+":v0.3.0", nop+":v0.4.0"
	released := func() v1.Package {
		p := provider(ccNop, ref040)
		p.SetLabels(map[string]string{})
		p.SetAnnotations(map[string]string{})
		return p
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Edited": {
			reason: "A package the package manager installed, whose spec.package a user edited, becomes user-installed.",
			args:   args{s: &snapshot{packages: []v1.Package{provider(ccNop, ref040, installedByPM(ref030))}}},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: released()},
			}},
		},
		"EditedKeepsOtherMetadata": {
			reason: "Releasing a package removes only the package manager's label and annotation.",
			args: args{s: &snapshot{packages: []v1.Package{provider(ccNop, ref040, installedByPM(ref030),
				withPkgLabels(map[string]string{"team": "a"}), withPkgAnnotations(map[string]string{"note": "b"}))}}},
			want: want{writes: []write{
				{Verb: "Patch", Owner: FieldOwner, Object: provider(ccNop, ref040, withPkgLabels(map[string]string{"team": "a"}), withPkgAnnotations(map[string]string{"note": "b"}))},
			}},
		},
		"NotEdited": {
			reason: "A package the package manager installed, at the spec.package it installed, stays installed by it.",
			args:   args{s: &snapshot{packages: []v1.Package{provider(ccNop, ref030, installedByPM(ref030))}}},
		},
		"NoAnnotation": {
			reason: "A package the package manager installed without recording its spec.package can't have been edited.",
			args: args{s: &snapshot{packages: []v1.Package{provider(ccNop, ref040,
				withPkgLabels(map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)}))}}},
		},
		"UserInstalled": {
			reason: "A user's package is already user-installed.",
			args:   args{s: &snapshot{packages: []v1.Package{provider("provider-nop", ref040, withPkgAnnotations(map[string]string{AnnotationInstalledPackage: ref030}))}}},
		},
		"PatchError": {
			reason: "We should return an error if we can't release a package.",
			params: params{client: test.MockClient{MockPatch: test.NewMockPatchFn(errBoom)}},
			args:   args{s: &snapshot{packages: []v1.Package{provider(ccNop, ref040, installedByPM(ref030))}}},
			want: want{
				err:    errors.Wrapf(errBoom, "cannot make Provider %s user-installed", ccNop),
				writes: []write{{Verb: "Patch", Owner: FieldOwner, Object: released()}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &recorder{MockClient: tc.params.client}
			r := newReconciler(c, nil)

			err := r.release(context.Background(), tc.args.s)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.release(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.release(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}
