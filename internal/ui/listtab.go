package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// column is a displayed column: a table cell, the namespace, or a metric.
type column struct {
	name    string
	cell    func(r kube.Row) string
	sortKey func(r kube.Row) float64 // numeric sort, nil: natural string sort
	// containers, if it returns any, are drawn as squares in place of the
	// cell, which is still what sorting and filtering use.
	containers func(r kube.Row) []kube.ContainerState
}

// width is the natural width of the column's value for r.
func (c column) width(r kube.Row) int {
	if c.containers != nil {
		if cs := c.containers(r); len(cs) > 0 {
			return 2*len(cs) - 1
		}
	}
	return ansi.StringWidth(c.cell(r))
}

// containerSquares draws one square per container, colored by state and
// separated by spaces, in w cells. base is the style of the row.
func containerSquares(cs []kube.ContainerState, w int, base lipgloss.Style) string {
	more := 2*len(cs)-1 > w
	if more {
		cs = cs[:max((w-1)/2, 0)] // room for "…"
	}
	var b strings.Builder
	n := 0
	for i, c := range cs {
		col := colWarn
		switch c {
		case kube.ContainerRunning:
			col = colOK
		case kube.ContainerFailed:
			col = colErr
		case kube.ContainerTerminated:
			col = colDim
		}
		b.WriteString(base.Foreground(col).Render("■"))
		n++
		if more || i < len(cs)-1 {
			b.WriteString(base.Render(" "))
			n++
		}
	}
	if more {
		b.WriteString(base.Render("…"))
		n++
	}
	if n < w {
		b.WriteString(base.Render(strings.Repeat(" ", w-n)))
	}
	return b.String()
}

// listTab is a live list of one resource, as in Lens's resource views.
type listTab struct {
	tabID    int
	res      kube.Resource
	ns       string
	watcher  *kube.Watcher
	watch    int    // counts the watches: what an older one sent is dropped
	fieldSel string // only the objects matching it (the events of one object)
	scope    string // what fieldSel selects, for the title ("pod/web-1")

	table   *kube.Table
	metrics map[string]kube.Usage
	err     error
	polling bool // not watched: read again every few seconds
	updated time.Time

	cols    []column
	rows    []int // indexes into table.Rows, filtered and sorted
	cursor  int
	offset  int
	marked  map[string]string // rows marked for a bulk action: key → UID
	selKey  string            // key of the selected row, kept across updates
	sortCol string
	desc    bool
	wide    bool
	prefKey string // the kind of list, for its saved preferences
	xoff    int    // horizontal scroll, in cells
	maxX    int    // largest useful xoff, from the last render

	filter    textinput.Model
	filtering bool
	filterErr error // what is wrong with the text of the filter

	btnSpans [][2]int
	buttons  []button
	extra    []button                // tab-specific buttons shown before the standard ones
	toolbar  func(m *Model) []button // buttons shown after the standard ones

	source    func(f *lineFilter) *kube.Table      // makes the rows that pass the filter, instead of filtering those of table
	number    func(r kube.Row, column int) float64 // sorts the columns of numbers, instead of reading their cells
	headSpans [][2]int
	lastClick time.Time
	lastRow   int
}

// List layout (content rows): 0 toolbar, 1 column header, >=2 rows.
const listRowsY = 2

func newListFilter() textinput.Model {
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter"
	ti.PromptStyle = styleAccent
	ti.PlaceholderStyle = styleDim
	return ti
}

func newListTab(m *Model, r kube.Resource) *listTab {
	l := &listTab{tabID: m.newID(), res: r, filter: newListFilter(), sortCol: "", lastRow: -1}
	if r.Is("", "events") {
		l.sortCol, l.desc = "Last Seen", false
	}
	m.applySavedSort("list:"+r.ID(), l)
	l.retarget(m, m.ns)
	return l
}

