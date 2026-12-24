package ui

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The overview of an object answers "why does it not work?": what is wrong,
// the last output of what crashed, the pods, the events. It is what enter
// opens on pods and workloads; any other object has it too (V).

// dashObj is the object a dashboard is about: the keys of its actions work
// in the tab.
type dashObj struct {
	res kube.Resource
	row kube.Row
}

// overviewInterval of an object: short, it is often watched while it starts.
const objectInterval = 5 * time.Second

func (m *Model) openObjectOverview(r kube.Resource, row kube.Row) tea.Cmd {
	key := "object:" + r.ID() + ":" + row.Key()
	for i, t := range m.tabs {
		if d, ok := t.(*dashTab); ok && d.dashKey == key {
			m.active, m.focus = i, focusMain
			return refetch(m, d)
		}
	}
	d := &dashTab{tabID: m.newID(), dashKey: key, name: strings.ToLower(r.Kind) + " " + row.Name, load: loadObject(r, row.Namespace, row.Name),
		obj: &dashObj{r, row}, optBtns: objectButtons, opts: map[string]string{}, cursor: -1,
		refresher: refresher{kind: "object", def: objectInterval}}
	m.addTab(d)
	return d.fetch(m)
}

func objectButtons(d *dashTab) []button {
	r, row := d.obj.res, d.obj.row
	bs := []button{
		{label: "describe", act: func(m *Model) tea.Cmd { return m.openText(kindDescribe, r, row) }},
		{label: "yaml", act: func(m *Model) tea.Cmd { return m.openEditor(r, row, false) }},
	}
	if hasPods(r) {
		bs = append(bs, button{label: "logs", act: func(m *Model) tea.Cmd {
			if a := actionByID(m, r, row, "logs"); a != nil {
				return m.runAction(*a, r, row)
			}
			return nil
		}})
	}
	bs = append(bs, button{label: "report", act: func(m *Model) tea.Cmd { return m.openReport(r, row) }})
	return append(bs, button{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenuFor(r, row, -1, -1) }})
}

func actionByID(m *Model, r kube.Resource, row kube.Row, id string) *action {
	for _, a := range actionsFor(m, r, row) {
		if a.id == id {
			return &a
		}
	}
	return nil
}

// objectKey runs the action of the object bound to a key.
func (d *dashTab) objectKey(m *Model, key string) (bool, tea.Cmd) {
	switch key {
	case "a", "m":
		return true, m.openActionMenuFor(d.obj.res, d.obj.row, -1, -1)
	case "ctrl+r", "enter", "V":
		return false, nil // refresh, the line under the cursor, already here
	}
	if a := findAction(m, d.obj.res, d.obj.row, key); a != nil {
		return true, m.runAction(*a, d.obj.res, d.obj.row)
	}
	return false, nil
}

func (d *dashTab) objectHints(m *Model) []string {
	h := []string{keyHint("↑↓", "select"), keyHint("⏎", "open")}
	for _, k := range d.lineKeys() {
		h = append(h, keyHint(k.key, k.label))
	}
	for _, a := range actionsFor(m, d.obj.res, d.obj.row) {
		if (a.hint || a.id == "describe") && a.keys[0] != "" && a.keys[0] != "enter" && m.denied(a) == "" &&
			!slices.ContainsFunc(d.lineKeys(), func(k lineKey) bool { return k.key == a.keys[0] }) {
			h = append(h, keyHint(a.keys[0], a.label))
		}
	}
	return append(h, keyHint("a", "actions"))
}

// loadObject makes the sections of an object's overview.
func loadObject(r kube.Resource, ns, name string) dashLoader {
	seen := &kube.ConfigTimes{} // as long as the tab is open
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		rep, err := env.c.Report(ctx, r, ns, name)
		if apierrors.IsNotFound(err) {
			return []dashSection{{title: "Diagnosis", lines: []dashLine{{text: styleDim.Render(r.Kind + " " + name + " does not exist any more")}}}}, nil
		}
		if err != nil {
			return nil, err
		}
		usage := map[string]corev1.ResourceList{}
		if r.Is("", "pods") && env.c.Metrics != nil {
			if pm, err := env.c.Metrics.MetricsV1beta1().PodMetricses(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
				for _, ct := range pm.Containers {
					usage[ct.Name] = ct.Usage
				}
			}
		}
		secs := objectSections(env.catalog, r, rep, usage, time.Now())
		if isVolume(r) {
			secs = slices.Insert(secs, 1, spaceSection(ctx, env.c, rep.Object))
		}
		return slices.Insert(secs, 1, changesSection(ctx, env, r, rep, seen)...), nil
	}
}

