package ui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

type nodeKind int

const (
	nodeSection nodeKind = iota
	nodeGroup
	nodeItem
	nodeForwards
	nodeView     // a built-in view: overview, top, extension dashboards
	nodeContexts // the kubeconfig contexts
	nodePlugins  // kubectl plugins and krew
)

type node struct {
	kind  nodeKind
	label string
	key   string // expand/collapse key for sections and groups
	res   kube.Resource
	depth int
}

// sidebar is the resource tree.
type sidebar struct {
	catalog    *kube.Catalog
	extensions []viewDef
	expanded   map[string]bool
	visible    []node
	cursor     int
	offset     int
	filter     textinput.Model
	filtering  bool
}

// Sidebar layout, in screen rows: y=1 border, y=2 filter, y=3 separator,
// y>=4 tree.
const sidebarTreeY = 4

func (s *sidebar) init() {
	s.expanded = map[string]bool{}
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter resources"
	ti.PromptStyle = styleAccent
	ti.PlaceholderStyle = styleDim
	s.filter = ti
	s.rebuild()
}

func (s *sidebar) setCatalog(c *kube.Catalog) {
	first := s.catalog == nil
	s.catalog = c
	if c != nil && first && len(s.expanded) == 0 {
		// Start compact: only Workloads open, with the cursor on Pods.
		s.expanded["Workloads"] = true
		s.rebuild()
		for i, n := range s.visible {
			if n.kind == nodeItem && n.res.Is("", "pods") {
				s.cursor = i
			}
		}
		return
	}
	s.rebuild()
}

func (s *sidebar) rebuild() {
	var cur *node
	if s.cursor >= 0 && s.cursor < len(s.visible) {
		n := s.visible[s.cursor]
		cur = &n
	}
	s.visible = s.visible[:0]
	if s.catalog == nil {
		// not connected: the kubeconfig can still be managed
		s.visible = append(s.visible, node{kind: nodeContexts, label: "Contexts"}, node{kind: nodePlugins, label: "Plugins"})
		s.cursor = 0
		return
	}
	terms := strings.Fields(strings.ToLower(s.filter.Value()))
	match := func(r kube.Resource) bool {
		hay := strings.ToLower(r.Display() + " " + r.Kind + " " + r.ID() + " " + strings.Join(r.ShortNames, " "))
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				return false
			}
		}
		return true
	}
	filtered := len(terms) > 0
	for _, sec := range s.catalog.Sections {
		var children []node
		for _, v := range viewsFor(sec.Name, s.catalog) {
			if !filtered || matchText(v.label, terms) {
				children = append(children, node{kind: nodeView, label: v.label, key: v.key, depth: 1})
			}
		}
		for _, r := range sec.Resources {
			if !filtered || match(r) {
				children = append(children, node{kind: nodeItem, label: r.Display(), res: r, depth: 1})
			}
		}
		for _, g := range sec.Groups {
			gkey := "group:" + g.Name
			var items []node
			for _, r := range g.Resources {
				if !filtered || match(r) {
					items = append(items, node{kind: nodeItem, label: r.Display(), res: r, depth: 2})
				}
			}
			if len(items) == 0 {
				continue
			}
			children = append(children, node{kind: nodeGroup, label: g.Name, key: gkey, depth: 1})
			if filtered || s.expanded[gkey] {
				children = append(children, items...)
			}
		}
		if filtered && len(children) == 0 {
			continue
		}
		s.visible = append(s.visible, node{kind: nodeSection, label: sec.Name, key: sec.Name})
		if filtered || s.expanded[sec.Name] {
			s.visible = append(s.visible, children...)
		}
		if sec.Name == "Cluster" {
			s.addExtensions(filtered, terms)
		}
	}
	if !filtered {
		s.visible = append(s.visible, node{kind: nodeForwards, label: "Port Forwards"},
			node{kind: nodeContexts, label: "Contexts"}, node{kind: nodePlugins, label: "Plugins"})
	}
	// Keep the cursor on the same node when possible.
	if cur != nil {
		for i, n := range s.visible {
			if n.kind == cur.kind && n.key == cur.key && n.res.ID() == cur.res.ID() && n.label == cur.label {
				s.cursor = i
				return
			}
		}
	}
	s.cursor = min(s.cursor, max(len(s.visible)-1, 0))
}

// reveal expands the sections holding r and moves the cursor to it.
func (s *sidebar) reveal(r kube.Resource) {
	if s.catalog == nil {
		return
	}
	for _, sec := range s.catalog.Sections {
		if slices.ContainsFunc(sec.Resources, func(x kube.Resource) bool { return x.ID() == r.ID() }) {
			s.expanded[sec.Name] = true
		}
		for _, g := range sec.Groups {
			if slices.ContainsFunc(g.Resources, func(x kube.Resource) bool { return x.ID() == r.ID() }) {
				s.expanded[sec.Name] = true
				s.expanded["group:"+g.Name] = true
			}
		}
	}
	s.rebuild()
	for i, n := range s.visible {
		if n.kind == nodeItem && n.res.ID() == r.ID() {
			s.cursor = i
		}
	}
}

