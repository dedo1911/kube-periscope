package kube

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// Why an ingress does not answer: its class, the services it routes to, its
// certificates.

const (
	// maxDirectReads is how many services are read one by one: above it, those
	// of the namespace are listed with one request.
	maxDirectReads = 10
	// maxTLSSecrets is how many certificates of an ingress are looked at.
	maxTLSSecrets = 20
	// certWarning is when an expiring certificate is reported. cert-manager and
	// the like renew a 90 days one 30 days before: at 14 something is wrong.
	certWarning = 14 * 24 * time.Hour

	legacyClassAnnotation = "kubernetes.io/ingress.class"
)

// IngressRoute is a host and path of an ingress, and where it goes.
type IngressRoute struct {
	Host, Path string // "" for any host; "" for the default backend
	Exact      bool   // the path alone, not what is below it
	Service    string // "" when it does not go to a service of the cluster
	Port       string
	Target     string // what it goes to, when it is not a service
	OK         bool
	Unknown    bool // could not be checked, or not for us to check
	State      string
}

// IngressCert is the certificate of a TLS secret: its names and dates, never
// the key.
type IngressCert struct {
	Secret string
	Hosts  []string // served with it
	Names  []string // it is valid for
	Until  time.Time
	OK     bool
	State  string
}

// IngressReport is what the overview of an ingress shows besides the diagnosis.
type IngressReport struct {
	Class     string
	Addresses []string
	Routes    []IngressRoute
	Certs     []IngressCert
}

// ingressFacts is what was read to diagnose an ingress.
type ingressFacts struct {
	ing         *networkingv1.Ingress
	services    map[string]*corev1.Service
	servicesErr map[string]error
	slices      map[string][]discoveryv1.EndpointSlice // by service
	slicesErr   error
	secrets     map[string]*corev1.Secret
	secretsErr  map[string]error
	classes     []networkingv1.IngressClass
	classesErr  error
	events      []corev1.Event // of the ingress, the latest first
}

// backendsOf lists the backends of an ingress with where they are used, the
// default one last.
func backendsOf(ing *networkingv1.Ingress) (routes []IngressRoute, backends []*networkingv1.IngressBackend) {
	def := ing.Spec.DefaultBackend
	for _, r := range ing.Spec.Rules {
		if r.HTTP == nil || len(r.HTTP.Paths) == 0 {
			if r.Host != "" { // all its traffic goes to the default backend
				routes, backends = append(routes, IngressRoute{Host: r.Host, Path: "/"}), append(backends, def)
			}
			continue
		}
		for i := range r.HTTP.Paths {
			p := &r.HTTP.Paths[i]
			path := p.Path
			if path == "" {
				path = "/"
			}
			routes = append(routes, IngressRoute{Host: r.Host, Path: path, Exact: p.PathType != nil && *p.PathType == networkingv1.PathTypeExact})
			backends = append(backends, &p.Backend)
		}
	}
	if def != nil {
		routes, backends = append(routes, IngressRoute{}), append(backends, def)
	}
	return routes, backends
}

// Label is how a route is named: its host and path.
func (r IngressRoute) Label() string {
	if r.Path == "" {
		return "default backend"
	}
	if r.Host == "" {
		return "*" + r.Path
	}
	return r.Host + r.Path
}

// controllerBackend reports whether a backend is not a service but a name
// the controller understands, as the actions of the AWS load balancer are.
func controllerBackend(b *networkingv1.IngressServiceBackend) bool {
	return b.Port.Name == "use-annotation"
}

func backendServices(ing *networkingv1.Ingress) []string {
	var out []string
	_, bs := backendsOf(ing)
	for _, b := range bs {
		if b != nil && b.Service != nil && !controllerBackend(b.Service) && !slices.Contains(out, b.Service.Name) {
			out = append(out, b.Service.Name)
		}
	}
	return out
}

// tlsHosts are the hosts served with each TLS secret. An entry without hosts
// is for all those of the rules.
func tlsHosts(ing *networkingv1.Ingress) (secrets []string, hosts map[string][]string) {
	hosts = map[string][]string{}
	for _, t := range ing.Spec.TLS {
		if t.SecretName == "" {
			continue // the controller's own certificate
		}
		if !slices.Contains(secrets, t.SecretName) {
			secrets = append(secrets, t.SecretName)
		}
		hs := t.Hosts
		if len(hs) == 0 {
			for _, r := range ing.Spec.Rules {
				hs = append(hs, r.Host)
			}
		}
		for _, h := range hs {
			if h != "" && !slices.Contains(hosts[t.SecretName], h) {
				hosts[t.SecretName] = append(hosts[t.SecretName], h)
			}
		}
	}
	return secrets, hosts
}

