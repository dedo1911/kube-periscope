package kube

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var webLabels = map[string]string{"app": "web"}

func webService(mut ...func(*corev1.Service)) *corev1.Service {
	s := &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, ClusterIP: "10.0.0.1", Selector: webLabels,
			Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(8080)}}}}
	for _, m := range mut {
		m(s)
	}
	return s
}

func webPod(name string, ready bool, mut ...func(*corev1.Pod)) corev1.Pod {
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: webLabels},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 8080}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.1.0.1", Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: ready, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	for _, m := range mut {
		m(&p)
	}
	return p
}

// sliceOf is a slice of a service with the given pods and port name; a name
// that ends with "!" is not ready.
func sliceOf(service, port string, pods ...string) discoveryv1.EndpointSlice {
	sl := discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: service + "-" + port + "x", Labels: map[string]string{discoveryv1.LabelServiceName: service}},
		AddressType: discoveryv1.AddressTypeIPv4, Ports: []discoveryv1.EndpointPort{{Name: &port}}}
	for _, p := range pods {
		n, off := strings.CutSuffix(p, "!")
		ready := !off
		sl.Endpoints = append(sl.Endpoints, discoveryv1.Endpoint{Addresses: []string{"10.1.0." + n[len(n)-1:]},
			Conditions: discoveryv1.EndpointConditions{Ready: &ready, Serving: &ready}, TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: n}})
	}
	return sl
}

