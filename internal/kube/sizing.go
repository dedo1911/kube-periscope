package kube

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Suggestions for the CPU and memory requests and limits of a workload, from
// what its containers used.

// The rules. They are conservative: a request a little too high wastes some
// room, a memory limit too low kills the container.
const (
	// The CPU request covers the 95th percentile, the memory request the
	// highest value seen, both with some room above.
	cpuRequestHeadroom = 1.2
	memRequestHeadroom = 1.2
	// The memory limit is never below the highest value seen plus this.
	memLimitHeadroom = 1.5
	// After an OOM kill the limit goes up by this, from the one that killed.
	memOOMRaise = 1.5
	// A limit this much above the one that killed was already raised.
	memAlreadyRaised = 1.25
	// A memory limit reserves nothing, so a loose one costs little: it is
	// lowered only when it is more than this many times what is needed.
	memLimitSlack = 2.0

	// No suggestion when the value is this close to the one now: a part of
	// it, or an amount that is not worth a rollout.
	sizeTolerance = 0.15
	cpuTolerance  = 0.010    // cores
	memTolerance  = 16 << 20 // bytes

	minCPURequest = 0.010
	minMemRequest = 32 << 20
	minMemLimit   = 64 << 20

	// Above this part of the time throttled, the usage seen is what the
	// limit allows and not what the container needs.
	throttledShare = 0.05

	// MinSizingHistory is about a day: with less, nothing is lowered, as the
	// busy hours may be missing.
	MinSizingHistory = 22 * time.Hour

	maxLookalikes = 50
)

// ContainerUsage is what a container used over some days, in all the pods of
// a workload. CPU is in cores, memory in bytes; for a value over time, the
// busiest pod at each moment counts.
type ContainerUsage struct {
	Covered time.Duration // how much of the time has data, 0: none or not known

	HasCPU                 bool
	CPUP50, CPUP95, CPUMax float64
	HasMemory              bool
	MemP95, MemMax         float64

	ThrottleKnown bool
	Throttled     float64 // part of the CPU periods that were throttled, 0…1

	OOMKnown bool    // kube-state-metrics tells about the pods
	OOMPods  int     // pods in which it was OOM killed
	OOMLimit float64 // the highest memory limit of those pods, 0: not known
}

// SizingContainer is a container that keeps running, with its resources now.
type SizingContainer struct {
	Name      string
	Sidecar   bool // an init container with restartPolicy Always
	Resources corev1.ResourceRequirements
}

// SizingTarget is a workload to size.
type SizingTarget struct {
	Containers []SizingContainer
	OneShot    int   // init containers that end: not sized
	Replicas   int64 // pods it should have now
	// PodPattern matches the names of its pods, replaced ones included;
	// NotPods, when set, those of other workloads that look the same.
	PodPattern, NotPods string
	// Warnings is what to know before changing the values: autoscalers, and
	// what could not be checked.
	Warnings []string
}

// SizeAdvice is the suggestion for one value of a container.
type SizeAdvice struct {
	Section string // "requests" or "limits"
	Name    corev1.ResourceName
	Now     *resource.Quantity // nil: not set
	New     *resource.Quantity // nil: leave it
	Reason  string
}

// ContainerAdvice holds the suggestions for a container.
type ContainerAdvice struct {
	Container SizingContainer
	Values    []SizeAdvice
}

func (a ContainerAdvice) value(section string, name corev1.ResourceName) *SizeAdvice {
	for i := range a.Values {
		if a.Values[i].Section == section && a.Values[i].Name == name {
			return &a.Values[i]
		}
	}
	return nil
}

// Changes reports whether any value should change.
func (a ContainerAdvice) Changes() bool {
	for _, v := range a.Values {
		if v.New != nil {
			return true
		}
	}
	return false
}

// CanSize reports whether suggestions are made for r.
func (r Resource) CanSize() bool {
	return r.Is("apps", "deployments") || r.Is("apps", "statefulsets") || r.Is("apps", "daemonsets")
}

