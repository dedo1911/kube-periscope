package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Session state kept between runs: the last context, and per context the
// namespace and the open tabs; the sort order of each kind of list.
// Command-line flags win over it.

type savedSort struct {
	Col  string `json:"col"`
	Desc bool   `json:"desc,omitempty"`
}

type savedTab struct {
	List string `json:"list,omitempty"` // resource ID of a list tab
	View string `json:"view,omitempty"` // view key: overview, top-pods, ext-velero, ...
	Node string `json:"node,omitempty"` // top pods of one node
	Wide bool   `json:"wide,omitempty"`
}

type contextState struct {
	Namespace     string         `json:"namespace,omitempty"`
	AllNamespaces bool           `json:"allNamespaces,omitempty"`
	Tabs          []savedTab     `json:"tabs,omitempty"`
	Active        int            `json:"active,omitempty"`
	Forwards      []savedForward `json:"forwards,omitempty"`
}

type savedState struct {
	Context  string                   `json:"context,omitempty"`
	Contexts map[string]*contextState `json:"contexts,omitempty"`
	Sorts    map[string]savedSort     `json:"sorts,omitempty"`
	Wide     map[string]bool          `json:"wide,omitempty"`    // by kind of list
	Refresh  map[string]int           `json:"refresh,omitempty"` // seconds between refreshes by kind of view, 0: off
	Logs     logPrefs                 `json:"logs,omitzero"`
	Neat     bool                     `json:"neat,omitempty"`     // the YAML view hides defaults and server fields
	TextWrap bool                     `json:"textWrap,omitempty"` // describe and other text views
}

// logPrefs is how the logs were last shown.
type logPrefs struct {
	NoWrap     bool `json:"noWrap,omitempty"`
	Timestamps bool `json:"timestamps,omitempty"`
	JSON       bool `json:"json,omitempty"`
}

// StatePath is where the session state is kept: $KSCOPE_STATE, else
// $XDG_CONFIG_HOME/kscope/state.json, else ~/.config/kscope/state.json
// (%AppData%\kscope\state.json on Windows); "" when there is no home.
func StatePath() string {
	if p := os.Getenv("KSCOPE_STATE"); p != "" {
		return p
	}
	if dir := configDir(); dir != "" {
		return filepath.Join(dir, "state.json")
	}
	return ""
}

// configDir is kscope's directory for its state and configuration:
// $XDG_CONFIG_HOME/kscope, else ~/.config/kscope (%AppData%\kscope on
// Windows); "" when there is no home.
func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "kscope")
	}
	if runtime.GOOS == "windows" {
		if dir, err := os.UserConfigDir(); err == nil {
			return filepath.Join(dir, "kscope")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "kscope")
}

func loadState(path string) *savedState {
	s := &savedState{}
	if path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			_ = json.Unmarshal(raw, s) // a broken file starts over
		}
	}
	if s.Contexts == nil {
		s.Contexts = map[string]*contextState{}
	}
	if s.Sorts == nil {
		s.Sorts = map[string]savedSort{}
	}
	if s.Wide == nil {
		s.Wide = map[string]bool{}
	}
	if s.Refresh == nil {
		s.Refresh = map[string]int{}
	}
	return s
}

