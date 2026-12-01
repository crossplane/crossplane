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
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	admv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"

	apiextensionsv1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	apiextensionsv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	apiextensionsv2 "github.com/crossplane/crossplane/apis/v2/apiextensions/v2"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	pkgv1alpha1 "github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/rbac/provider/roles"
)

// State is the part of a control plane's state the package manager is
// responsible for, normalised so it compares equal between runs.
//
// Revision names end in a hash. Normalisation replaces each with a stable name
// derived from what the revision installs, like provider-nop@v0.4.0. See
// revisionNames. It replaces the name wherever it appears, including in
// Deployment, Service and Secret names. State omits UIDs, timestamps,
// resourceVersions and condition messages.
type State struct {
	// Lock is the Lock's packages, sorted by name. It uses the Lock's own
	// types, so it covers every field the Lock has.
	Lock []v1beta1.LockPackage `json:"lock,omitempty"`

	// LockConditions are the Lock's conditions.
	LockConditions []Condition `json:"lockConditions,omitempty"`

	// Packages are the Providers, Configurations, and Functions.
	Packages []Package `json:"packages,omitempty"`

	// Revisions are the ProviderRevisions, ConfigurationRevisions, and
	// FunctionRevisions.
	Revisions []Revision `json:"revisions,omitempty"`

	// Controllers are the controller references of the objects packages
	// install: CRDs, MRDs, XRDs, Compositions, and webhook configurations.
	Controllers []Controlled `json:"controllers,omitempty"`

	// Deployments in Crossplane's namespace.
	Deployments []Deployment `json:"deployments,omitempty"`

	// Services in Crossplane's namespace.
	Services []Service `json:"services,omitempty"`

	// Secrets in Crossplane's namespace that hold TLS certificates for a
	// package's runtime.
	Secrets []Secret `json:"secrets,omitempty"`

	// Requests are the distinct manifest and tag requests the registry served
	// since a scenario started recording them. Nil if it never did.
	Requests []string `json:"requests,omitempty"`

	// Grants are the APIs the RBAC manager lets each provider revision use.
	// Nil unless the scenario runs the RBAC manager.
	Grants []Grant `json:"grants,omitempty"`

	// Fields are the CRD schema fields the scenario observes that exist.
	Fields []string `json:"fields,omitempty"`

	// Overlaps are the providers whose runtimes ran pods of two revisions at
	// once. Nil unless the scenario runs pods.
	Overlaps []string `json:"overlaps,omitempty"`

	// Starts counts how many times the package manager started each
	// revision's runtime, by making the revision active, for revisions it
	// started more than once. An upgrade that aborts starts the old
	// revision's runtime twice: once when it's installed, and again when the
	// package manager restores it.
	Starts map[string]int `json:"starts,omitempty"`

	// LockRevisions are the LockRevisions nothing has superseded, oldest
	// first. Nil unless the package manager uses LockRevisions.
	LockRevisions []LockRevision `json:"lockRevisions,omitempty"`

	// LockRevisionFinalizers are the finalizers on any LockRevision a
	// package manager that doesn't use LockRevisions finds, for example
	// after someone turns LockRevisions off. Nothing would remove them, so
	// they'd stop anyone deleting the LockRevision. Nil for a package manager
	// that uses LockRevisions.
	LockRevisionFinalizers []string `json:"lockRevisionFinalizers,omitempty"`
}

// A Grant is what the RBAC manager lets a provider revision's ServiceAccount
// do: the verbs it may use on each API. It omits subresources.
type Grant struct {
	Revision string      `json:"revision"`
	Rules    []GrantRule `json:"rules"`
}

// A GrantRule is the APIs a provider revision may use with a set of verbs.
type GrantRule struct {
	// Verbs, sorted and separated by commas.
	Verbs string `json:"verbs"`

	// APIs, as <plural>.<group>, or <plural> for the core API group, with
	// the names of the objects the verbs are limited to, if any, like
	// leases.coordination.k8s.io[a,b].
	APIs []string `json:"apis"`
}