func (s *sidebar) selected() *node {
	if s.cursor < 0 || s.cursor >= len(s.visible) {
		return nil
	}
	return &s.visible[s.cursor]
}

// activate opens the selected item or toggles a section/group.
func (s *sidebar) activate(m *Model, newTab bool) tea.Cmd {
	n := s.selected()
	if n == nil {
		return nil
	}
	switch n.kind {
	case nodeSection, nodeGroup:
		s.expanded[n.key] = !s.expanded[n.key]
		s.rebuild()
	case nodeItem:
		m.openList(n.res, newTab)
	case nodeForwards:
		m.openForwardsTab()
	case nodeContexts:
		return m.openContexts()
	case nodePlugins:
		return m.openPlugins()
	case nodeView:
		return m.openView(n.key)
	}
	return nil
}

// setExpanded handles → (on) and ← (off), as in a file tree: → opens a
// closed section or group; ← closes an open one, and otherwise moves the
// cursor to the parent of the current node.
func (s *sidebar) setExpanded(on bool) {
	n := s.selected()
	if n == nil {
		return
	}
	container := n.kind == nodeSection || n.kind == nodeGroup
	if container && s.expanded[n.key] != on && s.filter.Value() == "" {
		s.expanded[n.key] = on
		s.rebuild()
		return
	}
	if !on {
		s.toParent()
	}
}

// toParent moves the cursor to the closest node above with a smaller depth.
func (s *sidebar) toParent() {
	n := s.selected()
	if n == nil {
		return
	}
	for i := s.cursor - 1; i >= 0; i-- {
		if s.visible[i].depth < n.depth {
			s.cursor = i
			return
		}
	}
}

func (s *sidebar) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if s.filtering {
		switch k.String() {
		case "esc":
			s.filtering = false
			s.filter.Blur()
			s.filter.SetValue("")
			s.rebuild()
			return true, nil
		case "enter":
			s.filtering = false
			s.filter.Blur()
			// open the first matching resource
			for i, n := range s.visible {
				if n.kind == nodeItem {
					s.cursor = i
					break
				}
			}
			return true, s.activate(m, false)
		case "up", "ctrl+p":
			s.move(-1)
			return true, nil
		case "down", "ctrl+n":
			s.move(1)
			return true, nil
		}
		var cmd tea.Cmd
		s.filter, cmd = s.filter.Update(k)
		s.cursor = 0
		s.rebuild()
		return true, cmd
	}
	switch k.String() {
	case "up", "k":
		s.move(-1)
	case "down", "j":
		s.move(1)
	case "pgup":
		s.move(-10)
	case "pgdown":
		s.move(10)
	case "home", "g":
		s.cursor = 0
	case "end", "G":
		s.cursor = max(len(s.visible)-1, 0)
	case "left", "h":
		s.setExpanded(false)
	case "right", "l":
		s.setExpanded(true)
	case "enter", " ":
		return true, s.activate(m, false)
	case "o":
		return true, s.activate(m, true)
	case "/":
		s.filtering = true
		return true, s.filter.Focus()
	case "esc":
		if s.filter.Value() != "" {
			s.filter.SetValue("")
			s.rebuild()
			return true, nil
		}
		return false, nil
	default:
		return false, nil
	}
	return true, nil
}

func (s *sidebar) move(d int) {
	s.cursor = min(max(s.cursor+d, 0), max(len(s.visible)-1, 0))
}

