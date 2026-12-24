package ui

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

func (m *Model) openOverview() tea.Cmd {
	return m.openDash("overview", "Overview", loadOverview, nil, nil)
}

func find(c *kube.Catalog, id string) kube.Resource {
	if c != nil {
		if r, ok := c.Find(id); ok {
			return r
		}
	}
	return kube.Resource{}
}

// loadOverview builds the cluster dashboard: capacity, nodes, problems.
func loadOverview(ctx context.Context, env dashEnv) ([]dashSection, error) {
	c := env.c
	nodes, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := c.Core.CoreV1().Pods(env.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	nodeUse := map[string][2]float64{}
	if nm, err := c.Metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, n := range nm.Items {
			nodeUse[n.Name] = [2]float64{float64(n.Usage.Cpu().MilliValue()) / 1000, float64(n.Usage.Memory().Value())}
		}
	}
	// used is the use of a node, not a number when there are no metrics of it.
	used := func(node string) [2]float64 {
		if u, ok := nodeUse[node]; ok {
			return u
		}
		return [2]float64{math.NaN(), math.NaN()}
	}
	// What the nodes have to give is asked by the pods of every namespace;
	// without the permission to list them all, it is left out.
	var asked map[string]*podAsks
	if env.ns == "" {
		asked = asksByNode(pods.Items)
	} else if all, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "status.phase!=Succeeded,status.phase!=Failed"}); err == nil {
		asked = asksByNode(all.Items)
	}
	podsR, nodesR := find(env.catalog, "pods"), find(env.catalog, "nodes")
	scope := "cluster"
	if env.ns != "" {
		scope = "namespace " + env.ns
	}

	// capacity
	var allocCPU, allocMem, allocPods, useCPU, useMem, reqCPU, reqMem, limCPU, limMem float64
	ready := 0
	for _, n := range nodes.Items {
		allocCPU += float64(n.Status.Allocatable.Cpu().MilliValue()) / 1000
		allocMem += float64(n.Status.Allocatable.Memory().Value())
		allocPods += float64(n.Status.Allocatable.Pods().Value())
		u := nodeUse[n.Name]
		useCPU += u[0]
		useMem += u[1]
		if nodeReady(&n) {
			ready++
		}
	}
	phases := map[string]int{}
	var problems []dashLine
	running := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		phases[string(p.Status.Phase)]++
		if p.Status.Phase == corev1.PodRunning || p.Status.Phase == corev1.PodPending {
			running++
			reqCPU += resourceSum(p.Spec.Containers, true, corev1.ResourceCPU)
			reqMem += resourceSum(p.Spec.Containers, true, corev1.ResourceMemory)
			limCPU += resourceSum(p.Spec.Containers, false, corev1.ResourceCPU)
			limMem += resourceSum(p.Spec.Containers, false, corev1.ResourceMemory)
		}
		st := podStatus(p)
		bad := false
		switch {
		case strings.Contains(st, "BackOff"), strings.Contains(st, "Err"), st == "Failed", st == "Error",
			st == "OOMKilled", st == "Evicted", st == "CreateContainerConfigError", st == "InvalidImageName":
			bad = true
		case p.Status.Phase == corev1.PodPending && time.Since(p.CreationTimestamp.Time) > 5*time.Minute:
			bad = true
		}
		if bad {
			ns, name := p.Namespace, p.Name
			problems = append(problems, dashLine{
				text: fmt.Sprintf("%s %-40s %s", styleErr.Render(fmt.Sprintf("%-26s", trunc(st, 26))), trunc(ns+"/"+name, 40), styleDim.Render(age(p.CreationTimestamp.Time))),
				act:  openObject(podsR, ns, name),
			})
		}
	}
	capSec := dashSection{title: "Capacity (" + scope + ")"}
	usedCPU := bar(useCPU/allocCPU, 24) + fmt.Sprintf("  %s of %s", metrics.CPU.Format(useCPU), metrics.CPU.Format(allocCPU))
	usedMem := bar(useMem/allocMem, 24) + fmt.Sprintf("  %s of %s", metrics.Bytes(useMem), metrics.Bytes(allocMem))
	if len(nodeUse) == 0 {
		useCPU, useMem = math.NaN(), math.NaN()
		usedCPU = styleDim.Render("not known: metrics-server does not answer")
		usedMem = usedCPU
	}
	if env.ns == "" {
		capSec.lines = append(capSec.lines,
			dashLine{text: kv("CPU used", usedCPU)},
			dashLine{text: kv("CPU requested", bar(reqCPU/allocCPU, 24)+"  "+metrics.CPU.Format(reqCPU)+"  limits "+shareOf(limCPU, allocCPU, metrics.CPU.Format))},
			dashLine{text: kv("Memory used", usedMem)},
			dashLine{text: kv("Memory requested", bar(reqMem/allocMem, 24)+"  "+metrics.Bytes(reqMem)+"  limits "+shareOf(limMem, allocMem, metrics.Bytes))},
			dashLine{text: kv("Pods", bar(float64(running)/allocPods, 24)+fmt.Sprintf("  %d of %.0f", running, allocPods))},
		)
	} else {
		capSec.lines = append(capSec.lines,
			dashLine{text: kv("CPU requested", shareOf(reqCPU, allocCPU, metrics.CPU.Format)+"  limits "+shareOf(limCPU, allocCPU, metrics.CPU.Format))},
			dashLine{text: kv("Memory requested", shareOf(reqMem, allocMem, metrics.Bytes)+"  limits "+shareOf(limMem, allocMem, metrics.Bytes))},
		)
	}
	var phaseParts []string
	for _, ph := range []string{"Running", "Pending", "Succeeded", "Failed", "Unknown"} {
		if n := phases[ph]; n > 0 {
			phaseParts = append(phaseParts, fmt.Sprintf("%d %s", n, strings.ToLower(ph)))
		}
	}
	capSec.lines = append(capSec.lines, dashLine{text: kv("Pod phases", strings.Join(phaseParts, " · ")), act: openListOf(podsR)})

	nodeSec := dashSection{title: fmt.Sprintf("Nodes · %d/%d ready", ready, len(nodes.Items))}
	sort.Slice(nodes.Items, func(i, j int) bool { return nodes.Items[i].Name < nodes.Items[j].Name })
	var total podAsks
	for _, a := range asked {
		total.add(*a)
	}
	if len(nodes.Items) > 1 {
		nodeSec.lines = append(nodeSec.lines, dashLine{text: fmt.Sprintf("%-26s", "all nodes") +
			nodeLoad([2]float64{useCPU, useMem}, allocCPU, allocMem, &total, asked != nil)})
	}
	for _, n := range nodes.Items {
		u := used(n.Name)
		aCPU := float64(n.Status.Allocatable.Cpu().MilliValue()) / 1000
		aMem := float64(n.Status.Allocatable.Memory().Value())
		status := okBad(nodeReady(&n), fmt.Sprintf("%-9s", map[bool]string{true: "Ready", false: "NotReady"}[nodeReady(&n)]))
		if n.Spec.Unschedulable {
			status += styleWarn.Render(" cordoned")
		}
		name := n.Name
		nodeSec.lines = append(nodeSec.lines, dashLine{
			text: fmt.Sprintf("%-16s %s", trunc(name, 16), status) + nodeLoad(u, aCPU, aMem, asked[name], asked != nil),
			act:  func(m *Model) tea.Cmd { return m.openMetrics(nodesR, kube.Row{Name: name}) },
		})
	}

	probSec := dashSection{title: fmt.Sprintf("Pods with problems · %d", len(problems))}
	sort.Slice(problems, func(i, j int) bool { return problems[i].text < problems[j].text })
	probSec.lines = limitLines(problems, 15)

	wlSec := dashSection{title: "Workloads not fully available"}
	deps, _ := c.Core.AppsV1().Deployments(env.ns).List(ctx, metav1.ListOptions{})
	if deps != nil {
		r := find(env.catalog, "deployments.apps")
		for _, d := range deps.Items {
			want := int32(1)
			if d.Spec.Replicas != nil {
				want = *d.Spec.Replicas
			}
			if want > 0 && d.Status.AvailableReplicas < want {
				wlSec.lines = append(wlSec.lines, workloadLine(r, d.Namespace, d.Name, "deployment", d.Status.AvailableReplicas, want))
			}
		}
	}
	sts, _ := c.Core.AppsV1().StatefulSets(env.ns).List(ctx, metav1.ListOptions{})
	if sts != nil {
		r := find(env.catalog, "statefulsets.apps")
		for _, s := range sts.Items {
			want := int32(1)
			if s.Spec.Replicas != nil {
				want = *s.Spec.Replicas
			}
			if want > 0 && s.Status.ReadyReplicas < want {
				wlSec.lines = append(wlSec.lines, workloadLine(r, s.Namespace, s.Name, "statefulset", s.Status.ReadyReplicas, want))
			}
		}
	}
	dss, _ := c.Core.AppsV1().DaemonSets(env.ns).List(ctx, metav1.ListOptions{})
	if dss != nil {
		r := find(env.catalog, "daemonsets.apps")
		for _, d := range dss.Items {
			if d.Status.NumberAvailable < d.Status.DesiredNumberScheduled {
				wlSec.lines = append(wlSec.lines, workloadLine(r, d.Namespace, d.Name, "daemonset", d.Status.NumberAvailable, d.Status.DesiredNumberScheduled))
			}
		}
	}
	wlSec.lines = limitLines(wlSec.lines, 15)

	evSec := dashSection{title: "Warning events (last hour)"}
	evs, _ := c.Core.CoreV1().Events(env.ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
	if evs != nil {
		evR := find(env.catalog, "events")
		sort.Slice(evs.Items, func(i, j int) bool { return eventTime(&evs.Items[i]).After(eventTime(&evs.Items[j])) })
		for _, e := range evs.Items {
			if time.Since(eventTime(&e)) > time.Hour {
				break
			}
			obj := strings.ToLower(e.InvolvedObject.Kind) + "/" + e.InvolvedObject.Name
			evSec.lines = append(evSec.lines, dashLine{
				text: fmt.Sprintf("%-6s %s %-40s %s", styleDim.Render(age(eventTime(&e))), styleWarn.Render(fmt.Sprintf("%-22s", trunc(e.Reason, 22))),
					trunc(e.Namespace+"/"+obj, 40), trunc(e.Message, 70)),
				act: openListOf(evR),
			})
		}
		evSec.lines = limitLines(evSec.lines, 12)
	}

	secs := []dashSection{capSec, nodeSec, probSec, wlSec, evSec}
	if am, ok := discoverAlertmanager(ctx, c); ok {
		if alerts, err := fetchAlerts(ctx, c, am); err == nil {
			firing := 0
			for _, a := range alerts {
				if a.Status.State == "active" && a.Labels["alertname"] != "Watchdog" && a.Labels["alertname"] != "InfoInhibitor" {
					firing++
				}
			}
			secs = append(secs, dashSection{title: "Alerts", lines: []dashLine{{
				text: kv("Firing", okBad(firing == 0, fmt.Sprint(firing))+styleDim.Render("  (Alertmanager "+am.String()+")")),
				act:  func(m *Model) tea.Cmd { return m.openView("ext-alerts") },
			}}})
		}
	}
	return secs, nil
}

