// Package editor is a small modal text editor with vim keys: normal,
// insert, visual (characters and lines), command line and search; counts,
// operators with motions and text objects, registers, undo/redo, the dot
// repeat and auto-indent. With micro keys it has no modes instead (see
// MicroKeys). It knows nothing about YAML or Kubernetes: the host renders
// it, completes and documents through the hooks it exposes.
package editor

import (
	"strconv"
	"strings"
	"unicode"
)

// Mode is the editing mode.
type Mode int

const (
	Normal Mode = iota
	Insert
	Visual
	VisualLine
	Command // ":" command line
	Search  // "/" or "?" input
)

func (m Mode) String() string {
	return [...]string{"NORMAL", "INSERT", "VISUAL", "V-LINE", "COMMAND", "SEARCH"}[m]
}

// Pos is a position: row and column in runes.
type Pos struct{ Row, Col int }

func (p Pos) before(q Pos) bool { return p.Row < q.Row || p.Row == q.Row && p.Col < q.Col }

// Before reports whether p comes before q.
func (p Pos) Before(q Pos) bool { return p.before(q) }

// Result tells the host what a key did.
type Result struct {
	Command   string // a ":" command to run (w, q, wq, q!, e!, ...)
	Doc       bool   // K: show the documentation of what is under the cursor
	Changed   bool   // the text changed
	Moved     bool   // the cursor moved
	Clipboard string // text yanked or deleted with "+ or "*: the host copies it
}

// Item is a completion candidate.
type Item struct {
	Label  string // shown
	Detail string // shown dimmed (type)
	Insert string // replaces the word being completed; "\n" starts a new line indented from the word's column
}

type snapshot struct {
	lines [][]rune
	cur   Pos
}

// Editor is the editing state.
type Editor struct {
	lines    [][]rune
	cur      Pos
	want     int // wanted column for vertical moves
	mode     Mode
	ReadOnly bool
	Height   int // rows on screen, for ctrl+d/u/f/b and H/M/L
	Indent   int // spaces per indent level (default 2)

	// For text that is not YAML: KeepTabs leaves its tabs and \r alone,
	// and with TabIndent the tab key, new lines and shifts indent with tabs.
	KeepTabs, TabIndent bool

	keymap    Keymap
	anchor    Pos    // micro keys: where the selection starts
	selecting bool   // micro keys: a selection from anchor to the cursor
	typing    bool   // micro keys: the last key typed text, the next one joins its undo step
	lastKey   string // micro keys: the previous key

	top, left int

	pending  string   // keys of a command being typed (counts, operators, g, r, f...)
	cmdKeys  []string // the raw keys of that command, for "."
	hasCount bool
	noRecord bool // the change comes from visual mode: not repeatable
	vstart   Pos

	reg      [][]rune // unnamed register
	regLines bool     // the register holds whole lines
	regGen   int      // bumps when the register is written
	regWait  bool     // " was typed: the register name comes next
	toClip   bool     // the command being typed names the "+ or "* register

	undo, redo []snapshot
	recording  []string // keys of the change being made, for "."
	lastChange []string
	replaying  bool
	inChange   bool

	input      []rune // command line or search input
	searchBack bool
	lastSearch string
	lastBack   bool
	lastFind   string // f/F/t/T + char, for ; and ,

	Message string // shown on the status line until the next key

	// Completion popup, filled by the host.
	Items    []Item
	Selected int
	compFrom int // column where the completed word starts

	version int // bumps on every text change
}

// New makes an editor on text.
func New(text string) *Editor {
	e := &Editor{Height: 20, Indent: 2}
	e.setText(text)
	return e
}

