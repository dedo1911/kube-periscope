package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

var cnpgClusterRes = kube.Resource{Group: "postgresql.cnpg.io", Version: "v1", Name: "clusters", Kind: "Cluster", Namespaced: true}

func dbPod(name, image string, labels map[string]string, containers ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "db", Name: name, Labels: labels},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.1"}}
	if len(containers) == 0 {
		containers = []string{"main"}
	}
	for _, c := range containers {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c, Image: image})
	}
	return p
}

// step runs a command and hands its message to the model, returning the
// next command without running it (it may exec in a pod).
func step(t *testing.T, m *Model, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	if cmd == nil {
		t.Fatal("no command")
	}
	msg := cmd()
	if s, ok := msg.(statusMsg); ok {
		t.Fatalf("status: %s", s.text)
	}
	_, next := m.Update(msg)
	return next
}

func TestDBClientAction(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m)
	has := func(r kube.Resource) bool {
		for _, a := range actionsFor(m, r, kube.Row{Name: "x", Namespace: "db"}) {
			if a.id == "db-client" && a.keys[0] == "Q" {
				return true
			}
		}
		return false
	}
	if !has(podsRes) || !has(deploysRes) || !has(cnpgClusterRes) || has(secretsRes) {
		t.Error("Q: pods, workloads and database objects only")
	}
}

func TestDBClientFindsThePrimary(t *testing.T) {
	m := testModel(t)
	op := dbOperatorOf(cnpgClusterRes)
	inst := func(role string) map[string]string {
		return map[string]string{"cnpg.io/cluster": "pg", "cnpg.io/podRole": "instance", "cnpg.io/instanceRole": role}
	}
	fakeCluster(t, m, dbPod("pg-1", "ghcr.io/cloudnative-pg/postgresql:16", inst("replica"), "postgres"),
		dbPod("pg-2", "ghcr.io/cloudnative-pg/postgresql:16", inst("primary"), "postgres"))
	if next := step(t, m, m.dbClientOf(op, "db", "pg")); next == nil || m.overlay != nil {
		t.Fatalf("the primary is pg-2: no question, %T", m.overlay)
	}

	// no primary marked: ask which pod
	m = testModel(t)
	fakeCluster(t, m, dbPod("pg-1", "postgres:16", inst("replica"), "postgres"), dbPod("pg-3", "postgres:16", inst("replica"), "postgres"))
	step(t, m, m.dbClientOf(op, "db", "pg"))
	if p, ok := m.overlay.(*picker); !ok || len(p.items) != 2 {
		t.Fatalf("%#v", m.overlay)
	}
}

func TestDBClientPicksTheContainer(t *testing.T) {
	m := testModel(t)
	p := dbPod("cache-0", "bitnami/redis:7", nil, "metrics", "redis")
	p.Spec.Containers[0].Image = "bitnami/redis-exporter:1"
	fakeCluster(t, m, p, dbPod("app-0", "example/app:1", nil, "app", "sidecar"), dbPod("custom-0", "example/db:1", nil))
	if next := step(t, m, m.dbClientIn("db", "cache-0", "", nil)); next == nil || m.overlay != nil {
		t.Errorf("redis, not its exporter: %T", m.overlay)
	}
	step(t, m, m.dbClientIn("db", "app-0", "", nil))
	if pk, ok := m.overlay.(*picker); !ok || !strings.Contains(pk.title, "container") {
		t.Errorf("no known image among several containers: ask which one, %#v", m.overlay)
	}
	m.overlay = nil
	step(t, m, m.dbClientIn("db", "custom-0", "", nil))
	if pk, ok := m.overlay.(*picker); !ok || !strings.Contains(pk.title, "example/db:1") {
		t.Errorf("unknown image: ask the engine, %#v", m.overlay)
	}
	m.overlay = nil
	// an operator knows its engine
	if next := step(t, m, m.dbClientIn("db", "custom-0", "main", dbEngineNamed("Redis"))); next == nil || m.overlay != nil {
		t.Errorf("%#v", m.overlay)
	}
}

func TestDBHelperPodOffer(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m)
	m.askDBHelper("db", "rmq-0", "10.0.0.2", "rabbitmq", dbEngineNamed("RabbitMQ"), "rmq-0/rabbitmq has no rabbitmqctl")
	if m.overlay != nil || !strings.Contains(m.status, "only works in the database's container") {
		t.Errorf("RabbitMQ has no helper: %q", m.status)
	}
	m.askDBHelper("db", "df-0", "10.0.0.3", "dragonfly", dbEngineNamed("Redis"), "df-0/dragonfly has no shell")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "valkey/valkey") || !strings.Contains(c.msg, "10.0.0.3") || !strings.Contains(c.msg, "credentials included") {
		t.Fatalf("%#v", m.overlay)
	}
}

func TestDashboardLineKeys(t *testing.T) {
	m := testModel(t)
	ran := false
	d := &dashTab{cursor: 0, flat: []dashLine{{text: "pg", act: func(*Model) tea.Cmd { return nil },
		keys: []lineKey{{"Q", "client", func(*Model) tea.Cmd { ran = true; return nil }}}}}}
	if ok, _ := d.key(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Q")}); !ok || !ran {
		t.Error("Q on the line")
	}
	if !strings.Contains(strings.Join(d.hints(m), " "), "client") {
		t.Error(d.hints(m))
	}
}
