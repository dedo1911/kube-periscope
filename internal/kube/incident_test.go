package kube

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

func incidentPod(now time.Time) corev1.Pod {
	return corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-1", UID: "u1", CreationTimestamp: metav1.NewTime(now.Add(-time.Hour)), Labels: map[string]string{"app": "web"},
			Annotations: map[string]string{"note": "annotation-value"}},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app", Image: "web:1", Args: []string{"--arg-value"},
			Env: []corev1.EnvVar{{Name: "MODE", Value: "env-value"}},
			Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{"cpu": resource.MustParse("100m")},
				Limits: corev1.ResourceList{"memory": resource.MustParse("64Mi")}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 7,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error", Message: "boom: token=abc", FinishedAt: metav1.NewTime(now.Add(-time.Minute))}}}}},
	}
}

func asUnstructured(t *testing.T, o any) *unstructured.Unstructured {
	t.Helper()
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
	if err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: m}
}

func podIncident(t *testing.T) *Incident {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	p := incidentPod(now)
	ev := []corev1.Event{{Type: "Warning", Reason: "BackOff", Count: 9, LastTimestamp: metav1.NewTime(now.Add(-30 * time.Second)),
		Message: "Back-off | restarting\nsee https://bob:hunter2@x/", InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web-1"}}}
	return &Incident{At: now, Context: "prod", Version: "v1.31.2", Res: podsTestRes, Report: &ObjectReport{Object: asUnstructured(t, &p), Events: ev,
		Findings: DiagnosePod(&p, ev, nil, now), Pods: []PodReport{{Pod: p, Findings: DiagnosePod(&p, ev, nil, now)}},
		Output: &Output{Pod: "web-1", Container: "app", Previous: true, Lines: []string{"\x1b[31mstarting\x1b[0m", "```", "<b> \x07password=hunter2"}}}}
}

func TestIncidentMarkdownOfAPod(t *testing.T) {
	want := "# Incident report: pod web-1\n" + `
- Object: Pod 'web-1'
- Namespace: 'shop'
- Context: 'prod'
- Time: 2026-03-04 05:06:07 UTC
- Cluster version: 'v1.31.2'
- Created: 2026-03-04 04:06:07 UTC

> 3 likely credentials were replaced with '[REDACTED]'. The search is best effort and can miss some: read the whole report before sharing it.

## Diagnosis

- **Error**: Container app: keeps crashing
  - '7 restarts, the last time: exit code 1: boom: token=[REDACTED], 1m ago'

## Containers

| Container | State | Restarts | Requests | Limits | Image |
| --- | --- | --- | --- | --- | --- |
| 'app' | CrashLoopBackOff (last time: Error, exit code 1) | 7 | cpu 100m | memory 64Mi | 'web:1' |

## Events

| Last seen | Times | Type | Reason | Object | Message |
| --- | --- | --- | --- | --- | --- |
| 2026-03-04 05:05:37 UTC | 9 | Warning | BackOff | 'web-1' | 'Back-off \| restarting see https://[REDACTED]@x/' |

## Last output of the container that ended badly

Container 'app' of pod 'web-1', the run before the current one, the last 3 lines:

''''text
starting
'''
<b> password=[REDACTED]
''''
`
	want = strings.ReplaceAll(want, "'", "`")
	in := podIncident(t)
	if got := in.Markdown(true); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	// without the logs nothing of the container's own words is left
	got := in.Markdown(false)
	for _, gone := range []string{"\nstarting", "boom", "<b>"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q is in the report without logs:\n%s", gone, got)
		}
	}
	for _, want := range []string{"exit code 1 (message of the container left out), 1m ago", "left out of this report", "> 1 likely credential was"} {
		if !strings.Contains(got, want) {
			t.Errorf("without logs: lacks %q:\n%s", want, got)
		}
	}
}

func TestIncidentBounds(t *testing.T) {
	in := podIncident(t)
	rep := in.Report
	rep.Output.Lines = nil
	for i := range 80 {
		rep.Output.Lines = append(rep.Output.Lines, fmt.Sprintf("line %02d", i))
	}
	rep.Output.Lines[79] = strings.Repeat("x", 5000)
	rep.Events = slicesOf(rep.Events[0], 33)
	rep.Findings = slicesOf(Finding{Title: "bad", Detail: strings.Repeat("y", 1500), Pods: []string{"1", "2", "3", "4", "5", "6", "7"}}, 40)
	got := in.Markdown(true)
	for _, want := range []string{"the last 50 lines", "line 30\n", "…and 13 more.", "…and 10 more.", "`5` and 2 more"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(got, "line 29") || strings.Contains(got, strings.Repeat("x", 1001)) || strings.Contains(got, strings.Repeat("y", 601)) || strings.Count(got, "BackOff |") != 20 {
		t.Errorf("not bounded:\n%s", got)
	}

	in.Res, rep.MorePods = deployRes, 5
	rep.Pods = slicesOf(rep.Pods[0], 25)
	if got = in.Markdown(true); !strings.Contains(got, "## Pods (30)") || !strings.Contains(got, "…and 10 more.") || !strings.Contains(got, "…and 5 more, and those of 5 pods that were not looked at.") {
		t.Errorf("pods:\n%s", got)
	}
}

func slicesOf[T any](v T, n int) []T {
	out := make([]T, n)
	for i := range out {
		out[i] = v
	}
	return out
}

// Whatever a message holds, it stays in its cell or its block.
func TestIncidentMarkdownIsSafe(t *testing.T) {
	odd := []string{"a|b", `a\|b`, `a\\|b|`, "a`b``c", "`", "x\r\ny\u2028z\u0085w", "<img src=x onerror=1>", "@team #12 [x](http://y) *b* _i_", "\x1b]0;title\x07t", "\u202eevil", "\xff\xfe", "# h", strings.Repeat("`", 7)}
	// a pipe ends a cell unless an odd number of backslashes is before it
	cells := func(row string) int {
		n, slashes := 0, 0
		for _, r := range row {
			if r == '|' && slashes%2 == 0 {
				n++
			}
			if r == '\\' {
				slashes++
			} else {
				slashes = 0
			}
		}
		return n - 1
	}
	for _, s := range odd {
		in := podIncident(t)
		in.Report.Events[0].Message, in.Report.Events[0].Reason = s, s
		in.Report.Findings = []Finding{{Title: s, Detail: s}}
		in.Report.Output.Lines = strings.Split(s+"\nlast", "\n")
		got := in.Markdown(true)
		for _, l := range strings.Split(got, "\n") {
			if strings.HasPrefix(l, "| 2026") && cells(l) != 6 {
				t.Errorf("%q: %d cells in %q", s, cells(l), l)
			}
			if strings.HasPrefix(l, "- **Error**: ") && regexp.MustCompile(`(^|[^\\])[<\x60\[]|@team|#12`).MatchString(strings.TrimPrefix(l, "- **Error**: ")) {
				t.Errorf("%q is not escaped in %q", s, l)
			}
		}
		if i := strings.IndexFunc(got, func(r rune) bool { return r < 0x20 && r != '\n' || r == 0x7f || r >= 0x80 && r < 0xa0 || r == 0x202e }); i >= 0 {
			t.Errorf("%q: control character in %q", s, got[i:min(i+20, len(got))])
		}
		_, block, _ := strings.Cut(got, "lines:\n\n")
		if block == "" {
			_, block, _ = strings.Cut(got, "line:\n\n")
		}
		fence, _, _ := strings.Cut(block, "text\n")
		if len(fence) < 3 || strings.Count(block, fence) != 2 || !strings.HasSuffix(block, "last\n"+fence+"\n") {
			t.Errorf("%q: fence %q of %q", s, fence, block)
		}
	}
}

func forbidden(string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "", errors.New(`User "alice" cannot read it`))
}

func TestIncidentOfAWorkload(t *testing.T) {
	now := time.Now()
	lbl := map[string]string{"app": "web"}
	p := incidentPod(now)
	p.Labels["pod-template-hash"], p.OwnerReferences = "2", ctrlRef("ReplicaSet", "web-2", "rs2")
	tmpl := func(image, secret, note string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: lbl, Annotations: map[string]string{"note": note}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image, Args: []string{secret}, Env: []corev1.EnvVar{{Name: "MODE", Value: secret}}}}}}
	}
	sel := &metav1.LabelSelector{MatchLabels: lbl}
	dep := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", UID: "d", Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}},
		Spec:       appsv1.DeploymentSpec{Selector: sel, Template: tmpl("web:2", "new-value", "new-note")}}
	rs := func(n, image, v, note string, ago time.Duration) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-" + n, UID: "rs" + "2", Labels: lbl, CreationTimestamp: metav1.NewTime(now.Add(-ago)),
			Annotations: map[string]string{"deployment.kubernetes.io/revision": n, "kubernetes.io/change-cause": "cause-value " + n}, OwnerReferences: ctrlRef("Deployment", "web", "d")},
			Spec: appsv1.ReplicaSetSpec{Selector: sel, Template: tmpl(image, v, note)}}
	}
	c := relClient(dep, rs("1", "web:1", "old-value", "old-note", time.Hour), rs("2", "web:2", "new-value", "new-note", 10*time.Minute), &p)
	cs := c.Core.(*fake.Clientset)
	var asked int64
	cs.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "log" {
			return false, nil, nil
		}
		asked = *a.(k8stesting.GenericAction).GetValue().(*corev1.PodLogOptions).TailLines
		return true, &runtime.Unknown{Raw: []byte("calling https://api.prod.example:6443/x\nAuthorization: Bearer abcdef123456\n")}, nil
	})
	c.Config = &rest.Config{Host: "https://api.prod.example:6443"}
	c.Context, c.user, c.ReadOnly = "alice@prod", "alice", true

	in, err := c.Incident(context.Background(), deployRes, "shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := in.Markdown(true)
	for _, want := range []string{"# Incident report: deployment web", "- Context: `prod`", "keeps crashing (1 pod: `web-1`)", "## What changed", "Revision 2 of deployment `web`: rolled out 10m before the report",
		"- `image of app: web:1 → web:2`", "MODE changed", "## Pods (1)", "| `web-1` | `app` | CrashLoopBackOff", "calling https://[API server]/x", "Authorization: [REDACTED]"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{"alice", "api.prod.example", "new-value", "old-value", "env-value", "arg-value", "annotation-value", "-note", "cause-value", "abcdef123456", "## Not read"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q is in the report:\n%s", gone, got)
		}
	}
	if asked != incidentLines {
		t.Errorf("%d lines of log asked", asked)
	}

	// what cannot be read is said, without the words of the errors
	for _, r := range []string{"events", "replicasets"} {
		cs.PrependReactor("list", r, func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, forbidden(r) })
	}
	cs.PrependReactor("get", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, &http.MaxBytesError{}
	})
	if in, err = c.Incident(context.Background(), deployRes, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	got = in.Markdown(true)
	for _, want := range []string{"## Not read", "- the events: you may not read this", "- the events of the pods: you may not read this", "- the rollout history: you may not read this",
		"- the last output of the container that ended badly: the connection to the cluster failed", "They could not be read: you may not read this."} {
		if !strings.Contains(got, want) {
			t.Errorf("failed reads: lacks %q:\n%s", want, got)
		}
	}
	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, forbidden("pods") })
	if in, err = c.Incident(context.Background(), deployRes, "shop", "web"); err != nil {
		t.Fatal(err)
	}
	got = in.Markdown(true)
	for _, want := range []string{"They could not be read.", "Nothing wrong was found in what could be read", "## Containers (as configured)", "- the pods and what is behind the object: you may not read this"} {
		if !strings.Contains(got, want) {
			t.Errorf("no pods: lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "alice") {
		t.Errorf("the user is in the report:\n%s", got)
	}
	if _, err := c.Incident(context.Background(), deployRes, "shop", "gone"); !apierrors.IsNotFound(err) {
		t.Errorf("a missing object: %v", err)
	}
}

func TestIncidentOfTheNetwork(t *testing.T) {
	now := time.Now()
	obj := asUnstructured(t, &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "site"}})
	in := &Incident{At: now, Res: Resource{Group: "networking.k8s.io", Name: "ingresses", Kind: "Ingress"}, Report: &ObjectReport{Object: obj, Ingress: &IngressReport{
		Class:  "from-annotation",
		Routes: []IngressRoute{{Host: "a.example", Path: "/", Service: "web", Port: "80", State: "no ready endpoints"}, {Target: "nothing", State: "no backend"}},
		Certs:  []IngressCert{{Secret: "tls", Hosts: []string{"a.example"}, State: "expired", Until: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}},
	}}}
	got := in.Markdown(true)
	for _, want := range []string{"set with the old annotation", "| `a.example/` | `web:80` | no ready endpoints |", "| `default backend` | `nothing` | no backend |",
		"| `tls` | expired | 2026-01-02 00:00:00 UTC | `a.example` |  |", "- Cluster version: not read"} {
		if !strings.Contains(got, want) {
			t.Errorf("ingress lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "from-annotation") {
		t.Error("the value of an annotation is in the report")
	}

	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"}, Spec: corev1.ServiceSpec{Type: "ClusterIP", Selector: map[string]string{"app": "web"},
		Ports: []corev1.ServicePort{{Name: "http", Port: 80}}}}
	in = &Incident{At: now, Res: Resource{Version: "v1", Name: "services", Kind: "Service"}, Report: &ObjectReport{Object: asUnstructured(t, svc), Service: &ServiceReport{Service: svc,
		Endpoints: []Endpoint{{Pod: "web-1", Addresses: []string{"10.1.0.1"}, State: "not ready · CrashLoopBackOff 0/1"}}}}}
	got = in.Markdown(true)
	for _, want := range []string{"- Ports: `Port http (80)`", "- Selector: `app=web`", "| `web-1` | `10.1.0.1` | not ready · CrashLoopBackOff 0/1 |"} {
		if !strings.Contains(got, want) {
			t.Errorf("service lacks %q:\n%s", want, got)
		}
	}

	// the data of a secret is never looked at
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "db"}, Data: map[string][]byte{"k": []byte("secret-data")}, StringData: map[string]string{"j": "secret-data"}}
	in = &Incident{At: now, Res: Resource{Version: "v1", Name: "secrets", Kind: "Secret"}, Report: &ObjectReport{Object: asUnstructured(t, sec)}}
	if got = in.Markdown(true); strings.Contains(got, "secret-data") || strings.Contains(got, "c2VjcmV0LWRhdGE") || !strings.Contains(got, "Nothing wrong was found.") {
		t.Errorf("secret:\n%s", got)
	}
}

