package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// scrapeCluster is an API server with one pod, which exposes what body
// returns on port 8080.
func scrapeCluster(t *testing.T, m *Model, port corev1.ContainerPort, body func(path string) (string, int)) {
	t.Helper()
	pod := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Ports: []corev1.ContainerPort{port}}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/default/pods/http:web-1:8080/proxy"); ok {
			s, code := body(path)
			w.WriteHeader(code)
			fmt.Fprint(w, s)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/default/pods/web-1":
			_ = json.NewEncoder(w).Encode(pod)
		case "/api/v1/namespaces/default/services":
			fmt.Fprint(w, `{"kind":"ServiceList","apiVersion":"v1","items":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL, QPS: -1} // no limit: runCmd does not wait
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	m.client = &kube.Client{Context: "fake", Core: cs, Dyn: dyn, Perms: &kube.Permissions{}}
	m.state.Refresh[scrapeKey] = 0
}

// line is the first line of the screen that has every text.
func line(m *Model, texts ...string) string {
	for _, l := range screen(m) {
		ok := true
		for _, s := range texts {
			ok = ok && strings.Contains(l, s)
		}
		if ok {
			return l
		}
	}
	return ""
}

func TestScrapeTab(t *testing.T) {
	m := testModel(t)
	m.Update(tea.WindowSizeMsg{Width: 180, Height: 30})
	n := 100
	scrapeCluster(t, m, corev1.ContainerPort{Name: "metrics", ContainerPort: 8080}, func(string) (string, int) {
		n += 20
		return fmt.Sprintf(`# HELP http_requests_total Requests served.
# TYPE http_requests_total counter
http_requests_total{code="200",path="/"} %d
http_requests_total{code="500",path="/"} 3
# TYPE process_resident_memory_bytes gauge
process_resident_memory_bytes 2097152
# TYPE latency_seconds histogram
latency_seconds_bucket{le="0.1"} 50
latency_seconds_bucket{le="+Inf"} 100
latency_seconds_sum 20
latency_seconds_count 100
`, n), 200
	})
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "p")
	st, ok := m.activeTab().(*scrapeTab)
	if !ok || st.err != nil {
		t.Fatalf("tab %T, status %q", m.activeTab(), m.status)
	}
	if l := line(m, "http_requests_total"); !strings.Contains(l, "123") || !strings.Contains(l, "Requests served.") {
		t.Errorf("sum of the counter: %q\n%s", l, strings.Join(screen(m), "\n"))
	}
	if line(m, "process_resident_memory_bytes", "2.0Mi") == "" || line(m, "latency_seconds", "100 obs · avg 200ms") == "" || line(m, "web-1 :8080/metrics") == "" {
		t.Errorf("screen:\n%s", strings.Join(screen(m), "\n"))
	}

	// a second scrape gives the rates
	st.last.At = st.last.At.Add(-10 * time.Second)
	press(m, "r")
	if st.prev == nil || line(m, "http_requests_total", "/s") == "" {
		t.Errorf("no rate:\n%s", strings.Join(screen(m), "\n"))
	}

	// the filter looks into the labels, and the values follow it
	press(m, "/", "code=500", "enter")
	if l := line(m, "http_requests_total"); l == "" || strings.Contains(l, "143") || line(m, "latency_seconds") != "" || st.matching != 1 {
		t.Errorf("filtered %q, %d series", l, st.matching)
	}
	press(m, "enter")
	if st.fam != "http_requests_total" || len(st.rows) != 1 || line(m, "CODE", "PATH", "VALUE", "RATE") == "" {
		t.Errorf("series:\n%s", strings.Join(screen(m), "\n"))
	}
	if r := st.selected(); r == nil || r.Name != `http_requests_total{code="500",path="/"}` {
		t.Errorf("selected %+v", r)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if st.fam != "" || st.filter.Value() != "code=500" {
		t.Errorf("back: %q, filter %q", st.fam, st.filter.Value())
	}
	st.filter.SetValue("l:code=200")
	st.refresh()
	if st.matching != 1 {
		t.Errorf("label selector: %d series", st.matching)
	}

	// by number, not by text; quantiles of a histogram
	st.filter.SetValue("")
	st.sortCol, st.desc = "Value", true
	st.refresh()
	if r := st.table.Rows[st.rows[0]]; r.Name != "process_resident_memory_bytes" {
		t.Errorf("largest value: %s", r.Name)
	}
	st.openSeries(m, "latency_seconds")
	if line(m, "P50", "P95", "AVERAGE") == "" || line(m, "100ms", "200ms") == "" {
		t.Errorf("histogram:\n%s", strings.Join(screen(m), "\n"))
	}
	for i, l := range screen(m) {
		if len([]rune(l)) != 180 {
			t.Errorf("line %d is %d wide", i, len([]rune(l)))
		}
	}
}

func TestScrapeTabTypedAddress(t *testing.T) {
	m := testModel(t)
	scrapeCluster(t, m, corev1.ContainerPort{ContainerPort: 8080}, func(path string) (string, int) {
		if path != "/stats" {
			return "no", 404
		}
		return "up 1\n", 200
	})
	press(m) // nothing yet
	runCmd(m, m.openScrape(podsRes, kube.Row{Name: "web-1", Namespace: "default"}))
	st := m.activeTab().(*scrapeTab)
	p, ok := m.overlay.(*prompt)
	if !ok || p.input.Value() != "8080/metrics" {
		t.Fatalf("overlay %T", m.overlay)
	}
	press(m, "enter")
	if st.err == nil || !strings.Contains(st.err.Error(), "nothing at /metrics") {
		t.Errorf("404: %v", st.err)
	}
	runCmd(m, st.useAddress(m, "8080/stats"))
	if st.err != nil || line(m, "up", "untyped") == "" {
		t.Errorf("%v\n%s", st.err, strings.Join(screen(m), "\n"))
	}
	press(m, "r") // looks for the endpoints again: the typed one stays
	if st.ep == nil || st.ep.Path != "/stats" || st.err != nil {
		t.Errorf("after a refresh: %+v %v", st.ep, st.err)
	}
}

func TestScrapeChooseEndpoint(t *testing.T) {
	e := func(pod string, port int32) kube.MetricsEndpoint {
		return kube.MetricsEndpoint{Namespace: "x", Pod: pod, Port: port, Path: "/metrics"}
	}
	eps := []kube.MetricsEndpoint{e("a", 1), e("a", 2), e("b", 2)}
	gone, same := e("old", 2), e("b", 2)
	if got := chooseEndpoint(eps, &gone); got.Pod != "a" || got.Port != 2 {
		t.Errorf("replacement %+v", got)
	}
	if got := chooseEndpoint(eps, &same); got.Pod != "b" {
		t.Errorf("same %+v", got)
	}
	if chooseEndpoint(nil, &same) != nil || chooseEndpoint(eps, nil).Port != 1 {
		t.Error("none, first")
	}
}

func TestScrapeValues(t *testing.T) {
	for _, x := range []struct {
		name string
		v    float64
		want string
	}{
		{"a_total", 12, "12"}, {"a", 0.123456789, "0.12346"}, {"x_bytes", 1536, "1.5Ki"}, {"x_bytes_total", 10, "10B"},
		{"d_seconds", 0.0025, "2.5ms"}, {"d_seconds", 0, "0s"}, {"d_seconds_total", 3700, "1h1m40s"},
		{"process_start_time_seconds", 1.7e9, time.Unix(1.7e9, 0).Format("2006-01-02 15:04:05")},
	} {
		if got := valueText(x.name, x.v); got != x.want {
			t.Errorf("%s %v = %q, want %q", x.name, x.v, got, x.want)
		}
	}
}

func TestScrapeCharts(t *testing.T) {
	m := testModel(t)
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 40})
	n, down := 0, false
	scrapeCluster(t, m, corev1.ContainerPort{Name: "metrics", ContainerPort: 8080}, func(string) (string, int) {
		if down {
			return "down", 500
		}
		n++
		var b strings.Builder
		b.WriteString("# TYPE req counter\n# TYPE temp gauge\n# TYPE lat_seconds summary\n")
		for i := range 10 {
			fmt.Fprintf(&b, "req{app=\"x\",code=\"%d\"} %d\n", 200+i, n*(i+1)*10)
		}
		fmt.Fprintf(&b, "temp %d\nlat_seconds_sum %d\nlat_seconds_count %d\n", -n*n, n*2, n*4)
		return b.String(), 200
	})
	runCmd(m, m.openScrape(podsRes, kube.Row{Name: "web-1", Namespace: "default"}))
	st := m.activeTab().(*scrapeTab)
	now := time.Now()
	st.clock = func() time.Time { return now }
	again := func() { // as if 10 seconds had passed
		now = now.Add(10 * time.Second)
		press(m, "r")
	}
	for range 4 {
		again()
	}
	if st.hist.Len() != 5 || line(m, "TREND") == "" || line(m, "temp", "█") == "" {
		t.Fatalf("%d reads\n%s", st.hist.Len(), strings.Join(screen(m), "\n"))
	}

	// a metric: its largest series, told by the label that differs
	st.selKey = "req"
	st.refresh()
	press(m, "t")
	if len(st.graph) != 8 || st.graphMore != 2 || st.graph[0].label != "code=209" {
		t.Fatalf("chart of %+v, %d more", st.graph, st.graphMore)
	}
	if line(m, "Rate per second") == "" || line(m, "code=209", "now 10/s") == "" || line(m, "the 8 largest of 10 series", "5 reads since") == "" {
		t.Errorf("screen:\n%s", strings.Join(screen(m), "\n"))
	}
	for i, l := range screen(m) {
		if w := len([]rune(l)); w != 160 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
	press(m, "/") // the keys of the list do not act behind the chart
	if st.filtering {
		t.Error("the hidden list is being filtered")
	}

	// a failed read is a gap, and the chart stays
	down = true
	again()
	if st.hist.Len() != 6 || st.graph == nil || line(m, "HTTP 500") == "" {
		t.Errorf("after a failure: %d reads, %v", st.hist.Len(), st.err)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if st.graph != nil || st.fam != "" {
		t.Error("esc goes back to the metrics")
	}

	// from the series of a metric
	st.openSeries(m, "lat_seconds")
	press(m, "enter")
	if line(m, "Observations per second") == "" || line(m, "Average observation") == "" || line(m, "now 500ms") == "" {
		t.Errorf("summary:\n%s", strings.Join(screen(m), "\n"))
	}

	// another endpoint starts from nothing
	down = false
	runCmd(m, st.useAddress(m, "8080/other"))
	if st.graph != nil || st.hist.Len() != 1 {
		t.Errorf("another endpoint: %d reads", st.hist.Len())
	}
}

func TestRenderLines(t *testing.T) {
	at := time.Unix(1000, 0)
	pts := func(vs ...float64) []metrics.Point {
		var out []metrics.Point
		for i, v := range vs {
			out = append(out, metrics.Point{T: at.Add(time.Duration(i) * time.Minute), V: v})
		}
		return out
	}
	nan := math.NaN()
	for name, ls := range map[string][]chartLine{
		"negative": {{pts: pts(-3, 2, -1)}}, "gaps": {{pts: pts(nan, 1, nan, nan, 4)}, {label: "b", pts: pts(1, 1)}}, "flat": {{pts: pts(7, 7)}},
		"nothing": {{}}, "one": {{pts: pts(1)}}, "infinite": {{pts: pts(1, math.Inf(1))}},
	} {
		for _, zero := range []bool{true, false} {
			for _, h := range []int{3, 12} {
				out := renderLines("x", ls, at, at.Add(4*time.Minute), 80, h, zero, numberText)
				if len(out) > h {
					t.Errorf("%s: %d lines in %d", name, len(out), h)
				}
				for _, l := range out {
					if w := ansi.StringWidth(l); w > 80 {
						t.Errorf("%s: %d cells: %q", name, w, l)
					}
				}
			}
		}
	}
	for want, got := range map[string]string{
		"▁█":   sparkline(pts(100, 101), 16, false),
		"██":   sparkline(pts(5, 5), 16, true),
		"▁▁":   sparkline(pts(5, 5), 16, false),
		"▁ █":  sparkline(pts(0, nan, 9), 16, true),
		"":     sparkline(pts(nan), 16, true),
		"▁▃▆█": sparkline(pts(0, 0, 1, 1, 2, 2, 3, 3), 4, false),
	} {
		if got != want {
			t.Errorf("sparkline %q, want %q", got, want)
		}
	}
}