func (l *listTab) id() int { return l.tabID }
func (l *listTab) title() string {
	if l.scope != "" {
		return "events " + l.scope
	}
	return l.res.Display()
}

func (l *listTab) boxTitle(m *Model) string {
	t := l.res.Display()
	if l.scope != "" {
		t += " · " + l.scope
	} else if l.res.Namespaced {
		if l.ns == "" {
			t += " · all namespaces"
		} else {
			t += " · " + l.ns
		}
	}
	if l.table != nil {
		if len(l.rows) != len(l.table.Rows) {
			t += fmt.Sprintf(" · %d/%d", len(l.rows), len(l.table.Rows))
		} else {
			t += fmt.Sprintf(" · %d", len(l.table.Rows))
		}
	}
	if n := len(l.marked); n > 0 {
		t += fmt.Sprintf(" · %d marked", n)
	}
	return t
}

// retarget (re)starts the watch for namespace ns.
func (l *listTab) retarget(m *Model, ns string) {
	if l.watcher != nil {
		l.watcher.Stop()
		l.watcher = nil
		l.watch++ // an update it was already sending is dropped
	}
	if !l.res.Namespaced {
		ns = ""
	}
	l.ns = ns
	l.table, l.err, l.metrics = nil, nil, nil
	l.rows, l.marked = nil, nil
	if m.client == nil {
		return
	}
	id, watch, send := l.tabID, l.watch, m.send
	l.watcher = m.client.WatchSelected(l.res, ns, l.fieldSel, func(u kube.Update) {
		send(listUpdateMsg{tab: id, watch: watch, u: u})
	})
}

func (l *listTab) close() {
	if l.watcher != nil {
		l.watcher.Stop()
	}
}

func (l *listTab) apply(u kube.Update) {
	l.err = u.Err
	if u.Table != nil {
		l.table = u.Table
		l.pruneMarks()
		l.updated = time.Now()
	}
	l.metrics, l.polling = u.Metrics, u.Polling
	l.buildColumns()
	l.refresh()
}

func (l *listTab) buildColumns() {
	if l.table == nil {
		l.cols = nil
		return
	}
	var cols []column
	if l.res.Namespaced && l.ns == "" {
		cols = append(cols, column{name: "Namespace", cell: func(r kube.Row) string { return r.Namespace }})
	}
	for i, c := range l.table.Columns {
		if c.Priority > 0 && !l.wide {
			continue
		}
		i := i
		col := column{name: c.Name, cell: func(r kube.Row) string {
			if i < len(r.Cells) {
				return r.Cells[i]
			}
			return ""
		}}
		if c.Name == "Update" && isImages(l.res) {
			cell := col.cell
			col.sortKey = func(r kube.Row) float64 { return versionRank(cell(r)) }
		}
		if c.Name == "Ready" && l.res.Is("", "pods") {
			col.containers = func(r kube.Row) []kube.ContainerState { return r.Containers }
		}
		if durationColumn(c.Name) && c.Name != "Age" {
			col.sortKey = func(r kube.Row) float64 {
				if i < len(r.Cells) {
					return parseHumanDuration(r.Cells[i])
				}
				return 0
			}
		} else if c.Name == "Age" {
			col.cell = func(r kube.Row) string {
				if r.Created.IsZero() && i < len(r.Cells) {
					return r.Cells[i]
				}
				return age(r.Created)
			}
			col.sortKey = func(r kube.Row) float64 { return -float64(r.Created.Unix()) }
		} else if c.Type == "integer" || c.Type == "number" {
			col.sortKey = func(r kube.Row) float64 {
				if l.number != nil {
					return l.number(r, i)
				}
				if i < len(r.Cells) {
					return quantityValue(r.Cells[i])
				}
				return 0
			}
		}
		cols = append(cols, col)
	}
	if l.metrics != nil && isVolume(l.res) {
		cols = append(cols, l.volumeColumns()...)
	} else if l.metrics != nil {
		mt := l.metrics
		get := func(r kube.Row) (kube.Usage, bool) {
			u, ok := mt[r.Key()]
			return u, ok
		}
		cols = append(cols,
			column{name: "CPU", cell: func(r kube.Row) string {
				if u, ok := get(r); ok {
					return kube.FormatCPU(u.CPUMilli)
				}
				return "-"
			}, sortKey: func(r kube.Row) float64 { u, _ := get(r); return float64(u.CPUMilli) }},
		)
		if l.res.Is("", "nodes") {
			cols = append(cols, column{name: "CPU%", cell: func(r kube.Row) string {
				u, _ := get(r)
				return kube.Percent(u.CPUMilli, u.CPUCapMilli)
			}, sortKey: func(r kube.Row) float64 {
				u, _ := get(r)
				if u.CPUCapMilli == 0 {
					return 0
				}
				return float64(u.CPUMilli) / float64(u.CPUCapMilli)
			}})
		}
		cols = append(cols, column{name: "Memory", cell: func(r kube.Row) string {
			if u, ok := get(r); ok {
				return kube.FormatMem(u.MemBytes)
			}
			return "-"
		}, sortKey: func(r kube.Row) float64 { u, _ := get(r); return float64(u.MemBytes) }})
		if l.res.Is("", "nodes") {
			cols = append(cols, column{name: "MEM%", cell: func(r kube.Row) string {
				u, _ := get(r)
				return kube.Percent(u.MemBytes, u.MemCapBytes)
			}, sortKey: func(r kube.Row) float64 {
				u, _ := get(r)
				if u.MemCapBytes == 0 {
					return 0
				}
				return float64(u.MemBytes) / float64(u.MemCapBytes)
			}})
		}
	}
	l.cols = cols
}

