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
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
// Deployment's image.
type Kubelet struct {
	client    client.Client
	namespace string

	mu       sync.Mutex
	rollouts map[string]Rollout
}

// NewKubelet returns a stand-in kubelet that makes every Deployment available
// until told otherwise.
func NewKubelet(c client.Client, namespace string) *Kubelet {
	return &Kubelet{client: c, namespace: namespace, rollouts: map[string]Rollout{}}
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
