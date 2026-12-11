package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// external-dns: the records requested through DNSEndpoint objects, names
// requested twice, and the external-dns controllers. The objects do not say
// whether the provider accepted a record: this shows what is asked for.

const externalDNSGroup = "externaldns.k8s.io"

func loadExternalDNS(ctx context.Context, env dashEnv) ([]dashSection, error) {
	r, ok := findKind(env.catalog, externalDNSGroup, "DNSEndpoint")
	if !ok {
		return nil, fmt.Errorf("external-dns DNSEndpoint CRD not found")
	}
	items, err := env.c.List(ctx, r, env.ns)
	if err != nil {
		return nil, err
	}
	type rec struct {
		name, typ, targets, ttl, owner string
		proxied                        string
		act                            func(m *Model) tea.Cmd
	}
	var recs []rec
	owners := map[string][]string{}
	for _, it := range items {
		for _, e := range mapsAt(it.Object, "spec", "endpoints") {
			x := rec{name: str(e, "dnsName"), typ: str(e, "recordType"), targets: strings.Join(strs(e, "targets"), ","),
				owner: nsName(it), act: openObject(r, it.GetNamespace(), it.GetName())}
			if ttl := i64(e, "recordTTL"); ttl > 0 {
				x.ttl = fmt.Sprint(ttl)
			}
			for _, ps := range mapsAt(e, "providerSpecific") {
				if strings.HasSuffix(str(ps, "name"), "cloudflare-proxied") {
					x.proxied = str(ps, "value")
				}
			}
			recs = append(recs, x)
			key := x.name + " " + x.typ
			owners[key] = append(owners[key], nsName(it))
		}
	}
	sort.Slice(recs, func(i, j int) bool {
		a, b := reverseLabels(recs[i].name), reverseLabels(recs[j].name)
		if a != b {
			return a < b
		}
		return recs[i].typ < recs[j].typ
	})

	dups := dashSection{title: "Names requested by more than one object"}
	seen := map[string]bool{}
	for _, x := range recs {
		key := x.name + " " + x.typ
		if len(owners[key]) > 1 && !seen[key] {
			seen[key] = true
			dups.lines = append(dups.lines, dashLine{text: fmt.Sprintf("%s %-45s %-5s %s", styleWarn.Render("!"), trunc(x.name, 45), x.typ,
				styleWarn.Render(strings.Join(owners[key], ", "))), act: x.act})
		}
	}

	zones := map[string]int{}
	list := dashSection{title: fmt.Sprintf("Records · %d · name, type, targets, TTL, Cloudflare proxy, object", len(recs))}
	for _, x := range recs {
		zones[zoneOf(x.name)]++
		proxy := ""
		switch x.proxied {
		case "true":
			proxy = styleWarn.Render("proxied")
		case "false":
			proxy = styleDim.Render("dns only")
		}
		list.lines = append(list.lines, dashLine{
			text: fmt.Sprintf("%-42s %-5s %-34s %5s  %-8s %s", trunc(x.name, 42), x.typ, trunc(x.targets, 34), orDash(x.ttl), proxy,
				styleDim.Render(trunc(x.owner, 40))),
			act: x.act,
		})
	}
	var zs []string
	for _, z := range sortedKeys(boolKeys(zones)) {
		zs = append(zs, fmt.Sprintf("%s %d", z, zones[z]))
	}

	// Controllers.
	ctrl := dashSection{title: "Controllers"}
	podsR, _ := findKind(env.catalog, "", "Pod")
	if pods, err := env.c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=external-dns"}); err == nil {
		for _, p := range pods.Items {
			ready := podReady(p)
			var restarts int32
			for _, cs := range p.Status.ContainerStatuses {
				restarts += cs.RestartCount
			}
			var args []string
			for _, c := range p.Spec.Containers {
				for _, a := range c.Args {
					if strings.HasPrefix(a, "--provider=") || strings.HasPrefix(a, "--source=") || strings.HasPrefix(a, "--domain-filter=") || strings.HasPrefix(a, "--policy=") {
						args = append(args, strings.TrimPrefix(a, "--"))
					}
				}
			}
			ctrl.lines = append(ctrl.lines, dashLine{
				text: fmt.Sprintf("%s %-50s %d restarts  %s", okBad(ready, map[bool]string{true: "✓", false: "✗"}[ready]),
					trunc(p.Namespace+"/"+p.Name, 50), restarts, styleDim.Render(trunc(strings.Join(args, " "), 90))),
				act: openObject(podsR, p.Namespace, p.Name),
			})
		}
	}
	sum := dashSection{title: "external-dns", lines: []dashLine{
		{text: fmt.Sprintf("%d records in %d objects   %s", len(recs), len(items), okBad(len(dups.lines) == 0, fmt.Sprintf("%d duplicate names", len(dups.lines))))},
		{text: styleDim.Render(trunc("zones: "+strings.Join(zs, " · "), 200))},
		{text: styleDim.Render("DNSEndpoint status does not report whether the provider accepted a record: check the controller logs (l on a pod).")},
	}}
	return []dashSection{sum, dups, ctrl, list}, nil
}

// reverseLabels sorts names by zone first: a.b.example.com → com.example.b.a.
func reverseLabels(name string) string {
	p := strings.Split(strings.TrimSuffix(name, "."), ".")
	for i, j := 0, len(p)-1; i < j; i, j = i+1, j-1 {
		p[i], p[j] = p[j], p[i]
	}
	return strings.Join(p, ".")
}

// zoneOf is a guess at the zone: the last two labels.
func zoneOf(name string) string {
	p := strings.Split(strings.TrimSuffix(name, "."), ".")
	if len(p) <= 2 {
		return strings.Join(p, ".")
	}
	return strings.Join(p[len(p)-2:], ".")
}