// refresh recomputes the visible rows (filter + sort), keeping the selection.
func (l *listTab) refresh() {
	if l.table == nil {
		l.rows = nil
		return
	}
	var f *lineFilter
	f, l.filterErr = parseFilter(l.filter.Value(), true)
	if l.source != nil {
		l.table = l.source(f)
	}
	l.rows = l.rows[:0]
	for i, r := range l.table.Rows {
		if l.source == nil && !f.match(r.Namespace+" "+strings.Join(r.Cells, " "), r.Labels) {
			continue
		}
		l.rows = append(l.rows, i)
	}
	var sc *column
	for i := range l.cols {
		if l.cols[i].name == l.sortCol {
			sc = &l.cols[i]
		}
	}
	rows := l.table.Rows
	if sc != nil {
		sort.SliceStable(l.rows, func(a, b int) bool {
			ra, rb := rows[l.rows[a]], rows[l.rows[b]]
			var less, eq bool
			if sc.sortKey != nil {
				ka, kb := sc.sortKey(ra), sc.sortKey(rb)
				less, eq = ka < kb, ka == kb
			} else {
				ca, cb := sc.cell(ra), sc.cell(rb)
				less, eq = naturalLess(ca, cb), ca == cb
			}
			if eq {
				return naturalLess(ra.Key(), rb.Key())
			}
			if l.desc {
				return !less
			}
			return less
		})
	} else if l.res.Namespaced && l.ns == "" {
		sort.SliceStable(l.rows, func(a, b int) bool {
			return naturalLess(rows[l.rows[a]].Key(), rows[l.rows[b]].Key())
		})
	}
	// restore selection
	l.cursor = min(l.cursor, max(len(l.rows)-1, 0))
	if l.selKey != "" {
		for i, ri := range l.rows {
			if rows[ri].Key() == l.selKey {
				l.cursor = i
				break
			}
		}
	}
	l.remember()
}

func (l *listTab) remember() {
	if r := l.selected(); r != nil {
		l.selKey = r.Key()
	}
}

func (l *listTab) selected() *kube.Row {
	if l.table == nil || l.cursor < 0 || l.cursor >= len(l.rows) {
		return nil
	}
	return &l.table.Rows[l.rows[l.cursor]]
}

