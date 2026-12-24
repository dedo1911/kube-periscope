package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/loki"
)

func crashingPod(name string) *corev1.Pod {
	return &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, UID: "u-" + "1", Labels: map[string]string{"app": "web"}},
		Spec:       corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app", Image: "web:1"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 7,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: metav1.Now()}}}}}}
}

func TestE2EPodOverview(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m, crashingPod("web-1"))
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "enter")
	d, ok := m.activeTab().(*dashTab)
	if !ok || d.obj == nil {
		t.Fatalf("enter opened %T", m.activeTab())
	}
	lines := screen(m)
	for _, want := range []string{"Diagnosis", "Container app: keeps crashing", "exit code 1", "Last output of web-1/app", "CrashLoopBackOff", "web:1", "n1", "OVERVIEW"} {
		if !contains(lines, want) {
			t.Errorf("lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	// enter again on the same pod goes back to its tab
	n := len(m.tabs)
	m.openObjectOverview(podsRes, kube.Row{Name: "web-1", Namespace: "default"})
	if len(m.tabs) != n {
		t.Error("a second overview of the same pod")
	}
	// the keys of the list work here too, d describes
	press(m, "ctrl+d")
	if c, ok := m.overlay.(*confirm); !ok || !strings.Contains(c.msg, "Delete pod/web-1") {
		t.Fatalf("ctrl+d: %T", m.overlay)
	}
	m.client.Config = &rest.Config{Host: "http://127.0.0.1:1"} // describe makes its own client
	press(m, "n", "d")
	if tt, ok := m.activeTab().(*textTab); !ok || tt.kind != kindDescribe {
		t.Errorf("d opened %T", m.activeTab())
	}
	// it is about one object: not restored
	m.catalog, m.connecting = &kube.Catalog{}, false
	m.snapshot()
	for _, st := range m.state.Contexts["fake"].Tabs {
		if strings.HasPrefix(st.View, "object:") {
			t.Errorf("saved: %+v", st)
		}
	}
}

func TestE2EWorkloadOverview(t *testing.T) {
	m := testModel(t)
	dep := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: appsv1.DeploymentSpec{Paused: true, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}}}
	_, _ = fakeCluster(t, m, dep, crashingPod("web-1"))
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "enter")
	d := m.activeTab().(*dashTab)
	if lines := screen(m); !contains(lines, "The rollout is paused") || !contains(lines, "keeps crashing") || !contains(lines, "Pods · 1") {
		t.Errorf("screen:\n%s", strings.Join(lines, "\n"))
	}
	for i, l := range d.flat {
		if len(l.keys) > 0 {
			d.cursor = i // the line of the pod
		}
	}
	if h := strings.Join(d.hints(m), " "); !strings.Contains(h, "logs of the pod") {
		t.Errorf("hints = %s", h)
	}
	press(m, "enter")
	if o := m.activeTab().(*dashTab); o.obj.row.Name != "web-1" {
		t.Errorf("enter on the pod opened %s", o.dashKey)
	}
	// z resumes a paused deployment
	m.active = 1
	m.activeTab().(*dashTab).cursor = -1
	for i, tb := range m.tabs {
		if tb == d {
			m.active = i
		}
	}
	press(m, "z")
	if c, ok := m.overlay.(*confirm); !ok || !strings.Contains(c.msg, "Resume the rollouts") {
		t.Fatalf("z: %T", m.overlay)
	}
	press(m, "y")
	if p, _ := m.client.Paused(context.Background(), "default", "web"); p {
		t.Error("still paused")
	}
}

