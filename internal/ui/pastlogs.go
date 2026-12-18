package ui

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/loki"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// Where the logs shown start, and past logs from Loki.

// LokiConfig tells how to read past logs; without it Loki is looked for
// among the cluster's services.
type LokiConfig struct {
	Service string      `json:"service,omitempty"` // namespace/service:port
	Tenant  string      `json:"tenant,omitempty"`  // X-Scope-OrgID
	Labels  loki.Labels `json:"labels,omitempty"`
}

var labelRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func (c LokiConfig) validate() error {
	if c.Service != "" {
		if _, err := kube.ParseServiceRef(c.Service); err != nil {
			return fmt.Errorf("loki: %w", err)
		}
	}
	for _, l := range []string{c.Labels.Namespace, c.Labels.Pod, c.Labels.Container} {
		if l != "" && !labelRe.MatchString(l) {
			return fmt.Errorf("loki: %q is not a label name", l)
		}
	}
	return nil
}

const (
	lokiMaxLines = 20000
	// lokiAll stands for "everything": Loki refuses longer ranges by default.
	lokiAll  = 30 * 24 * time.Hour
	lokiTail = 24 * time.Hour // where the last lines are looked for
)

// logRange is how far back the logs go: some lines, a time, or everything.
type logRange struct {
	since time.Duration // 0: see all
	all   bool
}

func (r logRange) String() string {
	switch {
	case r.all:
		return "everything"
	case r.since > 0:
		return "last " + shortDuration(r.since)
	}
	return fmt.Sprintf("last %d lines", logTail)
}