func (e *Editor) setText(text string) {
	if !e.KeepTabs { // a file's text stays as it is: its line ends were already converted
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	text = strings.TrimSuffix(text, "\n")
	e.lines = nil
	for _, l := range strings.Split(text, "\n") {
		if !e.KeepTabs {
			l = strings.ReplaceAll(l, "\t", "  ")
		}
		e.lines = append(e.lines, []rune(l))
	}
	e.version++
}

// SetText replaces the text (undoable) and keeps the cursor where possible.
func (e *Editor) SetText(text string) {
	e.pushUndo()
	e.setText(text)
	e.clamp()
}

// Reset replaces the text and forgets the history.
func (e *Editor) Reset(text string) {
	e.setText(text)
	e.undo, e.redo = nil, nil
	e.clamp()
}

// Text returns the content, ending with a newline.
func (e *Editor) Text() string {
	var b strings.Builder
	for _, l := range e.lines {
		b.WriteString(string(l))
		b.WriteByte('\n')
	}
	return b.String()
}

func (e *Editor) Lines() [][]rune { return e.lines }
func (e *Editor) Line(r int) []rune {
	if r < 0 || r >= len(e.lines) {
		return nil
	}
	return e.lines[r]
}
func (e *Editor) Cursor() Pos      { return e.cur }
func (e *Editor) Mode() Mode       { return e.mode }
func (e *Editor) Version() int     { return e.version }
func (e *Editor) Pending() string  { return e.pending }
func (e *Editor) Input() string    { return string(e.input) }
func (e *Editor) SearchBack() bool { return e.searchBack }
func (e *Editor) CompFrom() int    { return e.compFrom }

// SetCursor moves the cursor (e.g. a mouse click).
func (e *Editor) SetCursor(p Pos) {
	e.cur = p
	e.selecting, e.typing, e.lastKey = false, false, ""
	e.clamp()
	e.want = e.cur.Col
}

// Selection returns the visual selection (ordered, to included) and
// whether it is line-wise; ok is false outside visual modes. With micro
// keys it is the selection made with shift.
func (e *Editor) Selection() (from, to Pos, lines, ok bool) {
	if e.keymap == MicroKeys {
		from, to, ok := e.selRange()
		if !ok {
			return Pos{}, Pos{}, false, false
		}
		if to.Col > 0 {
			to.Col--
		} else {
			to = Pos{to.Row - 1, len(e.lines[to.Row-1])}
		}
		return from, to, false, true
	}
	if e.mode != Visual && e.mode != VisualLine {
		return Pos{}, Pos{}, false, false
	}
	a, b := e.vstart, e.cur
	if b.before(a) {
		a, b = b, a
	}
	return a, b, e.mode == VisualLine, true
}

// Scroll returns the first visible row and column for a view of h rows and
// w columns, keeping the cursor visible (with a margin).
func (e *Editor) Scroll(h, w int) (top, left int) {
	e.Height = h
	margin := min(3, h/4)
	if e.cur.Row < e.top+margin {
		e.top = max(e.cur.Row-margin, 0)
	}
	if e.cur.Row >= e.top+h-margin {
		e.top = e.cur.Row - h + margin + 1
	}
	e.top = max(min(e.top, len(e.lines)-1), 0)
	if e.cur.Col < e.left {
		e.left = e.cur.Col
	}
	if e.cur.Col >= e.left+w-1 {
		e.left = e.cur.Col - w + 2
	}
	e.left = max(e.left, 0)
	return e.top, e.left
}

// ScrollBy moves the view (mouse wheel) and drags the cursor along.
func (e *Editor) ScrollBy(n int) {
	e.top = max(min(e.top+n, len(e.lines)-1), 0)
	row := e.cur.Row
	if e.cur.Row < e.top {
		e.cur.Row = e.top
	}
	if e.Height > 0 && e.cur.Row >= e.top+e.Height {
		e.cur.Row = e.top + e.Height - 1
	}
	if e.cur.Row != row {
		e.selecting = false // a micro selection must not change under the wheel
	}
	e.typing, e.lastKey = false, ""
	e.clamp()
}

// ---- helpers ----------------------------------------------------------------

func (e *Editor) indentUnit() int {
	if e.Indent <= 0 {
		return 2
	}
	return e.Indent
}

func (e *Editor) lastCol(row int) int {
	n := len(e.lines[row])
	if e.mode == Insert || e.keymap == MicroKeys {
		return n
	}
	return max(n-1, 0)
}

func (e *Editor) clamp() {
	if len(e.lines) == 0 {
		e.lines = [][]rune{{}}
	}
	e.cur.Row = max(min(e.cur.Row, len(e.lines)-1), 0)
	e.cur.Col = max(min(e.cur.Col, e.lastCol(e.cur.Row)), 0)
}

func (e *Editor) changed() {
	e.version++
	e.redo = nil
}

func (e *Editor) pushUndo() {
	cp := make([][]rune, len(e.lines))
	for i, l := range e.lines {
		cp[i] = append([]rune(nil), l...)
	}
	e.undo = append(e.undo, snapshot{cp, e.cur})
	if len(e.undo) > 500 {
		e.undo = e.undo[1:]
	}
}

func (e *Editor) restore(s snapshot) {
	e.lines = s.lines
	e.cur = s.cur
	e.version++
	e.clamp()
}

func (e *Editor) Undo() bool {
	if len(e.undo) == 0 {
		e.Message = "Already at oldest change"
		return false
	}
	cp := make([][]rune, len(e.lines))
	for i, l := range e.lines {
		cp[i] = append([]rune(nil), l...)
	}
	e.redo = append(e.redo, snapshot{cp, e.cur})
	s := e.undo[len(e.undo)-1]
	e.undo = e.undo[:len(e.undo)-1]
	e.restore(s)
	return true
}

func (e *Editor) Redo() bool {
	if len(e.redo) == 0 {
		e.Message = "Already at newest change"
		return false
	}
	e.pushUndo()
	s := e.redo[len(e.redo)-1]
	e.redo = e.redo[:len(e.redo)-1]
	e.restore(s)
	return true
}

func leadingSpaces(l []rune) int {
	n := 0
	for n < len(l) && l[n] == ' ' {
		n++
	}
	return n
}

// leadingBlanks counts the spaces and tabs at the start of l.
func leadingBlanks(l []rune) int {
	n := 0
	for n < len(l) && (l[n] == ' ' || l[n] == '\t') {
		n++
	}
	return n
}

func firstNonBlank(l []rune) int {
	n := leadingBlanks(l)
	if n >= len(l) {
		return max(len(l)-1, 0)
	}
	return n
}

type class int

func runeClass(r rune, big bool) class {
	switch {
	case unicode.IsSpace(r):
		return 0
	case big:
		return 1
	case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
		return 1
	}
	return 2
}

// ---- key handling ---------------------------------------------------------

// Key handles one key, named as Bubble Tea names them ("a", "esc",
// "ctrl+d", "enter", "backspace", "up", ...).
func (e *Editor) Key(k string) Result {
	e.Message = ""
	before := e.version
	beforePos := e.cur
	var res Result
	switch {
	case e.mode == Command || e.mode == Search:
		res = e.inputKey(k)
	case e.keymap == MicroKeys:
		res = e.microKey(k)
	case e.mode == Insert:
		res = e.insertKey(k)
	default:
		res = e.normalKey(k)
	}
	if e.inChange && !e.replaying {
		e.recording = append(e.recording, k)
	}
	if e.inChange && e.mode == Normal && e.pending == "" {
		e.inChange = false
		if !e.replaying {
			e.lastChange = e.recording
		}
		e.recording = nil
	}
	e.clamp()
	res.Changed = res.Changed || e.version != before
	res.Moved = e.cur != beforePos
	return res
}

// Paste inserts text at the cursor (bracketed paste), in any mode.
func (e *Editor) Paste(text string) {
	if e.ReadOnly {
		e.Message = "read-only"
		return
	}
	e.pushUndo()
	if e.keymap == MicroKeys {
		e.typing, e.lastKey = false, "" // a paste breaks ctrl+q twice and ctrl+k in a row
		e.deleteSelection()
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	e.insertRaw(text)
	e.changed()
}

// startChange begins an undoable change, recorded for "." (the keys of the
// command so far; Key appends the current one).
func (e *Editor) startChange(_ ...string) bool {
	if e.ReadOnly {
		e.Message = "read-only: :edit to edit"
		e.pending = ""
		return false
	}
	e.pushUndo()
	if !e.replaying && !e.noRecord {
		e.inChange = true
		if len(e.cmdKeys) > 0 {
			e.recording = append([]string(nil), e.cmdKeys[:len(e.cmdKeys)-1]...)
		} else {
			e.recording = nil
		}
	}
	return true
}

func (e *Editor) inputKey(k string) Result {
	switch k {
	case "esc", "ctrl+c":
		e.mode = e.idle()
		e.input = nil
	case "enter":
		in := string(e.input)
		mode := e.mode
		e.mode, e.input = e.idle(), nil
		if mode == Search {
			if in == "" {
				in = e.lastSearch
			}
			e.lastSearch, e.lastBack = in, e.searchBack
			e.search(in, e.searchBack, 1)
			return Result{}
		}
		return e.exCommand(strings.TrimSpace(in))
	case "backspace", "ctrl+h":
		if len(e.input) == 0 {
			e.mode = e.idle()
		} else {
			e.input = e.input[:len(e.input)-1]
		}
	case "ctrl+u":
		e.input = nil
	default:
		if r := []rune(k); len(r) == 1 {
			e.input = append(e.input, r[0])
		} else if k == "space" {
			e.input = append(e.input, ' ')
		}
	}
	return Result{}
}

// exCommand runs the commands the editor knows (line numbers, :noh) and
// hands the others to the host.
func (e *Editor) exCommand(c string) Result {
	switch {
	case c == "":
		return Result{}
	case c == "noh" || c == "nohlsearch":
		e.lastSearch = ""
		return Result{}
	case c == "$":
		e.cur.Row = len(e.lines) - 1
		e.cur.Col = firstNonBlank(e.lines[e.cur.Row])
		return Result{}
	}
	num := c
	if e.keymap == MicroKeys {
		if c == "goto" {
			return Result{} // ctrl+l, then enter without a line number
		}
		if rest, ok := strings.CutPrefix(c, "goto "); ok {
			num = strings.TrimSpace(rest)
		}
	}
	if n, err := strconv.Atoi(num); err == nil {
		e.cur.Row = max(min(n-1, len(e.lines)-1), 0)
		e.cur.Col = firstNonBlank(e.lines[e.cur.Row])
		return Result{}
	}
	return Result{Command: c}
}

// ---- normal and visual ------------------------------------------------------

func splitCount(s string) (int, string) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' && !(i == 0 && s[i] == '0') {
		i++
	}
	if i == 0 {
		return 0, s
	}
	n, _ := strconv.Atoi(s[:i])
	return n, s[i:]
}

