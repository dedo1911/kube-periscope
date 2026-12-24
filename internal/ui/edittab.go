package ui

import (
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

// editTab views, edits or creates an object in the built-in vim-like
// editor, with the resource's OpenAPI schema for completion, documentation
// (K) and unknown-field warnings; :w applies with strict server validation.
type editTab struct {
	tabID  int
	res    kube.Resource
	ns     string
	name   string // "" until a new object is created
	create bool
	file   *fileDoc  // a file of a container instead of an object
	helper *claimPod // the pod started to reach that file, if any

	decoded bool            // the decoded values of a secret instead of an object
	secret  *kube.SecretDoc // them, as last read

	ed       *editor.Editor
	original string
	loading  bool
	loadErr  error

	neat  bool // a view without defaults and server fields: never to be applied
	fresh bool // the next text read replaces this one, undo history included

	schema    *kube.Schema
	schemaErr error

	saving bool
	named  bool     // the name was typed to confirm (protected contexts)
	diag   []string // errors (or the result) of the last save/check
	diagOK bool

	doc    []string // documentation panel (K)
	docOff int

	unknownVer int
	unknown    map[int]bool

	textTop, textLeft, gutter int // layout of the last render, for the mouse
}

type (
	editLoadedMsg struct {
		tab  int
		text string
		neat bool // text is the neat view
		err  error
	}
	editSchemaMsg struct {
		tab int
		s   *kube.Schema
		err error
	}
	editSavedMsg struct {
		tab    int
		obj    *unstructured.Unstructured
		err    error
		dryRun bool
		quit   bool
	}
	// editDiffMsg carries the live object and what the server would make
	// of the edited text (dry run), for the diff shown before applying.
	editDiffMsg struct {
		tab    int
		live   *unstructured.Unstructured
		result *unstructured.Unstructured
		err    error
		apply  bool // ask to apply it (:w), or only show it (:diff)
		quit   bool
	}
)

func (t *editTab) id() int { return t.tabID }

func (t *editTab) title() string {
	switch {
	case t.file != nil && t.ed.ReadOnly:
		return "file " + path.Base(t.file.path)
	case t.file != nil:
		return "edit " + path.Base(t.file.path)
	case t.decoded:
		return "values " + t.name
	case t.create:
		return "new " + t.res.Kind
	case t.ed != nil && t.ed.ReadOnly:
		return "yaml " + t.name
	}
	return "edit " + t.name
}

func (t *editTab) modeLabel() string {
	switch {
	case t.create:
		return "NEW"
	case t.neat:
		return "NEAT"
	case t.ed.ReadOnly:
		return "VIEW"
	}
	return "EDIT"
}

func (t *editTab) boxTitle(m *Model) string {
	if f := t.file; f != nil {
		s := "File · " + f.place.Pod + "/" + f.place.Container + " · " + f.path
		if t.modified() {
			s += " [+]"
		}
		return s
	}
	if t.decoded {
		return t.secretTitle()
	}
	s := t.res.Display()
	if t.name != "" {
		s += " · " + t.name
	} else {
		s += " · new"
	}
	if t.res.Namespaced && t.ns != "" {
		s += " · " + t.ns
	}
	if t.modified() {
		s += " [+]"
	}
	return s
}

func (t *editTab) close() { t.helper.release() }

func (t *editTab) closeWarning() string {
	if !t.modified() {
		return ""
	}
	if t.file != nil {
		return "unsaved changes to " + t.file.path
	}
	if t.create {
		return "the new " + t.res.Kind + ", not created yet"
	}
	return "unsaved changes to " + strings.ToLower(t.res.Kind) + "/" + t.name
}

// modified reports unsaved changes. Nothing is when the first read failed:
// the editor is empty because there was no text to show, and writing that
// would erase the file.
func (t *editTab) modified() bool {
	if t.loadErr != nil && t.original == "" {
		return false
	}
	return t.ed != nil && !t.loading && t.ed.Text() != t.original
}

// ---- opening ----------------------------------------------------------------

// newEditor makes an empty editor with the configured keys.
func (m *Model) newEditor() *editor.Editor {
	ed := editor.New("")
	ed.SetKeymap(m.editorKeys)
	return ed
}

// openEditor opens an object in the editor: editable, or read-only (the
// YAML view). An existing tab for it is reused.
func (m *Model) openEditor(r kube.Resource, row kube.Row, editable bool) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if editable && m.client.ReadOnly {
		editable = false
	}
	for i, tb := range m.tabs {
		if t, ok := tb.(*editTab); ok && !t.create && !t.decoded && t.res.ID() == r.ID() && t.ns == row.Namespace && t.name == row.Name {
			m.active, m.focus = i, focusMain
			if editable && t.ed.ReadOnly {
				t.ed.ReadOnly = false
				t.ed.Message = "editing"
				if t.neat {
					return t.setNeat(m, false)
				}
			}
			return nil
		}
	}
	t := &editTab{tabID: m.newID(), res: r, ns: row.Namespace, name: row.Name, ed: m.newEditor(), loading: true}
	t.ed.ReadOnly = !editable
	t.neat = !editable && m.state.Neat
	m.addTab(t)
	return tea.Batch(t.load(m), t.loadSchema(m))
}

