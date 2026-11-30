/*
Copyright 2025 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package xfn

import (
	"context"
	"strings"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	fnv1 "github.com/crossplane/crossplane/v2/proto/fn/v1"
)

// A CapabilityChecker checks whether the named FunctionRevisions have all the
// required capabilities. It returns an error if any revision is missing any
// capability.
type CapabilityChecker interface {
	CheckCapabilities(ctx context.Context, caps []string, revs ...string) error
}

// A CapabilityCheckerFn is a function that can check capabilities.
type CapabilityCheckerFn func(ctx context.Context, caps []string, revs ...string) error

// CheckCapabilities checks the capabilities of the named FunctionRevisions.
func (fn CapabilityCheckerFn) CheckCapabilities(ctx context.Context, caps []string, revs ...string) error {
	return fn(ctx, caps, revs...)
}

// A RevisionCapabilityChecker is a CapabilityChecker that uses FunctionRevisions
// to check capabilities.
type RevisionCapabilityChecker struct {
	client client.Reader
}

// NewRevisionCapabilityChecker returns a new RevisionCapabilityChecker.
func NewRevisionCapabilityChecker(c client.Reader) *RevisionCapabilityChecker {
	return &RevisionCapabilityChecker{client: c}
}

// CheckCapabilities returns nil if all the named FunctionRevisions have all the
// required capabilities.
func (c *RevisionCapabilityChecker) CheckCapabilities(ctx context.Context, caps []string, revs ...string) error {
	checked := make(map[string]bool, len(revs))
	for _, name := range revs {
		if checked[name] {
			continue
		}
		checked[name] = true

		rev := &pkgv1.FunctionRevision{}
		if err := c.client.Get(ctx, client.ObjectKey{Name: name}, rev); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return errors.Wrapf(err, "cannot get FunctionRevision %q", name)
		}

		// Only active revisions are relevant.
		if rev.Spec.DesiredState != pkgv1.PackageRevisionActive {
			continue
		}

		missing := make([]string, 0)
		for _, cap := range caps {
			if !pkgmetav1.CapabilitiesContainFuzzyMatch(rev.GetCapabilities(), cap) {
				missing = append(missing, cap)
			}
		}

		if len(missing) > 0 {
			return errors.Errorf("function revision %q is missing required capabilities: %s", rev.GetName(), strings.Join(missing, ", "))
		}
	}

	return nil
}

// SupportedCapabilities returns all capabilities supported by Crossplane.
func SupportedCapabilities() []fnv1.Capability {
	return []fnv1.Capability{
		fnv1.Capability_CAPABILITY_CAPABILITIES,
		fnv1.Capability_CAPABILITY_REQUIRED_RESOURCES,
		fnv1.Capability_CAPABILITY_CREDENTIALS,
		fnv1.Capability_CAPABILITY_CONDITIONS,
		fnv1.Capability_CAPABILITY_REQUIRED_SCHEMAS,
	}
}

// RenderCapabilities returns all capabilities supported by crank render.
func RenderCapabilities() []fnv1.Capability {
	return SupportedCapabilities()
}
