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
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/fake"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composite"
	"github.com/crossplane/crossplane-runtime/v2/pkg/test"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	fnv1 "github.com/crossplane/crossplane/v2/proto/fn/v1"
)

func TestAppliedCache(t *testing.T) {
	now := time.Now()
	ttl := 10 * time.Minute
	hash := [32]byte{1}

	t.Run("MatchesWhatWasStored", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, ttl)

		if !a.matches("uid", hash, "1", now.Add(time.Minute), ttl) {
			t.Error("matches(...): want true for the stored hash and resource version")
		}
	})

	t.Run("UnknownUID", func(t *testing.T) {
		var a appliedCache
		if a.matches("uid", hash, "1", now, ttl) {
			t.Error("matches(...): want false for a UID we never stored")
		}
	})

	t.Run("DifferentHash", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, ttl)

		if a.matches("uid", [32]byte{2}, "1", now, ttl) {
			t.Error("matches(...): want false for a different hash")
		}
	})

	t.Run("DifferentResourceVersion", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, ttl)

		if a.matches("uid", hash, "2", now, ttl) {
			t.Error("matches(...): want false for a different resource version")
		}
	})

	t.Run("Expired", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, ttl)

		if a.matches("uid", hash, "1", now.Add(ttl), ttl) {
			t.Error("matches(...): want false once the ttl has elapsed")
		}
	})

	t.Run("NegativeTTLNeverMatchesOrStores", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, -1)

		if a.len() != 0 {
			t.Errorf("store(...): want nothing stored with a negative ttl, got %d entries", a.len())
		}

		a.store("uid", hash, "1", now, ttl)

		if a.matches("uid", hash, "1", now, -1) {
			t.Error("matches(...): want false with a negative ttl")
		}
	})

	t.Run("EmptyUIDOrResourceVersionIsNeverStoredOrMatched", func(t *testing.T) {
		var a appliedCache
		a.store("", hash, "1", now, ttl)
		a.store("uid", hash, "", now, ttl)

		if a.len() != 0 {
			t.Errorf("store(...): want nothing stored, got %d entries", a.len())
		}

		a.store("uid", hash, "1", now, ttl)

		if a.matches("", hash, "1", now, ttl) || a.matches("uid", hash, "", now, ttl) {
			t.Error("matches(...): want false for an empty UID or resource version")
		}
	})

	t.Run("Forget", func(t *testing.T) {
		var a appliedCache
		a.store("uid", hash, "1", now, ttl)
		a.forget("uid")
		a.forget("")

		if a.matches("uid", hash, "1", now, ttl) {
			t.Error("matches(...): want false after forget")
		}
	})

	t.Run("SweepDropsExpiredEntries", func(t *testing.T) {
		var a appliedCache
		a.store("old", hash, "1", now, ttl)

		// A later store, more than ttl on, sweeps entries too old to match.
		later := now.Add(2 * ttl)
		a.store("new", hash, "1", later, ttl)

		if a.matches("old", hash, "1", now, ttl) {
			t.Error("matches(...): want the expired entry to be swept")
		}

		if !a.matches("new", hash, "1", later, ttl) {
			t.Error("matches(...): want the fresh entry to survive the sweep")
		}

		if a.len() != 1 {
			t.Errorf("len(): want 1 entry, got %d", a.len())
		}
	})

	t.Run("ConcurrentUse", func(t *testing.T) {
		var (
			a  appliedCache
			wg sync.WaitGroup
		)

		for i := range 16 {
			wg.Add(1)

			go func() {
				defer wg.Done()

				for range 100 {
					uid := types.UID("uid")
					if i%2 == 0 {
						uid = "other"
					}

					a.store(uid, hash, "1", now, ttl)
					a.matches(uid, hash, "1", now, ttl)
					a.forget(uid)
				}
			}()
		}

		wg.Wait()
	})
}

