package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Screen layout:
//
//	y=0        top bar: app, context ▾, namespace ▾, read-only, help
//	y=1..h-2   sidebar box | tab bar (y=1) + panel box (y=2..h-2)
//	y=h-1      status bar
//
// Panel content starts at y=3, x=sidebarWidth+1.
const (
	tabBarY  = 1
	contentY = 3
)

// View implements tea.Model.
func (m *Model) View() string {
	if m.w < 30 || m.h < 8 {
		return "terminal too small"
	}
	lines := make([]string, 0, m.h)
	lines = append(lines, m.topBar())
	body := m.h - 2
	sw := m.sidebarWidth()
	var side []string
	if sw > 0 {
		inner := m.sidebar.lines(m, sw-2, body-2, m.focus == focusSidebar && m.overlay == nil)
		title := "Resources"
		if m.client != nil {
			title = m.client.Context
		}
		side = box(inner, sw, body, title, m.focus == focusSidebar)
	}
	main := m.mainPanel(m.w-sw, body)
	for i := 0; i < body; i++ {
		l := ""
		if sw > 0 {
			l = side[i]
		}
		lines = append(lines, l+main[i])
	}
	lines = append(lines, m.statusBar())
	if m.overlay != nil {
		ol, x, y := m.overlay.render(m)
		lines = overlayAt(lines, ol, x, y)
	}
	return strings.Join(lines, "\n")
}

func (m *Model) topBar() string {
	var b strings.Builder
	x := 0
	styleTop, styleTopName := m.topStyles() // in the color of the context
	add := func(s string) (int, int) {
		b.WriteString(s)
		start := x
		x += ansi.StringWidth(s)
		return start, x
	}
	add(styleTopName.Render(" ⎈ Periscope "))
	add(styleTop.Render(" "))
	ctx := "connecting…"
	if m.client != nil {
		ctx = m.client.Context
	} else if m.opts.Context != "" {
		ctx = m.opts.Context
	}
	if _, ok := m.bastions[ctx]; ok {
		ctx += " ⇄" // through an SSH bastion
	}
	if m.connErr != nil && m.client == nil {
		ctx += " ⚠"
	}
	a, z := add(styleTopItem.Render(" context: " + ctx + " ▾ "))
	m.ctxX = [2]int{a, z}
	add(styleTop.Render(" "))
	a, z = add(styleTopItem.Render(" namespace: " + m.nsLabel() + " ▾ "))
	m.nsX = [2]int{a, z}
	if m.readOnly() {
		add(styleTop.Render(" "))
		add(styleRO.Render(" READ-ONLY "))
	}
	right := styleTop.Render(" ") + styleTopItem.Render(" ? help ") + styleTop.Render(" ")
	gap := m.w - x - ansi.StringWidth(right)
	if gap < 0 {
		m.helpX = [2]int{-1, -1}
		return fit(b.String(), m.w)
	}
	b.WriteString(styleTop.Render(strings.Repeat(" ", gap)))
	m.helpX = [2]int{x + gap + 1, x + gap + 1 + ansi.StringWidth(" ? help ")}
	b.WriteString(right)
	return b.String()
}

func (m *Model) mainPanel(w, h int) []string {
	out := make([]string, 0, h)
	out = append(out, m.tabBar(w))
	t := m.activeTab()
	focused := m.focus == focusMain && m.overlay == nil
	if t == nil {
		content := []string{"", styleDim.Render("  No tabs open."), "",
			styleDim.Render("  Pick a resource in the sidebar, or press : to jump to one."),
			styleDim.Render("  Press ? for all the keys.")}
		if m.connErr != nil {
			content = append(content, "", styleErr.Render("  "+m.connErr.Error()))
		}
		return append(out, box(content, w, h-1, "", focused)...)
	}
	cw, ch := w-2, h-3
	content := t.lines(m, cw, ch, focused)
	return append(out, box(content, w, h-1, t.boxTitle(m), focused)...)
}

func (m *Model) tabBar(w int) string {
	sw := m.sidebarWidth()
	type lab struct {
		text   string
		closeW int
	}
	labs := make([]lab, len(m.tabs))
	for i, t := range m.tabs {
		title := t.title()
		if ansi.StringWidth(title) > 28 {
			title = ansi.Truncate(title, 28, "…")
		}
		labs[i] = lab{text: fmt.Sprintf(" %d %s ", i+1, title), closeW: 2}
	}
	// Scroll the bar so that the active tab is visible.
	start := 0
	width := func(from, to int) int {
		n := 0
		for i := from; i <= to && i < len(labs); i++ {
			n += ansi.StringWidth(labs[i].text) + labs[i].closeW + 1
		}
		return n
	}
	for start < m.active && width(start, m.active) > w-2 {
		start++
	}
	var b strings.Builder
	m.tabX = m.tabX[:0]
	x := sw
	if start > 0 {
		b.WriteString(styleDim.Render("‹"))
		x++
	}
	for i := start; i < len(labs); i++ {
		l := labs[i]
		lw := ansi.StringWidth(l.text) + l.closeW
		if x+lw-sw > w-1 {
			b.WriteString(styleDim.Render("›"))
			break
		}
		st, cst := styleTabInactive, styleTabClose
		if i == m.active {
			st, cst = styleTabActive, styleTabActive
		}
		b.WriteString(st.Render(l.text) + cst.Render("× ") + " ")
		m.tabX = append(m.tabX, [3]int{x, x + ansi.StringWidth(l.text), x + lw})
		x += lw + 1
	}
	m.tabStart = start
	return fit(b.String(), w)
}

func (m *Model) statusBar() string {
	var left string
	switch {
	case m.prefix:
		left = stylePref.Render(PrefixKey)
	case m.overlay != nil:
		left = styleMode.Render("MENU")
	case m.focus == focusSidebar:
		left = styleMode.Render("RESOURCES")
	case m.activeTab() != nil:
		left = styleMode.Render(tabMode(m.activeTab()))
	default:
		left = styleMode.Render("PERISCOPE")
	}
	var rest string
	switch {
	case m.status != "":
		st := styleBar
		if m.statusErr {
			st = st.Foreground(colErr)
		}
		rest = st.Render(" " + m.status)
	case m.overlay != nil:
		rest = styleBar.Render(" ") + strings.Join([]string{keyHint("↑↓", "move"), keyHint("enter", "select"), keyHint("esc", "close")}, styleBar.Render("  "))
	default:
		var hs []string
		if m.focus == focusSidebar {
			hs = []string{keyHint("⏎", "open"), keyHint("o", "new tab"), keyHint("/", "filter"), keyHint(":", "go to"),
				keyHint("c", "context"), keyHint("n", "namespace"), keyHint("tab", "tabs"), keyHint("?", "help")}
		} else if t := m.activeTab(); t != nil {
			hs = t.hints(m)
		}
		rest = styleBar.Render(" ") + strings.Join(hs, styleBar.Render("  "))
	}
	line := left + rest
	if pad := m.w - ansi.StringWidth(line); pad > 0 {
		return line + styleBar.Render(strings.Repeat(" ", pad))
	}
	return fit(line, m.w)
}