func TestE2ETerminatingOverview(t *testing.T) {
	m := testModel(t)
	p := crashingPod("web-1")
	p.Finalizers = []string{"example.com/cleanup"}
	p.DeletionTimestamp = &metav1.Time{Time: time.Now().Add(-time.Hour)}
	_, dyn := fakeCluster(t, m, p)
	m.openObjectOverview(podsRes, kube.Row{Name: "web-1", Namespace: "default"})
	d := m.activeTab().(*dashTab)
	d.busy = false
	runCmd(m, d.fetch(m))
	lines := screen(m)
	if !contains(lines, "Stuck terminating") || !contains(lines, "held by example.com/cleanup") || !contains(lines, "Force delete") {
		t.Fatalf("screen:\n%s", strings.Join(lines, "\n"))
	}
	for i, l := range d.flat {
		if strings.Contains(l.text, "held by") {
			d.cursor = i
		}
	}
	press(m, "enter")
	if c, ok := m.overlay.(*confirm); !ok || !strings.Contains(c.msg, "example.com/cleanup") {
		t.Fatalf("overlay %T, status %q", m.overlay, m.status)
	}
	press(m, "y")
	u, err := dyn.Resource(podsRes.GVR()).Namespace("default").Get(context.Background(), "web-1", metav1.GetOptions{})
	if err != nil || len(u.GetFinalizers()) != 0 {
		t.Errorf("finalizers left: %v %v (status %q)", u.GetFinalizers(), err, m.status)
	}
	// nothing of it in read-only mode
	m.client.ReadOnly = true
	m.overlay = nil
	press(m, "enter")
	if m.overlay != nil || !strings.Contains(m.status, "read-only") {
		t.Errorf("read-only: overlay %T, status %q", m.overlay, m.status)
	}
}

func TestDashLinesWrapAndKeepTheirKeys(t *testing.T) {
	m := testModel(t)
	d := &dashTab{tabID: m.newID(), cursor: -1, opts: map[string]string{}, sections: []dashSection{{title: "S", lines: []dashLine{
		{text: strings.Repeat("word ", 60) + "end", wrap: true, act: func(*Model) tea.Cmd { return nil }, keys: []lineKey{{key: "Q"}}}}}}}
	m.addTab(d)
	if !contains(screen(m), "end") {
		t.Error("the end of a long line is cut")
	}
	acts := 0
	for _, l := range d.flat {
		if l.act != nil {
			acts++
			if len(l.keys) != 1 {
				t.Error("the keys of the line are lost")
			}
		}
	}
	if acts != 1 {
		t.Errorf("%d lines can be opened, want the first only", acts)
	}
}

func TestContextRules(t *testing.T) {
	cfg := &Config{Contexts: []ContextRule{
		{Match: "*prod*", ConfirmName: true, Color: "#b00020"}, {Match: "arn:aws:*/prod-?", ReadOnly: true, Color: "1"}}}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	for ctx, want := range map[string]ContextRule{
		"staging": {}, "": {}, "eu-PROD-1": {ConfirmName: true, Color: "#b00020"},
		"arn:aws:eks:eu:1:cluster/prod-1": {ConfirmName: true, ReadOnly: true, Color: "#b00020"},
	} {
		if got := cfg.contextRule(ctx); got != want {
			t.Errorf("%q: %+v, want %+v", ctx, got, want)
		}
	}
	if readableOn("#b00020") != "231" || readableOn("#ffff00") != "16" || readableOn("226") != "16" {
		t.Error("text on the color of the bar")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	for text, protected := range map[string]bool{
		"contexts:\n  - match: prod\n    readOnyl: true\n":     true, // a typo in a rule
		"contexts:\n  - {match: prod, color: red}\n":           true,
		"keys: {nope: x}\ncontexts: [{match: prod}]\n":         true,
		"theme: {name: neon}\n# contexts: nothing protected\n": false,
	} {
		os.WriteFile(path, []byte(text), 0o600)
		cfg, err := LoadConfig(path)
		if err == nil || cfg.contextRule("prod").ReadOnly != protected {
			t.Errorf("%q: read-only %v, want %v (%v)", text, cfg.contextRule("prod").ReadOnly, protected, err)
		}
	}
}

func TestE2EConfirmByName(t *testing.T) {
	m := testModel(t)
	m.cfg.Contexts = []ContextRule{{Match: "fa*", ConfirmName: true, Color: "196"}}
	p := crashingPod("web-1")
	_, dyn := fakeCluster(t, m, p)
	m.client.Perms.Set(kube.AccessFor("delete", podsRes, "", "default"), true)
	exists := func() bool {
		_, err := dyn.Resource(podsRes.GVR()).Namespace("default").Get(context.Background(), "web-1", metav1.GetOptions{})
		return err == nil
	}
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "ctrl+d")
	if _, ok := m.overlay.(*prompt); !ok || !contains(screen(m), "Type web-1 to confirm") {
		t.Fatalf("overlay %T", m.overlay)
	}
	press(m, "y", "enter")
	if !exists() || !strings.Contains(m.status, "not done") {
		t.Errorf("deleted with a y, status %q", m.status)
	}
	press(m, "ctrl+d", "w", "e", "b", "-", "1", "enter")
	if exists() {
		t.Errorf("not deleted after typing the name: %q", m.status)
	}
}

