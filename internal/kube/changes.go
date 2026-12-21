package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"
	"sigs.k8s.io/yaml"
)

// Changes tells what the last rollout of a workload changed.
type Changes struct {
	Res       Resource // the workload: for a pod, the one it belongs to
	Namespace string
	Name      string

	Current  Revision
	Previous *Revision // nil: the only revision

	// At is when the current revision was rolled out, zero: not known. Step
	// is what happened then.
	At   time.Time
	Step string
	// Reused tells that the revision is an earlier one, used again by an undo.
	Reused bool

	Diff []string // what differs from the previous revision, images first
	// PodRevision is the revision of the pod looked at, when not the current one.
	PodRevision int64
	// Evidence says how the problems of the pods relate to the rollout, "":
	// nothing can be said.
	Evidence  string
	Stale     []string // config maps and secrets updated after the pods started
	Unchecked []string // what could not be read
}

const revisionHistoryAnnotation = "deployment.kubernetes.io/revision-history"

// maxCheckedRefs is how many config maps and secrets are asked for.
const maxCheckedRefs = 8

// WhatChanged compares the current revision of the workload of a report (or
// of the workload its pod belongs to) with the previous one. It is nil for
// what has no rollouts. seen keeps what was read of the config maps and secrets
// from one refresh to the next, nil: read them again.
func (c *Client) WhatChanged(ctx context.Context, r Resource, rep *ObjectReport, seen *ConfigTimes) (*Changes, error) {
	ns, name := rep.Object.GetNamespace(), rep.Object.GetName()
	isPod := r.Is("", "pods")
	obj := rep.Object
	if isPod {
		var err error
		if r, name, err = c.rolledOutBy(ctx, &rep.Pods[0].Pod); err != nil {
			return nil, err
		}
		obj = nil
	}
	if !r.Rollbackable() {
		return nil, nil
	}
	revs, err := c.Revisions(ctx, r, ns, name)
	if apierrors.IsNotFound(err) || err == nil && len(revs) == 0 {
		return nil, nil // the workload is gone, or nothing was rolled out yet
	}
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(revs, func(rv Revision) bool { return rv.Current })
	if i < 0 {
		return nil, errors.New("the current revision is not known yet")
	}
	ch := &Changes{Res: r, Namespace: ns, Name: name, Current: revs[i]}
	if obj == nil && (len(revs) > 1 && !rep.Pods[0].Healthy() || r.Is("apps", "deployments") && reused(revs, i)) {
		if obj, err = c.Get(ctx, r, ns, name); err != nil {
			ch.Unchecked = append(ch.Unchecked, strings.ToLower(r.Kind)+" "+name)
		}
	}
	ch.Reused = reused(revs, i)
	ch.At, ch.Step = rolloutTime(r, obj, revs, i)
	stale, unchecked := c.staleConfig(ctx, ns, rep.Pods, seen)
	ch.Stale, ch.Unchecked = stale, append(ch.Unchecked, unchecked...)
	if i+1 >= len(revs) { // they are sorted, the newest first
		return ch, nil
	}
	ch.Previous = &revs[i+1]
	ch.Diff = templateDiff(ch.Previous.Template, ch.Current.Template)

	pods, more := rep.Pods, rep.MorePods
	if isPod {
		if n := revisionOf(&pods[0].Pod, name, revs); n != 0 && n != ch.Current.Number {
			ch.PodRevision = n
		}
		// The other pods tell whether the older revision works.
		if obj != nil && !pods[0].Healthy() {
			if all, err := c.siblings(ctx, r, obj); err != nil {
				ch.Unchecked = append(ch.Unchecked, "the other pods")
			} else {
				pods = all
			}
		}
	}
	ch.Evidence = rolloutEvidence(ch, obj, revs, pods, more > 0, time.Now())
	return ch, nil
}

