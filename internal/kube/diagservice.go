package kube

import (
	"context"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
)

// Why a service does not answer although its pods run: the selector, the
// ports, the readiness of the pods, the load balancer.

// Endpoint is an address behind a service.
type Endpoint struct {
	Pod       string // "" when it is not a pod
	Addresses []string
	Ready     bool   // the pod, or the address, can answer
	State     string // in words; the status of the pod when it is known
}

// ServiceReport is what the overview of a service shows besides the diagnosis.
type ServiceReport struct {
	Service   *corev1.Service
	Endpoints []Endpoint // the ones with problems first
	// Unread says why the endpoints could not be read, "": they were. With the
	// pods readable Endpoints are those.
	Unread string
}

// serviceFacts is what was read to diagnose a service. An error tells that a
// part of it could not be checked.
type serviceFacts struct {
	svc       *corev1.Service
	pods      []corev1.Pod // matching the selector
	podsErr   error
	near      []corev1.Pod // pods of the namespace, when none matches
	slices    []discoveryv1.EndpointSlice
	slicesErr error
	events    []corev1.Event // of the service, the latest first
}

// sliceEndpoint is an endpoint as the slices tell it, once for all its
// addresses.
type sliceEndpoint struct {
	pod       string
	addresses []string
	ready     bool // gets traffic
	serving   bool // the pod is ready, even when it is ending
	ending    bool
	ports     map[string]bool // names of the service ports it serves
}

// mergeSlices joins the slices of a service: a pod is in more than one when
// it has an IPv4 and an IPv6 address.
func mergeSlices(sls []discoveryv1.EndpointSlice) []sliceEndpoint {
	var out []sliceEndpoint
	index := map[string]int{}
	for _, sl := range sls {
		for _, e := range sl.Endpoints {
			key, pod := "address/"+strings.Join(e.Addresses, ","), ""
			if e.TargetRef != nil && e.TargetRef.Kind == "Pod" {
				pod = e.TargetRef.Name
				key = "pod/" + pod
			}
			i, ok := index[key]
			if !ok {
				i = len(out)
				index[key] = i
				out = append(out, sliceEndpoint{pod: pod, ports: map[string]bool{}})
			}
			ready := e.Conditions.Ready == nil || *e.Conditions.Ready // not set means yes
			serving := ready
			if e.Conditions.Serving != nil {
				serving = *e.Conditions.Serving
			}
			o := &out[i]
			o.ready, o.serving = o.ready || ready, o.serving || serving
			o.ending = o.ending || e.Conditions.Terminating != nil && *e.Conditions.Terminating
			for _, a := range e.Addresses {
				if !slices.Contains(o.addresses, a) {
					o.addresses = append(o.addresses, a)
				}
			}
			for _, p := range sl.Ports {
				name := ""
				if p.Name != nil {
					name = *p.Name
				}
				o.ports[name] = o.ports[name] || ready
			}
		}
	}
	return out
}

func readyEndpoints(es []sliceEndpoint) int {
	n := 0
	for _, e := range es {
		if e.ready {
			n++
		}
	}
	return n
}

// readyForPort counts the ready endpoints of one port of the service: a pod
// without the named port it targets is an endpoint, but not for that port.
func readyForPort(es []sliceEndpoint, name string) int {
	n := 0
	for _, e := range es {
		if e.ports[name] {
			n++
		}
	}
	return n
}

