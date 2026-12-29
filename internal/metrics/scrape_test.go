package metrics

import (
	"math"
	"strings"
	"testing"
	"time"
)

const exposition = `# HELP http_requests_total Requests served.
# TYPE http_requests_total counter
http_requests_total{method="GET",code="200"} 100
http_requests_total{method="GET",code="500"} 4
# TYPE temperature gauge
temperature -3.5
# TYPE latency_seconds histogram
latency_seconds_bucket{le="0.1"} 50
latency_seconds_bucket{le="0.5"} 90
latency_seconds_bucket{le="+Inf"} 100
latency_seconds_sum 20
latency_seconds_count 100
# TYPE gc_seconds summary
gc_seconds{quantile="0.5"} 0.25
gc_seconds{quantile="1"} NaN
gc_seconds_sum 3
gc_seconds_count 6
plain{a="x \"y\""} 7
# EOF
`

func byName(fs []Family) map[string]*Family {
	out := map[string]*Family{}
	for i := range fs {
		out[fs[i].Name] = &fs[i]
	}
	return out
}

func TestParseMetrics(t *testing.T) {
	fs, err := ParseMetrics(strings.NewReader(exposition))
	if err != nil || len(fs) != 5 {
		t.Fatalf("%d families, %v", len(fs), err)
	}
	by := byName(fs)
	req := by["http_requests_total"]
	if req.Type != TypeCounter || req.Help != "Requests served." || len(req.Series) != 2 || req.Series[1].Key() != `{code="500",method="GET"}` || req.Series[1].Value != 4 {
		t.Errorf("counter %+v", req)
	}
	if by["temperature"].Series[0].Value != -3.5 || by["plain"].Type != TypeUntyped || by["plain"].Series[0].Key() != `{a="x \"y\""}` {
		t.Errorf("gauge %+v, untyped %+v", by["temperature"], by["plain"])
	}
	h := &by["latency_seconds"].Series[0]
	if h.Count != 100 || h.Mean() != 0.2 || len(h.Labels) != 0 {
		t.Errorf("histogram %+v", h)
	}
	for q, want := range map[float64]float64{0.25: 0.05, 0.5: 0.1, 0.7: 0.3, 0.99: 0.5} {
		if got := h.Quantile(q); math.Abs(got-want) > 1e-9 {
			t.Errorf("quantile %v = %v, want %v", q, got, want)
		}
	}
	if v := (&Series{Buckets: []Bucket{{1, 0}, {math.Inf(1), 0}}}).Quantile(0.5); !math.IsNaN(v) {
		t.Errorf("quantile of nothing = %v", v)
	}
	if s := by["gc_seconds"].Series[0]; s.Count != 6 || len(s.Quantiles) != 2 || s.Quantiles[0] != (Quantile{0.5, 0.25}) {
		t.Errorf("summary %+v", s)
	}
}

func TestParseMetricsNotAll(t *testing.T) {
	for in, want := range map[string]string{
		"<!doctype html><p>hi": "web page",
		`{"status":"up"}`:      "JSON",
		"a 1\nb{ 2\n":          "not all of it",
	} {
		if _, err := ParseMetrics(strings.NewReader(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", in, err)
		}
	}
	fs, err := ParseMetrics(strings.NewReader("a 1\nb{ 2\n"))
	if err == nil || byName(fs)["a"] == nil {
		t.Errorf("what comes before the error is lost: %v %v", fs, err)
	}
	fs, err = parseMetrics(strings.NewReader("a 1\nb 2\nccccccccccc 3\n"), 10)
	if err == nil || !strings.Contains(err.Error(), "only the first") || len(fs) != 2 {
		t.Errorf("limit: %v %v", fs, err)
	}
	if fs, err = ParseMetrics(strings.NewReader("")); err != nil || len(fs) != 0 {
		t.Errorf("empty: %v %v", fs, err)
	}
	if fs, err = ParseMetrics(strings.NewReader("{\"my.metric\",a=\"b\"} 1\n")); err != nil || len(fs) != 1 || fs[0].Name != "my.metric" {
		t.Errorf("quoted name: %v %v", fs, err)
	}
}

func TestScrapeRate(t *testing.T) {
	at := time.Unix(1000, 0)
	read := func(at time.Time, s string) *Scrape {
		fs, err := ParseMetrics(strings.NewReader("# TYPE c counter\n# TYPE g gauge\n" + s))
		if err != nil {
			t.Fatal(err)
		}
		return NewScrape(at, fs)
	}
	a := read(at, "c{x=\"1\"} 10\nc{x=\"2\"} 50\ng 1\n")
	b := read(at.Add(10*time.Second), "c{x=\"1\"} 40\nc{x=\"2\"} 5\nc{x=\"3\"} 5\ng 9\n")
	c := byName(b.Families)["c"]
	for i, want := range []float64{3, -1, -1} { // a rate, a restart, a new series
		got, ok := b.Rate(a, c, &c.Series[i])
		if ok != (want >= 0) || ok && got != want {
			t.Errorf("series %d: %v %v", i, got, ok)
		}
	}
	if _, ok := b.Rate(a, byName(b.Families)["g"], &byName(b.Families)["g"].Series[0]); ok {
		t.Error("a gauge has no rate")
	}
	if _, ok := a.Rate(nil, c, &c.Series[0]); ok {
		t.Error("a rate needs two scrapes")
	}
}
