package ui

import (
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// overlay is a modal drawn over the screen (picker, menu, confirm, prompt,
// help). It gets every key and mouse event while open.
type overlay interface {
	// render returns the box lines and their top-left screen position.
	render(m *Model) (lines []string, x, y int)
	key(m *Model, k tea.KeyMsg) (done bool, cmd tea.Cmd)
	// mouse gets screen coordinates relative to the box's top-left corner.
	mouse(m *Model, e tea.MouseMsg, x, y int) (done bool, cmd tea.Cmd)
}

// placed remembers where an overlay was last drawn, for mouse hit tests.
type placed struct{ x, y, w, h int }

func (p *placed) inside(x, y int) bool {
	return x >= p.x && x < p.x+p.w && y >= p.y && y < p.y+p.h
}

func center(m *Model, w, h int) (int, int) {
	return max((m.w-w)/2, 0), max((m.h-h)/3, 1)
}

// ---- picker -------------------------------------------------------------------

type picker struct {
	placed
	title  string
	items  []string
	shown  []string
	cursor int
	offset int
	custom bool // a typed value not in the list can be picked
	input  textinput.Model
	onPick func(m *Model, v string) tea.Cmd
}

func newPicker(title string, items []string, current string, custom bool, onPick func(m *Model, v string) tea.Cmd) *picker {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.PromptStyle = styleAccent
	ti.Placeholder = "type to filter"
	ti.PlaceholderStyle = styleDim
	ti.Focus()
	p := &picker{title: title, items: items, custom: custom, input: ti, onPick: onPick}
	p.apply()
	for i, it := range p.shown {
		if it == current {
			p.cursor = i
		}
	}
	return p
}

func (p *picker) apply() {
	terms := strings.Fields(strings.ToLower(p.input.Value()))
	p.shown = p.shown[:0]
	for _, it := range p.items {
		l := strings.ToLower(it)
		ok := true
		for _, t := range terms {
			if !strings.Contains(l, t) {
				ok = false
				break
			}
		}
		if ok {
			p.shown = append(p.shown, it)
		}
	}
	p.cursor = min(p.cursor, max(len(p.shown)-1, 0))
}

func (p *picker) listH(m *Model) int { return max(min(len(p.items), m.h-8, 20), 1) }

func (p *picker) render(m *Model) ([]string, int, int) {
	w := min(max(m.w*2/3, 40), 90, m.w-2)
	lh := p.listH(m)
	h := lh + 4
	p.input.Width = w - 6
	content := []string{p.input.View(), styleDim.Render(strings.Repeat("─", w-2))}
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+lh {
		p.offset = p.cursor - lh + 1
	}
	for i := p.offset; i < len(p.shown) && i < p.offset+lh; i++ {
		line := " " + p.shown[i]
		if i == p.cursor {
			line = styleSelFocus.Render(fit(line, w-2))
		}
		content = append(content, line)
	}
	if len(p.shown) == 0 {
		if p.custom && p.input.Value() != "" {
			content = append(content, styleDim.Render(" enter: use "+p.input.Value()))
		} else {
			content = append(content, styleDim.Render(" no matches"))
		}
	}
	x, y := center(m, w, h)
	p.placed = placed{x, y, w, h}
	return box(content, w, h, p.title, true), x, y
}

func (p *picker) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "esc", "ctrl+c":
		return true, nil
	case "enter":
		if p.cursor < len(p.shown) {
			return true, p.onPick(m, p.shown[p.cursor])
		}
		if p.custom && strings.TrimSpace(p.input.Value()) != "" {
			return true, p.onPick(m, strings.TrimSpace(p.input.Value()))
		}
		return false, nil
	case "up", "ctrl+p":
		p.cursor = max(p.cursor-1, 0)
	case "down", "ctrl+n", "tab":
		p.cursor = min(p.cursor+1, max(len(p.shown)-1, 0))
	case "pgup":
		p.cursor = max(p.cursor-10, 0)
	case "pgdown":
		p.cursor = min(p.cursor+10, max(len(p.shown)-1, 0))
	default:
		var cmd tea.Cmd
		p.input, cmd = p.input.Update(k)
		p.cursor = 0
		p.apply()
		return false, cmd
	}
	return false, nil
}

