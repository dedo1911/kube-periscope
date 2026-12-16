package ui

import (
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const doubleClick = 400 * time.Millisecond

func (m *Model) handleMouse(e tea.MouseMsg) tea.Cmd {
	if !m.opts.Mouse {
		return nil
	}
	wheel := tea.MouseEvent(e).IsWheel()
	press := e.Action == tea.MouseActionPress && !wheel

	if m.overlay != nil {
		_, _, _ = m.overlay.render(m) // refresh its placement
		p := placement(m.overlay)
		if p.inside(e.X, e.Y) {
			o := m.overlay
			done, cmd := o.mouse(m, e, e.X-p.x, e.Y-p.y)
			m.closeOverlay(o, done)
			return cmd
		}
		if press {
			m.overlay = nil // click outside closes it
		}
		return nil
	}
	if m.prefix && press {
		m.prefix = false
	}

	switch {
	case e.Y == 0:
		if !press || e.Button != tea.MouseButtonLeft {
			return nil
		}
		switch {
		case e.X >= m.ctxX[0] && e.X < m.ctxX[1]:
			return m.pickContext()
		case e.X >= m.nsX[0] && e.X < m.nsX[1]:
			return m.pickNamespace()
		case e.X >= m.helpX[0] && e.X < m.helpX[1]:
			m.overlay = newHelp()
		}
		return nil
	case e.Y >= m.h-1:
		return nil // status bar
	}

	sw := m.sidebarWidth()
	if e.X < sw {
		return m.sidebar.mouse(m, e, m.h-2)
	}
	if e.Y == tabBarY {
		return m.mouseTabs(e)
	}
	t := m.activeTab()
	if t == nil {
		if press {
			m.focus = focusMain
		}
		return nil
	}
	cw, ch := m.contentSize()
	x, y := e.X-sw-1, e.Y-contentY
	if press {
		m.focus = focusMain
	}
	_, isTerm := t.(*termTab)
	if !isTerm && (x < 0 || y < 0 || x >= cw || y >= ch) {
		return nil
	}
	return t.mouse(m, e, x, y)
}

func placement(o overlay) placed {
	switch o := o.(type) {
	case *picker:
		return o.placed
	case *menu:
		return o.placed
	case *confirm:
		return o.placed
	case *prompt:
		return o.placed
	case *help:
		return o.placed
	case *checklist:
		return o.placed
	case *diffView:
		return o.placed
	}
	return placed{}
}

func (m *Model) mouseTabs(e tea.MouseMsg) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		m.moveTab(-1)
		return nil
	case tea.MouseButtonWheelDown:
		m.moveTab(1)
		return nil
	}
	if e.Action != tea.MouseActionPress {
		return nil
	}
	for j, r := range m.tabX {
		i := m.tabStart + j
		if e.X < r[0] || e.X >= r[2] || i >= len(m.tabs) {
			continue
		}
		switch e.Button {
		case tea.MouseButtonLeft:
			if e.X >= r[1] {
				m.askCloseTab(i)
				return nil
			}
			m.active = i
			m.focus = focusMain
		case tea.MouseButtonMiddle:
			m.askCloseTab(i)
		}
		return nil
	}
	return nil
}
