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
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"sigs.k8s.io/yaml"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
)

// FixtureIndexFile is the file, relative to a fixture directory, that lists
// the images the directory contains.
const FixtureIndexFile = "images.yaml"

// A FixtureImage is a published package copied into a fixture directory.
type FixtureImage struct {
	// Ref the package was published as, e.g.
	// xpkg.crossplane.io/crossplane-contrib/provider-nop:v0.4.0.
	Ref string `json:"ref"`

	// Digest of the package's manifest, or of its index if it has one.
	Digest string `json:"digest"`

	// MediaType of the manifest or index.
	MediaType string `json:"mediaType"`
}

// Fixtures are published packages copied byte for byte by the fetch-fixtures
// command. They include every manifest, but only the blobs the package
// manager reads.
type Fixtures struct {
	images map[string]FixtureImage
	blobs  map[string][]byte
}

// LoadFixtures loads the fixtures in the supplied directory.
func LoadFixtures(dir string) (*Fixtures, error) {
	b, err := os.ReadFile(filepath.Join(dir, FixtureIndexFile)) //nolint:gosec // Reading fixtures is the point.
	if err != nil {
		return nil, errors.Wrap(err, "cannot read fixture index")
	}

	images := []FixtureImage{}
	if err := yaml.Unmarshal(b, &images); err != nil {
		return nil, errors.Wrap(err, "cannot parse fixture index")
	}

	f := &Fixtures{images: make(map[string]FixtureImage, len(images)), blobs: map[string][]byte{}}
	for _, i := range images {
		f.images[i.Ref] = i
	}

	blobs := filepath.Join(dir, "blobs")
	err = filepath.WalkDir(blobs, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		rel, err := filepath.Rel(blobs, path)
		if err != nil {
			return err
		}

		h, err := v1.NewHash(filepath.Dir(rel) + ":" + filepath.Base(rel))
		if err != nil {
			return errors.Wrapf(err, "cannot parse blob path %s", rel)
		}

		b, err := os.ReadFile(path) //nolint:gosec // Reading fixtures is the point.
		if err != nil {
			return err
		}

		// Catch a fixture someone edited by hand.
		got, _, err := v1.SHA256(bytes.NewReader(b))
		if err != nil {
			return err
		}

		if got != h {
			return errors.Errorf("blob %s has digest %s", h, got)
		}

		f.blobs[h.String()] = b

		return nil
	})

	return f, errors.Wrap(err, "cannot read fixture blobs")
}

// Image returns the fixture image published as the supplied ref.
func (f *Fixtures) Image(ref string) (FixtureImage, error) {
	i, ok := f.images[ref]
	if !ok {
		return FixtureImage{}, errors.Errorf("no fixture image %q; fetch it with the fetch-fixtures command", ref)
	}

	return i, nil
}

// Blob returns the fixture blob with the supplied digest.
func (f *Fixtures) Blob(digest string) ([]byte, bool) {
	b, ok := f.blobs[digest]
	return b, ok
}

// Get satisfies the registry's BlobHandler interface. Fixtures omit every blob
// the package manager doesn't read, so requests for those blobs fail.
func (f *Fixtures) Get(_ context.Context, _ string, h v1.Hash) (io.ReadCloser, error) {
	b, ok := f.blobs[h.String()]
	if !ok {
		return nil, registry.ErrNotFound
	}

	return io.NopCloser(bytes.NewReader(b)), nil
}

// Stat satisfies the registry's BlobStatHandler interface.
func (f *Fixtures) Stat(_ context.Context, _ string, h v1.Hash) (int64, error) {
	b, ok := f.blobs[h.String()]
	if !ok {
		return 0, registry.ErrNotFound
	}

	return int64(len(b)), nil
}

// Variant returns a copy of the fixture image's linux/amd64 manifest with the
// supplied annotations added. A variant is still a real package, with real
// layers, but has a digest of its own. Scenarios use variants to construct
// digests no published package has, such as two that share a prefix.
func (f *Fixtures) Variant(image string, annotations map[string]string) ([]byte, error) {
	img, err := f.Image(image)
	if err != nil {
		return nil, err
	}

	b, ok := f.blobs[img.Digest]
	if !ok {
		return nil, errors.Errorf("fixture image %q has no manifest", image)
	}

	if types.MediaType(img.MediaType).IsIndex() {
		idx, err := v1.ParseIndexManifest(bytes.NewReader(b))
		if err != nil {
			return nil, errors.Wrapf(err, "cannot parse index of fixture image %q", image)
		}

		var digest string
		for _, m := range idx.Manifests {
			if m.Platform != nil && m.Platform.OS == "linux" && m.Platform.Architecture == "amd64" {
				digest = m.Digest.String()
				break
			}
		}

		if b, ok = f.blobs[digest]; !ok {
			return nil, errors.Errorf("fixture image %q has no linux/amd64 manifest", image)
		}
	}

	m, err := v1.ParseManifest(bytes.NewReader(b))
	if err != nil {
		return nil, errors.Wrapf(err, "cannot parse manifest of fixture image %q", image)
	}

	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	maps.Copy(m.Annotations, annotations)

	return json.Marshal(m)
}