func (l *listTab) move(d int) {
	l.cursor = min(max(l.cursor+d, 0), max(len(l.rows)-1, 0))
	l.remember()
}

func (l *listTab) setSort(name string) {
	if l.sortCol == name {
		l.desc = !l.desc
	} else {
		l.sortCol, l.desc = name, false
	}
	l.refresh()
}

func (l *listTab) cycleSort() {
	if len(l.cols) == 0 {
		return
	}
	idx := -1
	for i, c := range l.cols {
		if c.name == l.sortCol {
			idx = i
		}
	}
	l.sortCol, l.desc = l.cols[(idx+1)%len(l.cols)].name, false
	l.refresh()
}

func (l *listTab) toggleWide(m *Model) {
	l.wide = !l.wide
	m.state.Wide[l.prefKey] = l.wide
	l.buildColumns()
	l.refresh()
}

func (l *listTab) startFilter() tea.Cmd {
	l.filtering = true
	return l.filter.Focus()
}

func (l *listTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if l.filtering {
		switch k.String() {
		case "esc":
			l.filtering = false
			l.filter.Blur()
			l.filter.SetValue("")
			l.refresh()
		case "enter":
			l.filtering = false
			l.filter.Blur()
		case "up", "ctrl+p":
			l.move(-1)
		case "down", "ctrl+n":
			l.move(1)
		default:
			var cmd tea.Cmd
			l.filter, cmd = l.filter.Update(k)
			l.cursor = 0
			l.refresh()
			return true, cmd
		}
		return true, nil
	}
	_, h := m.contentSize()
	page := max(h-listRowsY-1, 1)
	switch k.String() {
	case "up", "k":
		l.move(-1)
	case "down", "j":
		l.move(1)
	case "pgup", "ctrl+u":
		l.move(-page)
	case "pgdown", "ctrl+f":
		l.move(page)
	case "home", "g":
		l.move(-len(l.rows))
	case "end", "G":
		l.move(len(l.rows))
	case "/":
		return true, l.startFilter()
	case " ":
		l.toggleMark()
	case "ctrl+a":
		l.markAll()
	case "esc":
		if len(l.marked) > 0 {
			l.marked = nil
			return true, nil
		}
		if l.filter.Value() != "" {
			l.filter.SetValue("")
			l.refresh()
			return true, nil
		}
		return false, nil
	case "left":
		l.xoff = max(l.xoff-8, 0)
	case "right":
		l.xoff = min(l.xoff+8, l.maxX)
	case "w":
		l.toggleWide(m)
	case "N":
		if m.catalog != nil {
			if r, ok := m.catalog.Find(l.res.ID()); ok {
				return true, m.newResource(r)
			}
		}
	case "o":
		l.cycleSort()
	case "O":
		l.desc = !l.desc
		l.refresh()
	case "a", "m":
		return true, m.openActionMenu(l, -1, -1)
	case "enter":
		if r := l.selected(); r != nil {
			return true, m.defaultAction(l.res, *r)
		}
	default:
		if r := l.selected(); r != nil {
			if a := findAction(m, l.res, *r, k.String()); a != nil {
				if _, bulk := bulkActions[a.id]; bulk && len(l.marked) > 0 {
					return true, m.runBulk(l, a.id)
				}
				return true, m.runAction(*a, l.res, *r)
			}
		}
		return false, nil
	}
	return true, nil
}

