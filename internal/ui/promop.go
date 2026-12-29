package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// Prometheus Operator: the Prometheus/Alertmanager objects, scrape targets
// per ServiceMonitor/PodMonitor/ScrapeConfig and rule evaluation health.

const promOpGroup = "monitoring.coreos.com"

type promTarget struct {
	ScrapePool string            `json:"scrapePool"`
	ScrapeURL  string            `json:"scrapeUrl"`
	Health     string            `json:"health"`
	LastError  string            `json:"lastError"`
	Labels     map[string]string `json:"labels"`
}

type promRuleGroup struct {
	Name  string `json:"name"`
	File  string `json:"file"`
	Rules []struct {
		Name      string `json:"name"`
		Type      string `json:"type"`
		Health    string `json:"health"`
		State     string `json:"state"`
		LastError string `json:"lastError"`
	} `json:"rules"`
}

func promAPI[T any](ctx context.Context, p *metrics.Prometheus, path string, params map[string]string) (T, error) {
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   T      `json:"data"`
	}
	raw, err := p.Get(ctx, path, params)
	if err != nil {
		return out.Data, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out.Data, fmt.Errorf("prometheus %s: %w", path, err)
	}
	if out.Status != "success" {
		return out.Data, fmt.Errorf("prometheus %s: %s", path, out.Error)
	}
	return out.Data, nil
}

// poolOwner maps a scrape pool to the monitor that generated it:
// "serviceMonitor/ns/name/0" → ("ServiceMonitor", "ns", "name").
func poolOwner(pool string) (kind, ns, name string, ok bool) {
	parts := strings.Split(pool, "/")
	if len(parts) < 3 {
		return "", "", "", false
	}
	switch parts[0] {
	case "serviceMonitor":
		kind = "ServiceMonitor"
	case "podMonitor":
		kind = "PodMonitor"
	case "scrapeConfig":
		kind = "ScrapeConfig"
	case "probe":
		kind = "Probe"
	default:
		return "", "", "", false
	}
	return kind, parts[1], parts[2], true
}

