package ui

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// What an application exposes on /metrics, read from the pod itself: no
// Prometheus is needed.

const (
	scrapeKey       = "scrape"
	scrapeSeriesKey = "scrape:series"
	scrapeInterval  = 10 * time.Second
	// scrapeRows is how many series of a metric are listed: the filter
	// looks into all of them.
	scrapeRows = 2000
	// scrapeRateMin is the shortest time a rate is computed on.
	scrapeRateMin = time.Second
)

// scrapeRes is a pseudo-resource so that the metrics can use the list view.
var scrapeRes = kube.Resource{Group: "kscope.scrape", Version: "v1", Name: "metrics", Kind: "Metric"}

func isScrape(r kube.Resource) bool { return r.Group == scrapeRes.Group }

type scrapeMsg struct {
	tab       int
	targets   *kube.MetricsTargets  // nil: not looked for this time
	ep        *kube.MetricsEndpoint // the one that was read
	scrape    *metrics.Scrape
	forwarded bool
	err       error
}

// scrapeTab shows the metrics of one endpoint at a time, of those of an
// object: first the metrics, then the series of one.
type scrapeTab struct {
	*listTab
	refresher
	owner kube.Resource
	oNS   string
	oName string

	targets *kube.MetricsTargets
	typed   *kube.MetricsEndpoint // an address typed by the user, for every pod
	ep      *kube.MetricsEndpoint
	forward bool // the API server does not reach it: port-forward
	lost    bool // look for the endpoints again
	asked   bool // the address was asked for

	last, prev *metrics.Scrape
	fam        string // the metric whose series are shown, "": all the metrics
	notes      bool   // the notes are shown instead of the metrics
	nums       map[string][]float64
	matching   int // series that pass the filter
	hidden     int // of which not listed

	hist      *metrics.History // the reads of ep since the tab is open
	graph     []graphLine      // the series in the chart, nil: the chart is not shown
	graphFam  metrics.Family   // their metric, without its series
	graphMore int              // series that are not in the chart
	clock     func() time.Time // time.Now, but in tests
}

func (m *Model) openScrape(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	for i, tb := range m.tabs {
		if t, ok := tb.(*scrapeTab); ok && t.owner.ID() == r.ID() && t.oNS == row.Namespace && t.oName == row.Name {
			m.active, m.focus = i, focusMain
			return nil
		}
	}
	t := &scrapeTab{listTab: newListTabNoWatch(m, scrapeRes), refresher: refresher{kind: scrapeKey, def: scrapeInterval},
		owner: r, oNS: row.Namespace, oName: row.Name, hist: metrics.NewHistory(), clock: time.Now}
	m.applySavedSort(scrapeKey, t.listTab)
	t.extra = []button{}
	t.source = t.build
	t.number = func(r kube.Row, col int) float64 {
		if n := t.nums[r.Name]; col < len(n) && !math.IsNaN(n[col]) {
			return n[col]
		}
		return math.Inf(-1)
	}
	t.toolbar = func(m *Model) []button { return refreshButtons(m, t) }
	m.addTab(t)
	return t.fetch(m)
}

func (t *scrapeTab) title() string { return "endpoint " + shortKind(t.owner) + "/" + t.oName }
func (t *scrapeTab) close()        {}

func (t *scrapeTab) boxTitle(m *Model) string {
	s := "Endpoint · " + strings.ToLower(t.owner.Kind) + "/" + t.oName
	if t.last == nil {
		return s
	}
	if t.graph != nil {
		from, _ := t.hist.Span()
		s += " · " + t.graphFam.Name
		if t.graphMore > 0 {
			s += fmt.Sprintf(" · the %d largest of %d series", len(t.graph), len(t.graph)+t.graphMore)
		}
		return s + fmt.Sprintf(" · %s since %s", plural(t.hist.Len(), "read", "reads"), from.Format("15:04:05"))
	}
	if f := t.family(); f != nil {
		s += " · " + f.Name + " · " + plural(t.matching, "series", "series")
		if t.hidden > 0 {
			s += fmt.Sprintf(" (%d not listed: filter them)", t.hidden)
		}
	} else {
		s += " · " + plural(len(t.rows), "metric", "metrics") + ", " + plural(t.matching, "series", "series")
	}
	if t.ep != nil {
		s += " · from " + t.ep.Source
	}
	if t.forward {
		s += " · by port-forward"
	}
	return s + " · read " + t.last.At.Format("15:04:05")
}

