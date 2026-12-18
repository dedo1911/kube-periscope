package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The overview says what is wrong, d describes, and the values of a secret
// are edited as text. See cluster_test.go for how to run it.
func TestClusterOverview(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("Pods · demo")
	a.list("pods", "crash")
	a.keys(enter)
	a.see("Diagnosis", "Container c:", "exit code 1", "Last output of crash/c", "started")
	a.keys("d")
	a.see("DESCRIBE", "Restart Count")
	a.list("deployments", "web")
	a.keys(enter)
	a.see("nothing wrong found", "Pods · 2", "2/2 ready")
}

func TestClusterSecretValues(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("Pods · demo")
	a.list("secrets", "values")
	a.keys("D")
	a.see("values hidden")
	a.keys("e")
	a.see("password: old")
	a.keys("/old", enter, "cw", "new", esc, ":w", enter)
	a.see("Save these values", "+password: new")
	a.keys("y")
	a.see("secret/values saved")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := a.m.client.Core.CoreV1().Secrets("demo").Get(ctx, "values", metav1.GetOptions{})
	if err != nil || string(s.Data["password"]) != "new" || !strings.HasPrefix(string(s.Data["cert"]), "line 1\n") {
		t.Errorf("secret = %q, %v", s.Data, err)
	}
}

func TestClusterAccess(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("Pods · demo")
	a.keys(":", "who can", enter)
	a.see("Who can…")
	a.keys("list pods", enter)
	a.see("ServiceAccount demo/lister", "Role lister")
	a.list("serviceaccounts", "lister")
	a.keys("p")
	a.see("1 role of its own", "get, list")
}