// writeState saves atomically (temp file + rename).
func writeState(path string, raw []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// sortKey identifies a kind of list for its saved sort order.
func sortKey(t tab) string {
	switch t := t.(type) {
	case *topTab:
		if t.nodes {
			return "top-nodes"
		}
		return "top-pods"
	case *helmTab:
		return "helm"
	case *imagesTab:
		return imagesView
	case *scrapeTab:
		return t.sortKey()
	case *contextsTab:
		return "contexts"
	case *pluginsTab:
		return "plugins"
	case *fileTab:
		return "files"
	case *listTab:
		return "list:" + t.res.ID()
	}
	return ""
}

// applySavedSort sets the saved sort order on a new list.
func (m *Model) applySavedSort(key string, l *listTab) {
	if m.state == nil {
		return
	}
	l.prefKey = key
	if s, ok := m.state.Sorts[key]; ok && s.Col != "" {
		l.sortCol, l.desc = s.Col, s.Desc
	}
	l.wide = m.state.Wide[key]
}

func listOf(t tab) *listTab {
	switch t := t.(type) {
	case *listTab:
		return t
	case *topTab:
		return t.listTab
	case *helmTab:
		return t.listTab
	case *imagesTab:
		return t.listTab
	case *scrapeTab:
		return t.listTab
	case *contextsTab:
		return t.listTab
	case *pluginsTab:
		return t.listTab
	case *fileTab:
		return t.listTab
	}
	return nil
}

// snapshot records the current session into m.state.
func (m *Model) snapshot() {
	if m.state == nil || m.client == nil || m.catalog == nil || m.connecting {
		return
	}
	cs := &contextState{Namespace: m.ns, AllNamespaces: m.ns == "", Forwards: m.savedForwards()}
	if cs.AllNamespaces {
		cs.Namespace = ""
	}
	for i, t := range m.tabs {
		if l := listOf(t); l != nil && l.sortCol != "" {
			m.state.Sorts[sortKey(t)] = savedSort{Col: l.sortCol, Desc: l.desc}
		}
		var st savedTab
		switch t := t.(type) {
		case *listTab:
			if t.fieldSel != "" {
				continue // the events of one object
			}
			st = savedTab{List: t.res.ID(), Wide: t.wide}
		case *topTab:
			st.View = "top-pods"
			if t.nodes {
				st.View = "top-nodes"
			}
			st.Node = t.node
		case *helmTab:
			st.View = "ext-helm"
		case *imagesTab:
			st.View = imagesView
		case *dashTab:
			if strings.Contains(t.dashKey, ":") {
				continue // about one object
			}
			st.View = t.dashKey
		case *contextsTab:
			st.View = "contexts"
		case *pluginsTab:
			st.View = "plugins"
		default:
			continue // logs, shells, describe, YAML, port-forwards are not restored
		}
		if i == m.active {
			cs.Active = len(cs.Tabs)
		}
		cs.Tabs = append(cs.Tabs, st)
	}
	m.state.Context = m.client.Context
	m.state.Contexts[m.client.Context] = cs
}

// saveState writes the state when it changed since the last write.
func (m *Model) saveState() {
	if m.opts.StatePath == "" || m.state == nil || m.closing {
		return
	}
	m.snapshot()
	raw, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil || string(raw) == m.stateSaved {
		return
	}
	if writeState(m.opts.StatePath, raw) == nil {
		m.stateSaved = string(raw)
	}
}

// savedNamespace is the namespace to use for context: flags first, then
// the saved one, then the context's own.
func (m *Model) savedNamespace(context string) (string, bool) {
	if m.state == nil {
		return "", false
	}
	cs, ok := m.state.Contexts[context]
	if !ok {
		return "", false
	}
	if cs.AllNamespaces {
		return "", true
	}
	return cs.Namespace, true
}

// restoreTabs reopens the saved tabs of the context; false when there were
// none (or none could be reopened).
func (m *Model) restoreTabs(context string) (bool, tea.Cmd) {
	if m.state == nil || m.catalog == nil {
		return false, nil
	}
	cs, ok := m.state.Contexts[context]
	if !ok || len(cs.Tabs) == 0 {
		return false, nil
	}
	var cmds []tea.Cmd
	active := -1
	for i, st := range cs.Tabs {
		before := len(m.tabs)
		switch {
		case st.List != "":
			r, ok := m.catalog.Find(st.List)
			if !ok {
				continue // e.g. a CRD that was removed
			}
			l := newListTab(m, r)
			l.wide = l.wide || st.Wide
			m.addTab(l)
		case st.View == "top-pods" && st.Node != "":
			cmds = append(cmds, m.openTop(false, st.Node))
		case st.View == "ext-alerts" || st.View == "ext-opencost" || st.View == "ext-linstor" && !hasLinstor(m):
			m.pendingViews = append(m.pendingViews, st.View) // their service is not detected yet
		case st.View != "":
			if strings.HasPrefix(st.View, "ext-") && st.View != "ext-helm" && !m.viewAvailable(st.View) {
				continue
			}
			cmds = append(cmds, m.openView(st.View))
		}
		if i == cs.Active && len(m.tabs) > before {
			active = len(m.tabs) - 1
		}
	}
	if len(m.tabs) == 0 {
		return false, tea.Batch(cmds...)
	}
	if active >= 0 {
		m.active = active
	}
	m.focus = focusMain
	return true, tea.Batch(cmds...)
}

// viewAvailable reports whether an extension view can open here.
func (m *Model) viewAvailable(key string) bool {
	for _, e := range extensions {
		if e.key == key {
			return m.installed(e)
		}
	}
	return false
}

// openPendingViews opens the restored views that needed a service, once
// services are detected, without changing the active tab.
func (m *Model) openPendingViews() tea.Cmd {
	views := m.pendingViews
	m.pendingViews = nil
	if len(views) == 0 {
		return nil
	}
	active, focus := m.active, m.focus
	var cmds []tea.Cmd
	for _, v := range views {
		if m.viewAvailable(v) {
			cmds = append(cmds, m.openView(v))
		}
	}
	if len(m.tabs) > 0 {
		m.active, m.focus = active, focus
	}
	return tea.Batch(cmds...)
}
