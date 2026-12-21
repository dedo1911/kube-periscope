package kube

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// Level is how bad a finding is.
type Level int

// Levels, the worst first.
const (
	LevelError Level = iota
	LevelWarning
	LevelInfo
)

// Finding is one reason why an object does not work as it should.
type Finding struct {
	Level  Level
	Title  string
	Detail string // the message of the API server, or what to look at

	// The object it is about, when it is not the one being looked at.
	Kind, Name string

	// Pods are the pods of a workload that have it.
	Pods []string
}

// maxDiagnosedPods is how many pods of a workload are looked at in depth.
const maxDiagnosedPods = 50

// DiagnosePod explains what is wrong with a pod, from its status and its
// events; refs are the problems found in what it refers to (MissingRefs).
func DiagnosePod(p *corev1.Pod, events []corev1.Event, refs []Finding, now time.Time) []Finding {
	var out []Finding
	add := func(l Level, title, detail string) {
		out = append(out, Finding{Level: l, Title: title, Detail: strings.TrimSpace(detail)})
	}
	if p.DeletionTimestamp != nil {
		if late := now.Sub(p.DeletionTimestamp.Time); late > 30*time.Second { // it includes the grace period
			add(LevelWarning, "Stuck terminating", fmt.Sprintf("It should have ended %s ago. A finalizer is holding it, or its node does not answer.", roundAge(late)))
		} else {
			add(LevelInfo, "Terminating", "")
		}
	}
	if p.Status.Phase == corev1.PodFailed && p.Status.Reason != "" {
		add(LevelError, p.Status.Reason, p.Status.Message) // Evicted, NodeLost, DeadlineExceeded...
	} else if p.Status.Reason == "NodeLost" {
		add(LevelError, "NodeLost", p.Status.Message)
	}
	started := false
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			if c.Reason == corev1.PodReasonSchedulingGated {
				add(LevelWarning, "Not scheduled: held by a scheduling gate", gates(p))
			} else {
				add(LevelError, "Not scheduled on any node", c.Message)
			}
		}
	}
	for _, s := range containerStatuses(p) {
		if s.Started != nil && *s.Started || s.State.Running != nil {
			started = true
		}
		out = append(out, diagnoseContainer(p, s, events, now)...)
	}
	if !started && p.Status.Phase == corev1.PodPending {
		// What stops the pod's volumes and network is only in the events.
		for _, reason := range []string{"FailedMount", "FailedAttachVolume", "FailedCreatePodSandBox"} {
			if e := lastEvent(events, reason, ""); e != nil {
				add(LevelError, map[string]string{
					"FailedMount": "A volume cannot be mounted", "FailedAttachVolume": "A volume cannot be attached",
					"FailedCreatePodSandBox": "The pod's network cannot be set up",
				}[reason], e.Message)
			}
		}
	}
	for _, g := range p.Spec.ReadinessGates {
		ok := false
		for _, c := range p.Status.Conditions {
			ok = ok || c.Type == g.ConditionType && c.Status == corev1.ConditionTrue
		}
		if !ok && p.Status.Phase == corev1.PodRunning {
			add(LevelWarning, "Not ready: waiting for the readiness gate "+string(g.ConditionType), "")
		}
	}
	out = append(out, refs...)
	sortFindings(out)
	return out
}

func sortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Level != fs[j].Level {
			return fs[i].Level < fs[j].Level
		}
		// What a pod has is the cause, the state of its workload a symptom.
		return len(fs[i].Pods) > 0 && len(fs[j].Pods) == 0
	})
}

func gates(p *corev1.Pod) string {
	var out []string
	for _, g := range p.Spec.SchedulingGates {
		out = append(out, g.Name)
	}
	return strings.Join(out, ", ")
}

func containerStatuses(p *corev1.Pod) []corev1.ContainerStatus {
	return append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...)
}

func containerSpec(p *corev1.Pod, name string) *corev1.Container {
	for _, cs := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for i := range cs {
			if cs[i].Name == name {
				return &cs[i]
			}
		}
	}
	return nil
}

