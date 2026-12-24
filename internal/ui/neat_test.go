package ui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestE2ENeat(t *testing.T) {
	m := testModel(t)
	p := crashingPod("web-1")
	p.UID = "some-uid"
	fakeCluster(t, m, p)
	srv := httptest.NewServer(http.NotFoundHandler()) // no schema
	defer srv.Close()
	m.client.Core = kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL})
	row := kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}}
	neat := func() {
		_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
		runCmd(m, cmd)
	}
	open := func(editable bool) *editTab {
		runCmd(m, m.openEditor(podsRes, row, editable))
		return m.activeTab().(*editTab)
	}
	whole := func(tb *editTab) bool {
		s := tb.ed.Text()
		return strings.Contains(s, "some-uid") && strings.Contains(s, "status:")
	}
	tb := open(false)
	if !whole(tb) {
		t.Fatalf("yaml:\n%s", tb.ed.Text())
	}
	neat()
	if !tb.neat || whole(tb) || !strings.Contains(tb.ed.Text(), "name: web-1") || !contains(screen(m), "NEAT") {
		t.Fatalf("neat:\n%s", strings.Join(screen(m), "\n"))
	}
	runCmd(m, tb.exCommand(m, "diff"))
	if tb.saving || !strings.Contains(tb.ed.Message, "neat view") {
		t.Errorf("diff of the neat view: %q", tb.ed.Message)
	}
	// Editing is always on the whole object, and undo does not bring back the
	// neat one.
	runCmd(m, tb.exCommand(m, "edit"))
	press(m, "u")
	if tb.neat || tb.ed.ReadOnly || !whole(tb) || tb.modified() {
		t.Errorf("edit: neat %v, read-only %v\n%s", tb.neat, tb.ed.ReadOnly, tb.ed.Text())
	}
	neat()
	if tb.neat {
		t.Error("neat while editing")
	}
	runCmd(m, tb.closeSelf(m))
	// The choice is kept for the next object, but not to edit it.
	if tb = open(false); !tb.neat || whole(tb) {
		t.Error("the choice is not kept")
	}
	if tb = open(true); tb.neat || tb.ed.ReadOnly || !whole(tb) {
		t.Error("edited from the neat view")
	}
	// A failed read leaves nothing that could be saved.
	tb.ed.ReadOnly = true
	tb.setNeat(m, true)
	m.onEditLoaded(editLoadedMsg{tab: tb.tabID, text: "late: true", neat: false})
	if !tb.loading {
		t.Error("a late read of the other view was shown")
	}
	m.onEditLoaded(editLoadedMsg{tab: tb.tabID, neat: true, err: errors.New("no")})
	if tb.modified() || strings.TrimSpace(tb.ed.Text()) != "" {
		t.Errorf("after a failed read: %q", tb.ed.Text())
	}
}
