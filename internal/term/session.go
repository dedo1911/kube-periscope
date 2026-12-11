// Package term keeps a virtual terminal screen (charmbracelet cvt) for a
// remote interactive program, such as a shell exec'd into a container, so it
// can be drawn inside a tab, with scrollback.
//
// The program itself is started by a Runner, which receives the input to send
// and the writer for the output, and blocks until the program ends.
package term

import (
	"io"
	"strings"
	"sync"

	vt "charm.land/cvt"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// ScrollbackLines is how many lines of history each session keeps.
const ScrollbackLines = 10000

// Runner runs the remote program until it exits. Resize notifications are
// delivered through the session's Resize hook.
type Runner func(stdin io.Reader, stdout io.Writer) error

// Modes are the terminal modes requested by the remote program that change
// how input must be encoded.
type Modes struct {
	AppCursor      bool // DECCKM: arrows send ESC O x
	BracketedPaste bool // 2004
	MouseX10       bool // 9: presses only
	MouseNormal    bool // 1000: press/release
	MouseButton    bool // 1002: + motion while a button is held
	MouseAny       bool // 1003: + all motion
	MouseSgr       bool // 1006: SGR encoding
}

// Mouse reports whether the program wants mouse events at all.
func (m Modes) Mouse() bool {
	return m.MouseX10 || m.MouseNormal || m.MouseButton || m.MouseAny
}

// Session is one remote program shown in a tab.
type Session struct {
	ID int

	// mu guards the fields below and the emulator. Never wait for it in
	// drain: the emulator blocks inside Write until its replies are read.
	mu      sync.Mutex
	emu     *vt.Emulator
	cols    int
	rows    int
	running bool
	exitErr error
	modes   Modes
	title   string
	scroll  int
	lastSB  int
	closed  bool

	run      Runner
	onResize func(cols, rows int)
	notify   func()

	in *io.PipeWriter // input of the current run
}

// New prepares a session; Start runs it. notify is called (it must not
// block) whenever the screen changes; onResize is called with the new size
// when the tab is resized.
func New(id, cols, rows int, run Runner, onResize func(cols, rows int), notify func()) *Session {
	s := &Session{ID: id, run: run, onResize: onResize, notify: notify}
	s.cols, s.rows = max(cols, 2), max(rows, 2)
	s.emu = s.newEmulator(s.cols, s.rows)
	return s
}

// Start runs the program for the first time.
func (s *Session) Start() { s.start() }

func (s *Session) newEmulator(cols, rows int) *vt.Emulator {
	emu := vt.NewEmulator(cols, rows)
	emu.SetScrollbackSize(ScrollbackLines)
	emu.SetCallbacks(vt.Callbacks{
		Title:       func(t string) { s.title = t },
		EnableMode:  func(m ansi.Mode) { s.setMode(m, true) },
		DisableMode: func(m ansi.Mode) { s.setMode(m, false) },
	})
	go s.drain(emu)
	return emu
}

func (s *Session) setMode(m ansi.Mode, on bool) {
	switch m {
	case ansi.ModeCursorKeys:
		s.modes.AppCursor = on
	case ansi.ModeBracketedPaste:
		s.modes.BracketedPaste = on
	case ansi.ModeMouseX10:
		s.modes.MouseX10 = on
	case ansi.ModeMouseNormal:
		s.modes.MouseNormal = on
	case ansi.ModeMouseButtonEvent:
		s.modes.MouseButton = on
	case ansi.ModeMouseAnyEvent:
		s.modes.MouseAny = on
	case ansi.ModeMouseExtSgr:
		s.modes.MouseSgr = on
	}
}

// drain forwards the emulator's replies (cursor position reports, device
// attributes, ...) to the remote program.
func (s *Session) drain(emu *vt.Emulator) {
	buf := make([]byte, 4096)
	for {
		n, err := emu.Read(buf)
		if n > 0 {
			s.mu.Lock()
			in := s.in
			s.mu.Unlock()
			if in != nil {
				go func(b []byte) { _, _ = in.Write(b) }(append([]byte(nil), buf[:n]...))
			}
		}
		if err != nil {
			return
		}
	}
}

// screenWriter feeds the remote output into the emulator.
type screenWriter struct{ s *Session }

func (w screenWriter) Write(p []byte) (int, error) {
	w.s.mu.Lock()
	if !w.s.closed {
		_, _ = w.s.emu.Write(p)
	}
	w.s.mu.Unlock()
	w.s.notify()
	return len(p), nil
}

func (s *Session) start() {
	pr, pw := io.Pipe()
	s.mu.Lock()
	s.in = pw
	s.running = true
	s.exitErr = nil
	s.mu.Unlock()
	go func() {
		err := s.run(pr, screenWriter{s})
		_ = pr.Close()
		s.mu.Lock()
		s.running = false
		s.exitErr = err
		if s.in == pw {
			s.in = nil
		}
		s.mu.Unlock()
		s.notify()
	}()
}

// Write sends user input to the program and jumps back to the live output.
func (s *Session) Write(p []byte) {
	s.mu.Lock()
	in := s.in
	s.scroll = 0
	s.mu.Unlock()
	if in != nil {
		// The pipe blocks until the program reads: never block the UI.
		go func() { _, _ = in.Write(p) }()
	}
}

// Resize changes the virtual screen and tells the program.
func (s *Session) Resize(cols, rows int) {
	cols, rows = max(cols, 2), max(rows, 2)
	s.mu.Lock()
	if cols == s.cols && rows == s.rows {
		s.mu.Unlock()
		return
	}
	s.cols, s.rows = cols, rows
	s.emu.Resize(cols, rows)
	s.mu.Unlock()
	if s.onResize != nil {
		s.onResize(cols, rows)
	}
}

// Size returns the current screen size.
func (s *Session) Size() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cols, s.rows
}

