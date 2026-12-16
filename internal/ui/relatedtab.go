package ui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// relatedTab shows the objects related to one: owners, what it owns, what
// selects it or what it selects, what it uses and who uses it. Every line
// can be opened (enter), viewed (y) or acted on (a).
type relatedTab struct {
	tabID    int
	res      kube.Resource
	ns, name string

	items   []kube.Related
	err     error
	loading bool
	cursor  int // index into items (never a header)
	offset  int

	buttons   []button
	btnSpans  [][2]int
	lastClick time.Time
	lastRow   int
}

type relatedMsg struct {
	tab   int
	items []kube.Related
	err   error
}

// relatedRowsY is the first content row of the list (after the toolbar).
const relatedRowsY = 1

func (m *Model) openRelated(r kube.Resource, row kube.Row) tea.Cmd {
	for i, t := range m.tabs {
		if rt, ok := t.(*relatedTab); ok && rt.res.ID() == r.ID() && rt.ns == row.Namespace && rt.name == row.Name {
			m.active, m.focus = i, focusMain
			return rt.load(m)
		}
	}
	t := &relatedTab{tabID: m.newID(), res: r, ns: row.Namespace, name: row.Name, lastRow: -1}
	m.addTab(t)
	return t.load(m)
}

func (t *relatedTab) load(m *Model) tea.Cmd {
	if m.client == nil {
		return nil
	}
	t.loading = true
	c, cat, id, r, ns, name := m.client, m.catalog, t.tabID, t.res, t.ns, t.name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		items, err := c.RelatedTo(ctx, cat, r, ns, name)
		return relatedMsg{tab: id, items: items, err: err}
	}
}

func (t *relatedTab) loaded(msg relatedMsg) {
	t.loading = false
	t.err = msg.err
	if msg.err != nil {
		return
	}
	var sel string
	if it := t.selected(); it != nil {
		sel = it.Label()
	}
	t.items = msg.items
	t.cursor = 0
	for i, it := range t.items {
		if it.Header == "" && it.Label() == sel {
			t.cursor = i
			break
		}
	}
	t.move(0)
}

func (t *relatedTab) selected() *kube.Related {
	if t.cursor < 0 || t.cursor >= len(t.items) || t.items[t.cursor].Header != "" {
		return nil
	}
	return &t.items[t.cursor]
}

// move moves the cursor by d lines, skipping section headers.
func (t *relatedTab) move(d int) {
	if len(t.items) == 0 {
		return
	}
	step := 1
	if d < 0 {
		step = -1
	}
	i := min(max(t.cursor+d, 0), len(t.items)-1)
	for i >= 0 && i < len(t.items) && t.items[i].Header != "" {
		i += step
	}
	if i < 0 || i >= len(t.items) {
		// went past the end over headers: search the other way
		i = min(max(t.cursor+d, 0), len(t.items)-1)
		for i >= 0 && i < len(t.items) && t.items[i].Header != "" {
			i -= step
		}
	}
	if i >= 0 && i < len(t.items) {
		t.cursor = i
	}
}

func (t *relatedTab) id() int       { return t.tabID }
func (t *relatedTab) title() string { return "related " + t.name }
func (t *relatedTab) close()        {}

func (t *relatedTab) boxTitle(m *Model) string {
	s := "Related · " + strings.ToLower(t.res.Kind) + "/" + t.name
	if t.ns != "" {
		s += " · " + t.ns
	}
	return s
}

// target is the resource and row of the selected line, if it can be acted on.
func (t *relatedTab) target(m *Model) (kube.Resource, kube.Row, bool) {
	it := t.selected()
	if it == nil || it.Res.Name == "" {
		return kube.Resource{}, kube.Row{}, false
	}
	r := it.Res
	if m.catalog != nil {
		if full, ok := m.catalog.Find(r.ID()); ok {
			r = full
		}
	}
	return r, kube.Row{Name: it.Name, Namespace: it.Namespace}, true
}

func (t *relatedTab) open(m *Model) tea.Cmd {
	it := t.selected()
	if it == nil {
		return nil
	}
	if it.Missing {
		return m.setStatus(it.Label()+" does not exist", true)
	}
	r, row, ok := t.target(m)
	if !ok {
		return m.setStatus(it.Kind+" is not served by this cluster", true)
	}
	if it.Depth == 0 {
		return m.openText(kindDescribe, r, row)
	}
	return m.defaultAction(r, row)
}

func (t *relatedTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	_, h := m.contentSize()
	page := max(h-relatedRowsY-1, 1)
	switch k.String() {
	case "up", "k":
		t.move(-1)
	case "down", "j":
		t.move(1)
	case "pgup", "ctrl+u":
		t.move(-page)
	case "pgdown", "ctrl+f":
		t.move(page)
	case "home", "g":
		t.cursor = 0
	case "end", "G":
		t.cursor = len(t.items) - 1
		t.move(0)
	case "enter":
		return true, t.open(m)
	case "R", "ctrl+r":
		return true, t.load(m)
	case "a", "m":
		if r, row, ok := t.target(m); ok {
			return true, m.openActionMenuFor(r, row, -1, -1)
		}
	case "r":
		if r, row, ok := t.target(m); ok && t.cursor != 0 {
			return true, m.openRelated(r, row)
		}
		return true, t.load(m)
	default:
		if r, row, ok := t.target(m); ok {
			if a := findAction(m, r, row, k.String()); a != nil {
				return true, m.runAction(*a, r, row)
			}
		}
		return false, nil
	}
	return true, nil
}

