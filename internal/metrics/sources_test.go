package metrics

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func serverClient(t *testing.T, h http.HandlerFunc) *kube.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &kube.Client{Core: cs}
}

const services = `{"kind":"ServiceList","apiVersion":"v1","items":[
 {"metadata":{"name":"prometheus-operated","namespace":"mon"},"spec":{"ports":[{"port":9090}]}},
 {"metadata":{"name":"prometheus-node-exporter","namespace":"mon"},"spec":{"ports":[{"port":9090}]}},
 {"metadata":{"name":"prometheus-k8s","namespace":"mon"},"spec":{"ports":[{"port":9090}]}}]}`

func TestPrometheus(t *testing.T) {
	t.Setenv(EnvPrometheus, "")
	c := serverClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query().Get("query")
		switch {
		case r.URL.Path == "/api/v1/services":
			fmt.Fprint(w, services)
		case !strings.Contains(r.URL.Path, "/services/"):
			http.NotFound(w, r)
		case q == "bad":
			fmt.Fprint(w, `{"status":"error","error":"parse error"}`)
		case strings.HasSuffix(r.URL.Path, "/query_range"):
			fmt.Fprint(w, `{"status":"success","data":{"result":[{"values":[[1700000000,"1.5"],[1700000060,"NaN"],[1]]}]}}`)
		default:
			fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"pod":"a"},"value":[1,"2"]},{"metric":{"pod":"b"},"value":[1,"+Inf"]}]}}`)
		}
	})
	p := DiscoverPrometheus(t.Context(), c)
	if p == nil || p.Name() != "Prometheus mon/prometheus-k8s" || p.Live() {
		t.Fatalf("found %+v", p)
	}
	got, err := p.Instant(t.Context(), "x", "pod")
	if err != nil || got["a"] != 2 || got["b"] != 0 {
		t.Errorf("instant %v %v", got, err)
	}
	by, _ := p.InstantBy(t.Context(), "x", func(l map[string]string) string { return "pod/" + l["pod"] })
	if by["pod/a"] != 2 {
		t.Errorf("by %v", by)
	}
	if _, err := p.Instant(t.Context(), "bad", "pod"); err == nil || !strings.Contains(err.Error(), "parse error") {
		t.Errorf("err = %v", err)
	}
	res, err := p.Fetch(t.Context(), Target{Kind: TargetPods, Namespace: "x", PodPattern: "a"}, time.Hour)
	if err != nil || len(res.Series) != len(All) || len(res.Series[CPU]) != 2 || res.Series[CPU][0].V != 1.5 || res.Series[CPU][1].V != 0 {
		t.Errorf("fetch %+v %v", res, err)
	}
	if raw, err := p.Get(t.Context(), "/api/v1/query", nil); err != nil || len(raw) == 0 {
		t.Error(err)
	}
	t.Setenv(EnvPrometheus, "mon/other:9090")
	if p := DiscoverPrometheus(t.Context(), c); p == nil || p.Name() != "Prometheus mon/other" {
		t.Errorf("%s is ignored: %+v", EnvPrometheus, p)
	}
	t.Setenv(EnvPrometheus, "nonsense")
	if DiscoverPrometheus(t.Context(), c) != nil {
		t.Error("an invalid setting must not fall back to another server")
	}
}

func TestKubelet(t *testing.T) {
	var calls atomic.Int64
	c := serverClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/nodes/n1/") {
			http.Error(w, "no such node", http.StatusNotFound)
			return
		}
		rx := calls.Add(1) * 1000
		fmt.Fprintf(w, `{"node":{"nodeName":"n1","cpu":{"usageNanoCores":2000000000},"memory":{"workingSetBytes":100},
		 "network":{"interfaces":[{"name":"lo","rxBytes":9,"txBytes":9},{"name":"eth0","rxBytes":%d,"txBytes":%d}]}},
		 "pods":[{"podRef":{"name":"web-1","namespace":"x"},"cpu":{"usageNanoCores":500000000},"memory":{"workingSetBytes":10},"network":{"rxBytes":%d,"txBytes":0}},
		  {"podRef":{"name":"web-1","namespace":"other"},"cpu":{"usageNanoCores":500000000}}]}`, rx, rx, rx)
	})
	last := func(res Result, m Metric) float64 {
		pts := res.Series[m]
		if len(pts) == 0 {
			return -1
		}
		return pts[len(pts)-1].V
	}
	pods := Target{Kind: TargetPods, Namespace: "x", PodPattern: "^web-", Pods: []PodRef{{Name: "web-1", Node: "n1"}}}
	k := NewKubelet(c, time.Hour)
	res, err := k.Fetch(t.Context(), pods, time.Hour)
	if err != nil || last(res, CPU) != 0.5 || last(res, Memory) != 10 || last(res, NetIn) != -1 {
		t.Fatalf("first sample %+v %v", res.Series, err)
	}
	time.Sleep(5 * time.Millisecond)
	if res, _ = k.Fetch(t.Context(), pods, time.Hour); last(res, NetIn) <= 0 || len(res.Series[CPU]) != 2 {
		t.Errorf("second sample %+v", res.Series)
	}
	node, err := NewKubelet(c, time.Hour).Fetch(t.Context(), Target{Kind: TargetNode, Node: "n1"}, time.Hour)
	if err != nil || last(node, CPU) != 2 || last(node, Memory) != 100 {
		t.Errorf("node %+v %v", node.Series, err)
	}
	if _, err := NewKubelet(c, time.Hour).Fetch(t.Context(), Target{Kind: TargetNode, Node: "n2"}, time.Hour); err == nil {
		t.Error("no error for a node that does not answer")
	}
	if _, err := NewKubelet(c, time.Hour).Fetch(t.Context(), Target{Kind: TargetPods, PodPattern: "x"}, time.Hour); err == nil {
		t.Error("no error without scheduled pods")
	}
	sum, err := FetchSummary(t.Context(), c, "n1")
	if err != nil {
		t.Fatal(err)
	}
	s := NewPodSampler()
	s.Nodes([]*Summary{sum})
	time.Sleep(5 * time.Millisecond)
	sum2, _ := FetchSummary(t.Context(), c, "n1")
	if u := s.Nodes([]*Summary{sum2})["n1"]; u.CPU != 2 || u.RxRate <= 0 {
		t.Errorf("node usage %+v", u)
	}
}
