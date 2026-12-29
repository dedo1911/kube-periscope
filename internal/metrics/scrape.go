package metrics

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
)

// What an application exposes, read from its /metrics without Prometheus.

// MaxScrape is how much of an endpoint is read: big kube-state-metrics answer
// with tens of megabytes.
const MaxScrape = 64 << 20

// Types of metrics.
const (
	TypeCounter   = "counter"
	TypeGauge     = "gauge"
	TypeHistogram = "histogram"
	TypeSummary   = "summary"
	TypeUntyped   = "untyped"
)

// Label is a label of a series.
type Label struct{ Name, Value string }

// Bucket is a bucket of a histogram: how many observations were up to LE.
type Bucket struct{ LE, Count float64 }

// Quantile is a quantile that a summary exposes.
type Quantile struct{ Q, Value float64 }

// Series is one combination of labels of a metric. Histograms and summaries
// have a count and a sum instead of a value.
type Series struct {
	Labels    []Label
	Value     float64
	Count     float64
	Sum       float64
	Buckets   []Bucket
	Quantiles []Quantile

	id string
}

// ID identifies the series in its Scrape: its name and labels.
func (s *Series) ID() string { return s.id }

// Key identifies the series in its family: `{code="200",method="GET"}`.
func (s *Series) Key() string {
	if len(s.Labels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, l := range s.Labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(l.Name + "=" + strconv.Quote(l.Value))
	}
	b.WriteByte('}')
	return b.String()
}

// Label returns the value of a label, "" when it is not set.
func (s *Series) Label(name string) string {
	for _, l := range s.Labels {
		if l.Name == name {
			return l.Value
		}
	}
	return ""
}

// Mean is the average observation of a histogram or summary, NaN without any.
func (s *Series) Mean() float64 { return s.Sum / s.Count }

// Family is a metric with all its series.
type Family struct {
	Name   string
	Help   string
	Type   string
	Series []Series
}

// Cumulative reports whether the metric only grows, so that its rate is what
// matters.
func (f *Family) Cumulative() bool {
	return f.Type == TypeCounter || f.Observed()
}

// Observed reports whether the series have a count and a sum.
func (f *Family) Observed() bool { return f.Type == TypeHistogram || f.Type == TypeSummary }

// Total is what grows in a series: the value, or the number of observations.
func (f *Family) Total(s *Series) float64 {
	if f.Observed() {
		return s.Count
	}
	return s.Value
}

var typeNames = map[dto.MetricType]string{
	dto.MetricType_COUNTER: TypeCounter, dto.MetricType_GAUGE: TypeGauge, dto.MetricType_SUMMARY: TypeSummary,
	dto.MetricType_HISTOGRAM: TypeHistogram, dto.MetricType_GAUGE_HISTOGRAM: TypeHistogram,
}

// ParseMetrics reads the text format of Prometheus. With an error it returns
// what comes before it, when that is of any use.
func ParseMetrics(r io.Reader) ([]Family, error) { return parseMetrics(r, MaxScrape) }

func parseMetrics(r io.Reader, limit int64) ([]Family, error) {
	lim := &io.LimitedReader{R: r, N: limit}
	br := bufio.NewReader(lim)
	peek, _ := br.Peek(64)
	start := strings.TrimSpace(string(peek))
	if strings.HasPrefix(start, "<") {
		return nil, errors.New("the answer is a web page, not metrics")
	}
	p := expfmt.NewTextParser(model.UTF8Validation)
	mfs, err := p.TextToMetricFamilies(br)
	switch {
	case lim.N <= 0:
		err = fmt.Errorf("only the first %s were read", Bytes(float64(limit)))
	case err != nil && len(mfs) == 0 && (strings.HasPrefix(start, "{") || strings.HasPrefix(start, "[")):
		return nil, errors.New("the answer is JSON, not metrics")
	case err != nil:
		err = fmt.Errorf("not all of it could be read: %w", err)
	}
	out := make([]Family, 0, len(mfs))
	for _, mf := range mfs {
		out = append(out, family(mf))
	}
	slices.SortFunc(out, func(a, b Family) int { return strings.Compare(a.Name, b.Name) })
	return out, err
}

