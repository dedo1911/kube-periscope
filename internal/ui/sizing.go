package ui

import (
	"context"
	"fmt"
	"math"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// Suggestions for the requests and limits of a workload, from the usage that
// Prometheus recorded. The page changes nothing: it can open the editor with
// the values filled in.

const sizingKey = "sizing:"

func (m *Model) openSizing(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	key := sizingKey + r.ID() + ":" + row.Key()
	var d *dashTab
	for i, t := range m.tabs {
		if x, ok := t.(*dashTab); ok && x.dashKey == key {
			m.active, m.focus, d = i, focusMain, x
		}
	}
	if d == nil {
		// no automatic refresh: a week of usage changes slowly, and reading it
		// is work for Prometheus
		d = &dashTab{tabID: m.newID(), dashKey: key, name: "sizing " + row.Name, load: loadSizing(r, row), opts: map[string]string{}, cursor: -1,
			refresher: refresher{kind: "sizing"}}
		m.addTab(d)
	}
	if !m.promChecked {
		d.sections = []dashSection{{title: "Requests and limits", lines: []dashLine{{text: styleDim.Render("looking for Prometheus…")}}}}
		d.flatten()
		return m.discoverProm() // onProm loads the page
	}
	return refetch(m, d)
}

func loadSizing(r kube.Resource, row kube.Row) dashLoader {
	// the reason takes the place of the page, which would say it is loading
	fail := func(err error) ([]dashSection, error) {
		return []dashSection{{title: "Requests and limits", lines: []dashLine{
			{text: styleErr.Render("No suggestions: the workload or its usage could not be read.")},
			{text: styleDim.Render(cleanLine(kube.FirstLine(err.Error()))), wrap: true}}}}, err
	}
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		t, err := env.c.SizingOf(ctx, env.catalog, r, row.Namespace, row.Name)
		if err != nil {
			return fail(err)
		}
		if env.prom == nil {
			return noHistory(t), nil
		}
		usage, failed, err := env.prom.Sizing(ctx, row.Namespace, t.PodPattern, t.NotPods)
		if err != nil {
			return fail(err)
		}
		return sizingSections(r, row, t, usage, failed, env.prom.Name()), nil
	}
}

// noHistory is the page without Prometheus. One sample of now says nothing
// about the busy hours, so nothing is suggested from it.
func noHistory(t *kube.SizingTarget) []dashSection {
	sec := dashSection{title: "Requests and limits", lines: []dashLine{
		{text: styleWarn.Render("No suggestions: no Prometheus was found, and they need the usage of the past days."), wrap: true},
		{text: styleDim.Render("What the containers use at this moment is not enough to choose the values. If there is a Prometheus in the cluster, " +
			"you may not be allowed to list the services or to reach it: set " + metrics.EnvPrometheus + "=namespace/service:port."), wrap: true},
	}}
	now := dashSection{title: "Now"}
	for _, ct := range t.Containers {
		text := resourcesText(ct.Resources, nil)
		if text == "" {
			text = styleDim.Render("no requests and no limits")
		}
		now.lines = append(now.lines, dashLine{text: fmt.Sprintf("%-24s %s", trunc(containerLabel(ct), 24), text)})
	}
	return []dashSection{sec, now}
}

func containerLabel(ct kube.SizingContainer) string {
	if ct.Sidecar {
		return ct.Name + " (sidecar)"
	}
	return ct.Name
}

