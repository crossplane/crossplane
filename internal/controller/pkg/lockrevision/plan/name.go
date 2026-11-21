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

package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xpkg"
)

// RevisionName returns the name of a package's revision at a digest, with the
// supplied settings. Reverting a package to an earlier digest and settings
// returns to the revision it had before.
func RevisionName(pkg, digest string, s Settings) string {
	s.PullSecrets = slices.Sorted(slices.Values(s.PullSecrets))
	b, _ := json.Marshal(struct { //nolint:errchkjson // Can't fail; every field is a string, bool, or string map.
		Digest   string   `json:"digest"`
		Settings Settings `json:"settings"`
	}{Digest: digest, Settings: s})
	h := sha256.Sum256(b)
	return xpkg.FriendlyID(pkg, hex.EncodeToString(h[:]))
}

// DerivedName returns the name the package manager gives a package it installs
// from the supplied source: its repository path, without its registry, as a
// DNS label.
func DerivedName(source string) string {
	return xpkg.ToDNSLabel(Repository(source))
}

// HashedName returns a derived name with a short hash of the repository appended,
// for when another repository's package already has the derived name.
func HashedName(source string) string {
	h := sha256.Sum256([]byte(Repository(source)))
	return xpkg.FriendlyID(DerivedName(source), hex.EncodeToString(h[:])[:6])
}

// Repository returns the repository path of a source, without its registry.
// Two sources with the same repository are the same package.
func Repository(source string) string {
	r, err := name.NewRepository(source)
	if err != nil {
		return source
	}
	return r.RepositoryStr()
}

// ParseRef splits a package reference into its source and its version: the
// tag, or the digest if it has no tag. A reference with both a tag and a
// digest returns its tag.
func ParseRef(ref string) (source, version string, err error) {
	r, err := name.ParseReference(ref, name.StrictValidation)
	if err != nil {
		return "", "", errors.Wrapf(err, "cannot parse package reference %q", ref)
	}

	// go-containerregistry keeps the tag of a tag@digest reference in its
	// repository, so parse the part before the digest on its own.
	if at := strings.LastIndex(ref, "@"); at > 0 {
		t, err := name.NewTag(ref[:at], name.StrictValidation)
		if err != nil {
			return xpkg.ParsePackageSourceFromReference(r), r.Identifier(), nil //nolint:nilerr // A digest reference with no tag.
		}
		return xpkg.ParsePackageSourceFromReference(t), t.TagStr(), nil
	}
	return xpkg.ParsePackageSourceFromReference(r), r.Identifier(), nil
}

// PinnedDigest returns the digest a reference pins, if it has one.
func PinnedDigest(ref string) string {
	if at := strings.LastIndex(ref, "@"); at > 0 && IsDigest(ref[at+1:]) {
		return ref[at+1:]
	}
	return ""
}

// Ref builds a package reference from a source and version.
func Ref(source, version string) string {
	return xpkg.BuildPackageRef(source, version)
}

// IsDigest returns true if the version is a digest.
func IsDigest(version string) bool {
	_, err := v1.NewHash(version)
	return err == nil
}
