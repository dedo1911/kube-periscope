package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

var (
	podsRes = kube.Resource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true,
		Verbs: []string{"get", "list", "watch", "update", "delete"}}
	nsRes   = kube.Resource{Version: "v1", Name: "namespaces", Kind: "Namespace", Verbs: []string{"list"}}
	certRes = kube.Resource{Group: "cert-manager.io", Version: "v1", Name: "certificates", Kind: "Certificate",
		Namespaced: true, Verbs: []string{"list"}, Custom: true}
)

// testModel builds a model with a catalog but no cluster connection.
func testModel(t *testing.T) *Model {
	t.Helper()
	m := New(Options{Mouse: true, Version: "test"})
	m.connecting = false
	m.catalog = &kube.Catalog{
		All: []kube.Resource{podsRes, nsRes, certRes},
		Sections: []kube.Section{
			{Name: "Cluster", Resources: []kube.Resource{nsRes}},
			{Name: "Workloads", Resources: []kube.Resource{podsRes}},
			{Name: kube.SectionCustom, Groups: []kube.Group{{Name: "cert-manager.io", Resources: []kube.Resource{certRes}}}},
		},
	}
	m.sidebar.setCatalog(m.catalog)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	return m
}

func podsTable() *kube.Table {
	now := time.Now()
	row := func(name, ready, status string, restarts string, age time.Duration) kube.Row {
		return kube.Row{Name: name, Namespace: "default", Created: now.Add(-age),
			Cells: []string{name, ready, status, restarts, "x"}}
	}
	return &kube.Table{
		Columns: []kube.Column{{Name: "Name"}, {Name: "Ready"}, {Name: "Status"}, {Name: "Restarts", Type: "integer"}, {Name: "Age"}},
		Rows: []kube.Row{
			row("web-10", "1/1", "Running", "0", time.Hour),
			row("web-2", "0/1", "CrashLoopBackOff", "12", 2*time.Hour),
			row("db-0", "1/1", "Running", "3", 10*time.Minute),
		},
	}
}

func openPods(t *testing.T, m *Model) *listTab {
	t.Helper()
	m.openList(podsRes, false)
	l := m.activeTab().(*listTab)
	l.ns = "default"
	m.Update(listUpdateMsg{tab: l.id(), u: kube.Update{Table: podsTable()}})
	return l
}

func screen(m *Model) []string {
	return strings.Split(ansi.Strip(m.View()), "\n")
}

func contains(lines []string, s string) bool {
	for _, l := range lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

func click(m *Model, x, y int, b tea.MouseButton) {
	m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionPress})
	m.Update(tea.MouseMsg{X: x, Y: y, Button: b, Action: tea.MouseActionRelease})
}