func objectSections(cat *kube.Catalog, r kube.Resource, rep *kube.ObjectReport, usage map[string]corev1.ResourceList, now time.Time) []dashSection {
	ns := rep.Object.GetNamespace()
	secs := []dashSection{diagnosisSection(cat, ns, rep)}
	if rep.Object.GetDeletionTimestamp() != nil {
		secs = append(secs, terminatingSection(r, rep, now))
	}
	if o := rep.Output; o != nil {
		title := "Last output of " + o.Pod + "/" + o.Container
		sec := dashSection{title: title, lines: []dashLine{}}
		for _, l := range o.Lines {
			sec.lines = append(sec.lines, dashLine{text: cleanLine(l), wrap: true})
		}
		if len(o.Lines) == 0 {
			sec.lines = append(sec.lines, dashLine{text: styleDim.Render("it wrote nothing")})
		}
		secs = append(secs, sec)
	}
	switch {
	case r.Is("", "pods"):
		p := rep.Pods[0].Pod
		secs = append(secs, podSection(cat, rep, &p), containersSection(&p, usage, now))
	case r.Is("batch", "cronjobs"):
		secs = append(secs, workloadSection(cat, rep), jobsSection(cat, rep))
	case r.HasPods():
		secs = append(secs, workloadSection(cat, rep), podsSection(cat, rep))
	case rep.Service != nil:
		secs = append(secs, serviceSections(cat, rep.Service)...)
	case rep.Ingress != nil:
		secs = append(secs, ingressSections(cat, ns, rep.Ingress, now)...)
	default:
		secs = append(secs, conditionsSection(rep))
	}
	return append(secs, eventsSection(rep))
}

func diagnosisSection(cat *kube.Catalog, ns string, rep *kube.ObjectReport) dashSection {
	sec := dashSection{title: "Diagnosis"}
	for _, f := range rep.Findings {
		mark := styleErr.Render("✗ ")
		switch f.Level {
		case kube.LevelWarning:
			mark = styleWarn.Render("! ")
		case kube.LevelInfo:
			mark = styleDim.Render("· ")
		}
		text := mark + f.Title
		if n := len(f.Pods); n > 1 {
			text += styleDim.Render(fmt.Sprintf("  (%d pods)", n))
		} else if n == 1 {
			text += styleDim.Render("  (" + f.Pods[0] + ")")
		}
		l := dashLine{text: text, wrap: true}
		if f.Name != "" {
			if fr, ok := resourceOfKind(cat, f.Kind); ok && !strings.HasSuffix(f.Title, "does not exist") {
				l.act = openFound(fr, ns, f.Name)
			}
		} else if len(f.Pods) > 0 {
			l.act = openObject(podsIn(cat), ns, f.Pods[0])
		}
		sec.lines = append(sec.lines, l)
		if f.Detail != "" {
			sec.lines = append(sec.lines, dashLine{text: "  " + styleDim.Render(cleanLine(strings.ReplaceAll(f.Detail, "\n", " "))), wrap: true})
		}
	}
	unread := rep.NotRead()
	if len(sec.lines) == 0 && len(unread) == 0 {
		sec.lines = []dashLine{{text: styleOK.Render("✓ nothing wrong found")}}
	} else if len(sec.lines) == 0 {
		sec.lines = []dashLine{{text: "· nothing wrong found in what could be read"}}
	}
	for _, u := range unread {
		sec.lines = append(sec.lines, dashLine{text: styleWarn.Render("! ") + "Not checked: " + u.What + styleDim.Render(" ("+u.Why()+")"), wrap: true})
	}
	return sec
}

// podsIn is the pods resource as the cluster serves it.
func podsIn(cat *kube.Catalog) kube.Resource {
	if r := find(cat, "pods"); r.Name != "" {
		return r
	}
	return podsResource
}

// resourceOfKind finds a built-in kind that pods and workloads refer to.
func resourceOfKind(cat *kube.Catalog, kind string) (kube.Resource, bool) {
	for _, g := range []string{"", "apps", "batch"} {
		if r, ok := findKind(cat, g, kind); ok {
			return r, true
		}
	}
	return kube.Resource{}, false
}