func (p *picker) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		p.cursor = max(p.cursor-1, 0)
		return false, nil
	case tea.MouseButtonWheelDown:
		p.cursor = min(p.cursor+1, max(len(p.shown)-1, 0))
		return false, nil
	}
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft {
		return false, nil
	}
	idx := p.offset + y - 3 // border, input, separator
	if y >= 3 && idx >= 0 && idx < len(p.shown) {
		return true, p.onPick(m, p.shown[idx])
	}
	return false, nil
}

// ---- context menu --------------------------------------------------------------

type menuItem struct {
	label string
	key   string
	why   func(m *Model) string // why it is disabled ("" when enabled)
	run   func(m *Model) tea.Cmd
}

func (it menuItem) disabled(m *Model) string {
	if it.why == nil {
		return ""
	}
	return it.why(m)
}

type menu struct {
	placed
	title  string
	items  []menuItem
	cursor int
	atX    int
	atY    int
}

// openActionMenu shows the actions of the selected row of a list, at the
// mouse position (or next to the row when x < 0).
func (m *Model) openActionMenu(l *listTab, x, y int) tea.Cmd {
	r := l.selected()
	if r == nil {
		return nil
	}
	if len(l.marked) > 0 && m.client != nil {
		return m.openBulkMenu(l, x, y)
	}
	if x < 0 {
		x = m.sidebarWidth() + 4
		y = 3 + listRowsY + (l.cursor - l.offset) + 1
	}
	return m.openActionMenuFor(l.res, *r, x, y)
}

func (m *Model) openActionMenuFor(r kube.Resource, row kube.Row, x, y int) tea.Cmd {
	if m.client == nil && !localResource(r) {
		return nil
	}
	mn := &menu{title: strings.ToLower(r.Kind) + "/" + row.Name, atX: x, atY: y}
	for _, a := range actionsFor(m, r, row) {
		a := a
		k := a.keys[0]
		if k == "enter" {
			k = "⏎"
		}
		mn.items = append(mn.items, menuItem{
			label: a.label, key: k,
			why: func(m *Model) string { return m.denied(a) },
			run: func(m *Model) tea.Cmd { return m.runAction(a, r, row) },
		})
	}
	m.overlay = mn
	return nil
}

func (mn *menu) render(m *Model) ([]string, int, int) {
	w := ansi.StringWidth(mn.title) + 4
	for _, it := range mn.items {
		w = max(w, ansi.StringWidth(it.label)+ansi.StringWidth(it.key)+6)
	}
	w = min(w, m.w-2)
	h := len(mn.items) + 2
	var content []string
	for i, it := range mn.items {
		gap := w - 2 - ansi.StringWidth(it.label) - ansi.StringWidth(it.key) - 2
		line := " " + it.label + strings.Repeat(" ", max(gap, 1)) + it.key + " "
		off := it.disabled(m) != ""
		switch {
		case i == mn.cursor:
			st := styleSelFocus
			if off {
				st = styleSelected.Faint(true)
			}
			line = st.Render(fit(line, w-2))
		case off:
			line = styleDim.Render(line)
		default:
			line = " " + it.label + strings.Repeat(" ", max(gap, 1)) + styleAccent.Render(it.key) + " "
		}
		content = append(content, line)
	}
	x, y := mn.atX, mn.atY
	if x < 0 {
		x, y = center(m, w, h)
	}
	x = min(max(x, 0), max(m.w-w, 0))
	y = min(max(y, 1), max(m.h-1-h, 0))
	mn.placed = placed{x, y, w, h}
	return box(content, w, h, mn.title, true), x, y
}

func (mn *menu) move(d int) {
	n := len(mn.items)
	if n == 0 {
		return
	}
	mn.cursor = ((mn.cursor+d)%n + n) % n
}

func (mn *menu) choose(m *Model, i int) (bool, tea.Cmd) {
	if i < 0 || i >= len(mn.items) {
		return false, nil
	}
	it := mn.items[i]
	if why := it.disabled(m); why != "" {
		return false, m.setStatus(it.label+": "+why, true)
	}
	return true, it.run(m)
}

func (mn *menu) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch s := k.String(); s {
	case "esc", "q", "ctrl+c", "a", "m":
		return true, nil
	case "up", "k":
		mn.move(-1)
	case "down", "j", "tab":
		mn.move(1)
	case "enter", " ":
		return mn.choose(m, mn.cursor)
	default:
		for i, it := range mn.items {
			if it.key == s && s != "" {
				return mn.choose(m, i)
			}
		}
	}
	return false, nil
}