func podEnded(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// splitPods tells the pods that should serve from those going away and those
// that have ended, which are never endpoints.
func splitPods(pods []corev1.Pod) (active []corev1.Pod, ending, ended int) {
	for _, p := range pods {
		switch {
		case podEnded(&p):
			ended++
		case p.DeletionTimestamp != nil:
			ending++
		default:
			active = append(active, p)
		}
	}
	return active, ending, ended
}

// notChecked is the note for what could not be read.
func notChecked(what string, err error) Finding {
	// Not the error itself: it has the addresses of the API server and the user.
	return Finding{Level: LevelInfo, Title: "Not checked: " + what, Detail: readProblem(err)}
}

// diagnoseService explains why a service does not answer. What is wrong with
// its pods is added by reportService.
func diagnoseService(f serviceFacts, now time.Time) []Finding {
	var out []Finding
	add := func(l Level, title, detail string) {
		out = append(out, Finding{Level: l, Title: title, Detail: detail})
	}
	svc := f.svc
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		if _, err := netip.ParseAddr(svc.Spec.ExternalName); err == nil {
			add(LevelWarning, "Its external name is an address", svc.Spec.ExternalName+" is used as a DNS name, which does not resolve. A service without selector and an EndpointSlice can point to an address.")
		} else {
			add(LevelInfo, "It is only a DNS alias of "+svc.Spec.ExternalName, "No pods are expected behind it. Whether that name answers is not checked.")
		}
		return out
	}

	eps := mergeSlices(f.slices)
	ready := readyEndpoints(eps)
	if len(svc.Spec.Selector) == 0 {
		add(LevelInfo, "It has no selector", "Its endpoints are managed by hand or by a controller.")
		switch {
		case f.slicesErr != nil:
			out = append(out, notChecked("its endpoints", f.slicesErr))
		case len(eps) == 0:
			add(LevelError, "It has no endpoints", "Nothing answers: someone has to create an EndpointSlice with the label "+discoveryv1.LabelServiceName+"="+svc.Name+".")
		case ready == 0:
			add(LevelError, "None of its endpoints is ready", "")
		default:
			out = append(out, slicePortFindings(svc, eps)...)
		}
		return append(out, loadBalancerFindings(svc, f.events, now)...)
	}

	if f.slicesErr != nil {
		n := notChecked("its endpoints", f.slicesErr)
		n.Detail += ". The rest is judged from its pods."
		out = append(out, n)
	}
	if f.podsErr != nil {
		out = append(out, notChecked("its pods", f.podsErr))
		if f.slicesErr == nil {
			switch {
			case len(eps) == 0:
				add(LevelError, "It has no endpoints", "No pod matches its selector ("+selectorText(svc.Spec.Selector)+"), or none has an address yet.")
			case ready == 0:
				add(LevelError, "None of its endpoints is ready", "It does not answer until one is.")
			default:
				if ready < len(eps) {
					add(LevelWarning, fmt.Sprintf("%d of %d endpoints not ready", len(eps)-ready, len(eps)), "")
				}
				out = append(out, slicePortFindings(svc, eps)...)
			}
		}
		return append(out, loadBalancerFindings(svc, f.events, now)...)
	}

	active, ending, ended := splitPods(f.pods)
	podsReady := 0
	for i := range active {
		if podReady(&active[i]) {
			podsReady++
		}
	}
	if f.slicesErr != nil {
		ready = podsReady
	}
	switch n, off := len(active), len(active)-podsReady; {
	case n == 0 && ending > 0:
		add(LevelError, "All the pods it selects are ending", plural(ending, "pod", "pods")+" with "+selectorText(svc.Spec.Selector))
	case n == 0 && ended > 0:
		add(LevelError, "All the pods it selects have ended", plural(ended, "pod", "pods")+" with "+selectorText(svc.Spec.Selector))
	case n == 0:
		d := "It looks for " + selectorText(svc.Spec.Selector) + ". "
		if hint := nearMiss(svc.Spec.Selector, f.near); hint != "" {
			d += hint
		} else {
			d += "Either its pods have other labels, or there are none (a workload scaled to 0)."
		}
		add(LevelError, "No pod matches its selector", d)
	case svc.Spec.PublishNotReadyAddresses && off > 0 && ready > 0:
		add(LevelWarning, fmt.Sprintf("%d of %d pods not ready", off, n), "They get traffic all the same: it has publishNotReadyAddresses.")
	case podsReady == 0:
		add(LevelError, "None of its pods is ready", "It does not answer until one is ("+plural(n, "pod", "pods")+").")
	case ready == 0:
		add(LevelError, "Its pods are ready but it has no ready endpoint", "The cluster has not updated its endpoints. If this lasts, the endpoint slice controller is not working.")
	case off > 0:
		add(LevelWarning, fmt.Sprintf("%d of %d pods not ready", off, n), "The traffic goes to the others.")
	}
	out = append(out, portFindings(svc, active)...)
	return append(out, loadBalancerFindings(svc, f.events, now)...)
}