// ---- reading the workload ---------------------------------------------------------

// SizingOf reads a workload and what else decides about its size.
func (c *Client) SizingOf(ctx context.Context, cat *Catalog, r Resource, ns, name string) (*SizingTarget, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	tmpl, ok := podTemplate(obj)
	if !ok {
		return nil, fmt.Errorf("%s %s has no pod template", r.Kind, name)
	}
	t := &SizingTarget{PodPattern: exactPods(r.Kind, name)}
	for _, ct := range tmpl.Spec.InitContainers {
		if ct.RestartPolicy != nil && *ct.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			t.Containers = append(t.Containers, SizingContainer{Name: ct.Name, Sidecar: true, Resources: ct.Resources})
		} else {
			t.OneShot++
		}
	}
	for _, ct := range tmpl.Spec.Containers {
		t.Containers = append(t.Containers, SizingContainer{Name: ct.Name, Resources: ct.Resources})
	}
	if tmpl.Spec.Resources != nil {
		t.Warnings = append(t.Warnings, "The pod sets resources for all its containers together (spec.resources): they are not looked at here.")
	}
	if r.Is("apps", "daemonsets") {
		t.Replicas, _, _ = unstructured.NestedInt64(obj.Object, "status", "desiredNumberScheduled")
	} else if n, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); ok {
		t.Replicas = n
	} else {
		t.Replicas = 1
	}
	if !r.Is("apps", "statefulsets") { // the pods of those are numbered
		c.lookalikes(ctx, t, r, ns, name)
	}
	if !r.Is("apps", "daemonsets") {
		t.Warnings = append(t.Warnings, c.hpaWarnings(ctx, r, ns, name)...)
	}
	t.Warnings = append(t.Warnings, c.vpaWarnings(ctx, cat, r, ns, name)...)
	return t, nil
}

const (
	// generatedChars are what Kubernetes makes the suffixes of names from:
	// no vowels, so "web-api-x7k2p" is not a pod of the deployment "web".
	generatedChars = "[bcdfghjklmnpqrstvwxz2456789]"
	// maxPodBase is where the name of a pod is cut to add its suffix.
	maxPodBase = 58
)

// exactPods matches the names of the pods of a workload and no more, pods of
// earlier revisions included.
func exactPods(kind, name string) string {
	q := regexp.QuoteMeta(name)
	switch kind {
	case "StatefulSet":
		return "^" + q + "-[0-9]+$"
	case "DaemonSet":
		if len(name)+1 > maxPodBase {
			return "^" + regexp.QuoteMeta(name[:maxPodBase]) + generatedChars + "{5}$"
		}
		return "^" + q + "-" + generatedChars + "{5}$"
	}
	// deployment: name-hash-suffix, where a long name-hash- is cut
	room := maxPodBase - len(name) - 1 // for the hash and its dash
	switch {
	case room <= 0:
		return "^" + regexp.QuoteMeta(name[:min(maxPodBase, len(name))]) + "-?" + generatedChars + "{5}$"
	case room <= 10:
		return fmt.Sprintf("^%s-(%s{1,%d}-%s{5}|%s{%d})$", q, generatedChars, room, generatedChars, generatedChars, room+5)
	}
	return "^" + q + "-" + generatedChars + "{1,10}-" + generatedChars + "{5}$"
}