func (mn *menu) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	idx := y - 1
	if e.Action == tea.MouseActionMotion && idx >= 0 && idx < len(mn.items) {
		mn.cursor = idx
		return false, nil
	}
	switch e.Button {
	case tea.MouseButtonWheelUp:
		mn.move(-1)
		return false, nil
	case tea.MouseButtonWheelDown:
		mn.move(1)
		return false, nil
	}
	if e.Action == tea.MouseActionPress && (e.Button == tea.MouseButtonLeft || e.Button == tea.MouseButtonRight) {
		return mn.choose(m, idx)
	}
	return false, nil
}

// ---- confirm -------------------------------------------------------------------

type confirm struct {
	placed
	msg     string
	yes     string
	focusOK bool
	onYes   func(m *Model) tea.Cmd
	spans   [][2]int
	btnY    int
}

func newConfirm(msg, yes string, onYes func(m *Model) tea.Cmd) *confirm {
	return &confirm{msg: msg, yes: yes, onYes: onYes}
}

func (c *confirm) render(m *Model) ([]string, int, int) {
	w := min(max(m.w/2, 44), m.w-2)
	var content []string
	for _, l := range strings.Split(c.msg, "\n") {
		for _, wl := range strings.Split(ansi.Wordwrap(l, w-4, " "), "\n") {
			content = append(content, " "+wl)
		}
	}
	content = append(content, "")
	bs := []button{{label: c.yes + " (y)", on: c.focusOK}, {label: "Cancel (n)", on: !c.focusOK}}
	line, spans := renderButtons(bs, 1)
	c.spans = spans
	c.btnY = len(content) + 1
	content = append(content, " "+line)
	h := len(content) + 2
	x, y := center(m, w, h)
	c.placed = placed{x, y, w, h}
	return box(content, w, h, "Confirm", true), x, y
}

func (c *confirm) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "y", "Y":
		return true, c.onYes(m)
	case "n", "N", "esc", "q", "ctrl+c":
		return true, nil
	case "left", "right", "tab", "h", "l":
		c.focusOK = !c.focusOK
	case "enter":
		if c.focusOK {
			return true, c.onYes(m)
		}
		return true, nil
	}
	return false, nil
}

func (c *confirm) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft || y != c.btnY {
		return false, nil
	}
	switch hit(c.spans, x) {
	case 0:
		return true, c.onYes(m)
	case 1:
		return true, nil
	}
	return false, nil
}

// ---- prompt --------------------------------------------------------------------

type prompt struct {
	placed
	title    string
	input    textinput.Model
	onSubmit func(m *Model, v string) tea.Cmd
	spans    [][2]int
	btnY     int
}

func newPrompt(title, value string, onSubmit func(m *Model, v string) tea.Cmd) *prompt {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.PromptStyle = styleAccent
	ti.SetValue(value)
	ti.CursorEnd()
	ti.Focus()
	return &prompt{title: title, input: ti, onSubmit: onSubmit}
}

func (p *prompt) render(m *Model) ([]string, int, int) {
	w := min(max(m.w/2, 50), m.w-2)
	p.input.Width = w - 6
	var content []string
	for _, wl := range strings.Split(ansi.Wordwrap(p.title, w-4, " "), "\n") {
		content = append(content, " "+wl)
	}
	content = append(content, "", " "+p.input.View(), "")
	line, spans := renderButtons([]button{{label: "OK (enter)", on: true}, {label: "Cancel (esc)"}}, 1)
	p.spans = spans
	p.btnY = len(content) + 1
	content = append(content, " "+line)
	h := len(content) + 2
	x, y := center(m, w, h)
	p.placed = placed{x, y, w, h}
	return box(content, w, h, "", true), x, y
}

func (p *prompt) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "esc", "ctrl+c":
		return true, nil
	case "enter":
		return true, p.onSubmit(m, p.input.Value())
	}
	var cmd tea.Cmd
	p.input, cmd = p.input.Update(k)
	return false, cmd
}

func (p *prompt) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft || y != p.btnY {
		return false, nil
	}
	switch hit(p.spans, x) {
	case 0:
		return true, p.onSubmit(m, p.input.Value())
	case 1:
		return true, nil
	}
	return false, nil
}

// ---- help ----------------------------------------------------------------------

type help struct {
	placed
	offset int
	lines  []string
}