// newResource opens the editor on a template for a new object of r.
func (m *Model) newResource(r kube.Resource) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if !r.Can("create") {
		return m.setStatus(r.Display()+" cannot be created", true)
	}
	t := &editTab{tabID: m.newID(), res: r, ns: m.ns, create: true, ed: m.newEditor()}
	if t.ns == "" && r.Namespaced {
		t.ns = m.kc.DefaultNamespace(m.client.Context)
		if t.ns == "" {
			t.ns = "default"
		}
	}
	text := ""
	if _, ok := curatedTemplates[r.ID()]; ok {
		text = templateFor(r, t.ns, nil)
	} else {
		t.loading = true // the template needs the schema
	}
	t.ed.Reset(text)
	t.original = t.ed.Text()
	m.addTab(t)
	if m.client.ReadOnly {
		t.ed.Message = "read-only mode: the object cannot be created"
	}
	return t.loadSchema(m)
}

// duplicate opens the editor on a copy of an object, to create a new one.
func (m *Model) duplicate(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	t := &editTab{tabID: m.newID(), res: r, ns: row.Namespace, create: true, ed: m.newEditor(), loading: true}
	m.addTab(t)
	c, id := m.client, t.tabID
	return tea.Batch(func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		u, err := c.Get(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return editLoadedMsg{tab: id, err: err}
		}
		u.SetName(row.Name + "-copy")
		text, err := kube.CleanYAML(u, true)
		return editLoadedMsg{tab: id, text: text, err: err}
	}, t.loadSchema(m))
}

func (t *editTab) load(m *Model) tea.Cmd {
	if t.file != nil {
		return t.loadFile()
	}
	c, r, ns, name, id, neat := m.client, t.res, t.ns, t.name, t.tabID, t.neat
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		u, err := c.Get(ctx, r, ns, name)
		if err != nil {
			return editLoadedMsg{tab: id, err: err, neat: neat}
		}
		if neat {
			text, err := kube.NeatYAML(u)
			return editLoadedMsg{tab: id, text: text, err: err, neat: true}
		}
		text, err := kube.CleanYAML(u, false)
		return editLoadedMsg{tab: id, text: text, err: err}
	}
}

// setNeat reads the object again, to show it with or without what its author
// did not write.
func (t *editTab) setNeat(m *Model, on bool) tea.Cmd {
	t.neat, t.fresh, t.loading, t.diag = on, true, true, nil
	return t.load(m)
}

// toggleNeat switches the neat view, which is then used for the next objects.
func (t *editTab) toggleNeat(m *Model) tea.Cmd {
	switch {
	case t.file != nil || t.decoded || t.create:
		t.ed.Message = "neat is for the YAML view of an object"
		return nil
	case !t.ed.ReadOnly:
		t.ed.Message = "neat is for viewing: what it hides would be lost when saving"
		return nil
	case t.modified():
		t.ed.Message = "neat: there are unsaved changes"
		return nil
	}
	m.state.Neat = !t.neat
	return t.setNeat(m, !t.neat)
}

func (t *editTab) loadSchema(m *Model) tea.Cmd {
	c, r, id := m.client, t.res, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		s, err := c.SchemaFor(ctx, schema.GroupVersionKind{Group: r.Group, Version: r.Version, Kind: r.Kind})
		return editSchemaMsg{tab: id, s: s, err: err}
	}
}

func (m *Model) editTabByID(id int) *editTab {
	t, _ := m.tabByID(id).(*editTab)
	return t
}

func (m *Model) onEditLoaded(msg editLoadedMsg) tea.Cmd {
	t := m.editTabByID(msg.tab)
	if t == nil || msg.neat != t.neat { // switched meanwhile: another read is on its way
		return nil
	}
	t.loading = false
	t.loadErr = msg.err
	if msg.err != nil {
		t.diag, t.diagOK = []string{msg.err.Error()}, false
		if t.fresh { // what is shown is not what was asked for: it must not be edited
			t.ed.Reset("")
			t.original = ""
		}
		return nil
	}
	cur := t.ed.Cursor()
	if !t.fresh && (t.original != "" || t.ed.Text() != "\n") {
		t.ed.SetText(msg.text) // a reload keeps the undo history
	} else {
		t.ed.Reset(msg.text)
	}
	t.fresh = false
	t.ed.SetCursor(cur)
	t.original = t.ed.Text()
	return nil
}

func (m *Model) onEditSchema(msg editSchemaMsg) tea.Cmd {
	t := m.editTabByID(msg.tab)
	if t == nil {
		return nil
	}
	t.schema, t.schemaErr = msg.s, msg.err
	t.unknown = nil
	if t.create && t.loading && t.ed.Text() == "\n" {
		t.loading = false
		t.ed.Reset(templateFor(t.res, t.ns, msg.s))
		t.original = t.ed.Text()
	}
	return nil
}

// ---- keys ---------------------------------------------------------------------