func sizingSections(r kube.Resource, row kube.Row, t *kube.SizingTarget, usage map[string]kube.ContainerUsage, failed []string, source string) []dashSection {
	var advice []kube.ContainerAdvice
	var secs []dashSection
	changes, noData := 0, 0
	for _, ct := range t.Containers {
		u := usage[ct.Name]
		a := kube.SuggestSizes(ct, u)
		advice = append(advice, a)
		secs = append(secs, containerSizing(a, u))
		for _, v := range a.Values {
			if v.New != nil {
				changes++
			}
		}
		if !u.HasCPU && !u.HasMemory {
			noData++
		}
	}

	head := dashSection{title: "Requests and limits"}
	add := func(s string) { head.lines = append(head.lines, dashLine{text: s, wrap: true}) }
	switch {
	case changes > 0:
		head.lines = append(head.lines, dashLine{text: styleAccent.Render("Edit with these values…") + styleDim.Render("  opens the editor; nothing is applied until you save (:w)"),
			act: func(m *Model) tea.Cmd { return m.editSizes(r, row, advice) }})
		add(plural(changes, "suggestion", "suggestions") + styleDim.Render(" · "+totals(advice, t.Replicas)))
	case noData == len(t.Containers):
		add(styleWarn.Render("No usage found for its pods in the last " + fmtWindow(metrics.SizingWindow) + ": nothing can be suggested."))
	case noData > 0 || len(failed) > 0:
		add(styleWarn.Render("No suggestions from what could be read."))
	default:
		add(styleOK.Render("✓ nothing to change"))
	}
	for _, f := range failed {
		add(styleWarn.Render("! Could not read " + f))
	}
	for _, w := range t.Warnings {
		add(styleWarn.Render("! " + w))
	}
	if kube.LosesGuaranteed(advice) {
		add(styleWarn.Render("! Requests and limits are equal now (QoS class Guaranteed) and would not be any more: its pods would be evicted earlier when a node is short of memory."))
	}
	if t.OneShot > 0 {
		add(styleDim.Render(plural(t.OneShot, "init container that ends is", "init containers that end are") + " not looked at"))
	}
	add(styleDim.Render(fmt.Sprintf("Usage of all its pods, replaced ones too, in the last %s from %s.", fmtWindow(metrics.SizingWindow), source)))
	add(styleDim.Render("p50 is a typical pod, p95 and max the busiest pod at each moment. Applying new values replaces the pods."))
	return append([]dashSection{head}, secs...)
}

func containerSizing(a kube.ContainerAdvice, u kube.ContainerUsage) dashSection {
	sec := dashSection{title: containerLabel(a.Container)}
	add := func(s string) { sec.lines = append(sec.lines, dashLine{text: s, wrap: true}) }
	if !u.HasCPU && !u.HasMemory {
		add(styleWarn.Render("no usage found"))
	} else {
		switch {
		case u.Covered <= 0:
			add(styleWarn.Render("how much history there is, is not known: nothing is lowered"))
		case u.Covered < kube.MinSizingHistory:
			add(styleWarn.Render("only " + coveredText(u.Covered) + " of data, less than a day: nothing is lowered"))
		default:
			add(kv("Data", coveredText(u.Covered)))
		}
		f := metrics.CPU.Format
		if u.HasCPU {
			add(kv("CPU used", fmt.Sprintf("p50 %s · p95 %s · max %s", f(u.CPUP50), f(u.CPUP95), f(u.CPUMax))))
		}
		f = metrics.Memory.Format
		if u.HasMemory {
			add(kv("Memory used", fmt.Sprintf("p95 %s · max %s", f(u.MemP95), f(u.MemMax))))
		}
	}
	switch {
	case u.OOMPods > 0:
		add(kv("OOM killed", styleErr.Render("in "+plural(u.OOMPods, "pod", "pods"))))
	case !u.OOMKnown:
		add(kv("OOM killed", styleDim.Render("not known (it needs kube-state-metrics)")))
	default:
		add(kv("OOM killed", "no"))
	}
	for _, v := range a.Values {
		section := "request"
		if v.Section == "limits" {
			section = "limit"
		}
		name := "CPU"
		if v.Name == corev1.ResourceMemory {
			name = "Memory"
		}
		now := "-"
		if v.Now != nil {
			now = v.Now.String()
		}
		what := styleDim.Render(fmt.Sprintf("  %-10s", "keep"))
		if v.Now == nil {
			what = styleDim.Render(fmt.Sprintf("  %-10s", ""))
		}
		if v.New != nil {
			what = styleAccent.Render(fmt.Sprintf("→ %-10s", v.New.String()))
		}
		add(fmt.Sprintf("%-22s %-8s %s ", name+" "+section, now, what) + styleDim.Render(v.Reason))
	}
	return sec
}

