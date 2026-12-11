package metrics

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPodPatternFor(t *testing.T) {
	cases := []struct {
		kind, name string
		match      []string
		noMatch    []string
	}{
		{"Deployment", "web", []string{"web-5c8b7d9f4-qq81z", "web-7d9f8-x2k4p"}, []string{"web-api-5c8b7d9f4-qq81z", "web"}},
		{"StatefulSet", "db", []string{"db-0", "db-12"}, []string{"db-a", "dbx-0"}},
		{"DaemonSet", "cilium", []string{"cilium-jrgzv"}, []string{"cilium-envoy-l6ftc", "cilium-operator-6ff4458d7f-8dj5g"}},
		{"Pod", "a.b", []string{"a.b"}, []string{"axb"}},
	}
	for _, c := range cases {
		re := regexp.MustCompile(PodPatternFor(c.kind, c.name))
		for _, s := range c.match {
			if !re.MatchString(s) {
				t.Errorf("%s %s should match %s", c.kind, c.name, s)
			}
		}
		for _, s := range c.noMatch {
			if re.MatchString(s) {
				t.Errorf("%s %s should not match %s", c.kind, c.name, s)
			}
		}
	}
}

func TestQueries(t *testing.T) {
	q := Queries(Target{Kind: TargetPods, Namespace: "web", PodPattern: "^api-.*$"}, time.Minute)
	if len(q) != len(All) {
		t.Fatalf("queries for %d metrics", len(q))
	}
	if !strings.Contains(q[CPU][0], `namespace="web",pod=~"^api-.*$"`) || !strings.Contains(q[CPU][0], "[120s]") {
		t.Errorf("cpu query: %s", q[CPU][0])
	}
	n := Queries(Target{Kind: TargetNode, Node: "node1"}, time.Minute)
	if len(n[CPU]) != 2 || !strings.Contains(n[CPU][0], `nodename="node1"`) || !strings.Contains(n[CPU][1], `node="node1"`) {
		t.Errorf("node cpu queries (node-exporter, then cAdvisor): %v", n[CPU])
	}
}

func TestFormatAndStep(t *testing.T) {
	if CPU.Format(0.25) != "250m" || CPU.Format(2.5) != "2.50" {
		t.Error("cpu format")
	}
	if Memory.Format(3<<30) != "3.0Gi" || NetIn.Format(2048) != "2.0Ki/s" || Bytes(512) != "512B" {
		t.Errorf("bytes format: %s %s", Memory.Format(3<<30), NetIn.Format(2048))
	}
	if Step(time.Hour) != 24*time.Second || Step(5*time.Minute) != 15*time.Second {
		t.Errorf("step: %v %v", Step(time.Hour), Step(5*time.Minute))
	}
}

func TestPodSamplerRates(t *testing.T) {
	mk := func(rx, tx uint64) *Summary {
		s := &Summary{}
		s.Node.NodeName = "n1"
		s.Pods = append(s.Pods, s.Pods...)
		var p = struct {
			PodRef struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"podRef"`
			CPU struct {
				UsageNanoCores *uint64 `json:"usageNanoCores"`
			} `json:"cpu"`
			Memory struct {
				WorkingSetBytes *uint64 `json:"workingSetBytes"`
			} `json:"memory"`
			Network netStats `json:"network"`
		}{}
		p.PodRef.Name, p.PodRef.Namespace = "web-1", "default"
		p.Network.RxBytes, p.Network.TxBytes = &rx, &tx
		s.Pods = append(s.Pods, p)
		return s
	}
	smp := NewPodSampler()
	u := smp.Pods([]*Summary{mk(1000, 500)})["default/web-1"]
	if u.RxRate != 0 {
		t.Error("no rate from a single sample")
	}
	time.Sleep(20 * time.Millisecond)
	u = smp.Pods([]*Summary{mk(3000, 500)})["default/web-1"]
	if u.RxRate <= 0 || u.TxRate != 0 {
		t.Errorf("rates: %+v", u)
	}
}
