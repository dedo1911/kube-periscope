package ui

import (
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
)

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	mm, cmd := m.update(msg)
	if len(m.permQueue) > 0 {
		cmd = tea.Batch(cmd, m.checkPerms())
	}
	return mm, cmd
}

func (m *Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case permsMsg:
		return m, nil
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.resizeAll()
		return m, nil
	case dirtyMsg:
		return m, waitDirty(m.dirty)
	case tickMsg:
		m.saveState()
		return m, tick() // redraw ages and port-forward states
	case clearStatusMsg:
		if msg.seq == m.statusSeq {
			m.status = ""
		}
		return m, nil
	case statusMsg:
		return m, m.setStatus(msg.text, msg.err)
	case cmdMsg:
		if msg.on != nil && msg.on != m.client {
			return m, nil
		}
		return m, msg.fn(m)
	case authDoneMsg:
		if msg.seq != m.connSeq {
			return m, nil // switched to another context meanwhile
		}
		if msg.err != nil {
			return m, m.onConnected(connectedMsg{seq: msg.seq, err: fmt.Errorf("authentication: %w", msg.err)})
		}
		if m.authed == nil {
			m.authed = map[string]bool{}
		}
		m.authed[msg.context] = true
		return m, m.dialCmd(msg.context)
	case connectedMsg:
		return m, m.onConnected(msg)
	case listUpdateMsg:
		if l, ok := m.tabByID(msg.tab).(*listTab); ok && msg.watch == l.watch {
			l.apply(msg.u)
		}
		return m, nil
	case textMsg:
		if t, ok := m.tabByID(msg.tab).(*textTab); ok {
			t.loaded(msg.text, msg.err)
		}
		return m, nil
	case kubeconfigEditedMsg:
		return m, m.onKubeconfigEdited(msg)
	case remoteKubeconfigMsg:
		return m, m.onRemoteKubeconfig(msg)
	case bastionDoneMsg:
		return m, m.onBastionDone(msg)
	case pluginsIndexMsg:
		return m, m.onPluginsIndex(msg)
	case pluginsReloadMsg:
		if t := m.pluginsTab(); t != nil {
			t.reload()
		}
		return m, nil
	case contextsTickMsg:
		if t, ok := m.tabByID(msg.tab).(*contextsTab); ok {
			if m.overlay == nil && !t.filtering {
				t.reload(m)
			}
			return m, t.tick()
		}
		return m, nil
	case secretMsg:
		if t, ok := m.tabByID(msg.tab).(*secretTab); ok {
			t.loaded(msg)
		}
		return m, nil
	case relatedMsg:
		if t, ok := m.tabByID(msg.tab).(*relatedTab); ok {
			t.loaded(msg)
		}
		return m, nil
	case editLoadedMsg:
		return m, m.onEditLoaded(msg)
	case editSchemaMsg:
		return m, m.onEditSchema(msg)
	case editSavedMsg:
		return m, m.onEditSaved(msg)
	case editDiffMsg:
		return m, m.onEditDiff(msg)
	case extDetectedMsg:
		if msg.client == m.client {
			m.alertmanager, m.opencost, m.linstor = msg.alertmanager, msg.opencost, msg.linstor
			m.loki = msg.loki
			m.sidebar.setExtensions(m.extensionViews())
			cmd := m.openPendingViews()
			if msg.lokiErr != nil {
				cmd = tea.Batch(cmd, m.setStatus("past logs: "+msg.lokiErr.Error(), true))
			}
			return m, cmd
		}
		return m, nil
	case dashMsg:
		if t, ok := m.tabByID(msg.tab).(*dashTab); ok {
			return m, t.apply(m, msg)
		}
		return m, nil
	case helmMsg:
		if t, ok := m.tabByID(msg.tab).(*helmTab); ok {
			return m, t.applyHelm(m, msg)
		}
		return m, nil
	case imagesMsg:
		if t, ok := m.tabByID(msg.tab).(*imagesTab); ok {
			return m, t.applyImages(m, msg)
		}
		return m, nil
	case imageVersionsMsg:
		if t, ok := m.tabByID(msg.tab).(*imagesTab); ok {
			return m, t.applyVersions(m, msg)
		}
		return m, nil
	case promMsg:
		return m, m.onProm(msg)
	case metricsMsg:
		if t, ok := m.tabByID(msg.tab).(*metricsTab); ok {
			return m, t.apply(m, msg)
		}
		return m, nil
	case scrapeMsg:
		if t, ok := m.tabByID(msg.tab).(*scrapeTab); ok {
			return m, t.applyScrape(m, msg)
		}
		return m, nil
	case refreshMsg:
		return m, m.onRefresh(msg)
	case topMsg:
		if t, ok := m.tabByID(msg.tab).(*topTab); ok {
			return m, t.applyTop(m, msg)
		}
		return m, nil
	case logPodsMsg:
		if t, ok := m.tabByID(msg.tab).(*logTab); ok && msg.err == nil {
			t.setPods(msg.pods)
		}
		return m, nil
	case editDoneMsg:
		return m, m.editDone(msg)
	case pfStartedMsg:
		return m, m.onForwardStarted(msg)
	case pfEndedMsg:
		return m, m.onForwardEnded(msg)
	case pfRetryMsg:
		return m, m.onForwardRetry(msg)
	case filesMsg:
		if t, ok := m.tabByID(msg.tab).(*fileTab); ok {
			return m, t.loaded(m, msg)
		}
		return m, nil
	case tea.KeyMsg:
		return m, m.handleKey(msg)
	case tea.MouseMsg:
		return m, m.handleMouse(msg)
	}
	return m, nil
}

