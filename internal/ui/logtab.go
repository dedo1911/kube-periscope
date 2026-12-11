package ui

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

const (
	logTail     = 1000
	logMaxLines = 50000
)

// logTab streams a container's logs.
type logTab struct {
	tabID      int
	ns, pod    string
	containers []kube.Container
	container  string
	timestamps bool
	previous   bool

	mu      sync.Mutex
	buf     []string
	gen     int
	state   string // "", "ended", or an error
	cancel  context.CancelFunc
	started time.Time

	v        viewer
	buttons  []button
	btnSpans [][2]int
}

func newLogTab(m *Model, ns, pod string, containers []kube.Container, container string) *logTab {
	t := &logTab{tabID: m.newID(), ns: ns, pod: pod, containers: containers, container: container, v: newViewer()}
	t.v.follow = true
	t.v.wrap = true
	t.start(m)
	return t
}

func (t *logTab) id() int { return t.tabID }

func (t *logTab) title() string { return "logs " + t.pod }

func (t *logTab) boxTitle(m *Model) string {
	s := "Logs · " + t.pod
	if len(t.containers) > 1 {
		s += " · " + t.container
	}
	return s + " · " + t.ns
}

// start (re)opens the stream with the current options.
func (t *logTab) start(m *Model) {
	t.stop()
	if m.client == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.mu.Lock()
	t.buf = nil
	t.gen++
	t.state = ""
	t.cancel = cancel
	t.started = time.Now()
	t.mu.Unlock()
	t.v.follow = true
	c := m.client
	opts := kube.LogOptions{
		Container: t.container, Follow: !t.previous, Previous: t.previous,
		Timestamps: t.timestamps, TailLines: logTail,
	}
	ping := m.ping
	go func() {
		rc, err := c.Logs(ctx, t.ns, t.pod, opts)
		if err != nil {
			t.end(err)
			ping()
			return
		}
		defer rc.Close()
		r := bufio.NewReaderSize(rc, 64*1024)
		last := time.Now()
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				t.appendLine(strings.TrimRight(line, "\r\n"))
				// Redraw at most ~30 times per second during bursts.
				if time.Since(last) > 30*time.Millisecond {
					ping()
					last = time.Now()
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				t.end(err)
				ping()
				return
			}
		}
	}()
}

func (t *logTab) appendLine(l string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, strings.ReplaceAll(l, "\t", "    "))
	if len(t.buf) > logMaxLines {
		drop := logMaxLines / 10
		t.buf = append([]string(nil), t.buf[drop:]...)
		t.gen++
	}
}

func (t *logTab) end(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case err == nil || errors.Is(err, context.Canceled):
		t.state = "ended"
	default:
		t.state = err.Error()
	}
}

func (t *logTab) stop() {
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
}

func (t *logTab) close() { t.stop() }

func (t *logTab) snapshot() ([]string, int, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf, t.gen, t.state
}

func (t *logTab) clear() {
	t.mu.Lock()
	t.buf = nil
	t.gen++
	t.mu.Unlock()
}

func (t *logTab) pickContainer(m *Model) tea.Cmd {
	if len(t.containers) < 2 {
		return m.setStatus("the pod has a single container", false)
	}
	names := make([]string, len(t.containers))
	for i, c := range t.containers {
		names[i] = c.Name
		if c.Init {
			names[i] += " (init)"
		}
	}
	m.overlay = newPicker("Container", names, t.container, false, func(m *Model, v string) tea.Cmd {
		t.container = strings.TrimSuffix(v, " (init)")
		t.start(m)
		return nil
	})
	return nil
}

func (t *logTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	buf, gen, _ := t.snapshot()
	w, _ := m.contentSize()
	if t.v.searching {
		return t.v.key(k, buf, w, gen)
	}
	switch k.String() {
	case "f", "end", "G":
		t.v.follow = !t.v.follow || k.String() != "f"
		return true, nil
	case "t":
		t.timestamps = !t.timestamps
		t.start(m)
		return true, nil
	case "p":
		t.previous = !t.previous
		t.start(m)
		return true, nil
	case "c":
		return true, t.pickContainer(m)
	case "r", "ctrl+r":
		t.start(m)
		return true, nil
	case "ctrl+l":
		t.clear()
		return true, nil
	case "s":
		return true, m.openShell(t.ns, t.pod, t.containers, t.container)
	}
	return t.v.key(k, buf, w, gen)
}

func (t *logTab) hints(m *Model) []string {
	if t.v.searching {
		return []string{keyHint("enter", "find"), keyHint("esc", "cancel")}
	}
	h := []string{keyHint("f", "follow"), keyHint("t", "timestamps"), keyHint("p", "previous")}
	if len(t.containers) > 1 {
		h = append(h, keyHint("c", "container"))
	}
	return append(h, keyHint("/", "search"), keyHint("w", "wrap"), keyHint("r", "restart"))
}

func (t *logTab) lines(m *Model, w, h int, focused bool) []string {
	buf, gen, state := t.snapshot()
	t.buttons = nil
	if len(t.containers) > 1 {
		t.buttons = append(t.buttons, button{label: "container: " + t.container + " ▾", act: func(m *Model) tea.Cmd { return t.pickContainer(m) }})
	}
	t.buttons = append(t.buttons,
		button{label: "follow", on: t.v.follow, act: func(m *Model) tea.Cmd { t.v.follow = !t.v.follow; return nil }},
		button{label: "timestamps", on: t.timestamps, act: func(m *Model) tea.Cmd { t.timestamps = !t.timestamps; t.start(m); return nil }},
		button{label: "previous", on: t.previous, act: func(m *Model) tea.Cmd { t.previous = !t.previous; t.start(m); return nil }},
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
	switch state {
	case "":
		if t.previous {
			bar += "  " + styleDim.Render("previous container")
		} else {
			bar += "  " + styleOK.Render("● streaming")
		}
	case "ended":
		bar += "  " + styleDim.Render("stream ended · r to restart")
	default:
		bar += "  " + styleErr.Render("⚠ "+firstLine(state))
	}
	out := []string{fit(bar, w)}
	if len(buf) == 0 {
		if state == "" {
			out = append(out, styleDim.Render(" waiting for logs…"))
		} else if state == "ended" {
			out = append(out, styleDim.Render(" no logs"))
		}
		return out
	}
	return append(out, t.v.render(buf, w, h-1, gen, nil)...)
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
