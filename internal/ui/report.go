package ui

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// reportTab shows the incident report of an object as it will be shared: what
// is on screen is what is copied or saved. Nothing is sent anywhere.
type reportTab struct {
	tabID int
	res   kube.Resource
	row   kube.Row
	c     *kube.Client

	in     *kube.Incident
	noLogs bool
	doc    string
	text   []string // the lines of doc
	gen    int
	seq    int // of the last read asked for
	busy   bool
	err    error

	v        viewer
	buttons  []button
	btnSpans [][2]int
}

func (m *Model) openReport(r kube.Resource, row kube.Row) tea.Cmd {
	for i, t := range m.tabs {
		if rt, ok := t.(*reportTab); ok && rt.c == m.client && rt.res.ID() == r.ID() && rt.row.Key() == row.Key() {
			m.active, m.focus = i, focusMain
			return rt.load()
		}
	}
	t := &reportTab{tabID: m.newID(), res: r, row: row, c: m.client, v: newViewer()}
	t.v.wrap = true // it is to be read in full before it is shared
	m.addTab(t)
	return t.load()
}

func (t *reportTab) load() tea.Cmd {
	if t.c == nil {
		return nil
	}
	t.seq++
	t.busy = true
	seq, c, r, ns, name := t.seq, t.c, t.res, t.row.Namespace, t.row.Name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(45 * time.Second)
		defer cancel()
		in, err := c.Incident(ctx, r, ns, name)
		return cmdMsg{fn: func(*Model) tea.Cmd {
			if seq != t.seq {
				return nil // asked again meanwhile
			}
			t.busy, t.err = false, err
			if err == nil {
				t.in = in
				t.write()
			}
			return nil
		}}
	}
}

func (t *reportTab) write() {
	if t.in == nil {
		return
	}
	t.doc = t.in.Markdown(!t.noLogs)
	t.text = strings.Split(strings.TrimRight(t.doc, "\n"), "\n")
	t.gen++
}

func (t *reportTab) id() int       { return t.tabID }
func (t *reportTab) title() string { return "report " + t.row.Name }
func (t *reportTab) close()        {}

func (t *reportTab) boxTitle(*Model) string {
	return "Incident report · " + objName(t.res, t.row)
}

func (t *reportTab) toggleLogs(*Model) tea.Cmd {
	t.noLogs = !t.noLogs
	t.write()
	return nil
}

func (t *reportTab) copy(m *Model) tea.Cmd {
	if t.in == nil {
		return m.setStatus("the report is not ready yet", true)
	}
	// All of it, also while searching: the notes on what is missing belong to it.
	return m.copyText(t.doc, "the report: check it for credentials before sharing it")
}

var fileNameRe = regexp.MustCompile(`[^\w.-]+`)

func (t *reportTab) askSave(m *Model) tea.Cmd {
	if t.in == nil {
		return m.setStatus("the report is not ready yet", true)
	}
	doc := t.doc // as it is now on screen
	def := fmt.Sprintf("incident-%s-%s-%s.md", strings.ToLower(t.res.Kind), fileNameRe.ReplaceAllString(t.row.Name, "-"), t.in.At.Format("20060102-150405"))
	m.overlay = newPrompt("Save the report to file:", def, func(m *Model, path string) tea.Cmd {
		if path = strings.TrimSpace(path); path == "" {
			return m.setStatus("no file name given", true)
		}
		if err := savePrivate(expandHome(path), doc); err != nil {
			return m.errStatus(err)
		}
		return m.setStatus("report written to "+path+": check it for credentials before sharing it", false)
	})
	return nil
}

// savePrivate writes a new file that only the user can read.
func savePrivate(path, s string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(s); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (t *reportTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	w, _ := m.contentSize()
	if handled, cmd := t.v.key(k, t.text, w, t.gen); handled {
		return true, cmd
	}
	switch k.String() {
	case "r", "ctrl+r":
		return true, t.load()
	case "L":
		return true, t.toggleLogs(m)
	case "ctrl+y":
		return true, t.copy(m)
	case "ctrl+s", "S":
		return true, t.askSave(m)
	}
	return false, nil
}

func (t *reportTab) hints(*Model) []string {
	if t.v.searching {
		return []string{keyHint("enter", "find"), keyHint("esc", "cancel")}
	}
	logs := "leave the logs out"
	if t.noLogs {
		logs = "put the logs in"
	}
	return []string{keyHint("ctrl+y", "copy"), keyHint("ctrl+s", "save"), keyHint("L", logs),
		keyHint("/", "search"), keyHint("w", "wrap"), keyHint("r", "read again")}
}

func (t *reportTab) lines(m *Model, w, h int, focused bool) []string {
	t.buttons = []button{
		{label: "copy", act: t.copy},
		{label: "save…", act: t.askSave},
		{label: "logs", on: !t.noLogs, act: t.toggleLogs},
		{label: "wrap", on: t.v.wrap, act: func(*Model) tea.Cmd { t.v.wrap, t.v.xoff = !t.v.wrap, 0; return nil }},
		{label: "↻ read again", act: func(*Model) tea.Cmd { return t.load() }},
	}
	var bar string
	if t.v.searching {
		t.v.search.Width = max(min(w/2, 40), 10)
		bar, t.btnSpans = t.v.search.View(), nil
	} else {
		bar, t.btnSpans = renderButtons(t.buttons, 0)
	}
	switch {
	case t.busy:
		bar += "  " + styleDim.Render("reading…")
	case t.err != nil:
		bar += "  " + styleErr.Render("⚠ "+kube.FirstLine(t.err.Error()))
	}
	out := []string{fit(bar, w)}
	if t.in == nil {
		return out
	}
	out = append(out, fit(styleWarn.Render("! Read it before sharing: credentials are looked for, but some can be missed. Nothing is sent by Periscope."), w))
	return append(out, t.v.render(t.text, w, max(h-2, 1), t.gen, colorMarkdown)...)
}

func colorMarkdown(l string) string {
	if strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ") {
		return styleTitle.Render(l)
	}
	return l
}

func (t *reportTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if tea.MouseEvent(e).IsWheel() {
		t.v.mouse(e)
		return nil
	}
	if e.Action == tea.MouseActionPress && e.Button == tea.MouseButtonLeft && y == 0 {
		if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
			return t.buttons[i].act(m)
		}
	}
	return nil
}
