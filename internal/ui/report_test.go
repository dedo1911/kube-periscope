package ui

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestReportKeyIsFree(t *testing.T) {
	m := testModel(t)
	for _, r := range []kube.Resource{podsRes, deploysRes, secretsRes, cronjobsRes, nodesResource, servicesResource, nsRes, certRes} {
		n := 0
		for _, a := range actionsFor(m, r, kube.Row{Name: "x", Namespace: "default"}) {
			for _, k := range a.keys {
				if k == "X" {
					n++
				}
			}
		}
		if n != 1 || actionKeys(m, r)["X"] != "report" {
			t.Errorf("%s: %d actions on X", r.Kind, n)
		}
	}
	if !knownCommand("report") {
		t.Error("the key cannot be changed")
	}
}

func TestE2EIncidentReport(t *testing.T) {
	m := testModel(t)
	cs, _ := fakeCluster(t, m, crashingPod("web-1"))
	cs.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, apiruntime.Object, error) {
		if a.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &apiruntime.Unknown{Raw: []byte("connecting\npassword=hunter2\ncannot connect\n")}, nil
	})
	m.client.ReadOnly = true
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "enter")
	if d, ok := m.activeTab().(*dashTab); !ok || !contains(screen(m), " report ") || d.obj == nil {
		t.Fatalf("no report button:\n%s", strings.Join(screen(m), "\n"))
	}
	press(m, "X")
	rt, ok := m.activeTab().(*reportTab)
	if !ok {
		t.Fatalf("X opened %T, status %q", m.activeTab(), m.status)
	}
	lines := screen(m)
	for _, want := range []string{"REPORT", "# Incident report: pod web-1", "Read it before sharing", "1 likely credential was replaced", "keeps crashing"} {
		if !contains(lines, want) {
			t.Errorf("lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if !strings.Contains(rt.doc, "cannot connect") || !strings.Contains(rt.doc, "password=[REDACTED]") || strings.Contains(rt.doc, "hunter2") {
		t.Errorf("document:\n%s", rt.doc)
	}

	// copy: all of it, also while searching
	var osc bytes.Buffer
	oldOut, oldTools := clipboardOut, clipboardTools
	defer func() { clipboardOut, clipboardTools = oldOut, oldTools }()
	clipboardOut, clipboardTools = &osc, func() [][]string { return nil }
	t.Setenv("TMUX", "")
	t.Setenv("STY", "")
	rt.v.query = "connect"
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlY})
	if !strings.Contains(osc.String(), base64.StdEncoding.EncodeToString([]byte(rt.doc))) || !strings.Contains(m.status, "check it for credentials") {
		t.Errorf("copied %q, status %q", osc.String(), m.status)
	}
	rt.v.query = ""

	save := func(path string) {
		t.Helper()
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
		p, ok := m.overlay.(*prompt)
		if !ok || !strings.HasPrefix(p.input.Value(), "incident-pod-web-1-") || !strings.HasSuffix(p.input.Value(), ".md") {
			t.Fatalf("ctrl+s: overlay %T", m.overlay)
		}
		p.input.SetValue(path)
		press(m, "enter")
	}
	path := filepath.Join(t.TempDir(), "report.md")
	save(path)
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != rt.doc {
		t.Fatalf("file: %v, status %q\n%s", err, m.status, raw)
	}
	if st, _ := os.Stat(path); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	with := rt.doc

	// L leaves the logs out, of the file too; a file is never overwritten
	press(m, "L")
	if strings.Contains(rt.doc, "cannot connect") || !strings.Contains(rt.doc, "left out of this report") {
		t.Errorf("without logs:\n%s", rt.doc)
	}
	save(path)
	if raw, _ := os.ReadFile(path); string(raw) != with || !m.statusErr {
		t.Errorf("the file was overwritten, status %q", m.status)
	}
	save(path + "2")
	if raw, _ := os.ReadFile(path + "2"); string(raw) != rt.doc {
		t.Errorf("second file:\n%s", raw)
	}
	press(m, "L")
	if rt.doc != with {
		t.Error("L again does not give the same report back")
	}

	// the same object: the same tab
	n := len(m.tabs)
	m.openReport(podsRes, kube.Row{Name: "web-1", Namespace: "default"})
	if len(m.tabs) != n {
		t.Error("a second report tab for the same pod")
	}
	for _, a := range cs.Actions() {
		if v := a.GetVerb(); v != "get" && v != "list" && a.GetResource().Resource != "selfsubjectaccessreviews" {
			t.Errorf("the report wrote: %s %s", v, a.GetResource().Resource)
		}
	}
}

func TestE2EIncidentReportOfWhatIsGone(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m, &corev1.Pod{})
	runCmd(m, m.openReport(podsRes, kube.Row{Name: "gone", Namespace: "default"}))
	if !contains(screen(m), "not found") {
		t.Errorf("screen:\n%s", strings.Join(screen(m), "\n"))
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if m.overlay != nil || !m.statusErr {
		t.Errorf("saved nothing: overlay %T, status %q", m.overlay, m.status)
	}
}

// What could not be read is said: it is not "nothing wrong", nor "none".
func TestE2EOverviewOfWhatCannotBeRead(t *testing.T) {
	refuse := func(k8stesting.Action) (bool, apiruntime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "", errors.New("no"))
	}
	page := func(m *Model) string {
		var b strings.Builder
		for _, l := range m.activeTab().(*dashTab).flat {
			b.WriteString(ansi.Strip(l.text) + "\n")
		}
		return b.String()
	}
	check := func(text string, has, not []string) {
		t.Helper()
		for _, s := range has {
			if strings.Count(text, s) != 1 {
				t.Errorf("%q is there %d times:\n%s", s, strings.Count(text, s), text)
			}
		}
		for _, s := range not {
			if strings.Contains(text, s) {
				t.Errorf("has %q:\n%s", s, text)
			}
		}
	}

	m := testModel(t)
	p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "x"}},
			Volumes: []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "db"}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}}}
	cs, _ := fakeCluster(t, m, p)
	row := kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}}
	showList(m, podsRes, row)
	press(m, "enter") // the secret does not exist
	check(page(m), []string{"Secret db does not exist"}, []string{"Not checked", "could not be read"})
	cs.PrependReactor("list", "events", refuse)
	cs.PrependReactor("get", "secrets", refuse)
	d := m.activeTab().(*dashTab)
	d.busy = false
	runCmd(m, d.fetch(m))
	check(page(m), []string{"nothing wrong found in what could be read", "Not checked: the events (you may not read this)", "Not checked: Secret db, which the pod needs",
		"could not be read: you may not read this"}, []string{"✓", "nothing to show"})

	m = testModel(t)
	svc := &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: corev1.ServiceSpec{Type: "ClusterIP", ClusterIP: "10.0.0.1", Selector: map[string]string{"app": "web"}, Ports: []corev1.ServicePort{{Port: 80}}}}
	cs, _ = fakeCluster(t, m, svc, crashingPod("web-1"))
	cs.PrependReactor("list", "endpointslices", refuse)
	showList(m, servicesResource, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "V")
	check(page(m), []string{"could not be read: you may not read this. These are the pods it selects:", "Not checked: its endpoints"}, []string{"0 of", "✓"})
	cs.PrependReactor("list", "pods", refuse)
	d = m.activeTab().(*dashTab)
	d.busy = false
	runCmd(m, d.fetch(m))
	check(page(m), []string{"could not be read: you may not read this", "Not checked: its pods"}, []string{"0 of", "✓"})
}
