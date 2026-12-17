package ui

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/term"
)

// cleanups tracks the work started when tabs close (deleting node shell
// pods), so that quitting waits for it.
var cleanups sync.WaitGroup

// starting holds the deletes of helper pods that no tab owns yet, for
// WaitCleanups: quitting while such a pod starts must not leave it running.
var starting struct {
	sync.Mutex
	next int
	del  map[int]func()
}

// trackStarting holds the delete of a starting helper pod until release is
// called, when a tab owns the pod or it was deleted.
func trackStarting(del func()) (release func()) {
	starting.Lock()
	defer starting.Unlock()
	if starting.del == nil {
		starting.del = map[int]func(){}
	}
	id := starting.next
	starting.next++
	starting.del[id] = del
	return func() {
		starting.Lock()
		delete(starting.del, id)
		starting.Unlock()
	}
}

// WaitCleanups deletes the helper pods still starting, and waits (at most d)
// for the cleanups of closed tabs.
func WaitCleanups(d time.Duration) {
	starting.Lock()
	for id, del := range starting.del {
		cleanups.Go(del)
		delete(starting.del, id)
	}
	starting.Unlock()
	done := make(chan struct{})
	go func() {
		cleanups.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// termTab is an interactive shell in a container.
type termTab struct {
	tabID     int
	ns, pod   string
	container string
	label     string // tab title
	box       string // panel title, instead of Shell · pod · container
	onClose   func() // run (in the background) when the tab closes
	sess      *term.Session
	sizes     *kube.SizeQueue
	mu        sync.Mutex // guards sizes and cancel, set by the runner
	cancel    context.CancelFunc
	scrolling bool
	mouseBtn  bool
}

func newTermTab(m *Model, ns, pod, container string) *termTab {
	return newTermTabWith(m, ns, pod, container, kube.ShellCommand, "sh "+pod, nil)
}

// newTermTabWith runs command in a container; onClose runs when the tab is
// closed (deleting a node shell's pod, ...).
func newTermTabWith(m *Model, ns, pod, container string, command []string, label string, onClose func()) *termTab {
	t := &termTab{tabID: m.newID(), ns: ns, pod: pod, container: container, label: label, onClose: onClose}
	w, h := m.contentSize()
	c := m.client
	run := func(stdin io.Reader, stdout io.Writer) error {
		ctx, cancel := context.WithCancel(context.Background())
		cols, rows := t.sess.Size()
		sizes := kube.NewSizeQueue(cols, rows)
		t.mu.Lock()
		t.cancel, t.sizes = cancel, sizes
		t.mu.Unlock()
		defer sizes.Close()
		defer cancel()
		err := c.Exec(ctx, ns, pod, container, command, stdin, stdout, sizes)
		if kube.ShellExit(err) {
			err = nil
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(stdout, "\r\n\x1b[31m%s\x1b[0m\r\n", err)
		}
		return err
	}
	t.sess = term.New(t.tabID, w, h, run, func(cols, rows int) {
		t.mu.Lock()
		q := t.sizes
		t.mu.Unlock()
		if q != nil {
			q.Push(cols, rows)
		}
	}, m.ping)
	t.sess.Start()
	return t
}

func (t *termTab) id() int { return t.tabID }

func (t *termTab) title() string { return t.label }

func (t *termTab) boxTitle(m *Model) string {
	s := t.box
	if s == "" {
		s = "Shell · " + t.pod + " · " + t.container
	}
	if title := t.sess.Title(); title != "" {
		s += " · " + title
	}
	if dead, _ := t.sess.Exited(); dead {
		s += " · exited"
	}
	return s
}

func (t *termTab) resize(w, h int) { t.sess.Resize(w, h) }

func (t *termTab) restart() {
	if dead, _ := t.sess.Exited(); dead {
		t.sess.Restart()
	}
}

func (t *termTab) close() {
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	t.sess.Close()
	if t.onClose != nil {
		cleanups.Add(1)
		go func() {
			defer cleanups.Done()
			t.onClose()
		}()
	}
}

// key is not used: shell keys are handled by Model.handleTermKey.
func (t *termTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) { return false, nil }

func (t *termTab) scrollKey(m *Model, k tea.KeyMsg) {
	_, rows := m.contentSize()
	s := t.sess
	switch k.String() {
	case "up", "k", "ctrl+p", "ctrl+y":
		s.ScrollBy(1)
	case "down", "j", "ctrl+n", "ctrl+e":
		s.ScrollBy(-1)
	case "pgup", "ctrl+b", "b":
		s.ScrollBy(rows - 1)
	case "pgdown", "ctrl+f", "f", " ":
		s.ScrollBy(-(rows - 1))
	case "home", "g":
		s.ScrollToTop()
	case "end", "G":
		s.ScrollReset()
	case "q", "esc", "enter", "ctrl+c", PrefixKey:
		s.ScrollReset()
		t.scrolling = false
	}
}

func (t *termTab) hints(m *Model) []string {
	if t.scrolling {
		return []string{keyHint("↑↓ pgup pgdn", "scroll"), keyHint("q", "back to live")}
	}
	if dead, _ := t.sess.Exited(); dead {
		return []string{keyHint("enter", "reconnect"), keyHint("x", "close tab")}
	}
	if m.prefix {
		return []string{keyHint("s", "sidebar"), keyHint("n/p", "next/prev tab"), keyHint("u", "scroll"),
			keyHint("x", "close"), keyHint("b", "hide sidebar"), keyHint("q", "quit")}
	}
	return []string{keyHint(PrefixKey, "commands"), keyHint(PrefixKey+" s", "sidebar"), keyHint("alt+1…9", "tabs")}
}

func (t *termTab) lines(m *Model, w, h int, focused bool) []string {
	s := t.sess.Render(w, h, focused && !t.scrolling)
	return splitLines(s)
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func (t *termTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	s := t.sess
	wheel := tea.MouseEvent(e).IsWheel()
	if dead, _ := s.Exited(); dead {
		return nil
	}
	cols, rows := s.Size()
	x, y = min(max(x, 0), cols-1), min(max(y, 0), rows-1)
	modes := s.Modes()
	if modes.Mouse() {
		if b := encodeMouse(e, x, y, modes, t.mouseBtn); b != nil {
			s.Write(b)
		}
		switch e.Action {
		case tea.MouseActionPress:
			if !wheel {
				t.mouseBtn = true
			}
		case tea.MouseActionRelease:
			t.mouseBtn = false
		}
		return nil
	}
	if !wheel {
		return nil
	}
	if s.AltScreen() {
		key := tea.KeyMsg{Type: tea.KeyUp}
		if e.Button == tea.MouseButtonWheelDown {
			key.Type = tea.KeyDown
		}
		b := keyBytes(key, modes.AppCursor, false)
		for range 3 {
			s.Write(b)
		}
		return nil
	}
	switch e.Button {
	case tea.MouseButtonWheelUp:
		s.ScrollBy(3)
	case tea.MouseButtonWheelDown:
		s.ScrollBy(-3)
	}
	return nil
}

// encodeMouse builds the xterm mouse report for e at cell (x, y), in SGR
// (1006) format when requested, otherwise in the legacy X10 format.
func encodeMouse(e tea.MouseMsg, x, y int, mode term.Modes, held bool) []byte {
	var b int
	switch e.Button {
	case tea.MouseButtonLeft:
		b = 0
	case tea.MouseButtonMiddle:
		b = 1
	case tea.MouseButtonRight:
		b = 2
	case tea.MouseButtonWheelUp:
		b = 64
	case tea.MouseButtonWheelDown:
		b = 65
	case tea.MouseButtonNone:
		b = 3
	default:
		return nil
	}
	switch e.Action {
	case tea.MouseActionMotion:
		if !mode.MouseAny && !(mode.MouseButton && held) {
			return nil
		}
		b += 32
	case tea.MouseActionRelease:
		if mode.MouseX10 && !mode.MouseNormal && !mode.MouseButton && !mode.MouseAny {
			return nil
		}
	}
	if e.Shift {
		b += 4
	}
	if e.Alt {
		b += 8
	}
	if e.Ctrl {
		b += 16
	}
	if mode.MouseSgr {
		final := 'M'
		if e.Action == tea.MouseActionRelease {
			final = 'm'
		}
		return fmt.Appendf(nil, "\x1b[<%d;%d;%d%c", b, x+1, y+1, final)
	}
	if e.Action == tea.MouseActionRelease {
		b = 3 | (b & (4 | 8 | 16))
	}
	if x > 222 || y > 222 {
		return nil
	}
	return []byte{0x1b, '[', 'M', byte(32 + b), byte(33 + x), byte(33 + y)}
}