// diagnoseIngress explains why an ingress does not answer.
func diagnoseIngress(f ingressFacts, now time.Time) ([]Finding, *IngressReport) {
	rep := &IngressReport{Class: ingressClassOf(f.ing)}
	for _, a := range f.ing.Status.LoadBalancer.Ingress {
		if a.Hostname != "" {
			rep.Addresses = append(rep.Addresses, a.Hostname)
		} else if a.IP != "" {
			rep.Addresses = append(rep.Addresses, a.IP)
		}
	}
	served := len(rep.Addresses) > 0
	out := classFindings(f, rep.Class, served)
	if !served {
		d := lastWarning(f.events)
		if d == "" {
			d = "No controller has taken it, or its controller does not publish one."
		}
		out = append(out, Finding{Level: LevelWarning, Title: "It has no address yet", Detail: d})
	}
	out = append(out, routeFindings(f, rep)...)
	return append(out, certFindings(f, rep, now)...), rep
}

func ingressClassOf(ing *networkingv1.Ingress) string {
	if ing.Spec.IngressClassName != nil && *ing.Spec.IngressClassName != "" {
		return *ing.Spec.IngressClassName
	}
	return ing.Annotations[legacyClassAnnotation]
}

// classFindings checks the class. An ingress with an address has a
// controller, whatever its class: some take those without one.
func classFindings(f ingressFacts, class string, served bool) []Finding {
	bySpec := f.ing.Spec.IngressClassName != nil && *f.ing.Spec.IngressClassName != ""
	if class != "" && !bySpec {
		return nil // the old annotation is only a word the controller knows
	}
	if f.classesErr != nil {
		return []Finding{notChecked("its ingress class", f.classesErr)}
	}
	var names []string
	def := ""
	for _, c := range f.classes {
		names = append(names, c.Name)
		if c.Annotations[networkingv1.AnnotationIsDefaultIngressClass] == "true" {
			def = c.Name
		}
	}
	has := "The cluster has no ingress classes."
	if len(names) > 0 {
		has = "The cluster has: " + joinSome(names, 8) + "."
	}
	switch {
	case class != "" && !slices.Contains(names, class):
		l := LevelError
		if served {
			l = LevelWarning
		}
		return []Finding{{Level: l, Title: "The ingress class " + class + " does not exist", Detail: "No controller may take this ingress. " + has}}
	case class != "" || served:
		return nil
	case def != "":
		return []Finding{{Level: LevelWarning, Title: "It has no ingress class", Detail: "The default one, " + def + ", is given only to new ingresses: set it in this one."}}
	}
	return []Finding{{Level: LevelWarning, Title: "It has no ingress class, and the cluster no default one", Detail: "Most controllers ignore it. " + has}}
}

// routeFindings checks the backends and fills the routes of the report. A
// problem of a service is listed once, with the routes that have it.
func routeFindings(f ingressFacts, rep *IngressReport) []Finding {
	var out []Finding
	used := map[int][]string{} // the routes of a finding
	if f.slicesErr != nil && len(f.services) > 0 {
		out = append(out, notChecked("whether its services have ready endpoints", f.slicesErr))
	}
	eps := map[string][]sliceEndpoint{}
	for n, sl := range f.slices {
		eps[n] = mergeSlices(sl)
	}
	routes, backends := backendsOf(f.ing)
	for i, r := range routes {
		fd := checkBackend(f, eps, backends[i], &r)
		rep.Routes = append(rep.Routes, r)
		if fd == nil {
			continue
		}
		at := slices.IndexFunc(out, func(o Finding) bool { return o.Title == fd.Title })
		if at < 0 {
			at = len(out)
			out = append(out, *fd)
		}
		used[at] = append(used[at], r.Label())
	}
	for at, ls := range used {
		out[at].Detail = strings.TrimSpace(out[at].Detail + " Used by " + joinSome(ls, 4) + ".")
	}
	return out
}

