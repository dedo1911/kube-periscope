package ui

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

const topInterval = 10 * time.Second

type topMsg struct {
	tab   int
	table *kube.Table
	err   error
}

// topTab is "top pods" (optionally on one node) or "top nodes": a list
// table computed from metrics instead of watched, refreshed periodically.
type topTab struct {
	*listTab
	refresher
	nodes   bool   // top nodes instead of pods
	node    string // top pods: only this node
	sampler *metrics.PodSampler
	updated time.Time
}

var (
	podsResource  = kube.Resource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, ShortNames: []string{"po"}, Verbs: []string{"get", "list", "watch", "update", "patch", "delete"}}
	nodesResource = kube.Resource{Version: "v1", Name: "nodes", Kind: "Node", ShortNames: []string{"no"}, Verbs: []string{"get", "list", "watch", "update", "patch", "delete"}}
)

func (m *Model) openTop(nodes bool, node string) tea.Cmd {
	for i, t := range m.tabs {
		if tt, ok := t.(*topTab); ok && tt.nodes == nodes && (nodes || tt.node == node) {
			m.active = i
			m.focus = focusMain
			return nil
		}
	}
	res := podsResource
	if m.catalog != nil {
		if r, ok := m.catalog.Find("pods"); ok {
			res = r
		}
	}
	if nodes {
		res = nodesResource
		if m.catalog != nil {
			if r, ok := m.catalog.Find("nodes"); ok {
				res = r
			}
		}
	}
	l := newListTabNoWatch(m, res)
	tt := &topTab{listTab: l, nodes: nodes, node: node, sampler: metrics.NewPodSampler(), refresher: refresher{kind: "top", def: topInterval}}
	l.sortCol, l.desc = "CPU", true
	m.applySavedSort(sortKey(tt), l)
	l.extra = []button{}
	if !nodes {
		l.extra = append(l.extra, button{label: "node: " + orDefault(node, "all") + " ▾", on: true, act: func(m *Model) tea.Cmd { return tt.pickNode(m) }})
	}
	l.toolbar = func(m *Model) []button { return refreshButtons(m, tt) }
	m.addTab(tt)
	if !m.promChecked {
		// the first fetch waits for Prometheus discovery (onProm starts it)
		return m.discoverProm()
	}
	return tt.fetch(m)
}

func newListTabNoWatch(m *Model, r kube.Resource) *listTab {
	l := &listTab{tabID: m.newID(), res: r, lastRow: -1, ns: m.ns}
	l.filter = newListFilter()
	if !r.Namespaced {
		l.ns = ""
	}
	return l
}

func (t *topTab) title() string {
	if t.nodes {
		return "Top Nodes"
	}
	if t.node != "" {
		return "Top Pods · " + t.node
	}
	return "Top Pods"
}

func (t *topTab) boxTitle(m *Model) string {
	s := t.title()
	if !t.nodes {
		if t.ns == "" {
			s += " · all namespaces"
		} else {
			s += " · " + t.ns
		}
	}
	if t.table != nil {
		s += fmt.Sprintf(" · %d", len(t.rows))
	}
	if src := m.metricsSourceName(); src != "" {
		s += " · " + src
	}
	return s
}

func (m *Model) metricsSourceName() string {
	switch {
	case m.prom != nil:
		return "metrics-server + Prometheus"
	case m.promChecked:
		return "metrics-server + kubelet"
	}
	return ""
}

func (t *topTab) retargetNS(m *Model, ns string) tea.Cmd {
	if t.nodes {
		return nil
	}
	t.ns = ns
	t.table = nil
	return refetch(m, t)
}

