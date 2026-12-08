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

package funcs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	apimachinerywait "k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/e2e-framework/klient/k8s"
	"sigs.k8s.io/e2e-framework/klient/k8s/resources"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/fieldpath"

	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// invariantPollInterval is how often HoldsWhile checks its invariant. It's
// shorter than DefaultPollInterval because a violation can be brief.
const invariantPollInterval = 100 * time.Millisecond

// An Invariant returns an error describing how a property of the cluster
// doesn't hold, or nil if it holds.
type Invariant func(ctx context.Context, c *envconf.Config) error

// HoldsWhile runs the supplied function, and fails the test if the supplied
// invariant doesn't hold at any point while it runs. It checks the invariant
// by polling, so it can miss a violation shorter than its poll interval.
func HoldsWhile(inv Invariant, fn features.Func) features.Func {
	return func(ctx context.Context, t *testing.T, c *envconf.Config) context.Context {
		t.Helper()

		pctx, cancel := context.WithCancel(ctx)
		violations := make(chan []string, 1)

		go func() {
			var vs []string

			seen := map[string]bool{}

			_ = apimachinerywait.PollUntilContextCancel(pctx, invariantPollInterval, true, func(ctx context.Context) (bool, error) {
				// A check cancelled because fn returned isn't a violation.
				if err := inv(ctx, c); err != nil && pctx.Err() == nil && !seen[err.Error()] {
					seen[err.Error()] = true
					vs = append(vs, fmt.Sprintf("%s: %s", time.Now().Format(time.RFC3339Nano), err))
				}

				return false, nil
			})

			violations <- vs
		}()

		// Report violations even if fn stops the test with t.Fatal.
		defer func() {
			cancel()

			if vs := <-violations; len(vs) > 0 {
				t.Errorf("invariant didn't hold:\n%s", strings.Join(vs, "\n"))
			}
		}()

		return fn(ctx, t, c)
	}
}

// ListedResourcesHaveConditionsTrue returns an Invariant that holds while at
// least minObjects resources are listed, and every listed resource has each
// supplied condition type with status True.
func ListedResourcesHaveConditionsTrue(list k8s.ObjectList, minObjects int, cts []xpv2.ConditionType, listOptions ...resources.ListOption) Invariant {
	return func(ctx context.Context, c *envconf.Config) error {
		if err := c.Client().Resources().List(ctx, list, listOptions...); err != nil {
			return errors.Wrap(err, "cannot list resources")
		}

		items, err := meta.ExtractList(list)
		if err != nil {
			return errors.Wrap(err, "cannot extract list")
		}

		if len(items) < minObjects {
			return errors.Errorf("want at least %d resources, got %d", minObjects, len(items))
		}

		var problems []string

		for _, item := range items {
			u := asUnstructured(item)
			s := xpv2.ConditionedStatus{}
			_ = fieldpath.Pave(u.Object).GetValueInto("status", &s)

			for _, ct := range cts {
				if got := s.GetCondition(ct); got.Status != corev1.ConditionTrue {
					problems = append(problems, fmt.Sprintf("%s: %s=%s Reason=%s: %s", identifier(u), got.Type, got.Status, got.Reason, or(got.Message, `""`)))
				}
			}
		}

		if len(problems) > 0 {
			return errors.New(strings.Join(problems, "; "))
		}

		return nil
	}
}

// ListedResourcesCount returns an Invariant that holds while exactly n
// resources are listed.
func ListedResourcesCount(list k8s.ObjectList, n int, listOptions ...resources.ListOption) Invariant {
	return func(ctx context.Context, c *envconf.Config) error {
		if err := c.Client().Resources().List(ctx, list, listOptions...); err != nil {
			return errors.Wrap(err, "cannot list resources")
		}

		items, err := meta.ExtractList(list)
		if err != nil {
			return errors.Wrap(err, "cannot extract list")
		}

		if len(items) == n {
			return nil
		}

		names := make([]string, 0, len(items))
		for _, item := range items {
			names = append(names, identifier(asUnstructured(item)))
		}

		return errors.Errorf("want %d resources, got %d: %s", n, len(items), strings.Join(names, ", "))
	}
}

// PackagesHaveDistinctRepositories returns an Invariant that holds while no
// two listed packages install the same OCI repository. Repositories are
// compared without their registry.
func PackagesHaveDistinctRepositories(list pkgv1.PackageList) Invariant {
	return func(ctx context.Context, c *envconf.Config) error {
		if err := c.Client().Resources().List(ctx, list); err != nil {
			return errors.Wrap(err, "cannot list packages")
		}

		installedBy := map[string]string{}

		for _, p := range list.GetPackages() {
			ref, err := name.ParseReference(p.GetPackageSpec().Package)
			if err != nil {
				// A Function whose revisions are managed externally has no
				// source.
				continue
			}

			repo := ref.Context().RepositoryStr()
			if other, ok := installedBy[repo]; ok {
				return errors.Errorf("packages %s and %s both install repository %s", other, p.GetName(), repo)
			}

			installedBy[repo] = p.GetName()
		}

		return nil
	}
}

// LockHasDistinctSources returns an Invariant that holds while no two of the
// Lock's packages have the same source.
func LockHasDistinctSources() Invariant {
	return func(ctx context.Context, c *envconf.Config) error {
		l, err := GetLock(ctx, c)
		if err != nil {
			return err
		}

		lockedBy := map[string]string{}

		for _, p := range l.Packages {
			if other, ok := lockedBy[p.Source]; ok {
				return errors.Errorf("lock entries %s and %s both have source %s", other, p.Name, p.Source)
			}

			lockedBy[p.Source] = p.Name
		}

		return nil
	}
}
