package kube

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func diagText(fs []Finding) string {
	var b strings.Builder
	for _, f := range fs {
		b.WriteString([]string{"E ", "W ", "I "}[f.Level] + f.Title + " | " + f.Detail + " | " + strings.Join(f.Pods, ",") + "\n")
	}
	return b.String()
}

func ended(code int32, reason string, ago time.Duration, now time.Time) *corev1.ContainerStateTerminated {
	return &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason, FinishedAt: metav1.NewTime(now.Add(-ago))}
}

func TestDiagnosePod(t *testing.T) {
	now := time.Now()
	waiting := func(reason, msg string) corev1.ContainerState {
		return corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: msg}}
	}
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	ev := func(reason, field, msg string) corev1.Event {
		return corev1.Event{Reason: reason, Message: msg, Type: "Warning", LastTimestamp: metav1.NewTime(now.Add(-time.Minute)),
			InvolvedObject: corev1.ObjectReference{FieldPath: field}}
	}
	for _, c := range []struct {
		name   string
		status corev1.PodStatus
		mut    func(*corev1.Pod)
		events []corev1.Event
		want   []string // nil: healthy
		not    string
	}{
		{name: "healthy", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, State: running}}}},
		{name: "completed", status: corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
			State: corev1.ContainerState{Terminated: ended(0, "Completed", time.Hour, now)}}}}},
		{name: "oom", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 4,
			State: waiting("CrashLoopBackOff", "back-off"), LastTerminationState: corev1.ContainerState{Terminated: ended(137, "OOMKilled", 2*time.Minute, now)}}}},
			want: []string{"E Container app: keeps crashing | 4 restarts, the last time: OOMKilled, it used more memory than it may (limit 64Mi), 2m ago"}},
		{name: "exit code", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 1,
			State: waiting("CrashLoopBackOff", ""), LastTerminationState: corev1.ContainerState{Terminated: ended(127, "Error", 5*time.Second, now)}}}},
			want: []string{"keeps crashing | 1 restart, the last time: exit code 127, the command was not found, 5s ago"}},
		{name: "image", status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ImagePullBackOff", "Back-off pulling")}}},
			events: []corev1.Event{ev("Failed", "spec.containers{app}", "Failed to pull image: not found"), ev("Failed", "spec.containers{app}", "Error: ImagePullBackOff")},
			want:   []string{"E Container app: the image app:1 cannot be pulled | Failed to pull image: not found"}},
		{name: "unschedulable", status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available: 3 Insufficient cpu."}}},
			want: []string{"E Not scheduled on any node | 0/3 nodes are available: 3 Insufficient cpu."}},
		{name: "mount", status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: waiting("ContainerCreating", "")}}},
			events: []corev1.Event{ev("FailedMount", "", "configmap \"x\" not found")},
			want:   []string{"E A volume cannot be mounted | configmap \"x\" not found"}},
		{name: "not ready", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: running}}},
			events: []corev1.Event{ev("Unhealthy", "spec.containers{other}", "other"), ev("Unhealthy", "spec.containers{app}", "Readiness probe failed: 503")},
			want:   []string{"W Container app: running but not ready | Readiness probe failed: 503"}},
		{name: "restarted long ago", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, RestartCount: 2, State: running,
			LastTerminationState: corev1.ContainerState{Terminated: ended(1, "Error", 72*time.Hour, now)}}}},
			want: []string{"I Container app: has restarted | 2 restarts, the last time: exit code 1, 3d ago"}},
		{name: "evicted", status: corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted", Message: "low on memory"}, want: []string{"E Evicted | low on memory"}},
		{name: "stuck", status: corev1.PodStatus{Phase: corev1.PodRunning}, mut: func(p *corev1.Pod) {
			p.DeletionTimestamp = &metav1.Time{Time: now.Add(-10 * time.Minute)}
		}, want: []string{"W Stuck terminating", "10m ago"}},
		{name: "killed by its deletion", status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app",
			State: corev1.ContainerState{Terminated: ended(137, "Error", time.Second, now)}}}}, mut: func(p *corev1.Pod) {
			p.DeletionTimestamp = &metav1.Time{Time: now}
		}, want: []string{"I Terminating"}, not: "failed"},
	} {
		p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "app:1",
			Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")}}}}}, Status: c.status}
		if c.mut != nil {
			c.mut(p)
		}
		got := diagText(DiagnosePod(p, c.events, nil, now))
		if c.want == nil && got != "" {
			t.Errorf("%s: %s", c.name, got)
		}
		if c.not != "" && strings.Contains(got, c.not) {
			t.Errorf("%s: %s", c.name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s lacks %q:\n%s", c.name, w, got)
			}
		}
	}
}