func (t *topTab) pickNode(m *Model) tea.Cmd {
	if m.client == nil {
		return nil
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(10 * time.Second)
		defer cancel()
		l, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		names := []string{"‹all nodes›"}
		for _, n := range l.Items {
			names = append(names, n.Name)
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			cur := orDefault(t.node, "‹all nodes›")
			m.overlay = newPicker("Node", names, cur, false, func(m *Model, v string) tea.Cmd {
				if v == "‹all nodes›" {
					v = ""
				}
				t.node = v
				t.extra[0].label = "node: " + orDefault(v, "all") + " ▾"
				t.table = nil
				return refetch(m, t)
			})
			return nil
		}}
	}
}

func (t *topTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "N":
			if !t.nodes {
				return true, t.pickNode(m)
			}
		case "r", "ctrl+r":
			return true, t.fetch(m)
		case "i":
			return true, pickRefresh(m, t)
		case "enter":
			if r := t.selected(); r != nil && t.nodes {
				return true, m.openTop(false, r.Name)
			}
		}
	}
	return t.listTab.key(m, k)
}

func (t *topTab) hints(m *Model) []string {
	h := t.listTab.hints(m)
	if t.nodes {
		return append([]string{keyHint("⏎", "top pods on node"), keyHint("M", "metrics")}, h[1:]...)
	}
	return append([]string{keyHint("N", "node"), keyHint("M", "metrics")}, h...)
}

func (t *topTab) close() {}

func (t *topTab) fetch(m *Model) tea.Cmd {
	if m.client == nil || !t.begin() {
		return nil
	}
	c, prom, ns, node, nodes, id, sampler := m.client, m.prom, t.ns, t.node, t.nodes, t.tabID, t.sampler
	return func() tea.Msg {
		ctx, cancel := contextTimeout(30 * time.Second)
		defer cancel()
		var tb *kube.Table
		var err error
		if nodes {
			tb, err = topNodes(ctx, c, prom, sampler)
		} else {
			tb, err = topPods(ctx, c, prom, sampler, ns, node)
		}
		return topMsg{tab: id, table: tb, err: err}
	}
}

func (t *topTab) applyTop(m *Model, msg topMsg) tea.Cmd {
	stale, cmd := end(m, t)
	if stale {
		return cmd
	}
	t.updated = time.Now()
	t.apply(kube.Update{Table: msg.table, Err: msg.err})
	return cmd
}

// ---- data -----------------------------------------------------------------------

// lasting are the containers that run as long as the pod does: its own and the
// sidecars, which are init containers that are always restarted.
func lasting(s *corev1.PodSpec) []corev1.Container {
	var out []corev1.Container
	for _, c := range s.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			out = append(out, c)
		}
	}
	return append(out, s.Containers...)
}

func resourceSum(cs []corev1.Container, req bool, name corev1.ResourceName) float64 {
	var v float64
	for _, c := range cs {
		l := c.Resources.Limits
		if req {
			l = c.Resources.Requests
		}
		if q, ok := l[name]; ok {
			if name == corev1.ResourceCPU {
				v += float64(q.MilliValue()) / 1000
			} else {
				v += float64(q.Value())
			}
		}
	}
	return v
}

// limitedAll reports whether every container sets a limit (otherwise a
// percentage of the limit means nothing).
func limitedAll(cs []corev1.Container, name corev1.ResourceName) bool {
	for _, c := range cs {
		if _, ok := c.Resources.Limits[name]; !ok {
			return false
		}
	}
	return len(cs) > 0
}

// bar renders "42% ████▏   " (the number first so it sorts numerically).
func bar(frac float64, w int) string {
	if math.IsNaN(frac) || frac < 0 {
		return "-"
	}
	pct := fmt.Sprintf("%3.0f%% ", frac*100)
	cells := min(frac, 1) * float64(w)
	full := int(cells)
	var b strings.Builder
	b.WriteString(strings.Repeat("█", full))
	if rest := cells - float64(full); full < w && rest > 0.125 {
		b.WriteRune([]rune("▏▎▍▌▋▊▉")[min(int(rest*8)-1, 6)])
		full++
	}
	b.WriteString(strings.Repeat("·", max(w-full, 0)))
	return pct + b.String()
}