func selectorText(sel map[string]string) string { return labels.SelectorFromSet(sel).String() }

// nearMiss names the pod that has some of the labels of a selector but not
// all: often one label is mistyped.
func nearMiss(sel map[string]string, pods []corev1.Pod) string {
	keys := slices.Sorted(maps.Keys(sel))
	var best []string
	name := ""
	for _, p := range pods {
		if podEnded(&p) {
			continue
		}
		var miss []string
		for _, k := range keys {
			if v, ok := p.Labels[k]; !ok {
				miss = append(miss, "has no label "+k)
			} else if v != sel[k] {
				miss = append(miss, fmt.Sprintf("has %s=%s, not %s", k, v, sel[k]))
			}
		}
		if len(miss) < len(sel) && (name == "" || len(miss) < len(best)) {
			best, name = miss, p.Name
		}
	}
	if name == "" || len(best) == 0 {
		return ""
	}
	return "The pod " + name + " comes close: it " + strings.Join(best, ", ") + "."
}

func protocolOf(p corev1.Protocol) corev1.Protocol {
	if p == "" {
		return corev1.ProtocolTCP
	}
	return p
}

// servicePortText names a port of a service.
func servicePortText(p corev1.ServicePort) string {
	if p.Name != "" {
		return fmt.Sprintf("Port %s (%d)", p.Name, p.Port)
	}
	return fmt.Sprintf("Port %d", p.Port)
}

// declaredPorts are the ports of the containers of a pod, sidecars included:
// where the named ports are looked for.
func declaredPorts(p *corev1.Pod) []corev1.ContainerPort {
	var out []corev1.ContainerPort
	for _, c := range p.Spec.Containers {
		out = append(out, c.Ports...)
	}
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			out = append(out, c.Ports...)
		}
	}
	return out
}

// portFindings compares the ports of a service with those of its pods.
func portFindings(svc *corev1.Service, pods []corev1.Pod) []Finding {
	if len(pods) == 0 {
		return nil
	}
	var out []Finding
	var all []string // every port the pods declare
	for i := range pods {
		for _, cp := range declaredPorts(&pods[i]) {
			s := fmt.Sprintf("%d/%s", cp.ContainerPort, protocolOf(cp.Protocol))
			if cp.Name != "" {
				s = cp.Name + " " + s
			}
			if !slices.Contains(all, s) {
				all = append(all, s)
			}
		}
	}
	declare := "The containers declare no ports."
	if len(all) > 0 {
		declare = "The containers declare " + joinSome(all, 8) + "."
	}
	for _, sp := range svc.Spec.Ports {
		proto, named := protocolOf(sp.Protocol), sp.TargetPort.StrVal
		number := sp.TargetPort.IntVal
		if named == "" && number == 0 {
			number = sp.Port
		}
		var lacking []string
		other := corev1.Protocol("") // the same port with another protocol
		for i := range pods {
			found := false
			for _, cp := range declaredPorts(&pods[i]) {
				if named != "" && cp.Name != named || named == "" && cp.ContainerPort != number {
					continue
				}
				if protocolOf(cp.Protocol) == proto {
					found = true
				} else {
					other = protocolOf(cp.Protocol)
				}
			}
			if !found {
				lacking = append(lacking, pods[i].Name)
			}
		}
		label := servicePortText(sp)
		switch {
		case len(lacking) == 0:
		case named != "" && len(lacking) < len(pods):
			out = append(out, Finding{Level: LevelWarning, Title: fmt.Sprintf("%s goes to the port %q, which some pods do not have", label, named),
				Detail: "These pods get no traffic for it: is the selector too wide? " + declare, Pods: lacking})
		case named != "" && other != "":
			out = append(out, Finding{Level: LevelError, Title: fmt.Sprintf("%s is %s, but the port %q of the containers is %s", label, proto, named, other),
				Detail: "The protocols must be the same: nothing answers on it."})
		case named != "":
			out = append(out, Finding{Level: LevelError, Title: fmt.Sprintf("%s goes to the port %q, which no container has", label, named),
				Detail: "Nothing answers on it. " + declare})
		case len(lacking) < len(pods): // a number works without being declared
		case other != "":
			out = append(out, Finding{Level: LevelWarning, Title: fmt.Sprintf("%s is %s, but the containers declare %d as %s", label, proto, number, other),
				Detail: "It answers only if the program also listens on " + string(proto) + "."})
		default:
			l := LevelInfo
			if len(all) > 0 {
				l = LevelWarning // the pods do declare their ports, and this is not one
			}
			out = append(out, Finding{Level: l, Title: fmt.Sprintf("%s goes to %d, which no container declares", label, number),
				Detail: "It answers only if the program listens there. " + declare})
		}
		// The DNS name of a headless service gives the pods: no port is translated.
		if svc.Spec.ClusterIP == corev1.ClusterIPNone && named == "" && number != sp.Port {
			out = append(out, Finding{Level: LevelInfo, Title: fmt.Sprintf("Headless: clients must use the port %d, not %d", number, sp.Port),
				Detail: "Its name resolves to the pods themselves, so the port is not translated."})
		}
	}
	return out
}