func diagnoseContainer(p *corev1.Pod, s corev1.ContainerStatus, events []corev1.Event, now time.Time) []Finding {
	var out []Finding
	add := func(l Level, title, detail string) {
		out = append(out, Finding{Level: l, Title: "Container " + s.Name + ": " + title, Detail: strings.TrimSpace(detail)})
	}
	ended := s.State.Terminated
	if ended == nil {
		ended = s.LastTerminationState.Terminated
	}
	why := func() string {
		if ended == nil {
			return ""
		}
		return endReason(p, s.Name, ended) + ", " + roundAge(now.Sub(ended.FinishedAt.Time)) + " ago"
	}
	// Not in the title: the same problem is listed once for all the pods.
	restarts := plural(int(s.RestartCount), "restart", "restarts") + ", the last time: "
	switch w := s.State.Waiting; {
	case w != nil && w.Reason == "CrashLoopBackOff":
		add(LevelError, "keeps crashing", restarts+orElse(why(), w.Message))
	case w != nil && (w.Reason == "ImagePullBackOff" || w.Reason == "ErrImagePull" || w.Reason == "InvalidImageName" || w.Reason == "ErrImageNeverPull"):
		detail := w.Message
		// While it backs off the status only says so: the cause is in the event.
		if e := lastEvent(events, "Failed", "pull"); e != nil {
			detail = e.Message
		}
		image := s.Image
		if c := containerSpec(p, s.Name); c != nil {
			image = c.Image
		}
		add(LevelError, "the image "+image+" cannot be pulled", detail)
	case w != nil && w.Reason != "" && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing":
		add(LevelError, w.Reason, w.Message) // CreateContainerConfigError, RunContainerError...
	case s.State.Terminated != nil && s.State.Terminated.ExitCode != 0 && p.DeletionTimestamp == nil: // deleting a pod kills them
		if s.RestartCount > 0 && p.Spec.RestartPolicy != corev1.RestartPolicyNever {
			add(LevelError, "keeps crashing", restarts+why())
		} else {
			add(LevelError, "failed", why())
		}
	case s.State.Running != nil && !s.Ready && !isInit(p, s.Name):
		detail := ""
		if e := lastEvent(events, "Unhealthy", "{"+s.Name+"}"); e != nil {
			detail = e.Message
		}
		title := "running but not ready"
		if s.Started != nil && !*s.Started {
			title = "running but not started yet (startup probe)"
		}
		add(LevelWarning, title, detail)
	case s.State.Running != nil:
		// It works now; say so when it was killed for failing its liveness probe.
		if e := lastEvent(events, "Unhealthy", "{"+s.Name+"}"); e != nil && strings.Contains(e.Message, "Liveness") && now.Sub(eventTime(*e)) < 10*time.Minute {
			add(LevelWarning, "the liveness probe is failing", e.Message)
		}
	}
	// A container that runs again after ending badly.
	if t := s.LastTerminationState.Terminated; t != nil && s.State.Running != nil && (t.ExitCode != 0 || t.Reason == "OOMKilled") {
		l := LevelWarning
		if now.Sub(t.FinishedAt.Time) > 24*time.Hour {
			l = LevelInfo
		}
		add(l, "has restarted", restarts+why())
	}
	return out
}

func isInit(p *corev1.Pod, name string) bool {
	return slices.ContainsFunc(p.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == name })
}

// endReason says how a container ended: the exit code, and what it means.
func endReason(p *corev1.Pod, container string, t *corev1.ContainerStateTerminated) string {
	if t.Reason == "OOMKilled" {
		s := "OOMKilled, it used more memory than it may"
		if c := containerSpec(p, container); c != nil {
			if l := c.Resources.Limits.Memory(); !l.IsZero() {
				s += " (limit " + l.String() + ")"
			}
		}
		return s
	}
	s := fmt.Sprintf("exit code %d", t.ExitCode)
	if m := exitMeaning(t.ExitCode); m != "" {
		s += ", " + m
	}
	if t.Reason != "" && t.Reason != "Error" && t.Reason != "Completed" {
		s += ", " + t.Reason
	}
	if t.Message != "" {
		s += ": " + FirstLine(t.Message)
	}
	return s
}

// exitMeaning explains the exit codes with a meaning of their own.
func exitMeaning(code int32) string {
	switch code {
	case 126:
		return "the command is not executable"
	case 127:
		return "the command was not found"
	case 134:
		return "it aborted (SIGABRT)"
	case 137:
		return "it was killed (SIGKILL)"
	case 139:
		return "it crashed (segmentation fault)"
	case 143:
		return "it was asked to stop (SIGTERM)"
	}
	return ""
}