// lookalikes finds the workloads whose pods have names like those of this
// one: the daemon set "web-db" makes web-db-x7k2p, as the deployment "web"
// could.
func (c *Client) lookalikes(ctx context.Context, t *SizingTarget, r Resource, ns, name string) {
	var names, failed, parts []string
	ds, err := c.Core.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		failed = append(failed, "daemon sets")
	} else if r.Is("apps", "deployments") {
		for _, d := range ds.Items {
			names = append(names, d.Name)
		}
	}
	jobs, err := c.Core.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		failed = append(failed, "jobs")
	} else {
		for _, j := range jobs.Items {
			if r.Is("apps", "daemonsets") && j.Name == name {
				t.Warnings = append(t.Warnings, "A job has the same name: its pods cannot be told apart and count too.")
			}
			if r.Is("apps", "deployments") {
				names = append(names, j.Name)
			}
		}
	}
	if r.Is("apps", "deployments") {
		cjs, err := c.Core.BatchV1().CronJobs(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			failed = append(failed, "cron jobs")
		} else {
			for _, cj := range cjs.Items {
				if cj.Name == name { // its jobs are named after the minute they ran
					parts = append(parts, regexp.QuoteMeta(name)+"-[0-9]{8,}-"+generatedChars+"{5}")
				}
			}
		}
		like := regexp.MustCompile("^" + regexp.QuoteMeta(name) + "-" + generatedChars + "{1,10}$")
		for _, n := range names {
			if !like.MatchString(n) {
				continue
			}
			if len(parts) >= maxLookalikes {
				t.Warnings = append(t.Warnings, "Many jobs or daemon sets have names like its pods: some of them may count too.")
				break
			}
			parts = append(parts, regexp.QuoteMeta(n)+"-"+generatedChars+"{5}")
		}
	}
	if len(parts) > 0 {
		t.NotPods = "^(" + strings.Join(parts, "|") + ")$"
	}
	if len(failed) > 0 {
		t.Warnings = append(t.Warnings, "Could not read the "+strings.Join(failed, ", ")+" of the namespace: pods of theirs with similar names may count too.")
	}
}

func (c *Client) hpaWarnings(ctx context.Context, r Resource, ns, name string) []string {
	l, err := c.Core.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []string{"Could not check whether a HorizontalPodAutoscaler scales it: " + FirstLine(err.Error())}
	}
	var out []string
	for _, h := range l.Items {
		ref := h.Spec.ScaleTargetRef
		if ref.Kind != r.Kind || ref.Name != name || groupOf(ref.APIVersion) != r.Group {
			continue
		}
		var on []string
		for _, m := range h.Spec.Metrics {
			var res corev1.ResourceName
			var target autoscalingv2.MetricTarget
			switch {
			case m.Resource != nil:
				res, target = m.Resource.Name, m.Resource.Target
			case m.ContainerResource != nil:
				res, target = m.ContainerResource.Name, m.ContainerResource.Target
			}
			if target.AverageUtilization != nil {
				on = append(on, fmt.Sprintf("%d%% of the %s request", *target.AverageUtilization, resourceWord(res)))
			}
		}
		if len(on) > 0 {
			out = append(out, fmt.Sprintf("The HorizontalPodAutoscaler %s scales it at %s: with another request it scales at another load. Adjust its target too.", h.Name, strings.Join(on, " and ")))
		} else {
			out = append(out, fmt.Sprintf("The HorizontalPodAutoscaler %s changes the number of pods: the totals are for the pods of now.", h.Name))
		}
	}
	return out
}

func (c *Client) vpaWarnings(ctx context.Context, cat *Catalog, r Resource, ns, name string) []string {
	if cat == nil {
		return nil
	}
	vr, ok := cat.Find("verticalpodautoscalers.autoscaling.k8s.io")
	if !ok {
		return nil // not installed
	}
	l, err := c.List(ctx, vr, ns)
	if err != nil {
		return []string{"Could not check whether a VerticalPodAutoscaler manages it: " + FirstLine(err.Error())}
	}
	var out []string
	for _, v := range l {
		ref, _, _ := unstructured.NestedStringMap(v.Object, "spec", "targetRef")
		if ref["kind"] != r.Kind || ref["name"] != name || groupOf(ref["apiVersion"]) != r.Group {
			continue
		}
		if mode, _, _ := unstructured.NestedString(v.Object, "spec", "updatePolicy", "updateMode"); mode == "Off" {
			out = append(out, fmt.Sprintf("The VerticalPodAutoscaler %s only recommends values for it: compare them with these.", v.GetName()))
		} else {
			out = append(out, fmt.Sprintf("The VerticalPodAutoscaler %s already manages the requests: it replaces the values set here when pods start.", v.GetName()))
		}
	}
	return out
}

