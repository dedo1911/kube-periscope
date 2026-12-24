package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// Intervals between refreshes, until the user chooses others.
const (
	dashInterval     = 30 * time.Second
	overviewInterval = 10 * time.Second
)

// dashLine is a line of a dashboard; act, when set, runs on enter/click.
type dashLine struct {
	text string
	act  func(m *Model) tea.Cmd
	keys []lineKey // more actions on the line
	wrap bool      // a long text goes on in the next lines instead of being cut
}

type lineKey struct {
	key, label string
	act        func(m *Model) tea.Cmd
}

type dashSection struct {
	title string
	lines []dashLine
}

// dashEnv is what a dashboard loader may use (read in a goroutine).
type dashEnv struct {
	c       *kube.Client
	catalog *kube.Catalog
	prom    *metrics.Prometheus
	ns      string
	opts    map[string]string // dashboard-specific options (window, grouping)
}

type dashLoader func(ctx context.Context, env dashEnv) ([]dashSection, error)

type dashMsg struct {
	tab      int
	sections []dashSection
	err      error
}

// dashTab shows a dashboard: sections of lines, some clickable, refreshed
// periodically.
type dashTab struct {
	refresher
	tabID    int
	dashKey  string
	name     string
	load     dashLoader
	opts     map[string]string
	optBtns  func(t *dashTab) []button // extra toolbar buttons
	sections []dashSection
	err      error
	updated  time.Time
	obj      *dashObj // the object it is about, nil: none
	onClose  func()   // runs when the tab is closed (stops a read in progress)

	flatW    int // width the lines were wrapped to
	flat     []dashLine
	cursor   int // index into flat, -1: none
	offset   int
	buttons  []button
	btnSpans [][2]int
	lastH    int
}

func (m *Model) openDash(key, name string, load dashLoader, optBtns func(t *dashTab) []button, opts map[string]string) tea.Cmd {
	for i, t := range m.tabs {
		if d, ok := t.(*dashTab); ok && d.dashKey == key {
			m.active = i
			m.focus = focusMain
			return refetch(m, d)
		}
	}
	if opts == nil {
		opts = map[string]string{}
	}
	d := &dashTab{tabID: m.newID(), dashKey: key, name: name, load: load, optBtns: optBtns, opts: opts, cursor: -1,
		refresher: refresher{kind: key, def: dashInterval}}
	if key == "overview" {
		d.def = overviewInterval
	}
	if strings.HasPrefix(key, "whocan:") || strings.HasPrefix(key, "subject:") || strings.HasPrefix(key, "image:") || strings.HasPrefix(key, "scan:") || key == permissionsView || key == deprecationsView {
		d.def = 0 // roles change rarely, and all of them are read; so are the objects and releases of deprecations
	}
	m.addTab(d)
	if !m.promChecked {
		return tea.Batch(m.discoverProm(), d.fetch(m))
	}
	return d.fetch(m)
}

func (d *dashTab) fetch(m *Model) tea.Cmd {
	if m.client == nil || !d.begin() {
		return nil
	}
	opts := map[string]string{}
	for k, v := range d.opts {
		opts[k] = v
	}
	env := dashEnv{c: m.client, catalog: m.catalog, prom: m.prom, ns: m.ns, opts: opts}
	id, load := d.tabID, d.load
	return func() tea.Msg {
		ctx, cancel := contextTimeout(45 * time.Second)
		defer cancel()
		secs, err := load(ctx, env)
		return dashMsg{tab: id, sections: secs, err: err}
	}
}

func (d *dashTab) apply(m *Model, msg dashMsg) tea.Cmd {
	stale, cmd := end(m, d)
	if stale {
		return cmd
	}
	d.err = msg.err
	if msg.sections != nil || msg.err == nil {
		d.sections = msg.sections
		d.updated = time.Now()
	}
	d.flatten()
	return cmd
}

func (d *dashTab) flatten() {
	d.flat = d.flat[:0]
	for i, s := range d.sections {
		if i > 0 {
			d.flat = append(d.flat, dashLine{})
		}
		d.flat = append(d.flat, dashLine{text: styleTitle.Render(s.title)})
		if len(s.lines) == 0 {
			d.flat = append(d.flat, dashLine{text: styleDim.Render("  nothing to show")})
		}
		for _, l := range s.lines {
			if !l.wrap || d.flatW < 20 || ansi.StringWidth(l.text)+2 <= d.flatW {
				d.flat = append(d.flat, dashLine{text: "  " + l.text, act: l.act, keys: l.keys})
				continue
			}
			for i, w := range strings.Split(ansi.Wrap(l.text, d.flatW-6, " "), "\n") {
				if i == 0 {
					d.flat = append(d.flat, dashLine{text: "  " + w, act: l.act, keys: l.keys})
				} else {
					d.flat = append(d.flat, dashLine{text: "      " + w})
				}
			}
		}
	}
	if d.cursor >= len(d.flat) {
		d.cursor = -1
	}
}

func (d *dashTab) id() int       { return d.tabID }
func (d *dashTab) title() string { return d.name }
func (d *dashTab) close() {
	if d.onClose != nil {
		d.onClose()
	}
}

func (d *dashTab) boxTitle(m *Model) string {
	s := d.name
	if !d.updated.IsZero() {
		s += " · updated " + d.updated.Format("15:04:05")
	}
	return s
}

