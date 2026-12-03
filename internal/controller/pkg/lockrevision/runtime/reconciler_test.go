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

package runtime

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
	xpkgfake "github.com/crossplane/crossplane-runtime/v2/pkg/xpkg/fake"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	pkgmetav1 "github.com/crossplane/crossplane/apis/v2/pkg/meta/v1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1alpha1"
	"github.com/crossplane/crossplane/apis/v2/pkg/v1beta1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/deployment"
)

var (
	errBoom     = errors.New("boom")
	errConflict = kerrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "rev-1", errBoom)
)

const (
	namespace = "crossplane-system"
	coreSA    = "crossplane"
	digest    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

// A cluster serves objects to a reconciler, and records what it writes.
type cluster struct {
	objects []client.Object
	pods    []corev1.Pod

	// deployment is the status the Deployment controller reports for
	// every Deployment the reconciler applies.
	deployment appsv1.DeploymentStatus

	// Errors to return. getErr and listErr are keyed by the Go type name of
	// the object or list, like ServiceAccount or PodList.
	getErr    map[string]error
	listErr   map[string]error
	createErr error
	updateErr error
	deleteErr error
	applyErr  error
	statusErr error
}

// writes the reconciler made. An applied Deployment is summarised, because the
// deployment package builds it. Secrets omit their data, which holds generated
// certificates.
type writes struct {
	Deployment     *runtimeDeployment
	Services       []*corev1.Service
	ServiceAccount *corev1.ServiceAccount
	Secrets        []*corev1.Secret
	Deleted        []client.Object
	Status         client.Object

	// Events are the type and reason of each event the reconciler emits.
	Events []string
}

// A runtimeDeployment is what the runtime controller decides about a
// runtime's Deployment. The deployment package builds the rest.
type runtimeDeployment struct {
	Name             string
	Image            string
	Replicas         *int32
	ImagePullSecrets []corev1.LocalObjectReference
	ServiceAccount   string
	Strategy         appsv1.DeploymentStrategy
}

// stopFirst is how a provider's Deployment rolls out by default: it stops
// every old pod before it starts a new one.
var stopFirst = appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}

func typeName(o any) string {
	return reflect.TypeOf(o).Elem().Name()
}

func (c *cluster) client(w *writes) *test.MockClient {
	return &test.MockClient{
		MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			if err := c.getErr[typeName(obj)]; err != nil {
				return err
			}
			for _, o := range c.objects {
				if reflect.TypeOf(o) != reflect.TypeOf(obj) || o.GetName() != key.Name || o.GetNamespace() != key.Namespace {
					continue
				}
				reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(o.DeepCopyObject()).Elem())
				return nil
			}
			return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
		},
		MockList: func(_ context.Context, l client.ObjectList, opts ...client.ListOption) error {
			if err := c.listErr[typeName(l)]; err != nil {
				return err
			}
			lo := &client.ListOptions{}
			lo.ApplyOptions(opts)
			switch l := l.(type) {
			case *v1alpha1.LockRevisionList:
				for _, o := range c.objects {
					if lr, ok := o.(*v1alpha1.LockRevision); ok {
						l.Items = append(l.Items, *lr)
					}
				}
			case *v1.ProviderRevisionList:
				for _, o := range c.objects {
					if r, ok := o.(*v1.ProviderRevision); ok && lo.LabelSelector.Matches(labels.Set(r.GetLabels())) {
						l.Items = append(l.Items, *r)
					}
				}
			case *extv1alpha1.ManagedResourceDefinitionList:
				for _, o := range c.objects {
					if m, ok := o.(*extv1alpha1.ManagedResourceDefinition); ok {
						l.Items = append(l.Items, *m)
					}
				}
			case *corev1.PodList:
				for _, p := range c.pods {
					if p.GetNamespace() == lo.Namespace && lo.LabelSelector.Matches(labels.Set(p.GetLabels())) {
						l.Items = append(l.Items, p)
					}
				}
			default:
				return errors.Errorf("unexpected list %T", l)
			}
			return nil
		},
		MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
			w.record(obj)
			return c.createErr
		},
		MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
			w.record(obj)
			return c.updateErr
		},
		MockDelete: func(_ context.Context, obj client.Object, _ ...client.DeleteOption) error {
			w.Deleted = append(w.Deleted, obj.DeepCopyObject().(client.Object))
			return c.deleteErr
		},
		MockStatusPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
			u, ok := obj.(*unstructured.Unstructured)
			if !ok {
				return errors.Errorf("applied status of %T, not an unstructured object", obj)
			}
			o, err := scheme.New(u.GroupVersionKind())
			if err != nil {
				return err
			}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, o); err != nil {
				return err
			}
			w.Status = o.(client.Object)
			return c.statusErr
		},
		MockScheme: func() *runtime.Scheme { return scheme },
	}
}

// scheme knows Crossplane's package types.
var scheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	if err := v1.AddToScheme(s); err != nil {
		panic(err)
	}
	return s
}()

// A recorder records the type and reason of each event a reconciler emits.
type recorder struct{ w *writes }

func (r recorder) Event(_ runtime.Object, e event.Event) {
	r.w.Events = append(r.w.Events, string(e.Type)+" "+string(e.Reason))
}

func (r recorder) WithAnnotations(_ ...string) event.Recorder { return r }

// record a created or updated object.
func (w *writes) record(obj client.Object) {
	switch o := obj.(type) {
	case *corev1.ServiceAccount:
		w.ServiceAccount = o.DeepCopy()
	case *corev1.Secret:
		s := o.DeepCopy()
		s.Data = nil
		w.Secrets = append(w.Secrets, s)
	}
}

