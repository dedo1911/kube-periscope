package ui

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// secretTab shows the data of a secret decoded from base64. Values are
// hidden until revealed (s), so that the screen can be shared.
type secretTab struct {
	tabID    int
	res      kube.Resource
	ns, name string

	values  []kube.SecretValue
	typ     string
	err     error
	loading bool
	reveal  bool

	text     []string
	gen      int
	v        viewer
	buttons  []button
	btnSpans [][2]int
}

type secretMsg struct {
	tab    int
	values []kube.SecretValue
	typ    string
	err    error
}

func (m *Model) openSecret(r kube.Resource, row kube.Row) tea.Cmd {
	for i, t := range m.tabs {
		if st, ok := t.(*secretTab); ok && st.ns == row.Namespace && st.name == row.Name {
			m.active, m.focus = i, focusMain
			return st.load(m)
		}
	}
	t := &secretTab{tabID: m.newID(), res: r, ns: row.Namespace, name: row.Name, v: newViewer()}
	m.addTab(t)
	return t.load(m)
}

func (t *secretTab) load(m *Model) tea.Cmd {
	if m.client == nil {
		return nil
	}
	t.loading = true
	c, id, ns, name := m.client, t.tabID, t.ns, t.name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		vs, typ, err := c.SecretData(ctx, ns, name)
		return secretMsg{tab: id, values: vs, typ: typ, err: err}
	}
}

func (t *secretTab) loaded(msg secretMsg) {
	t.loading = false
	t.err = msg.err
	if msg.err == nil {
		t.values, t.typ = msg.values, msg.typ
	}
	t.format()
}

// format renders the values as YAML-like text: "key: value", multi-line
// values as block scalars, binary ones and hidden ones as a placeholder.
func (t *secretTab) format() {
	t.text = formatSecret(t.values, t.typ, t.reveal)
	t.gen++
}

func formatSecret(values []kube.SecretValue, typ string, reveal bool) []string {
	out := []string{"# type: " + typ + " · " + plural(len(values), "key", "keys")}
	if !reveal && len(values) > 0 {
		out = append(out, "# values hidden: s shows them")
	}
	for _, v := range values {
		key := v.Key + ":"
		switch {
		case v.Binary:
			out = append(out, fmt.Sprintf("%s # <binary, %s>", key, plural(v.Size, "byte", "bytes")))
		case !reveal:
			out = append(out, fmt.Sprintf("%s %s # %s", key, strings.Repeat("•", min(max(v.Size, 3), 12)), plural(v.Size, "byte", "bytes")))
		case strings.Contains(strings.TrimRight(v.Value, "\n"), "\n"):
			ind := "|"
			if !strings.HasSuffix(v.Value, "\n") {
				ind = "|-"
			}
			out = append(out, key+" "+ind)
			for _, l := range strings.Split(strings.TrimRight(v.Value, "\n"), "\n") {
				out = append(out, "  "+l)
			}
		default:
			out = append(out, key+" "+v.Value)
		}
	}
	return out
}

func (t *secretTab) id() int       { return t.tabID }
func (t *secretTab) title() string { return "secret " + t.name }
func (t *secretTab) close()        {}

func (t *secretTab) boxTitle(m *Model) string {
	s := "Secret · " + t.name
	if t.ns != "" {
		s += " · " + t.ns
	}
	if t.reveal {
		s += " · revealed"
	}
	return s
}

func (t *secretTab) row() kube.Row { return kube.Row{Name: t.name, Namespace: t.ns} }

func (t *secretTab) toggle() {
	t.reveal = !t.reveal
	t.format()
}

// plainValues is the decoded data as text, for the clipboard.
func (t *secretTab) plainValues() string {
	var b strings.Builder
	for _, l := range formatSecret(t.values, t.typ, true)[1:] {
		b.WriteString(l + "\n")
	}
	return b.String()
}

func (t *secretTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	w, _ := m.contentSize()
	if t.v.searching {
		return t.v.key(k, t.text, w, t.gen)
	}
	switch k.String() {
	case "s", "D", "enter":
		t.toggle()
		return true, nil
	case "r", "ctrl+r":
		return true, t.load(m)
	case "ctrl+y":
		if !t.reveal {
			return true, m.setStatus("reveal the values first (s)", true)
		}
		return true, m.copyText(t.plainValues(), "decoded data of "+t.name)
	case "e":
		return true, m.openSecretEditor(t.res, t.row())
	case "y":
		return true, m.openEditor(t.res, t.row(), false)
	case "a", "m":
		return true, m.openActionMenuFor(t.res, t.row(), -1, -1)
	}
	return t.v.key(k, t.text, w, t.gen)
}

func (t *secretTab) hints(m *Model) []string {
	if t.v.searching {
		return []string{keyHint("enter", "find"), keyHint("esc", "cancel")}
	}
	show := "show values"
	if t.reveal {
		show = "hide values"
	}
	return []string{keyHint("s", show), keyHint("ctrl+y", "copy"), keyHint("/", "search"), keyHint("w", "wrap"),
		keyHint("r", "reload"), keyHint("e", "edit values"), keyHint("a", "actions")}
}

func (t *secretTab) lines(m *Model, w, h int, focused bool) []string {
	show := "show values"
	if t.reveal {
		show = "hide values"
	}
	t.buttons = []button{
		{label: show, on: t.reveal, act: func(m *Model) tea.Cmd { t.toggle(); return nil }},
		{label: "copy", act: func(m *Model) tea.Cmd {
			if !t.reveal {
				return m.setStatus("reveal the values first (s)", true)
			}
			return m.copyText(t.plainValues(), "decoded data of "+t.name)
		}},
		{label: "✎ edit values", act: func(m *Model) tea.Cmd { return m.openSecretEditor(t.res, t.row()) }},
		{label: "↻ reload", act: func(m *Model) tea.Cmd { return t.load(m) }},
		{label: "wrap", on: t.v.wrap, act: func(m *Model) tea.Cmd { t.v.wrap = !t.v.wrap; t.v.xoff = 0; return nil }},
		{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenuFor(t.res, t.row(), -1, -1) }},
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
	return append(out, t.v.render(t.text, w, h-1, t.gen, colorKeys)...)
}

func (t *secretTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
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
