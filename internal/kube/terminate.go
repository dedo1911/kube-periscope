package kube

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// ForceDelete removes a pod at once, without waiting for its node to confirm
// that the containers ended, like kubectl delete --force --grace-period=0.
func (c *Client) ForceDelete(ctx context.Context, ns, pod string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	return c.Core.CoreV1().Pods(ns).Delete(ctx, pod, metav1.DeleteOptions{GracePeriodSeconds: ptr(int64(0))})
}

// RemoveFinalizer takes a finalizer away from an object being deleted. It
// refuses one that is not being deleted: there the finalizer is doing its job.
func (c *Client) RemoveFinalizer(ctx context.Context, r Resource, ns, name, uid, finalizer string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return err
	}
	switch {
	case uid != "" && string(obj.GetUID()) != uid:
		return errors.New("the object was deleted and created again meanwhile")
	case obj.GetDeletionTimestamp() == nil:
		return errors.New("the object is not being deleted")
	}
	i := slices.Index(obj.GetFinalizers(), finalizer)
	if i < 0 {
		return nil // already gone
	}
	path := fmt.Sprintf("/metadata/finalizers/%d", i)
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": path, "value": finalizer}, // the list may have changed since
		{"op": "remove", "path": path},
	})
	if err != nil {
		return err
	}
	return c.Patch(ctx, r, ns, name, types.JSONPatchType, patch)
}

// FinalizerNote says what a finalizer waits for.
func FinalizerNote(f string) string {
	switch f {
	case "kubernetes.io/pvc-protection":
		return "kept while a pod uses the claim: delete those pods instead"
	case "kubernetes.io/pv-protection":
		return "kept while a claim is bound to the volume: delete the claim instead"
	case "foregroundDeletion":
		return "waits for the objects it owns to be deleted"
	case "orphan":
		return "waits for the objects it owns to be released"
	case "batch.kubernetes.io/job-tracking":
		return "waits for the job controller to count the pod"
	case "service.kubernetes.io/load-balancer-cleanup":
		return "waits for the cloud load balancer to be deleted"
	}
	if strings.HasPrefix(f, "external-attacher/") {
		return "waits for the volume to be detached from its node"
	}
	return "waits for the controller that put it there to clean up"
}

// readLines reads the last n lines of r.
func readLines(r io.Reader, n int) []string {
	var out []string
	br := bufio.NewReaderSize(io.LimitReader(r, 1<<20), 64*1024)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			if out = append(out, strings.TrimRight(line, "\r\n")); len(out) > n {
				out = out[1:]
			}
		}
		if err != nil {
			return out
		}
	}
}
