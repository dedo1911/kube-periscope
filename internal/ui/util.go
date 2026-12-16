package ui

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"k8s.io/apimachinery/pkg/util/duration"
)

// fit truncates or pads s (which may contain ANSI codes) to exactly w cells.
// Control characters are cleaned first: a carriage return or a cursor
// movement would draw outside the panel.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = cleanLine(s)
	sw := ansi.StringWidth(s)
	if sw > w {
		return ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", w-sw)
}

var (
	csiRe   = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	oscRe   = regexp.MustCompile(`\x1b[\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\)?`)
	otherRe = regexp.MustCompile(`\x1b[ -/]*[0-~]?`) // ESC 7, ESC ( B, ...
)

// cleanLine makes a line of program output safe to draw in a cell grid, as
// a terminal would show it: after carriage returns (progress bars) only the
// last rewrite is kept, tabs become spaces, colors (SGR) are kept, and other
// escape sequences (cursor movement, titles, ...) and control characters
// are dropped. Line feeds become spaces.
func cleanLine(s string) string {
	if !needsCleaning(s) {
		return s
	}
	if strings.Contains(s, "\r") {
		parts := strings.Split(s, "\r")
		s = parts[len(parts)-1]
		for i := len(parts) - 1; i >= 0; i-- {
			if strings.TrimSpace(ansi.Strip(parts[i])) != "" {
				s = parts[i]
				break
			}
		}
	}
	if strings.Contains(s, "\x1b") {
		s = csiRe.ReplaceAllStringFunc(s, func(seq string) string {
			if strings.HasSuffix(seq, "m") {
				return seq // colors
			}
			return ""
		})
		s = oscRe.ReplaceAllString(s, "")
		// any lone ESC left (or ESC + one char) goes, but not the SGR kept
		s = keepSGR(s)
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("    ")
		case r == '\n':
			b.WriteByte(' ')
		case r == 0x1b:
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0:
			// other controls: backspace, bell, ...
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// keepSGR drops escape characters that do not start a color sequence.
func keepSGR(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			i++
			continue
		}
		if loc := csiRe.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
			b.WriteString(s[i : i+loc[1]])
			i += loc[1]
			continue
		}
		loc := otherRe.FindStringIndex(s[i:])
		i += max(loc[1], 1)
	}
	return b.String()
}

// needsCleaning is a fast check for control characters other than the
// ESC of color codes.
func needsCleaning(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f || c == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] < 0xa0 {
			if c == 0x1b && sgrOnlyAt(s, i) {
				continue
			}
			return true
		}
	}
	return false
}

// sgrOnlyAt reports whether the ESC at i starts a color (SGR) sequence.
func sgrOnlyAt(s string, i int) bool {
	if i+1 >= len(s) || s[i+1] != '[' {
		return false
	}
	for j := i + 2; j < len(s); j++ {
		c := s[j]
		switch {
		case c >= '0' && c <= '9' || c == ';' || c == ':':
		case c == 'm':
			return true
		default:
			return false
		}
	}
	return false
}

// box draws content inside a rounded border of exactly w x h cells.
func box(content []string, w, h int, title string, focused bool) []string {
	bc := lipgloss.NewStyle().Foreground(colBorder)
	tc := styleDim
	if focused {
		bc = lipgloss.NewStyle().Foreground(colAccent)
		tc = styleTitle
	}
	inner := max(w-2, 0)
	out := make([]string, 0, h)
	top := bc.Render("╭─")
	used := 1
	if title != "" {
		t := ansi.Truncate(" "+title+" ", max(inner-2, 0), "…")
		top += tc.Render(t)
		used += ansi.StringWidth(t)
	}
	top += bc.Render(strings.Repeat("─", max(inner-used, 0)) + "╮")
	out = append(out, top)
	for i := 0; i < h-2; i++ {
		line := ""
		if i < len(content) {
			line = content[i]
		}
		out = append(out, bc.Render("│")+fit(line, inner)+bc.Render("│"))
	}
	out = append(out, bc.Render("╰"+strings.Repeat("─", inner)+"╯"))
	return out
}

// overlayAt draws the lines of top over base starting at column x, row y.
func overlayAt(base []string, top []string, x, y int) []string {
	out := append([]string(nil), base...)
	for i, l := range top {
		r := y + i
		if r < 0 || r >= len(out) {
			continue
		}
		bl := out[r]
		w := ansi.StringWidth(l)
		left := fit(ansi.Truncate(bl, x, ""), x)
		right := ansi.TruncateLeft(bl, x+w, "")
		out[r] = left + ansi.ResetStyle + l + ansi.ResetStyle + right
	}
	return out
}

