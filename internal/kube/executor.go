// Package kube carries out tier moves on a real cluster: it creates and
// deletes vLLM pods and calls the vLLM sleep endpoints.
package kube

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/client-go/kubernetes"

	"kube-hibernate/internal/coldstart"
	"kube-hibernate/internal/tier"
	"kube-hibernate/internal/vllm"
)

// Executor implements tier.Executor.
type Executor struct {
	Client       kubernetes.Interface
	Namespace    string
	VLLM         *vllm.Client
	StartTimeout time.Duration
}

var _ tier.Executor = (*Executor)(nil)

// Start creates the pod and blocks until vLLM answers its health check.
func (e *Executor) Start(ctx context.Context, s tier.Spec, id string) (tier.Ready, error) {
	ctx, cancel := context.WithTimeout(ctx, e.StartTimeout)
	defer cancel()
	pods := e.Client.CoreV1().Pods(e.Namespace)
	w, err := pods.Watch(ctx, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", id).String()})
	if err != nil {
		return tier.Ready{}, fmt.Errorf("watch pod: %w", err)
	}
	defer w.Stop()

	var t coldstart.Tracker
	t.Created(time.Now())
	if _, err := pods.Create(ctx, BuildPod(s.Object, id, e.Namespace), metav1.CreateOptions{}); err != nil {
		return tier.Ready{}, fmt.Errorf("create pod: %w", err)
	}

	healthy := make(chan string, 1)
	following := false
	for {
		select {
		case <-ctx.Done():
			return tier.Ready{}, fmt.Errorf("pod %s not ready: %w; last log lines:\n%s", id, ctx.Err(), t.Tail())
		case base := <-healthy:
			t.Ready(time.Now())
			for i := 0; i < 20 && !t.Complete(); i++ { // the log stream may lag a little
				time.Sleep(25 * time.Millisecond)
			}
			return tier.Ready{Endpoint: base, Phases: t.Phases()}, nil
		case ev, ok := <-w.ResultChan():
			if !ok {
				return tier.Ready{}, errors.New("pod watch closed")
			}
			p, ok := ev.Object.(*corev1.Pod)
			if !ok {
				continue
			}
			if p.Spec.NodeName != "" {
				t.Scheduled(time.Now())
			}
			if p.DeletionTimestamp != nil {
				return tier.Ready{}, errors.New("pod was deleted while starting")
			}
			switch p.Status.Phase {
			case corev1.PodFailed, corev1.PodSucceeded:
				time.Sleep(200 * time.Millisecond) // let the log stream finish
				return tier.Ready{}, fmt.Errorf("vLLM exited while starting; last log lines:\n%s", t.Tail())
			case corev1.PodRunning:
				if !following && p.Status.PodIP != "" {
					following = true
					go e.follow(ctx, id, &t)
					go e.awaitHealth(ctx, Endpoint(p), healthy)
				}
			}
		}
	}
}

// follow feeds the container log to the tracker until ctx ends.
func (e *Executor) follow(ctx context.Context, id string, t *coldstart.Tracker) {
	rc, err := e.Client.CoreV1().Pods(e.Namespace).GetLogs(id, &corev1.PodLogOptions{Follow: true, Timestamps: true}).Stream(ctx)
	if err != nil {
		return
	}
	defer rc.Close()
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		t.Line(sc.Text())
	}
}

func (e *Executor) awaitHealth(ctx context.Context, base string, ok chan<- string) {
	for ctx.Err() == nil {
		c, cancel := context.WithTimeout(ctx, time.Second)
		err := e.VLLM.Health(c, base)
		cancel()
		if err == nil {
			ok <- base
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Sleep implements HOT -> WARM.
func (e *Executor) Sleep(ctx context.Context, _, endpoint string) error {
	return e.VLLM.Sleep(ctx, endpoint)
}

// Wake implements WARM -> HOT.
func (e *Executor) Wake(ctx context.Context, _, endpoint string) error {
	return e.VLLM.Wake(ctx, endpoint)
}

// Healthy checks one replica.
func (e *Executor) Healthy(ctx context.Context, endpoint string) error {
	return e.VLLM.Health(ctx, endpoint)
}

// Stop deletes the pod and waits until it is gone, so its memory is really free.
func (e *Executor) Stop(ctx context.Context, id string) error {
	pods := e.Client.CoreV1().Pods(e.Namespace)
	if err := pods.Delete(ctx, id, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	for {
		_, err := pods.Get(ctx, id, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
