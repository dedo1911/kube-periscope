package ui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// action is something that can be done on a selected object, from a key, the
// context menu (right click / a) or a toolbar.
type action struct {
	keys  []string
	label string
	write bool // changes the cluster: disabled in read-only mode
	hint  bool // shown in the status bar
	run   func(m *Model, r kube.Resource, row kube.Row) tea.Cmd
}

var workloadsWithPods = map[string]bool{
	"deployments.apps": true, "statefulsets.apps": true, "daemonsets.apps": true,
	"replicasets.apps": true, "jobs.batch": true, "services": true, "replicationcontrollers": true,
}

func hasPods(r kube.Resource) bool { return r.Is("", "pods") || workloadsWithPods[r.ID()] }

func defaultActionLabel(r kube.Resource) string {
	switch {
	case r.Is("", "namespaces"):
		return "use namespace"
	case r.Is("apiextensions.k8s.io", "customresourcedefinitions"):
		return "show resources"
	}
	return "describe"
}

// actionsFor lists the actions available on row of resource r.
func actionsFor(m *Model, r kube.Resource, row kube.Row) []action {
	if isHelm(r) {
		return helmActions(m, row)
	}
	var as []action
	if r.Is("", "namespaces") {
		as = append(as, action{keys: []string{"enter"}, label: "Use namespace", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.setNamespace(row.Name)
		}})
	}
	if r.Is("apiextensions.k8s.io", "customresourcedefinitions") {
		as = append(as, action{keys: []string{"enter"}, label: "Show resources", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openCRDInstances(row.Name)
		}})
	}
	as = append(as,
		action{keys: []string{"d"}, label: "Describe", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openText(kindDescribe, r, row)
		}},
		action{keys: []string{"y"}, label: "YAML", hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openText(kindYAML, r, row)
		}},
	)
	if hasMetrics(r) {
		as = append(as, action{keys: []string{"M"}, label: "Metrics", hint: true, run: (*Model).openMetrics})
	}
	if r.Is("", "nodes") {
		as = append(as, action{keys: []string{"T"}, label: "Top pods on node", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openTop(false, row.Name)
		}})
	}
	if hasPods(r) {
		as = append(as,
			action{keys: []string{"l"}, label: "Logs", hint: true, run: (*Model).openLogs},
			action{keys: []string{"s"}, label: "Shell", write: true, hint: true, run: (*Model).shellFor},
		)
	}
	if r.Is("", "pods") || r.Is("", "services") || workloadsWithPods[r.ID()] && !r.Is("batch", "jobs") {
		as = append(as, action{keys: []string{"f"}, label: "Port forward…", run: (*Model).portForward})
	}
	if isFlux(r) {
		as = append(as,
			action{keys: []string{"R"}, label: "Reconcile", write: true, hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "reconcile")
			}},
			action{keys: []string{"S"}, label: "Suspend", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "suspend")
			}},
			action{keys: []string{"U"}, label: "Resume", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "resume")
			}},
		)
	}
	if isESO(r) {
		as = append(as, action{keys: []string{"R"}, label: "Force sync", write: true, hint: true, run: (*Model).esoSync})
	}
	if isVeleroSchedule(r) {
		as = append(as, action{keys: []string{"B"}, label: "Backup now", write: true, hint: true, run: (*Model).veleroBackupNow})
	}
	if isKubeVirtVM(r) {
		for _, v := range []struct{ key, verb string }{{"S", "start"}, {"O", "stop"}, {"R", "restart"}} {
			verb := v.verb
			as = append(as, action{keys: []string{v.key}, label: strings.ToUpper(verb[:1]) + verb[1:] + " VM", write: true, hint: verb == "start",
				run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd { return m.vmAction(r, row, verb) }})
		}
	}
	if isKEDA(r) {
		as = append(as,
			action{keys: []string{"S"}, label: "Pause autoscaling", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.kedaPause(r, row, true)
			}},
			action{keys: []string{"U"}, label: "Resume autoscaling", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.kedaPause(r, row, false)
			}},
		)
	}
	if r.Can("update") {
		as = append(as, action{keys: []string{"e"}, label: "Edit", write: true, hint: true, run: (*Model).edit})
	}
	if r.Scalable() {
		as = append(as, action{keys: []string{"S"}, label: "Scale…", write: true, run: (*Model).scale})
	}
	if r.Restartable() {
		as = append(as, action{keys: []string{"R"}, label: "Restart (rollout)", write: true, run: (*Model).restart})
	}
	if r.Is("", "nodes") {
		as = append(as,
			action{keys: []string{"C"}, label: "Cordon", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.cordon(row.Name, true)
			}},
			action{keys: []string{"U"}, label: "Uncordon", write: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.cordon(row.Name, false)
			}},
		)
	}
	if r.Can("delete") {
		as = append(as, action{keys: []string{"ctrl+d", "delete"}, label: "Delete", write: true, hint: true, run: (*Model).askDelete})
	}
	return as
}

