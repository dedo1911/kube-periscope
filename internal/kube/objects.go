package kube

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/kubectl/pkg/describe"
	"sigs.k8s.io/yaml"
)

func (c *Client) ri(r Resource, ns string) dynamic.ResourceInterface {
	nri := c.Dyn.Resource(r.GVR())
	if r.Namespaced {
		return nri.Namespace(ns)
	}
	return nri
}

// Get fetches one object.
func (c *Client) Get(ctx context.Context, r Resource, ns, name string) (*unstructured.Unstructured, error) {
	return c.ri(r, ns).Get(ctx, name, metav1.GetOptions{})
}

// YAML returns the object as YAML, without managedFields (noise for a
// human reader).
func (c *Client) YAML(ctx context.Context, r Resource, ns, name string) (string, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return "", err
	}
	unstructured.RemoveNestedField(obj.Object, "metadata", "managedFields")
	b, err := yaml.Marshal(obj.Object)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Describe renders the object like kubectl describe: the specific describer
// for built-in kinds, the generic one (fields + events) for everything else.
func (c *Client) Describe(ctx context.Context, r Resource, ns, name string) (string, error) {
	settings := describe.DescriberSettings{ShowEvents: true, ChunkSize: 500}
	if d, ok := describe.DescriberFor(r.GK(), c.Config); ok {
		return d.Describe(ns, name, settings)
	}
	mapping, err := c.Mapper.RESTMapping(r.GK(), r.Version)
	if err != nil {
		return "", err
	}
	d, ok := describe.GenericDescriberFor(mapping, c.Config)
	if !ok {
		return "", fmt.Errorf("no describer for %s", r.Kind)
	}
	return d.Describe(ns, name, settings)
}

// Delete deletes the object. What it owns is deleted in the background (the
// pods of a workload go with it), as kubectl does by default.
func (c *Client) Delete(ctx context.Context, r Resource, ns, name string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	prop := metav1.DeletePropagationBackground
	return c.ri(r, ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &prop})
}

// Scalable reports whether the resource has a scale subresource we know of.
func (r Resource) Scalable() bool {
	switch r.ID() {
	case "deployments.apps", "statefulsets.apps", "replicasets.apps", "replicationcontrollers":
		return true
	}
	return false
}

// Restartable reports whether a rollout restart applies.
func (r Resource) Restartable() bool {
	switch r.ID() {
	case "deployments.apps", "statefulsets.apps", "daemonsets.apps":
		return true
	}
	return false
}

// Replicas returns the current spec.replicas of a scalable object.
func (c *Client) Replicas(ctx context.Context, r Resource, ns, name string) (int64, error) {
	s, err := c.ri(r, ns).Get(ctx, name, metav1.GetOptions{}, "scale")
	if err != nil {
		return 0, err
	}
	n, _, _ := unstructured.NestedInt64(s.Object, "spec", "replicas")
	return n, nil
}

// Scale sets the number of replicas through the scale subresource.
func (c *Client) Scale(ctx context.Context, r Resource, ns, name string, replicas int64) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas)
	_, err := c.ri(r, ns).Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: "kscope"}, "scale")
	return err
}

// Restart triggers a rolling restart, like kubectl rollout restart.
func (c *Client) Restart(ctx context.Context, r Resource, ns, name string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`,
		time.Now().Format(time.RFC3339))
	_, err := c.ri(r, ns).Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

// SetUnschedulable cordons (true) or uncordons (false) a node.
func (c *Client) SetUnschedulable(ctx context.Context, node string, on bool) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"spec":{"unschedulable":%t}}`, on)
	_, err := c.Core.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

// Namespaces lists namespace names.
func (c *Client) Namespaces(ctx context.Context) ([]string, error) {
	l, err := c.Core.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(l.Items))
	for _, n := range l.Items {
		out = append(out, n.Name)
	}
	return out, nil
}

// Container is a container of a pod, with the ports it declares.
type Container struct {
	Name  string
	Init  bool
	Ports []int32
}

// Containers lists the containers of a pod (regular first, then init and
// ephemeral ones).
func (c *Client) Containers(ctx context.Context, ns, pod string) ([]Container, error) {
	p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return podContainers(p), nil
}

func podContainers(p *corev1.Pod) []Container {
	var out []Container
	add := func(cs []corev1.Container, init bool) {
		for _, ct := range cs {
			c := Container{Name: ct.Name, Init: init}
			for _, port := range ct.Ports {
				c.Ports = append(c.Ports, port.ContainerPort)
			}
			out = append(out, c)
		}
	}
	add(p.Spec.Containers, false)
	add(p.Spec.InitContainers, true)
	for _, ec := range p.Spec.EphemeralContainers {
		out = append(out, Container{Name: ec.Name, Init: true})
	}
	return out
}

