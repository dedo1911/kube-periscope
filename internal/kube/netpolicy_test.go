package kube

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/yaml"
)

// netpol reads a policy of the namespace shop from the YAML of its spec.
func netpol(t *testing.T, name, spec string) netv1.NetworkPolicy {
	t.Helper()
	p := netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name}}
	if err := yaml.UnmarshalStrict([]byte(spec), &p.Spec); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return p
}

func netPod(ns, name, lbls string, ports ...corev1.ContainerPort) corev1.Pod {
	p := corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Ports: ports}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	for _, l := range strings.Fields(lbls) {
		k, v, _ := strings.Cut(l, "=")
		p.Labels[k] = v
	}
	return p
}

func netWorldFixture() netWorld {
	host := netPod("ops", "agent", "app=prom")
	host.Spec.HostNetwork = true
	done := netPod("shop", "old", "app=api")
	done.Status.Phase = corev1.PodSucceeded
	return netWorld{
		namespaces: map[string]map[string]string{
			"shop": {nsNameLabel: "shop", "team": "a"}, "ops": {nsNameLabel: "ops", "team": "b"}, "dev": {nsNameLabel: "dev", "team": "a", "env": "dev"},
			"kube-system": {nsNameLabel: "kube-system"},
		},
		pods: []corev1.Pod{netPod("shop", "api-1", "app=api"), netPod("shop", "web-1", "app=web"), done,
			netPod("ops", "prom-1", "app=prom"), host, netPod("dev", "api-9", "app=api")},
	}
}

// sideText writes a direction as one line per thing allowed.
func sideText(s TrafficSide) string {
	switch {
	case !s.Isolated():
		return "open"
	case len(s.Open) > 0:
		return "open by " + strings.Join(s.Open, ",")
	case len(s.Allowed) == 0:
		return "closed"
	}
	var out []string
	for _, a := range s.Allowed {
		t := a.Peer + " | " + a.Ports
		if m := a.Match; m != nil {
			t += fmt.Sprintf(" | %d %s", m.Total, strings.Join(m.Names, ","))
		}
		out = append(out, t+" | "+strings.Join(a.Policies, ","))
	}
	return strings.Join(out, "\n")
}

