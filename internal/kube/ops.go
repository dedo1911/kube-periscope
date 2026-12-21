package kube

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

// ---- drain ------------------------------------------------------------------

// DrainOptions choose what a drain may do.
type DrainOptions struct {
	Force              bool // also delete pods without a controller
	DeleteEmptyDirData bool // evict pods with emptyDir volumes (their data is lost)
	Timeout            time.Duration
	RetryDelay         time.Duration // between evictions refused by a PodDisruptionBudget
}

// DrainPlan is what a drain would do on a node.
type DrainPlan struct {
	Evict    []string // "namespace/pod"
	Ignored  []string // DaemonSet, mirror and finished pods (with the reason)
	Problems []string // pods that stop the drain with these options

	problemPods []corev1.Pod // the pods behind Problems, which "drain anyway" would evict

	// PodDisruptionBudgets that hold pods back (advice only: they never make
	// the drain need force, and evictions still go through the Eviction API).
	Budgets          []BudgetHold
	BudgetConflicts  []BudgetConflict
	BudgetsInvalid   []string // budgets with an unreadable selector (not checked)
	BudgetsUnchecked string   // why the budgets could not be listed (empty when they were)
}

// drainPods sorts the pods of node into those to evict, those left alone,
// and those that block the drain, as kubectl drain does with
// --ignore-daemonsets.
func (c *Client) drainPods(ctx context.Context, node string, o DrainOptions) ([]corev1.Pod, DrainPlan, error) {
	var plan DrainPlan
	l, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node})
	if err != nil {
		return nil, plan, err
	}
	var evict []corev1.Pod
	for _, p := range l.Items {
		if p.Spec.NodeName != node {
			continue
		}
		id := p.Namespace + "/" + p.Name
		ctrl := metav1.GetControllerOf(&p)
		switch {
		case p.DeletionTimestamp != nil:
			plan.Ignored = append(plan.Ignored, id+" (terminating)")
			continue
		case p.Annotations[corev1.MirrorPodAnnotationKey] != "":
			plan.Ignored = append(plan.Ignored, id+" (static pod)")
			continue
		case ctrl != nil && ctrl.Kind == "DaemonSet":
			plan.Ignored = append(plan.Ignored, id+" (DaemonSet)")
			continue
		}
		finished := p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
		if ctrl == nil && !finished && !o.Force {
			plan.Problems = append(plan.Problems, id+": not managed by a controller (force deletes it for good)")
			plan.problemPods = append(plan.problemPods, p)
			continue
		}
		if !finished && !o.DeleteEmptyDirData && hasEmptyDir(p) {
			plan.Problems = append(plan.Problems, id+": uses emptyDir storage (its data would be lost)")
			plan.problemPods = append(plan.problemPods, p)
			continue
		}
		evict = append(evict, p)
		plan.Evict = append(plan.Evict, id)
	}
	sort.Strings(plan.Evict)
	sort.Strings(plan.Ignored)
	return evict, plan, nil
}

func hasEmptyDir(p corev1.Pod) bool {
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir != nil {
			return true
		}
	}
	return false
}

// PlanDrain lists the pods a drain of node would evict, and what stops it.
func (c *Client) PlanDrain(ctx context.Context, node string, o DrainOptions) (DrainPlan, error) {
	evict, plan, err := c.drainPods(ctx, node, o)
	if err == nil {
		// the dialog may also offer to evict the problem pods: check them too
		c.planBudgets(ctx, append(evict, plan.problemPods...), &plan)
	}
	return plan, err
}

