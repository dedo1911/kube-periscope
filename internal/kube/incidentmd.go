package kube

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// How much of each part a report holds.
const (
	incidentRows     = 20  // pods, containers, events, endpoints, routes…
	incidentFindings = 30  //
	incidentText     = 600 // characters of a message
	incidentLine     = 1000
	incidentRead     = 16 << 10 // bytes of a line that are looked at
)

// mdWriter writes Markdown. What comes from the cluster goes through text or
// name first: both make it safe, text also hides the credentials.
type mdWriter struct {
	b        strings.Builder
	hide     func(string) string
	redacted int
}

// cleanText removes colors, control and invisible characters. Line feeds stay.
func cleanText(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(s)
	lines := strings.Split(s, "\n")
	for i, l := range lines { // one by one: a broken sequence must not eat the next lines
		lines[i] = strings.Map(func(r rune) rune {
			if r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
				return -1
			}
			return r
		}, strings.ToValidUTF8(ansi.Strip(l), "�"))
	}
	return strings.ReplaceAll(strings.Join(lines, "\n"), "\t", "    ")
}

func cutText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// name is a name, an image, a status: one line, without credentials by nature.
func (w *mdWriter) name(s string) string {
	s = w.hide(strings.Join(strings.Fields(cleanText(s)), " "))
	return cutText(s, incidentText)
}

// text is a message, where anything may be written. It is cut last: a piece of
// a credential could not be told any more.
func (w *mdWriter) text(s string) string {
	s, n := Redact(w.hide(cleanText(s)))
	w.redacted += n
	return cutText(strings.Join(strings.Fields(s), " "), incidentText)
}

func backticks(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return longest
}

// mdCode writes s as code: nothing in it is taken as Markdown, HTML, or the
// mention of a user.
func mdCode(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	if n := backticks(s); n > 0 {
		f := strings.Repeat("`", n+1)
		return f + " " + s + " " + f
	}
	return "`" + s + "`"
}

var (
	mdSpecialRe = regexp.MustCompile("[\\\\`*_{}\\[\\]<>~|&]")
	mdPipeRe    = regexp.MustCompile(`\\*\|`)
	mdMentionRe = regexp.MustCompile(`(^|[^\w])([@#])(\w)`)
)

// mdText escapes s for the plain text of a line.
func mdText(s string) string {
	s = mdSpecialRe.ReplaceAllString(s, `\$0`)
	return mdMentionRe.ReplaceAllString(s, "$1$2\u200b$3") // neither a user nor an issue
}

func (w *mdWriter) line(s string)  { w.b.WriteString(s + "\n") }
func (w *mdWriter) title(s string) { w.b.WriteString("\n## " + s + "\n\n") }

func (w *mdWriter) more(n int, what string) {
	if n > 0 {
		w.line(fmt.Sprintf("\n…and %d more%s.", n, what))
	}
}