func TestEvalSides(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	spec := corev1.PodSpec{
		InitContainers: []corev1.Container{
			{Name: "setup", Ports: []corev1.ContainerPort{{Name: "gone", ContainerPort: 1}}},
			{Name: "proxy", RestartPolicy: &always, Ports: []corev1.ContainerPort{{Name: "mesh", ContainerPort: 15001}}}},
		Containers: []corev1.Container{{Name: "web", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}, {Name: "q", ContainerPort: 4433, Protocol: "UDP"}}}},
	}
	for _, c := range []struct {
		name     string
		policies []string
		in, out  string
	}{
		{"no policy", nil, "open", "open"},
		{"a policy for other pods", []string{`{podSelector: {matchLabels: {app: api}}}`}, "open", "open"},
		{"defaulted types, no rules", []string{`{podSelector: {}}`}, "closed", "open"},
		{"a missing pod selector selects all", []string{`{policyTypes: [Ingress, Egress]}`}, "closed", "closed"},
		{"defaulted types, with egress", []string{`{podSelector: {matchLabels: {app: web}}, egress: [{}]}`}, "closed", "open by p0"},
		{"an empty egress list does not add the type", []string{`{podSelector: {}, egress: []}`}, "closed", "open"},
		{"egress only, its ingress rules are ignored", []string{`{podSelector: {}, policyTypes: [Egress], ingress: [{}]}`}, "open", "closed"},
		{"ingress only, its egress rules are ignored", []string{`{podSelector: {}, policyTypes: [Ingress], egress: [{}]}`}, "closed", "open"},
		{"an empty rule allows all", []string{`{podSelector: {}, ingress: [{}]}`}, "open by p0", "open"},
		{"empty from and ports are like missing ones", []string{`{podSelector: {}, ingress: [{from: [], ports: []}]}`}, "open by p0", "open"},
		{"an empty port is any TCP port, not everything", []string{`{podSelector: {}, ingress: [{ports: [{}]}]}`}, "anywhere | any TCP port | p0", "open"},
		{"policies add up", []string{`{podSelector: {}}`, `{podSelector: {}, ingress: [{ports: [{port: 80}]}]}`}, "anywhere | 80/TCP | p1", "open"},
		{"one open policy opens it", []string{`{podSelector: {}, ingress: [{ports: [{port: 80}]}]}`, `{podSelector: {}, ingress: [{}]}`}, "open by p1", "open"},
		{"matchExpressions on the pod", []string{
			`{podSelector: {matchExpressions: [{key: app, operator: In, values: [web, x]}, {key: tier, operator: NotIn, values: [db]}, {key: old, operator: DoesNotExist}]}}`}, "closed", "open"},
		{"matchExpressions, one does not hold", []string{
			`{podSelector: {matchLabels: {app: web}, matchExpressions: [{key: tier, operator: Exists}]}}`}, "open", "open"},
		{"two selectors in a peer are ANDed", []string{
			`{podSelector: {}, ingress: [{from: [{podSelector: {matchLabels: {app: api}}, namespaceSelector: {matchLabels: {team: a}}}]}]}`},
			"pods with app=api of the namespaces with team=a | any port | 2 api-1,dev/api-9 | p0", "open"},
		{"in two peers they are ORed", []string{
			`{podSelector: {}, ingress: [{from: [{podSelector: {matchLabels: {app: api}}}, {namespaceSelector: {matchLabels: {team: a}}}]}]}`},
			"pods with app=api of the same namespace (shop) | any port | 1 api-1 | p0\nany pod of the namespaces with team=a | any port | 2 dev,shop | p0", "open"},
		{"empty selectors", []string{
			`{podSelector: {}, ingress: [{from: [{podSelector: {}}, {namespaceSelector: {}}, {podSelector: {}, namespaceSelector: {}}]}]}`},
			"any pod of the same namespace (shop) | any port | 2 api-1,web-1 | p0\nany pod of any namespace | any port | 4 dev,kube-system,ops,shop | p0\n" +
				"any pod of any namespace | any port | 4 api-1,web-1,ops/prom-1,dev/api-9 | p0", "open"},
		{"a namespace by name", []string{
			`{podSelector: {}, ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ops}}, podSelector: {matchLabels: {app: prom}}}]}]}`},
			"pods with app=prom of the namespace ops | any port | 1 ops/prom-1 | p0", "open"},
		{"nothing matches", []string{
			`{podSelector: {}, ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: nope}}}]}]}`},
			"any pod of the namespace nope | any port | 0  | p0", "open"},
		{"NotIn also takes the namespaces without the label", []string{
			`{podSelector: {}, ingress: [{from: [{namespaceSelector: {matchExpressions: [{key: env, operator: NotIn, values: [dev]}]}}]}]}`},
			"any pod of the namespaces with env not dev (or not set) | any port | 3 kube-system,ops,shop | p0", "open"},
		{"blocks", []string{
			`{podSelector: {}, policyTypes: [Egress], egress: [{to: [{ipBlock: {cidr: 0.0.0.0/0, except: [10.0.0.0/8, 192.168.0.0/16]}}, {ipBlock: {cidr: "2001:db8::/32"}}]}]}`},
			"open", "any IPv4 address (0.0.0.0/0) except 10.0.0.0/8, 192.168.0.0/16 | any port | p0\n2001:db8::/32 | any port | p0"},
		{"ports of ingress, names are of this pod", []string{
			`{podSelector: {}, ingress: [{ports: [{port: http}, {port: http, protocol: UDP}, {port: q, protocol: UDP}, {port: mesh}, {port: gone}, {port: 9000, endPort: 9100}, {port: 1, endPort: 1, protocol: SCTP}, {protocol: UDP}]}]}`},
			"anywhere | http (8080/TCP), http (no UDP port has this name), q (4433/UDP), mesh (15001/TCP), gone (no TCP port has this name), 9000-9100/TCP, 1/SCTP, any UDP port | p0", "open"},
		{"ports of egress, names are of the other pod", []string{
			`{podSelector: {}, policyTypes: [Egress], egress: [{ports: [{port: http}]}]}`}, "open", "anywhere | the TCP port named http there | p0"},
		{"the same thing twice is listed once", []string{
			`{podSelector: {}, ingress: [{from: [{podSelector: {}}], ports: [{port: 80}]}]}`,
			`{podSelector: {}, ingress: [{from: [{podSelector: {}}], ports: [{port: 80}]}, {from: [{podSelector: {}}], ports: [{port: 81}]}]}`},
			"any pod of the same namespace (shop) | 80/TCP | 2 api-1,web-1 | p0,p1\nany pod of the same namespace (shop) | 81/TCP | 2 api-1,web-1 | p1", "open"},
	} {
		var all []netv1.NetworkPolicy
		for i, p := range c.policies {
			all = append(all, netpol(t, fmt.Sprintf("p%d", i), p))
		}
		ps, broken := policiesSelecting(all, "shop", map[string]string{"app": "web"})
		if len(broken) > 0 {
			t.Errorf("%s: broken %v", c.name, broken)
		}
		w := netWorldFixture()
		if got := sideText(evalSide("shop", &spec, ps, false, w)); got != c.in {
			t.Errorf("%s: in\n%s\nwant\n%s", c.name, got, c.in)
		}
		if got := sideText(evalSide("shop", &spec, ps, true, w)); got != c.out {
			t.Errorf("%s: out\n%s\nwant\n%s", c.name, got, c.out)
		}
	}
}

