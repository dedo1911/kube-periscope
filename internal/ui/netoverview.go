package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// The overview of services and ingresses: what is behind them.

// maxNetLines is how many endpoints or routes are listed.
const maxNetLines = 100

var servicesResource = kube.Resource{Version: "v1", Name: "services", Kind: "Service", Namespaced: true, Verbs: []string{"get", "list"}}

// openFound opens the object a finding is about. For a service it is its
// overview: it goes on with the reason.
func openFound(r kube.Resource, ns, name string) func(m *Model) tea.Cmd {
	if r.Is("", "services") {
		return func(m *Model) tea.Cmd { return m.openObjectOverview(r, kube.Row{Name: name, Namespace: ns}) }
	}
	return openObject(r, ns, name)
}

func serviceSections(cat *kube.Catalog, rep *kube.ServiceReport) []dashSection {
	svc := rep.Service
	sec := dashSection{title: "Service"}
	add := func(label, value string) {
		if value != "" {
			sec.lines = append(sec.lines, dashLine{text: kv(label, value), wrap: true})
		}
	}
	add("Type", string(svc.Spec.Type))
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		add("Alias of", svc.Spec.ExternalName)
		return []dashSection{sec}
	}
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		add("Cluster IP", "none"+styleDim.Render("  headless: its name resolves to the pods"))
	} else {
		ips := svc.Spec.ClusterIPs
		if len(ips) == 0 && svc.Spec.ClusterIP != "" {
			ips = []string{svc.Spec.ClusterIP}
		}
		add("Cluster IP", strings.Join(ips, ", "))
	}
	if svc.Spec.Type == corev1.ServiceTypeLoadBalancer {
		var as []string
		for _, a := range svc.Status.LoadBalancer.Ingress {
			as = append(as, orDefault(a.Hostname, a.IP))
		}
		if len(as) == 0 {
			as = []string{styleWarn.Render("none yet")}
		}
		add("Load balancer", strings.Join(as, ", "))
	}
	add("External IPs", strings.Join(svc.Spec.ExternalIPs, ", "))
	var sel []string
	for _, k := range slices.Sorted(maps.Keys(svc.Spec.Selector)) {
		sel = append(sel, k+"="+svc.Spec.Selector[k])
	}
	add("Selector", orDefault(strings.Join(sel, ", "), styleDim.Render("none")))
	if svc.Spec.PublishNotReadyAddresses {
		add("Not ready pods", "get traffic too")
	}
	for _, p := range svc.Spec.Ports {
		target := p.TargetPort.String()
		if target == "0" || target == "" {
			target = fmt.Sprint(p.Port)
		}
		text := fmt.Sprintf("%d → %s/%s", p.Port, target, orDefault(string(p.Protocol), "TCP"))
		if p.NodePort != 0 {
			text += styleDim.Render(fmt.Sprintf("  port %d of the nodes", p.NodePort))
		}
		add(strings.TrimSpace("Port "+p.Name), text)
	}

	ready, nameW, addrW := 0, 0, 0
	for _, e := range rep.Endpoints {
		if e.Ready {
			ready++
		}
		nameW, addrW = max(nameW, len(orDefault(e.Pod, "not a pod"))), max(addrW, len(strings.Join(e.Addresses, ", ")))
	}
	nameW, addrW = min(nameW, 56), min(addrW, 56)
	es := dashSection{title: fmt.Sprintf("Endpoints · %d of %d ready", ready, len(rep.Endpoints))}
	if rep.Unread != "" {
		es.title = "Endpoints"
		text := "could not be read: " + rep.Unread
		if len(rep.Endpoints) > 0 {
			text += ". These are the pods it selects:"
		}
		es.lines = append(es.lines, dashLine{text: styleWarn.Render("! ") + text, wrap: true})
	}
	pods := podsIn(cat)
	for i, e := range rep.Endpoints {
		if i == maxNetLines {
			es.lines = append(es.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more", len(rep.Endpoints)-i))})
			break
		}
		st := styleOK
		if !e.Ready {
			st = styleErr
		}
		l := dashLine{text: fmt.Sprintf("%s %-*s  %-*s  ", st.Render("■"), nameW, trunc(orDefault(e.Pod, "not a pod"), nameW),
			addrW, trunc(strings.Join(e.Addresses, ", "), addrW)) + st.Render(e.State)}
		if e.Pod != "" {
			l.act = openObject(pods, svc.Namespace, e.Pod)
		}
		es.lines = append(es.lines, l)
	}
	return []dashSection{sec, es}
}

