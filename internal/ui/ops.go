package ui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// ---- drain --------------------------------------------------------------------------

func (m *Model) drainNode(r kube.Resource, row kube.Row) tea.Cmd {
	c, node := m.client, row.Name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		plan, err := c.PlanDrain(ctx, node, kube.DrainOptions{})
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.ask(node, drainMessage(node, plan), drainYes(plan), func(m *Model) tea.Cmd {
				o := kube.DrainOptions{}
				if len(plan.Problems) > 0 {
					o.Force, o.DeleteEmptyDirData = true, true
				}
				return m.startDrain(node, o)
			})
			return nil
		}}
	}
}

func drainYes(plan kube.DrainPlan) string {
	if len(plan.Problems) > 0 {
		return "Drain anyway"
	}
	return "Drain"
}

func drainMessage(node string, plan kube.DrainPlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Drain node %s?\nIt is cordoned, then %s evicted (PodDisruptionBudgets are respected).", node,
		plural(len(plan.Evict), "pod is", "pods are"))
	if len(plan.Ignored) > 0 {
		fmt.Fprintf(&b, "\n%s left alone (DaemonSet, static, terminating).", plural(len(plan.Ignored), "pod is", "pods are"))
	}
	if len(plan.Problems) > 0 {
		b.WriteString("\n\nThese pods stop a normal drain; draining anyway deletes them, or their emptyDir data:")
		for i, p := range plan.Problems {
			if i == 6 {
				fmt.Fprintf(&b, "\n  … and %d more", len(plan.Problems)-i)
				break
			}
			b.WriteString("\n  • " + p)
		}
	}
	b.WriteString(budgetLines(plan))
	return b.String()
}

func (m *Model) startDrain(node string, o kube.DrainOptions) tea.Cmd {
	c := m.client
	t := newOutputTab(m, "drain "+node, "DRAIN", "Drain · node/"+node)
	m.addTab(t)
	go func() {
		err := c.Drain(t.ctx, node, o, t)
		t.finish(err)
	}()
	return nil
}

// ---- cron jobs ---------------------------------------------------------------------

func (m *Model) triggerCronJob(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	m.ask(row.Name, "Run cronjob/"+row.Name+" now?\nA job is created from its template.", "Run", func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			job, err := c.TriggerCronJob(ctx, row.Namespace, row.Name)
			if err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{"job " + job + " created", false}
		}
	})
	return nil
}

func (m *Model) suspendCronJob(row kube.Row, suspend bool) tea.Cmd {
	c := m.client
	verb := "suspended"
	if !suspend {
		verb = "resumed"
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		if err := c.SetCronJobSuspend(ctx, row.Namespace, row.Name, suspend); err != nil {
			return statusMsg{err.Error(), true}
		}
		return statusMsg{"cronjob/" + row.Name + " " + verb, false}
	}
}

// ---- rollout history -------------------------------------------------------------------

