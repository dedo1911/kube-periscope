package kube

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Usage is the CPU and memory in use by a pod (sum of its containers) or a
// node, with the node's allocatable capacity when known, or the space of a
// volume.
type Usage struct {
	CPUMilli    int64
	MemBytes    int64
	CPUCapMilli int64 // 0 if unknown
	MemCapBytes int64
	Volume      *VolumeUsage // of claims and volumes only
}

// usage fetches metrics from the metrics API (metrics-server) or, for claims
// and volumes, from the kubelets. It returns nil when they are not available.
func (c *Client) usage(ctx context.Context, r Resource, ns string) map[string]Usage {
	if isVolume(r) {
		return c.volumesUsage(ctx, r, ns)
	}
	out := map[string]Usage{}
	if r.Is("", "pods") {
		l, err := c.Metrics.MetricsV1beta1().PodMetricses(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil
		}
		for _, pm := range l.Items {
			var u Usage
			for _, ct := range pm.Containers {
				u.CPUMilli += ct.Usage.Cpu().MilliValue()
				u.MemBytes += ct.Usage.Memory().Value()
			}
			out[pm.Namespace+"/"+pm.Name] = u
		}
		return out
	}
	l, err := c.Metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	caps := map[string]Usage{}
	if nodes, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
		for _, n := range nodes.Items {
			caps[n.Name] = Usage{
				CPUCapMilli: n.Status.Allocatable.Cpu().MilliValue(),
				MemCapBytes: n.Status.Allocatable.Memory().Value(),
			}
		}
	}
	for _, nm := range l.Items {
		u := caps[nm.Name]
		u.CPUMilli = nm.Usage.Cpu().MilliValue()
		u.MemBytes = nm.Usage.Memory().Value()
		out[nm.Name] = u
	}
	return out
}

func isVolume(r Resource) bool {
	return r.Is("", "persistentvolumeclaims") || r.Is("", "persistentvolumes")
}

// FormatCPU renders millicores like kubectl top: "250m", "3.2".
func FormatCPU(milli int64) string {
	if milli < 1000 {
		return fmt.Sprintf("%dm", milli)
	}
	return fmt.Sprintf("%.1f", float64(milli)/1000)
}

// FormatMem renders bytes in binary units: "512Mi", "3.4Gi", "1.5Ti".
func FormatMem(b int64) string {
	const (
		ki = 1 << 10
		mi = 1 << 20
		gi = 1 << 30
		ti = 1 << 40
	)
	switch {
	case b >= ti:
		return fmt.Sprintf("%.1fTi", float64(b)/ti)
	case b >= 10*gi:
		return fmt.Sprintf("%dGi", b/gi)
	case b >= gi:
		return fmt.Sprintf("%.1fGi", float64(b)/gi)
	case b >= mi:
		return fmt.Sprintf("%dMi", b/mi)
	default:
		return fmt.Sprintf("%dKi", b/ki)
	}
}

// Percent renders used/capacity as "42%", or "" if capacity is unknown.
func Percent(used, capacity int64) string {
	if capacity <= 0 {
		return ""
	}
	return fmt.Sprintf("%d%%", used*100/capacity)
}
