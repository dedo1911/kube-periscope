package metrics

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Summary is the subset of the kubelet stats summary that Periscope reads.
type Summary struct {
	Node struct {
		NodeName string `json:"nodeName"`
		CPU      struct {
			UsageNanoCores *uint64 `json:"usageNanoCores"`
		} `json:"cpu"`
		Memory struct {
			WorkingSetBytes *uint64 `json:"workingSetBytes"`
		} `json:"memory"`
		Network netStats `json:"network"`
	} `json:"node"`
	Pods []struct {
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
	} `json:"pods"`
}

type netStats struct {
	RxBytes    *uint64 `json:"rxBytes"`
	TxBytes    *uint64 `json:"txBytes"`
	Interfaces []struct {
		Name    string  `json:"name"`
		RxBytes *uint64 `json:"rxBytes"`
		TxBytes *uint64 `json:"txBytes"`
	} `json:"interfaces"`
}

// totals returns the received and sent bytes, summing the interfaces when
// the default one is not reported.
func (n netStats) totals() (rx, tx uint64, ok bool) {
	if n.RxBytes != nil && n.TxBytes != nil {
		return *n.RxBytes, *n.TxBytes, true
	}
	for _, i := range n.Interfaces {
		if i.Name == "lo" || i.RxBytes == nil || i.TxBytes == nil {
			continue
		}
		rx += *i.RxBytes
		tx += *i.TxBytes
		ok = true
	}
	return rx, tx, ok
}

func val(p *uint64) float64 {
	if p == nil {
		return 0
	}
	return float64(*p)
}

// FetchSummary fetches and decodes a node's stats summary.
func FetchSummary(ctx context.Context, c *kube.Client, node string) (*Summary, error) {
	raw, err := c.NodeSummary(ctx, node)
	if err != nil {
		return nil, err
	}
	var s Summary
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("kubelet summary: %w", err)
	}
	return &s, nil
}

// PodUsage is the instant usage of a pod from the kubelet.
type PodUsage struct {
	CPU    float64 // cores
	Memory float64
	RxRate float64 // bytes/s, 0 until two samples were taken
	TxRate float64
	rx, tx uint64
	at     time.Time
}

// PodSampler computes per-pod network rates across successive summaries
// (the kubelet reports cumulative counters).
type PodSampler struct {
	mu   sync.Mutex
	prev map[string]PodUsage
}

// NewPodSampler returns an empty sampler.
func NewPodSampler() *PodSampler { return &PodSampler{prev: map[string]PodUsage{}} }

// Pods returns the usage of every pod in the summaries, keyed by
// namespace/name.
func (s *PodSampler) Pods(sums []*Summary) map[string]PodUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := map[string]PodUsage{}
	for _, sum := range sums {
		for _, p := range sum.Pods {
			key := p.PodRef.Namespace + "/" + p.PodRef.Name
			u := PodUsage{CPU: val(p.CPU.UsageNanoCores) / 1e9, Memory: val(p.Memory.WorkingSetBytes), at: now}
			if rx, tx, ok := p.Network.totals(); ok {
				u.rx, u.tx = rx, tx
				if old, ok := s.prev[key]; ok {
					if dt := now.Sub(old.at).Seconds(); dt > 0 && rx >= old.rx && tx >= old.tx {
						u.RxRate, u.TxRate = float64(rx-old.rx)/dt, float64(tx-old.tx)/dt
					}
				}
			}
			out[key] = u
		}
	}
	for k, v := range out {
		s.prev[k] = v
	}
	for k, v := range s.prev {
		if now.Sub(v.at) > 10*time.Minute {
			delete(s.prev, k) // pods that are gone
		}
	}
	return out
}

// Kubelet samples the kubelet stats API: CPU, memory and network, kept in
// memory since the sampler started (no history, no disk I/O).
type Kubelet struct {
	c       *kube.Client
	mu      sync.Mutex
	series  map[Metric][]Point
	lastRx  float64
	lastTx  float64
	lastAt  time.Time
	keep    time.Duration
	started time.Time
}

