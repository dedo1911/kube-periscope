package ui

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

// fileDoc is a file of a container open in the editor, and how it is stored,
// to write it back the same way.
type fileDoc struct {
	client *kube.Client
	place  kube.FilePlace
	path   string
	disk   []byte // as last read or written: a change made meanwhile is not overwritten
	crlf   bool   // the lines end with \r\n
	noEOL  bool   // the last line has no newline
	yaml   bool   // colored as YAML
}

var errFileChanged = errors.New("the file changed in the container since it was opened")

// decodeFile is the text of a file for the editor, and how its lines end.
func decodeFile(b []byte) (text string, crlf, noEOL bool, err error) {
	switch {
	case len(b) > previewLimit:
		return "", false, false, errors.New("larger than 1 MiB: download it to edit it")
	case bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b):
		return "", false, false, errors.New("a binary file cannot be edited: download it")
	}
	n, lf := bytes.Count(b, []byte("\r\n")), bytes.Count(b, []byte("\n"))
	if n > 0 && n != lf {
		return "", false, false, errors.New("its lines end both with \\n and \\r\\n: download it to edit it")
	}
	text = string(b)
	if n > 0 {
		crlf = true
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	return text, crlf, text != "" && !strings.HasSuffix(text, "\n"), nil
}

// encode turns the editor's text back into the file's bytes.
func (f *fileDoc) encode(text string) []byte {
	switch {
	case text == "\n":
		text = "" // a buffer with one empty line is an empty file, as in vim
	case f.noEOL:
		text = strings.TrimSuffix(text, "\n")
	}
	if f.crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return []byte(text)
}

// openFileEditor opens a file of a container in the editor; an existing tab
// for it is reused.
func (m *Model) openFileEditor(c *kube.Client, place kube.FilePlace, full string, editable bool) tea.Cmd {
	if c.ReadOnly {
		editable = false
	}
	for i, tb := range m.tabs {
		if t, ok := tb.(*editTab); ok && t.file != nil && t.file.client == c && t.file.place == place && t.file.path == full {
			m.active, m.focus = i, focusMain
			if editable && t.ed.ReadOnly {
				t.ed.ReadOnly = false
				t.ed.Message = "editing"
			}
			return nil
		}
	}
	ext := strings.ToLower(path.Ext(full))
	t := &editTab{tabID: m.newID(), ed: m.newEditor(), loading: true,
		file: &fileDoc{client: c, place: place, path: full, yaml: ext == ".yaml" || ext == ".yml" || ext == ".json"}}
	t.ed.KeepTabs = true
	t.ed.ReadOnly = !editable
	m.addTab(t)
	return t.loadFile()
}

func (t *editTab) loadFile() tea.Cmd {
	f, id := t.file, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		b, err := f.client.ReadFile(ctx, f.place, f.path, previewLimit+1)
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			if m.editTabByID(id) == nil {
				return nil
			}
			return t.fileLoaded(m, b, err)
		}}
	}
}

func (t *editTab) fileLoaded(m *Model, b []byte, err error) tea.Cmd {
	var text string
	var crlf, noEOL bool
	if err == nil {
		text, crlf, noEOL, err = decodeFile(b)
	}
	if err == nil {
		t.file.disk, t.file.crlf, t.file.noEOL = b, crlf, noEOL
		t.ed.TabIndent = tabIndented(text)
	}
	return m.onEditLoaded(editLoadedMsg{tab: t.tabID, text: text, err: err})
}

// tabIndented reports whether a line of s starts with a tab.
func tabIndented(s string) bool {
	return strings.HasPrefix(s, "\t") || strings.Contains(s, "\n\t")
}