func (e *Editor) normalKey(k string) Result {
	if e.mode == Normal && len(e.Items) > 0 {
		e.Items = nil
	}
	// Keys that are not single characters (and not counts or pending args).
	switch k {
	case "space":
		k = " "
	case "esc", "ctrl+c":
		if e.mode == Visual || e.mode == VisualLine {
			e.mode = Normal
		}
		e.pending = ""
		e.regWait, e.toClip = false, false
		return Result{}
	}
	// "+ and "* name the system clipboard for the next yank or delete;
	// other registers are not supported (the unnamed one is used).
	if e.regWait {
		e.regWait = false
		e.toClip = k == "+" || k == "*"
		return Result{}
	}
	if k == `"` && (e.pending == "" || isCount(e.pending)) {
		e.regWait = true
		return Result{}
	}
	if e.pending == "" {
		e.cmdKeys = nil
	}
	e.cmdKeys = append(e.cmdKeys, k)
	e.pending += keyToken(k)
	gen := e.regGen
	res := e.runPending()
	if e.pending == "" && e.toClip {
		e.toClip = false
		if e.regGen != gen {
			res.Clipboard = e.Register()
		}
	}
	return res
}

func isCount(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}

// Named keys become single private-use runes in the pending string, so
// that every token is one rune (and "<" stays the shift operator).
const (
	kUp        = "\uE000"
	kDown      = "\uE001"
	kLeft      = "\uE002"
	kRight     = "\uE003"
	kHome      = "\uE004"
	kEnd       = "\uE005"
	kPgUp      = "\uE006"
	kPgDown    = "\uE007"
	kCtrlD     = "\uE008"
	kCtrlU     = "\uE009"
	kCtrlF     = "\uE00A"
	kCtrlB     = "\uE00B"
	kCtrlR     = "\uE00C"
	kCtrlN     = "\uE00D"
	kCtrlP     = "\uE00E"
	kEnter     = "\uE00F"
	kBackspace = "\uE010"
	kDelete    = "\uE011"
	kInsert    = "\uE012"
	kOther     = "\uE0FF"
)

var namedKeys = map[string]string{
	"up": kUp, "down": kDown, "left": kLeft, "right": kRight, "home": kHome, "end": kEnd,
	"pgup": kPgUp, "pgdown": kPgDown, "ctrl+d": kCtrlD, "ctrl+u": kCtrlU, "ctrl+f": kCtrlF,
	"ctrl+b": kCtrlB, "ctrl+r": kCtrlR, "ctrl+n": kCtrlN, "ctrl+p": kCtrlP, "enter": kEnter,
	"backspace": kBackspace, "delete": kDelete, "insert": kInsert,
}

func keyToken(k string) string {
	if len([]rune(k)) == 1 {
		return k
	}
	if t, ok := namedKeys[k]; ok {
		return t
	}
	return kOther
}

// runPending parses e.pending; it keeps it when more keys are needed.
func (e *Editor) runPending() Result {
	p := e.pending
	count, rest := splitCount(p)
	if rest == "" {
		return Result{} // only a count so far
	}
	n := max(count, 1)
	visual := e.mode == Visual || e.mode == VisualLine

	// Operators (or visual-mode operations).
	if op := []rune(rest)[0]; strings.ContainsRune("dcy<>", op) {
		ops := string(op)
		if visual {
			e.pending = ""
			return e.visualOp(ops)
		}
		count2, motion := splitCount(rest[len(ops):])
		if motion == "" {
			return Result{} // wait for the motion
		}
		if count2 > 0 {
			n *= count2
		}
		if motion == ops { // dd, cc, yy, >>, <<
			e.pending = ""
			return e.lineOp(ops, n)
		}
		from, to, linewise, inclusive, ok, more := e.motionRange(motion, n, ops == "c")
		if more {
			return Result{}
		}
		e.pending = ""
		if !ok {
			return Result{}
		}
		return e.applyOp(ops, from, to, linewise, inclusive)
	}

	// Motions.
	e.hasCount = count > 0
	if to, _, _, ok, more := e.motion(rest, n); more {
		return Result{}
	} else if ok {
		e.pending = ""
		e.cur = to
		switch rest {
		case "j", "k", kUp, kDown, kCtrlD, kCtrlU, kCtrlF, kCtrlB, kPgUp, kPgDown, kCtrlN, kCtrlP:
			e.cur.Col = min(e.want, e.lastCol(e.cur.Row))
		default:
			e.want = e.cur.Col
		}
		return Result{}
	}

	e.pending = ""
	if visual {
		return e.visualKey(rest)
	}
	return e.command(rest, n, count > 0)
}

