package kube

import (
	"context"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ServiceRef points at a service port reached through the API server proxy
// (no port-forward needed, the user's credentials apply).
type ServiceRef struct {
	Namespace string
	Name      string
	Port      string // number or name
	Scheme    string // "http" (default) or "https"
}

func (s ServiceRef) String() string { return s.Namespace + "/" + s.Name + ":" + s.Port }

// ServiceGet performs a GET on path of the service, through the API server.
func (c *Client) ServiceGet(ctx context.Context, s ServiceRef, path string, params map[string]string) ([]byte, error) {
	scheme := s.Scheme
	if scheme == "" {
		scheme = "http"
	}
	return c.Core.CoreV1().Services(s.Namespace).ProxyGet(scheme, s.Name, s.Port, path, params).DoRaw(ctx)
}

// ServiceGetWith is ServiceGet with request headers. What the service answers
// to a request it refuses is in the error.
func (c *Client) ServiceGetWith(ctx context.Context, s ServiceRef, path string, params, headers map[string]string) ([]byte, error) {
	name := s.Name + ":" + s.Port
	if s.Scheme != "" {
		name = s.Scheme + ":" + name
	}
	req := c.Core.CoreV1().RESTClient().Get().Namespace(s.Namespace).Resource("services").SubResource("proxy").Name(name).Suffix(path)
	for k, v := range params {
		req = req.Param(k, v)
	}
	for k, v := range headers {
		req = req.SetHeader(k, v)
	}
	raw, err := req.DoRaw(ctx)
	if msg := FirstLine(strings.TrimSpace(string(raw))); err != nil && msg != "" && len(msg) < 500 && !strings.HasPrefix(msg, "<") {
		return nil, fmt.Errorf("%s: %s", s, msg)
	}
	return raw, err
}

// FindService returns the first service (in all namespaces) for which match
// returns a port. It returns false when nothing matches or services cannot
// be listed.
func (c *Client) FindService(ctx context.Context, match func(ns, name string, ports []int32, portNames []string) (string, bool)) (ServiceRef, bool) {
	l, err := c.Core.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return ServiceRef{}, false
	}
	for _, s := range l.Items {
		var ports []int32
		var names []string
		for _, p := range s.Spec.Ports {
			ports = append(ports, p.Port)
			names = append(names, p.Name)
		}
		if port, ok := match(s.Namespace, s.Name, ports, names); ok {
			return ServiceRef{Namespace: s.Namespace, Name: s.Name, Port: port}, true
		}
	}
	return ServiceRef{}, false
}

// ParseServiceRef parses "namespace/name:port".
func ParseServiceRef(s string) (ServiceRef, error) {
	nsName, port, ok := strings.Cut(s, ":")
	ns, name, ok2 := strings.Cut(nsName, "/")
	if !ok || !ok2 || ns == "" || name == "" || port == "" {
		return ServiceRef{}, fmt.Errorf("invalid service %q, want namespace/name:port", s)
	}
	return ServiceRef{Namespace: ns, Name: name, Port: port}, nil
}

// NodeSummary fetches the kubelet's stats summary of a node (needs the
// nodes/proxy permission).
func (c *Client) NodeSummary(ctx context.Context, node string) ([]byte, error) {
	return c.Core.CoreV1().RESTClient().Get().AbsPath("/api/v1/nodes/" + node + "/proxy/stats/summary").DoRaw(ctx)
}