// lastEvent is the most recent event with a reason; with part set, only
// those about a container ("{name}") or whose message has that text.
func lastEvent(events []corev1.Event, reason, part string) *corev1.Event {
	var best *corev1.Event
	for i := range events {
		e := &events[i]
		if e.Reason != reason || part != "" && !strings.Contains(e.InvolvedObject.FieldPath, part) && !strings.Contains(e.Message, part) {
			continue
		}
		if best == nil || eventTime(*e).After(eventTime(*best)) {
			best = e
		}
	}
	return best
}

func eventTime(e corev1.Event) time.Time {
	switch {
	case e.Series != nil && !e.Series.LastObservedTime.IsZero():
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

// EventTime is when an event was last seen.
func EventTime(e corev1.Event) time.Time { return eventTime(e) }

// EventCount is how many times an event was seen.
func EventCount(e corev1.Event) int32 {
	if e.Series != nil {
		return e.Series.Count
	}
	return max(e.Count, 1)
}

func roundAge(d time.Duration) string {
	switch d = max(d, 0); {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func orElse(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ---- what the pod refers to ------------------------------------------------------

// podRef is a config map or secret a pod needs, with the keys it reads.
type podRef struct {
	kind, name string
	keys       []string
}

// requiredRefs lists the config maps, secrets and claims without which the
// pod cannot start: the optional ones are left out.
func requiredRefs(s corev1.PodSpec) []podRef {
	var out []podRef
	add := func(optional *bool, kind, name string, keys ...string) {
		if name == "" || optional != nil && *optional {
			return
		}
		for i := range out {
			if out[i].kind == kind && out[i].name == name {
				for _, k := range keys {
					if !slices.Contains(out[i].keys, k) {
						out[i].keys = append(out[i].keys, k)
					}
				}
				return
			}
		}
		out = append(out, podRef{kind, name, keys})
	}
	items := func(ks []corev1.KeyToPath) []string {
		var keys []string
		for _, k := range ks {
			keys = append(keys, k.Key)
		}
		return keys
	}
	for _, v := range s.Volumes {
		switch {
		case v.ConfigMap != nil:
			add(v.ConfigMap.Optional, "ConfigMap", v.ConfigMap.Name, items(v.ConfigMap.Items)...)
		case v.Secret != nil:
			add(v.Secret.Optional, "Secret", v.Secret.SecretName, items(v.Secret.Items)...)
		case v.PersistentVolumeClaim != nil:
			add(nil, "PersistentVolumeClaim", v.PersistentVolumeClaim.ClaimName)
		case v.Projected != nil:
			for _, src := range v.Projected.Sources {
				if src.ConfigMap != nil {
					add(src.ConfigMap.Optional, "ConfigMap", src.ConfigMap.Name, items(src.ConfigMap.Items)...)
				}
				if src.Secret != nil {
					add(src.Secret.Optional, "Secret", src.Secret.Name, items(src.Secret.Items)...)
				}
			}
		}
	}
	for _, ct := range append(slices.Clone(s.InitContainers), s.Containers...) {
		for _, ef := range ct.EnvFrom {
			if ef.ConfigMapRef != nil {
				add(ef.ConfigMapRef.Optional, "ConfigMap", ef.ConfigMapRef.Name)
			}
			if ef.SecretRef != nil {
				add(ef.SecretRef.Optional, "Secret", ef.SecretRef.Name)
			}
		}
		for _, e := range ct.Env {
			if e.ValueFrom == nil {
				continue
			}
			if r := e.ValueFrom.ConfigMapKeyRef; r != nil {
				add(r.Optional, "ConfigMap", r.Name, r.Key)
			}
			if r := e.ValueFrom.SecretKeyRef; r != nil {
				add(r.Optional, "Secret", r.Name, r.Key)
			}
		}
	}
	return out
}

// MissingRefs looks for the config maps, secrets (and keys in them) and
// claims a pod needs that do not exist, and for claims without a volume.
// What the user may not read is not reported.
func (c *Client) MissingRefs(ctx context.Context, ns string, s corev1.PodSpec) []Finding {
	out, _ := c.missingRefs(ctx, ns, s)
	return out
}

// missingRefs also tells what could not be read.
func (c *Client) missingRefs(ctx context.Context, ns string, s corev1.PodSpec) (out []Finding, unread []Unread) {
	for _, r := range requiredRefs(s) {
		var err error
		has := func(string) bool { return true }
		switch r.kind {
		case "ConfigMap":
			var cm *corev1.ConfigMap
			if cm, err = c.Core.CoreV1().ConfigMaps(ns).Get(ctx, r.name, metav1.GetOptions{}); err == nil {
				has = func(k string) bool {
					_, ok := cm.Data[k]
					_, bin := cm.BinaryData[k]
					return ok || bin
				}
			}
		case "Secret":
			var sec *corev1.Secret
			if sec, err = c.Core.CoreV1().Secrets(ns).Get(ctx, r.name, metav1.GetOptions{}); err == nil {
				has = func(k string) bool { _, ok := sec.Data[k]; return ok }
			}
		case "PersistentVolumeClaim":
			var pvc *corev1.PersistentVolumeClaim
			pvc, err = c.Core.CoreV1().PersistentVolumeClaims(ns).Get(ctx, r.name, metav1.GetOptions{})
			if err == nil && pvc.Status.Phase != corev1.ClaimBound {
				f := Finding{Level: LevelError, Title: fmt.Sprintf("The claim %s has no volume (%s)", r.name, orElse(string(pvc.Status.Phase), "Pending")), Kind: r.kind, Name: r.name}
				if evs, err := c.eventsOf(ctx, ns, r.kind, r.name, string(pvc.UID)); err == nil && len(evs) > 0 {
					f.Detail = evs[0].Message
				}
				if strings.Contains(f.Detail, "waiting for first consumer") {
					continue // it is the claim that waits for the pod
				}
				out = append(out, f)
			}
		}
		if apierrors.IsNotFound(err) {
			out = append(out, Finding{Level: LevelError, Title: r.kind + " " + r.name + " does not exist", Kind: r.kind, Name: r.name})
			continue
		}
		if err != nil {
			unread = append(unread, Unread{r.kind + " " + r.name + ", which the pod needs", err})
			continue
		}
		for _, k := range r.keys {
			if !has(k) {
				out = append(out, Finding{Level: LevelError, Title: fmt.Sprintf("%s %s has no key %s", r.kind, r.name, k), Kind: r.kind, Name: r.name})
			}
		}
	}
	return out, unread
}

// eventsOf lists the events about an object, the latest first.
func (c *Client) eventsOf(ctx context.Context, ns, kind, name, uid string) ([]corev1.Event, error) {
	r := Resource{Kind: kind, Namespaced: ns != ""}
	l, err := c.Core.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: EventSelector(r, ns, name, uid)})
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(l.Items, func(e corev1.Event) bool {
		return e.InvolvedObject.Name != name || e.InvolvedObject.Kind != kind
	})
	sortEvents(out)
	return out, nil
}

func sortEvents(es []corev1.Event) {
	sort.SliceStable(es, func(i, j int) bool { return eventTime(es[i]).After(eventTime(es[j])) })
}

// ---- overview ----------------------------------------------------------------------

// PodReport is a pod and what is wrong with it.
type PodReport struct {
	Pod      corev1.Pod
	Findings []Finding
	Unread   []Unread // of what it refers to
}

// Unread is a part of a report that could not be read, and why.
type Unread struct {
	What string
	Err  error
}

// Status is the pod's status, as in the relations view.
func (p PodReport) Status() string { return podStatus(&p.Pod) }

// Healthy reports whether nothing more than a note was found.
func (p PodReport) Healthy() bool {
	return !slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Level < LevelInfo })
}

// Output is the end of what a container wrote before it ended.
type Output struct {
	Pod, Container string
	Previous       bool // of the run before the current one
	Lines          []string
}

// ObjectReport is what the overview of an object shows.
type ObjectReport struct {
	Object   *unstructured.Unstructured
	Findings []Finding
	Pods     []PodReport // of a workload, or the pod itself
	MorePods int         // pods not looked at
	Jobs     []unstructured.Unstructured
	Output   *Output
	Events   []corev1.Event // the latest first
	// UsedBy are the pods that keep a claim from being deleted.
	UsedBy []string

	Service *ServiceReport // of a service
	Ingress *IngressReport // of an ingress

	// Unread are the parts left out because they could not be read.
	Unread []Unread
}

// Why says why it could not be read, without the words of the error: they
// name the API server and the user.
func (u Unread) Why() string { return readProblem(u.Err) }

// EventsUnread says why the events could not be read, "": they were.
func (rep *ObjectReport) EventsUnread() string {
	for _, u := range rep.Unread {
		if u.What == unreadEvents || u.What == unreadPodEvents {
			return u.Why()
		}
	}
	return ""
}

const (
	unreadEvents    = "the events"
	unreadPodEvents = "the events of the pods"
)

// NotRead are the parts that could not be read, but for those a finding
// already tells of.
func (rep *ObjectReport) NotRead() []Unread {
	var out []Unread
	for _, u := range rep.Unread {
		told := slices.ContainsFunc(rep.Findings, func(f Finding) bool { return f.Title == "Not checked: "+u.What }) ||
			slices.ContainsFunc(out, func(o Unread) bool { return o.What == u.What })
		if !told {
			out = append(out, u)
		}
	}
	return out
}

func (rep *ObjectReport) unread(what string, err error) {
	if err != nil {
		rep.Unread = append(rep.Unread, Unread{what, err})
	}
}

// HasPods reports whether the overview of r is about its pods.
func (r Resource) HasPods() bool { return r.Is("", "pods") || podTemplated(r) }

// Report gathers the overview of an object: its state, what is wrong with
// it and its pods, the last words of a container that crashed, its events.
// What the user may not read is left out. When it fails after reading the
// object itself, what is known so far comes with the error.
func (c *Client) Report(ctx context.Context, r Resource, ns, name string) (*ObjectReport, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	rep := &ObjectReport{Object: obj}
	rep.Events, err = c.eventsOf(ctx, ns, r.Kind, name, string(obj.GetUID()))
	rep.unread(unreadEvents, err)
	now := time.Now()
	switch {
	case r.Is("", "pods"):
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &p); err != nil {
			return nil, err
		}
		rep.Pods = []PodReport{c.reportPod(ctx, p, rep.Events, true, now)}
		rep.Findings = rep.Pods[0].Findings
	case r.Is("batch", "cronjobs"):
		rep.Findings = diagnoseObject(obj, rep.Events)
		l, err := c.Core.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
		rep.unread("the jobs", err)
		if err == nil {
			for i := range l.Items {
				if !ownedBy(l.Items[i].OwnerReferences, string(obj.GetUID())) {
					continue
				}
				u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&l.Items[i])
				if err == nil {
					rep.Jobs = append(rep.Jobs, unstructured.Unstructured{Object: u})
				}
			}
			sort.Slice(rep.Jobs, func(i, j int) bool {
				return rep.Jobs[i].GetCreationTimestamp().After(rep.Jobs[j].GetCreationTimestamp().Time)
			})
			if len(rep.Jobs) > 0 {
				if s, reason, msg, _ := Condition(rep.Jobs[0].Object, "Failed"); s == "True" {
					rep.Findings = append(rep.Findings, Finding{Level: LevelError, Title: "The last job failed: " + reason, Detail: msg, Kind: "Job", Name: rep.Jobs[0].GetName()})
				}
			}
		}
	case podTemplated(r):
		rep.Findings = diagnoseObject(obj, rep.Events)
		if err := c.reportPods(ctx, r, rep, now); err != nil {
			return rep, err
		}
	case r.Is("", "services"):
		rep.Findings = diagnoseObject(obj, rep.Events)
		if err := c.reportService(ctx, rep, now); err != nil {
			return nil, err
		}
	case r.Is("networking.k8s.io", "ingresses"):
		rep.Findings = diagnoseObject(obj, rep.Events)
		if err := c.reportIngress(ctx, rep, now); err != nil {
			return nil, err
		}
	default:
		rep.Findings = diagnoseObject(obj, rep.Events)
		if r.Is("", "persistentvolumeclaims") && obj.GetDeletionTimestamp() != nil {
			l, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
			rep.unread("the pods that use the claim", err)
			if err == nil {
				for _, p := range l.Items {
					if slices.ContainsFunc(p.Spec.Volumes, func(v corev1.Volume) bool {
						return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == name
					}) {
						rep.UsedBy = append(rep.UsedBy, p.Name)
					}
				}
			}
		}
	}
	sortFindings(rep.Findings)
	for _, pr := range rep.Pods {
		rep.Unread = append(rep.Unread, pr.Unread...)
	}
	rep.Output, err = c.lastOutput(ctx, rep.Pods, outputLines)
	rep.unread("the last output of the container that ended badly", err)
	return rep, nil
}

