package ui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Allowed traffic: who can talk to a pod and to whom it can talk, by the
// network policies.

var netPoliciesResource = kube.Resource{Group: "networking.k8s.io", Version: "v1", Name: "networkpolicies", Kind: "NetworkPolicy", Namespaced: true}

// maxPolicyNames is how many policies of a kind are listed.
const maxPolicyNames = 10

// hasNetworkAccess reports whether the page is about r: a pod, or what makes
// pods from a template. On a cronjob the key runs it.
func hasNetworkAccess(r kube.Resource) bool { return r.HasPods() && !r.Is("batch", "cronjobs") }

func networkAccessAction(ns string) action {
	return action{id: "network-access", keys: []string{"t"}, label: "Allowed traffic (network policies)",
		need: []kube.Access{kube.AccessFor("list", netPoliciesResource, "", ns)}, run: (*Model).openNetworkAccess}
}

func (m *Model) openNetworkAccess(r kube.Resource, row kube.Row) tea.Cmd {
	key := "netaccess:" + r.ID() + ":" + row.Key()
	cmd := m.openDash(key, row.Name+" traffic", loadNetworkAccess(r, row.Namespace, row.Name), nil, nil)
	if d, ok := m.activeTab().(*dashTab); ok && d.dashKey == key {
		d.def = 0 // policies change rarely, and the pods of many namespaces may be read
	}
	return cmd
}

func loadNetworkAccess(r kube.Resource, ns, name string) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		a, err := env.c.NetworkAccess(ctx, env.catalog, r, ns, name)
		if apierrors.IsNotFound(err) {
			return []dashSection{{title: "Allowed traffic", lines: []dashLine{{text: styleDim.Render(r.Kind + " " + name + " does not exist any more")}}}}, nil
		}
		if err != nil {
			return nil, err
		}
		return networkAccessSections(env.catalog, r, ns, name, a), nil
	}
}

func networkAccessSections(cat *kube.Catalog, r kube.Resource, ns, name string, a *kube.NetworkAccess) []dashSection {
	policy := func(n string) func(m *Model) tea.Cmd {
		return openObject(orResource(find(cat, netPoliciesResource.ID()), netPoliciesResource), ns, n)
	}
	answer := dashSection{title: "Allowed traffic · " + strings.ToLower(r.Kind) + " " + ns + "/" + name}
	summary := func(label string, s kube.TrafficSide, closed string) {
		text := ""
		switch {
		case a.Err != "":
			text = styleErr.Render("not known: the network policies could not be read")
		case !s.Isolated():
			text = styleWarn.Render("open to everything") + styleDim.Render("  no network policy limits it")
		case len(s.Open) > 0:
			text = styleWarn.Render("open to everything") + styleDim.Render("  a rule of "+strings.Join(s.Open, ", ")+" allows it all")
		case len(s.Allowed) == 0:
			text = styleOK.Render(closed) + styleDim.Render("  by "+strings.Join(s.Policies, ", "))
		default:
			text = styleOK.Render("only what is listed below") + styleDim.Render("  by "+strings.Join(s.Policies, ", "))
		}
		if a.Err == "" && a.Incomplete() {
			text += styleWarn.Render("  · incomplete, see the other policies")
		}
		answer.lines = append(answer.lines, dashLine{text: kv(label, text), wrap: true})
	}
	summary("Incoming", a.Ingress, "closed: nothing may come in")
	summary("Outgoing", a.Egress, "closed: nothing may go out")
	if a.Err != "" {
		answer.lines = append(answer.lines, dashLine{text: "  " + styleDim.Render(cleanLine(a.Err)), wrap: true})
	}
	for _, f := range a.Findings {
		mark := styleWarn.Render("! ")
		if f.Level == kube.LevelInfo {
			mark = styleDim.Render("· ")
		}
		l := dashLine{text: mark + f.Title, wrap: true}
		switch f.Kind {
		case "NetworkPolicy":
			l.act = policy(f.Name)
		case "Pod":
			pod := kube.Row{Name: f.Name, Namespace: ns}
			l.act = func(m *Model) tea.Cmd { return m.openNetworkAccess(podsIn(m.catalog), pod) }
		}
		answer.lines = append(answer.lines, l)
		if f.Detail != "" {
			answer.lines = append(answer.lines, dashLine{text: "  " + styleDim.Render(f.Detail), wrap: true})
		}
	}
	for _, u := range a.Unchecked {
		answer.lines = append(answer.lines, dashLine{text: styleWarn.Render("? ") + "Not checked: " + cleanLine(u), wrap: true})
	}
	secs := []dashSection{answer}

	side := func(title, way string, s kube.TrafficSide) {
		if len(s.Open) > 0 || len(s.Allowed) == 0 {
			return // the summary says it all
		}
		sec := dashSection{title: title}
		for _, t := range s.Allowed {
			sec.lines = append(sec.lines, dashLine{text: way + " " + t.Peer + styleAccent.Render("  on "+t.Ports) + styleDim.Render("  · "+strings.Join(t.Policies, ", ")),
				act: policy(t.Policies[0]), wrap: true})
			if t.Match != nil {
				sec.lines = append(sec.lines, dashLine{text: "  " + peerMatchText(t.Match), wrap: true})
			}
		}
		secs = append(secs, sec)
	}
	side("Incoming · who can reach it", "from", a.Ingress)
	side("Outgoing · what it can reach", "to", a.Egress)

	if a.Err == "" {
		sec := dashSection{title: fmt.Sprintf("Network policies that apply to it · %d", len(a.Policies))}
		for _, p := range a.Policies {
			var ways []string
			if p.Ingress {
				ways = append(ways, "incoming")
			}
			if p.Egress {
				ways = append(ways, "outgoing")
			}
			sec.lines = append(sec.lines, dashLine{text: fmt.Sprintf("%-40s ", p.Name) + styleDim.Render("limits "+strings.Join(ways, " and ")), act: policy(p.Name)})
		}
		secs = append(secs, sec)
	}
	if len(a.Others) > 0 {
		secs = append(secs, otherPoliciesSection(a))
	}
	return append(secs, networkNotes(a))
}

