package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

func TestQuantityValue(t *testing.T) {
	for in, want := range map[string]float64{
		"250m": 0.25, "1.20": 1.2, "3": 3, "512Mi": 512 << 20, "1.5Gi": 1.5 * (1 << 30),
		"12Ki/s": 12 << 10, " 42% ████": 42, "91/110": 91, "-": -1,
	} {
		if got := quantityValue(in); got != want {
			t.Errorf("quantityValue(%q) = %v, want %v", in, got, want)
		}
	}
	if !(quantityValue("686m") < quantityValue("2.02")) {
		t.Error("686m must sort below 2.02 cores")
	}
}

func TestBar(t *testing.T) {
	if got := bar(0.5, 10); !strings.HasPrefix(got, " 50% █████") || ansi.StringWidth(got) != 15 {
		t.Errorf("bar(0.5) = %q", got)
	}
	if got := bar(1.7, 4); !strings.HasPrefix(got, "170% ████") {
		t.Errorf("overflow bar = %q", got)
	}
}

func TestRenderChart(t *testing.T) {
	to := time.Now()
	from := to.Add(-10 * time.Minute)
	var pts []metrics.Point
	for i := 0; i <= 10; i++ {
		pts = append(pts, metrics.Point{T: from.Add(time.Duration(i) * time.Minute), V: float64(i) / 10})
	}
	lines := renderChart(metrics.CPU, pts, from, to, 40, 8, "39", true)
	if len(lines) != 8 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 40 {
			t.Errorf("line %d width %d: %q", i, w, ansi.Strip(l))
		}
	}
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "now 1.00") || !strings.Contains(plain, "⣿") {
		t.Errorf("chart:\n%s", plain)
	}
	// the bottom-left of the area (low values) is emptier than the right
	missing := renderChart(metrics.DiskRead, nil, from, to, 40, 8, "39", false)
	if !strings.Contains(ansi.Strip(strings.Join(missing, "")), "needs Prometheus") {
		t.Error("disk charts explain why they are missing")
	}
}

func TestParseOpenCost(t *testing.T) {
	raw := []byte(`{"code":200,"data":[{"web":{"name":"web","totalCost":3.5,"cpuCost":2,"ramCost":1.5,"totalEfficiency":0.4},
	"kube-system":{"name":"kube-system","totalCost":9}}]}`)
	a, err := parseOpenCost(raw)
	if err != nil || len(a) != 2 || a[0].Name != "kube-system" || a[1].CPUCost != 2 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestMetricsTargets(t *testing.T) {
	dep := kube.Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true}
	tg, ok := metricsTarget(dep, "web", "api")
	if !ok || tg.Kind != metrics.TargetPods || tg.PodPattern != metrics.PodPatternFor("Deployment", "api") {
		t.Errorf("deployment target %+v", tg)
	}
	if tg, ok := metricsTarget(nodesResource, "", "n1"); !ok || tg.Node != "n1" {
		t.Error("node target")
	}
	if _, ok := metricsTarget(kube.Resource{Version: "v1", Name: "configmaps", Kind: "ConfigMap"}, "a", "b"); ok {
		t.Error("configmaps have no metrics")
	}
}

func TestDashboardNavigation(t *testing.T) {
	m := testModel(t)
	d := &dashTab{tabID: m.newID(), dashKey: "x", name: "X", cursor: -1}
	m.addTab(d)
	hit := 0
	d.apply(m, dashMsg{sections: []dashSection{
		{title: "A", lines: []dashLine{{text: "plain"}, {text: "one", act: func(*Model) tea.Cmd { hit = 1; return nil }}}},
		{title: "B", lines: []dashLine{{text: "two", act: func(*Model) tea.Cmd { hit = 2; return nil }}}},
	}})
	d.moveCursor(1)
	d.moveCursor(1)
	if d.cursor < 0 || d.flat[d.cursor].text != "  two" {
		t.Fatalf("cursor on %v", d.cursor)
	}
	d.key(m, tea.KeyMsg{Type: tea.KeyEnter})
	if hit != 2 {
		t.Errorf("enter ran action %d", hit)
	}
}

func TestHelmActionsAndFluxWarning(t *testing.T) {
	m := testModel(t)
	row := kube.Row{Name: "web", Namespace: "apps", Labels: map[string]string{"managed": "flux apps/web", "revision": "4"}}
	var labels []string
	for _, a := range actionsFor(m, helmRes, row) {
		labels = append(labels, a.label)
	}
	if strings.Join(labels, ",") != "Summary,Values,Manifest,History,Rollback…,Uninstall" {
		t.Errorf("helm actions: %v", labels)
	}
	if !strings.Contains(fluxWarning(row), "Flux") || fluxWarning(kube.Row{}) != "" {
		t.Error("flux warning")
	}
}