// ---- terminating -----------------------------------------------------------------

func terminatingSection(r kube.Resource, rep *kube.ObjectReport, now time.Time) dashSection {
	obj := rep.Object
	row := kube.Row{Name: obj.GetName(), Namespace: obj.GetNamespace(), UID: string(obj.GetUID())}
	sec := dashSection{title: "Terminating · deleted " + age(obj.GetDeletionTimestamp().Time) + " ago"}
	if obj.GetDeletionTimestamp().After(now) {
		sec.title = "Terminating · within its grace period"
	}
	for _, f := range obj.GetFinalizers() {
		sec.lines = append(sec.lines, dashLine{
			text: "held by " + styleWarn.Render(f) + styleDim.Render("  "+kube.FinalizerNote(f)),
			act:  func(m *Model) tea.Cmd { return m.runAction(removeFinalizer(r, row, f), r, row) },
		})
	}
	if len(rep.UsedBy) > 0 {
		sec.lines = append(sec.lines, dashLine{text: "used by the pods " + strings.Join(rep.UsedBy, ", "), wrap: true})
	}
	if len(obj.GetFinalizers()) > 0 {
		sec.lines = append(sec.lines, dashLine{text: styleDim.Render("⏎ on a finalizer removes it, when what it waits for will never happen")})
	}
	if spec, _, _ := unstructured.NestedStringSlice(obj.Object, "spec", "finalizers"); r.Is("", "namespaces") && len(spec) > 0 {
		sec.lines = append(sec.lines, dashLine{text: styleDim.Render("The namespace goes when everything in it is gone: the diagnosis says what is left."), wrap: true})
	}
	if r.Is("", "pods") {
		sec.lines = append(sec.lines, dashLine{text: styleAccent.Render("Force delete…"), act: func(m *Model) tea.Cmd {
			if a := actionByID(m, r, row, "force-delete"); a != nil {
				return m.runAction(*a, r, row)
			}
			return nil
		}})
	}
	return sec
}

func removeFinalizer(r kube.Resource, row kube.Row, f string) action {
	return action{label: "Remove the finalizer", write: true, need: []kube.Access{kube.AccessFor("patch", r, "", row.Namespace)},
		run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			c := m.client
			msg := "Remove the finalizer " + f + " from " + objName(r, row) + "?\nIt " + kube.FinalizerNote(f) + ".\n" +
				"Without it the object goes at once, and what was still to be cleaned up (a volume, a cloud resource…) may be left behind."
			m.ask(row.Name, msg, "Remove", func(m *Model) tea.Cmd {
				return func() tea.Msg {
					ctx, cancel := contextTimeout(15 * time.Second)
					defer cancel()
					if err := c.RemoveFinalizer(ctx, r, row.Namespace, row.Name, row.UID, f); err != nil {
						return statusMsg{err.Error(), true}
					}
					return statusMsg{"finalizer " + f + " removed from " + objName(r, row), false}
				}
			})
			return nil
		}}
}

func (m *Model) forceDelete(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	msg := "Force delete " + objName(r, row) + "?\nIt goes at once, without waiting for its containers to stop. If its node is unreachable they may " +
		"keep running: for a StatefulSet, two pods with the same identity could then use the same data.\nThis cannot be undone."
	m.ask(row.Name, msg, "Force delete", func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			if err := c.ForceDelete(ctx, row.Namespace, row.Name); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{objName(r, row) + " force deleted", false}
		}
	})
	return nil
}

// ---- pod -------------------------------------------------------------------------

func statusText(s string) string {
	switch {
	case badStatus(s):
		return styleErr.Render(s)
	case warnStatus(s):
		return styleWarn.Render(s)
	}
	return styleOK.Render(s)
}