// slicePortFindings looks for the ports of a service that no ready endpoint
// has, when the slices are all there is to look at.
func slicePortFindings(svc *corev1.Service, eps []sliceEndpoint) []Finding {
	var out []Finding
	for _, sp := range svc.Spec.Ports {
		if readyForPort(eps, sp.Name) > 0 {
			continue
		}
		out = append(out, Finding{Level: LevelError, Title: servicePortText(sp) + " has no ready endpoint",
			Detail: "The ports of an endpoint slice must have the same names as those of the service."})
	}
	return out
}

func loadBalancerFindings(svc *corev1.Service, events []corev1.Event, now time.Time) []Finding {
	if svc.Spec.Type != corev1.ServiceTypeLoadBalancer || len(svc.Status.LoadBalancer.Ingress) > 0 {
		return nil
	}
	if msg := lastWarning(events); msg != "" {
		return []Finding{{Level: LevelError, Title: "The load balancer has no address", Detail: msg}}
	}
	d := "It is given by the cloud provider, or by a controller such as MetalLB: the cluster may have none."
	if svc.Spec.LoadBalancerClass != nil {
		d = "It is given by the controller of the class " + *svc.Spec.LoadBalancerClass + "."
	}
	if !svc.CreationTimestamp.IsZero() {
		d += " The service is " + roundAge(now.Sub(svc.CreationTimestamp.Time)) + " old."
	}
	return []Finding{{Level: LevelWarning, Title: "The load balancer has no address yet", Detail: d}}
}

// lastWarning is the message of the latest warning event.
func lastWarning(events []corev1.Event) string {
	for _, e := range events {
		if e.Type == corev1.EventTypeWarning {
			return e.Message
		}
	}
	return ""
}

// joinSome joins up to n names and counts the rest.
func joinSome(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:n], ", "), len(names)-n)
}

// serviceEndpoints lists what is behind a service: its endpoints, then the
// pods it selects that are not among them.
func serviceEndpoints(f serviceFacts) []Endpoint {
	byName := map[string]*corev1.Pod{}
	for i := range f.pods {
		byName[f.pods[i].Name] = &f.pods[i]
	}
	var out []Endpoint
	seen := map[string]bool{}
	for _, e := range mergeSlices(f.slices) {
		o := Endpoint{Pod: e.pod, Addresses: e.addresses, Ready: e.ready && e.serving, State: "ready"}
		switch {
		case e.ending:
			o.State = "ending"
		case !e.serving && e.ready:
			o.State = "not ready, gets traffic"
		case !o.Ready:
			o.State = "not ready"
		}
		if p := byName[e.pod]; p != nil && !o.Ready {
			o.State += " · " + podStatus(p)
		}
		seen[e.pod] = true
		out = append(out, o)
	}
	for i := range f.pods {
		p := &f.pods[i]
		if seen[p.Name] || podEnded(p) {
			continue
		}
		o := Endpoint{Pod: p.Name, State: "not an endpoint · " + podStatus(p)}
		if f.slicesErr != nil { // the pods are all that is known
			o.State = podStatus(p)
			o.Ready = p.DeletionTimestamp == nil && podReady(p)
		}
		for _, ip := range p.Status.PodIPs {
			o.Addresses = append(o.Addresses, ip.IP)
		}
		if len(o.Addresses) == 0 && p.Status.PodIP != "" {
			o.Addresses = []string{p.Status.PodIP}
		}
		out = append(out, o)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Ready != out[j].Ready {
			return out[j].Ready
		}
		return out[i].Pod < out[j].Pod
	})
	return out
}