func TestContextLabel(t *testing.T) {
	for _, tc := range [][4]string{
		{"prod", "admin", "https://1.2.3.4", "prod"},
		{"kubernetes-admin@kubernetes", "kubernetes-admin", "https://1.2.3.4", "kubernetes"},
		{"shop/api-prod-example:6443/alice", "alice/api-prod-example:6443", "https://api.prod.example:6443", "shop/[API server]"},
		{"default", "default", "https://127.0.0.1:6443", "default"},
		{"10.0.0.1", "x", "https://10.0.0.1:6443", "[API server]"},
	} {
		c := &Client{Context: tc[0], user: tc[1], Config: &rest.Config{Host: tc[2]}}
		if got := c.contextLabel(c.identity()); got != tc[3] {
			t.Errorf("%s: %q, want %q", tc[0], got, tc[3])
		}
	}
	hide := (&Client{user: "alice", Config: &rest.Config{Host: "https://10.0.0.1:6443"}}).identity()
	if got := hide(`User "alice" at 10.0.0.1:6443, 10.0.0.1. not 10.0.0.12 nor 110.0.0.1`); got != `User "[user]" at [API server], [API server]. not 10.0.0.12 nor 110.0.0.1` {
		t.Error(got)
	}
	hide = (&Client{Config: &rest.Config{Host: "https://127.0.0.1:6443"}}).identity()
	if got := hide("dial 127.0.0.1:8080 and 127.0.0.1:6443"); got != "dial 127.0.0.1:8080 and [API server]" {
		t.Error(got)
	}
}

