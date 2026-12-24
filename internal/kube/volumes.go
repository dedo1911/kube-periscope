package kube

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VolumeUsage is the space of a mounted volume, as its kubelet measures it.
type VolumeUsage struct {
	Used, Available, Capacity int64
	Inodes, InodesUsed        int64 // 0 when the filesystem has no fixed number
}

// Fraction is how full the volume is, as df counts it: the blocks reserved
// for root are neither used nor available.
func (v VolumeUsage) Fraction() float64 {
	if v.Used+v.Available <= 0 {
		return 0
	}
	return float64(v.Used) / float64(v.Used+v.Available)
}

// InodeFraction is the part of the inodes in use, -1 when it is not known.
func (v VolumeUsage) InodeFraction() float64 {
	if v.Inodes <= 0 {
		return -1
	}
	return float64(v.InodesUsed) / float64(v.Inodes)
}

// volumeStats reads the usage of the claims in a kubelet summary into out, by
// namespace/name.
func volumeStats(raw []byte, out map[string]VolumeUsage) error {
	var sum struct {
		Pods []struct {
			Volumes []struct {
				PVC *struct {
					Name      string `json:"name"`
					Namespace string `json:"namespace"`
				} `json:"pvcRef"`
				Used       *int64 `json:"usedBytes"`
				Available  *int64 `json:"availableBytes"`
				Capacity   *int64 `json:"capacityBytes"`
				Inodes     *int64 `json:"inodes"`
				InodesUsed *int64 `json:"inodesUsed"`
			} `json:"volume"`
		} `json:"pods"`
	}
	if err := json.Unmarshal(raw, &sum); err != nil {
		return err
	}
	for _, p := range sum.Pods {
		for _, v := range p.Volumes {
			// A block volume has a capacity only: nobody knows what is used.
			if v.PVC == nil || v.Used == nil || v.Available == nil || v.Capacity == nil {
				continue
			}
			u := VolumeUsage{Used: *v.Used, Available: *v.Available, Capacity: *v.Capacity}
			if v.Inodes != nil && v.InodesUsed != nil {
				u.Inodes, u.InodesUsed = *v.Inodes, *v.InodesUsed
			}
			out[v.PVC.Namespace+"/"+v.PVC.Name] = u
		}
	}
	return nil
}

// ClaimUsage asks the kubelets how full the claims of ns ("": all) are, or
// only claim when it is not "". The result, by namespace/name, has the claims
// mounted by a running pod whose driver measures them. It fails only if no
// kubelet answered.
func (c *Client) ClaimUsage(ctx context.Context, ns, claim string) (map[string]VolumeUsage, error) {
	pods, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	nodes := map[string]bool{}
	for _, p := range pods.Items {
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range p.Spec.Volumes {
			name := ""
			switch {
			case v.PersistentVolumeClaim != nil:
				name = v.PersistentVolumeClaim.ClaimName
			case v.Ephemeral != nil:
				name = p.Name + "-" + v.Name
			}
			if name != "" && (claim == "" || claim == name) {
				nodes[p.Spec.NodeName] = true
			}
		}
	}
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs []error
		out  = map[string]VolumeUsage{}
		sem  = make(chan struct{}, 8)
	)
	for node := range nodes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			raw, err := c.NodeSummary(ctx, node)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				err = volumeStats(raw, out)
			}
			if err != nil {
				errs = append(errs, err)
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 && len(errs) == len(nodes) {
		return nil, errs[0]
	}
	return out, nil
}

// volumesUsage is the usage of the claims of ns or, for r persistent volumes,
// of the volumes bound to a claim, by row key; nil when it cannot be read.
func (c *Client) volumesUsage(ctx context.Context, r Resource, ns string) map[string]Usage {
	claims, err := c.ClaimUsage(ctx, ns, "")
	if err != nil {
		return nil
	}
	out := map[string]Usage{}
	if r.Is("", "persistentvolumeclaims") {
		for k, u := range claims {
			out[k] = Usage{Volume: &u}
		}
		return out
	}
	pvs, err := c.Core.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	for _, pv := range pvs.Items {
		// A released volume still names its claim, which may be a new one.
		if ref := pv.Spec.ClaimRef; ref != nil && pv.Status.Phase == corev1.VolumeBound {
			if u, ok := claims[ref.Namespace+"/"+ref.Name]; ok {
				out[pv.Name] = Usage{Volume: &u}
			}
		}
	}
	return out
}