func pct(v, of float64) string {
	if of <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", v/of*100)
}

func rateOrDash(v float64, ok bool) string {
	if !ok {
		return "-"
	}
	return metrics.Bytes(v) + "/s"
}

// promInstant runs several "sum by" instant queries concurrently; failures
// leave the map empty.
func promInstant(ctx context.Context, p *metrics.Prometheus, qs map[string]string, key func(map[string]string) string) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	if p == nil {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for name, q := range qs {
		wg.Add(1)
		go func(name, q string) {
			defer wg.Done()
			v, err := p.InstantBy(ctx, q, key)
			if err == nil {
				mu.Lock()
				out[name] = v
				mu.Unlock()
			}
		}(name, q)
	}
	wg.Wait()
	return out
}

func topPods(ctx context.Context, c *kube.Client, prom *metrics.Prometheus, sampler *metrics.PodSampler, ns, node string) (*kube.Table, error) {
	opts := metav1.ListOptions{}
	if node != "" {
		opts.FieldSelector = fields.OneTermEqualSelector("spec.nodeName", node).String()
	}
	pods, err := c.Core.CoreV1().Pods(ns).List(ctx, opts)
	if err != nil {
		return nil, err
	}
	usage := map[string][2]float64{} // cpu, mem from metrics-server
	if pm, err := c.Metrics.MetricsV1beta1().PodMetricses(ns).List(ctx, metav1.ListOptions{}); err == nil {
		for _, p := range pm.Items {
			var cpu, mem float64
			for _, ct := range p.Containers {
				cpu += float64(ct.Usage.Cpu().MilliValue()) / 1000
				mem += float64(ct.Usage.Memory().Value())
			}
			usage[p.Namespace+"/"+p.Name] = [2]float64{cpu, mem}
		}
	}
	var netIn, netOut, diskR, diskW map[string]float64
	havePromIO := false
	if prom != nil {
		nsSel := ""
		if ns != "" {
			nsSel = fmt.Sprintf(`namespace=%q,`, ns)
		}
		q := func(metric, extra string) string {
			return fmt.Sprintf(`sum by (namespace, pod) (rate(%s{%spod!=""%s}[2m]))`, metric, nsSel, extra)
		}
		res := promInstant(ctx, prom, map[string]string{
			"in": q("container_network_receive_bytes_total", ""), "out": q("container_network_transmit_bytes_total", ""),
			"r": q("container_fs_reads_bytes_total", `,container!=""`), "w": q("container_fs_writes_bytes_total", `,container!=""`),
		}, func(l map[string]string) string { return l["namespace"] + "/" + l["pod"] })
		netIn, netOut, diskR, diskW = res["in"], res["out"], res["r"], res["w"]
		havePromIO = netIn != nil
	}
	if !havePromIO {
		// network from the kubelet of each node that runs listed pods
		nodes := map[string]bool{}
		for _, p := range pods.Items {
			if p.Spec.NodeName != "" {
				nodes[p.Spec.NodeName] = true
			}
		}
		var sums []*metrics.Summary
		for n := range nodes {
			if s, err := metrics.FetchSummary(ctx, c, n); err == nil {
				sums = append(sums, s)
			}
		}
		if len(sums) > 0 {
			netIn, netOut = map[string]float64{}, map[string]float64{}
			for k, u := range sampler.Pods(sums) {
				netIn[k], netOut[k] = u.RxRate, u.TxRate
			}
		}
	}

	tb := &kube.Table{Columns: []kube.Column{
		{Name: "Name"}, {Name: "Node"}, {Name: "CPU", Type: "number"}, {Name: "CPU/Lim", Type: "number"},
		{Name: "Memory", Type: "number"}, {Name: "Mem/Lim", Type: "number"},
		{Name: "Net In", Type: "number"}, {Name: "Net Out", Type: "number"},
	}}
	if diskR != nil {
		tb.Columns = append(tb.Columns, kube.Column{Name: "Disk Read", Type: "number"}, kube.Column{Name: "Disk Write", Type: "number"})
	}
	tb.Columns = append(tb.Columns, kube.Column{Name: "Restarts", Type: "integer"}, kube.Column{Name: "Status"}, kube.Column{Name: "Age"})
	for _, p := range pods.Items {
		key := p.Namespace + "/" + p.Name
		u, hasU := usage[key]
		cpu, mem := "-", "-"
		cpuL, memL := "-", "-"
		if hasU {
			cpu, mem = metrics.CPU.Format(u[0]), metrics.Bytes(u[1])
			if limitedAll(lasting(&p.Spec), corev1.ResourceCPU) {
				cpuL = bar(u[0]/resourceSum(lasting(&p.Spec), false, corev1.ResourceCPU), 8)
			}
			if limitedAll(lasting(&p.Spec), corev1.ResourceMemory) {
				memL = bar(u[1]/resourceSum(lasting(&p.Spec), false, corev1.ResourceMemory), 8)
			}
		}
		in, okIn := netIn[key]
		out, okOut := netOut[key]
		cells := []string{p.Name, p.Spec.NodeName, cpu, cpuL, mem, memL, rateOrDash(in, okIn), rateOrDash(out, okOut)}
		if diskR != nil {
			r, okR := diskR[key]
			w, okW := diskW[key]
			cells = append(cells, rateOrDash(r, okR), rateOrDash(w, okW))
		}
		restarts := 0
		for _, cs := range p.Status.ContainerStatuses {
			restarts += int(cs.RestartCount)
		}
		cells = append(cells, fmt.Sprint(restarts), podStatus(&p), "")
		tb.Rows = append(tb.Rows, kube.Row{Name: p.Name, Namespace: p.Namespace, Created: p.CreationTimestamp.Time, Labels: p.Labels, Cells: cells})
	}
	return tb, nil
}