func coveredText(d time.Duration) string {
	if d < 2*time.Hour {
		return plural(int(d.Minutes()), "minute", "minutes")
	}
	if d < 48*time.Hour {
		return plural(int(d.Hours()), "hour", "hours")
	}
	return plural(int(math.Round(d.Hours()/24)), "day", "days")
}

// totals is what the new requests change in all the pods.
func totals(as []kube.ContainerAdvice, replicas int64) string {
	cpu, mem := kube.SizingDelta(as)
	n := float64(replicas)
	part := func(word string, v float64, f func(float64) string) string {
		switch {
		case math.Abs(v) < 1e-6:
			return word + " requests stay"
		case v < 0:
			return fmt.Sprintf("%s requests −%s", word, f(-v))
		}
		return fmt.Sprintf("%s requests +%s", word, f(v))
	}
	if cpu == 0 && mem == 0 {
		return "the requests stay the same"
	}
	if replicas == 0 {
		return part("CPU", cpu, metrics.CPU.Format) + ", " + part("memory", mem, metrics.Memory.Format) + " for each pod (it has none now)"
	}
	return part("CPU", cpu*n, metrics.CPU.Format) + ", " + part("memory", mem*n, metrics.Memory.Format) + " over " + plural(int(replicas), "pod", "pods")
}

// editSizes opens the editor on the live object with the suggested values
// filled in, as an unsaved change: :w then checks, shows the differences and
// asks as for any edit.
func (m *Model) editSizes(r kube.Resource, row kube.Row, as []kube.ContainerAdvice) tea.Cmd {
	e := actionByID(m, r, row, "edit")
	if e == nil {
		return m.setStatus(r.Display()+" cannot be edited", true)
	}
	fill := *e
	fill.run = func(m *Model, r kube.Resource, row kube.Row) tea.Cmd { return m.fillSizes(r, row, as) }
	return m.runAction(fill, r, row) // read-only mode and permissions are checked there
}

func (m *Model) fillSizes(r kube.Resource, row kube.Row, as []kube.ContainerAdvice) tea.Cmd {
	open := m.openEditor(r, row, true) // nil when the object has a tab already
	t, ok := m.activeTab().(*editTab)
	if !ok {
		return open
	}
	switch {
	case open == nil && t.loading: // what it is reading would replace the values
		return m.setStatus("this object is being loaded: try again", true)
	case t.modified() || t.saving:
		return tea.Batch(open, m.setStatus("this object already has unsaved changes: save or discard them first", true))
	}
	// read here instead of with t.load: the object and the values must come
	// in together, from the same read
	t.loading = true
	t.diag = nil
	c, id := m.client, t.tabID
	var cmds []tea.Cmd
	if t.schema == nil {
		cmds = append(cmds, t.loadSchema(m))
	}
	return tea.Batch(append(cmds, func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		text, filled := "", ""
		u, err := c.Get(ctx, r, row.Namespace, row.Name)
		if err == nil {
			text, err = kube.CleanYAML(u, false)
		}
		var ferr error
		if err == nil {
			if ferr = kube.ApplySizes(u, as); ferr == nil {
				filled, ferr = kube.CleanYAML(u, false)
			}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			t := m.editTabByID(id)
			if t == nil {
				return nil
			}
			cmd := m.onEditLoaded(editLoadedMsg{tab: id, text: text, err: err})
			if err != nil {
				return cmd
			}
			if ferr != nil {
				return tea.Batch(cmd, m.setStatus("the suggestions were not filled in: "+ferr.Error(), true))
			}
			t.ed.SetText(filled)
			t.ed.Message = "suggested values filled in, not applied yet: save to review and apply them, undo to drop them"
			return cmd
		}}
	})...)
}
