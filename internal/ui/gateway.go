package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Gateway API (any implementation) plus Envoy Gateway policies.

const gatewayGroup = "gateway.networking.k8s.io"

type cond struct{ Type, Status, Reason, Message string }

// condsAt reads a conditions list at path.
func condsAt(obj map[string]any, path ...string) []cond {
	list, _, _ := unstructured.NestedSlice(obj, path...)
	return condsOf(list)
}

func condsOf(list []any) []cond {
	var out []cond
	for _, c := range list {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		s := func(k string) string { v, _ := m[k].(string); return v }
		out = append(out, cond{s("type"), s("status"), s("reason"), s("message")})
	}
	return out
}

// badConds returns the conditions that are not True, as "Type: message".
func badConds(cs []cond) []string {
	var out []string
	for _, c := range cs {
		if c.Status != "True" {
			why := c.Message
			if why == "" {
				why = c.Reason
			}
			out = append(out, c.Type+": "+why)
		}
	}
	return out
}

func mapsAt(obj map[string]any, path ...string) []map[string]any {
	list, _, _ := unstructured.NestedSlice(obj, path...)
	var out []map[string]any
	for _, it := range list {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func strs(obj map[string]any, path ...string) []string {
	s, _, _ := unstructured.NestedStringSlice(obj, path...)
	return s
}

// refName formats a parent/backend/target reference relative to ns.
func refName(ref map[string]any, ns string) string {
	name := str(ref, "name")
	if rns := str(ref, "namespace"); rns != "" && rns != ns {
		name = rns + "/" + name
	}
	if kind := str(ref, "kind"); kind != "" && kind != "Service" && kind != "Gateway" {
		name = kind + " " + name
	}
	if p, ok, _ := unstructured.NestedFieldNoCopy(ref, "port"); ok {
		name += fmt.Sprintf(":%v", p)
	}
	if sn := str(ref, "sectionName"); sn != "" {
		name += "/" + sn
	}
	return name
}

var routeKinds = []string{"HTTPRoute", "GRPCRoute", "TLSRoute", "TCPRoute", "UDPRoute"}

func loadGateway(ctx context.Context, env dashEnv) ([]dashSection, error) {
	gwR, ok := findKind(env.catalog, gatewayGroup, "Gateway")
	if !ok {
		return nil, fmt.Errorf("Gateway API CRDs not found")
	}
	var secs []dashSection

	if gcR, ok := findKind(env.catalog, gatewayGroup, "GatewayClass"); ok {
		if gcs, err := env.c.List(ctx, gcR, ""); err == nil && len(gcs) > 0 {
			sec := dashSection{title: "Gateway classes"}
			for _, it := range gcs {
				st, _, msg, _ := kube.Condition(it.Object, "Accepted")
				sec.lines = append(sec.lines, dashLine{
					text: fmt.Sprintf("%s %-25s %s", readyMark(st), trunc(it.GetName(), 25), styleDim.Render(trunc(str(it.Object, "spec", "controllerName")+"  "+okMsg(st, msg), 100))),
					act:  openObject(gcR, "", it.GetName()),
				})
			}
			secs = append(secs, sec)
		}
	}

	gws, err := env.c.List(ctx, gwR, env.ns)
	if err != nil {
		return nil, err
	}
	gwSec := dashSection{title: fmt.Sprintf("Gateways · %d", len(gws))}
	for _, it := range gws {
		var addrs []string
		for _, a := range mapsAt(it.Object, "status", "addresses") {
			addrs = append(addrs, str(a, "value"))
		}
		bad := badConds(condsAt(it.Object, "status", "conditions"))
		addr := strings.Join(addrs, ",")
		if addr == "" {
			addr = styleWarn.Render("no address")
		}
		gwSec.lines = append(gwSec.lines, dashLine{
			text: fmt.Sprintf("%s %-40s %-10s %s  %s", okBad(len(bad) == 0, map[bool]string{true: "✓", false: "✗"}[len(bad) == 0]),
				trunc(nsName(it), 40), trunc(str(it.Object, "spec", "gatewayClassName"), 10), addr, styleErr.Render(trunc(strings.Join(bad, " · "), 80))),
			act: openObject(gwR, it.GetNamespace(), it.GetName()),
		})
		status := map[string]map[string]any{}
		for _, l := range mapsAt(it.Object, "status", "listeners") {
			status[str(l, "name")] = l
		}
		for _, l := range mapsAt(it.Object, "spec", "listeners") {
			ls := status[str(l, "name")]
			attached := int64(0)
			var lbad []string
			if ls != nil {
				attached, _, _ = unstructured.NestedInt64(ls, "attachedRoutes")
				lbad = badConds(condsAt(ls, "conditions"))
			}
			host := str(l, "hostname")
			if host == "" {
				host = "*"
			}
			gwSec.lines = append(gwSec.lines, dashLine{
				text: fmt.Sprintf("    %s listener %-14s %-6s %5v  %-30s %3d routes  %s", okBad(len(lbad) == 0, "•"), trunc(str(l, "name"), 14),
					str(l, "protocol"), l["port"], trunc(host, 30), attached, styleErr.Render(trunc(strings.Join(lbad, " · "), 60))),
				act: openObject(gwR, it.GetNamespace(), it.GetName()),
			})
		}
	}
	secs = append(secs, gwSec)

	problems := dashSection{title: "Routes with problems"}
	routes := dashSection{title: "Routes · hostnames → backends"}
	type rline struct {
		key  string
		line dashLine
	}
	var all []rline
	counts := map[string]int{}
	for _, kind := range routeKinds {
		r, ok := findKind(env.catalog, gatewayGroup, kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		counts[kind] = len(items)
		for _, it := range items {
			act := openObject(r, it.GetNamespace(), it.GetName())
			var parents []string
			for _, p := range mapsAt(it.Object, "spec", "parentRefs") {
				parents = append(parents, refName(p, it.GetNamespace()))
			}
			var bad []string
			pstatus := mapsAt(it.Object, "status", "parents")
			for _, ps := range pstatus {
				for _, b := range badConds(condsOf(sliceAt(ps, "conditions"))) {
					if len(pstatus) > 1 {
						b = refName(mapAt(ps, "parentRef"), it.GetNamespace()) + " " + b
					}
					bad = append(bad, b)
				}
			}
			if len(mapsAt(it.Object, "status", "parents")) == 0 {
				bad = append(bad, "not attached to any gateway")
			}
			backends := map[string]bool{}
			for _, rule := range mapsAt(it.Object, "spec", "rules") {
				for _, b := range mapsAt(rule, "backendRefs") {
					backends[refName(b, it.GetNamespace())] = true
				}
			}
			hosts := strs(it.Object, "spec", "hostnames")
			if len(hosts) == 0 {
				hosts = []string{"*"}
			}
			mark := styleOK.Render("✓")
			if len(bad) > 0 {
				mark = styleErr.Render("✗")
				problems.lines = append(problems.lines, dashLine{
					text: fmt.Sprintf("%s %-9s %-32s %s", mark, kind, trunc(nsName(it), 32), styleErr.Render(trunc(strings.Join(bad, " · "), 120))),
					act:  act,
				})
			}
			all = append(all, rline{hosts[0] + "\x00" + nsName(it), dashLine{
				text: fmt.Sprintf("%s %-38s → %-34s %s", mark, trunc(strings.Join(hosts, ","), 38), trunc(strings.Join(sortedKeys(backends), ","), 34),
					styleDim.Render(trunc(kind+" "+nsName(it)+" via "+strings.Join(parents, ","), 70))),
				act: act,
			}})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].key < all[j].key })
	for _, l := range all {
		routes.lines = append(routes.lines, l.line)
	}
	var cs []string
	for _, k := range routeKinds {
		if counts[k] > 0 {
			cs = append(cs, fmt.Sprintf("%d %s", counts[k], kube.Plural(k)))
		}
	}
	routes.title += " · " + strings.Join(cs, ", ")
	secs = append(secs, problems, routes)
	return append(secs, policySections(ctx, env)...), nil
}

func okMsg(status, msg string) string {
	if status == "True" {
		return ""
	}
	return msg
}

func sliceAt(m map[string]any, path ...string) []any {
	s, _, _ := unstructured.NestedSlice(m, path...)
	return s
}

func mapAt(m map[string]any, path ...string) map[string]any {
	s, _, _ := unstructured.NestedMap(m, path...)
	return s
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// policySections lists Envoy Gateway (and Gateway API) policies: what they
// target and whether every ancestor accepted them.
func policySections(ctx context.Context, env dashEnv) []dashSection {
	sec := dashSection{title: "Policies"}
	var rs []kube.Resource
	for _, r := range resourcesOfGroup(env.catalog, "gateway.envoyproxy.io") {
		if strings.HasSuffix(r.Kind, "Policy") {
			rs = append(rs, r)
		}
	}
	if r, ok := findKind(env.catalog, gatewayGroup, "BackendTLSPolicy"); ok {
		rs = append(rs, r)
	}
	for _, r := range rs {
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			var targets []string
			for _, t := range mapsAt(it.Object, "spec", "targetRefs") {
				targets = append(targets, refName(t, it.GetNamespace()))
			}
			if t := mapAt(it.Object, "spec", "targetRef"); t != nil {
				targets = append(targets, refName(t, it.GetNamespace()))
			}
			var bad []string
			ancestors := mapsAt(it.Object, "status", "ancestors")
			for _, a := range ancestors {
				for _, b := range badConds(condsOf(sliceAt(a, "conditions"))) {
					bad = append(bad, refName(mapAt(a, "ancestorRef"), it.GetNamespace())+" "+b)
				}
			}
			if len(ancestors) == 0 {
				bad = append(bad, "not attached")
			}
			sec.lines = append(sec.lines, dashLine{
				text: fmt.Sprintf("%s %-22s %-40s → %-30s %s", okBad(len(bad) == 0, map[bool]string{true: "✓", false: "✗"}[len(bad) == 0]),
					r.Kind, trunc(nsName(it), 40), trunc(strings.Join(targets, ","), 30), styleErr.Render(trunc(strings.Join(bad, " · "), 80))),
				act: openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	if len(sec.lines) == 0 {
		return nil
	}
	return []dashSection{sec}
}
