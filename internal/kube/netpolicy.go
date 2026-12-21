package kube

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// What the networking.k8s.io/v1 NetworkPolicies allow. Everything here is
// pure: the cluster is read in netaccess.go.

// nsNameLabel is the label with its name that every namespace has.
const nsNameLabel = "kubernetes.io/metadata.name"

// maxPeerNames is how many of the objects a peer matches are named.
const maxPeerNames = 5

// TrafficSide is one direction of the traffic of a pod.
type TrafficSide struct {
	Policies []string         // the policies that isolate it: none, everything is allowed
	Open     []string         // those with a rule that allows everything all the same
	Allowed  []AllowedTraffic // else only this; none, nothing is allowed
}

// Isolated reports whether a policy limits this direction.
func (s TrafficSide) Isolated() bool { return len(s.Policies) > 0 }

// AllowedTraffic is something the rules allow.
type AllowedTraffic struct {
	Peer     string // who, in words
	Ports    string // on which ports
	Policies []string
	Match    *PeerMatch // what a selector matches now; nil: the peer has no selector
}

// PeerMatch is what a peer with a selector matches in the cluster now.
type PeerMatch struct {
	Kind    string   // "namespace" or "pod"
	Names   []string // the first ones
	Total   int
	HostNet int    // pods on the network of their node: most network plugins do not match them
	Partial bool   // not all the pods were read
	Unknown string // why it is not known
}

// netRule is a rule of a policy, ingress or egress.
type netRule struct {
	policy string
	peers  []netv1.NetworkPolicyPeer
	ports  []netv1.NetworkPolicyPort
}

// everything reports whether the rule allows any traffic. A list of ports
// with an empty entry does not: that is any port of TCP.
func (r netRule) everything() bool { return len(r.peers) == 0 && len(r.ports) == 0 }

// policyIsolates tells which directions a policy limits. Without policyTypes
// it is always ingress, and egress only when it has egress rules.
func policyIsolates(p *netv1.NetworkPolicy) (ingress, egress bool) {
	if len(p.Spec.PolicyTypes) == 0 {
		return true, len(p.Spec.Egress) > 0
	}
	return slices.Contains(p.Spec.PolicyTypes, netv1.PolicyTypeIngress), slices.Contains(p.Spec.PolicyTypes, netv1.PolicyTypeEgress)
}

// selects matches a selector: nil matches nothing, an empty one everything.
func selects(s *metav1.LabelSelector, lbls map[string]string) (bool, error) {
	sel, err := metav1.LabelSelectorAsSelector(s)
	if err != nil {
		return false, err
	}
	return sel.Matches(labels.Set(lbls)), nil
}

