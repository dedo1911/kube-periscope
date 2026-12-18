package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/loki"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

const (
	logTail        = 1000
	logMaxLines    = 50000
	podRefresh     = 5 * time.Second
	reconnectDelay = 2 * time.Second // grows up to reconnectMax while nothing comes
	reconnectMax   = 10 * time.Second
)

// Colors given to pods in aggregated logs, as stern does.
var podColors = []lipgloss.Color{"81", "214", "141", "78", "204", "221", "117", "209", "183", "150"}

func podColor(name string) lipgloss.Color {
	h := fnv.New32a()
	h.Write([]byte(name))
	return podColors[h.Sum32()%uint32(len(podColors))]
}

type logEntry struct {
	ts        time.Time
	pod       string
	container string
	text      string
	note      bool // a message from Periscope (stream ended, error, ...)
	err       bool
}

type logPodsMsg struct {
	tab  int
	pods []kube.PodInfo
	err  error
}

// logTab streams logs. For a workload (deployment, statefulset, ...) it
// aggregates the logs of several pods and containers, ordered by time and
// prefixed with the pod name, like stern. New pods of the workload are
// followed automatically while "all pods" is selected.
type logTab struct {
	tabID int
	ns    string
	owner *kube.Resource // nil: a single pod
	name  string         // owner name, or the pod name

	pods       []kube.PodInfo
	selected   map[string]bool
	followAll  bool
	container  string // "" = all containers
	timestamps bool
	previous   bool
	span       logRange    // how far back
	json       bool        // JSON lines are shown as "LEVEL message key=value"
	filterText string      // only the lines matching it are shown
	filter     *lineFilter // filterText, parsed

	mu       sync.Mutex
	entries  []logEntry
	rendered []string    // the entries shown, formatted; read it with mu held
	shownTS  []time.Time // the time of each rendered line
	dirty    int         // first rendered line moved by an insertion since the last drawing, -1: none
	gen      int
	known    map[string]bool               // pods that still exist
	streams  map[string]context.CancelFunc // "pod/container" → cancel
	ended    int                           // streams that ended for good
	podW     int
	ctrW     int
	prefix   bool

	cancelAll  context.CancelFunc
	streamsCtx context.Context // parent of the current streams
	stopPods   context.CancelFunc
	client     *kube.Client
	ping       func()

	// past: the lines come from Loki, not from the cluster.
	past        bool
	gone        bool // the pod may not exist: there are no live logs to go back to
	loki        *loki.Client
	podPattern  string
	pastLoading bool // read it with mu held

	v        viewer
	buttons  []button
	btnSpans [][2]int
}

func newLogTab(m *Model, ns string, owner *kube.Resource, name string, pods []kube.PodInfo) *logTab {
	t := &logTab{
		tabID: m.newID(), ns: ns, owner: owner, name: name, pods: pods,
		selected: map[string]bool{}, followAll: true,
		client: m.client, ping: m.ping, v: newViewer(), dirty: -1,
	}
	for _, p := range pods {
		t.selected[p.Name] = true
	}
	kind := "Pod"
	if owner != nil {
		kind = owner.Kind
	}
	t.podPattern = metrics.PodPatternFor(kind, name)
	t.v.follow = true
	p := m.state.Logs
	t.v.wrap, t.timestamps, t.json = !p.NoWrap, p.Timestamps, p.JSON
	t.start()
	if owner != nil {
		t.watchPods(m)
	}
	return t
}

func (t *logTab) id() int { return t.tabID }

func (t *logTab) title() string {
	if t.owner != nil {
		return "logs " + shortKind(*t.owner) + "/" + t.name
	}
	return "logs " + t.name
}

func shortKind(r kube.Resource) string {
	if len(r.ShortNames) > 0 {
		return r.ShortNames[0]
	}
	return strings.ToLower(r.Kind)
}

func (t *logTab) boxTitle(m *Model) string {
	var s string
	if t.owner != nil {
		s = fmt.Sprintf("Logs · %s/%s · %d/%d pods", strings.ToLower(t.owner.Kind), t.name, t.countSelected(), len(t.pods))
	} else {
		s = "Logs · " + t.name
	}
	if t.container != "" {
		s += " · " + t.container
	} else if len(t.containerNames()) > 1 {
		s += " · all containers"
	}
	s += " · " + t.ns
	if t.past && t.loki != nil {
		s += " · " + t.loki.Name()
	}
	return s
}

