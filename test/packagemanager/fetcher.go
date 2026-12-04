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
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn/k8schain"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"k8s.io/client-go/kubernetes"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
)

var _ xpkg.Fetcher = &Fetcher{}

// A Fetcher fetches packages the way Crossplane's xpkg.K8sFetcher does, with
// credentials from Kubernetes pull secrets, but over a transport the caller
// supplies. xpkg.K8sFetcher has no option to set its transport.
type Fetcher struct {
	client    kubernetes.Interface
	transport http.RoundTripper
}

func (f *Fetcher) options(ctx context.Context, secrets []string) ([]remote.Option, error) {
	auth, err := k8schain.New(ctx, f.client, k8schain.Options{
		Namespace:          namespace,
		ServiceAccountName: serviceAccount,
		ImagePullSecrets:   secrets,
	})
	if err != nil {
		return nil, err
	}

	return []remote.Option{remote.WithAuthFromKeychain(auth), remote.WithTransport(f.transport), remote.WithContext(ctx)}, nil
}

// Fetch fetches a package image.
func (f *Fetcher) Fetch(ctx context.Context, ref name.Reference, secrets ...string) (v1.Image, error) {
	o, err := f.options(ctx, secrets)
	if err != nil {
		return nil, err
	}

	return remote.Image(ref, o...)
}

// Head fetches a package descriptor. Like xpkg.K8sFetcher it falls back to a
// GET request if the HEAD request fails.
func (f *Fetcher) Head(ctx context.Context, ref name.Reference, secrets ...string) (*v1.Descriptor, error) {
	o, err := f.options(ctx, secrets)
	if err != nil {
		return nil, err
	}

	d, err := remote.Head(ref, o...)
	if err != nil || d == nil {
		rd, gErr := remote.Get(ref, o...)
		if gErr != nil {
			return nil, errors.Wrapf(gErr, "failed to fetch package descriptor with a GET request after a previous HEAD request failure: %v", err)
		}

		return &rd.Descriptor, nil
	}

	return d, nil
}

// Tags fetches a package's tags.
func (f *Fetcher) Tags(ctx context.Context, ref name.Reference, secrets ...string) ([]string, error) {
	o, err := f.options(ctx, secrets)
	if err != nil {
		return nil, err
	}

	return remote.List(ref.Context(), o...)
}