// reportPods looks at the pods of a workload. Their findings are joined to
// those of the workload, one for all the pods that have it.
func (c *Client) reportPods(ctx context.Context, r Resource, rep *ObjectReport, now time.Time) error {
	ns, name := rep.Object.GetNamespace(), rep.Object.GetName()
	sel, err := c.PodSelector(ctx, r, ns, name)
	if err != nil {
		return err
	}
	l, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return err
	}
	owners := c.podOwners(ctx, r, rep.Object)
	pods := slices.DeleteFunc(l.Items, func(p corev1.Pod) bool {
		// The selector also matches the pods of another workload with the same labels.
		return owners != nil && !slices.ContainsFunc(p.OwnerReferences, func(o metav1.OwnerReference) bool { return owners[string(o.UID)] })
	})
	byPod := map[string][]corev1.Event{}
	if len(pods) > 0 {
		evs, err := c.Core.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.kind=Pod"})
		rep.unread(unreadPodEvents, err)
		if err == nil {
			for _, e := range evs.Items {
				byPod[e.InvolvedObject.Name] = append(byPod[e.InvolvedObject.Name], e)
			}
		}
	}
	// The pods with problems first, then the newest.
	sort.SliceStable(pods, func(i, j int) bool {
		if a, b := podReady(&pods[i]), podReady(&pods[j]); a != b {
			return b
		}
		return pods[i].CreationTimestamp.After(pods[j].CreationTimestamp.Time)
	})
	if len(pods) > maxDiagnosedPods {
		rep.MorePods = len(pods) - maxDiagnosedPods
		pods = pods[:maxDiagnosedPods]
	}
	// The pods of a workload refer to the same objects: one is enough.
	checked := false
	for _, p := range pods {
		evs := byPod[p.Name]
		sortEvents(evs)
		pr := c.reportPod(ctx, p, evs, !checked, now)
		checked = checked || !podStarted(&p)
		rep.Pods = append(rep.Pods, pr)
		for _, f := range pr.Findings {
			rep.Findings = mergeFinding(rep.Findings, f, p.Name)
		}
		for _, e := range evs {
			if e.Type == corev1.EventTypeWarning {
				rep.Events = append(rep.Events, e)
			}
		}
	}
	sortEvents(rep.Events)
	return nil
}

