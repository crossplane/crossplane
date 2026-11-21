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

package packagemanager

import (
	"slices"
	"strings"

	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
)

// These functions redact undecided parts of a state. Each returns a copy, and
// never modifies the state it's passed.

// WithoutRevisionsOf removes the named package's revisions, and the objects
// that run them: Deployments, and Services and Secrets named after a
// revision.
func WithoutRevisionsOf(pkg string) func(State) State {
	of := func(name string) bool { return strings.HasPrefix(name, pkg+"@") }

	return func(s State) State {
		s.Revisions = slices.DeleteFunc(slices.Clone(s.Revisions), func(r Revision) bool { return of(r.Name) })
		s.Deployments = slices.DeleteFunc(slices.Clone(s.Deployments), func(d Deployment) bool { return of(d.Name) })
		s.Services = slices.DeleteFunc(slices.Clone(s.Services), func(sv Service) bool { return of(sv.Name) })
		s.Secrets = slices.DeleteFunc(slices.Clone(s.Secrets), func(sc Secret) bool { return of(sc.Name) })
		return s
	}
}

// WithoutPackageCondition removes a condition from the named package.
func WithoutPackageCondition(kind, name, condition string) func(State) State {
	return func(s State) State {
		s.Packages = slices.Clone(s.Packages)
		for i, p := range s.Packages {
			if p.Kind != kind || p.Name != name {
				continue
			}
			s.Packages[i].Conditions = slices.DeleteFunc(slices.Clone(p.Conditions), func(c Condition) bool { return c.Type == condition })
		}
		return s
	}
}

// WithoutCurrentRevision removes the named package's current revision.
func WithoutCurrentRevision(kind, name string) func(State) State {
	return func(s State) State {
		s.Packages = slices.Clone(s.Packages)
		for i, p := range s.Packages {
			if p.Kind == kind && p.Name == name {
				s.Packages[i].CurrentRevision = ""
			}
		}
		return s
	}
}

// WithoutLockEntriesOf removes the Lock entries of the named package's
// revisions.
func WithoutLockEntriesOf(pkg string) func(State) State {
	return func(s State) State {
		s.Lock = slices.DeleteFunc(slices.Clone(s.Lock), func(p v1beta1.LockPackage) bool { return strings.HasPrefix(p.Name, pkg+"@") })
		return s
	}
}

// WithoutRevision removes the named revision, and the objects named after it.
func WithoutRevision(name string) func(State) State {
	of := func(n string) bool { return n == name || strings.HasPrefix(n, name+"-") }

	return func(s State) State {
		s.Revisions = slices.DeleteFunc(slices.Clone(s.Revisions), func(r Revision) bool { return r.Name == name })
		s.Deployments = slices.DeleteFunc(slices.Clone(s.Deployments), func(d Deployment) bool { return of(d.Name) })
		s.Services = slices.DeleteFunc(slices.Clone(s.Services), func(sv Service) bool { return of(sv.Name) })
		s.Secrets = slices.DeleteFunc(slices.Clone(s.Secrets), func(sc Secret) bool { return of(sc.Name) })
		return s
	}
}

// WithoutLockConditions removes the Lock's conditions.
func WithoutLockConditions(s State) State {
	s.LockConditions = nil
	return s
}

// WithoutDeploymentImages removes the image of every Deployment.
func WithoutDeploymentImages(s State) State {
	s.Deployments = slices.Clone(s.Deployments)
	for i := range s.Deployments {
		s.Deployments[i].Image = ""
	}
	return s
}

// WithoutDigestRequests removes registry requests by digest, keeping requests
// by tag.
func WithoutDigestRequests(s State) State {
	s.Requests = slices.DeleteFunc(slices.Clone(s.Requests), func(r string) bool { return strings.Contains(r, "@sha256:") })
	return s
}
