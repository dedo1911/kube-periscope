package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The pod started for a claim lives as long as a tab uses it.
func TestClaimPodOutlivesItsFileList(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	var deleted atomic.Int32
	m.openFiles(kube.FilePlace{Pod: "helper", Container: "files"}, "pvc/data", "/data", &claimPod{del: func() { deleted.Add(1) }})
	ft := m.activeTab().(*fileTab)
	m.Update(filesMsg{tab: ft.id(), seq: ft.seq, dir: "/data", files: []kube.File{{Name: "a"}, {Name: "b"}}})
	ft.edit(m, "a")
	ft.edit(m, "b")
	ft.edit(m, "a") // the same tab again: counted once
	if len(m.tabs) != 3 {
		t.Fatalf("%d tabs", len(m.tabs))
	}
	m.closeTab(0)
	m.closeTab(0)
	WaitCleanups(time.Second)
	if deleted.Load() != 0 {
		t.Fatal("the pod was deleted under an open editor")
	}
	m.closeTab(0)
	WaitCleanups(time.Second)
	if deleted.Load() != 1 {
		t.Errorf("deleted %d times", deleted.Load())
	}
}

// main calls Shutdown when the program ends without quit: on a signal.
func TestShutdown(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Context: "c", Perms: &kube.Permissions{}}
	m.opts.StatePath = filepath.Join(t.TempDir(), "state.json")
	m.state = &savedState{Contexts: map[string]*contextState{}}
	var deleted atomic.Int32
	pod := func() *claimPod { return &claimPod{del: func() { deleted.Add(1) }} }
	m.openFiles(kube.FilePlace{Pod: "a"}, "a", "/", pod())
	m.Shutdown()
	saved, err := os.ReadFile(m.opts.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	// an answer that arrives while quitting opens another tab
	m.openFiles(kube.FilePlace{Pod: "b"}, "b", "/", pod())
	m.ns = "other"
	m.Shutdown()
	WaitCleanups(time.Second)
	if deleted.Load() != 2 || len(m.tabs) != 0 {
		t.Errorf("%d pods deleted, %d tabs open", deleted.Load(), len(m.tabs))
	}
	if now, _ := os.ReadFile(m.opts.StatePath); string(now) != string(saved) {
		t.Error("the state was saved again without its tabs")
	}
	m.View()
}

func TestOldWatchIsDropped(t *testing.T) {
	m := testModel(t)
	m.openList(podsResource, false)
	l := m.activeTab().(*listTab)
	l.watch = 1 // the namespace was switched once
	m.Update(listUpdateMsg{tab: l.id(), watch: 0, u: kube.Update{Table: podsTable()}})
	if l.table != nil {
		t.Error("rows of the previous namespace are shown")
	}
	m.Update(listUpdateMsg{tab: l.id(), watch: 1, u: kube.Update{Table: podsTable()}})
	if l.table == nil {
		t.Error("the current watch is dropped")
	}
}

func TestUploadAsksBeforeReplacing(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	m.openFiles(kube.FilePlace{Pod: "p"}, "p", "/", nil)
	ft := m.activeTab().(*fileTab)
	m.Update(filesMsg{tab: ft.id(), seq: ft.seq, dir: "/a", files: []kube.File{{Name: "f"}}})
	local := filepath.Join(t.TempDir(), "f")
	os.WriteFile(local, nil, 0o600)
	ft.open("/b")
	ft.askUpload(m)
	ask := m.overlay
	m.Update(filesMsg{tab: ft.id(), seq: ft.seq, dir: "/b"}) // arrives while the name is typed
	m.overlay = ask
	press(m, local, "enter")
	if _, ok := m.overlay.(*confirm); !ok || ft.transfer != nil {
		t.Errorf("/a/f is replaced without asking: %#v", m.overlay)
	}
}

func TestLocalName(t *testing.T) {
	for _, tc := range []struct{ name, goos, want string }{
		{"a b.txt", "linux", "a b.txt"},
		{`a\b:c`, "linux", `a\b:c`},
		{"..", "linux", "_.."},
		{`..\..\Startup\x.bat`, "windows", ".._.._Startup_x.bat"},
		{"x:stream", "windows", "x_stream"},
		{"a b.txt", "windows", "a b.txt"},
	} {
		if runtime.GOOS == "windows" && tc.goos != "windows" {
			continue // filepath.IsLocal follows the rules of the machine the test runs on
		}
		if got := localName(tc.name, tc.goos); got != tc.want {
			t.Errorf("%s on %s: %q, want %q", tc.name, tc.goos, got, tc.want)
		}
	}
}