// rolledOutBy is the workload whose rollouts replace the pod. Unlike
// PodOwner it tells a failed read from a pod without one.
func (c *Client) rolledOutBy(ctx context.Context, p *corev1.Pod) (Resource, string, error) {
	o := metav1.GetControllerOf(p)
	if o != nil && o.Kind == "ReplicaSet" && o.APIVersion == "apps/v1" {
		rs, err := c.Core.AppsV1().ReplicaSets(p.Namespace).Get(ctx, o.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return Resource{}, "", nil
		}
		if err != nil {
			return Resource{}, "", err
		}
		o = metav1.GetControllerOf(rs)
	}
	if o == nil || o.APIVersion != "apps/v1" {
		return Resource{}, "", nil
	}
	name, ok := map[string]string{"Deployment": "deployments", "StatefulSet": "statefulsets", "DaemonSet": "daemonsets"}[o.Kind]
	if !ok {
		return Resource{}, "", nil
	}
	return Resource{Group: "apps", Version: "v1", Name: name, Kind: o.Kind, Namespaced: true}, o.Name, nil
}

// siblings are the pods of a workload, judged by their status only.
func (c *Client) siblings(ctx context.Context, r Resource, obj *unstructured.Unstructured) ([]PodReport, error) {
	sel, err := c.PodSelector(ctx, r, obj.GetNamespace(), obj.GetName())
	if err != nil {
		return nil, err
	}
	l, err := c.Core.CoreV1().Pods(obj.GetNamespace()).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var out []PodReport
	for _, p := range l.Items {
		out = append(out, PodReport{Pod: p, Findings: DiagnosePod(&p, nil, nil, now)})
	}
	return out, nil
}

// revisionOf is the revision a pod was made from, 0: not known.
func revisionOf(p *corev1.Pod, workload string, revs []Revision) int64 {
	o := metav1.GetControllerOf(p)
	if o == nil {
		return 0
	}
	hash := p.Labels["controller-revision-hash"]
	for _, rv := range revs {
		if o.Kind == "ReplicaSet" && o.Name == rv.Name ||
			o.Kind != "ReplicaSet" && o.Name == workload && hash != "" && (rv.Name == hash || rv.Name == workload+"-"+hash) {
			return rv.Number
		}
	}
	return 0
}

// ---- when ------------------------------------------------------------------------

// reused reports whether revision i is surely an earlier one used again: an
// undo does not make a new ReplicaSet or ControllerRevision, it gives the old
// one a new number.
func reused(revs []Revision, i int) bool {
	return revs[i].meta.Annotations[revisionHistoryAnnotation] != "" ||
		slices.ContainsFunc(revs, func(rv Revision) bool { return rv.Created.After(revs[i].Created) })
}

// rolloutTime is when revision i was rolled out, and what happened then. The
// creation of the ReplicaSet or ControllerRevision says it only the first
// time it is used.
func rolloutTime(r Resource, obj *unstructured.Unstructured, revs []Revision, i int) (time.Time, string) {
	rv := revs[i]
	again := reused(revs, i)
	var at time.Time
	step := "rolled out"
	if r.Is("apps", "deployments") {
		if !again {
			return rv.Created, step
		}
		at, step = progressTime(obj, rv.Name)
	} else {
		renumbered := time.Time{}
		for _, f := range rv.meta.ManagedFields {
			if f.Time != nil && f.Time.After(renumbered) && hasField(f, "revision") {
				renumbered = f.Time.Time
			}
		}
		switch {
		case again:
			at = renumbered
		case renumbered.Sub(rv.Created) <= 2*time.Second:
			return rv.Created, step
		default:
			// Updated after it was made: likely an undo of an undo, but it
			// cannot be told from a controller that adopted it.
			return time.Time{}, ""
		}
	}
	for _, o := range revs {
		if o.Created.After(at) {
			return time.Time{}, "" // it speaks of an earlier rollout
		}
	}
	return at, step
}

// progressTime reads the last step of the rollout of a ReplicaSet from the
// deployment's Progressing condition. Its message names the ReplicaSet.
func progressTime(obj *unstructured.Unstructured, rs string) (time.Time, string) {
	if obj == nil {
		return time.Time{}, ""
	}
	_, reason, msg, _ := Condition(obj.Object, "Progressing")
	at := conditionTime(obj, "Progressing", "lastUpdateTime")
	if at.IsZero() || !strings.Contains(msg, `"`+rs+`"`) {
		return time.Time{}, ""
	}
	switch reason {
	case "NewReplicaSetAvailable":
		return at, "rollout finished"
	case "ProgressDeadlineExceeded":
		return at, "rollout given up as too slow"
	}
	return at, "rollout last moved on"
}

