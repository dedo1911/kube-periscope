package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// Who can talk to a pod, and to whom it can talk, by the NetworkPolicies of
// its namespace. The rules are evaluated in netpolicy.go.

const (
	// maxPeerNamespaces is up to how many namespaces are read one by one
	// to find the pods a rule matches; with more, it is the whole cluster.
	maxPeerNamespaces = 5
	// maxPeerPods is how many pods are read to find them.
	maxPeerPods = 5000
)

// PolicyRef is a policy that applies to the pod.
type PolicyRef struct {
	Name            string
	Ingress, Egress bool // the directions it limits
}

// NetworkAccess is what the network policies allow to a pod.
type NetworkAccess struct {
	// Err is why the policies could not be read: then nothing is known.
	Err             string
	Policies        []PolicyRef
	Ingress, Egress TrafficSide
	Findings        []Finding
	Unchecked       []string // what could not be checked, and why
	Others          []OtherPolicies
}

// OtherPolicies are the policies of a kind this page does not evaluate.
type OtherPolicies struct {
	Res       Resource
	Namespace string   // where they are, "" for a cluster kind
	Selecting []string // they apply to the pod
	Maybe     []string // it cannot be told
	NotIt     int      // they do not apply to it
	Err       string   // they could not be read
}

// Matter reports whether they may change the answer.
func (o OtherPolicies) Matter() bool { return len(o.Selecting)+len(o.Maybe) > 0 || o.Err != "" }

// Incomplete reports whether policies that were not evaluated may change the
// answer.
func (a *NetworkAccess) Incomplete() bool { return slices.ContainsFunc(a.Others, OtherPolicies.Matter) }

// NetworkAccess evaluates the network policies that apply to a pod, or to
// the pods a workload makes from its template.
func (c *Client) NetworkAccess(ctx context.Context, cat *Catalog, r Resource, ns, name string) (*NetworkAccess, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	var lbls map[string]string
	var spec corev1.PodSpec
	if r.Is("", "pods") {
		var p corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &p); err != nil {
			return nil, err
		}
		lbls, spec = p.Labels, p.Spec
	} else {
		t, ok := podTemplate(obj)
		if !ok {
			return nil, fmt.Errorf("%s %s has no pod template", strings.ToLower(r.Kind), name)
		}
		lbls, spec = t.Labels, t.Spec
	}
	a := &NetworkAccess{}
	w := netWorld{}
	if l, err := c.Core.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); err != nil {
		w.nsErr = FirstLine(err.Error())
	} else {
		w.namespaces = map[string]map[string]string{}
		for _, n := range l.Items {
			w.namespaces[n.Name] = n.Labels
		}
	}
	a.Others, err = c.otherPolicies(ctx, cat, ns, lbls, w.namespaces)
	if err != nil {
		a.Unchecked = append(a.Unchecked, err.Error())
	}
	if spec.HostNetwork {
		a.Findings = append(a.Findings, Finding{Level: LevelWarning, Title: "The pod uses the network of its node: most network plugins do not apply the policies to it",
			Detail: "Take it as open to everything, whatever is written below."})
	}
	l, err := c.Core.NetworkingV1().NetworkPolicies(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		a.Err = FirstLine(err.Error())
		return a, nil
	}
	c.evalPolicies(ctx, a, ns, lbls, &spec, l.Items, w)
	if !r.Is("", "pods") {
		pods, err := c.workloadPods(ctx, r, obj)
		if err != nil {
			a.Unchecked = append(a.Unchecked, "whether its pods have the labels of the template: "+FirstLine(err.Error()))
		}
		a.Findings = append(a.Findings, templateDrift(l.Items, ns, lbls, pods)...)
	}
	sortFindings(a.Findings)
	return a, nil
}

func (c *Client) evalPolicies(ctx context.Context, a *NetworkAccess, ns string, lbls map[string]string, spec *corev1.PodSpec, all []netv1.NetworkPolicy, w netWorld) {
	ps, broken := policiesSelecting(all, ns, lbls)
	for i := range ps {
		in, out := policyIsolates(&ps[i])
		a.Policies = append(a.Policies, PolicyRef{Name: ps[i].Name, Ingress: in, Egress: out})
	}
	_, inRules := sideRules(ps, false)
	outPolicies, outRules := sideRules(ps, true)
	for _, n := range append(broken, brokenPeers(append(slices.Clone(inRules), outRules...))...) {
		a.Findings = append(a.Findings, Finding{Level: LevelWarning, Title: "The policy " + n + " has a selector that cannot be understood: what it does is not known",
			Kind: "NetworkPolicy", Name: n})
	}
	c.readPeerPods(ctx, &w, ns, append(slices.Clone(inRules), outRules...))
	a.Ingress = evalSide(ns, spec, ps, false, w)
	a.Egress = evalSide(ns, spec, ps, true, w)
	if a.Ingress.Isolated() && len(a.Ingress.Open) == 0 {
		a.Findings = append(a.Findings, policyPortFindings(spec, inRules)...)
	}
	if len(outPolicies) > 0 && len(a.Egress.Open) == 0 && !spec.HostNetwork {
		servers, err := c.dnsServers(ctx)
		if f := dnsFinding(ns, spec, outRules, servers, w); f != nil {
			a.Findings = append(a.Findings, *f)
		} else if len(servers) == 0 || !clusterDNS(spec) || w.namespaces == nil {
			// The finding only says what is sure: here it is not.
			why := "only that port 53 is allowed to somebody"
			if err != nil {
				why += ", " + FirstLine(err.Error())
			}
			a.Unchecked = append(a.Unchecked, "whether the rules reach the DNS servers of the pod: "+why)
		}
	}
}