func TestReadOnlyContext(t *testing.T) {
	m := testModel(t)
	m.cfg.Contexts = []ContextRule{{Match: "prod", ReadOnly: true}}
	m.opts.Context = "prod"
	if !m.readOnly() || !contains(screen(m), "READ-ONLY") {
		t.Error("a protected context is not read-only")
	}
	m.client = &kube.Client{Context: "dev"}
	if m.readOnly() {
		t.Error("dev is read-only")
	}
}

func TestE2EEditSecretValues(t *testing.T) {
	m := testModel(t)
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "creds"}, Data: map[string][]byte{"password": []byte("hunter2"), "user": []byte("admin")}}
	cs, _ := fakeCluster(t, m, s)
	showList(m, secretsRes, kube.Row{Name: "creds", Namespace: "default", Cells: []string{"creds"}})
	press(m, "D", "e")
	et, ok := m.activeTab().(*editTab)
	if !ok || !et.decoded || !contains(screen(m), "password: hunter2") {
		t.Fatalf("e opened %T\n%s", m.activeTab(), strings.Join(screen(m), "\n"))
	}
	if et.modified() {
		t.Error("modified as soon as it is opened")
	}
	et.ed.SetText("password: \"12345\"\nuser: admin\nport: 5432\n")
	press(m, ":", "w", "enter")
	if dv, ok := m.overlay.(*diffView); !ok || !strings.Contains(strings.Join(dv.lines, "\n"), "+port: 5432") {
		t.Fatalf("overlay %T, message %q", m.overlay, et.ed.Message)
	}
	press(m, "y")
	got, _ := cs.CoreV1().Secrets("default").Get(context.Background(), "creds", metav1.GetOptions{})
	if string(got.Data["password"]) != "12345" || string(got.Data["port"]) != "5432" || string(got.Data["user"]) != "admin" {
		t.Errorf("data %q, message %q, errors %v", got.Data, et.ed.Message, et.diag)
	}
	if et.modified() {
		t.Error("still modified after saving")
	}
	et.ed.SetText("password: [1]\n")
	press(m, ":", "w", "enter")
	if m.overlay != nil || len(et.diag) == 0 {
		t.Errorf("a bad document: overlay %T, errors %v", m.overlay, et.diag)
	}
}

func TestE2EWhoCan(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m,
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "killer"}, Rules: []rbacv1.PolicyRule{{Verbs: []string{"delete"}, APIGroups: []string{""}, Resources: []string{"pods"}}}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "b"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "killer"},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: "ci", Name: "bot"}}})
	m.askWhoCan()
	for _, r := range "delete pods" {
		press(m, string(r))
	}
	press(m, "enter")
	if !contains(screen(m), "ServiceAccount ci/bot") {
		t.Fatalf("status %q\n%s", m.status, strings.Join(screen(m), "\n"))
	}
	press(m, "down", "enter")
	if !contains(screen(m), "given by ClusterRoleBinding b") {
		t.Errorf("permissions:\n%s", strings.Join(screen(m), "\n"))
	}
	for s, want := range map[string]string{"delete": "a verb and a resource", "delete frobs": "no resource"} {
		if _, _, err := parseAccess(m.catalog, s); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", s, err)
		}
	}
	if q, ns, err := parseAccess(m.catalog, "CREATE pod/exec web"); err != nil || !ns || q.String() != "create pods/exec web" {
		t.Errorf("%v %v %v", q, ns, err)
	}
}

func TestE2EPermissions(t *testing.T) {
	m := testModel(t)
	role := func(name, verb, res string) *rbacv1.ClusterRole {
		return &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: []rbacv1.PolicyRule{{Verbs: []string{verb}, APIGroups: []string{""}, Resources: []string{res}}}}
	}
	bind := func(role, sa string) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "b-" + role}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: role},
			Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Namespace: "ci", Name: sa}}}
	}
	fakeCluster(t, m, role("reader", "get", "pods"), role("spy", "get", "secrets"), bind("reader", "a-calm"), bind("spy", "z-risky"))
	press(m, ":")
	for _, r := range "permissions" {
		press(m, string(r))
	}
	press(m, "enter")
	s := strings.Join(screen(m), "\n")
	risky, calm := strings.Index(s, "ci/z-risky"), strings.Index(s, "ci/a-calm")
	if risky < 0 || calm < risky || !strings.Contains(s, "reads secrets") || !strings.Contains(s, "Dangerous permissions · 1") {
		t.Fatalf("status %q\n%s", m.status, s)
	}
	press(m, "down", "enter")
	if !contains(screen(m), "given by ClusterRoleBinding b-spy") {
		t.Errorf("permissions:\n%s", strings.Join(screen(m), "\n"))
	}
}

