package ui

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Cilium: agents per node, endpoints, LoadBalancer IP pools and who
// announces each address (L2), network policies.

const ciliumGroup = "cilium.io"

func loadCilium(ctx context.Context, env dashEnv) ([]dashSection, error) {
	nodeR, ok := findKind(env.catalog, ciliumGroup, "CiliumNode")
	if !ok {
		return nil, fmt.Errorf("Cilium CRDs not found")
	}
	cnodes, err := env.c.List(ctx, nodeR, "")
	if err != nil {
		return nil, err
	}
	ipToNode := map[string]string{}
	for _, n := range cnodes {
		for _, a := range mapsAt(n.Object, "spec", "addresses") {
			ipToNode[str(a, "ip")] = n.GetName()
		}
	}

	// Endpoints.
	epPerNode := map[string]int{}
	notReady := dashSection{title: "Endpoints not ready"}
	nEP, enforced, policyInfo := 0, 0, false
	if epR, ok := findKind(env.catalog, ciliumGroup, "CiliumEndpoint"); ok {
		eps, _ := env.c.List(ctx, epR, env.ns)
		nEP = len(eps)
		for _, ep := range eps {
			node := str(ep.Object, "status", "networking", "node")
			if n, ok := ipToNode[node]; ok {
				node = n
			}
			epPerNode[node]++
			if _, ok := mapAt(ep.Object, "status")["policy"].(map[string]any); ok {
				policyInfo = true
			}
			in, _, _ := unstructured.NestedBool(ep.Object, "status", "policy", "ingress", "enforcing")
			out, _, _ := unstructured.NestedBool(ep.Object, "status", "policy", "egress", "enforcing")
			if in || out {
				enforced++
			}
			if st := str(ep.Object, "status", "state"); st != "ready" {
				notReady.lines = append(notReady.lines, dashLine{
					text: fmt.Sprintf("%s %-50s %-15s %s", styleErr.Render("✗"), trunc(nsName(ep), 50), trunc(node, 15), styleWarn.Render(st)),
					act:  openObject(epR, ep.GetNamespace(), ep.GetName()),
				})
			}
		}
	}

	// Agents.
	agents := map[string]corev1.Pod{}
	if pods, err := env.c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: "k8s-app=cilium"}); err == nil {
		for _, p := range pods.Items {
			agents[p.Spec.NodeName] = p
		}
	}
	nodes := dashSection{title: fmt.Sprintf("Nodes · %d · agent, pod CIDRs, endpoints", len(cnodes))}
	sort.Slice(cnodes, func(i, j int) bool { return cnodes[i].GetName() < cnodes[j].GetName() })
	podsR, _ := findKind(env.catalog, "", "Pod")
	agentsOK := 0
	for _, n := range cnodes {
		agent := styleErr.Render("no agent")
		var act func(m *Model) tea.Cmd = openObject(nodeR, "", n.GetName())
		if p, ok := agents[n.GetName()]; ok {
			ready := podReady(p)
			if ready {
				agentsOK++
			}
			agent = okBad(ready, fmt.Sprintf("%-8s", map[bool]string{true: "ready", false: string(p.Status.Phase)}[ready]))
			act = openObject(podsR, p.Namespace, p.Name)
		}
		nodes.lines = append(nodes.lines, dashLine{
			text: fmt.Sprintf("%-25s %s  %-30s %4d endpoints", trunc(n.GetName(), 25), agent,
				trunc(strings.Join(strs(n.Object, "spec", "ipam", "podCIDRs"), ","), 30), epPerNode[n.GetName()]),
			act: act,
		})
	}

	summary := fmt.Sprintf("agents %s   endpoints %s",
		okBad(agentsOK == len(cnodes), fmt.Sprintf("%d/%d ready", agentsOK, len(cnodes))),
		okBad(len(notReady.lines) == 0, fmt.Sprintf("%d/%d ready", nEP-len(notReady.lines), nEP)))
	if policyInfo { // only when the agents publish policy status in endpoints
		summary += fmt.Sprintf("   %d with policy enforced", enforced)
	}
	secs := []dashSection{{title: "Cilium", lines: []dashLine{{text: summary}}}}
	secs = append(secs, notReady, nodes)
	secs = append(secs, ciliumLB(ctx, env)...)
	return append(secs, ciliumPolicies(ctx, env)...), nil
}

func podReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// ciliumLB shows the LoadBalancer IP pools, the LoadBalancer services with
// their address and which node announces it (L2 announcement leases).
func ciliumLB(ctx context.Context, env dashEnv) []dashSection {
	var secs []dashSection
	type pool struct {
		name   string
		blocks []netip.Prefix
		ranges [][2]netip.Addr
	}
	var pools []pool
	if r, ok := findKind(env.catalog, ciliumGroup, "CiliumLoadBalancerIPPool"); ok {
		items, _ := env.c.List(ctx, r, "")
		sec := dashSection{title: "LoadBalancer IP pools"}
		for _, it := range items {
			p := pool{name: it.GetName()}
			var spans []string
			for _, b := range mapsAt(it.Object, "spec", "blocks") {
				if c := str(b, "cidr"); c != "" {
					spans = append(spans, c)
					if pf, err := netip.ParsePrefix(c); err == nil {
						p.blocks = append(p.blocks, pf)
					}
				} else {
					spans = append(spans, str(b, "start")+"–"+str(b, "stop"))
					a, e1 := netip.ParseAddr(str(b, "start"))
					z, e2 := netip.ParseAddr(str(b, "stop"))
					if e1 == nil && e2 == nil {
						p.ranges = append(p.ranges, [2]netip.Addr{a, z})
					}
				}
			}
			pools = append(pools, p)
			total, avail, used := "", "", ""
			conflict := false
			for _, c := range condsAt(it.Object, "status", "conditions") {
				switch c.Type {
				case "cilium.io/IPsTotal":
					total = c.Message
				case "cilium.io/IPsAvailable":
					avail = c.Message
				case "cilium.io/IPsUsed":
					used = c.Message
				case "cilium.io/PoolConflict":
					conflict = c.Status == "True"
				}
			}
			disabled, _, _ := unstructured.NestedBool(it.Object, "spec", "disabled")
			usage := ""
			var t, u float64
			if _, err := fmt.Sscan(total, &t); err == nil && t > 0 {
				if _, err := fmt.Sscan(used, &u); err == nil {
					usage = usageBar(u / t)
				}
			}
			state := styleOK.Render("✓")
			note := ""
			switch {
			case conflict:
				state, note = styleErr.Render("✗"), styleErr.Render("conflict with another pool")
			case disabled:
				state, note = styleWarn.Render("-"), styleWarn.Render("disabled")
			}
			sec.lines = append(sec.lines, dashLine{
				text: fmt.Sprintf("%s %-22s %-34s %s %s used, %s free of %s  %s", state, trunc(it.GetName(), 22), trunc(strings.Join(spans, ","), 34),
					usage, orDash(used), orDash(avail), orDash(total), note),
				act: openObject(r, "", it.GetName()),
			})
		}
		secs = append(secs, sec)
	}

	svcs, err := env.c.Core.CoreV1().Services(env.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return secs
	}
	announcer := map[string]string{}
	if leases, err := env.c.Core.CoordinationV1().Leases("").List(ctx, metav1.ListOptions{}); err == nil {
		for _, l := range leases.Items {
			if key, ok := strings.CutPrefix(l.Name, "cilium-l2announce-"); ok && l.Spec.HolderIdentity != nil {
				announcer[key] = *l.Spec.HolderIdentity
			}
		}
	}
	svcR, _ := findKind(env.catalog, "", "Service")
	lb := dashSection{title: "LoadBalancer services · address, pool, announced by"}
	for _, s := range svcs.Items {
		if s.Spec.Type != corev1.ServiceTypeLoadBalancer {
			continue
		}
		var ips []string
		poolName := ""
		for _, in := range s.Status.LoadBalancer.Ingress {
			v := in.IP
			if v == "" {
				v = in.Hostname
			}
			ips = append(ips, v)
			if a, err := netip.ParseAddr(in.IP); err == nil && poolName == "" {
				for _, p := range pools {
					for _, b := range p.blocks {
						if b.Contains(a) {
							poolName = p.name
						}
					}
					for _, r := range p.ranges {
						if a.Compare(r[0]) >= 0 && a.Compare(r[1]) <= 0 {
							poolName = p.name
						}
					}
				}
			}
		}
		addr := strings.Join(ips, ",")
		mark := styleOK.Render("✓")
		if addr == "" {
			addr, mark = styleWarn.Render("pending"), styleErr.Render("✗")
		}
		lb.lines = append(lb.lines, dashLine{
			text: fmt.Sprintf("%s %-40s %-16s %-20s %s", mark, trunc(s.Namespace+"/"+s.Name, 40), addr, trunc(orDash(poolName), 20),
				orDash(announcer[s.Namespace+"."+s.Name])),
			act: openObject(svcR, s.Namespace, s.Name),
		})
	}
	if len(lb.lines) > 0 {
		secs = append(secs, lb)
	}

	if r, ok := findKind(env.catalog, ciliumGroup, "CiliumL2AnnouncementPolicy"); ok {
		items, _ := env.c.List(ctx, r, "")
		if len(items) > 0 {
			sec := dashSection{title: "L2 announcement policies"}
			for _, it := range items {
				var what []string
				for _, k := range []string{"loadBalancerIPs", "externalIPs"} {
					if b, _, _ := unstructured.NestedBool(it.Object, "spec", k); b {
						what = append(what, k)
					}
				}
				sec.lines = append(sec.lines, dashLine{
					text: fmt.Sprintf("%-30s %-28s %s", trunc(it.GetName(), 30), strings.Join(what, ","),
						styleDim.Render("interfaces "+strings.Join(strs(it.Object, "spec", "interfaces"), " "))),
					act: openObject(r, "", it.GetName()),
				})
			}
			secs = append(secs, sec)
		}
	}
	return secs
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ciliumPolicies lists network policies by namespace and the invalid ones.
func ciliumPolicies(ctx context.Context, env dashEnv) []dashSection {
	invalid := dashSection{title: "Invalid network policies"}
	perNS := map[string]int{}
	total := 0
	var policyR kube.Resource
	for _, kind := range []string{"CiliumNetworkPolicy", "CiliumClusterwideNetworkPolicy"} {
		r, ok := findKind(env.catalog, ciliumGroup, kind)
		if !ok {
			continue
		}
		if kind == "CiliumNetworkPolicy" {
			policyR = r
		}
		ns := env.ns
		if !r.Namespaced {
			ns = ""
		}
		items, err := env.c.List(ctx, r, ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			total++
			key := it.GetNamespace()
			if key == "" {
				key = "(cluster-wide)"
			}
			perNS[key]++
			if bad := badConds(condsAt(it.Object, "status", "conditions")); len(bad) > 0 {
				invalid.lines = append(invalid.lines, dashLine{
					text: fmt.Sprintf("%s %-32s %-45s %s", styleErr.Render("✗"), kind, trunc(nsName(it), 45), styleErr.Render(trunc(strings.Join(bad, " · "), 80))),
					act:  openObject(r, it.GetNamespace(), it.GetName()),
				})
			}
		}
	}
	var parts []string
	for _, k := range sortedKeys(boolKeys(perNS)) {
		parts = append(parts, fmt.Sprintf("%s %d", k, perNS[k]))
	}
	sec := dashSection{title: fmt.Sprintf("Network policies · %d", total), lines: []dashLine{{text: styleDim.Render(trunc(strings.Join(parts, " · "), 200))}}}
	if policyR.Kind != "" {
		sec.lines[0].act = openListOf(policyR)
	}
	return []dashSection{invalid, sec}
}

func boolKeys(m map[string]int) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}