// LogOptions selects what Logs streams.
type LogOptions struct {
	Container  string
	Follow     bool
	Previous   bool
	Timestamps bool
	TailLines  int64     // 0: all
	Since      time.Time // only lines after this time (zero: no limit)
}

// Logs streams the logs of a pod's container.
func (c *Client) Logs(ctx context.Context, ns, pod string, o LogOptions) (io.ReadCloser, error) {
	opts := &corev1.PodLogOptions{
		Container: o.Container, Follow: o.Follow, Previous: o.Previous, Timestamps: o.Timestamps,
	}
	if o.TailLines > 0 {
		opts.TailLines = &o.TailLines
	}
	if !o.Since.IsZero() {
		st := metav1.NewTime(o.Since)
		opts.SinceTime = &st
	}
	return c.Core.CoreV1().Pods(ns).GetLogs(pod, opts).Stream(ctx)
}

// PodInfo is a pod with its containers, as needed to stream logs.
type PodInfo struct {
	Name       string
	Node       string
	Running    bool
	Finished   bool // succeeded or failed: its containers do not start again
	Containers []Container
}

// PodsFor resolves the pods behind a workload or service (through its
// selector). For a pod it returns the pod itself.
func (c *Client) PodsFor(ctx context.Context, r Resource, ns, name string) ([]string, error) {
	pods, err := c.PodInfos(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(pods))
	for i, p := range pods {
		out[i] = p.Name
	}
	return out, nil
}

// PodInfos is PodsFor with each pod's containers. Running pods come first.
func (c *Client) PodInfos(ctx context.Context, r Resource, ns, name string) ([]PodInfo, error) {
	if r.Is("", "pods") {
		p, err := c.Core.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return []PodInfo{podInfo(p)}, nil
	}
	sel, err := c.PodSelector(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	l, err := c.Core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return nil, err
	}
	out := make([]PodInfo, 0, len(l.Items))
	for i := range l.Items {
		out = append(out, podInfo(&l.Items[i]))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Running != out[j].Running {
			return out[i].Running
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func podInfo(p *corev1.Pod) PodInfo {
	return PodInfo{Name: p.Name, Node: p.Spec.NodeName, Running: p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil,
		Finished: p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed, Containers: podContainers(p)}
}

// PodOwner is the workload a pod belongs to, up to the deployment: what
// replaces the pod when it goes. ok is false for a pod on its own.
func (c *Client) PodOwner(ctx context.Context, ns, pod string) (r Resource, name string, ok bool) {
	p, err := c.Core.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return r, "", false
	}
	o := metav1.GetControllerOf(p)
	if o == nil {
		return r, "", false
	}
	if o.Kind == "ReplicaSet" {
		if rs, err := c.Core.AppsV1().ReplicaSets(ns).Get(ctx, o.Name, metav1.GetOptions{}); err == nil {
			if d := metav1.GetControllerOf(rs); d != nil && d.Kind == "Deployment" {
				o = d
			}
		}
	}
	for kind, res := range map[string]string{"Deployment": "deployments", "ReplicaSet": "replicasets", "StatefulSet": "statefulsets", "DaemonSet": "daemonsets"} {
		if o.Kind == kind && o.APIVersion == "apps/v1" {
			return Resource{Group: "apps", Version: "v1", Name: res, Kind: kind, Namespaced: true}, o.Name, true
		}
	}
	return r, "", false
}

// PodSelector returns the label selector of a workload or service, as a
// string for list calls (matchLabels and matchExpressions).
func (c *Client) PodSelector(ctx context.Context, r Resource, ns, name string) (string, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return "", err
	}
	if r.Is("", "services") || r.Is("", "replicationcontrollers") {
		m, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "selector")
		if len(m) == 0 {
			return "", fmt.Errorf("%s %s has no pod selector", strings.ToLower(r.Kind), name)
		}
		return labels.SelectorFromSet(m).String(), nil
	}
	raw, found, _ := unstructured.NestedMap(obj.Object, "spec", "selector")
	if !found {
		return "", fmt.Errorf("%s %s has no pod selector", strings.ToLower(r.Kind), name)
	}
	var ls metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &ls); err != nil {
		return "", err
	}
	sel, err := metav1.LabelSelectorAsSelector(&ls)
	if err != nil {
		return "", err
	}
	if sel.Empty() {
		return "", fmt.Errorf("%s %s has an empty pod selector", strings.ToLower(r.Kind), name)
	}
	return sel.String(), nil
}