var helpText = [][2]string{
	{"", "General"},
	{"tab / esc", "switch focus sidebar ⇄ tabs"},
	{": or ctrl+p", "go to any resource (also context, namespace)"},
	{"c / n / A", "switch context / namespace / all namespaces"},
	{"1…9, alt+1…9", "select tab"},
	{"[ ]  ctrl+←/→", "previous / next tab"},
	{"x  ctrl+w", "close tab (middle click works too)"},
	{"P", "port-forwards"},
	{"sidebar Contexts", "manage the kubeconfig (also c → Manage contexts)"},
	{"sidebar Plugins", "kubectl plugins: krew and PATH (I U ctrl+d, i available, u all)"},
	{"", "Overview, metrics, extensions"},
	{"sidebar Cluster", "Overview, Top Nodes, Top Pods, Images, API deprecations (what breaks on upgrade)"},
	{"t v u b", "in Images: scan with trivy, check for newer versions, all / in use / unused, by node"},
	{"sidebar Access Control", "Who can…: who may do something; Permissions: who may do too much"},
	{"sidebar Extensions", "Helm, Flux, Argo CD, cert-manager, CNPG, ESO, KEDA, Kyverno, alerts, OpenCost"},
	{"M", "metrics charts of a pod, workload or node"},
	{"p", "what a pod, workload, service, ServiceMonitor or PodMonitor exposes on /metrics"},
	{"enter t p v", "in Metrics endpoint: series of a metric, chart, another endpoint or address, notes"},
	{"u", "workload: suggestions for its requests and limits (needs Prometheus)"},
	{"T", "on a node: top pods of the node"},
	{"- +  ← →", "metrics: shorter / longer time range"},
	{"R S U", "Flux: reconcile, suspend, resume · ESO: R sync · KEDA: S/U"},
	{"R u U =", "Argo CD: sync, refresh, hard refresh, differences"},
	{"v y h R", "Helm: values, manifest, history, rollback"},
	{"r i", "refresh now, choose the interval of the automatic refresh"},
	{"ctrl+b", "hide / show the sidebar"},
	{"ctrl+r", "reload API resources (new CRDs)"},
	{"q  ctrl+c", "quit"},
	{"", "Sidebar"},
	{"↑↓ ←→  enter", "move, collapse/expand, open"},
	{"o", "open in a new tab"},
	{"/", "filter resources"},
	{"", "Resource lists"},
	{"enter / double click", "overview, what is wrong with it (namespace: use it · CRD: list it)"},
	{"V", "overview of any object (finalizers when it is stuck terminating)"},
	{"X", "incident report of any object, in Markdown: L leaves the logs out"},
	{"a  right click", "actions menu"},
	{"d y e E", "describe, YAML view, edit, edit in $EDITOR"},
	{"N  + new", "create a resource of this kind (template)"},
	{"Y", "duplicate the object into a new one"},
	{"l s f b", "logs, shell, port-forward, debug (ephemeral container)"},
	{"S R ctrl+d", "scale, restart, delete"},
	{"h i z", "rollout history (compare, undo), change an image, pause/resume"},
	{"F", "files: of a pod, a workload, or a persistent volume claim"},
	{"Q", "database client: psql, mysql, redis-cli, mongosh… of a pod, workload or database"},
	{"space  ctrl+a  esc", "mark rows, mark all, unmark: delete, restart, scale… them all"},
	{"v r", "events of the object, related objects (owners, pods, config…)"},
	{"ctrl+y", "copy the name (in views: the text, or the lines matching /)"},
	{"C U D s", "node: cordon, uncordon, drain, root shell on the node"},
	{"t", "pod, workload: allowed traffic, by the network policies"},
	{"t S U", "cronjob: run now, suspend, resume"},
	{"K F", "Kyverno: policy results of any object, policy Audit ⇄ Enforce"},
	{"D M", "secret: decoded data (s shows / hides, e edits the values), edit them"},
	{"S  p", "claim: resize · service account: permissions (RBAC)"},
	{"L", "past logs from Loki: of a pod, a workload, any pod of a namespace"},
	{"/  w  ← →", "filter, wide columns, scroll sideways"},
	{"filter", "words, !word, ~regex, \"two words\", l:app=web (labels)"},
	{"o O  click header", "sort column, reverse"},
	{"", "Files"},
	{"enter  backspace", "open the directory or file, go up"},
	{"e E", "edit in the editor (:w writes the file), edit in $EDITOR"},
	{"d u + ctrl+d", "download, upload, new directory, delete"},
	{"", "Contexts (kubeconfig)"},
	{"enter u s", "switch to it, make it current, default namespace"},
	{"R D E", "rename, duplicate (own cluster and user), edit the file"},
	{"ctrl+d X", "delete (with unused cluster/user), export"},
	{"i C y", "import a kubeconfig file, clean up unused entries, view"},
	{"b T t B", "kubectl-bastion: set hops, open / close the tunnel, remove"},
	{"", "YAML, describe, logs"},
	{"/ n N", "search, next / previous match"},
	{"w  ← →", "wrap, scroll sideways"},
	{"p c", "logs: pick pods (workloads, like stern), container"},
	{"f t v", "logs: follow, timestamps, previous container"},
	{"T H", "logs: how far back (5m, 1h, everything), past logs from Loki"},
	{"& J", "logs: show only matching lines, readable JSON"},
	{"ctrl+s", "logs, incident report: save to a file"},
	{"", "Editor (YAML, edit, new)"},
	{"vim keys", "normal / insert / visual (v V), counts, d c y > < p u ctrl+r ."},
	{"/ ? n N * #", "search"},
	{"K  :explain path", "documentation of the field (like kubectl explain)"},
	{"ctrl+space ctrl+n", "complete fields and values from the schema"},
	{":w :wq :q :q!", "apply (shows the diff first), close"},
	{":w! :diff", "apply without the diff, show the diff only"},
	{":check  :e!  :edit", "dry run on the server, reload, make the view editable"},
	{"ctrl+t  :neat", "YAML view: hide the defaults, the status and what the server adds"},
	{"\"+y  :clip", "yank to the system clipboard, copy the last yank"},
	{PrefixKey, "then a Periscope key (x close, [ ] tabs…)"},
	{"", "Editor with micro keys (editorKeys: micro, or :set keys=micro)"},
	{"ctrl+s  ctrl+q", "apply (shows the diff first), close (twice: discard)"},
	{"shift+move  ctrl+a", "select, select all"},
	{"ctrl+c ctrl+x ctrl+v", "copy, cut (the line without a selection), paste"},
	{"ctrl+z  ctrl+y", "undo, redo"},
	{"ctrl+k ctrl+d alt+↑↓", "cut the line, duplicate, move the lines"},
	{"ctrl+f ctrl+n ctrl+p", "find, next / previous match"},
	{"ctrl+e  ctrl+l", "command (check, diff, w!, e!, set keys=vim), go to line"},
	{"f1  ctrl+space", "explain the field, complete"},
	{"", "Shell"},
	{PrefixKey, "prefix for commands (then ? for help)"},
	{PrefixKey + " s / x / u", "sidebar, close, scroll history"},
}

