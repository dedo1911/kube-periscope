package ui

import (
	"fmt"
	"os/exec"
	"runtime"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// pfTab lists the active port-forwards.
type pfTab struct {
	tabID  int
	cursor int
	spans  [][2][2]int // per row: [open], [stop] button columns
}

// Rows start at content line 1 (line 0 is the header).
const pfRowsY = 1

func (t *pfTab) id() int                  { return t.tabID }
func (t *pfTab) title() string            { return "Port Forwards" }
func (t *pfTab) boxTitle(m *Model) string { return fmt.Sprintf("Port Forwards · %d", len(m.forwards)) }
func (t *pfTab) close()                   {}

func (t *pfTab) selected(m *Model) *forward {
	if t.cursor < 0 || t.cursor >= len(m.forwards) {
		return nil
	}
	return m.forwards[t.cursor]
}

func (t *pfTab) stopSelected(m *Model) tea.Cmd {
	f := t.selected(m)
	if f == nil {
		return nil
	}
	f.stop()
	m.forwards = append(m.forwards[:t.cursor], m.forwards[t.cursor+1:]...)
	t.cursor = min(t.cursor, max(len(m.forwards)-1, 0))
	return m.setStatus("stopped "+f.String(), false)
}

func podOf(f *forward) string {
	if f.conn == nil || f.res.Is("", "pods") && f.conn.Pod == f.name {
		return ""
	}
	return f.conn.Pod
}

func openURL(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func (t *pfTab) openSelected(m *Model) tea.Cmd {
	f := t.selected(m)
	if f == nil {
		return nil
	}
	if f.conn == nil {
		return m.setStatus(f.String()+" is not connected", true)
	}
	url := fmt.Sprintf("http://localhost:%d", f.local)
	if err := openURL(url); err != nil {
		return m.errStatus(err)
	}
	return m.setStatus("opened "+url, false)
}

func (t *pfTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "up", "k":
		t.cursor = max(t.cursor-1, 0)
	case "down", "j":
		t.cursor = min(t.cursor+1, max(len(m.forwards)-1, 0))
	case "d", "delete", "ctrl+d", "s":
		return true, t.stopSelected(m)
	case "enter", "o":
		return true, t.openSelected(m)
	case "r":
		if f := t.selected(m); f != nil && f.conn == nil {
			return true, m.connectForward(f)
		}
	default:
		return false, nil
	}
	return true, nil
}

func (t *pfTab) hints(m *Model) []string {
	return []string{keyHint("⏎", "open in browser"), keyHint("d", "stop"), keyHint("r", "retry now"), keyHint("f", "on a pod/service: new forward")}
}

func (t *pfTab) lines(m *Model, w, h int, focused bool) []string {
	out := []string{styleHeader.Render(fit(fmt.Sprintf(" %-22s %-40s %-14s %s", "LOCAL", "TARGET", "NAMESPACE", "STATE"), w))}
	t.spans = t.spans[:0]
	if len(m.forwards) == 0 {
		return append(out, "", styleDim.Render(" No port-forwards. Select a pod, service or deployment and press f"),
			styleDim.Render(" (or right click → Port forward)."))
	}
	for i, f := range m.forwards {
		state := styleOK.Render("● active") + styleDim.Render(" "+podOf(f))
		switch {
		case f.conn == nil && f.err != nil:
			state = styleErr.Render("⚠ retrying: " + kube.FirstLine(f.err.Error()))
		case f.conn == nil:
			state = styleWarn.Render("connecting…")
		}
		left := fmt.Sprintf(" %-22s %-40s %-14s ", fmt.Sprintf("localhost:%d", f.local),
			trunc(fmt.Sprintf("%s:%d", f.target(), f.remote), 40), trunc(f.ns, 14))
		btns, spans := renderButtons([]button{{label: "open"}, {label: "stop"}}, len([]rune(left)))
		line := left + btns + "  " + state
		t.spans = append(t.spans, [2][2]int{spans[0], spans[1]})
		if i == t.cursor {
			st := styleSelected
			if focused {
				st = styleSelFocus
			}
			line = st.Render(fit(left, len([]rune(left)))) + btns + "  " + state
		}
		out = append(out, fit(line, w))
	}
	return out
}

func (t *pfTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		t.cursor = max(t.cursor-1, 0)
		return nil
	case tea.MouseButtonWheelDown:
		t.cursor = min(t.cursor+1, max(len(m.forwards)-1, 0))
		return nil
	}
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft {
		return nil
	}
	idx := y - pfRowsY
	if idx < 0 || idx >= len(m.forwards) {
		return nil
	}
	t.cursor = idx
	if idx < len(t.spans) {
		sp := t.spans[idx]
		switch {
		case x >= sp[0][0] && x < sp[0][1]:
			return t.openSelected(m)
		case x >= sp[1][0] && x < sp[1][1]:
			return t.stopSelected(m)
		}
	}
	return nil
}
