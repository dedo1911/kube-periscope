package metrics

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func historyScrape(t *testing.T, at time.Time, s string) *Scrape {
	t.Helper()
	fs, err := ParseMetrics(strings.NewReader("# TYPE c counter\n# TYPE g gauge\n# TYPE h summary\n" + s))
	if err != nil {
		t.Fatal(err)
	}
	return NewScrape(at, fs)
}

// same compares points with NaN where want has it.
func same(pts []Point, want ...float64) bool {
	if len(pts) != len(want) {
		return false
	}
	for i := range want {
		if pts[i].V != want[i] && !(math.IsNaN(pts[i].V) && math.IsNaN(want[i])) {
			return false
		}
	}
	return true
}

func TestHistory(t *testing.T) {
	h, at, nan := NewHistory(), time.Unix(1000, 0), math.NaN()
	h.Gap(at) // before anything was read: nothing to interrupt
	for i, s := range []string{
		"c 10\ng 5\nh_sum 1\nh_count 1\n",
		"c 30\ng -2\nh_sum 7\nh_count 4\n",
		"", // could not be read
		"c 70\ng 3\nh_sum 7\nh_count 4\nc{new=\"1\"} 1\n",
		"c 5\ng 4\nh_sum 9\nh_count 5\nc{new=\"1\"} 11\n", // it started again
	} {
		when := at.Add(time.Duration(i) * 10 * time.Second)
		if s == "" {
			h.Gap(when)
			continue
		}
		h.Add(historyScrape(t, when, s))
	}
	for name, ok := range map[string]bool{
		"gauge":   same(h.Values("g"), 5, -2, nan, 3, 4),
		"counter": same(h.Rates("c"), nan, 2, nan, 2, nan),
		"new":     same(h.Rates(`c{new="1"}`), nan, nan, nan, nan, 1),
		"count":   same(h.Rates("h"), nan, 0.3, nan, 0, 0.1),
		"mean":    same(h.Means("h"), nan, 2, nan, nan, 2),
		"unknown": h.Values("x") == nil,
	} {
		if !ok {
			t.Errorf("%s: c %v new %v h %v %v", name, h.Rates("c"), h.Rates(`c{new="1"}`), h.Rates("h"), h.Means("h"))
		}
	}
	if from, to := h.Span(); !from.Equal(at) || to.Sub(from) != 40*time.Second || h.Len() != 5 {
		t.Errorf("span %v %v", from, to)
	}
}

func TestHistoryIsLimited(t *testing.T) {
	h, at := NewHistory(), time.Unix(1000, 0)
	h.budget = 2 * 100 // two series
	const n = 5000
	for i := range n {
		s := fmt.Sprintf("c %d\ng 1\n", i*10)
		if i < 5 {
			s += "g{gone=\"1\"} 1\n"
		}
		h.Add(historyScrape(t, at.Add(time.Duration(i)*10*time.Second), s))
	}
	if h.Len() > 100 || h.Len() < 40 || len(h.tracks) != 2 {
		t.Fatalf("%d samples of %d series", h.Len(), len(h.tracks))
	}
	from, to := h.Span()
	if !from.Equal(at) || !to.Equal(at.Add((n-1)*10*time.Second)) {
		t.Errorf("it goes from %v to %v", from, to)
	}
	for i, p := range h.Rates("c") { // thinning does not change the rate of a counter
		if i > 0 && p.V != 1 {
			t.Fatalf("rate %d = %v", i, p.V)
		}
	}
	if len(h.Values("g")) != h.Len() {
		t.Error("samples and times do not match")
	}
}