func podSection(cat *kube.Catalog, rep *kube.ObjectReport, p *corev1.Pod) dashSection {
	sec := dashSection{title: "Pod"}
	add := func(label, value string, act func(m *Model) tea.Cmd) {
		if value != "" {
			sec.lines = append(sec.lines, dashLine{text: kv(label, value), act: act})
		}
	}
	add("Status", statusText(rep.Pods[0].Status())+styleDim.Render("  age "+age(p.CreationTimestamp.Time)), nil)
	if p.Spec.NodeName != "" {
		add("Node", p.Spec.NodeName, openObject(orResource(find(cat, "nodes"), nodesResource), "", p.Spec.NodeName))
	}
	sec.lines = append(sec.lines, ownerLines(cat, rep.Object)...)
	add("Address", p.Status.PodIP, nil)
	sa := orDefault(p.Spec.ServiceAccountName, "default")
	add("Service account", sa, func(m *Model) tea.Cmd {
		return m.openSubject(kube.Subject{Kind: "ServiceAccount", Namespace: p.Namespace, Name: sa})
	})
	add("QoS class", string(p.Status.QOSClass), nil)
	return sec
}

func orResource(r, def kube.Resource) kube.Resource {
	if r.Name == "" {
		return def
	}
	return r
}

func ownerLines(cat *kube.Catalog, obj *unstructured.Unstructured) []dashLine {
	var out []dashLine
	for _, o := range obj.GetOwnerReferences() {
		l := dashLine{text: kv("Owned by", o.Kind+" "+o.Name)}
		group, _, _ := strings.Cut(o.APIVersion, "/")
		if !strings.Contains(o.APIVersion, "/") {
			group = ""
		}
		if r, ok := findKind(cat, group, o.Kind); ok {
			l.act = openObject(r, obj.GetNamespace(), o.Name)
		}
		out = append(out, l)
	}
	return out
}

func containersSection(p *corev1.Pod, usage map[string]corev1.ResourceList, now time.Time) dashSection {
	sec := dashSection{title: "Containers"}
	statuses := map[string]corev1.ContainerStatus{}
	for _, s := range append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...) {
		statuses[s.Name] = s
	}
	add := func(cs []corev1.Container, init bool) {
		for _, c := range cs {
			s := statuses[c.Name]
			state, st := "Waiting", styleWarn
			switch {
			case s.State.Running != nil && s.Ready:
				state, st = "Running for "+age(s.State.Running.StartedAt.Time), styleOK
			case s.State.Running != nil && init:
				state, st = "Running for "+age(s.State.Running.StartedAt.Time), styleWarn
			case s.State.Running != nil:
				state = "Running, not ready"
			case s.State.Terminated != nil && s.State.Terminated.ExitCode == 0:
				state, st = "Completed", styleDim
			case s.State.Terminated != nil:
				state, st = orDefault(s.State.Terminated.Reason, "Failed"), styleErr
			case s.State.Waiting != nil && s.State.Waiting.Reason != "":
				state = s.State.Waiting.Reason
				if badStatus(state) {
					st = styleErr
				}
			}
			name := c.Name
			if init {
				name += " (init)"
			}
			text := fmt.Sprintf("%s %-24s %s", st.Render("■"), trunc(name, 24), st.Render(fmt.Sprintf("%-22s", state)))
			if s.RestartCount > 0 {
				text += styleWarn.Render(fmt.Sprintf(" %-12s", plural(int(s.RestartCount), "restart", "restarts")))
			} else {
				text += strings.Repeat(" ", 13)
			}
			sec.lines = append(sec.lines, dashLine{text: text + " " + styleDim.Render(c.Image)})
			if r := resourcesText(c.Resources, usage[c.Name]); r != "" {
				sec.lines = append(sec.lines, dashLine{text: "  " + r})
			}
		}
	}
	add(p.Spec.InitContainers, true)
	add(p.Spec.Containers, false)
	return sec
}

// resourcesText shows what a container uses against what it asked for.
func resourcesText(r corev1.ResourceRequirements, use corev1.ResourceList) string {
	part := func(label string, name corev1.ResourceName) string {
		var ps []string
		if q, ok := use[name]; ok {
			s := "uses " + quantityText(name, q)
			if l, ok := r.Limits[name]; ok && !l.IsZero() {
				pct := 100 * q.AsApproximateFloat64() / l.AsApproximateFloat64()
				s += fmt.Sprintf(" (%.0f%% of the limit)", pct)
				if pct >= 90 {
					s = styleWarn.Render(s)
				}
			}
			ps = append(ps, s)
		}
		if q, ok := r.Requests[name]; ok {
			ps = append(ps, "requests "+q.String())
		}
		if q, ok := r.Limits[name]; ok {
			ps = append(ps, "limit "+q.String())
		}
		if len(ps) == 0 {
			return ""
		}
		return styleDim.Render(label+" ") + strings.Join(ps, styleDim.Render(", "))
	}
	var out []string
	for _, s := range []string{part("cpu", corev1.ResourceCPU), part("memory", corev1.ResourceMemory)} {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, styleDim.Render("  ·  "))
}

