package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

type (
	promMsg struct {
		client *kube.Client
		prom   *metrics.Prometheus
	}
	metricsMsg struct {
		tab  int
		gen  int
		res  metrics.Result
		pods []metrics.PodRef
		err  error
	}
	metricsTickMsg struct{ tab int }
)

var chartColors = map[metrics.Metric]lipgloss.Color{
	metrics.CPU: "39", metrics.Memory: "141", metrics.NetIn: "78", metrics.NetOut: "114",
	metrics.DiskRead: "214", metrics.DiskWrite: "209",
}

var windows = []time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 7 * 24 * time.Hour}

// metricsTab charts the resource usage of a pod, a workload or a node.
type metricsTab struct {
	tabID  int
	label  string
	owner  kube.Resource // the pod, workload or node resource
	ns     string
	name   string
	target metrics.Target
	window time.Duration

	src      metrics.Source
	res      metrics.Result
	err      error
	fetching bool
	gen      int // bumped when the window changes: stale results are dropped

	buttons  []button
	btnSpans [][2]int
}

func metricsTarget(r kube.Resource, ns, name string) (metrics.Target, bool) {
	switch {
	case r.Is("", "nodes"):
		return metrics.Target{Kind: metrics.TargetNode, Node: name}, true
	case r.Is("", "pods") || workloadsWithPods[r.ID()] && !r.Is("", "services"):
		return metrics.Target{Kind: metrics.TargetPods, Namespace: ns, PodPattern: metrics.PodPatternFor(r.Kind, name)}, true
	}
	return metrics.Target{}, false
}

func hasMetrics(r kube.Resource) bool {
	_, ok := metricsTarget(r, "", "x")
	return ok
}

func (m *Model) openMetrics(r kube.Resource, row kube.Row) tea.Cmd {
	t, ok := metricsTarget(r, row.Namespace, row.Name)
	if !ok || m.client == nil {
		return nil
	}
	for i, tb := range m.tabs {
		if mt, ok := tb.(*metricsTab); ok && mt.owner.ID() == r.ID() && mt.ns == row.Namespace && mt.name == row.Name {
			m.active = i
			m.focus = focusMain
			return nil
		}
	}
	mt := &metricsTab{tabID: m.newID(), owner: r, ns: row.Namespace, name: row.Name, target: t, window: time.Hour,
		label: shortKind(r) + "/" + row.Name}
	m.addTab(mt)
	return mt.resolve(m)
}

// resolve picks the source: Prometheus when the cluster has one (looked up
// once per connection), the kubelet otherwise.
func (t *metricsTab) resolve(m *Model) tea.Cmd {
	if m.promChecked {
		t.useSource(m)
		return t.fetch(m)
	}
	t.fetching = true
	return m.discoverProm()
}

// discoverProm looks for Prometheus once per connection; promMsg then
// starts the metrics and top tabs waiting for it.
func (m *Model) discoverProm() tea.Cmd {
	if m.promChecked || m.promPending || m.client == nil {
		return nil
	}
	m.promPending = true
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		return promMsg{client: c, prom: metrics.DiscoverPrometheus(ctx, c)}
	}
}

func (m *Model) onProm(msg promMsg) tea.Cmd {
	if msg.client != m.client {
		return nil
	}
	m.prom, m.promChecked, m.promPending = msg.prom, true, false
	var cmds []tea.Cmd
	for _, tb := range m.tabs {
		if mt, ok := tb.(*metricsTab); ok && mt.src == nil {
			mt.useSource(m)
			cmds = append(cmds, mt.fetch(m))
		}
		if tt, ok := tb.(*topTab); ok {
			cmds = append(cmds, tt.fetch(m))
		}
	}
	return tea.Batch(cmds...)
}

func (t *metricsTab) useSource(m *Model) {
	if m.prom != nil {
		t.src = m.prom
	} else {
		t.src = metrics.NewKubelet(m.client, time.Hour)
	}
}

func (t *metricsTab) interval() time.Duration {
	if t.src != nil && t.src.Live() {
		return 10 * time.Second
	}
	return max(metrics.Step(t.window), 15*time.Second)
}

func (t *metricsTab) fetch(m *Model) tea.Cmd {
	if t.src == nil || m.client == nil {
		return nil
	}
	t.fetching = true
	c, src, target, window, id, gen := m.client, t.src, t.target, t.window, t.tabID, t.gen
	owner, ns, name := t.owner, t.ns, t.name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		var pods []metrics.PodRef
		if target.Kind == metrics.TargetPods && src.Live() {
			// the kubelet sampler needs to know where the pods run
			infos, err := c.PodInfos(ctx, owner, ns, name)
			if err != nil {
				return metricsMsg{tab: id, err: err}
			}
			for _, p := range infos {
				pods = append(pods, metrics.PodRef{Name: p.Name, Node: p.Node})
			}
			target.Pods = pods
		}
		res, err := src.Fetch(ctx, target, window)
		return metricsMsg{tab: id, gen: gen, res: res, pods: pods, err: err}
	}
}

