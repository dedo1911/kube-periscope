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

// Braille dots: a cell is 2 columns x 4 rows of dots.
var brailleBits = [4][2]rune{{0x01, 0x08}, {0x02, 0x10}, {0x04, 0x20}, {0x40, 0x80}}

// renderChart draws an area chart of pts over [from, to] in w x h cells:
// a title line, h-2 plot rows with a y axis, and a time axis.
func renderChart(m metrics.Metric, pts []metrics.Point, from, to time.Time, w, h int, color lipgloss.Color, available bool) []string {
	out := make([]string, 0, h)
	title := styleBold.Render(m.String())
	if !available {
		out = append(out, fit(title, w))
		msg := "not available from this source"
		if m == metrics.DiskRead || m == metrics.DiskWrite {
			msg = "needs Prometheus (cAdvisor / node-exporter)"
		}
		out = append(out, fit(styleDim.Render(" "+msg), w))
		for len(out) < h {
			out = append(out, strings.Repeat(" ", w))
		}
		return out
	}
	var maxV, last float64
	for _, p := range pts {
		maxV = math.Max(maxV, p.V)
	}
	if len(pts) > 0 {
		last = pts[len(pts)-1].V
	}
	head := title + styleDim.Render("  now ") + lipgloss.NewStyle().Foreground(color).Bold(true).Render(m.Format(last)) +
		styleDim.Render("  max "+m.Format(maxV))
	out = append(out, fit(head, w))

	const axisW = 9
	plotRows := max(h-2, 1)
	plotCols := max(w-axisW, 4)
	top := niceCeil(maxV)
	if top == 0 {
		top = 1
	}
	// dot grid: plotCols*2 x plotRows*4, filled from the bottom
	dotsW, dotsH := plotCols*2, plotRows*4
	heights := make([]int, dotsW) // -1: no data
	for i := range heights {
		heights[i] = -1
	}
	span := to.Sub(from).Seconds()
	if span > 0 {
		for i, p := range pts {
			x := int(p.T.Sub(from).Seconds() / span * float64(dotsW-1))
			if x < 0 || x >= dotsW {
				continue
			}
			y := int(math.Round(p.V / top * float64(dotsH)))
			heights[x] = max(heights[x], y)
			// fill the gap up to the next sample so the area is continuous
			if i+1 < len(pts) {
				nx := int(pts[i+1].T.Sub(from).Seconds() / span * float64(dotsW-1))
				ny := int(math.Round(pts[i+1].V / top * float64(dotsH)))
				for xx := x + 1; xx < nx && xx < dotsW; xx++ {
					frac := float64(xx-x) / float64(nx-x)
					heights[xx] = max(heights[xx], int(math.Round(float64(y)+frac*float64(ny-y))))
				}
			}
		}
	}
	st := lipgloss.NewStyle().Foreground(color)
	for r := 0; r < plotRows; r++ {
		label := ""
		switch r {
		case 0:
			label = m.Format(top)
		case plotRows / 2:
			if plotRows > 2 {
				label = m.Format(top / 2)
			}
		case plotRows - 1:
			label = "0"
		}
		var row strings.Builder
		for c := 0; c < plotCols; c++ {
			var cell rune
			for dx := 0; dx < 2; dx++ {
				hgt := heights[c*2+dx]
				if hgt < 0 {
					continue
				}
				for dy := 0; dy < 4; dy++ {
					// dot row counted from the bottom of the plot
					fromBottom := (plotRows-1-r)*4 + (3 - dy)
					if fromBottom < hgt || (hgt == 0 && fromBottom == 0 && dx == 0) {
						cell |= brailleBits[dy][dx]
					}
				}
			}
			if cell == 0 {
				row.WriteRune(' ')
			} else {
				row.WriteRune(0x2800 + cell)
			}
		}
		out = append(out, styleDim.Render(fmt.Sprintf("%8s", label)+"┤")+st.Render(row.String()))
	}
	// time axis
	left := from.Local().Format("15:04")
	if to.Sub(from) > 20*time.Hour {
		left = from.Local().Format("Jan 2 15:04")
	}
	right := "now"
	gap := plotCols - ansi.StringWidth(left) - len(right)
	axis := strings.Repeat(" ", axisW) + left + strings.Repeat(" ", max(gap, 1)) + right
	out = append(out, styleDim.Render(fit(axis, w)))
	return out
}

// niceCeil rounds v up to 1, 2 or 5 times a power of ten (or of 1024 for
// large byte quantities, so axis labels read well).
func niceCeil(v float64) float64 {
	if v <= 0 {
		return 0
	}
	base := 10.0
	if v >= 1024 {
		base = 1024
		p := math.Pow(base, math.Floor(math.Log(v)/math.Log(base)))
		for _, f := range []float64{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024} {
			if f*p >= v {
				return f * p
			}
		}
		return v
	}
	p := math.Pow(base, math.Floor(math.Log10(v)))
	for _, f := range []float64{1, 2, 5, 10} {
		if f*p >= v {
			return f * p
		}
	}
	return v
}
