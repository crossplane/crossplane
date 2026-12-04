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
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
)

// A Registry is an in-process OCI registry. It answers for every host, so a
// package's published source, like
// xpkg.crossplane.io/crossplane-contrib/provider-nop, resolves to it. It keys
// repositories by host and path, so the same path on two hosts holds two
// repositories.
type Registry struct {
	fixtures *Fixtures
	inner    http.Handler
	server   *httptest.Server

	mu        sync.Mutex
	faults    map[string]*fault
	auth      map[string][2]string
	triggers  []*trigger
	recording bool
	requests  map[string]bool
}

// A fault fails requests for a repository's manifests and tags, after letting
// the first few through.
type fault struct {
	ref    string
	status int
	after  int
	served int
}

// A trigger points a reference at another image once the registry has served
// the reference a number of times.
type trigger struct {
	ref    name.Reference
	image  string
	after  int
	served int
}

// NewRegistry starts an in-process registry that serves the supplied fixtures.
// The registry holds no images until someone pushes one.
func NewRegistry(f *Fixtures) *Registry {
	r := &Registry{
		fixtures: f,
		inner:    registry.New(registry.WithBlobHandler(f), registry.Logger(log.New(io.Discard, "", 0))),
		faults:   map[string]*fault{},
		auth:     map[string][2]string{},
		requests: map[string]bool{},
	}
	r.server = httptest.NewTLSServer(r)

	return r
}

// Close stops the registry.
func (r *Registry) Close() {
	r.server.Close()
}

// Transport returns an HTTP transport that sends every request, whatever its
// host, to the registry. It doesn't verify the registry's certificate, which
// can't be valid for every host.
func (r *Registry) Transport() *http.Transport {
	addr := r.server.Listener.Addr().String()
	d := &net.Dialer{}

	return &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, addr)
		},
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // See above.
		ForceAttemptHTTP2: true,
	}
}

// Push points the supplied reference, a tag or a digest, at the fixture image
// published as image. Pushing to an existing tag moves it.
func (r *Registry) Push(ctx context.Context, ref, image string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.push(ctx, ref, image)
}

func (r *Registry) push(ctx context.Context, ref, image string) error {
	to, err := name.ParseReference(ref, name.StrictValidation)
	if err != nil {
		return errors.Wrapf(err, "cannot parse reference %q", ref)
	}

	img, err := r.fixtures.Image(image)
	if err != nil {
		return err
	}

	b, ok := r.fixtures.Blob(img.Digest)
	if !ok {
		return errors.Errorf("fixture image %q has no manifest", image)
	}

	repo := to.Context()

	// The registry rejects an index until it holds every manifest in it.
	if types.MediaType(img.MediaType).IsIndex() {
		idx, err := v1.ParseIndexManifest(bytes.NewReader(b))
		if err != nil {
			return errors.Wrapf(err, "cannot parse index of fixture image %q", image)
		}

		for _, m := range idx.Manifests {
			mb, ok := r.fixtures.Blob(m.Digest.String())
			if !ok {
				return errors.Errorf("fixture image %q has no manifest %s", image, m.Digest)
			}

			if err := r.putManifest(ctx, repo, m.Digest.String(), string(m.MediaType), mb); err != nil {
				return err
			}
		}
	}

	return r.putManifest(ctx, repo, to.Identifier(), img.MediaType, b)
}

// Resolve returns the digest a reference, a tag or a digest, points to now,
// as a kubelet pulling it would. It ignores faults, which fail the package
// manager's requests rather than the kubelet's.
func (r *Registry) Resolve(ctx context.Context, ref string) (string, error) {
	from, err := name.ParseReference(ref, name.StrictValidation)
	if err != nil {
		return "", errors.Wrapf(err, "cannot parse reference %q", ref)
	}
	if d, ok := from.(name.Digest); ok {
		return d.DigestStr(), nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	repo := from.Context()
	req := httptest.NewRequestWithContext(ctx, http.MethodHead, fmt.Sprintf("/v2/%s/%s/manifests/%s", repo.RegistryStr(), repo.RepositoryStr(), from.Identifier()), nil)
	rec := httptest.NewRecorder()
	r.inner.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return "", errors.Errorf("cannot resolve %s: %d", ref, rec.Code)
	}
	return rec.Header().Get("Docker-Content-Digest"), nil
}

func (r *Registry) putManifest(ctx context.Context, repo name.Repository, ref, mediaType string, b []byte) error {
	req := httptest.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("/v2/%s/%s/manifests/%s", repo.RegistryStr(), repo.RepositoryStr(), ref), bytes.NewReader(b))
	req.Header.Set("Content-Type", mediaType)

	rec := httptest.NewRecorder()
	r.inner.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		return errors.Errorf("cannot push manifest %s to %s: %d %s", ref, repo, rec.Code, rec.Body.String())
	}

	return nil
}

// Fail makes the registry answer requests for the repository's manifests and
// tags with the supplied HTTP status, once it has served after of them. If ref
// isn't empty it only fails requests for that tag or digest.
func (r *Registry) Fail(repository, ref string, status, after int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.faults[repository] = &fault{ref: ref, status: status, after: after}
}