func quantityText(name corev1.ResourceName, q resource.Quantity) string {
	if name == corev1.ResourceCPU {
		return fmt.Sprintf("%dm", q.MilliValue())
	}
	return fmt.Sprintf("%dMi", q.Value()>>20)
}

// ---- workload ----------------------------------------------------------------------

func workloadSection(cat *kube.Catalog, rep *kube.ObjectReport) dashSection {
	o := rep.Object
	sec := dashSection{title: o.GetKind()}
	add := func(label, value string) {
		if value != "" {
			sec.lines = append(sec.lines, dashLine{text: kv(label, value)})
		}
	}
	num := func(path ...string) int64 { n, _, _ := unstructured.NestedInt64(o.Object, path...); return n }
	switch o.GetKind() {
	case "DaemonSet":
		add("Pods", countsText(num("status", "desiredNumberScheduled"), num("status", "numberReady"), num("status", "updatedNumberScheduled")))
		add("Strategy", str(o.Object, "spec", "updateStrategy", "type"))
	case "Job":
		add("Pods", fmt.Sprintf("%d active, %d succeeded, %d failed", num("status", "active"), num("status", "succeeded"), num("status", "failed")))
	case "CronJob":
		add("Schedule", strings.TrimSpace(str(o.Object, "spec", "schedule")+" "+str(o.Object, "spec", "timeZone")))
		if t, err := time.Parse(time.RFC3339, str(o.Object, "status", "lastScheduleTime")); err == nil {
			add("Last run", age(t)+" ago")
		}
		if t, err := time.Parse(time.RFC3339, str(o.Object, "status", "lastSuccessfulTime")); err == nil {
			add("Last success", age(t)+" ago")
		}
	case "ReplicaSet", "ReplicationController":
		want := num("spec", "replicas")
		add("Pods", countsText(want, num("status", "readyReplicas"), want))
	default:
		add("Pods", countsText(num("spec", "replicas"), num("status", "readyReplicas"), num("status", "updatedReplicas")))
		add("Strategy", orDefault(str(o.Object, "spec", "strategy", "type"), str(o.Object, "spec", "updateStrategy", "type")))
	}
	path := []string{"spec", "template", "spec", "containers"}
	if o.GetKind() == "CronJob" {
		path = append([]string{"spec", "jobTemplate"}, path...)
	}
	cs, _, _ := unstructured.NestedSlice(o.Object, path...)
	for _, c := range cs {
		if cm, ok := c.(map[string]any); ok {
			add("Image of "+str(cm, "name"), str(cm, "image"))
		}
	}
	sec.lines = append(sec.lines, ownerLines(cat, o)...)
	add("Age", age(o.GetCreationTimestamp().Time))
	return sec
}

func countsText(want, ready, updated int64) string {
	s := fmt.Sprintf("%d/%d ready", ready, want)
	if ready < want {
		s = styleWarn.Render(s)
	} else {
		s = styleOK.Render(s)
	}
	if updated < want {
		s += styleWarn.Render(fmt.Sprintf(", %d of %d updated", updated, want))
	}
	return s
}

