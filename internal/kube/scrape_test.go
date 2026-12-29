package kube

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
)

var (
	scrapePods = Resource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true}
	scrapeSvcs = Resource{Version: "v1", Name: "services", Kind: "Service", Namespaced: true}
	svcMonitor = Resource{Group: promOperatorGroup, Version: "v1", Name: "servicemonitors", Kind: "ServiceMonitor", Namespaced: true}
	podMonitor = Resource{Group: promOperatorGroup, Version: "v1", Name: "podmonitors", Kind: "PodMonitor", Namespaced: true}
)

func scrapePod(ns, name string, lbls map[string]string, ports ...corev1.ContainerPort) *corev1.Pod {
	return &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Ports: ports}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
}

func scrapeSvc(ns, name string, lbls, sel map[string]string, ports ...corev1.ServicePort) *corev1.Service {
	return &corev1.Service{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"}, ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: lbls},
		Spec: corev1.ServiceSpec{Selector: sel, Ports: ports}}
}

func promObject(kind, ns, name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": promOperatorGroup + "/v1", "kind": kind,
		"metadata": map[string]any{"namespace": ns, "name": name}, "spec": spec}}
}

func scrapeClient(objs ...runtime.Object) (*Client, *Catalog) {
	kinds := map[schema.GroupVersionResource]string{}
	cat := &Catalog{All: []Resource{scrapePods, scrapeSvcs, svcMonitor, podMonitor}}
	for _, r := range cat.All {
		kinds[r.GVR()] = r.Kind + "List"
	}
	var typed []runtime.Object
	for _, o := range objs {
		if _, ok := o.(*unstructured.Unstructured); !ok {
			typed = append(typed, o)
		}
	}
	return &Client{Core: fake.NewClientset(typed...), Dyn: dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, kinds, objs...)}, cat
}

func endpointTexts(ts *MetricsTargets) []string {
	var out []string
	for _, e := range ts.Endpoints {
		s := e.Key() + " | " + e.Source
		if e.Auth != "" {
			s += " | " + e.Auth
		}
		out = append(out, s)
	}
	return out
}

func checkTargets(t *testing.T, c *Client, cat *Catalog, r Resource, ns, name string, want []string, note string) {
	t.Helper()
	ts, err := c.MetricsEndpoints(t.Context(), cat, r, ns, name)
	if err != nil {
		t.Fatalf("%s %s: %v", r.Kind, name, err)
	}
	if got := endpointTexts(ts); !slices.Equal(got, want) {
		t.Errorf("%s %s:\n got %q\nwant %q", r.Kind, name, got, want)
	}
	if notes := strings.Join(ts.Notes, "\n"); note == "" && notes != "" || !strings.Contains(notes, note) {
		t.Errorf("%s %s: notes %q, want %q", r.Kind, name, notes, note)
	}
}

