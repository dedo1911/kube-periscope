package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Prometheus queries a Prometheus server in the cluster through the API
// server's service proxy.
type Prometheus struct {
	c   *kube.Client
	svc kube.ServiceRef
}

// EnvPrometheus overrides discovery: "namespace/service:port".
const EnvPrometheus = "KSCOPE_PROMETHEUS"

var excluded = []string{"alertmanager", "operator", "node-exporter", "kube-state", "pushgateway", "adapter", "blackbox", "grafana"}

// DiscoverPrometheus looks for a Prometheus service (port 9090, a name
// containing "prometheus") and checks that it answers. It returns nil when
// there is none or it is unreachable.
func DiscoverPrometheus(ctx context.Context, c *kube.Client) *Prometheus {
	if v := os.Getenv(EnvPrometheus); v != "" {
		if ref, err := kube.ParseServiceRef(v); err == nil {
			p := &Prometheus{c: c, svc: ref}
			if p.ping(ctx) == nil {
				return p
			}
		}
		return nil
	}
	var candidates []kube.ServiceRef
	_, _ = c.FindService(ctx, func(ns, name string, ports []int32, _ []string) (string, bool) {
		n := strings.ToLower(name)
		if !strings.Contains(n, "prometheus") && !strings.Contains(n, "victoria") && !strings.Contains(n, "vmsingle") {
			return "", false
		}
		for _, x := range excluded {
			if strings.Contains(n, x) {
				return "", false
			}
		}
		for _, p := range ports {
			if p == 9090 || p == 8428 || p == 8481 {
				candidates = append(candidates, kube.ServiceRef{Namespace: ns, Name: name, Port: strconv.Itoa(int(p))})
			}
		}
		return "", false // keep scanning: collect all candidates
	})
	// Prefer regular services over headless ones like prometheus-operated.
	for pass := 0; pass < 2; pass++ {
		for _, ref := range candidates {
			if (pass == 0) == (ref.Name == "prometheus-operated") {
				continue
			}
			p := &Prometheus{c: c, svc: ref}
			if p.ping(ctx) == nil {
				return p
			}
		}
	}
	return nil
}

// Name describes the source.
func (p *Prometheus) Name() string { return "Prometheus " + p.svc.Namespace + "/" + p.svc.Name }

// Live is false: Prometheus has history.
func (p *Prometheus) Live() bool { return false }

func (p *Prometheus) ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := p.query(ctx, "/api/v1/query", map[string]string{"query": "vector(1)"})
	return err
}

type promResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
			Values [][]any           `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (p *Prometheus) query(ctx context.Context, path string, params map[string]string) (*promResponse, error) {
	raw, err := p.c.ServiceGet(ctx, p.svc, path, params)
	if err != nil {
		return nil, err
	}
	var r promResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("prometheus: %s", r.Error)
	}
	return &r, nil
}

// Instant runs an instant query and returns one value per series, keyed by
// the given label.
func (p *Prometheus) Instant(ctx context.Context, q, label string) (map[string]float64, error) {
	r, err := p.query(ctx, "/api/v1/query", map[string]string{"query": q})
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, s := range r.Data.Result {
		if len(s.Value) == 2 {
			out[s.Metric[label]] = parseValue(s.Value[1])
		}
	}
	return out, nil
}

func parseValue(v any) float64 {
	s, _ := v.(string)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

// rangeQuery returns the first series of a range query.
func (p *Prometheus) rangeQuery(ctx context.Context, q string, from, to time.Time, step time.Duration) ([]Point, error) {
	r, err := p.query(ctx, "/api/v1/query_range", map[string]string{
		"query": q,
		"start": strconv.FormatInt(from.Unix(), 10),
		"end":   strconv.FormatInt(to.Unix(), 10),
		"step":  strconv.Itoa(int(step.Seconds())),
	})
	if err != nil {
		return nil, err
	}
	if len(r.Data.Result) == 0 {
		return nil, nil
	}
	var pts []Point
	for _, v := range r.Data.Result[0].Values {
		if len(v) != 2 {
			continue
		}
		ts, _ := v[0].(float64)
		pts = append(pts, Point{T: time.Unix(int64(ts), 0), V: parseValue(v[1])})
	}
	return pts, nil
}

// Step returns the query resolution for a window (about 150 points).
func Step(window time.Duration) time.Duration {
	return max(window/150, 15*time.Second).Round(time.Second)
}

func rateWindow(step time.Duration) string {
	return fmt.Sprintf("%ds", int(max(2*step, 2*time.Minute).Seconds()))
}

// Queries returns the PromQL of each metric for a target.
func Queries(t Target, step time.Duration) map[Metric][]string {
	w := rateWindow(step)
	if t.Kind == TargetNode {
		join := fmt.Sprintf(` * on(instance) group_left(nodename) node_uname_info{nodename=%q}`, t.Node)
		netDev := `device!~"lo|veth.*|lxc.*|cilium.*|cali.*|flannel.*|cni.*|docker.*|br-.*|vxlan.*|genev.*|tunl.*|kube-ipvs.*|virbr.*"`
		disk := `device!~"dm-.*|loop.*|sr.*|ram.*|nbd.*|drbd.*|zram.*"`
		cadv := fmt.Sprintf(`node=%q,container!="",container!="POD"`, t.Node)
		return map[Metric][]string{
			// node-exporter first, cAdvisor (sum of the containers) as fallback
			CPU: {fmt.Sprintf(`sum(rate(node_cpu_seconds_total{mode!~"idle|iowait|steal"}[%s])%s)`, w, join),
				fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{%s}[%s]))`, cadv, w)},
			Memory: {fmt.Sprintf(`sum((node_memory_MemTotal_bytes - node_memory_MemAvailable_bytes)%s)`, join),
				fmt.Sprintf(`sum(container_memory_working_set_bytes{%s})`, cadv)},
			NetIn:     {fmt.Sprintf(`sum(rate(node_network_receive_bytes_total{%s}[%s])%s)`, netDev, w, join)},
			NetOut:    {fmt.Sprintf(`sum(rate(node_network_transmit_bytes_total{%s}[%s])%s)`, netDev, w, join)},
			DiskRead:  {fmt.Sprintf(`sum(rate(node_disk_read_bytes_total{%s}[%s])%s)`, disk, w, join)},
			DiskWrite: {fmt.Sprintf(`sum(rate(node_disk_written_bytes_total{%s}[%s])%s)`, disk, w, join)},
		}
	}
	sel := fmt.Sprintf(`namespace=%q,pod=~%q`, t.Namespace, t.PodPattern)
	ctr := sel + `,container!="",container!="POD"`
	return map[Metric][]string{
		CPU:       {fmt.Sprintf(`sum(rate(container_cpu_usage_seconds_total{%s}[%s]))`, ctr, w)},
		Memory:    {fmt.Sprintf(`sum(container_memory_working_set_bytes{%s})`, ctr)},
		NetIn:     {fmt.Sprintf(`sum(rate(container_network_receive_bytes_total{%s}[%s]))`, sel, w)},
		NetOut:    {fmt.Sprintf(`sum(rate(container_network_transmit_bytes_total{%s}[%s]))`, sel, w)},
		DiskRead:  {fmt.Sprintf(`sum(rate(container_fs_reads_bytes_total{%s}[%s]))`, ctr, w)},
		DiskWrite: {fmt.Sprintf(`sum(rate(container_fs_writes_bytes_total{%s}[%s]))`, ctr, w)},
	}
}

// Fetch queries every metric over the window.
func (p *Prometheus) Fetch(ctx context.Context, t Target, window time.Duration) (Result, error) {
	to := time.Now()
	from := to.Add(-window)
	step := Step(window)
	res := Result{Series: map[Metric][]Point{}, From: from, To: to, Source: p.Name()}
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		first error
	)
	for m, qs := range Queries(t, step) {
		wg.Add(1)
		go func(m Metric, qs []string) {
			defer wg.Done()
			for _, q := range qs {
				pts, err := p.rangeQuery(ctx, q, from, to, step)
				mu.Lock()
				if err != nil && first == nil {
					first = err
				}
				if len(pts) > 0 {
					res.Series[m] = pts
					mu.Unlock()
					return
				}
				mu.Unlock()
			}
		}(m, qs)
	}
	wg.Wait()
	if len(res.Series) == 0 && first != nil {
		return res, first
	}
	return res, nil
}

// InstantBy runs an instant query and keys each series with key(labels).
func (p *Prometheus) InstantBy(ctx context.Context, q string, key func(map[string]string) string) (map[string]float64, error) {
	r, err := p.query(ctx, "/api/v1/query", map[string]string{"query": q})
	if err != nil {
		return nil, err
	}
	out := map[string]float64{}
	for _, s := range r.Data.Result {
		if len(s.Value) == 2 {
			out[key(s.Metric)] = parseValue(s.Value[1])
		}
	}
	return out, nil
}

// Get performs a raw GET on the Prometheus HTTP API (e.g. /api/v1/targets).
func (p *Prometheus) Get(ctx context.Context, path string, params map[string]string) ([]byte, error) {
	return p.c.ServiceGet(ctx, p.svc, path, params)
}