// applier records the objects a reconciler applies, and reports the
// cluster's Deployment status for any Deployment, as the API server and the
// Deployment controller would.
func (c *cluster) applier(w *writes) ApplyFn {
	return func(_ context.Context, o client.Object) error {
		switch o := o.(type) {
		case *appsv1.Deployment:
			w.Deployment = &runtimeDeployment{
				Name:             o.GetName(),
				Image:            o.Spec.Template.Spec.Containers[0].Image,
				Replicas:         o.Spec.Replicas,
				ImagePullSecrets: o.Spec.Template.Spec.ImagePullSecrets,
				ServiceAccount:   o.Spec.Template.Spec.ServiceAccountName,
				Strategy:         o.Spec.Strategy,
			}
			o.SetGeneration(1)
			o.Status = c.deployment
		case *corev1.Service:
			w.Services = append(w.Services, o.DeepCopy())
		}
		return c.applyErr
	}
}

type revisionModifier func(r v1.PackageRevisionWithRuntime)

func withDesiredState(s v1.PackageRevisionDesiredState) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.GetPackageRevisionSpec().DesiredState = s }
}

func withGeneration(g int64) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.SetGeneration(g) }
}

func withDigest(d string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) {
		meta.AddAnnotations(r, map[string]string{v1alpha1.AnnotationDigest: d})
	}
}

func withPackage(pkg string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.GetPackageRevisionSpec().Package = pkg }
}

func withResolvedPackage(pkg string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.GetPackageRevisionStatus().ResolvedPackage = pkg }
}

func withCapabilities(cs ...string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.GetPackageRevisionStatus().Capabilities = cs }
}

func withImageConfigRefs(refs ...v1.ImageConfigRef) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.GetPackageRevisionStatus().AppliedImageConfigRefs = refs }
}

func withRuntimeConfig(name string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) {
		r.GetPackageRevisionRuntimeSpec().RuntimeConfigReference = &v1.RuntimeConfigReference{Name: name}
	}
}

func withTLSSecretNames(server, client *string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) {
		r.GetPackageRevisionRuntimeStatus().TLSServerSecretName = server
		r.GetPackageRevisionRuntimeStatus().TLSClientSecretName = client
	}
}

func withConditions(cs ...xpv2.Condition) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.SetConditions(cs...) }
}

func withEndpoint(e string) revisionModifier {
	return func(r v1.PackageRevisionWithRuntime) { r.(*v1.FunctionRevision).Status.Endpoint = e }
}

// providerRevision returns an active revision of provider-a, pinned to a
// digest, whose package the revision controller resolved.
func providerRevision(mods ...revisionModifier) *v1.ProviderRevision {
	r := &v1.ProviderRevision{
		TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   "rev-1",
			UID:    "rev-uid",
			Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
		},
	}
	for _, m := range append([]revisionModifier{
		withDesiredState(v1.PackageRevisionActive),
		withPackage("xpkg.example.io/org/provider-a:v1.0.0"),
		withResolvedPackage("xpkg.example.io/org/provider-a:v1.0.0"),
	}, mods...) {
		m(r)
	}
	return r
}

// functionRevision returns an active revision of function-a, pinned to a
// digest, whose package the revision controller resolved.
func functionRevision(mods ...revisionModifier) *v1.FunctionRevision {
	r := &v1.FunctionRevision{
		TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
		ObjectMeta: metav1.ObjectMeta{
			Name:   "rev-1",
			UID:    "rev-uid",
			Labels: map[string]string{v1.LabelParentPackage: "function-a"},
		},
	}
	for _, m := range append([]revisionModifier{
		withDesiredState(v1.PackageRevisionActive),
		withPackage("xpkg.example.io/org/function-a:v1.0.0"),
		withResolvedPackage("xpkg.example.io/org/function-a:v1.0.0"),
	}, mods...) {
		m(r)
	}
	return r
}

// providerStatus returns the parts of revision rev-1 of provider-a the runtime
// controller applies: its kind, its name, and the supplied status.
func providerStatus(mods ...revisionModifier) *v1.ProviderRevision {
	r := &v1.ProviderRevision{
		TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
		ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
	}
	for _, m := range mods {
		m(r)
	}
	return r
}

// functionStatus returns the parts of revision rev-1 of function-a the runtime
// controller applies: its kind, its name, and the supplied status.
func functionStatus(mods ...revisionModifier) *v1.FunctionRevision {
	r := &v1.FunctionRevision{
		TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
		ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
	}
	for _, m := range mods {
		m(r)
	}
	return r
}

// controlledBy returns an owner reference that makes revision rev-1 the
// controller.
func controlledBy(kind string) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion:         "pkg.crossplane.io/v1",
		Kind:               kind,
		Name:               "rev-1",
		UID:                "rev-uid",
		Controller:         new(true),
		BlockOwnerDeletion: new(true),
	}}
}

// newCA returns the PEM encoded key and certificate of a certificate
// authority, like the one Crossplane's TLS initializer creates.
func newCA(t *testing.T) (key, cert []byte) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("cannot generate CA key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now(),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatalf("cannot create CA certificate: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// noImageConfigs returns an ImageConfig store that finds no runtime
// ImageConfig.
func noImageConfigs() xpkg.ConfigStore {
	return &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)}
}

