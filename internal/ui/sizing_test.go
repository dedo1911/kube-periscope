package ui

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// sizingCluster is a deployment with too much CPU and too little memory, and
// a Prometheus that has covered seconds of its history (a server that answers
// nothing else).
func sizingCluster(t *testing.T, m *Model, covered int) {
	t.Helper()
	two := int32(2)
	q := resource.MustParse
	dep := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: appsv1.DeploymentSpec{Replicas: &two, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "web:1",
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": q("1"), "memory": q("64Mi")}, Limits: corev1.ResourceList{"memory": q("128Mi")}}}}}}}}
	fakeCluster(t, m, dep)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		query, v := r.URL.Query().Get("query"), ""
		switch {
		case !strings.Contains(r.URL.Path, "/proxy/"):
			kind := map[string]string{"daemonsets": "DaemonSetList", "jobs": "JobList", "cronjobs": "CronJobList"}[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
			if kind == "" { // the autoscalers
				http.Error(w, "no", http.StatusForbidden)
				return
			}
			group := strings.Split(r.URL.Path, "/")[2]
			fmt.Fprintf(w, `{"kind":%q,"apiVersion":"%s/v1","items":[]}`, kind, group)
			return
		case covered < 0 && query != "vector(1)":
			fmt.Fprint(w, `{"status":"error","error":"out of memory"}`)
			return
		case strings.HasPrefix(query, "count_over_time"):
			v = fmt.Sprint(covered)
		case strings.Contains(query, "container_cpu_usage"):
			v = "0.2"
		case strings.Contains(query, "working_set"):
			v = fmt.Sprint(200 << 20)
		case strings.Contains(query, "restarts_total"):
			v = "1"
		}
		if v == "" || covered == 0 {
			fmt.Fprint(w, `{"status":"success","data":{"result":[]}}`)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":{"result":[{"metric":{"container":"app"},"value":[1,%q]}]}}`, v)
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL, QPS: -1})
	if err != nil {
		t.Fatal(err)
	}
	m.client.Core = cs
	t.Setenv(metrics.EnvPrometheus, "mon/prometheus:9090")
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
}

func wants(t *testing.T, m *Model, texts ...string) {
	t.Helper()
	lines := screen(m)
	for _, w := range texts {
		if !contains(lines, w) {
			t.Errorf("lacks %q:\n%s", w, strings.Join(lines, "\n"))
		}
	}
}

func TestSizingKeyIsFree(t *testing.T) {
	m := testModel(t)
	for _, kind := range [][2]string{{"deployments", "Deployment"}, {"statefulsets", "StatefulSet"}, {"daemonsets", "DaemonSet"}} {
		r := kube.Resource{Group: "apps", Version: "v1", Name: kind[0], Kind: kind[1], Namespaced: true, Verbs: deploysRes.Verbs}
		n := 0
		for _, a := range actionsFor(m, r, kube.Row{Name: "x", Namespace: "default"}) {
			for _, k := range a.keys {
				if k == "u" {
					n++
				}
			}
		}
		if n != 1 || actionKeys(m, r)["u"] != "sizing" {
			t.Errorf("%s: %d actions on u", kind[1], n)
		}
	}
	if actionKeys(m, podsRes)["u"] != "" || !knownCommand("sizing") {
		t.Error("only workloads are sized, and the id can be bound")
	}
}

func TestE2ESizing(t *testing.T) {
	m := testModel(t)
	sizingCluster(t, m, 6*24*3600)
	press(m, "u") // finds Prometheus, then loads the page
	wants(t, m, "Edit with these values", "3 suggestions", "CPU requests −1.50, memory requests +352Mi over 2 pods", "6 days",
		"p95 200m + 20%", "→ 250m", "→ 240Mi", "→ 320Mi", "Could not check whether a HorizontalPodAutoscaler")
	if contains(screen(m), "Could not read") {
		t.Error("the lists were read")
	}
	n := len(m.tabs)
	m.openSizing(deploysRes, kube.Row{Name: "web", Namespace: "default"})
	if len(m.tabs) != n {
		t.Error("a second page for the same workload")
	}

	press(m, "down", "enter")
	et, ok := m.activeTab().(*editTab)
	if !ok {
		t.Fatalf("enter opened %T, status %q", m.activeTab(), m.status)
	}
	if !et.modified() || et.ed.ReadOnly || et.create {
		t.Fatalf("modified %v, read-only %v", et.modified(), et.ed.ReadOnly)
	}
	var diff []string
	was, now := strings.Split(et.original, "\n"), strings.Split(et.ed.Text(), "\n")
	if len(was) != len(now) {
		t.Fatalf("lines added or removed:\n%s", et.ed.Text())
	}
	for i := range was {
		if was[i] != now[i] {
			diff = append(diff, strings.TrimSpace(was[i])+" > "+strings.TrimSpace(now[i]))
		}
	}
	if got := strings.Join(diff, "; "); got != `memory: 128Mi > memory: 320Mi; cpu: "1" > cpu: 250m; memory: 64Mi > memory: 240Mi` {
		t.Errorf("changed: %s", got)
	}
	live := func() string {
		u, err := m.client.Get(context.Background(), deploysRes, "default", "web")
		if err != nil {
			t.Fatal(err)
		}
		s, _ := kube.CleanYAML(u, false)
		return s
	}
	if live() != et.original {
		t.Error("something was applied")
	}
	// saving shows the differences first
	press(m, ":", "w", "enter")
	if _, ok := m.overlay.(*diffView); !ok {
		t.Errorf(":w: overlay %T, message %q, %v", m.overlay, et.ed.Message, et.diag)
	}
	m.overlay = nil

	// unsaved changes are never replaced
	et.ed.SetText("mine: 1\n")
	for i, tb := range m.tabs {
		if d, ok := tb.(*dashTab); ok {
			m.active = i
			d.key(m, tea.KeyMsg{Type: tea.KeyEnter})
		}
	}
	if et.ed.Text() != "mine: 1\n" || !strings.Contains(m.status, "unsaved changes") {
		t.Errorf("text %q, status %q", et.ed.Text(), m.status)
	}
}

func TestE2ESizingReadOnly(t *testing.T) {
	m := testModel(t)
	sizingCluster(t, m, 6*24*3600)
	m.client.ReadOnly = true
	press(m, "u", "down", "enter")
	if _, ok := m.activeTab().(*dashTab); !ok || !strings.Contains(m.status, "read-only") {
		t.Errorf("%T, status %q", m.activeTab(), m.status)
	}
}

func TestE2ESizingLittleOrNoHistory(t *testing.T) {
	m := testModel(t)
	sizingCluster(t, m, 3*3600)
	press(m, "u")
	wants(t, m, "only 3 hours of data", "could be lower, too little data", "→ 320Mi")

	m = testModel(t)
	sizingCluster(t, m, 0)
	press(m, "u")
	wants(t, m, "No usage found for its pods in the last 7d", "no usage known")
	if contains(screen(m), "nothing to change") || contains(screen(m), "Edit with") {
		t.Error("no data looks like all is well")
	}

	m = testModel(t)
	sizingCluster(t, m, -1)
	press(m, "u")
	wants(t, m, "No suggestions: the workload or its usage could not be read", "out of memory")

	m = testModel(t)
	sizingCluster(t, m, 0)
	m.promChecked = true // looked for and not there
	press(m, "u")
	wants(t, m, "No suggestions: no Prometheus was found", "cpu requests 1", "limit 128Mi")
}