func TestApplyHash(t *testing.T) {
	newCD := func(size string) resource.Composed {
		cd := composed.New()
		cd.SetAPIVersion("test.crossplane.io/v1")
		cd.SetKind("CoolComposed")
		cd.SetName("cool")
		_ = kunstructured.SetNestedField(cd.Object, size, "spec", "size")
		_ = kunstructured.SetNestedField(cd.Object, map[string]any{"a": "1", "b": "2", "c": "3"}, "spec", "tags")

		return cd
	}

	h1, ok := applyHash(newCD("small"), "owner")
	if !ok {
		t.Fatal("applyHash(...): want a hash for an unstructured resource")
	}

	t.Run("Stable", func(t *testing.T) {
		// Go randomizes map iteration order, so repeat to catch instability.
		for range 50 {
			h2, _ := applyHash(newCD("small"), "owner")
			if h1 != h2 {
				t.Fatal("applyHash(...): want equal hashes for equal content")
			}
		}
	})

	t.Run("ContentChange", func(t *testing.T) {
		h2, _ := applyHash(newCD("large"), "owner")
		if h1 == h2 {
			t.Error("applyHash(...): want a different hash for different content")
		}
	})

	t.Run("OwnerChange", func(t *testing.T) {
		h2, _ := applyHash(newCD("small"), "other-owner")
		if h1 == h2 {
			t.Error("applyHash(...): want a different hash for a different field owner")
		}
	})

	t.Run("NotUnstructured", func(t *testing.T) {
		if _, ok := applyHash(&fake.Composed{}, "owner"); ok {
			t.Error("applyHash(...): want no hash for a resource that isn't unstructured")
		}
	})
}

func TestCopyContent(t *testing.T) {
	src := composed.New()
	src.SetName("observed")
	_ = kunstructured.SetNestedField(src.Object, "small", "spec", "size")

	dst := composed.New()
	dst.SetName("desired")

	if !copyContent(dst, src) {
		t.Fatal("copyContent(...): want true for unstructured resources")
	}

	if diff := cmp.Diff(src.Object, dst.Object); diff != "" {
		t.Errorf("copyContent(...): -want, +got:\n%s", diff)
	}

	_ = kunstructured.SetNestedField(dst.Object, "large", "spec", "size")

	if got, _, _ := kunstructured.NestedString(src.Object, "spec", "size"); got != "small" {
		t.Errorf("copyContent(...): mutating the copy changed the source: %q", got)
	}

	if copyContent(&fake.Composed{}, src) || copyContent(dst, &fake.Composed{}) {
		t.Error("copyContent(...): want false when either side isn't unstructured")
	}
}

func TestSameRefs(t *testing.T) {
	a := corev1.ObjectReference{APIVersion: "v1", Kind: "A", Name: "a"}
	b := corev1.ObjectReference{APIVersion: "v1", Kind: "B", Name: "b"}

	cases := map[string]struct {
		x, y []corev1.ObjectReference
		want bool
	}{
		"BothEmpty":       {want: true},
		"Equal":           {x: []corev1.ObjectReference{a, b}, y: []corev1.ObjectReference{a, b}, want: true},
		"EqualReordered":  {x: []corev1.ObjectReference{a, b}, y: []corev1.ObjectReference{b, a}, want: true},
		"DifferentLength": {x: []corev1.ObjectReference{a}, y: []corev1.ObjectReference{a, b}},
		"DifferentRef":    {x: []corev1.ObjectReference{a}, y: []corev1.ObjectReference{b}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			x, y := append([]corev1.ObjectReference(nil), tc.x...), append([]corev1.ObjectReference(nil), tc.y...)

			if got := sameRefs(tc.x, tc.y); got != tc.want {
				t.Errorf("sameRefs(...): want %t, got %t", tc.want, got)
			}

			if diff := cmp.Diff(x, tc.x); diff != "" {
				t.Errorf("sameRefs(...) modified its first argument: %s", diff)
			}

			if diff := cmp.Diff(y, tc.y); diff != "" {
				t.Errorf("sameRefs(...) modified its second argument: %s", diff)
			}
		})
	}
}

