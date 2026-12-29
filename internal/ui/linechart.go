package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// chartLine is a series of a line chart. NaN points interrupt the line.
type chartLine struct {
	label string
	color lipgloss.Color
	pts   []metrics.Point
}

var lineColors = []lipgloss.Color{"39", "214", "78", "141", "204", "45", "220", "250"}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// pointStats sums up the points; ok is false when there are none.
func pointStats(pts []metrics.Point) (last, lo, hi, avg float64, ok bool) {
	lo, hi = math.Inf(1), math.Inf(-1)
	n := 0
	for _, p := range pts {
		if finite(p.V) {
			last, lo, hi, avg = p.V, min(lo, p.V), max(hi, p.V), avg+p.V
			n++
		}
	}
	return last, lo, hi, avg / float64(max(n, 1)), n > 0
}

// renderLines draws lines over [from, to] in w x h cells: a title, a legend
// row for each line, the plot and the time axis. With zero the scale starts
// from 0, else it fits the values.
func renderLines(title string, lines []chartLine, from, to time.Time, w, h int, zero bool, format func(float64) string) []string {
	out := []string{fit(styleBold.Render(title), w)}
	lo, hi := math.Inf(1), math.Inf(-1)
	labelW := 0
	for _, l := range lines {
		labelW = max(labelW, min(ansi.StringWidth(l.label), max(w-60, 20)))
	}
	for _, l := range lines {
		now, a, b, avg, ok := pointStats(l.pts)
		text := lipgloss.NewStyle().Foreground(l.color).Render("━━ ")
		if l.label != "" {
			text += fit(l.label, labelW) + "  "
		}
		if ok {
			lo, hi = min(lo, a), max(hi, b)
			for _, x := range []struct {
				name string
				v    float64
			}{{"now", now}, {"min", a}, {"max", b}, {"avg", avg}} {
				text += styleDim.Render(x.name+" ") + fmt.Sprintf("%-10s ", format(x.v))
			}
		} else {
			text += styleDim.Render("no values yet")
		}
		out = append(out, fit(text, w))
	}
	if lo > hi {
		lo, hi = 0, 1
	}
	if zero {
		lo, hi = min(lo, 0), niceCeil(hi)
	}
	if lo == hi { // flat: in the middle
		d := max(math.Abs(lo), 1)
		lo, hi = lo-d, hi+d
	}

	const axisW = 12
	rows, cols := max(h-len(out)-1, 1), max(w-axisW, 4)
	dotsW, dotsH := cols*2, rows*4
	cells := make([]rune, rows*cols)
	colors := make([]lipgloss.Color, rows*cols)
	span := to.Sub(from).Seconds()
	for _, l := range lines {
		px, py := -1, 0
		for _, p := range l.pts {
			if !finite(p.V) {
				px = -1
				continue
			}
			x := 0
			if span > 0 {
				x = int(p.T.Sub(from).Seconds() / span * float64(dotsW-1))
			}
			y := int(math.Round((p.V - lo) / (hi - lo) * float64(dotsH-1)))
			if x < 0 || x >= dotsW {
				continue
			}
			if px < 0 {
				px, py = x, y
			}
			steps := max(x-px, max(y-py, py-y), 1)
			for s := 0; s <= steps; s++ {
				dx, dy := px+(x-px)*s/steps, dotsH-1-(py+(y-py)*s/steps)
				if dy < 0 || dy >= dotsH {
					continue
				}
				i := dy/4*cols + dx/2
				cells[i] |= brailleBits[dy%4][dx%2]
				colors[i] = l.color
			}
			px, py = x, y
		}
	}
	mark := func(v float64) string { return format(v) }
	if rows > 1 && mark(lo) == mark(hi) { // too close for the short form
		mark = func(v float64) string { return numberText(v) }
	}
	for r := range rows {
		label := ""
		switch {
		case r == 0:
			label = mark(hi)
		case r == rows-1:
			label = mark(lo)
		case r == rows/2 && rows > 4:
			label = mark(hi - (hi-lo)*(float64(r)+0.5)/float64(rows))
		}
		var b strings.Builder
		for c := 0; c < cols; {
			// cells of the same color together
			e := c
			var run strings.Builder
			for ; e < cols && colors[r*cols+e] == colors[r*cols+c]; e++ {
				if x := cells[r*cols+e]; x != 0 {
					run.WriteRune(0x2800 + x)
				} else {
					run.WriteByte(' ')
				}
			}
			b.WriteString(lipgloss.NewStyle().Foreground(colors[r*cols+c]).Render(run.String()))
			c = e
		}
		out = append(out, styleDim.Render(fmt.Sprintf("%*s┤", axisW-1, trunc(label, axisW-1)))+b.String())
	}
	layout := "15:04:05"
	if to.Sub(from) > 20*time.Hour {
		layout = "Jan 2 15:04"
	}
	left, right := from.Local().Format(layout), to.Local().Format(layout)
	out = append(out, styleDim.Render(fit(strings.Repeat(" ", axisW)+left+strings.Repeat(" ", max(cols-len(left)-len(right), 1))+right, w)))
	return out[:min(len(out), h)]
}

var sparkRunes = []rune("▁▂▃▄▅▆▇█")

// sparkline draws the points in at most w cells, each the average of its
// part. With zero the scale starts from 0, else it fits the values.
func sparkline(pts []metrics.Point, w int, zero bool) string {
	n := min(w, len(pts))
	vals := make([]float64, n)
	lo, hi := math.Inf(1), math.Inf(-1)
	for i := range vals {
		_, _, _, avg, ok := pointStats(pts[i*len(pts)/n : (i+1)*len(pts)/n])
		if !ok {
			vals[i] = math.NaN()
			continue
		}
		vals[i], lo, hi = avg, min(lo, avg), max(hi, avg)
	}
	if lo > hi {
		return ""
	}
	if zero {
		lo = min(lo, 0)
	}
	var b strings.Builder
	for _, v := range vals {
		switch {
		case math.IsNaN(v):
			b.WriteByte(' ')
		case hi == lo:
			b.WriteRune(sparkRunes[0])
		default:
			b.WriteRune(sparkRunes[int(math.Round((v-lo)/(hi-lo)*float64(len(sparkRunes)-1)))])
		}
	}
	return b.String()
}
