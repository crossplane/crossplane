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
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgv1 "github.com/crossplane/crossplane/apis/v2/pkg/v1"
)

// A Rollout is how a Deployment's rollout goes.
type Rollout string

// Rollouts.
const (
	// RolloutAvailable Deployments become available.
	RolloutAvailable Rollout = "Available"

	// RolloutCrashlooping Deployments keep progressing, but never become
	// available because their pods restart.
	RolloutCrashlooping Rollout = "Crashlooping"

	// RolloutNeverReady Deployments exceed their progress deadline without
	// becoming available. The stand-in reports this at once, rather than after
	// the deadline.
	RolloutNeverReady Rollout = "NeverReady"
)

// A Kubelet stands in for the kubelet and the Deployment controller, neither
// of which an API server without nodes runs. It sets the status of each
// Deployment in a namespace according to the rollout chosen for the
// Deployment's image. It can also run a pod for each Deployment, so that a
// runtime takes time to stop.
type Kubelet struct {
	client    client.Client
	namespace string

	mu       sync.Mutex
	rollouts map[string]Rollout

	// pods is true if the kubelet runs a pod for each Deployment.
	pods bool

	// resolve returns the digest an image points to, as pulling it would.
	resolve func(ctx context.Context, image string) (string, error)

	// stopsAfter is how long the pods of a Deployment running an image
	// take to stop once the Deployment goes.
	stopsAfter map[string]time.Duration

	// stopping is when each stopping pod stops.
	stopping map[string]time.Time

	// overlaps are the providers whose pods ran two revisions at once.
	overlaps map[string]bool
}

// A KubeletOption configures a stand-in kubelet.
type KubeletOption func(k *Kubelet)

// WithPods makes the stand-in kubelet run a pod for each Deployment. Each pod
// reports the digest its container runs, which the supplied function resolves
// its image to when the pod starts, as pulling the image would. A pod whose
// image doesn't resolve reports none, as if it were still pulling.
func WithPods(resolve func(ctx context.Context, image string) (string, error)) KubeletOption {
	return func(k *Kubelet) {
		k.pods = true
		k.resolve = resolve
	}
}

// NewKubelet returns a stand-in kubelet that makes every Deployment available
// until told otherwise.
func NewKubelet(c client.Client, namespace string, o ...KubeletOption) *Kubelet {
	k := &Kubelet{
		client:     c,
		namespace:  namespace,
		rollouts:   map[string]Rollout{},
		stopsAfter: map[string]time.Duration{},
		stopping:   map[string]time.Time{},
		overlaps:   map[string]bool{},
	}
	for _, fn := range o {
		fn(k)
	}
	return k
}

// Roll sets how rollouts of the supplied image go. An image named by tag
// matches that tag pinned to any digest.
func (k *Kubelet) Roll(image string, r Rollout) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.rollouts[image] = r
}

// Run updates Deployment statuses until the context is done.
func (k *Kubelet) Run(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}

		l := &appsv1.DeploymentList{}
		if err := k.client.List(ctx, l, client.InNamespace(k.namespace)); err != nil {
			continue
		}

		for i := range l.Items {
			d := &l.Items[i]
			want := k.status(d)

			if equality.Semantic.DeepEqual(d.Status, want) {
				continue
			}

			d.Status = want
			// A conflict means the Deployment changed. We'll see the
			// change next tick.
			_ = k.client.Status().Update(ctx, d)
		}

		if k.pods {
			k.runPods(ctx, l.Items)
		}
	}
}

func (k *Kubelet) status(d *appsv1.Deployment) appsv1.DeploymentStatus {
	k.mu.Lock()
	defer k.mu.Unlock()

	r := RolloutAvailable
	if len(d.Spec.Template.Spec.Containers) > 0 {
		img := d.Spec.Template.Spec.Containers[0].Image
		tag, _, _ := strings.Cut(img, "@")
		if rr, ok := k.rollouts[img]; ok {
			r = rr
		} else if rr, ok := k.rollouts[tag]; ok {
			r = rr
		}
	}

	replicas := ptr.Deref(d.Spec.Replicas, 1)

	// Keep transition times from the existing conditions, so an unchanged
	// rollout doesn't rewrite the status.
	since := func(t appsv1.DeploymentConditionType, s corev1.ConditionStatus) metav1.Time {
		for _, c := range d.Status.Conditions {
			if c.Type == t && c.Status == s {
				return c.LastTransitionTime
			}
		}

		return metav1.Now().Rfc3339Copy()
	}

	cond := func(t appsv1.DeploymentConditionType, s corev1.ConditionStatus, reason string) appsv1.DeploymentCondition {
		ts := since(t, s)
		return appsv1.DeploymentCondition{Type: t, Status: s, Reason: reason, LastUpdateTime: ts, LastTransitionTime: ts}
	}

	s := appsv1.DeploymentStatus{
		ObservedGeneration: d.Generation,
		Replicas:           replicas,
		UpdatedReplicas:    replicas,
	}

	switch r {
	case RolloutAvailable:
		s.ReadyReplicas = replicas
		s.AvailableReplicas = replicas
		s.Conditions = []appsv1.DeploymentCondition{
			cond(appsv1.DeploymentAvailable, corev1.ConditionTrue, "MinimumReplicasAvailable"),
			cond(appsv1.DeploymentProgressing, corev1.ConditionTrue, "NewReplicaSetAvailable"),
		}
	case RolloutCrashlooping:
		s.UnavailableReplicas = replicas
		s.Conditions = []appsv1.DeploymentCondition{
			cond(appsv1.DeploymentAvailable, corev1.ConditionFalse, "MinimumReplicasUnavailable"),
			cond(appsv1.DeploymentProgressing, corev1.ConditionTrue, "ReplicaSetUpdated"),
		}
	case RolloutNeverReady:
		s.UnavailableReplicas = replicas
		s.Conditions = []appsv1.DeploymentCondition{
			cond(appsv1.DeploymentAvailable, corev1.ConditionFalse, "MinimumReplicasUnavailable"),
			cond(appsv1.DeploymentProgressing, corev1.ConditionFalse, "ProgressDeadlineExceeded"),
		}
	}

	return s
}