// A Condition of an object.
type Condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// A LockRevision summarises a LockRevision. State omits LockRevisions a newer
// one superseded, unless someone is deleting them. They're history that nothing
// acts on, except to return to them, and how many there are depends on whether
// returning to one reuses it.
type LockRevision struct {
	// DesiredState of the LockRevision. It's Inactive until someone
	// approves it.
	DesiredState string `json:"desiredState"`

	// Active is the status of the LockRevision's Active condition.
	Active string `json:"active"`

	// Reason of the LockRevision's Active condition, like Committed or
	// AwaitingApproval.
	Reason string `json:"reason"`

	// Phase activation has reached, while the LockRevision activates. A
	// LockRevision that isn't activating has none: activation either
	// finished it or stopped.
	Phase string `json:"phase,omitempty"`

	// Locks are the revisions the LockRevision locks.
	Locks []string `json:"locks,omitempty"`

	// Deleting is true if someone deleted the LockRevision, and a finalizer
	// keeps it.
	Deleting bool `json:"deleting,omitempty"`
}

// A Package is a Provider, Configuration, or Function.
type Package struct {
	Kind            string      `json:"kind"`
	Name            string      `json:"name"`
	Package         string      `json:"package,omitempty"`
	CurrentRevision string      `json:"currentRevision,omitempty"`
	Conditions      []Condition `json:"conditions,omitempty"`
}

// A Revision is a ProviderRevision, ConfigurationRevision, or
// FunctionRevision. It records the conditions of active revisions only.
// Nothing reads an inactive revision's conditions.
type Revision struct {
	Kind         string      `json:"kind"`
	Name         string      `json:"name"`
	Package      string      `json:"package"`
	DesiredState string      `json:"desiredState"`
	Conditions   []Condition `json:"conditions,omitempty"`
}

// Controlled is an object and its controller.
type Controlled struct {
	// Object is the controlled object's kind and name.
	Object string `json:"object"`

	// Controller is the controller's kind and name, or empty if the object has
	// no controller.
	Controller string `json:"controller,omitempty"`
}

// A Deployment that runs a package.
type Deployment struct {
	Name        string   `json:"name"`
	Image       string   `json:"image"`
	Replicas    int32    `json:"replicas"`
	PullSecrets []string `json:"pullSecrets,omitempty"`
	Controller  string   `json:"controller,omitempty"`
}

// A Service that fronts a package's runtime.
type Service struct {
	Name string `json:"name"`

	// Selects is the revision the Service's selector picks.
	Selects    string `json:"selects,omitempty"`
	Controller string `json:"controller,omitempty"`
}

// A Secret that holds a TLS certificate for a package's runtime.
type Secret struct {
	Name       string `json:"name"`
	Controller string `json:"controller,omitempty"`
}

// Packages and revisions report these conditions. Others are internal to a
// controller.
var (
	packageConditions  = []xpv2.ConditionType{pkgv1.TypeInstalled, pkgv1.TypeHealthy, xpv2.TypeSynced}              //nolint:gochecknoglobals // Treated as a constant.
	revisionConditions = []xpv2.ConditionType{pkgv1.TypeRevisionHealthy, pkgv1.TypeRuntimeHealthy, xpv2.TypeSynced} //nolint:gochecknoglobals // Treated as a constant.
)