func (w *mdWriter) table(head []string, rows [][]string) {
	w.line("| " + strings.Join(head, " | ") + " |")
	w.line(strings.Repeat("| --- ", len(head)) + "|")
	for _, r := range rows {
		for i, c := range r {
			// Also the backslashes before it: they would undo the escape.
			r[i] = mdPipeRe.ReplaceAllStringFunc(strings.ReplaceAll(c, "\n", " "), func(m string) string {
				return strings.Repeat(`\`, 2*(len(m)-1)+1) + "|"
			})
		}
		w.line("| " + strings.Join(r, " | ") + " |")
	}
}

func (w *mdWriter) names(ss []string, n int) string {
	var out []string
	for _, s := range ss[:min(len(ss), n)] {
		out = append(out, mdCode(w.name(s)))
	}
	s := strings.Join(out, ", ")
	if len(ss) > n {
		s += fmt.Sprintf(" and %d more", len(ss)-n)
	}
	return s
}

// firstOf cuts a list to what a report holds, and says how many are left out.
func firstOf[T any](l []T, n int) ([]T, int) {
	if len(l) <= n {
		return l, 0
	}
	return l[:n], len(l) - n
}

// endedSayingRe finds what a container wrote as its last message, which is
// often the end of its logs.
var endedSayingRe = regexp.MustCompile(`(?s)(exit code \d+[^:]*): .*?((?:, \d+[smhd] ago)?)$`)

// Also what probes and hooks print is of the container.
var (
	probeSayingRe = regexp.MustCompile(`(?s)(\bprobe (?:failed|errored|warning)[^:]*):\s*\S.*$`)
	hookSayingRe  = regexp.MustCompile(`(?s)(\b(?:lifecycle hook|PostStartHook|PreStopHook)\b.*?\b(?:failed|error)\b)\W*\w.*$`)
)

// silent takes out of a message what the container said.
func silent(s string) string {
	s = probeSayingRe.ReplaceAllString(s, "$1 (output left out)")
	return hookSayingRe.ReplaceAllString(s, "$1 (output left out)")
}

// Titles of ours with names in them. A container called api-token is not a
// secret followed by its value.
var (
	containerTitleRe = regexp.MustCompile(`^(Container [a-z0-9-]+: )(.*)$`)
	imageTitleRe     = regexp.MustCompile(`^the image \S+ cannot be pulled$`)
)

// findingTitle hides the credentials in a title, but for our words and names.
func (w *mdWriter) findingTitle(s string) string {
	m := containerTitleRe.FindStringSubmatch(s)
	if m == nil {
		return w.text(s)
	}
	if imageTitleRe.MatchString(m[2]) {
		return w.name(s)
	}
	return m[1] + w.text(m[2])
}

// Markdown writes the report. Without logs nothing that the container wrote
// is in it: neither its last lines, nor its termination message, nor the output
// of its probes.
func (in *Incident) Markdown(logs bool) string {
	hide := in.hide
	if hide == nil {
		hide = func(s string) string { return s }
	}
	w := &mdWriter{hide: hide}
	in.diagnosis(w, logs)
	in.changes(w)
	switch rep := in.Report; {
	case rep.Service != nil:
		in.service(w)
	case rep.Ingress != nil:
		in.ingress(w)
	case in.Res.HasPods():
		in.containers(w)
		if !in.Res.Is("", "pods") && !in.Res.Is("batch", "cronjobs") {
			in.pods(w)
		}
		in.jobs(w)
	default:
		in.conditions(w)
	}
	in.events(w, logs)
	in.output(w, logs)
	if len(in.Unread) > 0 {
		w.title("Not read")
		w.line("These parts are missing from the report:\n")
		us, more := firstOf(slices.Compact(slices.Clone(in.Unread)), incidentRows)
		for _, u := range us {
			w.line("- " + mdText(w.name(u)))
		}
		w.more(more, "")
	}
	body := w.b.String()
	w.b.Reset()
	in.header(w)
	return w.b.String() + body
}

func (in *Incident) header(w *mdWriter) {
	o := in.Report.Object
	name := w.name(o.GetName())
	w.line("# Incident report: " + strings.ToLower(mdText(in.Res.Kind)) + " " + mdText(name) + "\n")
	w.line("- Object: " + mdText(in.Res.Kind) + " " + mdCode(name))
	if ns := o.GetNamespace(); ns != "" {
		w.line("- Namespace: " + mdCode(w.name(ns)))
	}
	if c := w.name(in.Context); c != "" {
		w.line("- Context: " + mdCode(c))
	}
	w.line("- Time: " + utc(in.At))
	version := "not read"
	if in.Version != "" {
		version = mdCode(w.name(in.Version))
	}
	w.line("- Cluster version: " + version)
	if t := o.GetCreationTimestamp(); !t.IsZero() {
		w.line("- Created: " + utc(t.Time))
	}
	if t := o.GetDeletionTimestamp(); t != nil {
		w.line("- Deletion asked: " + utc(t.Time) + " or before (the grace period is included)")
		if f := o.GetFinalizers(); len(f) > 0 {
			w.line("- Held by the finalizers: " + w.names(f, incidentRows))
		}
		if u := in.Report.UsedBy; len(u) > 0 {
			w.line("- Used by the pods: " + w.names(u, incidentRows))
		}
	}
	found := "No likely credentials were found"
	if w.redacted > 0 {
		found = plural(w.redacted, "likely credential was", "likely credentials were") + " replaced with `" + redactedMark + "`"
	}
	w.line("\n> " + found + ". The search is best effort and can miss some: read the whole report before sharing it.")
}

func utc(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") + " UTC" }

func (in *Incident) ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return roundAge(in.At.Sub(t))
}

func (in *Incident) diagnosis(w *mdWriter, logs bool) {
	w.title("Diagnosis")
	if len(in.Report.Findings) == 0 {
		s := "Nothing wrong was found."
		if len(in.Unread) > 0 {
			s = "Nothing wrong was found in what could be read: some parts are missing, see the end."
		}
		w.line(s)
	}
	fs, more := firstOf(in.Report.Findings, incidentFindings)
	for _, f := range fs {
		level := map[Level]string{LevelError: "Error", LevelWarning: "Warning", LevelInfo: "Note"}[f.Level]
		l := "- **" + level + "**: " + mdText(w.findingTitle(f.Title))
		if len(f.Pods) > 0 {
			l += " (" + plural(len(f.Pods), "pod", "pods") + ": " + w.names(f.Pods, 5) + ")"
		}
		w.line(l)
		detail := f.Detail
		if !logs {
			detail = endedSayingRe.ReplaceAllString(detail, "$1 (message of the container left out)$2")
			detail = silent(detail)
		}
		if d := w.text(detail); d != "" {
			w.line("  - " + mdCode(d))
		}
	}
	w.more(more, "")
}

func (in *Incident) changes(w *mdWriter) {
	ch := in.Changes
	if ch == nil {
		return
	}
	w.title("What changed")
	s := fmt.Sprintf("Revision %d of %s %s", ch.Current.Number, strings.ToLower(ch.Res.Kind), mdCode(w.name(ch.Name)))
	if ch.At.IsZero() {
		s += ": when it was rolled out is not known"
	} else {
		s += ": " + ch.Step + " " + in.ago(ch.At) + " before the report, " + utc(ch.At)
	}
	if ch.Reused {
		s += " (a rollback: an earlier revision is used again)"
	}
	w.line(s + ".")
	if ch.PodRevision != 0 {
		w.line(fmt.Sprintf("\nThis pod is still of revision %d.", ch.PodRevision))
	}
	// The change cause is left out: it is an annotation, with anything in it.
	if ch.Previous != nil {
		w.line(fmt.Sprintf("\nCompared with revision %d:\n", ch.Previous.Number))
		// Our words, with names, images and quantities: values are never in it.
		ds, more := firstOf(ch.Diff, incidentRows)
		for _, d := range ds {
			w.line("- " + mdCode(w.name(d)))
		}
		w.more(more, "")
	}
	if ch.Evidence != "" {
		w.line("\n" + mdText(w.name(ch.Evidence)))
	}
	if len(ch.Stale)+len(ch.Unchecked) > 0 {
		w.line("")
	}
	for _, s := range ch.Stale {
		w.line("- " + mdText(w.name(s)))
	}
	if len(ch.Unchecked) > 0 {
		w.line("- Could not be checked: " + w.names(ch.Unchecked, incidentRows))
	}
}

// ---- pods ------------------------------------------------------------------------

func resourceText(l corev1.ResourceList) string {
	var out []string
	for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage} {
		if q, ok := l[n]; ok {
			out = append(out, string(n)+" "+q.String())
		}
	}
	var others []string
	for n, q := range l { // GPUs and the like
		if n != corev1.ResourceCPU && n != corev1.ResourceMemory && n != corev1.ResourceEphemeralStorage {
			others = append(others, string(n)+" "+q.String())
		}
	}
	slices.Sort(others)
	return orElse(strings.Join(append(out, others...), ", "), "none")
}

// stateInWords says in words what a container is doing.
func stateInWords(s corev1.ContainerStatus) string {
	end := func(t *corev1.ContainerStateTerminated) string {
		return orElse(t.Reason, "Ended") + fmt.Sprintf(", exit code %d", t.ExitCode)
	}
	out := "Waiting"
	switch {
	case s.State.Running != nil && s.Ready:
		out = "Running"
	case s.State.Running != nil:
		out = "Running, not ready"
	case s.State.Terminated != nil:
		return end(s.State.Terminated)
	case s.State.Waiting != nil && s.State.Waiting.Reason != "":
		out = s.State.Waiting.Reason
	}
	if t := s.LastTerminationState.Terminated; t != nil {
		out += " (last time: " + end(t) + ")"
	}
	return out
}

func (in *Incident) containers(w *mdWriter) {
	single := in.Res.Is("", "pods")
	head := []string{"Container", "State", "Restarts", "Requests", "Limits", "Image"}
	title, pods := "Containers", in.Report.Pods
	if !single {
		head = append([]string{"Pod"}, head...)
	}
	var spec corev1.PodSpec
	if len(pods) == 0 { // none runs: what they would be
		path := []string{"spec", "template", "spec"}
		if in.Res.Is("batch", "cronjobs") {
			path = append([]string{"spec", "jobTemplate"}, path...)
		}
		t, _, _ := unstructured.NestedMap(in.Report.Object.Object, path...)
		if runtime.DefaultUnstructuredConverter.FromUnstructured(t, &spec) != nil || len(spec.Containers) == 0 {
			return
		}
		title, head = "Containers (as configured)", []string{"Container", "Requests", "Limits", "Image"}
	}
	var rows [][]string
	add := func(p *corev1.Pod, cs []corev1.Container, init bool) {
		for _, c := range cs {
			name := mdCode(w.name(c.Name))
			if init {
				name += " (init)"
			}
			last := []string{resourceText(c.Resources.Requests), resourceText(c.Resources.Limits), mdCode(w.name(c.Image))}
			if p == nil {
				rows = append(rows, append([]string{name}, last...))
				continue
			}
			state, restarts := "Not started", "0"
			for _, s := range containerStatuses(p) {
				if s.Name == c.Name {
					state, restarts = stateInWords(s), fmt.Sprint(s.RestartCount)
				}
			}
			row := append([]string{name, mdText(w.name(state)), restarts}, last...)
			if !single {
				row = append([]string{mdCode(w.name(p.Name))}, row...)
			}
			rows = append(rows, row)
		}
	}
	if len(pods) == 0 {
		add(nil, spec.InitContainers, true)
		add(nil, spec.Containers, false)
	}
	for i := range pods {
		add(&pods[i].Pod, pods[i].Pod.Spec.InitContainers, true)
		add(&pods[i].Pod, pods[i].Pod.Spec.Containers, false)
	}
	w.title(title)
	rows, more := firstOf(rows, incidentRows)
	w.table(head, rows)
	if in.Report.MorePods > 0 {
		w.line(fmt.Sprintf("\n…and %d more, and those of %s that were not looked at.", more, plural(in.Report.MorePods, "pod", "pods")))
	} else {
		w.more(more, "")
	}
}

func (in *Incident) pods(w *mdWriter) {
	rep := in.Report
	total := len(rep.Pods) + rep.MorePods
	w.title(fmt.Sprintf("Pods (%d)", total))
	if total == 0 {
		s := "It has no pods."
		if slices.ContainsFunc(in.Unread, func(u string) bool { return strings.HasPrefix(u, "the pods") }) {
			s = "They could not be read."
		}
		w.line(s)
		return
	}
	prs, more := firstOf(rep.Pods, incidentRows)
	var rows [][]string
	for _, pr := range prs {
		restarts := int32(0)
		for _, s := range pr.Pod.Status.ContainerStatuses {
			restarts += s.RestartCount
		}
		rows = append(rows, []string{mdCode(w.name(pr.Pod.Name)), mdText(w.name(pr.Status())), fmt.Sprint(restarts),
			in.ago(pr.Pod.CreationTimestamp.Time), mdCode(w.name(pr.Pod.Spec.NodeName))})
	}
	w.table([]string{"Pod", "Status", "Restarts", "Age", "Node"}, rows)
	w.more(more+rep.MorePods, "")
}

func (in *Incident) jobs(w *mdWriter) {
	js, more := firstOf(in.Report.Jobs, incidentRows)
	if len(js) == 0 {
		return
	}
	w.title("Jobs")
	var rows [][]string
	for _, j := range js {
		state := "running"
		if s, _, _, _ := Condition(j.Object, "Complete"); s == "True" {
			state = "complete"
		} else if s, reason, _, _ := Condition(j.Object, "Failed"); s == "True" {
			state = strings.TrimSpace("failed " + reason)
		}
		rows = append(rows, []string{mdCode(w.name(j.GetName())), mdText(w.name(state)), in.ago(j.GetCreationTimestamp().Time)})
	}
	w.table([]string{"Job", "State", "Age"}, rows)
	w.more(more, "")
}

// ---- network ---------------------------------------------------------------------

func (in *Incident) service(w *mdWriter) {
	svc := in.Report.Service.Service
	w.title("Service")
	w.line("- Type: " + mdText(w.name(string(svc.Spec.Type))))
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		w.line("- Alias of: " + mdCode(w.name(svc.Spec.ExternalName)))
		return
	}
	var ports []string
	for _, p := range svc.Spec.Ports {
		ports = append(ports, servicePortText(p))
	}
	if len(ports) > 0 {
		w.line("- Ports: " + w.names(ports, incidentRows))
	}
	if len(svc.Spec.Selector) > 0 {
		w.line("- Selector: " + mdCode(w.name(selectorText(svc.Spec.Selector))))
	}
	es, more := firstOf(in.Report.Service.Endpoints, incidentRows)
	why := in.Report.Service.Unread
	switch {
	case why == "":
		w.title(fmt.Sprintf("Endpoints (%d)", len(in.Report.Service.Endpoints)))
	case len(es) == 0:
		w.title("Endpoints")
		w.line("They could not be read: " + why + ".")
		return
	default:
		w.title("Endpoints")
		w.line("They could not be read: " + why + ". These are the pods it selects.\n")
	}
	if len(es) == 0 {
		w.line("None.")
		return
	}
	var rows [][]string
	for _, e := range es {
		pod := mdCode(w.name(e.Pod))
		if pod == "" {
			pod = "not a pod"
		}
		rows = append(rows, []string{pod, w.names(e.Addresses, 4), mdText(w.name(e.State))})
	}
	w.table([]string{"Pod", "Addresses", "State"}, rows)
	w.more(more, "")
}

func (in *Incident) ingress(w *mdWriter) {
	rep := in.Report.Ingress
	w.title("Ingress")
	class, _, _ := unstructured.NestedString(in.Report.Object.Object, "spec", "ingressClassName")
	switch {
	case class != "":
		w.line("- Class: " + mdCode(w.name(class)))
	case rep.Class != "":
		w.line("- Class: set with the old annotation")
	default:
		w.line("- Class: none")
	}
	w.line("- Address: " + orElse(w.names(rep.Addresses, 4), "none yet"))
	w.title(fmt.Sprintf("Routes (%d)", len(rep.Routes)))
	rs, more := firstOf(rep.Routes, incidentRows)
	var rows [][]string
	for _, r := range rs {
		to := r.Target
		if r.Service != "" {
			to = r.Service
			if r.Port != "" {
				to += ":" + r.Port
			}
		}
		rows = append(rows, []string{mdCode(w.name(r.Label())), mdCode(w.name(to)), mdText(w.name(r.State))})
	}
	if len(rows) == 0 {
		w.line("None.")
	} else {
		w.table([]string{"Route", "Goes to", "State"}, rows)
	}
	w.more(more, "")
	cs, more := firstOf(rep.Certs, incidentRows)
	if len(cs) == 0 {
		return
	}
	w.title("Certificates")
	rows = nil
	for _, c := range cs {
		until := ""
		if !c.Until.IsZero() {
			until = utc(c.Until)
		}
		rows = append(rows, []string{mdCode(w.name(c.Secret)), mdText(w.name(c.State)), until, w.names(c.Hosts, 8), w.names(c.Names, 8)})
	}
	w.table([]string{"Secret", "State", "Until", "Served for", "Valid for"}, rows)
	w.more(more, "")
}

// ---- any object ------------------------------------------------------------------

func (in *Incident) conditions(w *mdWriter) {
	all, _, _ := unstructured.NestedSlice(in.Report.Object.Object, "status", "conditions")
	cs, more := firstOf(all, incidentRows)
	var rows [][]string
	for _, c := range cs {
		m := asMap(c)
		get := func(k string) string { s, _ := m[k].(string); return s }
		if get("type") != "" {
			rows = append(rows, []string{mdText(w.name(get("type"))), mdText(w.name(get("status"))), mdText(w.name(get("reason"))), mdCode(w.text(get("message")))})
		}
	}
	if len(rows) == 0 {
		return
	}
	w.title("Conditions")
	w.table([]string{"Type", "Status", "Reason", "Message"}, rows)
	w.more(more, "")
}

func (in *Incident) events(w *mdWriter, logs bool) {
	es, more := firstOf(in.Report.Events, incidentRows)
	w.title("Events")
	if len(es) == 0 {
		s := "None."
		if why := in.Report.EventsUnread(); why != "" {
			s = "They could not be read: " + why + "."
		}
		w.line(s)
		return
	}
	var rows [][]string
	for _, e := range es {
		msg := e.Message
		if !logs {
			msg = silent(msg)
		}
		rows = append(rows, []string{utc(eventTime(e)), fmt.Sprint(EventCount(e)), mdText(w.name(e.Type)), mdText(w.name(e.Reason)),
			mdCode(w.name(e.InvolvedObject.Name)), mdCode(w.text(msg))})
	}
	w.table([]string{"Last seen", "Times", "Type", "Reason", "Object", "Message"}, rows)
	if why := in.Report.EventsUnread(); why != "" {
		w.line("\nSome events could not be read: " + why + ".")
	}
	w.more(more, "")
}

func (in *Incident) output(w *mdWriter, logs bool) {
	o := in.Report.Output
	if o == nil {
		return
	}
	w.title("Last output of the container that ended badly")
	who := "Container " + mdCode(w.name(o.Container)) + " of pod " + mdCode(w.name(o.Pod))
	if o.Previous {
		who += ", the run before the current one"
	}
	if !logs {
		w.line(who + ": left out of this report.")
		return
	}
	// All of it at once: a private key is on several lines.
	read := make([]string, len(o.Lines))
	for i, l := range o.Lines {
		read[i] = l[:min(len(l), incidentRead)] // far more than is shown of it
	}
	s, n := Redact(w.hide(cleanText(strings.Join(read, "\n"))))
	w.redacted += n
	if strings.TrimSpace(s) == "" {
		w.line(who + " wrote nothing.")
		return
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > incidentLines {
		lines = lines[len(lines)-incidentLines:]
	}
	for i, l := range lines {
		lines[i] = cutText(strings.TrimRight(l, " "), incidentLine)
	}
	s = strings.Join(lines, "\n")
	fence := strings.Repeat("`", max(3, backticks(s)+1))
	w.line(fmt.Sprintf("%s, the last %s:\n\n%stext\n%s\n%s", who, plural(len(lines), "line", "lines"), fence, s, fence))
}