func resourceWord(n corev1.ResourceName) string {
	if n == corev1.ResourceCPU {
		return "CPU"
	}
	return string(n)
}

// ---- the rules --------------------------------------------------------------------

// SuggestSizes compares what a container has with what it used. Every value
// that is looked at gets an entry, with the reason also when it stays.
func SuggestSizes(ct SizingContainer, u ContainerUsage) ContainerAdvice {
	a := ContainerAdvice{Container: ct}
	get := func(l corev1.ResourceList, n corev1.ResourceName) *resource.Quantity {
		if q, ok := l[n]; ok {
			return &q
		}
		return nil
	}
	req, lim := ct.Resources.Requests, ct.Resources.Limits
	short := u.Covered < MinSizingHistory

	cpuLim := get(lim, corev1.ResourceCPU)
	a.Values = append(a.Values, cpuRequest(get(req, corev1.ResourceCPU), cpuLim, u, short))
	if cpuLim != nil {
		v := SizeAdvice{Section: "limits", Name: corev1.ResourceCPU, Now: cpuLim}
		switch {
		case !u.ThrottleKnown:
			v.Reason = "throttling is not known"
		case u.Throttled >= throttledShare:
			v.Reason = fmt.Sprintf("this limit throttles it %s of the time: raise or remove it", share(u.Throttled))
		case u.Throttled >= 0.001:
			v.Reason = fmt.Sprintf("this limit throttles it %s of the time", share(u.Throttled))
		default:
			v.Reason = "no throttling"
		}
		a.Values = append(a.Values, v)
	}
	// the limit first: where there is no request, the limit counts as one
	memLim := memLimit(get(lim, corev1.ResourceMemory), u, short)
	memReq := memRequest(get(req, corev1.ResourceMemory), after(memLim), u, short)
	// a request above the limit is refused
	if r, l := after(memReq), after(memLim); r != nil && l != nil && r.Cmp(*l) > 0 {
		memLim.New, memLim.Reason = r, "not below the request"
		if memLim.Now.Cmp(*r) == 0 {
			memLim.New = nil
		}
	}
	a.Values = append(a.Values, memReq, memLim)
	return a
}

func after(v SizeAdvice) *resource.Quantity {
	if v.New != nil {
		return v.New
	}
	return v.Now
}

// effective is the request the scheduler counts: without one, the limit.
func effective(now, limit *resource.Quantity) (float64, bool) {
	switch {
	case now != nil:
		return now.AsApproximateFloat64(), true
	case limit != nil:
		return limit.AsApproximateFloat64(), true
	}
	return 0, false
}

func cpuRequest(now, limit *resource.Quantity, u ContainerUsage, short bool) SizeAdvice {
	v := SizeAdvice{Section: "requests", Name: corev1.ResourceCPU, Now: now}
	if !u.HasCPU {
		v.Reason = "no usage known"
		return v
	}
	target := roundCPU(math.Max(u.CPUP95*cpuRequestHeadroom, minCPURequest))
	why := "p95 " + cpuText(u.CPUP95) + percentMore(cpuRequestHeadroom)
	if limit != nil && target > limit.AsApproximateFloat64() {
		target, why = limit.AsApproximateFloat64(), why+", but not above the limit"
	}
	cur, set := effective(now, limit)
	switch {
	case !set:
		why = "not set, " + why
	case near(cur, target, cpuTolerance):
		v.Reason = "fits: " + why
		return v
	case target < cur && u.Throttled >= throttledShare:
		v.Reason = "not lowered: a limit throttled it, it may need more"
		return v
	case target < cur && short:
		v.Reason = "could be lower, too little data"
		return v
	}
	v.New, v.Reason = resource.NewMilliQuantity(int64(math.Round(target*1000)), resource.DecimalSI), why
	return v
}

