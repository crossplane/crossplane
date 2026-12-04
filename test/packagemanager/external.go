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
	"time"

	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// An ExternalRuntime stands in for the controller that runs package runtimes
// when Crossplane's package runtime is External. For each active provider and
// function revision it provides a TLS Secret for the revision's webhooks, and
// reports its runtime healthy, as that controller would once it ran the
// runtime. It knows nothing of LockRevisions, so it reports nothing about the
// runtimes of inactive revisions.
type ExternalRuntime struct {
	client    client.Client
	namespace string
}

// NewExternalRuntime returns a stand-in for an external runtime controller.
func NewExternalRuntime(c client.Client, namespace string) *ExternalRuntime {
	return &ExternalRuntime{client: c, namespace: namespace}
}

// Run runs package runtimes until the context is done.
func (e *ExternalRuntime) Run(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		for _, l := range []pkgv1.PackageRevisionList{&pkgv1.ProviderRevisionList{}, &pkgv1.FunctionRevisionList{}} {
			if err := e.client.List(ctx, l); err != nil {
				continue
			}
			for _, r := range l.GetRevisions() {
				rr, ok := r.(pkgv1.PackageRevisionWithRuntime)
				if !ok || r.GetPackageRevisionSpec().DesiredState != pkgv1.PackageRevisionActive {
					continue
				}
				e.run(ctx, rr)
			}
		}
	}
}

func (e *ExternalRuntime) run(ctx context.Context, r pkgv1.PackageRevisionWithRuntime) {
	st := r.GetPackageRevisionRuntimeStatus()
	if st.TLSServerSecretName != nil && r.GetCondition(pkgv1.TypeRuntimeHealthy).Status == corev1.ConditionTrue {
		return
	}

	// The package manager reads the certificate to configure the API
	// server to call the revision's webhooks. Nothing calls them.
	name := r.GetName() + "-external-tls"
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: e.namespace, Name: name},
		Data:       map[string][]byte{"tls.crt": []byte("stand-in"), "tls.key": []byte("stand-in")},
	}
	if err := e.client.Create(ctx, s); err != nil && !kerrors.IsAlreadyExists(err) {
		return
	}

	st.TLSServerSecretName = &name
	st.TLSClientSecretName = &name
	r.SetConditions(pkgv1.RuntimeHealthy())

	// A conflict means the revision changed. We'll see the change next
	// tick.
	_ = e.client.Status().Update(ctx, r)
}
