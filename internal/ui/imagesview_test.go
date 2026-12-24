package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/registry"
)

func TestE2EImages(t *testing.T) {
	m := testModel(t)
	image := func(name string, size int64) corev1.ContainerImage {
		return corev1.ContainerImage{Names: []string{"docker.io/library/" + name + "@sha256:" + name, "docker.io/library/" + name + ":1"}, SizeBytes: size << 20}
	}
	pod := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name + "-pod"}, Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app", Image: name + ":1"}}}}
	}
	fakeCluster(t, m, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Images: []corev1.ContainerImage{image("web", 100), image("db", 300), image("old", 200)}}}, pod("web"), pod("db"))
	runCmd(m, m.openView(imagesView))
	tb := m.activeTab().(*imagesTab)
	names := func() string {
		var out []string
		for _, i := range tb.rows {
			out = append(out, strings.TrimSuffix(tb.table.Rows[i].Name, ":1"))
		}
		return strings.Join(out, " ")
	}
	if names() != "db old web" || !contains(screen(m), "3 · 1 unused, 200Mi") {
		t.Fatalf("%s\n%s", names(), strings.Join(screen(m), "\n"))
	}
	press(m, "u")
	if names() != "db web" {
		t.Errorf("in use: %s", names())
	}
	press(m, "u")
	if names() != "old" {
		t.Errorf("unused: %s", names())
	}
	press(m, "u") // outdated is not offered yet
	if names() != "db old web" {
		t.Errorf("all: %s", names())
	}

	tb.check = func(_ context.Context, image string, _ []string) registry.Status {
		switch image {
		case "docker.io/library/web:1":
			return registry.Status{Latest: "3", Level: "major", Behind: 2}
		case "docker.io/library/db:1":
			return registry.Status{Err: errors.New("private")}
		}
		t.Errorf("asked for %s", image)
		return registry.Status{}
	}
	press(m, "v")
	if s := strings.Join(screen(m), "\n"); names() != "web db old" || !strings.Contains(s, "major → 3 (2 newer)") || !strings.Contains(s, "? private") {
		t.Errorf("versions: %s\n%s", names(), s)
	}
	press(m, "u", "u", "u")
	if names() != "web" {
		t.Errorf("outdated: %s", names())
	}
	press(m, "enter")
	if s := strings.Join(screen(m), "\n"); !strings.Contains(s, "default/web-pod") || !strings.Contains(s, "sha256:web") {
		t.Errorf("details:\n%s", s)
	}
	runCmd(m, m.openImageNodes())
	if s := strings.Join(screen(m), "\n"); !strings.Contains(s, "3 images") || !strings.Contains(s, "unused 1    200Mi") {
		t.Errorf("by node:\n%s", s)
	}
}