func (l *listTab) hints(m *Model) []string {
	if l.filtering {
		return []string{keyHint("enter", "done"), keyHint("esc", "clear"), keyHint("↑↓", "move")}
	}
	if n := len(l.marked); n > 0 {
		h := []string{styleAccent.Render(fmt.Sprintf("%d marked", n)), keyHint("space", "mark"), keyHint("a", "actions on them")}
		for _, a := range actionsFor(m, l.res, l.markedRows()[0]) {
			if _, ok := bulkActions[a.id]; ok && a.keys[0] != "" {
				h = append(h, keyHint(a.keys[0], a.id))
			}
		}
		return append(h, keyHint("esc", "unmark"))
	}
	h := []string{keyHint("⏎", defaultActionLabel(l.res)), keyHint("a", "actions")}
	if r := l.selected(); r != nil {
		for _, a := range actionsFor(m, l.res, *r) {
			if a.hint && a.keys[0] != "enter" && a.keys[0] != "" && m.denied(a) == "" {
				h = append(h, keyHint(a.keys[0], a.label))
			}
		}
	}
	h = append(h, keyHint("/", "filter"), keyHint("space", "mark"), keyHint("w", "wide"))
	if l.extra == nil && l.res.Can("create") && !m.readOnly() {
		h = append(h, keyHint("N", "new"))
	}
	if l.maxX > 0 {
		h = append(h, keyHint("←→", "scroll"))
	}
	return h
}

// status color of a row, by its Status/Ready columns.
func (l *listTab) rowStyle(r kube.Row) (lipgloss.Style, bool) {
	var status, ready, typ string
	if isContexts(l.res) || isPlugins(l.res) {
		for i, c := range l.table.Columns {
			if c.Name == "Status" && i < len(r.Cells) {
				if isPlugins(l.res) {
					return pluginStyle(r.Cells[i])
				}
				return contextStyle(r.Cells[i])
			}
		}
	}
	for i, c := range l.table.Columns {
		if i >= len(r.Cells) {
			break
		}
		switch strings.ToLower(c.Name) {
		case "status", "phase":
			status = r.Cells[i]
		case "ready":
			ready = r.Cells[i]
		case "type":
			typ = r.Cells[i]
		}
	}
	if isImages(l.res) {
		for i, c := range l.table.Columns {
			if c.Name != "Update" || i >= len(r.Cells) {
				continue
			}
			switch rank := versionRank(r.Cells[i]); {
			case rank == 0:
				return styleErr, true
			case rank < 10:
				return styleWarn, true
			}
		}
		return lipgloss.Style{}, false
	}
	if l.res.Is("", "events") || l.res.Is("events.k8s.io", "events") {
		if typ == "Warning" {
			return styleWarn, true
		}
		return lipgloss.Style{}, false
	}
	if v := l.metrics[r.Key()].Volume; v != nil {
		switch f := max(v.Fraction(), v.InodeFraction()); {
		case f >= volumeFull:
			return styleErr, true
		case f >= volumeFilling:
			return styleWarn, true
		}
	}
	s := strings.ToLower(status)
	for _, bad := range []string{"error", "crashloop", "failed", "backoff", "errimage", "oomkilled", "notready", "evicted", "lost", "invalid", "unknown", "deadline"} {
		if strings.Contains(s, bad) {
			return styleErr, true
		}
	}
	for _, warn := range []string{"pending", "creating", "init:", "terminating", "released", "schedulingdisabled", "initializing", "waiting"} {
		if strings.Contains(s, warn) {
			return styleWarn, true
		}
	}
	if s == "completed" || s == "succeeded" || s == "complete" {
		return styleDim, true
	}
	if a, b, ok := strings.Cut(ready, "/"); ok && a != b && status == "" {
		return styleWarn, true
	} else if ok && a != b && strings.Contains(s, "running") {
		return styleWarn, true
	}
	return lipgloss.Style{}, false
}

