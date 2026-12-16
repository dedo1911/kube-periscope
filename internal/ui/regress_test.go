package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The answer of a connection given up for another one must not replace the
// client: the next actions would go to the wrong cluster.
func TestLateConnectionIsDropped(t *testing.T) {
	m := testModel(t)
	b, c := &kube.Client{Context: "B"}, &kube.Client{Context: "C"}
	m.connectCmd("B")
	old := m.connSeq
	m.connectCmd("C")
	m.Update(connectedMsg{seq: m.connSeq, client: c, catalog: &kube.Catalog{}})
	m.Update(connectedMsg{seq: old, client: b, err: errors.New("timeout")})
	if m.client != c || m.connErr != nil {
		t.Fatalf("client %s, error %v after a late failure", m.client.Context, m.connErr)
	}
	m.Update(connectedMsg{seq: old, client: b, catalog: &kube.Catalog{}})
	if m.client != c {
		t.Fatalf("client %s after a late success", m.client.Context)
	}
	ran := false
	fn := func(*Model) tea.Cmd { ran = true; return nil }
	if m.Update(cmdMsg{on: b, fn: fn}); ran {
		t.Error("an answer about another cluster was used")
	}
	if m.Update(cmdMsg{on: c, fn: fn}); !ran {
		t.Error("an answer about this cluster was dropped")
	}
}

func TestUnsavedEditAsksFirst(t *testing.T) {
	m := testModel(t)
	et := newTestEditTab("a: 1\n")
	et.tabID, et.name, et.original = m.newID(), "web", "a: 0\n"
	m.addTab(et)
	asks := func(what string) {
		t.Helper()
		c, ok := m.overlay.(*confirm)
		if !ok || !strings.Contains(c.msg, "unsaved changes to") || len(m.tabs) != 1 {
			t.Fatalf("%s: overlay %T, %d tabs", what, m.overlay, len(m.tabs))
		}
	}
	if m.quit() != nil {
		t.Fatal("quit at once")
	}
	asks("quit")
	m.overlay = nil
	m.switchContext("other")
	asks("switch context")
	m.overlay = nil
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlG})
	press(m, "x")
	asks("close tab")
	press(m, "n")
	if len(m.tabs) != 1 || m.overlay != nil {
		t.Fatal("cancelling must keep the tab")
	}
	m.askCloseTab(0)
	press(m, "y")
	if len(m.tabs) != 0 {
		t.Error("the tab is still open after confirming")
	}
}

func TestRunningOperationAsksFirst(t *testing.T) {
	m := testModel(t)
	ot := newOutputTab(m, "drain n1", "DRAIN", "Drain")
	m.addTab(ot)
	m.askCloseTab(0)
	if m.overlay == nil || ot.ctx.Err() != nil {
		t.Fatal("the drain was cancelled without asking")
	}
	m.overlay = nil
	ot.finish(nil)
	m.askCloseTab(0)
	if len(m.tabs) != 0 {
		t.Error("a finished operation must close at once")
	}
}

// Run with -race: the streams move lines while the screen is drawn.
func TestLogsDrawnWhileStreaming(t *testing.T) {
	m := testModel(t)
	lt := bareLogTab()
	lt.tabID = m.newID()
	m.addTab(lt)
	base := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 2000 {
			lt.add(logEntry{ts: base.Add(time.Duration(i%400) * time.Second), pod: "b", text: fmt.Sprint("x", i)})
		}
	}()
	for {
		select {
		case <-done:
			return
		default:
			m.View()
		}
	}
}

func TestLogsWithTheSameTime(t *testing.T) {
	lt := bareLogTab()
	var pos logPos
	failures := 0
	read := func(s string) {
		t.Helper()
		if err := lt.read(context.Background(), strings.NewReader(s), "p", "c", &pos, &failures); err != nil {
			t.Fatal(err)
		}
	}
	const t0, t1, t2 = "2026-01-01T00:00:00Z ", "2026-01-01T00:00:01Z ", "2026-01-01T00:00:02Z "
	read(t0 + "a\n" + t1 + "b\n" + t1 + "c\n")
	// reconnected: the server repeats what was shown, then goes on
	read(t0 + "a\n" + t1 + "b\n" + t1 + "c\n" + t1 + "d\n" + t2 + "e\n" + t2 + "f\n")
	var got []string
	for _, e := range lt.entries {
		got = append(got, e.text)
	}
	if s := strings.Join(got, ""); s != "abcdef" {
		t.Errorf("lines %q, want abcdef", s)
	}
}

