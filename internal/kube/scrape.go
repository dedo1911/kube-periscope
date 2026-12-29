package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// Where the pods expose their metrics: what the ServiceMonitors and
// PodMonitors say first, then the prometheus.io annotations, then the names
// of the ports.

const (
	promOperatorGroup  = "monitoring.coreos.com"
	defaultMetricsPath = "/metrics"
)

// MetricsEndpoint is an address of a pod that exposes metrics.
type MetricsEndpoint struct {
	Namespace string
	Pod       string
	Port      int32
	Scheme    string // "http" or "https"
	Path      string
	Params    url.Values
	Source    string // what told it: "ServiceMonitor mon/api", "port metrics"
	Auth      string // the credentials that its monitor sends, "" for none
}

// Address is the endpoint without its pod: ":8080/metrics".
func (e MetricsEndpoint) Address() string {
	s := fmt.Sprintf(":%d%s", e.Port, e.Path)
	if e.Scheme == "https" {
		s = "https " + s
	}
	if len(e.Params) > 0 {
		s += "?" + e.Params.Encode()
	}
	return s
}

// Key identifies the endpoint, whatever told it.
func (e MetricsEndpoint) Key() string { return e.Namespace + "/" + e.Pod + " " + e.Address() }

// MetricsPod is a running pod whose metrics were looked for.
type MetricsPod struct {
	Namespace string
	Name      string
	Ports     []int32 // the TCP ports it declares
}

// MetricsTargets are the endpoints of an object.
type MetricsTargets struct {
	Endpoints []MetricsEndpoint
	Pods      []MetricsPod
	Notes     []string // why something is not an endpoint
}

// HasMetricsEndpoints reports whether MetricsEndpoints works on r.
func HasMetricsEndpoints(r Resource) bool {
	switch r.ID() {
	case "pods", "services", "replicationcontrollers", "deployments.apps", "statefulsets.apps", "daemonsets.apps", "replicasets.apps", "jobs.batch":
		return true
	}
	return isMonitor(r)
}

func isMonitor(r Resource) bool {
	return r.Group == promOperatorGroup && (r.Kind == "ServiceMonitor" || r.Kind == "PodMonitor")
}

// monitorSpec is what matters here of a ServiceMonitor or a PodMonitor.
type monitorSpec struct {
	Selector          metav1.LabelSelector `json:"selector"`
	NamespaceSelector struct {
		Any        bool     `json:"any"`
		MatchNames []string `json:"matchNames"`
	} `json:"namespaceSelector"`
	Endpoints           []monitorEndpoint `json:"endpoints"`
	PodMetricsEndpoints []monitorEndpoint `json:"podMetricsEndpoints"`
}

type monitorEndpoint struct {
	Port              string              `json:"port"`
	PortNumber        *int32              `json:"portNumber"`
	TargetPort        *intstr.IntOrString `json:"targetPort"`
	Path              string              `json:"path"`
	Scheme            string              `json:"scheme"`
	Params            map[string][]string `json:"params"`
	BearerTokenFile   string              `json:"bearerTokenFile"`
	BearerTokenSecret *struct {
		Key string `json:"key"`
	} `json:"bearerTokenSecret"`
	Authorization map[string]any `json:"authorization"`
	BasicAuth     map[string]any `json:"basicAuth"`
	OAuth2        map[string]any `json:"oauth2"`
	TLSConfig     *struct {
		CertFile string         `json:"certFile"`
		Cert     map[string]any `json:"cert"`
	} `json:"tlsConfig"`
}

// auth names the credentials that Prometheus sends.
func (e monitorEndpoint) auth() string {
	switch {
	case e.BearerTokenFile != "", e.BearerTokenSecret != nil && e.BearerTokenSecret.Key != "", len(e.Authorization) > 0:
		return "a token"
	case len(e.BasicAuth) > 0:
		return "a user and a password"
	case len(e.OAuth2) > 0:
		return "OAuth 2"
	case e.TLSConfig != nil && (e.TLSConfig.CertFile != "" || len(e.TLSConfig.Cert) > 0):
		return "a client certificate"
	}
	return ""
}

type monitor struct {
	kind, ns, name string
	spec           monitorSpec
	sel            labels.Selector
}

func (m *monitor) String() string { return m.kind + " " + m.ns + "/" + m.name }

