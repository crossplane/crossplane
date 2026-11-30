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
	"fmt"
	"math/big"
	"reflect"
	"strings"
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
	"github.com/crossplane/crossplane-runtime/v2/pkg/logging"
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
)

var errBoom = errors.New("boom")

const (
	namespace = "crossplane-system"
	coreSA    = "crossplane"
	digest    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

var deleted = metav1.NewTime(time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC))

// A writeRecorder records the writes a client makes, and the objects whose
// status it updates.
type writeRecorder struct {
	client.Client

	// writes summarises each write as its verb, kind, and key.
	writes []string

	// objects are the objects written, as they were when they were
	// written.
	objects []client.Object

	statusUpdated []client.Object
}

func (r *writeRecorder) record(verb string, obj client.Object) {
	kind := reflect.TypeOf(obj).Elem().Name()
	if u, ok := obj.(*unstructured.Unstructured); ok {
		kind = u.GetKind()
	}
	o, _ := obj.DeepCopyObject().(client.Object)
	r.writes = append(r.writes, fmt.Sprintf("%s %s %s", verb, kind, client.ObjectKeyFromObject(obj)))
	r.objects = append(r.objects, o)
}

func (r *writeRecorder) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	r.record("create", obj)
	return r.Client.Create(ctx, obj, opts...)
}

func (r *writeRecorder) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	r.record("update", obj)
	return r.Client.Update(ctx, obj, opts...)
}

func (r *writeRecorder) Patch(ctx context.Context, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
	r.record("apply", obj)
	return r.Client.Patch(ctx, obj, p, opts...)
}

func (r *writeRecorder) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	r.record("delete", obj)
	return r.Client.Delete(ctx, obj, opts...)
}

func (r *writeRecorder) Status() client.SubResourceWriter {
	return &statusRecorder{SubResourceWriter: r.Client.Status(), r: r}
}

type statusRecorder struct {
	client.SubResourceWriter

	r *writeRecorder
}

func (s *statusRecorder) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	o, _ := obj.DeepCopyObject().(client.Object)
	s.r.statusUpdated = append(s.r.statusUpdated, o)
	return s.SubResourceWriter.Update(ctx, obj, opts...)
}

// NewMockGetObjectsFn returns a MockGetFn that gets the supplied objects by
// key, and by type or GroupVersionKind. Getting any other object returns
// NotFound.
func NewMockGetObjectsFn(objs ...client.Object) test.MockGetFn {
	return func(_ context.Context, key client.ObjectKey, obj client.Object) error {
		for _, o := range objs {
			if o.GetName() != key.Name || o.GetNamespace() != key.Namespace {
				continue
			}
			if out, ok := obj.(*unstructured.Unstructured); ok {
				u, ok := o.(*unstructured.Unstructured)
				if !ok || u.GroupVersionKind() != out.GroupVersionKind() {
					continue
				}
				u.DeepCopyInto(out)
				return nil
			}
			if reflect.TypeOf(o) != reflect.TypeOf(obj) {
				continue
			}
			reflect.ValueOf(obj).Elem().Set(reflect.ValueOf(o.DeepCopyObject()).Elem())
			return nil
		}
		return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
	}
}

// NewMockListPodsFn returns a MockListFn that lists the supplied pods that
// match the list's namespace and label selector.
func NewMockListPodsFn(pods ...corev1.Pod) test.MockListFn {
	return func(_ context.Context, l client.ObjectList, opts ...client.ListOption) error {
		lo := &client.ListOptions{}
		lo.ApplyOptions(opts)
		pl, _ := l.(*corev1.PodList)
		for _, p := range pods {
			if p.GetNamespace() != lo.Namespace {
				continue
			}
			if lo.LabelSelector != nil && !lo.LabelSelector.Matches(labels.Set(p.GetLabels())) {
				continue
			}
			pl.Items = append(pl.Items, p)
		}
		return nil
	}
}

// NewMockApplyFn returns a MockPatchFn that applies an object, and returns
// any Deployment with the supplied generation and status, as the API server
// and the Deployment controller would.
func NewMockApplyFn(generation int64, status appsv1.DeploymentStatus) test.MockPatchFn {
	return func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
		u, _ := obj.(*unstructured.Unstructured)
		if u.GetKind() != "Deployment" {
			return nil
		}
		s, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&status)
		if err != nil {
			return err
		}
		u.Object["status"] = s
		u.SetGeneration(generation)
		return nil
	}
}

// A runtimeDeployment is what the runtime controller decides about a
// runtime's Deployment. The deployment package builds the rest.
type runtimeDeployment struct {
	Image            string
	Replicas         *int32
	ImagePullSecrets []corev1.LocalObjectReference
	ServiceAccount   string
}

