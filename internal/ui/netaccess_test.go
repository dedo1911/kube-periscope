package ui

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestNetworkAccessKey(t *testing.T) {
	m := testModel(t)
	for _, r := range []kube.Resource{podsRes, deploysRes, jobsResource} {
		n := 0
		for _, a := range actionsFor(m, r, kube.Row{Name: "x", Namespace: "default"}) {
			for _, k := range a.keys {
				if k == "t" {
					n++
				}
			}
		}
		if got := actionKeys(m, r); n != 1 || got["t"] != "network-access" {
			t.Errorf("%s: t → %q, %d actions", r.Kind, got["t"], n)
		}
	}
	if got := actionKeys(m, cronjobsRes); got["t"] != "trigger" {
		t.Errorf("cronjob: t → %q", got["t"])
	}
	if !knownCommand("network-access") {
		t.Error("the action cannot be configured")
	}
}

func TestE2ENetworkAccess(t *testing.T) {
	m := testModel(t)
	labels := map[string]string{"app": "web"}
	pol := &netv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-in"}, Spec: netv1.NetworkPolicySpec{
		Ingress: []netv1.NetworkPolicyIngressRule{{From: []netv1.NetworkPolicyPeer{
			{PodSelector: &metav1.LabelSelector{MatchLabels: labels}}, {PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "gone"}}},
			{IPBlock: &netv1.IPBlock{CIDR: "10.0.0.0/8", Except: []string{"10.9.0.0/16"}}}}}}}}
	dep := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: labels}, Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}}}}
	fakeCluster(t, m, crashingPod("web-1"), dep, pol)
	row := kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}}
	showList(m, podsRes, row)
	press(m, "t")
	d, ok := m.activeTab().(*dashTab)
	if !ok || !strings.HasPrefix(d.dashKey, "netaccess:") {
		t.Fatalf("t opened %T, status %q", m.activeTab(), m.status)
	}
	var text strings.Builder
	for _, l := range d.flat {
		text.WriteString(l.text + "\n")
	}
	for _, want := range []string{"Incoming", "only what is listed below", "Outgoing", "open to everything", "from pods with app=web of the same namespace (default)", "now 1 pod: web-1",
		"no pod matches now", "from 10.0.0.0/8 except 10.9.0.0/16", "on any port", "Network policies that apply to it · 1", "limits incoming", "Flannel"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("lacks %q:\n%s", want, text.String())
		}
	}
	if lines := screen(m); !contains(lines, "Allowed traffic · pod default/web-1") {
		t.Errorf("screen:\n%s", strings.Join(lines, "\n"))
	}
	m.openNetworkAccess(deploysRes, kube.Row{Name: "web", Namespace: "default"})
	d = m.activeTab().(*dashTab)
	d.busy = false
	runCmd(m, d.fetch(m))
	if lines := screen(m); !contains(lines, "Allowed traffic · deployment default/web") || !contains(lines, "only what is listed below") {
		t.Errorf("deployment:\n%s", strings.Join(lines, "\n"))
	}
}

func TestNetworkAccessSections(t *testing.T) {
	cilium := kube.Resource{Group: "cilium.io", Version: "v2", Name: "ciliumnetworkpolicies", Kind: "CiliumNetworkPolicy", Namespaced: true}
	render := func(a *kube.NetworkAccess) string {
		var b strings.Builder
		for _, s := range networkAccessSections(nil, podsRes, "shop", "web", a) {
			b.WriteString(s.title + "\n")
			for _, l := range s.lines {
				b.WriteString(l.text + "\n")
			}
		}
		return b.String()
	}
	got := render(&kube.NetworkAccess{Others: []kube.OtherPolicies{{Res: cilium, Namespace: "shop", Selecting: []string{"l7"}, NotIt: 2}}})
	for _, want := range []string{"incomplete, see the other policies", "CiliumNetworkPolicy (cilium.io) l7  applies to it", "2 that do not apply to it"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	got = render(&kube.NetworkAccess{Err: "policies forbidden", Unchecked: []string{"the DNS servers"}})
	if strings.Contains(got, "open to everything") || strings.Contains(got, "closed") || !strings.Contains(got, "Not checked: the DNS servers") || strings.Count(got, "not known: the network policies could not be read") != 2 {
		t.Errorf("policies refused:\n%s", got)
	}
	got = render(&kube.NetworkAccess{Egress: kube.TrafficSide{Policies: []string{"deny"}}, Ingress: kube.TrafficSide{Policies: []string{"all"}, Open: []string{"all"}}})
	if !strings.Contains(got, "closed: nothing may go out") || !strings.Contains(got, "a rule of all allows it all") {
		t.Errorf("closed and open:\n%s", got)
	}
}