// moveCursor goes to the next/previous actionable line.
func (d *dashTab) moveCursor(dir int) {
	i := d.cursor
	for range d.flat {
		i += dir
		if i < 0 || i >= len(d.flat) {
			return
		}
		if d.flat[i].act != nil {
			d.cursor = i
			if d.cursor < d.offset {
				d.offset = d.cursor
			}
			if d.lastH > 0 && d.cursor >= d.offset+d.lastH {
				d.offset = d.cursor - d.lastH + 1
			}
			return
		}
	}
}

// lineKeys are the extra actions of the line under the cursor.
func (d *dashTab) lineKeys() []lineKey {
	if d.cursor < 0 || d.cursor >= len(d.flat) {
		return nil
	}
	return d.flat[d.cursor].keys
}

func (d *dashTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	for _, dk := range d.lineKeys() {
		if dk.key == k.String() {
			return true, dk.act(m)
		}
	}
	if d.obj != nil {
		if ok, cmd := d.objectKey(m, k.String()); ok {
			return true, cmd
		}
	}
	switch k.String() {
	case "up", "k":
		d.moveCursor(-1)
	case "down", "j":
		d.moveCursor(1)
	case "pgup":
		d.offset = max(d.offset-d.lastH, 0)
	case "pgdown":
		d.offset = min(d.offset+d.lastH, max(len(d.flat)-d.lastH, 0))
	case "home", "g":
		d.offset, d.cursor = 0, -1
	case "enter":
		if d.cursor >= 0 && d.cursor < len(d.flat) && d.flat[d.cursor].act != nil {
			return true, d.flat[d.cursor].act(m)
		}
	case "r", "ctrl+r":
		return true, d.fetch(m)
	case "i":
		return true, pickRefresh(m, d)
	default:
		return false, nil
	}
	return true, nil
}

func (d *dashTab) hints(m *Model) []string {
	if d.obj != nil {
		return d.objectHints(m)
	}
	h := []string{keyHint("↑↓", "select"), keyHint("⏎", "open")}
	for _, dk := range d.lineKeys() {
		h = append(h, keyHint(dk.key, dk.label))
	}
	return append(h, keyHint("r", "refresh"), keyHint("i", "auto-refresh"))
}

func (d *dashTab) lines(m *Model, w, h int, focused bool) []string {
	d.buttons = nil
	if d.optBtns != nil {
		d.buttons = append(d.buttons, d.optBtns(d)...)
	}
	d.buttons = append(d.buttons, refreshButtons(m, d)...)
	bar, spans := renderButtons(d.buttons, 0)
	d.btnSpans = spans
	switch {
	case d.busy && d.sections == nil:
		bar += "  " + styleDim.Render("loading…")
	case d.err != nil:
		bar += "  " + styleErr.Render("⚠ "+kube.FirstLine(d.err.Error()))
	case d.busy:
		bar += "  " + styleDim.Render("refreshing…")
	}
	if w != d.flatW {
		d.flatW = w
		d.flatten()
	}
	out := []string{fit(bar, w), ""}
	listH := max(h-2, 1)
	d.lastH = listH
	d.offset = min(d.offset, max(len(d.flat)-listH, 0))
	for i := d.offset; i < len(d.flat) && i < d.offset+listH; i++ {
		l := d.flat[i]
		text := l.text
		if i == d.cursor && focused {
			text = styleSelFocus.Render(fit(ansi.Strip(text), w))
		} else if i == d.cursor {
			text = styleSelected.Render(fit(ansi.Strip(text), w))
		}
		out = append(out, fit(text, w))
	}
	return out
}

func (d *dashTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		d.offset = max(d.offset-3, 0)
		return nil
	case tea.MouseButtonWheelDown:
		d.offset = min(d.offset+3, max(len(d.flat)-d.lastH, 0))
		return nil
	}
	if e.Action == tea.MouseActionPress && e.Button == tea.MouseButtonRight && d.obj != nil {
		return m.openActionMenuFor(d.obj.res, d.obj.row, e.X, e.Y)
	}
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft {
		return nil
	}
	if y == 0 {
		if i := hit(d.btnSpans, x); i >= 0 && i < len(d.buttons) {
			return d.buttons[i].act(m)
		}
		return nil
	}
	idx := d.offset + y - 2
	if idx >= 0 && idx < len(d.flat) && d.flat[idx].act != nil {
		d.cursor = idx
		return d.flat[idx].act(m)
	}
	return nil
}

// ---- helpers for dashboards ------------------------------------------------------

// openObject returns an action opening an object: the overview of a pod or
// workload, the describe view of any other.
func openObject(r kube.Resource, ns, name string) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd { return m.openRow(r, kube.Row{Name: name, Namespace: ns}) }
}

func (m *Model) openRow(r kube.Resource, row kube.Row) tea.Cmd {
	if r.HasPods() || row.Deleting {
		return m.openObjectOverview(r, row)
	}
	return m.openText(kindDescribe, r, row)
}

// openListOf returns an action opening the list of a resource.
func openListOf(r kube.Resource) func(m *Model) tea.Cmd {
	return func(m *Model) tea.Cmd {
		m.openList(r, false)
		m.sidebar.reveal(r)
		return nil
	}
}

// kv aligns a label and a value.
func kv(label, value string) string { return fmt.Sprintf("%-22s %s", label, value) }

func okBad(ok bool, s string) string {
	if ok {
		return styleOK.Render(s)
	}
	return styleErr.Render(s)
}

func trunc(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if ansi.StringWidth(s) > n {
		return ansi.Truncate(s, n, "…")
	}
	return s
}