func findAction(m *Model, r kube.Resource, row kube.Row, key string) *action {
	for _, a := range actionsFor(m, r, row) {
		for _, k := range a.keys {
			if k == key {
				return &a
			}
		}
	}
	return nil
}

func (m *Model) runAction(a action, r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if a.write && m.client.ReadOnly {
		return m.setStatus(a.label+": "+kube.ErrReadOnly.Error(), true)
	}
	return a.run(m, r, row)
}

// defaultAction runs on enter / double click.
func (m *Model) defaultAction(r kube.Resource, row kube.Row) tea.Cmd {
	if a := findAction(m, r, row, "enter"); a != nil {
		return m.runAction(*a, r, row)
	}
	return m.openText(kindDescribe, r, row)
}

// ---- views ---------------------------------------------------------------

func (m *Model) openText(kind textKind, r kube.Resource, row kube.Row) tea.Cmd {
	for i, t := range m.tabs {
		if tt, ok := t.(*textTab); ok && tt.kind == kind && tt.res.ID() == r.ID() && tt.ns == row.Namespace && tt.name == row.Name {
			m.active = i
			m.focus = focusMain
			return tt.load(m)
		}
	}
	t, cmd := newTextTab(m, kind, r, row.Namespace, row.Name)
	m.addTab(t)
	return cmd
}

func (m *Model) openCRDInstances(crdName string) tea.Cmd {
	plural, group, _ := strings.Cut(crdName, ".")
	if r, ok := m.catalog.Find(plural + "." + group); ok {
		m.openList(r, false)
		m.sidebar.reveal(r)
		return nil
	}
	return m.setStatus("resource "+crdName+" not served yet (ctrl+r reloads the API resources)", true)
}

// ---- pods: logs, shell -----------------------------------------------------

// withPod resolves the pod behind row (asking which one when there are
// several) and calls fn with it and its containers.
func (m *Model) withPod(r kube.Resource, row kube.Row, fn func(m *Model, pod string, cs []kube.Container) tea.Cmd) tea.Cmd {
	c := m.client
	ns := row.Namespace
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		pods, err := c.PodsFor(ctx, r, ns, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if len(pods) == 0 {
			return statusMsg{"no pods for " + strings.ToLower(r.Kind) + " " + row.Name, true}
		}
		open := func(pod string) tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			cs, err := c.Containers(ctx, ns, pod)
			if err != nil {
				return statusMsg{err.Error(), true}
			}
			return cmdMsg{fn: func(m *Model) tea.Cmd { return fn(m, pod, cs) }}
		}
		if len(pods) == 1 {
			return open(pods[0])
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			m.overlay = newPicker("Pod", pods, pods[0], false, func(m *Model, pod string) tea.Cmd {
				return func() tea.Msg { return open(pod) }
			})
			return nil
		}}
	}
}

func defaultContainer(cs []kube.Container) string {
	for _, c := range cs {
		if !c.Init {
			return c.Name
		}
	}
	if len(cs) > 0 {
		return cs[0].Name
	}
	return ""
}

func (m *Model) openLogs(r kube.Resource, row kube.Row) tea.Cmd {
	ns := row.Namespace
	for i, t := range m.tabs {
		if lt, ok := t.(*logTab); ok && lt.ns == ns && lt.name == row.Name &&
			(lt.owner == nil) == r.Is("", "pods") && (lt.owner == nil || lt.owner.ID() == r.ID()) {
			m.active = i
			m.focus = focusMain
			return nil
		}
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		pods, err := c.PodInfos(ctx, r, ns, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			var owner *kube.Resource
			var cmd tea.Cmd
			if !r.Is("", "pods") {
				owner = &r
				if len(pods) == 0 {
					cmd = m.setStatus("no pods yet for "+objName(r, row)+": waiting for them", false)
				}
			}
			m.addTab(newLogTab(m, ns, owner, row.Name, pods))
			return cmd
		}}
	}
}