func conditionTime(obj *unstructured.Unstructured, typ, field string) time.Time {
	conds, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range conds {
		if m, _ := c.(map[string]any); m["type"] == typ {
			s, _ := m[field].(string)
			t, _ := time.Parse(time.RFC3339, s)
			return t
		}
	}
	return time.Time{}
}

func hasField(f metav1.ManagedFieldsEntry, names ...string) bool {
	if f.FieldsV1 == nil {
		return false
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(f.FieldsV1.GetRawBytes(), &top) != nil {
		return false
	}
	return slices.ContainsFunc(names, func(n string) bool { _, ok := top["f:"+n]; return ok })
}

// ---- evidence --------------------------------------------------------------------

// rolloutEvidence compares the pods of the current revision with those of the
// older ones. It never says that the rollout is the cause.
func rolloutEvidence(ch *Changes, obj *unstructured.Unstructured, revs []Revision, pods []PodReport, more bool, now time.Time) string {
	bad, oldBad, oldGood := 0, 0, 0
	for _, pr := range pods {
		if pr.Pod.DeletionTimestamp != nil || pr.Pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		switch n := revisionOf(&pr.Pod, ch.Name, revs); {
		case n == 0:
		case n == ch.Current.Number:
			if failing(pr, now) {
				bad++
			}
		case podReady(&pr.Pod) && !failing(pr, now): // a restart of yesterday does not count
			oldGood++
		default:
			oldBad++
		}
	}
	switch {
	case bad == 0:
		return ""
	case oldBad > 0:
		return "Pods of an older revision have problems too: they may be older than the rollout."
	case oldGood > 0:
		least := ""
		if more {
			least = "at least "
		}
		s := fmt.Sprintf("%s%s of revision %d with problems, %s%s of an older revision healthy.", least, plural(bad, "pod", "pods"),
			ch.Current.Number, least, plural(oldGood, "pod", "pods"))
		if ch.Reused || ch.At.IsZero() {
			return s // its pods may be there since before the rollout
		}
		return "The problems started after the rollout: " + s
	case obj != nil && !ch.Reused && !ch.At.IsZero():
		// It was available until then, so also after the rollout began.
		status, _, _, _ := Condition(obj.Object, "Available")
		if t := conditionTime(obj, "Available", "lastTransitionTime"); status == "False" && t.After(ch.At) {
			return fmt.Sprintf("The %s stopped being available after the rollout: %s ago, %s after it began.",
				strings.ToLower(ch.Res.Kind), roundAge(now.Sub(t)), roundAge(t.Sub(ch.At)))
		}
	}
	return ""
}

// failing reports whether a pod has more than a slow start.
func failing(pr PodReport, now time.Time) bool {
	if slices.ContainsFunc(pr.Findings, func(f Finding) bool { return f.Level == LevelError }) {
		return true
	}
	// Between two crashes it looks like it runs.
	return slices.ContainsFunc(containerStatuses(&pr.Pod), func(s corev1.ContainerStatus) bool {
		t := s.LastTerminationState.Terminated
		return t != nil && t.ExitCode != 0 && now.Sub(t.FinishedAt.Time) < 10*time.Minute
	})
}

// ---- what ------------------------------------------------------------------------

// templateDiff says in short what differs between two pod templates (YAML):
// the images first. Values that may be secret (variables, commands, probes,
// annotations) are only named.
func templateDiff(before, after string) []string {
	var a, b map[string]any
	if before == "" || after == "" || yaml.Unmarshal([]byte(before), &a) != nil || yaml.Unmarshal([]byte(after), &b) != nil {
		return []string{"the pod templates could not be compared"}
	}
	if reflect.DeepEqual(a, b) {
		return []string{"nothing in the pod template"}
	}
	var d diffLines
	as, bs := asMap(a["spec"]), asMap(b["spec"])
	d.containers("init container ", as["initContainers"], bs["initContainers"])
	d.containers("container ", as["containers"], bs["containers"])
	d.names(rankVolumes, "volumes", byName(as["volumes"]), byName(bs["volumes"]))
	d.others("pod", as, bs, "initContainers", "containers", "volumes")

	am, bm := asMap(a["metadata"]), asMap(b["metadata"])
	aa, ba := maps.Clone(asMap(am["annotations"])), maps.Clone(asMap(bm["annotations"]))
	const restarted = "kubectl.kubernetes.io/restartedAt"
	was, _ := aa[restarted].(string)
	is, _ := ba[restarted].(string)
	t0, _ := time.Parse(time.RFC3339, was)
	if t1, _ := time.Parse(time.RFC3339, is); t1.After(t0) { // an undo may go back to an older one
		d.add(rankOther, "restarted on request (rollout restart)")
		delete(aa, restarted)
		delete(ba, restarted)
	}
	d.names(rankOther, "annotations", aa, ba)
	d.names(rankOther, "labels", asMap(am["labels"]), asMap(bm["labels"]))
	if len(d) == 0 {
		d.add(rankOther, "details of the pod template: see the full diff")
	}
	sort.SliceStable(d, func(i, j int) bool { return d[i].rank < d[j].rank })
	out := make([]string, len(d))
	for i, l := range d {
		out[i] = l.text
	}
	return out
}

const (
	rankImage = iota
	rankContainer
	rankEnv
	rankResources
	rankProbe
	rankCommand
	rankVolumes
	rankOther
)

type diffLine struct {
	rank int
	text string
}

type diffLines []diffLine

func (d *diffLines) add(rank int, text string) { *d = append(*d, diffLine{rank, text}) }

func (d *diffLines) containers(kind string, before, after any) {
	a, b := byName(before), byName(after)
	for _, name := range keysOf(a, b) {
		ca, cb := asMap(a[name]), asMap(b[name])
		switch {
		case ca == nil:
			d.add(rankContainer, fmt.Sprintf("%s%s added (%v)", kind, name, cb["image"]))
			continue
		case cb == nil:
			d.add(rankContainer, kind+name+" removed")
			continue
		}
		of := " of " + name
		if ca["image"] != cb["image"] {
			d.add(rankImage, fmt.Sprintf("image%s: %s → %s", of, orNone(ca["image"]), orNone(cb["image"])))
		}
		ea, eb := byName(ca["env"]), byName(cb["env"])
		if reflect.DeepEqual(ea, eb) && !reflect.DeepEqual(ca["env"], cb["env"]) {
			d.add(rankEnv, "variables"+of+": their order changed")
		}
		d.names(rankEnv, "variables"+of, ea, eb)
		d.whole(rankEnv, "variables from config maps and secrets (envFrom)"+of, ca["envFrom"], cb["envFrom"])
		ra, rb := asMap(ca["resources"]), asMap(cb["resources"])
		for _, part := range []string{"requests", "limits"} {
			qa, qb := asMap(ra[part]), asMap(rb[part])
			for _, q := range keysOf(qa, qb) {
				if !reflect.DeepEqual(qa[q], qb[q]) {
					d.add(rankResources, fmt.Sprintf("%s %s%s: %s → %s", q, strings.TrimSuffix(part, "s"), of, orNone(qa[q]), orNone(qb[q])))
				}
			}
		}
		d.others("resources"+of, ra, rb, "requests", "limits")
		for _, p := range []string{"liveness", "readiness", "startup"} {
			d.whole(rankProbe, p+" probe"+of, ca[p+"Probe"], cb[p+"Probe"])
		}
		d.whole(rankCommand, "command"+of, ca["command"], cb["command"])
		d.whole(rankCommand, "arguments"+of, ca["args"], cb["args"])
		d.whole(rankVolumes, "volume mounts"+of, ca["volumeMounts"], cb["volumeMounts"])
		d.others(strings.TrimSpace(kind)+" "+name, ca, cb, "name", "image", "env", "envFrom", "resources", "livenessProbe", "readinessProbe",
			"startupProbe", "command", "args", "volumeMounts")
	}
}

// whole tells that a field changed, without its value.
func (d *diffLines) whole(rank int, what string, a, b any) {
	if !reflect.DeepEqual(a, b) {
		d.add(rank, what+" "+change(a, b))
	}
}

// names lists the entries that differ, without their values.
func (d *diffLines) names(rank int, what string, a, b map[string]any) {
	var parts []string
	for _, k := range keysOf(a, b) {
		if !reflect.DeepEqual(a[k], b[k]) {
			parts = append(parts, k+" "+change(a[k], b[k]))
		}
	}
	if len(parts) > 0 {
		d.add(rank, what+": "+strings.Join(parts, ", "))
	}
}

// others names the fields that differ, but for those told in their own way.
func (d *diffLines) others(what string, a, b map[string]any, but ...string) {
	a, b = maps.Clone(a), maps.Clone(b)
	for _, k := range but {
		delete(a, k)
		delete(b, k)
	}
	d.names(rankOther, what, a, b)
}

func change(a, b any) string {
	switch {
	case a == nil:
		return "added"
	case b == nil:
		return "removed"
	}
	return "changed"
}

func orNone(v any) string {
	if v == nil {
		return "none"
	}
	return fmt.Sprint(v)
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }

// byName turns a list of named objects into a map.
func byName(v any) map[string]any {
	out := map[string]any{}
	l, _ := v.([]any)
	for _, e := range l {
		if n, ok := asMap(e)["name"].(string); ok {
			out[n] = e
		}
	}
	return out
}

func keysOf(a, b map[string]any) []string {
	all := maps.Clone(a)
	if all == nil {
		all = map[string]any{}
	}
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}

// CauseText is the change cause of a revision, to show at a glance: kubectl
// --record writes in it the whole command, with the values of the variables.
func (rv Revision) CauseText() string {
	s := FirstLine(rv.Cause)
	if i := strings.Index(s, "set env"); i >= 0 {
		return s[:i] + "set env …"
	}
	return s
}

// ---- config maps and secrets ---------------------------------------------------------

// configTimesTTL is how long a read of a config map or secret is good for: an
// overview is refreshed every few seconds, they change rarely.
const configTimesTTL = 45 * time.Second

// ConfigTimes remembers when config maps and secrets were updated, for one
// open overview. The zero value is ready to use.
type ConfigTimes struct {
	mu   sync.Mutex
	of   *Client // another connection: another cluster
	seen map[string]configTime
}

type configTime struct {
	updated, read time.Time
	err           error
}

func (t *ConfigTimes) get(c *Client, key string, now time.Time) (configTime, bool) {
	if t == nil {
		return configTime{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.seen[key]
	return e, ok && t.of == c && now.Sub(e.read) < configTimesTTL
}

func (t *ConfigTimes) put(c *Client, key string, e configTime) {
	// A failure that may pass (a timeout) is tried again at the next refresh.
	if t == nil || e.err != nil && !apierrors.IsNotFound(e.err) && !apierrors.IsForbidden(e.err) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.of != c || t.seen == nil {
		t.of, t.seen = c, map[string]configTime{}
	}
	t.seen[key] = e
}

// staleConfig finds the config maps and secrets updated after the containers
// that use them started. Only their metadata is read.
func (c *Client) staleConfig(ctx context.Context, ns string, pods []PodReport, seen *ConfigTimes) (stale, unchecked []string) {
	var refs []podRef
	for _, pr := range pods {
		for _, rf := range configRefs(pr.Pod.Spec) {
			if _, n := startedUsing(pr, rf, time.Time{}); n > 0 && !slices.ContainsFunc(refs, func(o podRef) bool { return o.kind == rf.kind && o.name == rf.name }) {
				refs = append(refs, rf)
			}
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	if len(refs) > maxCheckedRefs {
		unchecked = append(unchecked, fmt.Sprintf("%d more config maps and secrets", len(refs)-maxCheckedRefs))
		refs = refs[:maxCheckedRefs]
	}
	updated, errs := make([]time.Time, len(refs)), make([]error, len(refs))
	var wg sync.WaitGroup
	for i, rf := range refs {
		key := rf.kind + "/" + ns + "/" + rf.name
		if e, ok := seen.get(c, key, time.Now()); ok {
			updated[i], errs[i] = e.updated, e.err
			continue
		}
		wg.Go(func() {
			updated[i], errs[i] = c.configUpdated(ctx, ns, rf)
			seen.put(c, key, configTime{updated: updated[i], read: time.Now(), err: errs[i]})
		})
	}
	wg.Wait()
	now := time.Now()
	for i, rf := range refs {
		what := map[string]string{"ConfigMap": "config map ", "Secret": "secret "}[rf.kind] + rf.name
		if errs[i] != nil {
			if !apierrors.IsNotFound(errs[i]) { // the diagnosis tells of a missing one
				unchecked = append(unchecked, what)
			}
			continue
		}
		before, using := 0, 0
		for _, pr := range pods {
			b, u := startedUsing(pr, rf, updated[i])
			before, using = before+min(b, 1), using+min(u, 1)
		}
		if before == 0 {
			continue
		}
		who := "the pods"
		switch {
		case len(pods) == 1:
			who = "the pod"
		case before < using:
			who = fmt.Sprintf("%d of %d pods", before, using)
		}
		stale = append(stale, fmt.Sprintf("%s was updated %s ago, after %s started: the old values may still be in use", what, roundAge(now.Sub(updated[i])), who))
	}
	return stale, unchecked
}

// configRefs are the config maps and secrets of a pod, the optional ones too.
func configRefs(s corev1.PodSpec) []podRef {
	if b, err := json.Marshal(s); err == nil {
		var all corev1.PodSpec
		if json.Unmarshal(bytes.ReplaceAll(b, []byte(`"optional":true`), []byte(`"optional":false`)), &all) == nil {
			s = all
		}
	}
	return slices.DeleteFunc(requiredRefs(s), func(r podRef) bool {
		return r.kind != "ConfigMap" && r.kind != "Secret" || r.name == "kube-root-ca.crt" // in every pod
	})
}

// startedUsing counts the running containers of a pod that use a config map or
// secret, and those of them that started before t.
func startedUsing(pr PodReport, rf podRef, t time.Time) (before, using int) {
	if pr.Pod.DeletionTimestamp != nil {
		return 0, 0
	}
	for _, s := range containerStatuses(&pr.Pod) {
		ct := containerSpec(&pr.Pod, s.Name)
		if s.State.Running == nil || ct == nil {
			continue
		}
		own := corev1.PodSpec{Containers: []corev1.Container{*ct}}
		for _, v := range pr.Pod.Spec.Volumes {
			if slices.ContainsFunc(ct.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == v.Name }) {
				own.Volumes = append(own.Volumes, v)
			}
		}
		if !specUses(own, rf.kind, rf.name) {
			continue
		}
		using++
		if s.State.Running.StartedAt.Time.Before(t) {
			before++
		}
	}
	return before, using
}

// configUpdated is when the data of a config map or secret was last written,
// as far as its managed fields tell; zero: they do not.
func (c *Client) configUpdated(ctx context.Context, ns string, rf podRef) (time.Time, error) {
	if c.Config == nil {
		return time.Time{}, errors.New("no connection")
	}
	mc, err := metadata.NewForConfig(c.Config)
	if err != nil {
		return time.Time{}, err
	}
	gvr := secretsGVR
	if rf.kind == "ConfigMap" {
		gvr = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	}
	m, err := mc.Resource(gvr).Namespace(ns).Get(ctx, rf.name, metav1.GetOptions{})
	if err != nil {
		return time.Time{}, err
	}
	return dataUpdated(m.ManagedFields), nil
}

// dataUpdated is the last write of those who own the data: a change of labels
// alone by somebody else does not count.
func dataUpdated(fs []metav1.ManagedFieldsEntry) time.Time {
	var last time.Time
	for _, f := range fs {
		if f.Time != nil && f.Time.After(last) && hasField(f, "data", "binaryData") {
			last = f.Time.Time
		}
	}
	return last
}
