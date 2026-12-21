package metrics

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Usage over some days, per container, to size requests and limits.

const (
	// SizingWindow is how far back the usage is read.
	SizingWindow = 7 * 24 * time.Hour
	// sizingStep is the resolution of values over time; with the rates over
	// the same time no sample is left out.
	sizingStep = 5 * time.Minute
	// sizingParallel keeps the load on Prometheus low.
	sizingParallel = 3
)

// sizingQueries returns the PromQL of each value. Prometheus computes them:
// every answer has one number per container (per pod too for OOM kills).
//
// Over time, the busiest pod of each moment counts: the pods share their
// requests, so they must be enough for it, and a pod that lived for a few
// minutes weighs no more than those minutes.
func sizingQueries(ns, pods, notPods string, window time.Duration) map[string]string {
	sel := fmt.Sprintf(`namespace=%q,pod=~%q`, ns, pods)
	if notPods != "" {
		sel += fmt.Sprintf(`,pod!~%q`, notPods)
	}
	ctr := sel + `,container!="",container!="POD"`
	win := fmt.Sprintf("%ds", int(window.Seconds()))
	step := fmt.Sprintf("%ds", int(sizingStep.Seconds()))
	sub := "[" + win + ":" + step + "]"
	cpu := fmt.Sprintf(`rate(container_cpu_usage_seconds_total{%s}[%s])`, ctr, step)
	mem := fmt.Sprintf(`container_memory_working_set_bytes{%s}`, ctr)
	killed := fmt.Sprintf(`max by (pod, container) (max_over_time(kube_pod_container_status_last_terminated_reason{%s,reason="OOMKilled"}[%s])) > 0`, sel, win)
	// cAdvisor also sees the kills of a child process
	events := fmt.Sprintf(`sum by (pod, container) (increase(container_oom_events_total{%s}[%s])) > 0`, ctr, win)
	return map[string]string{
		"covered":   fmt.Sprintf(`count_over_time((max by (container) (%s))%s) * %d`, mem, sub, int(sizingStep.Seconds())),
		"cpu50":     fmt.Sprintf(`quantile_over_time(0.5, (quantile by (container) (0.5, %s))%s)`, cpu, sub),
		"cpu95":     fmt.Sprintf(`quantile_over_time(0.95, (max by (container) (%s))%s)`, cpu, sub),
		"cpuMax":    fmt.Sprintf(`max_over_time((max by (container) (%s))%s)`, cpu, sub),
		"mem95":     fmt.Sprintf(`quantile_over_time(0.95, (max by (container) (%s))%s)`, mem, sub),
		"memMax":    fmt.Sprintf(`max by (container) (max_over_time(%s[%s]))`, mem, win),
		"throttled": fmt.Sprintf(`sum by (container) (increase(container_cpu_cfs_throttled_periods_total{%s}[%s])) / sum by (container) (increase(container_cpu_cfs_periods_total{%s}[%s]))`, ctr, win, ctr, win),
		// without this metric of kube-state-metrics, no OOM kill means nothing
		"oomKnown":  fmt.Sprintf(`count by (container) (count_over_time(kube_pod_container_status_restarts_total{%s}[%s]))`, sel, win),
		"oom":       killed,
		"oomEvents": events,
		"oomLimit":  fmt.Sprintf(`max by (pod, container) (max_over_time(kube_pod_container_resource_limits{%s,resource="memory"}[%s])) and on (pod, container) ((%s) or (%s))`, sel, win, killed, events),
	}
}

// sizingNames says what a failed query leaves unknown.
var sizingNames = map[string]string{
	"covered": "the length of the history", "cpu50": "the CPU usage", "cpu95": "the CPU usage", "cpuMax": "the CPU usage",
	"mem95": "the memory usage", "memMax": "the memory usage", "throttled": "throttling",
	"oomKnown": "OOM kills", "oom": "OOM kills", "oomEvents": "OOM kills", "oomLimit": "the limits at the OOM kills",
}

// sizingOrder keeps what is told about failures in the same order.
var sizingOrder = []string{"covered", "cpu50", "cpu95", "cpuMax", "mem95", "memMax", "throttled", "oomKnown", "oom", "oomEvents", "oomLimit"}

// Sizing reads what the containers of the matching pods used over
// SizingWindow. failed says what could not be read, if not all.
func (p *Prometheus) Sizing(ctx context.Context, ns, pods, notPods string) (usage map[string]kube.ContainerUsage, failed []string, err error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		res  = map[string]map[string]float64{}
		errs = map[string]error{}
		slot = make(chan struct{}, sizingParallel)
	)
	for id, q := range sizingQueries(ns, pods, notPods, SizingWindow) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slot <- struct{}{}
			defer func() { <-slot }()
			var r map[string]float64
			err := ctx.Err()
			if err == nil {
				r, err = p.InstantBy(ctx, q, func(l map[string]string) string { return l["container"] + "/" + l["pod"] })
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[id] = err
				return
			}
			res[id] = r
		}()
	}
	wg.Wait()
	if errs["cpu95"] != nil && errs["memMax"] != nil {
		return nil, nil, errs["cpu95"]
	}
	told := map[string]bool{}
	for _, id := range sizingOrder {
		if n := sizingNames[id]; errs[id] != nil && !told[n] {
			told[n] = true
			failed = append(failed, n+" ("+kube.FirstLine(errs[id].Error())+")")
		}
	}
	return sizingUsage(res), failed, nil
}

// sizingUsage puts the answers together; their keys are container/pod, with
// no pod for the values that cover all pods.
func sizingUsage(res map[string]map[string]float64) map[string]kube.ContainerUsage {
	names := map[string]bool{}
	for _, r := range res {
		for k := range r {
			ct, _, _ := strings.Cut(k, "/")
			names[ct] = true
		}
	}
	out := map[string]kube.ContainerUsage{}
	for ct := range names {
		get := func(id string) (float64, bool) { v, ok := res[id][ct+"/"]; return v, ok }
		var u kube.ContainerUsage
		covered, _ := get("covered")
		u.Covered = time.Duration(covered) * time.Second
		u.CPUP50, _ = get("cpu50")
		u.CPUP95, u.HasCPU = get("cpu95")
		u.CPUMax, _ = get("cpuMax")
		u.MemP95, _ = get("mem95")
		u.MemMax, u.HasMemory = get("memMax")
		u.Throttled, u.ThrottleKnown = get("throttled")
		_, u.OOMKnown = get("oomKnown")
		if res["oom"] == nil { // the query failed
			u.OOMKnown = false
		}
		killed := map[string]bool{}
		for _, id := range []string{"oom", "oomEvents"} {
			for k, v := range res[id] {
				if strings.HasPrefix(k, ct+"/") && v > 0 {
					killed[k] = true
				}
			}
		}
		u.OOMPods = len(killed)
		for k := range killed {
			u.OOMLimit = max(u.OOMLimit, res["oomLimit"][k])
		}
		out[ct] = u
	}
	return out
}