func (m *Model) rolloutHistory(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		revs, err := c.Revisions(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if len(revs) == 0 {
			return statusMsg{"no rollout history for " + objName(r, row), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd { return m.pickRevision(r, row, revs) }}
	}
}

func revisionLabel(rv kube.Revision) string {
	s := fmt.Sprintf("rev %-3d", rv.Number)
	if rv.Current {
		s += " ● current"
	} else {
		s += "          "
	}
	s += fmt.Sprintf("  %-5s", age(rv.Created))
	if len(rv.Images) > 0 {
		s += "  " + strings.Join(rv.Images, ", ")
	}
	if rv.Cause != "" {
		s += "  · " + rv.Cause
	}
	return s
}

func (m *Model) pickRevision(r kube.Resource, row kube.Row, revs []kube.Revision) tea.Cmd {
	items := make([]string, len(revs))
	byLabel := map[string]kube.Revision{}
	cur := ""
	for i, rv := range revs {
		items[i] = revisionLabel(rv)
		byLabel[items[i]] = rv
		if rv.Current {
			cur = items[i]
		}
	}
	var current kube.Revision
	for _, rv := range revs {
		if rv.Current {
			current = rv
		}
	}
	m.overlay = newPicker("Rollout history of "+objName(r, row)+" · enter compares with the current one", items, cur, false, func(m *Model, v string) tea.Cmd {
		rv := byLabel[v]
		if rv.Current {
			return m.setStatus(fmt.Sprintf("revision %d is the current one", rv.Number), false)
		}
		c := m.client
		rollback := func(m *Model) tea.Cmd {
			return func() tea.Msg {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				if err := c.Rollback(ctx, r, row.Namespace, row.Name, rv.Number); err != nil {
					return statusMsg{err.Error(), true}
				}
				return statusMsg{fmt.Sprintf("%s rolled back to revision %d", objName(r, row), rv.Number), false}
			}
		}
		d := unifiedDiff(current.Template, rv.Template, 3)
		if c.ReadOnly || m.revisionDenied(r, row) != "" {
			m.overlay = newDiffView(fmt.Sprintf("From the current pod template to revision %d", rv.Number), d, nil)
			return nil
		}
		m.overlay = newDiffView(fmt.Sprintf("Roll %s back to revision %d?", objName(r, row), rv.Number), d, func(m *Model) tea.Cmd {
			return m.typeName(row.Name, fmt.Sprintf("Roll %s back to revision %d", objName(r, row), rv.Number), rollback)
		})
		return nil
	})
	return nil
}

// revisionDenied explains why a rollback may not be done.
func (m *Model) revisionDenied(r kube.Resource, row kube.Row) string {
	return m.denied(action{write: true, need: []kube.Access{kube.AccessFor("patch", r, "", row.Namespace)}})
}

// ---- debug containers and node shells ------------------------------------------------------

func (m *Model) debugPod(r kube.Resource, row kube.Row) tea.Cmd {
	return m.withPod(r, row, func(m *Model, pod string, cs []kube.Container) tea.Cmd {
		target := defaultContainer(cs)
		title := fmt.Sprintf("Debug pod %s: image of the ephemeral container (it shares the processes of %s)", pod, target)
		m.overlay = newPrompt(title, m.cfg.debugImage(), func(m *Model, image string) tea.Cmd {
			image = strings.TrimSpace(image)
			if image == "" {
				return m.setStatus("no image given", true)
			}
			c, ns := m.client, row.Namespace
			status := m.setStatus("starting a debug container in "+pod+"…", false)
			return tea.Batch(status, func() tea.Msg {
				ctx, cancel := contextTimeout(2 * time.Minute)
				defer cancel()
				name, err := c.AddDebugContainer(ctx, ns, pod, target, image)
				if err != nil {
					return statusMsg{"debug: " + err.Error(), true}
				}
				if err := c.WaitContainerRunning(ctx, ns, pod, name, 90*time.Second); err != nil {
					return statusMsg{"debug: " + err.Error(), true}
				}
				return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
					if m.client != c {
						return nil
					}
					m.addTab(newTermTabWith(m, ns, pod, name, kube.ShellCommand, "debug "+pod, nil))
					return m.setStatus("debug container "+name+" ready (it stays until the pod is replaced)", false)
				}}
			})
		})
		return nil
	})
}

func (m *Model) nodeShell(r kube.Resource, row kube.Row) tea.Cmd {
	node, ns, image := row.Name, m.cfg.nodeShellNamespace(), m.cfg.nodeShellImage()
	msg := fmt.Sprintf("Open a root shell on node %s?\nA privileged pod (%s, host PID, network and IPC) is started in namespace %s and deleted when the tab is closed.", node, image, ns)
	m.ask(node, msg, "Open shell", func(m *Model) tea.Cmd {
		c := m.client
		status := m.setStatus("starting a shell pod on "+node+"…", false)
		return tea.Batch(status, func() tea.Msg {
			ctx, cancel := contextTimeout(2 * time.Minute)
			defer cancel()
			pod, err := c.CreateNodeShellPod(ctx, ns, node, image)
			if err != nil {
				return statusMsg{"node shell: " + err.Error(), true}
			}
			cleanup := func() {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				_ = c.DeletePodNow(ctx, ns, pod)
			}
			release := trackStarting(cleanup)
			if err := c.WaitContainerRunning(ctx, ns, pod, "shell", 90*time.Second); err != nil {
				release()
				cleanups.Go(cleanup)
				return statusMsg{"node shell: " + err.Error(), true}
			}
			return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
				release()
				if m.client != c {
					cleanups.Go(cleanup)
					return nil
				}
				m.addTab(newTermTabWith(m, ns, pod, "shell", kube.NodeShellCommand, "node "+node, cleanup))
				return nil
			}}
		})
	})
	return nil
}

// ---- events of one object -----------------------------------------------------------------

func (m *Model) openEvents(r kube.Resource, row kube.Row) tea.Cmd {
	er := eventsResource
	if m.catalog != nil {
		if found, ok := m.catalog.Find("events"); ok {
			er = found
		}
	}
	sel := kube.EventSelector(r, row.Namespace, row.Name, row.UID)
	for i, t := range m.tabs {
		if l, ok := t.(*listTab); ok && l.fieldSel == sel {
			m.active, m.focus = i, focusMain
			return nil
		}
	}
	l := &listTab{tabID: m.newID(), res: er, filter: newListFilter(), lastRow: -1,
		fieldSel: sel, scope: strings.ToLower(r.Kind) + "/" + row.Name, sortCol: "Last Seen"}
	ns := row.Namespace
	if !r.Namespaced {
		ns = ""
	}
	l.retarget(m, ns)
	m.addTab(l)
	return nil
}