func TestLayout(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	lines := screen(m)
	if len(lines) != 30 {
		t.Fatalf("screen has %d lines, want 30", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 120 {
			t.Errorf("line %d is %d cells wide: %q", i, w, l)
		}
	}
	for _, want := range []string{"Periscope", "namespace: ", "1 Pods", "Workloads", "Custom Resources", "web-10", "CrashLoopBackOff", "Port Forwards"} {
		if !contains(lines, want) {
			t.Errorf("screen lacks %q", want)
		}
	}
}

func TestSortAndFilter(t *testing.T) {
	m := testModel(t)
	l := openPods(t, m)
	names := func() []string {
		var out []string
		for _, ri := range l.rows {
			out = append(out, l.table.Rows[ri].Name)
		}
		return strings.Fields(strings.Join(out, " "))
	}
	l.setSort("Name")
	if got := strings.Join(names(), ","); got != "db-0,web-2,web-10" {
		t.Errorf("natural sort by name: %s", got)
	}
	l.setSort("Name") // reverse
	if got := strings.Join(names(), ","); got != "web-10,web-2,db-0" {
		t.Errorf("reverse sort: %s", got)
	}
	l.setSort("Restarts")
	if got := strings.Join(names(), ","); got != "web-10,db-0,web-2" {
		t.Errorf("numeric sort: %s", got)
	}
	l.setSort("Age") // newest first
	if got := strings.Join(names(), ","); got != "db-0,web-10,web-2" {
		t.Errorf("age sort: %s", got)
	}
	l.filter.SetValue("crash")
	l.refresh()
	if got := strings.Join(names(), ","); got != "web-2" {
		t.Errorf("filter: %s", got)
	}
}

func TestSelectionSurvivesUpdates(t *testing.T) {
	m := testModel(t)
	l := openPods(t, m)
	l.setSort("Name")
	l.move(2) // web-10
	if l.selected().Name != "web-10" {
		t.Fatalf("selected %s", l.selected().Name)
	}
	tb := podsTable()
	tb.Rows = append(tb.Rows, kube.Row{Name: "aaa", Namespace: "default", Cells: []string{"aaa", "1/1", "Running", "0", ""}})
	m.Update(listUpdateMsg{tab: l.id(), u: kube.Update{Table: tb}})
	if l.selected().Name != "web-10" {
		t.Errorf("selection moved to %s after an update", l.selected().Name)
	}
}

func TestMouseHeaderSortsAndRowSelects(t *testing.T) {
	m := testModel(t)
	l := openPods(t, m)
	m.View()
	sw := m.sidebarWidth()
	// click the "STATUS" header
	hdr := l.headSpans[2]
	click(m, sw+1+hdr[0], contentY+1, tea.MouseButtonLeft)
	if l.sortCol != "Status" {
		t.Errorf("sortCol = %q after clicking the header", l.sortCol)
	}
	m.View()
	// click the second row
	click(m, sw+5, contentY+listRowsY+1, tea.MouseButtonLeft)
	if l.cursor != 1 {
		t.Errorf("cursor = %d after clicking row 2", l.cursor)
	}
}

func TestRightClickOpensMenu(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.client = &kube.Client{ReadOnly: true}
	m.View()
	sw := m.sidebarWidth()
	click(m, sw+5, contentY+listRowsY, tea.MouseButtonRight)
	mn, ok := m.overlay.(*menu)
	if !ok {
		t.Fatalf("overlay = %T, want menu", m.overlay)
	}
	var labels []string
	for _, it := range mn.items {
		labels = append(labels, it.label)
		write := it.label == "Delete" || it.label == "Edit" || it.label == "Edit in $EDITOR" || it.label == "Shell" ||
			it.label == "Duplicate…" || it.label == "Debug (ephemeral container)…" || it.label == "Database client" || it.label == "Force delete…"
		if off := it.disabled(m) != ""; write != off {
			t.Errorf("%s disabled=%v in read-only mode", it.label, off)
		}
	}
	for _, want := range []string{"Describe", "YAML", "Logs", "Shell", "Port forward…", "Edit", "Delete"} {
		if !strings.Contains(strings.Join(labels, "|"), want) {
			t.Errorf("menu lacks %q: %v", want, labels)
		}
	}
	lines := screen(m)
	if !contains(lines, "Describe") {
		t.Error("menu not drawn")
	}
	// click outside closes it
	click(m, 1, 1, tea.MouseButtonLeft)
	if m.overlay != nil {
		t.Error("click outside did not close the menu")
	}
}

func TestSidebarClickOpensAndToggles(t *testing.T) {
	m := testModel(t)
	m.View()
	// find the "Custom Resources" row and the CRD group
	row := func(label string) int {
		for i, n := range m.sidebar.visible {
			if n.label == label {
				return sidebarTreeY + i - m.sidebar.offset
			}
		}
		t.Fatalf("%q not in sidebar", label)
		return 0
	}
	click(m, 3, row("Custom Resources"), tea.MouseButtonLeft) // expand section
	m.View()
	y := row("cert-manager.io")
	click(m, 3, y, tea.MouseButtonLeft) // expand group
	m.View()
	y = row("Certificates")
	click(m, 5, y, tea.MouseButtonLeft)
	l, ok := m.activeTab().(*listTab)
	if !ok || l.res.ID() != "certificates.cert-manager.io" {
		t.Fatalf("active tab = %T %v", m.activeTab(), m.activeTab())
	}
	// clicking it again reuses the tab; middle click opens a second one
	click(m, 5, y, tea.MouseButtonLeft)
	if len(m.tabs) != 1 {
		t.Errorf("%d tabs after a second click", len(m.tabs))
	}
	click(m, 5, y, tea.MouseButtonMiddle)
	if len(m.tabs) != 2 {
		t.Errorf("%d tabs after a middle click", len(m.tabs))
	}
}

func TestTabBarClicks(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.openList(certRes, false)
	m.View()
	if len(m.tabX) != 2 {
		t.Fatalf("tabX = %v", m.tabX)
	}
	click(m, m.tabX[0][0]+1, tabBarY, tea.MouseButtonLeft)
	if m.active != 0 {
		t.Errorf("active = %d after clicking tab 1", m.active)
	}
	m.View()
	click(m, m.tabX[0][1], tabBarY, tea.MouseButtonLeft) // its ×
	if len(m.tabs) != 1 || m.tabs[0].title() != "Certificates" {
		t.Errorf("close button: tabs = %d", len(m.tabs))
	}
}

func TestKeysOpenPaletteAndSwitchTabs(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.openList(certRes, true)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("1")})
	if m.active != 0 {
		t.Errorf("key 1: active = %d", m.active)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(":")})
	p, ok := m.overlay.(*picker)
	if !ok {
		t.Fatalf("':' opened %T", m.overlay)
	}
	// typing several runes at once must reach the picker's input
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("cert")})
	if p.input.Value() != "cert" {
		t.Errorf("picker input = %q", p.input.Value())
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.overlay != nil || m.activeTab().title() != "Certificates" {
		t.Errorf("palette did not open certificates: %v", m.activeTab().title())
	}
}