// Drain cordons node and evicts its pods through the Eviction API, so that
// PodDisruptionBudgets are respected (refused evictions are retried until
// the timeout), then waits for them to go. DaemonSet pods stay. Progress is
// written to out, one line per event.
func (c *Client) Drain(ctx context.Context, node string, o DrainOptions, out io.Writer) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	if o.RetryDelay == 0 {
		o.RetryDelay = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if err := c.SetUnschedulable(ctx, node, true); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}
	fmt.Fprintf(out, "node %s cordoned\n", node)
	pods, plan, err := c.drainPods(ctx, node, o)
	if err != nil {
		return err
	}
	if len(plan.Problems) > 0 {
		for _, p := range plan.Problems {
			fmt.Fprintf(out, "✗ %s\n", p)
		}
		return fmt.Errorf("%d pods stop the drain", len(plan.Problems))
	}
	for _, p := range plan.Ignored {
		fmt.Fprintf(out, "· left alone: %s\n", p)
	}
	if len(pods) == 0 {
		fmt.Fprintln(out, "no pods to evict")
		return nil
	}
	fmt.Fprintf(out, "evicting %d pods…\n", len(pods))
	type result struct {
		pod corev1.Pod
		err error
	}
	results := make(chan result, len(pods))
	for _, p := range pods {
		go func(p corev1.Pod) {
			results <- result{p, c.evictAndWait(ctx, p, o.RetryDelay, out)}
		}(p)
	}
	failed := 0
	for range pods {
		r := <-results
		id := r.pod.Namespace + "/" + r.pod.Name
		if r.err != nil {
			failed++
			fmt.Fprintf(out, "✗ %s: %v\n", id, r.err)
			continue
		}
		fmt.Fprintf(out, "✓ %s evicted\n", id)
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d pods were not evicted", failed, len(pods))
	}
	fmt.Fprintf(out, "node %s drained\n", node)
	return nil
}

// evictAndWait evicts one pod, retrying while a PodDisruptionBudget refuses
// it (429), and waits until it is gone (or replaced by a pod with the same
// name, as a StatefulSet does).
func (c *Client) evictAndWait(ctx context.Context, p corev1.Pod, retry time.Duration, out io.Writer) error {
	pods := c.Core.CoreV1().Pods(p.Namespace)
	ev := &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace}}
	warned := false
	for {
		err := pods.EvictV1(ctx, ev)
		if err == nil || apierrors.IsNotFound(err) {
			break
		}
		if !apierrors.IsTooManyRequests(err) {
			return err
		}
		if !warned {
			fmt.Fprintf(out, "… %s/%s: %s; retrying\n", p.Namespace, p.Name, FirstLine(err.Error()))
			warned = true
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out: %v", err)
		case <-time.After(retry):
		}
	}
	for {
		cur, err := pods.Get(ctx, p.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || err == nil && cur.UID != p.UID {
			return nil
		}
		if err != nil && ctx.Err() == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for the pod to terminate")
		case <-time.After(time.Second):
		}
	}
}

// ---- cron jobs ---------------------------------------------------------------

// TriggerCronJob creates a job from a cron job's template now, like
// kubectl create job --from=cronjob/name. It returns the job's name.
func (c *Client) TriggerCronJob(ctx context.Context, ns, name string) (string, error) {
	if err := c.checkWrite(); err != nil {
		return "", err
	}
	cj, err := c.Core.BatchV1().CronJobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	jobName := fmt.Sprintf("%s-manual-%d", name, time.Now().Unix()%100000)
	if len(jobName) > 63 {
		jobName = jobName[len(jobName)-63:]
	}
	annotations := map[string]string{"cronjob.kubernetes.io/instantiate": "manual"}
	for k, v := range cj.Spec.JobTemplate.Annotations {
		annotations[k] = v
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:        jobName,
			Namespace:   ns,
			Labels:      cj.Spec.JobTemplate.Labels,
			Annotations: annotations,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "CronJob", Name: cj.Name, UID: cj.UID,
				Controller: ptr(true), BlockOwnerDeletion: ptr(true),
			}},
		},
		Spec: cj.Spec.JobTemplate.Spec,
	}
	created, err := c.Core.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{FieldManager: "kscope"})
	if err != nil {
		return "", err
	}
	return created.Name, nil
}