// LegalNotice are the Appropriate Legal Notices of the license, shown by
// --version and at the end of the help. The attribution must be preserved:
// see the NOTICE file.
const LegalNotice = `Periscope, by Dario Emerson and contributors
https://github.com/dedo1911/kube-periscope
Copyright (C) 2026 Dario Emerson and the Periscope contributors
Free software under the GNU AGPL v3, with additional terms (see NOTICE).
There is NO WARRANTY, to the extent permitted by law.`

func newHelp() *help {
	h := &help{}
	for _, l := range helpText {
		if l[0] == "" {
			h.lines = append(h.lines, "", styleTitle.Render(" "+l[1]))
			continue
		}
		h.lines = append(h.lines, "  "+styleAccent.Render(fit(l[0], 22))+l[1])
	}
	h.lines = append(h.lines, "", styleDim.Render("  Mouse: click to select and open, right click for actions,"),
		styleDim.Render("  wheel to scroll, click tabs/headers/buttons. --no-mouse keeps"),
		styleDim.Render("  the terminal's own text selection."),
		"", styleTitle.Render(" About"))
	for _, l := range strings.Split(LegalNotice, "\n") {
		h.lines = append(h.lines, "  "+l)
	}
	return h
}

func (h *help) render(m *Model) ([]string, int, int) {
	w := min(76, m.w-2)
	bh := min(len(h.lines)+2, m.h-2)
	h.offset = min(max(h.offset, 0), max(len(h.lines)-(bh-2), 0))
	x, y := center(m, w, bh)
	h.placed = placed{x, y, w, bh}
	return box(h.lines[h.offset:], w, bh, "Periscope "+m.opts.Version+" · keys", true), x, y
}

func (h *help) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "up", "k":
		h.offset--
		return false, nil
	case "down", "j":
		h.offset++
		return false, nil
	}
	return true, nil
}

