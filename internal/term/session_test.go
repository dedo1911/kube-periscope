package term

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func wait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func TestInputKeepsItsOrder(t *testing.T) {
	const n = 500
	got := make(chan []byte, 1)
	s := New(1, 80, 24, func(in io.Reader, _ io.Writer) error {
		b, _ := io.ReadAll(in)
		got <- b
		return nil
	}, nil, func() {})
	s.Start()
	var want []byte
	for i := range n {
		b := []byte{byte('0' + i%75)}
		s.Write(b)
		want = append(want, b[0])
		b[0] = '!' // the caller may reuse its buffer
	}
	s.Close() // what was typed before closing is still sent
	select {
	case b := <-got:
		if !bytes.Equal(b, want) {
			t.Errorf("sent %s\n got %s", want, b)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout")
	}
}

func TestSessionOutputAndRestart(t *testing.T) {
	runs := 0
	s := New(1, 20, 4, func(_ io.Reader, out io.Writer) error {
		runs++
		io.WriteString(out, "\x1b]0;title\x07\x1b[?1h\x1b[31mred\x1b[0m text")
		return errors.New("boom")
	}, nil, func() {})
	s.Start()
	exited := func() bool { e, _ := s.Exited(); return e }
	wait(t, "exit", exited)
	if _, err := s.Exited(); err == nil || err.Error() != "boom" {
		t.Errorf("err = %v", err)
	}
	if out := s.Render(20, 4, false); !strings.Contains(out, "red") || len(strings.Split(out, "\n")) != 4 {
		t.Errorf("render: %q", out)
	}
	if s.Title() != "title" || !s.Modes().AppCursor {
		t.Errorf("title %q modes %+v", s.Title(), s.Modes())
	}
	s.Write([]byte("ignored")) // the program ended: no panic, no block
	s.Restart()
	wait(t, "second exit", func() bool { return exited() && runs == 2 })
	s.Close()
	s.Close()
	s.Restart()
	if runs != 2 {
		t.Error("a closed session restarted")
	}
}

func TestScrollback(t *testing.T) {
	s := New(1, 20, 3, func(_ io.Reader, out io.Writer) error {
		for i := range 10 {
			io.WriteString(out, string(rune('a'+i))+"\r\n")
		}
		return nil
	}, nil, func() {})
	s.Start()
	wait(t, "exit", func() bool { e, _ := s.Exited(); return e })
	s.ScrollToTop()
	if off, total := s.ScrollPos(); off == 0 || off != total {
		t.Errorf("scrolled %d of %d", off, total)
	}
	if out := s.Render(20, 3, true); !strings.HasPrefix(strings.TrimLeft(out, "\x1b[m0"), "a") {
		t.Errorf("top is %q", out)
	}
	s.ScrollBy(-1000)
	if off, _ := s.ScrollPos(); off != 0 {
		t.Errorf("offset %d", off)
	}
}

func TestResize(t *testing.T) {
	var w, h int
	s := New(1, 80, 24, func(io.Reader, io.Writer) error { return nil }, func(c, r int) { w, h = c, r }, func() {})
	s.Resize(100, 1)
	if w != 100 || h != 2 {
		t.Errorf("%dx%d", w, h)
	}
	if c, r := s.Size(); c != 100 || r != 2 {
		t.Errorf("%dx%d", c, r)
	}
}