func (l *listTab) lines(m *Model, w, h int, focused bool) []string {
	out := make([]string, 0, h)
	// toolbar
	l.buttons = append(append([]button(nil), l.extra...), []button{
		{label: "/ " + orDefault(l.filter.Value(), "filter"), on: l.filtering || l.filter.Value() != "", act: func(m *Model) tea.Cmd { return l.startFilter() }},
		{label: "wide", on: l.wide, act: func(m *Model) tea.Cmd { l.toggleWide(m); return nil }},
		{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenu(l, -1, -1) }},
	}...)
	if l.extra == nil && l.res.Can("create") && !m.readOnly() {
		l.buttons = append(l.buttons, button{label: "+ new", act: func(m *Model) tea.Cmd { return m.newResource(l.res) }})
	}
	if l.toolbar != nil {
		l.buttons = append(l.buttons, l.toolbar(m)...)
	}
	var bar string
	if l.filtering {
		// the filter input replaces its button
		fi := len(l.extra)
		l.filter.Width = max(min(w/2, 40), 10)
		pre, preSpans := renderButtons(l.buttons[:fi], 0)
		if pre != "" {
			pre += " "
		}
		in := l.filter.View() + " "
		x0 := ansi.StringWidth(pre)
		post, postSpans := renderButtons(l.buttons[fi+1:], x0+ansi.StringWidth(in))
		l.btnSpans = append(append(preSpans, [2]int{x0, x0 + ansi.StringWidth(in)}), postSpans...)
		bar = pre + in + post
	} else {
		bar, l.btnSpans = renderButtons(l.buttons, 0)
	}
	info := ""
	switch {
	case l.filterErr != nil:
		info = styleErr.Render("⚠ " + l.filterErr.Error())
	case l.err != nil:
		info = styleErr.Render("⚠ " + kube.FirstLine(l.err.Error()))
	case l.table == nil:
		info = styleDim.Render("loading…")
	case l.polling:
		info = styleWarn.Render("● every 5s") + styleDim.Render(" (cannot be watched)")
	default:
		info = styleOK.Render("● live")
	}
	if l.maxX > 0 {
		arrows := "◂ ▸"
		switch {
		case l.xoff == 0:
			arrows = "  ▸"
		case l.xoff >= l.maxX:
			arrows = "◂  "
		}
		info += "  " + styleAccent.Render(arrows)
	}
	out = append(out, fit(bar+"  "+info, w))

	if l.table == nil {
		if l.err != nil {
			out = append(out, "", styleErr.Render(" "+l.err.Error()))
		}
		return out
	}
	// column widths
	widths := make([]int, len(l.cols))
	for i, c := range l.cols {
		widths[i] = ansi.StringWidth(c.name) + 2
	}
	for _, ri := range l.rows {
		r := l.table.Rows[ri]
		for i, c := range l.cols {
			widths[i] = max(widths[i], c.width(r))
		}
	}
	for i := range widths {
		limit := 50
		switch {
		case l.wide:
			limit = 400 // wide: full values, scroll sideways with ←→
		case i == 0 || l.cols[i].name == "Name":
			limit = max(w/2, 20)
		}
		widths[i] = min(widths[i], limit)
	}
	// The last column (often a message) gets whatever room is left.
	if n := len(l.cols); n > 0 && !l.wide {
		used := 1
		for _, wd := range widths[:n-1] {
			used += wd + 2
		}
		natural := ansi.StringWidth(l.cols[n-1].name) + 2
		for _, ri := range l.rows {
			natural = max(natural, l.cols[n-1].width(l.table.Rows[ri]))
		}
		widths[n-1] = max(min(natural, w-used), min(widths[n-1], natural))
	}
	// header
	var hb strings.Builder
	l.headSpans = make([][2]int, len(l.cols))
	x := 1
	hb.WriteString(" ")
	for i, c := range l.cols {
		name := strings.ToUpper(c.name)
		st := styleHeader
		if c.name == l.sortCol {
			st = styleSorted
			if l.desc {
				name += "▼"
			} else {
				name += "▲"
			}
		}
		hb.WriteString(st.Render(fit(name, widths[i])) + "  ")
		l.headSpans[i] = [2]int{x, x + widths[i]}
		x += widths[i] + 2
	}
	l.maxX = max(x-w, 0)
	l.xoff = min(max(l.xoff, 0), l.maxX)
	cut := func(s string) string {
		if l.xoff > 0 {
			s = ansi.TruncateLeft(s, l.xoff, "")
		}
		return fit(s, w)
	}
	for i := range l.headSpans {
		l.headSpans[i][0] -= l.xoff
		l.headSpans[i][1] -= l.xoff
	}
	out = append(out, cut(hb.String()))

	listH := max(h-listRowsY, 1)
	if l.cursor < l.offset {
		l.offset = l.cursor
	}
	if l.cursor >= l.offset+listH {
		l.offset = l.cursor - listH + 1
	}
	l.offset = min(l.offset, max(len(l.rows)-listH, 0))
	if len(l.rows) == 0 {
		msg := "no " + strings.ToLower(l.res.Display())
		if l.filter.Value() != "" {
			msg = "no matches"
		}
		out = append(out, styleDim.Render(" "+msg))
	}
	for i := l.offset; i < len(l.rows) && i < l.offset+listH; i++ {
		r := l.table.Rows[l.rows[i]]
		st, styled := l.rowStyle(r)
		squares := lipgloss.NewStyle()
		if i == l.cursor {
			st, styled = styleSelected, true
			if focused {
				st = styleSelFocus
			}
			squares = st
		}
		// The squares have their own colors, which would end the row's:
		// the text before and after them is styled separately.
		var rb, text strings.Builder
		flush := func() {
			if styled {
				rb.WriteString(st.Render(text.String()))
			} else {
				rb.WriteString(text.String())
			}
			text.Reset()
		}
		if _, ok := l.marked[r.Key()]; ok {
			text.WriteString("●")
			if i != l.cursor {
				st, styled = styleAccent, true
			}
		} else {
			text.WriteString(" ")
		}
		for ci, c := range l.cols {
			if c.containers != nil {
				if cs := c.containers(r); len(cs) > 0 {
					flush()
					rb.WriteString(containerSquares(cs, widths[ci], squares))
					text.WriteString("  ")
					continue
				}
			}
			text.WriteString(fit(c.cell(r), widths[ci]) + "  ")
		}
		text.WriteString(strings.Repeat(" ", max(w+l.xoff-x, 0))) // to the edge
		flush()
		out = append(out, cut(rb.String()))
	}
	return out
}