// checkBackend says where a route goes and whether something answers there.
func checkBackend(f ingressFacts, eps map[string][]sliceEndpoint, b *networkingv1.IngressBackend, r *IngressRoute) *Finding {
	switch {
	case b == nil:
		r.Target, r.Unknown, r.State = "the controller's default", true, "not checked"
		return nil
	case b.Resource != nil:
		r.Target, r.Unknown, r.State = b.Resource.Kind+" "+b.Resource.Name, true, "not checked"
		return nil
	case b.Service == nil:
		r.Target, r.State = "nothing", "no backend"
		return &Finding{Level: LevelError, Title: "A path has no backend"}
	}
	name, port := b.Service.Name, b.Service.Port
	r.Port = port.Name
	if r.Port == "" && port.Number != 0 {
		r.Port = fmt.Sprint(port.Number)
	}
	if controllerBackend(b.Service) {
		r.Target, r.Port, r.Unknown, r.State = name, "", true, "handled by the controller"
		return nil
	}
	r.Service = name
	fail := func(title, state, detail string) *Finding {
		r.State = state
		return &Finding{Level: LevelError, Title: title, Detail: detail, Kind: "Service", Name: name}
	}
	svc := f.services[name]
	if svc == nil {
		if err := f.servicesErr[name]; err != nil && !apierrors.IsNotFound(err) {
			r.Unknown, r.State = true, "not checked"
			n := notChecked("the service "+name, err)
			n.Detail += "."
			return &n
		}
		return fail("Service "+name+" does not exist", "does not exist", "")
	}
	external := svc.Spec.Type == corev1.ServiceTypeExternalName
	var sp *corev1.ServicePort
	var has []string
	for i := range svc.Spec.Ports {
		p := &svc.Spec.Ports[i]
		if port.Name != "" && p.Name == port.Name || port.Name == "" && p.Port == port.Number {
			sp = p
		}
		s := fmt.Sprint(p.Port)
		if p.Name != "" {
			s = p.Name + " " + s
		}
		has = append(has, s)
	}
	if sp == nil && r.Port != "" && !(external && len(has) == 0) {
		d := "It has no ports."
		if len(has) > 0 {
			d = "It has: " + joinSome(has, 8) + "."
		}
		return fail("Service "+name+" has no port "+r.Port, "no such port", d)
	}
	if external {
		r.Unknown, r.State = true, "alias of "+svc.Spec.ExternalName
		return nil
	}
	if f.slicesErr != nil {
		r.Unknown, r.State = true, "endpoints not checked"
		return nil
	}
	ready := readyEndpoints(eps[name])
	if ready == 0 {
		return fail("Service "+name+" has no ready endpoints", "no ready endpoints", "Nothing answers behind it: its overview says why.")
	}
	if sp != nil {
		if ready = readyForPort(eps[name], sp.Name); ready == 0 {
			return fail("Service "+name+" has no ready endpoint for the port "+r.Port, "no endpoint for the port",
				"Its pods are ready but do not have the port it sends to: its overview says more.")
		}
	}
	r.OK, r.State = true, fmt.Sprintf("%d ready", ready)
	return nil
}

// certFindings checks the TLS secrets and fills the certificates of the report.
func certFindings(f ingressFacts, rep *IngressReport, now time.Time) []Finding {
	var out []Finding
	secrets, hosts := tlsHosts(f.ing)
	if n := len(secrets) - maxTLSSecrets; n > 0 {
		out = append(out, Finding{Level: LevelInfo, Title: fmt.Sprintf("Not checked: %d more TLS secrets", n)})
		secrets = secrets[:maxTLSSecrets]
	}
	for _, name := range secrets {
		ic := IngressCert{Secret: name, Hosts: hosts[name]}
		fs := checkCert(f, name, &ic, now)
		out = append(out, fs...)
		rep.Certs = append(rep.Certs, ic)
	}
	return out
}

