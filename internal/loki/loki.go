// Package loki reads past logs from a Loki server in the cluster: those of
// pods that no longer exist, or older than what the nodes keep.
package loki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// EnvService overrides discovery: "namespace/service:port".
const EnvService = "KSCOPE_LOKI"

// Labels are the names of the labels that tell where a line comes from.
type Labels struct {
	Namespace string `json:"namespace,omitempty"`
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
}

// Options choose the server and how to read it; what is empty is found out.
type Options struct {
	Service string // "namespace/service:port"
	Tenant  string // X-Scope-OrgID, for a Loki with several tenants
	Labels  Labels
}

// Client queries a Loki server through the API server's service proxy.
type Client struct {
	get    func(ctx context.Context, path string, params map[string]string) ([]byte, error)
	name   string
	labels Labels
	// podLabel tells that the pod is a label of the streams; else it is in
	// the structured metadata of the lines (OpenTelemetry), and filtered there.
	podLabel bool
}

// Name describes the server.
func (l *Client) Name() string { return l.name }

// naming are the label names of the usual collectors: Promtail, Alloy and
// Fluent Bit, then the OpenTelemetry collector.
var naming = []Labels{
	{"namespace", "pod", "container"},
	{"k8s_namespace_name", "k8s_pod_name", "k8s_container_name"},
	{"kubernetes_namespace_name", "kubernetes_pod_name", "kubernetes_container_name"},
}

// Discover looks for a Loki service and checks that it answers. It returns
// nil when there is none; err tells why a configured one does not work.
func Discover(ctx context.Context, c *kube.Client, o Options) (*Client, error) {
	svc := o.Service
	if svc == "" {
		svc = os.Getenv(EnvService)
	}
	var refs []kube.ServiceRef
	if svc != "" {
		ref, err := kube.ParseServiceRef(svc)
		if err != nil {
			return nil, fmt.Errorf("loki: %w", err)
		}
		refs = []kube.ServiceRef{ref}
	} else {
		refs = candidates(ctx, c)
	}
	var first error
	for _, ref := range refs {
		var headers map[string]string
		if o.Tenant != "" {
			headers = map[string]string{"X-Scope-OrgID": o.Tenant}
		}
		l := &Client{name: "Loki " + ref.String(), get: func(ctx context.Context, path string, params map[string]string) ([]byte, error) {
			return c.ServiceGetWith(ctx, ref, path, params, headers)
		}}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := l.learn(pctx, o.Labels)
		cancel()
		if err == nil {
			return l, nil
		}
		if first == nil {
			first = fmt.Errorf("%s: %w", ref, err)
		}
	}
	if svc == "" {
		return nil, nil // nothing was asked for: what was found may not even be Loki
	}
	return nil, first
}

// candidates are the services that may answer queries, the best first.
func candidates(ctx context.Context, c *kube.Client) []kube.ServiceRef {
	type cand struct {
		ref  kube.ServiceRef
		rank int
	}
	var cs []cand
	c.FindService(ctx, func(ns, name string, ports []int32, _ []string) (string, bool) {
		if rank, port := rankService(strings.ToLower(name), ports); rank >= 0 {
			cs = append(cs, cand{kube.ServiceRef{Namespace: ns, Name: name, Port: strconv.Itoa(int(port))}, rank})
		}
		return "", false // keep scanning: collect them all
	})
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].rank < cs[j].rank })
	out := make([]kube.ServiceRef, len(cs))
	for i, x := range cs {
		out[i] = x.ref
	}
	return out
}

// rankService tells how likely a service is to answer queries, -1: it is not
// one of Loki's, or does something else.
func rankService(name string, ports []int32) (int, int32) {
	if !strings.Contains(name, "loki") {
		return -1, 0
	}
	if strings.Contains(name, "gateway") {
		for _, p := range []int32{80, 8080} {
			if slices.Contains(ports, p) {
				return 0, p
			}
		}
	}
	if !slices.Contains(ports, 3100) {
		return -1, 0
	}
	for _, x := range []string{"headless", "memberlist", "canary", "cache", "compactor", "distributor", "ingester", "ruler", "index", "bloom", "write", "backend", "scheduler", "promtail"} {
		if strings.Contains(name, x) {
			return -1, 0
		}
	}
	if strings.Contains(name, "query") || strings.Contains(name, "read") {
		return 1, 3100
	}
	return 2, 3100
}

// learn finds how the server names the labels of the pods.
func (l *Client) learn(ctx context.Context, want Labels) error {
	raw, err := l.get(ctx, "/loki/api/v1/labels", nil)
	if err != nil {
		return err
	}
	var r struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || r.Status != "success" {
		return errors.New("it does not answer as Loki does")
	}
	l.labels = naming[0]
	for _, n := range naming {
		if slices.Contains(r.Data, n.Namespace) {
			l.labels = n
			break
		}
	}
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&l.labels.Namespace, want.Namespace)
	set(&l.labels.Pod, want.Pod)
	set(&l.labels.Container, want.Container)
	// Without any data yet nothing is known: take the usual way.
	l.podLabel = len(r.Data) == 0 || slices.Contains(r.Data, l.labels.Pod)
	return nil
}