func loadPromOperator(ctx context.Context, env dashEnv) ([]dashSection, error) {
	var secs []dashSection
	servers := dashSection{title: "Servers"}
	for _, kind := range []string{"Prometheus", "PrometheusAgent", "Alertmanager", "ThanosRuler"} {
		r, ok := findKind(env.catalog, promOpGroup, kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, "")
		if err != nil {
			continue
		}
		for _, it := range items {
			bad := badConds(condsAt(it.Object, "status", "conditions"))
			avail := ""
			if v, ok := it.Object["status"].(map[string]any); ok && v["replicas"] != nil {
				avail = fmt.Sprintf("%v/%v", v["availableReplicas"], v["replicas"])
			}
			servers.lines = append(servers.lines, dashLine{
				text: fmt.Sprintf("%s %-14s %-45s %-8s %s", okBad(len(bad) == 0, map[bool]string{true: "✓", false: "✗"}[len(bad) == 0]),
					kind, trunc(nsName(it), 45), avail, styleErr.Render(trunc(strings.Join(bad, " · "), 80))),
				act: openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	secs = append(secs, servers)

	prom := env.prom
	if prom == nil { // opened before Prometheus discovery finished
		prom = metrics.DiscoverPrometheus(ctx, env.c)
	}
	if prom == nil {
		return append(secs, dashSection{title: "Targets", lines: []dashLine{{text: styleWarn.Render(
			"Prometheus not reachable: set KSCOPE_PROMETHEUS=namespace/service:port")}}}), nil
	}

	// Targets, grouped by the monitor that generated them.
	tg, err := promAPI[struct {
		Active []promTarget `json:"activeTargets"`
	}](ctx, prom, "/api/v1/targets", map[string]string{"state": "active"})
	if err != nil {
		return append(secs, dashSection{title: "Targets", lines: []dashLine{{text: styleErr.Render(trunc(err.Error(), 160))}}}), nil
	}
	type agg struct{ up, total int }
	byMon := map[string]*agg{}
	down := dashSection{title: "Targets down"}
	up := 0
	for _, t := range tg.Active {
		kind, ns, name, ok := poolOwner(t.ScrapePool)
		key := t.ScrapePool
		if ok {
			key = kind + "\x00" + ns + "\x00" + name
		}
		if env.ns != "" && ok && ns != env.ns {
			continue
		}
		a := byMon[key]
		if a == nil {
			a = &agg{}
			byMon[key] = a
		}
		a.total++
		if t.Health == "up" {
			a.up++
			up++
			continue
		}
		where := t.Labels["namespace"]
		if p := t.Labels["pod"]; p != "" {
			where += "/" + p
		} else if s := t.Labels["service"]; s != "" {
			where += "/" + s
		}
		down.lines = append(down.lines, dashLine{text: fmt.Sprintf("%s %-45s %-40s %s", styleErr.Render("✗"), trunc(t.ScrapePool, 45),
			trunc(strings.TrimPrefix(where, "/"), 40), styleErr.Render(trunc(t.LastError, 90)))})
	}
	total := 0
	for _, a := range byMon {
		total += a.total
	}

	// Monitors: targets per monitor, and the ones with none.
	monitors := dashSection{title: "Monitors · up/total targets"}
	empty := dashSection{title: "Monitors without active targets (no matching endpoints, or not selected by any Prometheus)"}
	type mline struct {
		key  string
		line dashLine
	}
	var ml []mline
	nMon := 0
	for _, kind := range []string{"ServiceMonitor", "PodMonitor", "ScrapeConfig", "Probe"} {
		r, ok := findKind(env.catalog, promOpGroup, kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			nMon++
			act := openObject(r, it.GetNamespace(), it.GetName())
			var keys []lineKey
			if kube.HasMetricsEndpoints(r) {
				row := kube.Row{Name: it.GetName(), Namespace: it.GetNamespace()}
				keys = []lineKey{{"p", "metrics endpoint", func(m *Model) tea.Cmd { return m.openScrape(r, row) }}}
			}
			a := byMon[kind+"\x00"+it.GetNamespace()+"\x00"+it.GetName()]
			if a == nil {
				empty.lines = append(empty.lines, dashLine{text: fmt.Sprintf("%s %-15s %s", styleWarn.Render("!"), kind, nsName(it)), act: act, keys: keys})
				continue
			}
			ml = append(ml, mline{nsName(it), dashLine{
				text: fmt.Sprintf("%s %-15s %-50s %s", readyMark(map[bool]string{true: "True", false: "False"}[a.up == a.total]), kind,
					trunc(nsName(it), 50), okBad(a.up == a.total, fmt.Sprintf("%d/%d up", a.up, a.total))),
				act:  act,
				keys: keys,
			}})
		}
	}
	sort.Slice(ml, func(i, j int) bool { return ml[i].key < ml[j].key })
	for _, l := range ml {
		monitors.lines = append(monitors.lines, l.line)
	}

	// Rules.
	rulesSec := dashSection{title: "Rules"}
	groups, err := promAPI[struct {
		Groups []promRuleGroup `json:"groups"`
	}](ctx, prom, "/api/v1/rules", nil)
	ruleErr := dashSection{title: "Rules failing to evaluate"}
	firing, pending, nRules := 0, 0, 0
	if err != nil {
		rulesSec.lines = append(rulesSec.lines, dashLine{text: styleErr.Render(trunc(err.Error(), 160))})
	} else {
		for _, g := range groups.Groups {
			if env.ns != "" && !strings.Contains(g.File, "/"+env.ns+"-") {
				continue
			}
			for _, r := range g.Rules {
				nRules++
				switch r.State {
				case "firing":
					firing++
				case "pending":
					pending++
				}
				if r.Health != "ok" && r.Health != "unknown" {
					ruleErr.lines = append(ruleErr.lines, dashLine{text: fmt.Sprintf("%s %-40s %-30s %s", styleErr.Render("✗"),
						trunc(r.Name, 40), trunc(g.Name, 30), styleErr.Render(trunc(r.LastError, 90)))})
				}
			}
		}
		line := dashLine{text: fmt.Sprintf("%d rules in %d groups   %s   %s   %s", nRules, len(groups.Groups),
			okBad(len(ruleErr.lines) == 0, fmt.Sprintf("%d failing", len(ruleErr.lines))),
			styleErr.Render(fmt.Sprintf("%d firing", firing)), styleWarn.Render(fmt.Sprintf("%d pending", pending)))}
		if firing+pending > 0 {
			line.act = func(m *Model) tea.Cmd { return m.openView("ext-alerts") }
			line.text += styleDim.Render("   ⏎ alerts")
		}
		rulesSec.lines = append(rulesSec.lines, line)
	}

	sum := dashSection{title: "Targets", lines: []dashLine{
		{text: fmt.Sprintf("%s   from %d monitors   %s", okBad(up == total, fmt.Sprintf("%d/%d targets up", up, total)), nMon,
			okBad(len(empty.lines) == 0, fmt.Sprintf("%d monitors without targets", len(empty.lines))))},
		{text: styleDim.Render(prom.Name())},
	}}
	return append(secs, sum, down, ruleErr, rulesSec, empty, monitors), nil
}
