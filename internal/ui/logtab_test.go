package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestSplitTimestamp(t *testing.T) {
	ts, text := splitTimestamp("2026-12-11T10:00:01.123456789Z hello world")
	if ts.IsZero() || text != "hello world" || ts.Nanosecond() != 123456789 {
		t.Errorf("got %v %q", ts, text)
	}
	ts, text = splitTimestamp("no timestamp here")
	if !ts.IsZero() || text != "no timestamp here" {
		t.Errorf("got %v %q", ts, text)
	}
}

func bareLogTab() *logTab {
	return &logTab{selected: map[string]bool{}, streams: map[string]context.CancelFunc{}, known: map[string]bool{},
		ping: func() {}, v: newViewer(), dirty: -1}
}

func TestLogEntriesAreTimeOrdered(t *testing.T) {
	lt := bareLogTab()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	lt.add(logEntry{ts: base.Add(1 * time.Second), pod: "a", text: "a1"})
	lt.add(logEntry{ts: base.Add(3 * time.Second), pod: "a", text: "a3"})
	lt.withView(func(l []string, gen int) { lt.v.wrap = true; lt.v.display(l, 80, gen) })
	// the tail of a second pod arrives later but is older
	lt.add(logEntry{ts: base.Add(2 * time.Second), pod: "b", text: "b2"})
	lt.add(logEntry{ts: base.Add(4 * time.Second), pod: "b", text: "b4"})
	var got []string
	for _, l := range lt.rendered {
		got = append(got, ansi.Strip(l))
	}
	if strings.Join(got, ",") != "a1,b2,a3,b4" {
		t.Errorf("order = %v", got)
	}
	lt.withView(func(l []string, gen int) {
		if w := lt.v.display(l, 80, gen); strings.Join(w, ",") != "a1,b2,a3,b4" {
			t.Errorf("the viewer still shows the lines before the insertion: %v", w)
		}
	})
}

func TestLogPrefixes(t *testing.T) {
	lt := bareLogTab()
	lt.add(logEntry{ts: time.Now(), pod: "web-1", container: "app", text: "hello"})
	if got := ansi.Strip(lt.rendered[0]); got != "hello" {
		t.Errorf("single stream has a prefix: %q", got)
	}
	lt.streams["web-1/app"], lt.streams["web-22/app"] = func() {}, func() {}
	lt.layout()
	if got := ansi.Strip(lt.rendered[0]); got != "web-1  │ hello" {
		t.Errorf("two pods: %q", got)
	}
	if lt.v.indent != ansi.StringWidth("web-22 │ ") {
		t.Errorf("indent = %d", lt.v.indent)
	}
	// one pod, two containers: the container is the prefix
	lt.streams = map[string]context.CancelFunc{"web-1/app": func() {}, "web-1/sidecar": func() {}}
	lt.layout()
	if got := ansi.Strip(lt.rendered[0]); got != "app     │ hello" {
		t.Errorf("two containers: %q", got)
	}
	lt.timestamps = true
	lt.mu.Lock()
	lt.reformat()
	lt.mu.Unlock()
	if got := ansi.Strip(lt.rendered[0]); !strings.Contains(got, "│ 20") {
		t.Errorf("timestamps: %q", got)
	}
}

func TestSetPodsFollowsNewPods(t *testing.T) {
	m := testModel(t)
	r := kube.Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true}
	pod := func(n string) kube.PodInfo {
		return kube.PodInfo{Name: n, Running: true, Containers: []kube.Container{{Name: "app"}}}
	}
	lt := newLogTab(m, "default", &r, "web", []kube.PodInfo{pod("web-a")})
	if !lt.selected["web-a"] || !lt.followAll {
		t.Fatal("all pods are selected by default")
	}
	lt.setPods([]kube.PodInfo{pod("web-a"), pod("web-b")})
	if !lt.selected["web-b"] {
		t.Error("a new pod is followed while all pods are selected")
	}
	lt.followAll = false
	lt.setPods([]kube.PodInfo{pod("web-a"), pod("web-b"), pod("web-c")})
	if lt.selected["web-c"] {
		t.Error("a new pod must not be added to an explicit selection")
	}
	if lt.podExists("web-x") || !lt.podExists("web-c") {
		t.Error("known pods not updated")
	}
	if !strings.Contains(lt.title(), "deployment/web") && !strings.Contains(lt.title(), "/web") {
		t.Errorf("title %q", lt.title())
	}
	lt.close()
}

func TestChecklist(t *testing.T) {
	c := newChecklist("Pods", "all", []string{"a", "b", "c"}, []bool{true, true, true}, true, nil)
	c.toggle(2) // uncheck b
	if c.all || c.checked[1] {
		t.Error("unchecking an item must clear 'all'")
	}
	c.toggle(0) // all on
	if !c.all || !c.checked[0] || !c.checked[1] || !c.checked[2] {
		t.Error("'all' checks everything")
	}
	c.toggle(0) // all off
	if c.all || c.checked[0] {
		t.Error("'all' off unchecks everything")
	}
}

func TestSidebarStartsCompact(t *testing.T) {
	m := testModel(t)
	for _, n := range m.sidebar.visible {
		if n.kind == nodeSection && n.label != "Workloads" && m.sidebar.expanded[n.key] {
			t.Errorf("section %s is expanded at start", n.label)
		}
		if n.kind == nodeGroup && m.sidebar.expanded[n.key] {
			t.Errorf("group %s is expanded at start", n.label)
		}
	}
	if !m.sidebar.expanded["Workloads"] {
		t.Error("Workloads must be expanded")
	}
	if s := m.sidebar.selected(); s == nil || !s.res.Is("", "pods") {
		t.Errorf("cursor on %+v, want Pods", s)
	}
}
