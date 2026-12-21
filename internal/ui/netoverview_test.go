package ui

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestE2EServiceAndIngressOverview(t *testing.T) {
	m := testModel(t)
	ingRes := kube.Resource{Group: "networking.k8s.io", Version: "v1", Name: "ingresses", Kind: "Ingress", Namespaced: true, Verbs: []string{"get", "list"}}
	class, off := "nginx", false
	svc := &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: corev1.ServiceSpec{Type: "ClusterIP", ClusterIP: "10.0.0.1", Selector: map[string]string{"app": "web"},
			Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromString("http")}}}}
	slice := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-x", Labels: map[string]string{discoveryv1.LabelServiceName: "web"}},
		Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.1.0.1"}, Conditions: discoveryv1.EndpointConditions{Ready: &off}, TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "web-1"}}}}
	to := func(s string) networkingv1.IngressBackend {
		return networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: s, Port: networkingv1.ServiceBackendPort{Number: 80}}}
	}
	ing := &networkingv1.Ingress{TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "site"},
		Spec: networkingv1.IngressSpec{IngressClassName: &class, TLS: []networkingv1.IngressTLS{{SecretName: "site-tls", Hosts: []string{"web.example"}}},
			Rules: []networkingv1.IngressRule{{Host: "web.example", IngressRuleValue: networkingv1.IngressRuleValue{
				HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", Backend: to("web")}, {Path: "/api", Backend: to("gone")}}}}}}}}
	fakeCluster(t, m, crashingPod("web-1"), svc, slice, ing, &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: class}})
	showList(m, ingRes, kube.Row{Name: "site", Namespace: "default", Cells: []string{"site"}})

	// enter opens the overview of any object, unless enter does something else there
	for _, c := range []struct {
		r  kube.Resource
		id string
	}{{ingRes, "overview"}, {kube.Resource{Version: "v1", Name: "configmaps", Kind: "ConfigMap", Namespaced: true}, "overview"},
		{kube.Resource{Version: "v1", Name: "namespaces", Kind: "Namespace"}, "use-namespace"},
		{kube.Resource{Group: "apiextensions.k8s.io", Version: "v1", Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"}, "show-resources"}} {
		if a := findAction(m, c.r, kube.Row{Name: "site", Namespace: "default"}, "enter"); a == nil || a.id != c.id {
			t.Errorf("enter on %s: %v, want %s", c.r.Name, a, c.id)
		}
	}
	press(m, "enter")
	d, ok := m.activeTab().(*dashTab)
	if !ok {
		t.Fatalf("V opened %T", m.activeTab())
	}
	text := func() string { // all of the page, also what does not fit in the screen
		var b strings.Builder
		for _, l := range m.activeTab().(*dashTab).flat {
			b.WriteString(l.text + "\n")
		}
		return b.String()
	}
	for _, want := range []string{"✗ Service gone does not exist", "✗ Service web has no ready endpoints", "✗ Secret site-tls does not exist", "! It has no address yet",
		"Class                  nginx", "Routes · 2", "web.example/    → web:80   no ready endpoints", "web.example/api → gone:80  does not exist", "Certificates"} {
		if !strings.Contains(text(), want) {
			t.Errorf("ingress lacks %q:\n%s", want, text())
		}
	}

	// from the route to its service, and from there to the pod
	d.cursor = -1
	for i, l := range d.flat {
		if strings.Contains(l.text, "web:80") && l.act != nil {
			d.cursor = i
		}
		if strings.Contains(l.text, "gone") && l.act != nil {
			t.Errorf("a missing service can be opened: %q", l.text)
		}
	}
	press(m, "enter")
	d, ok = m.activeTab().(*dashTab)
	if !ok || d.name != "service web" {
		t.Fatalf("the route opened %T", m.activeTab())
	}
	for _, want := range []string{"✗ Container app: keeps crashing", "✗ None of its pods is ready", `✗ Port 80 goes to the port "http", which no container has`,
		"80 → http/TCP", "app=web", "Endpoints · 0 of 1 ready", "web-1  10.1.0.1  not ready · CrashLoopBackOff 0/1"} {
		if !strings.Contains(text(), want) {
			t.Errorf("service lacks %q:\n%s", want, text())
		}
	}
	for i, l := range d.flat {
		if strings.Contains(l.text, "10.1.0.1") {
			d.cursor = i
		}
	}
	press(m, "enter")
	if o, ok := m.activeTab().(*dashTab); !ok || o.name != "pod web-1" {
		t.Errorf("the endpoint opened %T", m.activeTab())
	}
}
