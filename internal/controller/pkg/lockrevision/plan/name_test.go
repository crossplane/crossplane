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

package plan

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestRevisionName(t *testing.T) {
	type revision struct {
		pkg      string
		settings v1alpha1.PackageSettings
	}
	type args struct {
		a, b revision
	}
	type want struct {
		same bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"SameSettings": {
			reason: "A package at the same digest with the same settings has the same revision.",
			args:   args{a: revision{"provider-nop", runtimeDefaults}, b: revision{"provider-nop", runtimeDefaults}},
			want:   want{same: true},
		},
		"PullSecretOrder": {
			reason: "The order of pull secrets doesn't matter.",
			args: args{
				a: revision{"provider-nop", v1alpha1.PackageSettings{PackagePullSecrets: []string{"a", "b"}}},
				b: revision{"provider-nop", v1alpha1.PackageSettings{PackagePullSecrets: []string{"b", "a"}}},
			},
			want: want{same: true},
		},
		"RuntimeConfig": {
			reason: "A different runtime config is a different revision.",
			args:   args{a: revision{"provider-nop", runtimeDefaults}, b: revision{"provider-nop", v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "custom"}}},
			want:   want{same: false},
		},
		"CommonLabels": {
			reason: "Different common labels are a different revision.",
			args:   args{a: revision{"provider-nop", runtimeDefaults}, b: revision{"provider-nop", v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", CommonLabels: map[string]string{"a": "b"}}}},
			want:   want{same: false},
		},
		"PullPolicy": {
			reason: "A different pull policy is a different revision.",
			args:   args{a: revision{"provider-nop", runtimeDefaults}, b: revision{"provider-nop", v1alpha1.PackageSettings{PackagePullPolicy: "Always", RuntimeConfigName: "default"}}},
			want:   want{same: false},
		},
		"LongNamesSharingAPrefix": {
			reason: "Revision names truncate the package name. Two packages whose long names share the truncated prefix don't share a revision.",
			args: args{
				a: revision{"function-with-a-name-long-enough-to-be-truncated-by-friendly-id-a", runtimeDefaults},
				b: revision{"function-with-a-name-long-enough-to-be-truncated-by-friendly-id-b", runtimeDefaults},
			},
			want: want{same: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			same := RevisionName(tc.args.a.pkg, dNop040, tc.args.a.settings) == RevisionName(tc.args.b.pkg, dNop040, tc.args.b.settings)
			if diff := cmp.Diff(tc.want.same, same); diff != "" {
				t.Errorf("\n%s\nRevisionName(...) equal: -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestParseRef(t *testing.T) {
	type want struct {
		source  string
		version string
		err     error
	}

	cases := map[string]struct {
		reason string
		ref    string
		want   want
	}{
		"Tag": {
			reason: "A tag is the version.",
			ref:    nop + ":v0.4.0",
			want:   want{source: nop, version: "v0.4.0"},
		},
		"Digest": {
			reason: "A digest is the version when there's no tag.",
			ref:    nop + "@" + dNop040,
			want:   want{source: nop, version: dNop040},
		},
		"TagAndDigest": {
			reason: "A reference with a tag and a digest uses its tag as its version.",
			ref:    nop + ":v0.4.0@" + dNop040,
			want:   want{source: nop, version: "v0.4.0"},
		},
		"Invalid": {
			reason: "An unparseable reference is an error.",
			ref:    "not a reference",
			want:   want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src, ver, err := ParseRef(tc.ref)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nParseRef(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.source, src); diff != "" {
				t.Errorf("\n%s\nParseRef(...): -want source, +got source:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.version, ver); diff != "" {
				t.Errorf("\n%s\nParseRef(...): -want version, +got version:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDerivedName(t *testing.T) {
	cases := map[string]struct {
		reason string
		source string
		want   string
	}{
		"IgnoresRegistry": {
			reason: "The derived name is the repository path without its registry.",
			source: "xpkg.crossplane.io/crossplane-contrib/provider-family-aws",
			want:   "crossplane-contrib-provider-family-aws",
		},
		"OtherRegistry": {
			reason: "The same repository on another registry derives the same name.",
			source: "xpkg.upbound.io/crossplane-contrib/provider-family-aws",
			want:   "crossplane-contrib-provider-family-aws",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if diff := cmp.Diff(tc.want, DerivedName(tc.source)); diff != "" {
				t.Errorf("\n%s\nDerivedName(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