func TestOwnsResourceRefs(t *testing.T) {
	refsFields := &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:resourceRefs":{}}}`)}

	cases := map[string]struct {
		mf   []metav1.ManagedFieldsEntry
		want bool
	}{
		"NoManagedFields": {},
		"OwnsResourceRefs": {
			mf:   []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, FieldsV1: refsFields}},
			want: true,
		},
		"OtherManager": {
			mf: []metav1.ManagedFieldsEntry{{Manager: "other", Operation: metav1.ManagedFieldsOperationApply, FieldsV1: refsFields}},
		},
		"UpdateOperation": {
			mf: []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationUpdate, FieldsV1: refsFields}},
		},
		"StatusSubresource": {
			mf: []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, Subresource: "status", FieldsV1: refsFields}},
		},
		"NoFieldsV1": {
			mf:   []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply}},
			want: true,
		},
		"OwnsOtherSpecFieldsOnly": {
			mf: []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:foo":{}}}`)}}},
		},
		"InvalidJSON": {
			mf: []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{`)}}},
		},
		"OwnsStatusOnlyInSpecEntry": {
			mf: []metav1.ManagedFieldsEntry{{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:status":{}}`)}}},
		},
		"OneOfManyEntries": {
			mf: []metav1.ManagedFieldsEntry{
				{Manager: "other", Operation: metav1.ManagedFieldsOperationApply, FieldsV1: refsFields},
				{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, Subresource: "status", FieldsV1: refsFields},
				{Manager: FieldOwnerXR, Operation: metav1.ManagedFieldsOperationApply, FieldsV1: refsFields},
			},
			want: true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			xr := &metav1.ObjectMeta{ManagedFields: tc.mf}
			if got := ownsResourceRefs(xr, FieldOwnerXR); got != tc.want {
				t.Errorf("ownsResourceRefs(...): want %t, got %t", tc.want, got)
			}
		})
	}
}

func TestResourceRefsUpToDate(t *testing.T) {
	a := corev1.ObjectReference{APIVersion: "v1", Kind: "A", Name: "a"}
	b := corev1.ObjectReference{APIVersion: "v1", Kind: "B", Name: "b"}
	owned := &metav1.ObjectMeta{ManagedFields: []metav1.ManagedFieldsEntry{{
		Manager:   FieldOwnerXR,
		Operation: metav1.ManagedFieldsOperationApply,
		FieldsV1:  &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:resourceRefs":{}}}`)},
	}}}

	cases := map[string]struct {
		xr      metav1.Object
		current []corev1.ObjectReference
		desired []corev1.ObjectReference
		want    bool
	}{
		"SameRefsAndOwned":    {xr: owned, current: []corev1.ObjectReference{a}, desired: []corev1.ObjectReference{a}, want: true},
		"SameRefsNotOwned":    {xr: &metav1.ObjectMeta{}, current: []corev1.ObjectReference{a}, desired: []corev1.ObjectReference{a}},
		"DifferentRefs":       {xr: owned, current: []corev1.ObjectReference{a}, desired: []corev1.ObjectReference{a, b}},
		"NothingDesiredAlone": {xr: owned, current: nil, desired: nil},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := resourceRefsUpToDate(tc.xr, tc.current, tc.desired, FieldOwnerXR); got != tc.want {
				t.Errorf("resourceRefsUpToDate(...): want %t, got %t", tc.want, got)
			}
		})
	}
}

// applyServer is a minimal fake API server for the composed resource that a
// FunctionComposer applies. It counts the applies it receives.
type applyServer struct {
	mu sync.Mutex

	size string

	// The composed resource the composer observes. No uid means it doesn't exist yet.
	uid types.UID
	rv  string

	composedApplies int
	refsApplies     int

	composedErr error

	onStatusApply func(xr client.Object)

	now time.Time
}