func TestReadOnlyKeysAreRefused(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.client = &kube.Client{ReadOnly: true}
	m.opts.ReadOnly = true
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.overlay != nil {
		t.Errorf("delete opened %T in read-only mode", m.overlay)
	}
	if !strings.Contains(m.status, "read-only") {
		t.Errorf("status = %q", m.status)
	}
}

func TestDeleteAsksForConfirmation(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.client = &kube.Client{}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	c, ok := m.overlay.(*confirm)
	if !ok {
		t.Fatalf("delete opened %T", m.overlay)
	}
	if !strings.Contains(c.msg, "pod/web-10 in default") {
		t.Errorf("confirm message %q", c.msg)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if m.overlay != nil {
		t.Error("n did not cancel")
	}
}

func TestViewerSearchAndWrap(t *testing.T) {
	v := newViewer()
	src := []string{"alpha", "beta gamma", strings.Repeat("x", 30), "delta"}
	out := v.render(src, 10, 3, 1, nil)
	if len(out) != 3 || ansi.Strip(out[0]) != "alpha     " {
		t.Fatalf("render: %q", out)
	}
	v.wrap = true
	if n := len(v.display(src, 10, 1)); n != 6 {
		t.Errorf("wrapped lines = %d, want 6", n)
	}
	v.query = "delta"
	v.findNext(src, 10, 1, 1, true)
	if v.offset != 5 {
		t.Errorf("search offset = %d", v.offset)
	}
}

func TestHelpers(t *testing.T) {
	if !naturalLess("pod-2", "pod-10") || naturalLess("pod-10", "pod-2") || !naturalLess("A", "b") {
		t.Error("naturalLess")
	}
	for in, want := range map[string]float64{"4m37s": 277, "3d": 259200, "2y45d": 2*365*86400 + 45*86400, "10": 10} {
		if got := parseHumanDuration(in); got != want {
			t.Errorf("parseHumanDuration(%q) = %v, want %v", in, got, want)
		}
	}
	if parseHumanDuration("<unknown>") < 1e17 {
		t.Error("unknown durations sort last")
	}
	if got := ansi.Strip(colorKeys("  image: nginx:1.2")); got != "  image: nginx:1.2" {
		t.Errorf("colorKeys changed the text: %q", got)
	}
	if stripComments("# a\n# b\nkind: Pod\n# keep") != "kind: Pod\n# keep" {
		t.Error("stripComments")
	}
	base := []string{"0123456789", "abcdefghij"}
	got := overlayAt(base, []string{"XY"}, 3, 1)
	if ansi.Strip(got[1]) != "abcXYfghij" || got[0] != base[0] {
		t.Errorf("overlayAt: %q", got)
	}
}

func TestListHorizontalScroll(t *testing.T) {
	m := testModel(t)
	l := openPods(t, m)
	tb := podsTable()
	for i := range tb.Rows {
		tb.Rows[i].Cells[2] = strings.Repeat("long-message-", 20) + "END"
	}
	m.Update(listUpdateMsg{tab: l.id(), u: kube.Update{Table: tb}})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	l.toggleWide(m)
	m.View()
	if l.maxX == 0 {
		t.Fatal("columns wider than the screen must be scrollable")
	}
	for range 100 {
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	m.View()
	if l.xoff != l.maxX {
		t.Errorf("xoff = %d, want %d", l.xoff, l.maxX)
	}
	if !contains(screen(m), "END") {
		t.Error("the end of the last column is not visible after scrolling right")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyLeft})
	if l.xoff != l.maxX-8 {
		t.Errorf("left: xoff = %d", l.xoff)
	}
}

func TestSidebarLeftGoesToParent(t *testing.T) {
	m := testModel(t)
	sb := &m.sidebar
	sb.expanded[kube.SectionCustom] = true
	sb.rebuild()
	at := func(label string) {
		t.Helper()
		for i, n := range sb.visible {
			if n.label == label {
				sb.cursor = i
				return
			}
		}
		t.Fatalf("%q not visible", label)
	}
	sel := func() string { return sb.selected().label }
	left := func() { sb.key(m, tea.KeyMsg{Type: tea.KeyLeft}) }
	right := func() { sb.key(m, tea.KeyMsg{Type: tea.KeyRight}) }

	// closed group: ← goes to the section
	at("cert-manager.io")
	left()
	if sel() != kube.SectionCustom {
		t.Errorf("← on a closed group selected %q", sel())
	}
	// open group: ← closes it, a second ← goes up
	at("cert-manager.io")
	right()
	if !sb.expanded["group:cert-manager.io"] {
		t.Fatal("→ did not open the group")
	}
	at("Certificates")
	left()
	if sel() != "cert-manager.io" {
		t.Errorf("← on an item selected %q", sel())
	}
	left()
	if sb.expanded["group:cert-manager.io"] || sel() != "cert-manager.io" {
		t.Errorf("← on an open group must close it (selected %q)", sel())
	}
	left()
	if sel() != kube.SectionCustom {
		t.Errorf("second ← selected %q", sel())
	}
	// open section: ← closes it; on a closed top-level section nothing moves
	left()
	if sb.expanded[kube.SectionCustom] {
		t.Error("← did not close the section")
	}
	left()
	if sel() != kube.SectionCustom {
		t.Errorf("← on a closed section moved to %q", sel())
	}
}

// An action chosen from a menu may open its own dialog (confirm, prompt,
// picker): closing the menu must not close that dialog too.
func TestMenuActionOpensConfirm(t *testing.T) {
	m := testModel(t)
	dep := kube.Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true,
		Verbs: []string{"get", "list", "watch", "update", "patch", "delete"}}
	m.openList(dep, false)
	l := m.activeTab().(*listTab)
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}}, Rows: []kube.Row{{Name: "web", Namespace: "default", Cells: []string{"web"}}}}
	m.Update(listUpdateMsg{tab: l.id(), u: kube.Update{Table: tb}})
	m.client = &kube.Client{}

	for _, how := range []string{"key", "mouse"} {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
		mn, ok := m.overlay.(*menu)
		if !ok {
			t.Fatalf("a opened %T", m.overlay)
		}
		idx := -1
		for i, it := range mn.items {
			if it.label == "Restart (rollout)" {
				idx = i
			}
		}
		if idx < 0 {
			t.Fatal("no restart in the menu")
		}
		if how == "key" {
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")})
		} else {
			m.View()
			p := mn.placed
			click(m, p.x+3, p.y+1+idx, tea.MouseButtonLeft)
		}
		if c, ok := m.overlay.(*confirm); !ok || !strings.Contains(c.msg, "Restart deployment/web") {
			t.Errorf("%s: after choosing Restart the overlay is %T", how, m.overlay)
		}
		m.overlay = nil
	}
}