func (t *logTab) countSelected() int {
	n := 0
	for _, p := range t.pods {
		if t.selected[p.Name] {
			n++
		}
	}
	return n
}

// containerNames lists the (non-init) container names of the known pods.
func (t *logTab) containerNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range t.pods {
		for _, c := range p.Containers {
			if !c.Init && !seen[c.Name] {
				seen[c.Name] = true
				out = append(out, c.Name)
			}
		}
	}
	return out
}

// sources lists the pod/container pairs to stream for pod p.
func (t *logTab) sources(p kube.PodInfo) []string {
	var out []string
	for _, c := range p.Containers {
		if c.Init && c.Name != t.container {
			continue
		}
		if t.container == "" || c.Name == t.container {
			out = append(out, c.Name)
		}
	}
	return out
}

// ---- streaming -----------------------------------------------------------------

// start (re)opens every stream with the current options.
func (t *logTab) start() {
	t.stopStreams()
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	t.cancelAll, t.streamsCtx = cancel, ctx
	t.entries, t.rendered, t.shownTS = nil, nil, nil
	t.gen++
	t.streams = map[string]context.CancelFunc{}
	t.known = map[string]bool{}
	for _, p := range t.pods {
		t.known[p.Name] = true
	}
	t.ended = 0
	t.pastLoading = t.past
	t.mu.Unlock()
	t.v.follow = true
	if t.past {
		go t.loadPast(ctx, t.span, t.container)
		return
	}
	for _, p := range t.pods {
		if t.selected[p.Name] {
			t.startPod(ctx, p)
		}
	}
	t.layout()
}

func (t *logTab) startPod(ctx context.Context, p kube.PodInfo) {
	if t.client == nil || t.past {
		return
	}
	for _, c := range t.sources(p) {
		key := p.Name + "/" + c
		t.mu.Lock()
		if _, ok := t.streams[key]; ok {
			t.mu.Unlock()
			continue
		}
		sctx, cancel := context.WithCancel(ctx)
		t.streams[key] = cancel
		t.mu.Unlock()
		go t.stream(sctx, p.Name, c, t.previous, t.span)
	}
}

// logPos is how far a stream was read: the time of the last line, and how
// many lines had that same time.
type logPos struct {
	last time.Time
	same int
}