// podOwners are the UIDs of what owns the pods of a workload: itself or, for
// a deployment, its replica sets. nil when they are not known.
func (c *Client) podOwners(ctx context.Context, r Resource, obj *unstructured.Unstructured) map[string]bool {
	uid := string(obj.GetUID())
	if uid == "" {
		return nil
	}
	out := map[string]bool{uid: true}
	if r.Is("apps", "deployments") {
		l, err := c.Core.AppsV1().ReplicaSets(obj.GetNamespace()).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil
		}
		for _, rs := range l.Items {
			if ownedBy(rs.OwnerReferences, uid) {
				out[string(rs.UID)] = true
			}
		}
	}
	return out
}

func podReady(p *corev1.Pod) bool {
	if p.Status.Phase == corev1.PodSucceeded {
		return true
	}
	return slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
}

// podStarted reports whether every container has started at least once: then
// what the pod refers to exists.
func podStarted(p *corev1.Pod) bool {
	sts := containerStatuses(p)
	for _, s := range sts {
		if s.State.Running == nil && s.State.Terminated == nil && s.LastTerminationState.Terminated == nil {
			return false
		}
	}
	return len(sts) > 0
}

func (c *Client) reportPod(ctx context.Context, p corev1.Pod, events []corev1.Event, refs bool, now time.Time) PodReport {
	var missing []Finding
	var unread []Unread
	if refs && !podStarted(&p) {
		missing, unread = c.missingRefs(ctx, p.Namespace, p.Spec)
	}
	return PodReport{Pod: p, Findings: DiagnosePod(&p, events, missing, now), Unread: unread}
}

