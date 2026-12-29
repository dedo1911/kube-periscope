package ui

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// action is something that can be done on a selected object, from a key, the
// context menu (right click / a) or a toolbar.
type action struct {
	id    string // name for the key bindings of the configuration
	keys  []string
	label string
	write bool          // changes the cluster: disabled in read-only mode
	hint  bool          // shown in the status bar
	need  []kube.Access // permissions it needs (RBAC): disabled when denied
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
	case isArgoApp(r), isFiles(r):
		return "open"
	}
	return "overview"
}

var (
	eventsResource = kube.Resource{Version: "v1", Name: "events", Kind: "Event", Namespaced: true,
		Verbs: []string{"get", "list", "watch"}}
	jobsResource = kube.Resource{Group: "batch", Version: "v1", Name: "jobs", Kind: "Job", Namespaced: true}
)

// actionsFor lists the actions available on row of resource r.
func actionsFor(m *Model, r kube.Resource, row kube.Row) []action {
	if isHelm(r) {
		return helmActions(m, row)
	}
	if isImages(r) {
		return m.keys.apply(imageActions())
	}
	if isScrape(r) {
		return m.keys.apply(scrapeActions(m))
	}
	if isContexts(r) {
		return m.keys.apply(contextActions(m, row))
	}
	if isPlugins(r) {
		return m.keys.apply(pluginActions(m, row))
	}
	if isFiles(r) {
		return m.keys.apply(fileActions(m, row))
	}
	ns := row.Namespace
	need := func(verb string, res kube.Resource, sub string) []kube.Access {
		return []kube.Access{kube.AccessFor(verb, res, sub, ns)}
	}
	patch := need("patch", r, "")
	as := m.customActions(r) // first: their keys win
	if isArgoApp(r) {
		as = append(as, argoActions(patch)...)
	}
	if r.Is("", "namespaces") {
		as = append(as, action{id: "use-namespace", keys: []string{"enter"}, label: "Use namespace", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.setNamespace(row.Name)
		}})
	}
	if r.Is("apiextensions.k8s.io", "customresourcedefinitions") {
		as = append(as, action{id: "show-resources", keys: []string{"enter"}, label: "Show resources", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openCRDInstances(row.Name)
		}})
	}
	overview := action{id: "overview", keys: []string{"V"}, label: "Overview", run: (*Model).openObjectOverview}
	if !slices.ContainsFunc(as, func(a action) bool { return slices.Contains(a.keys, "enter") }) {
		overview.keys = []string{"enter", "V"}
	}
	as = append(as, overview,
		action{id: "describe", keys: []string{"d"}, label: "Describe", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openText(kindDescribe, r, row)
		}},
		action{id: "yaml", keys: []string{"y"}, label: "YAML", hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openEditor(r, row, false)
		}},
	)
	if r.Is("", "secrets") {
		as = append(as, action{id: "decode", keys: []string{"D"}, label: "Decoded data", hint: true, need: need("get", r, ""), run: (*Model).openSecret},
			action{id: "edit-decoded", keys: []string{"M"}, label: "Edit decoded data", write: true, need: patch, run: (*Model).openSecretEditor})
	}
	as = append(as,
		action{id: "events", keys: []string{"v"}, label: "Events", need: need("list", eventsResource, ""), run: (*Model).openEvents},
		action{id: "related", keys: []string{"r"}, label: "Related objects", run: (*Model).openRelated},
		action{id: "report", keys: []string{"X"}, label: "Incident report (Markdown)", run: (*Model).openReport},
	)
	if hasNetworkAccess(r) {
		as = append(as, networkAccessAction(ns))
	}
	if r.Is("", "serviceaccounts") {
		as = append(as, action{id: "permissions", keys: []string{"p"}, label: "Permissions (RBAC)", hint: true, run: (*Model).serviceAccountAccess})
	}
	if hasPolicyReports(m.catalog) && !isKyvernoPolicy(r) && !r.Is("", "events") {
		as = append(as, action{id: "policy-reports", keys: []string{"K"}, label: "Policy results (Kyverno)", run: (*Model).openPolicyResults})
	}
	if isKyvernoPolicy(r) {
		as = append(as, action{id: "policy-mode", keys: []string{"F"}, label: "Switch Audit ⇄ Enforce…", write: true, need: patch, run: (*Model).togglePolicyMode})
	}
	if hasMetrics(r) {
		as = append(as, action{id: "metrics", keys: []string{"M"}, label: "Metrics", hint: true, run: (*Model).openMetrics})
	}
	if kube.HasMetricsEndpoints(r) {
		as = append(as, action{id: "metrics-endpoint", keys: []string{"p"}, label: "Metrics endpoint (/metrics)", hint: r.Group == promOpGroup, run: (*Model).openScrape})
	}
	if r.CanSize() {
		as = append(as, action{id: "sizing", keys: []string{"u"}, label: "Requests and limits: suggestions", run: (*Model).openSizing})
	}
	if r.Is("", "nodes") {
		as = append(as, action{id: "top-pods", keys: []string{"T"}, label: "Top pods on node", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.openTop(false, row.Name)
		}})
	}
	if hasPods(r) {
		as = append(as,
			action{id: "logs", keys: []string{"l"}, label: "Logs", hint: true, need: need("get", podsResource, "log"), run: (*Model).openLogs},
			action{id: "shell", keys: []string{"s"}, label: "Shell", write: true, hint: true, need: need("create", podsResource, "exec"), run: (*Model).shellFor},
			action{id: "debug", keys: []string{"b"}, label: "Debug (ephemeral container)…", write: true,
				need: append(need("patch", podsResource, "ephemeralcontainers"), kube.AccessFor("create", podsResource, "exec", ns)), run: (*Model).debugPod},
		)
	}
	if m.loki != nil && (r.Is("", "namespaces") || r.Is("batch", "cronjobs") || hasPods(r) && !r.Is("", "services")) {
		as = append(as, action{id: "past-logs", keys: []string{"L"}, label: "Past logs (Loki)", run: (*Model).openPastLogs})
	}
	if r.Is("", "pods") || r.Is("", "services") || workloadsWithPods[r.ID()] && !r.Is("batch", "jobs") {
		as = append(as, action{id: "port-forward", keys: []string{"f"}, label: "Port forward…", need: need("create", podsResource, "portforward"), run: (*Model).portForward})
	}
	files := need("create", podsResource, "exec")
	if r.Is("", "pods") || workloadsWithPods[r.ID()] && !r.Is("", "services") {
		as = append(as, action{id: "files", keys: []string{"F"}, label: "Files", need: files, run: (*Model).podFiles})
	}
	if r.Is("", "persistentvolumeclaims") {
		as = append(as, action{id: "files", keys: []string{"F"}, label: "Files", hint: true, need: files, run: (*Model).claimFiles})
	}
	if hasPods(r) || dbOperatorOf(r) != nil {
		as = append(as, action{id: "db-client", keys: []string{"Q"}, label: "Database client", write: true, hint: dbOperatorOf(r) != nil,
			need: files, run: (*Model).dbClient})
	}
	if r.Is("batch", "cronjobs") {
		as = append(as,
			action{id: "trigger", keys: []string{"t"}, label: "Run now (create a job)", write: true, hint: true, need: need("create", jobsResource, ""), run: (*Model).triggerCronJob},
			action{id: "suspend", keys: []string{"S"}, label: "Suspend", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.suspendCronJob(row, true)
			}},
			action{id: "resume", keys: []string{"U"}, label: "Resume", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.suspendCronJob(row, false)
			}},
		)
	}
	if isFlux(r) {
		as = append(as,
			action{id: "reconcile", keys: []string{"R"}, label: "Reconcile", write: true, hint: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "reconcile")
			}},
			action{id: "suspend", keys: []string{"S"}, label: "Suspend", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "suspend")
			}},
			action{id: "resume", keys: []string{"U"}, label: "Resume", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.fluxPatch(r, row, "resume")
			}},
		)
	}
	if isESO(r) {
		as = append(as, action{id: "sync", keys: []string{"R"}, label: "Force sync", write: true, hint: true, need: patch, run: (*Model).esoSync})
	}
	if isVeleroSchedule(r) {
		as = append(as, action{id: "backup", keys: []string{"B"}, label: "Backup now", write: true, hint: true, run: (*Model).veleroBackupNow})
	}
	if isKubeVirtVM(r) {
		for _, v := range []struct{ key, verb string }{{"S", "start"}, {"O", "stop"}, {"R", "restart"}} {
			verb := v.verb
			as = append(as, action{id: "vm-" + verb, keys: []string{v.key}, label: strings.ToUpper(verb[:1]) + verb[1:] + " VM", write: true, hint: verb == "start",
				run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd { return m.vmAction(r, row, verb) }})
		}
	}
	if isKEDA(r) {
		as = append(as,
			action{id: "suspend", keys: []string{"S"}, label: "Pause autoscaling", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.kedaPause(r, row, true)
			}},
			action{id: "resume", keys: []string{"U"}, label: "Resume autoscaling", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.kedaPause(r, row, false)
			}},
		)
	}
	if r.Can("update") {
		as = append(as,
			action{id: "edit", keys: []string{"e"}, label: "Edit", write: true, hint: true, need: need("update", r, ""), run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.openEditor(r, row, true)
			}},
			action{id: "edit-external", keys: []string{"E"}, label: "Edit in $EDITOR", write: true, need: need("update", r, ""), run: (*Model).edit},
		)
	}
	if r.Can("create") && r.Can("get") {
		as = append(as, action{id: "duplicate", keys: []string{"Y"}, label: "Duplicate…", write: true, need: need("create", r, ""), run: (*Model).duplicate})
	}
	if r.Scalable() {
		as = append(as, action{id: "scale", keys: []string{"S"}, label: "Scale…", write: true, need: need("patch", r, "scale"), run: (*Model).scale})
	}
	if r.Restartable() {
		as = append(as, action{id: "restart", keys: []string{"R"}, label: "Restart (rollout)", write: true, need: patch, run: (*Model).restart})
	}
	if r.Is("apps", "deployments") {
		as = append(as, action{id: "pause", keys: []string{"z"}, label: "Pause / resume the rollouts…", write: true, need: patch, run: (*Model).togglePause})
	}
	if r.Is("", "persistentvolumeclaims") {
		as = append(as, action{id: "resize", keys: []string{"S"}, label: "Resize…", write: true, hint: true, need: patch, run: (*Model).resizeClaim})
	}
	if r.HasImages() {
		as = append(as, action{id: "set-image", keys: []string{"i"}, label: "Change image…", write: true, need: patch, run: (*Model).changeImage})
	}
	if r.Rollbackable() {
		as = append(as, action{id: "history", keys: []string{"h"}, label: "Rollout history / undo…", run: (*Model).rolloutHistory})
	}
	if r.Is("", "nodes") {
		as = append(as,
			action{id: "cordon", keys: []string{"C"}, label: "Cordon", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.cordon(row.Name, true)
			}},
			action{id: "uncordon", keys: []string{"U"}, label: "Uncordon", write: true, need: patch, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
				return m.cordon(row.Name, false)
			}},
			action{id: "drain", keys: []string{"D"}, label: "Drain…", write: true,
				need: append(append([]kube.Access(nil), patch...), kube.AccessFor("create", podsResource, "eviction", "")), run: (*Model).drainNode},
			action{id: "node-shell", keys: []string{"s"}, label: "Shell on the node (privileged pod)", write: true,
				need: []kube.Access{kube.AccessFor("create", podsResource, "", m.cfg.nodeShellNamespace()), kube.AccessFor("create", podsResource, "exec", m.cfg.nodeShellNamespace())},
				run:  (*Model).nodeShell},
		)
	}
	as = append(as, action{id: "copy", keys: []string{"ctrl+y"}, label: "Copy name", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
		return m.copyText(row.Name, "name "+row.Name)
	}})
	if r.Is("", "pods") {
		as = append(as, action{id: "force-delete", keys: []string{""}, label: "Force delete…", write: true, need: need("delete", r, ""), run: (*Model).forceDelete})
	}
	if r.Can("delete") {
		as = append(as, action{id: "delete", keys: []string{"ctrl+d", "delete"}, label: "Delete", write: true, hint: true, need: need("delete", r, ""), run: (*Model).askDelete})
	}
	return m.keys.apply(as)
}