func (m *Model) handleKey(k tea.KeyMsg) tea.Cmd {
	if m.overlay != nil {
		o := m.overlay
		done, cmd := o.key(m, k)
		m.closeOverlay(o, done)
		return cmd
	}
	// Shell tabs get every key except the prefix.
	if t, ok := m.activeTab().(*termTab); ok && m.focus == focusMain {
		return m.handleTermKey(t, k)
	}
	// Fast typing can deliver several runes in one event ("/web"): handle
	// them one by one so that commands and text input both work.
	if k.Type == tea.KeyRunes && len(k.Runes) > 1 && !k.Paste {
		var cmds []tea.Cmd
		for _, r := range k.Runes {
			cmds = append(cmds, m.handleKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}, Alt: k.Alt}))
		}
		return tea.Batch(cmds...)
	}
	if m.focus == focusSidebar {
		if handled, cmd := m.sidebar.key(m, k); handled {
			return cmd
		}
	} else if t := m.activeTab(); t != nil {
		if handled, cmd := t.key(m, k); handled {
			return cmd
		}
	}
	return m.globalKey(k)
}

// globalKey handles the keys shared by the sidebar and every tab except
// shells.
func (m *Model) globalKey(k tea.KeyMsg) tea.Cmd {
	if k.Alt && k.Type == tea.KeyRunes && len(k.Runes) == 1 {
		switch r := k.Runes[0]; {
		case r >= '1' && r <= '9':
			m.selectTab(int(r - '1'))
			return nil
		}
	}
	key := m.keys.globalKey(k.String())
	switch key {
	case "q", "ctrl+c":
		return m.quit()
	case "?", "f1":
		m.overlay = newHelp()
	case "tab", "esc":
		m.toggleFocus()
	case "ctrl+b":
		m.showSidebar = !m.showSidebar
		if !m.showSidebar {
			m.focus = focusMain
		}
		m.resizeAll()
	case "[", "ctrl+left", "shift+tab":
		m.moveTab(-1)
	case "]", "ctrl+right":
		m.moveTab(1)
	case "1", "2", "3", "4", "5", "6", "7", "8", "9":
		m.selectTab(int(key[0] - '1'))
	case "x", "ctrl+w":
		m.askCloseTab(m.active)
	case ":", "ctrl+p":
		return m.pickResource()
	case "c":
		return m.pickContext()
	case "n":
		return m.pickNamespace()
	case "A":
		return m.setNamespace("")
	case "P":
		m.openForwardsTab()
	case "ctrl+r":
		if m.client != nil {
			return tea.Batch(m.rediscover(), m.setStatus("reloading API resources…", false))
		}
		return m.connectCmd(m.opts.Context)
	}
	return nil
}

// closeOverlay closes o when it is done, unless the action it ran opened
// another overlay (a menu entry asking for confirmation, a prompt followed
// by a confirm, ...).
func (m *Model) closeOverlay(o overlay, done bool) {
	if done && m.overlay == o {
		m.overlay = nil
	}
}

func (m *Model) toggleFocus() {
	if m.focus == focusMain {
		m.focus = focusSidebar
		if !m.showSidebar {
			m.showSidebar = true
			m.resizeAll()
		}
	} else if len(m.tabs) > 0 {
		m.focus = focusMain
	}
}

// handleTermKey: in a shell every key goes to the remote program, except
// ctrl+g which introduces a Periscope command (as in go-hopper).
func (m *Model) handleTermKey(t *termTab, k tea.KeyMsg) tea.Cmd {
	if t.scrolling {
		t.scrollKey(m, k)
		return nil
	}
	if m.prefix {
		m.prefix = false
		switch key := k.String(); key {
		case PrefixKey:
			t.sess.Write([]byte{0x07})
		case "s", "tab", "esc":
			m.toggleFocus()
		case "n", "l", "right", "]":
			m.moveTab(1)
		case "p", "h", "left", "[":
			m.moveTab(-1)
		case "u", "pgup":
			if t.sess.AltScreen() {
				return m.setStatus("no history while a full-screen program is running", true)
			}
			t.scrolling = true
			_, rows := m.contentSize()
			t.sess.ScrollBy(rows - 1)
		case "1", "2", "3", "4", "5", "6", "7", "8", "9":
			m.selectTab(int(key[0] - '1'))
		case "x", "w":
			m.askCloseTab(m.active)
		case "r":
			t.restart()
		case "b", "z":
			m.showSidebar = !m.showSidebar
			m.resizeAll()
		case ":":
			return m.pickResource()
		case "?":
			m.overlay = newHelp()
		case "q":
			return m.quit()
		}
		return nil
	}
	if k.String() == PrefixKey {
		m.prefix = true
		return nil
	}
	if k.Alt && k.Type == tea.KeyRunes && len(k.Runes) == 1 && k.Runes[0] >= '1' && k.Runes[0] <= '9' {
		m.selectTab(int(k.Runes[0] - '1'))
		return nil
	}
	if dead, _ := t.sess.Exited(); dead {
		switch k.String() {
		case "enter", "r":
			t.restart()
		case "x", "q", "esc":
			m.closeTab(m.active)
		}
		return nil
	}
	modes := t.sess.Modes()
	if b := keyBytes(k, modes.AppCursor, modes.BracketedPaste); len(b) > 0 {
		t.sess.Write(b)
	}
	return nil
}