// policiesSelecting keeps the policies (of the pod's namespace) that apply to
// a pod with these labels; broken are those whose selector makes no sense.
func policiesSelecting(ps []netv1.NetworkPolicy, ns string, lbls map[string]string) (out []netv1.NetworkPolicy, broken []string) {
	for _, p := range ps {
		if p.Namespace != ns {
			continue
		}
		ok, err := selects(&p.Spec.PodSelector, lbls)
		if err != nil {
			broken = append(broken, p.Name)
		} else if ok {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, broken
}

// sideRules joins the rules of the policies in one direction: they add up.
func sideRules(ps []netv1.NetworkPolicy, egress bool) (isolating []string, rules []netRule) {
	for i := range ps {
		p := &ps[i]
		in, out := policyIsolates(p)
		if egress && !out || !egress && !in {
			continue // its rules for a direction it does not limit have no effect
		}
		isolating = append(isolating, p.Name)
		if egress {
			for _, r := range p.Spec.Egress {
				rules = append(rules, netRule{p.Name, r.To, r.Ports})
			}
		} else {
			for _, r := range p.Spec.Ingress {
				rules = append(rules, netRule{p.Name, r.From, r.Ports})
			}
		}
	}
	return isolating, rules
}

// netWorld is what is known of the rest of the cluster.
type netWorld struct {
	namespaces map[string]map[string]string // their labels; nil: not read
	nsErr      string                       // why they were not read
	pods       []corev1.Pod
	podErrs    map[string]string // the namespaces whose pods were not read, and why
	partial    bool              // there are more pods than those read
}

// peerNamespaces are the namespaces whose pods a selector peer is about.
func (w netWorld) peerNamespaces(ns string, p netv1.NetworkPolicyPeer) ([]string, error) {
	if p.NamespaceSelector == nil {
		return []string{ns}, nil // a pod selector on its own: the namespace of the policy
	}
	sel, err := metav1.LabelSelectorAsSelector(p.NamespaceSelector)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range sortedKeys(w.namespaces) {
		if sel.Matches(labels.Set(w.namespaces[n])) {
			out = append(out, n)
		}
	}
	return out, nil
}

// match finds what a selector peer of a policy in ns matches now.
func (w netWorld) match(ns string, p netv1.NetworkPolicyPeer) *PeerMatch {
	if p.IPBlock != nil || p.PodSelector == nil && p.NamespaceSelector == nil {
		return nil
	}
	m := &PeerMatch{Kind: "pod"}
	if p.PodSelector == nil {
		m.Kind = "namespace"
	}
	if p.NamespaceSelector != nil && w.namespaces == nil {
		m.Unknown = "the namespaces could not be read: " + w.nsErr
		return m
	}
	nss, err := w.peerNamespaces(ns, p)
	if err != nil {
		m.Unknown = err.Error()
		return m
	}
	if p.PodSelector == nil {
		m.Total, m.Names = len(nss), nss[:min(len(nss), maxPeerNames)]
		return m
	}
	for _, n := range nss {
		if why := w.podErrs[n]; why != "" {
			m.Unknown = "the pods of " + n + " could not be read: " + why
			return m
		}
	}
	sel, err := metav1.LabelSelectorAsSelector(p.PodSelector)
	if err != nil {
		m.Unknown = err.Error()
		return m
	}
	m.Partial = w.partial
	for i := range w.pods {
		pod := &w.pods[i]
		if podFinished(pod) || !slices.Contains(nss, pod.Namespace) || !sel.Matches(labels.Set(pod.Labels)) {
			continue
		}
		if pod.Spec.HostNetwork {
			m.HostNet++
			continue
		}
		m.Total++
		if len(m.Names) < maxPeerNames {
			name := pod.Name
			if pod.Namespace != ns {
				name = pod.Namespace + "/" + name
			}
			m.Names = append(m.Names, name)
		}
	}
	return m
}

func podFinished(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// evalSide computes one direction of the traffic of a pod in ns; spec is the
// pod's own, where the named ports of ingress rules are.
func evalSide(ns string, spec *corev1.PodSpec, ps []netv1.NetworkPolicy, egress bool, w netWorld) TrafficSide {
	isolating, rules := sideRules(ps, egress)
	side := TrafficSide{Policies: isolating}
	for _, r := range rules {
		if r.everything() && !slices.Contains(side.Open, r.policy) {
			side.Open = append(side.Open, r.policy)
		}
	}
	if len(side.Open) > 0 {
		return side // the other rules add nothing to it
	}
	at := map[string]int{}
	for _, r := range rules {
		dest := spec
		if egress {
			dest = nil
		}
		ports := portsText(r.ports, dest)
		add := func(peer string, p *netv1.NetworkPolicyPeer) {
			// The same thing allowed twice is listed once. The text alone is
			// not compared: it could hide a difference.
			raw, _ := json.Marshal([]any{p, r.ports})
			i, seen := at[string(raw)]
			if !seen {
				i = len(side.Allowed)
				at[string(raw)] = i
				a := AllowedTraffic{Peer: peer, Ports: ports}
				if p != nil {
					a.Match = w.match(ns, *p)
				}
				side.Allowed = append(side.Allowed, a)
			}
			if a := &side.Allowed[i]; !slices.Contains(a.Policies, r.policy) {
				a.Policies = append(a.Policies, r.policy)
			}
		}
		if len(r.peers) == 0 {
			add("anywhere", nil)
		}
		for i := range r.peers {
			add(peerText(ns, r.peers[i]), &r.peers[i])
		}
	}
	return side
}

// ---- ports -----------------------------------------------------------------------

func portProto(p netv1.NetworkPolicyPort) corev1.Protocol {
	if p.Protocol == nil || *p.Protocol == "" {
		return corev1.ProtocolTCP
	}
	return *p.Protocol
}

// policyPorts are the ports of the containers that stay: the init ones that
// end are left out, the sidecars are not.
func policyPorts(s *corev1.PodSpec) []corev1.ContainerPort {
	var out []corev1.ContainerPort
	for _, c := range s.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			out = append(out, c.Ports...)
		}
	}
	for _, c := range s.Containers {
		out = append(out, c.Ports...)
	}
	for i := range out {
		if out[i].Protocol == "" {
			out[i].Protocol = corev1.ProtocolTCP
		}
	}
	return out
}

// namedPort resolves the name of a port on the pod that receives the traffic.
func namedPort(s *corev1.PodSpec, name string, proto corev1.Protocol) []int32 {
	var out []int32
	for _, p := range policyPorts(s) {
		if p.Name == name && p.Protocol == proto && !slices.Contains(out, p.ContainerPort) {
			out = append(out, p.ContainerPort)
		}
	}
	return out
}

// portRange is the numeric ports an entry allows; ok is false for a name.
func portRange(p netv1.NetworkPolicyPort) (lo, hi int32, ok bool) {
	switch {
	case p.Port == nil:
		return 1, 65535, true
	case p.Port.Type == intstr.String:
		return 0, 0, false
	case p.EndPort != nil:
		return p.Port.IntVal, *p.EndPort, true
	}
	return p.Port.IntVal, p.Port.IntVal, true
}

// portsAllow reports whether a rule's ports let traffic to a port through;
// dest is the pod that receives it, nil when it is not a known pod.
func portsAllow(ports []netv1.NetworkPolicyPort, proto corev1.Protocol, port int32, dest *corev1.PodSpec) bool {
	if len(ports) == 0 {
		return true
	}
	for _, p := range ports {
		if portProto(p) != proto {
			continue
		}
		if lo, hi, ok := portRange(p); ok {
			if lo <= port && port <= hi {
				return true
			}
		} else if dest != nil && slices.Contains(namedPort(dest, p.Port.StrVal, proto), port) {
			return true
		}
	}
	return false
}

// portsText says which ports a rule allows; dest is the pod that receives the
// traffic when it is known, to resolve the names.
func portsText(ports []netv1.NetworkPolicyPort, dest *corev1.PodSpec) string {
	if len(ports) == 0 {
		return "any port"
	}
	var out []string
	for _, p := range ports {
		proto := portProto(p)
		lo, hi, numeric := portRange(p)
		switch {
		case p.Port == nil:
			out = append(out, "any "+string(proto)+" port")
		case !numeric && dest == nil:
			out = append(out, fmt.Sprintf("the %s port named %s there", proto, p.Port.StrVal))
		case !numeric:
			if ns := namedPort(dest, p.Port.StrVal, proto); len(ns) > 0 {
				var nums []string
				for _, n := range ns {
					nums = append(nums, fmt.Sprintf("%d/%s", n, proto))
				}
				out = append(out, p.Port.StrVal+" ("+strings.Join(nums, ", ")+")")
			} else {
				out = append(out, fmt.Sprintf("%s (no %s port has this name)", p.Port.StrVal, proto))
			}
		case lo == hi:
			out = append(out, fmt.Sprintf("%d/%s", lo, proto))
		default:
			out = append(out, fmt.Sprintf("%d-%d/%s", lo, hi, proto))
		}
	}
	return strings.Join(out, ", ")
}

// ---- words -----------------------------------------------------------------------

// peerText says who a peer is. The selectors in one peer are ANDed.
func peerText(ns string, p netv1.NetworkPolicyPeer) string {
	if b := p.IPBlock; b != nil {
		s := b.CIDR
		switch b.CIDR {
		case "0.0.0.0/0":
			s = "any IPv4 address (0.0.0.0/0)"
		case "::/0":
			s = "any IPv6 address (::/0)"
		}
		if len(b.Except) > 0 {
			s += " except " + strings.Join(b.Except, ", ")
		}
		return s
	}
	if p.PodSelector == nil && p.NamespaceSelector == nil {
		return "nobody (the rule has an empty entry)"
	}
	pods := "any pod"
	if p.PodSelector != nil {
		if t := labelSelectorText(p.PodSelector); t != "" {
			pods = "pods with " + t
		}
	}
	if p.NamespaceSelector == nil {
		return pods + " of the same namespace (" + ns + ")"
	}
	s := p.NamespaceSelector
	if names := namedNamespaces(s); len(names) == 1 {
		return pods + " of the namespace " + names[0]
	} else if len(names) > 1 {
		return pods + " of the namespaces " + strings.Join(names, ", ")
	}
	if t := labelSelectorText(s); t != "" {
		return pods + " of the namespaces with " + t
	}
	return pods + " of any namespace"
}

// namedNamespaces are the namespaces of a selector that only asks for their
// name; nil for any other.
func namedNamespaces(s *metav1.LabelSelector) []string {
	switch {
	case len(s.MatchLabels) == 1 && len(s.MatchExpressions) == 0 && s.MatchLabels[nsNameLabel] != "":
		return []string{s.MatchLabels[nsNameLabel]}
	case len(s.MatchLabels) == 0 && len(s.MatchExpressions) == 1 && s.MatchExpressions[0].Key == nsNameLabel &&
		s.MatchExpressions[0].Operator == metav1.LabelSelectorOpIn:
		return s.MatchExpressions[0].Values
	}
	return nil
}

// labelSelectorText says what a selector asks for, "" when it asks for nothing.
func labelSelectorText(s *metav1.LabelSelector) string {
	var out []string
	for _, k := range sortedKeys(s.MatchLabels) {
		out = append(out, k+"="+s.MatchLabels[k])
	}
	for _, e := range s.MatchExpressions {
		vals := strings.Join(e.Values, " or ")
		switch e.Operator {
		case metav1.LabelSelectorOpIn:
			if len(e.Values) == 1 {
				out = append(out, e.Key+"="+vals)
			} else {
				out = append(out, e.Key+" = "+vals)
			}
		case metav1.LabelSelectorOpNotIn: // a missing label matches too
			out = append(out, e.Key+" not "+vals+" (or not set)")
		case metav1.LabelSelectorOpExists:
			out = append(out, "a label "+e.Key)
		case metav1.LabelSelectorOpDoesNotExist:
			out = append(out, "no label "+e.Key)
		default:
			out = append(out, e.Key+" "+string(e.Operator)+" "+vals)
		}
	}
	return strings.Join(out, " and ")
}

// ---- one connection --------------------------------------------------------------

type answer int

const (
	no answer = iota
	unknown
	yes
)

// peerAllows reports whether a peer of a policy in ns covers a pod.
func (w netWorld) peerAllows(ns string, p netv1.NetworkPolicyPeer, pod *corev1.Pod) answer {
	if p.IPBlock != nil {
		for _, ip := range pod.Status.PodIPs {
			if blockHas(p.IPBlock, ip.IP) {
				return yes
			}
		}
		if len(pod.Status.PodIPs) == 0 && blockHas(p.IPBlock, pod.Status.PodIP) {
			return yes
		}
		return no
	}
	if p.PodSelector == nil && p.NamespaceSelector == nil {
		return no
	}
	if p.PodSelector != nil {
		if ok, err := selects(p.PodSelector, pod.Labels); err != nil {
			return unknown
		} else if !ok {
			return no
		}
	}
	if p.NamespaceSelector == nil {
		if pod.Namespace == ns {
			return yes
		}
		return no
	}
	lbls, known := w.namespaces[pod.Namespace]
	if !known {
		return unknown
	}
	ok, err := selects(p.NamespaceSelector, lbls)
	switch {
	case err != nil:
		return unknown
	case ok:
		return yes
	}
	return no
}

// blockHas reports whether an address is in a block and not in its exceptions.
func blockHas(b *netv1.IPBlock, addr string) bool {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return false
	}
	in := func(cidr string) bool {
		p, err := netip.ParsePrefix(cidr)
		return err == nil && p.Contains(a.Unmap())
	}
	return in(b.CIDR) && !slices.ContainsFunc(b.Except, in)
}