func TestDiagnoseService(t *testing.T) {
	now := time.Now()
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("no"))
	ports := func(ps ...corev1.ServicePort) func(*corev1.Service) {
		return func(s *corev1.Service) { s.Spec.Ports = ps }
	}
	declares := func(ps ...corev1.ContainerPort) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.Containers[0].Ports = ps }
	}
	typ := func(t corev1.ServiceType) func(*corev1.Service) {
		return func(s *corev1.Service) { s.Spec.Type = t }
	}
	noSelector := func(s *corev1.Service) { s.Spec.Selector = nil }
	sls := func(s ...discoveryv1.EndpointSlice) []discoveryv1.EndpointSlice { return s }
	pods := func(p ...corev1.Pod) []corev1.Pod { return p }
	named := corev1.ServicePort{Name: "web", Port: 80, TargetPort: intstr.FromString("http")}

	for _, c := range []struct {
		name string
		f    serviceFacts
		want []string // nil: nothing to report
		not  string
	}{
		{name: "healthy", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))}},
		{name: "healthy named port", f: serviceFacts{svc: webService(ports(named)), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "web", "a1"))}},
		{name: "no pod matches", f: serviceFacts{svc: webService()}, want: []string{"E No pod matches its selector | It looks for app=web. Either its pods"}},
		{name: "one label is wrong", f: serviceFacts{svc: webService(func(s *corev1.Service) { s.Spec.Selector = map[string]string{"app": "web", "tier": "front"} }),
			near: pods(webPod("other", true, func(p *corev1.Pod) { p.Labels = map[string]string{"app": "db"} }), webPod("a1", true, func(p *corev1.Pod) { p.Labels = map[string]string{"app": "web", "tier": "back"} }))},
			want: []string{"The pod a1 comes close: it has tier=back, not front."}},
		{name: "only ended pods", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", false, func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }))},
			want: []string{"E All the pods it selects have ended | 1 pod with app=web"}},
		{name: "only ending pods", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true, func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{Time: now} }))},
			want: []string{"E All the pods it selects are ending"}},
		{name: "none ready", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", false), webPod("a2", false)), slices: sls(sliceOf("web", "", "a1!", "a2!"))},
			want: []string{"E None of its pods is ready | It does not answer until one is (2 pods)."}},
		{name: "some not ready", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true), webPod("a2", false)), slices: sls(sliceOf("web", "", "a1", "a2!"))},
			want: []string{"W 1 of 2 pods not ready"}, not: "E "},
		{name: "a rollout replaces a pod", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true), webPod("a2", false, func(p *corev1.Pod) { p.DeletionTimestamp = &metav1.Time{Time: now} })),
			slices: sls(sliceOf("web", "", "a1", "a2!"))}},
		{name: "publishes the not ready", f: serviceFacts{svc: webService(func(s *corev1.Service) { s.Spec.PublishNotReadyAddresses = true }), pods: pods(webPod("a1", false)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"W 1 of 1 pods not ready | They get traffic all the same"}, not: "E "},
		{name: "stale endpoints", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true))}, want: []string{"E Its pods are ready but it has no ready endpoint"}},
		{name: "no such named port", f: serviceFacts{svc: webService(ports(named)), pods: pods(webPod("a1", true, declares(corev1.ContainerPort{Name: "web", ContainerPort: 8080}))), slices: sls(sliceOf("web", "other", "a1"))},
			want: []string{`E Port web (80) goes to the port "http", which no container has | Nothing answers on it. The containers declare web 8080/TCP.`}},
		{name: "a pod lacks the named port", f: serviceFacts{svc: webService(ports(named)), pods: pods(webPod("a1", true), webPod("a2", true, declares())), slices: sls(sliceOf("web", "web", "a1"))},
			want: []string{`W Port web (80) goes to the port "http", which some pods do not have`, "| a2\n"}},
		{name: "named port of a sidecar", f: serviceFacts{svc: webService(ports(named)), pods: pods(webPod("a1", true, declares(), func(p *corev1.Pod) {
			p.Spec.InitContainers = []corev1.Container{{Name: "proxy", RestartPolicy: ptr(corev1.ContainerRestartPolicyAlways), Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 1}}}}
		})), slices: sls(sliceOf("web", "web", "a1"))}},
		{name: "named port of an init container", f: serviceFacts{svc: webService(ports(named)), pods: pods(webPod("a1", true, declares(), func(p *corev1.Pod) {
			p.Spec.InitContainers = []corev1.Container{{Name: "setup", Ports: []corev1.ContainerPort{{Name: "http", ContainerPort: 1}}}}
		})), slices: sls(sliceOf("web", "x", "a1"))}, want: []string{"E Port web (80)", "The containers declare no ports."}},
		{name: "named port, other protocol", f: serviceFacts{svc: webService(ports(corev1.ServicePort{Port: 53, Protocol: "UDP", TargetPort: intstr.FromString("http")})), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{`E Port 53 is UDP, but the port "http" of the containers is TCP`}},
		{name: "number, other protocol", f: serviceFacts{svc: webService(ports(corev1.ServicePort{Port: 53, Protocol: "UDP", TargetPort: intstr.FromInt32(8080)})), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"W Port 53 is UDP, but the containers declare 8080 as TCP"}},
		{name: "number not declared", f: serviceFacts{svc: webService(ports(corev1.ServicePort{Port: 80})), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"W Port 80 goes to 80, which no container declares"}},
		{name: "nothing declared", f: serviceFacts{svc: webService(), pods: pods(webPod("a1", true, declares())), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"I Port 80 goes to 8080, which no container declares"}, not: "W "},
		{name: "headless", f: serviceFacts{svc: webService(func(s *corev1.Service) { s.Spec.ClusterIP = "None" }), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"I Headless: clients must use the port 8080, not 80"}},
		{name: "headless without ports", f: serviceFacts{svc: webService(ports(), func(s *corev1.Service) { s.Spec.ClusterIP = "None" }), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))}},
		{name: "alias", f: serviceFacts{svc: webService(typ(corev1.ServiceTypeExternalName), func(s *corev1.Service) { s.Spec.ExternalName = "db.example.com" })},
			want: []string{"I It is only a DNS alias of db.example.com"}, not: "matches"},
		{name: "alias of an address", f: serviceFacts{svc: webService(typ(corev1.ServiceTypeExternalName), func(s *corev1.Service) { s.Spec.ExternalName = "10.0.0.7" })},
			want: []string{"W Its external name is an address"}},
		{name: "by hand", f: serviceFacts{svc: webService(noSelector), slices: sls(sliceOf("web", "", "a1"))}, want: []string{"I It has no selector"}, not: "E "},
		{name: "by hand, none", f: serviceFacts{svc: webService(noSelector)}, want: []string{"E It has no endpoints"}},
		{name: "by hand, other port name", f: serviceFacts{svc: webService(noSelector, ports(named)), slices: sls(sliceOf("web", "", "a1"))}, want: []string{"E Port web (80) has no ready endpoint"}},
		{name: "by hand, unreadable", f: serviceFacts{svc: webService(noSelector), slicesErr: forbidden}, want: []string{"I Not checked: its endpoints | you may not read this"}, not: "E "},
		{name: "pods unreadable", f: serviceFacts{svc: webService(), podsErr: forbidden, slices: sls(sliceOf("web", "", "a1", "a2!"))},
			want: []string{"I Not checked: its pods", "W 1 of 2 endpoints not ready"}, not: "E "},
		{name: "slices unreadable", f: serviceFacts{svc: webService(), slicesErr: forbidden, pods: pods(webPod("a1", true))}, want: []string{"I Not checked: its endpoints"}, not: "E "},
		{name: "slices unreadable, not ready", f: serviceFacts{svc: webService(), slicesErr: forbidden, pods: pods(webPod("a1", false))}, want: []string{"E None of its pods is ready"}},
		{name: "no address", f: serviceFacts{svc: webService(typ(corev1.ServiceTypeLoadBalancer)), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))},
			want: []string{"W The load balancer has no address yet"}},
		{name: "no address, with the reason", f: serviceFacts{svc: webService(typ(corev1.ServiceTypeLoadBalancer)), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1")),
			events: []corev1.Event{{Type: "Normal", Message: "Ensuring"}, {Type: "Warning", Message: "quota exceeded"}}},
			want: []string{"E The load balancer has no address | quota exceeded"}},
		{name: "with an address", f: serviceFacts{svc: webService(typ(corev1.ServiceTypeLoadBalancer), func(s *corev1.Service) {
			s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "1.2.3.4"}}
		}), pods: pods(webPod("a1", true)), slices: sls(sliceOf("web", "", "a1"))}},
	} {
		checkDiag(t, c.name, diagText(diagnoseService(c.f, now)), c.want, c.not)
	}
}