// peerMatchText says what a selector matches now.
func peerMatchText(m *kube.PeerMatch) string {
	if m.Unknown != "" {
		return styleWarn.Render("what matches now is not known: ") + styleDim.Render(cleanLine(m.Unknown))
	}
	hostNet := ""
	if m.HostNet > 0 {
		hostNet = styleDim.Render(fmt.Sprintf(" · %s on the network of the node, which most network plugins do not match", plural(m.HostNet, "pod", "pods")))
	}
	count, names := plural(m.Total, m.Kind, m.Kind+"s"), strings.Join(m.Names, ", ")
	if more := m.Total - len(m.Names); more > 0 {
		names += fmt.Sprintf(" and %d more", more)
	}
	switch {
	case m.Partial && m.Total == 0:
		return styleWarn.Render("none found among the pods that were read, there are more") + hostNet
	case m.Partial:
		return styleDim.Render("now at least "+count+": "+names) + hostNet
	case m.Total == 0:
		return styleWarn.Render("no "+m.Kind+" matches now") + hostNet
	}
	return styleDim.Render("now "+count+": "+names) + hostNet
}

// otherPoliciesSection tells of the policies that were not evaluated.
func otherPoliciesSection(a *kube.NetworkAccess) dashSection {
	sec := dashSection{title: "Other policies, not evaluated here"}
	if a.Incomplete() {
		sec.lines = append(sec.lines, dashLine{text: styleWarn.Render("! The answer above is incomplete: these policies may allow or refuse something else."), wrap: true})
	}
	for _, o := range a.Others {
		// Calico has a NetworkPolicy of its own: the group tells them apart.
		kind := o.Res.Kind + styleDim.Render(" ("+o.Res.Group+")")
		if o.Err != "" {
			sec.lines = append(sec.lines, dashLine{text: kind + styleErr.Render("  could not be read: "+cleanLine(o.Err)), wrap: true})
			continue
		}
		list := func(names []string, what string) {
			for i, n := range names {
				if i == maxPolicyNames {
					sec.lines = append(sec.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more", len(names)-i)), act: openListOf(o.Res)})
					break
				}
				sec.lines = append(sec.lines, dashLine{text: kind + " " + n + styleWarn.Render("  "+what), act: openObject(o.Res, o.Namespace, n)})
			}
		}
		list(o.Selecting, "applies to it")
		list(o.Maybe, "may apply to it")
		if o.NotIt > 0 {
			sec.lines = append(sec.lines, dashLine{text: kind + styleDim.Render(fmt.Sprintf("  %d that do not apply to it", o.NotIt)), act: openListOf(o.Res)})
		}
	}
	return sec
}

func networkNotes(a *kube.NetworkAccess) dashSection {
	notes := []string{
		"The policies only work when the network plugin of the cluster supports them: some, such as Flannel on its own, ignore them all.",
	}
	if a.Ingress.Isolated() || a.Egress.Isolated() {
		notes = append(notes, "Always allowed, whatever the policies say: the node of the pod, the pod itself, and the answers to a connection that was allowed.")
	}
	notes = append(notes, "Both ends must agree: a pod listed here may still be stopped by the policies on its own side.")
	for _, s := range []kube.TrafficSide{a.Ingress, a.Egress} {
		if len(s.Allowed) > 0 {
			notes = append(notes, "The ports are those of the pods, not those of the services in front of them. An address range is for what is outside the cluster: whether it covers pods too depends on the network plugin.")
			break
		}
	}
	sec := dashSection{title: "Notes"}
	for _, n := range notes {
		sec.lines = append(sec.lines, dashLine{text: styleDim.Render(n), wrap: true})
	}
	return sec
}