// ---- output tab (drain progress) --------------------------------------------------------------

// outputTab shows the progress of a long operation, line by line. It is an
// io.Writer for the operation; closing the tab cancels it.
type outputTab struct {
	tabID    int
	name     string
	mode     string
	box      string
	ctx      context.Context
	cancel   context.CancelFunc
	ping     func()
	started  time.Time
	mu       sync.Mutex
	text     []string
	partial  string
	gen      int
	done     bool
	err      error
	finished time.Time
	v        viewer
}

func newOutputTab(m *Model, name, mode, box string) *outputTab {
	ctx, cancel := context.WithCancel(context.Background())
	t := &outputTab{tabID: m.newID(), name: name, mode: mode, box: box, ctx: ctx, cancel: cancel, ping: m.ping, started: time.Now(), v: newViewer()}
	t.v.follow = true
	t.v.wrap = true
	return t
}

func (t *outputTab) Write(p []byte) (int, error) {
	t.mu.Lock()
	s := t.partial + string(p)
	lines := strings.Split(s, "\n")
	t.partial = lines[len(lines)-1]
	for _, l := range lines[:len(lines)-1] {
		t.text = append(t.text, colorOutput(l))
	}
	t.mu.Unlock()
	t.ping()
	return len(p), nil
}

func colorOutput(l string) string {
	switch {
	case strings.HasPrefix(l, "✓"):
		return styleOK.Render(l)
	case strings.HasPrefix(l, "✗"):
		return styleErr.Render(l)
	case strings.HasPrefix(l, "…"):
		return styleWarn.Render(l)
	case strings.HasPrefix(l, "·"):
		return styleDim.Render(l)
	}
	return l
}

func (t *outputTab) finish(err error) {
	t.mu.Lock()
	if t.partial != "" {
		t.text = append(t.text, colorOutput(t.partial))
		t.partial = ""
	}
	t.done, t.err, t.finished = true, err, time.Now()
	if err != nil && t.ctx.Err() == nil {
		t.text = append(t.text, styleErr.Render("✗ "+err.Error()))
	}
	t.mu.Unlock()
	t.ping()
}

func (t *outputTab) snapshot() ([]string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.text...), t.gen
}

func (t *outputTab) id() int                  { return t.tabID }
func (t *outputTab) title() string            { return t.name }
func (t *outputTab) boxTitle(m *Model) string { return t.box }
func (t *outputTab) close()                   { t.cancel() }
func (t *outputTab) modeName() string         { return t.mode }

func (t *outputTab) closeWarning() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return ""
	}
	return t.name + ", still running"
}

func (t *outputTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	lines, gen := t.snapshot()
	w, _ := m.contentSize()
	switch k.String() {
	case "ctrl+c":
		t.mu.Lock()
		done := t.done
		t.mu.Unlock()
		if !done {
			t.cancel()
			return true, m.setStatus("cancelling…", false)
		}
	case "ctrl+y":
		return true, m.copyLines(lines, t.v.query)
	}
	return t.v.key(k, lines, w, gen)
}

func (t *outputTab) hints(m *Model) []string {
	t.mu.Lock()
	done := t.done
	t.mu.Unlock()
	var h []string
	if !done {
		h = append(h, keyHint("ctrl+c", "cancel"))
	}
	return append(h, keyHint("/", "search"), keyHint("ctrl+y", "copy"), keyHint("x", "close"))
}

func (t *outputTab) lines(m *Model, w, h int, focused bool) []string {
	lines, gen := t.snapshot()
	t.mu.Lock()
	done, err, fin := t.done, t.err, t.finished
	t.mu.Unlock()
	var bar string
	switch {
	case !done:
		bar = styleOK.Render("● running") + styleDim.Render("  "+time.Since(t.started).Truncate(time.Second).String()+" · ctrl+c cancels")
	case t.ctx.Err() != nil:
		bar = styleWarn.Render("cancelled")
	case err != nil:
		bar = styleErr.Render("✗ failed") + styleDim.Render("  after "+fin.Sub(t.started).Truncate(time.Second).String())
	default:
		bar = styleOK.Render("✓ done") + styleDim.Render("  in "+fin.Sub(t.started).Truncate(time.Second).String())
	}
	out := []string{fit(bar, w)}
	return append(out, t.v.render(lines, w, h-1, gen, nil)...)
}

func (t *outputTab) mouse(m *Model, e tea.MouseMsg, x, y int) tea.Cmd {
	if tea.MouseEvent(e).IsWheel() {
		t.v.mouse(e)
	}
	return nil
}