// fileCommand runs the ":" commands that differ for files.
func (t *editTab) fileCommand(m *Model, name string) (tea.Cmd, bool) {
	switch name {
	case "w", "write", "up", "update":
		return t.writeFile(m, false, false), true
	case "w!", "write!":
		return t.writeFile(m, true, false), true
	case "wq", "x", "xit", "exit":
		if name == "x" && !t.modified() {
			return t.closeSelf(m), true
		}
		return t.writeFile(m, false, true), true
	case "wq!", "x!":
		return t.writeFile(m, true, true), true
	case "diff":
		d := unifiedDiff(t.original, t.ed.Text(), 3)
		if len(d) == 0 {
			t.ed.Message = "no changes"
			return nil, true
		}
		m.overlay = newDiffView("Changes to "+t.file.path+" (not written)", d, nil)
		return nil, true
	case "e!", "edit!":
		if t.saving {
			t.ed.Message = "wait for the write to end"
			return nil, true
		}
		t.diag = nil
		t.loading = true
		return t.loadFile(), true
	case "check", "validate", "dry", "dryrun", "explain":
		t.ed.Message = "a file is not validated: :diff shows the changes"
		if t.ed.Keymap() == editor.MicroKeys {
			t.ed.Message = "a file is not validated: ctrl+e then diff shows the changes"
		}
		return nil, true
	}
	return nil, false
}

// writeFile writes the text to the file. Unless forced (:w!), the changes are
// shown first (confirmApply), and a file changed meanwhile is not overwritten.
func (t *editTab) writeFile(m *Model, force, quit bool) tea.Cmd {
	f := t.file
	switch {
	case t.saving || t.loading:
		return nil
	case t.ed.ReadOnly:
		t.ed.Message = "view only: run :edit to edit"
		if t.ed.Keymap() == editor.MicroKeys {
			t.ed.Message = "view only: ctrl+e then edit makes it editable"
		}
		return nil
	case f.client.ReadOnly:
		t.ed.Message = kube.ErrReadOnly.Error()
		return nil
	case t.loadErr != nil && t.original == "":
		t.ed.Message = "not written: the file could not be read"
		if quit {
			return t.closeSelf(m)
		}
		return nil
	case !t.modified():
		t.ed.Message = "no changes"
		if quit {
			return t.closeSelf(m)
		}
		return nil
	}
	if !force && m.cfg.confirmApply() {
		d := unifiedDiff(t.original, t.ed.Text(), 3)
		m.overlay = newDiffView("Write these changes to "+f.path+"?", d, func(m *Model) tea.Cmd {
			return t.doWrite(m, false, quit)
		})
		return nil
	}
	return t.doWrite(m, force, quit)
}

func (t *editTab) doWrite(m *Model, force, quit bool) tea.Cmd {
	if t.saving {
		return nil
	}
	t.saving = true
	t.ed.Message = "writing…"
	f, text, id := t.file, t.ed.Text(), t.tabID
	data, disk := f.encode(text), f.disk
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		var err error
		if !force {
			now, rerr := f.client.ReadFile(ctx, f.place, f.path, previewLimit+1)
			switch {
			case rerr != nil:
				err = rerr
			case !bytes.Equal(now, disk):
				err = errFileChanged
			}
		}
		if err == nil {
			err = f.client.WriteFile(ctx, f.place, f.path, data)
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			if m.editTabByID(id) == nil {
				if err != nil {
					return m.setStatus(f.path+": "+err.Error(), true)
				}
				return m.setStatus(f.path+" written", false)
			}
			return t.fileWritten(m, text, data, err, quit)
		}}
	}
}

func (t *editTab) fileWritten(m *Model, text string, data []byte, err error, quit bool) tea.Cmd {
	t.saving = false
	micro := t.ed.Keymap() == editor.MicroKeys
	if err != nil {
		t.diag, t.diagOK = errorLines(err.Error()), false
		if errors.Is(err, errFileChanged) {
			hint := ":w! overwrites it, :e! reloads it (u undoes the reload), :diff shows your changes."
			if micro {
				hint = "ctrl+e then w! overwrites it, e! reloads it (ctrl+z undoes the reload)."
			}
			t.diag = append(t.diag, hint)
		}
		t.ed.Message = "not written: see the errors below"
		return nil
	}
	t.diag = nil
	t.original, t.file.disk = text, data
	t.ed.Message = "written"
	status := m.setStatus(t.file.path+" written", false)
	if quit {
		t.closeSelf(m)
	}
	return status
}

// ---- $EDITOR ------------------------------------------------------------------