func (s *applyServer) client() client.Client {
	return &test.MockClient{
		MockList: mockListFunctionRevisions(),
		MockGet:  mockGetFunction(test.NewMockGetFn(kerrors.NewNotFound(schema.GroupResource{}, ""))),
		MockPatch: func(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
			s.mu.Lock()
			defer s.mu.Unlock()

			if _, ok := obj.(*composite.Unstructured); ok {
				s.refsApplies++
				return nil
			}

			s.composedApplies++

			if s.composedErr != nil {
				return s.composedErr
			}

			// The fake server's resource version only changes when the test sets it.
			obj.SetUID(s.uid)
			obj.SetResourceVersion(s.rv)

			return nil
		},
		MockStatusPatch: test.NewMockSubResourcePatchFn(nil, func(obj client.Object) error {
			if s.onStatusApply != nil {
				s.onStatusApply(obj)
			}

			return nil
		}),
	}
}

func (s *applyServer) composer(o ...FunctionComposerOption) *FunctionComposer {
	r := FunctionRunnerFn(func(_ context.Context, _ string, _ *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error) {
		s.mu.Lock()
		defer s.mu.Unlock()

		d := &fnv1.State{}
		if s.size != "" {
			d.Resources = map[string]*fnv1.Resource{
				"cool": {Resource: MustStruct(map[string]any{
					"apiVersion": "test.crossplane.io/v1",
					"kind":       "CoolComposed",
					"spec":       map[string]any{"size": s.size},
				})},
			}
		}

		return &fnv1.RunFunctionResponse{Desired: d}, nil
	})

	o = append([]FunctionComposerOption{
		WithCompositeConnectionDetailsFetcher(ConnectionDetailsFetcherFn(func(_ context.Context, _ ConnectionSecretOwner) (managed.ConnectionDetails, error) {
			return nil, nil
		})),
		WithComposedResourceObserver(ComposedResourceObserverFn(func(_ context.Context, _ resource.Composite) (ComposedResourceStates, error) {
			s.mu.Lock()
			defer s.mu.Unlock()

			if s.uid == "" {
				return ComposedResourceStates{}, nil
			}

			obs := composed.New()
			obs.SetAPIVersion("test.crossplane.io/v1")
			obs.SetKind("CoolComposed")
			obs.SetName("xr-abc")
			obs.SetUID(s.uid)
			obs.SetResourceVersion(s.rv)

			return ComposedResourceStates{"cool": {Resource: obs}}, nil
		})),
		WithComposedResourceGarbageCollector(ComposedResourceGarbageCollectorFn(func(_ context.Context, _ metav1.Object, _, _ ComposedResourceStates) error {
			return nil
		})),
	}, o...)

	c := NewFunctionComposer(s.client(), nil, r, o...)
	c.clock = func() time.Time {
		s.mu.Lock()
		defer s.mu.Unlock()

		return s.now
	}

	return c
}

func newApplyXR() *composite.Unstructured {
	xr := composite.New(composite.WithGroupVersionKind(schema.GroupVersionKind{
		Group:   "test.crossplane.io",
		Version: "v1",
		Kind:    "CoolComposite",
	}))
	xr.SetName("xr")
	xr.SetLabels(map[string]string{xcrd.LabelKeyNamePrefixForComposed: "xr"})

	return xr
}

var applyReq = CompositionRequest{
	Revision: &v1.CompositionRevision{
		Spec: v1.CompositionRevisionSpec{
			Pipeline: []v1.PipelineStep{{
				Step:        "run-cool-function",
				FunctionRef: &v1.FunctionReference{Name: "cool-function"},
			}},
		},
	},
}

