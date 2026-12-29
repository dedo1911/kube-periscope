package ui

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Several rows of a list can be marked (space) and then deleted, restarted,
// scaled, cordoned... together. While rows are marked the actions below
// apply to all of them; the others keep acting on the row under the cursor.

// bulkOp does one action on one object.
type bulkOp func(ctx context.Context, c *kube.Client, r kube.Resource, row kube.Row) error

type bulkAction struct {
	verb string // "Delete": shown in the question
	note string // second line of the question
	run  bulkOp
}

// bulkActions are the actions that work on marked rows, by action id.
var bulkActions = map[string]bulkAction{
	"delete": {"Delete", "This cannot be undone.", func(ctx context.Context, c *kube.Client, r kube.Resource, row kube.Row) error {
		return c.Delete(ctx, r, row.Namespace, row.Name)
	}},
	"restart": {"Restart", "Their pods are replaced with a rolling update.", func(ctx context.Context, c *kube.Client, r kube.Resource, row kube.Row) error {
		return c.Restart(ctx, r, row.Namespace, row.Name)
	}},
	"cordon": {"Cordon", "", func(ctx context.Context, c *kube.Client, _ kube.Resource, row kube.Row) error {
		return c.SetUnschedulable(ctx, row.Name, true)
	}},
	"uncordon": {"Uncordon", "", func(ctx context.Context, c *kube.Client, _ kube.Resource, row kube.Row) error {
		return c.SetUnschedulable(ctx, row.Name, false)
	}},
	"scale": {verb: "Scale"}, // asks for the replicas first
}

// canMark reports whether rows of the list can be marked.
func (l *listTab) canMark() bool {
	return !isHelm(l.res) && !isImages(l.res) && !isScrape(l.res) && !localResource(l.res) && !isFiles(l.res)
}

// toggleMark marks or unmarks the row under the cursor and goes to the next.
func (l *listTab) toggleMark() {
	r := l.selected()
	if r == nil || !l.canMark() {
		return
	}
	if _, ok := l.marked[r.Key()]; ok {
		delete(l.marked, r.Key())
	} else {
		if l.marked == nil {
			l.marked = map[string]string{}
		}
		l.marked[r.Key()] = r.UID
	}
	l.move(1)
}

// markAll marks every row shown, or unmarks everything when they all are.
func (l *listTab) markAll() {
	if l.table == nil || !l.canMark() {
		return
	}
	all := map[string]string{}
	for _, i := range l.rows {
		all[l.table.Rows[i].Key()] = l.table.Rows[i].UID
	}
	if len(all) == len(l.marked) {
		all = nil
	}
	l.marked = all
}

// markedRows returns the marked rows, in the order of the table.
func (l *listTab) markedRows() []kube.Row {
	if l.table == nil || len(l.marked) == 0 {
		return nil
	}
	var out []kube.Row
	for _, r := range l.table.Rows {
		if uid, ok := l.marked[r.Key()]; ok && uid == r.UID {
			out = append(out, r)
		}
	}
	return out
}

// pruneMarks forgets the marked objects that are gone, also when another
// one took their name.
func (l *listTab) pruneMarks() {
	if len(l.marked) == 0 {
		return
	}
	left := map[string]string{}
	for _, r := range l.markedRows() {
		left[r.Key()] = r.UID
	}
	l.marked = left
}

// openBulkMenu shows the actions for the marked rows.
func (m *Model) openBulkMenu(l *listTab, x, y int) tea.Cmd {
	rows := l.markedRows()
	mn := &menu{title: fmt.Sprintf("%d %s marked", len(rows), strings.ToLower(l.res.Display())), atX: x, atY: y}
	for _, a := range actionsFor(m, l.res, rows[0]) {
		if _, ok := bulkActions[a.id]; !ok {
			continue
		}
		mn.items = append(mn.items, menuItem{label: a.label, key: a.keys[0],
			why: func(m *Model) string { return m.bulkDenied(l.res, rows, a.id) },
			run: func(m *Model) tea.Cmd { return m.runBulk(l, a.id) }})
	}
	mn.items = append(mn.items,
		menuItem{label: "Copy names", key: "ctrl+y", run: func(m *Model) tea.Cmd {
			var names []string
			for _, r := range rows {
				names = append(names, r.Name)
			}
			return m.copyText(strings.Join(names, "\n")+"\n", plural(len(names), "name", "names"))
		}},
		menuItem{label: "Unmark all", key: "esc", run: func(*Model) tea.Cmd { l.marked = nil; return nil }},
	)
	m.overlay = mn
	return nil
}

