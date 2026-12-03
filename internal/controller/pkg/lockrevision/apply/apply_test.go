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

package apply

import (
	"context"
	"maps"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"

	extv1alpha1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1alpha1"
	v1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
	"github.com/crossplane/crossplane/v2/internal/controller/pkg/lockrevision/content"
	"github.com/crossplane/crossplane/v2/internal/ssa"
)

var errBoom = errors.New("boom")

var _ ssa.ManagedFieldsUpgrader = &MockUpgrader{}

type MockUpgrader struct {
	MockUpgrade func(ctx context.Context, obj client.Object) error
}

func (m *MockUpgrader) Upgrade(ctx context.Context, obj client.Object) error {
	return m.MockUpgrade(ctx, obj)
}

const namespace = "crossplane-system"

func provider(name string) *v1.Provider {
	p := &v1.Provider{}
	p.SetGroupVersionKind(v1.ProviderGroupVersionKind)
	p.SetName(name)
	p.SetUID(types.UID(name + "-uid"))
	return p
}

func providerRevision(name string) *v1.ProviderRevision {
	r := &v1.ProviderRevision{}
	r.SetGroupVersionKind(v1.ProviderRevisionGroupVersionKind)
	r.SetName(name)
	r.SetUID(types.UID(name + "-uid"))
	return r
}

// owners returns the owner references Desired sets: the revision as
// controller, and the package as owner.
func owners() []any {
	return []any{
		map[string]any{
			"apiVersion":         "pkg.crossplane.io/v1",
			"kind":               "ProviderRevision",
			"name":               "provider-nop-abc",
			"uid":                "provider-nop-abc-uid",
			"controller":         true,
			"blockOwnerDeletion": true,
		},
		map[string]any{
			"apiVersion": "pkg.crossplane.io/v1",
			"kind":       "Provider",
			"name":       "provider-nop",
			"uid":        "provider-nop-uid",
		},
	}
}

func crd(name string, extra map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"group": "nop.crossplane.io"}
	maps.Copy(spec, extra)
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	}}
}

func mrd(name string, extra map[string]any) *unstructured.Unstructured {
	u := crd(name, extra)
	u.SetAPIVersion("apiextensions.crossplane.io/v1alpha1")
	u.SetKind("ManagedResourceDefinition")
	return u
}

func withOwners(u *unstructured.Unstructured, refs []any) *unstructured.Unstructured {
	u.Object["metadata"].(map[string]any)["ownerReferences"] = refs
	return u
}

func webhookConversion(cc map[string]any) map[string]any {
	return map[string]any{"strategy": "Webhook", "webhook": map[string]any{"conversionReviewVersions": []any{"v1"}, "clientConfig": cc}}
}

func tlsSecret(crt []byte) test.ObjectFn {
	return func(o client.Object) error {
		s, ok := o.(*corev1.Secret)
		if !ok {
			return errors.Errorf("unexpected %T", o)
		}
		s.Data = map[string][]byte{"tls.crt": crt}
		return nil
	}
}

// controlledServices returns a list function that lists Services with the
// supplied names, which provider-nop controls, and one another provider
// controls.
func controlledServices(names ...string) test.MockListFn {
	return func(_ context.Context, obj client.ObjectList, _ ...client.ListOption) error {
		l, ok := obj.(*corev1.ServiceList)
		if !ok {
			return errors.Errorf("unexpected %T", obj)
		}
		ctrl := func(p string) []metav1.OwnerReference {
			return []metav1.OwnerReference{{APIVersion: "pkg.crossplane.io/v1", Kind: "Provider", Name: p, Controller: new(true)}}
		}
		l.Items = []corev1.Service{{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "aaa-other", OwnerReferences: ctrl("provider-other")}}}
		for _, n := range names {
			l.Items = append(l.Items, corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: n, OwnerReferences: ctrl("provider-nop")}})
		}
		return nil
	}
}