func ingressSections(cat *kube.Catalog, ns string, rep *kube.IngressReport, now time.Time) []dashSection {
	sec := dashSection{title: "Ingress"}
	class := dashLine{text: kv("Class", orDefault(rep.Class, styleDim.Render("none")))}
	if r, ok := findKind(cat, networkingv1.GroupName, "IngressClass"); ok && rep.Class != "" {
		class.act = openObject(r, "", rep.Class)
	}
	sec.lines = append(sec.lines, class,
		dashLine{text: kv("Address", orDefault(strings.Join(rep.Addresses, ", "), styleWarn.Render("none yet"))), wrap: true})

	routes := dashSection{title: fmt.Sprintf("Routes · %d", len(rep.Routes))}
	target := func(r kube.IngressRoute) string {
		if r.Service == "" {
			return r.Target
		}
		if r.Port == "" {
			return r.Service
		}
		return r.Service + ":" + r.Port
	}
	labelW, targetW := 0, 0
	for _, r := range rep.Routes {
		labelW, targetW = max(labelW, len(r.Label())), max(targetW, len(target(r)))
	}
	labelW, targetW = min(labelW, 56), min(targetW, 48)
	for i, r := range rep.Routes {
		if i == maxNetLines {
			routes.lines = append(routes.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more: the diagnosis is about all of them", len(rep.Routes)-i))})
			break
		}
		st := styleErr
		if r.OK {
			st = styleOK
		} else if r.Unknown {
			st = styleDim
		}
		l := dashLine{text: fmt.Sprintf("%s %-*s → %-*s  ", st.Render("■"), labelW, trunc(r.Label(), labelW), targetW, trunc(target(r), targetW)) + st.Render(r.State)}
		if r.Exact {
			l.text += styleDim.Render("  this path only")
		}
		if r.Service != "" && r.State != "does not exist" {
			l.act = openFound(orResource(find(cat, "services"), servicesResource), ns, r.Service)
		}
		routes.lines = append(routes.lines, l)
	}
	secs := []dashSection{sec, routes}
	if len(rep.Certs) == 0 {
		return secs
	}

	certs := dashSection{title: "Certificates"}
	for _, c := range rep.Certs {
		st := styleErr
		switch c.State {
		case "valid":
			st = styleOK
		case "expires soon", "wrong type":
			st = styleWarn
		case "not checked":
			st = styleDim
		}
		text := fmt.Sprintf("%s %-40s ", st.Render("■"), trunc(c.Secret, 40)) + st.Render(c.State)
		if !c.Until.IsZero() && c.Until.After(now) {
			text += styleDim.Render("  until " + c.Until.Local().Format("2006-01-02"))
		}
		l := dashLine{text: text}
		if r, ok := resourceOfKind(cat, "Secret"); ok && c.State != "does not exist" {
			l.act = openObject(r, ns, c.Secret)
		}
		certs.lines = append(certs.lines, l)
		if len(c.Hosts) > 0 {
			certs.lines = append(certs.lines, dashLine{text: "  " + styleDim.Render("served for "+strings.Join(c.Hosts, ", ")), wrap: true})
		}
		if len(c.Names) > 0 {
			certs.lines = append(certs.lines, dashLine{text: "  " + styleDim.Render("valid for "+cleanLine(strings.Join(c.Names, ", "))), wrap: true})
		}
	}
	return append(secs, certs)
}