// podAsks is what some pods ask for: their requests and limits.
type podAsks struct{ reqCPU, reqMem, limCPU, limMem float64 }

func (a *podAsks) add(b podAsks) {
	a.reqCPU += b.reqCPU
	a.reqMem += b.reqMem
	a.limCPU += b.limCPU
	a.limMem += b.limMem
}

// asksByNode sums the requests and limits of the pods on each node.
func asksByNode(pods []corev1.Pod) map[string]*podAsks {
	out := map[string]*podAsks{}
	for i := range pods {
		p := &pods[i]
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if out[p.Spec.NodeName] == nil {
			out[p.Spec.NodeName] = &podAsks{}
		}
		out[p.Spec.NodeName].add(podAsks{
			reqCPU: resourceSum(p.Spec.Containers, true, corev1.ResourceCPU),
			reqMem: resourceSum(p.Spec.Containers, true, corev1.ResourceMemory),
			limCPU: resourceSum(p.Spec.Containers, false, corev1.ResourceCPU),
			limMem: resourceSum(p.Spec.Containers, false, corev1.ResourceMemory),
		})
	}
	return out
}

// nodeLoad is the CPU and memory of a node: in use, requested and limits, in
// percent of what it can give to pods.
func nodeLoad(use [2]float64, cpu, mem float64, a *podAsks, known bool) string {
	if a == nil {
		a = &podAsks{} // no pods
	}
	part := func(name string, use, req, lim, of float64) string {
		used := bar(use/of, 8)
		if math.IsNaN(use) {
			used = fmt.Sprintf("%-13s", "-") // as wide as the bar
		}
		s := "  " + name + " " + used
		if known {
			s += fmt.Sprintf(" %s %4s %s %4s", styleDim.Render("req"), pct(req, of), styleDim.Render("lim"), pct(lim, of))
		}
		return s
	}
	return part("cpu", use[0], a.reqCPU, a.limCPU, cpu) + part("mem", use[1], a.reqMem, a.limMem, mem)
}

// shareOf is an amount and its percentage: "24.00 (150%)".
func shareOf(v, of float64, f func(float64) string) string {
	if v == 0 || of <= 0 {
		return orNone(v, f)
	}
	return f(v) + " (" + pct(v, of) + ")"
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func eventTime(e *corev1.Event) time.Time {
	switch {
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func workloadLine(r kube.Resource, ns, name, kind string, have, want int32) dashLine {
	return dashLine{
		text: fmt.Sprintf("%s %-12s %s", styleWarn.Render(fmt.Sprintf("%3d/%-3d", have, want)), kind, trunc(ns+"/"+name, 60)),
		act:  openObject(r, ns, name),
	}
}

func limitLines(ls []dashLine, n int) []dashLine {
	if len(ls) <= n {
		return ls
	}
	return append(ls[:n:n], dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more", len(ls)-n))})
}

func orNone(v float64, f func(float64) string) string {
	if v == 0 {
		return "none"
	}
	return f(v)
}