// Observe the package manager's state.
func (h *Harness) Observe(ctx context.Context) (State, error) { //nolint:gocognit // Long, but flat.
	c := h.client
	s := State{Requests: h.Registry.Requests()}

	revs := []pkgv1.PackageRevision{}
	for _, l := range []pkgv1.PackageRevisionList{&pkgv1.ProviderRevisionList{}, &pkgv1.ConfigurationRevisionList{}, &pkgv1.FunctionRevisionList{}} {
		if err := c.List(ctx, l); err != nil {
			return State{}, errors.Wrap(err, "cannot list package revisions")
		}
		revs = append(revs, l.GetRevisions()...)
	}

	names := revisionNames(revs)
	norm := func(s string) string { return names.normalise(s) }

	for _, r := range revs {
		rev := Revision{
			Kind:         h.kind(r),
			Name:         norm(r.GetName()),
			Package:      r.GetPackageRevisionSpec().Package,
			DesiredState: string(r.GetPackageRevisionSpec().DesiredState),
		}
		if r.GetPackageRevisionSpec().DesiredState == pkgv1.PackageRevisionActive {
			rev.Conditions = conditions(r, revisionConditions)
		}
		s.Revisions = append(s.Revisions, rev)
	}

	for _, l := range []pkgv1.PackageList{&pkgv1.ProviderList{}, &pkgv1.ConfigurationList{}, &pkgv1.FunctionList{}} {
		if err := c.List(ctx, l); err != nil {
			return State{}, errors.Wrap(err, "cannot list packages")
		}
		for _, p := range l.GetPackages() {
			s.Packages = append(s.Packages, Package{
				Kind:            h.kind(p),
				Name:            p.GetName(),
				Package:         p.GetPackageSpec().Package,
				CurrentRevision: norm(p.GetPackageStatus().CurrentRevision),
				Conditions:      conditions(p, packageConditions),
			})
		}
	}

	lock := &v1beta1.Lock{}
	if err := c.Get(ctx, client.ObjectKey{Name: "lock"}, lock); err != nil {
		return State{}, errors.Wrap(err, "cannot get Lock")
	}
	for _, p := range lock.Packages {
		p.Name = norm(p.Name)
		s.Lock = append(s.Lock, p)
	}
	for _, cd := range lock.Status.Conditions {
		s.LockConditions = append(s.LockConditions, Condition{Type: string(cd.Type), Status: string(cd.Status), Reason: string(cd.Reason)})
	}

	if h.cfg.Pods {
		s.Overlaps = h.Kubelet.Overlaps()
	}

	for rev, n := range h.Starts.Restarts() {
		if s.Starts == nil {
			s.Starts = map[string]int{}
		}
		s.Starts[norm(rev)] = n
	}

	if h.cfg.Set.LockRevisions {
		lrs, err := h.lockRevisions(ctx, norm)
		if err != nil {
			return State{}, err
		}
		s.LockRevisions = lrs
	} else {
		l := &pkgv1alpha1.LockRevisionList{}
		if err := c.List(ctx, l); err != nil {
			return State{}, errors.Wrap(err, "cannot list LockRevisions")
		}
		for _, lr := range l.Items {
			for _, f := range lr.GetFinalizers() {
				if !slices.Contains(s.LockRevisionFinalizers, f) {
					s.LockRevisionFinalizers = append(s.LockRevisionFinalizers, f)
				}
			}
		}
	}

	controller := func(o metav1.Object) string {
		ref := metav1.GetControllerOf(o)
		if ref == nil {
			return ""
		}
		return ref.Kind + "/" + norm(ref.Name)
	}

	installed := []client.ObjectList{
		&extv1.CustomResourceDefinitionList{},
		&apiextensionsv1alpha1.ManagedResourceDefinitionList{},
		&apiextensionsv2.CompositeResourceDefinitionList{},
		&apiextensionsv1.CompositionList{},
		&admv1.ValidatingWebhookConfigurationList{},
		&admv1.MutatingWebhookConfigurationList{},
	}
	for _, l := range installed {
		if err := c.List(ctx, l); err != nil {
			return State{}, errors.Wrap(err, "cannot list objects packages install")
		}
		objs, err := metaObjects(l)
		if err != nil {
			return State{}, err
		}
		for _, o := range objs {
			kind := h.kind(o)
			if kind == "CustomResourceDefinition" && h.coreCRDs[o.GetName()] {
				continue
			}
			s.Controllers = append(s.Controllers, Controlled{Object: kind + "/" + o.GetName(), Controller: controller(o)})
		}
	}

	ds := &appsv1.DeploymentList{}
	if err := c.List(ctx, ds, client.InNamespace(namespace)); err != nil {
		return State{}, errors.Wrap(err, "cannot list Deployments")
	}
	for _, d := range ds.Items {
		dep := Deployment{Name: norm(d.GetName()), Replicas: 1, Controller: controller(&d)}
		if d.Spec.Replicas != nil {
			dep.Replicas = *d.Spec.Replicas
		}
		if len(d.Spec.Template.Spec.Containers) > 0 {
			dep.Image = d.Spec.Template.Spec.Containers[0].Image
		}
		for _, ps := range d.Spec.Template.Spec.ImagePullSecrets {
			dep.PullSecrets = append(dep.PullSecrets, ps.Name)
		}
		s.Deployments = append(s.Deployments, dep)
	}

	svcs := &corev1.ServiceList{}
	if err := c.List(ctx, svcs, client.InNamespace(namespace)); err != nil {
		return State{}, errors.Wrap(err, "cannot list Services")
	}
	for _, svc := range svcs.Items {
		s.Services = append(s.Services, Service{
			Name:       norm(svc.GetName()),
			Selects:    norm(svc.Spec.Selector[pkgv1.LabelRevision]),
			Controller: controller(&svc),
		})
	}

	secrets := &corev1.SecretList{}
	if err := c.List(ctx, secrets, client.InNamespace(namespace)); err != nil {
		return State{}, errors.Wrap(err, "cannot list Secrets")
	}
	for _, sec := range secrets.Items {
		if !strings.HasSuffix(sec.GetName(), pkgv1.TLSServerSecretNameSuffix) && !strings.HasSuffix(sec.GetName(), pkgv1.TLSClientSecretNameSuffix) {
			continue
		}
		// Crossplane's own client certificate, which no package controls.
		if sec.GetName() == coreTLSClientSecret {
			continue
		}
		s.Secrets = append(s.Secrets, Secret{Name: norm(sec.GetName()), Controller: controller(&sec)})
	}

	for _, f := range h.cfg.Fields {
		got, ok, err := h.field(ctx, f)
		if err != nil {
			return State{}, err
		}
		if ok {
			s.Fields = append(s.Fields, got)
		}
	}

	if h.cfg.RBAC {
		g, err := h.grants(ctx, revs, norm)
		if err != nil {
			return State{}, err
		}
		s.Grants = g
	}

	sortState(&s)

	return s, nil
}