// lines renders the inner content of the sidebar box.
func (s *sidebar) lines(m *Model, w, h int, focused bool) []string {
	var out []string
	if s.filtering || s.filter.Value() != "" {
		s.filter.Width = max(w-3, 1)
		out = append(out, s.filter.View())
	} else {
		out = append(out, styleDim.Render("/ filter"))
	}
	out = append(out, styleDim.Render(strings.Repeat("─", w)))
	listH := max(h-len(out), 1)
	if s.cursor < s.offset {
		s.offset = s.cursor
	}
	if s.cursor >= s.offset+listH {
		s.offset = s.cursor - listH + 1
	}
	s.offset = min(s.offset, max(len(s.visible)-listH, 0))
	if s.catalog == nil {
		switch {
		case m.connecting:
			out = append(out, styleDim.Render(" connecting…"))
		case m.connErr != nil:
			out = append(out, styleErr.Render(" not connected"), styleDim.Render(" c: switch context"),
				styleDim.Render(" ⏎: manage the kubeconfig"), styleDim.Render(" ctrl+r: retry"))
		}
		return out
	}
	if len(s.visible) == 0 {
		out = append(out, styleDim.Render(" no matches"))
	}
	activeID := ""
	if l, ok := m.activeTab().(*listTab); ok {
		activeID = l.res.ID()
	}
	_, isPF := m.activeTab().(*pfTab)
	for i := s.offset; i < len(s.visible) && i < s.offset+listH; i++ {
		n := s.visible[i]
		var text string
		switch n.kind {
		case nodeSection:
			arrow := "▸ "
			if s.expanded[n.key] || s.filter.Value() != "" {
				arrow = "▾ "
			}
			text = styleSection.Render(arrow + n.label)
		case nodeGroup:
			arrow := "▸ "
			if s.expanded[n.key] || s.filter.Value() != "" {
				arrow = "▾ "
			}
			text = "  " + styleDim.Render(arrow+n.label)
		case nodeItem:
			label := strings.Repeat("  ", n.depth) + n.label
			if n.res.ID() == activeID {
				text = styleAccent.Render(label)
			} else {
				text = label
			}
		case nodeView:
			label := strings.Repeat("  ", n.depth) + "◆ " + n.label
			if m.activeViewKey() == n.key {
				text = styleAccent.Render(label)
			} else {
				text = label
			}
		case nodePlugins:
			label := "⧉ Plugins"
			if _, ok := m.activeTab().(*pluginsTab); ok {
				text = styleAccent.Render(label)
			} else {
				text = styleSection.Render(label)
			}
		case nodeContexts:
			label := "⎈ Contexts"
			if _, ok := m.activeTab().(*contextsTab); ok {
				text = styleAccent.Render(label)
			} else {
				text = styleSection.Render(label)
			}
		case nodeForwards:
			label := "⇄ Port Forwards"
			if c := m.activeForwards(); c > 0 {
				label += fmt.Sprintf(" (%d)", c)
			}
			if isPF {
				text = styleAccent.Render(label)
			} else {
				text = styleSection.Render(label)
			}
		}
		if i == s.cursor {
			st := styleSelected
			if focused {
				st = styleSelFocus
			}
			text = st.Render(fit(ansi.Strip(text), w))
		}
		out = append(out, text)
	}
	return out
}

func (s *sidebar) mouse(m *Model, e tea.MouseMsg, bodyBottom int) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		s.offset = max(s.offset-3, 0)
		s.cursor = max(min(s.cursor, s.offset+bodyBottom-sidebarTreeY-1), s.offset)
		return nil
	case tea.MouseButtonWheelDown:
		s.offset = min(s.offset+3, max(len(s.visible)-1, 0))
		s.cursor = max(s.cursor, s.offset)
		s.cursor = min(s.cursor, max(len(s.visible)-1, 0))
		return nil
	}
	if e.Action != tea.MouseActionPress {
		return nil
	}
	m.focus = focusSidebar
	if e.Y == 2 {
		s.filtering = true
		return s.filter.Focus()
	}
	if s.filtering {
		s.filtering = false
		s.filter.Blur()
	}
	if e.Y < sidebarTreeY || e.Y >= bodyBottom {
		return nil
	}
	idx := s.offset + e.Y - sidebarTreeY
	if idx < 0 || idx >= len(s.visible) {
		return nil
	}
	s.cursor = idx
	switch e.Button {
	case tea.MouseButtonLeft:
		// One click opens, as in Lens.
		return s.activate(m, false)
	case tea.MouseButtonMiddle:
		return s.activate(m, true)
	}
	return nil
}

type viewDef struct{ key, label string }

// viewsFor lists the built-in views shown at the top of a section.
func viewsFor(section string, c *kube.Catalog) []viewDef {
	switch section {
	case "Cluster":
		return []viewDef{{"overview", "Overview"}, {"top-nodes", "Top Nodes"}, {"top-pods", "Top Pods"}, {imagesView, "Images"}, {deprecationsView, "API deprecations"}}
	case "Access Control":
		return []viewDef{{whoCanView, "Who can…"}, {permissionsView, "Permissions"}}
	}
	return nil
}

func matchText(s string, terms []string) bool {
	l := strings.ToLower(s)
	for _, t := range terms {
		if !strings.Contains(l, t) {
			return false
		}
	}
	return true
}

func (s *sidebar) setExtensions(v []viewDef) {
	s.extensions = v
	s.rebuild()
}

// addExtensions appends the Extensions section (after Cluster).
func (s *sidebar) addExtensions(filtered bool, terms []string) {
	var children []node
	for _, v := range s.extensions {
		if !filtered || matchText(v.label, terms) {
			children = append(children, node{kind: nodeView, label: v.label, key: v.key, depth: 1})
		}
	}
	if len(children) == 0 {
		return
	}
	s.visible = append(s.visible, node{kind: nodeSection, label: "Extensions", key: "Extensions"})
	if filtered || s.expanded["Extensions"] {
		s.visible = append(s.visible, children...)
	}
}