func (h *help) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		h.offset--
		return false, nil
	case tea.MouseButtonWheelDown:
		h.offset++
		return false, nil
	}
	return e.Action == tea.MouseActionPress, nil
}

// ---- checklist (multi-select) ---------------------------------------------------

// checklist picks any number of items. The first row is an "all" switch.
type checklist struct {
	placed
	title    string
	allLabel string
	items    []string
	checked  []bool
	all      bool
	cursor   int // 0: the "all" row, i+1: items[i]
	offset   int
	listH    int
	spans    [][2]int
	btnY     int
	onApply  func(m *Model, checked []bool, all bool) tea.Cmd
}

func newChecklist(title, allLabel string, items []string, checked []bool, all bool,
	onApply func(m *Model, checked []bool, all bool) tea.Cmd) *checklist {
	c := &checklist{title: title, allLabel: allLabel, items: items, checked: append([]bool(nil), checked...), all: all, onApply: onApply}
	if all {
		for i := range c.checked {
			c.checked[i] = true
		}
	}
	return c
}

func (c *checklist) toggle(i int) {
	if i == 0 {
		c.all = !c.all
		for j := range c.checked {
			c.checked[j] = c.all
		}
		return
	}
	c.checked[i-1] = !c.checked[i-1]
	if !c.checked[i-1] {
		c.all = false
	}
}

func box2(on bool) string {
	if on {
		return styleOK.Render("[✓]")
	}
	return styleDim.Render("[ ]")
}

func (c *checklist) render(m *Model) ([]string, int, int) {
	w := min(max(m.w/2, 50), m.w-2)
	for _, it := range c.items {
		w = min(max(w, ansi.StringWidth(it)+10), m.w-2)
	}
	c.listH = max(min(len(c.items), m.h-12), 1)
	rows := []string{c.allLabel}
	rows = append(rows, c.items...)
	if c.cursor < c.offset {
		c.offset = c.cursor
	}
	if c.cursor >= c.offset+c.listH+1 {
		c.offset = c.cursor - c.listH
	}
	var content []string
	for i := c.offset; i < len(rows) && i < c.offset+c.listH+1; i++ {
		on := c.all
		if i > 0 {
			on = c.checked[i-1]
		}
		label := rows[i]
		if i == 0 {
			label = styleBold.Render(label)
		}
		line := " " + box2(on) + " " + label
		if i == c.cursor {
			line = styleSelFocus.Render(fit(" "+map[bool]string{true: "[✓]", false: "[ ]"}[on]+" "+rows[i], w-2))
		}
		content = append(content, line)
	}
	content = append(content, "")
	line, spans := renderButtons([]button{{label: "Apply (enter)", on: true}, {label: "Cancel (esc)"}}, 1)
	c.spans = spans
	c.btnY = len(content) + 1
	content = append(content, " "+line, styleDim.Render(" space: toggle · a: all"))
	h := len(content) + 2
	x, y := center(m, w, h)
	c.placed = placed{x, y, w, h}
	return box(content, w, h, c.title, true), x, y
}

func (c *checklist) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	n := len(c.items) + 1
	switch k.String() {
	case "esc", "q", "ctrl+c":
		return true, nil
	case "enter":
		return true, c.onApply(m, c.checked, c.all)
	case "up", "k":
		c.cursor = max(c.cursor-1, 0)
	case "down", "j", "tab":
		c.cursor = min(c.cursor+1, n-1)
	case "home", "g":
		c.cursor = 0
	case "end", "G":
		c.cursor = n - 1
	case " ", "x":
		c.toggle(c.cursor)
	case "a":
		c.toggle(0)
	}
	return false, nil
}

func (c *checklist) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	n := len(c.items) + 1
	switch e.Button {
	case tea.MouseButtonWheelUp:
		c.cursor = max(c.cursor-1, 0)
		return false, nil
	case tea.MouseButtonWheelDown:
		c.cursor = min(c.cursor+1, n-1)
		return false, nil
	}
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft {
		return false, nil
	}
	if y == c.btnY {
		switch hit(c.spans, x) {
		case 0:
			return true, c.onApply(m, c.checked, c.all)
		case 1:
			return true, nil
		}
		return false, nil
	}
	idx := c.offset + y - 1
	if y >= 1 && idx >= 0 && idx < n && y-1 <= c.listH {
		c.cursor = idx
		c.toggle(idx)
	}
	return false, nil
}