func family(mf *dto.MetricFamily) Family {
	f := Family{Name: mf.GetName(), Help: mf.GetHelp(), Type: typeNames[mf.GetType()], Series: make([]Series, 0, len(mf.GetMetric()))}
	if f.Type == "" {
		f.Type = TypeUntyped
	}
	for _, m := range mf.GetMetric() {
		s := Series{Labels: make([]Label, 0, len(m.GetLabel()))}
		for _, l := range m.GetLabel() {
			s.Labels = append(s.Labels, Label{l.GetName(), l.GetValue()})
		}
		slices.SortFunc(s.Labels, func(a, b Label) int { return strings.Compare(a.Name, b.Name) })
		switch f.Type {
		case TypeCounter:
			s.Value = m.GetCounter().GetValue()
		case TypeGauge:
			s.Value = m.GetGauge().GetValue()
		case TypeSummary:
			s.Count, s.Sum = float64(m.GetSummary().GetSampleCount()), m.GetSummary().GetSampleSum()
			for _, q := range m.GetSummary().GetQuantile() {
				s.Quantiles = append(s.Quantiles, Quantile{q.GetQuantile(), q.GetValue()})
			}
			slices.SortFunc(s.Quantiles, func(a, b Quantile) int { return cmpFloat(a.Q, b.Q) })
		case TypeHistogram:
			h := m.GetHistogram()
			s.Count, s.Sum = max(float64(h.GetSampleCount()), h.GetSampleCountFloat()), h.GetSampleSum()
			for _, b := range h.GetBucket() {
				s.Buckets = append(s.Buckets, Bucket{b.GetUpperBound(), max(float64(b.GetCumulativeCount()), b.GetCumulativeCountFloat())})
			}
			slices.SortFunc(s.Buckets, func(a, b Bucket) int { return cmpFloat(a.LE, b.LE) })
		default:
			s.Value = m.GetUntyped().GetValue()
		}
		f.Series = append(f.Series, s)
	}
	return f
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Quantile estimates a quantile of a histogram, as histogram_quantile does:
// linear inside the bucket it falls in, and never above the last finite one.
// It is NaN without observations.
func (s *Series) Quantile(q float64) float64 {
	n := len(s.Buckets)
	if n == 0 {
		return math.NaN()
	}
	total := max(s.Count, s.Buckets[n-1].Count)
	if total == 0 {
		return math.NaN()
	}
	rank := q * total
	i := slices.IndexFunc(s.Buckets, func(b Bucket) bool { return b.Count >= rank })
	if i < 0 || math.IsInf(s.Buckets[i].LE, 1) {
		for j := n - 1; j >= 0; j-- {
			if !math.IsInf(s.Buckets[j].LE, 1) {
				return s.Buckets[j].LE
			}
		}
		return math.NaN()
	}
	lo, below := 0.0, 0.0
	if i > 0 {
		lo, below = s.Buckets[i-1].LE, s.Buckets[i-1].Count
	} else if s.Buckets[0].LE <= 0 {
		return s.Buckets[0].LE
	}
	in := s.Buckets[i].Count - below
	if in <= 0 {
		return s.Buckets[i].LE
	}
	return lo + (s.Buckets[i].LE-lo)*(rank-below)/in
}

// Scrape is what an endpoint exposed at a time.
type Scrape struct {
	At       time.Time
	Families []Family

	totals map[string]float64 // name and labels → value, for the rates
}

// NewScrape prepares the families for comparison with another scrape.
func NewScrape(at time.Time, fs []Family) *Scrape {
	s := &Scrape{At: at, Families: fs, totals: map[string]float64{}}
	for i := range fs {
		f := &fs[i]
		for j := range f.Series {
			x := &f.Series[j]
			x.id = f.Name + x.Key()
			if f.Cumulative() {
				s.totals[x.id] = f.Total(x)
			}
		}
	}
	return s
}

// Rate is how much a series grew per second since prev. It is not known
// (false) for what does not only grow, for a series that is new, and when
// the counter started again.
func (s *Scrape) Rate(prev *Scrape, f *Family, x *Series) (float64, bool) {
	if prev == nil || !f.Cumulative() {
		return 0, false
	}
	secs := s.At.Sub(prev.At).Seconds()
	was, ok := prev.totals[x.id]
	now := f.Total(x)
	if !ok || secs <= 0 || now < was || math.IsNaN(now-was) {
		return 0, false
	}
	return (now - was) / secs, true
}