func parseMonitor(kind string, obj *unstructured.Unstructured) (*monitor, error) {
	m := &monitor{kind: kind, ns: obj.GetNamespace(), name: obj.GetName()}
	raw, err := json.Marshal(obj.Object["spec"])
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &m.spec); err != nil {
		return nil, fmt.Errorf("%s: %w", m, err)
	}
	if m.sel, err = metav1.LabelSelectorAsSelector(&m.spec.Selector); err != nil {
		return nil, fmt.Errorf("%s: %w", m, err)
	}
	return m, nil
}

// namespaces are those it looks into; nil means all.
func (m *monitor) namespaces() []string {
	switch s := m.spec.NamespaceSelector; {
	case s.Any:
		return nil
	case len(s.MatchNames) > 0:
		return s.MatchNames
	}
	return []string{m.ns}
}

func (m *monitor) reaches(ns string) bool {
	l := m.namespaces()
	return l == nil || slices.Contains(l, ns)
}

// scrapeFinder collects endpoints, once each.
type scrapeFinder struct {
	out   MetricsTargets
	seen  map[string]bool
	noted map[string]bool
}

func (f *scrapeFinder) note(format string, args ...any) {
	s := fmt.Sprintf(format, args...)
	if !f.noted[s] {
		f.noted[s] = true
		f.out.Notes = append(f.out.Notes, s)
	}
}

func (f *scrapeFinder) add(p *corev1.Pod, port int32, scheme, path string, params url.Values, source, auth string) {
	e := MetricsEndpoint{Namespace: p.Namespace, Pod: p.Name, Port: port, Scheme: strings.ToLower(scheme), Path: path, Params: params, Source: source, Auth: auth}
	if e.Scheme != "https" {
		e.Scheme = "http"
	}
	if e.Path == "" {
		e.Path = defaultMetricsPath
	}
	if !strings.HasPrefix(e.Path, "/") {
		e.Path = "/" + e.Path
	}
	if !f.seen[e.Key()] {
		f.seen[e.Key()] = true
		f.out.Endpoints = append(f.out.Endpoints, e)
	}
}

// containerPort finds a port that the pod declares, by name or by number.
func containerPort(p *corev1.Pod, port intstr.IntOrString) (int32, bool) {
	for _, cp := range declaredPorts(p) {
		if port.Type == intstr.String && cp.Name == port.StrVal || port.Type == intstr.Int && cp.ContainerPort == port.IntVal {
			return cp.ContainerPort, true
		}
	}
	return 0, false
}

// servedPort is the port of the pod behind a port of a service: a number is
// used as it is, even when the pod does not declare it.
func servedPort(p *corev1.Pod, sp corev1.ServicePort) (int32, bool) {
	switch {
	case sp.TargetPort.Type == intstr.String && sp.TargetPort.StrVal != "":
		return containerPort(p, sp.TargetPort)
	case sp.TargetPort.IntVal != 0:
		return sp.TargetPort.IntVal, true
	}
	return sp.Port, true
}

func serviceSelects(s *corev1.Service, p *corev1.Pod) bool {
	return len(s.Spec.Selector) > 0 && s.Namespace == p.Namespace && labels.SelectorFromSet(s.Spec.Selector).Matches(labels.Set(p.Labels))
}

// podMonitor adds the endpoints that a PodMonitor makes of the pods.
func (f *scrapeFinder) podMonitor(m *monitor, pods []corev1.Pod) {
	for i := range pods {
		p := &pods[i]
		if !m.reaches(p.Namespace) || !m.sel.Matches(labels.Set(p.Labels)) {
			continue
		}
		for _, e := range m.spec.PodMetricsEndpoints {
			want := intstr.FromString(e.Port)
			switch {
			case e.Port != "":
			case e.PortNumber != nil:
				want = intstr.FromInt32(*e.PortNumber)
			case e.TargetPort != nil:
				want = *e.TargetPort
			default:
				f.note("%s: an endpoint names no port", m)
				continue
			}
			f.monitored(m, p, e, want)
		}
	}
}

func (f *scrapeFinder) monitored(m *monitor, p *corev1.Pod, e monitorEndpoint, want intstr.IntOrString) {
	port, ok := containerPort(p, want)
	if !ok {
		f.note("%s: pod %s/%s declares no port %s%s", m, p.Namespace, p.Name, want.String(), podPortsText(p))
		return
	}
	f.add(p, port, e.Scheme, e.Path, e.Params, m.String(), e.auth())
}