// command runs a normal-mode command that is not a motion or an operator.
func (e *Editor) command(c string, n int, hasCount bool) Result {
	row := e.cur.Row
	switch {
	case c == "i", c == kInsert:
		if e.startChange(c) {
			e.mode = Insert
		}
	case c == "a":
		if e.startChange(c) {
			e.mode = Insert
			if len(e.lines[row]) > 0 {
				e.cur.Col++
			}
		}
	case c == "I":
		if e.startChange(c) {
			e.mode = Insert
			e.cur.Col = leadingBlanks(e.lines[row])
		}
	case c == "A":
		if e.startChange(c) {
			e.mode = Insert
			e.cur.Col = len(e.lines[row])
		}
	case c == "o", c == "O":
		if e.startChange(c) {
			ind := e.openIndent(row, c == "o")
			at := row + 1
			if c == "O" {
				at = row
			}
			e.lines = append(e.lines[:at], append([][]rune{ind}, e.lines[at:]...)...)
			e.cur = Pos{at, len(ind)}
			e.mode = Insert
			e.changed()
		}
	case c == "x", c == kDelete:
		if len(e.lines[row]) > 0 && e.startChange(c) {
			end := min(e.cur.Col+n, len(e.lines[row]))
			e.yank(e.lines[row][e.cur.Col:end], false)
			e.lines[row] = append(e.lines[row][:e.cur.Col:e.cur.Col], e.lines[row][end:]...)
			e.changed()
		}
	case c == "X":
		if e.cur.Col > 0 && e.startChange(c) {
			from := max(e.cur.Col-n, 0)
			e.yank(e.lines[row][from:e.cur.Col], false)
			e.lines[row] = append(e.lines[row][:from:from], e.lines[row][e.cur.Col:]...)
			e.cur.Col = from
			e.changed()
		}
	case c == "D", c == "C":
		if e.startChange(c) {
			e.yank(e.lines[row][e.cur.Col:], false)
			e.lines[row] = e.lines[row][:e.cur.Col:e.cur.Col]
			if c == "C" {
				e.mode = Insert
			}
			e.changed()
		}
	case c == "s":
		if e.startChange(c) {
			end := min(e.cur.Col+n, len(e.lines[row]))
			e.lines[row] = append(e.lines[row][:e.cur.Col:e.cur.Col], e.lines[row][end:]...)
			e.mode = Insert
			e.changed()
		}
	case c == "S":
		return e.lineOp("c", n)
	case c == "Y":
		return e.lineOp("y", n)
	case c == "r":
		e.pending = "r" // wait for the character
		if hasCount {
			e.pending = strconv.Itoa(n) + "r"
		}
	case strings.HasPrefix(c, "r") && len([]rune(c)) == 2:
		ch := []rune(c)[1]
		if e.cur.Col+n <= len(e.lines[row]) && e.startChange("r", string(ch)) {
			for i := 0; i < n; i++ {
				e.lines[row][e.cur.Col+i] = ch
			}
			e.cur.Col += n - 1
			e.changed()
		}
	case c == "~":
		if len(e.lines[row]) > 0 && e.startChange(c) {
			for i := 0; i < n && e.cur.Col < len(e.lines[row]); i++ {
				e.lines[row][e.cur.Col] = swapCase(e.lines[row][e.cur.Col])
				e.cur.Col++
			}
			e.changed()
		}
	case c == "J":
		if row+1 < len(e.lines) && e.startChange(c) {
			for i := 0; i < max(n-1, 1) && row+1 < len(e.lines); i++ {
				next := []rune(strings.TrimLeft(string(e.lines[row+1]), " "))
				cur := []rune(strings.TrimRight(string(e.lines[row]), " "))
				e.cur.Col = len(cur)
				if len(next) > 0 {
					cur = append(cur, ' ')
				}
				e.lines[row] = append(cur, next...)
				e.lines = append(e.lines[:row+1], e.lines[row+2:]...)
			}
			e.changed()
		}
	case c == "p", c == "P":
		if e.reg != nil && e.startChange(c) {
			for i := 0; i < n; i++ {
				e.put(c == "P")
			}
			e.changed()
		}
	case c == "u":
		e.Undo()
	case c == kCtrlR:
		e.Redo()
	case c == ".":
		if e.lastChange != nil {
			keys := e.lastChange
			e.replaying = true
			for i := 0; i < n; i++ {
				for _, k := range keys {
					e.Key(k)
				}
			}
			e.replaying = false
		}
	case c == "v":
		e.mode, e.vstart = Visual, e.cur
	case c == "V":
		e.mode, e.vstart = VisualLine, e.cur
	case c == ":":
		e.mode, e.input = Command, nil
	case c == "/", c == "?":
		e.mode, e.input, e.searchBack = Search, nil, c == "?"
	case c == "n", c == "N":
		if e.lastSearch == "" {
			e.Message = "no previous search"
		} else {
			e.search(e.lastSearch, e.lastBack != (c == "N"), n)
		}
	case c == "*", c == "#":
		if w := e.wordAt(e.cur); w != "" {
			e.lastSearch, e.lastBack = w, c == "#"
			e.search(w, c == "#", n)
		}
	case c == "K":
		return Result{Doc: true}
	case c == "z":
		e.pending = "z"
	case c == "zz":
		e.top = max(e.cur.Row-e.Height/2, 0)
	case c == "zt":
		e.top = e.cur.Row
	case c == "zb":
		e.top = max(e.cur.Row-e.Height+1, 0)
	case c == "g":
		e.pending = "g"
	}
	return Result{}
}

func swapCase(r rune) rune {
	if unicode.IsUpper(r) {
		return unicode.ToLower(r)
	}
	return unicode.ToUpper(r)
}

// newLineIndent is the indentation of a line opened below (or above) row:
// the same, one level more after a line ending with ":" or a "- " item.
func (e *Editor) newLineIndent(row int, below bool) int {
	l := e.lines[row]
	ind := leadingSpaces(l)
	if !below {
		return ind
	}
	t := strings.TrimRight(string(l), " ")
	if strings.HasSuffix(t, ":") || strings.HasSuffix(t, ": |") || strings.HasSuffix(t, ": >") || strings.HasSuffix(t, ": |-") || strings.HasSuffix(t, ": >-") {
		ind += e.indentUnit()
		if strings.HasPrefix(strings.TrimLeft(t, " "), "- ") {
			ind += 2
		}
	} else if strings.HasPrefix(strings.TrimLeft(t, " "), "- ") {
		ind += 2 // continue the item's mapping
	}
	return ind
}

// openIndent is the indentation of a line opened below (or above) row; with
// TabIndent, the same blanks as row.
func (e *Editor) openIndent(row int, below bool) []rune {
	if e.TabIndent {
		return append([]rune(nil), e.lines[row][:leadingBlanks(e.lines[row])]...)
	}
	return []rune(strings.Repeat(" ", e.newLineIndent(row, below)))
}

// tabText is what the tab key inserts.
func (e *Editor) tabText() string {
	if e.TabIndent {
		return "\t"
	}
	return strings.Repeat(" ", e.indentUnit()-e.cur.Col%e.indentUnit())
}

// ---- motions ------------------------------------------------------------------

// motion computes where a motion goes. linewise: the motion moves by lines
// (for operators); inclusive: the end character is included. more: the
// motion needs another key.
func (e *Editor) motion(m string, n int) (to Pos, linewise, inclusive, ok, more bool) {
	cur := e.cur
	l := e.lines[cur.Row]
	last := len(e.lines) - 1
	page := max(e.Height-2, 1)
	switch m {
	case "h", kLeft, kBackspace:
		return Pos{cur.Row, max(cur.Col-n, 0)}, false, false, true, false
	case "l", kRight, " ":
		return Pos{cur.Row, min(cur.Col+n, max(len(l)-1, 0))}, false, false, true, false
	case "j", kDown, kCtrlN, kEnter, "+":
		r := min(cur.Row+n, last)
		if m == kEnter || m == "+" {
			return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
		}
		return Pos{r, cur.Col}, true, false, true, false
	case "k", kUp, kCtrlP, "-":
		r := max(cur.Row-n, 0)
		if m == "-" {
			return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
		}
		return Pos{r, cur.Col}, true, false, true, false
	case "0", kHome:
		return Pos{cur.Row, 0}, false, false, true, false
	case "^", "_":
		return Pos{cur.Row, firstNonBlank(l)}, false, false, true, false
	case "$", kEnd:
		r := min(cur.Row+n-1, last)
		return Pos{r, max(len(e.lines[r])-1, 0)}, false, true, true, false
	case "w", "W":
		p := cur
		for i := 0; i < n; i++ {
			p = e.nextWord(p, m == "W")
		}
		return p, false, false, true, false
	case "b", "B":
		p := cur
		for i := 0; i < n; i++ {
			p = e.prevWord(p, m == "B")
		}
		return p, false, false, true, false
	case "e", "E":
		p := cur
		for i := 0; i < n; i++ {
			p = e.wordEnd(p, m == "E")
		}
		return p, false, true, true, false
	case "G":
		r := last
		if e.hasCount {
			r = min(n-1, last)
		}
		return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
	case "g":
		return cur, false, false, false, true
	case "gg":
		r := min(n-1, last)
		return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
	case "ge":
		p := cur
		for i := 0; i < n; i++ {
			p = e.prevWordEnd(p)
		}
		return p, false, true, true, false
	case "}":
		r := cur.Row
		for i := 0; i < n; i++ {
			r++
			for r < last && strings.TrimSpace(string(e.lines[r])) != "" {
				r++
			}
		}
		return Pos{min(r, last), 0}, false, false, true, false
	case "{":
		r := cur.Row
		for i := 0; i < n; i++ {
			r--
			for r > 0 && strings.TrimSpace(string(e.lines[r])) != "" {
				r--
			}
		}
		return Pos{max(r, 0), 0}, false, false, true, false
	case kCtrlD:
		return Pos{min(cur.Row+page/2, last), cur.Col}, true, false, true, false
	case kCtrlU:
		return Pos{max(cur.Row-page/2, 0), cur.Col}, true, false, true, false
	case kCtrlF, kPgDown:
		e.top = min(e.top+page, last)
		return Pos{min(cur.Row+page, last), cur.Col}, true, false, true, false
	case kCtrlB, kPgUp:
		e.top = max(e.top-page, 0)
		return Pos{max(cur.Row-page, 0), cur.Col}, true, false, true, false
	case "H":
		r := min(e.top+n-1, last)
		return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
	case "L":
		r := max(min(e.top+e.Height-n, last), 0)
		return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
	case "M":
		r := min(e.top+e.Height/2, last)
		return Pos{r, firstNonBlank(e.lines[r])}, true, false, true, false
	case "%":
		if p, ok := e.matchBracket(cur); ok {
			return p, false, true, true, false
		}
		return cur, false, false, false, false
	case "f", "F", "t", "T":
		return cur, false, false, false, true
	case ";", ",":
		if e.lastFind == "" {
			return cur, false, false, false, false
		}
		f := e.lastFind
		if m == "," {
			f = map[byte]string{'f': "F", 'F': "f", 't': "T", 'T': "t"}[f[0]] + f[1:]
		}
		p, ok := e.find(f, n)
		return p, false, f[0] == 'f' || f[0] == 't', ok, false
	}
	if len(m) >= 2 && strings.ContainsRune("fFtT", rune(m[0])) && len([]rune(m[1:])) == 1 {
		e.lastFind = m
		p, ok := e.find(m, n)
		return p, false, m[0] == 'f' || m[0] == 't', ok, false
	}
	return cur, false, false, false, false
}