func findAction(m *Model, r kube.Resource, row kube.Row, key string) *action {
	for _, a := range actionsFor(m, r, row) {
		for _, k := range a.keys {
			if k == key && k != "" {
				return &a
			}
		}
	}
	return nil
}

// localResource reports whether r is managed on this machine (kubeconfig,
// plugins): its actions work without a connection.
func localResource(r kube.Resource) bool { return isContexts(r) || isPlugins(r) }

// denied explains why the user may not run a: read-only mode, or a
// permission the API server refused; "" when it may run (or when the
// permission is not known yet: it is asked for in the background).
func (m *Model) denied(a action) string {
	if m.client == nil {
		return ""
	}
	if a.write && m.client.ReadOnly {
		return kube.ErrReadOnly.Error()
	}
	var unknown []kube.Access
	for _, acc := range a.need {
		allowed, known := m.client.Perms.Get(acc)
		if !known {
			unknown = append(unknown, acc)
			continue
		}
		if !allowed {
			return "forbidden: you may not " + describeAccess(acc)
		}
	}
	if len(unknown) > 0 {
		m.permQueue = append(m.permQueue, unknown...)
	}
	return ""
}

func describeAccess(a kube.Access) string {
	s := a.Verb + " " + a.Resource
	if a.Subresource != "" {
		s += "/" + a.Subresource
	}
	if a.Group != "" {
		s += "." + a.Group
	}
	if a.Namespace != "" {
		s += " in " + a.Namespace
	}
	return s
}