func shortDuration(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// parseSpan reads "90m", "2h30m" or "3d".
func parseSpan(s string) (time.Duration, error) {
	s = strings.TrimPrefix(strings.TrimSpace(strings.ToLower(s)), "last ")
	if n, err := strconv.Atoi(strings.TrimSuffix(s, "d")); err == nil && strings.HasSuffix(s, "d") && n > 0 && n <= 3650 {
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second {
		return 0, fmt.Errorf("%q is not a time span: write 30m, 2h or 3d", s)
	}
	return d, nil
}

var logRanges = []logRange{{}, {since: 5 * time.Minute}, {since: 15 * time.Minute}, {since: time.Hour}, {since: 6 * time.Hour},
	{since: 24 * time.Hour}, {since: 7 * 24 * time.Hour}, {all: true}}

func (t *logTab) pickRange(m *Model) tea.Cmd {
	var items []string
	byLabel := map[string]logRange{}
	for _, r := range logRanges {
		items = append(items, r.String())
		byLabel[r.String()] = r
	}
	m.overlay = newPicker("Show the logs of (or type a time: 90m, 3d)", items, t.span.String(), true, func(m *Model, v string) tea.Cmd {
		r, ok := byLabel[v]
		if !ok {
			d, err := parseSpan(v)
			if err != nil {
				return m.errStatus(err)
			}
			r = logRange{since: d}
		}
		t.span = r
		t.start()
		return nil
	})
	return nil
}

// togglePast switches between the logs of the cluster and those in Loki.
func (t *logTab) togglePast(m *Model) tea.Cmd {
	switch {
	case m.loki == nil:
		return m.setStatus("no Loki found in the cluster (loki.service in the configuration chooses one)", true)
	case t.gone:
		return m.setStatus("the pod may not exist any more: its logs are only in Loki", false)
	}
	t.past, t.loki = !t.past, m.loki
	t.start()
	return nil
}

// loadPast reads the logs from Loki instead of streaming them.
func (t *logTab) loadPast(ctx context.Context, span logRange, container string) {
	note := func(text string, isErr bool) {
		t.add(logEntry{ts: time.Now(), text: text, note: true, err: isErr})
		t.ping()
	}
	defer func() {
		t.mu.Lock()
		if ctx.Err() == nil {
			t.pastLoading = false
		}
		t.mu.Unlock()
		t.ping()
	}()
	q := loki.Query{Namespace: t.ns, PodPattern: t.podPattern, Container: container, To: time.Now(), Limit: lokiMaxLines}
	switch {
	case span.all:
		q.From = q.To.Add(-lokiAll)
	case span.since > 0:
		q.From = q.To.Add(-span.since)
	default:
		q.From, q.Limit = q.To.Add(-lokiTail), logTail
	}
	qctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	lines, more, err := t.loki.Lines(qctx, q)
	if ctx.Err() != nil {
		return // restarted with other options
	}
	if err != nil {
		note(err.Error(), true)
		return
	}
	t.mu.Lock()
	for _, l := range lines {
		key := l.Pod + "/" + l.Container
		if _, ok := t.streams[key]; !ok {
			t.streams[key] = func() {}
			t.ended++
		}
		t.entries = append(t.entries, logEntry{ts: l.Time, pod: l.Pod, container: l.Container, text: strings.ReplaceAll(cleanLine(l.Text), "\t", "    ")})
	}
	if more {
		first := logEntry{text: fmt.Sprintf("older lines left out: these are the last %d", len(lines)), note: true}
		if len(lines) > 0 {
			first.ts = lines[0].Time
		}
		t.entries = append([]logEntry{first}, t.entries...)
	}
	t.prefix = false
	t.podW, t.ctrW = -1, -1 // the columns are computed again
	t.mu.Unlock()
	t.layout()
}

// openPastLogs opens the logs in Loki of a pod, a workload or, after asking
// which, of any pod a namespace had.
func (m *Model) openPastLogs(r kube.Resource, row kube.Row) tea.Cmd {
	if m.loki == nil {
		return m.setStatus("no Loki found in the cluster", true)
	}
	if !r.Is("", "namespaces") {
		owner := &r
		if r.Is("", "pods") {
			owner = nil
		}
		return m.addPastLogs(row.Namespace, owner, row.Name, metrics.PodPatternFor(r.Kind, row.Name), false)
	}
	l, c, ns := m.loki, m.client, row.Name
	return tea.Batch(m.setStatus("asking Loki for the pods of "+ns+"…", false), func() tea.Msg {
		ctx, cancel := contextTimeout(60 * time.Second)
		defer cancel()
		now := time.Now()
		pods, err := l.Pods(ctx, ns, now.Add(-7*24*time.Hour), now)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if len(pods) == 0 {
			return statusMsg{"Loki has no logs of " + ns + " in the last 7 days", true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.overlay = newPicker("Pods of "+ns+" with logs in the last 7 days", pods, "", true, func(m *Model, pod string) tea.Cmd {
				return m.addPastLogs(ns, nil, pod, metrics.PodPatternFor("Pod", pod), true)
			})
			return nil
		}}
	})
}

func (m *Model) addPastLogs(ns string, owner *kube.Resource, name, pattern string, gone bool) tea.Cmd {
	t := &logTab{
		tabID: m.newID(), ns: ns, owner: owner, name: name, selected: map[string]bool{}, followAll: true,
		client: m.client, ping: m.ping, v: newViewer(), dirty: -1,
		past: true, gone: gone, loki: m.loki, podPattern: pattern, span: logRange{since: 24 * time.Hour},
	}
	p := m.state.Logs
	t.v.wrap, t.timestamps, t.json = !p.NoWrap, p.Timestamps, p.JSON
	if gone {
		t.span = logRange{since: 7 * 24 * time.Hour}
	}
	m.addTab(t)
	t.start()
	if t.gone {
		return nil
	}
	// The pods it has now, for when the tab goes back to the live logs.
	r := podsResource
	if owner != nil {
		r = *owner
		t.watchPods(m)
	}
	c, id := m.client, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		pods, err := c.PodInfos(ctx, r, ns, name)
		return logPodsMsg{tab: id, pods: pods, err: err}
	}
}