func TestMetricsEndpointsOfMonitors(t *testing.T) {
	web := map[string]string{"app": "web"}
	ended := scrapePod("shop", "web-0", web, corev1.ContainerPort{Name: "http", ContainerPort: 8080})
	ended.Status.Phase = corev1.PodSucceeded
	c, cat := scrapeClient(ended,
		scrapePod("shop", "web-1", web, corev1.ContainerPort{Name: "http", ContainerPort: 8080}),
		scrapePod("shop", "web-2", web, corev1.ContainerPort{Name: "http", ContainerPort: 8081}),
		scrapePod("shop", "other", nil),
		scrapeSvc("shop", "web", web, web, corev1.ServicePort{Name: "web", Port: 80, TargetPort: intstr.FromString("http")}),
		scrapeSvc("shop", "idle", map[string]string{"app": "idle"}, map[string]string{"app": "idle"}, corev1.ServicePort{Name: "web", Port: 80}),
		promObject("ServiceMonitor", "mon", "web", map[string]any{
			"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}}, "namespaceSelector": map[string]any{"matchNames": []any{"shop"}},
			"endpoints": []any{map[string]any{"port": "web", "path": "/m", "scheme": "HTTPS", "bearerTokenSecret": map[string]any{"name": "s", "key": "t"},
				"params": map[string]any{"format": []any{"text"}}}, map[string]any{"port": "admin"}}}),
		promObject("ServiceMonitor", "mon", "own", map[string]any{"selector": map[string]any{}, "endpoints": []any{map[string]any{"port": "web"}}}),
		promObject("ServiceMonitor", "shop", "idle", map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "idle"}},
			"endpoints": []any{map[string]any{"port": "web", "bearerTokenSecret": map[string]any{"key": ""}}}}),
		promObject("PodMonitor", "shop", "pods", map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
			"podMetricsEndpoints": []any{map[string]any{"portNumber": int64(8081)}, map[string]any{"targetPort": "http"}}}),
	)
	sm := "ServiceMonitor mon/web | a token"
	checkTargets(t, c, cat, svcMonitor, "mon", "web", []string{
		"shop/web-1 https :8080/m?format=text | " + sm, "shop/web-2 https :8081/m?format=text | " + sm,
	}, "service shop/web has no port named admin: it has web")
	checkTargets(t, c, cat, svcMonitor, "mon", "own", nil, "no service with any label in namespace mon")
	checkTargets(t, c, cat, svcMonitor, "shop", "idle", nil, "service shop/idle selects no running pod")
	pm := "PodMonitor shop/pods"
	checkTargets(t, c, cat, podMonitor, "shop", "pods", []string{
		"shop/web-1 :8080/metrics | " + pm, "shop/web-2 :8081/metrics | " + pm,
	}, "pod shop/web-1 declares no port 8081: it has http (8080)")
	// from the other side: the monitors of the pod and of its service
	want := []string{"shop/web-2 https :8081/m?format=text | " + sm, "shop/web-2 :8081/metrics | " + pm}
	checkTargets(t, c, cat, scrapePods, "shop", "web-2", want, "no port named admin")
	checkTargets(t, c, cat, scrapeSvcs, "shop", "web", append([]string{
		"shop/web-1 https :8080/m?format=text | " + sm, "shop/web-1 :8080/metrics | " + pm}, want...), "no port named admin")
	checkTargets(t, c, cat, scrapePods, "shop", "web-0", nil, "none of its 1 pod is running")
}

func TestMetricsEndpointsWithoutMonitors(t *testing.T) {
	lb := map[string]string{"app": "a"}
	annotated := scrapePod("x", "annotated", nil, corev1.ContainerPort{Name: "metrics", ContainerPort: 1})
	annotated.Annotations = map[string]string{"prometheus.io/scrape": "true", "prometheus.io/port": "9102", "prometheus.io/path": "/p?a=b"}
	bad := scrapePod("x", "bad", nil)
	bad.Annotations = map[string]string{"prometheus.io/scrape": "true", "prometheus.io/port": "http"}
	c, _ := scrapeClient(annotated, bad,
		scrapePod("x", "named", nil, corev1.ContainerPort{Name: "http", ContainerPort: 80}, corev1.ContainerPort{Name: "http-metrics", ContainerPort: 9090}),
		scrapePod("x", "behind", lb), scrapePod("x", "nothing", nil, corev1.ContainerPort{ContainerPort: 80}),
		scrapeSvc("x", "a", nil, lb, corev1.ServicePort{Name: "metrics", Port: 9000, TargetPort: intstr.FromInt32(9001)}))
	for name, want := range map[string]string{
		"annotated": "x/annotated :9102/p?a=b | annotations of the pod",
		"named":     "x/named :9090/metrics | port http-metrics",
		"behind":    "x/behind :9001/metrics | port metrics of service a",
	} {
		checkTargets(t, c, nil, scrapePods, "x", name, []string{want}, "")
	}
	checkTargets(t, c, nil, scrapePods, "x", "nothing", nil, "")
	checkTargets(t, c, nil, scrapePods, "x", "bad", nil, `"http" is not a port number`)
}

