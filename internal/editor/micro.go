package editor

import "strings"

// Keymap is the set of keys the editor answers to.
type Keymap int

const (
	// VimKeys is modal editing, like vim.
	VimKeys Keymap = iota
	// MicroKeys has no modes, like the micro editor: typing inserts text,
	// shift with a movement selects, ctrl+s saves, ctrl+q closes, ctrl+c,
	// ctrl+x and ctrl+v copy, cut and paste, ctrl+z and ctrl+y undo and redo.
	MicroKeys
)

func (k Keymap) String() string {
	if k == MicroKeys {
		return "micro"
	}
	return "vim"
}

// ParseKeymap reads a keymap name: "vim" (or empty) or "micro".
func ParseKeymap(s string) (Keymap, bool) {
	switch s {
	case "", "vim":
		return VimKeys, true
	case "micro":
		return MicroKeys, true
	}
	return VimKeys, false
}

// Keymap returns the keys the editor answers to.
func (e *Editor) Keymap() Keymap { return e.keymap }

// SetKeymap switches between vim and micro keys.
func (e *Editor) SetKeymap(k Keymap) {
	e.keymap = k
	e.pending, e.input, e.Items = "", nil, nil
	e.selecting, e.typing = false, false
	e.mode = e.idle()
	e.clamp()
}

// idle is the mode the editor rests in: normal with vim keys, insert (the
// only one) with micro keys.
func (e *Editor) idle() Mode {
	if e.keymap == MicroKeys {
		return Insert
	}
	return Normal
}

// microMoves are the movements; with shift they extend the selection.
var microMoves = map[string]string{
	"left": "left", "right": "right", "up": "up", "down": "down",
	"ctrl+left": "wordLeft", "ctrl+right": "wordRight",
	"home": "home", "alt+left": "home", "end": "end", "alt+right": "end",
	"ctrl+up": "top", "ctrl+home": "top", "ctrl+down": "bottom", "ctrl+end": "bottom",
	"pgup": "pageUp", "pgdown": "pageDown",
}

const microReadOnly = "read-only: ctrl+e then edit makes it editable"

// microVertical tells whether k moves up or down, keeping the wanted column.
func microVertical(k string) bool {
	switch strings.Replace(k, "shift+", "", 1) {
	case "up", "down", "pgup", "pgdown":
		return true
	}
	return false
}