// Exited reports whether the program has ended, with its error.
func (s *Session) Exited() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.running, s.exitErr
}

// Restart runs the program again in the same tab, if it has ended. The
// previous output stays in the scrollback.
func (s *Session) Restart() {
	s.mu.Lock()
	if s.running || s.closed {
		s.mu.Unlock()
		return
	}
	_, _ = s.emu.WriteString("\x1b[?1049l\x1b[!p\x1b[0m\r\n")
	s.modes, s.title, s.scroll = Modes{}, "", 0
	s.mu.Unlock()
	s.start()
}

// Close stops sending input (the runner sees EOF) and frees the emulator.
// The caller cancels the runner's context to end the program.
func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	in := s.in
	s.in = nil
	s.mu.Unlock()
	if in != nil {
		_ = in.Close()
	}
	_ = s.emu.Close()
}

// Title is the window title set by the remote program (may be empty).
func (s *Session) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// Modes returns the input-related modes requested by the remote program.
func (s *Session) Modes() Modes {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.modes
}

// AltScreen reports whether a full-screen program is on the alternate screen.
func (s *Session) AltScreen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu.IsAltScreen()
}

// ScrollBy moves the view n lines back in history (negative: forward).
func (s *Session) ScrollBy(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emu.IsAltScreen() {
		s.scroll = 0
		return
	}
	s.scroll = min(max(s.scroll+n, 0), s.emu.ScrollbackLen())
}

// ScrollToTop shows the oldest line of history.
func (s *Session) ScrollToTop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.emu.IsAltScreen() {
		s.scroll = s.emu.ScrollbackLen()
	}
}

// ScrollReset goes back to the live output.
func (s *Session) ScrollReset() {
	s.mu.Lock()
	s.scroll = 0
	s.mu.Unlock()
}

// ScrollPos returns how many lines the view is scrolled back and the history
// length.
func (s *Session) ScrollPos() (offset, total int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scroll, s.emu.ScrollbackLen()
}

// Render draws the visible part of the terminal as width x height lines of
// ANSI text. When showCursor is true the cursor is drawn in reverse video.
func (s *Session) Render(width, height int, showCursor bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	emu := s.emu

	sb := 0
	if emu.IsAltScreen() {
		s.scroll = 0
	} else {
		sb = emu.ScrollbackLen()
	}
	if s.scroll > 0 && sb > s.lastSB {
		s.scroll += sb - s.lastSB
	}
	s.lastSB = sb
	s.scroll = min(s.scroll, sb)

	cur := emu.CursorPosition()
	curVisible := showCursor && s.scroll == 0 && !emu.CursorHidden()
	top := sb - s.scroll

	var out strings.Builder
	for row := range height {
		if row > 0 {
			out.WriteByte('\n')
		}
		li := top + row
		screenY := li - sb
		var last uv.Style
		first := true
		lineW := 0
		for x := 0; lineW < width; x++ {
			var c *uv.Cell
			if li < sb {
				c = emu.ScrollbackCellAt(x, li)
			} else if x < s.cols && screenY < s.rows {
				c = emu.CellAt(x, screenY)
			}
			if c == nil {
				break
			}
			if c.Width == 0 {
				continue
			}
			if lineW+c.Width > width {
				break
			}
			st := c.Style
			if curVisible && screenY == cur.Y && x == cur.X {
				st.Attrs ^= uv.AttrReverse
			}
			if first || !st.Equal(&last) {
				out.WriteString(ansi.ResetStyle)
				if !st.IsZero() {
					out.WriteString(st.String())
				}
				last, first = st, false
			}
			if c.Content == "" {
				out.WriteString(strings.Repeat(" ", c.Width))
			} else {
				out.WriteString(c.Content)
			}
			lineW += c.Width
		}
		out.WriteString(ansi.ResetStyle)
		if lineW < width {
			out.WriteString(strings.Repeat(" ", width-lineW))
		}
	}
	return out.String()
}