// appliedDeployment returns the runtime Deployment the recorder saw applied,
// if any.
func appliedDeployment(t *testing.T, r *writeRecorder) *runtimeDeployment {
	t.Helper()
	for i, o := range r.objects {
		u, ok := o.(*unstructured.Unstructured)
		if !ok || !strings.HasPrefix(r.writes[i], "apply Deployment ") {
			continue
		}
		d := &appsv1.Deployment{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, d); err != nil {
			t.Fatalf("cannot convert applied Deployment: %v", err)
		}
		return &runtimeDeployment{
			Image:            d.Spec.Template.Spec.Containers[0].Image,
			Replicas:         d.Spec.Replicas,
			ImagePullSecrets: d.Spec.Template.Spec.ImagePullSecrets,
			ServiceAccount:   d.Spec.Template.Spec.ServiceAccountName,
		}
	}
	return nil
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

func newProviderRevision() v1.PackageRevisionWithRuntime { return &v1.ProviderRevision{} }

func newFunctionRevision() v1.PackageRevisionWithRuntime { return &v1.FunctionRevision{} }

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

	type params struct {
		newRev func() v1.PackageRevisionWithRuntime
		client *test.MockClient
		pods   client.Reader
		config xpkg.ConfigStore
	}
	type want struct {
		result         reconcile.Result
		err            error
		writes         []string
		serviceAccount *corev1.ServiceAccount
		deployment     *runtimeDeployment
		statusUpdated  []client.Object
	}

	cases := map[string]struct {
		reason string
		skip   string
		params params
		want   want
	}{
		"RevisionNotFound": {
			reason: "A revision that no longer exists needs nothing.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
			},
			want: want{},
		},
		"GetRevisionError": {
			reason: "We should return an error if we can't get the revision.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"Paused": {
			reason: "A paused revision's runtime is left alone.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Annotations: map[string]string{meta.AnnotationKeyReconciliationPaused: "true"},
						},
					}),
				},
			},
			want: want{},
		},
		"Deleted": {
			reason: "A deleted revision's runtime is left to garbage collection.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:              "rev-1",
							UID:               "rev-uid",
							DeletionTimestamp: &deleted,
							Finalizers:        []string{"someone"},
						},
					}),
				},
			},
			want: want{},
		},
		"ProviderHealthy": {
			reason: "An active provider revision's runtime should run the digest the package manager pinned, at its resolved location, and be healthy once its Deployment is available. A runtime ImageConfig that no longer applies should be cleared.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState:       v1.PackageRevisionActive,
								Package:            "xpkg.example.io/org/provider-a:v1.0.0",
								PackagePullSecrets: []corev1.LocalObjectReference{{Name: "rev-pull"}},
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "mirror.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{
									{Name: "rewrite-ic", Reason: v1.ImageConfigReasonRewrite},
									{Name: "stale-runtime-ic", Reason: v1.ImageConfigReasonRuntime},
								},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "rev-pull"}},
				},
				deployment: &runtimeDeployment{
					Image:            "mirror.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:         new(int32(1)),
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "rev-pull"}},
					ServiceAccount:   "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState:       v1.PackageRevisionActive,
							Package:            "xpkg.example.io/org/provider-a:v1.0.0",
							PackagePullSecrets: []corev1.LocalObjectReference{{Name: "rev-pull"}},
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "mirror.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{
									{Name: "rewrite-ic", Reason: v1.ImageConfigReasonRewrite},
								},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"RuntimeImageConfig": {
			reason: "A runtime ImageConfig should choose the revision's DeploymentRuntimeConfig, and be recorded in place. A ServiceAccount the DeploymentRuntimeConfig names should be owned, not controlled, by the revision.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{
								PackageRevisionSpec: v1.PackageRevisionSpec{
									DesiredState: v1.PackageRevisionActive,
									Package:      "xpkg.example.io/org/provider-a:v1.0.0",
								},
								PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{PackageRuntimeSpec: v1.PackageRuntimeSpec{
									RuntimeConfigReference: &v1.RuntimeConfigReference{Name: "default"},
								}},
							},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{
									{Name: "old-runtime-ic", Reason: v1.ImageConfigReasonRuntime},
									{Name: "rewrite-ic", Reason: v1.ImageConfigReasonRewrite},
								},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "custom"},
							Spec: v1beta1.DeploymentRuntimeConfigSpec{ServiceAccountTemplate: &v1beta1.ServiceAccountTemplate{
								Metadata: &v1beta1.ObjectMeta{Name: new("shared-sa")},
							}},
						},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("runtime-ic", &v1beta1.ImageRuntime{
					ConfigReference: &v1beta1.RuntimeConfigReference{Name: "custom"},
				}, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/shared-sa",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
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
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "shared-sa",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{
							PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{PackageRuntimeSpec: v1.PackageRuntimeSpec{
								RuntimeConfigReference: &v1.RuntimeConfigReference{Name: "default"},
							}},
						},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{
									{Name: "runtime-ic", Reason: v1.ImageConfigReasonRuntime},
									{Name: "rewrite-ic", Reason: v1.ImageConfigReasonRewrite},
								},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"RuntimeImageConfigLookupError": {
			reason: "An active revision's runtime is unhealthy if we can't tell which runtime ImageConfig applies to it.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RuntimeUnhealthy().WithMessage("cannot look up the runtime ImageConfig for xpkg.example.io/org/provider-a:v1.0.0: boom"),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"RuntimeConfigNotFound": {
			reason: "An active revision's runtime is unhealthy if its DeploymentRuntimeConfig doesn't exist.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						ObjectMeta: metav1.ObjectMeta{Name: "rev-1"},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
						}},
						Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
							ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
								v1.RuntimeUnhealthy().WithMessage(`cannot get DeploymentRuntimeConfig default:  "default" not found`),
							}},
							ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
						}},
					},
				},
			},
		},
		"WaitForResolvedPackage": {
			reason: "An active revision's runtime should wait for the revision controller to resolve its package.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"WaitForDigest": {
			reason: "An active revision's runtime should never run a tag. It should wait for the package manager to pin a digest, and leave any existing runtime alone.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnknownHealth().WithMessage("Waiting for the package manager to pin the revision to a digest"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"TLSSecretNamesFromSpec": {
			reason: "A revision that names its TLS Secrets should use those names.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{
								PackageRevisionSpec: v1.PackageRevisionSpec{
									DesiredState: v1.PackageRevisionActive,
									Package:      "xpkg.example.io/org/provider-a:v1.0.0",
								},
								PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{
									TLSServerSecretName: new("server"),
									TLSClientSecretName: new("client"),
								},
							},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{
							PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{
								TLSServerSecretName: new("server"),
								TLSClientSecretName: new("client"),
							},
						},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("server"),
								TLSClientSecretName: new("client"),
							},
						},
					},
				},
			},
		},
		"ProviderUnavailable": {
			reason: "An active revision's runtime is unhealthy, and checked again later, while its Deployment is unavailable.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, unavailable),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability."),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderAvailableAtOldGeneration": {
			reason: "A Deployment that was available before its latest change isn't known to be available now.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(2, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: "),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderNoAvailableCondition": {
			reason: "A Deployment without an Available condition isn't healthy yet.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, appsv1.DeploymentStatus{}),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 has no Available condition yet"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderStandby": {
			reason: "A provider that can hand off safely, whose runtime's pods have all started, is on standby. Pods of other revisions don't count.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeHandoff},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, unavailable),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(
						corev1.Pod{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      "rev-1-abc",
								Labels:    map[string]string{v1.LabelRevision: "rev-1", v1.LabelProvider: "provider-a"},
							},
							Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
								{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
							}},
						},
						corev1.Pod{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      "rev-0-abc",
								Labels:    map[string]string{v1.LabelRevision: "rev-0", v1.LabelProvider: "provider-a"},
							},
							Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
								{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}},
							}},
						},
					),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1alpha1.RuntimeStandby().WithMessage("The runtime has started, and waits to take over"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeHandoff},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderStandbyPodsNotStarted": {
			reason: "A provider that can hand off safely isn't on standby until all its runtime's containers have started.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeHandoff},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, unavailable),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(
						corev1.Pod{
							ObjectMeta: metav1.ObjectMeta{
								Namespace: namespace,
								Name:      "rev-1-abc",
								Labels:    map[string]string{v1.LabelRevision: "rev-1", v1.LabelProvider: "provider-a"},
							},
							Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
								{State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
								{State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{}}},
							}},
						},
					),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("Deployment rev-1 is unavailable: Deployment does not have minimum availability."),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeHandoff},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderAwaitingActivation": {
			reason: "A safe-start provider whose MRDs are all inactive, and whose runtime has never been active, should be scaled to zero and healthy.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeStart},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*extv1alpha1.ManagedResourceDefinitionList).Items = []extv1alpha1.ManagedResourceDefinition{
							{
								ObjectMeta: metav1.ObjectMeta{Name: "theirs.example.org", OwnerReferences: []metav1.OwnerReference{{UID: "other-uid", Controller: new(true)}}},
								Spec:       extv1alpha1.ManagedResourceDefinitionSpec{State: extv1alpha1.ManagedResourceDefinitionActive},
							},
							{
								ObjectMeta: metav1.ObjectMeta{Name: "things.example.org", OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}}},
								Spec:       extv1alpha1.ManagedResourceDefinitionSpec{State: extv1alpha1.ManagedResourceDefinitionInactive},
							},
						}
						return nil
					}),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(0)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeHealthy(),
									v1.RuntimeAwaitingActivation().WithMessage("Package runtime is scaled to zero; awaiting the first ManagedResourceDefinition to be activated"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeStart},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderMRDActive": {
			reason: "A safe-start provider runs once one of its MRDs is active.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeStart},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockList: test.NewMockListFn(nil, func(l client.ObjectList) error {
						l.(*extv1alpha1.ManagedResourceDefinitionList).Items = []extv1alpha1.ManagedResourceDefinition{
							{
								ObjectMeta: metav1.ObjectMeta{Name: "inactive.example.org", OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}}},
								Spec:       extv1alpha1.ManagedResourceDefinitionSpec{State: extv1alpha1.ManagedResourceDefinitionInactive},
							},
							{
								ObjectMeta: metav1.ObjectMeta{Name: "active.example.org", OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}}},
								Spec:       extv1alpha1.ManagedResourceDefinitionSpec{State: extv1alpha1.ManagedResourceDefinitionActive},
							},
						}
						return nil
					}),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:      []string{pkgmetav1.ProviderCapabilitySafeStart},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ProviderWasActive": {
			reason: "A safe-start provider whose runtime has been active stays scaled up, without checking its MRDs.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:      []string{pkgmetav1.ProviderCapabilitySafeStart},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockList:         test.NewMockListFn(errBoom),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:      []string{pkgmetav1.ProviderCapabilitySafeStart},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ListMRDsError": {
			reason: "A safe-start provider's runtime is unhealthy if we can't tell whether its MRDs are active.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeStart},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockList:         test.NewMockListFn(errBoom),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("cannot list ManagedResourceDefinitions: boom"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
								Capabilities:    []string{pkgmetav1.ProviderCapabilitySafeStart},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"CoreServiceAccountError": {
			reason: "An active revision's runtime is unhealthy if we can't read the pull secrets of Crossplane's ServiceAccount.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage(`cannot get Crossplane's ServiceAccount:  "crossplane" not found`),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"PullSecrets": {
			reason: "A runtime's ServiceAccount should get Crossplane's pull secrets, and its Deployment the pull secret of the ImageConfig the revision controller applied.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage:        "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret}},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{
							ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: coreSA},
							ImagePullSecrets: []corev1.LocalObjectReference{{Name: "core-pull"}},
						},
						&v1beta1.ImageConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "pull-ic"},
							Spec: v1beta1.ImageConfigSpec{Registry: &v1beta1.RegistryConfig{
								Authentication: &v1beta1.RegistryAuthentication{PullSecretRef: corev1.LocalObjectReference{Name: "registry-pull"}},
							}},
						},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "core-pull"}},
				},
				deployment: &runtimeDeployment{
					Image:            "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:         new(int32(1)),
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "registry-pull"}},
					ServiceAccount:   "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus:      xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:        "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"GetImageConfigError": {
			reason: "An active revision's runtime is unhealthy if we can't read the ImageConfig that gives it a pull secret.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage:        "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret}},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage(`cannot get ImageConfig:  "pull-ic" not found`),
								}},
								ResolvedPackage:        "xpkg.example.io/org/provider-a:v1.0.0",
								AppliedImageConfigRefs: []v1.ImageConfigRef{{Name: "pull-ic", Reason: v1.ImageConfigReasonSetPullSecret}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"UserManagedServiceAccount": {
			reason: "We shouldn't apply a ServiceAccount the runtime's Deployment doesn't use, because its DeploymentRuntimeConfig names one a user manages.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{
							ObjectMeta: metav1.ObjectMeta{Name: "default"},
							Spec: v1beta1.DeploymentRuntimeConfigSpec{DeploymentTemplate: &v1beta1.DeploymentTemplate{
								Spec: &appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{ServiceAccountName: "user-sa"}}},
							}},
						},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"apply Deployment crossplane-system/rev-1",
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "user-sa",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ApplyServiceAccountError": {
			reason: "An active revision's runtime is unhealthy if we can't apply its ServiceAccount.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(errBoom),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("cannot create runtime ServiceAccount: boom"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"ApplyDeploymentError": {
			reason: "An active revision's runtime is unhealthy if we can't apply its Deployment.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        test.NewMockPatchFn(errBoom),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("cannot apply runtime Deployment: boom"),
								}},
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"DemoteOtherController": {
			reason: "A Deployment another revision controls should be demoted before we apply ours, so the API server accepts our controller reference.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
						&unstructured.Unstructured{Object: map[string]any{
							"apiVersion": "apps/v1",
							"kind":       "Deployment",
							"metadata": map[string]any{
								"namespace":       namespace,
								"name":            "rev-1",
								"ownerReferences": []any{map[string]any{"apiVersion": "pkg.crossplane.io/v1", "kind": "ProviderRevision", "name": "rev-0", "uid": "other-uid", "controller": true}},
							},
						}},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockUpdate:       test.NewMockUpdateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"create ServiceAccount crossplane-system/rev-1",
					"update Deployment crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/provider-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "provider-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"FunctionHealthy": {
			reason: "An active function revision's runtime should have its own Service and TLS server certificate, record the endpoint to call it at, and run the digest the package manager pinned.",
			params: params{
				newRev: newFunctionRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.FunctionRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/function-a:v1.0.0",
							}},
							Status: v1.FunctionRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/function-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: caKey, corev1.TLSCertKey: caCert},
						},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1-tls-server"},
							Data:       map[string][]byte{corev1.TLSCertKey: []byte("cert")},
						},
					),
					MockCreate:       test.NewMockCreateFn(nil),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				writes: []string{
					"apply Service crossplane-system/rev-1",
					"create ServiceAccount crossplane-system/rev-1",
					"apply Deployment crossplane-system/rev-1",
				},
				serviceAccount: &corev1.ServiceAccount{
					TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ServiceAccount"},
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "FunctionRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
				deployment: &runtimeDeployment{
					Image:          "xpkg.example.io/org/function-a:v1.0.0@" + digest,
					Replicas:       new(int32(1)),
					ServiceAccount: "rev-1",
				},
				statusUpdated: []client.Object{
					&v1.FunctionRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/function-a:v1.0.0",
						}},
						Status: v1.FunctionRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy(), v1.RuntimeActive()}},
								ResolvedPackage:   "xpkg.example.io/org/function-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("rev-1-tls-server"),
							},
							Endpoint: "dns:///rev-1.crossplane-system:9443",
						},
					},
				},
			},
		},
		"FunctionApplyServiceError": {
			reason: "An active function revision's runtime is unhealthy if we can't apply its Service.",
			params: params{
				newRev: newFunctionRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.FunctionRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/function-a:v1.0.0",
							}},
							Status: v1.FunctionRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/function-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
					),
					MockPatch:        test.NewMockPatchFn(errBoom),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"apply Service crossplane-system/rev-1",
				},
				statusUpdated: []client.Object{
					&v1.FunctionRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/function-a:v1.0.0",
						}},
						Status: v1.FunctionRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("cannot apply function Service: boom"),
								}},
								ResolvedPackage: "xpkg.example.io/org/function-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("rev-1-tls-server"),
							},
						},
					},
				},
			},
		},
		"FunctionTLSError": {
			reason: "An active function revision's runtime is unhealthy if we can't generate its TLS server certificate.",
			params: params{
				newRev: newFunctionRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.FunctionRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:        "rev-1",
								UID:         "rev-uid",
								Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
								Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
							},
							Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
								Package:      "xpkg.example.io/org/function-a:v1.0.0",
							}},
							Status: v1.FunctionRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ResolvedPackage: "xpkg.example.io/org/function-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: coreSA}},
						&corev1.Secret{
							ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "crossplane-root-ca"},
							Data:       map[string][]byte{corev1.TLSPrivateKeyKey: []byte("not a key"), corev1.TLSCertKey: caCert},
						},
					),
					MockPatch:        NewMockApplyFn(1, available),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"apply Service crossplane-system/rev-1",
				},
				statusUpdated: []client.Object{
					&v1.FunctionRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:        "rev-1",
							UID:         "rev-uid",
							Labels:      map[string]string{v1.LabelParentPackage: "function-a"},
							Annotations: map[string]string{v1alpha1.AnnotationDigest: digest},
						},
						Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
							Package:      "xpkg.example.io/org/function-a:v1.0.0",
						}},
						Status: v1.FunctionRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnhealthy().WithMessage("cannot generate TLS certificates for rev-1: cannot load or generate certificate signer: cannot decode key"),
								}},
								ResolvedPackage: "xpkg.example.io/org/function-a:v1.0.0",
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("rev-1-tls-server"),
							},
							Endpoint: "dns:///rev-1.crossplane-system:9443",
						},
					},
				},
			},
		},
		"InactiveStopped": {
			reason: "An inactive revision's runtime has stopped once its Deployment and its pods are gone. Pods of other revisions don't count.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy()}},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-2-abc",
						Labels:    map[string]string{v1.LabelRevision: "rev-2", v1.LabelProvider: "provider-a"},
					}}),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1alpha1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactiveDeletesDeployment": {
			reason: "An inactive revision's runtime should delete the Deployment it controls, and not report it stopped until the Deployment is gone.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy()}},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
						}},
					),
					MockDelete:       test.NewMockDeleteFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				// It checks again until the runtime has stopped.
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"delete Deployment crossplane-system/rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy()}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactivePodsRemain": {
			reason: "An inactive revision's runtime hasn't stopped while its pods remain, even once its Deployment is gone. Nothing watches pods, so we should check again later.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
							Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy()}},
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1-abc",
						Labels:    map[string]string{v1.LabelRevision: "rev-1", v1.LabelProvider: "provider-a"},
					}}),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{v1.RuntimeHealthy()}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactiveDeploymentNotControlled": {
			reason: "An inactive revision's runtime shouldn't delete a Deployment it doesn't control, for example one another revision took over.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(false)}, {UID: "other-uid", Controller: new(true)}},
						}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1alpha1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactiveRuntimeConfigMissing": {
			reason: "An inactive revision's runtime should stop even if its DeploymentRuntimeConfig is gone.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{
								PackageRevisionSpec: v1.PackageRevisionSpec{
									DesiredState: v1.PackageRevisionInactive,
									Package:      "xpkg.example.io/org/provider-a:v1.0.0",
								},
								PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{PackageRuntimeSpec: v1.PackageRuntimeSpec{
									RuntimeConfigReference: &v1.RuntimeConfigReference{Name: "deleted"},
								}},
							},
						},
						&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
						}},
					),
					MockDelete:       test.NewMockDeleteFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				// It checks again until the runtime has stopped.
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"delete Deployment crossplane-system/rev-1",
				},
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{
							PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							},
							PackageRevisionRuntimeSpec: v1.PackageRevisionRuntimeSpec{PackageRuntimeSpec: v1.PackageRuntimeSpec{
								RuntimeConfigReference: &v1.RuntimeConfigReference{Name: "deleted"},
							}},
						},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactiveRuntimeConfigLookupError": {
			reason: "An inactive revision should report its runtime stopped even if we cannot tell which runtime ImageConfig applies to it.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/provider-a:v1.0.0",
							}},
						},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/provider-a:v1.0.0",
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1alpha1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"InactiveFunctionDeletesServiceAndSecret": {
			reason: "An inactive function revision's runtime should delete its own Service and TLS Secret too.",
			params: params{
				newRev: newFunctionRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.FunctionRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "function-a"},
							},
							Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
								Package:      "xpkg.example.io/org/function-a:v1.0.0",
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&corev1.Service{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
						}},
						&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1-tls-server",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
						}},
					),
					MockDelete:       test.NewMockDeleteFn(nil),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(nil),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				// It checks again until the runtime has stopped.
				result: reconcile.Result{RequeueAfter: unhealthyWait},
				writes: []string{
					"delete Service crossplane-system/rev-1",
					"delete Secret crossplane-system/rev-1-tls-server",
				},
				statusUpdated: []client.Object{
					&v1.FunctionRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "FunctionRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "function-a"},
						},
						Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
							Package:      "xpkg.example.io/org/function-a:v1.0.0",
						}},
						Status: v1.FunctionRevisionStatus{
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("rev-1-tls-server"),
							},
						},
					},
				},
			},
		},
		"InactiveGetDeploymentError": {
			reason: "We should return an error if we can't tell whether an inactive revision's Deployment exists.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: func(ctx context.Context, key client.ObjectKey, obj client.Object) error {
						if _, ok := obj.(*appsv1.Deployment); ok {
							return errBoom
						}
						return NewMockGetObjectsFn(
							&v1.ProviderRevision{
								TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
								ObjectMeta: metav1.ObjectMeta{
									Name:   "rev-1",
									UID:    "rev-uid",
									Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
								},
								Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
									DesiredState: v1.PackageRevisionInactive,
								}},
							},
							&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						)(ctx, key, obj)
					},
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"InactiveDeleteError": {
			reason: "We should return an error if we can't delete an inactive revision's Deployment.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
						&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
							Namespace:       namespace,
							Name:            "rev-1",
							OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
						}},
					),
					MockDelete: test.NewMockDeleteFn(errBoom),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				writes: []string{
					"delete Deployment crossplane-system/rev-1",
				},
			},
		},
		"InactiveListPodsError": {
			reason: "We should return an error if we can't tell whether an inactive revision's pods are gone.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
				},
				pods: &test.MockClient{
					MockList: test.NewMockListFn(errBoom),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"StatusUpdateNotFound": {
			reason: "A revision deleted while we reconciled it isn't an error.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionInactive,
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(kerrors.NewNotFound(schema.GroupResource{}, "rev-1")),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionInactive,
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1alpha1.RuntimeStopped().WithMessage("The revision is inactive, and its runtime has stopped"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
		"StatusUpdateError": {
			reason: "We should return an error if we can't update the revision's status.",
			params: params{
				newRev: newProviderRevision,
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(
						&v1.ProviderRevision{
							TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
							ObjectMeta: metav1.ObjectMeta{
								Name:   "rev-1",
								UID:    "rev-uid",
								Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
							},
							Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
								DesiredState: v1.PackageRevisionActive,
							}},
						},
						&v1beta1.DeploymentRuntimeConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
					),
					MockStatusUpdate: test.NewMockSubResourceUpdateFn(errBoom),
				},
				config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)},
			},
			want: want{
				err: cmpopts.AnyError,
				statusUpdated: []client.Object{
					&v1.ProviderRevision{
						TypeMeta: metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
						ObjectMeta: metav1.ObjectMeta{
							Name:   "rev-1",
							UID:    "rev-uid",
							Labels: map[string]string{v1.LabelParentPackage: "provider-a"},
						},
						Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
							DesiredState: v1.PackageRevisionActive,
						}},
						Status: v1.ProviderRevisionStatus{
							PackageRevisionStatus: v1.PackageRevisionStatus{
								ConditionedStatus: xpv2.ConditionedStatus{Conditions: []xpv2.Condition{
									v1.RuntimeUnknownHealth().WithMessage("Waiting for the revision to resolve its package"),
								}},
							},
							PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
								TLSServerSecretName: new("provider-a-tls-server"),
								TLSClientSecretName: new("provider-a-tls-client"),
							},
						},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			c := &writeRecorder{Client: tc.params.client}
			r := NewReconciler(c, tc.params.pods, tc.params.config, namespace, coreSA, tc.params.newRev, logging.NewNopLogger())

			got, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "rev-1"}})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.result, got); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want result, +got result:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.serviceAccount, writtenServiceAccount(c.objects)); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want runtime ServiceAccount, +got runtime ServiceAccount:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.deployment, appliedDeployment(t, c)); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want runtime Deployment, +got runtime Deployment:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.statusUpdated, c.statusUpdated, cmpopts.EquateEmpty(), test.EquateConditions()); diff != "" {
				t.Errorf("\n%s\nr.Reconcile(...): -want status updated, +got status updated:\n%s", tc.reason, diff)
			}
		})
	}
}

