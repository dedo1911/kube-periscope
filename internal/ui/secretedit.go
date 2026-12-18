package ui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

// openSecretEditor edits the decoded values of a secret.
func (m *Model) openSecretEditor(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if m.client.ReadOnly {
		return m.denyReadOnly("Edit decoded data")
	}
	for i, tb := range m.tabs {
		if t, ok := tb.(*editTab); ok && t.decoded && t.ns == row.Namespace && t.name == row.Name {
			m.active, m.focus = i, focusMain
			return nil
		}
	}
	t := &editTab{tabID: m.newID(), res: r, ns: row.Namespace, name: row.Name, ed: m.newEditor(), loading: true, decoded: true}
	t.ed.KeepTabs = true // a value is kept as it is
	m.addTab(t)
	return t.loadSecret(m)
}

func (t *editTab) loadSecret(m *Model) tea.Cmd {
	c, ns, name, id := m.client, t.ns, t.name, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		doc, err := c.SecretDoc(ctx, ns, name)
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			t := m.editTabByID(id)
			if t == nil {
				return nil
			}
			return t.secretLoaded(m, doc, err)
		}}
	}
}

func (t *editTab) secretLoaded(m *Model, doc *kube.SecretDoc, err error) tea.Cmd {
	text := ""
	if err == nil {
		text, err = doc.Text()
	}
	if err == nil {
		t.secret = doc
		if doc.Immutable {
			t.ed.ReadOnly = true
			t.ed.Message = "this secret is immutable: delete it and create it again to change it"
		}
	}
	return m.onEditLoaded(editLoadedMsg{tab: t.tabID, text: text, err: err})
}

// secretCommand runs the ":" commands that differ for decoded values.
func (t *editTab) secretCommand(m *Model, name string) (tea.Cmd, bool) {
	switch name {
	case "w", "write", "up", "update":
		return t.saveSecret(m, false, false), true
	case "w!", "write!":
		return t.saveSecret(m, true, false), true
	case "wq", "x", "xit", "exit":
		if name == "x" && !t.modified() {
			return t.closeSelf(m), true
		}
		return t.saveSecret(m, false, true), true
	case "wq!", "x!":
		return t.saveSecret(m, true, true), true
	case "diff":
		d := unifiedDiff(t.original, t.ed.Text(), 3)
		if len(d) == 0 {
			t.ed.Message = "no changes"
			return nil, true
		}
		m.overlay = newDiffView("Changes to the values of secret/"+t.name+" (not saved)", d, nil)
		return nil, true
	case "e!", "edit!":
		t.diag = nil
		t.loading = true
		return t.loadSecret(m), true
	case "e", "edit":
		if t.secret != nil && t.secret.Immutable {
			t.ed.Message = "this secret is immutable"
			return nil, true
		}
	case "check", "validate", "dry", "dryrun":
		if t.secret == nil {
			return nil, true
		}
		if err := t.secret.CheckSecretText(t.ed.Text()); err != nil {
			t.secretFailed(err)
			return nil, true
		}
		t.diag, t.ed.Message = nil, "valid"
		return nil, true
	}
	return nil, false
}

func (t *editTab) secretFailed(err error) {
	t.diag, t.diagOK = errorLines(err.Error()), false
	t.ed.Message = "not saved: see the errors below"
	if apierrors.IsConflict(err) {
		hint := "The secret changed on the server: :e! reloads it (your changes are lost; u undoes the reload), :w! saves your keys all the same."
		if t.ed.Keymap() == editor.MicroKeys {
			hint = "The secret changed on the server: ctrl+e then e! reloads it (your changes are lost; ctrl+z undoes the reload), w! saves your keys all the same."
		}
		t.diag = append(t.diag, hint)
	}
	if line := yamlErrorLine(err.Error()); line > 0 {
		t.ed.SetCursor(editor.Pos{Row: line - 1})
	}
}

// saveSecret encodes the values and saves the keys that changed; unless
// forced (:w!) the changes are shown first (confirmApply).
func (t *editTab) saveSecret(m *Model, force, quit bool) tea.Cmd {
	switch {
	case m.client == nil || t.saving || t.loading || t.secret == nil:
		return nil
	case t.ed.ReadOnly:
		t.ed.Message = "view only"
		return nil
	case !t.modified():
		t.ed.Message = "no changes"
		if quit {
			return t.closeSelf(m)
		}
		return nil
	}
	if err := t.secret.CheckSecretText(t.ed.Text()); err != nil {
		t.secretFailed(err)
		return nil
	}
	save := func(m *Model) tea.Cmd {
		return m.typeName(t.name, "Save the values of secret/"+t.name, func(m *Model) tea.Cmd { return t.doSaveSecret(m, force, quit) })
	}
	if force || !m.cfg.confirmApply() {
		return save(m)
	}
	m.overlay = newDiffView("Save these values in secret/"+t.name+"?", unifiedDiff(t.original, t.ed.Text(), 3), save)
	return nil
}

func (t *editTab) doSaveSecret(m *Model, force, quit bool) tea.Cmd {
	if t.saving || m.client == nil {
		return nil
	}
	t.saving = true
	t.ed.Message = "saving…"
	c, doc, text, id, name := m.client, t.secret, t.ed.Text(), t.tabID, t.name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		saved, err := c.SaveSecretDoc(ctx, doc, text, force)
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			t := m.editTabByID(id)
			if t == nil {
				if err != nil {
					return m.setStatus("secret/"+name+": "+err.Error(), true)
				}
				return m.setStatus("secret/"+name+" saved", false)
			}
			t.saving = false
			if err != nil {
				t.secretFailed(err)
				return nil
			}
			t.diag, t.secret, t.original = nil, saved, text
			t.ed.Message = "saved"
			if quit {
				t.closeSelf(m)
			}
			return tea.Batch(m.setStatus("secret/"+name+" saved", false), m.reloadSecretTab(doc.Namespace, name))
		}}
	}
}

// reloadSecretTab reads again the decoded view of a secret just edited.
func (m *Model) reloadSecretTab(ns, name string) tea.Cmd {
	for _, tb := range m.tabs {
		if st, ok := tb.(*secretTab); ok && st.ns == ns && st.name == name {
			return st.load(m)
		}
	}
	return nil
}

func (t *editTab) secretHints() []string {
	if t.ed.Keymap() == editor.MicroKeys {
		return []string{keyHint("ctrl+s", "save"), keyHint("ctrl+q", "close"), keyHint("ctrl+e diff", "changes"), keyHint("ctrl+e e!", "reload")}
	}
	return []string{keyHint(":w", "save"), keyHint(":q", "close"), keyHint(":diff", "changes"), keyHint(":e!", "reload")}
}

// secretTitle is the title of the panel of a secret's values.
func (t *editTab) secretTitle() string {
	s := "Secret · " + t.name + " · decoded values"
	if t.ns != "" {
		s += " · " + t.ns
	}
	if t.modified() {
		s += " [+]"
	}
	return strings.TrimSpace(s)
}