// SetCronJobSuspend suspends (true) or resumes a cron job.
func (c *Client) SetCronJobSuspend(ctx context.Context, ns, name string, suspend bool) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	patch := fmt.Sprintf(`{"spec":{"suspend":%t}}`, suspend)
	_, err := c.Core.BatchV1().CronJobs(ns).Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{FieldManager: "kscope"})
	return err
}

func ptr[T any](v T) *T { return &v }

// ---- rollout history ------------------------------------------------------------

// Revision is one entry of a workload's rollout history.
type Revision struct {
	Number  int64
	Current bool
	Created time.Time
	Images  []string
	Cause   string // kubernetes.io/change-cause
	Name    string // the ReplicaSet or ControllerRevision
	// Template is its pod template as YAML, to compare revisions.
	Template string

	meta metav1.ObjectMeta // of the ReplicaSet or ControllerRevision
}

// Rollbackable reports whether a rollout history applies.
func (r Resource) Rollbackable() bool { return r.Restartable() }

const (
	revisionAnnotation = "deployment.kubernetes.io/revision"
	changeCause        = "kubernetes.io/change-cause"
)

// Revisions lists the rollout history of a deployment (its ReplicaSets) or
// of a statefulset or daemonset (its ControllerRevisions), newest first.
func (c *Client) Revisions(ctx context.Context, r Resource, ns, name string) ([]Revision, error) {
	var out []Revision
	switch r.ID() {
	case "deployments.apps":
		d, err := c.Core.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		cur := d.Annotations[revisionAnnotation]
		rss, err := c.ownedReplicaSets(ctx, d)
		if err != nil {
			return nil, err
		}
		for _, rs := range rss {
			n, err := strconv.ParseInt(rs.Annotations[revisionAnnotation], 10, 64)
			if err != nil {
				continue
			}
			out = append(out, Revision{
				Number: n, Current: rs.Annotations[revisionAnnotation] == cur,
				Created: rs.CreationTimestamp.Time, Images: images(rs.Spec.Template.Spec),
				Cause: rs.Annotations[changeCause], Name: rs.Name, Template: deploymentTemplate(&rs), meta: rs.ObjectMeta,
			})
		}
	case "statefulsets.apps", "daemonsets.apps":
		obj, err := c.Get(ctx, r, ns, name)
		if err != nil {
			return nil, err
		}
		l, err := c.Core.AppsV1().ControllerRevisions(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		curName := ""
		if r.Is("apps", "statefulsets") {
			curName, _, _ = unstructured.NestedString(obj.Object, "status", "updateRevision")
		}
		var newest int64
		for _, cr := range l.Items {
			if !ownedBy(cr.OwnerReferences, string(obj.GetUID())) {
				continue
			}
			rev := Revision{Number: cr.Revision, Created: cr.CreationTimestamp.Time, Name: cr.Name, Cause: cr.Annotations[changeCause], meta: cr.ObjectMeta}
			rev.Images, rev.Template = revisionImages(cr.Data.Raw), revisionTemplate(cr.Data.Raw)
			rev.Current = curName != "" && cr.Name == curName
			newest = max(newest, cr.Revision)
			out = append(out, rev)
		}
		if curName == "" {
			for i := range out {
				out[i].Current = out[i].Number == newest
			}
		}
	default:
		return nil, fmt.Errorf("%s has no rollout history", strings.ToLower(r.Kind))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number > out[j].Number })
	return out, nil
}

func ownedBy(refs []metav1.OwnerReference, uid string) bool {
	for _, o := range refs {
		if string(o.UID) == uid {
			return true
		}
	}
	return false
}

func (c *Client) ownedReplicaSets(ctx context.Context, d *appsv1.Deployment) ([]appsv1.ReplicaSet, error) {
	sel, err := metav1.LabelSelectorAsSelector(d.Spec.Selector)
	if err != nil {
		return nil, err
	}
	l, err := c.Core.AppsV1().ReplicaSets(d.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil, err
	}
	var out []appsv1.ReplicaSet
	for _, rs := range l.Items {
		if ownedBy(rs.OwnerReferences, string(d.UID)) {
			out = append(out, rs)
		}
	}
	return out, nil
}