// egressTo reports whether the rules let a pod of ns reach a port of another.
func (w netWorld) egressTo(ns string, rules []netRule, pod *corev1.Pod, proto corev1.Protocol, port int32) answer {
	best := no
	for _, r := range rules {
		if !portsAllow(r.ports, proto, port, &pod.Spec) {
			continue
		}
		if len(r.peers) == 0 {
			return yes
		}
		for _, p := range r.peers {
			best = max(best, w.peerAllows(ns, p, pod))
		}
	}
	return best
}

// ---- hints -----------------------------------------------------------------------

// dnsPort is the port a DNS server pod declares for a protocol: 53, but some
// distributions use another behind the service. kube-dns has others beside 53
// (dns-local, 10053), which nobody asks from outside.
func dnsPort(s *corev1.PodSpec, proto corev1.Protocol) int32 {
	var named, similar int32
	for _, p := range policyPorts(s) {
		switch {
		case p.Protocol != proto:
		case p.ContainerPort == 53:
			return 53
		case named == 0 && (p.Name == "dns" || p.Name == "dns-tcp"):
			named = p.ContainerPort
		case similar == 0 && strings.HasPrefix(p.Name, "dns"):
			similar = p.ContainerPort
		}
	}
	return cmp.Or(named, similar, 53)
}