// field observes a field of a CRD's schema, named as <crd>/<version>/<path>.
// It returns the name and true if the field exists. A name may end in
// #<keyword>, like #x-kubernetes-list-type, to observe one of the field's
// schema keywords. It then returns the name with =<value> appended, and true,
// if the field sets the keyword.
func (h *Harness) field(ctx context.Context, f string) (string, bool, error) {
	name, keyword, observeKeyword := strings.Cut(f, "#")
	parts := strings.SplitN(name, "/", 3)
	if len(parts) != 3 {
		return "", false, errors.Errorf("invalid field %q", f)
	}
	crd := &extv1.CustomResourceDefinition{}
	if err := h.client.Get(ctx, client.ObjectKey{Name: parts[0]}, crd); err != nil {
		return "", false, errors.Wrapf(client.IgnoreNotFound(err), "cannot get CustomResourceDefinition %s", parts[0])
	}
	for _, v := range crd.Spec.Versions {
		if v.Name != parts[1] || v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
			continue
		}
		s := v.Schema.OpenAPIV3Schema
		for p := range strings.SplitSeq(parts[2], ".") {
			next, ok := s.Properties[p]
			if !ok {
				return "", false, nil
			}
			s = &next
		}
		if !observeKeyword {
			return f, true, nil
		}

		// Read the keyword as the API server serialises it, so any
		// keyword works.
		b, err := json.Marshal(s)
		if err != nil {
			return "", false, errors.Wrapf(err, "cannot marshal the schema of %s", name)
		}
		props := map[string]json.RawMessage{}
		if err := json.Unmarshal(b, &props); err != nil {
			return "", false, errors.Wrapf(err, "cannot unmarshal the schema of %s", name)
		}
		val, ok := props[keyword]
		if !ok {
			return "", false, nil
		}
		str := ""
		if err := json.Unmarshal(val, &str); err != nil {
			// Not a string. Report the keyword's JSON.
			str = string(val)
		}
		return f + "=" + str, true, nil
	}
	return "", false, nil
}