func (t *metricsTab) apply(m *Model, msg metricsMsg) tea.Cmd {
	if msg.gen != t.gen {
		return nil // the time range changed meanwhile: a newer fetch is running
	}
	t.fetching = false
	t.err = msg.err
	if msg.res.Series != nil {
		t.res = msg.res
	}
	id := t.tabID
	return tea.Tick(t.interval(), func(time.Time) tea.Msg { return metricsTickMsg{tab: id} })
}

func (t *metricsTab) setWindow(m *Model, d time.Duration) tea.Cmd {
	if t.src != nil && t.src.Live() {
		return m.setStatus("history needs Prometheus: the kubelet only gives live samples", false)
	}
	if d == t.window {
		return nil
	}
	t.window = d
	t.gen++
	return t.fetch(m)
}

func (t *metricsTab) id() int       { return t.tabID }
func (t *metricsTab) title() string { return "metrics " + t.label }
func (t *metricsTab) close()        {}

func (t *metricsTab) boxTitle(m *Model) string {
	s := "Metrics · " + strings.ToLower(t.owner.Kind) + "/" + t.name
	if t.ns != "" {
		s += " · " + t.ns
	}
	return s
}

func fmtWindow(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", int(d.Minutes()))
}

func (t *metricsTab) moveWindow(m *Model, delta int) tea.Cmd {
	i := 0
	for j, w := range windows {
		if w == t.window {
			i = j
		}
	}
	i = min(max(i+delta, 0), len(windows)-1)
	return t.setWindow(m, windows[i])
}

func (t *metricsTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "+", "=", "right":
		return true, t.moveWindow(m, 1)
	case "-", "left":
		return true, t.moveWindow(m, -1)
	case "r", "ctrl+r":
		return true, t.fetch(m)
	case "l":
		if !t.owner.Is("", "nodes") {
			return true, m.openLogs(t.owner, kube.Row{Name: t.name, Namespace: t.ns})
		}
	case "a", "m":
		return true, m.openActionMenuFor(t.owner, kube.Row{Name: t.name, Namespace: t.ns}, -1, -1)
	}
	return false, nil
}

func (t *metricsTab) hints(m *Model) []string {
	h := []string{}
	if t.src == nil || !t.src.Live() {
		h = append(h, keyHint("- +", "time range"))
	}
	h = append(h, keyHint("r", "refresh"))
	if !t.owner.Is("", "nodes") {
		h = append(h, keyHint("l", "logs"))
	}
	return append(h, keyHint("a", "actions"))
}

func (t *metricsTab) lines(m *Model, w, h int, focused bool) []string {
	t.buttons = nil
	live := t.src != nil && t.src.Live()
	if !live {
		for _, d := range windows {
			d := d
			t.buttons = append(t.buttons, button{label: fmtWindow(d), on: d == t.window, act: func(m *Model) tea.Cmd { return t.setWindow(m, d) }})
		}
	}
	t.buttons = append(t.buttons, button{label: "↻ refresh", act: func(m *Model) tea.Cmd { return t.fetch(m) }})
	bar, spans := renderButtons(t.buttons, 0)
	t.btnSpans = spans
	switch {
	case t.src == nil:
		bar += "  " + styleDim.Render("looking for Prometheus…")
	case t.err != nil:
		bar += "  " + styleErr.Render("⚠ "+firstLine(t.err.Error()))
	default:
		bar += "  " + styleDim.Render("source: "+t.src.Name())
		if t.fetching {
			bar += styleDim.Render(" · loading…")
		}
	}
	out := []string{fit(bar, w)}
	if t.res.Series == nil {
		return out
	}
	from, to := t.res.From, t.res.To
	if live {
		// show what was sampled so far, at least 5 minutes
		if pts := t.res.Series[metrics.CPU]; len(pts) > 0 {
			from = pts[0].T
		}
		if to.Sub(from) < 5*time.Minute {
			from = to.Add(-5 * time.Minute)
		}
	}
	colW := (w - 2) / 2
	rows := 3
	chartH := max((h-1)/rows, 4)
	for r := 0; r < rows; r++ {
		left := t.chart(metrics.All[r*2], from, to, colW, chartH)
		right := t.chart(metrics.All[r*2+1], from, to, w-2-colW, chartH)
		for i := 0; i < chartH; i++ {
			out = append(out, fit(left[i], colW)+"  "+fit(right[i], w-2-colW))
		}
	}
	return out
}

func (t *metricsTab) chart(mt metrics.Metric, from, to time.Time, w, h int) []string {
	pts, ok := t.res.Series[mt]
	return renderChart(mt, pts, from, to, w, h, chartColors[mt], ok)
}

func (t *metricsTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if e.Action != tea.MouseActionPress {
		return nil
	}
	switch e.Button {
	case tea.MouseButtonWheelUp:
		return t.moveWindow(m, 1)
	case tea.MouseButtonWheelDown:
		return t.moveWindow(m, -1)
	case tea.MouseButtonRight:
		return m.openActionMenuFor(t.owner, kube.Row{Name: t.name, Namespace: t.ns}, e.X, e.Y)
	}
	if y == 0 {
		if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
			return t.buttons[i].act(m)
		}
	}
	return nil
}
