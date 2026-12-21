package metrics

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestSizingQueries(t *testing.T) {
	qs := sizingQueries("shop", `^we\.b-[0-9]+$`, "^web-db$", 7*24*time.Hour)
	if len(qs) != len(sizingOrder) || len(qs) != len(sizingNames) {
		t.Errorf("%d queries, %d in order, %d names", len(qs), len(sizingOrder), len(sizingNames))
	}
	for id, q := range qs {
		if !strings.Contains(q, `namespace="shop",pod=~"^we\\.b-[0-9]+$",pod!~"^web-db$"`) {
			t.Errorf("%s does not select the pods: %s", id, q)
		}
		for _, p := range []string{"()", "[]", "{}"} {
			if strings.Count(q, p[:1]) != strings.Count(q, p[1:]) {
				t.Errorf("%s: unbalanced %s: %s", id, p, q)
			}
		}
	}
	if q := sizingQueries("shop", "x", "", time.Hour)["cpu95"]; q != `quantile_over_time(0.95, (max by (container) (rate(container_cpu_usage_seconds_total{namespace="shop",pod=~"x",container!="",container!="POD"}[300s])))[3600s:300s])` {
		t.Error(q)
	}
}

func TestSizing(t *testing.T) {
	t.Setenv(EnvPrometheus, "mon/prometheus:9090")
	broken := ""
	c := serverClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		series := func(s ...string) {
			fmt.Fprintf(w, `{"status":"success","data":{"result":[%s]}}`, strings.Join(s, ","))
		}
		app := func(v string) { series(fmt.Sprintf(`{"metric":{"container":"app"},"value":[1,%q]}`, v)) }
		pod := func(p, v string) string {
			return fmt.Sprintf(`{"metric":{"container":"app","pod":%q},"value":[1,%q]}`, p, v)
		}
		if broken != "" && strings.Contains(q, broken) {
			fmt.Fprint(w, `{"status":"error","error":"too many samples"}`)
			return
		}
		switch {
		case strings.HasPrefix(q, "count_over_time"):
			app("86400")
		case strings.HasPrefix(q, "quantile_over_time(0.5,"):
			app("0.1")
		case strings.HasPrefix(q, "quantile_over_time(0.95, (max by (container) (rate"):
			app("0.2")
		case strings.HasPrefix(q, "max_over_time"):
			app("0.9")
		case strings.HasPrefix(q, "quantile_over_time(0.95"):
			app("1000")
		case strings.HasPrefix(q, "max by (container) (max_over_time(container_memory"):
			app("2000")
		case strings.Contains(q, "cfs_throttled"):
			app("0.25")
		case strings.Contains(q, "restarts_total"):
			app("3")
		case strings.Contains(q, "resource_limits"):
			series(pod("web-a", "2048"), pod("web-b", "1024"))
		case strings.Contains(q, "oom_events"):
			series(pod("web-a", "1"))
		case strings.Contains(q, "last_terminated_reason"):
			series(pod("web-a", "1"), pod("web-b", "1"))
		default:
			fmt.Fprint(w, `{"status":"success","data":{"result":[]}}`)
		}
	})
	p := DiscoverPrometheus(t.Context(), c)
	if p == nil {
		t.Fatal("no Prometheus")
	}
	got, failed, err := p.Sizing(t.Context(), "shop", "x", "")
	want := kube.ContainerUsage{Covered: 24 * time.Hour, HasCPU: true, CPUP50: 0.1, CPUP95: 0.2, CPUMax: 0.9, HasMemory: true, MemP95: 1000, MemMax: 2000,
		ThrottleKnown: true, Throttled: 0.25, OOMKnown: true, OOMPods: 2, OOMLimit: 2048}
	if err != nil || len(failed) != 0 || len(got) != 1 || got["app"] != want {
		t.Errorf("%+v\nwant %+v\nfailed %v, err %v", got["app"], want, failed, err)
	}
	// a query that fails is told, and what it gives is not taken for zero
	broken = "last_terminated_reason"
	got, failed, err = p.Sizing(t.Context(), "shop", "x", "")
	if err != nil || len(failed) != 2 || !strings.Contains(failed[0], "OOM kills (prometheus: too many samples)") || got["app"].OOMKnown {
		t.Errorf("failed %v, err %v, %+v", failed, err, got["app"])
	}
	broken = "container"
	if _, _, err = p.Sizing(t.Context(), "shop", "x", ""); err == nil {
		t.Error("everything failed and no error")
	}
}