// mergeFinding adds a pod's finding to those of its workload; the same one
// in several pods is listed once.
func mergeFinding(fs []Finding, f Finding, pod string) []Finding {
	if f.Title == "Terminating" {
		return fs // a rollout replacing its pods
	}
	for i := range fs {
		if fs[i].Title == f.Title && fs[i].Kind == f.Kind && fs[i].Name == f.Name && len(fs[i].Pods) > 0 {
			fs[i].Pods = append(fs[i].Pods, pod)
			return fs
		}
	}
	f.Pods = []string{pod}
	return append(fs, f)
}

// goodWhenFalse are the conditions that tell of a problem when true.
var goodWhenFalse = map[string]bool{"ReplicaFailure": true, "Failed": true, "FailureTarget": true, "Stalled": true,
	"MemoryPressure": true, "DiskPressure": true, "PIDPressure": true, "NetworkUnavailable": true,
	"NamespaceDeletionDiscoveryFailure": true, "NamespaceDeletionContentFailure": true,
	"NamespaceDeletionGroupVersionParsingFailure": true, "NamespaceContentRemaining": true, "NamespaceFinalizersRemaining": true,
	"ControllerResizeError": true, "NodeResizeError": true}

// goodWhenTrue are the conditions that tell of a problem when not true. The
// others, which every controller names as it likes, are left to describe.
var goodWhenTrue = map[string]bool{"Ready": true, "Available": true, "Healthy": true, "Synced": true, "Established": true,
	"NamesAccepted": true, "Accepted": true, "Programmed": true, "ResolvedRefs": true, "ScalingActive": true, "AbleToScale": true}