func (e *Editor) find(f string, n int) (Pos, bool) {
	ch := []rune(f[1:])[0]
	l := e.lines[e.cur.Row]
	c := e.cur.Col
	for i := 0; i < n; i++ {
		found := false
		switch f[0] {
		case 'f', 't':
			start := c + 1
			if f[0] == 't' && i == 0 {
				start = c + 2
			}
			for j := start; j < len(l); j++ {
				if l[j] == ch {
					c, found = j, true
					break
				}
			}
		case 'F', 'T':
			start := c - 1
			if f[0] == 'T' && i == 0 {
				start = c - 2
			}
			for j := start; j >= 0; j-- {
				if l[j] == ch {
					c, found = j, true
					break
				}
			}
		}
		if !found {
			return e.cur, false
		}
	}
	switch f[0] {
	case 't':
		c--
	case 'T':
		c++
	}
	return Pos{e.cur.Row, c}, true
}

func (e *Editor) at(p Pos) (rune, bool) {
	l := e.lines[p.Row]
	if p.Col < len(l) {
		return l[p.Col], true
	}
	return '\n', false
}

// step moves one character forward across lines (end of line counts as a
// blank); false at the end of the text.
func (e *Editor) step(p Pos) (Pos, bool) {
	if p.Col < len(e.lines[p.Row]) {
		p.Col++
		if p.Col < len(e.lines[p.Row]) {
			return p, true
		}
	}
	if p.Row+1 >= len(e.lines) {
		return p, false
	}
	return Pos{p.Row + 1, 0}, true
}

func (e *Editor) stepBack(p Pos) (Pos, bool) {
	if p.Col > 0 {
		p.Col = min(p.Col-1, max(len(e.lines[p.Row])-1, 0))
		return p, true
	}
	if p.Row == 0 {
		return p, false
	}
	r := p.Row - 1
	return Pos{r, len(e.lines[r])}, true // the "newline" position
}

func (e *Editor) classAt(p Pos, big bool) class {
	r, ok := e.at(p)
	if !ok {
		return 0
	}
	return runeClass(r, big)
}

func (e *Editor) nextWord(p Pos, big bool) Pos {
	start := e.classAt(p, big)
	q, ok := p, true
	// leave the current word
	for ok && start != 0 && e.classAt(q, big) == start && q.Row == p.Row {
		q, ok = e.step(q)
	}
	// skip blanks (an empty line is a word)
	for ok && e.classAt(q, big) == 0 {
		if len(e.lines[q.Row]) == 0 && q.Row != p.Row {
			return q
		}
		q, ok = e.step(q)
	}
	if !ok {
		last := len(e.lines) - 1
		return Pos{last, max(len(e.lines[last])-1, 0)}
	}
	return q
}

func (e *Editor) prevWord(p Pos, big bool) Pos {
	q, ok := e.stepBack(p)
	for ok && e.classAt(q, big) == 0 {
		if len(e.lines[q.Row]) == 0 {
			return q
		}
		q, ok = e.stepBack(q)
	}
	c := e.classAt(q, big)
	for ok {
		r, ok2 := e.stepBack(q)
		if !ok2 || r.Row != q.Row || e.classAt(r, big) != c {
			break
		}
		q = r
	}
	return q
}

func (e *Editor) wordEnd(p Pos, big bool) Pos {
	q, ok := e.step(p)
	for ok && e.classAt(q, big) == 0 {
		q, ok = e.step(q)
	}
	c := e.classAt(q, big)
	for ok {
		r, ok2 := e.step(q)
		if !ok2 || r.Row != q.Row || e.classAt(r, big) != c {
			break
		}
		q = r
	}
	return q
}

func (e *Editor) prevWordEnd(p Pos) Pos {
	c := e.classAt(p, false)
	q, ok := p, true
	for ok && e.classAt(q, false) == c && c != 0 {
		q, ok = e.stepBack(q)
	}
	for ok && e.classAt(q, false) == 0 {
		q, ok = e.stepBack(q)
	}
	return q
}

func (e *Editor) wordAt(p Pos) string {
	l := e.lines[p.Row]
	if p.Col >= len(l) || runeClass(l[p.Col], false) != 1 {
		return ""
	}
	a, b := p.Col, p.Col
	for a > 0 && runeClass(l[a-1], false) == 1 {
		a--
	}
	for b < len(l) && runeClass(l[b], false) == 1 {
		b++
	}
	return string(l[a:b])
}

var brackets = map[rune]rune{'(': ')', '[': ']', '{': '}', ')': '(', ']': '[', '}': '{'}

func (e *Editor) matchBracket(p Pos) (Pos, bool) {
	l := e.lines[p.Row]
	c := p.Col
	for c < len(l) && brackets[l[c]] == 0 {
		c++
	}
	if c >= len(l) {
		return p, false
	}
	open := l[c]
	close := brackets[open]
	forward := strings.ContainsRune("([{", open)
	depth := 0
	q, ok := Pos{p.Row, c}, true
	for ok {
		r, _ := e.at(q)
		switch r {
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return q, true
			}
		}
		if forward {
			q, ok = e.step(q)
		} else {
			q, ok = e.stepBack(q)
		}
	}
	return p, false
}

