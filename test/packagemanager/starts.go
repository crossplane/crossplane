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
	"context"
	"maps"
	"sync"

	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// A StartCounter counts how many times the package manager starts each
// revision's runtime, by making the revision active. It sees every change to a
// revision, so it counts a runtime the package manager stops and starts again
// in one reconcile, before the runtime controller acts on it.
type StartCounter struct {
	mu     sync.Mutex
	active map[string]bool
	starts map[string]int
}

// NewStartCounter returns a counter that has counted no starts.
func NewStartCounter() *StartCounter {
	return &StartCounter{active: map[string]bool{}, starts: map[string]int{}}
}

// Watch the provider and function revisions in the supplied cache, and count
// their starts. Start the cache afterwards.
func (sc *StartCounter) Watch(ctx context.Context, c cache.Cache) error {
	h := toolscache.ResourceEventHandlerFuncs{
		AddFunc:    sc.observe,
		UpdateFunc: func(_, o any) { sc.observe(o) },
	}
	for _, o := range []client.Object{&pkgv1.ProviderRevision{}, &pkgv1.FunctionRevision{}} {
		i, err := c.GetInformer(ctx, o)
		if err != nil {
			return errors.Wrapf(err, "cannot get informer for %T", o)
		}
		if _, err := i.AddEventHandler(h); err != nil {
			return errors.Wrapf(err, "cannot watch %T", o)
		}
	}
	return nil
}

func (sc *StartCounter) observe(o any) {
	rev, ok := o.(pkgv1.PackageRevision)
	if !ok {
		return
	}
	active := rev.GetPackageRevisionSpec().DesiredState == pkgv1.PackageRevisionActive

	sc.mu.Lock()
	defer sc.mu.Unlock()
	if active && !sc.active[rev.GetName()] {
		sc.starts[rev.GetName()]++
	}
	sc.active[rev.GetName()] = active
}

// Restarts returns how many times the package manager started each revision's
// runtime, by revision name, for revisions it started more than once.
func (sc *StartCounter) Restarts() map[string]int {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	out := maps.Clone(sc.starts)
	maps.DeleteFunc(out, func(_ string, n int) bool { return n < 2 })
	return out
}
