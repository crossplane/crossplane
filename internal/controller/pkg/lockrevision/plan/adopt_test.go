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
	"maps"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestAdopt(t *testing.T) {
	type args struct {
		running []Running
		reg     Registry
	}
	type want struct {
		pkgs    []v1alpha1.LockedPackage
		skipped []Key
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RootAndDependency": {
			reason: "A package with the derived name that another running package depends on was installed by the package manager. Each keeps the revision it runs, and pins the digest its tag resolves to.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Controls: true},
					{Kind: KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", Revision: "depends-on-provider-nop-0123456789ab", Controls: true},
				},
				reg: registry(),
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{
					APIVersion: APIVersion, Kind: KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-0123456789ab",
					Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(KindProvider), Constraints: "v0.2.1"}},
				},
				{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab"},
			}},
		},
		"DerivedNameNobodyDependsOn": {
			reason: "A package with the derived name that no running package depends on was installed by a user.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Controls: true},
				},
				reg: registry(),
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: APIVersion, Kind: KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab"},
			}},
		},
		"PinnedDigest": {
			reason: "A package that runs a pinned digest is fetched by that digest, not by its tag.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0@" + dNop040, Revision: "provider-nop-0123456789ab", Controls: true},
				},
				reg: without(registry(), nop+":v0.4.0"),
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab"},
			}},
		},
		"TwoCopies": {
			reason: "Of two running packages from the same repository, only the one whose revision controls its objects is adopted.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab"},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Controls: true},
				},
				reg: registry(),
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab"},
			}},
		},
		"RecordedDigest": {
			reason: "A package whose revision records a digest is fetched by that digest. Its tag may have moved.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab", Controls: true},
				},
				reg: registry(),
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab"},
			}},
		},
		"CannotFetch": {
			reason: "Adoption skips a running package the registry can't serve, and adopts the rest.",
			args: args{
				running: []Running{
					{Kind: KindProvider, Name: "unpullable", Ref: unpullable + ":v1.0.0", Revision: "unpullable-0123456789ab", Controls: true},
					{Kind: KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Controls: true},
				},
				reg: registry(),
			},
			want: want{
				pkgs: []v1alpha1.LockedPackage{
					{APIVersion: APIVersion, Kind: KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab"},
				},
				skipped: []Key{{Kind: KindProvider, Name: "unpullable"}},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, skipped := Adopt(tc.args.running, tc.args.reg)
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdopt(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.skipped, slices.SortedFunc(maps.Keys(skipped), compareKeys), cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdopt(...): skipped -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