func (t *editTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	ks := k.String()
	if m.prefix { // ctrl+g then a Periscope key
		m.prefix = false
		if ks == PrefixKey {
			return true, nil
		}
		return false, nil
	}
	micro := t.ed.Keymap() == editor.MicroKeys
	switch {
	case ks == PrefixKey:
		m.prefix = true
		return true, nil
	case (ks == "ctrl+left" || ks == "ctrl+right") && !micro || k.Alt && k.Type == tea.KeyRunes:
		return false, nil // micro keys move by words with ctrl+left and ctrl+right
	}
	if t.loading {
		return true, nil
	}
	if t.doc != nil {
		vim := !micro // with micro keys, letters and ctrl keys are not for the panel
		switch {
		case ks == "esc" || ks == "f1" || vim && (ks == "q" || ks == "K"):
			t.doc = nil
			return true, nil
		case ks == "down" || vim && ks == "j":
			t.docOff++
			return true, nil
		case ks == "up" || vim && ks == "k":
			t.docOff = max(t.docOff-1, 0)
			return true, nil
		case ks == "pgdown" || vim && ks == "ctrl+d":
			t.docOff += 10
			return true, nil
		case ks == "pgup" || vim && ks == "ctrl+u":
			t.docOff = max(t.docOff-10, 0)
			return true, nil
		}
		t.doc = nil
	}
	if k.Paste {
		t.ed.Paste(string(k.Runes))
		return true, nil
	}
	if micro && ks == "ctrl+v" && t.ed.Mode() == editor.Insert {
		// the system clipboard; without a way to read it, the editor's own
		if s, err := readClipboard(); err == nil && s != "" {
			t.ed.Paste(s)
			return true, nil
		}
	}
	if ks == "ctrl+@" || ks == "ctrl+ " || ks == "ctrl+space" || !micro && (ks == "ctrl+n" || ks == "ctrl+p") && len(t.ed.Items) == 0 && t.ed.Mode() == editor.Insert {
		if t.ed.Mode() == editor.Insert {
			t.complete(m, true)
			return true, nil
		}
	}
	if ks == "ctrl+t" && t.ed.ReadOnly {
		return true, t.toggleNeat(m)
	}
	hadPopup := len(t.ed.Items) > 0
	res := t.ed.Key(ks)
	var cmd tea.Cmd
	if res.Command != "" {
		cmd = t.exCommand(m, res.Command)
	}
	if res.Clipboard != "" {
		if micro && strings.TrimSpace(res.Clipboard) == "" {
			// blank lines too: ctrl+v reads them back from the system clipboard
			_, _ = copyToClipboard(res.Clipboard)
		} else {
			cmd = tea.Batch(cmd, m.copyText(res.Clipboard, ""))
		}
	}
	if res.Doc {
		t.showDoc()
	}
	if t.ed.Mode() == editor.Insert && (res.Changed && len(ks) <= 1 || ks == "backspace" || hadPopup && res.Changed) {
		t.complete(m, false)
	} else if t.ed.Mode() != editor.Insert {
		t.ed.Items = nil
	}
	return true, cmd
}

// exCommand runs the ":" commands the editor hands over.
func (t *editTab) exCommand(m *Model, c string) tea.Cmd {
	name, arg, _ := strings.Cut(c, " ")
	if t.file != nil {
		if cmd, ok := t.fileCommand(m, name); ok {
			return cmd
		}
	}
	if t.decoded {
		if cmd, ok := t.secretCommand(m, name); ok {
			return cmd
		}
	}
	if t.neat {
		switch name {
		case "check", "validate", "dry", "dryrun", "diff":
			t.ed.Message = "this is the neat view, not the whole object: ctrl+t shows it all"
			return nil
		}
	}
	switch name {
	case "neat":
		return t.toggleNeat(m)
	case "w", "write", "up", "update":
		return t.saveOrDiff(m, false)
	case "w!", "write!":
		return t.save(m, false, false)
	case "wq", "x", "xit", "exit":
		if name == "x" && !t.modified() && !t.create {
			return t.closeSelf(m)
		}
		return t.saveOrDiff(m, true)
	case "wq!", "x!":
		return t.save(m, false, true)
	case "diff":
		return t.diff(m, false, false)
	case "clip", "copy":
		if arg == "%" || arg == "all" || t.ed.Register() == "" {
			return m.copyText(t.ed.Text(), "the whole document")
		}
		return m.copyText(t.ed.Register(), "")
	case "q", "quit", "close":
		if t.modified() {
			t.ed.Message = "E37: No write since last change (add ! to override)"
			if t.ed.Keymap() == editor.MicroKeys {
				t.ed.Message = "unsaved changes: ctrl+s applies them, ctrl+q again discards them"
			}
			return nil
		}
		return t.closeSelf(m)
	case "q!", "quit!":
		return t.closeSelf(m)
	case "e!", "edit!":
		if t.create {
			t.ed.Message = "nothing to reload: the object does not exist yet"
			return nil
		}
		t.diag = nil
		t.loading = true
		return t.load(m)
	case "e", "edit":
		if m.client != nil && m.client.ReadOnly {
			t.ed.Message = "read-only mode: editing is disabled"
			return nil
		}
		t.ed.ReadOnly = false
		t.ed.Message = "editing: :w applies, :q! discards"
		if t.ed.Keymap() == editor.MicroKeys {
			t.ed.Message = "editing: ctrl+s applies, ctrl+q twice discards"
		}
		if t.neat {
			return t.setNeat(m, false)
		}
		return nil
	case "check", "validate", "dry", "dryrun":
		return t.save(m, true, false)
	case "explain":
		if arg != "" {
			path := strings.Split(strings.ReplaceAll(strings.TrimPrefix(arg, "."), "[]", ".[]"), ".")
			var clean []string
			for _, p := range path {
				if p != "" {
					clean = append(clean, p)
				}
			}
			t.showDocFor(clean)
		} else {
			t.showDoc()
		}
		return nil
	case "set":
		if arg == "ro" || arg == "readonly" {
			t.ed.ReadOnly = true
			return nil
		}
		if v, ok := strings.CutPrefix(arg, "keys="); ok {
			km, ok := editor.ParseKeymap(v)
			if !ok {
				t.ed.Message = "keys: vim or micro"
				return nil
			}
			// this tab and the editors opened next, until Periscope quits
			m.editorKeys = km
			t.ed.SetKeymap(km)
			t.ed.Message = km.String() + " keys"
			return nil
		}
	}
	t.ed.Message = "E492: Not an editor command: " + c
	return nil
}

