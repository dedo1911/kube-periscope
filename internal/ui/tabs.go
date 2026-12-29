package ui

import (
	tea "github.com/charmbracelet/bubbletea"
)

// tab is the content of one tab in the main panel.
type tab interface {
	id() int
	title() string
	// boxTitle is shown on the panel border.
	boxTitle(m *Model) string
	// lines renders the content, exactly h lines of w cells at most.
	lines(m *Model, w, h int, focused bool) []string
	// key handles a key; handled=false lets the global keys run.
	key(m *Model, k tea.KeyMsg) (handled bool, cmd tea.Cmd)
	// mouse handles an event at (x, y) relative to the content; e keeps
	// the screen coordinates.
	mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd
	// hints are shown in the status bar.
	hints(m *Model) []string
	close()
}

// resizer is implemented by tabs that must know the content size (shells).
type resizer interface{ resize(w, h int) }

// mode is the label of the status bar badge.
func tabMode(t tab) string {
	switch t := t.(type) {
	case *listTab:
		return "LIST"
	case *textTab:
		return t.mode()
	case *reportTab:
		return "REPORT"
	case *logTab:
		return "LOGS"
	case *termTab:
		return "SHELL"
	case *pfTab:
		return "FORWARDS"
	case *topTab:
		return "TOP"
	case *metricsTab:
		return "METRICS"
	case *scrapeTab:
		return "ENDPOINT"
	case *dashTab:
		if t.obj != nil {
			return "OVERVIEW"
		}
		return "DASHBOARD"
	case *helmTab:
		return "HELM"
	case *imagesTab:
		return "IMAGES"
	case *editTab:
		return t.modeLabel()
	case *outputTab:
		return t.modeName()
	case *secretTab:
		return "SECRET"
	case *relatedTab:
		return "RELATED"
	case *contextsTab:
		return "CONTEXTS"
	case *fileTab:
		return "FILES"
	case *pluginsTab:
		return "PLUGINS"
	}
	return ""
}