func TestPolicySelection(t *testing.T) {
	other := netpol(t, "other", `{podSelector: {}}`)
	other.Namespace = "ops"
	bad := netpol(t, "bad", `{podSelector: {matchExpressions: [{key: a, operator: Nope}]}}`)
	ps, broken := policiesSelecting([]netv1.NetworkPolicy{other, bad, netpol(t, "z", `{}`), netpol(t, "a", `{}`)}, "shop", nil)
	if len(ps) != 2 || ps[0].Name != "a" || !slices.Equal(broken, []string{"bad"}) {
		t.Errorf("selected %v, broken %v", ps, broken)
	}
	if ok, _ := selects(nil, nil); ok {
		t.Error("a nil selector matches")
	}
}

func TestPeerMatchUnknown(t *testing.T) {
	peer := netpol(t, "p", `{ingress: [{from: [{podSelector: {matchLabels: {app: prom}}, namespaceSelector: {matchLabels: {team: b}}}]}]}`).Spec.Ingress[0].From[0]
	w := netWorldFixture()
	if m := w.match("shop", peer); m.Total != 1 || m.HostNet != 1 || m.Unknown != "" {
		t.Errorf("match %+v", m)
	}
	w.podErrs = map[string]string{"ops": "forbidden"}
	if m := w.match("shop", peer); !strings.Contains(m.Unknown, "forbidden") {
		t.Errorf("pods refused: %+v", m)
	}
	w.namespaces, w.nsErr = nil, "no namespaces"
	if m := w.match("shop", peer); !strings.Contains(m.Unknown, "no namespaces") {
		t.Errorf("namespaces refused: %+v", m)
	}
	// its own namespace needs no list of them
	if m := w.match("shop", netv1.NetworkPolicyPeer{PodSelector: &metav1.LabelSelector{}}); m.Unknown != "" || m.Total != 2 {
		t.Errorf("own namespace: %+v", m)
	}
}

func TestPortsAllow(t *testing.T) {
	dest := netPod("x", "x", "", corev1.ContainerPort{Name: "dns", ContainerPort: 53, Protocol: "UDP"}).Spec
	for _, c := range []struct {
		ports string
		proto corev1.Protocol
		port  int32
		want  bool
	}{
		{`[]`, "SCTP", 5, true},
		{`[{}]`, "TCP", 5, true},
		{`[{}]`, "UDP", 5, false},
		{`[{port: 53}]`, "UDP", 53, false},
		{`[{port: 53, protocol: UDP}]`, "UDP", 53, true},
		{`[{port: 50, endPort: 60, protocol: UDP}]`, "UDP", 60, true},
		{`[{port: 50, endPort: 60, protocol: UDP}]`, "UDP", 61, false},
		{`[{port: 50, endPort: 60, protocol: UDP}]`, "UDP", 49, false},
		{`[{port: dns, protocol: UDP}]`, "UDP", 53, true},
		{`[{port: dns}]`, "TCP", 53, false},
		{`[{port: 80}, {port: 53}]`, "TCP", 53, true},
	} {
		r := netpol(t, "p", `{ingress: [{ports: `+c.ports+`}]}`).Spec.Ingress[0]
		if got := portsAllow(r.Ports, c.proto, c.port, &dest); got != c.want {
			t.Errorf("%s allows %d/%s = %v", c.ports, c.port, c.proto, got)
		}
	}
}