func (t *editTab) closeSelf(m *Model) tea.Cmd {
	for i, tb := range m.tabs {
		if tb == t {
			m.closeTab(i)
			break
		}
	}
	return nil
}

// ---- save ---------------------------------------------------------------------

func (t *editTab) save(m *Model, dryRun, quit bool) tea.Cmd {
	if m.client == nil || t.saving || t.loading {
		return nil
	}
	if t.ed.ReadOnly && !dryRun {
		t.ed.Message = "view only: run :edit to edit"
		if t.ed.Keymap() == editor.MicroKeys {
			t.ed.Message = "view only: ctrl+e then edit makes it editable"
		}
		return nil
	}
	if m.client.ReadOnly && !dryRun {
		t.ed.Message = kube.ErrReadOnly.Error() + " (:check validates without saving)"
		return nil
	}
	if !dryRun && !t.create && !t.modified() {
		t.ed.Message = "no changes"
		if quit {
			return t.closeSelf(m)
		}
		return nil
	}
	if !dryRun && !t.create && !t.named && m.cfg.contextRule(m.contextName()).ConfirmName {
		return m.typeName(t.name, "Apply the changes to "+strings.ToLower(t.res.Kind)+"/"+t.name, func(m *Model) tea.Cmd {
			t.named = true
			defer func() { t.named = false }()
			return t.save(m, false, quit)
		})
	}
	t.saving = true
	c, r, ns, text, create, id := m.client, t.res, t.ns, t.ed.Text(), t.create, t.tabID
	if dryRun {
		t.ed.Message = "validating…"
	} else {
		t.ed.Message = "saving…"
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		obj, err := c.SaveYAML(ctx, r, ns, text, create, dryRun)
		return editSavedMsg{tab: id, obj: obj, err: err, dryRun: dryRun, quit: quit}
	}
}

// saveOrDiff applies the edit; with confirmApply (the default) an update
// first shows the diff against the live object and asks.
func (t *editTab) saveOrDiff(m *Model, quit bool) tea.Cmd {
	if t.create || !m.cfg.confirmApply() || m.client == nil || m.client.ReadOnly || t.ed.ReadOnly || !t.modified() {
		return t.save(m, false, quit)
	}
	return t.diff(m, true, quit)
}

// diff asks the server what the edited text would give (dry run) and shows
// the differences with the live object.
func (t *editTab) diff(m *Model, apply, quit bool) tea.Cmd {
	if m.client == nil || t.saving || t.loading {
		return nil
	}
	if t.create {
		t.ed.Message = "the object does not exist yet: :check validates it"
		return nil
	}
	t.saving = true
	t.ed.Message = "comparing with the live object…"
	c, r, ns, name, text, id := m.client, t.res, t.ns, t.name, t.ed.Text(), t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		live, err := c.Get(ctx, r, ns, name)
		if err != nil {
			return editDiffMsg{tab: id, err: err}
		}
		res, err := c.SaveYAML(ctx, r, ns, text, false, true)
		return editDiffMsg{tab: id, live: live, result: res, err: err, apply: apply, quit: quit}
	}
}

func (m *Model) onEditDiff(msg editDiffMsg) tea.Cmd {
	t := m.editTabByID(msg.tab)
	if t == nil {
		return nil
	}
	t.saving = false
	if msg.err != nil {
		return m.onEditSaved(editSavedMsg{tab: msg.tab, err: msg.err, dryRun: true})
	}
	t.diag = nil
	d := unifiedDiff(comparableYAML(msg.live), comparableYAML(msg.result), 3)
	if len(d) == 0 {
		t.ed.Message = "no differences with the live object"
		if msg.apply && msg.quit {
			return t.closeSelf(m)
		}
		return nil
	}
	add, del := diffStats(d)
	t.ed.Message = fmt.Sprintf("diff: +%d -%d", add, del)
	title := "Changes to " + strings.ToLower(t.res.Kind) + "/" + t.name
	if !msg.apply {
		m.overlay = newDiffView(title+" (dry run)", d, nil)
		return nil
	}
	quit := msg.quit
	m.overlay = newDiffView("Apply these changes to "+strings.ToLower(t.res.Kind)+"/"+t.name+"?", d, func(m *Model) tea.Cmd {
		return t.save(m, false, quit)
	})
	return nil
}