// podStatus is a short version of kubectl's STATUS column.
func podStatus(p *corev1.Pod) string {
	if p.DeletionTimestamp != nil {
		return "Terminating"
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.State.Waiting.Reason
		}
		if cs.State.Terminated != nil && cs.State.Terminated.Reason != "" && p.Status.Phase != corev1.PodSucceeded {
			return cs.State.Terminated.Reason
		}
	}
	if p.Status.Phase == corev1.PodSucceeded {
		return "Completed"
	}
	return string(p.Status.Phase)
}

func topNodes(ctx context.Context, c *kube.Client, prom *metrics.Prometheus, sampler *metrics.PodSampler) (*kube.Table, error) {
	nodes, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: "status.phase!=Succeeded,status.phase!=Failed",
	})
	if err != nil {
		return nil, err
	}
	type agg struct{ pods, cpuReq, memReq float64 }
	per := map[string]*agg{}
	for _, p := range pods.Items {
		a := per[p.Spec.NodeName]
		if a == nil {
			a = &agg{}
			per[p.Spec.NodeName] = a
		}
		a.pods++
		a.cpuReq += resourceSum(lasting(&p.Spec), true, corev1.ResourceCPU)
		a.memReq += resourceSum(lasting(&p.Spec), true, corev1.ResourceMemory)
	}
	usage := map[string][2]float64{}
	if nm, err := c.Metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{}); err == nil {
		for _, n := range nm.Items {
			usage[n.Name] = [2]float64{float64(n.Usage.Cpu().MilliValue()) / 1000, float64(n.Usage.Memory().Value())}
		}
	}
	var netIn, netOut, diskR, diskW map[string]float64
	if prom != nil {
		join := ` * on(instance) group_left(nodename) node_uname_info`
		netDev := `device!~"lo|veth.*|lxc.*|cilium.*|cali.*|flannel.*|cni.*|docker.*|br-.*|vxlan.*|genev.*|tunl.*|kube-ipvs.*|virbr.*"`
		disk := `device!~"dm-.*|loop.*|sr.*|ram.*|nbd.*|drbd.*|zram.*"`
		q := func(metric, sel string) string {
			return fmt.Sprintf(`sum by (nodename) (rate(%s{%s}[2m])%s)`, metric, sel, join)
		}
		res := promInstant(ctx, prom, map[string]string{
			"in": q("node_network_receive_bytes_total", netDev), "out": q("node_network_transmit_bytes_total", netDev),
			"r": q("node_disk_read_bytes_total", disk), "w": q("node_disk_written_bytes_total", disk),
		}, func(l map[string]string) string { return l["nodename"] })
		netIn, netOut, diskR, diskW = res["in"], res["out"], res["r"], res["w"]
	}
	if netIn == nil {
		var sums []*metrics.Summary
		for _, n := range nodes.Items {
			if s, err := metrics.FetchSummary(ctx, c, n.Name); err == nil {
				sums = append(sums, s)
			}
		}
		if len(sums) > 0 {
			netIn, netOut = map[string]float64{}, map[string]float64{}
			for k, u := range sampler.Nodes(sums) {
				netIn[k], netOut[k] = u.RxRate, u.TxRate
			}
		}
	}
	tb := &kube.Table{Columns: []kube.Column{
		{Name: "Name"}, {Name: "Status"}, {Name: "CPU", Type: "number"}, {Name: "CPU%", Type: "number"}, {Name: "CPU Req%", Type: "number"},
		{Name: "Memory", Type: "number"}, {Name: "Mem%", Type: "number"}, {Name: "Mem Req%", Type: "number"},
		{Name: "Pods", Type: "number"}, {Name: "Net In", Type: "number"}, {Name: "Net Out", Type: "number"},
	}}
	if diskR != nil {
		tb.Columns = append(tb.Columns, kube.Column{Name: "Disk Read", Type: "number"}, kube.Column{Name: "Disk Write", Type: "number"})
	}
	tb.Columns = append(tb.Columns, kube.Column{Name: "Age"})
	for _, n := range nodes.Items {
		allocCPU := float64(n.Status.Allocatable.Cpu().MilliValue()) / 1000
		allocMem := float64(n.Status.Allocatable.Memory().Value())
		allocPods := float64(n.Status.Allocatable.Pods().Value())
		a := per[n.Name]
		if a == nil {
			a = &agg{}
		}
		u, ok := usage[n.Name]
		cpu, mem, cpuP, memP := "-", "-", "-", "-"
		if ok {
			cpu, mem = metrics.CPU.Format(u[0]), metrics.Bytes(u[1])
			if allocCPU > 0 {
				cpuP = bar(u[0]/allocCPU, 10)
			}
			if allocMem > 0 {
				memP = bar(u[1]/allocMem, 10)
			}
		}
		status := "NotReady"
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				status = "Ready"
			}
		}
		if n.Spec.Unschedulable {
			status += ",SchedulingDisabled"
		}
		in, okIn := netIn[n.Name]
		out, okOut := netOut[n.Name]
		cells := []string{n.Name, status, cpu, cpuP, pct(a.cpuReq, allocCPU), mem, memP, pct(a.memReq, allocMem),
			fmt.Sprintf("%.0f/%.0f", a.pods, allocPods), rateOrDash(in, okIn), rateOrDash(out, okOut)}
		if diskR != nil {
			r, okR := diskR[n.Name]
			w, okW := diskW[n.Name]
			cells = append(cells, rateOrDash(r, okR), rateOrDash(w, okW))
		}
		cells = append(cells, "")
		tb.Rows = append(tb.Rows, kube.Row{Name: n.Name, Created: n.CreationTimestamp.Time, Labels: n.Labels, Cells: cells})
	}
	sort.Slice(tb.Rows, func(i, j int) bool { return tb.Rows[i].Name < tb.Rows[j].Name })
	return tb, nil
}