func TestDesired(t *testing.T) {
	type params struct {
		client client.Client
	}
	type args struct {
		o *unstructured.Unstructured
	}
	type want struct {
		o   *unstructured.Unstructured
		err error
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"Owners": {
			reason: "The revision controls the object and the package owns it, replacing any owner references the package set.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args: args{o: withOwners(crd("nops.nop.crossplane.io", nil), []any{map[string]any{
				"apiVersion": "example.org/v1", "kind": "Stray", "name": "stray", "uid": "stray-uid",
			}})},
			want: want{o: withOwners(crd("nops.nop.crossplane.io", nil), owners())},
		},
		"InactiveMRD": {
			reason: "Applying a package leaves whether an MRD is active to the activation policy controller.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, ""))}},
			args:   args{o: mrd("nops.nop.crossplane.io", map[string]any{"state": "Inactive"})},
			want:   want{o: withOwners(mrd("nops.nop.crossplane.io", nil), owners())},
		},
		"InactiveMRDAlreadyActive": {
			reason: "Applying a package keeps an MRD the activation policy controller activated active. An MRD can't become inactive, and staging the live MRD may have applied its state.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, func(o client.Object) error {
				o.(*extv1alpha1.ManagedResourceDefinition).Spec.State = extv1alpha1.ManagedResourceDefinitionActive
				return nil
			})}},
			args: args{o: mrd("nops.nop.crossplane.io", map[string]any{"state": "Inactive"})},
			want: want{o: withOwners(mrd("nops.nop.crossplane.io", map[string]any{"state": "Active"}), owners())},
		},
		"GetLiveMRDError": {
			reason: "We should return an error if we can't tell whether an MRD is already active.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{o: mrd("nops.nop.crossplane.io", nil)},
			want:   want{err: errors.Wrapf(errBoom, "cannot get ManagedResourceDefinition %s", "nops.nop.crossplane.io")},
		},
		"ActiveMRD": {
			reason: "A provider without safe start activates its MRDs.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{o: mrd("nops.nop.crossplane.io", map[string]any{"state": "Active"})},
			want:   want{o: withOwners(mrd("nops.nop.crossplane.io", map[string]any{"state": "Active"}), owners())},
		},
		"CRDStateIsNotSpecial": {
			reason: "Only an MRD's state is the activation policy controller's to decide.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{o: crd("nops.nop.crossplane.io", map[string]any{"state": "Inactive"})},
			want:   want{o: withOwners(crd("nops.nop.crossplane.io", map[string]any{"state": "Inactive"}), owners())},
		},
		"ConversionWebhook": {
			reason: "A CRD that converts with a webhook calls the Service the package controls on the webhook port, and trusts its TLS certificate.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, tlsSecret([]byte("CA"))), MockList: controlledServices("provider-nop")}},
			args: args{o: crd("nops.nop.crossplane.io", map[string]any{
				"conversion": webhookConversion(map[string]any{"service": map[string]any{"name": "wrong", "path": "/convert"}}),
			})},
			want: want{o: withOwners(crd("nops.nop.crossplane.io", map[string]any{
				"conversion": webhookConversion(map[string]any{
					"service":  map[string]any{"name": "provider-nop", "namespace": namespace, "port": int64(9443), "path": "/convert"},
					"caBundle": "Q0E=",
				}),
			}), owners())},
		},
		"ValidatingWebhookConfiguration": {
			reason: "A webhook configuration is named after its package, and each webhook calls the Service the package controls, whatever its runtime config names it, and trusts its TLS certificate.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, tlsSecret([]byte("CA"))), MockList: controlledServices("nop-webhooks", "zzz-second")}},
			args: args{o: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "admissionregistration.k8s.io/v1",
				"kind":       "ValidatingWebhookConfiguration",
				"metadata":   map[string]any{"name": "validating-webhook-configuration"},
				"webhooks": []any{
					map[string]any{"name": "a.nop.crossplane.io", "clientConfig": map[string]any{"service": map[string]any{"path": "/validate-a"}}},
					map[string]any{"name": "b.nop.crossplane.io"},
				},
			}}},
			want: want{o: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "admissionregistration.k8s.io/v1",
				"kind":       "ValidatingWebhookConfiguration",
				"metadata":   map[string]any{"name": "crossplane-provider-provider-nop", "ownerReferences": owners()},
				"webhooks": []any{
					map[string]any{"name": "a.nop.crossplane.io", "clientConfig": map[string]any{
						"service":  map[string]any{"name": "nop-webhooks", "namespace": namespace, "port": int64(9443), "path": "/validate-a"},
						"caBundle": "Q0E=",
					}},
					map[string]any{"name": "b.nop.crossplane.io", "clientConfig": map[string]any{
						"service":  map[string]any{"name": "nop-webhooks", "namespace": namespace, "port": int64(9443)},
						"caBundle": "Q0E=",
					}},
				},
			}}},
		},
		"GetTLSSecretError": {
			reason: "We should return an error if we can't get the package's webhook TLS certificate.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(errBoom)}},
			args:   args{o: &unstructured.Unstructured{Object: map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingWebhookConfiguration"}}},
			want:   want{err: errors.Wrapf(errBoom, "cannot get the webhook TLS certificate of %s", "provider-nop")},
		},
		"EmptyTLSCertificate": {
			reason: "We should return an error rather than configure a webhook nothing can trust.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, tlsSecret(nil))}},
			args:   args{o: &unstructured.Unstructured{Object: map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingWebhookConfiguration"}}},
			want:   want{err: errors.Errorf("the webhook TLS certificate of %s is empty", "provider-nop")},
		},
		"ListServicesError": {
			reason: "We should return an error if we can't list the Services the package controls.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, tlsSecret([]byte("CA"))), MockList: test.NewMockListFn(errBoom)}},
			args:   args{o: &unstructured.Unstructured{Object: map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "MutatingWebhookConfiguration"}}},
			want:   want{err: errors.Wrapf(errBoom, "cannot list the Services of %s", "provider-nop")},
		},
		"NoService": {
			reason: "A package that controls no Service, because an external controller runs its runtime, serves webhooks at the Service named after it.",
			params: params{client: &test.MockClient{MockGet: test.NewMockGetFn(nil, tlsSecret([]byte("CA"))), MockList: controlledServices()}},
			args: args{o: crd("nops.nop.crossplane.io", map[string]any{
				"conversion": webhookConversion(map[string]any{"service": map[string]any{"path": "/convert"}}),
			})},
			want: want{o: withOwners(crd("nops.nop.crossplane.io", map[string]any{
				"conversion": webhookConversion(map[string]any{
					"service":  map[string]any{"name": "provider-nop", "namespace": namespace, "port": int64(9443), "path": "/convert"},
					"caBundle": "Q0E=",
				}),
			}), owners())},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			in := tc.args.o.DeepCopy()
			a := New(tc.params.client, namespace)

			got, err := a.Desired(context.Background(), tc.args.o, providerRevision("provider-nop-abc"), provider("provider-nop"))
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\na.Desired(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.o, got); diff != "" {
				t.Errorf("\n%s\na.Desired(...): -want, +got:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(in, tc.args.o); diff != "" {
				t.Errorf("\n%s\na.Desired(...): must not modify its input: -before, +after:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestNeedsCA(t *testing.T) {
	cases := map[string]struct {
		reason string
		o      *unstructured.Unstructured
		want   bool
	}{
		"ValidatingWebhookConfiguration": {
			reason: "A validating webhook configuration calls the package's webhook server.",
			o:      &unstructured.Unstructured{Object: map[string]any{"kind": "ValidatingWebhookConfiguration"}},
			want:   true,
		},
		"MutatingWebhookConfiguration": {
			reason: "A mutating webhook configuration calls the package's webhook server.",
			o:      &unstructured.Unstructured{Object: map[string]any{"kind": "MutatingWebhookConfiguration"}},
			want:   true,
		},
		"CRDWebhookConversion": {
			reason: "A CRD that converts with a webhook calls the package's webhook server.",
			o:      crd("nops.nop.crossplane.io", map[string]any{"conversion": map[string]any{"strategy": "Webhook"}}),
			want:   true,
		},
		"MRDWebhookConversion": {
			reason: "An MRD that converts with a webhook calls the package's webhook server.",
			o:      mrd("nops.nop.crossplane.io", map[string]any{"conversion": map[string]any{"strategy": "Webhook"}}),
			want:   true,
		},
		"CRDNoConversion": {
			reason: "A CRD that converts without a webhook calls nothing.",
			o:      crd("nops.nop.crossplane.io", map[string]any{"conversion": map[string]any{"strategy": "None"}}),
			want:   false,
		},
		"XRD": {
			reason: "Crossplane, not the package, serves an XRD's webhooks.",
			o:      &unstructured.Unstructured{Object: map[string]any{"kind": "CompositeResourceDefinition", "spec": map[string]any{"conversion": map[string]any{"strategy": "Webhook"}}}},
			want:   false,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := NeedsCA(tc.o)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nNeedsCA(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestInjectWebhook(t *testing.T) {
	type args struct {
		o  *unstructured.Unstructured
		ca []byte
	}

	cases := map[string]struct {
		reason string
		args   args
		want   *unstructured.Unstructured
	}{
		"NoCA": {
			reason: "Without a certificate a webhook still calls the package's Service, but trusts no new CA bundle.",
			args: args{o: &unstructured.Unstructured{Object: map[string]any{
				"kind":     "MutatingWebhookConfiguration",
				"metadata": map[string]any{"name": "mutating-webhook-configuration"},
				"webhooks": []any{map[string]any{"name": "a", "clientConfig": map[string]any{"caBundle": "b2xk"}}},
			}}},
			want: &unstructured.Unstructured{Object: map[string]any{
				"kind":     "MutatingWebhookConfiguration",
				"metadata": map[string]any{"name": "crossplane-provider-provider-nop"},
				"webhooks": []any{map[string]any{"name": "a", "clientConfig": map[string]any{
					"caBundle": "b2xk",
					"service":  map[string]any{"name": "provider-nop", "namespace": namespace, "port": int64(9443)},
				}}},
			}},
		},
		"MalformedWebhook": {
			reason: "A webhook that isn't an object is left alone.",
			args: args{o: &unstructured.Unstructured{Object: map[string]any{
				"kind":     "ValidatingWebhookConfiguration",
				"webhooks": []any{"nonsense"},
			}}, ca: []byte("CA")},
			want: &unstructured.Unstructured{Object: map[string]any{
				"kind":     "ValidatingWebhookConfiguration",
				"metadata": map[string]any{"name": "crossplane-provider-provider-nop"},
				"webhooks": []any{"nonsense"},
			}},
		},
		"ConversionWithoutClientConfig": {
			reason: "A conversion webhook with no client config gets one.",
			args:   args{o: crd("nops.nop.crossplane.io", map[string]any{"conversion": map[string]any{"strategy": "Webhook"}}), ca: []byte("CA")},
			want: crd("nops.nop.crossplane.io", map[string]any{"conversion": map[string]any{
				"strategy": "Webhook",
				"webhook": map[string]any{"clientConfig": map[string]any{
					"service":  map[string]any{"name": "provider-nop", "namespace": namespace, "port": int64(9443)},
					"caBundle": "Q0E=",
				}},
			}}),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := InjectWebhook(tc.args.o, tc.args.ca, "Provider", "provider-nop", "provider-nop", namespace)
			if diff := cmp.Diff(nil, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nInjectWebhook(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want, tc.args.o); diff != "" {
				t.Errorf("\n%s\nInjectWebhook(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestApply(t *testing.T) {
	ctrl := metav1.OwnerReference{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: "new", UID: "new-uid", Controller: new(true)}
	old := metav1.OwnerReference{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: "old", UID: "old-uid", Controller: new(true)}
	demoted := old
	demoted.Controller = new(false)

	// desired is what a revision applies. It carries server fields, as if
	// it were read back from the API server.
	desired := func() *unstructured.Unstructured {
		u := crd("nops.nop.crossplane.io", nil)
		u.SetOwnerReferences([]metav1.OwnerReference{ctrl})
		u.SetResourceVersion("42")
		u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "kubectl"}})
		return u
	}
	// applied is what Apply sends: desired without server fields.
	applied := func() *unstructured.Unstructured {
		u := crd("nops.nop.crossplane.io", nil)
		u.SetOwnerReferences([]metav1.OwnerReference{ctrl})
		return u
	}
	live := func(refs ...metav1.OwnerReference) *unstructured.Unstructured {
		u := crd("nops.nop.crossplane.io", nil)
		u.SetOwnerReferences(refs)
		u.SetResourceVersion("41")
		return u
	}
	notFound := kerrors.NewNotFound(schema.GroupResource{}, "nops.nop.crossplane.io")

	type args struct {
		live    *unstructured.Unstructured
		get     error
		upgrade error
		update  error
		patch   error
	}
	type want struct {
		err      error
		upgraded client.Object
		updated  client.Object
		applied  client.Object
		patch    types.PatchType
		opts     client.PatchOptions
	}
	applyOpts := client.PatchOptions{FieldManager: FieldOwner, Force: new(true)}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"Create": {
			reason: "An object that doesn't exist yet is applied with server-side apply as the lock revision field manager, forcing ownership.",
			args:   args{get: notFound},
			want:   want{applied: applied(), patch: types.ApplyPatchType, opts: applyOpts},
		},
		"GetError": {
			reason: "We should return an error if we can't get the live object.",
			args:   args{get: errBoom},
			want:   want{err: errors.Wrapf(errBoom, "cannot get %s %s", "CustomResourceDefinition", "nops.nop.crossplane.io")},
		},
		"TakeOver": {
			reason: "An existing object's fields are taken over before applying, so applying can remove fields an earlier writer set.",
			args:   args{live: live(ctrl)},
			want:   want{upgraded: live(ctrl), applied: applied(), patch: types.ApplyPatchType, opts: applyOpts},
		},
		"UpgradeError": {
			reason: "We should return an error if we can't take over an existing object's fields.",
			args:   args{live: live(ctrl), upgrade: errBoom},
			want: want{
				upgraded: live(ctrl),
				err:      errors.Wrapf(errBoom, "cannot take over the fields of %s %s", "CustomResourceDefinition", "nops.nop.crossplane.io"),
			},
		},
		"DemoteOtherController": {
			reason: "Another controller is demoted to an owner before applying, so the object never has two controllers.",
			args:   args{live: live(old)},
			want: want{
				upgraded: live(old),
				updated:  live(demoted),
				applied:  applied(),
				patch:    types.ApplyPatchType,
				opts:     applyOpts,
			},
		},
		"DemoteError": {
			reason: "We should return an error if we can't demote another controller.",
			args:   args{live: live(old), update: errBoom},
			want: want{
				upgraded: live(old),
				updated:  live(demoted),
				err:      errors.Wrapf(errBoom, "cannot demote the controller of %s", "nops.nop.crossplane.io"),
			},
		},
		"ApplyError": {
			reason: "We should return an error if we can't apply the object.",
			args:   args{get: notFound, patch: errBoom},
			want: want{
				applied: applied(),
				patch:   types.ApplyPatchType,
				opts:    applyOpts,
				err:     errors.Wrapf(errBoom, "cannot apply %s %s", "CustomResourceDefinition", "nops.nop.crossplane.io"),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := want{}
			c := &test.MockClient{
				MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
					if tc.args.get != nil {
						return tc.args.get
					}
					tc.args.live.DeepCopyInto(obj.(*unstructured.Unstructured))
					return nil
				},
				MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
					got.updated = obj.DeepCopyObject().(client.Object)
					return tc.args.update
				},
				MockPatch: func(_ context.Context, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
					got.applied = obj.DeepCopyObject().(client.Object)
					got.patch = p.Type()
					got.opts.ApplyOptions(opts)
					return tc.args.patch
				},
				MockScheme: runtime.NewScheme,
			}
			u := &MockUpgrader{MockUpgrade: func(_ context.Context, obj client.Object) error {
				got.upgraded = obj.DeepCopyObject().(client.Object)
				return tc.args.upgrade
			}}
			a := New(c, namespace, WithManagedFieldsUpgrader(u))

			got.err = a.Apply(context.Background(), desired())
			if diff := cmp.Diff(tc.want, got, test.EquateErrors(), cmp.AllowUnexported(want{})); diff != "" {
				t.Errorf("\n%s\na.Apply(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestApplyObject(t *testing.T) {
	desired := func() *corev1.Service {
		return &corev1.Service{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "provider-nop"},
		}
	}
	// applied is what ApplyObject sends: the desired object, as
	// unstructured.
	applied := func() *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
		u.SetAPIVersion("v1")
		u.SetKind("Service")
		u.SetNamespace(namespace)
		u.SetName("provider-nop")
		return u
	}
	// fromServer is what the API server returns: the applied object, with
	// the fields it sets.
	fromServer := desired()
	fromServer.SetResourceVersion("42")
	fromServer.Spec.ClusterIP = "10.0.0.1"

	type want struct {
		err     error
		applied client.Object
		opts    client.PatchOptions
		object  client.Object
	}

	cases := map[string]struct {
		reason string
		patch  error
		want   want
	}{
		"Applied": {
			reason: "A typed object should be applied as the Applier's field owner, and updated with what the API server returns.",
			want: want{
				applied: applied(),
				opts:    client.PatchOptions{FieldManager: "example.org/owner", Force: new(true)},
				object:  fromServer,
			},
		},
		"ApplyError": {
			reason: "We should return an error if we can't apply the object.",
			patch:  errBoom,
			want: want{
				err:     errors.Wrapf(errBoom, "cannot apply %s %s", "Service", "provider-nop"),
				applied: applied(),
				opts:    client.PatchOptions{FieldManager: "example.org/owner", Force: new(true)},
				object:  desired(),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := want{}
			c := &test.MockClient{
				MockGet: test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "provider-nop")),
				MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, opts ...client.PatchOption) error {
					got.applied = obj.DeepCopyObject().(client.Object)
					got.opts.ApplyOptions(opts)
					if tc.patch != nil {
						return tc.patch
					}
					u, err := content.ToUnstructured(fromServer)
					if err != nil {
						return err
					}
					obj.(*unstructured.Unstructured).Object = u.Object
					return nil
				},
				MockScheme: runtime.NewScheme,
			}
			o := desired()
			got.err = New(c, namespace, WithFieldOwner("example.org/owner")).ApplyObject(context.Background(), o)
			got.object = o
			if diff := cmp.Diff(tc.want, got, test.EquateErrors(), cmp.AllowUnexported(want{})); diff != "" {
				t.Errorf("\n%s\na.ApplyObject(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestGet(t *testing.T) {
	s := runtime.NewScheme()
	if err := extv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	type want struct {
		live client.Object
		err  error
	}

	cases := map[string]struct {
		reason string
		o      *unstructured.Unstructured
		want   want
	}{
		"KnownKind": {
			reason: "We should read a kind the scheme knows as its Go type, so the client reads it from its cache.",
			o:      crd("nops.nop.crossplane.io", nil),
			want: want{live: &extv1.CustomResourceDefinition{
				TypeMeta:   metav1.TypeMeta{APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition"},
				ObjectMeta: metav1.ObjectMeta{Name: "nops.nop.crossplane.io", ResourceVersion: "42"},
			}},
		},
		"UnknownKind": {
			reason: "We should read a kind the scheme doesn't know as an unstructured object.",
			o:      mrd("nops.nop.crossplane.io", nil),
			want: want{live: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apiextensions.crossplane.io/v1alpha1",
				"kind":       "ManagedResourceDefinition",
				"metadata":   map[string]any{"name": "nops.nop.crossplane.io", "resourceVersion": "42"},
			}}},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &test.MockClient{
				MockGet: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
					obj.SetName(key.Name)
					obj.SetResourceVersion("42")
					return nil
				},
				MockScheme: func() *runtime.Scheme { return s },
			}
			live, err := Get(context.Background(), c, tc.o)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nGet(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.live, live); diff != "" {
				t.Errorf("\n%s\nGet(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDemote(t *testing.T) {
	want := metav1.OwnerReference{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: "new", UID: "new-uid", Controller: new(true)}
	other := metav1.OwnerReference{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: "old", UID: "old-uid", Controller: new(true)}
	pkg := metav1.OwnerReference{APIVersion: "pkg.crossplane.io/v1", Kind: "Provider", Name: "p", UID: "p-uid"}
	demoted := other
	demoted.Controller = new(false)

	type args struct {
		refs   []metav1.OwnerReference
		want   *metav1.OwnerReference
		update error
	}
	type result struct {
		Updated []metav1.OwnerReference
		Err     error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   result
	}{
		"NoController": {
			reason: "An object with no controller needs no demotion.",
			args:   args{refs: []metav1.OwnerReference{pkg}, want: &want},
			want:   result{},
		},
		"AlreadyController": {
			reason: "The supplied controller isn't demoted.",
			args:   args{refs: []metav1.OwnerReference{want, pkg}, want: &want},
			want:   result{},
		},
		"OtherController": {
			reason: "Another controller becomes a plain owner, and other owners are untouched.",
			args:   args{refs: []metav1.OwnerReference{pkg, other}, want: &want},
			want:   result{Updated: []metav1.OwnerReference{pkg, demoted}},
		},
		"NoWantedController": {
			reason: "Any controller is demoted if no controller is wanted.",
			args:   args{refs: []metav1.OwnerReference{other}},
			want:   result{Updated: []metav1.OwnerReference{demoted}},
		},
		"UpdateError": {
			reason: "We should return an error if we can't update the object.",
			args:   args{refs: []metav1.OwnerReference{other}, want: &want, update: errBoom},
			want: result{
				Updated: []metav1.OwnerReference{demoted},
				Err:     errors.Wrapf(errBoom, "cannot demote the controller of %s", "nops.nop.crossplane.io"),
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := result{}
			c := &test.MockClient{MockUpdate: func(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
				got.Updated = obj.GetOwnerReferences()
				return tc.args.update
			}}
			live := crd("nops.nop.crossplane.io", nil)
			live.SetOwnerReferences(tc.args.refs)

			got.Err = Demote(context.Background(), c, live, tc.args.want)
			if diff := cmp.Diff(tc.want, got, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nDemote(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestDryRun(t *testing.T) {
	o := crd("nops.nop.crossplane.io", nil)
	o.SetResourceVersion("42")

	type result struct {
		Applied *unstructured.Unstructured
		Patch   types.PatchType
		Opts    client.PatchOptions
		Err     error
	}

	cases := map[string]struct {
		reason string
		patch  error
		want   result
	}{
		"DryRun": {
			reason: "A dry run applies the object as the lock revision field manager without persisting it, ignoring its resource version.",
			want: result{
				Applied: crd("nops.nop.crossplane.io", nil),
				Patch:   types.ApplyPatchType,
				Opts:    client.PatchOptions{FieldManager: FieldOwner, Force: new(true), DryRun: []string{metav1.DryRunAll}},
			},
		},
		"Error": {
			reason: "We should return the API server's error, which says why the object is invalid.",
			patch:  errBoom,
			want: result{
				Applied: crd("nops.nop.crossplane.io", nil),
				Patch:   types.ApplyPatchType,
				Opts:    client.PatchOptions{FieldManager: FieldOwner, Force: new(true), DryRun: []string{metav1.DryRunAll}},
				Err:     errBoom,
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := result{}
			c := &test.MockClient{MockPatch: func(_ context.Context, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				got.Applied = obj.(*unstructured.Unstructured).DeepCopy()
				got.Patch = p.Type()
				got.Opts.ApplyOptions(opts)
				return tc.patch
			}}
			a := New(c, namespace)

			got.Err = a.DryRun(context.Background(), o)
			if diff := cmp.Diff(tc.want, got, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\na.DryRun(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

// established returns a typed CRD with the supplied versions.
func established(name string, ok bool, versions ...extv1.CustomResourceDefinitionVersion) *extv1.CustomResourceDefinition {
	status := extv1.ConditionFalse
	if ok {
		status = extv1.ConditionTrue
	}
	c := &extv1.CustomResourceDefinition{}
	c.SetName(name)
	c.Spec.Versions = versions
	c.Status.Conditions = []extv1.CustomResourceDefinitionCondition{{Type: extv1.Established, Status: status}}
	return c
}

// crds returns a MockGetFn that serves the supplied CRDs, and the supplied
// MRD.
func crds(m *unstructured.Unstructured, cs ...*extv1.CustomResourceDefinition) test.MockGetFn {
	return func(_ context.Context, key client.ObjectKey, obj client.Object) error {
		switch o := obj.(type) {
		case *extv1alpha1.ManagedResourceDefinition:
			if m == nil || m.GetName() != key.Name {
				return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
			}
			return runtime.DefaultUnstructuredConverter.FromUnstructured(m.Object, o)
		case *extv1.CustomResourceDefinition:
			for _, c := range cs {
				if c.GetName() == key.Name {
					c.DeepCopyInto(o)
					return nil
				}
			}
			return kerrors.NewNotFound(schema.GroupResource{}, key.Name)
		}
		return errors.Errorf("unexpected %T", obj)
	}
}

func TestReady(t *testing.T) {
	v1alpha1 := extv1.CustomResourceDefinitionVersion{Name: "v1alpha1", Served: true, Storage: true}
	v1beta1 := extv1.CustomResourceDefinitionVersion{Name: "v1beta1", Served: true, Storage: true}
	// The API server defaults fields the package doesn't set.
	defaulted := extv1.CustomResourceDefinitionVersion{Name: "v1alpha1", Served: true, Storage: true, Deprecated: false, Subresources: &extv1.CustomResourceSubresources{}}

	versions := func(vs ...string) map[string]any {
		out := make([]any, 0, len(vs))
		for _, v := range vs {
			out = append(out, map[string]any{"name": v, "served": true, "storage": true})
		}
		return map[string]any{"versions": out}
	}

	xrd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.crossplane.io/v1",
		"kind":       "CompositeResourceDefinition",
		"metadata":   map[string]any{"name": "xnops.nop.example.org"},
		"spec": map[string]any{
			"group":      "nop.example.org",
			"names":      map[string]any{"kind": "XNop", "plural": "xnops"},
			"claimNames": map[string]any{"kind": "Nop", "plural": "nops"},
			"versions": []any{map[string]any{
				"name": "v1", "served": true, "referenceable": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}},
			}},
		},
	}}
	xrdCRDs := func() []*extv1.CustomResourceDefinition {
		rendered, err := content.RenderCRDs(xrd)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]*extv1.CustomResourceDefinition, 0, len(rendered))
		for _, r := range rendered {
			c := &extv1.CustomResourceDefinition{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(r.Object, c); err != nil {
				t.Fatal(err)
			}
			c.Status.Conditions = []extv1.CustomResourceDefinitionCondition{{Type: extv1.Established, Status: extv1.ConditionTrue}}
			out = append(out, c)
		}
		return out
	}()

	type args struct {
		get test.MockGetFn
		o   *unstructured.Unstructured
	}
	type want struct {
		ready bool
		msg   string
		err   error
	}

	cases := map[string]struct {
		reason string
		args   args
		want   want
	}{
		"CRDReady": {
			reason: "A CRD is ready once the API server serves what we applied, and has established it.",
			args:   args{get: crds(nil, established("nops.nop.crossplane.io", true, defaulted)), o: crd("nops.nop.crossplane.io", versions("v1alpha1"))},
			want:   want{ready: true},
		},
		"CRDMissing": {
			reason: "A CRD isn't ready until it exists.",
			args:   args{get: crds(nil), o: crd("nops.nop.crossplane.io", versions("v1alpha1"))},
			want:   want{msg: "waiting for CustomResourceDefinition nops.nop.crossplane.io to exist"},
		},
		"CRDGetError": {
			reason: "We should return an error if we can't get the CRD.",
			args:   args{get: test.NewMockGetFn(errBoom), o: crd("nops.nop.crossplane.io", versions("v1alpha1"))},
			want:   want{err: errors.Wrapf(errBoom, "cannot get CustomResourceDefinition %s", "nops.nop.crossplane.io")},
		},
		"CRDOldSchema": {
			reason: "A CRD isn't ready until the API server serves the schema we applied.",
			args:   args{get: crds(nil, established("nops.nop.crossplane.io", true, v1alpha1)), o: crd("nops.nop.crossplane.io", versions("v1beta1"))},
			want:   want{msg: "waiting for CustomResourceDefinition nops.nop.crossplane.io to serve the new schema"},
		},
		"CRDNotEstablished": {
			reason: "A CRD isn't ready until the API server establishes it.",
			args:   args{get: crds(nil, established("nops.nop.crossplane.io", false, v1beta1)), o: crd("nops.nop.crossplane.io", versions("v1beta1"))},
			want:   want{msg: "waiting for CustomResourceDefinition nops.nop.crossplane.io to be established"},
		},
		"MRDInactive": {
			reason: "An inactive MRD generates no CRD, so it's ready as soon as it's applied.",
			args: args{
				get: crds(mrd("nops.nop.crossplane.io", map[string]any{"state": "Inactive"})),
				o:   mrd("nops.nop.crossplane.io", versions("v1alpha1")),
			},
			want: want{ready: true},
		},
		"MRDGetError": {
			reason: "We should return an error if we can't get the live MRD.",
			args:   args{get: test.NewMockGetFn(errBoom), o: mrd("nops.nop.crossplane.io", versions("v1alpha1"))},
			want:   want{err: errors.Wrapf(errBoom, "cannot get ManagedResourceDefinition %s", "nops.nop.crossplane.io")},
		},
		"MRDActive": {
			reason: "An MRD the activation policy controller activated is ready once the CRD it generates serves its schema, though the applied MRD sets no state.",
			args: args{
				get: crds(mrd("nops.nop.crossplane.io", map[string]any{
					"state": "Active", "scope": "Cluster", "names": map[string]any{"kind": "Nop", "plural": "nops"},
					"versions": []any{map[string]any{"name": "v1alpha1", "served": true, "storage": true}},
				}), established("nops.nop.crossplane.io", true, defaulted)),
				o: mrd("nops.nop.crossplane.io", versions("v1alpha1")),
			},
			want: want{ready: true},
		},
		"MRDRenderedAsLive": {
			reason: "The CRD an MRD generates is rendered from the MRD as the API server has it, not as it was applied.",
			args: args{
				get: crds(mrd("nops.nop.crossplane.io", map[string]any{
					"state": "Active", "scope": "Cluster", "names": map[string]any{"kind": "Nop", "plural": "nops"},
					"versions": []any{map[string]any{"name": "v1beta1", "served": true, "storage": true}},
				}), established("nops.nop.crossplane.io", true, v1beta1)),
				o: mrd("nops.nop.crossplane.io", versions("v1alpha1")),
			},
			want: want{ready: true},
		},
		"MRDActiveCRDMissing": {
			reason: "An active MRD isn't ready until the CRD it generates exists.",
			args: args{
				get: crds(mrd("nops.nop.crossplane.io", map[string]any{
					"state": "Active", "scope": "Cluster", "names": map[string]any{"kind": "Nop", "plural": "nops"},
					"versions": []any{map[string]any{"name": "v1alpha1", "served": true, "storage": true}},
				})),
				o: mrd("nops.nop.crossplane.io", versions("v1alpha1")),
			},
			want: want{msg: "waiting for CustomResourceDefinition nops.nop.crossplane.io to exist"},
		},
		"XRDReady": {
			reason: "An XRD is ready once the CRDs for its composite resource and its claim serve its schema.",
			args:   args{get: crds(nil, xrdCRDs...), o: xrd},
			want:   want{ready: true},
		},
		"XRDClaimMissing": {
			reason: "An XRD that offers a claim isn't ready until the claim's CRD exists.",
			args:   args{get: crds(nil, xrdCRDs[0]), o: xrd},
			want:   want{msg: "waiting for CustomResourceDefinition nops.nop.example.org to exist"},
		},
		"NotASchema": {
			reason: "We should return an error if asked whether an object that defines no API is ready.",
			args:   args{get: crds(nil), o: &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.crossplane.io/v1", "kind": "Composition"}}},
			want:   want{err: errors.Errorf("%s isn't a CRD, MRD, or XRD", "Composition")},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			a := New(&test.MockClient{MockGet: tc.args.get}, namespace)
			ready, msg, err := a.Ready(context.Background(), tc.args.o)
			if diff := cmp.Diff(tc.want.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%s\na.Ready(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.ready, ready); diff != "" {
				t.Errorf("\n%s\na.Ready(...): -want ready, +got ready:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.msg, msg); diff != "" {
				t.Errorf("\n%s\na.Ready(...): -want message, +got message:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestContains(t *testing.T) {
	type args struct {
		got  any
		want any
	}
	cases := map[string]struct {
		reason string
		args   args
		want   bool
	}{
		"Subset": {
			reason: "An object contains what we applied if the API server added fields.",
			args: args{
				got:  map[string]any{"a": "x", "b": map[string]any{"c": true, "d": "defaulted"}},
				want: map[string]any{"a": "x", "b": map[string]any{"c": true}},
			},
			want: true,
		},
		"MissingField": {
			reason: "An object doesn't contain what we applied if it lacks a field we set.",
			args:   args{got: map[string]any{"a": "x"}, want: map[string]any{"a": "x", "b": "y"}},
			want:   false,
		},
		"DifferentValue": {
			reason: "An object doesn't contain what we applied if a field has another value.",
			args:   args{got: map[string]any{"a": "x"}, want: map[string]any{"a": "y"}},
			want:   false,
		},
		"NotAnObject": {
			reason: "A scalar doesn't contain an object.",
			args:   args{got: "x", want: map[string]any{"a": "x"}},
			want:   false,
		},
		"ListElementsContained": {
			reason: "A list contains what we applied if each element contains the element we applied at the same index.",
			args: args{
				got:  []any{map[string]any{"name": "v1", "served": true}, map[string]any{"name": "v2", "served": true}},
				want: []any{map[string]any{"name": "v1"}, map[string]any{"name": "v2"}},
			},
			want: true,
		},
		"ListLengthDiffers": {
			reason: "A list with an element we didn't apply doesn't contain what we applied, so a removed version isn't ready.",
			args:   args{got: []any{"v1", "v2"}, want: []any{"v1"}},
			want:   false,
		},
		"ListOrderDiffers": {
			reason: "List elements are compared in order.",
			args:   args{got: []any{"v2", "v1"}, want: []any{"v1", "v2"}},
			want:   false,
		},
		"NotAList": {
			reason: "A scalar doesn't contain a list.",
			args:   args{got: "v1", want: []any{"v1"}},
			want:   false,
		},
		"NumbersOfDifferentTypes": {
			reason: "Numbers are equal whether they were decoded as integers or floats.",
			args:   args{got: map[string]any{"port": int64(9443)}, want: map[string]any{"port": float64(9443)}},
			want:   true,
		},
		"NilWantedAbsent": {
			reason: "An absent field contains a field we applied as null.",
			args:   args{got: map[string]any{}, want: map[string]any{"a": nil}},
			want:   true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := Contains(tc.args.got, tc.args.want)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("\n%s\nContains(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestLive(t *testing.T) {
	s := runtime.NewScheme()
	if err := extv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	type want struct {
		live *unstructured.Unstructured
		err  error
	}

	cases := map[string]struct {
		reason string
		get    test.MockGetFn
		want   want
	}{
		"Exists": {
			reason: "We should return what we could apply of the live object: its name, labels, annotations, owner references, and spec, but nothing the API server records about it.",
			get: func(_ context.Context, key client.ObjectKey, obj client.Object) error {
				crd := obj.(*extv1.CustomResourceDefinition)
				crd.SetName(key.Name)
				crd.SetUID("uid")
				crd.SetResourceVersion("42")
				crd.SetGeneration(3)
				crd.SetLabels(map[string]string{"cool": "true"})
				crd.SetAnnotations(map[string]string{"very": "cool"})
				crd.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "pkg.crossplane.io/v1", Kind: "ProviderRevision", Name: "provider-nop-abc", UID: "provider-nop-abc-uid", Controller: new(true)}})
				crd.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "someone"}})
				crd.SetFinalizers([]string{"customresourcecleanup.apiextensions.k8s.io"})
				crd.Spec.Group = "nop.crossplane.io"
				crd.Status.StoredVersions = []string{"v1alpha1"}
				return nil
			},
			want: want{live: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apiextensions.k8s.io/v1",
				"kind":       "CustomResourceDefinition",
				"metadata": map[string]any{
					"name":        "nops.nop.crossplane.io",
					"labels":      map[string]any{"cool": "true"},
					"annotations": map[string]any{"very": "cool"},
					"ownerReferences": []any{map[string]any{
						"apiVersion": "pkg.crossplane.io/v1",
						"kind":       "ProviderRevision",
						"name":       "provider-nop-abc",
						"uid":        "provider-nop-abc-uid",
						"controller": true,
					}},
				},
				"spec": map[string]any{
					"group":    "nop.crossplane.io",
					"names":    map[string]any{"kind": "", "plural": ""},
					"scope":    "",
					"versions": nil,
				},
			}}},
		},
		"NotFound": {
			reason: "We should return nil if the object doesn't exist.",
			get:    test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, "nops.nop.crossplane.io")),
			want:   want{},
		},
		"GetError": {
			reason: "We should return an error if we can't get the object.",
			get:    test.NewMockGetFn(errBoom),
			want:   want{err: cmpopts.AnyError},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := &test.MockClient{MockGet: tc.get, MockScheme: func() *runtime.Scheme { return s }}
			live, err := Live(context.Background(), c, crd("nops.nop.crossplane.io", nil))
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nLive(...): -want error, +got error:\n%s", tc.reason, diff)
			}
			if diff := cmp.Diff(tc.want.live, live); diff != "" {
				t.Errorf("\n%s\nLive(...): -want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}