// bulkDenied explains why action id may not run on all the rows.
func (m *Model) bulkDenied(r kube.Resource, rows []kube.Row, id string) string {
	seen := map[string]bool{}
	for _, row := range rows {
		if seen[row.Namespace] {
			continue // permissions are per namespace
		}
		seen[row.Namespace] = true
		for _, a := range actionsFor(m, r, row) {
			if a.id == id {
				if why := m.denied(a); why != "" {
					return why
				}
			}
		}
	}
	return ""
}

// runBulk asks, then runs action id on every marked row.
func (m *Model) runBulk(l *listTab, id string) tea.Cmd {
	b, r, rows := bulkActions[id], l.res, l.markedRows()
	if len(rows) == 0 || m.client == nil {
		return nil
	}
	if why := m.bulkDenied(r, rows, id); why != "" {
		return m.setStatus(b.verb+": "+why, true)
	}
	if id != "scale" {
		m.confirmBulk(l, b, rows)
		return nil
	}
	m.overlay = newPrompt(fmt.Sprintf("Scale %d %s to replicas:", len(rows), strings.ToLower(r.Display())), "", func(m *Model, v string) tea.Cmd {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 32)
		if err != nil || n < 0 {
			return m.setStatus("invalid number of replicas: "+v, true)
		}
		m.confirmBulk(l, bulkAction{fmt.Sprintf("Scale to %d:", n), "", func(ctx context.Context, c *kube.Client, r kube.Resource, row kube.Row) error {
			return c.Scale(ctx, r, row.Namespace, row.Name, n)
		}}, rows)
		return nil
	})
	return nil
}

func (m *Model) confirmBulk(l *listTab, b bulkAction, rows []kube.Row) {
	r, c := l.res, m.client
	what := fmt.Sprintf("%d %s", len(rows), strings.ToLower(r.Display()))
	typed := what // what to type where the context asks for a name
	if len(rows) == 1 {
		what, typed = objName(r, rows[0]), rows[0].Name
	}
	msg := b.verb + " " + what + "?"
	for i, row := range rows {
		if i == 12 {
			msg += fmt.Sprintf("\n  … and %d more", len(rows)-i)
			break
		}
		msg += "\n  • " + row.Key()
	}
	if b.note != "" {
		msg += "\n" + b.note
	}
	m.ask(typed, msg, strings.Fields(b.verb)[0], func(m *Model) tea.Cmd {
		if m.client != c {
			return nil
		}
		l.marked = nil
		t := newOutputTab(m, strings.ToLower(strings.TrimSuffix(b.verb, ":"))+" "+what, "BULK", b.verb+" "+what)
		m.addTab(t)
		go func() { t.finish(bulkRun(t.ctx, c, r, rows, b.run, t)) }()
		return nil
	})
}

// bulkRun runs op on the rows, a few at a time, writing the outcome of each.
func bulkRun(ctx context.Context, c *kube.Client, r kube.Resource, rows []kube.Row, op bulkOp, out *outputTab) error {
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed int
		sem    = make(chan struct{}, 5)
	)
	for _, row := range slices.Clone(rows) {
		sem <- struct{}{}
		if ctx.Err() != nil {
			<-sem
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			octx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := op(octx, c, r, row); err != nil {
				mu.Lock()
				failed++
				mu.Unlock()
				fmt.Fprintf(out, "✗ %s: %s\n", row.Key(), kube.FirstLine(err.Error()))
				return
			}
			fmt.Fprintf(out, "✓ %s\n", row.Key())
		})
	}
	wg.Wait()
	if failed > 0 {
		return fmt.Errorf("%d of %d failed", failed, len(rows))
	}
	return ctx.Err()
}
