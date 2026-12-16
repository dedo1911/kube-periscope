package ui

import (
	"fmt"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// refresher reloads a view periodically. There is one timer at a time: each
// schedule replaces the previous one, so reloading by hand does not add to
// the polling. The interval is chosen by the user for each kind of view, and
// kept between runs.
type refresher struct {
	kind  string        // key of the saved interval
	def   time.Duration // interval when none was chosen
	seq   int           // the current timer
	busy  bool          // a fetch is running
	again bool          // what is being fetched is no longer wanted: fetch again
}

type refreshMsg struct{ tab, seq int }

// refreshable is a tab reloaded by its refresher.
type refreshable interface {
	tab
	auto() *refresher
	fetch(m *Model) tea.Cmd
}

// refreshChoices are the intervals offered; 0 is off.
var refreshChoices = []time.Duration{0, 5 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}

func (r *refresher) auto() *refresher { return r }

func (r *refresher) interval(m *Model) time.Duration {
	if s, ok := m.state.Refresh[r.kind]; ok && s >= 0 {
		return time.Duration(s) * time.Second
	}
	return r.def
}

// begin marks a fetch as started; false when one is already running.
func (r *refresher) begin() bool {
	if r.busy {
		return false
	}
	r.busy = true
	return true
}

// refetch fetches for a new target (namespace, node, time range): the result
// of a fetch already running is thrown away.
func refetch(m *Model, t refreshable) tea.Cmd {
	if r := t.auto(); r.busy {
		r.again = true
		return nil
	}
	return t.fetch(m)
}

// end marks the fetch as done. When its result is stale, cmd fetches again
// and the result must not be used.
func end(m *Model, t refreshable) (stale bool, cmd tea.Cmd) {
	r := t.auto()
	r.busy = false
	if r.again {
		r.again = false
		return true, t.fetch(m)
	}
	return false, schedule(m, t)
}

// schedule starts the timer of the next refresh, in place of the current one.
func schedule(m *Model, t refreshable) tea.Cmd {
	r := t.auto()
	r.seq++
	d := r.interval(m)
	if d <= 0 {
		return nil
	}
	msg := refreshMsg{t.id(), r.seq}
	return tea.Tick(d, func(time.Time) tea.Msg { return msg })
}

func (m *Model) onRefresh(msg refreshMsg) tea.Cmd {
	if t, ok := m.tabByID(msg.tab).(refreshable); ok && t.auto().seq == msg.seq {
		return t.fetch(m)
	}
	return nil
}

func refreshLabel(d time.Duration) string {
	switch {
	case d <= 0:
		return "off"
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%ds", int(d.Seconds()))
}

// refreshButtons are the "refresh now" and "every N" buttons of a view.
func refreshButtons(m *Model, t refreshable) []button {
	d := t.auto().interval(m)
	return []button{
		{label: "↻ refresh", act: t.fetch},
		{label: "auto: " + refreshLabel(d) + " ▾", on: d > 0, act: func(m *Model) tea.Cmd { return pickRefresh(m, t) }},
	}
}

// pickRefresh asks how often to reload a view.
func pickRefresh(m *Model, t refreshable) tea.Cmd {
	r := t.auto()
	var items []string
	values := map[string]time.Duration{}
	for _, d := range refreshChoices {
		items = append(items, refreshLabel(d))
		values[refreshLabel(d)] = d
	}
	m.overlay = newPicker("Refresh automatically every (or type a number of seconds)", items, refreshLabel(r.interval(m)), true, func(m *Model, v string) tea.Cmd {
		d, ok := values[v]
		if !ok {
			var s int
			if _, err := fmt.Sscanf(v, "%d", &s); err != nil || s < 2 || s > 3600 {
				return m.setStatus("the interval is a number of seconds from 2 to 3600", true)
			}
			d = time.Duration(s) * time.Second
		}
		m.state.Refresh[r.kind] = int(d.Seconds())
		if r.busy {
			return nil // scheduled when it ends
		}
		return schedule(m, t)
	})
	return nil
}