// readPeerPods reads the pods that the rules may select: one list for a few
// namespaces each, or one for the whole cluster.
func (c *Client) readPeerPods(ctx context.Context, w *netWorld, ns string, rules []netRule) {
	want := map[string]bool{}
	for _, r := range rules {
		for _, p := range r.peers {
			if p.PodSelector == nil {
				continue // whole namespaces: their pods are not listed
			}
			nss, _ := w.peerNamespaces(ns, p)
			for _, n := range nss {
				want[n] = true
			}
		}
	}
	w.podErrs = map[string]string{}
	scopes := sortedKeys(want)
	if len(scopes) > maxPeerNamespaces {
		scopes = []string{""}
	}
	for _, scope := range scopes {
		opts := metav1.ListOptions{Limit: 500}
		for {
			l, err := c.Core.CoreV1().Pods(scope).List(ctx, opts)
			if err != nil {
				for n := range want {
					if scope == "" || scope == n {
						w.podErrs[n] = FirstLine(err.Error())
					}
				}
				break
			}
			w.pods = append(w.pods, l.Items...)
			if l.Continue == "" {
				break
			}
			if len(w.pods) >= maxPeerPods {
				w.partial = true
				return
			}
			opts.Continue = l.Continue
		}
	}
}

// dnsServers are the DNS pods of the cluster, where the usual distributions
// have them; none when they are somewhere else.
func (c *Client) dnsServers(ctx context.Context) ([]corev1.Pod, error) {
	for _, at := range [][2]string{{"kube-system", "k8s-app=kube-dns"}, {"openshift-dns", "dns.operator.openshift.io/daemonset-dns=default"}} {
		l, err := c.Core.CoreV1().Pods(at[0]).List(ctx, metav1.ListOptions{LabelSelector: at[1], Limit: 20})
		if err != nil {
			return nil, err
		}
		if pods := slices.DeleteFunc(l.Items, func(p corev1.Pod) bool { return podFinished(&p) }); len(pods) > 0 {
			return pods, nil
		}
	}
	return nil, nil
}

// workloadPods are the pods a workload has now.
func (c *Client) workloadPods(ctx context.Context, r Resource, obj *unstructured.Unstructured) ([]corev1.Pod, error) {
	sel, err := c.PodSelector(ctx, r, obj.GetNamespace(), obj.GetName())
	if err != nil {
		return nil, err
	}
	l, err := c.Core.CoreV1().Pods(obj.GetNamespace()).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	owners := c.podOwners(ctx, r, obj)
	return slices.DeleteFunc(l.Items, func(p corev1.Pod) bool {
		return owners != nil && !slices.ContainsFunc(p.OwnerReferences, func(o metav1.OwnerReference) bool { return owners[string(o.UID)] })
	}), nil
}

// ---- other kinds of policies -----------------------------------------------------

// otherPolicyKinds are the policies that are looked for but not evaluated.
var otherPolicyKinds = []struct {
	group, kind string
	selects     func(spec map[string]any, ns string, lbls, nsLabels map[string]string) answer
}{
	{"cilium.io", "CiliumNetworkPolicy", ciliumSelects},
	{"cilium.io", "CiliumClusterwideNetworkPolicy", ciliumSelects},
	{"projectcalico.org", "NetworkPolicy", calicoSelects},
	{"projectcalico.org", "GlobalNetworkPolicy", calicoSelects},
	{"crd.projectcalico.org", "NetworkPolicy", calicoSelects},
	{"crd.projectcalico.org", "GlobalNetworkPolicy", calicoSelects},
	{"policy.networking.k8s.io", "AdminNetworkPolicy", adminSelects},
	{"policy.networking.k8s.io", "BaselineAdminNetworkPolicy", adminSelects},
	{"policy.networking.k8s.io", "ClusterNetworkPolicy", adminSelects}, // what replaces the two
	{"crd.antrea.io", "NetworkPolicy", nil},
	{"crd.antrea.io", "ClusterNetworkPolicy", nil},
}