// NewKubelet returns a sampler keeping up to keep of samples.
func NewKubelet(c *kube.Client, keep time.Duration) *Kubelet {
	return &Kubelet{c: c, series: map[Metric][]Point{}, keep: keep, started: time.Now()}
}

// Name describes the source.
func (k *Kubelet) Name() string { return "kubelet (live)" }

// Live is true: samples start when the tab opens.
func (k *Kubelet) Live() bool { return true }

// Fetch takes a new sample and returns the series collected so far.
func (k *Kubelet) Fetch(ctx context.Context, t Target, window time.Duration) (Result, error) {
	cpu, mem, rx, tx, err := k.sample(ctx, t)
	now := time.Now()
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil {
		k.add(CPU, now, cpu)
		k.add(Memory, now, mem)
		if !k.lastAt.IsZero() {
			if dt := now.Sub(k.lastAt).Seconds(); dt > 0 && rx >= k.lastRx && tx >= k.lastTx {
				k.add(NetIn, now, (rx-k.lastRx)/dt)
				k.add(NetOut, now, (tx-k.lastTx)/dt)
			}
		} else {
			k.series[NetIn], k.series[NetOut] = []Point{}, []Point{}
		}
		k.lastRx, k.lastTx, k.lastAt = rx, tx, now
	}
	res := Result{Series: map[Metric][]Point{}, From: now.Add(-window), To: now, Source: k.Name()}
	for m, pts := range k.series {
		res.Series[m] = append([]Point(nil), pts...)
	}
	return res, err
}

func (k *Kubelet) add(m Metric, t time.Time, v float64) {
	pts := append(k.series[m], Point{T: t, V: v})
	for len(pts) > 0 && t.Sub(pts[0].T) > k.keep {
		pts = pts[1:]
	}
	k.series[m] = pts
}

// sample sums the usage of the target from the summaries of its nodes.
func (k *Kubelet) sample(ctx context.Context, t Target) (cpu, mem, rx, tx float64, err error) {
	if t.Kind == TargetNode {
		s, err := FetchSummary(ctx, k.c, t.Node)
		if err != nil {
			return 0, 0, 0, 0, err
		}
		r, x, _ := s.Node.Network.totals()
		return val(s.Node.CPU.UsageNanoCores) / 1e9, val(s.Node.Memory.WorkingSetBytes), float64(r), float64(x), nil
	}
	re, err := regexp.Compile(t.PodPattern)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	nodes := map[string]bool{}
	for _, p := range t.Pods {
		if p.Node != "" {
			nodes[p.Node] = true
		}
	}
	if len(nodes) == 0 {
		return 0, 0, 0, 0, fmt.Errorf("no scheduled pods")
	}
	for n := range nodes {
		s, ferr := FetchSummary(ctx, k.c, n)
		if ferr != nil {
			err = ferr
			continue
		}
		for _, p := range s.Pods {
			if p.PodRef.Namespace != t.Namespace || !re.MatchString(p.PodRef.Name) {
				continue
			}
			cpu += val(p.CPU.UsageNanoCores) / 1e9
			mem += val(p.Memory.WorkingSetBytes)
			if r, x, ok := p.Network.totals(); ok {
				rx += float64(r)
				tx += float64(x)
			}
		}
	}
	return cpu, mem, rx, tx, err
}

// Nodes returns the usage of each node of the summaries, with network rates
// computed against the previous call.
func (s *PodSampler) Nodes(sums []*Summary) map[string]PodUsage {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	out := map[string]PodUsage{}
	for _, sum := range sums {
		key := "node:" + sum.Node.NodeName
		u := PodUsage{CPU: val(sum.Node.CPU.UsageNanoCores) / 1e9, Memory: val(sum.Node.Memory.WorkingSetBytes), at: now}
		if rx, tx, ok := sum.Node.Network.totals(); ok {
			u.rx, u.tx = rx, tx
			if old, ok := s.prev[key]; ok {
				if dt := now.Sub(old.at).Seconds(); dt > 0 && rx >= old.rx && tx >= old.tx {
					u.RxRate, u.TxRate = float64(rx-old.rx)/dt, float64(tx-old.tx)/dt
				}
			}
		}
		out[sum.Node.NodeName] = u
		s.prev[key] = u
	}
	return out
}
