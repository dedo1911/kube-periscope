package metrics

import (
	"math"
	"time"
)

// Limits of a history. With many series fewer samples are kept, but never
// less than historyMin.
const (
	historyMax    = 4000    // samples of a series: 11 hours, one every 10 seconds
	historyMin    = 30      // even of an endpoint with very many series
	historyValues = 4 << 20 // numbers in all: 32 MiB
	// historyGone is after how many scrapes without it a series is forgotten.
	historyGone = 10
)

// History keeps the scrapes of an endpoint, to show how its series change.
// When it is full the older samples are thinned out, so it always goes back
// to the first one.
type History struct {
	at     []time.Time
	tracks map[string]*track
	budget int
}

// track has the samples of a series, one for each time: NaN when it was not
// there. Histograms and summaries have the count and the sum.
type track struct {
	v, sum []float64
	gone   int
}

// NewHistory returns an empty history.
func NewHistory() *History { return &History{tracks: map[string]*track{}, budget: historyValues} }

// Len is the number of samples.
func (h *History) Len() int { return len(h.at) }

// Span is the time of the first and of the last sample.
func (h *History) Span() (from, to time.Time) {
	if len(h.at) == 0 {
		return
	}
	return h.at[0], h.at[len(h.at)-1]
}

func nans(n int) []float64 {
	out := make([]float64, n, n+8)
	for i := range out {
		out[i] = math.NaN()
	}
	return out
}

// Add records a scrape.
func (h *History) Add(s *Scrape) {
	n := len(h.at)
	h.at = append(h.at, s.At)
	for i := range s.Families {
		f := &s.Families[i]
		for j := range f.Series {
			x := &f.Series[j]
			t := h.tracks[x.id]
			if t == nil {
				t = &track{v: nans(n)}
				if f.Observed() {
					t.sum = nans(n)
				}
				h.tracks[x.id] = t
			}
			if len(t.v) > n || f.Observed() != (t.sum != nil) {
				continue // twice in the scrape, or its type changed
			}
			t.v, t.gone = append(t.v, f.Total(x)), 0
			if t.sum != nil {
				t.sum = append(t.sum, x.Sum)
			}
		}
	}
	for id, t := range h.tracks {
		if len(t.v) > n {
			continue
		}
		if t.gone++; t.gone >= historyGone {
			delete(h.tracks, id)
			continue
		}
		t.miss()
	}
	h.thin()
}

// Gap records that the endpoint could not be read.
func (h *History) Gap(at time.Time) {
	if len(h.at) == 0 {
		return
	}
	h.at = append(h.at, at)
	for _, t := range h.tracks {
		t.miss()
	}
	h.thin()
}

func (t *track) miss() {
	t.v = append(t.v, math.NaN())
	if t.sum != nil {
		t.sum = append(t.sum, math.NaN())
	}
}

// thin drops every other sample when there are too many: what was thinned
// more often is what is older.
func (h *History) thin() {
	values := 0
	for _, t := range h.tracks {
		values++
		if t.sum != nil {
			values++
		}
	}
	limit := min(max(h.budget/max(values, 1), historyMin), historyMax)
	for len(h.at) > limit {
		h.at = halve(h.at)
		for _, t := range h.tracks {
			t.v = halve(t.v)
			if t.sum != nil {
				t.sum = halve(t.sum)
			}
		}
	}
}

// halve keeps the first, the last and every other element.
func halve[T any](s []T) []T {
	out := make([]T, 0, len(s)/2+8)
	for i := range s {
		if i%2 == 0 || i == len(s)-1 {
			out = append(out, s[i])
		}
	}
	return out
}

// The points below are one for each sample, with NaN where the value is not
// known; id is that of a Series.

// Values are the values of a series: for histograms and summaries, how many
// observations there were.
func (h *History) Values(id string) []Point {
	return h.points(id, func(t *track, i, _ int) float64 { return t.v[i] })
}

// Rates are how much a series grew per second between the samples.
func (h *History) Rates(id string) []Point {
	return h.points(id, func(t *track, i, prev int) float64 {
		if prev < 0 || t.v[i] < t.v[prev] { // the first, or it started again
			return math.NaN()
		}
		return (t.v[i] - t.v[prev]) / h.at[i].Sub(h.at[prev]).Seconds()
	})
}

// Means are the average observations of a histogram or summary between the
// samples, NaN when there were none.
func (h *History) Means(id string) []Point {
	return h.points(id, func(t *track, i, prev int) float64 {
		if prev < 0 || t.sum == nil || t.v[i] <= t.v[prev] {
			return math.NaN()
		}
		return (t.sum[i] - t.sum[prev]) / (t.v[i] - t.v[prev])
	})
}

// points computes the points of a series; prev is the previous sample that
// has it, -1 for none.
func (h *History) points(id string, value func(t *track, i, prev int) float64) []Point {
	t := h.tracks[id]
	if t == nil {
		return nil
	}
	out := make([]Point, len(h.at))
	prev := -1
	for i, at := range h.at {
		out[i] = Point{T: at, V: math.NaN()}
		if math.IsNaN(t.v[i]) {
			continue
		}
		out[i].V = value(t, i, prev)
		prev = i
	}
	return out
}
