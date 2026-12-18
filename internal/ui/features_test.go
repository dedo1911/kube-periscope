package ui

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

var (
	secretsRes  = kube.Resource{Version: "v1", Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: []string{"get", "list", "update", "delete"}}
	deploysRes  = kube.Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"get", "list", "update", "patch", "delete"}}
	cronjobsRes = kube.Resource{Group: "batch", Version: "v1", Name: "cronjobs", Kind: "CronJob", Namespaced: true, Verbs: []string{"get", "list", "update", "patch", "delete"}}
)

func actionKeys(m *Model, r kube.Resource) map[string]string {
	out := map[string]string{}
	for _, a := range actionsFor(m, r, kube.Row{Name: "x", Namespace: "default"}) {
		out[a.keys[0]] = a.id
	}
	return out
}

func TestNewActions(t *testing.T) {
	m := testModel(t)
	for _, c := range []struct {
		r    kube.Resource
		want map[string]string
	}{
		{podsRes, map[string]string{"b": "debug", "v": "events", "r": "related", "ctrl+y": "copy", "l": "logs"}},
		{nodesResource, map[string]string{"D": "drain", "s": "node-shell", "C": "cordon", "U": "uncordon"}},
		{secretsRes, map[string]string{"D": "decode"}},
		{deploysRes, map[string]string{"h": "history", "R": "restart", "b": "debug"}},
		{cronjobsRes, map[string]string{"t": "trigger", "S": "suspend", "U": "resume"}},
	} {
		got := actionKeys(m, c.r)
		for k, id := range c.want {
			if got[k] != id {
				t.Errorf("%s: key %s → %q, want %q (all: %v)", c.r.Kind, k, got[k], id, got)
			}
		}
	}
	if got := actionKeys(m, podsRes); got["D"] != "" || got["h"] != "" {
		t.Errorf("pods have node or rollout actions: %v", got)
	}
}

func TestConfigKeysAndTheme(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	os.WriteFile(path, []byte(`
theme:
  name: light
  accent: "#ff8800"
keys:
  logs: L
  delete: none
  quit: ctrl+q
debugImage: nicolaka/netshoot
confirmApply: false
editorKeys: micro
`), 0o600)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	defer applyTheme(Themes["default"])
	m := New(Options{Config: cfg})
	if colAccent != lipgloss.Color("#ff8800") || colOK != Themes["light"].OK {
		t.Errorf("theme not applied: accent %v ok %v", colAccent, colOK)
	}
	if m.cfg.debugImage() != "nicolaka/netshoot" || m.cfg.confirmApply() || m.cfg.nodeShellNamespace() != "default" {
		t.Errorf("config = %+v", m.cfg)
	}
	if k := m.newEditor().Keymap(); k != editor.MicroKeys {
		t.Errorf("editor keys = %v, want micro", k)
	}
	keys := actionKeys(m, podsRes)
	if keys["L"] != "logs" || keys["l"] != "" {
		t.Errorf("logs not moved to L: %v", keys)
	}
	if keys["ctrl+d"] == "delete" {
		t.Error("delete still bound")
	}
	if a := findAction(m, podsRes, kube.Row{Name: "x"}, ""); a != nil {
		t.Errorf("an action without key matched the empty key: %s", a.label)
	}
	if m.keys.globalKey("ctrl+q") != "q" || m.keys.globalKey("q") != "" || m.keys.globalKey("c") != "c" {
		t.Error("global key remapping")
	}

	// errors: unknown theme, unknown command, unknown field
	for _, bad := range []string{"theme: {name: neon}", "keys: {frobnicate: x}", "colour: red", "editorKeys: emacs"} {
		os.WriteFile(path, []byte(bad), 0o600)
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("config %q accepted", bad)
		}
	}
	// a missing file is an empty configuration
	if cfg, err := LoadConfig(filepath.Join(dir, "none.yaml")); err != nil || cfg == nil {
		t.Errorf("missing config: %v", err)
	}
}