func TestFunctionComposeSkipsNoOpComposedApplies(t *testing.T) {
	// compose returns the total number of composed resource applies so far.
	compose := func(t *testing.T, s *applyServer, c *FunctionComposer) int {
		t.Helper()

		res, err := c.Compose(context.Background(), newApplyXR(), applyReq)
		if err != nil {
			t.Fatalf("Compose(...): unexpected error: %v", err)
		}

		if s.size != "" {
			want := []ComposedResource{{ResourceName: "cool", Synced: true}}
			if diff := cmp.Diff(want, res.Composed); diff != "" {
				t.Errorf("Compose(...): -want composed, +got composed:\n%s", diff)
			}
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		return s.composedApplies
	}

	// primed returns a composer that has already applied the composed resource once.
	primed := func(t *testing.T, o ...FunctionComposerOption) (*applyServer, *FunctionComposer) {
		t.Helper()

		s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}
		c := s.composer(o...)

		if got := compose(t, s, c); got != 1 {
			t.Fatalf("first Compose(...): want 1 composed apply, got %d", got)
		}

		return s, c
	}

	t.Run("FirstReconcileApplies", func(t *testing.T) {
		s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}

		if got := compose(t, s, s.composer()); got != 1 {
			t.Errorf("want 1 composed apply on the first reconcile, got %d", got)
		}
	})

	t.Run("NewResourceIsAlwaysApplied", func(t *testing.T) {
		// With no UID or resource version to compare against, it must be applied every time.
		s := &applyServer{size: "small", now: time.Now()}
		c := s.composer()

		compose(t, s, c)

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want 2 composed applies for a resource that isn't observed, got %d", got)
		}
	})

	t.Run("UnchangedReconcileSkipsApply", func(t *testing.T) {
		s, c := primed(t)

		for range 3 {
			compose(t, s, c)
		}

		if got := compose(t, s, c); got != 1 {
			t.Errorf("want still 1 composed apply after unchanged reconciles, got %d", got)
		}
	})

	t.Run("ChangedDesiredStateApplies", func(t *testing.T) {
		s, c := primed(t)
		s.size = "large"

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want 2 composed applies after the desired state changed, got %d", got)
		}

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want to skip the apply of unchanged desired state, got %d applies", got)
		}
	})

	t.Run("ChangedObservedResourceVersionApplies", func(t *testing.T) {
		s, c := primed(t)
		s.rv = "2" // Something else updated the composed resource.

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want 2 composed applies after the resource version changed, got %d", got)
		}

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want to skip the apply once we've applied at the new resource version, got %d applies", got)
		}
	})

	t.Run("ReappliesAfterInterval", func(t *testing.T) {
		s, c := primed(t)

		s.now = s.now.Add(DefaultReapplyInterval - time.Second)
		if got := compose(t, s, c); got != 1 {
			t.Errorf("want to skip the apply within the reapply interval, got %d applies", got)
		}

		s.now = s.now.Add(2 * time.Second)
		if got := compose(t, s, c); got != 2 {
			t.Errorf("want to force an apply after the reapply interval, got %d applies", got)
		}

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want to skip the apply again after the forced apply, got %d applies", got)
		}
	})

	t.Run("ConfigurableInterval", func(t *testing.T) {
		s, c := primed(t, WithReapplyInterval(time.Minute))

		s.now = s.now.Add(2 * time.Minute)
		if got := compose(t, s, c); got != 2 {
			t.Errorf("want an apply after the configured interval, got %d applies", got)
		}
	})

	t.Run("NegativeIntervalDisablesSkipping", func(t *testing.T) {
		s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}
		c := s.composer(WithReapplyInterval(-1))

		compose(t, s, c)
		compose(t, s, c)

		if got := compose(t, s, c); got != 3 {
			t.Errorf("want every reconcile to apply, got %d applies for 3 reconciles", got)
		}
	})

	t.Run("ApplyErrorClearsCache", func(t *testing.T) {
		s, c := primed(t)
		if c.applied.len() != 1 {
			t.Fatalf("want 1 cached apply, got %d", c.applied.len())
		}

		s.size = "large"
		s.composedErr = errors.New("boom")

		if _, err := c.Compose(context.Background(), newApplyXR(), applyReq); err == nil {
			t.Fatal("Compose(...): want an error")
		}

		if c.applied.len() != 0 {
			t.Errorf("want the cache entry cleared by a failed apply, got %d entries", c.applied.len())
		}

		// Apply again, even if the desired state matches the last successful apply.
		s.composedErr = nil
		s.size = "small"

		if got := compose(t, s, c); got != 3 {
			t.Errorf("want 3 composed applies (first, failed, retry), got %d", got)
		}
	})

	t.Run("InvalidApplyErrorClearsCache", func(t *testing.T) {
		s, c := primed(t)
		s.size = "large"
		s.composedErr = kerrors.NewInvalid(schema.GroupKind{Kind: "CoolComposed"}, "xr-abc", nil)

		res, err := c.Compose(context.Background(), newApplyXR(), applyReq)
		if err != nil {
			t.Fatalf("Compose(...): want invalid errors reported as unsynced, got %v", err)
		}

		if diff := cmp.Diff([]ComposedResource{{ResourceName: "cool", Synced: false}}, res.Composed); diff != "" {
			t.Errorf("Compose(...): -want composed, +got composed:\n%s", diff)
		}

		if c.applied.len() != 0 {
			t.Errorf("want the cache entry cleared by an invalid apply, got %d entries", c.applied.len())
		}
	})

	t.Run("GarbageCollectionClearsCache", func(t *testing.T) {
		s, c := primed(t)

		s.size = ""
		compose(t, s, c)

		if c.applied.len() != 0 {
			t.Errorf("want the cache entry cleared once the resource is garbage collected, got %d entries", c.applied.len())
		}

		// Still there if garbage collection failed, so it must be applied again.
		s.size = "small"

		if got := compose(t, s, c); got != 2 {
			t.Errorf("want 2 composed applies after the resource was garbage collected, got %d", got)
		}
	})

	t.Run("GarbageCollectionErrorClearsCache", func(t *testing.T) {
		s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}

		var gcErr error

		c := s.composer(WithComposedResourceGarbageCollector(ComposedResourceGarbageCollectorFn(func(_ context.Context, _ metav1.Object, _, _ ComposedResourceStates) error {
			return gcErr
		})))

		compose(t, s, c)

		s.size = ""
		gcErr = errors.New("boom")

		_, err := c.Compose(context.Background(), newApplyXR(), applyReq)
		if err == nil {
			t.Fatal("Compose(...): want a garbage collection error")
		}

		if c.applied.len() != 0 {
			t.Errorf("want the cache entry cleared even if garbage collection failed, got %d entries", c.applied.len())
		}
	})

	t.Run("CacheIsPerComposer", func(t *testing.T) {
		// A fresh composer (e.g. after a restart) has nothing cached, so it
		// always applies on its first reconcile.
		s, _ := primed(t)

		if got := compose(t, s, s.composer()); got != 2 {
			t.Errorf("want a fresh composer to apply, got %d applies", got)
		}
	})
}

