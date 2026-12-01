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

package history

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
)

func TestDigest(t *testing.T) {
	const (
		d1 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
		d2 = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	)

	locks := func(rev int64, kind, name, digest string) v1alpha1.LockRevision {
		return v1alpha1.LockRevision{Spec: v1alpha1.LockRevisionSpec{Revision: rev, Packages: []v1alpha1.LockedPackage{
			{Kind: kind, Name: "provider-a", Revision: name, Digest: digest},
		}}}
	}
	providerRevision := func(name, pkg string, annotations map[string]string) *v1.ProviderRevision {
		return &v1.ProviderRevision{
			ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations},
			Spec:       v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{Package: pkg}},
		}
	}

	type args struct {
		lrs []v1alpha1.LockRevision
		rev v1.PackageRevision
	}

	cases := map[string]struct {
		reason string
		args   args
		want   string
	}{
		"Locked": {
			reason: "A locked revision installs the digest its LockRevision pins, not one an annotation claims.",
			args: args{
				lrs: []v1alpha1.LockRevision{locks(1, v1.ProviderKind, "provider-a-1", d1)},
				rev: providerRevision("provider-a-1", "xpkg.example.org/acme/provider-a:v1", map[string]string{v1alpha1.AnnotationDigest: d2}),
			},
			want: d1,
		},
		"NewestLockRevision": {
			reason: "A revision several LockRevisions lock installs the digest the newest pins.",
			args: args{
				lrs: []v1alpha1.LockRevision{locks(2, v1.ProviderKind, "provider-a-1", d2), locks(1, v1.ProviderKind, "provider-a-1", d1)},
				rev: providerRevision("provider-a-1", "xpkg.example.org/acme/provider-a:v1", nil),
			},
			want: d2,
		},
		"AnotherKind": {
			reason: "A LockRevision that locks another kind of revision with the same name pins nothing for this one.",
			args: args{
				lrs: []v1alpha1.LockRevision{locks(1, v1.FunctionKind, "provider-a-1", d1)},
				rev: providerRevision("provider-a-1", "xpkg.example.org/acme/provider-a:v1", nil),
			},
			want: "",
		},
		"PinnedReference": {
			reason: "A revision no LockRevision locks installs the digest its package reference pins.",
			args: args{
				rev: providerRevision("provider-a-1", "xpkg.example.org/acme/provider-a@"+d1, nil),
			},
			want: d1,
		},
		"Unpinned": {
			reason: "A revision neither a LockRevision nor its package reference pins has no digest.",
			args: args{
				rev: providerRevision("provider-a-1", "xpkg.example.org/acme/provider-a:v1", map[string]string{v1alpha1.AnnotationDigest: d2}),
			},
			want: "",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Digest(tc.args.lrs, tc.args.rev)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nDigest(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