// checkPerms asks the API server about the permissions queued while
// drawing (actions shown in hints and menus).
func (m *Model) checkPerms() tea.Cmd {
	if m.client == nil || len(m.permQueue) == 0 {
		m.permQueue = nil
		return nil
	}
	c := m.client
	missing := c.Perms.Missing(m.permQueue)
	m.permQueue = nil
	if len(missing) == 0 {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(10 * time.Second)
		defer cancel()
		c.Check(ctx, missing)
		return permsMsg{}
	}
}

func (m *Model) runAction(a action, r kube.Resource, row kube.Row) tea.Cmd {
	if m.client == nil && !localResource(r) {
		return nil
	}
	if why := m.denied(a); why != "" {
		return m.setStatus(a.label+": "+why, true)
	}
	return a.run(m, r, row)
}

// defaultAction runs on enter / double click.
func (m *Model) defaultAction(r kube.Resource, row kube.Row) tea.Cmd {
	if a := findAction(m, r, row, "enter"); a != nil {
		return m.runAction(*a, r, row)
	}
	return m.openRow(r, row)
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
			return cmdMsg{on: c, fn: func(m *Model) tea.Cmd { return fn(m, pod, cs) }}
		}
		if len(pods) == 1 {
			return open(pods[0])
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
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
		if lt, ok := t.(*logTab); ok && lt.ns == ns && lt.name == row.Name && !lt.past &&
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
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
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
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd { return m.startEditor(r, row.Namespace, row.Name, y, y, "") }}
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
	return m.handOver(tea.ExecProcess(cmd, func(err error) tea.Msg {
		return editDoneMsg{res: r, ns: ns, name: name, path: path, original: original, err: err}
	}))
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
	return m.reviewEdit(msg, edited)
}

