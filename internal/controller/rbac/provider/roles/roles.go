/*
Copyright 2020 The Crossplane Authors.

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

package roles

import (
	"slices"
	"sort"

	coordinationv1 "k8s.io/api/coordination/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"

	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/grant"
)

const (
	namePrefix       = "crossplane:provider:"
	nameSuffixEdit   = ":aggregate-to-edit"
	nameSuffixView   = ":aggregate-to-view"
	nameSuffixSystem = ":system"

	keyAggregateToCrossplane = "rbac.crossplane.io/aggregate-to-crossplane"
	keyAggregateToAdmin      = "rbac.crossplane.io/aggregate-to-admin"
	keyAggregateToEdit       = "rbac.crossplane.io/aggregate-to-edit"
	keyAggregateToView       = "rbac.crossplane.io/aggregate-to-view"
	keyProviderName          = "rbac.crossplane.io/system"

	valTrue = "true"

	suffixStatus     = "/status"
	suffixFinalizers = "/finalizers"

	pluralEvents     = "events"
	pluralConfigmaps = "configmaps"
	pluralSecrets    = "secrets"
	pluralLeases     = "leases"
)

//nolint:gochecknoglobals // We treat these as constants.
var (
	verbsEdit   = []string{rbacv1.VerbAll}
	verbsView   = []string{"get", "list", "watch"}
	verbsSystem = []string{"get", "list", "watch", "update", "patch", "create"}
	verbsUpdate = []string{"update"}
)

// Extra rules that are granted to all provider pods.
// TODO(negz): Should we require providers to ask for these explicitly? The vast
// majority of providers will need them:
//
// * Secrets for provider credentials and connection secrets.
// * ConfigMaps for leader election.
// * Leases for leader election.
// * Events for debugging.
//
//nolint:gochecknoglobals // We treat this as a constant.
var rulesSystemExtra = []rbacv1.PolicyRule{
	{
		APIGroups: []string{"", coordinationv1.GroupName, "events.k8s.io"},
		Resources: []string{pluralSecrets, pluralConfigmaps, pluralEvents, pluralLeases},
		Verbs:     verbsEdit,
	},
}

// SystemClusterRoleName returns the name of the 'system' cluster role - i.e.
// the role that a provider's ServiceAccount should be bound to.
func SystemClusterRoleName(revisionName string) string {
	return namePrefix + revisionName + nameSuffixSystem
}

// A Resource is a Kubernetes API resource.
type Resource struct {
	// Group is the unversioned API group of this resource.
	Group string

	// Plural is the plural name of this resource.
	Plural string

	// ReadOnly resources may be read, but not written. A provider may
	// read the resources of providers that share a dependency with it.
	ReadOnly bool
}

// RenderClusterRoles returns ClusterRoles for the supplied ProviderRevision.
func RenderClusterRoles(pr *v1.ProviderRevision, rs []Resource) []rbacv1.ClusterRole {
	// Our list of resources has no guaranteed order, so we sort them in order
	// to ensure we don't reorder our RBAC rules on each update.
	sort.Slice(rs, func(i, j int) bool {
		return rs[i].Plural+rs[i].Group < rs[j].Plural+rs[j].Group
	})

	// A provider that may write a resource needs no separate grant to read
	// it.
	writable := make(map[Resource]bool)
	for _, r := range rs {
		if !r.ReadOnly {
			writable[r] = true
		}
	}

	groups := make([]string, 0) // Allows deterministic iteration over groups.

	resources := make(map[string][]string) // Resources by group.
	finalizers := make(map[string][]string)

	readGroups := make([]string, 0)
	readResources := make(map[string][]string)

	for _, r := range rs {
		// Keep built-in APIs and wildcard selectors out of generated grants.
		if !grant.Permitted(r.Group, r.Plural) {
			continue
		}

		if r.ReadOnly {
			if writable[Resource{Group: r.Group, Plural: r.Plural}] {
				continue
			}
			if _, ok := readResources[r.Group]; !ok {
				readGroups = append(readGroups, r.Group)
			}
			if !slices.Contains(readResources[r.Group], r.Plural) {
				readResources[r.Group] = append(readResources[r.Group], r.Plural)
			}
			continue
		}

		if _, ok := resources[r.Group]; !ok {
			resources[r.Group] = make([]string, 0)
			groups = append(groups, r.Group)
		}

		if !slices.Contains(resources[r.Group], r.Plural) {
			resources[r.Group] = append(resources[r.Group], r.Plural, r.Plural+suffixStatus)
			finalizers[r.Group] = append(finalizers[r.Group], r.Plural+suffixFinalizers)
		}
	}

	rules := make([]rbacv1.PolicyRule, 0, len(groups))
	for _, g := range groups {
		rules = append(rules, rbacv1.PolicyRule{
			APIGroups: []string{g},
			Resources: resources[g],
		})
	}

	// Provider pods may create Kubernetes secrets containing managed resource connection details.
	// These secrets are controlled (in the owner reference sense) by the managed resource.
	// Crossplane needs permission to set finalizers on managed resources in order to create secrets
	// that block their deletion when the OwnerReferencesPermissionEnforcement admission controller is enabled.
	// Scope finalizer access to each owned resource, rather than all resources
	// in its group (which may include unrelated CRDs).
	rulesFinalizers := make([]rbacv1.PolicyRule, 0, len(groups))
	for _, g := range groups {
		rulesFinalizers = append(rulesFinalizers, rbacv1.PolicyRule{
			APIGroups: []string{g}, Resources: finalizers[g], Verbs: verbsUpdate,
		})
	}

	rulesRead := make([]rbacv1.PolicyRule, 0, len(readGroups))
	for _, g := range readGroups {
		rulesRead = append(rulesRead, rbacv1.PolicyRule{
			APIGroups: []string{g}, Resources: readResources[g], Verbs: verbsView,
		})
	}

	edit := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: namePrefix + pr.GetName() + nameSuffixEdit,
			Labels: map[string]string{
				// Edit rules aggregate to the Crossplane ClusterRole too.
				// Crossplane needs access to reconcile all composite resources
				// and composite resource claims.
				keyAggregateToCrossplane: valTrue,

				// Edit rules aggregate to admin too. Currently edit and admin
				// differ only in their base roles.
				keyAggregateToAdmin: valTrue,

				keyAggregateToEdit: valTrue,
			},
		},
		Rules: withVerbs(rules, verbsEdit),
	}

	view := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: namePrefix + pr.GetName() + nameSuffixView,
			Labels: map[string]string{
				keyAggregateToView: valTrue,
			},
		},
		Rules: withVerbs(rules, verbsView),
	}

	// The 'system' RBAC role does not aggregate; it is intended to be bound
	// directly to the service account the provider runs as. Only it grants
	// read-only resources. Users and Crossplane get them from the roles of
	// the provider that defines them.
	system := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{
			Name: SystemClusterRoleName(pr.GetName()),
			Labels: map[string]string{
				keyProviderName: pr.GetName(),
			},
		},
		Rules: slices.Concat(withVerbs(rules, verbsSystem), rulesFinalizers, rulesRead, rulesSystemExtra),
	}

	if pkgmetav1.CapabilitiesContainFuzzyMatch(pr.Status.Capabilities, pkgmetav1.ProviderCapabilitySafeStart) {
		// For SafeStart to work, the system role needs to be able to View CRDs.
		system.Rules = append(system.Rules, withVerbs([]rbacv1.PolicyRule{{
			APIGroups: []string{"apiextensions.k8s.io"},
			Resources: []string{"customresourcedefinitions"},
		}}, verbsView)...)
	}

	// Always apply roles to revoke stale derived grants. Fixed system rules
	// let providers start and SafeStart providers watch for their first CRD.
	roles := []rbacv1.ClusterRole{*edit, *view, *system}
	for i := range roles {
		ref := meta.AsController(meta.TypedReferenceTo(pr, v1.ProviderRevisionGroupVersionKind))
		roles[i].SetOwnerReferences([]metav1.OwnerReference{ref})
	}

	return roles
}

func withVerbs(r []rbacv1.PolicyRule, verbs []string) []rbacv1.PolicyRule {
	if len(r) == 0 {
		return nil
	}
	verbal := make([]rbacv1.PolicyRule, len(r))
	for i := range r {
		verbal[i] = r[i]
		verbal[i].Verbs = verbs
	}

	return verbal
}
