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
)

// TagImages derives the image each Deployment runs when the package manager
// runs the tag a package was installed from rather than the digest it pinned:
// the image without its digest, if it has a tag.
func TagImages(s State) State {
	s.Deployments = slices.Clone(s.Deployments)
	for i, d := range s.Deployments {
		at := strings.LastIndex(d.Image, "@")
		if at < 0 {
			continue
		}
		if c := strings.LastIndex(d.Image[:at], ":"); c > strings.LastIndex(d.Image[:at], "/") {
			s.Deployments[i].Image = d.Image[:at]
		}
	}
	return s
}

// WithoutLockRevisions derives the state a package manager that doesn't use
// LockRevisions reaches: one without them.
func WithoutLockRevisions(s State) State {
	s.LockRevisions = nil
	return s
}

// RevisionControlsProviderRuntime derives the controllers of each provider's
// Service and TLS Secrets when the revision the provider's Service selects
// controls them, rather than the provider. The Service selects the revision
// that serves, which isn't always the provider's current revision, for
// example while a change awaits approval.
func RevisionControlsProviderRuntime(s State) State {
	serving := map[string]string{}
	for _, svc := range s.Services {
		if name, ok := strings.CutPrefix(svc.Controller, "Provider/"); ok && svc.Selects != "" {
			serving[name] = svc.Selects
		}
	}
	revision := func(controller string) string {
		name, ok := strings.CutPrefix(controller, "Provider/")
		if !ok || serving[name] == "" {
			return controller
		}
		return "ProviderRevision/" + serving[name]
	}
	s.Services = slices.Clone(s.Services)
	for i := range s.Services {
		s.Services[i].Controller = revision(s.Services[i].Controller)
	}
	s.Secrets = slices.Clone(s.Secrets)
	for i := range s.Secrets {
		s.Secrets[i].Controller = revision(s.Secrets[i].Controller)
	}
	return s
}