func TestConfigPath(t *testing.T) {
	t.Setenv("KSCOPE_CONFIG", "")
	t.Setenv("KSCOPE_STATE", "/elsewhere/state.json")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := ConfigPath(); got != filepath.Join(dir, "kscope", "config.yaml") {
		t.Errorf("ConfigPath = %s", got)
	}
	t.Setenv("KSCOPE_CONFIG", "/x/c.yaml")
	if got := ConfigPath(); got != "/x/c.yaml" {
		t.Errorf("ConfigPath with KSCOPE_CONFIG = %s", got)
	}
}

func TestPermissionsDisableActions(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	m.client.Perms.Set(kube.AccessFor("delete", podsRes, "", "default"), false)
	m.client.Perms.Set(kube.AccessFor("create", podsResource, "exec", "default"), true)

	// hints: allowed ones shown, forbidden ones hidden
	hints := ansi.Strip(strings.Join(m.activeTab().hints(m), " "))
	if strings.Contains(hints, "Delete") || !strings.Contains(hints, "Shell") {
		t.Errorf("hints = %s", hints)
	}
	// unknown permissions are queued, then asked for on the next update
	if len(m.permQueue) == 0 {
		t.Error("unknown permissions not queued")
	}
	m.Update(permsMsg{})
	if len(m.permQueue) != 0 {
		t.Error("queue not flushed")
	}

	l := m.activeTab().(*listTab)
	m.openActionMenu(l, -1, -1)
	mn := m.overlay.(*menu)
	for i, it := range mn.items {
		why := it.disabled(m)
		if (it.label == "Delete" || it.label == "Force delete…") != (why != "") {
			t.Errorf("%s: disabled %q", it.label, why)
		}
		if it.label == "Delete" {
			if !strings.Contains(why, "forbidden") {
				t.Errorf("reason = %q", why)
			}
			if done, _ := mn.choose(m, i); done || !strings.Contains(m.status, "forbidden") {
				t.Errorf("forbidden action ran (done=%v, status %q)", done, m.status)
			}
		}
	}
	// the key is refused too
	m.overlay = nil
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.overlay != nil || !strings.Contains(m.status, "forbidden") {
		t.Errorf("ctrl+d on a forbidden delete: overlay %T, status %q", m.overlay, m.status)
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := "kind: Deployment\nspec:\n  replicas: 1\n  image: web:1\n" + strings.Repeat("x: y\n", 10) + "tail: 1\n"
	b := "kind: Deployment\nspec:\n  replicas: 3\n  image: web:1\n" + strings.Repeat("x: y\n", 10) + "tail: 2\nnew: line\n"
	d := unifiedDiff(a, b, 2)
	got := strings.Join(d, "\n")
	for _, want := range []string{"@@ -1,5 +1,5 @@", "-  replicas: 1", "+  replicas: 3", "-tail: 1", "+tail: 2", "+new: line"} {
		if !strings.Contains(got, want) {
			t.Errorf("diff lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "@@ -"); n != 2 {
		t.Errorf("%d hunks, want 2:\n%s", n, got)
	}
	if add, del := diffStats(d); add != 3 || del != 2 {
		t.Errorf("stats +%d -%d", add, del)
	}
	if unifiedDiff(a, a, 3) != nil {
		t.Error("equal texts give a diff")
	}
	if d := unifiedDiff("", "a\nb\n", 3); len(d) != 3 || d[0] != "@@ -1,0 +1,2 @@" {
		t.Errorf("diff from empty = %q", d)
	}
}

func TestDiffView(t *testing.T) {
	m := testModel(t)
	applied := false
	m.overlay = newDiffView("Apply?", []string{"@@ -1 +1 @@", "-a", "+b"}, func(m *Model) tea.Cmd { applied = true; return nil })
	if !contains(screen(m), "+b") {
		t.Error("diff not drawn")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if !applied || m.overlay != nil {
		t.Errorf("y: applied=%v overlay=%T", applied, m.overlay)
	}
	m.overlay = newDiffView("Changes", []string{"-a", "+b"}, nil)
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
	if m.overlay == nil {
		t.Error("y closed a view-only diff")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.overlay != nil {
		t.Error("esc did not close the diff")
	}
}

func TestSecretFormat(t *testing.T) {
	vs := []kube.SecretValue{
		{Key: "blob", Binary: true, Size: 3},
		{Key: "config", Value: "a: 1\nb: 2\n", Size: 10},
		{Key: "password", Value: "hunter2", Size: 7},
	}
	hidden := strings.Join(formatSecret(vs, "Opaque", false), "\n")
	if strings.Contains(hidden, "hunter2") || strings.Contains(hidden, "a: 1") || !strings.Contains(hidden, "password: ••••••• # 7 bytes") {
		t.Errorf("hidden:\n%s", hidden)
	}
	shown := strings.Join(formatSecret(vs, "Opaque", true), "\n")
	for _, want := range []string{"password: hunter2", "config: |\n  a: 1\n  b: 2", "blob: # <binary, 3 bytes>", "# type: Opaque · 3 keys"} {
		if !strings.Contains(shown, want) {
			t.Errorf("revealed lacks %q:\n%s", want, shown)
		}
	}
	// the tab toggles with s
	m := testModel(t)
	st := &secretTab{tabID: m.newID(), res: secretsRes, ns: "default", name: "creds", v: newViewer()}
	m.addTab(st)
	st.loaded(secretMsg{tab: st.tabID, values: vs, typ: "Opaque"})
	if contains(screen(m), "hunter2") {
		t.Error("value shown before revealing")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	if !contains(screen(m), "hunter2") {
		t.Error("value not shown after s")
	}
}

func TestClipboardOSC52(t *testing.T) {
	var buf bytes.Buffer
	oldOut, oldTools := clipboardOut, clipboardTools
	defer func() { clipboardOut, clipboardTools = oldOut, oldTools }()
	clipboardOut = &buf
	clipboardTools = func() [][]string { return nil }
	t.Setenv("TMUX", "")
	t.Setenv("STY", "")
	how, err := copyToClipboard("hi")
	if err != nil || !strings.Contains(how, "OSC 52") {
		t.Fatalf("copy: %s %v", how, err)
	}
	if got := buf.String(); got != "\x1b]52;c;aGk=\x07" {
		t.Errorf("sequence = %q", got)
	}
	buf.Reset()
	t.Setenv("TMUX", "/tmp/tmux-1/default,1,0")
	copyToClipboard("hi")
	if !strings.HasPrefix(buf.String(), "\x1bPtmux;") {
		t.Errorf("tmux sequence = %q", buf.String())
	}

	// in a view: the lines matching the search
	buf.Reset()
	t.Setenv("TMUX", "")
	m := testModel(t)
	m.copyLines([]string{"error: a", "ok", "\x1b[31merror: b\x1b[0m"}, "error")
	if !strings.Contains(m.status, "2 lines matching error") {
		t.Errorf("status = %q", m.status)
	}
	if !strings.Contains(buf.String(), "ZXJyb3I6IGEKZXJyb3I6IGIK") { // "error: a\nerror: b\n"
		t.Errorf("copied %q", buf.String())
	}
}

func TestLogSaveAndKeys(t *testing.T) {
	m := testModel(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	lt := &logTab{tabID: m.newID(), ns: "default", name: "web", prefix: true, v: newViewer(), selected: map[string]bool{}}
	for _, e := range []logEntry{
		{ts: now, pod: "web-1", container: "app", text: "hello"},
		{ts: now.Add(time.Second), pod: "web-2", container: "app", text: "world"},
		{ts: now, pod: "web-2", text: "new pod web-2", note: true},
	} {
		lt.add(e)
	}
	m.addTab(lt)
	path := filepath.Join(t.TempDir(), "web.log")
	n, err := lt.save(path)
	if err != nil || n != 2 {
		t.Fatalf("save: %d %v", n, err)
	}
	raw, _ := os.ReadFile(path)
	want := "2026-01-02T03:04:05Z web-1/app hello\n2026-01-02T03:04:06Z web-2/app world\n"
	if string(raw) != want {
		t.Errorf("file:\n%s\nwant:\n%s", raw, want)
	}
	if _, err := lt.save(path); err == nil {
		t.Error("an existing file was overwritten")
	}
	// ctrl+s asks for the file name
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	p, ok := m.overlay.(*prompt)
	if !ok || !strings.HasPrefix(p.input.Value(), "web-") || !strings.Contains(p.title, "2 lines") {
		t.Fatalf("overlay %T", m.overlay)
	}
	m.overlay = nil
	// t toggles timestamps in the rendering
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("t")})
	if !contains(screen(m), "2026-01-02") {
		t.Error("timestamps not shown")
	}
	if expandHome("~/x") == "~/x" {
		t.Error("~ not expanded")
	}
}

func TestRelatedTab(t *testing.T) {
	m := testModel(t)
	rt := &relatedTab{tabID: m.newID(), res: deploysRes, ns: "default", name: "web", lastRow: -1}
	m.addTab(rt)
	rt.loaded(relatedMsg{tab: rt.tabID, items: []kube.Related{
		{Depth: 0, Res: deploysRes, Kind: "Deployment", Namespace: "default", Name: "web", Status: "1/2 ready"},
		{Depth: 1, Header: "owns"},
		{Depth: 2, Res: podsRes, Kind: "Pod", Namespace: "default", Name: "web-1", Status: "CrashLoopBackOff 0/1"},
		{Depth: 1, Header: "uses"},
		{Depth: 2, Kind: "Secret", Namespace: "default", Name: "gone", Missing: true, Status: "not found"},
	}})
	lines := screen(m)
	for _, want := range []string{"Deployment web", "↓ owns", "Pod web-1", "CrashLoopBackOff", "→ uses", "Secret gone"} {
		if !contains(lines, want) {
			t.Errorf("screen lacks %q", want)
		}
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if rt.cursor != 2 {
		t.Errorf("cursor = %d, want 2 (header skipped)", rt.cursor)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if rt.cursor != 4 {
		t.Errorf("cursor = %d, want 4", rt.cursor)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	if rt.cursor != 4 {
		t.Errorf("cursor moved past the end: %d", rt.cursor)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.status, "does not exist") {
		t.Errorf("enter on a missing object: status %q", m.status)
	}
	if !warnStatus("1/2 ready") || warnStatus("2/2 ready") || !badStatus("CrashLoopBackOff 0/1") {
		t.Error("status colors")
	}
}

func TestOutputTab(t *testing.T) {
	m := testModel(t)
	ot := newOutputTab(m, "drain n1", "DRAIN", "Drain · node/n1")
	m.addTab(ot)
	ot.Write([]byte("node n1 cordoned\n✓ default/web"))
	ot.Write([]byte("-1 evicted\n"))
	ot.Write([]byte("partial"))
	if lines, _ := ot.snapshot(); len(lines) != 2 || !strings.Contains(lines[1], "web-1 evicted") {
		t.Errorf("lines = %q", lines)
	}
	if !contains(screen(m), "running") {
		t.Error("not shown as running")
	}
	ot.finish(nil)
	if lines, _ := ot.snapshot(); len(lines) != 3 {
		t.Errorf("partial line lost: %q", lines)
	}
	if !contains(screen(m), "✓ done") || tabMode(ot) != "DRAIN" {
		t.Error("not shown as done")
	}
	m.closeTab(m.active)
	if ot.ctx.Err() == nil {
		t.Error("closing the tab does not cancel the operation")
	}
}

func TestDrainMessage(t *testing.T) {
	msg := drainMessage("n1", kube.DrainPlan{Evict: []string{"a/b", "a/c"}, Ignored: []string{"x/ds (DaemonSet)"}, Problems: []string{"a/lonely: not managed"}})
	for _, want := range []string{"Drain node n1?", "2 pods are evicted", "1 pod is left alone", "a/lonely: not managed"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if drainYes(kube.DrainPlan{}) != "Drain" || drainYes(kube.DrainPlan{Problems: []string{"x"}}) != "Drain anyway" {
		t.Error("confirm label")
	}
}

func TestRevisionPicker(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	revs := []kube.Revision{
		{Number: 3, Current: true, Created: time.Now().Add(-time.Hour), Images: []string{"web:3"}, Template: "image: web:3\n"},
		{Number: 2, Created: time.Now().Add(-48 * time.Hour), Images: []string{"web:2"}, Cause: "bump", Template: "image: web:2\n"},
	}
	m.pickRevision(deploysRes, kube.Row{Name: "web", Namespace: "default"}, revs)
	p, ok := m.overlay.(*picker)
	if !ok || len(p.items) != 2 || !strings.Contains(p.items[0], "● current") || !strings.Contains(p.items[1], "web:2  · bump") {
		t.Fatalf("picker = %+v", m.overlay)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	d, ok := m.overlay.(*diffView)
	if !ok || !strings.Contains(d.title, "revision 2") || d.onYes == nil || !strings.Contains(strings.Join(d.lines, "\n"), "-image: web:3\n+image: web:2") {
		t.Fatalf("overlay after picking = %T", m.overlay)
	}
}

func TestEventsTab(t *testing.T) {
	m := testModel(t)
	m.client = nil
	m.openEvents(podsRes, kube.Row{Name: "web-1", Namespace: "default", UID: "u1"})
	l, ok := m.activeTab().(*listTab)
	if !ok || !strings.Contains(l.fieldSel, "involvedObject.uid=u1") || l.title() != "events pod/web-1" {
		t.Fatalf("events tab = %+v", m.activeTab())
	}
	n := len(m.tabs)
	m.openEvents(podsRes, kube.Row{Name: "web-1", Namespace: "default", UID: "u1"})
	if len(m.tabs) != n {
		t.Error("a second tab was opened for the same events")
	}
	m.setNamespace("other")
	if l.ns != "default" {
		t.Errorf("the events of one object followed the namespace: %s", l.ns)
	}
}

func TestCleanLine(t *testing.T) {
	for in, want := range map[string]string{
		"plain": "plain",
		"Reading 25%\rReading 60%\rReading done.": "Reading done.",
		"Reading 95%\r":            "Reading 95%",
		"a\tb":                     "a    b",
		"bell\x07 and back\bspace": "bell and backspace",
		"\x1b[31mred\x1b[0m":       "\x1b[31mred\x1b[0m",
		"\x1b[2K\x1b[1Gprogress \x1b[32mok\x1b[0m": "progress \x1b[32mok\x1b[0m",
		"\x1b]0;title\x07text":                     "text",
		"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\": "link",
		"two\nlines":      "two lines",
		"\x1b7saved\x1b8": "saved",
		"c1\u0085control": "c1control",
	} {
		if got := cleanLine(in); got != want {
			t.Errorf("cleanLine(%q) = %q, want %q", in, got, want)
		}
	}
	if fit("a\rb", 3) != "b  " {
		t.Errorf("fit does not clean: %q", fit("a\rb", 3))
	}
}

// Progress output rewritten with carriage returns must stay inside the
// logs panel (it used to be drawn over the sidebar).
func TestLogLineWithCarriageReturns(t *testing.T) {
	m := testModel(t)
	lt := &logTab{tabID: m.newID(), ns: "default", name: "web", v: newViewer(), selected: map[string]bool{}}
	lt.v.wrap = true
	pr, pw := io.Pipe()
	go func() {
		pw.Write([]byte("(Reading database ... \r(Reading database ... 5%\r(Reading database ... 100%\r(Reading database ... 22069 files installed.)\n\x1b[2Kdone\n"))
		pw.Close()
	}()
	var last logPos
	failures := 0
	lt.ping = func() {}
	if err := lt.read(context.Background(), pr, "web-1", "app", &last, &failures); err != nil {
		t.Fatal(err)
	}
	m.addTab(lt)
	lines := screen(m)
	sw := m.sidebarWidth()
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != m.w {
			t.Errorf("line %d is %d cells wide, want %d: %q", i, w, m.w, l)
		}
		if i > 0 && i < len(lines)-1 && strings.Contains(ansi.Truncate(l, sw, ""), "Reading") {
			t.Errorf("log text drawn in the sidebar: %q", l)
		}
	}
	if !contains(lines, "(Reading database ... 22069 files installed.)") || !contains(lines, "done") {
		t.Errorf("screen:\n%s", strings.Join(lines, "\n"))
	}
}

func TestCleanLineCharset(t *testing.T) {
	if got := cleanLine("\x1b(Bplain\x1b=x"); got != "plainx" {
		t.Errorf("got %q", got)
	}
}
