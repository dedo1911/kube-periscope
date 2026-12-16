package ui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func TestMarkAndDeleteSeveral(t *testing.T) {
	m := testModel(t)
	pod := func(n string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: "default"}}
	}
	_, dyn := fakeCluster(t, m, pod("a"), pod("b"), pod("c"))
	var rows []kube.Row
	for _, n := range []string{"a", "b", "c"} {
		rows = append(rows, kube.Row{Name: n, Namespace: "default", UID: "uid-" + n, Cells: []string{n}})
	}
	l := showList(m, podsRes, rows...)
	press(m, " ", " ") // marks a and b, the cursor goes down
	if len(l.markedRows()) != 2 || !contains(screen(m), "2 marked") {
		t.Fatalf("marked %v", l.marked)
	}
	press(m, "ctrl+d")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "default/a") || !strings.Contains(c.msg, "default/b") || strings.Contains(c.msg, "default/c") {
		t.Fatalf("overlay %+v", m.overlay)
	}
	press(m, "y")
	ot, ok := m.activeTab().(*outputTab)
	if !ok {
		t.Fatalf("tab %T", m.activeTab())
	}
	waitFor(t, "the end", func() bool { return ot.closeWarning() == "" })
	left, _ := dyn.Resource(podsRes.GVR()).Namespace("default").List(t.Context(), metav1.ListOptions{})
	if ot.err != nil || len(left.Items) != 1 || left.Items[0].GetName() != "c" {
		t.Errorf("err %v, left %d", ot.err, len(left.Items))
	}
	if len(l.marked) != 0 {
		t.Error("the marks stay after the action")
	}
}

func TestMarksFollowTheObject(t *testing.T) {
	m := testModel(t)
	l := showList(m, podsRes, kube.Row{Name: "db-0", UID: "1", Cells: []string{"db-0"}})
	l.toggleMark()
	// replaced by a new pod with the same name
	l.apply(kube.Update{Table: &kube.Table{Columns: []kube.Column{{Name: "Name"}}, Rows: []kube.Row{{Name: "db-0", UID: "2", Cells: []string{"db-0"}}}}})
	if len(l.marked) != 0 {
		t.Error("the mark moved to another object")
	}
	press(m, " ")
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if len(l.marked) != 0 {
		t.Error("esc must unmark")
	}
}

func TestListFilterByLabel(t *testing.T) {
	m := testModel(t)
	l := showList(m, podsRes, kube.Row{Name: "a", Cells: []string{"a"}, Labels: map[string]string{"app": "web"}}, kube.Row{Name: "b", Cells: []string{"b"}})
	l.filter.SetValue("l:app=web")
	if l.refresh(); len(l.rows) != 1 {
		t.Errorf("%d rows", len(l.rows))
	}
	l.filter.SetValue("~[")
	l.refresh()
	if !contains(screen(m), "not valid") || len(l.rows) != 2 {
		t.Error("an invalid expression must be reported")
	}
}

func TestRefreshHasOneTimer(t *testing.T) {
	m := testModel(t)
	m.client, m.promChecked = &kube.Client{Context: "x"}, true
	m.openOverview()
	d := m.activeTab().(*dashTab)
	if d.interval(m) != overviewInterval || !d.busy {
		t.Fatalf("interval %s, busy %v", d.interval(m), d.busy)
	}
	done := dashMsg{tab: d.id(), sections: []dashSection{{title: "x"}}}
	_, cmd := m.Update(done)
	if cmd == nil || d.busy {
		t.Fatal("the next refresh is not scheduled")
	}
	first := refreshMsg{d.id(), d.seq}
	d.fetch(m) // by hand, while the timer runs
	m.Update(done)
	if m.Update(first); d.busy {
		t.Error("the old timer still refreshes: the polling doubled")
	}
	if m.Update(refreshMsg{d.id(), d.seq}); !d.busy {
		t.Error("the timer does not refresh")
	}
	// another namespace while a fetch is running: its result is not shown
	m.setNamespace("other")
	if _, cmd := m.Update(dashMsg{tab: d.id(), sections: []dashSection{{title: "stale"}}}); cmd == nil || !d.busy || d.sections[0].title == "stale" {
		t.Error("the result for the old namespace was shown")
	}
	// an error does not stop it
	if _, cmd := m.Update(dashMsg{tab: d.id(), err: errors.New("boom")}); cmd == nil {
		t.Error("no refresh after an error")
	}
	if !contains(screen(m), "auto: 10s") {
		t.Error("the interval is not shown")
	}
	// off, and remembered
	press(m, "i")
	m.overlay.(*picker).onPick(m, "off")
	if m.state.Refresh["overview"] != 0 || d.interval(m) != 0 || schedule(m, d) != nil {
		t.Error("still refreshing")
	}
	m.overlay = nil
}