func images(spec corev1.PodSpec) []string {
	var out []string
	for _, c := range spec.Containers {
		out = append(out, c.Image)
	}
	return out
}

// revisionImages reads the container images from a ControllerRevision's data
// (a patch of the pod template).
func revisionImages(raw []byte) []string {
	var data struct {
		Spec struct {
			Template struct {
				Spec corev1.PodSpec `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	return images(data.Spec.Template.Spec)
}

func deploymentTemplate(rs *appsv1.ReplicaSet) string {
	t := rs.Spec.Template.DeepCopy()
	delete(t.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	b, _ := yaml.Marshal(t)
	return string(b)
}

func revisionTemplate(raw []byte) string {
	var data struct {
		Spec struct {
			Template map[string]any `json:"template"`
		} `json:"spec"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return ""
	}
	delete(data.Spec.Template, "$patch")
	b, _ := yaml.Marshal(data.Spec.Template)
	return string(b)
}

// Rollback rolls a workload back to revision rev, like kubectl rollout undo
// --to-revision: the pod template of that revision becomes the current one.
func (c *Client) Rollback(ctx context.Context, r Resource, ns, name string, rev int64) error {
	if err := c.checkWrite(); err != nil {
		return err
	}
	revs, err := c.Revisions(ctx, r, ns, name)
	if err != nil {
		return err
	}
	var target *Revision
	for i := range revs {
		if revs[i].Number == rev {
			target = &revs[i]
		}
	}
	if target == nil {
		return fmt.Errorf("revision %d not found", rev)
	}
	if target.Current {
		return fmt.Errorf("revision %d is already the current one", rev)
	}
	opts := metav1.PatchOptions{FieldManager: "kscope"}
	if r.Is("apps", "deployments") {
		rs, err := c.Core.AppsV1().ReplicaSets(ns).Get(ctx, target.Name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		tmpl := rs.Spec.Template.DeepCopy()
		delete(tmpl.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
		patch, err := json.Marshal([]map[string]any{{"op": "replace", "path": "/spec/template", "value": tmpl}})
		if err != nil {
			return err
		}
		_, err = c.Core.AppsV1().Deployments(ns).Patch(ctx, name, types.JSONPatchType, patch, opts)
		return err
	}
	cr, err := c.Core.AppsV1().ControllerRevisions(ns).Get(ctx, target.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if r.Is("apps", "statefulsets") {
		_, err = c.Core.AppsV1().StatefulSets(ns).Patch(ctx, name, types.StrategicMergePatchType, cr.Data.Raw, opts)
	} else {
		_, err = c.Core.AppsV1().DaemonSets(ns).Patch(ctx, name, types.StrategicMergePatchType, cr.Data.Raw, opts)
	}
	return err
}

// ---- secrets --------------------------------------------------------------------

// SecretValue is one decoded key of a secret.
type SecretValue struct {
	Key    string
	Value  string // the decoded text ("" for binary data)
	Binary bool
	Size   int
}

// SecretData returns the decoded keys of a secret, sorted, and its type.
func (c *Client) SecretData(ctx context.Context, ns, name string) ([]SecretValue, string, error) {
	s, err := c.Core.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, "", err
	}
	return decodeSecret(s), string(s.Type), nil
}

func decodeSecret(s *corev1.Secret) []SecretValue {
	seen := map[string]bool{}
	var out []SecretValue
	for k, v := range s.Data {
		seen[k] = true
		sv := SecretValue{Key: k, Size: len(v)}
		if utf8.Valid(v) {
			sv.Value = string(v)
		} else {
			sv.Binary = true
		}
		out = append(out, sv)
	}
	for k, v := range s.StringData { // only set on objects not yet stored
		if !seen[k] {
			out = append(out, SecretValue{Key: k, Value: v, Size: len(v)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