// motionRange is a motion or a text object as a range for an operator.
func (e *Editor) motionRange(m string, n int, forOp bool) (from, to Pos, linewise, inclusive, ok, more bool) {
	if m == "i" || m == "a" {
		return Pos{}, Pos{}, false, false, false, true
	}
	if len(m) == 2 && (m[0] == 'i' || m[0] == 'a') {
		from, to, ok := e.textObject(m)
		return from, to, false, true, ok, false
	}
	// cw behaves like ce (vim).
	if forOp && (m == "w" || m == "W") {
		if r, ok := e.at(e.cur); ok && !unicode.IsSpace(r) {
			m = map[string]string{"w": "e", "W": "E"}[m]
		}
	}
	to, linewise, inclusive, ok, more = e.motion(m, n)
	if !ok || more {
		return
	}
	from = e.cur
	if to.before(from) {
		from, to = to, from
	}
	// w across lines stops at the end of the line for operators.
	if (m == "w" || m == "W") && to.Row > from.Row && !inclusive {
		to = Pos{from.Row, len(e.lines[from.Row])}
		if to.Col == from.Col {
			to = Pos{from.Row + 1, 0}
		}
	}
	return from, to, linewise, inclusive, true, false
}

func (e *Editor) textObject(m string) (Pos, Pos, bool) {
	l := e.lines[e.cur.Row]
	row := e.cur.Row
	inner := m[0] == 'i'
	switch m[1] {
	case 'w', 'W':
		if len(l) == 0 {
			return e.cur, e.cur, false
		}
		big := m[1] == 'W'
		c := min(e.cur.Col, len(l)-1)
		cls := runeClass(l[c], big)
		a, b := c, c
		for a > 0 && runeClass(l[a-1], big) == cls {
			a--
		}
		for b+1 < len(l) && runeClass(l[b+1], big) == cls {
			b++
		}
		if !inner {
			for b+1 < len(l) && unicode.IsSpace(l[b+1]) {
				b++
			}
		}
		return Pos{row, a}, Pos{row, b}, true
	case '"', '\'', '`':
		q := rune(m[1])
		var idx []int
		for i, r := range l {
			if r == q && (i == 0 || l[i-1] != '\\') {
				idx = append(idx, i)
			}
		}
		for i := 0; i+1 < len(idx); i += 2 {
			if e.cur.Col >= idx[i] && e.cur.Col <= idx[i+1] || e.cur.Col < idx[i] {
				a, b := idx[i], idx[i+1]
				if inner {
					if b == a+1 {
						return Pos{row, a + 1}, Pos{row, a}, true // empty
					}
					return Pos{row, a + 1}, Pos{row, b - 1}, true
				}
				return Pos{row, a}, Pos{row, b}, true
			}
		}
	case '(', ')', 'b', '[', ']', '{', '}', 'B':
		open := map[byte]rune{'(': '(', ')': '(', 'b': '(', '[': '[', ']': '[', '{': '{', '}': '{', 'B': '{'}[m[1]]
		closeR := brackets[open]
		depth := 0
		q, ok := e.cur, true
		var start Pos
		found := false
		for ok {
			r, _ := e.at(q)
			if r == closeR && q != e.cur {
				depth++
			} else if r == open {
				if depth == 0 {
					start, found = q, true
					break
				}
				depth--
			}
			q, ok = e.stepBack(q)
		}
		if !found {
			return e.cur, e.cur, false
		}
		saved := e.cur
		e.cur = start
		end, ok := e.matchBracket(start)
		e.cur = saved
		if !ok {
			return e.cur, e.cur, false
		}
		if inner {
			a, _ := e.step(start)
			b, _ := e.stepBack(end)
			return a, b, true
		}
		return start, end, true
	}
	return e.cur, e.cur, false
}

// ---- operators ----------------------------------------------------------------

func (e *Editor) yank(text []rune, lines bool) {
	e.reg = [][]rune{append([]rune(nil), text...)}
	e.regLines = lines
	e.regGen++
}

// Register returns the text of the unnamed register (whole lines end with
// a newline).
func (e *Editor) Register() string {
	var parts []string
	for _, l := range e.reg {
		parts = append(parts, string(l))
	}
	s := strings.Join(parts, "\n")
	if e.regLines && len(e.reg) > 0 {
		s += "\n"
	}
	return s
}

// lineOp applies an operator to n whole lines from the cursor.
func (e *Editor) lineOp(op string, n int) Result {
	from := e.cur.Row
	to := min(from+n-1, len(e.lines)-1)
	return e.applyOp(op, Pos{from, 0}, Pos{to, max(len(e.lines[to])-1, 0)}, true, true)
}

// applyOp runs operator op on a range.
func (e *Editor) applyOp(op string, from, to Pos, linewise, inclusive bool) Result {
	if op == "y" {
		e.yankRange(from, to, linewise, inclusive)
		e.cur = from
		if linewise {
			e.cur.Col = min(e.cur.Col, e.lastCol(e.cur.Row))
		}
		return Result{}
	}
	if !e.startChange() {
		return Result{}
	}
	switch op {
	case ">", "<":
		for r := from.Row; r <= to.Row; r++ {
			e.shift(r, op == ">")
		}
		e.cur = Pos{from.Row, firstNonBlank(e.lines[from.Row])}
	case "d", "c":
		e.yankRange(from, to, linewise, inclusive)
		if linewise {
			if op == "c" {
				ind := append([]rune(nil), e.lines[from.Row][:leadingBlanks(e.lines[from.Row])]...)
				e.lines = append(e.lines[:from.Row], append([][]rune{ind}, e.lines[to.Row+1:]...)...)
				e.cur = Pos{from.Row, len(ind)}
			} else {
				e.lines = append(e.lines[:from.Row], e.lines[to.Row+1:]...)
				if len(e.lines) == 0 {
					e.lines = [][]rune{{}}
				}
				r := min(from.Row, len(e.lines)-1)
				e.cur = Pos{r, firstNonBlank(e.lines[r])}
			}
		} else {
			e.deleteRange(from, to, inclusive)
			e.cur = from
		}
		if op == "c" {
			e.mode = Insert
		}
	}
	e.changed()
	return Result{}
}

func (e *Editor) shift(row int, right bool) {
	l := e.lines[row]
	if len(l) == 0 {
		return
	}
	u := e.indentUnit()
	switch {
	case right && e.TabIndent:
		e.lines[row] = append([]rune{'\t'}, l...)
	case right:
		e.lines[row] = append([]rune(strings.Repeat(" ", u)), l...)
	case l[0] == '\t':
		e.lines[row] = l[1:]
	default:
		k := min(leadingSpaces(l), u)
		e.lines[row] = l[k:]
	}
}

func (e *Editor) yankRange(from, to Pos, linewise, inclusive bool) {
	if linewise {
		var lines [][]rune
		for r := from.Row; r <= to.Row; r++ {
			lines = append(lines, append([]rune(nil), e.lines[r]...))
		}
		e.reg, e.regLines = lines, true
		e.regGen++
		return
	}
	end := to
	if inclusive {
		end.Col++
	}
	e.reg, e.regLines = e.slice(from, end), false
	e.regGen++
}