// diagnoseObject explains what is wrong with an object from its spec, its
// conditions and its events.
func diagnoseObject(obj *unstructured.Unstructured, events []corev1.Event) []Finding {
	var out []Finding
	if paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); paused {
		out = append(out, Finding{Level: LevelWarning, Title: "The rollout is paused", Detail: "Changes to its pods are not rolled out until it is resumed."})
	}
	if susp, _, _ := unstructured.NestedBool(obj.Object, "spec", "suspend"); susp {
		out = append(out, Finding{Level: LevelWarning, Title: "Suspended"})
	}
	if n, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); ok && n == 0 && podTemplatedKind(obj.GetKind()) {
		out = append(out, Finding{Level: LevelInfo, Title: "Scaled to 0: it has no pods"})
	}
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		m, _ := c.(map[string]any)
		typ, _ := m["type"].(string)
		status, _ := m["status"].(string)
		reason, _ := m["reason"].(string)
		msg, _ := m["message"].(string)
		switch {
		case typ == "FileSystemResizePending":
			if status == "True" {
				out = append(out, Finding{Level: LevelInfo, Title: "The volume has grown, its file system has not yet", Detail: msg})
			}
		case status == "True" && goodWhenFalse[typ],
			status != "True" && (goodWhenTrue[typ] || typ == "Progressing" && obj.GetKind() == "Deployment"):
			title := typ + " is " + status
			if reason != "" && reason != typ {
				title += ": " + reason
			}
			l := LevelError
			if status == "Unknown" {
				l = LevelWarning
			}
			out = append(out, Finding{Level: l, Title: title, Detail: msg})
		}
	}
	// Why a controller cannot create the pods is often only in its events.
	if e := lastEvent(events, "FailedCreate", ""); e != nil && time.Since(eventTime(*e)) < 30*time.Minute && podTemplatedKind(obj.GetKind()) {
		out = append(out, Finding{Level: LevelError, Title: "Pods cannot be created", Detail: e.Message})
	}
	return out
}

func podTemplatedKind(kind string) bool {
	switch kind {
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		return true
	}
	return false
}

// outputLines is how much of a crashed container's output is shown.
const outputLines = 15

var errLogsGone = errors.New("the node does not have the logs any more")

// lastOutput reads the end of the logs of the first container that ended
// badly: what it wrote before dying usually says why.
func (c *Client) lastOutput(ctx context.Context, pods []PodReport, n int) (*Output, error) {
	for _, pr := range pods {
		if pr.Pod.DeletionTimestamp != nil {
			continue
		}
		for _, s := range containerStatuses(&pr.Pod) {
			previous := false
			switch t, last := s.State.Terminated, s.LastTerminationState.Terminated; {
			case t != nil && t.ExitCode != 0:
			case last != nil && last.ExitCode != 0:
				previous = true
			default:
				continue
			}
			rc, err := c.Logs(ctx, pr.Pod.Namespace, pr.Pod.Name, LogOptions{Container: s.Name, Previous: previous, TailLines: int64(n)})
			if err != nil {
				return nil, err // forbidden, or the node has already removed it
			}
			defer rc.Close()
			lines := readLines(rc, n)
			if len(lines) == 1 && strings.HasPrefix(lines[0], "unable to retrieve container logs for ") {
				return nil, errLogsGone // the kubelet's own words, in place of the logs
			}
			return &Output{Pod: pr.Pod.Name, Container: s.Name, Previous: previous, Lines: lines}, nil
		}
	}
	return nil, nil
}