// nearPods is how many pods are searched for one whose labels come close.
const nearPods = 500

// reportService fills the report of a service.
func (c *Client) reportService(ctx context.Context, rep *ObjectReport, now time.Time) error {
	svc := &corev1.Service{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(rep.Object.Object, svc); err != nil {
		return err
	}
	f := serviceFacts{svc: svc, events: rep.Events}
	if svc.Spec.Type != corev1.ServiceTypeExternalName {
		f.slices, f.slicesErr = c.endpointSlices(ctx, svc.Namespace, []string{svc.Name})
		if len(svc.Spec.Selector) > 0 {
			f.pods, f.podsErr = c.podsWith(ctx, svc.Namespace, metav1.ListOptions{LabelSelector: selectorText(svc.Spec.Selector)})
			if f.podsErr == nil && len(f.pods) == 0 {
				f.near, _ = c.podsWith(ctx, svc.Namespace, metav1.ListOptions{Limit: nearPods})
			}
		}
	}
	rep.Service = &ServiceReport{Service: svc, Endpoints: serviceEndpoints(f)}
	if f.slicesErr != nil {
		rep.Service.Unread = readProblem(f.slicesErr)
	}
	fs := diagnoseService(f, now)
	answers := slices.ContainsFunc(rep.Service.Endpoints, func(e Endpoint) bool { return e.Ready })
	rep.Findings = append(append(rep.Findings, fs...), c.podCauses(ctx, rep, f.pods, answers, now)...)
	return nil
}

func (c *Client) podsWith(ctx context.Context, ns string, o metav1.ListOptions) ([]corev1.Pod, error) {
	l, err := c.Core.CoreV1().Pods(ns).List(ctx, o)
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}

// endpointSlices reads the slices of some services with one request.
func (c *Client) endpointSlices(ctx context.Context, ns string, services []string) ([]discoveryv1.EndpointSlice, error) {
	o := metav1.ListOptions{}
	if len(services) <= maxDirectReads { // a longer selector may not fit in the address
		o.LabelSelector = discoveryv1.LabelServiceName + " in (" + strings.Join(services, ",") + ")"
	}
	l, err := c.Core.DiscoveryV1().EndpointSlices(ns).List(ctx, o)
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}

// podCauses tells why the pods of a service are not ready. They are only
// warnings when the service answers with the others.
func (c *Client) podCauses(ctx context.Context, rep *ObjectReport, pods []corev1.Pod, answers bool, now time.Time) []Finding {
	active, _, _ := splitPods(pods)
	active = slices.DeleteFunc(active, func(p corev1.Pod) bool { return podReady(&p) })
	if len(active) == 0 {
		return nil
	}
	if len(active) > maxDiagnosedPods {
		active = active[:maxDiagnosedPods]
	}
	byPod := map[string][]corev1.Event{}
	evs, err := c.Core.CoreV1().Events(rep.Object.GetNamespace()).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.kind=Pod"})
	rep.unread(unreadPodEvents, err)
	if err == nil {
		for _, e := range evs.Items {
			byPod[e.InvolvedObject.Name] = append(byPod[e.InvolvedObject.Name], e)
		}
	}
	var out []Finding
	checked := false // the pods of a workload refer to the same objects
	for _, p := range active {
		evs := byPod[p.Name]
		sortEvents(evs)
		pr := c.reportPod(ctx, p, evs, !checked, now)
		rep.Unread = append(rep.Unread, pr.Unread...)
		checked = checked || !podStarted(&p)
		for _, f := range pr.Findings {
			if f.Level >= LevelInfo {
				continue
			}
			if answers {
				f.Level = LevelWarning
			}
			out = mergeFinding(out, f, p.Name)
		}
	}
	return out
}