// writtenServiceAccount returns the last ServiceAccount the recorder saw
// written, if any.
func writtenServiceAccount(objs []client.Object) *corev1.ServiceAccount {
	var sa *corev1.ServiceAccount
	for _, o := range objs {
		if s, ok := o.(*corev1.ServiceAccount); ok {
			sa = s
		}
	}
	return sa
}

func TestImage(t *testing.T) {
	type args struct {
		rev v1.PackageRevisionWithRuntime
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
			reason: "A revision of a tag should run the digest the package manager pinned, at the location ImageConfigs rewrote the package to.",
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{v1alpha1.AnnotationDigest: digest}},
					Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
						Package: "xpkg.example.io/org/provider-a:v1.0.0",
					}},
					Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
						ResolvedPackage: "mirror.example.io/org/provider-a:v1.0.0",
					}},
				},
			},
			want: want{
				image: "mirror.example.io/org/provider-a:v1.0.0@" + digest,
			},
		},
		"DigestReference": {
			reason: "A revision of a digest should run that digest, at the location ImageConfigs rewrote the package to.",
			args: args{
				rev: &v1.FunctionRevision{
					Spec: v1.FunctionRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
						Package: "xpkg.example.io/org/function-a@" + digest,
					}},
					Status: v1.FunctionRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
						ResolvedPackage: "mirror.example.io/org/function-a@" + digest,
					}},
				},
			},
			want: want{
				image: "mirror.example.io/org/function-a@" + digest,
			},
		},
		"InvalidResolvedPackage": {
			reason: "We should return an error if the revision's resolved package can't be parsed.",
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{v1alpha1.AnnotationDigest: digest}},
					Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
						Package: "xpkg.example.io/org/provider-a:v1.0.0",
					}},
					Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
						ResolvedPackage: "NOT A REFERENCE",
					}},
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"InvalidPackage": {
			reason: "We should return an error if the revision's package can't be parsed.",
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{v1alpha1.AnnotationDigest: digest}},
					Spec: v1.ProviderRevisionSpec{PackageRevisionSpec: v1.PackageRevisionSpec{
						Package: "NOT A REFERENCE",
					}},
					Status: v1.ProviderRevisionStatus{PackageRevisionStatus: v1.PackageRevisionStatus{
						ResolvedPackage: "mirror.example.io/org/provider-a:v1.0.0",
					}},
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := image(tc.args.rev)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nimage(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.image, got); diff != "" {
				t.Errorf("\n%s\nimage(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestApplyServiceAccount(t *testing.T) {
	type params struct {
		client *test.MockClient
	}
	type args struct {
		rev v1.PackageRevisionWithRuntime
		sa  *corev1.ServiceAccount
	}
	type want struct {
		err     error
		writes  []string
		objects []client.Object
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"CreateControlled": {
			reason: "A ServiceAccount named after the revision should be created controlled by the revision.",
			params: params{
				client: &test.MockClient{
					MockGet:    NewMockGetObjectsFn(),
					MockCreate: test.NewMockCreateFn(nil),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
			},
			want: want{
				writes: []string{"create ServiceAccount crossplane-system/rev-1"},
				objects: []client.Object{
					&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "rev-1",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "ProviderRevision",
								Name:               "rev-1",
								UID:                "rev-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
					},
				},
			},
		},
		"CreateShared": {
			reason: "A ServiceAccount a DeploymentRuntimeConfig names may be shared, so it should be created owned, but not controlled, by the revision.",
			params: params{
				client: &test.MockClient{
					MockGet:    NewMockGetObjectsFn(),
					MockCreate: test.NewMockCreateFn(nil),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "shared-sa",
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
			},
			want: want{
				writes: []string{"create ServiceAccount crossplane-system/shared-sa"},
				objects: []client.Object{
					&corev1.ServiceAccount{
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
				},
			},
		},
		"UpdateKeepsOthers": {
			reason: "Updating a shared ServiceAccount should add this revision as an owner, and our labels, annotations, and pull secrets, while keeping those others added.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace:   namespace,
							Name:        "shared-sa",
							Labels:      map[string]string{"theirs": "label"},
							Annotations: map[string]string{"theirs": "annotation"},
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion: "pkg.crossplane.io/v1",
								Kind:       "ProviderRevision",
								Name:       "rev-0",
								UID:        "rev-0-uid",
							}},
						},
						ImagePullSecrets: []corev1.LocalObjectReference{{Name: "their-pull"}, {Name: "shared-pull"}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:   namespace,
						Name:        "shared-sa",
						Labels:      map[string]string{"ours": "label"},
						Annotations: map[string]string{"ours": "annotation"},
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "shared-pull"}, {Name: "our-pull"}},
				},
			},
			want: want{
				writes: []string{"update ServiceAccount crossplane-system/shared-sa"},
				objects: []client.Object{
					&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace:   namespace,
							Name:        "shared-sa",
							Labels:      map[string]string{"theirs": "label", "ours": "label"},
							Annotations: map[string]string{"theirs": "annotation", "ours": "annotation"},
							OwnerReferences: []metav1.OwnerReference{
								{
									APIVersion: "pkg.crossplane.io/v1",
									Kind:       "ProviderRevision",
									Name:       "rev-0",
									UID:        "rev-0-uid",
								},
								{
									APIVersion: "pkg.crossplane.io/v1",
									Kind:       "ProviderRevision",
									Name:       "rev-1",
									UID:        "rev-uid",
								},
							},
						},
						ImagePullSecrets: []corev1.LocalObjectReference{{Name: "their-pull"}, {Name: "shared-pull"}, {Name: "our-pull"}},
					},
				},
			},
		},
		"UpdateAddsMetadata": {
			reason: "Updating a ServiceAccount without labels or annotations should add ours.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: namespace,
							Name:      "rev-1",
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "ProviderRevision",
								Name:               "rev-1",
								UID:                "rev-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:   namespace,
						Name:        "rev-1",
						Labels:      map[string]string{"ours": "label"},
						Annotations: map[string]string{"ours": "annotation"},
						OwnerReferences: []metav1.OwnerReference{{
							APIVersion:         "pkg.crossplane.io/v1",
							Kind:               "ProviderRevision",
							Name:               "rev-1",
							UID:                "rev-uid",
							Controller:         new(true),
							BlockOwnerDeletion: new(true),
						}},
					},
				},
			},
			want: want{
				writes: []string{"update ServiceAccount crossplane-system/rev-1"},
				objects: []client.Object{
					&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace:   namespace,
							Name:        "rev-1",
							Labels:      map[string]string{"ours": "label"},
							Annotations: map[string]string{"ours": "annotation"},
							OwnerReferences: []metav1.OwnerReference{{
								APIVersion:         "pkg.crossplane.io/v1",
								Kind:               "ProviderRevision",
								Name:               "rev-1",
								UID:                "rev-uid",
								Controller:         new(true),
								BlockOwnerDeletion: new(true),
							}},
						},
					},
				},
			},
		},
		"NoChange": {
			reason: "A ServiceAccount that already has everything we'd add shouldn't be updated.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&corev1.ServiceAccount{
						ObjectMeta: metav1.ObjectMeta{
							Namespace:   namespace,
							Name:        "shared-sa",
							Labels:      map[string]string{"theirs": "label", "ours": "label"},
							Annotations: map[string]string{"ours": "annotation"},
							OwnerReferences: []metav1.OwnerReference{
								{
									APIVersion: "pkg.crossplane.io/v1",
									Kind:       "ProviderRevision",
									Name:       "rev-0",
									UID:        "rev-0-uid",
								},
								{
									APIVersion: "pkg.crossplane.io/v1",
									Kind:       "ProviderRevision",
									Name:       "rev-1",
									UID:        "rev-uid",
								},
							},
						},
						ImagePullSecrets: []corev1.LocalObjectReference{{Name: "their-pull"}, {Name: "our-pull"}},
					}),
					MockUpdate: test.NewMockUpdateFn(nil),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{
						Namespace:   namespace,
						Name:        "shared-sa",
						Labels:      map[string]string{"ours": "label"},
						Annotations: map[string]string{"ours": "annotation"},
					},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "our-pull"}},
				},
			},
			want: want{},
		},
		"GetError": {
			reason: "We should return an error if we can't tell whether the ServiceAccount exists.",
			params: params{
				client: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1"}},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"UpdateError": {
			reason: "We should return an error if we can't update the ServiceAccount.",
			params: params{
				client: &test.MockClient{
					MockGet:    NewMockGetObjectsFn(&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "rev-1"}}),
					MockUpdate: test.NewMockUpdateFn(errBoom),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					TypeMeta:   metav1.TypeMeta{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision"},
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid"},
				},
				sa: &corev1.ServiceAccount{
					ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: "rev-1"},
					ImagePullSecrets: []corev1.LocalObjectReference{{Name: "our-pull"}},
				},
			},
			want: want{
				err:    cmpopts.AnyError,
				writes: []string{"update ServiceAccount crossplane-system/rev-1"},
				objects: []client.Object{
					&corev1.ServiceAccount{
						ObjectMeta:       metav1.ObjectMeta{Namespace: namespace, Name: "rev-1"},
						ImagePullSecrets: []corev1.LocalObjectReference{{Name: "our-pull"}},
					},
				},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &writeRecorder{Client: tc.params.client}
			r := &Reconciler{client: c}

			err := r.applyServiceAccount(context.Background(), tc.args.rev, tc.args.sa)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.applyServiceAccount(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.applyServiceAccount(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.objects, c.objects, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.applyServiceAccount(...): -want written objects, +got written objects:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestStop(t *testing.T) {
	type params struct {
		client *test.MockClient
		pods   client.Reader
	}
	type args struct {
		rev v1.PackageRevisionWithRuntime
	}
	type want struct {
		stopped bool
		err     error
		writes  []string
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"ProviderStopped": {
			reason: "A provider revision's runtime has stopped once its Deployment and its pods are gone. Pods of other revisions don't count.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-2-abc",
						Labels:    map[string]string{v1.LabelRevision: "rev-2", v1.LabelProvider: "provider-a"},
					}}),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid", Labels: map[string]string{v1.LabelParentPackage: "provider-a"}},
				},
			},
			want: want{
				stopped: true,
			},
		},
		"ProviderPodsRemain": {
			reason: "A provider revision's runtime hasn't stopped while its pods remain, even once its Deployment is gone.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1-abc",
						Labels:    map[string]string{v1.LabelRevision: "rev-1", v1.LabelProvider: "provider-a"},
					}}),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid", Labels: map[string]string{v1.LabelParentPackage: "provider-a"}},
				},
			},
			want: want{
				stopped: false,
			},
		},
		"FunctionPodsRemain": {
			reason: "A function revision's runtime hasn't stopped while its pods remain, even once its Deployment, Service, and Secret are gone.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(),
				},
				pods: &test.MockClient{
					MockList: NewMockListPodsFn(corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: namespace,
						Name:      "rev-1-abc",
						Labels:    map[string]string{v1.LabelRevision: "rev-1", v1.LabelFunction: "function-a"},
					}}),
				},
			},
			args: args{
				rev: &v1.FunctionRevision{
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid", Labels: map[string]string{v1.LabelParentPackage: "function-a"}},
					Status: v1.FunctionRevisionStatus{PackageRevisionRuntimeStatus: v1.PackageRevisionRuntimeStatus{
						TLSServerSecretName: new("rev-1-tls-server"),
					}},
				},
			},
			want: want{
				stopped: false,
			},
		},
		"DeploymentRemains": {
			reason: "A revision's runtime hasn't stopped while the Deployment it controls exists. We should delete it.",
			params: params{
				client: &test.MockClient{
					MockGet: NewMockGetObjectsFn(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
						Namespace:       namespace,
						Name:            "rev-1",
						OwnerReferences: []metav1.OwnerReference{{UID: "rev-uid", Controller: new(true)}},
					}}),
					MockDelete: test.NewMockDeleteFn(kerrors.NewNotFound(schema.GroupResource{}, "rev-1")),
				},
			},
			args: args{
				rev: &v1.ProviderRevision{
					ObjectMeta: metav1.ObjectMeta{Name: "rev-1", UID: "rev-uid", Labels: map[string]string{v1.LabelParentPackage: "provider-a"}},
				},
			},
			want: want{
				stopped: false,
				writes:  []string{"delete Deployment crossplane-system/rev-1"},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &writeRecorder{Client: tc.params.client}
			r := &Reconciler{client: c, pods: tc.params.pods, namespace: namespace}

			got, err := r.stop(context.Background(), tc.args.rev, &v1beta1.DeploymentRuntimeConfig{})
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nr.stop(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.stopped, got); diff != "" {
				t.Errorf("\n%s\nr.stop(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.writes, c.writes, cmpopts.EquateEmpty()); diff != "" {
				t.Errorf("\n%s\nr.stop(...): -want writes, +got writes:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestConfigName(t *testing.T) {
	type args struct {
		config   xpkg.ConfigStore
		ref      *v1.RuntimeConfigReference
		resolved string
	}
	type want struct {
		name        string
		imageConfig string
		err         error
	}

	none := &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, nil)}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Default": {
			reason: "A package that names no runtime config uses the default one.",
			args:   args{config: none, resolved: "xpkg.example.io/org/provider-a:v1.0.0"},
			want:   want{name: "default"},
		},
		"Referenced": {
			reason: "A package uses the runtime config it names.",
			args:   args{config: none, ref: &v1.RuntimeConfigReference{Name: "custom"}, resolved: "xpkg.example.io/org/provider-a:v1.0.0"},
			want:   want{name: "custom"},
		},
		"NotResolved": {
			reason: "A package that hasn't resolved its image matches no ImageConfig.",
			args:   args{config: &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)}, ref: &v1.RuntimeConfigReference{Name: "custom"}},
			want:   want{name: "custom"},
		},
		"ImageConfig": {
			reason: "An ImageConfig that matches the resolved package overrides the runtime config the package names.",
			args: args{
				config:   &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("ic", &v1beta1.ImageRuntime{ConfigReference: &v1beta1.RuntimeConfigReference{Name: "from-ic"}}, nil)},
				ref:      &v1.RuntimeConfigReference{Name: "custom"},
				resolved: "xpkg.example.io/org/provider-a:v1.0.0",
			},
			want: want{name: "from-ic", imageConfig: "ic"},
		},
		"ImageConfigError": {
			reason: "We should return an error if we can't look up the package's ImageConfig.",
			args: args{
				config:   &xpkgfake.MockConfigStore{MockRuntimeConfigFor: xpkgfake.NewMockRuntimeConfigForFn("", nil, errBoom)},
				resolved: "xpkg.example.io/org/provider-a:v1.0.0",
			},
			want: want{err: errors.Wrap(errBoom, "cannot look up the runtime ImageConfig for xpkg.example.io/org/provider-a:v1.0.0")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			name, ic, err := ConfigName(context.Background(), tc.args.config, tc.args.ref, tc.args.resolved)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nConfigName(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.name, name); diff != "" {
				t.Errorf("\n%s\nConfigName(...): -want name, +got name:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.imageConfig, ic); diff != "" {
				t.Errorf("\n%s\nConfigName(...): -want ImageConfig, +got ImageConfig:\n%s", tc.reason, diff)
			}
		})
	}
}
