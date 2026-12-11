package ui

import (
	"math"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"k8s.io/apimachinery/pkg/util/duration"
)

// fit truncates or pads s (which may contain ANSI codes) to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := ansi.StringWidth(s)
	if sw > w {
		return ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", w-sw)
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