// anyDNS reports whether the rules allow the DNS port to somebody at all.
func anyDNS(rules []netRule, proto corev1.Protocol) bool {
	return slices.ContainsFunc(rules, func(r netRule) bool {
		if portsAllow(r.ports, proto, 53, nil) || portsAllow(r.ports, proto, 5353, nil) {
			return true
		}
		return slices.ContainsFunc(r.ports, func(p netv1.NetworkPolicyPort) bool {
			_, _, numeric := portRange(p)
			return !numeric && portProto(p) == proto && (strings.HasPrefix(p.Port.StrVal, "dns") || p.Port.StrVal == "domain")
		})
	})
}

// clusterDNS reports whether the pod asks the DNS servers of the cluster.
func clusterDNS(s *corev1.PodSpec) bool {
	return s.DNSPolicy == "" || s.DNSPolicy == corev1.DNSClusterFirst || s.DNSPolicy == corev1.DNSClusterFirstWithHostNet
}

// dnsFinding warns when the outgoing rules leave DNS out, the most common
// mistake with them. servers are the DNS pods of the cluster, when known.
func dnsFinding(ns string, spec *corev1.PodSpec, rules []netRule, servers []corev1.Pod, w netWorld) *Finding {
	if len(rules) == 0 {
		return &Finding{Level: LevelInfo, Title: "Nothing may go out, not even DNS: the pod cannot resolve names"}
	}
	if !clusterDNS(spec) {
		servers = nil // it asks others
	}
	ask := func(proto corev1.Protocol) bool {
		if len(servers) == 0 {
			return anyDNS(rules, proto)
		}
		best := no
		for i := range servers {
			best = max(best, w.egressTo(ns, rules, &servers[i], proto, dnsPort(&servers[i].Spec, proto)))
		}
		return best == yes || best == unknown && anyDNS(rules, proto)
	}
	udp, tcp := ask(corev1.ProtocolUDP), ask(corev1.ProtocolTCP)
	switch {
	case udp && tcp:
		return nil
	case udp:
		return &Finding{Level: LevelInfo, Title: "DNS is allowed over UDP only", Detail: "Long answers need TCP, port 53, too."}
	case tcp:
		return &Finding{Level: LevelWarning, Title: "DNS is allowed over TCP only", Detail: "Programs ask over UDP first: allow port 53 over UDP too, or names will not resolve."}
	}
	f := &Finding{Level: LevelWarning, Title: "DNS is not allowed: the pod cannot resolve names",
		Detail: "No outgoing rule allows port 53 (UDP and TCP). Programs that connect by name will fail, even to what the other rules allow."}
	if len(servers) > 0 && (anyDNS(rules, corev1.ProtocolUDP) || anyDNS(rules, corev1.ProtocolTCP)) {
		f.Title = "DNS seems not allowed: names may not resolve"
		f.Detail = fmt.Sprintf("Port 53 is open to somebody, but port %d of the DNS servers of the cluster (%s/%s) is not.",
			dnsPort(&servers[0].Spec, corev1.ProtocolUDP), servers[0].Namespace, servers[0].Name)
	}
	return f
}