func TestDNSFinding(t *testing.T) {
	dns := netPod("kube-system", "coredns-1", "k8s-app=kube-dns",
		corev1.ContainerPort{Name: "dns", ContainerPort: 53, Protocol: "UDP"}, corev1.ContainerPort{Name: "dns-tcp", ContainerPort: 53, Protocol: "TCP"})
	dns.Status.PodIP, dns.Status.PodIPs = "10.1.0.5", []corev1.PodIP{{IP: "10.1.0.5"}}
	openshift := netPod("openshift-dns", "dns-default-1", "", corev1.ContainerPort{Name: "dns", ContainerPort: 5353, Protocol: "UDP"}, corev1.ContainerPort{Name: "dns-tcp", ContainerPort: 5353, Protocol: "TCP"})
	kubeDNS := netPod("kube-system", "kube-dns-1", "k8s-app=kube-dns",
		corev1.ContainerPort{Name: "dns-local", ContainerPort: 10053, Protocol: "UDP"}, corev1.ContainerPort{Name: "dns-tcp-local", ContainerPort: 10053, Protocol: "TCP"},
		corev1.ContainerPort{Name: "dns", ContainerPort: 53, Protocol: "UDP"}, corev1.ContainerPort{Name: "dns-tcp", ContainerPort: 53, Protocol: "TCP"})
	toDNS := `{to: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: kube-system}}, podSelector: {matchLabels: {k8s-app: kube-dns}}}], ports: `
	both := `[{port: 53, protocol: UDP}, {port: 53}]`
	for _, c := range []struct {
		name, egress string
		servers      []corev1.Pod
		policy       corev1.DNSPolicy
		want         string
	}{
		{"closed", `[]`, []corev1.Pod{dns}, "", "Nothing may go out"},
		{"only the web", `[{ports: [{port: 443}]}]`, []corev1.Pod{dns}, "", "DNS is not allowed"},
		{"only the web, servers not known", `[{ports: [{port: 443}]}]`, nil, "", "DNS is not allowed"},
		{"to the servers", `[` + toDNS + both + `}]`, []corev1.Pod{dns}, "", ""},
		{"to kube-dns, with more ports", `[` + toDNS + both + `}]`, []corev1.Pod{kubeDNS}, "", ""},
		{"by name", `[` + toDNS + `[{port: dns, protocol: UDP}, {port: dns-tcp}]}]`, []corev1.Pod{dns}, "", ""},
		{"UDP only", `[` + toDNS + `[{port: 53, protocol: UDP}]}]`, []corev1.Pod{dns}, "", "DNS is allowed over UDP only"},
		{"the protocol was forgotten", `[` + toDNS + `[{port: 53}]}]`, []corev1.Pod{dns}, "", "DNS is allowed over TCP only"},
		{"to anybody", `[{ports: ` + both + `}]`, []corev1.Pod{dns}, "", ""},
		{"all ports to another namespace", `[{to: [{podSelector: {}}]}]`, []corev1.Pod{dns}, "", "DNS seems not allowed"},
		{"the internet but not the pods", `[{to: [{ipBlock: {cidr: 0.0.0.0/0, except: [10.0.0.0/8]}}]}]`, []corev1.Pod{dns}, "", "DNS seems not allowed"},
		{"a block with the servers", `[{to: [{ipBlock: {cidr: 10.0.0.0/8}}]}]`, []corev1.Pod{dns}, "", ""},
		{"all ports to somebody, servers not known", `[{to: [{podSelector: {}}]}]`, nil, "", ""},
		{"the pod asks other servers", `[{to: [{ipBlock: {cidr: 9.9.9.9/32}}], ports: ` + both + `}]`, []corev1.Pod{dns}, corev1.DNSNone, ""},
		{"servers on another port", `[{ports: ` + both + `}]`, []corev1.Pod{openshift}, "", "DNS seems not allowed"},
		{"the port they have", `[{ports: [{port: 5353}, {port: 5353, protocol: UDP}]}]`, []corev1.Pod{openshift}, "", ""},
	} {
		p := netpol(t, "p", `{policyTypes: [Egress], egress: `+c.egress+`}`)
		_, rules := sideRules([]netv1.NetworkPolicy{p}, true)
		got := ""
		if f := dnsFinding("shop", &corev1.PodSpec{DNSPolicy: c.policy}, rules, c.servers, netWorldFixture()); f != nil {
			got = f.Title
		}
		if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestPortFindings(t *testing.T) {
	spec := netPod("shop", "web", "", corev1.ContainerPort{Name: "http", ContainerPort: 8080}).Spec
	_, rules := sideRules([]netv1.NetworkPolicy{netpol(t, "p",
		`{ingress: [{ports: [{port: 8080}, {port: 80}, {port: 8080, protocol: UDP}, {port: 8000, endPort: 9000}, {port: http}, {port: web}, {}]}, {ports: [{port: 80}, {port: web}]}]}`)}, false)
	got := diagText(policyPortFindings(&spec, rules))
	if strings.Count(got, "port named web") != 1 || !strings.Contains(got, "declared by no container: 80/TCP, 8080/UDP") || strings.Contains(got, "named http") {
		t.Errorf("findings:\n%s", got)
	}
}

func TestTemplateDrift(t *testing.T) {
	ps := []netv1.NetworkPolicy{netpol(t, "all", `{}`), netpol(t, "web", `{podSelector: {matchLabels: {app: web}}}`), netpol(t, "first", `{podSelector: {matchLabels: {idx: "0"}}}`)}
	pods := []corev1.Pod{netPod("shop", "db-1", "app=web idx=1"), netPod("shop", "db-0", "app=web idx=0"), netPod("shop", "db-2", "app=old idx=2")}
	got := diagText(templateDrift(ps, "shop", map[string]string{"app": "web"}, pods))
	if !strings.Contains(got, "1 of its 3 pods is not selected by the policy web") || !strings.Contains(got, "1 of its 3 pods is selected by the policy first") || strings.Contains(got, "policy all") {
		t.Errorf("drift:\n%s", got)
	}
}

func TestOtherPolicySelectors(t *testing.T) {
	lbls, nsl := map[string]string{"app": "web"}, map[string]string{"team": "a"}
	for _, c := range []struct {
		name, spec string
		f          func(map[string]any, string, map[string]string, map[string]string) answer
		want       answer
	}{
		{"cilium all", `{endpointSelector: {}}`, ciliumSelects, yes},
		{"cilium source prefix", `{endpointSelector: {matchLabels: {"k8s:app": web, "any:app": web, "k8s:io.kubernetes.pod.namespace": shop}}}`, ciliumSelects, yes},
		{"cilium other namespace", `{endpointSelector: {matchLabels: {"k8s:io.kubernetes.pod.namespace": ops}}}`, ciliumSelects, no},
		{"cilium expression", `{endpointSelector: {matchExpressions: [{key: app, operator: NotIn, values: [web]}]}}`, ciliumSelects, no},
		{"cilium own labels", `{endpointSelector: {matchLabels: {"k8s:io.cilium.k8s.namespace.labels.team": a}}}`, ciliumSelects, unknown},
		{"cilium reserved", `{endpointSelector: {matchLabels: {"reserved:ingress": ""}}}`, ciliumSelects, unknown},
		{"cilium nodes", `{nodeSelector: {}}`, ciliumSelects, no},
		{"cilium nothing", `{}`, ciliumSelects, unknown},
		{"calico all", `{selector: "all()"}`, calicoSelects, yes},
		{"calico missing", `{}`, calicoSelects, yes},
		{"calico expression", `{selector: "app == 'web'"}`, calicoSelects, unknown},
		{"calico namespaces", `{namespaceSelector: "team == 'x'"}`, calicoSelects, unknown},
		{"admin namespaces", `{subject: {namespaces: {matchLabels: {team: a}}}}`, adminSelects, yes},
		{"admin other namespaces", `{subject: {namespaces: {matchLabels: {team: b}}}}`, adminSelects, no},
		{"admin pods", `{subject: {pods: {namespaceSelector: {}, podSelector: {matchLabels: {app: web}}}}}`, adminSelects, yes},
		{"admin other pods", `{subject: {pods: {namespaceSelector: {}, podSelector: {matchLabels: {app: x}}}}}`, adminSelects, no},
		{"admin nothing", `{}`, adminSelects, unknown},
	} {
		var spec map[string]any
		if err := yaml.Unmarshal([]byte(c.spec), &spec); err != nil {
			t.Fatal(err)
		}
		if got := c.f(spec, "shop", lbls, nsl); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := adminSelects(map[string]any{"subject": map[string]any{"namespaces": map[string]any{}}}, "shop", lbls, nil); got != unknown {
		t.Errorf("labels of the namespace not read: %v", got)
	}
}

func netClient(t *testing.T, objs ...runtime.Object) (*Client, *Catalog, *fake.Clientset) {
	t.Helper()
	cat := &Catalog{All: []Resource{
		{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true},
		{Group: "cilium.io", Version: "v2", Name: "ciliumnetworkpolicies", Kind: "CiliumNetworkPolicy", Namespaced: true},
		{Group: "projectcalico.org", Version: "v3", Name: "networkpolicies", Kind: "NetworkPolicy", Namespaced: true},
		{Group: "crd.projectcalico.org", Version: "v1", Name: "networkpolicies", Kind: "NetworkPolicy", Namespaced: true},
		{Group: "policy.networking.k8s.io", Version: "v1alpha1", Name: "adminnetworkpolicies", Kind: "AdminNetworkPolicy"},
	}}
	kinds := map[schema.GroupVersionResource]string{{Group: "apps", Version: "v1", Resource: "statefulsets"}: "StatefulSetList"}
	for _, r := range cat.All {
		kinds[r.GVR()] = r.Kind + "List"
	}
	var typed []runtime.Object
	for _, o := range objs {
		if _, ok := o.(*unstructured.Unstructured); !ok {
			typed = append(typed, o)
		}
	}
	cs := fake.NewClientset(typed...)
	return &Client{Core: cs, Dyn: dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, kinds, objs...), Perms: &Permissions{}}, cat, cs
}

func custom(apiVersion, kind, ns, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "spec": spec}}
	u.SetName(name)
	u.SetNamespace(ns)
	return u
}

