package kube

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
)

// Default images for debugging; the user configuration can change them.
const (
	DefaultDebugImage     = "busybox:1.37"
	DefaultNodeShellImage = "busybox:1.37"
)

// keepAlive keeps a debug container running so that shells can be exec'd
// into it (and reconnect) until it is removed with its pod.
var keepAlive = []string{"sh", "-c", "trap 'exit 0' TERM INT; while true; do sleep 3600 & wait $!; done"}

// AddDebugContainer adds an ephemeral container running image to a pod,
// sharing the process namespace of target (when set), like kubectl debug.
// It returns the new container's name.
func (c *Client) AddDebugContainer(ctx context.Context, ns, pod, target, image string) (string, error) {
	if err := c.checkWrite(); err != nil {
		return "", err
	}
	p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	used := map[string]bool{}
	for _, ct := range podContainers(p) {
		used[ct.Name] = true
	}
	name := "debugger-" + rand.String(5)
	for used[name] {
		name = "debugger-" + rand.String(5)
	}
	ec := corev1.EphemeralContainer{
		EphemeralContainerCommon: corev1.EphemeralContainerCommon{
			Name: name, Image: image, Command: keepAlive,
			ImagePullPolicy:          corev1.PullIfNotPresent,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			Stdin:                    true, TTY: true,
		},
		TargetContainerName: target,
	}
	p.Spec.EphemeralContainers = append(p.Spec.EphemeralContainers, ec)
	if _, err := c.Core.CoreV1().Pods(ns).UpdateEphemeralContainers(ctx, pod, p, metav1.UpdateOptions{FieldManager: "kscope"}); err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf("ephemeral containers are not supported by this cluster: %w", err)
		}
		return "", err
	}
	return name, nil
}

// WaitContainerRunning waits until a container of a pod (regular, init or
// ephemeral) runs. It fails early when the container cannot start (image
// pull errors, ...).
func (c *Client) WaitContainerRunning(ctx context.Context, ns, pod, container string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
		if err != nil {
			return err
		}
		statuses := append(append(append([]corev1.ContainerStatus(nil), p.Status.ContainerStatuses...),
			p.Status.InitContainerStatuses...), p.Status.EphemeralContainerStatuses...)
		for _, s := range statuses {
			if s.Name != container {
				continue
			}
			switch {
			case s.State.Running != nil:
				return nil
			case s.State.Terminated != nil:
				return fmt.Errorf("container %s terminated: %s", container, orStr(s.State.Terminated.Reason, s.State.Terminated.Message))
			case s.State.Waiting != nil && badWait(s.State.Waiting.Reason):
				return fmt.Errorf("container %s: %s: %s", container, s.State.Waiting.Reason, s.State.Waiting.Message)
			}
		}
		if p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded {
			return fmt.Errorf("pod %s is %s", pod, strings.ToLower(string(p.Status.Phase)))
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("container %s did not start in %s", container, timeout)
		case <-time.After(time.Second):
		}
	}
}

func badWait(reason string) bool {
	switch reason {
	case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CreateContainerError", "RunContainerError":
		return true
	}
	return false
}

func orStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// NodeShellCommand enters the namespaces of the host's init process, giving
// a root shell on the node.
var NodeShellCommand = []string{"nsenter", "-t", "1", "-m", "-u", "-i", "-n", "-p", "--", "sh", "-c", shellScript}

// HelperPodLife is how long the pods Periscope starts for itself may run.
// They are deleted when their tab is closed; if Periscope is killed before
// it can, the cluster ends them.
const HelperPodLife = 8 * time.Hour

func helperDeadline() *int64 { return ptr(int64(HelperPodLife / time.Second)) }

// CreateNodeShellPod starts a privileged pod on node, sharing the host's
// PID, network and IPC namespaces, to exec NodeShellCommand in. Delete it
// when the shell is closed.
func (c *Client) CreateNodeShellPod(ctx context.Context, ns, node, image string) (string, error) {
	if err := c.checkWrite(); err != nil {
		return "", err
	}
	name := "kscope-node-shell-" + rand.String(6)
	if short := strings.ToLower(node); len(short) <= 30 {
		name = "kscope-shell-" + short + "-" + rand.String(5)
	}
	grace := int64(0)
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kscope", "kscope/node-shell": "true"},
		},
		Spec: corev1.PodSpec{
			NodeName:                      node,
			HostPID:                       true,
			HostNetwork:                   true,
			HostIPC:                       true,
			RestartPolicy:                 corev1.RestartPolicyNever,
			TerminationGracePeriodSeconds: &grace,
			ActiveDeadlineSeconds:         helperDeadline(),
			Tolerations:                   []corev1.Toleration{{Operator: corev1.TolerationOpExists}},
			PriorityClassName:             "",
			Containers: []corev1.Container{{
				Name: "shell", Image: image, Command: keepAlive,
				Stdin: true, TTY: true,
				ImagePullPolicy: corev1.PullIfNotPresent,
				SecurityContext: &corev1.SecurityContext{Privileged: ptr(true)},
			}},
		},
	}
	if _, err := c.Core.CoreV1().Pods(ns).Create(ctx, p, metav1.CreateOptions{FieldManager: "kscope"}); err != nil {
		return "", err
	}
	return name, nil
}

// DeletePodNow deletes a pod without a grace period (node shell pods).
func (c *Client) DeletePodNow(ctx context.Context, ns, name string) error {
	grace := int64(0)
	err := c.Core.CoreV1().Pods(ns).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &grace})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// EventSelector is the field selector of the events about one object.
func EventSelector(r Resource, ns, name, uid string) string {
	sel := []string{"involvedObject.name=" + name, "involvedObject.kind=" + r.Kind}
	if r.Namespaced && ns != "" {
		sel = append(sel, "involvedObject.namespace="+ns)
	}
	if uid != "" {
		sel = append(sel, "involvedObject.uid="+uid)
	}
	return strings.Join(sel, ",")
}