func TestMetricsRefreshAfterAnError(t *testing.T) {
	m := testModel(t)
	m.client, m.promChecked = &kube.Client{Context: "x"}, true
	m.openMetrics(podsRes, kube.Row{Name: "p", Namespace: "default"})
	mt := m.activeTab().(*metricsTab)
	if _, cmd := m.Update(metricsMsg{tab: mt.id(), err: errors.New("boom")}); cmd == nil || mt.busy {
		t.Error("the charts stop refreshing after an error")
	}
	if !contains(screen(m), "auto: 15s") {
		t.Error("the interval is not shown")
	}
}

func TestForwardReconnectsAndIsSaved(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Context: "ctx", Perms: &kube.Permissions{}}
	f := &forward{res: podsRes, ns: "default", name: "web-1", local: 8080, remote: 80}
	m.forwards = []*forward{f}
	f.seq = 1
	conn := &kube.Forward{LocalPort: 8080, Pod: "web-1"}
	m.Update(pfStartedMsg{f: f, seq: 1, conn: conn, owner: deploysRes, ownerName: "web"})
	if f.conn != conn || f.ownerName != "web" {
		t.Fatalf("%+v", f)
	}
	if !contains(screen(m), "localhost:8080") {
		t.Error("status")
	}
	_, cmd := m.Update(pfEndedMsg{f: f, conn: conn})
	if cmd == nil || f.conn != nil || f.tries != 1 {
		t.Fatalf("no retry: %+v", f)
	}
	m.openForwardsTab()
	if !contains(screen(m), "retrying") {
		t.Error("the list does not tell it is retrying")
	}
	m.snapshot()
	s := m.state.Contexts["ctx"].Forwards
	if len(s) != 1 || s[0].Local != 8080 || s[0].OwnerName != "web" || s[0].Resource != "pods" {
		t.Fatalf("saved %+v", s)
	}
	m.forwards = nil
	if m.restoreForwards("ctx"); len(m.forwards) != 1 || m.forwards[0].name != "web-1" {
		t.Errorf("restored %+v", m.forwards)
	}
	press(m, "d")
	if len(m.forwards) != 0 {
		t.Error("not stopped")
	}
	if m.Update(pfRetryMsg{f, f.seq}); f.seq != 2 {
		t.Error("a stopped forward connects again")
	}
}

func TestCustomCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	os.WriteFile(path, []byte(`commands:
  - name: Say
    key: z
    resources: [po]
    command: 'echo "$KIND $NAMESPACE/$NAME in $CONTEXT"'
    output: tab
`), 0o600)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	m := testModel(t)
	m.cfg = cfg
	m.client = &kube.Client{Context: "prod", Perms: &kube.Permissions{}}
	showList(m, podsResource, kube.Row{Name: "x$(echo pwned)", Namespace: "ns", Cells: []string{"x"}})
	press(m, "z")
	ot, ok := m.activeTab().(*outputTab)
	if !ok {
		t.Fatalf("tab %T, status %q", m.activeTab(), m.status)
	}
	waitFor(t, "the command", func() bool { return ot.closeWarning() == "" })
	if text, _ := ot.snapshot(); len(text) != 1 || text[0] != "Pod ns/x$(echo pwned) in prod" {
		t.Errorf("output %q", text)
	}
	m.client.ReadOnly = true
	if a := findAction(m, podsResource, kube.Row{Name: "x"}, "z"); m.denied(*a) == "" {
		t.Error("a command may change the cluster: not in read-only mode")
	}
	if len(m.customActions(deploysRes)) != 0 {
		t.Error("offered for other resources")
	}
	for _, bad := range []string{"commands: [{name: x}]", "commands: [{command: x}]", "commands: [{name: x, command: y, output: z}]"} {
		os.WriteFile(path, []byte(bad), 0o600)
		if _, err := LoadConfig(path); err == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
}

const argoApp = `{"metadata":{"name":"shop","namespace":"argocd"},
 "spec":{"project":"default","source":{"repoURL":"https://git.example.com/x","path":"shop"},"destination":{"server":"https://kubernetes.default.svc","namespace":"shop"},
  "syncPolicy":{"syncOptions":["ServerSideApply=true"],"retry":{"limit":3}}},
 "status":{"sync":{"status":"OutOfSync","revision":"0123456789012345678901234567890123456789"},"health":{"status":"Degraded"},
  "resources":[{"group":"apps","kind":"Deployment","namespace":"shop","name":"web","status":"OutOfSync","health":{"status":"Degraded"}},
   {"kind":"Service","namespace":"shop","name":"web","status":"Synced","health":{"status":"Healthy"}}]}}`

