package ui

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/plugins"
)

// pluginsRes is a pseudo-resource so that the kubectl plugins can use the
// list view.
var pluginsRes = kube.Resource{Group: "kscope", Version: "v1", Name: "plugins", Kind: "Plugin"}

func isPlugins(r kube.Resource) bool { return r.Group == pluginsRes.Group && r.Name == pluginsRes.Name }

// pluginsEnv is where plugins are looked for (tests replace it).
var pluginsEnv = plugins.DefaultEnv

type pluginsReloadMsg struct{}

// pluginsTab lists the kubectl plugins, from krew and from the PATH (as
// kubectl plugin list), and installs, upgrades and removes them with krew.
type pluginsTab struct {
	*listTab
	env       plugins.Env
	available bool // also the plugins of krew's indexes not installed
	byKey     map[string]plugins.Plugin
	upgrades  int
	krew      bool
	indexAge  time.Time // when krew last fetched its indexes
	updating  bool      // a background krew update is running
}

// indexMaxAge is how old krew's index may get before the view refreshes it
// on its own (krew itself only does it on krew update).
const indexMaxAge = 24 * time.Hour

func (m *Model) openPlugins() tea.Cmd {
	for i, t := range m.tabs {
		if pt, ok := t.(*pluginsTab); ok {
			m.active, m.focus = i, focusMain
			pt.reload()
			return pt.refreshIndex(m)
		}
	}
	l := newListTabNoWatch(m, pluginsRes)
	pt := &pluginsTab{listTab: l, env: pluginsEnv()}
	l.extra = []button{
		{label: "show: installed ▾", on: true, act: func(m *Model) tea.Cmd { pt.toggleAvailable(); return nil }},
		{label: "upgrade all", act: func(m *Model) tea.Cmd { return pt.askUpgradeAll(m) }},
		{label: "krew update", act: func(m *Model) tea.Cmd { return pt.krewRun(m, "update index", "update") }},
	}
	m.applySavedSort("plugins", l)
	m.addTab(pt)
	pt.reload()
	return pt.refreshIndex(m)
}

// refreshIndex runs krew update quietly when the index is older than
// indexMaxAge, then reloads the list: versions come from the local index.
func (t *pluginsTab) refreshIndex(m *Model) tea.Cmd {
	if !t.krew || t.updating || !t.indexAge.IsZero() && time.Since(t.indexAge) < indexMaxAge {
		return nil
	}
	t.updating = true
	env := t.env
	status := m.setStatus("updating the krew index…", false)
	return tea.Batch(status, func() tea.Msg {
		ctx, cancel := contextTimeout(2 * time.Minute)
		defer cancel()
		err := plugins.Krew(ctx, env, io.Discard, "update")
		return pluginsIndexMsg{err: err}
	})
}

type pluginsIndexMsg struct{ err error }

func (m *Model) onPluginsIndex(msg pluginsIndexMsg) tea.Cmd {
	t := m.pluginsTab()
	if t == nil {
		return nil
	}
	t.updating = false
	t.reload()
	if msg.err != nil {
		return m.setStatus("krew update: "+kube.FirstLine(msg.err.Error()), true)
	}
	if t.upgrades > 0 {
		return m.setStatus(fmt.Sprintf("krew index updated: %s (u upgrades all)", plural(t.upgrades, "upgrade", "upgrades")), false)
	}
	return m.setStatus("krew index updated: every plugin is up to date", false)
}

func (t *pluginsTab) toggleAvailable() {
	t.available = !t.available
	if t.available {
		t.extra[0].label = "show: all (krew index) ▾"
	} else {
		t.extra[0].label = "show: installed ▾"
	}
	t.reload()
}

// reload scans the PATH and krew's files (local: done at once).
func (t *pluginsTab) reload() {
	list, err := plugins.Scan(t.env, t.available)
	t.byKey = map[string]plugins.Plugin{}
	t.upgrades = 0
	t.krew = t.env.KrewBin() != ""
	t.indexAge = t.env.IndexUpdated()
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Source"}, {Name: "Version"}, {Name: "Status"},
		{Name: "Description"}, {Name: "Command", Priority: 1}, {Name: "Path", Priority: 1}}}
	for _, p := range list {
		key := p.KrewName()
		if !p.Krew {
			key = "path:" + p.Name
		}
		t.byKey[key] = p
		if p.Upgradable() {
			t.upgrades++
		}
		source := "PATH (" + filepath.Base(filepath.Dir(p.Path)) + ")"
		switch {
		case p.Krew && p.Index != "default" && p.Index != "":
			source = "krew: " + p.Index
		case p.Krew:
			source = "krew"
		}
		version := p.Version
		if !p.Installed {
			version = p.Latest
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: key, Cells: []string{p.Name, source, version, p.Status(),
			p.Description, p.Command, p.Path}})
	}
	if t.upgrades > 0 {
		t.extra[1].label = fmt.Sprintf("upgrade all (%d)", t.upgrades)
	} else {
		t.extra[1].label = "upgrade all"
	}
	t.apply(kube.Update{Table: tb, Err: err})
}

func (t *pluginsTab) title() string { return "Plugins" }

