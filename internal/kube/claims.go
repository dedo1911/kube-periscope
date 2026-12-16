package kube

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
)

// ClaimMount is where a running container mounts a persistent volume claim.
type ClaimMount struct {
	Pod, Container string
	Path           string
	SubPath        string // only this directory of the volume is mounted
	ReadOnly       bool
}

// ClaimUse tells where the files of a claim can be read.
type ClaimUse struct {
	Mounts []ClaimMount
	Node   string // the node a helper pod must run on, "": any
}

// ClaimMounts looks for the running containers that mount a claim.
func (c *Client) ClaimMounts(ctx context.Context, ns, claim string) (ClaimUse, error) {
	var use ClaimUse
	pvc, err := c.Core.CoreV1().PersistentVolumeClaims(ns).Get(ctx, claim, metav1.GetOptions{})
	if err != nil {
		return use, err
	}
	if pvc.Status.Phase != corev1.ClaimBound {
		return use, fmt.Errorf("claim %s is %s: it has no volume to read yet", claim, pvc.Status.Phase)
	}
	if pvc.Spec.VolumeMode != nil && *pvc.Spec.VolumeMode == corev1.PersistentVolumeBlock {
		return use, errors.New("claim " + claim + " is a raw block device: it has no files")
	}
	l, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return use, err
	}
	shared := slices.Contains(pvc.Status.AccessModes, corev1.ReadWriteMany) || slices.Contains(pvc.Status.AccessModes, corev1.ReadOnlyMany)
	for _, p := range l.Items {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		vols := map[string]bool{} // volume → read-only
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim {
				vols[v.Name] = v.PersistentVolumeClaim.ReadOnly
			}
		}
		if len(vols) == 0 {
			continue
		}
		if !shared {
			use.Node = p.Spec.NodeName // the volume is attached there
		}
		running := map[string]bool{}
		for _, s := range p.Status.ContainerStatuses {
			running[s.Name] = s.State.Running != nil
		}
		for _, ct := range p.Spec.Containers {
			for _, vm := range ct.VolumeMounts {
				if ro, ok := vols[vm.Name]; ok && running[ct.Name] {
					use.Mounts = append(use.Mounts, ClaimMount{Pod: p.Name, Container: ct.Name, Path: vm.MountPath,
						SubPath: vm.SubPath + vm.SubPathExpr, ReadOnly: ro || vm.ReadOnly})
				}
			}
		}
	}
	return use, nil
}

// ClaimPodPath is where the helper pod mounts the claim.
const ClaimPodPath = "/data"

// CreateClaimPod starts a pod that only mounts a claim, to read its files.
// Delete it when done.
func (c *Client) CreateClaimPod(ctx context.Context, ns, claim, node, image string) (string, error) {
	if err := c.checkWrite(); err != nil {
		return "", err
	}
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kscope-files-" + rand.String(6), Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kscope", "kscope/files": "true"},
		},
		Spec: corev1.PodSpec{
			NodeName:                      node,
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: ptr(int64(0)),
			ActiveDeadlineSeconds:         helperDeadline(),
			AutomountServiceAccountToken:  ptr(false),
			Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}},
			Containers: []corev1.Container{{
				Name: "files", Image: image, Command: keepAlive,
				ImagePullPolicy: corev1.PullIfNotPresent,
				SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptr(false)},
				VolumeMounts:    []corev1.VolumeMount{{Name: "data", MountPath: ClaimPodPath}},
			}},
		},
	}
	if node != "" {
		p.Spec.Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
	}
	if _, err := c.Core.CoreV1().Pods(ns).Create(ctx, p, metav1.CreateOptions{FieldManager: "kscope"}); err != nil {
		return "", err
	}
	return p.Name, nil
}