func (m *Model) onEditSaved(msg editSavedMsg) tea.Cmd {
	t := m.editTabByID(msg.tab)
	if t == nil {
		return nil
	}
	t.saving = false
	if msg.err != nil {
		t.diag, t.diagOK = errorLines(msg.err.Error()), false
		if lines, ok := kube.KyvernoDenial(msg.err.Error()); ok {
			t.diag = lines
		}
		if strings.Contains(msg.err.Error(), "has been modified") {
			reload := "The object changed on the server: :e! reloads it (your changes are lost; u undoes the reload)."
			if t.ed.Keymap() == editor.MicroKeys {
				reload = "The object changed on the server: ctrl+e then e! reloads it (your changes are lost; ctrl+z undoes the reload)."
			}
			t.diag = append(t.diag, reload)
		}
		t.ed.Message = "failed: see the errors below"
		if line := yamlErrorLine(msg.err.Error()); line > 0 {
			t.ed.SetCursor(editor.Pos{Row: line - 1})
		}
		return nil
	}
	if msg.dryRun {
		t.diag, t.diagOK = []string{"The server accepts this object (dry run: nothing was saved)."}, true
		t.ed.Message = "valid"
		return nil
	}
	t.diag = nil
	verb := "saved"
	if t.create {
		verb = "created"
		t.create = false
		t.name, t.ns = msg.obj.GetName(), msg.obj.GetNamespace()
	}
	if text, err := kube.CleanYAML(msg.obj, false); err == nil {
		cur := t.ed.Cursor()
		t.ed.SetText(text) // resourceVersion and defaults from the server
		t.ed.SetCursor(cur)
		t.original = t.ed.Text()
	}
	status := m.setStatus(fmt.Sprintf("%s/%s %s", strings.ToLower(t.res.Kind), t.name, verb), false)
	t.ed.Message = verb
	if msg.quit {
		t.closeSelf(m)
	}
	return status
}

func errorLines(s string) []string {
	s = strings.ReplaceAll(s, "; ", "\n")
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// yamlErrorLine finds "line N" in a YAML parse error.
func yamlErrorLine(s string) int {
	i := strings.Index(s, "line ")
	if i < 0 || !strings.Contains(s, "YAML") && !strings.Contains(s, "yaml") {
		return 0
	}
	j := i + 5
	k := j
	for k < len(s) && s[k] >= '0' && s[k] <= '9' {
		k++
	}
	n, _ := strconv.Atoi(s[j:k])
	return n
}

// ---- schema-aware help ------------------------------------------------------

// cursorPath is the path of the field under the cursor.
func (t *editTab) cursorPath() []string {
	lines := t.ed.Lines()
	cur := t.ed.Cursor()
	li := editor.ParseLine(lines[cur.Row])
	if li.HasKey {
		ctx := editor.ContextAt(lines, cur.Row, li.KeyCol)
		return append(append([]string(nil), ctx.Path...), li.Key)
	}
	col := cur.Col
	if !li.Blank {
		col = li.KeyCol
	}
	return editor.ContextAt(lines, cur.Row, col).Path
}

func (t *editTab) showDoc() {
	if t.file != nil {
		t.ed.Message = "no documentation: this is a file, not an object"
		return
	}
	if t.decoded {
		t.ed.Message = "one key: value per line, the values as plain text"
		return
	}
	t.showDocFor(t.cursorPath())
}

func (t *editTab) showDocFor(path []string) {
	if t.schema == nil {
		if t.schemaErr != nil {
			t.ed.Message = "no schema: " + t.schemaErr.Error()
		} else {
			t.ed.Message = "the schema is still loading"
		}
		return
	}
	s := t.schema.Lookup(path)
	if s == nil {
		t.ed.Message = "no documentation for " + editor.PathString(path)
		return
	}
	name := editor.PathString(path)
	if name == "" {
		name = t.res.Kind
	} else {
		name = t.res.Kind + "." + name
	}
	t.doc = strings.Split(strings.TrimRight(kube.Explain(name, s), "\n"), "\n")
	t.docOff = 0
}

// fieldInfo describes the field under the cursor for the status line.
func (t *editTab) fieldInfo() string {
	if t.schema == nil {
		return ""
	}
	path := t.cursorPath()
	if len(path) == 0 {
		return ""
	}
	s := t.schema.Lookup(path)
	if s == nil {
		return editor.PathString(path)
	}
	return editor.PathString(path) + " " + s.TypeName()
}

// complete fills the completion popup for the cursor position.
func (t *editTab) complete(m *Model, manual bool) {
	if t.schema == nil || t.ed.Mode() != editor.Insert || t.ed.ReadOnly {
		return
	}
	lines := t.ed.Lines()
	cur := t.ed.Cursor()
	line := lines[cur.Row]
	li := editor.ParseLine(line)
	word, from := t.ed.WordBefore()

	// value completion: after "key: "
	if li.HasKey && cur.Col >= li.KeyEnd {
		ctx := editor.ContextAt(lines, cur.Row, li.KeyCol)
		path := append(append([]string(nil), ctx.Path...), li.Key)
		s := t.schema.Lookup(path)
		var values []string
		switch {
		case len(path) == 1 && li.Key == "kind":
			values = []string{t.res.Kind}
		case len(path) == 1 && li.Key == "apiVersion":
			v := t.res.Version
			if t.res.Group != "" {
				v = t.res.Group + "/" + v
			}
			values = []string{v}
		case s != nil && len(s.Enum) > 0:
			values = s.Enum
		case s != nil && s.Type == "boolean":
			values = []string{"true", "false"}
		}
		var items []editor.Item
		for _, v := range values {
			if word == "" || strings.HasPrefix(strings.ToLower(v), strings.ToLower(word)) && v != word {
				items = append(items, editor.Item{Label: v, Insert: v})
			}
		}
		if !manual && word == "" && cur.Col != li.KeyEnd+1 {
			items = nil
		}
		t.ed.SetCompletion(items, from)
		return
	}

	// key completion: the word must be the start of the line's content
	keyCol := li.KeyCol
	if li.Blank || strings.TrimSpace(string(line[min(li.KeyCol, len(line)):])) == "" {
		keyCol = cur.Col
	}
	if from != keyCol || li.HasKey && cur.Col > li.KeyEnd-1 {
		t.ed.SetCompletion(nil, from)
		return
	}
	if word == "" && !manual {
		t.ed.SetCompletion(nil, from)
		return
	}
	ctx := editor.ContextAt(lines, cur.Row, keyCol)
	if ctx.InScalar {
		t.ed.SetCompletion(nil, from)
		return
	}
	s := t.schema.Lookup(ctx.Path)
	if s == nil || len(s.Properties) == 0 {
		t.ed.SetCompletion(nil, from)
		return
	}
	have := map[string]bool{}
	for _, k := range editor.Siblings(lines, cur.Row, keyCol) {
		have[k] = true
	}
	lw := strings.ToLower(word)
	type cand struct {
		item   editor.Item
		prefix bool
		req    bool
	}
	var cs []cand
	for _, f := range s.Fields() {
		if have[f] || f == word {
			continue
		}
		lf := strings.ToLower(f)
		prefix := strings.HasPrefix(lf, lw)
		if !prefix && !strings.Contains(lf, lw) {
			continue
		}
		p := s.Properties[f]
		detail := p.TypeName()
		req := s.IsRequired(f)
		if req {
			detail += " required"
		}
		cs = append(cs, cand{editor.Item{Label: f, Detail: detail, Insert: keyInsert(f, p)}, prefix, req})
	}
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].prefix != cs[j].prefix {
			return cs[i].prefix
		}
		if cs[i].req != cs[j].req {
			return cs[i].req
		}
		return false
	})
	items := make([]editor.Item, 0, len(cs))
	for _, c := range cs {
		items = append(items, c.item)
	}
	t.ed.SetCompletion(items, from)
}