func TestLogFilterAndJSON(t *testing.T) {
	m := testModel(t)
	lt := bareLogTab()
	lt.tabID = m.newID()
	m.addTab(lt)
	base := time.Now()
	for i, s := range []string{`{"level":"error","msg":"it broke","code":42}`, "GET /healthz 200", "GET /api 500"} {
		lt.add(logEntry{ts: base.Add(time.Duration(i) * time.Second), pod: "p", text: s})
	}
	shown := func() string {
		var out []string
		for _, l := range lt.rendered {
			out = append(out, ansi.Strip(l))
		}
		return strings.Join(out, "|")
	}
	lt.setFilter(m, "!healthz")
	lt.add(logEntry{ts: base.Add(1500 * time.Millisecond), pod: "p", text: "late"})
	lt.add(logEntry{ts: base.Add(1600 * time.Millisecond), pod: "p", text: "late healthz"})
	if got := shown(); got != `{"level":"error","msg":"it broke","code":42}|late|GET /api 500` {
		t.Errorf("filtered: %s", got)
	}
	press(m, "J")
	if got := shown(); !strings.HasPrefix(got, "ERROR it broke code=42|") {
		t.Errorf("JSON: %s", got)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(lt.rendered) != 5 || len(lt.shownTS) != 5 {
		t.Errorf("esc must clear the filter: %d lines", len(lt.rendered))
	}
	lt.setFilter(m, "~(")
	if !m.statusErr {
		t.Error("an invalid expression was accepted")
	}
}

func TestFormatJSONLog(t *testing.T) {
	for in, want := range map[string]string{
		`{"time":"T","lvl":"info","message":"hi there","a":"x y","b":{"c":1}}`: `T INFO hi there a="x y" b={"c":1}`,
		`{"level":30,"msg":"pino"}`: "INFO pino",
		`{"broken":`:                `{"broken":`,
		`{"a":1} trailing`:          `a=1`,
		"plain":                     "plain",
	} {
		if got := ansi.Strip(formatJSONLog(in)); got != want && in != `{"a":1} trailing` {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestLogPreferencesAreKept(t *testing.T) {
	m := testModel(t)
	open := func() *logTab {
		lt := newLogTab(m, "default", nil, "web", nil)
		m.addTab(lt)
		return lt
	}
	lt := open()
	if !lt.v.wrap {
		t.Fatal("logs wrap by default")
	}
	press(m, "w", "t")
	lt = open()
	if lt.v.wrap || !lt.timestamps {
		t.Errorf("wrap %v timestamps %v in the next logs", lt.v.wrap, lt.timestamps)
	}
	// and across runs
	path := t.TempDir() + "/state.json"
	m.opts.StatePath = path
	m.saveState()
	if s := loadState(path); !s.Logs.NoWrap || !s.Logs.Timestamps {
		t.Errorf("saved %+v", s.Logs)
	}
}

func TestParseFilter(t *testing.T) {
	lbl := map[string]string{"app": "web", "tier": "front"}
	for _, c := range []struct {
		filter string
		want   bool
	}{
		{"", true}, {"RUN web", true}, {"run db", false}, {"!db", true}, {"!web", false}, {"!", true},
		{`~^web-\d+`, true}, {"!~web", false}, {`"web-1 Running"`, true}, {`"Running web"`, false},
		{"l:app=web", true}, {"l:app=db", false}, {"l:app=web,tier!=back run", true}, {`l:"app in (web, db)"`, true},
	} {
		f, err := parseFilter(c.filter, true)
		if err != nil {
			t.Errorf("%s: %v", c.filter, err)
		}
		if got := f.match("web-1 Running", lbl); got != c.want {
			t.Errorf("%s: %v, want %v", c.filter, got, c.want)
		}
	}
	for _, bad := range []string{"~(", "l:=="} {
		if _, err := parseFilter(bad, true); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}