func (m *Model) shellFor(r kube.Resource, row kube.Row) tea.Cmd {
	return m.withPod(r, row, func(m *Model, pod string, cs []kube.Container) tea.Cmd {
		return m.openShell(row.Namespace, pod, cs, "")
	})
}

// openShell opens a shell tab, asking for the container if there are several
// and none is given.
func (m *Model) openShell(ns, pod string, cs []kube.Container, container string) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if m.client.ReadOnly {
		return m.setStatus("Shell: "+kube.ErrReadOnly.Error(), true)
	}
	var running []string
	for _, c := range cs {
		if !c.Init {
			running = append(running, c.Name)
		}
	}
	if container == "" && len(running) > 1 {
		m.overlay = newPicker("Container", running, running[0], false, func(m *Model, v string) tea.Cmd {
			return m.openShell(ns, pod, cs, v)
		})
		return nil
	}
	if container == "" {
		container = defaultContainer(cs)
	}
	m.addTab(newTermTab(m, ns, pod, container))
	return nil
}

// ---- edit -----------------------------------------------------------------

type editDoneMsg struct {
	res      kube.Resource
	ns, name string
	path     string
	original string
	err      error
}

func (m *Model) edit(r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil {
		return nil
	}
	if m.client.ReadOnly {
		return m.setStatus("Edit: "+kube.ErrReadOnly.Error(), true)
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		y, err := c.YAML(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd { return m.startEditor(r, row.Namespace, row.Name, y, y, "") }}
	}
}

const editHeader = "# Edit the object below and save it; it is applied when the editor exits.\n" +
	"# An unchanged or empty file cancels the edit.\n"

func editorCommand() []string {
	for _, env := range []string{"KUBE_EDITOR", "EDITOR", "VISUAL"} {
		if v := strings.Fields(os.Getenv(env)); len(v) > 0 {
			return v
		}
	}
	if runtime.GOOS == "windows" {
		return []string{"notepad"}
	}
	return []string{"vi"}
}

// startEditor writes content to a temporary file and opens the user's editor
// on it; original is the YAML as fetched, to detect "no changes".
func (m *Model) startEditor(r kube.Resource, ns, name, content, original, errText string) tea.Cmd {
	f, err := os.CreateTemp("", "kscope-"+strings.ToLower(r.Kind)+"-"+name+"-*.yaml")
	if err != nil {
		return m.errStatus(err)
	}
	header := editHeader
	if errText != "" {
		for _, l := range strings.Split(strings.TrimSpace(errText), "\n") {
			header += "# ERROR: " + l + "\n"
		}
	}
	_, err = f.WriteString(header + "#\n" + content)
	f.Close()
	if err != nil {
		return m.errStatus(err)
	}
	argv := append(editorCommand(), f.Name())
	cmd := exec.Command(argv[0], argv[1:]...)
	path := f.Name()
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editDoneMsg{res: r, ns: ns, name: name, path: path, original: original, err: err}
	})
}

// stripComments removes the leading comment block added by startEditor.
func stripComments(s string) string {
	lines := strings.Split(s, "\n")
	i := 0
	for i < len(lines) && strings.HasPrefix(lines[i], "#") {
		i++
	}
	return strings.Join(lines[i:], "\n")
}

func (m *Model) editDone(msg editDoneMsg) tea.Cmd {
	data, rerr := os.ReadFile(msg.path)
	os.Remove(msg.path)
	if msg.err != nil {
		return m.setStatus("editor: "+msg.err.Error(), true)
	}
	if rerr != nil {
		return m.errStatus(rerr)
	}
	edited := stripComments(string(data))
	switch {
	case strings.TrimSpace(edited) == "":
		return m.setStatus("edit cancelled: empty file", false)
	case strings.TrimSpace(edited) == strings.TrimSpace(msg.original):
		return m.setStatus("edit cancelled: no changes", false)
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		err := c.ApplyYAML(ctx, msg.res, msg.ns, edited)
		if err == nil {
			return statusMsg{fmt.Sprintf("%s/%s updated", strings.ToLower(msg.res.Kind), msg.name), false}
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			m.overlay = newConfirm("Apply failed: "+err.Error()+"\nEdit again?", "Edit again", func(m *Model) tea.Cmd {
				return m.startEditor(msg.res, msg.ns, msg.name, edited, msg.original, err.Error())
			})
			return nil
		}}
	}
}

