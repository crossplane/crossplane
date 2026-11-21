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

// Command find-cache-collision finds a variant of one fixture image whose
// digest starts with the same five hex digits as a variant of another.
//
// The package cache keys a package by its source and the first twelve
// characters of its digest, which includes the "sha256:" prefix. Two
// different packages with the same source therefore share a cache key when
// their digests share five hex digits.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"strconv"

	"github.com/crossplane/crossplane/v2/test/packagemanager"
)

func main() {
	dir := flag.String("dir", "testdata/registry", "Directory holding the fixtures.")
	a := flag.String("a", "", "Fixture image to vary until it collides.")
	b := flag.String("b", "", "Fixture image to collide with. It's varied with no annotations.")
	key := flag.String("key", "harness.crossplane.io/variant", "Annotation to vary.")
	flag.Parse()

	if err := run(*dir, *a, *b, *key); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(dir, a, b, key string) error {
	f, err := packagemanager.LoadFixtures(dir)
	if err != nil {
		return err
	}

	mb, err := f.Variant(b, nil)
	if err != nil {
		return err
	}

	want := prefix(mb)

	for i := 0; ; i++ {
		v := strconv.Itoa(i)

		ma, err := f.Variant(a, map[string]string{key: v})
		if err != nil {
			return err
		}

		if prefix(ma) == want {
			_, _ = fmt.Fprintf(os.Stdout, "%s=%s collides with %s at sha256:%s\n", key, v, b, want)
			return nil
		}
	}
}

func prefix(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])[:5]
}
