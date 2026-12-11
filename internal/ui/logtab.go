package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

const (
	logTail        = 1000
	logMaxLines    = 50000
	podRefresh     = 5 * time.Second
	reconnectDelay = 2 * time.Second
	maxRetries     = 30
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

	mu       sync.Mutex
	entries  []logEntry
	rendered []string // formatted entries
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

	v        viewer
	buttons  []button
	btnSpans [][2]int
}

func newLogTab(m *Model, ns string, owner *kube.Resource, name string, pods []kube.PodInfo) *logTab {
	t := &logTab{
		tabID: m.newID(), ns: ns, owner: owner, name: name, pods: pods,
		selected: map[string]bool{}, followAll: true,
		client: m.client, ping: m.ping, v: newViewer(),
	}
	for _, p := range pods {
		t.selected[p.Name] = true
	}
	t.v.follow = true
	t.v.wrap = true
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
	return s + " · " + t.ns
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
	t.entries, t.rendered = nil, nil
	t.gen++
	t.streams = map[string]context.CancelFunc{}
	t.known = map[string]bool{}
	for _, p := range t.pods {
		t.known[p.Name] = true
	}
	t.ended = 0
	t.mu.Unlock()
	t.v.follow = true
	for _, p := range t.pods {
		if t.selected[p.Name] {
			t.startPod(ctx, p)
		}
	}
	t.layout()
}

func (t *logTab) startPod(ctx context.Context, p kube.PodInfo) {
	if t.client == nil {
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
		go t.stream(sctx, p.Name, c, t.previous)
	}
}