func TestFunctionComposeSkipsNoOpResourceRefsApply(t *testing.T) {
	ref := corev1.ObjectReference{APIVersion: "test.crossplane.io/v1", Kind: "CoolComposed", Name: "xr-abc"}
	owned := []metav1.ManagedFieldsEntry{{
		Manager:   FieldOwnerXR,
		Operation: metav1.ManagedFieldsOperationApply,
		FieldsV1:  &metav1.FieldsV1{Raw: []byte(`{"f:spec":{"f:resourceRefs":{}}}`)},
	}}

	cases := map[string]struct {
		reason      string
		refs        []corev1.ObjectReference
		managed     []metav1.ManagedFieldsEntry
		wantApplies int
	}{
		"NoRefsYet": {
			reason:      "An XR with no references yet must have them applied.",
			wantApplies: 1,
		},
		"UpToDateAndOwned": {
			reason:      "An XR that already has exactly the desired references, which we own, doesn't need them applied again.",
			refs:        []corev1.ObjectReference{ref},
			managed:     owned,
			wantApplies: 0,
		},
		"UpToDateButNotOwned": {
			reason:      "We must apply references we don't own, even if they match, so we take ownership.",
			refs:        []corev1.ObjectReference{ref},
			wantApplies: 1,
		},
		"DifferentRefs": {
			reason:      "References that differ from the desired references must be applied.",
			refs:        []corev1.ObjectReference{{APIVersion: "test.crossplane.io/v1", Kind: "CoolComposed", Name: "other"}},
			managed:     owned,
			wantApplies: 1,
		},
		"ExtraRef": {
			reason:      "A reference we no longer desire must be removed by applying.",
			refs:        []corev1.ObjectReference{ref, {APIVersion: "test.crossplane.io/v1", Kind: "CoolComposed", Name: "other"}},
			managed:     owned,
			wantApplies: 1,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}
			c := s.composer()

			xr := newApplyXR()
			xr.SetResourceReferences(tc.refs)
			xr.SetManagedFields(tc.managed)

			if _, err := c.Compose(context.Background(), xr, applyReq); err != nil {
				t.Fatalf("\n%s\nCompose(...): unexpected error: %v", tc.reason, err)
			}

			if s.refsApplies != tc.wantApplies {
				t.Errorf("\n%s\nCompose(...): want %d resourceRefs applies, got %d", tc.reason, tc.wantApplies, s.refsApplies)
			}
		})
	}

	t.Run("NothingComposedAlwaysApplies", func(t *testing.T) {
		s := &applyServer{now: time.Now()}
		c := s.composer()

		xr := newApplyXR()
		xr.SetManagedFields(owned)

		if _, err := c.Compose(context.Background(), xr, applyReq); err != nil {
			t.Fatalf("Compose(...): unexpected error: %v", err)
		}

		if s.refsApplies != 1 {
			t.Errorf("want an XR that composes nothing to always apply its (empty) references, got %d applies", s.refsApplies)
		}
	})
}