// The errors of the connection name the API server and the machine of the user.
func TestIncidentHidesTheErrorsOfTheConnection(t *testing.T) {
	broken := &url.Error{Op: "Get", URL: "https://api.prod.example:6443/apis/x", Err: &net.OpError{Op: "read", Net: "tcp",
		Source: &net.TCPAddr{IP: net.ParseIP("192.168.1.23"), Port: 50123}, Addr: &net.TCPAddr{IP: net.ParseIP("203.0.113.5"), Port: 6443}, Err: errors.New("connection reset by peer")}}
	class := "nginx"
	svc := &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web"},
		Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "web"}, Ports: []corev1.ServicePort{{Port: 80}}}}
	ing := &networkingv1.Ingress{TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"}, ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "site"},
		Spec: networkingv1.IngressSpec{IngressClassName: &class, TLS: []networkingv1.IngressTLS{{SecretName: "tls"}},
			DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "web", Port: networkingv1.ServiceBackendPort{Number: 80}}}}}
	p := incidentPod(time.Now())
	c := relClient(svc, ing, &p)
	fail := func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, broken }
	for _, r := range []string{"endpointslices", "events", "secrets", "ingressclasses", "pods"} {
		c.Core.(*fake.Clientset).PrependReactor("*", r, fail)
	}
	for _, r := range []Resource{
		{Version: "v1", Name: "services", Kind: "Service", Namespaced: true},
		{Group: "networking.k8s.io", Version: "v1", Name: "ingresses", Kind: "Ingress", Namespaced: true},
		podsTestRes,
	} {
		name := map[string]string{"services": "web", "ingresses": "site", "pods": "web-1"}[r.Name]
		in, err := c.Incident(context.Background(), r, "shop", name)
		if err != nil {
			t.Fatal(err)
		}
		got := in.Markdown(true)
		if !strings.Contains(got, "the connection to the cluster failed") {
			t.Errorf("%s: does not say what failed:\n%s", r.Name, got)
		}
		for _, gone := range []string{"192.168.1.23", "203.0.113.5", "api.prod", "6443", "reset by peer"} {
			if strings.Contains(got, gone) {
				t.Errorf("%s: %q is in the report:\n%s", r.Name, gone, got)
			}
		}
		if r.Name == "services" && (!strings.Contains(got, "## Endpoints\n\nThey could not be read: the connection") || strings.Contains(got, "None.")) {
			t.Errorf("unread endpoints:\n%s", got)
		}
		if !strings.Contains(got, "## Events\n\nThey could not be read: the connection") {
			t.Errorf("%s: unread events:\n%s", r.Name, got)
		}
	}
}