func (t *scrapeTab) family() *metrics.Family {
	if t.last == nil || t.fam == "" {
		return nil
	}
	for i := range t.last.Families {
		if t.last.Families[i].Name == t.fam {
			return &t.last.Families[i]
		}
	}
	return nil
}

// ---- reading --------------------------------------------------------------------

func (t *scrapeTab) fetch(m *Model) tea.Cmd {
	if m.client == nil || !t.begin() {
		return nil
	}
	c, cat, id := m.client, m.catalog, t.tabID
	owner, ns, name := t.owner, t.oNS, t.oName
	targets, ep, typed, forward := t.targets, t.ep, t.typed, t.forward
	look, clock := targets == nil || t.lost, t.clock
	return func() tea.Msg {
		ctx, cancel := contextTimeout(60 * time.Second)
		defer cancel()
		msg := scrapeMsg{tab: id}
		if look {
			var err error
			if targets, err = c.MetricsEndpoints(ctx, cat, owner, ns, name); err != nil {
				msg.err = err
				return msg
			}
			addTyped(targets, typed)
			msg.targets = targets
		}
		next := chooseEndpoint(targets.Endpoints, ep)
		if next == nil {
			return msg
		}
		if ep == nil || next.Key() != ep.Key() {
			forward = false
		}
		msg.ep = next
		body, forwarded, err := c.Scrape(ctx, *next, forward)
		msg.forwarded, msg.err = forwarded, err
		if err != nil {
			return msg
		}
		defer body.Close()
		at := clock()
		fams, err := metrics.ParseMetrics(body)
		msg.err = err
		if err == nil || len(fams) > 0 {
			msg.scrape = metrics.NewScrape(at, fams)
		}
		return msg
	}
}

// addTyped adds the address typed by the user, on every pod.
func addTyped(ts *kube.MetricsTargets, typed *kube.MetricsEndpoint) {
	if typed == nil {
		return
	}
	for _, p := range ts.Pods {
		e := *typed
		e.Namespace, e.Pod = p.Namespace, p.Name
		if !slices.ContainsFunc(ts.Endpoints, func(x kube.MetricsEndpoint) bool { return x.Key() == e.Key() }) {
			ts.Endpoints = append(ts.Endpoints, e)
		}
	}
}

// chooseEndpoint keeps the endpoint in use; when its pod is gone, it takes the
// same address of another one.
func chooseEndpoint(eps []kube.MetricsEndpoint, cur *kube.MetricsEndpoint) *kube.MetricsEndpoint {
	if len(eps) == 0 {
		return nil
	}
	if cur != nil {
		for i := range eps {
			if eps[i].Key() == cur.Key() {
				return &eps[i]
			}
		}
		for i := range eps {
			if eps[i].Address() == cur.Address() {
				return &eps[i]
			}
		}
	}
	return &eps[0]
}

func (t *scrapeTab) applyScrape(m *Model, msg scrapeMsg) tea.Cmd {
	stale, cmd := end(m, t)
	if stale {
		return cmd
	}
	if msg.targets != nil {
		t.targets = msg.targets
	}
	if msg.ep != nil {
		if t.ep != nil && t.ep.Key() != msg.ep.Key() {
			t.reset() // of another pod: nothing to compare
		}
		t.ep, t.forward = msg.ep, msg.forwarded
	} else if msg.targets != nil {
		t.ep = nil
	}
	t.lost = msg.scrape == nil // the pod may be gone
	err := msg.err
	if err == nil && t.ep == nil {
		err = errors.New("no metrics endpoint found")
	}
	if s := msg.scrape; s != nil {
		if t.last != nil && s.At.Sub(t.last.At) >= scrapeRateMin {
			t.prev = t.last
			t.hist.Add(s)
		} else if t.last == nil {
			t.hist.Add(s)
		}
		t.last = s
	} else if msg.err != nil {
		t.hist.Gap(t.clock())
	}
	t.show(err)
	if t.ep == nil && msg.err == nil && !t.asked && len(t.targets.Pods) > 0 && m.overlay == nil && m.activeTab() == tab(t) {
		t.asked = true
		m.overlay = newPrompt("No metrics endpoint is known for "+strings.ToLower(t.owner.Kind)+" "+t.oName+". Port and path to read:", t.suggestion(), t.useAddress)
	}
	return cmd
}