func checkDiag(t *testing.T, name, got string, want []string, not string) {
	t.Helper()
	if want == nil && got != "" {
		t.Errorf("%s: %s", name, got)
	}
	if not != "" && strings.Contains(got, not) {
		t.Errorf("%s has %q:\n%s", name, not, got)
	}
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s lacks %q:\n%s", name, w, got)
		}
	}
}

func TestServiceEndpoints(t *testing.T) {
	v6 := sliceOf("web", "", "a1")
	v6.Endpoints[0].Addresses = []string{"fd00::1"}
	byHand := discoveryv1.EndpointSlice{Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"192.168.0.9"}}}} // no conditions: ready
	es := serviceEndpoints(serviceFacts{svc: webService(),
		pods:   []corev1.Pod{webPod("a1", true), webPod("a2", false), webPod("a3", false), webPod("done", false, func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded })},
		slices: []discoveryv1.EndpointSlice{sliceOf("web", "", "a1", "a2!"), v6, byHand}})
	var got []string
	for _, e := range es {
		got = append(got, e.Pod+"|"+strings.Join(e.Addresses, ",")+"|"+e.State)
	}
	want := "a2|10.1.0.2|not ready · Running 0/1\na3|10.1.0.1|not an endpoint · Running 0/1\n|192.168.0.9|ready\na1|10.1.0.1,fd00::1|ready"
	if s := strings.Join(got, "\n"); s != want {
		t.Errorf("got:\n%s\nwant:\n%s", s, want)
	}
}

func TestReportOfAService(t *testing.T) {
	svcRes, _ := relCatalog().Find("services")
	crash := func(p *corev1.Pod) {
		p.Status.ContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
		p.Status.ContainerStatuses[0].LastTerminationState = corev1.ContainerState{Terminated: ended(1, "Error", time.Minute, time.Now())}
	}
	a, b, other := webPod("a1", true), webPod("a2", false, crash), sliceOf("other", "", "a1")
	sl := sliceOf("web", "", "a1", "a2!")
	c := relClient(webService(), &a, &b, &sl, &other)
	rep, err := c.Report(context.Background(), svcRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := diagText(rep.Findings)
	checkDiag(t, "one crashes", got, []string{"W 1 of 2 pods not ready", "W Container app: keeps crashing"}, "E ")
	if rep.Service == nil || len(rep.Service.Endpoints) != 2 {
		t.Errorf("service = %+v", rep.Service)
	}

	// nothing answers: the cause is an error; reads that are refused are told
	sl = sliceOf("web", "", "a2!")
	c = relClient(webService(), &b, &sl)
	if rep, err = c.Report(context.Background(), svcRes, "default", "web"); err != nil {
		t.Fatal(err)
	}
	checkDiag(t, "all crash", diagText(rep.Findings), []string{"E Container app: keeps crashing", "E None of its pods is ready"}, "")
	c.Core.(*fake.Clientset).PrependReactor("list", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no"))
	})
	if rep, err = c.Report(context.Background(), svcRes, "default", "web"); err != nil {
		t.Fatal(err)
	}
	checkDiag(t, "refused", diagText(rep.Findings), []string{"I Not checked: its endpoints", "I Not checked: its pods"}, "E ")
}