func (t *relatedTab) hints(m *Model) []string {
	return []string{keyHint("⏎", "open"), keyHint("r", "its relations"), keyHint("y", "yaml"),
		keyHint("a", "actions"), keyHint("R", "reload")}
}

var relatedHeaderIcons = map[string]string{
	"owned by": "↑", "owns": "↓", "uses": "→", "used by": "←", "selects": "→", "selected by": "←",
	"runs on": "→", "runs": "↓", "bound to": "→", "routes to": "→", "routed from": "←",
	"scaled by": "←", "scales": "→", "storage class": "→",
}

func (t *relatedTab) lines(m *Model, w, h int, focused bool) []string {
	t.buttons = []button{
		{label: "↻ reload", act: func(m *Model) tea.Cmd { return t.load(m) }},
		{label: "actions ▾", act: func(m *Model) tea.Cmd {
			if r, row, ok := t.target(m); ok {
				return m.openActionMenuFor(r, row, -1, -1)
			}
			return nil
		}},
	}
	bar, spans := renderButtons(t.buttons, 0)
	t.btnSpans = spans
	switch {
	case t.loading:
		bar += "  " + styleDim.Render("loading…")
	case t.err != nil:
		bar += "  " + styleErr.Render("⚠ "+kube.FirstLine(t.err.Error()))
	}
	out := []string{fit(bar, w)}
	rows := h - relatedRowsY
	if t.cursor < t.offset {
		t.offset = t.cursor
		// keep the section header of the first line in view
		if t.offset > 0 && t.items[t.offset-1].Header != "" {
			t.offset--
		}
	}
	if t.cursor >= t.offset+rows {
		t.offset = t.cursor - rows + 1
	}
	nameW := 0
	for _, it := range t.items {
		if it.Header == "" {
			nameW = max(nameW, it.Depth*2+ansi.StringWidth(it.Label()))
		}
	}
	nameW = min(nameW+2, w*2/3)
	for i := t.offset; i < len(t.items) && i < t.offset+rows; i++ {
		it := t.items[i]
		pad := strings.Repeat("  ", it.Depth)
		if it.Header != "" {
			icon := relatedHeaderIcons[it.Header]
			out = append(out, fit(styleDim.Render(pad[:max(len(pad)-2, 0)]+icon+" "+it.Header), w))
			continue
		}
		kind := styleYKey.Render(it.Kind)
		name := it.Name
		if it.Namespace != "" && it.Namespace != t.ns {
			name = it.Namespace + "/" + it.Name
		}
		label := pad + it.Kind + " " + name
		text := pad + kind + " " + name
		if it.Depth == 0 {
			text = pad + kind + " " + styleBold.Render(name)
		}
		gap := max(nameW-ansi.StringWidth(label), 1)
		status := it.Status
		st := styleDim
		switch {
		case it.Missing:
			st = styleErr
		case badStatus(status):
			st = styleErr
		case warnStatus(status):
			st = styleWarn
		}
		line := text + strings.Repeat(" ", gap) + st.Render(status)
		if i == t.cursor {
			plain := label + strings.Repeat(" ", gap) + status
			if focused {
				line = styleSelFocus.Render(fit(plain, w))
			} else {
				line = styleSelected.Render(fit(plain, w))
			}
		}
		out = append(out, fit(line, w))
	}
	if len(t.items) == 0 && !t.loading && t.err == nil {
		out = append(out, styleDim.Render(" nothing found"))
	}
	return out
}

func badStatus(s string) bool {
	l := strings.ToLower(s)
	for _, bad := range []string{"error", "crashloop", "failed", "backoff", "errimage", "oomkilled", "notready", "not found", "lost"} {
		if strings.Contains(l, bad) {
			return true
		}
	}
	return false
}

func warnStatus(s string) bool {
	l := strings.ToLower(s)
	for _, f := range strings.Fields(l) {
		if a, b, ok := strings.Cut(f, "/"); ok && a != b {
			return true
		}
	}
	for _, w := range []string{"pending", "terminating", "containercreating", "init:", "released"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

func (t *relatedTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		t.move(-3)
		return nil
	case tea.MouseButtonWheelDown:
		t.move(3)
		return nil
	}
	if e.Action != tea.MouseActionPress {
		return nil
	}
	if y == 0 {
		if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
			return t.buttons[i].act(m)
		}
		return nil
	}
	idx := t.offset + y - relatedRowsY
	if idx < 0 || idx >= len(t.items) || t.items[idx].Header != "" {
		return nil
	}
	t.cursor = idx
	switch e.Button {
	case tea.MouseButtonRight:
		if r, row, ok := t.target(m); ok {
			return m.openActionMenuFor(r, row, e.X, e.Y)
		}
	case tea.MouseButtonLeft:
		double := idx == t.lastRow && time.Since(t.lastClick) < 400*time.Millisecond
		t.lastClick, t.lastRow = time.Now(), idx
		if double {
			return t.open(m)
		}
	}
	return nil
}
