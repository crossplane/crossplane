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

package adoption

import (
	"context"
	"maps"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	kmeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

var errBoom = errors.New("boom")

// Repositories.
const (
	nop          = "xpkg.upbound.io/crossplane-contrib/provider-nop"
	dependsOnNop = "xpkg.crossplane.io/crossplane/e2e-depends-on-provider-nop"
	familyAWS    = "xpkg.crossplane.io/crossplane-contrib/provider-family-aws"
	upFamilyAWS  = "xpkg.upbound.io/upbound/provider-family-aws"
	upS3         = "xpkg.upbound.io/upbound/provider-aws-s3"
	unpullable   = "xpkg.example.org/acme/unpullable"
)

// Digests.
const (
	dNop021      = "sha256:2100000000000000000000000000000000000000000000000000000000000000"
	dNop031      = "sha256:3100000000000000000000000000000000000000000000000000000000000000"
	dNop040      = "sha256:4000000000000000000000000000000000000000000000000000000000000000"
	dDepNop021   = "sha256:d210000000000000000000000000000000000000000000000000000000000000"
	dFamily290   = "sha256:f290000000000000000000000000000000000000000000000000000000000000"
	dUpFamily290 = "sha256:e290000000000000000000000000000000000000000000000000000000000000"
	dUpS3290     = "sha256:5290000000000000000000000000000000000000000000000000000000000000"
)

var (
	runtimeDefaults = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default"}
	configDefaults  = v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent"}
	nopAPIs         = []string{"nopresources.nop.crossplane.io"}
	familyAPIs      = []string{"providerconfigs.aws.upbound.io"}
	s3APIs          = []string{"buckets.s3.aws.upbound.io"}
)

// A registry serves the contents of packages by reference. It doesn't serve
// any other.
type registry map[string]plan.Contents

func (r registry) Get(_ context.Context, ref string, _ ...string) (plan.Contents, error) {
	c, ok := r[ref]
	if !ok {
		return plan.Contents{}, errors.Wrapf(plan.ErrNotServed, "%s: 404 Not Found", ref)
	}
	return c, nil
}

func (r registry) Versions(_ context.Context, source string, _ ...string) ([]string, error) {
	var out []string
	for ref := range r {
		if src, v, err := plan.ParseRef(ref); err == nil && src == source && !plan.IsDigest(v) {
			out = append(out, v)
		}
	}
	return out, nil
}

func reg() registry {
	r := registry{}
	add := func(source, tag string, c plan.Contents) {
		r[plan.Ref(source, tag)] = c
		r[plan.Ref(source, c.Digest)] = c
	}
	add(nop, "v0.2.1", plan.Contents{Digest: dNop021, Kind: plan.KindProvider, APIs: nopAPIs})
	add(nop, "v0.3.1", plan.Contents{Digest: dNop031, Kind: plan.KindProvider, APIs: nopAPIs})
	add(nop, "v0.4.0", plan.Contents{Digest: dNop040, Kind: plan.KindProvider, APIs: nopAPIs})
	add(dependsOnNop, "v0.2.1", plan.Contents{Digest: dDepNop021, Kind: plan.KindConfiguration, Dependencies: []pkgmetav1.Dependency{{Provider: new(nop), Version: "v0.2.1"}}})
	add(familyAWS, "v2.9.0", plan.Contents{Digest: dFamily290, Kind: plan.KindProvider, APIs: familyAPIs})
	add(upFamilyAWS, "v2.9.0", plan.Contents{Digest: dUpFamily290, Kind: plan.KindProvider, APIs: familyAPIs})
	add(upS3, "v2.9.0", plan.Contents{Digest: dUpS3290, Kind: plan.KindProvider, APIs: s3APIs, Dependencies: []pkgmetav1.Dependency{{Provider: new(upFamilyAWS), Version: ">= 0.0.0"}}})
	return r
}

// A private registry serves a source only with a pull secret.
type private struct {
	registry
	source, secret string
}

func (p private) Get(ctx context.Context, ref string, secrets ...string) (plan.Contents, error) {
	if src, _, _ := plan.ParseRef(ref); src == p.source && !slices.Contains(secrets, p.secret) {
		return plan.Contents{}, errors.Errorf("%s: 403 Forbidden", ref)
	}
	return p.registry.Get(ctx, ref, secrets...)
}

// An outage fails every request for one source, as a registry outage would.
type outage struct {
	registry
	source string
}

func (o outage) Get(ctx context.Context, ref string, secrets ...string) (plan.Contents, error) {
	if src, _, _ := plan.ParseRef(ref); src == o.source {
		return plan.Contents{}, errors.Errorf("%s: 503 Service Unavailable", ref)
	}
	return o.registry.Get(ctx, ref, secrets...)
}

func TestLock(t *testing.T) {
	type args struct {
		running []Running

		// reg defaults to reg().
		reg plan.Registry
	}
	type want struct {
		pkgs    []v1alpha1.LockedPackage
		skipped []plan.Key
		err     error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RootAndDependency": {
			reason: "A package with the derived name that another running package depends on was installed by the package manager. Each keeps the revision it runs, with its settings, and pins the digest its tag resolves to. The dependency is linked to the package that satisfies it.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", Ref: dependsOnNop + ":v0.2.1", Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{
					APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults,
					Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(plan.KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
				},
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"DerivedNameNobodyDependsOn": {
			reason: "A package with the derived name that no running package depends on was installed by a user.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"RecordedDigest": {
			reason: "A package whose revision records a digest is fetched by that digest. Its tag may have moved.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop031, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"CopiesFromOneRepository": {
			reason: "Of two running packages from the same repository, only the one whose revision controls its objects is locked.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.2.1", Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults},
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
			}},
		},
		"CopiesFromTwoRepositories": {
			reason: "Of two running packages from different repositories that define the same APIs, only the one whose revision controls its objects is locked.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-0123456789ab", Settings: runtimeDefaults},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, APIs: familyAPIs},
			}},
		},
		"DependencyOnCopyMatchesByAPI": {
			reason: "A dependency on the copy of a provider adoption doesn't lock is linked by API to the copy it does lock, as planning would link it. Otherwise the dependent would lose the RBAC grants its dependency's APIs give it.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-0123456789ab", Settings: runtimeDefaults},
				{Kind: plan.KindProvider, Name: "provider-aws-s3", Ref: upS3 + ":v2.9.0", Revision: "provider-aws-s3-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{
					APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-aws-s3", InstalledBy: v1alpha1.InstalledByUser, Source: upS3, Version: "v2.9.0", Digest: dUpS3290, Revision: "provider-aws-s3-0123456789ab", Settings: runtimeDefaults, APIs: s3APIs,
					Dependencies: []v1alpha1.LockedDependency{{Package: upFamilyAWS, Type: new(plan.KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked}},
				},
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, APIs: familyAPIs},
			}},
		},
		"DependencyOnPrivateCopy": {
			reason: "Adoption fetches a dependency to match it by API with the pull secrets of the running packages from its source, including the copy it doesn't lock.",
			args: args{
				running: []Running{
					{Kind: plan.KindProvider, Name: "provider-family-aws", Ref: familyAWS + ":v2.9.0", Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, Controls: true},
					{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-0123456789ab", Settings: v1alpha1.PackageSettings{PackagePullPolicy: "IfNotPresent", RuntimeConfigName: "default", PackagePullSecrets: []string{"creds"}}},
					{Kind: plan.KindProvider, Name: "provider-aws-s3", Ref: upS3 + ":v2.9.0", Revision: "provider-aws-s3-0123456789ab", Settings: runtimeDefaults, Controls: true},
				},
				reg: private{registry: reg(), source: upFamilyAWS, secret: "creds"},
			},
			want: want{pkgs: []v1alpha1.LockedPackage{
				{
					APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-aws-s3", InstalledBy: v1alpha1.InstalledByUser, Source: upS3, Version: "v2.9.0", Digest: dUpS3290, Revision: "provider-aws-s3-0123456789ab", Settings: runtimeDefaults, APIs: s3APIs,
					Dependencies: []v1alpha1.LockedDependency{{Package: upFamilyAWS, Type: new(plan.KindProvider), Constraints: ">= 0.0.0", SatisfiedBy: "provider-family-aws", MatchedBy: v1alpha1.MatchedByAPI, ConstraintCheck: v1alpha1.ConstraintUnchecked}},
				},
				{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-family-aws", InstalledBy: v1alpha1.InstalledByUser, Source: familyAWS, Version: "v2.9.0", Digest: dFamily290, Revision: "provider-family-aws-0123456789ab", Settings: runtimeDefaults, APIs: familyAPIs},
			}},
		},
		"NotServed": {
			reason: "Adoption skips a running package the registry no longer serves, and locks the rest. Retrying wouldn't fetch it.",
			args: args{running: []Running{
				{Kind: plan.KindProvider, Name: "unpullable", Ref: unpullable + ":v1.0.0", Revision: "unpullable-0123456789ab", Settings: runtimeDefaults, Controls: true},
				{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, Controls: true},
			}},
			want: want{
				pkgs: []v1alpha1.LockedPackage{
					{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.4.0", Digest: dNop040, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs},
				},
				skipped: []plan.Key{{Kind: plan.KindProvider, Name: "unpullable"}},
			},
		},
		"RegistryOutage": {
			reason: "Adoption returns an error if it can't fetch a running package for any other reason, such as a registry outage, rather than locking what runs without it.",
			args: args{
				running: []Running{
					{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-0123456789ab", Settings: runtimeDefaults, Controls: true},
					{Kind: plan.KindProvider, Name: "provider-aws-s3", Ref: upS3 + ":v2.9.0", Revision: "provider-aws-s3-0123456789ab", Settings: runtimeDefaults, Controls: true},
				},
				reg: outage{registry: reg(), source: upFamilyAWS},
			},
			want: want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var r plan.Registry = reg()
			if tc.args.reg != nil {
				r = tc.args.reg
			}
			got, skipped, err := Lock(t.Context(), tc.args.running, r)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nLock(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.pkgs, got, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLock(...): -want, +got:\n%s", tc.reason, diff)
			}
			keys := slices.SortedFunc(maps.Keys(skipped), func(a, b plan.Key) int { return compare(a.String(), b.String()) })
			if diff := cmp.Diff(tc.want.skipped, keys, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nLock(...): skipped -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func TestStale(t *testing.T) {
	lNop := v1alpha1.LockedPackage{Kind: plan.KindProvider, Name: "provider-nop", Source: nop, Revision: "provider-nop-a", APIs: nopAPIs}
	lFamily := v1alpha1.LockedPackage{Kind: plan.KindProvider, Name: "provider-family-aws", Source: familyAWS, Revision: "provider-family-aws-a", APIs: familyAPIs}

	type args struct {
		running []Running
		locked  []v1alpha1.LockedPackage
	}
	type want struct {
		stale bool
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Locked": {
			reason: "Every package runs the revision the active LockRevision locks.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-a"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: false},
		},
		"OtherRevision": {
			reason: "A package runs a revision the active LockRevision doesn't lock, for example because another package manager upgraded it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.5.0", Revision: "provider-nop-b"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: true},
		},
		"NewPackage": {
			reason: "A package the active LockRevision doesn't lock runs, for example because another package manager installed it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "provider-nop", Ref: nop + ":v0.4.0", Revision: "provider-nop-a"}},
			},
			want: want{stale: true},
		},
		"CopyFromSameRepository": {
			reason: "A copy of a locked package from the same repository runs unlocked. Adoption wouldn't lock it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", Ref: nop + ":v0.4.0", Revision: "crossplane-contrib-provider-nop-a"}},
				locked:  []v1alpha1.LockedPackage{lNop},
			},
			want: want{stale: false},
		},
		"CopyFromOtherRepository": {
			reason: "A copy of a locked package that defines the same APIs runs unlocked. Adoption wouldn't lock it.",
			args: args{
				running: []Running{{Kind: plan.KindProvider, Name: "upbound-provider-family-aws", Ref: upFamilyAWS + ":v2.9.0", Revision: "upbound-provider-family-aws-a", APIs: familyAPIs}},
				locked:  []v1alpha1.LockedPackage{lFamily},
			},
			want: want{stale: false},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			locked := map[plan.Key]v1alpha1.LockedPackage{}
			for _, l := range tc.args.locked {
				locked[plan.KeyOf(l)] = l
			}
			if diff := cmp.Diff(tc.want.stale, Stale(tc.args.running, locked)); diff != "" {
				t.Errorf("\n%s\nStale(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// A world is what adoption observes. Each error is returned by the client calls
// it's named for. The world records what adoption writes.
type world struct {
	pkgs          []v1.Package
	revs          []v1.PackageRevision
	lockRevisions []v1alpha1.LockRevision

	// getErr is returned by gets of the objects revisions install.
	getErr    error
	listErr   error
	createErr error
	patchErr  error

	created []client.Object
	patched []client.Object
	status  []client.Object
}

// client returns a mock client that serves the world. Each revision controls
// the objects it installed.
func (w *world) client() *test.MockClient {
	return &test.MockClient{
		MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
			if l, ok := obj.(*v1beta1.Lock); ok {
				l.SetName("lock")
				return nil
			}
			if w.getErr != nil {
				return w.getErr
			}
			obj.SetOwnerReferences([]metav1.OwnerReference{{Name: "crossplane-contrib-provider-nop-0123456789ab", UID: types.UID(""), Controller: new(true)}})
			return nil
		},
		MockList: func(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
			if w.listErr != nil {
				return w.listErr
			}
			switch l := list.(type) {
			case *v1.ProviderList:
				for _, p := range w.pkgs {
					if pp, ok := p.(*v1.Provider); ok {
						l.Items = append(l.Items, *pp.DeepCopy())
					}
				}
			case *v1.ConfigurationList:
				for _, p := range w.pkgs {
					if pp, ok := p.(*v1.Configuration); ok {
						l.Items = append(l.Items, *pp.DeepCopy())
					}
				}
			case *v1.ProviderRevisionList:
				for _, r := range w.revs {
					if rr, ok := r.(*v1.ProviderRevision); ok {
						l.Items = append(l.Items, *rr.DeepCopy())
					}
				}
			case *v1.ConfigurationRevisionList:
				for _, r := range w.revs {
					if rr, ok := r.(*v1.ConfigurationRevision); ok {
						l.Items = append(l.Items, *rr.DeepCopy())
					}
				}
			case *v1alpha1.LockRevisionList:
				l.Items = append(l.Items, w.lockRevisions...)
			}
			return nil
		},
		MockCreate: func(ctx context.Context, obj client.Object, _ ...client.CreateOption) error {
			if w.createErr != nil {
				return w.createErr
			}
			// Like a real client, it can't write once its context ends.
			if err := ctx.Err(); err != nil {
				return err
			}
			w.created = append(w.created, obj.DeepCopyObject().(client.Object))
			return nil
		},
		MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			if w.patchErr != nil {
				return w.patchErr
			}
			w.patched = append(w.patched, obj.DeepCopyObject().(client.Object))
			return nil
		},
		MockStatusUpdate: func(_ context.Context, obj client.Object, _ ...client.SubResourceUpdateOption) error {
			w.status = append(w.status, obj.DeepCopyObject().(client.Object))
			return nil
		},
	}
}

func TestAdoptOnce(t *testing.T) {
	type args struct {
		w *world

		// reg defaults to reg().
		reg plan.Registry

		// runs is the digest each revision's runtime runs, by revision.
		runs map[string]string

		// digestErr is returned when adoption asks what a runtime runs.
		digestErr error
	}
	type want struct {
		err     error
		created []client.Object
		patched []client.Object
	}

	// The provider runs a revision another package manager created, and
	// controls the objects it installs.
	nopPkg := func(labels, annotations map[string]string, ref string) *v1.Provider {
		p := &v1.Provider{}
		p.SetName("crossplane-contrib-provider-nop")
		p.SetUID("nop")
		p.SetLabels(labels)
		p.SetAnnotations(annotations)
		p.Spec.Package = ref
		return p
	}
	cfgPkg := &v1.Configuration{}
	cfgPkg.SetName("depends-on-provider-nop")
	cfgPkg.SetUID("cfg")
	cfgPkg.Spec.Package = dependsOnNop + ":v0.2.1"

	nopRev := func(digest string) *v1.ProviderRevision {
		r := &v1.ProviderRevision{}
		r.SetName("crossplane-contrib-provider-nop-0123456789ab")
		r.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: "crossplane-contrib-provider-nop", UID: "nop", Controller: new(true)}})
		if digest != "" {
			r.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: digest})
		}
		r.Spec.Package = nop + ":v0.2.1"
		r.Spec.DesiredState = v1.PackageRevisionActive
		r.Spec.Revision = 1
		r.Status.ObjectRefs = []xpv2.TypedReference{{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition", Name: "nopresources.nop.crossplane.io"}}
		return r
	}
	cfgRev := &v1.ConfigurationRevision{}
	cfgRev.SetName("depends-on-provider-nop-0123456789ab")
	cfgRev.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ConfigurationKind, Name: cfgPkg.GetName(), UID: cfgPkg.GetUID(), Controller: new(true)}})
	cfgRev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: dDepNop021})
	cfgRev.Spec.Package = dependsOnNop + ":v0.2.1"
	cfgRev.Spec.DesiredState = v1.PackageRevisionActive
	cfgRev.Spec.Revision = 1

	// A provider the registry can't serve runs a revision nothing locks.
	stuck := &v1.Provider{}
	stuck.SetName("unpullable")
	stuck.SetUID("unpullable")
	stuck.Spec.Package = unpullable + ":v1.0.0"
	stuckRev := &v1.ProviderRevision{}
	stuckRev.SetName("unpullable-0123456789ab")
	stuckRev.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: "unpullable", UID: "unpullable", Controller: new(true)}})
	stuckRev.Spec.Package = unpullable + ":v1.0.0"
	stuckRev.Spec.DesiredState = v1.PackageRevisionActive
	stuckRev.Spec.Revision = 1

	pm := map[string]string{v1alpha1.LabelInstalledBy: string(v1alpha1.InstalledByPackageManager)}
	lNop := v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "crossplane-contrib-provider-nop", InstalledBy: v1alpha1.InstalledByPackageManager, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "crossplane-contrib-provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs}
	lNopOlder := lNop
	lNopOlder.Revision = "crossplane-contrib-provider-nop-older"
	lCfg := v1alpha1.LockedPackage{
		APIVersion: plan.APIVersion, Kind: plan.KindConfiguration, Name: "depends-on-provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: dependsOnNop, Version: "v0.2.1", Digest: dDepNop021, Revision: "depends-on-provider-nop-0123456789ab", Settings: configDefaults,
		Dependencies: []v1alpha1.LockedDependency{{Package: nop, Type: new(plan.KindProvider), Constraints: "v0.2.1", SatisfiedBy: "crossplane-contrib-provider-nop", MatchedBy: v1alpha1.MatchedByRepository, ConstraintCheck: v1alpha1.ConstraintSatisfied}},
	}
	committed := func(name string, rev int64, pkgs ...v1alpha1.LockedPackage) v1alpha1.LockRevision {
		lr := v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: v1alpha1.LockRevisionActive, Packages: pkgs}}
		lr.SetName(name)
		lr.Status.Phase = v1alpha1.PhaseDone
		lr.SetConditions(v1alpha1.Committed())
		return lr
	}
	adopted := func(name string, rev int64, base string, pkgs ...v1alpha1.LockedPackage) *v1alpha1.LockRevision {
		lr := &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, DesiredState: v1alpha1.LockRevisionActive, Origin: v1alpha1.LockRevisionAdopted, Base: base, Packages: pkgs}}
		lr.SetName(name)
		return lr
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Adopts": {
			reason: "Adoption locks what runs, pins each revision's digest, and marks the packages the package manager installed.",
			args: args{w: &world{
				pkgs: []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs: []v1.PackageRevision{nopRev(""), cfgRev},
			}},
			want: want{
				created: []client.Object{adopted("lock-1", 1, "", lCfg, lNop)},
				patched: []client.Object{nopRev(dNop021), nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1")},
			},
		},
		"PinsRunningDigest": {
			reason: "Adoption pins the digest a revision's runtime runs, rather than the one its tag resolves to now. The tag may have moved since the runtime pulled it.",
			args: args{
				w: &world{
					pkgs: []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
					revs: []v1.PackageRevision{nopRev(""), cfgRev},
				},
				runs: map[string]string{"crossplane-contrib-provider-nop-0123456789ab": dNop031},
			},
			want: want{
				created: []client.Object{func() client.Object {
					runs := lNop
					runs.Digest = dNop031
					return adopted("lock-1", 1, "", lCfg, runs)
				}()},
				patched: []client.Object{nopRev(dNop031), nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1")},
			},
		},
		"CannotTellRunningDigest": {
			reason: "Adoption returns an error if it can't tell which digest a revision's runtime runs, rather than pinning the one its tag resolves to.",
			args: args{
				w: &world{
					pkgs: []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
					revs: []v1.PackageRevision{nopRev(""), cfgRev},
				},
				digestErr: errBoom,
			},
			want: want{err: cmpopts.AnyError},
		},
		"RegistryOutage": {
			reason: "Adoption locks nothing while it can't fetch a package that runs, so planning doesn't start until it has locked what runs.",
			args: args{
				w: &world{
					pkgs: []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
					revs: []v1.PackageRevision{nopRev(""), cfgRev},
				},
				reg: outage{registry: reg(), source: nop},
			},
			want: want{err: cmpopts.AnyError},
		},
		"MissingAPI": {
			reason: "A revision whose objects' API is gone controls nothing, rather than stopping adoption.",
			args: args{w: &world{
				pkgs:   []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs:   []v1.PackageRevision{nopRev(""), cfgRev},
				getErr: &kmeta.NoKindMatchError{GroupKind: schema.GroupKind{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}},
			}},
			want: want{
				created: []client.Object{adopted("lock-1", 1, "", lCfg, lNop)},
				patched: []client.Object{nopRev(dNop021), nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1")},
			},
		},
		"AlreadyLocked": {
			reason: "Adoption does nothing when the active LockRevision locks every revision that runs.",
			args: args{w: &world{
				pkgs:          []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs:          []v1.PackageRevision{nopRev(dNop021), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, lNop)},
			}},
		},
		"NothingNewToLock": {
			reason: "Adoption does nothing when the only revision the active LockRevision doesn't lock is one it can't lock, because it can't fetch its package. Otherwise each restart would lock the same packages again.",
			args: args{w: &world{
				pkgs:          []v1.Package{nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1"), cfgPkg, stuck},
				revs:          []v1.PackageRevision{nopRev(dNop021), cfgRev, stuckRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, lNop)},
			}},
		},
		"KeepsWhoInstalledLockedPackages": {
			reason: "A package the active LockRevision locks keeps whoever installed it. Adoption doesn't mark a package a user took over as the package manager's again.",
			args: args{w: &world{
				pkgs:          []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs:          []v1.PackageRevision{nopRev(dNop021), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, lNopOlder)},
			}},
			want: want{created: []client.Object{func() client.Object {
				user := lNop
				user.InstalledBy = v1alpha1.InstalledByUser
				return adopted("lock-2", 2, "lock-1", lCfg, user)
			}()}},
		},
		"KeepsEditedSpecPackage": {
			reason: "Adoption doesn't mark a package the active LockRevision locks again. A user who edited its spec.package takes it over, which the annotation recording the spec.package the package manager set shows.",
			args: args{w: &world{
				pkgs:          []v1.Package{nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.0"}, nop+":v0.2.1"), cfgPkg},
				revs:          []v1.PackageRevision{nopRev(dNop021), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{committed("lock-1", 1, lCfg, lNopOlder)},
			}},
			want: want{created: []client.Object{adopted("lock-2", 2, "lock-1", lCfg, lNop)}},
		},
		"EndedFirstAdoption": {
			reason: "LockRevisions were turned off while the first adoption activated. Turning them off deleted its LockRevision, but another finalizer keeps it. Turning LockRevisions on again adopts what runs, numbering its LockRevision after the one that lingers.",
			args: args{w: &world{
				pkgs: []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs: []v1.PackageRevision{nopRev(""), cfgRev},
				lockRevisions: []v1alpha1.LockRevision{func() v1alpha1.LockRevision {
					lr := *adopted("lock-1", 1, "", lCfg, lNop)
					lr.SetFinalizers([]string{"example.org/other"})
					lr.SetDeletionTimestamp(new(metav1.Now()))
					lr.Status.Phase = v1alpha1.PhaseHandOff
					lr.SetConditions(v1alpha1.Failed().WithMessage("Ended because LockRevisions were turned off"))
					return lr
				}()},
			}},
			want: want{
				created: []client.Object{adopted("lock-2", 2, "", lCfg, lNop)},
				patched: []client.Object{nopRev(dNop021), nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1")},
			},
		},
		"ListError": {
			reason: "Adoption returns an error if it can't observe the control plane.",
			args:   args{w: &world{listErr: errBoom}},
			want:   want{err: cmpopts.AnyError},
		},
		"PatchError": {
			reason: "Adoption returns an error if it can't pin a revision's digest, before it locks anything.",
			args: args{w: &world{
				pkgs:     []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs:     []v1.PackageRevision{nopRev(""), cfgRev},
				patchErr: errBoom,
			}},
			want: want{err: cmpopts.AnyError},
		},
		"CreateError": {
			reason: "Adoption returns an error if it can't create the LockRevision.",
			args: args{w: &world{
				pkgs:      []v1.Package{nopPkg(nil, nil, nop+":v0.2.1"), cfgPkg},
				revs:      []v1.PackageRevision{nopRev(dNop021), cfgRev},
				createErr: errBoom,
			}},
			want: want{
				err:     cmpopts.AnyError,
				patched: []client.Object{nopPkg(pm, map[string]string{"pkg.crossplane.io/installed-package": nop + ":v0.2.1"}, nop+":v0.2.1")},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var r plan.Registry = reg()
			if tc.args.reg != nil {
				r = tc.args.reg
			}
			d := RuntimeDigesterFn(func(_ context.Context, rev v1.PackageRevision) (string, error) {
				return tc.args.runs[rev.GetName()], tc.args.digestErr
			})
			err := NewAdopter(tc.args.w.client(), r, WithRuntimeDigester(d)).AdoptOnce(t.Context())
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.created, tc.args.w.created, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want created, +got created:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.patched, tc.args.w.patched, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdoptOnce(...): -want patched, +got patched:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestPodDigester(t *testing.T) {
	type args struct {
		pods    []corev1.Pod
		listErr error
	}
	type want struct {
		digest string
		err    error
	}

	// The revision's package comes from a mirror an ImageConfig rewrites it
	// to.
	const mirror = "mirror.example.org/crossplane-contrib/provider-nop"
	rev := &v1.ProviderRevision{}
	rev.SetName("provider-nop-0123456789ab")
	rev.Spec.Package = nop + ":v0.2.1"
	rev.Status.ResolvedPackage = mirror + ":v0.2.1"

	// pod returns a pod of the revision's runtime, in the runtime
	// namespace, whose containers run the supplied image IDs, by name. The
	// runtime container runs the revision's resolved package, and others
	// another image.
	pod := func(name string, ids map[string]string) corev1.Pod {
		p := corev1.Pod{}
		p.SetNamespace("crossplane-system")
		p.SetName(name)
		p.SetLabels(map[string]string{v1.LabelRevision: rev.GetName()})
		for _, c := range slices.Sorted(maps.Keys(ids)) {
			image := "example.org/sidecar:v1"
			if c == "package-runtime" {
				image = rev.Status.ResolvedPackage
			}
			p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c, Image: image})
			p.Status.ContainerStatuses = append(p.Status.ContainerStatuses, corev1.ContainerStatus{Name: c, ImageID: ids[c]})
		}
		return p
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"PodsAgree": {
			reason: "Every pod's runtime container runs the same digest, which is what the runtime runs. Other containers, like sidecars, don't count.",
			args: args{pods: []corev1.Pod{
				pod("a", map[string]string{"package-runtime": mirror + "@" + dNop031, "sidecar": "example.org/sidecar@" + dNop040}),
				pod("b", map[string]string{"package-runtime": "docker-pullable://" + mirror + "@" + dNop031}),
			}},
			want: want{digest: dNop031},
		},
		"PodsDisagree": {
			reason: "The runtime runs no one digest if its pods run different ones, for example because nodes pulled a tag that moved at different times.",
			args: args{pods: []corev1.Pod{
				pod("a", map[string]string{"package-runtime": mirror + "@" + dNop031}),
				pod("b", map[string]string{"package-runtime": mirror + "@" + dNop040}),
			}},
		},
		"NotARegistryDigest": {
			reason: "An image ID that isn't a registry digest, such as that of an image loaded onto a node, doesn't say which digest the runtime runs.",
			args: args{pods: []corev1.Pod{
				pod("a", map[string]string{"package-runtime": dNop031}),
			}},
		},
		"Pulling": {
			reason: "A container that hasn't pulled its image yet has no image ID, and says nothing.",
			args: args{pods: []corev1.Pod{
				pod("a", map[string]string{"package-runtime": ""}),
				pod("b", map[string]string{"package-runtime": mirror + "@" + dNop031}),
			}},
			want: want{digest: dNop031},
		},
		"DeletedPod": {
			reason: "A pod that's being deleted doesn't count.",
			args: args{pods: []corev1.Pod{
				func() corev1.Pod {
					p := pod("a", map[string]string{"package-runtime": mirror + "@" + dNop021})
					p.SetDeletionTimestamp(new(metav1.Now()))
					return p
				}(),
				pod("b", map[string]string{"package-runtime": mirror + "@" + dNop031}),
			}},
			want: want{digest: dNop031},
		},
		"OtherRevisionsAndNamespaces": {
			reason: "Only the pods of the revision's runtime, in the runtime namespace, count.",
			args: args{pods: []corev1.Pod{
				func() corev1.Pod {
					p := pod("a", map[string]string{"package-runtime": mirror + "@" + dNop021})
					p.SetLabels(map[string]string{v1.LabelRevision: "provider-nop-other"})
					return p
				}(),
				func() corev1.Pod {
					p := pod("b", map[string]string{"package-runtime": mirror + "@" + dNop040})
					p.SetNamespace("default")
					return p
				}(),
				pod("c", map[string]string{"package-runtime": mirror + "@" + dNop031}),
			}},
			want: want{digest: dNop031},
		},
		"TerminatedPod": {
			reason: "A pod that has terminated, like an evicted one, doesn't count.",
			args: args{pods: []corev1.Pod{
				func() corev1.Pod {
					p := pod("a", map[string]string{"package-runtime": mirror + "@" + dNop021})
					p.Status.Phase = corev1.PodFailed
					return p
				}(),
				pod("b", map[string]string{"package-runtime": mirror + "@" + dNop031}),
			}},
			want: want{digest: dNop031},
		},
		"OtherRepository": {
			reason: "A runtime container that runs an image from another repository than the revision's package, as a DeploymentRuntimeConfig may say it does, doesn't say which digest of the package the runtime runs.",
			args: args{pods: []corev1.Pod{
				func() corev1.Pod {
					p := pod("a", map[string]string{"package-runtime": "example.org/debug/provider-nop@" + dNop031})
					p.Spec.Containers[0].Image = "example.org/debug/provider-nop:v0.2.1"
					return p
				}(),
			}},
		},
		"OtherVersion": {
			reason: "A runtime container that runs another version of the revision's package, such as a debug build, doesn't say which digest of the revision's version the runtime runs.",
			args: args{pods: []corev1.Pod{
				func() corev1.Pod {
					p := pod("a", map[string]string{"package-runtime": mirror + "@" + dNop031})
					p.Spec.Containers[0].Image = mirror + ":v0.2.1-debug"
					return p
				}(),
			}},
		},
		"NoPods": {
			reason: "A runtime with no pods, for example one scaled to zero, doesn't say which digest it runs.",
		},
		"ListError": {
			reason: "We return an error if we can't list the runtime's pods.",
			args:   args{listErr: errBoom},
			want:   want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &test.MockClient{MockList: func(_ context.Context, list client.ObjectList, opts ...client.ListOption) error {
				if tc.args.listErr != nil {
					return tc.args.listErr
				}
				lo := &client.ListOptions{}
				lo.ApplyOptions(opts)
				l := list.(*corev1.PodList)
				for _, p := range tc.args.pods {
					if p.GetNamespace() == lo.Namespace && lo.LabelSelector.Matches(labels.Set(p.GetLabels())) {
						l.Items = append(l.Items, p)
					}
				}
				return nil
			}}
			got, err := NewPodDigester(c, "crossplane-system").RuntimeDigest(t.Context(), rev)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRuntimeDigest(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.digest, got); diff != "" {
				t.Errorf("\n%s\nRuntimeDigest(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// A hanging registry's first fetch hangs until its caller stops waiting.
type hanging struct {
	registry

	hung bool
}

func (h *hanging) Get(ctx context.Context, ref string, secrets ...string) (plan.Contents, error) {
	if !h.hung {
		h.hung = true
		<-ctx.Done()
		return plan.Contents{}, ctx.Err()
	}
	return h.registry.Get(ctx, ref, secrets...)
}

func TestAdopt(t *testing.T) {
	type args struct {
		// The first failures attempts can't observe the control plane.
		failures int

		// cancel is true if Adopt's context ends while it waits to
		// try again.
		cancel bool
		reg    plan.Registry
		opts   []Option
	}
	type want struct {
		err     error
		created []client.Object
		status  []client.Object

		// waits are how long Adopt waited before each attempt after
		// the first.
		waits []time.Duration
	}

	p := &v1.Provider{}
	p.SetName("provider-nop")
	p.SetUID("nop")
	p.Spec.Package = nop + ":v0.2.1"
	rev := &v1.ProviderRevision{}
	rev.SetName("provider-nop-0123456789ab")
	rev.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: v1.SchemeGroupVersion.String(), Kind: v1.ProviderKind, Name: "provider-nop", UID: "nop", Controller: new(true)}})
	rev.SetAnnotations(map[string]string{v1alpha1.AnnotationDigest: dNop021})
	rev.Spec.Package = nop + ":v0.2.1"
	rev.Spec.DesiredState = v1.PackageRevisionActive
	rev.Spec.Revision = 1

	adopted := func(pkgs ...v1alpha1.LockedPackage) *v1alpha1.LockRevision {
		lr := &v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: 1, DesiredState: v1alpha1.LockRevisionActive, Origin: v1alpha1.LockRevisionAdopted, Packages: pkgs}}
		lr.SetName("lock-1")
		return lr
	}
	lNop := v1alpha1.LockedPackage{APIVersion: plan.APIVersion, Kind: plan.KindProvider, Name: "provider-nop", InstalledBy: v1alpha1.InstalledByUser, Source: nop, Version: "v0.2.1", Digest: dNop021, Revision: "provider-nop-0123456789ab", Settings: runtimeDefaults, APIs: nopAPIs}
	cantAdopt := func(err error) client.Object {
		l := &v1beta1.Lock{}
		l.SetName("lock")
		l.SetConditions(xpv2.ReconcileError(errors.Wrap(err, "cannot adopt the packages the control plane runs, so the package manager can't plan")))
		return l
	}
	cantObserve := cantAdopt(errors.Wrap(errors.Wrap(errBoom, "cannot list packages"), "cannot observe packages"))

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RetriesUntilAdopted": {
			reason: "Adopt retries for as long as it can't adopt, however many attempts that takes, doubling how long it waits up to the most, and says why on the Lock each time.",
			args:   args{failures: 4, reg: reg(), opts: []Option{WithBackoff(time.Second, 3*time.Second)}},
			want: want{
				created: []client.Object{adopted(lNop)},
				status:  slices.Repeat([]client.Object{cantObserve}, 4),
				waits:   []time.Duration{time.Second, 2 * time.Second, 3 * time.Second, 3 * time.Second},
			},
		},
		"StopsWhenContextEnds": {
			reason: "Adopt stops retrying when its context ends.",
			args:   args{failures: math.MaxInt, cancel: true, reg: reg(), opts: []Option{WithBackoff(time.Hour, time.Hour)}},
			want:   want{err: cmpopts.AnyError, status: []client.Object{cantObserve}, waits: []time.Duration{time.Hour}},
		},
		"AttemptHasDeadline": {
			reason: "Each attempt has a deadline, so a fetch that hangs fails the attempt rather than stalling adoption.",
			args:   args{reg: &hanging{registry: reg()}, opts: []Option{WithBackoff(time.Millisecond, time.Millisecond), WithAttemptTimeout(10 * time.Millisecond)}},
			want: want{
				created: []client.Object{adopted(lNop)},
				status:  []client.Object{cantAdopt(errors.Wrap(errors.Wrap(context.DeadlineExceeded, "cannot fetch Provider provider-nop"), "cannot lock the packages the control plane runs"))},
				waits:   []time.Duration{time.Millisecond},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := &world{pkgs: []v1.Package{p}, revs: []v1.PackageRevision{rev}}
			c := w.client()
			list, failures := c.MockList, tc.args.failures
			c.MockList = func(ctx context.Context, l client.ObjectList, opts ...client.ListOption) error {
				if failures > 0 {
					failures--
					return errBoom
				}
				return list(ctx, l, opts...)
			}

			// Adopt doesn't wait between attempts, unless its context
			// ends while it waits.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var waits []time.Duration
			after := func(d time.Duration) <-chan time.Time {
				waits = append(waits, d)
				if tc.args.cancel {
					cancel()
					return nil
				}
				ch := make(chan time.Time, 1)
				ch <- time.Time{}
				return ch
			}
			err := NewAdopter(c, tc.args.reg, append(tc.args.opts, WithAfter(after))...).Adopt(ctx)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nAdopt(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.created, w.created, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdopt(...): -want created, +got created:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.status, w.status, cmpopts.EquateEmpty(), cmpopts.IgnoreFields(xpv2.Condition{}, "LastTransitionTime")); diff != "" {
				t.Errorf("\n%s\nAdopt(...): -want Lock status, +got Lock status:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.waits, waits, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nAdopt(...): -want waits, +got waits:\n%s", tc.reason, diff)
			}
		})
	}
}