// grants returns the verbs each provider revision's system ClusterRole grants
// on each API.
func (h *Harness) grants(ctx context.Context, revs []pkgv1.PackageRevision, norm func(string) string) ([]Grant, error) {
	var out []Grant
	for _, r := range revs {
		if _, ok := r.(*pkgv1.ProviderRevision); !ok {
			continue
		}
		cr := &rbacv1.ClusterRole{}
		if err := h.client.Get(ctx, client.ObjectKey{Name: roles.SystemClusterRoleName(r.GetName())}, cr); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return nil, errors.Wrap(err, "cannot get ClusterRole")
		}

		out = append(out, Grant{Revision: norm(r.GetName()), Rules: grantRules(cr.Rules)})
	}
	return out, nil
}

// lockRevisions summarises the LockRevisions nothing has superseded, and those
// someone is deleting, oldest first.
func (h *Harness) lockRevisions(ctx context.Context, norm func(string) string) ([]LockRevision, error) {
	l := &pkgv1alpha1.LockRevisionList{}
	if err := h.client.List(ctx, l); err != nil {
		return nil, errors.Wrap(err, "cannot list LockRevisions")
	}
	slices.SortFunc(l.Items, func(a, b pkgv1alpha1.LockRevision) int { return cmp.Compare(a.Spec.Revision, b.Spec.Revision) })

	var out []LockRevision
	for _, lr := range l.Items {
		c := lr.GetCondition(pkgv1alpha1.TypeActive)
		deleting := lr.GetDeletionTimestamp() != nil
		if c.Reason == pkgv1alpha1.ReasonSuperseded && !deleting {
			continue
		}
		s := LockRevision{
			DesiredState: string(lr.Spec.DesiredState),
			Active:       string(c.Status),
			Reason:       string(c.Reason),
			Deleting:     deleting,
		}
		if c.Reason == pkgv1alpha1.ReasonActivating {
			s.Phase = string(lr.Status.Phase)
		}
		for _, p := range lr.Spec.Packages {
			s.Locks = append(s.Locks, norm(p.Revision))
		}
		out = append(out, s)
	}
	return out, nil
}

