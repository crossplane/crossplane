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

// Command fetch-fixtures copies published Crossplane packages into the
// package manager harness's testdata, byte for byte.
//
// It copies each package's manifest, or its index and every manifest in the
// index, plus the linux/amd64 config blob and the layer annotated as the
// package's base layer. It skips every other layer, such as a provider's
// binary, because the package manager never reads them. Digests therefore
// match the published packages.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"

	"github.com/crossplane/crossplane/v2/test/packagemanager"
)

func main() {
	dir := flag.String("dir", "testdata/registry", "Directory to write fixtures to.")
	flag.Parse()

	if err := run(context.Background(), *dir, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, dir string, refs []string) error {
	index := filepath.Join(dir, packagemanager.FixtureIndexFile)

	images := []packagemanager.FixtureImage{}
	if b, err := os.ReadFile(index); err == nil { //nolint:gosec // Reading fixtures is the point.
		if err := yaml.Unmarshal(b, &images); err != nil {
			return errors.Wrapf(err, "cannot parse %s", index)
		}
	}

	for _, r := range refs {
		ref, err := name.ParseReference(r, name.StrictValidation)
		if err != nil {
			return errors.Wrapf(err, "cannot parse %q", r)
		}

		img, err := fetch(ctx, dir, ref)
		if err != nil {
			return errors.Wrapf(err, "cannot fetch %q", r)
		}

		images = slices.DeleteFunc(images, func(i packagemanager.FixtureImage) bool { return i.Ref == img.Ref })
		images = append(images, img)

		_, _ = fmt.Fprintf(os.Stdout, "%s %s\n", img.Ref, img.Digest)
	}

	slices.SortFunc(images, func(a, b packagemanager.FixtureImage) int { return strings.Compare(a.Ref, b.Ref) })

	b, err := yaml.Marshal(images)
	if err != nil {
		return err
	}

	return os.WriteFile(index, b, 0o600)
}

func fetch(ctx context.Context, dir string, ref name.Reference) (packagemanager.FixtureImage, error) {
	desc, err := remote.Get(ref, remote.WithContext(ctx))
	if err != nil {
		return packagemanager.FixtureImage{}, err
	}

	if err := write(dir, desc.Digest, desc.Manifest); err != nil {
		return packagemanager.FixtureImage{}, err
	}

	img := packagemanager.FixtureImage{Ref: ref.String(), Digest: desc.Digest.String(), MediaType: string(desc.MediaType)}

	if !desc.MediaType.IsIndex() {
		return img, image(ctx, dir, ref.Context(), desc.Manifest)
	}

	idx, err := v1.ParseIndexManifest(strings.NewReader(string(desc.Manifest)))
	if err != nil {
		return img, err
	}

	// The package manager pulls the linux/amd64 image of a multi-platform
	// package, whatever platform it runs on.
	found := false
	for _, m := range idx.Manifests {
		child, err := remote.Get(ref.Context().Digest(m.Digest.String()), remote.WithContext(ctx))
		if err != nil {
			return img, err
		}

		if err := write(dir, m.Digest, child.Manifest); err != nil {
			return img, err
		}

		if m.Platform == nil || m.Platform.OS != "linux" || m.Platform.Architecture != "amd64" {
			continue
		}

		found = true
		if err := image(ctx, dir, ref.Context(), child.Manifest); err != nil {
			return img, err
		}
	}

	if !found {
		return img, errors.New("index has no linux/amd64 image")
	}

	return img, nil
}

func image(ctx context.Context, dir string, repo name.Repository, manifest []byte) error {
	m := &v1.Manifest{}
	if err := json.Unmarshal(manifest, m); err != nil {
		return err
	}

	blobs := []v1.Hash{m.Config.Digest}
	for _, l := range m.Layers {
		if l.Annotations[xpkg.AnnotationKey] == xpkg.PackageAnnotation {
			blobs = append(blobs, l.Digest)
		}
	}

	if len(blobs) != 2 {
		return errors.Errorf("image has %d base layers, want 1", len(blobs)-1)
	}

	for _, h := range blobs {
		l, err := remote.Layer(repo.Digest(h.String()), remote.WithContext(ctx))
		if err != nil {
			return err
		}

		rc, err := l.Compressed()
		if err != nil {
			return err
		}

		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return err
		}

		if err := write(dir, h, b); err != nil {
			return err
		}
	}

	return nil
}

func write(dir string, h v1.Hash, b []byte) error {
	p := filepath.Join(dir, "blobs", h.Algorithm, h.Hex)
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}

	return os.WriteFile(p, b, 0o600)
}