func TestNetworkAccess(t *testing.T) {
	web, dns := netPod("shop", "web-1", "app=web", corev1.ContainerPort{Name: "http", ContainerPort: 8080}), netPod("kube-system", "coredns-1", "k8s-app=kube-dns")
	prom := netPod("ops", "prom-1", "app=prom")
	p := netpol(t, "web", `{podSelector: {matchLabels: {app: web}}, policyTypes: [Ingress, Egress], ingress: [{from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: ops}}, podSelector: {}}], ports: [{port: http}]}], egress: [{ports: [{port: 443}]}]}`)
	nsObj := func(n string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: n, Labels: map[string]string{nsNameLabel: n}}}
	}
	c, cat, cs := netClient(t, &web, &dns, &prom, &p, nsObj("shop"), nsObj("ops"), nsObj("kube-system"),
		custom("cilium.io/v2", "CiliumNetworkPolicy", "shop", "l7", map[string]any{"endpointSelector": map[string]any{}}),
		custom("cilium.io/v2", "CiliumNetworkPolicy", "shop", "api", map[string]any{"endpointSelector": map[string]any{"matchLabels": map[string]any{"app": "api"}}}),
		custom("cilium.io/v2", "CiliumNetworkPolicy", "ops", "elsewhere", map[string]any{"endpointSelector": map[string]any{}}),
		custom("projectcalico.org/v3", "NetworkPolicy", "shop", "knp.default.web", map[string]any{}),
		custom("projectcalico.org/v3", "NetworkPolicy", "shop", "tier.x", map[string]any{"selector": "app == 'web'"}),
		custom("crd.projectcalico.org/v1", "NetworkPolicy", "shop", "tier.x", map[string]any{"selector": "app == 'web'"}),
		custom("policy.networking.k8s.io/v1alpha1", "AdminNetworkPolicy", "", "other-team", map[string]any{"subject": map[string]any{"namespaces": map[string]any{"matchLabels": map[string]any{nsNameLabel: "ops"}}}}),
	)
	pods := cat.All[0]
	a, err := c.NetworkAccess(context.Background(), cat, pods, "shop", "web-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := sideText(a.Ingress); got != "any pod of the namespace ops | http (8080/TCP) | 1 ops/prom-1 | web" {
		t.Errorf("in: %s", got)
	}
	if got := sideText(a.Egress); got != "anywhere | 443/TCP | web" {
		t.Errorf("out: %s", got)
	}
	if got := diagText(a.Findings); !strings.Contains(got, "DNS is not allowed") {
		t.Errorf("findings: %s", got)
	}
	if !a.Incomplete() || len(a.Others) != 3 || !slices.Equal(a.Others[0].Selecting, []string{"l7"}) || a.Others[0].NotIt != 1 ||
		!slices.Equal(a.Others[1].Maybe, []string{"tier.x"}) || a.Others[1].Res.Group != "projectcalico.org" || a.Others[2].Matter() {
		t.Errorf("others = %+v", a.Others)
	}
	if len(a.Unchecked) != 0 {
		t.Errorf("unchecked = %v", a.Unchecked)
	}

	// What may not be read is told.
	for _, res := range []string{"namespaces", "pods"} {
		cs.PrependReactor("list", res, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, fmt.Errorf("%s is forbidden", res)
		})
	}
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("list", "ciliumnetworkpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("cilium is forbidden")
	})
	a, err = c.NetworkAccess(context.Background(), cat, pods, "shop", "web-1")
	if err != nil || a.Err != "" || a.Ingress.Allowed[0].Match.Unknown == "" || a.Others[0].Err == "" || !a.Incomplete() {
		t.Errorf("refused: %+v, %v", a, err)
	}
	a, _ = c.NetworkAccess(context.Background(), nil, pods, "shop", "web-1")
	if len(a.Unchecked) == 0 {
		t.Error("without a catalog the other kinds are not checked: not told")
	}
	cs.PrependReactor("list", "networkpolicies", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("policies forbidden")
	})
	if a, err = c.NetworkAccess(context.Background(), cat, pods, "shop", "web-1"); err != nil || a.Err != "policies forbidden" {
		t.Errorf("policies refused: %+v, %v", a, err)
	}
}