// reset forgets what was read.
func (t *scrapeTab) reset() {
	t.last, t.prev, t.hist = nil, nil, metrics.NewHistory()
	t.graph = nil
}

// show rebuilds the table from the last scrape.
func (t *scrapeTab) show(err error) {
	u := kube.Update{Err: err}
	if t.last != nil {
		u.Table = t.build(&lineFilter{})
	} else {
		t.table = nil
	}
	t.apply(u)
}

// suggestion is the address offered when none is known.
func (t *scrapeTab) suggestion() string {
	for _, p := range t.targets.Pods {
		if len(p.Ports) > 0 {
			return fmt.Sprintf("%d/metrics", p.Ports[0])
		}
	}
	return "8080/metrics"
}

func (t *scrapeTab) useAddress(m *Model, v string) tea.Cmd {
	e, err := kube.ParseMetricsAddress(v)
	if err != nil {
		return m.errStatus(err)
	}
	if t.targets == nil || len(t.targets.Pods) == 0 {
		return m.setStatus("there is no running pod to read", true)
	}
	t.typed = &e
	pod := t.targets.Pods[0]
	if t.ep != nil {
		pod.Namespace, pod.Name = t.ep.Namespace, t.ep.Pod
	}
	e.Namespace, e.Pod = pod.Namespace, pod.Name
	// Not in place: a fetch in progress may be reading them.
	ts := *t.targets
	ts.Endpoints = slices.Clone(ts.Endpoints)
	addTyped(&ts, t.typed)
	t.targets = &ts
	return t.use(m, e)
}

func (t *scrapeTab) use(m *Model, e kube.MetricsEndpoint) tea.Cmd {
	t.notes = false
	if t.ep == nil || t.ep.Key() != e.Key() {
		t.ep, t.forward = &e, false
		t.reset()
		t.show(nil)
	}
	t.lost = false
	return refetch(m, t)
}

func (t *scrapeTab) pickEndpoint(m *Model) tea.Cmd {
	if t.targets == nil {
		return nil
	}
	if len(t.targets.Pods) == 0 {
		return m.setStatus("there is no running pod to read", true)
	}
	by := map[string]kube.MetricsEndpoint{}
	var items []string
	cur := ""
	for _, e := range t.targets.Endpoints {
		s := t.podName(e) + "  " + e.Address() + "  · " + e.Source
		if e.Auth != "" {
			s += " · wants " + e.Auth
		}
		if t.ep != nil && t.ep.Key() == e.Key() {
			cur = s
		}
		by[s] = e
		items = append(items, s)
	}
	m.overlay = newPicker("Endpoint (or type port/path, such as "+t.suggestion()+")", items, cur, true, func(m *Model, v string) tea.Cmd {
		if e, ok := by[v]; ok {
			return t.use(m, e)
		}
		return t.useAddress(m, v)
	})
	return nil
}

// podName has the namespace only when the object is not in the same one.
func (t *scrapeTab) podName(e kube.MetricsEndpoint) string {
	if e.Namespace != t.oNS {
		return e.Namespace + "/" + e.Pod
	}
	return e.Pod
}

// ---- view -----------------------------------------------------------------------

// seriesText is what the filter looks into: a series passes when all the
// terms are found in the name, type, help or labels.
func seriesText(f *metrics.Family, s *metrics.Series) string {
	var b strings.Builder
	b.WriteString(f.Name + " " + f.Type + " " + f.Help)
	for _, l := range s.Labels {
		b.WriteString(" " + l.Name + "=" + l.Value)
	}
	return b.String()
}

func seriesMatches(flt *lineFilter, f *metrics.Family, s *metrics.Series) bool {
	if flt.empty() {
		return true
	}
	var lbls map[string]string
	if flt.selector != nil {
		lbls = map[string]string{}
		for _, l := range s.Labels {
			lbls[l.Name] = l.Value
		}
	}
	return flt.match(seriesText(f, s), lbls)
}