// microKey handles a key with micro keys. A ":" command (ctrl+e) or a
// search (ctrl+f) is typed in the Command and Search modes, as with vim
// keys.
func (e *Editor) microKey(k string) Result {
	last := e.lastKey
	e.lastKey = k
	join := e.typing
	e.typing = false
	if !microVertical(last) {
		e.want = e.cur.Col
	}

	if len(e.Items) > 0 {
		switch k {
		case "down":
			e.Selected = (e.Selected + 1) % len(e.Items)
			return Result{}
		case "up":
			e.Selected = (e.Selected - 1 + len(e.Items)) % len(e.Items)
			return Result{}
		case "enter", "tab":
			if e.edit(false) {
				e.acceptCompletion()
			}
			return Result{}
		case "esc":
			e.Items = nil
			return Result{}
		}
	}
	if m, ok := microMoves[strings.Replace(k, "shift+", "", 1)]; ok {
		e.microMove(m, strings.Contains(k, "shift+"))
		return Result{}
	}

	row := e.cur.Row
	switch k {
	case "esc":
		e.selecting = false
		e.Items = nil
	case "ctrl+s":
		return Result{Command: "w"}
	case "ctrl+q":
		if last == "ctrl+q" {
			return Result{Command: "q!"}
		}
		return Result{Command: "q"}
	case "ctrl+e":
		e.mode, e.input = Command, nil
	case "ctrl+l":
		e.mode, e.input = Command, []rune("goto ")
	case "ctrl+f":
		e.selecting = false
		e.mode, e.input, e.searchBack = Search, nil, false
	case "ctrl+n", "ctrl+p":
		if e.lastSearch == "" {
			e.Message = "nothing to find: ctrl+f searches"
			break
		}
		e.selecting = false
		e.search(e.lastSearch, k == "ctrl+p", 1)
	case "f1":
		return Result{Doc: true}
	case "ctrl+z", "ctrl+y":
		if e.ReadOnly {
			e.Message = microReadOnly
			break
		}
		e.selecting = false
		if k == "ctrl+z" {
			e.Undo()
		} else {
			e.Redo()
		}
	case "ctrl+a":
		end := len(e.lines) - 1
		e.anchor, e.selecting = Pos{}, true
		e.cur = Pos{end, len(e.lines[end])}
	case "ctrl+c", "ctrl+x":
		return e.microCopy(k == "ctrl+x")
	case "ctrl+k":
		if !e.edit(false) {
			break
		}
		e.selecting = false
		line := append([]rune(nil), e.lines[row]...)
		if last == "ctrl+k" && e.regLines {
			e.reg = append(e.reg, line) // ctrl+k in a row cuts a block
			e.regGen++
		} else {
			e.yank(line, true)
		}
		e.deleteLine(row)
		e.changed()
		return Result{Clipboard: e.Register()}
	case "ctrl+v":
		if len(e.reg) == 0 {
			e.Message = "nothing to paste"
			break
		}
		e.Paste(e.Register())
	case "ctrl+d":
		if !e.edit(false) {
			break
		}
		if from, to, ok := e.selRange(); ok {
			e.selecting = false
			e.cur = to
			var parts []string
			for _, l := range e.slice(from, to) {
				parts = append(parts, string(l))
			}
			e.insertRawNoIndent(strings.Join(parts, "\n"))
		} else {
			dup := append([]rune(nil), e.lines[row]...)
			e.lines = append(e.lines[:row+1], append([][]rune{dup}, e.lines[row+1:]...)...)
			e.cur.Row++
		}
		e.changed()
	case "alt+up", "alt+down":
		e.moveLines(k == "alt+up")
	case "enter":
		if !e.edit(false) {
			break
		}
		e.deleteSelection()
		e.newline()
		e.changed()
	case "backspace", "ctrl+h", "delete":
		_, _, sel := e.selRange()
		atEnd := row == len(e.lines)-1 && e.cur.Col >= len(e.lines[row])
		if !sel && (k == "delete" && atEnd || k != "delete" && e.cur == Pos{}) {
			break // nothing to delete: no empty undo step
		}
		if !e.edit(false) {
			break
		}
		switch {
		case e.deleteSelection():
		case k == "delete":
			l := e.lines[row]
			if e.cur.Col < len(l) {
				e.lines[row] = append(l[:e.cur.Col:e.cur.Col], l[e.cur.Col+1:]...)
			} else if row+1 < len(e.lines) {
				e.lines[row] = append(l, e.lines[row+1]...)
				e.lines = append(e.lines[:row+1], e.lines[row+2:]...)
			}
		default:
			e.backspace()
		}
		e.changed()
	case "alt+backspace":
		if _, _, sel := e.selRange(); !sel && e.cur == (Pos{}) || !e.edit(false) {
			break
		}
		if !e.deleteSelection() {
			from := e.microWordLeft(e.cur)
			e.deleteRange(from, e.cur, false)
			e.cur = from
		}
		e.changed()
	case "tab", "shift+tab":
		from, to, sel := e.selRange()
		if !sel && k == "shift+tab" && leadingBlanks(e.lines[row]) == 0 || !e.edit(false) {
			break
		}
		if sel {
			if to.Col == 0 {
				to.Row-- // the line the selection ends before is not in it
			}
			for r := from.Row; r <= to.Row; r++ {
				e.shift(r, k == "tab")
			}
			e.anchor, e.cur = Pos{from.Row, 0}, Pos{to.Row, len(e.lines[to.Row])}
		} else if k == "tab" {
			e.insertRawNoIndent(e.tabText())
		} else {
			n := len(e.lines[row])
			e.shift(row, false)
			e.cur.Col = max(e.cur.Col-(n-len(e.lines[row])), 0)
		}
		e.changed()
	case "ctrl+@", "ctrl+ ", "ctrl+space":
		return Result{} // the host opens the completion
	default:
		if k == "space" {
			k = " "
		}
		if len([]rune(k)) != 1 || !e.edit(join) {
			break
		}
		e.deleteSelection()
		e.insertRawNoIndent(k)
		e.typing = true
		e.changed()
	}
	return Result{}
}

// edit starts a change: the text must not be read-only. Unless join is set
// (typing in a row), the change is a new undo step.
func (e *Editor) edit(join bool) bool {
	if e.ReadOnly {
		e.Message = microReadOnly
		return false
	}
	if !join {
		e.pushUndo()
	}
	return true
}

// selRange returns the selection, from included to to excluded. An empty
// one ends: later edits must not take its anchor for a selection.
func (e *Editor) selRange() (from, to Pos, ok bool) {
	if e.anchor == e.cur {
		e.selecting = false
	}
	if !e.selecting {
		return Pos{}, Pos{}, false
	}
	from, to = e.anchor, e.cur
	if to.before(from) {
		from, to = to, from
	}
	return from, to, true
}

// deleteSelection deletes the selected text; false when there is none.
func (e *Editor) deleteSelection() bool {
	from, to, ok := e.selRange()
	e.selecting = false
	if !ok {
		return false
	}
	e.deleteRange(from, to, false)
	e.cur = from
	return true
}

func (e *Editor) deleteLine(row int) {
	e.selecting = false
	e.lines = append(e.lines[:row], e.lines[row+1:]...)
	if len(e.lines) == 0 {
		e.lines = [][]rune{{}}
	}
	e.cur = Pos{min(row, len(e.lines)-1), 0}
}