// Restore stops failing requests for the repository.
func (r *Registry) Restore(repository string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.faults, repository)
}

// RequireAuth makes the registry reject requests for the repository that don't
// carry the supplied basic auth credentials.
func (r *Registry) RequireAuth(repository, username, password string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.auth[repository] = [2]string{username, password}
}

// PushAfter points the supplied reference at the fixture image published as
// image once the registry has served the reference's manifest after times.
// The registry pushes before it answers the last of those requests, so that
// request sees the old image and the next sees the new one.
func (r *Registry) PushAfter(ref, image string, after int) error {
	to, err := name.ParseReference(ref, name.StrictValidation)
	if err != nil {
		return errors.Wrapf(err, "cannot parse reference %q", ref)
	}

	if _, err := r.fixtures.Image(image); err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	r.triggers = append(r.triggers, &trigger{ref: to, image: image, after: after})

	return nil
}

// Record starts recording the manifest and tag requests the registry serves,
// forgetting any it recorded before.
func (r *Registry) Record() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.recording = true
	r.requests = map[string]bool{}
}

// Requests returns the distinct manifest and tag requests the registry served
// since Record was called, sorted. It returns nil if Record was never called.
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.recording {
		return nil
	}

	out := make([]string, 0, len(r.requests))
	for req := range r.requests {
		out = append(out, req)
	}
	slices.Sort(out)

	return out
}

// ServeHTTP serves a registry request.
func (r *Registry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	repo, kind, ref, ok := parsePath(req.URL.Path)
	if !ok {
		r.inner.ServeHTTP(w, req)
		return
	}

	host, _, err := net.SplitHostPort(req.Host)
	if err != nil {
		host = req.Host
	}

	repository := host + "/" + repo
	req.URL.Path = strings.Replace(req.URL.Path, "/v2/"+repo+"/", "/v2/"+repository+"/", 1)

	r.mu.Lock()
	defer r.mu.Unlock()

	if creds, ok := r.auth[repository]; ok {
		u, p, ok := req.BasicAuth()
		if !ok || u != creds[0] || p != creds[1] {
			w.Header().Set("WWW-Authenticate", `Basic realm="harness"`)
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "authentication required")

			return
		}
	}

	if kind == "blobs" {
		r.inner.ServeHTTP(w, req)
		return
	}

	if r.recording {
		r.requests[describe(req.Method, repository, kind, ref)] = true
	}

	if f, ok := r.faults[repository]; ok && (f.ref == "" || f.ref == ref) {
		if f.served >= f.after {
			writeError(w, f.status, "DENIED", "harness registry fault")
			return
		}
		f.served++
	}

	// Buffer the response, so a trigger fires before the client sees it.
	rec := httptest.NewRecorder()
	r.inner.ServeHTTP(rec, req)

	if kind == "manifests" {
		for _, t := range r.triggers {
			if t.served >= t.after || t.ref.Context().String() != repository || t.ref.Identifier() != ref {
				continue
			}

			t.served++
			if t.served == t.after {
				if err := r.push(req.Context(), t.ref.String(), t.image); err != nil {
					writeError(w, http.StatusInternalServerError, "UNKNOWN", err.Error())
					return
				}
			}
		}
	}

	maps.Copy(w.Header(), rec.Header())
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

// parsePath splits a registry API path like /v2/<repo>/manifests/<ref> into
// the repository path, the kind of request, and the reference.
func parsePath(path string) (repo, kind, ref string, ok bool) {
	p, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		return "", "", "", false
	}

	for _, k := range []string{"/manifests/", "/blobs/", "/tags/"} {
		if i := strings.LastIndex(p, k); i > 0 {
			return p[:i], strings.Trim(k, "/"), p[i+len(k):], true
		}
	}

	return "", "", "", false
}

func describe(method, repository, kind, ref string) string {
	switch {
	case kind == "tags":
		return fmt.Sprintf("%s %s/tags/list", method, repository)
	case strings.Contains(ref, ":"):
		return fmt.Sprintf("%s %s@%s", method, repository, ref)
	default:
		return fmt.Sprintf("%s %s:%s", method, repository, ref)
	}
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`, code, msg)
}

// PushVariant points the supplied reference at a variant of the fixture image
// published as image: its linux/amd64 manifest with the supplied annotations
// added.
func (r *Registry) PushVariant(ctx context.Context, ref, image string, annotations map[string]string) error {
	to, err := name.ParseReference(ref, name.StrictValidation)
	if err != nil {
		return errors.Wrapf(err, "cannot parse reference %q", ref)
	}

	b, err := r.fixtures.Variant(image, annotations)
	if err != nil {
		return err
	}

	m, err := v1.ParseManifest(bytes.NewReader(b))
	if err != nil {
		return errors.Wrap(err, "cannot parse variant manifest")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return r.putManifest(ctx, to.Context(), to.Identifier(), string(m.MediaType), b)
}