// StopAfter sets how long the pods of Deployments running the supplied image
// take to stop once their Deployment goes. An image named by tag matches that
// tag pinned to any digest.
func (k *Kubelet) StopAfter(image string, d time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.stopsAfter[image] = d
}

// Overlaps returns the providers whose pods ran two revisions at once, sorted.
func (k *Kubelet) Overlaps() []string {
	k.mu.Lock()
	defer k.mu.Unlock()

	return slices.Sorted(maps.Keys(k.overlaps))
}

// runPods runs a pod for each Deployment with replicas, and stops the pods of
// each Deployment that's gone or has none. It records any provider whose pods
// run two revisions at once.
func (k *Kubelet) runPods(ctx context.Context, ds []appsv1.Deployment) {
	pods := &corev1.PodList{}
	if err := k.client.List(ctx, pods, client.InNamespace(k.namespace)); err != nil {
		return
	}
	exists := map[string]bool{}
	for _, p := range pods.Items {
		exists[p.GetName()] = true
	}

	running := map[string]bool{}
	for i := range ds {
		d := &ds[i]
		if ptr.Deref(d.Spec.Replicas, 1) == 0 || len(d.Spec.Template.Spec.Containers) == 0 {
			continue
		}
		name := d.GetName() + "-pod"
		running[name] = true
		if exists[name] {
			continue
		}

		p := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: k.namespace, Name: name, Labels: d.Spec.Template.Labels},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:  d.Spec.Template.Spec.Containers[0].Name,
				Image: d.Spec.Template.Spec.Containers[0].Image,
			}}},
		}
		// We'll see any error next tick, and try again.
		if err := k.client.Create(ctx, p); err == nil {
			pods.Items = append(pods.Items, *p)
		}
	}

	k.mu.Lock()
	defer k.mu.Unlock()

	revisions := map[string]map[string]bool{}
	for i := range pods.Items {
		p := &pods.Items[i]
		if running[p.GetName()] {
			// Its Deployment may have come back while it stopped.
			delete(k.stopping, p.GetName())
			k.pull(ctx, p)
		} else {
			// Its Deployment is gone, so it stops, maybe slowly.
			if _, ok := k.stopping[p.GetName()]; !ok {
				k.stopping[p.GetName()] = time.Now().Add(k.stopAfter(p.Spec.Containers[0].Image))
			}
			if time.Now().After(k.stopping[p.GetName()]) {
				if err := k.client.Delete(ctx, p); err == nil || kerrors.IsNotFound(err) {
					delete(k.stopping, p.GetName())
					continue
				}
			}
		}
		provider, rev := p.GetLabels()[pkgv1.LabelProvider], p.GetLabels()[pkgv1.LabelRevision]
		if provider == "" || rev == "" {
			continue
		}
		if revisions[provider] == nil {
			revisions[provider] = map[string]bool{}
		}
		revisions[provider][rev] = true
	}
	for provider, revs := range revisions {
		if len(revs) > 1 {
			k.overlaps[provider] = true
		}
	}
}

// pull reports that a pod's container runs the digest its image points to now,
// as a kubelet does once it pulls the image, unless it already reports one. A
// real kubelet may run an older digest it already pulled. We'll see any error
// next tick, and try again.
func (k *Kubelet) pull(ctx context.Context, p *corev1.Pod) {
	if len(p.Status.ContainerStatuses) > 0 {
		return
	}
	c := p.Spec.Containers[0]
	ref, err := name.ParseReference(c.Image)
	if err != nil {
		return
	}
	d, err := k.resolve(ctx, c.Image)
	if err != nil {
		return
	}
	p.Status = corev1.PodStatus{
		Phase: corev1.PodRunning,
		ContainerStatuses: []corev1.ContainerStatus{{
			Name:    c.Name,
			Image:   c.Image,
			ImageID: ref.Context().Name() + "@" + d,
			Ready:   true,
			State:   corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}},
	}
	_ = k.client.Status().Update(ctx, p)
}

// stopAfter returns how long a pod running the supplied image takes to stop.
// The caller must hold the lock.
func (k *Kubelet) stopAfter(image string) time.Duration {
	if d, ok := k.stopsAfter[image]; ok {
		return d
	}
	tag, _, _ := strings.Cut(image, "@")
	return k.stopsAfter[tag]
}