// policyPortFindings compares the ports allowed from outside with those the
// containers declare.
func policyPortFindings(spec *corev1.PodSpec, rules []netRule) []Finding {
	var out []Finding
	var odd []string
	declared := policyPorts(spec)
	for _, r := range rules {
		for _, p := range r.ports {
			proto := portProto(p)
			lo, hi, numeric := portRange(p)
			if !numeric {
				if len(namedPort(spec, p.Port.StrVal, proto)) == 0 {
					f := Finding{Level: LevelWarning, Title: fmt.Sprintf("The policy %s allows the %s port named %s, which no container has", r.policy, proto, p.Port.StrVal),
						Detail: "This entry lets nothing in until a container declares a port with that name.", Kind: "NetworkPolicy", Name: r.policy}
					if !slices.ContainsFunc(out, func(o Finding) bool { return o.Title == f.Title }) {
						out = append(out, f)
					}
				}
				continue
			}
			if p.Port == nil || slices.ContainsFunc(declared, func(c corev1.ContainerPort) bool {
				return c.Protocol == proto && lo <= c.ContainerPort && c.ContainerPort <= hi
			}) {
				continue
			}
			if t := portsText([]netv1.NetworkPolicyPort{p}, spec); !slices.Contains(odd, t) {
				odd = append(odd, t)
			}
		}
	}
	if len(odd) > 0 {
		out = append(out, Finding{Level: LevelInfo, Title: "Allowed from outside, but declared by no container: " + strings.Join(odd, ", "),
			Detail: "A container may listen on a port without declaring it: check that the number is the one of the container, not of the service."})
	}
	return out
}

