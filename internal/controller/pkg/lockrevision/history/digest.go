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
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
)

// Digest returns the digest a package revision installs. That's the digest
// the newest of the supplied LockRevisions that locks the revision pins, or,
// for a revision no LockRevision locks, the digest its package reference pins.
// It returns an empty string if neither pins one.
//
// A LockRevision's packages can't change, so the digest it pins is the record
// of what a revision installs. Anyone who can update a revision can change
// what it says.
func Digest(lrs []v1alpha1.LockRevision, rev v1.PackageRevision) string {
	var kind string
	switch rev.(type) {
	case *v1.ProviderRevision:
		kind = v1.ProviderKind
	case *v1.ConfigurationRevision:
		kind = v1.ConfigurationKind
	case *v1.FunctionRevision:
		kind = v1.FunctionKind
	}

	var digest string
	var newest int64
	for _, lr := range lrs {
		if digest != "" && lr.Spec.Revision < newest {
			continue
		}
		for _, p := range lr.Spec.Packages {
			if p.Kind == kind && p.Revision == rev.GetName() {
				digest, newest = p.Digest, lr.Spec.Revision
			}
		}
	}
	if digest != "" {
		return digest
	}
	return plan.PinnedDigest(rev.GetPackageRevisionSpec().Package)
}