func podPortsText(p *corev1.Pod) string {
	var out []string
	for _, cp := range declaredPorts(p) {
		s := strconv.Itoa(int(cp.ContainerPort))
		if cp.Name != "" {
			s = cp.Name + " (" + s + ")"
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return ": it declares none"
	}
	return ": it has " + strings.Join(out, ", ")
}

// serviceMonitor adds the endpoints that a ServiceMonitor makes of the
// services. With all, pods are all those of the namespaces, and a service
// without any is worth a note.
func (f *scrapeFinder) serviceMonitor(m *monitor, services []corev1.Service, pods []corev1.Pod, all bool) {
	for i := range services {
		s := &services[i]
		if !m.reaches(s.Namespace) || !m.sel.Matches(labels.Set(s.Labels)) {
			continue
		}
		svc := s.Namespace + "/" + s.Name
		if len(s.Spec.Selector) == 0 {
			if all {
				f.note("service %s has no selector: its endpoints are not looked for", svc)
			}
			continue
		}
		var behind []*corev1.Pod
		for j := range pods {
			if serviceSelects(s, &pods[j]) {
				behind = append(behind, &pods[j])
			}
		}
		if len(behind) == 0 {
			if all {
				f.note("service %s selects no running pod", svc)
			}
			continue
		}
		for _, e := range m.spec.Endpoints {
			switch {
			case e.Port != "":
				k := slices.IndexFunc(s.Spec.Ports, func(sp corev1.ServicePort) bool { return sp.Name == e.Port })
				if k < 0 {
					var has []string
					for _, sp := range s.Spec.Ports {
						has = append(has, orText(sp.Name, fmt.Sprintf("%d, without a name", sp.Port)))
					}
					f.note("%s: service %s has no port named %s: it has %s", m, svc, e.Port, orText(strings.Join(has, "; "), "none"))
					continue
				}
				for _, p := range behind {
					if port, ok := servedPort(p, s.Spec.Ports[k]); ok {
						f.add(p, port, e.Scheme, e.Path, e.Params, m.String(), e.auth())
					} else {
						f.note("service %s: pod %s declares no port named %s%s", svc, p.Name, s.Spec.Ports[k].TargetPort.String(), podPortsText(p))
					}
				}
			case e.TargetPort != nil:
				for _, p := range behind {
					f.monitored(m, p, e, *e.TargetPort)
				}
			default:
				f.note("%s: an endpoint names no port", m)
			}
		}
	}
}

func orText(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// annotated adds what the prometheus.io annotations of an object say about
// a pod; ports are used when they do not name one.
func (f *scrapeFinder) annotated(an map[string]string, p *corev1.Pod, source string, ports []int32) {
	if an["prometheus.io/scrape"] != "true" {
		return
	}
	path, params := an["prometheus.io/path"], url.Values(nil)
	if u, err := url.Parse(path); err == nil && u.RawQuery != "" {
		path, params = u.Path, u.Query()
	}
	if v := an["prometheus.io/port"]; v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || !validPort(n) {
			f.note("%s: prometheus.io/port %q is not a port number", source, v)
			return
		}
		ports = []int32{int32(n)}
	}
	if len(ports) == 0 {
		f.note("%s: prometheus.io/scrape is set, but no port is known", source)
	}
	for _, port := range ports {
		f.add(p, port, an["prometheus.io/scheme"], path, params, source, "")
	}
}

func validPort(n int64) bool { return n > 0 && n <= 65535 }

// metricsPortName reports whether the name of a port says that it serves
// metrics: "metrics", "http-metrics", "prometheus"...
func metricsPortName(s string) bool {
	return strings.Contains(s, "metrics") || strings.HasPrefix(s, "prom") || strings.HasSuffix(s, "-prom")
}

// pod adds what the pod and its services say, without any monitor. The names
// of the ports are only a guess: they count when nothing else is known.
func (f *scrapeFinder) pod(p *corev1.Pod, services []corev1.Service) {
	known := func() bool {
		return slices.ContainsFunc(f.out.Endpoints, func(e MetricsEndpoint) bool { return e.Namespace == p.Namespace && e.Pod == p.Name })
	}
	f.annotated(p.Annotations, p, "annotations of the pod", tcpPorts(p))
	for i := range services {
		s := &services[i]
		if !serviceSelects(s, p) {
			continue
		}
		var ports []int32
		for _, sp := range s.Spec.Ports {
			if port, ok := servedPort(p, sp); ok && isTCP(sp.Protocol) {
				ports = append(ports, port)
			}
		}
		f.annotated(s.Annotations, p, "annotations of service "+s.Name, ports)
	}
	if known() {
		return
	}
	for _, cp := range declaredPorts(p) {
		if isTCP(cp.Protocol) && metricsPortName(cp.Name) {
			f.add(p, cp.ContainerPort, "", "", nil, "port "+cp.Name, "")
		}
	}
	for i := range services {
		for _, sp := range services[i].Spec.Ports {
			if !isTCP(sp.Protocol) || !metricsPortName(sp.Name) || !serviceSelects(&services[i], p) {
				continue
			}
			if port, ok := servedPort(p, sp); ok {
				f.add(p, port, "", "", nil, "port "+sp.Name+" of service "+services[i].Name, "")
			}
		}
	}
}

func isTCP(p corev1.Protocol) bool { return p == "" || p == corev1.ProtocolTCP }

func tcpPorts(p *corev1.Pod) []int32 {
	var out []int32
	for _, cp := range declaredPorts(p) {
		if isTCP(cp.Protocol) && !slices.Contains(out, cp.ContainerPort) {
			out = append(out, cp.ContainerPort)
		}
	}
	return out
}

func (f *scrapeFinder) done(pods []corev1.Pod) *MetricsTargets {
	for i := range pods {
		f.out.Pods = append(f.out.Pods, MetricsPod{Namespace: pods[i].Namespace, Name: pods[i].Name, Ports: tcpPorts(&pods[i])})
	}
	sort.SliceStable(f.out.Endpoints, func(i, j int) bool {
		a, b := f.out.Endpoints[i], f.out.Endpoints[j]
		return a.Namespace+"/"+a.Pod < b.Namespace+"/"+b.Pod
	})
	return &f.out
}

// runningPods drops the pods that cannot answer, and sorts the others.
func runningPods(pods []corev1.Pod) []corev1.Pod {
	pods = slices.DeleteFunc(pods, func(p corev1.Pod) bool {
		return p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil
	})
	sort.Slice(pods, func(i, j int) bool {
		return pods[i].Namespace+"/"+pods[i].Name < pods[j].Namespace+"/"+pods[j].Name
	})
	return pods
}

// MetricsEndpoints looks for the metrics endpoints of a pod, of the pods of a
// workload or a service, or of what a ServiceMonitor or PodMonitor selects.
func (c *Client) MetricsEndpoints(ctx context.Context, cat *Catalog, r Resource, ns, name string) (*MetricsTargets, error) {
	f := &scrapeFinder{seen: map[string]bool{}, noted: map[string]bool{}}
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	if isMonitor(r) {
		return c.monitorEndpoints(ctx, f, r.Kind, obj)
	}
	pods, err := c.scrapedPods(ctx, r, obj)
	if err != nil {
		return nil, err
	}
	total := len(pods)
	pods = runningPods(pods)
	if len(pods) == 0 {
		if total == 0 {
			f.note("it has no pods")
		} else {
			f.note("none of its %s is running", plural(total, "pod", "pods"))
		}
		return f.done(pods), nil
	}
	var services []corev1.Service
	if l, err := c.Core.CoreV1().Services(ns).List(ctx, metav1.ListOptions{}); err == nil {
		services = l.Items
	} else {
		f.note("the services could not be read")
	}
	for _, kind := range []string{"ServiceMonitor", "PodMonitor"} {
		for _, m := range c.monitors(ctx, f, cat, kind, ns) {
			if kind == "PodMonitor" {
				f.podMonitor(m, pods)
			} else {
				f.serviceMonitor(m, services, pods, false)
			}
		}
	}
	for i := range pods {
		f.pod(&pods[i], services)
	}
	return f.done(pods), nil
}

func (c *Client) scrapedPods(ctx context.Context, r Resource, obj *unstructured.Unstructured) ([]corev1.Pod, error) {
	ns := obj.GetNamespace()
	switch {
	case r.Is("", "pods"):
		p, err := c.Core.CoreV1().Pods(ns).Get(ctx, obj.GetName(), metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return []corev1.Pod{*p}, nil
	case r.Is("", "services"): // it does not own its pods
		sel, err := c.PodSelector(ctx, r, ns, obj.GetName())
		if err != nil {
			return nil, err
		}
		return c.podsWith(ctx, ns, metav1.ListOptions{LabelSelector: sel})
	}
	return c.workloadPods(ctx, r, obj)
}

// monitors lists the monitors of a kind that look into ns: those of all the
// namespaces, or only of ns when the user may not read the others.
func (c *Client) monitors(ctx context.Context, f *scrapeFinder, cat *Catalog, kind, ns string) []*monitor {
	if cat == nil {
		return nil
	}
	r, ok := cat.ByGroupKind(promOperatorGroup, kind)
	if !ok {
		return nil
	}
	items, err := c.List(ctx, r, "")
	if err != nil {
		if items, err = c.List(ctx, r, ns); err != nil {
			f.note("the %ss could not be read", kind)
			return nil
		}
		f.note("only the %ss of namespace %s could be read", kind, ns)
	}
	var out []*monitor
	for i := range items {
		if m, err := parseMonitor(kind, &items[i]); err == nil && m.reaches(ns) {
			out = append(out, m)
		}
	}
	return out
}

// monitorEndpoints are the endpoints of one monitor, and why it has none.
func (c *Client) monitorEndpoints(ctx context.Context, f *scrapeFinder, kind string, obj *unstructured.Unstructured) (*MetricsTargets, error) {
	m, err := parseMonitor(kind, obj)
	if err != nil {
		return nil, err
	}
	namespaces, where := m.namespaces(), "any namespace"
	if namespaces == nil {
		namespaces = []string{""}
	} else {
		where = "namespace " + strings.Join(namespaces, ", ")
	}
	selector := metav1.ListOptions{LabelSelector: m.sel.String()}
	what := orText(selector.LabelSelector, "any label")
	if kind == "PodMonitor" {
		var pods []corev1.Pod
		for _, ns := range namespaces {
			l, err := c.podsWith(ctx, ns, selector)
			if err != nil {
				return nil, err
			}
			pods = append(pods, l...)
		}
		total := len(pods)
		pods = runningPods(pods)
		switch {
		case total == 0:
			f.note("no pod with %s in %s", what, where)
		case len(pods) == 0:
			f.note("none of the %s it selects is running", plural(total, "pod", "pods"))
		case len(m.spec.PodMetricsEndpoints) == 0:
			f.note("it lists no endpoints")
		}
		f.podMonitor(m, pods)
		return f.done(pods), nil
	}
	var services []corev1.Service
	var pods []corev1.Pod
	for _, ns := range namespaces {
		l, err := c.Core.CoreV1().Services(ns).List(ctx, selector)
		if err != nil {
			return nil, err
		}
		if len(l.Items) == 0 {
			continue // its pods do not matter
		}
		services = append(services, l.Items...)
		ps, err := c.podsWith(ctx, ns, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		pods = append(pods, ps...)
	}
	// Only the pods behind its services: there may be thousands of others.
	pods = runningPods(slices.DeleteFunc(pods, func(p corev1.Pod) bool {
		return !slices.ContainsFunc(services, func(s corev1.Service) bool { return serviceSelects(&s, &p) })
	}))
	switch {
	case len(services) == 0:
		f.note("no service with %s in %s", what, where)
	case len(m.spec.Endpoints) == 0:
		f.note("it lists no endpoints")
	}
	f.serviceMonitor(m, services, pods, true)
	return f.done(pods), nil
}

// ParseMetricsAddress reads what the user types: "8080", "8080/metrics" or
// "https:8443/metrics?format=text".
func ParseMetricsAddress(s string) (MetricsEndpoint, error) {
	e := MetricsEndpoint{Scheme: "http", Path: defaultMetricsPath, Source: "typed"}
	rest := strings.TrimSpace(s)
	if v, ok := strings.CutPrefix(rest, "https"); ok {
		e.Scheme, rest = "https", v
	} else {
		rest = strings.TrimPrefix(rest, "http")
	}
	rest = strings.TrimLeft(rest, ": ")
	port, path, hasPath := strings.Cut(rest, "/")
	n, err := strconv.ParseInt(port, 10, 32)
	if err != nil || !validPort(n) {
		return e, fmt.Errorf("invalid address %q, want port/path such as 8080/metrics", s)
	}
	e.Port = int32(n)
	if hasPath {
		u, err := url.Parse("/" + path)
		if err != nil || u.Path == "" {
			return e, fmt.Errorf("invalid path in %q", s)
		}
		e.Path = u.Path
		if u.RawQuery != "" {
			e.Params = u.Query()
		}
	}
	return e, nil
}