// Query selects log lines.
type Query struct {
	Namespace  string
	PodPattern string // regular expression matching the pod names, "": all
	Container  string // "": all
	From, To   time.Time
	Limit      int // the latest lines
}

// Line is a log line and where it comes from.
type Line struct {
	Time           time.Time
	Pod, Container string
	Text           string
}

// logQL is the LogQL of q.
func (l *Client) logQL(q Query) string {
	sel := fmt.Sprintf("%s=%q", l.labels.Namespace, q.Namespace)
	var filter string
	if q.PodPattern != "" {
		if l.podLabel {
			sel += fmt.Sprintf(", %s=~%q", l.labels.Pod, q.PodPattern)
		} else {
			filter += fmt.Sprintf(" | %s=~%q", l.labels.Pod, q.PodPattern)
		}
	}
	if q.Container != "" {
		// As a filter it works both on a label and on structured metadata.
		filter += fmt.Sprintf(" | %s=%q", l.labels.Container, q.Container)
	}
	return "{" + sel + "}" + filter
}

// pageSize is how many lines a request asks for: more than 5000 are refused
// by Loki's default limits.
const pageSize = 5000

// Lines returns the lines of q, the oldest first; more tells that older ones
// were left out because of the limit.
func (l *Client) Lines(ctx context.Context, q Query) (lines []Line, more bool, err error) {
	end := q.To
	// Lines with the time of the end of a page come again with the next one.
	type id struct {
		ts   int64
		pod  string
		ctr  string
		text string
	}
	seen := map[id]bool{}
	for len(lines) < q.Limit {
		n := min(pageSize, q.Limit-len(lines)+len(seen)) // those seen come again
		page, err := l.page(ctx, q, end, n)
		if err != nil {
			return nil, false, err
		}
		fresh := 0
		oldest := end
		next := map[id]bool{}
		for _, x := range page {
			k := id{x.Time.UnixNano(), x.Pod, x.Container, x.Text}
			if x.Time.Before(oldest) {
				oldest = x.Time
			}
			if !seen[k] {
				lines = append(lines, x)
				fresh++
			}
		}
		if len(page) < n {
			break // everything was read
		}
		if len(lines) >= q.Limit || fresh == 0 {
			more = true
			break
		}
		for _, x := range page {
			if x.Time.Equal(oldest) {
				next[id{x.Time.UnixNano(), x.Pod, x.Container, x.Text}] = true
			}
		}
		seen = next
		end = oldest.Add(1) // the end is not included
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].Time.Before(lines[j].Time) })
	return lines, more, nil
}

func (l *Client) page(ctx context.Context, q Query, end time.Time, n int) ([]Line, error) {
	raw, err := l.get(ctx, "/loki/api/v1/query_range", map[string]string{
		"query": l.logQL(q), "start": strconv.FormatInt(q.From.UnixNano(), 10), "end": strconv.FormatInt(end.UnixNano(), 10),
		"limit": strconv.Itoa(n), "direction": "backward",
	})
	if err != nil {
		return nil, err
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Stream map[string]string   `json:"stream"`
				Values [][]json.RawMessage `json:"values"` // time, line and, in some versions, metadata
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("loki: %w", err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("loki: %s", kube.FirstLine(string(raw)))
	}
	var out []Line
	for _, s := range r.Data.Result {
		for _, v := range s.Values {
			var ts, text string
			if len(v) < 2 || json.Unmarshal(v[0], &ts) != nil || json.Unmarshal(v[1], &text) != nil {
				continue
			}
			ns, err := strconv.ParseInt(ts, 10, 64)
			if err != nil {
				continue
			}
			out = append(out, Line{Time: time.Unix(0, ns), Pod: s.Stream[l.labels.Pod], Container: s.Stream[l.labels.Container],
				Text: strings.TrimRight(text, "\r\n")})
		}
	}
	return out, nil
}

// Pods lists the pods of a namespace with lines in a time range, those that
// no longer exist included.
func (l *Client) Pods(ctx context.Context, ns string, from, to time.Time) ([]string, error) {
	set := map[string]bool{}
	if l.podLabel {
		raw, err := l.get(ctx, "/loki/api/v1/label/"+l.labels.Pod+"/values", map[string]string{
			"query": l.logQL(Query{Namespace: ns}), "start": strconv.FormatInt(from.UnixNano(), 10), "end": strconv.FormatInt(to.UnixNano(), 10),
		})
		if err != nil {
			return nil, err
		}
		var r struct {
			Data []string `json:"data"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("loki: %w", err)
		}
		for _, p := range r.Data {
			set[p] = true
		}
	} else {
		lines, _, err := l.Lines(ctx, Query{Namespace: ns, From: from, To: to, Limit: pageSize})
		if err != nil {
			return nil, err
		}
		for _, x := range lines {
			set[x.Pod] = true
		}
	}
	delete(set, "")
	out := make([]string, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}