// brokenPeers names the policies with a peer whose selector makes no sense.
func brokenPeers(rules []netRule) []string {
	var out []string
	for _, r := range rules {
		for _, p := range r.peers {
			for _, s := range []*metav1.LabelSelector{p.PodSelector, p.NamespaceSelector} {
				if _, err := metav1.LabelSelectorAsSelector(s); err != nil && !slices.Contains(out, r.policy) {
					out = append(out, r.policy)
				}
			}
		}
	}
	return out
}

// templateDrift finds the policies that select the pods of a workload and
// not its template, or the other way around: pods get labels of their own,
// and may be older than the template.
func templateDrift(ps []netv1.NetworkPolicy, ns string, template map[string]string, pods []corev1.Pod) []Finding {
	var out []Finding
	for _, p := range ps {
		byTemplate, err := selects(&p.Spec.PodSelector, template)
		if err != nil || p.Namespace != ns {
			continue
		}
		var names []string
		live := 0
		for i := range pods {
			if podFinished(&pods[i]) {
				continue
			}
			live++
			if ok, _ := selects(&p.Spec.PodSelector, pods[i].Labels); ok != byTemplate {
				names = append(names, pods[i].Name)
			}
		}
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		verb := "is selected"
		if len(names) > 1 {
			verb = "are selected"
		}
		if byTemplate {
			verb = strings.Replace(verb, "selected", "not selected", 1)
		}
		out = append(out, Finding{Level: LevelWarning, Title: fmt.Sprintf("%d of its %s %s by the policy %s", len(names), plural(live, "pod", "pods"), verb, p.Name),
			Detail: "This page is about the pod template. The labels of these pods are different, and so is what they may do: open this page on the pod.",
			Kind:   "Pod", Name: names[0], Pods: names})
	}
	return out
}