// age renders the time since t like kubectl ("5m", "3d").
func age(t time.Time) string {
	if t.IsZero() {
		return "<unknown>"
	}
	return duration.HumanDuration(time.Since(t))
}

// naturalLess compares strings so that numbers inside them sort by value
// ("pod-2" < "pod-10") and case is ignored.
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		ra, rb := rune(a[0]), rune(b[0])
		if unicode.IsDigit(ra) && unicode.IsDigit(rb) {
			na, ia := leadingNumber(a)
			nb, ib := leadingNumber(b)
			if na != nb {
				return na < nb
			}
			a, b = a[ia:], b[ib:]
			continue
		}
		la, lb := unicode.ToLower(ra), unicode.ToLower(rb)
		if la != lb {
			return la < lb
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func leadingNumber(s string) (float64, int) {
	i := 0
	var n float64
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n = n*10 + float64(s[i]-'0')
		i++
	}
	return n, i
}

// button is a clickable label in a toolbar.
type button struct {
	label string
	on    bool
	act   func(m *Model) tea.Cmd
}

// renderButtons draws buttons separated by spaces, starting at column x0,
// and returns the line and each button's [start, end) columns.
func renderButtons(bs []button, x0 int) (string, [][2]int) {
	var b strings.Builder
	spans := make([][2]int, len(bs))
	x := x0
	for i, bt := range bs {
		if i > 0 {
			b.WriteString(" ")
			x++
		}
		st := styleButton
		if bt.on {
			st = styleButtonOn
		}
		s := st.Render(" " + bt.label + " ")
		w := ansi.StringWidth(s)
		spans[i] = [2]int{x, x + w}
		b.WriteString(s)
		x += w
	}
	return b.String(), spans
}

// fitButtons drops the last buttons, which also have keys, when they do not
// fit in w cells.
func fitButtons(bs []button, w int) []button {
	for n, x := range bs {
		if w -= ansi.StringWidth(x.label) + 3; w < 0 {
			return bs[:n]
		}
	}
	return bs
}

func hit(spans [][2]int, x int) int {
	for i, s := range spans {
		if x >= s[0] && x < s[1] {
			return i
		}
	}
	return -1
}

// keyHint formats "key label" for the status bar.
func keyHint(k, label string) string {
	return styleBarKy.Render(k) + styleBar.Render(" "+label)
}

// durationColumn tells whether a column holds kubectl-style durations.
func durationColumn(name string) bool {
	n := strings.ToLower(name)
	return n == "age" || strings.Contains(n, "seen") || n == "duration" || strings.HasSuffix(n, " age")
}

// parseHumanDuration converts "4m37s", "3d", "2y45d" or "10h" to seconds,
// for sorting. Unknown values sort last.
func parseHumanDuration(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || s == "<unknown>" || s == "<invalid>" {
		return 1e18
	}
	units := map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'y': 365 * 86400}
	var total, n float64
	digits := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			n = n*10 + float64(c-'0')
			digits = true
		case units[c] > 0 && digits:
			total += n * units[c]
			n, digits = 0, false
		default:
			return 1e18
		}
	}
	return total + n
}

// quantityValue turns a displayed quantity into a number for sorting:
// "250m" → 0.25, "1.5Gi" → bytes, "12Ki/s", "42% ███" → 42, "3/110" → 3.
func quantityValue(s string) float64 {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, "/s")
	n, i := leadingNumber(s)
	if i < len(s) && s[i] == '.' {
		frac, j := leadingNumber(s[i+1:])
		if j > 0 {
			n += frac / math.Pow(10, float64(j))
			i += 1 + j
		}
	}
	if i == 0 {
		return -1 // "-", "<none>": below every value
	}
	switch rest := s[i:]; {
	case strings.HasPrefix(rest, "Ki"):
		n *= 1 << 10
	case strings.HasPrefix(rest, "Mi"):
		n *= 1 << 20
	case strings.HasPrefix(rest, "Gi"):
		n *= 1 << 30
	case strings.HasPrefix(rest, "Ti"):
		n *= 1 << 40
	case strings.HasPrefix(rest, "m"):
		n /= 1000
	}
	return n
}
