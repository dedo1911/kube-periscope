package ui

import (
	"context"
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

func (t *textTab) mode() string {
	if t.loader != nil {
		return t.customMode
	}
	return t.kind.mode()
}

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

	// custom content (helm values, alerts, ...): no edit/describe/yaml
	loader      func(ctx context.Context) (string, error)
	customTitle string
	customMode  string
}

// openCustomText opens (or refreshes) a read-only text tab with content
// from loader.
func (m *Model) openCustomText(title, mode string, loader func(ctx context.Context) (string, error)) tea.Cmd {
	for i, t := range m.tabs {
		if tt, ok := t.(*textTab); ok && tt.loader != nil && tt.customTitle == title {
			m.active = i
			m.focus = focusMain
			tt.loader = loader
			return tt.load(m)
		}
	}
	t := &textTab{tabID: m.newID(), loader: loader, customTitle: title, customMode: mode, v: newViewer()}
	t.v.wrap = m.state.TextWrap
	m.addTab(t)
	return t.load(m)
}

func newTextTab(m *Model, kind textKind, r kube.Resource, ns, name string) (*textTab, tea.Cmd) {
	t := &textTab{tabID: m.newID(), kind: kind, res: r, ns: ns, name: name, v: newViewer()}
	t.v.wrap = m.state.TextWrap
	return t, t.load(m)
}

func (t *textTab) id() int { return t.tabID }

func (t *textTab) title() string {
	if t.loader != nil {
		return t.customTitle
	}
	prefix := "yaml"
	if t.kind == kindDescribe {
		prefix = "describe"
	}
	return prefix + " " + t.name
}

func (t *textTab) boxTitle(m *Model) string {
	if t.loader != nil {
		return t.customMode + " · " + t.customTitle
	}
	s := t.kind.mode() + " · " + strings.ToLower(t.res.Kind) + "/" + t.name
	if t.ns != "" {
		s += " · " + t.ns
	}
	return s
}

func (t *textTab) load(m *Model) tea.Cmd {
	if t.loader != nil {
		t.loading = true
		id, loader := t.tabID, t.loader
		return func() tea.Msg {
			ctx, cancel := contextTimeout(60 * time.Second)
			defer cancel()
			s, err := loader(ctx)
			return textMsg{tab: id, text: s, err: err}
		}
	}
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
	wrap := t.v.wrap
	if handled, cmd := t.v.key(k, t.text, w, t.gen); handled {
		if t.v.wrap != wrap {
			m.state.TextWrap = t.v.wrap
		}
		return true, cmd
	}
	switch k.String() {
	case "r", "ctrl+r":
		return true, t.load(m)
	case "ctrl+y":
		return true, m.copyLines(t.text, t.v.query)
	}
	if t.loader != nil {
		return false, nil
	}
	switch k.String() {
	case "e":
		return true, m.openEditor(t.res, t.row(), true)
	case "y":
		if t.kind == kindDescribe {
			return true, m.openEditor(t.res, t.row(), false)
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
	h = append(h, keyHint("w", "wrap"), keyHint("r", "reload"), keyHint("ctrl+y", "copy"))
	if t.loader != nil {
		return h
	}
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
		{label: "wrap", on: t.v.wrap, act: func(m *Model) tea.Cmd { t.v.wrap = !t.v.wrap; t.v.xoff = 0; m.state.TextWrap = t.v.wrap; return nil }},
		{label: "/ " + orDefault(t.v.query, "search"), on: t.v.query != "", act: func(m *Model) tea.Cmd {
			t.v.searching = true
			return t.v.search.Focus()
		}},
	}
	if t.loader != nil {
		// custom content: reload, wrap and search only
	} else if !m.opts.ReadOnly {
		t.buttons = append(t.buttons, button{label: "✎ edit", act: func(m *Model) tea.Cmd { return m.openEditor(t.res, t.row(), true) }})
	}
	other := "describe"
	if t.kind == kindDescribe {
		other = "yaml"
	}
	if t.loader == nil {
		t.buttons = append(t.buttons,
			button{label: other, act: func(m *Model) tea.Cmd {
				if t.kind == kindDescribe {
					return m.openEditor(t.res, t.row(), false)
				}
				return m.openText(kindDescribe, t.res, t.row())
			}},
			button{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenuFor(t.res, t.row(), -1, -1) }},
		)
	}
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
		bar += "  " + styleErr.Render("⚠ "+kube.FirstLine(t.err.Error()))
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
	if e.Button == tea.MouseButtonRight && t.loader == nil {
		return m.openActionMenuFor(t.res, t.row(), e.X, e.Y)
	}
	return nil
}