// slice copies the text from from to to (excluded), one slice per line.
func (e *Editor) slice(from, to Pos) [][]rune {
	var lines [][]rune
	for r := from.Row; r <= to.Row; r++ {
		l := e.lines[r]
		a, b := 0, len(l)
		if r == from.Row {
			a = min(from.Col, len(l))
		}
		if r == to.Row {
			b = min(to.Col, len(l))
		}
		if a > b {
			a = b
		}
		lines = append(lines, append([]rune(nil), l[a:b]...))
	}
	return lines
}

func (e *Editor) deleteRange(from, to Pos, inclusive bool) {
	end := to
	if inclusive {
		end.Col++
	}
	first := e.lines[from.Row]
	last := e.lines[end.Row]
	a := min(from.Col, len(first))
	b := min(end.Col, len(last))
	joined := append(append([]rune(nil), first[:a]...), last[b:]...)
	e.lines = append(e.lines[:from.Row], append([][]rune{joined}, e.lines[end.Row+1:]...)...)
}

// put pastes the register after (or before) the cursor.
func (e *Editor) put(before bool) {
	if e.regLines {
		at := e.cur.Row + 1
		if before {
			at = e.cur.Row
		}
		var ins [][]rune
		for _, l := range e.reg {
			ins = append(ins, append([]rune(nil), l...))
		}
		e.lines = append(e.lines[:at], append(ins, e.lines[at:]...)...)
		e.cur = Pos{at, firstNonBlank(e.lines[at])}
		return
	}
	col := e.cur.Col
	if !before && len(e.lines[e.cur.Row]) > 0 {
		col++
	}
	e.cur.Col = col
	var parts []string
	for _, l := range e.reg {
		parts = append(parts, string(l))
	}
	e.insertRawNoIndent(strings.Join(parts, "\n"))
	e.cur.Col = max(e.cur.Col-1, 0)
}

// visualOp applies an operator to the visual selection.
func (e *Editor) visualOp(op string) Result {
	from, to, lines, _ := e.Selection()
	e.mode = Normal
	e.noRecord = true
	defer func() { e.noRecord = false }()
	if op == "c" && lines {
		return e.applyOp("c", Pos{from.Row, 0}, Pos{to.Row, 0}, true, true)
	}
	return e.applyOp(op, from, to, lines, true)
}

func (e *Editor) visualKey(k string) Result {
	switch k {
	case "v":
		if e.mode == Visual {
			e.mode = Normal
		} else {
			e.mode = Visual
		}
	case "V":
		if e.mode == VisualLine {
			e.mode = Normal
		} else {
			e.mode = VisualLine
		}
	case "o":
		e.vstart, e.cur = e.cur, e.vstart
	case "x":
		return e.visualOp("d")
	case "J":
		from, to, _, _ := e.Selection()
		e.mode = Normal
		e.cur = from
		return e.command("J", to.Row-from.Row+1, true)
	case "~", "u", "U":
		from, to, lines, _ := e.Selection()
		if !e.startChange() {
			return Result{}
		}
		for r := from.Row; r <= to.Row; r++ {
			a, b := 0, len(e.lines[r])
			if !lines {
				if r == from.Row {
					a = from.Col
				}
				if r == to.Row {
					b = min(to.Col+1, b)
				}
			}
			for c := a; c < b; c++ {
				ch := e.lines[r][c]
				switch k {
				case "~":
					ch = swapCase(ch)
				case "u":
					ch = unicode.ToLower(ch)
				case "U":
					ch = unicode.ToUpper(ch)
				}
				e.lines[r][c] = ch
			}
		}
		e.mode = Normal
		e.cur = from
		e.changed()
	case "p", "P":
		if e.reg == nil {
			return Result{}
		}
		reg, regLines := e.reg, e.regLines
		e.visualOp("d")
		e.reg, e.regLines = reg, regLines
		e.put(true)
		e.changed()
	case ":":
		e.mode, e.input = Command, nil
	case "K":
		return Result{Doc: true}
	}
	return Result{}
}

// ---- insert ---------------------------------------------------------------------

func (e *Editor) insertKey(k string) Result {
	if len(e.Items) > 0 {
		switch k {
		case "ctrl+n", "down", "tab":
			e.Selected = (e.Selected + 1) % len(e.Items)
			return Result{}
		case "ctrl+p", "up", "shift+tab":
			e.Selected = (e.Selected - 1 + len(e.Items)) % len(e.Items)
			return Result{}
		case "enter", "ctrl+y":
			e.acceptCompletion()
			return Result{Changed: true}
		case "esc", "ctrl+e":
			e.Items = nil
			if k == "ctrl+e" {
				return Result{}
			}
		}
	}
	row := e.cur.Row
	switch k {
	case "esc", "ctrl+c":
		e.Items = nil
		e.mode = Normal
		e.cur.Col = max(e.cur.Col-1, 0)
		// drop the trailing blanks of an auto-indented empty line
		if strings.TrimSpace(string(e.lines[row])) == "" && len(e.lines[row]) > 0 {
			e.lines[row] = e.lines[row][:0]
			e.cur.Col = 0
			e.changed()
		}
	case "enter":
		e.newline()
		e.changed()
	case "backspace", "ctrl+h":
		e.backspace()
		e.changed()
	case "delete":
		l := e.lines[row]
		if e.cur.Col < len(l) {
			e.lines[row] = append(l[:e.cur.Col:e.cur.Col], l[e.cur.Col+1:]...)
		} else if row+1 < len(e.lines) {
			e.lines[row] = append(l, e.lines[row+1]...)
			e.lines = append(e.lines[:row+1], e.lines[row+2:]...)
		}
		e.changed()
	case "tab":
		e.insertRawNoIndent(e.tabText())
		e.changed()
	case "shift+tab":
		n := len(e.lines[row])
		e.shift(row, false)
		e.cur.Col = max(e.cur.Col-(n-len(e.lines[row])), 0)
		e.changed()
	case "ctrl+w":
		l := e.lines[row]
		c := e.cur.Col
		for c > 0 && l[c-1] == ' ' {
			c--
		}
		for c > 0 && l[c-1] != ' ' {
			c--
		}
		e.lines[row] = append(l[:c:c], l[e.cur.Col:]...)
		e.cur.Col = c
		e.changed()
	case "ctrl+u":
		l := e.lines[row]
		c := leadingBlanks(l)
		if e.cur.Col <= c {
			c = 0
		}
		e.lines[row] = append(l[:c:c], l[e.cur.Col:]...)
		e.cur.Col = c
		e.changed()
	case "left":
		e.cur.Col = max(e.cur.Col-1, 0)
	case "right":
		e.cur.Col = min(e.cur.Col+1, len(e.lines[row]))
	case "up":
		e.cur.Row = max(row-1, 0)
		e.cur.Col = min(e.cur.Col, len(e.lines[e.cur.Row]))
	case "down":
		e.cur.Row = min(row+1, len(e.lines)-1)
		e.cur.Col = min(e.cur.Col, len(e.lines[e.cur.Row]))
	case "home":
		e.cur.Col = 0
	case "end":
		e.cur.Col = len(e.lines[row])
	case "ctrl+@", "ctrl+ ", "ctrl+space", "ctrl+n", "ctrl+p":
		return Result{} // the host opens the completion
	case "space":
		e.insertRawNoIndent(" ")
		e.changed()
	default:
		if r := []rune(k); len(r) == 1 {
			e.insertRawNoIndent(k)
			// typing ":" right after a key, or "-" at the start: nothing else to do
			e.changed()
		}
	}
	return Result{}
}