func TestFunctionComposeDoesNotApplyLastHandledReconcileAt(t *testing.T) {
	cases := map[string]struct {
		reason string
		token  string
		want   string
	}{
		"TokenIsNotApplied": {
			reason: "An XRD status schema may not declare lastHandledReconcileAt, and server-side apply rejects a field the schema does not declare, so the token must not be part of the status we apply.",
			token:  "1705312200",
		},
		"NoTokenStaysEmpty": {
			reason: "An XR that never handled a reconcile request shouldn't gain a token.",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := &applyServer{size: "small", uid: "uid-a", rv: "1", now: time.Now()}

			var applied string

			s.onStatusApply = func(xr client.Object) {
				if u, ok := xr.(*composite.Unstructured); ok {
					applied = u.GetLastHandledReconcileAt()
				}
			}

			xr := newApplyXR()
			if tc.token != "" {
				xr.SetLastHandledReconcileAt(tc.token)
			}

			if _, err := s.composer().Compose(context.Background(), xr, applyReq); err != nil {
				t.Fatalf("\n%s\nCompose(...): unexpected error: %v", tc.reason, err)
			}

			if applied != tc.want {
				t.Errorf("\n%s\nCompose(...): want applied lastHandledReconcileAt %q, got %q", tc.reason, tc.want, applied)
			}

			if got := xr.GetLastHandledReconcileAt(); got != tc.want {
				t.Errorf("\n%s\nCompose(...): want XR lastHandledReconcileAt %q, got %q", tc.reason, tc.want, got)
			}
		})
	}
}