func memRequest(now, limit *resource.Quantity, u ContainerUsage, short bool) SizeAdvice {
	v := SizeAdvice{Section: "requests", Name: corev1.ResourceMemory, Now: now}
	if !u.HasMemory {
		v.Reason = "no usage known"
		return v
	}
	target := roundMem(math.Max(u.MemMax*memRequestHeadroom, minMemRequest))
	why := "max " + memText(u.MemMax) + percentMore(memRequestHeadroom)
	cur, set := effective(now, limit)
	switch {
	case !set:
		why = "not set, " + why
	case near(cur, target, memTolerance):
		v.Reason = "fits: " + why
		return v
	case target < cur && u.OOMPods > 0:
		v.Reason = "not lowered: it was OOM killed"
		return v
	case target < cur && short:
		v.Reason = "could be lower, too little data"
		return v
	}
	v.New, v.Reason = memQuantity(target), why
	return v
}

func memLimit(now *resource.Quantity, u ContainerUsage, short bool) SizeAdvice {
	v := SizeAdvice{Section: "limits", Name: corev1.ResourceMemory, Now: now}
	need := roundMem(math.Max(u.MemMax*memLimitHeadroom, minMemLimit))
	why := "max " + memText(u.MemMax) + percentMore(memLimitHeadroom)
	if now == nil {
		// a limit can kill: whether to have one is for the owner to say
		v.Reason = "not set"
		if u.HasMemory {
			v.Reason += ": if you add one, at least " + memQuantity(need).String()
		}
		return v
	}
	cur := now.AsApproximateFloat64()
	raised := false
	if u.OOMPods > 0 {
		killer := u.OOMLimit
		if killer == 0 {
			killer = cur
		}
		if cur < killer*memAlreadyRaised {
			if up := roundMem(killer * memOOMRaise); !u.HasMemory || up > need {
				need = up
			}
			v.New, v.Reason = memQuantity(need), fmt.Sprintf("it was OOM killed at %s", memText(killer))
			return v
		}
		raised = true
	}
	switch {
	case !u.HasMemory:
		v.Reason = "no usage known"
	case near(cur, need, memTolerance):
		v.Reason = "fits: " + why
	case cur < need:
		v.New, v.Reason = memQuantity(need), why
	case cur <= need*memLimitSlack:
		v.Reason = "enough room above the max"
	case raised:
		v.Reason = "already raised after it was OOM killed"
	case !u.OOMKnown:
		v.Reason = "could be lower, but OOM kills are not known"
	case short:
		v.Reason = "could be lower, too little data"
	default:
		v.New, v.Reason = memQuantity(need), why
	}
	return v
}

func near(cur, target, min float64) bool {
	d := math.Abs(target - cur)
	// a little more than nothing: the sums of fractions are not exact
	return d <= min+1e-9 || d <= cur*sizeTolerance+1e-9
}

// roundUp goes up to the next multiple of step.
func roundUp(v, step float64) float64 { return math.Ceil(v/step-1e-9) * step }

func roundCPU(v float64) float64 {
	switch {
	case v <= 0.1:
		return roundUp(v, 0.010)
	case v <= 1:
		return roundUp(v, 0.050)
	}
	return roundUp(v, 0.100)
}

func roundMem(v float64) float64 {
	const mi = 1 << 20
	switch {
	case v <= 256*mi:
		return roundUp(v, 16*mi)
	case v <= 1024*mi:
		return roundUp(v, 64*mi)
	case v <= 8*1024*mi:
		return roundUp(v, 256*mi)
	}
	return roundUp(v, 1024*mi)
}

func memQuantity(v float64) *resource.Quantity {
	return resource.NewQuantity(int64(v), resource.BinarySI)
}

func percentMore(f float64) string { return fmt.Sprintf(" + %.0f%%", (f-1)*100) }