func checkCert(f ingressFacts, name string, ic *IngressCert, now time.Time) []Finding {
	var out []Finding
	add := func(l Level, title, state, detail string) {
		out = append(out, Finding{Level: l, Title: title, Detail: detail, Kind: "Secret", Name: name})
		if ic.State == "" || l == LevelError {
			ic.State = state
		}
	}
	sec := f.secrets[name]
	if sec == nil {
		if err := f.secretsErr[name]; err != nil && !apierrors.IsNotFound(err) {
			ic.State = "not checked"
			return []Finding{notChecked("the TLS secret "+name, err)}
		}
		d := "HTTPS gets the controller's own certificate, or does not answer."
		if f.ing.Annotations["cert-manager.io/cluster-issuer"] != "" || f.ing.Annotations["cert-manager.io/issuer"] != "" {
			d = "cert-manager has to make it: its Certificate says why it has not."
		}
		add(LevelError, "Secret "+name+" does not exist", "does not exist", d)
		return out
	}
	var empty []string
	for _, k := range []string{corev1.TLSCertKey, corev1.TLSPrivateKeyKey} {
		if len(sec.Data[k]) == 0 {
			empty = append(empty, k)
		}
	}
	if len(empty) > 0 {
		add(LevelError, "Secret "+name+" has no "+strings.Join(empty, " and no "), "incomplete", "A TLS secret needs "+corev1.TLSCertKey+" and "+corev1.TLSPrivateKeyKey+".")
	}
	if sec.Type != corev1.SecretTypeTLS {
		add(LevelWarning, "Secret "+name+" is not of type "+string(corev1.SecretTypeTLS), "wrong type", "It is "+orElse(string(sec.Type), "Opaque")+": some controllers refuse it.")
	}
	if len(sec.Data[corev1.TLSCertKey]) == 0 {
		return out
	}
	cert := firstCert(sec.Data[corev1.TLSCertKey])
	if cert == nil {
		add(LevelError, "Secret "+name+" holds no readable certificate", "not a certificate", corev1.TLSCertKey+" is not a certificate in PEM format.")
		return out
	}
	ic.Until = cert.NotAfter
	ic.Names = slices.Clone(cert.DNSNames)
	for _, ip := range cert.IPAddresses {
		ic.Names = append(ic.Names, ip.String())
	}
	day := cert.NotAfter.UTC().Format("2006-01-02 15:04 MST")
	switch left := cert.NotAfter.Sub(now); {
	case left <= 0:
		add(LevelError, "The certificate in "+name+" has expired", "expired", "It expired "+roundAge(-left)+" ago, on "+day+".")
	case cert.NotBefore.After(now):
		add(LevelError, "The certificate in "+name+" is not valid yet", "not valid yet", "It starts on "+cert.NotBefore.UTC().Format("2006-01-02 15:04 MST")+".")
	case left < min(certWarning, cert.NotAfter.Sub(cert.NotBefore)/4): // a short-lived one is always near its end
		add(LevelWarning, "The certificate in "+name+" expires in "+roundAge(left), "expires soon", "On "+day+". If something renews it, it should have done so by now.")
	}
	var wrong []string
	for _, h := range ic.Hosts {
		if cert.VerifyHostname(h) != nil { // a wildcard host needs the same name
			wrong = append(wrong, h)
		}
	}
	if len(wrong) > 0 {
		d := "It has no host names."
		if len(ic.Names) > 0 {
			d = "It is for " + joinSome(ic.Names, 8) + "."
		}
		add(LevelError, "The certificate in "+name+" is not valid for "+joinSome(wrong, 4), "wrong host", d)
	}
	if ic.State == "" {
		ic.OK, ic.State = true, "valid"
	}
	return out
}

// firstCert is the certificate of the server: the first of the chain.
func firstCert(data []byte) *x509.Certificate {
	for {
		var b *pem.Block
		if b, data = pem.Decode(data); b == nil {
			return nil
		}
		if b.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil
		}
		return cert
	}
}

// reportIngress fills the report of an ingress.
func (c *Client) reportIngress(ctx context.Context, rep *ObjectReport, now time.Time) error {
	ing := &networkingv1.Ingress{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(rep.Object.Object, ing); err != nil {
		return err
	}
	f := ingressFacts{ing: ing, events: rep.Events, services: map[string]*corev1.Service{}, servicesErr: map[string]error{},
		slices: map[string][]discoveryv1.EndpointSlice{}, secrets: map[string]*corev1.Secret{}, secretsErr: map[string]error{}}
	ns := ing.Namespace
	names := backendServices(ing)
	if len(names) > maxDirectReads {
		l, err := c.Core.CoreV1().Services(ns).List(ctx, metav1.ListOptions{})
		for _, n := range names {
			f.servicesErr[n] = err
		}
		if err == nil {
			for i := range l.Items {
				f.services[l.Items[i].Name] = &l.Items[i]
			}
		}
	} else {
		for _, n := range names {
			if s, err := c.Core.CoreV1().Services(ns).Get(ctx, n, metav1.GetOptions{}); err != nil {
				f.servicesErr[n] = err
			} else {
				f.services[n] = s
			}
		}
	}
	if len(names) > 0 {
		var sls []discoveryv1.EndpointSlice
		sls, f.slicesErr = c.endpointSlices(ctx, ns, names)
		for _, sl := range sls {
			n := sl.Labels[discoveryv1.LabelServiceName]
			f.slices[n] = append(f.slices[n], sl)
		}
	}
	secrets, _ := tlsHosts(ing)
	for _, n := range secrets[:min(len(secrets), maxTLSSecrets)] {
		if s, err := c.Core.CoreV1().Secrets(ns).Get(ctx, n, metav1.GetOptions{}); err != nil {
			f.secretsErr[n] = err
		} else {
			f.secrets[n] = s
		}
	}
	if l, err := c.Core.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{}); err != nil {
		f.classesErr = err
	} else {
		f.classes = l.Items
	}
	fs, ir := diagnoseIngress(f, now)
	rep.Findings, rep.Ingress = append(rep.Findings, fs...), ir
	return nil
}
