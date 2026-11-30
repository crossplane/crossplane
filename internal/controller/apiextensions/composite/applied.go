/*
Copyright 2025 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package composite

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
)

// DefaultReapplyInterval caps how long an unchanged composed resource is skipped, in case something changes it without bumping its resource version.
const DefaultReapplyInterval = 10 * time.Minute

type appliedState struct {
	hash [sha256.Size]byte

	// rv is the resource version the apply returned. If it's unchanged, nobody else wrote the resource.
	rv string

	at time.Time
}

// appliedCache is an in-memory optimization. An empty cache, e.g. after a restart, only costs extra applies.
type appliedCache struct {
	m         sync.Map // map[types.UID]appliedState
	lastSweep atomic.Int64
}

func (a *appliedCache) matches(uid types.UID, hash [sha256.Size]byte, rv string, now time.Time, ttl time.Duration) bool {
	if uid == "" || rv == "" || ttl < 0 {
		return false
	}

	v, ok := a.m.Load(uid)
	if !ok {
		return false
	}

	s := v.(appliedState)

	return s.hash == hash && s.rv == rv && now.Sub(s.at) < ttl
}

func (a *appliedCache) store(uid types.UID, hash [sha256.Size]byte, rv string, now time.Time, ttl time.Duration) {
	if uid == "" || rv == "" || ttl < 0 {
		return
	}

	a.m.Store(uid, appliedState{hash: hash, rv: rv, at: now})
	a.sweep(now, ttl)
}

func (a *appliedCache) forget(uid types.UID) {
	if uid == "" {
		return
	}

	a.m.Delete(uid)
}

// sweep drops entries too old to match, so entries for composed resources deleted unseen don't accumulate.
func (a *appliedCache) sweep(now time.Time, ttl time.Duration) {
	last := a.lastSweep.Load()
	if ttl <= 0 || now.UnixNano()-last < int64(ttl) {
		return
	}

	if !a.lastSweep.CompareAndSwap(last, now.UnixNano()) {
		return
	}

	a.m.Range(func(k, v any) bool {
		if s := v.(appliedState); now.Sub(s.at) >= ttl {
			a.m.Delete(k)
		}

		return true
	})
}

// len is only used in tests.
func (a *appliedCache) len() int {
	n := 0

	a.m.Range(func(_, _ any) bool {
		n++
		return true
	})

	return n
}

// applyHash hashes the desired resource and its field owner. encoding/json sorts map keys, so equal content hashes equally.
func applyHash(cd resource.Composed, owner string) ([sha256.Size]byte, bool) {
	u, ok := cd.(runtime.Unstructured)
	if !ok {
		return [sha256.Size]byte{}, false
	}

	b, err := json.Marshal(u.UnstructuredContent())
	if err != nil {
		return [sha256.Size]byte{}, false
	}

	h := sha256.New()
	_, _ = h.Write([]byte(owner))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(b)

	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))

	return out, true
}

func copyContent(dst, src resource.Composed) bool {
	d, ok := dst.(runtime.Unstructured)
	if !ok {
		return false
	}

	s, ok := src.(runtime.Unstructured)
	if !ok {
		return false
	}

	d.SetUnstructuredContent(runtime.DeepCopyJSON(s.UnstructuredContent()))

	return true
}

// An empty set of desired references is never up to date, so XRs that compose nothing always apply them.
func resourceRefsUpToDate(xr metav1.Object, current, desired []corev1.ObjectReference, owner string) bool {
	if len(desired) == 0 || !sameRefs(current, desired) {
		return false
	}

	return ownsResourceRefs(xr, owner)
}

func sameRefs(a, b []corev1.ObjectReference) bool {
	if len(a) != len(b) {
		return false
	}

	a, b = slices.Clone(a), slices.Clone(b)
	less := func(x, y corev1.ObjectReference) int {
		kx := x.APIVersion + "\x00" + x.Kind + "\x00" + x.Namespace + "\x00" + x.Name
		ky := y.APIVersion + "\x00" + y.Kind + "\x00" + y.Namespace + "\x00" + y.Name

		switch {
		case kx < ky:
			return -1
		case kx > ky:
			return 1
		default:
			return 0
		}
	}
	slices.SortFunc(a, less)
	slices.SortFunc(b, less)

	return slices.Equal(a, b)
}

// A nil FieldsV1 means a cache transform stripped it. FieldOwnerXR only applies resourceRefs to the main resource, so that's enough.
func ownsResourceRefs(xr metav1.Object, owner string) bool {
	for _, mf := range xr.GetManagedFields() {
		if mf.Manager != owner || mf.Operation != metav1.ManagedFieldsOperationApply || mf.Subresource != "" {
			continue
		}

		if mf.FieldsV1 == nil {
			return true
		}

		var fields map[string]json.RawMessage
		if err := json.Unmarshal(mf.FieldsV1.Raw, &fields); err != nil {
			continue
		}

		var spec map[string]json.RawMessage
		if err := json.Unmarshal(fields["f:spec"], &spec); err != nil {
			continue
		}

		if _, ok := spec["f:resourceRefs"]; ok {
			return true
		}
	}

	return false
}