func (l *listTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		l.move(-3)
		return nil
	case tea.MouseButtonWheelDown:
		l.move(3)
		return nil
	case tea.MouseButtonWheelLeft:
		l.xoff = max(l.xoff-4, 0)
		return nil
	case tea.MouseButtonWheelRight:
		l.xoff = min(l.xoff+4, l.maxX)
		return nil
	}
	if e.Action != tea.MouseActionPress {
		return nil
	}
	if l.filtering && y != 0 {
		l.filtering = false
		l.filter.Blur()
	}
	switch {
	case y == 0:
		if i := hit(l.btnSpans, x); i >= 0 && i < len(l.buttons) {
			if l.filtering && i == len(l.extra) {
				return nil // click in the filter input
			}
			return l.buttons[i].act(m)
		}
	case y == 1:
		if i := hit(l.headSpans, x); i >= 0 && e.Button == tea.MouseButtonLeft {
			l.setSort(l.cols[i].name)
		}
	default:
		idx := l.offset + y - listRowsY
		if idx < 0 || idx >= len(l.rows) {
			return nil
		}
		now := time.Now()
		double := idx == l.lastRow && idx == l.cursor && now.Sub(l.lastClick) < doubleClick
		l.cursor = idx
		l.remember()
		switch e.Button {
		case tea.MouseButtonLeft:
			l.lastRow, l.lastClick = idx, now
			if double {
				l.lastClick = time.Time{}
				if r := l.selected(); r != nil {
					return m.defaultAction(l.res, *r)
				}
			}
		case tea.MouseButtonRight:
			return m.openActionMenu(l, e.X, e.Y)
		}
	}
	return nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