// stream follows one container, reconnecting when the stream ends while
// the pod still exists (container restarts, API timeouts), as stern does.
func (t *logTab) stream(ctx context.Context, pod, container string, previous bool) {
	var last time.Time
	failures := 0
	first := true
	for ctx.Err() == nil {
		opts := kube.LogOptions{Container: container, Follow: !previous, Previous: previous, Timestamps: true}
		if first {
			opts.TailLines = logTail
		} else {
			opts.Since = last
		}
		rc, err := t.client.Logs(ctx, t.ns, pod, opts)
		if err == nil {
			first = false
			err = t.read(ctx, rc, pod, container, &last, &failures)
			rc.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if previous || !t.podExists(pod) {
			if err != nil {
				t.add(logEntry{ts: time.Now(), pod: pod, container: container, text: err.Error(), note: true, err: true})
			} else if previous {
				// nothing to add: the previous logs are complete
			} else {
				t.add(logEntry{ts: time.Now(), pod: pod, container: container, text: "pod is gone", note: true})
			}
			t.streamEnded()
			return
		}
		failures++
		if failures == 1 && err != nil {
			t.add(logEntry{ts: time.Now(), pod: pod, container: container, text: firstLine(err.Error()) + " (retrying)", note: true, err: true})
		}
		if failures > maxRetries {
			t.streamEnded()
			return
		}
		if !sleepCtx(ctx, reconnectDelay) {
			return
		}
	}
}

func (t *logTab) read(ctx context.Context, rc io.Reader, pod, container string, last *time.Time, failures *int) error {
	r := bufio.NewReaderSize(rc, 64*1024)
	lastPing := time.Now()
	for {
		line, err := r.ReadString('\n')
		if line != "" && ctx.Err() == nil {
			ts, text := splitTimestamp(strings.TrimRight(line, "\r\n"))
			switch {
			case ts.IsZero():
				ts = *last
			case !ts.After(*last) && !last.IsZero():
				// already shown before a reconnect (sinceTime has second
				// precision)
				continue
			}
			*last = ts
			*failures = 0
			t.add(logEntry{ts: ts, pod: pod, container: container, text: text})
			if time.Since(lastPing) > 30*time.Millisecond {
				t.ping()
				lastPing = time.Now()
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

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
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
	i := sort.Search(len(t.entries), func(i int) bool { return t.entries[i].ts.After(e.ts) })
	line := t.format(e)
	if i == len(t.entries) {
		t.entries = append(t.entries, e)
		t.rendered = append(t.rendered, line)
	} else {
		t.entries = append(t.entries, logEntry{})
		copy(t.entries[i+1:], t.entries[i:])
		t.entries[i] = e
		t.rendered = append(t.rendered, "")
		copy(t.rendered[i+1:], t.rendered[i:])
		t.rendered[i] = line
		t.gen++ // not a plain append: the viewer must re-wrap
	}
	if len(t.entries) > logMaxLines {
		drop := logMaxLines / 10
		t.entries = append([]logEntry(nil), t.entries[drop:]...)
		t.rendered = append([]string(nil), t.rendered[drop:]...)
		t.gen++
	}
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
	t.rendered = make([]string, len(t.entries))
	for i, e := range t.entries {
		t.rendered[i] = t.format(e)
	}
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
		for sleepCtx(ctx, podRefresh) {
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
	t.entries, t.rendered = nil, nil
	t.gen++
	t.mu.Unlock()
}

func (t *logTab) setTimestamps(on bool) {
	t.mu.Lock()
	t.timestamps = on
	t.reformat()
	t.mu.Unlock()
}

func (t *logTab) firstPod() (kube.PodInfo, bool) {
	for _, p := range t.pods {
		if t.selected[p.Name] {
			return p, true
		}
	}
	return kube.PodInfo{}, false
}

func (t *logTab) snapshot() ([]string, int, int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.rendered, t.gen, len(t.streams), t.ended
}

// ---- tab interface --------------------------------------------------------------

func (t *logTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	lines, gen, _, _ := t.snapshot()
	w, _ := m.contentSize()
	if t.v.searching {
		return t.v.key(k, lines, w, gen)
	}
	switch k.String() {
	case "f":
		t.v.follow = !t.v.follow
		return true, nil
	case "end", "G":
		t.v.follow = true
		return true, nil
	case "t":
		t.setTimestamps(!t.timestamps)
		return true, nil
	case "v":
		t.previous = !t.previous
		t.start()
		return true, nil
	case "c":
		return true, t.pickContainer(m)
	case "p":
		return true, t.pickPods(m)
	case "r", "ctrl+r":
		t.start()
		return true, nil
	case "ctrl+l":
		t.clear()
		return true, nil
	case "s":
		if p, ok := t.firstPod(); ok {
			return true, m.openShell(t.ns, p.Name, p.Containers, t.container)
		}
		return true, nil
	}
	return t.v.key(k, lines, w, gen)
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
	return append(h, keyHint("f", "follow"), keyHint("t", "timestamps"), keyHint("v", "previous"),
		keyHint("/", "search"), keyHint("w", "wrap"), keyHint("r", "restart"))
}

func (t *logTab) lines(m *Model, w, h int, focused bool) []string {
	lines, gen, streams, ended := t.snapshot()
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
	t.buttons = append(t.buttons,
		button{label: "follow", on: t.v.follow, act: func(m *Model) tea.Cmd { t.v.follow = !t.v.follow; return nil }},
		button{label: "timestamps", on: t.timestamps, act: func(m *Model) tea.Cmd { t.setTimestamps(!t.timestamps); return nil }},
		button{label: "previous", on: t.previous, act: func(m *Model) tea.Cmd { t.previous = !t.previous; t.start(); return nil }},
		button{label: "wrap", on: t.v.wrap, act: func(m *Model) tea.Cmd { t.v.wrap = !t.v.wrap; t.v.xoff = 0; return nil }},
		button{label: "/ " + orDefault(t.v.query, "search"), on: t.v.query != "", act: func(m *Model) tea.Cmd {
			t.v.searching = true
			return t.v.search.Focus()
		}},
		button{label: "clear", act: func(m *Model) tea.Cmd { t.clear(); return nil }},
	)
	var bar string
	if t.v.searching {
		t.v.search.Width = max(min(w/2, 40), 10)
		bar = t.v.search.View()
		t.btnSpans = nil
	} else {
		bar, t.btnSpans = renderButtons(t.buttons, 0)
	}
	switch {
	case streams == 0:
		bar += "  " + styleWarn.Render("no pods selected")
	case ended >= streams && t.previous:
		bar += "  " + styleDim.Render("previous containers")
	case ended >= streams:
		bar += "  " + styleDim.Render("streams ended · r to restart")
	case streams > 1:
		bar += "  " + styleOK.Render(fmt.Sprintf("● streaming %d", streams-ended))
	default:
		bar += "  " + styleOK.Render("● streaming")
	}
	out := []string{fit(bar, w)}
	if len(lines) == 0 {
		if streams > 0 && ended < streams {
			out = append(out, styleDim.Render(" waiting for logs…"))
		} else {
			out = append(out, styleDim.Render(" no logs"))
		}
		return out
	}
	return append(out, t.v.render(lines, w, h-1, gen, nil)...)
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