func TestMissingRefs(t *testing.T) {
	yes := true
	spec := corev1.PodSpec{
		Volumes: []corev1.Volume{
			{Name: "a", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "gone"}}}},
			{Name: "b", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "maybe", Optional: &yes}}},
			{Name: "c", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}},
		},
		Containers: []corev1.Container{{Name: "app", Env: []corev1.EnvVar{
			{Name: "OK", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}, Key: "user"}}},
			{Name: "NO", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}, Key: "password"}}},
		}}},
	}
	c, _ := typedClient(false,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "creds"}, Data: map[string][]byte{"user": nil}},
		&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "data"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}})
	got := diagText(c.MissingRefs(context.Background(), "default", spec))
	want := "E ConfigMap gone does not exist |  | \nE The claim data has no volume (Pending) |  | \nE Secret creds has no key password |  | \n"
	if got != want {
		t.Errorf("got:\n%swant:\n%s", got, want)
	}
}

func TestReportOfAWorkload(t *testing.T) {
	lbl := map[string]string{"app": "web"}
	two := int32(2)
	dep := &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "d"},
		Spec: appsv1.DeploymentSpec{Replicas: &two, Paused: true, Selector: &metav1.LabelSelector{MatchLabels: lbl}},
		Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{
			{Type: "Available", Status: "False", Reason: "MinimumReplicasUnavailable", Message: "not enough"}, {Type: "Progressing", Status: "True"}}}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1", UID: "rs", OwnerReferences: ctrlRef("Deployment", "web", "d")}}
	mk := func(name, owner string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: lbl, OwnerReferences: ctrlRef("ReplicaSet", "web-1", "rs")},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", RestartCount: 3,
				State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{Terminated: ended(1, "Error", time.Minute, time.Now())}}}}}
	}
	b := mk("web-b", "")
	b.Status.ContainerStatuses[0].RestartCount = 9 // still the same problem
	other := mk("foreign", "x")
	other.OwnerReferences = ctrlRef("ReplicaSet", "other", "zzz")
	c := relClient(dep, rs, mk("web-a", ""), b, other)
	rep, err := c.Report(context.Background(), deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Pods) != 2 {
		t.Errorf("%d pods, want 2: the pod of another owner does not count", len(rep.Pods))
	}
	got := diagText(rep.Findings)
	for _, want := range []string{"E Available is False: MinimumReplicasUnavailable | not enough", "keeps crashing | 3 restarts", "W The rollout is paused"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if n := strings.Count(got, "keeps crashing"); n != 1 {
		t.Errorf("the same problem of two pods is listed %d times:\n%s", n, got)
	}
	if strings.Contains(got, "Progressing") {
		t.Errorf("a good condition is reported:\n%s", got)
	}
	if rep.Output == nil || !rep.Output.Previous || rep.Output.Container != "app" {
		t.Errorf("output = %+v", rep.Output)
	}
}

func TestRemoveFinalizerAndForceDelete(t *testing.T) {
	ctx := context.Background()
	mk := func(deleting bool) *corev1.Pod {
		p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "p", UID: "u", Finalizers: []string{"a/x", "b/y"}}}
		if deleting {
			p.DeletionTimestamp = &metav1.Time{Time: time.Now()}
		}
		return p
	}
	if err := relClient(mk(false)).RemoveFinalizer(ctx, podsTestRes, "default", "p", "u", "b/y"); err == nil || !strings.Contains(err.Error(), "not being deleted") {
		t.Errorf("finalizer of a living object: %v", err)
	}
	c := relClient(mk(true))
	if err := c.RemoveFinalizer(ctx, podsTestRes, "default", "p", "other", "b/y"); err == nil {
		t.Error("the finalizer of another object with the same name was removed")
	}
	if err := c.RemoveFinalizer(ctx, podsTestRes, "default", "p", "u", "b/y"); err != nil {
		t.Fatal(err)
	}
	u, _ := c.Get(ctx, podsTestRes, "default", "p")
	if f := u.GetFinalizers(); len(f) != 1 || f[0] != "a/x" {
		t.Errorf("finalizers = %v", f)
	}

	fc, cs := typedClient(false, mk(true))
	var grace *int64
	cs.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		grace = a.(k8stesting.DeleteActionImpl).DeleteOptions.GracePeriodSeconds
		return false, nil, nil
	})
	if err := fc.ForceDelete(ctx, "default", "p"); err != nil || grace == nil || *grace != 0 {
		t.Errorf("force delete: %v, grace %v", err, grace)
	}
	ro, _ := typedClient(true, mk(true))
	if ro.ForceDelete(ctx, "default", "p") == nil || ro.RemoveFinalizer(ctx, podsTestRes, "default", "p", "u", "a/x") == nil {
		t.Error("allowed in read-only mode")
	}
}

var podsTestRes = Resource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true}