func TestIncidentWithoutLogsLeavesProbesOut(t *testing.T) {
	for _, msg := range []string{
		"Readiness probe failed: customer 4711\nOUTPUT of it",
		"Liveness probe errored: rpc error: OUTPUT 4711",
		"Startup probe errored and resulted in unknown state: OUTPUT 4711",
		`Exec lifecycle hook ([/x]) for Container "app" failed - error: command '/x' exited with 1: , message: "OUTPUT 4711"`,
	} {
		in := podIncident(t)
		p := in.Report.Pods[0].Pod
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		ev := []corev1.Event{{Type: "Warning", Reason: "Unhealthy", LastTimestamp: metav1.NewTime(in.At), Message: msg,
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web-1", FieldPath: "spec.containers{app}"}}}
		in.Report.Events, in.Report.Output, in.Report.Findings = ev, nil, DiagnosePod(&p, ev, nil, in.At)
		if got := in.Markdown(false); strings.Contains(got, "OUTPUT") || strings.Contains(got, "4711") || strings.Count(got, "(output left out)") != 2 {
			t.Errorf("%q:\n%s", msg, got)
		}
		if got := in.Markdown(true); strings.Count(got, "OUTPUT") != 2 {
			t.Errorf("%q, with the logs:\n%s", msg, got)
		}
	}
}

func TestIncidentKeepsOurOwnWords(t *testing.T) {
	in := podIncident(t)
	in.Report.Findings = []Finding{
		{Title: "Container api-token: keeps crashing", Detail: "3 restarts, the last time: exit code 1, 2m ago"},
		{Title: "Container db-password: the image reg.example/api-token:v1 cannot be pulled"},
		{Title: "Container api-token: password=hunter2"},
		{Title: "Ready is False: password=hunter3"},
	}
	in.Report.Unread = []Unread{{What: "Secret api-token, which the pod needs", Err: forbidden("")}}
	in.Unread = []string{"Secret api-token, which the pod needs: you may not read this"}
	in.Changes = &Changes{Res: deployRes, Name: "web", Previous: &Revision{Number: 1}, Current: Revision{Number: 2}, Diff: []string{"image of api-token: web:1 → web:2"},
		Stale: []string{"secret api-token was updated 5m ago, after the pod started: the old values may still be in use"}}
	got := in.Markdown(true)
	for _, want := range []string{"Container api-token: keeps crashing", "Container db-password: the image reg.example/api-token:v1 cannot be pulled", `Container api-token: password=\[REDACTED\]`,
		"`image of api-token: web:1 → web:2`", "secret api-token was updated 5m ago, after", "- Secret api-token, which the pod needs: you may not read this"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hunter") {
		t.Errorf("a credential is in a title:\n%s", got)
	}
}