// otherPolicies looks for the policies that kscope does not evaluate. Those
// of a namespace only apply to its pods: the others are not read.
func (c *Client) otherPolicies(ctx context.Context, cat *Catalog, ns string, lbls map[string]string, namespaces map[string]map[string]string) ([]OtherPolicies, error) {
	if cat == nil || len(cat.All) == 0 {
		return nil, fmt.Errorf("the policies of Cilium, Calico and the AdminNetworkPolicy: the kinds the cluster has are not known yet")
	}
	var out []OtherPolicies
	read := map[string]bool{} // Calico serves the same objects in two groups
	for _, k := range otherPolicyKinds {
		r, ok := cat.ByGroupKind(k.group, k.kind)
		if !ok || k.group == "crd.projectcalico.org" && read[k.kind] {
			continue
		}
		o := OtherPolicies{Res: r}
		if r.Namespaced {
			o.Namespace = ns
		}
		items, err := c.List(ctx, r, o.Namespace)
		if apierrors.IsNotFound(err) {
			continue // the kind has just been removed
		}
		if err != nil {
			o.Err = FirstLine(err.Error())
			out = append(out, o)
			continue
		}
		if k.group == "projectcalico.org" {
			read[k.kind] = true
		}
		for _, it := range items {
			if strings.HasPrefix(it.GetName(), "knp.default.") {
				continue // how Calico shows a NetworkPolicy, evaluated already
			}
			is := unknown
			if spec := mapOf(it.Object, "spec"); k.selects != nil {
				is = k.selects(spec, ns, lbls, namespaces[ns])
				// Cilium may have several rules in one object.
				specs, _, _ := unstructured.NestedSlice(it.Object, "specs")
				for i, s := range specs {
					m, _ := s.(map[string]any)
					got := k.selects(m, ns, lbls, namespaces[ns])
					if i == 0 && spec == nil {
						is = got
					}
					is = max(is, got)
				}
			}
			switch is {
			case yes:
				o.Selecting = append(o.Selecting, it.GetName())
			case unknown:
				o.Maybe = append(o.Maybe, it.GetName())
			default:
				o.NotIt++
			}
		}
		sort.Strings(o.Selecting)
		sort.Strings(o.Maybe)
		if o.Matter() || o.NotIt > 0 {
			out = append(out, o)
		}
	}
	return out, nil
}

func mapOf(m map[string]any, key string) map[string]any {
	v, _ := m[key].(map[string]any)
	return v
}

// rawSelects matches a selector of an unstructured object; a missing one, or
// one that is not understood, is unknown.
func rawSelects(raw any, lbls map[string]string) answer {
	m, ok := raw.(map[string]any)
	if !ok || lbls == nil {
		return unknown
	}
	b, err := json.Marshal(m)
	if err != nil {
		return unknown
	}
	var s metav1.LabelSelector
	if json.Unmarshal(b, &s) != nil {
		return unknown
	}
	ok, err = selects(&s, lbls)
	switch {
	case err != nil:
		return unknown
	case ok:
		return yes
	}
	return no
}

// ciliumSelects reads endpointSelector, whose labels may have their source as
// a prefix ("k8s:app"). Those that Cilium makes up are not known here.
func ciliumSelects(spec map[string]any, ns string, lbls, _ map[string]string) answer {
	if spec["nodeSelector"] != nil && spec["endpointSelector"] == nil {
		return no // a policy for the nodes
	}
	sel := mapOf(spec, "endpointSelector")
	if sel == nil {
		return unknown
	}
	b, err := json.Marshal(sel)
	var s metav1.LabelSelector
	if err != nil || json.Unmarshal(b, &s) != nil {
		return unknown
	}
	own := map[string]string{"io.kubernetes.pod.namespace": ns}
	for k, v := range lbls {
		own[k] = v
	}
	strange := false
	key := func(k string) string {
		k = strings.TrimPrefix(strings.TrimPrefix(k, "k8s:"), "any:")
		strange = strange || strings.Contains(k, ":") || strings.HasPrefix(k, "io.cilium.")
		return k
	}
	clean := metav1.LabelSelector{MatchLabels: map[string]string{}}
	for k, v := range s.MatchLabels {
		clean.MatchLabels[key(k)] = v
	}
	for _, e := range s.MatchExpressions {
		e.Key = key(e.Key)
		clean.MatchExpressions = append(clean.MatchExpressions, e)
	}
	if strange {
		return unknown
	}
	ok, err := selects(&clean, own)
	switch {
	case err != nil:
		return unknown
	case ok:
		return yes
	}
	return no
}

// calicoSelects only tells when the policy is for every pod: its selectors
// are expressions of their own.
func calicoSelects(spec map[string]any, _ string, _, _ map[string]string) answer {
	for _, k := range []string{"selector", "namespaceSelector", "serviceAccountSelector"} {
		if v, _ := spec[k].(string); strings.TrimSpace(v) != "" && strings.TrimSpace(v) != "all()" {
			return unknown
		}
	}
	return yes
}

// adminSelects reads the subject of an admin policy: namespaces, or pods of
// some namespaces.
func adminSelects(spec map[string]any, _ string, lbls, nsLabels map[string]string) answer {
	subject := mapOf(spec, "subject")
	if s, ok := subject["namespaces"]; ok {
		return rawSelects(s, nsLabels)
	}
	if pods := mapOf(subject, "pods"); pods != nil {
		if lbls == nil {
			lbls = map[string]string{}
		}
		return min(rawSelects(pods["namespaceSelector"], nsLabels), rawSelects(pods["podSelector"], lbls))
	}
	return unknown
}
