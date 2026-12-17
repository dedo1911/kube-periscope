package ui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestFileTextRoundTrip(t *testing.T) {
	for _, in := range []string{"", "a\n", "a", "a\r\nb\r\n", "a\r\nb", "\tx\ty\n", "\n", "a\n\n", "a\r\r\nb\r\n", "a\rb\n"} {
		text, crlf, noEOL, err := decodeFile([]byte(in))
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		ed := (&Model{}).newEditor()
		ed.KeepTabs = true
		ed.Reset(text)
		f := &fileDoc{crlf: crlf, noEOL: noEOL}
		if got := string(f.encode(ed.Text())); got != in && !(in == "\n" && got == "") {
			t.Errorf("%q came back as %q", in, got)
		}
	}
	for in, why := range map[string]string{"a\x00b": "binary", "\xff\xfe": "binary", "a\r\nb\n": "both", strings.Repeat("x", previewLimit+1): "1 MiB"} {
		if _, _, _, err := decodeFile([]byte(in)); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%.10q: %v", in, err)
		}
	}
}

func TestEditFileOfContainer(t *testing.T) {
	m := testModel(t)
	c := &kube.Client{Perms: &kube.Permissions{}}
	m.client = c
	place := kube.FilePlace{Namespace: "x", Pod: "p", Container: "c"}
	m.openFileEditor(c, place, "/data/Makefile", true)
	et := m.activeTab().(*editTab)
	et.fileLoaded(m, []byte("all:\r\n\tcc -o x x.c"), nil)
	if s := screen(m); !contains(s, "→cc -o x x.c") || !contains(s, "/data/Makefile") || contains(s, "\t") {
		t.Fatalf("%s", strings.Join(s, "\n"))
	}
	if m.openFileEditor(c, place, "/data/Makefile", true); m.activeTab() != et || len(m.tabs) != 1 {
		t.Error("a second tab for the same file")
	}
	press(m, "G", "o", "strip x") // the new line takes the tab of the one above
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if et.closeWarning() == "" {
		t.Error("unsaved changes: closing must ask")
	}
	want := "all:\r\n\tcc -o x x.c\r\n\tstrip x"
	if got := string(et.file.encode(et.ed.Text())); got != want {
		t.Fatalf("would write %q", got)
	}
	et.exCommand(m, "w")
	dv, ok := m.overlay.(*diffView)
	if !ok || !strings.Contains(strings.Join(dv.lines, "\n"), "+\tstrip x") {
		t.Fatalf("no diff before writing: %#v", m.overlay)
	}
	m.overlay = nil

	// the file changed meanwhile: not written, and the way out is shown
	et.saving = true
	et.fileWritten(m, et.ed.Text(), []byte(want), errFileChanged, false)
	if !et.modified() || !strings.Contains(strings.Join(et.diag, "\n"), ":w!") {
		t.Errorf("%v", et.diag)
	}
	et.saving = true
	et.fileWritten(m, et.ed.Text(), []byte(want), nil, false)
	if et.modified() || string(et.file.disk) != want || et.diag != nil {
		t.Errorf("after writing: modified %v, disk %q", et.modified(), et.file.disk)
	}

	// read-only mode: view only
	m.opts.ReadOnly, c.ReadOnly = true, true
	m.openFileEditor(c, place, "/data/other", true)
	ro := m.activeTab().(*editTab)
	ro.fileLoaded(m, []byte("x\n"), nil)
	if !ro.ed.ReadOnly || ro.writeFile(m, true, false) != nil || ro.title() != "file other" {
		t.Error("read-only")
	}
	ro.fileLoaded(m, nil, errors.New("Permission denied"))
	if !strings.Contains(strings.Join(ro.diag, " "), "Permission denied") {
		t.Errorf("%v", ro.diag)
	}
}

// A file that could not be read leaves the editor empty: writing that, even
// with :w!, would erase it.
func TestFailedLoadIsNotWritten(t *testing.T) {
	m := testModel(t)
	c := &kube.Client{Perms: &kube.Permissions{}}
	m.client = c
	m.openFileEditor(c, kube.FilePlace{Pod: "p", Container: "c"}, "/data/db.bin", true)
	et := m.activeTab().(*editTab)
	et.fileLoaded(m, []byte("bin\x00ary"), nil)
	if et.closeWarning() != "" {
		t.Error("nothing to lose: closing must not ask")
	}
	press(m, "i", "x")
	for _, cmd := range []string{"w", "w!"} {
		if run, _ := et.fileCommand(m, cmd); run != nil || m.overlay != nil || et.saving {
			t.Errorf(":%s writes over a file that was not read", cmd)
		}
	}
	// read again, it can be written
	et.fileLoaded(m, []byte("text\n"), nil)
	et.ed.SetText("other\n")
	if run, _ := et.fileCommand(m, "w!"); run == nil {
		t.Error("not written after a good read")
	}
}

func TestActionsCanBeRebound(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	m.openFiles(kube.FilePlace{Pod: "p", Container: "c"}, "p", "/", nil)
	as := fileActions(m, kube.Row{Name: "f"})
	for _, r := range []kube.Resource{podsResource, nodesResource, deploysRes} {
		as = append(as, actionsFor(m, r, kube.Row{Name: "x"})...)
	}
	for _, a := range as {
		if a.id != "" && a.keys[0] != "enter" && !knownCommand(a.id) {
			t.Errorf("%s cannot be set in keys: of the configuration", a.id)
		}
	}
}
