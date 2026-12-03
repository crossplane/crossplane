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

package activation

import (
	"context"
	"fmt"

	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/history"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/plan"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/schema"
)

// Uninstalled returns the packages the active LockRevision locks that run
// nothing: the package exists, but the revision the LockRevision locks is
// inactive, and the package runs no other revision. Someone may have deleted a
// package the package manager installed, which another package still needs.
// The package manager creates the package and its revision again, inactive,
// as the LockRevision locks them.
//
// A package that runs another revision, such as one a LockRevision that rolled
// forward couldn't hand over, isn't uninstalled. The next LockRevision that
// changes the package hands it over from that revision. Nor is a paused
// package, or one someone is deleting.
func Uninstalled(ctx context.Context, c client.Reader, lr *v1alpha1.LockRevision) ([]Change, error) {
	var out []Change
	for _, l := range lr.Spec.Packages {
		pkg, err := GetPackage(ctx, c, plan.KeyOf(l))
		if kerrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if meta.WasDeleted(pkg) || meta.IsPaused(pkg) {
			continue
		}
		rev, err := GetRevision(ctx, c, l.Kind, l.Revision)
		if kerrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if meta.WasDeleted(rev) || meta.IsPaused(rev) || rev.GetPackageRevisionSpec().DesiredState == v1.PackageRevisionActive {
			continue
		}
		stray, err := Stray(ctx, c, l)
		if err != nil {
			return nil, err
		}
		if stray != nil {
			continue
		}
		out = append(out, Change{HandOff: v1alpha1.HandOff{Kind: l.Kind, Name: l.Name}, Locked: l, Package: pkg, Revision: rev})
	}
	return out, nil
}

// Reinstall installs packages that run nothing, as the supplied active
// LockRevision activating them would: it applies the objects each installs,
// controlled by its revision, then starts its runtime. It returns what it
// waits for. Each step is one activation takes, so trying again after a wait
// or an error repeats nothing it shouldn't.
//
// The caller should check that the LockRevision isn't Busy before it calls
// Reinstall. Reinstall checks again before each step that changes the control
// plane, reading LockRevisions with the supplied reader, which should read
// from the API server. The caller's cache may lag, and another LockRevision may
// start activating while we fetch packages. If we didn't check, we could apply
// our schemas over the ones it expanded, and start a runtime beside the one it
// starts.
func Reinstall(ctx context.Context, c client.Client, rd client.Reader, a Applier, f content.Fetcher, lr *v1alpha1.LockRevision, cs []Change, o Options) ([]string, error) {
	busy := func() ([]string, error) {
		l := &v1alpha1.LockRevisionList{}
		if err := rd.List(ctx, l); err != nil {
			return nil, errors.Wrap(err, "cannot list LockRevisions")
		}
		if b := Busy(l.Items, lr); b != "" {
			return []string{b}, nil
		}
		return nil, nil
	}

	pkgs, err := FetchPackages(ctx, f, cs)
	if err != nil {
		return nil, err
	}
	if waiting, err := busy(); err != nil || len(waiting) > 0 {
		return waiting, err
	}
	if waiting, err := Stage(ctx, c, a, cs, pkgs, schema.Expand, ExpandOwner, true); err != nil || len(waiting) > 0 {
		return waiting, err
	}
	if waiting, err := busy(); err != nil || len(waiting) > 0 {
		return waiting, err
	}
	if waiting, err := Stage(ctx, c, a, cs, pkgs, schema.Promote, PromoteOwner, false); err != nil || len(waiting) > 0 {
		return waiting, err
	}

	// Composing activates each configuration's revision.
	if waiting, err := busy(); err != nil || len(waiting) > 0 {
		return waiting, err
	}
	if err := Compose(ctx, c, a, cs, pkgs); err != nil {
		return nil, err
	}
	if waiting, err := busy(); err != nil || len(waiting) > 0 {
		return waiting, err
	}
	return StartRuntimes(ctx, c, cs, o)
}

// StartRuntimes starts the runtimes of packages that run nothing, by activating
// their revisions. It returns what it waits for.
func StartRuntimes(ctx context.Context, c client.Client, cs []Change, o Options) ([]string, error) {
	var waiting []string
	for _, ch := range cs {
		if !ch.HasRuntime() {
			continue
		}
		// We point a provider's Services before we start its runtime,
		// because once its revision is active we no longer reinstall it.
		if ch.HandOff.Kind == plan.KindProvider && !o.External[ch.HandOff.Kind] {
			found, err := PointProviderServices(ctx, c, o.Namespace, ch.HandOff.Name, ch.Revision.GetName())
			if err != nil {
				return nil, err
			}
			if !found {
				waiting = append(waiting, fmt.Sprintf("waiting for the runtime controller to create the Service of %s", ch.HandOff.Name))
				continue
			}
		}
		if err := SetDesiredState(ctx, c, ch.Revision, v1.PackageRevisionActive); err != nil {
			return nil, err
		}
	}
	return waiting, nil
}

// Busy returns what the supplied active LockRevision waits for before it
// installs packages again, or an empty string if it needn't wait. It waits
// until nothing else activates, contracts schemas, or is next to activate,
// so only one LockRevision applies objects at a time.
func Busy(all []v1alpha1.LockRevision, lr *v1alpha1.LockRevision) string {
	if a := history.Active(all); a == nil || a.GetName() != lr.GetName() {
		return fmt.Sprintf("LockRevision %s is no longer active", lr.GetName())
	}
	if a := history.Activating(all); a != nil {
		return fmt.Sprintf("waiting for LockRevision %s to finish activating", a.GetName())
	}
	if c := history.Contracting(all); c != nil {
		return fmt.Sprintf("waiting for LockRevision %s to finish contracting schemas", c.GetName())
	}
	if n := history.Next(all); n != nil {
		return fmt.Sprintf("waiting for LockRevision %s to activate", n.GetName())
	}
	return ""
}