// keyInsert is what accepting a key inserts: the key and the start of its
// value (a nested block for objects and lists).
func keyInsert(f string, s *kube.Schema) string {
	switch {
	case s == nil:
		return f + ": "
	case s.Type == "array":
		return f + ":\n- "
	case s.IsObject():
		return f + ":\n  "
	}
	return f + ": "
}

// unknownKeys marks the rows whose key the schema does not allow.
func (t *editTab) unknownKeys(from, to int) map[int]bool {
	if t.schema == nil {
		return nil
	}
	if t.unknown == nil || t.unknownVer != t.ed.Version() {
		t.unknown, t.unknownVer = map[int]bool{}, t.ed.Version()
	}
	lines := t.ed.Lines()
	for r := from; r < to && r < len(lines); r++ {
		if _, done := t.unknown[r]; done {
			continue
		}
		li := editor.ParseLine(lines[r])
		bad := false
		if li.HasKey {
			ctx := editor.ContextAt(lines, r, li.KeyCol)
			if !ctx.InScalar {
				if parent := t.schema.Lookup(ctx.Path); parent != nil && parent.Unknown(li.Key) {
					bad = true
				}
			}
		}
		t.unknown[r] = bad
	}
	return t.unknown
}

// ---- rendering ----------------------------------------------------------------

var edKey, edString, edNumber, edBool, edComment, edPunct, edAnchor, edPlain, edUnknown, edLineNo, edLineCur, edTilde lipgloss.Style

func buildEditorStyles() {
	edKey = lipgloss.NewStyle().Foreground(colKey)
	edString = lipgloss.NewStyle().Foreground(theme.String)
	edNumber = lipgloss.NewStyle().Foreground(theme.Number)
	edBool = lipgloss.NewStyle().Foreground(colWarn)
	edComment = lipgloss.NewStyle().Foreground(colDim).Italic(true)
	edPunct = lipgloss.NewStyle().Foreground(colDim)
	edAnchor = lipgloss.NewStyle().Foreground(theme.Anchor)
	edPlain = lipgloss.NewStyle().Foreground(colText)
	edUnknown = lipgloss.NewStyle().Foreground(colErr).Underline(true)
	edLineNo = lipgloss.NewStyle().Foreground(theme.LineNo)
	edLineCur = lipgloss.NewStyle().Foreground(colWarn).Bold(true)
	edTilde = lipgloss.NewStyle().Foreground(colBorder)
}

func tokenStyle(k editor.TokenKind) lipgloss.Style {
	switch k {
	case editor.TokKey:
		return edKey
	case editor.TokString:
		return edString
	case editor.TokNumber:
		return edNumber
	case editor.TokBool:
		return edBool
	case editor.TokComment:
		return edComment
	case editor.TokPunct, editor.TokDoc:
		return edPunct
	case editor.TokAnchor:
		return edAnchor
	}
	return edPlain
}

type cellStyle struct {
	tok              editor.TokenKind
	unknown          bool
	sel, match, curs bool
}

func (c cellStyle) style() lipgloss.Style {
	s := tokenStyle(c.tok)
	if c.unknown && c.tok == editor.TokKey {
		s = edUnknown
	}
	switch {
	case c.curs:
		s = s.Reverse(true)
	case c.sel:
		s = s.Background(theme.ButtonOn)
	case c.match:
		s = s.Background(theme.Match)
	}
	return s
}