// stream follows one container for as long as its pod can run it, as stern
// does: it reconnects when the stream ends (container restarts, API
// timeouts). A container in CrashLoopBackOff may take five minutes to start.
func (t *logTab) stream(ctx context.Context, pod, container string, previous bool, span logRange) {
	var pos logPos
	failures := 0
	opened := time.Now()
	note := func(text string, isErr bool) {
		t.add(logEntry{ts: time.Now(), pod: pod, container: container, text: text, note: true, err: isErr})
	}
	for ctx.Err() == nil {
		opts := kube.LogOptions{Container: container, Follow: !previous, Previous: previous, Timestamps: true}
		if pos.last.IsZero() {
			switch {
			case span.since > 0:
				opts.Since = opened.Add(-span.since)
			case !span.all:
				opts.TailLines = logTail
			}
		} else {
			opts.Since = pos.last
		}
		rc, err := t.client.Logs(ctx, t.ns, pod, opts)
		if err == nil {
			err = t.read(ctx, rc, pod, container, &pos, &failures)
			rc.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if previous {
			if err != nil {
				note(err.Error(), true)
			}
			t.streamEnded()
			return
		}
		switch gone, finished := t.podState(ctx, pod); {
		case gone:
			note("pod is gone", false)
			t.streamEnded()
			return
		case finished && err == nil:
			t.streamEnded() // everything was read
			return
		}
		failures++
		if failures == 1 && err != nil {
			note(kube.FirstLine(err.Error())+" (retrying)", true)
		}
		if !kube.Sleep(ctx, min(time.Duration(failures)*reconnectDelay, reconnectMax)) {
			return
		}
	}
}

// podState tells whether a pod no longer exists, or has finished for good.
// When the API server does not answer, neither: the stream is retried.
func (t *logTab) podState(ctx context.Context, pod string) (gone, finished bool) {
	if t.owner != nil && !t.podExists(pod) {
		return true, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	infos, err := t.client.PodInfos(ctx, podsResource, t.ns, pod)
	if err != nil {
		return apierrors.IsNotFound(err), false
	}
	return false, infos[0].Finished
}

func (t *logTab) read(ctx context.Context, rc io.Reader, pod, container string, pos *logPos, failures *int) error {
	r := bufio.NewReaderSize(rc, 64*1024)
	lastPing := time.Now()
	// After a reconnect the server repeats lines already shown (sinceTime has
	// the precision of a second): they are skipped up to where the previous
	// stream ended. Later lines are all shown, even with the same time.
	seen, repeated := *pos, !pos.last.IsZero()
	for {
		line, err := r.ReadString('\n')
		if line != "" && ctx.Err() == nil {
			ts, text := splitTimestamp(strings.TrimRight(line, "\r\n"))
			if ts.IsZero() {
				ts = pos.last
			}
			skip := false
			if repeated {
				switch {
				case ts.Before(seen.last):
					skip = true
				case ts.Equal(seen.last) && seen.same > 0:
					seen.same--
					skip = true
				default:
					repeated = false
				}
			}
			if !skip {
				if ts.Equal(pos.last) {
					pos.same++
				} else {
					pos.last, pos.same = ts, 1
				}
				*failures = 0
				t.add(logEntry{ts: ts, pod: pod, container: container, text: cleanLine(text)})
				if time.Since(lastPing) > 30*time.Millisecond {
					t.ping()
					lastPing = time.Now()
				}
			}
		}
		if err != nil {
			t.ping()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// splitTimestamp separates the RFC3339 timestamp the API server prefixes
// to each line when asked for timestamps.
func splitTimestamp(l string) (time.Time, string) {
	head, rest, ok := strings.Cut(l, " ")
	if !ok {
		head, rest = l, ""
	}
	ts, err := time.Parse(time.RFC3339Nano, head)
	if err != nil {
		return time.Time{}, l
	}
	return ts, rest
}

func (t *logTab) podExists(pod string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.known[pod]
}

func (t *logTab) streamEnded() {
	t.mu.Lock()
	t.ended++
	t.mu.Unlock()
	t.ping()
}

// add inserts an entry in time order (streams of different pods interleave;
// the initial tails of each arrive in one block).
func (t *logTab) add(e logEntry) {
	e.text = strings.ReplaceAll(e.text, "\t", "    ")
	t.mu.Lock()
	defer t.mu.Unlock()
	after := func(ts time.Time) bool { return ts.After(e.ts) }
	i := sort.Search(len(t.entries), func(i int) bool { return after(t.entries[i].ts) })
	t.entries = slices.Insert(t.entries, i, e)
	if t.shows(e) {
		j := sort.Search(len(t.shownTS), func(j int) bool { return after(t.shownTS[j]) })
		if j < len(t.rendered) && (t.dirty < 0 || j < t.dirty) {
			t.dirty = j // not a plain append: the viewer must wrap again from here
		}
		t.rendered = slices.Insert(t.rendered, j, t.format(e))
		t.shownTS = slices.Insert(t.shownTS, j, e.ts)
	}
	if len(t.entries) > logMaxLines {
		t.entries = append([]logEntry(nil), t.entries[logMaxLines/10:]...)
		t.reformat()
	}
}

// shows reports whether an entry passes the filter; Periscope's own notes
// always do.
func (t *logTab) shows(e logEntry) bool {
	return e.note || e.err || t.filter.match(e.pod+" "+e.container+" "+e.text, nil)
}

// withView calls fn with the lines to show. The streams add (and move)
// lines meanwhile, so t.mu is held: fn must not call what locks it.
func (t *logTab) withView(fn func(lines []string, gen int)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dirty >= 0 {
		t.v.invalidateFrom(t.dirty)
		t.dirty = -1
	}
	fn(t.rendered, t.gen)
}

// layout decides the prefix columns from the streams being shown, and
// reformats every line when they change.
func (t *logTab) layout() {
	t.mu.Lock()
	defer t.mu.Unlock()
	pods, ctrs := map[string]bool{}, map[string]bool{}
	podW, ctrW := 0, 0
	for key := range t.streams {
		p, c, _ := strings.Cut(key, "/")
		pods[p], ctrs[c] = true, true
		podW, ctrW = max(podW, len(p)), max(ctrW, len(c))
	}
	prefix := len(t.streams) > 1
	if len(ctrs) < 2 {
		ctrW = 0
	}
	if len(pods) < 2 && ctrW > 0 {
		podW = 0 // one pod, several containers: the container is enough
	}
	if prefix == t.prefix && podW == t.podW && ctrW == t.ctrW {
		return
	}
	t.prefix, t.podW, t.ctrW = prefix, podW, ctrW
	t.v.indent = 0
	if prefix {
		if podW > 0 {
			t.v.indent += podW + 1
		}
		if ctrW > 0 {
			t.v.indent += ctrW + 1
		}
		t.v.indent += 2
	}
	t.reformat()
}

// reformat rebuilds every line (options changed); t.mu must be held.
func (t *logTab) reformat() {
	t.rendered = make([]string, 0, len(t.entries))
	t.shownTS = make([]time.Time, 0, len(t.entries))
	for _, e := range t.entries {
		if t.shows(e) {
			t.rendered = append(t.rendered, t.format(e))
			t.shownTS = append(t.shownTS, e.ts)
		}
	}
	t.dirty = -1
	t.gen++
}

// format renders an entry; t.mu must be held.
func (t *logTab) format(e logEntry) string {
	var b strings.Builder
	if t.prefix {
		if t.podW > 0 {
			b.WriteString(lipgloss.NewStyle().Foreground(podColor(e.pod)).Render(fmt.Sprintf("%-*s", t.podW, e.pod)) + " ")
		}
		if t.ctrW > 0 {
			st := styleDim
			if t.podW == 0 {
				st = lipgloss.NewStyle().Foreground(podColor(e.container))
			}
			b.WriteString(st.Render(fmt.Sprintf("%-*s", t.ctrW, e.container)) + " ")
		}
		b.WriteString(styleDim.Render("│ "))
	}
	if t.timestamps && !e.ts.IsZero() {
		b.WriteString(styleDim.Render(e.ts.Local().Format("2006-01-02 15:04:05.000")) + " ")
	}
	switch {
	case e.err:
		b.WriteString(styleErr.Render("⚠ " + e.text))
	case e.note:
		b.WriteString(styleDim.Render("— " + e.text + " —"))
	case t.json:
		b.WriteString(formatJSONLog(e.text))
	default:
		b.WriteString(e.text)
	}
	return b.String()
}

func (t *logTab) stopStreams() {
	if t.cancelAll != nil {
		t.cancelAll()
		t.cancelAll = nil
	}
}

func (t *logTab) close() {
	t.stopStreams()
	if t.stopPods != nil {
		t.stopPods()
	}
}

// ---- pods of the workload -----------------------------------------------------

// watchPods refreshes the workload's pods every few seconds.
func (t *logTab) watchPods(m *Model) {
	if m.client == nil || t.owner == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.stopPods = cancel
	c, r, ns, name, id, send := m.client, *t.owner, t.ns, t.name, t.tabID, m.send
	go func() {
		for kube.Sleep(ctx, podRefresh) {
			cctx, ccancel := context.WithTimeout(ctx, 10*time.Second)
			pods, err := c.PodInfos(cctx, r, ns, name)
			ccancel()
			if ctx.Err() != nil {
				return
			}
			send(logPodsMsg{tab: id, pods: pods, err: err})
		}
	}()
}

// setPods applies a refreshed pod list: new pods are streamed when following
// all pods, gone pods stop being retried.
func (t *logTab) setPods(pods []kube.PodInfo) {
	old := map[string]bool{}
	for _, p := range t.pods {
		old[p.Name] = true
	}
	t.pods = pods
	t.mu.Lock()
	t.known = map[string]bool{}
	for _, p := range pods {
		t.known[p.Name] = true
	}
	ctx := t.streamsCtx
	t.mu.Unlock()
	for _, p := range pods {
		if old[p.Name] {
			continue
		}
		if t.followAll {
			t.selected[p.Name] = true
			if t.past {
				continue
			}
			t.add(logEntry{ts: time.Now(), pod: p.Name, text: "new pod " + p.Name, note: true})
			if ctx != nil {
				t.startPod(ctx, p)
			}
		}
	}
	t.layout()
}

// ---- options ------------------------------------------------------------------

func (t *logTab) pickContainer(m *Model) tea.Cmd {
	names := t.containerNames()
	if len(names) < 2 {
		return m.setStatus("the pods have a single container", false)
	}
	items := append([]string{allContainers}, names...)
	cur := t.container
	if cur == "" {
		cur = allContainers
	}
	m.overlay = newPicker("Container", items, cur, false, func(m *Model, v string) tea.Cmd {
		if v == allContainers {
			v = ""
		}
		t.container = v
		t.start()
		return nil
	})
	return nil
}

const allContainers = "‹all containers›"

func (t *logTab) pickPods(m *Model) tea.Cmd {
	if t.owner == nil {
		return m.setStatus("this tab shows a single pod", false)
	}
	items := make([]string, len(t.pods))
	checked := make([]bool, len(t.pods))
	for i, p := range t.pods {
		items[i] = p.Name
		if !p.Running {
			items[i] += "  (not running)"
		}
		checked[i] = t.selected[p.Name]
	}
	m.overlay = newChecklist("Pods of "+strings.ToLower(t.owner.Kind)+"/"+t.name, "all pods (follow new ones)",
		items, checked, t.followAll, func(m *Model, checked []bool, all bool) tea.Cmd {
			t.followAll = all
			t.selected = map[string]bool{}
			for i, p := range t.pods {
				if all || checked[i] {
					t.selected[p.Name] = true
				}
			}
			t.start()
			return nil
		})
	return nil
}

func (t *logTab) clear() {
	t.mu.Lock()
	t.entries, t.rendered, t.shownTS = nil, nil, nil
	t.gen++
	t.mu.Unlock()
}

// setFormat changes how the lines are shown, and remembers it for the next
// logs opened.
func (t *logTab) setFormat(m *Model, change func()) {
	t.mu.Lock()
	change()
	t.reformat()
	t.mu.Unlock()
	t.savePrefs(m)
}

func (t *logTab) savePrefs(m *Model) {
	m.state.Logs = logPrefs{NoWrap: !t.v.wrap, Timestamps: t.timestamps, JSON: t.json}
}

func (t *logTab) toggleTimestamps(m *Model) tea.Cmd {
	t.setFormat(m, func() { t.timestamps = !t.timestamps })
	return nil
}

func (t *logTab) toggleJSON(m *Model) tea.Cmd {
	t.setFormat(m, func() { t.json = !t.json })
	return nil
}

func (t *logTab) toggleWrap(m *Model) tea.Cmd {
	t.v.wrap, t.v.xoff = !t.v.wrap, 0
	t.savePrefs(m)
	return nil
}

// askFilter asks which lines to show.
func (t *logTab) askFilter(m *Model) tea.Cmd {
	m.overlay = newPrompt("Show only the lines with: (words, !word to hide, ~regex; empty shows all)", t.filterText, func(m *Model, v string) tea.Cmd {
		return t.setFilter(m, strings.TrimSpace(v))
	})
	return nil
}

func (t *logTab) setFilter(m *Model, v string) tea.Cmd {
	f, err := parseFilter(v, false)
	if err != nil {
		return m.errStatus(err)
	}
	t.mu.Lock()
	t.filterText, t.filter = v, f
	t.reformat()
	t.mu.Unlock()
	return nil
}

func (t *logTab) firstPod() (kube.PodInfo, bool) {
	for _, p := range t.pods {
		if t.selected[p.Name] {
			return p, true
		}
	}
	return kube.PodInfo{}, false
}

// streamCount returns how many streams were opened, and how many ended for
// good.
func (t *logTab) streamCount() (all, ended int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.streams), t.ended
}

// ---- tab interface --------------------------------------------------------------

func (t *logTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	w, _ := m.contentSize()
	viewKey := func() (handled bool, cmd tea.Cmd) {
		wrap := t.v.wrap
		t.withView(func(lines []string, gen int) { handled, cmd = t.v.key(k, lines, w, gen) })
		if t.v.wrap != wrap {
			t.savePrefs(m)
		}
		return handled, cmd
	}
	if t.v.searching {
		return viewKey()
	}
	switch k.String() {
	case "f":
		t.v.follow = !t.v.follow
		return true, nil
	case "end", "G":
		t.v.follow = true
		return true, nil
	case "t":
		return true, t.toggleTimestamps(m)
	case "J":
		return true, t.toggleJSON(m)
	case "&":
		return true, t.askFilter(m)
	case "esc":
		if t.v.query == "" && t.filterText != "" {
			return true, t.setFilter(m, "")
		}
	case "v":
		t.previous = !t.previous
		t.start()
		return true, nil
	case "c":
		return true, t.pickContainer(m)
	case "T":
		return true, t.pickRange(m)
	case "H":
		return true, t.togglePast(m)
	case "p":
		return true, t.pickPods(m)
	case "r", "ctrl+r":
		t.start()
		return true, nil
	case "ctrl+l":
		t.clear()
		return true, nil
	case "ctrl+y":
		var lines []string
		t.withView(func(l []string, _ int) { lines = slices.Clone(l) })
		return true, m.copyLines(lines, t.v.query)
	case "ctrl+s", "S":
		return true, t.askSave(m)
	case "s":
		if p, ok := t.firstPod(); ok {
			return true, m.openShell(t.ns, p.Name, p.Containers, t.container)
		}
		return true, nil
	}
	return viewKey()
}

func (t *logTab) hints(m *Model) []string {
	if t.v.searching {
		return []string{keyHint("enter", "find"), keyHint("esc", "cancel")}
	}
	var h []string
	if t.owner != nil {
		h = append(h, keyHint("p", "pods"))
	}
	if len(t.containerNames()) > 1 {
		h = append(h, keyHint("c", "container"))
	}
	h = append(h, keyHint("T", "how far back"))
	if m.loki != nil && !t.gone {
		h = append(h, keyHint("H", "past logs"))
	}
	return append(h, keyHint("f", "follow"), keyHint("t", "timestamps"), keyHint("v", "previous"),
		keyHint("/", "search"), keyHint("&", "filter"), keyHint("J", "JSON"), keyHint("w", "wrap"), keyHint("r", "restart"), keyHint("ctrl+y", "copy"), keyHint("ctrl+s", "save"))
}

func (t *logTab) lines(m *Model, w, h int, focused bool) []string {
	streams, ended := t.streamCount()
	t.buttons = nil
	if t.owner != nil {
		label := fmt.Sprintf("pods: %d/%d ▾", t.countSelected(), len(t.pods))
		if t.followAll {
			label = fmt.Sprintf("pods: all (%d) ▾", len(t.pods))
		}
		t.buttons = append(t.buttons, button{label: label, on: true, act: func(m *Model) tea.Cmd { return t.pickPods(m) }})
	}
	if len(t.containerNames()) > 1 {
		t.buttons = append(t.buttons, button{label: "container: " + orDefault(t.container, "all") + " ▾", on: true,
			act: func(m *Model) tea.Cmd { return t.pickContainer(m) }})
	}
	t.buttons = append(t.buttons, button{label: t.span.String() + " ▾", act: t.pickRange})
	if m.loki != nil {
		t.buttons = append(t.buttons, button{label: "past (Loki)", on: t.past, act: t.togglePast})
	}
	t.buttons = append(t.buttons,
		button{label: "follow", on: t.v.follow, act: func(m *Model) tea.Cmd { t.v.follow = !t.v.follow; return nil }},
		button{label: "wrap", on: t.v.wrap, act: t.toggleWrap},
		button{label: "/ " + orDefault(t.v.query, "search"), on: t.v.query != "", act: func(m *Model) tea.Cmd {
			t.v.searching = true
			return t.v.search.Focus()
		}},
		button{label: "& " + orDefault(t.filterText, "filter"), on: t.filterText != "", act: t.askFilter},
		button{label: "JSON", on: t.json, act: t.toggleJSON},
		button{label: "timestamps", on: t.timestamps, act: t.toggleTimestamps},
		button{label: "previous", on: t.previous, act: func(m *Model) tea.Cmd { t.previous = !t.previous; t.start(); return nil }},
		button{label: "save…", act: func(m *Model) tea.Cmd { return t.askSave(m) }},
		button{label: "clear", act: func(m *Model) tea.Cmd { t.clear(); return nil }},
	)
	var state string
	t.mu.Lock()
	loading := t.pastLoading
	t.mu.Unlock()
	switch {
	case loading:
		state = styleDim.Render("reading from Loki…")
	case t.past:
		state = styleOK.Render("● past logs") + styleDim.Render(" · r reads them again")
	case streams == 0:
		state = styleWarn.Render("no pods selected")
	case ended >= streams && t.previous:
		state = styleDim.Render("previous containers")
	case ended >= streams:
		state = styleDim.Render("streams ended · r to restart")
	case streams > 1:
		state = styleOK.Render(fmt.Sprintf("● streaming %d", streams-ended))
	default:
		state = styleOK.Render("● streaming")
	}
	var bar string
	if t.v.searching {
		t.v.search.Width = max(min(w/2, 40), 10)
		bar = t.v.search.View()
		t.btnSpans = nil
	} else {
		t.buttons = fitButtons(t.buttons, w-ansi.StringWidth(state)-2)
		bar, t.btnSpans = renderButtons(t.buttons, 0)
	}
	bar += "  " + state
	out := []string{fit(bar, w)}
	t.withView(func(lines []string, gen int) {
		if len(lines) > 0 {
			out = append(out, t.v.render(lines, w, h-1, gen, nil)...)
		}
	})
	if len(out) == 1 {
		if t.filterText != "" && t.count() > 0 {
			out = append(out, styleDim.Render(" no line matches the filter"))
		} else if t.past {
			msg := " Loki has no logs for " + t.span.String() + ": T goes further back"
			if loading {
				msg = ""
			}
			out = append(out, styleDim.Render(msg))
		} else if streams > 0 && ended < streams {
			out = append(out, styleDim.Render(" waiting for logs…"))
		} else {
			out = append(out, styleDim.Render(" no logs"))
		}
	}
	return out
}

func (t *logTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if tea.MouseEvent(e).IsWheel() {
		t.v.mouse(e)
		return nil
	}
	if e.Action != tea.MouseActionPress || y != 0 {
		return nil
	}
	if i := hit(t.btnSpans, x); i >= 0 && i < len(t.buttons) {
		return t.buttons[i].act(m)
	}
	return nil
}

// ---- save -------------------------------------------------------------------------

// askSave asks where to write the logs, then writes them.
func (t *logTab) askSave(m *Model) tea.Cmd {
	name := t.name
	if t.owner != nil {
		name = shortKind(*t.owner) + "-" + t.name
	}
	def := fmt.Sprintf("%s-%s.log", name, time.Now().Format("20060102-150405"))
	m.overlay = newPrompt("Save the logs ("+plural(t.count(), "line", "lines")+") to file:", def, func(m *Model, path string) tea.Cmd {
		path = strings.TrimSpace(path)
		if path == "" {
			return m.setStatus("no file name given", true)
		}
		n, err := t.save(expandHome(path))
		if err != nil {
			return m.errStatus(err)
		}
		return m.setStatus(fmt.Sprintf("%s written to %s", plural(n, "line", "lines"), path), false)
	})
	return nil
}

func (t *logTab) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, e := range t.entries {
		if !e.note && !e.err {
			n++
		}
	}
	return n
}

// save writes every line received (not only what is shown), as plain text:
// the timestamp, the pod and container when the tab has several, and the
// line. It does not overwrite an existing file.
func (t *logTab) save(path string) (int, error) {
	t.mu.Lock()
	entries := append([]logEntry(nil), t.entries...)
	prefix := t.prefix
	t.mu.Unlock()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriter(f)
	n := 0
	for _, e := range entries {
		if e.note || e.err {
			continue
		}
		if !e.ts.IsZero() {
			w.WriteString(e.ts.UTC().Format(time.RFC3339Nano) + " ")
		}
		if prefix {
			w.WriteString(e.pod + "/" + e.container + " ")
		}
		w.WriteString(e.text + "\n")
		n++
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return n, err
	}
	return n, f.Close()
}

// expandHome replaces a leading ~/ with the home directory.
func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}