// editFileExternal opens a copy of a file in the user's editor and writes it
// back when the editor exits with changes.
func (t *fileTab) editFileExternal(m *Model, name string) tea.Cmd {
	if m.opts.ReadOnly {
		return t.denyWrite(m)
	}
	if f, ok := t.files[name]; !ok || !f.Mode.IsRegular() && !f.IsLink() {
		return m.setStatus(name+" is not a regular file", true)
	}
	c, p, full := t.client, t.place, path.Join(t.dir, name)
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		b, err := c.ReadFile(ctx, p, full, previewLimit+1)
		if err == nil {
			_, _, _, err = decodeFile(b)
		}
		if err != nil {
			return statusMsg{full + ": " + err.Error(), true}
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd { return m.startFileEditor(c, p, full, b) }}
	}
}

func (m *Model) startFileEditor(c *kube.Client, p kube.FilePlace, full string, original []byte) tea.Cmd {
	f, err := os.CreateTemp("", "kscope-*-"+path.Base(full))
	if err != nil {
		return m.errStatus(err)
	}
	_, err = f.Write(original)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return m.errStatus(err)
	}
	local := f.Name()
	argv := append(editorCommand(), local)
	return m.handOver(tea.ExecProcess(exec.Command(argv[0], argv[1:]...), func(err error) tea.Msg {
		edited, rerr := os.ReadFile(local)
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			switch {
			case err != nil:
				return m.setStatus("editor: "+err.Error()+"; your version is in "+local, true)
			case rerr != nil:
				return m.errStatus(rerr)
			case bytes.Equal(edited, original):
				os.Remove(local)
				return m.setStatus(full+": no changes", false)
			}
			return m.reviewFileEdit(c, p, full, local, original, edited)
		}}
	}))
}

// reviewFileEdit writes an edit made in the external editor like :w does: the
// changes are shown first (confirmApply), and a file changed meanwhile is not
// overwritten without asking. The local copy is removed once written: until
// then it keeps the edit, also when the user says no.
func (m *Model) reviewFileEdit(c *kube.Client, p kube.FilePlace, full, local string, original, edited []byte) tea.Cmd {
	write := func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		now, err := c.ReadFile(ctx, p, full, previewLimit+1)
		if err != nil {
			return statusMsg{full + ": " + err.Error() + "; your version is in " + local, true}
		}
		if !bytes.Equal(now, original) {
			return cmdMsg{fn: func(m *Model) tea.Cmd {
				m.overlay = newConfirm(full+" changed in the container while you edited it.\nOverwrite it with your version?\n"+
					"If not, your version stays in "+local+".", "Overwrite", func(m *Model) tea.Cmd {
					return writeFileCmd(c, p, full, local, edited)
				})
				return nil
			}}
		}
		return writeFileCmd(c, p, full, local, edited)()
	}
	if !m.cfg.confirmApply() {
		return write
	}
	d := unifiedDiff(string(original), string(edited), 3)
	m.overlay = newDiffView("Write these changes to "+full+"?", d, func(*Model) tea.Cmd { return write })
	return m.setStatus("until it is written, your version is in "+local, false)
}

// writeFileCmd writes a file edited in local, and removes local when done.
func writeFileCmd(c *kube.Client, p kube.FilePlace, full, local string, data []byte) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		if err := c.WriteFile(ctx, p, full, data); err != nil {
			return statusMsg{full + ": " + err.Error() + "; your version is in " + local, true}
		}
		os.Remove(local)
		return statusMsg{full + " written", false}
	}
}

// edit opens a file of the list in the editor.
func (t *fileTab) edit(m *Model, name string) tea.Cmd {
	f, ok := t.files[name]
	switch {
	case !ok:
		return nil
	case f.Mode.IsDir():
		return m.setStatus(name+" is a directory", true)
	case !f.Mode.IsRegular() && !f.IsLink():
		return m.setStatus(name+" is not a regular file", true)
	}
	cmd := m.openFileEditor(t.client, t.place, path.Join(t.dir, name), !m.opts.ReadOnly)
	if et, ok := m.activeTab().(*editTab); ok && et.helper == nil {
		et.helper = t.helper.hold() // the pod stays until the editor closes too
	}
	return cmd
}
