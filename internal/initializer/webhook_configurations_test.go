/*
Copyright 2022 The Crossplane Authors.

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

package initializer

import (
	"bytes"
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/spf13/afero"
	admv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	extv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
)

func TestWebhookConfigurations(t *testing.T) {
	type args struct {
		kube client.Client
		svc  admv1.ServiceReference
		opts []WebhookConfigurationsOption
	}

	type want struct {
		err error
	}

	fs := afero.NewMemMapFs()
	f, _ := fs.Create("/webhooks/manifests.yaml")
	_, _ = f.WriteString(webhookConfigs)

	fsWithMixedTypes := afero.NewMemMapFs()
	f, _ = fsWithMixedTypes.Create("/webhooks/manifests.yaml")
	_, _ = f.WriteString(webhookCRD)

	fsWithUsage := afero.NewMemMapFs()
	f, _ = fsWithUsage.Create("/webhooks/manifests.yaml")
	_, _ = f.WriteString(webhookConfigs)
	f, _ = fsWithUsage.Create("/webhooks/usage.yaml")
	_, _ = f.WriteString(usageWebhookConfig)

	secret := &corev1.Secret{
		Data: map[string][]byte{"tls.crt": []byte("CABUNDLE")},
	}
	sch := runtime.NewScheme()
	_ = admv1.AddToScheme(sch)
	_ = extv1.AddToScheme(sch)

	var p int32 = 1234

	svc := admv1.ServiceReference{
		Name:      "a",
		Namespace: "b",
		Port:      &p,
	}

	cases := map[string]struct {
		reason string
		args
		want
	}{
		"Success": {
			reason: "If a proper webhook TLS is given, then webhook configurations should have the configs injected and operations should succeed",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fs),
				},
				svc: svc,
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok {
							secret.DeepCopyInto(s)
							return nil
						}
						return kerrors.NewNotFound(schema.GroupResource{}, "")
					},
					MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
						switch c := obj.(type) {
						case *admv1.ValidatingWebhookConfiguration:
							for _, w := range c.Webhooks {
								if !bytes.Equal(w.ClientConfig.CABundle, []byte("CABUNDLE")) {
									t.Errorf("unexpected certificate bundle content: %sch", string(w.ClientConfig.CABundle))
								}
							}
						case *admv1.MutatingWebhookConfiguration:
							for _, w := range c.Webhooks {
								if !bytes.Equal(w.ClientConfig.CABundle, []byte("CABUNDLE")) {
									t.Errorf("unexpected certificate bundle content: %sch", string(w.ClientConfig.CABundle))
								}
							}
						default:
							t.Error("unexpected type")
						}
						return nil
					},
				},
			},
		},
		"CertNotFound": {
			reason: "If TLS Secret cannot be found, then it should not proceed",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fs),
				},
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(errBoom),
				},
			},
			want: want{
				err: errors.Wrap(errBoom, errGetWebhookSecret),
			},
		},
		"CertKeyEmpty": {
			reason: "If the TLS Secret does not have a CA bundle, then it should not proceed",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fs),
				},
				kube: &test.MockClient{
					MockGet: test.NewMockGetFn(nil),
				},
			},
			want: want{
				err: errors.Errorf(errFmtNoTLSCrtInSecret, "/"),
			},
		},
		"ApplyFailed": {
			reason: "If it cannot apply webhook configurations, then it should not proceed",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fs),
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok {
							secret.DeepCopyInto(s)
							return nil
						}
						return errBoom
					},
				},
				svc: svc,
			},
			want: want{
				err: errors.Wrap(errors.Wrap(errBoom, "cannot get object"), errApplyWebhookConfiguration),
			},
		},
		"SuccessFailurePolicyOverride": {
			reason: "The failurePolicy of the webhooks of only the targeted configuration should be overridden",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fsWithUsage),
					WithFailurePolicyOverride("crossplane-no-usages", admv1.Ignore),
				},
				svc: svc,
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok {
							secret.DeepCopyInto(s)
							return nil
						}
						return kerrors.NewNotFound(schema.GroupResource{}, "")
					},
					MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
						c, ok := obj.(*admv1.ValidatingWebhookConfiguration)
						if !ok {
							return nil
						}
						want := admv1.Fail
						if c.GetName() == "crossplane-no-usages" {
							want = admv1.Ignore
						}
						for _, w := range c.Webhooks {
							if w.FailurePolicy == nil || *w.FailurePolicy != want {
								t.Errorf("unexpected failurePolicy for %q: want %q", c.GetName(), want)
							}
							if !bytes.Equal(w.ClientConfig.CABundle, []byte("CABUNDLE")) {
								t.Errorf("unexpected certificate bundle content: %s", string(w.ClientConfig.CABundle))
							}
						}
						return nil
					},
				},
			},
		},
		"SuccessSkippedConfiguration": {
			reason: "A skipped configuration should not be applied while others still are",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fsWithUsage),
					WithSkippedConfigurations("crossplane-no-usages"),
				},
				svc: svc,
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok {
							secret.DeepCopyInto(s)
							return nil
						}
						return kerrors.NewNotFound(schema.GroupResource{}, "")
					},
					MockCreate: func(_ context.Context, obj client.Object, _ ...client.CreateOption) error {
						if obj.GetName() == "crossplane-no-usages" {
							t.Error("crossplane-no-usages should have been skipped")
						}
						return nil
					},
				},
			},
		},
		"NonWebhookType": {
			reason: "Only webhook configuration types can be processed",
			args: args{
				opts: []WebhookConfigurationsOption{
					WithWebhookConfigurationsFs(fsWithMixedTypes),
				},
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						if s, ok := obj.(*corev1.Secret); ok {
							secret.DeepCopyInto(s)
							return nil
						}
						return errBoom
					},
				},
				svc: svc,
			},
			want: want{
				err: errors.Errorf("only MutatingWebhookConfiguration and ValidatingWebhookConfiguration kinds are accepted, got %s", "*v1.CustomResourceDefinition"),
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := NewWebhookConfigurations(
				"/webhooks",
				sch,
				types.NamespacedName{},
				tc.args.svc,
				tc.opts...).Run(context.TODO(), tc.kube)
			if diff := cmp.Diff(tc.err, err, test.EquateErrors()); diff != "" {
				t.Errorf("\n%sch\nRun(...): -want err, +got err:\n%s", tc.reason, diff)
			}
		})
	}
}

const (
	webhookConfigs = `
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  creationTimestamp: null
  name: validating-webhook-configuration
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    service:
      name: webhook-service
      namespace: system
      path: /validate
  failurePolicy: Fail
  name: compositeresourcedefinitions
  rules:
  - apiGroups:
    - apiextensions.crossplane.io
    apiVersions:
    - v1
    operations:
    - CREATE
    - UPDATE
    - DELETE
    resources:
    - compositeresourcedefinitions
  sideEffects: None
---
apiVersion: admissionregistration.k8s.io/v1
kind: MutatingWebhookConfiguration
metadata:
  creationTimestamp: null
  name: validating-webhook-configuration
webhooks:
- admissionReviewVersions:
  - v1
  clientConfig:
    service:
      name: webhook-service
      namespace: system
      path: /validate
  failurePolicy: Fail
  name: compositeresourcedefinitions
  rules:
  - apiGroups:
    - apiextensions.crossplane.io
    apiVersions:
    - v1
    operations:
    - CREATE
    - UPDATE
    - DELETE
    resources:
    - compositeresourcedefinitions
  sideEffects: None
`

	usageWebhookConfig = `
apiVersion: admissionregistration.k8s.io/v1
kind: ValidatingWebhookConfiguration
metadata:
  name: crossplane-no-usages
webhooks:
  - admissionReviewVersions:
      - v1
    clientConfig:
      service:
        name: webhook-service
        namespace: system
        path: /validate-no-usages
    failurePolicy: Fail
    name: nousages.protection.crossplane.io
    objectSelector:
      matchLabels:
        crossplane.io/in-use: "true"
    rules:
      - apiGroups:
          - '*'
        apiVersions:
          - '*'
        operations:
          - DELETE
        resources:
          - '*'
    sideEffects: NoneOnDryRun
`
)

func TestRemoveValidatingWebhooks(t *testing.T) {
	type params struct {
		configName   string
		webhookNames []string
	}

	type args struct {
		ctx  context.Context
		kube client.Client
	}

	type want struct {
		err error
	}

	cases := map[string]struct {
		reason string
		params params
		args   args
		want   want
	}{
		"NotFound": {
			reason: "If the config isn't found we should return early.",
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, _ client.Object) error {
						return kerrors.NewNotFound(schema.GroupResource{}, "")
					},
				},
			},
		},
		"NoOp": {
			reason: "If the config doesn't have any entries to delete we should return early.",
			params: params{
				configName:   "some-config",
				webhookNames: []string{"delete-me"},
			},
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						obj.(*admv1.ValidatingWebhookConfiguration).Webhooks = []admv1.ValidatingWebhook{
							{Name: "dont-delete-me"},
						}
						return nil
					},
				},
			},
		},
		"DeleteError": {
			reason: "We should return any error we encounter deleting the config.",
			params: params{
				configName:   "some-config",
				webhookNames: []string{"delete-me"},
			},
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						obj.(*admv1.ValidatingWebhookConfiguration).Webhooks = []admv1.ValidatingWebhook{
							{Name: "delete-me"},
						}
						return nil
					},
					MockDelete: func(_ context.Context, _ client.Object, _ ...client.DeleteOption) error {
						return errBoom
					},
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"UpdateError": {
			reason: "We should return any error we encounter updating the config.",
			params: params{
				configName:   "some-config",
				webhookNames: []string{"delete-me"},
			},
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						obj.(*admv1.ValidatingWebhookConfiguration).Webhooks = []admv1.ValidatingWebhook{
							{Name: "delete-me"},
							{Name: "dont-delete-me"},
						}
						return nil
					},
					MockUpdate: func(_ context.Context, _ client.Object, _ ...client.UpdateOption) error {
						return errBoom
					},
				},
			},
			want: want{
				err: cmpopts.AnyError,
			},
		},
		"SuccessDeleteWholeConfig": {
			reason: "We should delete the whole config when removing its last webhook.",
			params: params{
				configName:   "some-config",
				webhookNames: []string{"delete-me"},
			},
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						obj.(*admv1.ValidatingWebhookConfiguration).Webhooks = []admv1.ValidatingWebhook{
							{Name: "delete-me"},
						}
						return nil
					},
					MockDelete: func(_ context.Context, _ client.Object, _ ...client.DeleteOption) error {
						return nil
					},
				},
			},
		},
		"Success": {
			reason: "We should remove only the named webhooks, and maintain the order of the rest.",
			params: params{
				configName:   "some-config",
				webhookNames: []string{"delete-me"},
			},
			args: args{
				kube: &test.MockClient{
					MockGet: func(_ context.Context, _ client.ObjectKey, obj client.Object) error {
						obj.(*admv1.ValidatingWebhookConfiguration).Webhooks = []admv1.ValidatingWebhook{
							{Name: "delete-me"},
							{Name: "dont-delete-me"},
							{Name: "also-dont-delete-me"},
						}
						return nil
					},
					MockUpdate: func(_ context.Context, got client.Object, _ ...client.UpdateOption) error {
						want := &admv1.ValidatingWebhookConfiguration{
							Webhooks: []admv1.ValidatingWebhook{
								{Name: "dont-delete-me"},
								{Name: "also-dont-delete-me"},
							},
						}

						if diff := cmp.Diff(want, got); diff != "" {
							t.Error(diff)
						}

						return nil
					},
				},
			},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := NewValidatingWebhookRemover(tc.params.configName, tc.params.webhookNames...).Run(tc.args.ctx, tc.args.kube)
			if diff := cmp.Diff(tc.want.err, err, cmpopts.EquateErrors()); diff != "" {
				t.Errorf("\n%s\nRun(...): -want err, +got err:\n%s", tc.reason, diff)
			}
		})
	}
}