func TestReconcile(t *testing.T) {
	caKey, caCert := newCA(t)

	available := appsv1.DeploymentStatus{
		ObservedGeneration: 1,
		Conditions:         []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
	}
	unavailable := appsv1.DeploymentStatus{
		ObservedGeneration: 1,
		Conditions: []appsv1.DeploymentCondition{{
			Type:    appsv1.DeploymentAvailable,
			Status:  corev1.ConditionFalse,
			Message: "Deployment does not have minimum availability.",
		}},
	}
	defaultConfig := &v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	core := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}}
	// pinned locks revision rev-1 of provider-a and of function-a to the
	// digest.
	pinned := &v1alpha1.LockRevision{
		ObjectMeta: metav1.ObjectMeta{Name: "lock-1"},
		Spec: v1alpha1.LockRevisionSpec{Revision: 1, Packages: []v1alpha1.LockedPackage{
			{Kind: v1.ProviderKind, Name: "provider-a", Revision: "rev-1", Digest: digest},
			{Kind: v1.FunctionKind, Name: "function-a", Revision: "rev-1", Digest: digest},
		}},
	}
	providerSA := &corev1.ServiceAccount{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", OwnerReferences: controlledBy("ProviderRevision")},
	}
	providerTLS := withTLSSecretNames(new("provider-a-tls-server"), new("provider-a-tls-client"))
	// providerPod returns a pod of a revision of provider-a with the supplied
	// number of containers.
	providerPod := func(rev string, phase corev1.PodPhase, containers int, cs ...corev1.ContainerStatus) corev1.Pod {
		return corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      rev + "-abc",
				Labels:    map[string]string{v1.LabelRevision: rev, v1.LabelProvider: "provider-a"},
			},
			Spec:   corev1.PodSpec{Containers: make([]corev1.Container, containers)},
			Status: corev1.PodStatus{Phase: phase, ContainerStatuses: cs},
		}
	}
	running := corev1.ContainerStatus{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	waiting := corev1.ContainerStatus{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}}
	mrd := func(state extv1alpha1.ManagedResourceDefinitionState) *extv1alpha1.ManagedResourceDefinition {
		m := &extv1alpha1.ManagedResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.org", OwnerReferences: controlledBy("ProviderRevision")}}
		m.Spec.State = state
		return m
	}
	controlledDeployment := func(kind string) *appsv1.Deployment {
		return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", UID: "deploy-uid", OwnerReferences: controlledBy(kind)}}
	}

	type params struct {
		newRev  func() v1.PackageRevisionWithRuntime
		cluster cluster
		config  xpkg.ConfigStore
	}
	type want struct {
		result reconcile.Result
		err    error
		writes writes
	}

	cases := map[string]struct {
		reason string
		params params
		want   want
	}{
		"RevisionNotFound": {
			reason: "A revision that no longer exists needs nothing.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
			},
		},
		"GetRevisionError": {
			reason: "We should return an error if we can't get the revision.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{getErr: map[string]error{"ProviderRevision": errBoom}},
			},
			want: want{err: cmpopts.AnyError},
		},
		"Paused": {
			reason: "A paused revision's runtime is left alone.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(func(r v1.PackageRevisionWithRuntime) {
					meta.AddAnnotations(r, map[string]string{meta.AnnotationKeyReconciliationPaused: "true"})
				})}},
			},
		},
		"Deleted": {
			reason: "A deleted revision's runtime is left to garbage collection.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(func(r v1.PackageRevisionWithRuntime) {
					r.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
					r.SetFinalizers([]string{"someone"})
				})}},
			},
		},
		"ProviderHealthy": {
			reason: "An active provider revision's runtime should run the digest the package manager pinned, at its resolved location, and be healthy once its Deployment is available. The runtime controller applies only the status it owns, not the revision controller's condition or fields.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(
							withResolvedPackage("mirror.example.io/org/provider-a:v1.0.0"),
							withImageConfigRefs(v1.ImageConfigRef{Name: "rewrite-ic", Reason: v1.ImageConfigReasonRewrite}),
							withConditions(v1.RevisionHealthy()),
						),
						defaultConfig,
						core,
						pinned,
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "mirror.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"RuntimeConfigStrategy": {
			reason: "A provider's Deployment should roll out as its DeploymentRuntimeConfig says, if it says.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(
							withResolvedPackage("mirror.example.io/org/provider-a:v1.0.0"),
							withConditions(v1.RevisionHealthy()),
						),
						&v1beta1.DeploymentRuntimeConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "default"},
							Spec: v1beta1.DeploymentRuntimeConfigSpec{DeploymentTemplate: &v1beta1.DeploymentTemplate{
								Spec: &appsv1.DeploymentSpec{Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}},
							}},
						},
						core,
						pinned,
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "mirror.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"RuntimeImageConfig": {
			reason: "A runtime ImageConfig should choose the revision's DeploymentRuntimeConfig, and be recorded. A ServiceAccount the DeploymentRuntimeConfig names should be owned, not controlled, by the revision.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(withRuntimeConfig("default")),
						&v1beta1.DeploymentRuntimeConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "custom"},
							Spec: v1beta1.DeploymentRuntimeConfigSpec{ServiceAccountTemplate: &v1beta1.ServiceAccountTemplate{
								Metadata: &v1beta1.ObjectMeta{Name: new("shared-sa")},
							}},
						},
						core,
						pinned,
					},
					deployment: available,
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
					return "runtime-ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "custom"}}, nil
				}},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "shared-sa",
					Strategy:       stopFirst,
				},
				ServiceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "shared-sa",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion: "pkg.crossplane.io/v1",
							Kind:       "ProviderRevision",
							Name:       "rev-1",
							UID:        "rev-uid",
						}},
					},
				},
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"RuntimeImageConfigError": {
			reason: "An active revision's runtime is unhealthy if we can't look up the ImageConfig that chooses its runtime config.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
					return "", nil, errBoom
				}},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot get runtime config: cannot look up the runtime ImageConfig for xpkg.example.io/org/provider-a:v1.0.0: boom")),
				)},
			},
		},
		"RuntimeConfigNotFound": {
			reason: "An active revision's runtime is unhealthy if its DeploymentRuntimeConfig doesn't exist.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), core, pinned}},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage(`cannot get runtime config: cannot get DeploymentRuntimeConfig default:  "default" not found`)),
				)},
			},
		},
		"WaitForResolvedPackage": {
			reason: "We wait to run a revision's runtime until the revision controller resolves its package.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(withResolvedPackage("")), defaultConfig, core, pinned}},
			},
			want: want{writes: writes{Status: providerStatus(
				providerTLS,
				withConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package")),
			)}},
		},
		"WaitForDigest": {
			reason: "We never run a tag. We wait until a LockRevision pins the revision to a digest. A digest annotation on the revision doesn't pin it, because anyone who can update the revision can change it.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{
					providerRevision(withDigest(digest)),
					defaultConfig,
					core,
				}},
			},
			want: want{writes: writes{Status: providerStatus(
				providerTLS,
				withConditions(v1.RuntimeUnknownHealth().WithMessage("Waiting for a LockRevision to pin the revision to a digest")),
			)}},
		},
		"ListLockRevisionsError": {
			reason: "We should return an error if we can't list the LockRevisions that pin the revision to a digest.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}, listErr: map[string]error{"LockRevisionList": errBoom}},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot list LockRevisions: boom")),
				)},
			},
		},
		"HealthyRuntimeError": {
			reason: "An error reconciling a healthy runtime doesn't stop it, so we return the error and emit a Warning event without reporting the runtime unhealthy. Activation waits for a runtime to stay healthy, and reporting a transient error would restart that wait.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(withGeneration(1), withConditions(v1.RuntimeHealthy().WithObservedGeneration(1), v1.RuntimeActive().WithObservedGeneration(1))), defaultConfig, core, pinned}, listErr: map[string]error{"LockRevisionList": errBoom}},
			},
			want: want{err: cmpopts.AnyError, writes: writes{Events: []string{"Warning RunRuntime"}}},
		},
		"DigestReference": {
			reason: "A revision no LockRevision locks, whose package reference is a digest, runs that digest.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(

							withPackage("xpkg.example.io/org/provider-a@"+digest),
							withResolvedPackage("xpkg.example.io/org/provider-a@"+digest),
						),
						defaultConfig,
						core,
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(

					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"InvalidPackage": {
			reason: "An active revision's runtime is unhealthy if we can't parse its package reference.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(withPackage("not a reference")), defaultConfig, core, pinned}},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage(`cannot determine runtime image: cannot parse the revision's package: cannot parse package reference "not a reference": could not parse reference: not a reference`)),
				)},
			},
		},
		"TLSSecretNamesFromSpec": {
			reason: "A revision whose spec names its TLS Secrets should use them.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(func(r v1.PackageRevisionWithRuntime) {
							r.GetPackageRevisionRuntimeSpec().TLSServerSecretName = new("custom-server")
							r.GetPackageRevisionRuntimeSpec().TLSClientSecretName = new("custom-client")
						}),
						defaultConfig,
						core,
						pinned,
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					withTLSSecretNames(new("custom-server"), new("custom-client")),
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"ProviderUnavailable": {
			reason: "A runtime whose Deployment isn't available is unhealthy, and we check on it again.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}, deployment: unavailable},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability.")),
					),
				},
			},
		},
		"ProviderAvailableAtOldGeneration": {
			reason: "A runtime whose Deployment the Deployment controller hasn't observed since we applied it isn't healthy yet.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(), defaultConfig, core, pinned},
					deployment: appsv1.DeploymentStatus{
						Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionTrue}},
					},
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: ")),
					),
				},
			},
		},
		"ProviderNoAvailableCondition": {
			reason: "A runtime whose Deployment has no Available condition is unhealthy.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 has no Available condition yet")),
					),
				},
			},
		},
		"ProviderStandby": {
			reason: "A provider that can hand off safely, whose runtime's pods have all started, is on standby. Pods of other revisions don't count.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff)), defaultConfig, core, pinned},
					pods:       []corev1.Pod{providerPod("rev-1", corev1.PodRunning, 1, running), providerPod("rev-0", corev1.PodRunning, 1, waiting)},
					deployment: unavailable,
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over")),
					),
				},
			},
		},
		"ProviderStandbyPodsNotStarted": {
			reason: "A provider that can hand off safely isn't on standby until all its runtime's containers have started.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff)), defaultConfig, core, pinned},
					pods:       []corev1.Pod{providerPod("rev-1", corev1.PodRunning, 2, running, waiting)},
					deployment: unavailable,
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability.")),
					),
				},
			},
		},
		"ProviderPendingPodNotStandby": {
			reason: "A provider that can hand off safely isn't on standby while its pod is pending, for example because nothing has scheduled it, even though no container has failed to start.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff)), defaultConfig, core, pinned},
					pods:       []corev1.Pod{providerPod("rev-1", corev1.PodPending, 1)},
					deployment: unavailable,
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability.")),
					),
				},
			},
		},
		"ProviderTerminatingPodNotStandby": {
			reason: "A provider that can hand off safely isn't on standby if its only running pod is being deleted.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff)), defaultConfig, core, pinned},
					pods: []corev1.Pod{func() corev1.Pod {
						p := providerPod("rev-1", corev1.PodRunning, 1, running)
						p.SetDeletionTimestamp(&metav1.Time{Time: time.Now()})
						return p
					}()},
					deployment: unavailable,
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability.")),
					),
				},
			},
		},
		"ProviderEvictedPodStandby": {
			reason: "A provider that can hand off safely is on standby once a pod has started, even if an earlier pod was evicted and remains, failed.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff)), defaultConfig, core, pinned},
					pods: []corev1.Pod{
						func() corev1.Pod {
							p := providerPod("rev-1", corev1.PodFailed, 1)
							p.SetName("rev-1-evicted")
							p.Status.Reason = "Evicted"
							return p
						}(),
						providerPod("rev-1", corev1.PodRunning, 1, running),
					},
					deployment: unavailable,
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over")),
					),
				},
			},
		},
		"ProviderStandbyListPodsError": {
			reason: "We should return an error if we can't list a provider's pods to see whether it's on standby. Its Deployment isn't available, so we report it unhealthy even if it was healthy.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeHandoff), withGeneration(1), withConditions(v1.RuntimeHealthy().WithObservedGeneration(1))), defaultConfig, core, pinned},
					listErr:    map[string]error{"PodList": errBoom},
					deployment: unavailable,
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events: []string{"Warning RunRuntime"},
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot determine whether runtime is on standby: cannot list runtime pods: boom")),
					),
				},
			},
		},
		"ProviderAwaitingActivation": {
			reason: "A safe-start provider whose MRDs are all inactive, and whose runtime has never been active, should be scaled to zero and healthy.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeStart)), defaultConfig, core, pinned, mrd(extv1alpha1.ManagedResourceDefinitionInactive)},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(0)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					providerTLS,
					withConditions(
						v1.RuntimeHealthy(),
						v1.RuntimeAwaitingActivation().WithMessage("Package runtime is scaled to zero; awaiting the first ManagedResourceDefinition to be activated"),
					),
				),
			}},
		},
		"ProviderMRDActive": {
			reason: "A safe-start provider runs once one of its MRDs is active.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:    []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeStart)), defaultConfig, core, pinned, mrd(extv1alpha1.ManagedResourceDefinitionActive)},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"ProviderWasActive": {
			reason: "A safe-start provider whose runtime was ever active keeps running, even if no MRD is active.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeStart), withConditions(v1.RuntimeActive())),
						defaultConfig,
						core,
						pinned,
						mrd(extv1alpha1.ManagedResourceDefinitionInactive),
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: providerSA,
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"ListMRDsError": {
			reason: "We should return an error if we can't list MRDs to see whether a safe-start provider awaits activation.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withCapabilities(pkgmetav1.ProviderCapabilitySafeStart)), defaultConfig, core, pinned},
					listErr: map[string]error{"ManagedResourceDefinitionList": errBoom},
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot determine whether runtime awaits activation: cannot list ManagedResourceDefinitions: boom")),
				)},
			},
		},
		"CoreServiceAccountError": {
			reason: "We should return an error if we can't get Crossplane's ServiceAccount, whose pull secrets the runtime uses.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(), defaultConfig, pinned},
					getErr:  map[string]error{"ServiceAccount": errBoom},
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot get Crossplane's ServiceAccount: boom")),
				)},
			},
		},
		"PullSecrets": {
			reason: "A runtime's ServiceAccount pulls with Crossplane's pull secrets, and its Deployment with the one an ImageConfig sets.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						pinned,
						providerRevision(withImageConfigRefs(v1.ImageConfigRef{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret})),
						defaultConfig,
						&corev1.ServiceAccount{
							ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: coreSA},
							ImagePullSecrets: []corev1.LocalObjectReference{{Name: "core-pull"}},
						},
						&v1beta1.ImageConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "pull-ic"},
							Spec: v1beta1.ImageConfigSpec{Registry: &v1beta1.RegistryConfig{Authentication: &v1beta1.RegistryAuthentication{
								PullSecretRef: corev1.LocalObjectReference{Name: "ic-pull"},
							}}},
						},
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:             "rev-1",
					Image:            "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:         new(int32(1)),
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "ic-pull"}},
					ServiceAccount:   "rev-1",
					Strategy:         stopFirst,
				},
				ServiceAccount: &corev1.ServiceAccount{
					TypeMeta:         metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", OwnerReferences: controlledBy("ProviderRevision")},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "core-pull"}},
				},
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"GetImageConfigError": {
			reason: "We should return an error if we can't get the ImageConfig that sets a revision's pull secret.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(withImageConfigRefs(v1.ImageConfigRef{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret})),
						defaultConfig,
						core,
						pinned,
					},
					getErr: map[string]error{"ImageConfig": errBoom},
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning RunRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot get the pull secret ImageConfig sets: cannot get ImageConfig pull-ic: boom")),
				)},
			},
		},
		"UserManagedServiceAccount": {
			reason: "A runtime whose DeploymentRuntimeConfig sets the Deployment's ServiceAccount uses one a user manages, which we don't write.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						providerRevision(withRuntimeConfig("custom")),
						&v1beta1.DeploymentRuntimeConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "custom"},
							Spec: v1beta1.DeploymentRuntimeConfigSpec{DeploymentTemplate: &v1beta1.DeploymentTemplate{
								Spec: &appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{ServiceAccountName: "users-sa"}}},
							}},
						},
						core,
						pinned,
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "users-sa",
					Strategy:       stopFirst,
				},
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"ExistingServiceAccount": {
			reason: "A runtime's existing ServiceAccount keeps the labels and pull secrets other controllers add.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{
						pinned,
						providerRevision(),
						defaultConfig,
						&corev1.ServiceAccount{
							ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: coreSA},
							ImagePullSecrets: []corev1.LocalObjectReference{{Name: "core-pull"}},
						},
						&corev1.ServiceAccount{
							ObjectMeta: metav1.ObjectMeta{
								Namespace:       namespace,
								Name:            "rev-1",
								Labels:          map[string]string{"someone": "else"},
								OwnerReferences: controlledBy("ProviderRevision"),
							},
							ImagePullSecrets: []corev1.LocalObjectReference{{Name: "added-by-someone"}},
						},
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
					Strategy:       stopFirst,
				},
				ServiceAccount: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:       namespace,
						Name:            "rev-1",
						Labels:          map[string]string{"someone": "else"},
						OwnerReferences: controlledBy("ProviderRevision"),
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "added-by-someone"}, {Name: "core-pull"}},
				},
				Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"ApplyServiceAccountError": {
			reason: "We should return an error if we can't create a runtime's ServiceAccount.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}, createErr: errBoom},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events:         []string{"Warning RunRuntime"},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot apply runtime ServiceAccount: cannot create ServiceAccount: boom")),
					),
				},
			},
		},
		"ApplyDeploymentError": {
			reason: "We should return an error if we can't apply a runtime's Deployment.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}, applyErr: errBoom},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events: []string{"Warning RunRuntime"},
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot apply runtime Deployment: boom")),
					),
				},
			},
		},
		"ApplyDeploymentConflict": {
			reason: "A conflict applying a runtime's Deployment means we read a stale object. We should try again without reporting the runtime unhealthy.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(), defaultConfig, core, pinned}, applyErr: errConflict},
			},
			want: want{
				err: errConflict,
				writes: writes{
					Deployment: &runtimeDeployment{
						Name:           "rev-1",
						Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
						Replicas:       new(int32(1)),
						ServiceAccount: "rev-1",
						Strategy:       stopFirst,
					},
					ServiceAccount: providerSA,
				},
			},
		},
		"FunctionHealthy": {
			reason: "An active function revision's runtime should have its own Service and TLS server certificate, record the endpoint to call it at, and run the digest the package manager pinned.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} },
				cluster: cluster{
					objects: []client.Object{
						functionRevision(),
						defaultConfig,
						core,
						pinned,
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1-tls-server"},
							Data:       map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					},
					deployment: available,
				},
			},
			want: want{writes: writes{
				Deployment: &runtimeDeployment{
					Name:           "rev-1",
					Image:          "xpkg.example.io/org/function-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				Services: []*corev1.Service{deployment.FunctionService(functionRevision(), defaultConfig, namespace)},
				ServiceAccount: &corev1.ServiceAccount{
					TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", OwnerReferences: controlledBy("FunctionRevision")},
				},
				Status: functionStatus(
					withTLSSecretNames(new("rev-1-tls-server"), nil),
					withEndpoint("dns:///rev-1.crossplane-system:9443"),
					withConditions(v1.RuntimeHealthy(), v1.RuntimeActive()),
				),
			}},
		},
		"FunctionApplyServiceError": {
			reason: "We should return an error if we can't apply a function revision's Service.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} },
				cluster: cluster{objects: []client.Object{functionRevision(), defaultConfig, core, pinned}, applyErr: errBoom},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events:   []string{"Warning RunRuntime"},
					Services: []*corev1.Service{deployment.FunctionService(functionRevision(), defaultConfig, namespace)},
					Status: functionStatus(
						withTLSSecretNames(new("rev-1-tls-server"), nil),
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot apply function Service: boom")),
					),
				},
			},
		},
		"FunctionTLSError": {
			reason: "We should return an error if we can't generate a function revision's TLS server certificate.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} },
				cluster: cluster{objects: []client.Object{functionRevision(), defaultConfig, core, pinned}, getErr: map[string]error{"Secret": errBoom}},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events:   []string{"Warning RunRuntime"},
					Services: []*corev1.Service{deployment.FunctionService(functionRevision(), defaultConfig, namespace)},
					Status: functionStatus(
						withTLSSecretNames(new("rev-1-tls-server"), nil),
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot generate function TLS certificates: cannot load or generate certificate signer: cannot get TLS secret: crossplane-root-ca: boom")),
					),
				},
			},
		},
		"InactiveStopped": {
			reason: "An inactive revision's runtime has stopped once its Deployment and its pods are gone. Pods of other revisions don't count.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive), withConditions(v1.RuntimeHealthy())), defaultConfig},
					pods:    []corev1.Pod{providerPod("rev-2", corev1.PodRunning, 1, running)},
				},
			},
			want: want{writes: writes{Status: providerStatus(
				providerTLS,
				withConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped")),
			)}},
		},
		"InactiveAlreadyStopped": {
			reason: "An inactive revision whose runtime we saw stop at its current generation, and whose Deployment is gone, needn't list its pods again.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(
						withDesiredState(v1.PackageRevisionInactive),
						withConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped")),
					), defaultConfig},
					listErr: map[string]error{"PodList": errBoom},
				},
			},
			want: want{writes: writes{Status: providerStatus(
				providerTLS,
				withConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped")),
			)}},
		},
		"InactiveDeletesDeployment": {
			reason: "An inactive revision's runtime should delete the Deployment it controls, and not report it stopped until the Deployment is gone.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{
					providerRevision(withDesiredState(v1.PackageRevisionInactive)),
					defaultConfig,
					controlledDeployment("ProviderRevision"),
				}},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deleted: []client.Object{controlledDeployment("ProviderRevision")},
					Status: providerStatus(
						providerTLS,
					),
				},
			},
		},
		"InactivePodsRemain": {
			reason: "An inactive revision's runtime hasn't stopped while its pods remain.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive)), defaultConfig},
					pods:    []corev1.Pod{providerPod("rev-1", corev1.PodRunning, 1, running)},
				},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{Status: providerStatus(
					providerTLS,
				)},
			},
		},
		"InactiveDeploymentNotControlled": {
			reason: "An inactive revision's runtime leaves a Deployment it doesn't control alone.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{
					providerRevision(withDesiredState(v1.PackageRevisionInactive)),
					defaultConfig,
					&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1"}},
				}},
			},
			want: want{writes: writes{Status: providerStatus(
				providerTLS,
				withConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped")),
			)}},
		},
		"InactiveRuntimeConfigMissing": {
			reason: "An inactive revision's runtime stops even if its DeploymentRuntimeConfig is gone, by looking for its objects by their default names.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{
					providerRevision(withDesiredState(v1.PackageRevisionInactive), withRuntimeConfig("gone")),
					controlledDeployment("ProviderRevision"),
				}},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deleted: []client.Object{controlledDeployment("ProviderRevision")},
					Status: providerStatus(
						providerTLS,
					),
				},
			},
		},
		"InactiveFunctionDeletesServiceAndSecret": {
			reason: "An inactive function revision's runtime deletes its own Service and TLS Secret too.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} },
				cluster: cluster{objects: []client.Object{
					functionRevision(withDesiredState(v1.PackageRevisionInactive)),
					defaultConfig,
					&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", OwnerReferences: controlledBy("FunctionRevision")}},
					&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1-tls-server", OwnerReferences: controlledBy("FunctionRevision")}},
				}},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: podWait},
				writes: writes{
					Deleted: []client.Object{
						&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1", OwnerReferences: controlledBy("FunctionRevision")}},
						&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1-tls-server", OwnerReferences: controlledBy("FunctionRevision")}},
					},
					Status: functionStatus(
						withTLSSecretNames(new("rev-1-tls-server"), nil),
					),
				},
			},
		},
		"InactiveGetDeploymentError": {
			reason: "We should return an error if we can't get an inactive revision's Deployment.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive)), defaultConfig},
					getErr:  map[string]error{"Deployment": errBoom},
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning StopRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot stop runtime: cannot get Deployment rev-1: boom")),
				)},
			},
		},
		"InactiveDeleteError": {
			reason: "We should return an error if we can't delete an inactive revision's Deployment.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:   []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive)), defaultConfig, controlledDeployment("ProviderRevision")},
					deleteErr: errBoom,
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events:  []string{"Warning StopRuntime"},
					Deleted: []client.Object{controlledDeployment("ProviderRevision")},
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot stop runtime: cannot delete Deployment rev-1: boom")),
					),
				},
			},
		},
		"StoppingHealthyRuntimeError": {
			reason: "A runtime that was healthy before its revision became inactive isn't healthy at the revision's current generation, so we report an error stopping it on its condition.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects:   []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive), withGeneration(2), withConditions(v1.RuntimeHealthy().WithObservedGeneration(1))), defaultConfig, controlledDeployment("ProviderRevision")},
					deleteErr: errBoom,
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{
					Events:  []string{"Warning StopRuntime"},
					Deleted: []client.Object{controlledDeployment("ProviderRevision")},
					Status: providerStatus(
						providerTLS,
						withConditions(v1.RuntimeUnhealthy().WithMessage("cannot stop runtime: cannot delete Deployment rev-1: boom")),
					),
				},
			},
		},
		"InactiveListPodsError": {
			reason: "We should return an error if we can't list an inactive revision's pods.",
			params: params{
				newRev: func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{
					objects: []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive)), defaultConfig},
					listErr: map[string]error{"PodList": errBoom},
				},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Events: []string{"Warning StopRuntime"}, Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeUnhealthy().WithMessage("cannot stop runtime: cannot list runtime pods: boom")),
				)},
			},
		},
		"StatusError": {
			reason: "We should return an error if we can't write the revision's status.",
			params: params{
				newRev:  func() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} },
				cluster: cluster{objects: []client.Object{providerRevision(withDesiredState(v1.PackageRevisionInactive)), defaultConfig}, statusErr: errBoom},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: writes{Status: providerStatus(
					providerTLS,
					withConditions(v1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped")),
				)},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := writes{}
			c := tc.params.cluster.client(&got)
			config := tc.params.config
			if config == nil {
				config = noImageConfigs()
			}
			r := NewReconciler(c, c, tc.params.newRev, Options{Namespace: namespace, ServiceAccount: coreSA},
				WithImageConfigStore(config),
				WithApplier(tc.params.cluster.applier(&got)),
				WithRecorder(recorder{&got}),
			)

			result, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "rev-1"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, result); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, got, cmpopts.EquateEmpty(), test.EquateConditions()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestClearRollingUpdate(t *testing.T) {
	type args struct {
		c client.Client
		d *appsv1.Deployment
	}
	type want struct {
		patch string
		err   error
	}

	recreated := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "crossplane-system", Name: "rev-1"},
		Spec:       appsv1.DeploymentSpec{Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType}},
	}
	// patched is the patch the mock client last got.
	var patched string
	live := func(s appsv1.DeploymentStrategy) test.MockGetFn {
		return func(_ context.Context, key client.ObjectKey, obj client.Object) error {
			if key != (client.ObjectKey{Namespace: "crossplane-system", Name: "rev-1"}) {
				return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
			}
			d := obj.(*appsv1.Deployment)
			d.ObjectMeta = recreated.ObjectMeta
			d.Spec.Strategy = s
			return nil
		}
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"RollingUpdate": {
			reason: "A Deployment that's recreated doesn't need the live Deployment's rolling update defaults removed.",
			args: args{
				c: &test.MockClient{},
				d: &appsv1.Deployment{ObjectMeta: recreated.ObjectMeta},
			},
		},
		"NotFound": {
			reason: "A Deployment that doesn't exist yet has no defaults to remove.",
			args: args{
				c: &test.MockClient{MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "rev-1"))},
				d: recreated,
			},
		},
		"GetError": {
			reason: "We should return an error if we can't get the live Deployment.",
			args: args{
				c: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)},
				d: recreated,
			},
			want: want{err: cmpopts.AnyError},
		},
		"AlreadyRecreated": {
			reason: "A live Deployment that's already recreated has no defaults to remove.",
			args: args{
				c: &test.MockClient{MockGet: live(appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType})},
				d: recreated,
			},
		},
		"Defaulted": {
			reason: "We should remove the rolling update defaults the API server gave a live Deployment, and recreate it, so applying the Deployment doesn't fail validation.",
			args: args{
				c: &test.MockClient{
					MockGet: live(appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{}}),
					MockPatch: func(_ context.Context, obj client.Object, p client.Patch, _ ...client.PatchOption) error {
						if obj.GetName() != "rev-1" || p.Type() != types.MergePatchType {
							return errBoom
						}
						b, err := p.Data(obj)
						patched = string(b)
						return err
					},
				},
				d: recreated,
			},
			want: want{patch: `{"spec":{"strategy":{"type":"Recreate","rollingUpdate":null}}}`},
		},
		"PatchError": {
			reason: "We should return an error if we can't patch the live Deployment.",
			args: args{
				c: &test.MockClient{
					MockGet:   live(appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType, RollingUpdate: &appsv1.RollingUpdateDeployment{}}),
					MockPatch: test.NewMockPatchFn(errBoom),
				},
				d: recreated,
			},
			want: want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			patched = ""
			err := ClearRollingUpdate(context.Background(), tc.args.c, tc.args.d)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nClearRollingUpdate(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.patch, patched); diff != "" {
				t.Errorf("\n%s\nClearRollingUpdate(...): -want patch, +got patch:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestImage(t *testing.T) {
	type args struct {
		rev    v1.PackageRevisionWithRuntime
		digest string
	}
	type want struct {
		image string
		err   error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"TagPinnedToDigest": {
			reason: "A tagged package runs at its tag and digest, at its resolved location.",
			args: args{
				rev:    providerRevision(withResolvedPackage("mirror.example.io/org/provider-a:v1.0.0")),
				digest: digest,
			},
			want: want{image: "mirror.example.io/org/provider-a:v1.0.0@" + digest},
		},
		"DigestReference": {
			reason: "A package referenced by digest runs at that digest alone.",
			args: args{
				rev:    providerRevision(withPackage("xpkg.example.io/org/provider-a@"+digest), withResolvedPackage("xpkg.example.io/org/provider-a@"+digest)),
				digest: digest,
			},
			want: want{image: "xpkg.example.io/org/provider-a@" + digest},
		},
		"InvalidResolvedPackage": {
			reason: "We should return an error if we can't parse the revision's resolved package.",
			args:   args{rev: providerRevision(withResolvedPackage("not a reference")), digest: digest},
			want:   want{err: cmpopts.AnyError},
		},
		"InvalidPackage": {
			reason: "We should return an error if we can't parse the revision's package.",
			args:   args{rev: providerRevision(withPackage("not a reference")), digest: digest},
			want:   want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := Image(tc.args.rev, tc.args.digest)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nImage(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.image, got); diff != "" {
				t.Errorf("\n%s\nImage(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestConfigName(t *testing.T) {
	type args struct {
		cs       xpkg.ConfigStore
		ref      *v1.RuntimeConfigReference
		resolved string
	}
	type want struct {
		name string
		err  error
	}

	runtimeIC := &xpkgfake.MockConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
		return "runtime-ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "from-ic"}}, nil
	}}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Default": {
			reason: "A package that references no runtime config uses the default one.",
			args:   args{cs: noImageConfigs(), resolved: "xpkg.example.io/org/provider-a:v1.0.0"},
			want:   want{name: "default"},
		},
		"Referenced": {
			reason: "A package uses the runtime config it references.",
			args:   args{cs: noImageConfigs(), ref: &v1.RuntimeConfigReference{Name: "custom"}, resolved: "xpkg.example.io/org/provider-a:v1.0.0"},
			want:   want{name: "custom"},
		},
		"NotResolved": {
			reason: "A package whose source isn't resolved yet uses the runtime config it references, since no ImageConfig can match it yet.",
			args:   args{cs: runtimeIC, ref: &v1.RuntimeConfigReference{Name: "custom"}},
			want:   want{name: "custom"},
		},
		"ImageConfig": {
			reason: "An ImageConfig that matches a package's resolved source overrides the runtime config it references.",
			args:   args{cs: runtimeIC, ref: &v1.RuntimeConfigReference{Name: "custom"}, resolved: "xpkg.example.io/org/provider-a:v1.0.0"},
			want:   want{name: "from-ic"},
		},
		"ImageConfigError": {
			reason: "We should return an error if we can't look up ImageConfigs.",
			args: args{
				cs: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: func(_ context.Context, _ string) (string, *v1beta1.ImageRuntime, error) {
					return "", nil, errBoom
				}},
				resolved: "xpkg.example.io/org/provider-a:v1.0.0",
			},
			want: want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			name, err := ConfigName(context.Background(), tc.args.cs, tc.args.ref, tc.args.resolved)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nConfigName(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.name, name); diff != "" {
				t.Errorf("\n%s\nConfigName(...): -want name, +got name:\n%s", tc.reason, diff)
			}
		})
	}
}