func podsSection(cat *kube.Catalog, rep *kube.ObjectReport) dashSection {
	sec := dashSection{title: fmt.Sprintf("Pods · %d", len(rep.Pods)+rep.MorePods)}
	pods := podsIn(cat)
	nameW, statusW := 0, 0
	for _, pr := range rep.Pods {
		nameW, statusW = max(nameW, len(pr.Pod.Name)), max(statusW, len(pr.Status()))
	}
	nameW = min(nameW, 56)
	for _, pr := range rep.Pods {
		p := pr.Pod
		row := kube.Row{Name: p.Name, Namespace: p.Namespace, UID: string(p.UID)}
		mark := styleOK.Render("■")
		if !pr.Healthy() {
			mark = styleErr.Render("■")
		}
		restarts := int32(0)
		for _, s := range p.Status.ContainerStatuses {
			restarts += s.RestartCount
		}
		status := pr.Status()
		text := fmt.Sprintf("%s %-*s  ", mark, nameW, trunc(p.Name, nameW)) + statusText(status) + strings.Repeat(" ", statusW-len(status)+1)
		text += styleDim.Render(fmt.Sprintf(" %-6s %-13s %s", age(p.CreationTimestamp.Time), plural(int(restarts), "restart", "restarts"), p.Spec.NodeName))
		run := func(id string) func(m *Model) tea.Cmd {
			return func(m *Model) tea.Cmd {
				if a := actionByID(m, pods, row, id); a != nil {
					return m.runAction(*a, pods, row)
				}
				return nil
			}
		}
		sec.lines = append(sec.lines, dashLine{text: text, act: func(m *Model) tea.Cmd { return m.openObjectOverview(pods, row) },
			keys: []lineKey{{"l", "logs of the pod", run("logs")}, {"s", "shell in the pod", run("shell")}}})
	}
	if rep.MorePods > 0 {
		sec.lines = append(sec.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more, not checked", rep.MorePods))})
	}
	return sec
}

func jobsSection(cat *kube.Catalog, rep *kube.ObjectReport) dashSection {
	sec := dashSection{title: "Jobs"}
	jobs := orResource(find(cat, "jobs.batch"), jobsResource)
	for i, j := range rep.Jobs {
		if i == 10 {
			break
		}
		state := styleWarn.Render("running ")
		if s, _, _, _ := kube.Condition(j.Object, "Complete"); s == "True" {
			state = styleOK.Render("complete")
		} else if s, _, _, _ := kube.Condition(j.Object, "Failed"); s == "True" {
			state = styleErr.Render("failed  ")
		}
		sec.lines = append(sec.lines, dashLine{text: fmt.Sprintf("%s  %-50s %s", state, trunc(j.GetName(), 50), styleDim.Render(age(j.GetCreationTimestamp().Time))),
			act: openObject(jobs, j.GetNamespace(), j.GetName())})
	}
	return sec
}

// ---- any object ----------------------------------------------------------------------

func conditionsSection(rep *kube.ObjectReport) dashSection {
	sec := dashSection{title: "Conditions"}
	conds, _, _ := unstructured.NestedSlice(rep.Object.Object, "status", "conditions")
	for _, c := range conds {
		if m, ok := c.(map[string]any); ok {
			text := fmt.Sprintf("%-32s %-8s %s", str(m, "type"), str(m, "status"), str(m, "reason"))
			if msg := str(m, "message"); msg != "" {
				text += styleDim.Render("  " + strings.ReplaceAll(msg, "\n", " "))
			}
			sec.lines = append(sec.lines, dashLine{text: text, wrap: true})
		}
	}
	return sec
}

// podUIDRe is what the kubelet adds to the name of a pod: "_namespace(uid)".
var podUIDRe = regexp.MustCompile(`_[a-z0-9-]+\([0-9a-f-]{36}\)`)

func eventsSection(rep *kube.ObjectReport) dashSection {
	sec := dashSection{title: "Events"}
	if why := rep.EventsUnread(); why != "" {
		text := "could not be read: "
		if len(rep.Events) > 0 {
			text = "some could not be read: "
		}
		sec.lines = append(sec.lines, dashLine{text: styleWarn.Render("! ") + text + why, wrap: true})
	}
	for i, e := range rep.Events {
		if i == 15 {
			sec.lines = append(sec.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more: v lists those of the object", len(rep.Events)-i))})
			break
		}
		st := styleDim
		if e.Type == corev1.EventTypeWarning {
			st = styleWarn
		}
		text := fmt.Sprintf("%-5s ", age(kube.EventTime(e))) + st.Render(fmt.Sprintf("%-20s", e.Reason)) + " "
		if e.InvolvedObject.Name != rep.Object.GetName() {
			text += styleDim.Render(e.InvolvedObject.Name + ": ")
		}
		text += cleanLine(strings.ReplaceAll(podUIDRe.ReplaceAllString(e.Message, ""), "\n", " "))
		if n := kube.EventCount(e); n > 1 {
			text += styleDim.Render(fmt.Sprintf("  ×%d", n))
		}
		sec.lines = append(sec.lines, dashLine{text: text, wrap: true})
	}
	return sec
}