func sortState(s *State) {
	byType := func(a, b Condition) int { return cmp.Compare(a.Type, b.Type) }
	for i := range s.Packages {
		slices.SortFunc(s.Packages[i].Conditions, byType)
	}
	for i := range s.Revisions {
		slices.SortFunc(s.Revisions[i].Conditions, byType)
	}
	slices.SortFunc(s.Lock, func(a, b v1beta1.LockPackage) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(s.LockConditions, byType)
	slices.SortFunc(s.Packages, func(a, b Package) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(s.Revisions, func(a, b Revision) int { return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name)) })
	slices.SortFunc(s.Controllers, func(a, b Controlled) int { return cmp.Compare(a.Object, b.Object) })
	slices.SortFunc(s.Deployments, func(a, b Deployment) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(s.Services, func(a, b Service) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(s.Secrets, func(a, b Secret) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(s.Grants, func(a, b Grant) int { return cmp.Compare(a.Revision, b.Revision) })
	for i := range s.Grants {
		slices.SortFunc(s.Grants[i].Rules, func(a, b GrantRule) int { return cmp.Compare(a.Verbs, b.Verbs) })
		for j := range s.Grants[i].Rules {
			slices.Sort(s.Grants[i].Rules[j].APIs)
		}
	}
	slices.Sort(s.LockRevisionFinalizers)
	// LockRevisions stay oldest first.
	for i := range s.LockRevisions {
		slices.Sort(s.LockRevisions[i].Locks)
	}
}

type conditioned interface {
	GetCondition(ct xpv2.ConditionType) xpv2.Condition
}

func conditions(o conditioned, types []xpv2.ConditionType) []Condition {
	out := []Condition{}
	for _, t := range types {
		c := o.GetCondition(t)
		if c.Reason == "" && c.LastTransitionTime.IsZero() {
			continue
		}
		out = append(out, Condition{Type: string(c.Type), Status: string(c.Status), Reason: string(c.Reason)})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func metaObjects(l client.ObjectList) ([]client.Object, error) {
	var out []client.Object
	switch l := l.(type) {
	case *extv1.CustomResourceDefinitionList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *apiextensionsv1alpha1.ManagedResourceDefinitionList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *apiextensionsv2.CompositeResourceDefinitionList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *apiextensionsv1.CompositionList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *admv1.ValidatingWebhookConfigurationList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	case *admv1.MutatingWebhookConfigurationList:
		for i := range l.Items {
			out = append(out, &l.Items[i])
		}
	default:
		return nil, errors.Errorf("unsupported list %T", l)
	}
	return out, nil
}

// revisionNames maps each revision's name to its normalised name.
type revisionNameMap map[string]string

// revisionNames derives a stable name for each revision from what it
// installs: its package's name, the identifier (tag or digest) of its source,
// and its runtime config if that isn't the default. For example
// provider-nop@v0.4.0, or provider-nop@v0.4.0+custom. When several revisions
// of a package share a name, the second and later in spec.revision order get
// a suffix like #2.
func revisionNames(revs []pkgv1.PackageRevision) revisionNameMap {
	sorted := slices.Clone(revs)
	slices.SortFunc(sorted, func(a, b pkgv1.PackageRevision) int {
		return cmp.Or(cmp.Compare(a.GetPackageRevisionSpec().Revision, b.GetPackageRevisionSpec().Revision), cmp.Compare(a.GetName(), b.GetName()))
	})

	m := revisionNameMap{}
	seen := map[string]int{}

	for _, r := range sorted {
		id := r.GetPackageRevisionSpec().Package
		if ref, err := name.ParseReference(r.GetPackageRevisionSpec().Package); err == nil {
			id = ref.Identifier()
		}

		// Twelve hex digits are plenty to tell digests apart, and easier to read.
		if d, ok := strings.CutPrefix(id, "sha256:"); ok && len(d) > 12 {
			id = "sha256:" + d[:12]
		}

		n := r.GetLabels()[pkgv1.LabelParentPackage] + "@" + id

		if rr, ok := r.(pkgv1.PackageRevisionWithRuntime); ok {
			if rc := rr.GetPackageRevisionRuntimeSpec().RuntimeConfigReference; rc != nil && rc.Name != "" && rc.Name != "default" {
				n += "+" + rc.Name
			}
		}

		seen[n]++
		if seen[n] > 1 {
			n = fmt.Sprintf("%s#%d", n, seen[n])
		}

		m[r.GetName()] = n
	}

	return m
}

// normalise replaces a revision name, or a revision name followed by a
// suffix like -tls-server, with its normalised name.
func (m revisionNameMap) normalise(s string) string {
	if n, ok := m[s]; ok {
		return n
	}
	// Prefer the longest matching name, in case one revision's name is a
	// prefix of another's.
	best := ""
	for name := range m {
		if strings.HasPrefix(s, name+"-") && len(name) > len(best) {
			best = name
		}
	}
	if best == "" {
		return s
	}
	return m[best] + strings.TrimPrefix(s, best)
}

func (h *Harness) kind(o runtime.Object) string {
	gvk, err := apiutil.GVKForObject(o, h.scheme)
	if err != nil {
		return fmt.Sprintf("%T", o)
	}
	return gvk.Kind
}

// explainLockRevision explains a LockRevision's progress, and why any of its
// changes needs approval.
func explainLockRevision(lr pkgv1alpha1.LockRevision) []string {
	c := lr.GetCondition(pkgv1alpha1.TypeActive)
	out := []string{fmt.Sprintf("LockRevision/%s revision=%d desiredState=%s phase=%s %s=%s %s: %s", lr.GetName(), lr.Spec.Revision, lr.Spec.DesiredState, lr.Status.Phase, c.Type, c.Status, c.Reason, c.Message)}
	for _, ch := range lr.Status.Changes {
		if ch.NeedsApproval == "" {
			continue
		}
		out = append(out, fmt.Sprintf("LockRevision/%s %s/%s %s -> %s needs approval (%s): %v", lr.GetName(), ch.Kind, ch.Name, ch.From, ch.To, ch.NeedsApproval, ch.SchemaChanges))
	}
	return out
}

// Explain returns the message of every package and revision condition that
// isn't True. State omits messages, which differ between implementations, but
// they explain a failing scenario.
func (h *Harness) Explain(ctx context.Context) string {
	var out []string

	explain := func(kind, name string, c xpv2.Condition) {
		if c.Status != corev1.ConditionTrue && c.Message != "" {
			out = append(out, fmt.Sprintf("%s/%s %s=%s %s: %s", kind, name, c.Type, c.Status, c.Reason, c.Message))
		}
	}

	for _, l := range []pkgv1.PackageList{&pkgv1.ProviderList{}, &pkgv1.ConfigurationList{}, &pkgv1.FunctionList{}} {
		if err := h.client.List(ctx, l); err != nil {
			return err.Error()
		}
		for _, p := range l.GetPackages() {
			for _, t := range packageConditions {
				explain(h.kind(p), p.GetName(), p.GetCondition(t))
			}
		}
	}

	for _, l := range []pkgv1.PackageRevisionList{&pkgv1.ProviderRevisionList{}, &pkgv1.ConfigurationRevisionList{}, &pkgv1.FunctionRevisionList{}} {
		if err := h.client.List(ctx, l); err != nil {
			return err.Error()
		}
		for _, r := range l.GetRevisions() {
			for _, t := range revisionConditions {
				explain(h.kind(r), r.GetName(), r.GetCondition(t))
			}
		}
	}

	lock := &v1beta1.Lock{}
	if err := h.client.Get(ctx, client.ObjectKey{Name: "lock"}, lock); err == nil {
		for _, c := range lock.Status.Conditions {
			explain("Lock", "lock", c)
		}
	}

	lrs := &pkgv1alpha1.LockRevisionList{}
	if err := h.client.List(ctx, lrs); err == nil {
		for _, lr := range lrs.Items {
			out = append(out, explainLockRevision(lr)...)
		}
	}

	slices.Sort(out)

	return strings.Join(out, "\n")
}

// grantRules returns the verbs a ClusterRole's rules grant on each API,
// grouped by verbs. Several rules may grant verbs on the same API. A rule that
// grants verbs only on named objects lists the API with their names, like
// leases.coordination.k8s.io[a,b].
func grantRules(rules []rbacv1.PolicyRule) []GrantRule {
	verbs := map[string]map[string]bool{}
	for _, rule := range rules {
		for _, g := range rule.APIGroups {
			for _, res := range rule.Resources {
				if strings.Contains(res, "/") {
					continue
				}
				api := res
				if g != "" {
					api += "." + g
				}
				if len(rule.ResourceNames) > 0 {
					api += "[" + strings.Join(slices.Sorted(slices.Values(rule.ResourceNames)), ",") + "]"
				}
				if verbs[api] == nil {
					verbs[api] = map[string]bool{}
				}
				for _, v := range rule.Verbs {
					verbs[api][v] = true
				}
			}
		}
	}

	apis := map[string][]string{}
	for api, vs := range verbs {
		v := strings.Join(slices.Sorted(maps.Keys(vs)), ",")
		apis[v] = append(apis[v], api)
	}
	out := make([]GrantRule, 0, len(apis))
	for v, as := range apis {
		out = append(out, GrantRule{Verbs: v, APIs: as})
	}
	return out
}