// ---- scale, restart, delete, cordon ------------------------------------------

func objName(r kube.Resource, row kube.Row) string {
	s := strings.ToLower(r.Kind) + "/" + row.Name
	if row.Namespace != "" {
		s += " in " + row.Namespace
	}
	return s
}

func (m *Model) scale(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		cur, err := c.Replicas(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			m.overlay = newPrompt("Scale "+objName(r, row)+" to replicas:", strconv.FormatInt(cur, 10), func(m *Model, v string) tea.Cmd {
				n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				if err != nil || n < 0 {
					return m.setStatus("invalid number of replicas: "+v, true)
				}
				return func() tea.Msg {
					ctx, cancel := contextTimeout(15 * time.Second)
					defer cancel()
					if err := c.Scale(ctx, r, row.Namespace, row.Name, n); err != nil {
						return statusMsg{err.Error(), true}
					}
					return statusMsg{fmt.Sprintf("%s scaled to %d", objName(r, row), n), false}
				}
			})
			return nil
		}}
	}
}

func (m *Model) restart(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	m.overlay = newConfirm("Restart "+objName(r, row)+"?\nIts pods are replaced with a rolling update.", "Restart", func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			if err := c.Restart(ctx, r, row.Namespace, row.Name); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{objName(r, row) + " restarting", false}
		}
	})
	return nil
}

func (m *Model) askDelete(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	m.overlay = newConfirm("Delete "+objName(r, row)+"?\nThis cannot be undone.", "Delete", func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			if err := c.Delete(ctx, r, row.Namespace, row.Name); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{objName(r, row) + " deleted", false}
		}
	})
	return nil
}

func (m *Model) cordon(node string, on bool) tea.Cmd {
	c := m.client
	verb := "cordoned"
	if !on {
		verb = "uncordoned"
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		if err := c.SetUnschedulable(ctx, node, on); err != nil {
			return statusMsg{err.Error(), true}
		}
		return statusMsg{"node " + node + " " + verb, false}
	}
}

// ---- port-forward -----------------------------------------------------------

func (m *Model) portForward(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	ns := row.Namespace
	target := strings.ToLower(r.Kind) + "/" + row.Name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		pods, err := c.PodsFor(ctx, r, ns, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		if len(pods) == 0 {
			return statusMsg{"no pods for " + target, true}
		}
		pod := pods[0]
		var ports []int32
		if r.Is("", "services") {
			ports, err = c.ServicePorts(ctx, ns, row.Name)
		} else {
			var cs []kube.Container
			cs, err = c.Containers(ctx, ns, pod)
			for _, ct := range cs {
				ports = append(ports, ct.Ports...)
			}
		}
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		def := ""
		if len(ports) > 0 {
			def = fmt.Sprintf("%d:%d", ports[0], ports[0])
		}
		title := "Port forward " + target + " (local:remote)"
		if len(ports) > 1 {
			var ps []string
			for _, p := range ports {
				ps = append(ps, strconv.Itoa(int(p)))
			}
			title += " · ports " + strings.Join(ps, ", ")
		}
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			m.overlay = newPrompt(title, def, func(m *Model, v string) tea.Cmd {
				local, remote, err := kube.ParsePorts(v)
				if err != nil {
					return m.errStatus(err)
				}
				return m.startForward(r, ns, row.Name, pod, target, local, remote)
			})
			return nil
		}}
	}
}

func (m *Model) startForward(r kube.Resource, ns, name, pod, target string, local, remote int) tea.Cmd {
	c, send := m.client, m.send
	return func() tea.Msg {
		podPort := remote
		if r.Is("", "services") {
			ctx, cancel := contextTimeout(15 * time.Second)
			p, err := c.ResolvePort(ctx, ns, name, pod, remote)
			cancel()
			if err != nil {
				return statusMsg{err.Error(), true}
			}
			podPort = p
		}
		f, err := c.PortForward(ns, pod, target, local, podPort, func(f *kube.Forward) {
			send(pfEndedMsg{f: f})
		})
		if err != nil {
			return statusMsg{"port-forward: " + err.Error(), true}
		}
		f.RemotePort = remote
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			m.nextPF++
			f.ID = m.nextPF
			m.forwards = append(m.forwards, f)
			return m.setStatus("forwarding "+f.String()+" · P lists port-forwards", false)
		}}
	}
}
