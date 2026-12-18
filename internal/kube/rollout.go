package kube

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// Paused reports whether the rollouts of a deployment are paused.
func (c *Client) Paused(ctx context.Context, ns, name string) (bool, error) {
	d, err := c.Core.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	return d.Spec.Paused, nil
}

// SetPaused pauses or resumes the rollouts of a deployment, like kubectl
// rollout pause and resume.
func (c *Client) SetPaused(ctx context.Context, ns, name string, paused bool) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	_, err := c.Core.AppsV1().Deployments(ns).Patch(ctx, name, types.MergePatchType,
		fmt.Appendf(nil, `{"spec":{"paused":%t}}`, paused), metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

// ClaimSize is the size of a persistent volume claim.
type ClaimSize struct {
	Requested resource.Quantity
	Actual    resource.Quantity // of the volume, zero: not bound yet
	Class     string
	// Fixed tells that the storage class does not let its volumes grow.
	Fixed bool
}

// ClaimSize reads the size of a claim, and whether it can grow.
func (c *Client) ClaimSize(ctx context.Context, ns, name string) (ClaimSize, error) {
	pvc, err := c.Core.CoreV1().PersistentVolumeClaims(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return ClaimSize{}, err
	}
	if pvc.Status.Phase != corev1.ClaimBound {
		return ClaimSize{}, fmt.Errorf("claim %s is %s: only a claim with a volume can grow", name, orElse(string(pvc.Status.Phase), "Pending"))
	}
	s := ClaimSize{Requested: pvc.Spec.Resources.Requests[corev1.ResourceStorage], Actual: pvc.Status.Capacity[corev1.ResourceStorage]}
	if pvc.Spec.StorageClassName != nil && *pvc.Spec.StorageClassName != "" {
		s.Class = *pvc.Spec.StorageClassName
		// Storage classes may not be readable: the API server decides then.
		if sc, err := c.Core.StorageV1().StorageClasses().Get(ctx, s.Class, metav1.GetOptions{}); err == nil {
			s.Fixed = sc.AllowVolumeExpansion == nil || !*sc.AllowVolumeExpansion
		}
	}
	return s, nil
}

// Grow checks a new size for the claim.
func (s ClaimSize) Grow(text string) (resource.Quantity, error) {
	q, err := resource.ParseQuantity(text)
	if err != nil || q.Sign() <= 0 {
		return q, fmt.Errorf("%q is not a size: write 20Gi", text)
	}
	switch q.Cmp(s.Requested) {
	case 0:
		return q, errors.New("the size is the same: nothing changed")
	case -1:
		return q, fmt.Errorf("a volume cannot shrink: it has %s", s.Requested.String())
	}
	return q, nil
}

// ResizeClaim asks for a bigger volume.
func (c *Client) ResizeClaim(ctx context.Context, ns, name string, size resource.Quantity) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	_, err := c.Core.CoreV1().PersistentVolumeClaims(ns).Patch(ctx, name, types.MergePatchType,
		fmt.Appendf(nil, `{"spec":{"resources":{"requests":{"storage":%q}}}}`, size.String()), metav1.PatchOptions{FieldManager: "kscope"})
	return err
}