func TestReadPeerPodsIsBounded(t *testing.T) {
	c, _, cs := netClient(t)
	var scopes []string
	cs.PrependReactor("list", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		scopes = append(scopes, a.GetNamespace())
		return true, &corev1.PodList{ListMeta: metav1.ListMeta{Continue: "more"}, Items: make([]corev1.Pod, 500)}, nil
	})
	w := netWorld{namespaces: map[string]map[string]string{}}
	for i := range 40 {
		w.namespaces[fmt.Sprint("n", i)] = map[string]string{}
	}
	_, rules := sideRules([]netv1.NetworkPolicy{netpol(t, "p", `{ingress: [{from: [{podSelector: {}, namespaceSelector: {}}]}]}`)}, false)
	c.readPeerPods(context.Background(), &w, "shop", rules)
	if len(scopes) != maxPeerPods/500 || scopes[0] != "" || !w.partial {
		t.Errorf("%d lists of %q, partial %v", len(scopes), scopes[0], w.partial)
	}
	// whole namespaces need no pods
	scopes, w = nil, netWorld{namespaces: w.namespaces}
	_, rules = sideRules([]netv1.NetworkPolicy{netpol(t, "p", `{ingress: [{from: [{namespaceSelector: {}}]}]}`)}, false)
	if c.readPeerPods(context.Background(), &w, "shop", rules); len(scopes) != 0 {
		t.Errorf("read the pods of %v", scopes)
	}
}