func TestArgoCD(t *testing.T) {
	app := unstr(t, argoApp)
	if why := argoWhy(app.Object); why != "Deployment/web" {
		t.Errorf("why = %q", why)
	}
	secs := argoAppSections(nil, kube.Resource{}, kube.Row{}, app.Object)
	if len(secs[1].lines) != 1 || !strings.Contains(secs[1].lines[0].text, "shop/web") || len(secs[2].lines) != 1 {
		t.Errorf("sections %+v", secs)
	}
	var p struct {
		Operation struct {
			Sync struct {
				Prune       bool
				SyncOptions []string
			}
			Retry struct{ Limit int }
		}
	}
	if err := json.Unmarshal(argoSyncPatch(app.Object, true, false), &p); err != nil {
		t.Fatal(err)
	}
	if o := p.Operation; !o.Sync.Prune || len(o.Sync.SyncOptions) != 1 || o.Retry.Limit != 3 {
		t.Errorf("patch %+v", p)
	}
	if err := json.Unmarshal(argoSyncPatch((&unstructured.Unstructured{Object: map[string]any{}}).Object, false, true), &p); err != nil {
		t.Error("an application without a policy:", err)
	}
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	keys := actionKeys(m, kube.Resource{Group: argoGroup, Version: "v1alpha1", Name: "applications", Kind: "Application", Namespaced: true, Verbs: []string{"get", "list", "patch"}})
	if len(keys) == 0 {
		t.Error("no actions")
	}
}

func TestFileTab(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	m.openFiles(kube.FilePlace{Namespace: "x", Pod: "p", Container: "c"}, "p", "/data", nil)
	ft := m.activeTab().(*fileTab)
	list := func(dir string, names ...string) {
		var fs []kube.File
		for _, n := range names {
			f := kube.File{Name: strings.TrimSuffix(n, "/"), Size: 2048, Mode: 0o644}
			if strings.HasSuffix(n, "/") {
				f.Mode |= os.ModeDir
			}
			fs = append(fs, f)
		}
		m.Update(filesMsg{tab: ft.id(), seq: ft.seq, dir: dir, files: fs})
	}
	list("/data", "a/", "b/", "f.txt")
	if s := screen(m); !contains(s, "b/") || !contains(s, "f.txt") || !contains(s, "/data") {
		t.Fatalf("%s", strings.Join(s, "\n"))
	}
	if ft.up() != nil {
		t.Error("went above the root of the claim")
	}
	press(m, "down")
	if r := ft.selected(); r == nil || r.Name != "b" {
		t.Fatalf("selected %+v", r)
	}
	ft.enter(m, "b")
	list("/data/b", "x")
	if ft.dir != "/data/b" {
		t.Fatal(ft.dir)
	}
	ft.up()
	list("/data", "a/", "b/", "f.txt")
	if r := ft.selected(); r == nil || r.Name != "b" {
		t.Errorf("after going up, selected %+v", r)
	}
	m.Update(filesMsg{tab: ft.id(), seq: ft.seq - 1, dir: "/old"})
	if ft.dir != "/data" {
		t.Error("an old listing was shown")
	}
	ft.transfer = &transfer{what: "uploading f", cancel: func() {}}
	if ft.closeWarning() == "" {
		t.Error("closing cancels the transfer: ask")
	}
	if s := previewText([]byte("a\x00b")); !strings.Contains(s, "binary") {
		t.Error(s)
	}
	if s := previewText([]byte("caffè")); s != "caffè" {
		t.Error(s)
	}
}

func TestExtensionsRegistry(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range extensions {
		if seen[e.key] || (e.load == nil) == (e.open == nil) || (e.group == "") == (e.has == nil) {
			t.Errorf("%s: wants one way to open and one to be detected", e.key)
		}
		seen[e.key] = true
	}
	m := testModel(t)
	m.linstor = &kube.ServiceRef{}
	if !m.viewAvailable("ext-linstor") || !m.viewAvailable("ext-certmanager") || m.viewAvailable("ext-argocd") {
		t.Error("detection")
	}
}

func TestHelpShowsTheLegalNotice(t *testing.T) {
	m := testModel(t)
	h := newHelp()
	h.offset = 1 << 20 // the end
	m.overlay = h
	if s := screen(m); !contains(s, "by Dario Emerson") || !contains(s, "AGPL") || !contains(s, "NO WARRANTY") {
		t.Error("the attribution is missing")
	}
}
