package ui

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// The objects of testdata/features.yaml are broken on purpose, in the
// namespace lab, on a kind cluster with two workers (see cluster_test.go):
//
//	kubectl --kubeconfig /tmp/kind apply -f internal/ui/testdata/features.yaml
//
// The suggestions for requests and limits also need a Prometheus:
//
//	kubectl --kubeconfig /tmp/kind apply -f internal/ui/testdata/prometheus.yaml

func liveCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestClusterServiceAndIngress(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	a.list("services (svc)", "api-ghost")
	a.keys("V")
	a.see("No pod matches its selector", "comes close: it has tier=back, not front", "Endpoints · 0 of 0 ready")
	a.keys("x", "x")
	a.list("services (svc)", "api-wrongport")
	a.keys("V")
	a.see(`goes to the port "metrics", which no container has`, "The containers declare http 8080/TCP")
	a.keys("x", "x")
	a.list("services (svc)", "api-ok")
	a.keys("V")
	a.see("nothing wrong found", "Endpoints · 2 of 2 ready")
	a.keys("x", "x")
	a.list("ingresses", "shop")
	a.keys("V")
	a.see("The ingress class nope does not exist", "Service gone does not exist", "Service api-ok has no port 9999",
		"Secret missing-tls does not exist", "shop.example.test/    → api-ok:80    2 ready")
}

func TestClusterDrainBudgets(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	a.list("nodes (no)", "kscope-test-worker ")
	a.keys("D")
	a.see("Drain node kscope-test-worker?", "lab/guarded (never frees itself)", "lab/steady (a few at a time): 1 allowed at a time for 3 pods")
	a.keys("n")
	node, err := a.m.client.Core.CoreV1().Nodes().Get(liveCtx(t), "kscope-test-worker", metav1.GetOptions{})
	if err != nil || node.Spec.Unschedulable {
		t.Errorf("the node was touched: %v", err)
	}
}

// TestClusterWhatChanged makes a second revision of the shop that crashes.
func TestClusterWhatChanged(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	ctx := liveCtx(t)
	deploys := a.m.client.Core.AppsV1().Deployments("lab")
	d, err := deploys.Get(ctx, "shop", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Spec.Template.Spec.Containers[0].Image == "busybox:1.37" {
		patch := `{"spec":{"template":{"spec":{"containers":[{"name":"app","image":"busybox:1.36","command":["sh","-c","echo started; exit 1"]}]}}}}`
		if _, err := deploys.Patch(ctx, "shop", types.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	a.list("deployments deploy", "shop")
	a.keys("V")
	a.see("What changed?", "Compared with revision", "image of app: busybox:1.37 → busybox:1.36", "command of app changed", "Rollout history / undo…")
	if strings.Contains(a.screen(), "echo started; exit 1") {
		t.Error("the command is shown")
	}
}

func TestClusterAllowedTraffic(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	a.list("deployments deploy", "locked")
	a.keys("t")
	a.see("Allowed traffic · deployment lab/locked", "DNS is not allowed: the pod cannot resolve names",
		"from pods with app=api of the same namespace (lab)  on http (8080/TCP)", "to any IPv4 address (0.0.0.0/0)  on 443/TCP")
	a.keys("x", "x")
	a.list("deployments deploy", "api")
	a.keys("t")
	a.see("Allowed traffic · deployment lab/api")
	if s := a.screen(); strings.Contains(s, "only what is listed below") {
		t.Errorf("no policy selects api, yet:\n%s", s)
	}
}

// TestClusterDeprecations stores a Helm release by hand, as Helm 3 does, with a
// List of APIs the cluster no longer serves: Helm could not install it today.
func TestClusterDeprecations(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	ctx := liveCtx(t)
	manifest := "---\n# Source: legacy/templates/all.yaml\napiVersion: v1\nkind: List\nitems:\n" +
		"- {apiVersion: policy/v1beta1, kind: PodDisruptionBudget, metadata: {name: legacy}}\n" +
		"- {apiVersion: extensions/v1beta1, kind: Ingress, metadata: {name: legacy}}\n"
	rel := map[string]any{"name": "legacy", "namespace": "lab", "version": 1, "manifest": manifest,
		"info": map[string]any{"status": "deployed"}, "chart": map[string]any{"metadata": map[string]any{"name": "legacy", "version": "0.1.0"}}}
	raw, _ := json.Marshal(rel)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(raw)
	zw.Close()
	secrets := a.m.client.Core.CoreV1().Secrets("lab")
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "sh.helm.release.v1.legacy.v1",
		Labels: map[string]string{"owner": "helm", "name": "legacy", "status": "deployed", "version": "1"}},
		Type: "helm.sh/release.v1", Data: map[string][]byte{"release": []byte(base64.StdEncoding.EncodeToString(gz.Bytes()))}}
	if _, err := secrets.Create(ctx, s, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { secrets.Delete(context.Background(), s.Name, metav1.DeleteOptions{}) })

	a.keys(":", "API deprecations", enter)
	a.see("Already removed in", "release legacy · PodDisruptionBudget legacy", "policy/v1beta1 → policy/v1",
		"release legacy · Ingress legacy", "extensions/v1beta1 → networking.k8s.io/v1")
	if s := a.screen(); strings.Contains(s, "deprecated in 0.0") || strings.Contains(s, "no replacement") {
		t.Errorf("an API the table does not know is described wrongly:\n%s", s)
	}
}

func TestClusterSizing(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	a.list("deployments deploy", "hog")
	a.keys("u")
	a.until("the suggestions", 60*time.Second, func(s string) bool {
		return strings.Contains(s, "Edit with these values") || strings.Contains(s, "No suggestions")
	})
	if strings.Contains(a.screen(), "no Prometheus was found") {
		t.Skip("no Prometheus: apply testdata/prometheus.yaml")
	}
	a.see("Memory request         8Mi      → ", "this limit throttles it", "less than a day: nothing is lowered")
	a.keys("x", "x")
	a.list("deployments deploy", "oom")
	a.keys("u")
	a.see("OOM killed             in 1 pod", "Memory limit           32Mi     → 64Mi")

	// the editor gets the values, and nothing is applied
	a.keys("\x1b[B", enter) // the first line that opens something
	a.see("suggested values filled in, not applied yet")
	d, err := a.m.client.Core.AppsV1().Deployments("lab").Get(liveCtx(t), "oom", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if l := d.Spec.Template.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory]; l.String() != "32Mi" {
		t.Errorf("the limit became %s without saving", l.String())
	}
	a.keys(esc, ":q!", enter)
}

func TestClusterIncidentReport(t *testing.T) {
	a := startLive(t, Options{Namespace: "lab"})
	a.see("● live")
	a.list("deployments deploy", "leaky")
	a.keys("X")
	a.see("Read it before sharing", "# Incident report: deployment leaky", "likely credentials were replaced")
	path := filepath.Join(t.TempDir(), "report.md")
	a.keys("\x13")
	a.see("Save the report to file")
	a.keys("\x15", path, enter)
	a.see("report written to")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	report := string(raw)
	if !strings.Contains(report, "fatal: cannot reach the database") || !strings.Contains(report, "[REDACTED]") {
		t.Errorf("the last output is missing:\n%s", report)
	}
	for _, secret := range []string{"hunter2-db", "hunter2-pw", "abcdef0123456789abcdef", "env-value-must-not-leak", "127.0.0.1"} {
		if strings.Contains(report, secret) {
			t.Errorf("the report holds %q:\n%s", secret, report)
		}
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
}