// build makes the table of what passes the filter: the values of a metric are
// those of its series that do.
func (t *scrapeTab) build(flt *lineFilter) *kube.Table {
	if t.last == nil {
		return nil
	}
	t.nums, t.matching, t.hidden = map[string][]float64{}, 0, 0
	if t.fam != "" {
		f := t.family()
		if f == nil { // not exposed any more
			f = &metrics.Family{Name: t.fam}
		}
		return t.seriesTable(f, flt)
	}
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Type"}, {Name: "Series", Type: "number"}, {Name: "Value", Type: "number"},
		{Name: "Rate", Type: "number"}, {Name: "Trend"}, {Name: "Help"}}}
	for i := range t.last.Families {
		f := &t.last.Families[i]
		var ss []*metrics.Series
		for j := range f.Series {
			if seriesMatches(flt, f, &f.Series[j]) {
				ss = append(ss, &f.Series[j])
			}
		}
		if len(ss) == 0 {
			continue
		}
		t.matching += len(ss)
		value, n := familyValue(f, ss)
		rate, known := 0.0, false
		for _, s := range ss {
			if r, ok := t.last.Rate(t.prev, f, s); ok {
				rate, known = rate+r, true
			}
		}
		if !known {
			rate = math.NaN()
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: f.Name, Cells: []string{f.Name, f.Type, strconv.Itoa(len(ss)), value, rateText(f, rate), t.trend(f, ss), oneLine(f.Help)}})
		t.nums[f.Name] = []float64{0, 0, float64(len(ss)), n, rate}
	}
	return tb
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// familyValue sums up the series of a metric: the total of what can be added,
// the range of what cannot.
func familyValue(f *metrics.Family, ss []*metrics.Series) (string, float64) {
	if len(ss) == 1 && !f.Observed() {
		return valueText(f.Name, ss[0].Value), ss[0].Value
	}
	if f.Cumulative() {
		var total, sum float64
		for _, s := range ss {
			total += f.Total(s)
			sum += s.Sum
		}
		if f.Observed() {
			text := numberText(total) + " obs"
			if total > 0 {
				text += " · avg " + valueText(f.Name, sum/total)
			}
			return text, total
		}
		return valueText(f.Name, total), total
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, s := range ss {
		if !math.IsNaN(s.Value) {
			lo, hi = min(lo, s.Value), max(hi, s.Value)
		}
	}
	switch {
	case lo > hi:
		return "NaN", math.NaN()
	case lo == hi:
		return valueText(f.Name, lo), lo
	}
	return valueText(f.Name, lo) + " … " + valueText(f.Name, hi), hi
}

// seriesTable has a column for each label, then the values.
func (t *scrapeTab) seriesTable(f *metrics.Family, flt *lineFilter) *kube.Table {
	var names []string
	var qs []float64 // the quantiles that a summary exposes
	for i := range f.Series {
		for _, l := range f.Series[i].Labels {
			if !slices.Contains(names, l.Name) {
				names = append(names, l.Name)
			}
		}
		for _, q := range f.Series[i].Quantiles {
			if !slices.Contains(qs, q.Q) {
				qs = append(qs, q.Q)
			}
		}
	}
	slices.Sort(names)
	slices.Sort(qs)
	if f.Type == metrics.TypeHistogram {
		qs = []float64{0.5, 0.95, 0.99}
	}
	tb := &kube.Table{}
	number := func(names ...string) {
		for _, n := range names {
			tb.Columns = append(tb.Columns, kube.Column{Name: n, Type: "number"})
		}
	}
	for _, n := range names {
		tb.Columns = append(tb.Columns, kube.Column{Name: n})
	}
	if f.Observed() {
		number("Count", "Rate", "Average")
		for _, q := range qs {
			number("p" + strconv.FormatFloat(math.Round(q*1e6)/1e4, 'f', -1, 64))
		}
	} else {
		number("Value", "Rate")
	}
	tb.Columns = append(tb.Columns, kube.Column{Name: "Trend"})
	for i := range f.Series {
		s := &f.Series[i]
		if !seriesMatches(flt, f, s) {
			continue
		}
		if t.matching++; len(tb.Rows) >= scrapeRows {
			t.hidden++
			continue
		}
		var cells []string
		nums := make([]float64, len(names), len(tb.Columns))
		for _, n := range names {
			cells = append(cells, s.Label(n))
		}
		add := func(text string, v float64) { cells, nums = append(cells, text), append(nums, v) }
		rate, ok := t.last.Rate(t.prev, f, s)
		if !ok {
			rate = math.NaN()
		}
		if f.Observed() {
			add(numberText(s.Count), s.Count)
			add(rateText(f, rate), rate)
			add(knownText(f.Name, s.Mean()), s.Mean())
			for _, q := range qs {
				v := s.Quantile(q)
				if f.Type == metrics.TypeSummary {
					v = math.NaN()
					if k := slices.IndexFunc(s.Quantiles, func(x metrics.Quantile) bool { return x.Q == q }); k >= 0 {
						v = s.Quantiles[k].Value
					}
				}
				add(knownText(f.Name, v), v)
			}
		} else {
			add(valueText(f.Name, s.Value), s.Value)
			add(rateText(f, rate), rate)
		}
		cells = append(cells, t.trend(f, []*metrics.Series{s}))
		name := s.ID()
		tb.Rows = append(tb.Rows, kube.Row{Name: name, Cells: cells})
		t.nums[name] = nums
	}
	return tb
}

// numberText writes a number without a unit.
func numberText(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strconv.FormatFloat(v, 'g', 5, 64)
}

// valueText writes a value with the unit that the name of the metric tells.
func valueText(name string, v float64) string {
	base := strings.TrimSuffix(name, "_total")
	switch {
	case math.IsNaN(v) || math.IsInf(v, 0):
		return numberText(v)
	case strings.HasSuffix(base, "_bytes") && v >= 0:
		return metrics.Bytes(v)
	case v > 1e9 && v < 1e11 && (strings.HasSuffix(base, "_timestamp_seconds") || strings.HasSuffix(base, "_time_seconds") || strings.HasSuffix(base, "_created")):
		return time.Unix(int64(v), 0).Format("2006-01-02 15:04:05")
	case strings.HasSuffix(base, "_seconds"):
		return secondsText(v)
	}
	return numberText(v)
}

func secondsText(v float64) string {
	short := func(x float64) string { return strconv.FormatFloat(x, 'g', 3, 64) }
	switch a := math.Abs(v); {
	case a == 0:
		return "0s"
	case a < 1e-6:
		return short(v*1e9) + "ns"
	case a < 1e-3:
		return short(v*1e6) + "µs"
	case a < 1:
		return short(v*1e3) + "ms"
	case a < 100:
		return short(v) + "s"
	case a < 1e9:
		return (time.Duration(v) * time.Second).String()
	}
	return numberText(v) + "s"
}

// knownText is valueText, "-" for what is not known.
func knownText(name string, v float64) string {
	if math.IsNaN(v) {
		return "-"
	}
	return valueText(name, v)
}

func rateText(f *metrics.Family, v float64) string {
	switch {
	case math.IsNaN(v):
		return "-"
	case v == 0:
		return "0"
	case f.Type == metrics.TypeCounter && strings.HasSuffix(strings.TrimSuffix(f.Name, "_total"), "_bytes"):
		return metrics.Bytes(v) + "/s"
	}
	return strconv.FormatFloat(v, 'g', 3, 64) + "/s"
}

// ---- charts ---------------------------------------------------------------------

// trendWidth is the width of the small chart of a row.
const trendWidth = 16

// graphLine is a series in the chart.
type graphLine struct{ id, label string }

// trend is the small chart of some series of a metric: the rate of what only
// grows, all together, or the value of a single series.
func (t *scrapeTab) trend(f *metrics.Family, ss []*metrics.Series) string {
	if t.hist.Len() < 2 {
		return ""
	}
	if !f.Cumulative() {
		if len(ss) != 1 {
			return ""
		}
		return sparkline(t.hist.Values(ss[0].ID()), trendWidth, false)
	}
	var sum []metrics.Point
	for _, s := range ss {
		pts := t.hist.Rates(s.ID())
		if sum == nil {
			sum = pts
			continue
		}
		for i := range pts {
			switch {
			case math.IsNaN(pts[i].V):
			case math.IsNaN(sum[i].V):
				sum[i].V = pts[i].V
			default:
				sum[i].V += pts[i].V
			}
		}
	}
	if len(sum) > 0 {
		sum = sum[1:] // there is no rate at the first sample
	}
	return sparkline(sum, trendWidth, true)
}

// openGraph shows the chart of a row: of one series, or of those of a metric
// that pass the filter, the largest when they are too many. They stay the same
// until it is closed, and so do their colors.
func (t *scrapeTab) openGraph(m *Model, row kube.Row) tea.Cmd {
	if t.last == nil {
		return nil
	}
	name := t.fam
	if name == "" {
		name = row.Name
	}
	flt, _ := parseFilter(t.filter.Value(), true)
	for i := range t.last.Families {
		f := &t.last.Families[i]
		if f.Name != name {
			continue
		}
		var ss []*metrics.Series
		for j := range f.Series {
			s := &f.Series[j]
			if t.fam != "" && s.ID() == row.Name || t.fam == "" && seriesMatches(flt, f, s) {
				ss = append(ss, s)
			}
		}
		if len(ss) == 0 {
			return nil
		}
		size := map[string]float64{}
		for _, s := range ss {
			v := f.Total(s)
			if r, ok := t.last.Rate(t.prev, f, s); ok {
				v = r
			}
			if math.IsNaN(v) {
				v = math.Inf(-1)
			}
			size[s.ID()] = v
		}
		slices.SortStableFunc(ss, func(a, b *metrics.Series) int { return cmp.Compare(size[b.ID()], size[a.ID()]) })
		t.graphMore = max(len(ss)-len(lineColors), 0)
		ss = ss[:len(ss)-t.graphMore]
		t.graph, t.graphFam, t.notes = nil, metrics.Family{Name: f.Name, Type: f.Type, Help: f.Help}, false
		for _, s := range ss {
			t.graph = append(t.graph, graphLine{s.ID(), graphLabel(s, ss)})
		}
	}
	return nil
}

// graphLabel tells a series from the others in the chart: the labels that are
// not the same in all of them.
func graphLabel(s *metrics.Series, all []*metrics.Series) string {
	var out []string
	for _, l := range s.Labels {
		if len(all) == 1 || slices.ContainsFunc(all, func(o *metrics.Series) bool { return o.Label(l.Name) != l.Value }) {
			out = append(out, l.Name+"="+l.Value)
		}
	}
	return strings.Join(out, " ")
}

// graphLines draws the charts in w x h cells.
func (t *scrapeTab) graphLines(w, h int) []string {
	f := &t.graphFam
	type panel struct {
		title  string
		points func(id string) []metrics.Point
		zero   bool
		format func(float64) string
	}
	value := func(v float64) string { return valueText(f.Name, v) }
	rate := func(v float64) string { return rateText(f, v) }
	var ps []panel
	switch {
	case f.Observed():
		ps = []panel{{"Observations per second", t.hist.Rates, true, rate}, {"Average observation", t.hist.Means, true, value}}
	case f.Cumulative():
		ps = []panel{{"Rate per second", t.hist.Rates, true, rate}, {"Value", t.hist.Values, false, value}}
	default:
		ps = []panel{{"Value", t.hist.Values, false, value}}
	}
	if h < 2*(len(t.graph)+6) { // no room for two
		ps = ps[:1]
	}
	from, to := t.hist.Span()
	var out []string
	for i, p := range ps {
		var ls []chartLine
		for j, g := range t.graph {
			ls = append(ls, chartLine{label: g.label, color: lineColors[j], pts: p.points(g.id)})
		}
		out = append(out, renderLines(p.title, ls, from, to, w, (h-len(out))/(len(ps)-i), p.zero, p.format)...)
	}
	return out
}

// openSeries shows the series of a metric; "" goes back to the metrics.
func (t *scrapeTab) openSeries(m *Model, name string) {
	if t.last == nil || t.fam == name {
		return
	}
	back := t.fam
	m.state.Sorts[t.sortKey()] = savedSort{Col: t.sortCol, Desc: t.desc}
	t.fam = name
	t.sortCol, t.desc, t.xoff = "", false, 0
	m.applySavedSort(t.sortKey(), t.listTab)
	t.cursor, t.offset, t.selKey = 0, 0, back
	t.show(t.err)
}

func (t *scrapeTab) sortKey() string {
	if t.fam != "" {
		return scrapeSeriesKey
	}
	return scrapeKey
}

func scrapeActions(m *Model) []action {
	t, ok := m.activeTab().(*scrapeTab)
	if !ok {
		return nil
	}
	chart := action{id: "chart", keys: []string{"enter", "t"}, label: "Chart since it is open", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd {
		return t.openGraph(m, row)
	}}
	var as []action
	if t.fam == "" {
		chart.keys = []string{"t"}
		as = append(as, action{id: "series", keys: []string{"enter"}, label: "Series", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd {
			t.openSeries(m, row.Name)
			return nil
		}})
	}
	return append(as, chart, action{id: "copy", keys: []string{"ctrl+y"}, label: "Copy name", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd {
		return m.copyText(row.Name, "name "+row.Name)
	}})
}

func (t *scrapeTab) toggleNotes(*Model) tea.Cmd {
	t.notes = !t.notes
	return nil
}

func (t *scrapeTab) hasNotes() bool { return t.targets != nil && len(t.targets.Notes) > 0 }

func (t *scrapeTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if t.filtering {
		return t.listTab.key(m, k)
	}
	switch k.String() {
	case "r", "ctrl+r":
		t.lost = true // the pods may be others by now
		return true, t.fetch(m)
	case "i":
		return true, pickRefresh(m, t)
	case "p":
		return true, t.pickEndpoint(m)
	case "v":
		if t.hasNotes() {
			return true, t.toggleNotes(m)
		}
	case "esc", "backspace":
		switch {
		case t.notes:
			t.notes = false
			return true, nil
		case t.graph != nil:
			t.graph = nil
			return true, nil
		case t.fam != "":
			t.openSeries(m, "")
			return true, nil
		}
	}
	if t.graph != nil {
		return false, nil // the keys of the list do not apply
	}
	return t.listTab.key(m, k)
}

func (t *scrapeTab) hints(m *Model) []string {
	if t.filtering {
		return t.listTab.hints(m)
	}
	if t.graph != nil {
		return []string{keyHint("esc", "back"), keyHint("p", "endpoint"), keyHint("r", "refresh"), keyHint("i", "auto-refresh")}
	}
	var h []string
	if t.fam != "" {
		h = append(h, keyHint("esc", "all the metrics"), keyHint("⏎", "chart"))
	} else if t.last != nil {
		h = append(h, keyHint("⏎", "series"), keyHint("t", "chart"))
	}
	h = append(h, keyHint("p", "endpoint"), keyHint("/", "filter"), keyHint("o O", "sort"), keyHint("r", "refresh"), keyHint("i", "auto-refresh"), keyHint("ctrl+y", "copy name"))
	if t.hasNotes() {
		h = append(h, keyHint("v", "notes"))
	}
	if t.maxX > 0 {
		h = append(h, keyHint("←→", "scroll"))
	}
	return h
}

func (t *scrapeTab) lines(m *Model, w, h int, focused bool) []string {
	t.extra = []button{}
	if t.graph != nil {
		t.extra = append(t.extra, button{label: "◂ back", act: func(m *Model) tea.Cmd { t.graph = nil; return nil }})
	} else if t.fam != "" {
		t.extra = append(t.extra, button{label: "◂ metrics", act: func(m *Model) tea.Cmd { t.openSeries(m, ""); return nil }})
	}
	label := "endpoint ▾"
	if t.ep != nil {
		label = trunc(t.podName(*t.ep)+" "+t.ep.Address(), 60) + " ▾"
	}
	t.extra = append(t.extra, button{label: label, on: t.ep != nil, act: t.pickEndpoint})
	if t.hasNotes() {
		t.extra = append(t.extra, button{label: "! " + plural(len(t.targets.Notes), "note", "notes"), on: t.notes, act: t.toggleNotes})
	}
	if t.graph != nil && !t.notes {
		t.buttons = append(slices.Clone(t.extra), refreshButtons(m, t)...)
		bar, spans := renderButtons(t.buttons, 0)
		t.btnSpans = spans
		if t.err != nil {
			bar += "  " + styleErr.Render("⚠ "+kube.FirstLine(t.err.Error()))
		}
		return append([]string{fit(bar, w), ""}, t.graphLines(w, max(h-2, 1))...)
	}
	out := t.listTab.lines(m, w, h, focused)
	if !t.hasNotes() || t.table != nil && !t.notes {
		return out
	}
	if t.notes {
		out = out[:1]
	}
	out = append(out, "")
	for _, n := range t.targets.Notes {
		bullet := " · "
		for _, l := range strings.Split(ansi.Wrap(n, max(w-4, 20), " "), "\n") {
			out = append(out, fit(bullet+l, w))
			bullet = "   "
		}
	}
	return out[:min(len(out), h)]
}

func (t *scrapeTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if y > 0 && (t.notes || t.table == nil || t.graph != nil) {
		return nil
	}
	if t.graph != nil {
		if e.Action == tea.MouseActionPress && e.Button == tea.MouseButtonLeft {
			if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
				return t.buttons[i].act(m)
			}
		}
		return nil
	}
	return t.listTab.mouse(m, e, x, y)
}