func share(f float64) string {
	if f < 0.01 {
		return fmt.Sprintf("%.1f%%", f*100)
	}
	return fmt.Sprintf("%.0f%%", f*100)
}

func cpuText(v float64) string {
	if v > 0 && v < 0.001 {
		return "under 1m"
	}
	return fmt.Sprintf("%.0fm", v*1000)
}

func memText(v float64) string {
	if v >= 10<<30 {
		return fmt.Sprintf("%.1fGi", v/(1<<30))
	}
	return fmt.Sprintf("%.0fMi", v/(1<<20))
}

// SizingDelta is how much more (or less) one pod would reserve, in cores and
// bytes.
func SizingDelta(as []ContainerAdvice) (cpu, mem float64) {
	one := func(a ContainerAdvice, n corev1.ResourceName) float64 {
		req, lim := a.value("requests", n), a.value("limits", n)
		if req == nil {
			return 0
		}
		var limNow, limNew *resource.Quantity
		if lim != nil {
			limNow, limNew = lim.Now, after(*lim)
		}
		was, _ := effective(req.Now, limNow)
		will, _ := effective(after(*req), limNew)
		return will - was
	}
	for _, a := range as {
		cpu += one(a, corev1.ResourceCPU)
		mem += one(a, corev1.ResourceMemory)
	}
	return cpu, mem
}

// LosesGuaranteed reports whether the pods are in the Guaranteed class (the
// last evicted when a node is short of memory) and would leave it.
func LosesGuaranteed(as []ContainerAdvice) bool {
	guaranteed := func(get func(SizeAdvice) *resource.Quantity) bool {
		for _, a := range as {
			for _, n := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				req, lim := a.value("requests", n), a.value("limits", n)
				if lim == nil || req == nil || get(*lim) == nil {
					return false
				}
				if r := get(*req); r != nil && r.Cmp(*get(*lim)) != 0 {
					return false
				}
			}
		}
		return len(as) > 0
	}
	return guaranteed(func(v SizeAdvice) *resource.Quantity { return v.Now }) && !guaranteed(after)
}

// ---- filling the values in ----------------------------------------------------------

// ApplySizes writes the suggested values in the pod template of obj and
// touches nothing else. It refuses when the values are no longer those the
// suggestions were made for.
func ApplySizes(obj *unstructured.Unstructured, as []ContainerAdvice) error {
	// on a copy: an error leaves obj as it was
	work := obj.DeepCopy()
	for _, a := range as {
		if !a.Changes() {
			continue
		}
		field := "containers"
		if a.Container.Sidecar {
			field = "initContainers"
		}
		path := []string{"spec", "template", "spec", field}
		cs, _, err := unstructured.NestedSlice(work.Object, path...)
		if err != nil {
			return err
		}
		var ct map[string]any
		for _, x := range cs {
			if m, ok := x.(map[string]any); ok && m["name"] == a.Container.Name {
				ct = m
			}
		}
		if ct == nil {
			return fmt.Errorf("the container %s is not there any more", a.Container.Name)
		}
		for _, v := range a.Values {
			if v.New == nil {
				continue
			}
			have, ok, err := unstructured.NestedFieldNoCopy(ct, "resources", v.Section, string(v.Name))
			if err != nil {
				return err
			}
			if !sameQuantity(have, ok, v.Now) {
				return fmt.Errorf("the %s of %s changed meanwhile: refresh the suggestions", v.Section, a.Container.Name)
			}
			if err := unstructured.SetNestedField(ct, v.New.String(), "resources", v.Section, string(v.Name)); err != nil {
				return err
			}
		}
		if err := unstructured.SetNestedSlice(work.Object, cs, path...); err != nil {
			return err
		}
	}
	obj.Object = work.Object
	return nil
}

func sameQuantity(have any, set bool, want *resource.Quantity) bool {
	if !set || want == nil {
		return !set && want == nil
	}
	q, err := resource.ParseQuantity(fmt.Sprint(have))
	return err == nil && q.Cmp(*want) == 0
}
