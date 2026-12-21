package kube

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const testKey = "not-really-a-key"

func tlsSecret(t *testing.T, name string, from, until time.Time, hosts ...string) *corev1.Secret {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cn.example"}, NotBefore: from, NotAfter: until, DNSNames: hosts}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{"tls.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), "tls.key": []byte(testKey)}}
}

func backend(service string, port int32, name string) networkingv1.IngressBackend {
	return networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: service, Port: networkingv1.ServiceBackendPort{Number: port, Name: name}}}
}

func webIngress(mut ...func(*networkingv1.Ingress)) *networkingv1.Ingress {
	ing := &networkingv1.Ingress{TypeMeta: metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: networkingv1.IngressSpec{IngressClassName: ptr("nginx"), Rules: []networkingv1.IngressRule{{Host: "web.example", IngressRuleValue: networkingv1.IngressRuleValue{
			HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", Backend: backend("web", 80, "")}}}}}}},
		Status: networkingv1.IngressStatus{LoadBalancer: networkingv1.IngressLoadBalancerStatus{Ingress: []networkingv1.IngressLoadBalancerIngress{{IP: "1.2.3.4"}}}}}
	for _, m := range mut {
		m(ing)
	}
	return ing
}

func TestDiagnoseIngress(t *testing.T) {
	now := time.Now()
	day := 24 * time.Hour
	good := []networkingv1.IngressClass{{ObjectMeta: metav1.ObjectMeta{Name: "nginx"}}}
	byDefault := []networkingv1.IngressClass{{ObjectMeta: metav1.ObjectMeta{Name: "nginx", Annotations: map[string]string{networkingv1.AnnotationIsDefaultIngressClass: "true"}}}}
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "", errors.New("no"))
	to := func(bs ...networkingv1.IngressBackend) func(*networkingv1.Ingress) {
		return func(i *networkingv1.Ingress) {
			i.Spec.Rules[0].HTTP.Paths = nil
			for n, b := range bs {
				i.Spec.Rules[0].HTTP.Paths = append(i.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{Path: fmt.Sprintf("/%d", n), Backend: b})
			}
		}
	}
	withTLS := func(hosts ...string) func(*networkingv1.Ingress) {
		return func(i *networkingv1.Ingress) {
			i.Spec.TLS = []networkingv1.IngressTLS{{SecretName: "web-tls", Hosts: hosts}}
		}
	}
	noClass := func(i *networkingv1.Ingress) { i.Spec.IngressClassName = nil }
	noAddress := func(i *networkingv1.Ingress) { i.Status = networkingv1.IngressStatus{} }
	secret := func(s *corev1.Secret, mut ...func(*corev1.Secret)) func(*ingressFacts) {
		return func(f *ingressFacts) {
			for _, m := range mut {
				m(s)
			}
			f.secrets = map[string]*corev1.Secret{"web-tls": s}
		}
	}
	cert := func(from, until time.Duration, hosts ...string) *corev1.Secret {
		return tlsSecret(t, "web-tls", now.Add(from), now.Add(until), hosts...)
	}

	for _, c := range []struct {
		name string
		ing  *networkingv1.Ingress
		mut  func(*ingressFacts)
		want []string
		not  string
	}{
		{name: "healthy", ing: webIngress()},
		{name: "service missing", ing: webIngress(to(backend("gone", 80, ""), backend("gone", 80, ""))),
			want: []string{"E Service gone does not exist | Used by web.example/0, web.example/1."}},
		{name: "default backend missing", ing: webIngress(func(i *networkingv1.Ingress) { i.Spec.DefaultBackend = ptr(backend("gone", 80, "")) }),
			want: []string{"E Service gone does not exist | Used by default backend."}},
		{name: "a host without paths", ing: webIngress(func(i *networkingv1.Ingress) {
			i.Spec.Rules = append(i.Spec.Rules, networkingv1.IngressRule{Host: "b.example"})
			i.Spec.DefaultBackend = ptr(backend("gone", 80, ""))
		}), want: []string{"Used by b.example/, default backend."}},
		{name: "service unreadable", ing: webIngress(to(backend("gone", 80, ""))), mut: func(f *ingressFacts) { f.servicesErr = map[string]error{"gone": forbidden} },
			want: []string{"I Not checked: the service gone | you may not read this."}, not: "E "},
		{name: "no such port", ing: webIngress(to(backend("web", 8080, ""), backend("web", 0, "http"))),
			want: []string{"E Service web has no port 8080 | It has: 80. Used by web.example/0.", "E Service web has no port http | It has: 80."}},
		{name: "no endpoints", ing: webIngress(), mut: func(f *ingressFacts) {
			f.slices = map[string][]discoveryv1.EndpointSlice{"web": {sliceOf("web", "", "a1!")}}
		}, want: []string{"E Service web has no ready endpoints"}},
		{name: "no endpoint for the port", ing: webIngress(), mut: func(f *ingressFacts) {
			f.slices = map[string][]discoveryv1.EndpointSlice{"web": {sliceOf("web", "metrics", "a1")}}
		}, want: []string{"E Service web has no ready endpoint for the port 80"}},
		{name: "slices unreadable", ing: webIngress(), mut: func(f *ingressFacts) { f.slices, f.slicesErr = nil, forbidden },
			want: []string{"I Not checked: whether its services have ready endpoints"}, not: "E "},
		{name: "resource and controller backends", ing: webIngress(to(networkingv1.IngressBackend{Resource: &corev1.TypedLocalObjectReference{Kind: "StorageBucket", Name: "b"}}, backend("redirect", 0, "use-annotation")))},
		{name: "alias", ing: webIngress(), mut: func(f *ingressFacts) {
			f.services["web"] = webService(func(s *corev1.Service) {
				s.Spec.Type, s.Spec.ExternalName, s.Spec.Ports = corev1.ServiceTypeExternalName, "x.example", nil
			})
			f.slices = nil
		}},

		{name: "class missing", ing: webIngress(noAddress, func(i *networkingv1.Ingress) { i.Spec.IngressClassName = ptr("traefik") }),
			want: []string{"E The ingress class traefik does not exist | No controller may take this ingress. The cluster has: nginx.", "W It has no address yet"}},
		{name: "class missing, but served", ing: webIngress(func(i *networkingv1.Ingress) { i.Spec.IngressClassName = ptr("traefik") }),
			want: []string{"W The ingress class traefik does not exist"}, not: "E "},
		{name: "no class", ing: webIngress(noClass, noAddress), want: []string{"W It has no ingress class, and the cluster no default one"}},
		{name: "no class, default one", ing: webIngress(noClass, noAddress), mut: func(f *ingressFacts) { f.classes = byDefault },
			want: []string{"W It has no ingress class | The default one, nginx, is given only to new ingresses"}},
		{name: "no class, served", ing: webIngress(noClass)},
		{name: "class by annotation", ing: webIngress(noClass, func(i *networkingv1.Ingress) { i.Annotations = map[string]string{legacyClassAnnotation: "gce"} })},
		{name: "classes unreadable", ing: webIngress(), mut: func(f *ingressFacts) { f.classes, f.classesErr = nil, forbidden }, want: []string{"I Not checked: its ingress class"}, not: "E "},
		{name: "no address, with the reason", ing: webIngress(noAddress), mut: func(f *ingressFacts) { f.events = []corev1.Event{{Type: "Warning", Message: "host is taken"}} },
			want: []string{"W It has no address yet | host is taken"}},

		{name: "good certificate", ing: webIngress(withTLS("web.example")), mut: secret(cert(-day, 60*day, "web.example"))},
		{name: "wildcard", ing: webIngress(withTLS("web.example.com", "*.example.com")), mut: secret(cert(-day, 60*day, "*.example.com"))},
		{name: "wildcard is one level", ing: webIngress(withTLS("a.b.example.com", "example.com", "*.example.com")), mut: secret(cert(-day, 60*day, "*.example.com")),
			want: []string{"E The certificate in web-tls is not valid for a.b.example.com, example.com | It is for *.example.com."}},
		{name: "wildcard host, plain certificate", ing: webIngress(withTLS("*.example.com")), mut: secret(cert(-day, 60*day, "a.example.com")),
			want: []string{"not valid for *.example.com"}},
		{name: "hosts of the rules", ing: webIngress(withTLS()), mut: secret(cert(-day, 60*day, "other.example")), want: []string{"not valid for web.example | It is for other.example."}},
		{name: "only a common name", ing: webIngress(withTLS("cn.example")), mut: secret(cert(-day, 60*day)), want: []string{"not valid for cn.example | It has no host names."}},
		{name: "expired", ing: webIngress(withTLS("web.example")), mut: secret(cert(-90*day, -3*day, "web.example")), want: []string{"E The certificate in web-tls has expired | It expired 3d ago"}},
		{name: "not yet", ing: webIngress(withTLS("web.example")), mut: secret(cert(day, 90*day, "web.example")), want: []string{"E The certificate in web-tls is not valid yet"}},
		{name: "expires soon", ing: webIngress(withTLS("web.example")), mut: secret(cert(-80*day, 10*day+time.Hour, "web.example")), want: []string{"W The certificate in web-tls expires in 10d"}, not: "E "},
		{name: "short-lived", ing: webIngress(withTLS("web.example")), mut: secret(cert(-day, 5*day, "web.example"))},
		{name: "secret missing", ing: webIngress(withTLS("web.example")), want: []string{"E Secret web-tls does not exist"}},
		{name: "secret unreadable", ing: webIngress(withTLS("web.example")), mut: func(f *ingressFacts) { f.secretsErr = map[string]error{"web-tls": forbidden} },
			want: []string{"I Not checked: the TLS secret web-tls"}, not: "E "},
		{name: "no key, wrong type", ing: webIngress(withTLS("web.example")), mut: secret(cert(-day, 60*day, "web.example"), func(s *corev1.Secret) {
			s.Type = corev1.SecretTypeOpaque
			delete(s.Data, "tls.key")
		}), want: []string{"E Secret web-tls has no tls.key", "W Secret web-tls is not of type kubernetes.io/tls"}},
		{name: "not a certificate", ing: webIngress(withTLS("web.example")), mut: secret(cert(-day, 60*day), func(s *corev1.Secret) { s.Data["tls.crt"] = []byte("hello") }),
			want: []string{"E Secret web-tls holds no readable certificate"}},
		{name: "certificate of the controller", ing: webIngress(func(i *networkingv1.Ingress) {
			i.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{"web.example"}}}
		})},
	} {
		f := ingressFacts{ing: c.ing, classes: good, services: map[string]*corev1.Service{"web": webService()},
			slices: map[string][]discoveryv1.EndpointSlice{"web": {sliceOf("web", "", "a1")}}}
		if c.mut != nil {
			c.mut(&f)
		}
		fs, rep := diagnoseIngress(f, now)
		got := diagText(fs)
		checkDiag(t, c.name, got, c.want, c.not)
		if all := got + fmt.Sprintf("%+v", *rep); strings.Contains(all, testKey) {
			t.Errorf("%s shows the key: %s", c.name, all)
		}
	}
}

func TestReportOfAnIngress(t *testing.T) {
	ctx := context.Background()
	ingRes, _ := relCatalog().Find("ingresses.networking.k8s.io")
	sl := sliceOf("web", "", "a1")
	ing := webIngress(func(i *networkingv1.Ingress) {
		i.Spec.TLS = []networkingv1.IngressTLS{{SecretName: "web-tls", Hosts: []string{"web.example"}}}
	})
	sec := tlsSecret(t, "web-tls", time.Now().Add(-time.Hour), time.Now().Add(2000*time.Hour), "web.example")
	class := &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "nginx"}}
	rep, err := relClient(ing, webService(), &sl, sec, class).Report(ctx, ingRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if got := diagText(rep.Findings); got != "" {
		t.Errorf("healthy: %s", got)
	}
	if r := rep.Ingress; r == nil || len(r.Routes) != 1 || !r.Routes[0].OK || len(r.Certs) != 1 || !r.Certs[0].OK {
		t.Errorf("ingress = %+v", rep.Ingress)
	}

	// many services: not one request for each
	objs := []runtime.Object{class}
	big := webIngress()
	big.Spec.Rules[0].HTTP.Paths = nil
	for i := range 40 {
		n := fmt.Sprintf("s%d", i)
		s := webService()
		s.Name = n
		sl := sliceOf(n, "", "a1")
		objs = append(objs, s, &sl)
		big.Spec.Rules[0].HTTP.Paths = append(big.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{Path: "/" + n, Backend: backend(n, 80, "")})
	}
	c := relClient(append(objs, big)...)
	if rep, err = c.Report(ctx, ingRes, "default", "web"); err != nil {
		t.Fatal(err)
	}
	if got := diagText(rep.Findings); got != "" {
		t.Errorf("many services: %s", got)
	}
	if n := len(c.Core.(*fake.Clientset).Actions()); n > 5 {
		t.Errorf("%d requests", n)
	}

	// everything refused: nothing is said to be broken, nor to be well
	c = relClient(ing, webService(), sec, class)
	c.Core.(*fake.Clientset).PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", errors.New("no"))
	})
	if rep, err = c.Report(ctx, ingRes, "default", "web"); err != nil {
		t.Fatal(err)
	}
	checkDiag(t, "refused", diagText(rep.Findings), []string{"I Not checked: its ingress class", "I Not checked: the service web", "I Not checked: the TLS secret web-tls"}, "E ")
}