func TestLogRanges(t *testing.T) {
	for in, want := range map[string]time.Duration{"90m": 90 * time.Minute, "3d": 72 * time.Hour, "last 2h": 2 * time.Hour, "1h30m": 90 * time.Minute} {
		if d, err := parseSpan(in); err != nil || d != want {
			t.Errorf("%q = %v, %v", in, d, err)
		}
	}
	for _, bad := range []string{"", "x", "0s", "-5m", "d", "0d"} {
		if d, err := parseSpan(bad); err == nil {
			t.Errorf("%q accepted as %v", bad, d)
		}
	}
	// what the API server is asked for each choice
	asked := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			asked <- r.URL.RawQuery
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	core := kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL})
	m := testModel(t)
	m.client = &kube.Client{Core: core, Perms: &kube.Permissions{}}
	lt := newLogTab(m, "default", nil, "web-1", []kube.PodInfo{{Name: "web-1", Containers: []kube.Container{{Name: "app"}}}})
	defer lt.close()
	for _, c := range []struct {
		r                logRange
		tail, since, not string
	}{{logRange{}, "tailLines=1000", "", "sinceTime"}, {logRange{since: time.Hour}, "", "sinceTime=", "tailLines"}, {logRange{all: true}, "", "", "Lines"}} {
		if c.r != (logRange{}) {
			lt.span = c.r
			lt.start()
		}
		select {
		case q := <-asked:
			if !strings.Contains(q, c.tail) || !strings.Contains(q, c.since) || strings.Contains(q, c.not) {
				t.Errorf("%s asks %s", c.r, q)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no request")
		}
	}
}

// Past logs go through the API server's proxy to Loki, with the tenant.
func TestPastLogs(t *testing.T) {
	now := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/api/v1/namespaces/logs/services/loki:3100/proxy")
		if !ok || r.Header.Get("X-Scope-OrgID") != "team" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch path {
		case "/loki/api/v1/labels":
			fmt.Fprint(w, `{"status":"success","data":["namespace","pod","container"]}`)
		case "/loki/api/v1/label/pod/values":
			fmt.Fprint(w, `{"status":"success","data":["web-gone"]}`)
		case "/loki/api/v1/query_range":
			if !strings.Contains(r.URL.Query().Get("query"), `pod=~"^web-gone$"`) {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, "parse error")
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"result": []any{map[string]any{
				"stream": map[string]string{"pod": "web-gone", "container": "app"},
				"values": [][]string{{fmt.Sprint(now.Add(-time.Minute).UnixNano()), "last words"}, {fmt.Sprint(now.Add(-time.Hour).UnixNano()), "first words"}}}}}})
		}
	}))
	defer srv.Close()
	m := testModel(t)
	m.client = &kube.Client{Core: kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL}), Perms: &kube.Permissions{}}
	l, err := loki.Discover(context.Background(), m.client, loki.Options{Service: "logs/loki:3100", Tenant: "team"})
	if err != nil {
		t.Fatal(err)
	}
	m.loki = l
	runCmd(m, m.openPastLogs(nsRes, kube.Row{Name: "demo"}))
	if p, ok := m.overlay.(*picker); !ok || p.items[0] != "web-gone" {
		t.Fatalf("overlay %T, status %q", m.overlay, m.status)
	}
	press(m, "enter")
	lt := m.activeTab().(*logTab)
	waitFor(t, "the lines of Loki", func() bool { return lt.count() == 2 })
	lines := screen(m)
	if !contains(lines, "first words") || !contains(lines, "last words") || !contains(lines, "past logs") {
		t.Errorf("screen:\n%s", strings.Join(lines, "\n"))
	}
	press(m, "H")
	if !lt.past || !strings.Contains(m.status, "only in Loki") {
		t.Errorf("a gone pod went to live logs: %q", m.status)
	}
	if _, err := loki.Discover(context.Background(), m.client, loki.Options{Service: "logs/loki:3100"}); err == nil {
		t.Error("a refused request is not an error")
	}
}
