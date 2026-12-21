package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The storage class must let its volumes grow:
//
//	kubectl patch storageclass standard -p '{"allowVolumeExpansion":true}'
func TestClusterResizeClaim(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("Pods · demo")
	a.list("persistentvolumeclaims", "data-db-0")
	a.keys("S")
	a.until("the size or a refusal", 10*time.Second, func(s string) bool {
		return strings.Contains(s, "New size of") || strings.Contains(s, "does not let its volumes grow")
	})
	if strings.Contains(a.screen(), "does not let") {
		t.Skip("the storage class does not let its volumes grow")
	}
	a.keys("\x15", "5Mi", enter)
	a.see("a volume cannot shrink")
	a.keys("S")
	a.see("New size of")
	a.keys("\x15", "25Mi", enter)
	a.see("is growing to 25Mi")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pvc, err := a.m.client.Core.CoreV1().PersistentVolumeClaims("demo").Get(ctx, "data-db-0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if q := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; q.String() != "25Mi" {
		t.Errorf("requested %s", q.String())
	}
}

func TestClusterProtectedContext(t *testing.T) {
	rules := []ContextRule{{Match: "kind-*", ConfirmName: true, Color: "#9b1c31"}}
	a := startLive(t, Options{Namespace: "demo", Config: &Config{Contexts: rules}})
	a.see("Pods · demo")
	a.list("pods", "distroless")
	a.keys(ctrlD)
	a.see("is protected. Type distroless to confirm")
	a.keys("y", enter)
	a.see("what was typed is not distroless")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pods := a.m.client.Core.CoreV1().Pods("demo")
	doomed := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kscope-doomed"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "registry.k8s.io/pause:3.10"}}}}
	if _, err := pods.Create(ctx, doomed, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	a.list("(po)", "kscope-doomed")        // the list, not the top pods
	a.keys("a", "\x1b[A", "\x1b[A", enter) // the last but one of the menu
	a.see("Force delete pod/kscope-doomed", "Type kscope-doomed to confirm")
	a.keys("kscope-doomed", enter)
	a.see("force deleted")
	if _, err := pods.Get(ctx, "kscope-doomed", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the pod is still there: %v", err)
	}

	rules[0] = ContextRule{Match: "kind-*", ReadOnly: true}
	b := startLive(t, Options{Namespace: "demo", Config: &Config{Contexts: rules}})
	b.see("Pods · demo", "READ-ONLY")
	b.list("pods", "distroless")
	b.keys(ctrlD)
	b.see("read-only mode")
}