// MergePatch applies a JSON merge patch to an object (annotations, suspend
// flags, ...).
func (c *Client) MergePatch(ctx context.Context, r Resource, ns, name string, patch []byte) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	_, err := c.ri(r, ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

// Patch applies a patch of any type (JSON patch, merge, strategic merge).
func (c *Client) Patch(ctx context.Context, r Resource, ns, name string, pt types.PatchType, patch []byte) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	_, err := c.ri(r, ns).Patch(ctx, name, pt, patch, metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

// List lists the objects of a resource as unstructured data.
func (c *Client) List(ctx context.Context, r Resource, ns string) ([]unstructured.Unstructured, error) {
	var l *unstructured.UnstructuredList
	var err error
	if r.Namespaced {
		l, err = c.Dyn.Resource(r.GVR()).Namespace(ns).List(ctx, metav1.ListOptions{})
	} else {
		l, err = c.Dyn.Resource(r.GVR()).List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}

// Condition reads a status condition of an unstructured object.
func Condition(obj map[string]any, typ string) (status, reason, message string, found bool) {
	conds, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != typ {
			continue
		}
		s, _ := m["status"].(string)
		r, _ := m["reason"].(string)
		msg, _ := m["message"].(string)
		return s, r, msg, true
	}
	return "", "", "", false
}

// Create creates obj (an unstructured object of resource r) in ns.
func (c *Client) Create(ctx context.Context, r Resource, ns string, obj map[string]any) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	_, err := c.ri(r, ns).Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{})
	return err
}

// PutSubresource performs a PUT with an empty JSON body on an API path,
// e.g. KubeVirt's /apis/subresources.kubevirt.io/v1/.../start.
func (c *Client) PutSubresource(ctx context.Context, path string) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	return c.Core.Discovery().RESTClient().Put().AbsPath(path).
		SetHeader("Content-Type", "application/json").Body([]byte("{}")).Do(ctx).Error()
}

// SaveYAML creates (create) or updates the object described by text, with
// strict field validation (unknown or duplicate fields are errors). With
// dryRun the server validates and admits it without persisting. It returns
// the object as the server answered.
func (c *Client) SaveYAML(ctx context.Context, r Resource, ns, text string, create, dryRun bool) (*unstructured.Unstructured, error) {
	if !dryRun {
		if err := c.checkWrite(); err != nil {
			return nil, err
		}
	}
	var obj map[string]any
	if err := yaml.UnmarshalStrict([]byte(text), &obj); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if obj == nil {
		return nil, fmt.Errorf("the document is empty")
	}
	u := &unstructured.Unstructured{Object: obj}
	if u.GetKind() != "" && u.GetKind() != r.Kind {
		return nil, fmt.Errorf("kind is %s, this editor is for %s", u.GetKind(), r.Kind)
	}
	if u.GetName() == "" && u.GetGenerateName() == "" {
		return nil, fmt.Errorf("metadata.name is missing")
	}
	if r.Namespaced && u.GetNamespace() == "" {
		u.SetNamespace(ns)
	}
	var dr []string
	if dryRun {
		dr = []string{metav1.DryRunAll}
	}
	if create {
		return c.ri(r, u.GetNamespace()).Create(ctx, u, metav1.CreateOptions{FieldManager: "kscope", FieldValidation: "Strict", DryRun: dr})
	}
	return c.ri(r, u.GetNamespace()).Update(ctx, u, metav1.UpdateOptions{FieldManager: "kscope", FieldValidation: "Strict", DryRun: dr})
}

// CleanYAML renders an object for editing: without managedFields and,
// with forCopy, without what the server sets (status, uid, resourceVersion,
// timestamps), so that it can be created again.
func CleanYAML(u *unstructured.Unstructured, forCopy bool) (string, error) {
	obj := u.DeepCopy().Object
	unstructured.RemoveNestedField(obj, "metadata", "managedFields")
	if forCopy {
		for _, f := range []string{"uid", "resourceVersion", "creationTimestamp", "generation", "selfLink", "ownerReferences", "deletionTimestamp", "deletionGracePeriodSeconds"} {
			unstructured.RemoveNestedField(obj, "metadata", f)
		}
		unstructured.RemoveNestedField(obj, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
		if a, ok, _ := unstructured.NestedMap(obj, "metadata", "annotations"); ok && len(a) == 0 {
			unstructured.RemoveNestedField(obj, "metadata", "annotations")
		}
		delete(obj, "status")
	}
	b, err := yaml.Marshal(obj)
	return string(b), err
}