func (e *Editor) newline() {
	row := e.cur.Row
	l := e.lines[row]
	before := append([]rune(nil), l[:e.cur.Col]...)
	blanks := " "
	if e.TabIndent {
		blanks = " \t"
	}
	after := []rune(strings.TrimLeft(string(l[e.cur.Col:]), blanks))
	e.lines[row] = []rune(strings.TrimRight(string(before), blanks))
	ind := e.openIndent(row, true)
	if strings.TrimSpace(string(before)) == "" {
		ind = before // an empty line keeps its indentation
	}
	nl := append(append([]rune(nil), ind...), after...)
	e.lines = append(e.lines[:row+1], append([][]rune{nl}, e.lines[row+1:]...)...)
	e.cur = Pos{row + 1, len(ind)}
}

func (e *Editor) backspace() {
	row := e.cur.Row
	l := e.lines[row]
	if e.cur.Col == 0 {
		if row == 0 {
			return
		}
		prev := e.lines[row-1]
		e.cur = Pos{row - 1, len(prev)}
		e.lines[row-1] = append(prev, l...)
		e.lines = append(e.lines[:row], e.lines[row+1:]...)
		return
	}
	n := 1
	// in the indentation, remove a whole level
	if l[e.cur.Col-1] != '\t' && strings.TrimSpace(string(l[:e.cur.Col])) == "" {
		u := e.indentUnit()
		n = e.cur.Col % u
		if n == 0 {
			n = u
		}
	}
	e.lines[row] = append(l[:e.cur.Col-n:e.cur.Col-n], l[e.cur.Col:]...)
	e.cur.Col -= n
}

// insertRawNoIndent inserts text at the cursor; newlines split lines as is.
func (e *Editor) insertRawNoIndent(s string) {
	row := e.cur.Row
	l := e.lines[row]
	col := min(e.cur.Col, len(l))
	head := append([]rune(nil), l[:col]...)
	tail := append([]rune(nil), l[col:]...)
	parts := strings.Split(s, "\n")
	if len(parts) == 1 {
		e.lines[row] = append(append(head, []rune(s)...), tail...)
		e.cur.Col = col + len([]rune(s))
		return
	}
	newLines := [][]rune{append(head, []rune(parts[0])...)}
	for _, p := range parts[1 : len(parts)-1] {
		newLines = append(newLines, []rune(p))
	}
	lastPart := []rune(parts[len(parts)-1])
	newLines = append(newLines, append(append([]rune(nil), lastPart...), tail...))
	e.lines = append(e.lines[:row], append(newLines, e.lines[row+1:]...)...)
	e.cur = Pos{row + len(parts) - 1, len(lastPart)}
}

// insertRaw inserts pasted text.
func (e *Editor) insertRaw(s string) { e.insertRawNoIndent(s) }

// ---- completion ----------------------------------------------------------------

// SetCompletion shows items for the word that starts at column from of the
// cursor's line (nil hides the popup).
func (e *Editor) SetCompletion(items []Item, from int) {
	if e.mode != Insert {
		items = nil
	}
	keep := ""
	if e.Selected >= 0 && e.Selected < len(e.Items) {
		keep = e.Items[e.Selected].Label
	}
	e.Items, e.compFrom, e.Selected = items, from, 0
	for i, it := range items {
		if it.Label == keep {
			e.Selected = i
		}
	}
}

func (e *Editor) acceptCompletion() {
	it := e.Items[e.Selected]
	e.Items = nil
	row := e.cur.Row
	l := e.lines[row]
	from := min(e.compFrom, e.cur.Col)
	base := leadingSpaces(l)
	if from > base {
		base = from
	}
	// remove the typed word, and an existing ": " after it when inserting a key
	rest := l[e.cur.Col:]
	e.lines[row] = append(l[:from:from], rest...)
	e.cur.Col = from
	text := it.Insert
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = strings.Repeat(" ", base) + lines[i]
	}
	e.insertRawNoIndent(strings.Join(lines, "\n"))
	e.changed()
}

// WordBefore returns the word being typed before the cursor (letters,
// digits, -, _, ., /) and where it starts.
func (e *Editor) WordBefore() (string, int) {
	l := e.lines[e.cur.Row]
	c := min(e.cur.Col, len(l))
	a := c
	for a > 0 {
		r := l[a-1]
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("-_./", r) {
			a--
			continue
		}
		break
	}
	return string(l[a:c]), a
}

// ---- search ---------------------------------------------------------------------

func smartCase(s string) bool { return s == strings.ToLower(s) }

func (e *Editor) search(pat string, back bool, n int) {
	if pat == "" {
		return
	}
	fold := smartCase(pat)
	needle := []rune(pat)
	if fold {
		needle = []rune(strings.ToLower(pat))
	}
	match := func(r, c int) bool {
		l := e.lines[r]
		if c+len(needle) > len(l) {
			return false
		}
		for i, ch := range needle {
			x := l[c+i]
			if fold {
				x = unicode.ToLower(x)
			}
			if x != ch {
				return false
			}
		}
		return true
	}
	p := e.cur
	total := 0
	for _, l := range e.lines {
		total += len(l) + 1
	}
	for i := 0; i < n; i++ {
		found := false
		q := p
		for steps := 0; steps <= total; steps++ {
			if back {
				if q.Col > 0 {
					q.Col--
				} else {
					q.Row = (q.Row - 1 + len(e.lines)) % len(e.lines)
					q.Col = len(e.lines[q.Row])
				}
			} else {
				q.Col++
				if q.Col > len(e.lines[q.Row]) {
					q = Pos{(q.Row + 1) % len(e.lines), 0}
				}
			}
			if match(q.Row, q.Col) {
				found = true
				break
			}
		}
		if !found {
			e.Message = "Pattern not found: " + pat
			return
		}
		p = q
	}
	e.cur = p
	e.want = p.Col
}

// Matches returns the columns where the last search matches on row (for
// highlighting).
func (e *Editor) Matches(row int) [][2]int {
	if e.lastSearch == "" || row < 0 || row >= len(e.lines) {
		return nil
	}
	l := e.lines[row]
	pat := e.lastSearch
	hay := string(l)
	if smartCase(pat) {
		hay = strings.ToLower(hay)
	}
	var out [][2]int
	rs := []rune(hay)
	pr := []rune(pat)
	for i := 0; i+len(pr) <= len(rs); i++ {
		if string(rs[i:i+len(pr)]) == string(pr) {
			out = append(out, [2]int{i, i + len(pr)})
			i += len(pr) - 1
		}
	}
	return out
}