func (t *editTab) lines(m *Model, w, h int, focused bool) []string {
	if t.loading {
		return []string{styleDim.Render("loading…")}
	}
	ed := t.ed
	// panels below the text: documentation, diagnostics, status line
	docH := 0
	if t.doc != nil {
		docH = min(max(h/2, 6), len(wrapDoc(t.doc, w))+1)
	}
	diagH := 0
	if len(t.diag) > 0 {
		diagH = min(len(t.diag), 6) + 1
	}
	textH := max(h-1-docH-diagH, 1)
	nlines := len(ed.Lines())
	gutter := len(strconv.Itoa(nlines)) + 2
	textW := max(w-gutter, 1)
	top, left := ed.Scroll(textH, textW)
	t.textTop, t.textLeft, t.gutter = top, left, gutter

	cur := ed.Cursor()
	selFrom, selTo, selLines, selOK := ed.Selection()
	unknown := t.unknownKeys(top, top+textH)
	out := make([]string, 0, h)
	for i := 0; i < textH; i++ {
		r := top + i
		if r >= nlines {
			out = append(out, strings.Repeat(" ", gutter-1)+edTilde.Render("~"))
			continue
		}
		num := fmt.Sprintf("%*d ", gutter-1, r+1)
		if r == cur.Row {
			num = edLineCur.Render(num)
		} else {
			num = edLineNo.Render(num)
		}
		line := ed.Line(r)
		var toks []editor.Token
		if t.file == nil || t.file.yaml {
			toks = editor.Highlight(line)
		}
		matches := ed.Matches(r)
		cells := make([]cellStyle, 0, textW)
		var runes []rune
		for c := left; c < left+textW; c++ {
			ch := ' '
			if c < len(line) {
				ch = line[c]
			} else if !(focused && r == cur.Row && c == cur.Col) {
				break
			}
			cs := cellStyle{tok: editor.TokPlain}
			for _, tk := range toks {
				if c >= tk.Start && c < tk.End {
					cs.tok = tk.Kind
					break
				}
			}
			switch {
			case ch == '\t':
				ch, cs.tok = '→', editor.TokPunct // one cell, as the editor counts it
			case ch < ' ' || ch == 0x7f:
				ch, cs.tok = '·', editor.TokPunct
			}
			cs.unknown = unknown[r]
			for _, mt := range matches {
				if c >= mt[0] && c < mt[1] {
					cs.match = true
				}
			}
			if selOK {
				p := editor.Pos{Row: r, Col: c}
				if selLines {
					cs.sel = r >= selFrom.Row && r <= selTo.Row
				} else {
					cs.sel = !p.Before(selFrom) && !selTo.Before(p)
				}
			}
			cs.curs = focused && r == cur.Row && c == cur.Col && ed.Mode() != editor.Command && ed.Mode() != editor.Search
			cells = append(cells, cs)
			runes = append(runes, ch)
		}
		var b strings.Builder
		for j := 0; j < len(cells); {
			k := j
			for k < len(cells) && cells[k] == cells[j] {
				k++
			}
			b.WriteString(cells[j].style().Render(string(runes[j:k])))
			j = k
		}
		out = append(out, num+b.String())
	}

	// completion popup
	if len(ed.Items) > 0 && focused {
		pop := t.popup(textW)
		y := cur.Row - top + 1
		if y+len(pop) > textH && cur.Row-top-len(pop) >= 0 {
			y = cur.Row - top - len(pop)
		}
		x := gutter + max(ed.CompFrom()-left, 0)
		x = min(x, max(w-lipgloss.Width(pop[0]), 0))
		out = overlayAt(out, pop, x, y)
	}

	if docH > 0 {
		out = append(out, styleSection.Render(fit("─ explain "+strings.Repeat("─", w), w)))
		doc := wrapDoc(t.doc, w)
		t.docOff = min(t.docOff, max(len(doc)-(docH-1), 0))
		for i := 0; i < docH-1; i++ {
			if j := t.docOff + i; j < len(doc) {
				l := doc[j]
				if strings.HasPrefix(l, "FIELD:") || l == "DESCRIPTION:" || l == "FIELDS:" || strings.HasPrefix(l, "ENUM:") || strings.HasPrefix(l, "DEFAULT:") {
					l = styleTitle.Render(l)
				} else if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "    ") {
					l = edKey.Render(l)
				}
				out = append(out, fit(l, w))
			} else {
				out = append(out, "")
			}
		}
	}
	if diagH > 0 {
		head := styleErr.Render("─ errors ")
		if t.diagOK {
			head = styleOK.Render("─ check ")
		}
		out = append(out, head+styleDim.Render(strings.Repeat("─", w)))
		for i := 0; i < diagH-1; i++ {
			st := styleErr
			if t.diagOK {
				st = styleOK
			}
			out = append(out, st.Render(fit(t.diag[i], w)))
		}
	}
	out = append(out, t.statusLine(m, w))
	return out
}

func (t *editTab) popup(maxW int) []string {
	items := t.ed.Items
	const shown = 8
	start := 0
	if t.ed.Selected >= shown {
		start = t.ed.Selected - shown + 1
	}
	end := min(start+shown, len(items))
	lw, dw := 0, 0
	for _, it := range items[start:end] {
		lw = max(lw, len([]rune(it.Label)))
		dw = max(dw, len([]rune(it.Detail)))
	}
	width := min(lw+dw+4, max(maxW-2, 20), 70)
	var out []string
	for i := start; i < end; i++ {
		it := items[i]
		text := " " + it.Label + strings.Repeat(" ", max(lw-len([]rune(it.Label)), 0)) + "  " + it.Detail
		text = fit(text, width)
		if i == t.ed.Selected {
			out = append(out, styleSelFocus.Render(text))
		} else {
			out = append(out, styleTopItem.Render(text))
		}
	}
	if len(items) > shown {
		out = append(out, styleTop.Render(fit(fmt.Sprintf(" %d/%d", t.ed.Selected+1, len(items)), width)))
	}
	return out
}

