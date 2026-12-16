package ui

import (
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// viewer is a scrollable, searchable, optionally wrapped view of lines,
// shared by the YAML, describe and logs tabs.
type viewer struct {
	offset int
	xoff   int
	wrap   bool
	follow bool // keep the last line in view (logs)
	indent int  // wrapped continuation lines start this many cells in

	search    textinput.Model
	searching bool
	query     string

	// wrapped lines cache
	wrapped []string
	starts  []int // index in wrapped of the first row of each source line
	cacheW  int
	cacheN  int
	cacheG  int
	cacheI  int

	lastH int
}

func newViewer() viewer {
	ti := textinput.New()
	ti.Prompt = "search: "
	ti.PromptStyle = styleAccent
	return viewer{search: ti}
}

// invalidateFrom forgets the wrapped rows of the source lines from i on: a
// line was inserted there.
func (v *viewer) invalidateFrom(i int) {
	if i < v.cacheN {
		v.wrapped, v.starts, v.cacheN = v.wrapped[:v.starts[i]], v.starts[:i], i
	}
}

// display returns the lines as shown at width w. gen must change whenever
// src is replaced or trimmed (not merely appended to).
func (v *viewer) display(src []string, w, gen int) []string {
	if !v.wrap {
		return src
	}
	if v.cacheW != w || v.cacheG != gen || v.cacheN > len(src) || v.cacheI != v.indent {
		v.wrapped, v.starts, v.cacheN = v.wrapped[:0], v.starts[:0], 0
		v.cacheW, v.cacheG, v.cacheI = w, gen, v.indent
	}
	ind := v.indent
	if ind > w/2 {
		ind = 0
	}
	for _, l := range src[v.cacheN:] {
		v.starts = append(v.starts, len(v.wrapped))
		if ansi.StringWidth(l) <= w {
			v.wrapped = append(v.wrapped, l)
			continue
		}
		if ind == 0 {
			v.wrapped = append(v.wrapped, strings.Split(ansi.Hardwrap(l, w, true), "\n")...)
			continue
		}
		// first segment full width, the rest indented under the text
		v.wrapped = append(v.wrapped, ansi.Truncate(l, w, ""))
		rest := ansi.TruncateLeft(l, w, "")
		pad := strings.Repeat(" ", ind)
		for _, seg := range strings.Split(ansi.Hardwrap(rest, w-ind, true), "\n") {
			v.wrapped = append(v.wrapped, pad+seg)
		}
	}
	v.cacheN = len(src)
	return v.wrapped
}

// render draws h lines of width w. color, if set, styles a plain line.
func (v *viewer) render(src []string, w, h, gen int, color func(string) string) []string {
	lines := v.display(src, w, gen)
	v.lastH = h
	total := len(lines)
	if v.follow {
		v.offset = max(total-h, 0)
	}
	v.offset = min(max(v.offset, 0), max(total-h, 0))
	q := strings.ToLower(v.query)
	out := make([]string, 0, h)
	for i := v.offset; i < total && i < v.offset+h; i++ {
		l := lines[i]
		switch {
		case q != "" && strings.Contains(strings.ToLower(ansi.Strip(l)), q):
			l = highlight(ansi.Strip(l), v.query)
		case color != nil && !strings.Contains(l, "\x1b"):
			l = color(l)
		}
		if !v.wrap && v.xoff > 0 {
			l = ansi.TruncateLeft(l, v.xoff, "")
		}
		out = append(out, fit(l, w))
	}
	return out
}

// highlight marks every case-insensitive occurrence of q in s.
func highlight(s, q string) string {
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(q))
	if err != nil {
		return s
	}
	return re.ReplaceAllStringFunc(s, func(m string) string { return styleMatch.Render(m) })
}

// key handles navigation; total is the number of displayed lines.
func (v *viewer) key(k tea.KeyMsg, src []string, w, gen int) (bool, tea.Cmd) {
	if v.searching {
		switch k.String() {
		case "esc":
			v.searching = false
			v.search.Blur()
			v.query = ""
			v.search.SetValue("")
		case "enter":
			v.searching = false
			v.search.Blur()
			v.query = v.search.Value()
			v.findNext(src, w, gen, 1, true)
		default:
			var cmd tea.Cmd
			v.search, cmd = v.search.Update(k)
			return true, cmd
		}
		return true, nil
	}
	h := max(v.lastH, 1)
	total := len(v.display(src, w, gen))
	switch k.String() {
	case "up", "k":
		v.scroll(-1)
	case "down", "j":
		v.scroll(1)
	case "pgup", "ctrl+b", "ctrl+u":
		v.scroll(-(h - 1))
	case "pgdown", "ctrl+f", " ":
		v.scroll(h - 1)
	case "home", "g":
		v.follow = false
		v.offset = 0
	case "end", "G":
		v.offset = max(total-h, 0)
	case "left", "h":
		v.xoff = max(v.xoff-8, 0)
	case "right", "l":
		if !v.wrap {
			v.xoff += 8
		}
	case "w":
		v.wrap = !v.wrap
		v.xoff = 0
	case "/":
		v.searching = true
		v.search.SetValue(v.query)
		return true, v.search.Focus()
	case "n":
		if v.query == "" {
			return false, nil
		}
		v.findNext(src, w, gen, 1, false)
	case "N":
		if v.query == "" {
			return false, nil
		}
		v.findNext(src, w, gen, -1, false)
	case "esc":
		if v.query != "" {
			v.query = ""
			return true, nil
		}
		return false, nil
	default:
		return false, nil
	}
	return true, nil
}

func (v *viewer) scroll(d int) {
	if d < 0 {
		v.follow = false
	}
	v.offset = max(v.offset+d, 0)
}

// findNext moves to the next (dir=1) or previous match of the query.
func (v *viewer) findNext(src []string, w, gen, dir int, inclusive bool) {
	lines := v.display(src, w, gen)
	q := strings.ToLower(v.query)
	if q == "" || len(lines) == 0 {
		return
	}
	start := v.offset
	if !inclusive {
		start += dir
	}
	for i := 0; i < len(lines); i++ {
		idx := ((start+i*dir)%len(lines) + len(lines)) % len(lines)
		if strings.Contains(strings.ToLower(ansi.Strip(lines[idx])), q) {
			v.follow = false
			v.offset = idx
			return
		}
	}
}

func (v *viewer) mouse(e tea.MouseMsg) {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		v.scroll(-3)
	case tea.MouseButtonWheelDown:
		v.scroll(3)
	case tea.MouseButtonWheelLeft:
		v.xoff = max(v.xoff-4, 0)
	case tea.MouseButtonWheelRight:
		if !v.wrap {
			v.xoff += 4
		}
	}
}

var keyRe = regexp.MustCompile(`^(\s*(?:- )?)([^\s:#"'][^:]*?|"[^"]*"):(\s|$)`)

// colorKeys colors "key:" prefixes (YAML and kubectl describe output).
func colorKeys(l string) string {
	if strings.HasPrefix(strings.TrimSpace(l), "#") {
		return styleDim.Render(l)
	}
	m := keyRe.FindStringSubmatchIndex(l)
	if m == nil {
		return l
	}
	return l[:m[4]] + styleYKey.Render(l[m[4]:m[5]]) + l[m[5]:]
}