// reviewEdit checks an edit made in the external editor like :w does: the
// server validates it strictly and, with confirmApply, the differences with
// the live object are shown before it is applied.
func (m *Model) reviewEdit(msg editDoneMsg, edited string) tea.Cmd {
	c, review := m.client, m.cfg.confirmApply()
	again := func(err error) tea.Msg {
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.overlay = newConfirm("Apply failed: "+err.Error()+"\nEdit again?", "Edit again", func(m *Model) tea.Cmd {
				return m.startEditor(msg.res, msg.ns, msg.name, edited, msg.original, err.Error())
			})
			return nil
		}}
	}
	apply := func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		if _, err := c.SaveYAML(ctx, msg.res, msg.ns, edited, false, false); err != nil {
			return again(err)
		}
		return statusMsg{fmt.Sprintf("%s/%s updated", strings.ToLower(msg.res.Kind), msg.name), false}
	}
	named := func(m *Model) tea.Cmd {
		return m.typeName(msg.name, "Apply the changes to "+strings.ToLower(msg.res.Kind)+"/"+msg.name, func(*Model) tea.Cmd { return apply })
	}
	if !review {
		return named(m)
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		live, err := c.Get(ctx, msg.res, msg.ns, msg.name)
		if err != nil {
			return again(err)
		}
		result, err := c.SaveYAML(ctx, msg.res, msg.ns, edited, false, true)
		if err != nil {
			return again(err)
		}
		d := unifiedDiff(comparableYAML(live), comparableYAML(result), 3)
		if len(d) == 0 {
			return statusMsg{"no differences with the live object", false}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.overlay = newDiffView("Apply these changes to "+strings.ToLower(msg.res.Kind)+"/"+msg.name+"?", d, named)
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
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.overlay = newPrompt("Scale "+objName(r, row)+" to replicas:", strconv.FormatInt(cur, 10), func(m *Model, v string) tea.Cmd {
				n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
				if err != nil || n < 0 {
					return m.setStatus("invalid number of replicas: "+v, true)
				}
				return m.typeName(row.Name, fmt.Sprintf("Scale %s to %d", objName(r, row), n), func(*Model) tea.Cmd {
					return func() tea.Msg {
						ctx, cancel := contextTimeout(15 * time.Second)
						defer cancel()
						if err := c.Scale(ctx, r, row.Namespace, row.Name, n); err != nil {
							return statusMsg{err.Error(), true}
						}
						return statusMsg{fmt.Sprintf("%s scaled to %d", objName(r, row), n), false}
					}
				})
			})
			return nil
		}}
	}
}

func (m *Model) restart(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	m.ask(row.Name, "Restart "+objName(r, row)+"?\nIts pods are replaced with a rolling update.", "Restart", func(m *Model) tea.Cmd {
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
	m.ask(row.Name, "Delete "+objName(r, row)+"?\nThis cannot be undone.", "Delete", func(m *Model) tea.Cmd {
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
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			m.overlay = newPrompt(title, def, func(m *Model, v string) tea.Cmd {
				local, remote, err := kube.ParsePorts(v)
				if err != nil {
					return m.errStatus(err)
				}
				return m.addForward(&forward{res: r, ns: ns, name: row.Name, local: local, remote: remote})
			})
			return nil
		}}
	}
}