func (t *editTab) statusLine(m *Model, w int) string {
	ed := t.ed
	micro := ed.Keymap() == editor.MicroKeys
	switch ed.Mode() {
	case editor.Command:
		if micro {
			return fit("> "+ed.Input()+"█", w)
		}
		return fit(":"+ed.Input()+"█", w)
	case editor.Search:
		p := "/"
		switch {
		case micro:
			p = "find: "
		case ed.SearchBack():
			p = "?"
		}
		return fit(p+ed.Input()+"█", w)
	}
	mode := ed.Mode().String()
	if micro {
		mode = "EDIT"
	}
	if ed.ReadOnly && (ed.Mode() == editor.Normal || micro) {
		mode = t.modeLabel()
	}
	badge := styleMode.Render(mode)
	if ed.Mode() == editor.Insert && !ed.ReadOnly {
		badge = stylePref.Render(mode)
	}
	mid := ""
	switch {
	case ed.Message != "":
		mid = styleWarn.Render(ed.Message)
	case t.schemaErr != nil:
		mid = styleDim.Render("no schema: " + t.schemaErr.Error())
	default:
		mid = styleYKey.Render(t.fieldInfo())
	}
	cur := ed.Cursor()
	right := fmt.Sprintf(" %s %d:%d ", ed.Pending(), cur.Row+1, cur.Col+1)
	if t.modified() {
		right = " [+]" + right
	}
	if t.saving {
		right = " …" + right
	}
	left := badge + " " + mid
	space := w - lipgloss.Width(left) - lipgloss.Width(right)
	if space < 1 {
		left = fit(left, max(w-lipgloss.Width(right)-1, 0))
		space = 1
	}
	return left + strings.Repeat(" ", space) + styleDim.Render(right)
}

func (t *editTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if t.loading {
		return nil
	}
	switch e.Button {
	case tea.MouseButtonWheelUp:
		t.ed.ScrollBy(-3)
	case tea.MouseButtonWheelDown:
		t.ed.ScrollBy(3)
	case tea.MouseButtonLeft:
		if e.Action != tea.MouseActionPress {
			return nil
		}
		if y < t.ed.Height {
			t.ed.SetCursor(editor.Pos{Row: t.textTop + y, Col: t.textLeft + max(x-t.gutter, 0)})
			t.ed.Items = nil
		}
	}
	return nil
}

func (t *editTab) hints(m *Model) []string {
	h := []string{keyHint(":w", "save"), keyHint(":q", "close"), keyHint("K", "explain"), keyHint("ctrl+space", "complete"), keyHint(":check", "validate")}
	micro := t.ed != nil && t.ed.Keymap() == editor.MicroKeys
	switch {
	case t.file != nil && t.ed.ReadOnly && micro:
		h = []string{keyHint("ctrl+e edit", "edit"), keyHint("ctrl+f", "find"), keyHint("ctrl+q", "close")}
	case t.file != nil && t.ed.ReadOnly:
		h = []string{keyHint(":edit", "edit"), keyHint("/", "search"), keyHint(":q", "close")}
	case t.file != nil && micro:
		h = []string{keyHint("ctrl+s", "write"), keyHint("ctrl+q", "close"), keyHint("ctrl+e diff", "changes"), keyHint("ctrl+e e!", "reload")}
	case t.file != nil:
		h = []string{keyHint(":w", "write"), keyHint(":q", "close"), keyHint(":diff", "changes"), keyHint(":e!", "reload")}
	case t.decoded:
		h = t.secretHints()
	case micro && t.ed.ReadOnly:
		h = []string{keyHint("ctrl+e edit", "edit"), keyHint("ctrl+t", "neat"), keyHint("f1", "explain"), keyHint("ctrl+f", "find"), keyHint("ctrl+q", "close")}
	case micro:
		h = []string{keyHint("ctrl+s", "save"), keyHint("ctrl+q", "close"), keyHint("f1", "explain"), keyHint("ctrl+space", "complete"), keyHint("ctrl+e check", "validate")}
	case t.ed != nil && t.ed.ReadOnly:
		h = []string{keyHint(":edit", "edit"), keyHint("ctrl+t", "neat"), keyHint("K", "explain"), keyHint("/", "search"), keyHint(":q", "close")}
	}
	return append(h, keyHint(PrefixKey, "Periscope keys"))
}

// wrapDoc wraps documentation lines to w cells, keeping their indentation.
func wrapDoc(lines []string, w int) []string {
	var out []string
	for _, l := range lines {
		l = strings.ReplaceAll(l, "\t", "    ")
		ind := len(l) - len(strings.TrimLeft(l, " "))
		body := strings.TrimLeft(l, " ")
		if ind+len(body) <= w || w-ind < 20 {
			out = append(out, l)
			continue
		}
		for _, wl := range strings.Split(ansi.Wordwrap(body, w-ind, " "), "\n") {
			out = append(out, strings.Repeat(" ", ind)+wl)
		}
	}
	return out
}
