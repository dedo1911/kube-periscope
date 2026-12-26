package ui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/registry"
	"github.com/dedo1911/kube-periscope/internal/trivy"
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

// An image with several tags is compared by the one its pods use.
func TestVersionsOfTheTagInUse(t *testing.T) {
	m := testModel(t)
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{Images: []corev1.ContainerImage{
		{Names: []string{"docker.io/library/web@sha256:web", "docker.io/library/web:1", "docker.io/library/web:1.27.3"}, SizeBytes: 1}}}}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "p"}, Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app", Image: "web:1.27.3"}}}}
	fakeCluster(t, m, node, pod)
	runCmd(m, m.openView(imagesView))
	asked := ""
	m.activeTab().(*imagesTab).check = func(_ context.Context, image string, _ []string) registry.Status {
		asked += image
		return registry.Status{}
	}
	press(m, "v")
	if asked != "docker.io/library/web:1.27.3" {
		t.Errorf("asked for %q", asked)
	}
}

func TestE2EScan(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m)
	scans := 0
	fail := false
	scan := func(_ context.Context, image, platform string) (*trivy.Report, error) {
		scans++
		if fail {
			return nil, errors.New("trivy: no access")
		}
		if image != "docker.io/library/web@sha256:web" || platform != "linux/arm64" {
			t.Errorf("scanned %s for %s", image, platform)
		}
		return &trivy.Report{OS: "alpine 3.9", EndOfLife: true, Vulnerabilities: []trivy.Vulnerability{
			{ID: "CVE-1", Package: "openssl", Installed: "1.0", Fixed: "1.1", Severity: "CRITICAL", Title: "bad\x1b[2J thing", Description: "long\x1b]0;x\a text"},
			{ID: "CVE-2", Package: "zlib", Installed: "2.0", Status: "will_not_fix", Severity: "LOW"}}}, nil
	}
	open := func() { runCmd(m, m.openScan("web:1", "docker.io/library/web@sha256:web", "linux/arm64", scan)) }
	open()
	s := strings.Join(screen(m), "\n")
	for _, w := range []string{"1 critical · 1 low", "1 of 2", "no longer supported", "CRITICAL · 1", "→ 1.1", "will not fix"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in\n%s", w, s)
		}
	}
	d := m.activeTab().(*dashTab)
	for _, l := range d.flat {
		if strings.Contains(ansi.Strip(l.text), "\x1b") || strings.Contains(l.text, "\x1b[2J") {
			t.Errorf("an escape sequence of the image reaches the terminal: %q", l.text)
		}
	}
	runCmd(m, toggleFixable(m, d))
	if s := strings.Join(screen(m), "\n"); strings.Contains(s, "CVE-2") || !strings.Contains(s, "CVE-1") {
		t.Errorf("only with a fix:\n%s", s)
	}
	open()
	if scans != 1 {
		t.Errorf("%d scans, want 1", scans)
	}
	press(m, "down", "enter")
	if s := strings.Join(screen(m), "\n"); !strings.Contains(s, "fixed in") || !strings.Contains(s, "long text") {
		t.Errorf("details:\n%s", s)
	}
	if tt, ok := m.activeTab().(*textTab); !ok || strings.Contains(vulnText(trivy.Vulnerability{Title: "a\x1b[2J"}), "\x1b") {
		t.Errorf("escape sequences in the details of %T", tt)
	}
	if s := versionText(registry.Status{Latest: "2-\x1b[2J", Level: "major"}, true); strings.Contains(s, "\x1b") {
		t.Errorf("escape sequences in a tag: %q", s)
	}
	open()
	fail = true
	press(m, "r")
	if scans != 2 || d.err == nil || !contains(screen(m), "no access") {
		t.Errorf("a refresh scans again: %d, %v", scans, d.err)
	}
}
