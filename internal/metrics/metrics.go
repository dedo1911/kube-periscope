// Package metrics provides resource usage time series for pods, workloads
// and nodes: from Prometheus (history, disk I/O) when the cluster has one,
// otherwise sampled live from the kubelet stats API.
package metrics

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Metric is one of the charted quantities.
type Metric int

const (
	CPU       Metric = iota // cores
	Memory                  // bytes (working set)
	NetIn                   // bytes/s
	NetOut                  // bytes/s
	DiskRead                // bytes/s
	DiskWrite               // bytes/s
)

// All lists the metrics in display order.
var All = []Metric{CPU, Memory, NetIn, NetOut, DiskRead, DiskWrite}

func (m Metric) String() string {
	return [...]string{"CPU", "Memory", "Network in", "Network out", "Disk read", "Disk write"}[m]
}

// Format renders a value of m for display.
func (m Metric) Format(v float64) string {
	switch m {
	case CPU:
		if v < 1 {
			return fmt.Sprintf("%.0fm", v*1000)
		}
		return fmt.Sprintf("%.2f", v)
	case Memory:
		return Bytes(v)
	default:
		return Bytes(v) + "/s"
	}
}

// Bytes renders a byte quantity in binary units.
func Bytes(v float64) string {
	units := []string{"B", "Ki", "Mi", "Gi", "Ti"}
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	switch {
	case i == 0:
		return fmt.Sprintf("%.0fB", v)
	case v >= 100:
		return fmt.Sprintf("%.0f%s", v, units[i])
	default:
		return fmt.Sprintf("%.1f%s", v, units[i])
	}
}

// Point is a sample.
type Point struct {
	T time.Time
	V float64
}

// TargetKind says what is measured.
type TargetKind int

const (
	TargetPods TargetKind = iota // one pod, or the pods of a workload
	TargetNode
)

// Target is the subject of a chart.
type Target struct {
	Kind      TargetKind
	Namespace string
	// PodPattern is a regular expression matching the pod names (also the
	// pods a workload had in the past, for history).
	PodPattern string
	// Pods are the current pods (used by the kubelet sampler).
	Pods []PodRef
	Node string
}

// PodRef is a pod and the node it runs on.
type PodRef struct{ Name, Node string }

// Result holds the series of a target. A metric missing from Series is not
// available from the source.
type Result struct {
	Series map[Metric][]Point
	From   time.Time
	To     time.Time
	Source string
}

// Source produces series.
type Source interface {
	Name() string
	Fetch(ctx context.Context, t Target, window time.Duration) (Result, error)
	// Live reports whether the history starts when sampling started.
	Live() bool
}

// PodPatternFor returns a regular expression matching the pods of a
// workload, including those of earlier revisions: Kubernetes names them
// after the workload plus generated suffixes.
func PodPatternFor(kind, name string) string {
	q := regexp.QuoteMeta(name)
	switch strings.ToLower(kind) {
	case "pod":
		return "^" + q + "$"
	case "deployment":
		return "^" + q + "-[a-z0-9]{1,10}-[a-z0-9]{5}$"
	case "statefulset":
		return "^" + q + "-[0-9]+$"
	case "daemonset", "replicaset", "job", "replicationcontroller":
		return "^" + q + "-[a-z0-9]{5}$"
	case "cronjob":
		return "^" + q + "-[0-9]+-[a-z0-9]{5}$"
	}
	return "^" + q + "-.*$"
}