func (t *pluginsTab) boxTitle(m *Model) string {
	s := "kubectl plugins"
	if !t.krew {
		s += " · krew not installed"
	}
	if t.table != nil {
		s += fmt.Sprintf(" · %d", len(t.rows))
	}
	if t.upgrades > 0 {
		s += fmt.Sprintf(" · %d upgrades", t.upgrades)
	}
	switch {
	case t.updating:
		s += " · updating the index…"
	case t.krew && !t.indexAge.IsZero():
		s += " · index updated " + age(t.indexAge) + " ago"
	}
	return s
}

func (t *pluginsTab) close() {}

func (t *pluginsTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "r", "ctrl+r":
			t.reload()
			return true, m.setStatus("plugins reloaded", false)
		case "i":
			t.toggleAvailable()
			return true, nil
		case "u":
			return true, t.askUpgradeAll(m)
		case "R":
			return true, t.krewRun(m, "update index", "update")
		}
	}
	return t.listTab.key(m, k)
}

func (t *pluginsTab) hints(m *Model) []string {
	if t.filtering {
		return t.listTab.hints(m)
	}
	return []string{keyHint("⏎", "info"), keyHint("I", "install"), keyHint("U", "upgrade"), keyHint("ctrl+d", "uninstall"),
		keyHint("i", "show available"), keyHint("u", "upgrade all"), keyHint("R", "krew update"), keyHint("/", "filter"), keyHint("a", "actions")}
}

func pluginStyle(status string) (lipgloss.Style, bool) {
	switch {
	case status == "ok":
		return lipgloss.Style{}, false
	case status == "available":
		return styleDim, true
	case strings.HasPrefix(status, "not "):
		return styleErr, true
	}
	return styleWarn, true
}

func (m *Model) pluginsTab() *pluginsTab {
	for _, t := range m.tabs {
		if pt, ok := t.(*pluginsTab); ok {
			return pt
		}
	}
	return nil
}

// ---- actions ----------------------------------------------------------------------

func pluginActions(m *Model, row kube.Row) []action {
	pt := m.pluginsTab()
	if pt == nil {
		return nil
	}
	p, ok := pt.byKey[row.Name]
	if !ok {
		return nil
	}
	as := []action{
		{id: "plugin-info", keys: []string{"enter", "d"}, label: "Info", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openCustomText("plugin "+p.Name, "PLUGIN", func(context.Context) (string, error) { return plugins.Info(p), nil })
		}},
	}
	if p.Krew && !p.Installed {
		as = append(as, action{id: "plugin-install", keys: []string{"I"}, label: "Install", hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return pt.krewRun(m, "install "+p.Name, "install", p.KrewName())
		}})
	}
	if p.Upgradable() {
		as = append(as, action{id: "plugin-upgrade", keys: []string{"U"}, label: "Upgrade to " + p.Latest, hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return pt.krewRun(m, "upgrade "+p.Name, "upgrade", p.Name)
		}})
	}
	if p.Homepage != "" {
		as = append(as, action{id: "plugin-homepage", keys: []string{"h"}, label: "Copy homepage", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.copyText(p.Homepage, "homepage of "+p.Name)
		}})
	}
	as = append(as, action{id: "copy", keys: []string{"ctrl+y"}, label: "Copy command", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
		return m.copyText(p.Command, p.Command)
	}})
	if p.Krew && p.Installed && p.Name != "krew" {
		as = append(as, action{id: "plugin-uninstall", keys: []string{"ctrl+d", "delete"}, label: "Uninstall…", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			m.overlay = newConfirm("Uninstall the kubectl plugin "+p.Name+" (krew uninstall)?", "Uninstall", func(m *Model) tea.Cmd {
				return pt.krewRun(m, "uninstall "+p.Name, "uninstall", p.Name)
			})
			return nil
		}})
	} else if !p.Krew && p.Installed {
		as = append(as, action{id: "plugin-uninstall", keys: []string{"ctrl+d", "delete"}, label: "Uninstall…", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.setStatus(p.Name+" is not managed by krew: remove "+p.Path+" with the tool that installed it", true)
		}})
	}
	return as
}

// krewRun runs krew with args in an output tab, then reloads the list.
func (t *pluginsTab) krewRun(m *Model, what string, args ...string) tea.Cmd {
	if !t.krew {
		return m.setStatus("krew is not installed: see https://krew.sigs.k8s.io", true)
	}
	ot := newOutputTab(m, "krew "+what, "KREW", "krew · "+strings.Join(args, " "))
	m.addTab(ot)
	env, send := t.env, m.send
	fmt.Fprintf(ot, "$ kubectl krew %s\n", strings.Join(args, " "))
	go func() {
		err := plugins.Krew(ot.ctx, env, ot, args...)
		ot.finish(err)
		send(pluginsReloadMsg{})
	}()
	return nil
}

func (t *pluginsTab) askUpgradeAll(m *Model) tea.Cmd {
	if t.upgrades == 0 {
		return m.setStatus("every krew plugin is up to date (R refreshes the index)", false)
	}
	var names []string
	for _, p := range t.byKey {
		if p.Upgradable() {
			names = append(names, p.Name+" "+p.Version+" → "+p.Latest)
		}
	}
	sort.Strings(names)
	m.overlay = newConfirm("Upgrade "+plural(len(names), "plugin", "plugins")+"?\n  • "+strings.Join(names, "\n  • "), "Upgrade", func(m *Model) tea.Cmd {
		return t.krewRun(m, "upgrade", "upgrade")
	})
	return nil
}