// microCopy copies, or cuts, the selection, or the cursor's line without
// one. The host puts the text on the system clipboard too.
func (e *Editor) microCopy(cut bool) Result {
	from, to, sel := e.selRange()
	if cut && !e.edit(false) {
		return Result{}
	}
	if sel {
		e.reg, e.regLines = e.slice(from, to), false
		e.regGen++
	} else {
		e.yank(e.lines[e.cur.Row], true)
	}
	if cut {
		if sel {
			e.deleteSelection()
		} else {
			e.deleteLine(e.cur.Row)
		}
		e.changed()
	}
	return Result{Clipboard: e.Register()}
}

// microMove moves the cursor; with sel it extends the selection, without
// it ends the selection.
func (e *Editor) microMove(m string, sel bool) {
	from, to, had := e.selRange()
	switch {
	case sel && !e.selecting:
		e.anchor, e.selecting = e.cur, true
	case !sel:
		e.selecting = false
		if had && (m == "left" || m == "right") {
			// left and right first go to the start or end of the selection
			e.cur = from
			if m == "right" {
				e.cur = to
			}
			e.want = e.cur.Col
			return
		}
	}
	l := e.lines[e.cur.Row]
	switch m {
	case "left":
		if e.cur.Col > 0 {
			e.cur.Col--
		} else if e.cur.Row > 0 {
			e.cur.Row--
			e.cur.Col = len(e.lines[e.cur.Row])
		}
	case "right":
		if e.cur.Col < len(l) {
			e.cur.Col++
		} else if e.cur.Row+1 < len(e.lines) {
			e.cur = Pos{e.cur.Row + 1, 0}
		}
	case "up", "down", "pageUp", "pageDown":
		n := map[string]int{"up": -1, "down": 1, "pageUp": -max(e.Height-1, 1), "pageDown": max(e.Height-1, 1)}[m]
		e.cur.Row = max(min(e.cur.Row+n, len(e.lines)-1), 0)
		e.cur.Col = min(e.want, len(e.lines[e.cur.Row]))
		return // keep the wanted column
	case "wordLeft":
		e.cur = e.microWordLeft(e.cur)
	case "wordRight":
		e.cur = e.microWordRight(e.cur)
	case "home":
		// the first non-blank, then the start of the line
		if n := leadingBlanks(l); e.cur.Col != n {
			e.cur.Col = n
		} else {
			e.cur.Col = 0
		}
	case "end":
		e.cur.Col = len(l)
	case "top":
		e.cur = Pos{}
	case "bottom":
		last := len(e.lines) - 1
		e.cur = Pos{last, len(e.lines[last])}
	}
	e.want = e.cur.Col
}

// microWordRight goes past the blanks, then to the end of the word.
func (e *Editor) microWordRight(p Pos) Pos {
	l := e.lines[p.Row]
	if p.Col >= len(l) {
		if p.Row+1 < len(e.lines) {
			return Pos{p.Row + 1, 0}
		}
		return p
	}
	c := p.Col
	for c < len(l) && runeClass(l[c], false) == 0 {
		c++
	}
	if c < len(l) {
		cl := runeClass(l[c], false)
		for c < len(l) && runeClass(l[c], false) == cl {
			c++
		}
	}
	return Pos{p.Row, c}
}

// microWordLeft goes back past the blanks, then to the start of the word.
func (e *Editor) microWordLeft(p Pos) Pos {
	if p.Col == 0 {
		if p.Row > 0 {
			return Pos{p.Row - 1, len(e.lines[p.Row-1])}
		}
		return p
	}
	l := e.lines[p.Row]
	c := min(p.Col, len(l))
	for c > 0 && runeClass(l[c-1], false) == 0 {
		c--
	}
	if c > 0 {
		cl := runeClass(l[c-1], false)
		for c > 0 && runeClass(l[c-1], false) == cl {
			c--
		}
	}
	return Pos{p.Row, c}
}

// moveLines moves the selected lines, or the cursor's line, up or down.
func (e *Editor) moveLines(up bool) {
	first, last := e.cur.Row, e.cur.Row
	from, to, sel := e.selRange()
	if sel {
		first, last = from.Row, to.Row
		if to.Col == 0 && to.Row > from.Row {
			last--
		}
	}
	if up && first == 0 || !up && last == len(e.lines)-1 {
		return
	}
	if !e.edit(false) {
		return
	}
	d := 1
	if up {
		d = -1
		moved := e.lines[first-1]
		copy(e.lines[first-1:last], e.lines[first:last+1])
		e.lines[last] = moved
	} else {
		moved := e.lines[last+1]
		copy(e.lines[first+1:last+2], e.lines[first:last+1])
		e.lines[first] = moved
	}
	if sel {
		// the selection covers the moved lines (it may have ended at the
		// start of the line after them, which can be the last one)
		e.anchor, e.cur = Pos{first + d, 0}, Pos{last + d, len(e.lines[last+d])}
	} else {
		e.cur.Row += d
	}
	e.changed()
}