func TestParseMetricsAddress(t *testing.T) {
	for in, want := range map[string]string{
		"8080": ":8080/metrics", " 8080/m ": ":8080/m", ":80/a?b=c": ":80/a?b=c", "https:8443/metrics": "https :8443/metrics", "http 80": ":80/metrics", "80/": ":80/",
	} {
		if e, err := ParseMetricsAddress(in); err != nil || e.Address() != want {
			t.Errorf("%q = %q, %v", in, e.Address(), err)
		}
	}
	for _, in := range []string{"", "metrics", "0", "70000", "https://host:80/x"} {
		if _, err := ParseMetricsAddress(in); err == nil {
			t.Errorf("%q is accepted", in)
		}
	}
}

func TestScrapeThroughAPIServer(t *testing.T) {
	status := func(w http.ResponseWriter, code int, msg string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":%q,"code":%d}`, msg, code)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Accept"), "text/plain") {
			t.Errorf("Accept %q", r.Header.Get("Accept"))
		}
		switch r.URL.Path {
		case "/api/v1/namespaces/x/pods/https:p:8443/proxy/m":
			fmt.Fprint(w, "up 1 "+r.URL.RawQuery)
		case "/api/v1/namespaces/x/pods/http:p:80/proxy/auth":
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
		case "/api/v1/namespaces/x/pods/http:p:80/proxy/broken":
			http.Error(w, "collector failed", http.StatusInternalServerError)
		case "/api/v1/namespaces/x/pods/http:p:80/proxy/down":
			status(w, http.StatusServiceUnavailable, "error trying to reach service: connection refused")
		case "/api/v1/namespaces/x/pods/http:p:80/proxy/rbac":
			status(w, http.StatusForbidden, `pods "http:p:80" is forbidden: cannot get resource "pods/proxy"`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{Core: cs}
	body, forwarded, err := c.Scrape(t.Context(), MetricsEndpoint{Namespace: "x", Pod: "p", Port: 8443, Scheme: "https", Path: "/m", Params: map[string][]string{"a": {"1", "2"}}}, false)
	if err != nil || forwarded {
		t.Fatal(forwarded, err)
	}
	raw, _ := io.ReadAll(body)
	body.Close()
	if string(raw) != "up 1 a=1&a=2" {
		t.Errorf("body %q", raw)
	}
	for path, want := range map[string]struct {
		text   string
		answer bool // of the endpoint: a port-forward would not help
	}{
		"/auth": {"not supported yet", true}, "/broken": {"HTTP 500: collector failed", true}, "/none": {"nothing at /none", true},
		"/down": {"connection refused", false}, "/rbac": {"pods/proxy", false},
	} {
		_, _, err := c.Scrape(t.Context(), MetricsEndpoint{Namespace: "x", Pod: "p", Port: 80, Scheme: "http", Path: path}, false)
		if _, answer := err.(errScrape); err == nil || !strings.Contains(err.Error(), want.text) || answer != want.answer {
			t.Errorf("%s: %T %v", path, err, err)
		}
	}
}

func TestGetMetrics(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/m" {
			http.Redirect(w, r, "http://example.invalid/", http.StatusFound)
			return
		}
		fmt.Fprint(w, r.URL.RawQuery)
	}))
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL[strings.LastIndex(srv.URL, ":")+1:], "%d", &port)
	e := MetricsEndpoint{Scheme: "https", Path: "/m", Params: map[string][]string{"a": {"b"}}}
	body, err := getMetrics(t.Context(), e, port)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if raw, _ := io.ReadAll(body); string(raw) != "a=b" {
		t.Errorf("body %q", raw)
	}
	e.Path = "/elsewhere"
	if _, err := getMetrics(t.Context(), e, port); err == nil || !strings.Contains(err.Error(), "302") {
		t.Errorf("a redirect is followed: %v", err)
	}
}
