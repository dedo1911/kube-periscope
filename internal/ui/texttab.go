package ui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

type textKind int

const (
	kindYAML textKind = iota
	kindDescribe
)

func (k textKind) mode() string {
	if k == kindYAML {
		return "YAML"
	}
	return "DESCRIBE"
}

// textTab shows an object's YAML or its kubectl-describe output.
type textTab struct {
	tabID int
	kind  textKind
	res   kube.Resource
	ns    string
	name  string

	text    []string
	gen     int
	err     error
	loading bool
	loaded_ time.Time

	v        viewer
	buttons  []button
	btnSpans [][2]int
}

func newTextTab(m *Model, kind textKind, r kube.Resource, ns, name string) (*textTab, tea.Cmd) {
	t := &textTab{tabID: m.newID(), kind: kind, res: r, ns: ns, name: name, v: newViewer()}
	return t, t.load(m)
}

func (t *textTab) id() int { return t.tabID }

func (t *textTab) title() string {
	prefix := "yaml"
	if t.kind == kindDescribe {
		prefix = "describe"
	}
	return prefix + " " + t.name
}

func (t *textTab) boxTitle(m *Model) string {
	s := t.kind.mode() + " · " + strings.ToLower(t.res.Kind) + "/" + t.name
	if t.ns != "" {
		s += " · " + t.ns
	}
	return s
}

func (t *textTab) load(m *Model) tea.Cmd {
	if m.client == nil {
		return nil
	}
	t.loading = true
	c, id, kind, r, ns, name := m.client, t.tabID, t.kind, t.res, t.ns, t.name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		var s string
		var err error
		if kind == kindYAML {
			s, err = c.YAML(ctx, r, ns, name)
		} else {
			s, err = c.Describe(ctx, r, ns, name)
		}
		return textMsg{tab: id, text: s, err: err}
	}
}

func (t *textTab) loaded(s string, err error) {
	t.loading = false
	t.err = err
	if err == nil {
		t.text = strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\t", "    "), "\n"), "\n")
		t.gen++
		t.loaded_ = time.Now()
	}
}

func (t *textTab) close() {}

func (t *textTab) row() kube.Row { return kube.Row{Name: t.name, Namespace: t.ns} }

func (t *textTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	w, _ := m.contentSize()
	if handled, cmd := t.v.key(k, t.text, w, t.gen); handled {
		return true, cmd
	}
	switch k.String() {
	case "r", "ctrl+r":
		return true, t.load(m)
	case "e":
		return true, m.edit(t.res, t.row())
	case "y":
		if t.kind == kindDescribe {
			return true, m.openText(kindYAML, t.res, t.row())
		}
	case "d":
		if t.kind == kindYAML {
			return true, m.openText(kindDescribe, t.res, t.row())
		}
	case "a", "m":
		return true, m.openActionMenuFor(t.res, t.row(), -1, -1)
	}
	return false, nil
}

func (t *textTab) hints(m *Model) []string {
	if t.v.searching {
		return []string{keyHint("enter", "find"), keyHint("esc", "cancel")}
	}
	h := []string{keyHint("/", "search")}
	if t.v.query != "" {
		h = append(h, keyHint("n/N", "next/prev"))
	}
	h = append(h, keyHint("w", "wrap"), keyHint("r", "reload"))
	if !m.opts.ReadOnly {
		h = append(h, keyHint("e", "edit"))
	}
	if t.kind == kindYAML {
		h = append(h, keyHint("d", "describe"))
	} else {
		h = append(h, keyHint("y", "yaml"))
	}
	return append(h, keyHint("a", "actions"))
}

func (t *textTab) lines(m *Model, w, h int, focused bool) []string {
	t.buttons = []button{
		{label: "↻ reload", act: func(m *Model) tea.Cmd { return t.load(m) }},
		{label: "wrap", on: t.v.wrap, act: func(m *Model) tea.Cmd { t.v.wrap = !t.v.wrap; t.v.xoff = 0; return nil }},
		{label: "/ " + orDefault(t.v.query, "search"), on: t.v.query != "", act: func(m *Model) tea.Cmd {
			t.v.searching = true
			return t.v.search.Focus()
		}},
	}
	if !m.opts.ReadOnly {
		t.buttons = append(t.buttons, button{label: "✎ edit", act: func(m *Model) tea.Cmd { return m.edit(t.res, t.row()) }})
	}
	other := "describe"
	if t.kind == kindDescribe {
		other = "yaml"
	}
	t.buttons = append(t.buttons,
		button{label: other, act: func(m *Model) tea.Cmd {
			if t.kind == kindDescribe {
				return m.openText(kindYAML, t.res, t.row())
			}
			return m.openText(kindDescribe, t.res, t.row())
		}},
		button{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenuFor(t.res, t.row(), -1, -1) }},
	)
	var bar string
	if t.v.searching {
		t.v.search.Width = max(min(w/2, 40), 10)
		bar = t.v.search.View()
		t.btnSpans = nil
	} else {
		bar, t.btnSpans = renderButtons(t.buttons, 0)
	}
	switch {
	case t.loading:
		bar += "  " + styleDim.Render("loading…")
	case t.err != nil:
		bar += "  " + styleErr.Render("⚠ "+firstLine(t.err.Error()))
	}
	out := []string{fit(bar, w)}
	if t.text == nil {
		return out
	}
	color := colorKeys
	out = append(out, t.v.render(t.text, w, h-1, t.gen, color)...)
	return out
}

func (t *textTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if tea.MouseEvent(e).IsWheel() {
		t.v.mouse(e)
		return nil
	}
	if e.Action != tea.MouseActionPress {
		return nil
	}
	if y == 0 {
		if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
			return t.buttons[i].act(m)
		}
	}
	if e.Button == tea.MouseButtonRight {
		return m.openActionMenuFor(t.res, t.row(), e.X, e.Y)
	}
	return nil
}
