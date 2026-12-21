package kube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

func TestTemplateDiff(t *testing.T) {
	const base = `
metadata:
  labels: {app: web}
spec:
  containers:
  - name: app
    image: web:1
    args: [--token=hunter2]
    env:
    - {name: A, value: hunter2}
    - {name: B, value: x}
    resources: {limits: {memory: 128Mi}}
    livenessProbe: {httpGet: {path: /live}}
  - {name: side, image: side:1}
  volumes:
  - {name: cfg, configMap: {name: one}}
`
	edit := func(pairs ...string) string { return strings.NewReplacer(pairs...).Replace(base) }
	for name, tc := range map[string]struct {
		after string
		want  []string
	}{
		"same":  {base, []string{"nothing in the pod template"}},
		"image": {edit("web:1", "web:2"), []string{"image of app: web:1 → web:2"}},
		"all, images first": {edit("app: web", "app: web, tier: x", "web:1", "web:2", "token=hunter2", "token=s3cret", "{name: A, value: hunter2}", "{name: A, value: s3cret}",
			"{name: B, value: x}", "{name: C, value: y}", "128Mi", "256Mi, cpu: 1", "/live", "/ok", "{name: side, image: side:1}", "{name: new, image: new:1}",
			"name: one", "name: two", "  volumes:", "  nodeSelector: {a: b}\n  volumes:"),
			[]string{"image of app: web:1 → web:2", "container new added (new:1)", "container side removed", "variables of app: A changed, B removed, C added",
				"cpu limit of app: none → 1", "memory limit of app: 128Mi → 256Mi", "liveness probe of app changed", "arguments of app changed",
				"volumes: cfg changed", "pod: nodeSelector added", "labels: tier added"}},
		"order of the variables": {edit("    - {name: A, value: hunter2}\n    - {name: B, value: x}", "    - {name: B, value: x}\n    - {name: A, value: hunter2}"),
			[]string{"variables of app: their order changed"}},
		"restart":  {edit("metadata:", "metadata:\n  annotations: {kubectl.kubernetes.io/restartedAt: '2026-01-02T03:04:05Z'}"), []string{"restarted on request (rollout restart)"}},
		"no data":  {"", []string{"the pod templates could not be compared"}},
		"not yaml": {"a: [", []string{"the pod templates could not be compared"}},
	} {
		got := templateDiff(base, tc.after)
		if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
			t.Errorf("%s:\n%s\nwant\n%s", name, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
		}
		if s := strings.Join(got, " "); strings.Contains(s, "hunter2") || strings.Contains(s, "s3cret") {
			t.Errorf("%s: a value is shown: %s", name, s)
		}
	}
}

func TestCauseText(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "release 5\nmore": "release 5",
		"kubectl set env deployment/web PASSWORD=hunter2 --record=true": "kubectl set env …",
	} {
		if got := (Revision{Cause: in}).CauseText(); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func fields(at time.Time, raw string) metav1.ManagedFieldsEntry {
	return metav1.ManagedFieldsEntry{Manager: "m", Operation: "Update", Time: &metav1.Time{Time: at}, FieldsV1: &metav1.FieldsV1{Raw: []byte(raw)}}
}

func TestRolloutTime(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	stsRes := Resource{Group: "apps", Version: "v1", Name: "statefulsets", Kind: "StatefulSet", Namespaced: true}
	rev := func(name string, n int64, created time.Time, mut ...func(*Revision)) Revision {
		rv := Revision{Name: name, Number: n, Created: created}
		for _, f := range mut {
			f(&rv)
		}
		return rv
	}
	history := func(rv *Revision) { rv.meta.Annotations = map[string]string{revisionHistoryAnnotation: "1"} }
	numbered := func(at time.Time) func(*Revision) {
		return func(rv *Revision) {
			rv.meta.ManagedFields = []metav1.ManagedFieldsEntry{fields(at, `{"f:revision":{}}`), fields(now, `{"f:metadata":{}}`)}
		}
	}
	cond := func(rs, reason string, at time.Time) *appsv1.Deployment {
		return &appsv1.Deployment{Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: "Progressing", Status: "True", Reason: reason,
			LastUpdateTime: metav1.Time{Time: at}, Message: fmt.Sprintf("ReplicaSet %q has successfully progressed.", rs)}}}}
	}
	for name, tc := range map[string]struct {
		res  Resource
		dep  *appsv1.Deployment
		revs []Revision
		at   time.Time
		step string
		used bool
	}{
		"new replica set":            {deployRes, cond("b", "NewReplicaSetAvailable", ago(3)), []Revision{rev("b", 2, ago(5)), rev("a", 1, ago(90))}, ago(5), "rolled out", false},
		"undo":                       {deployRes, cond("a", "NewReplicaSetAvailable", ago(3)), []Revision{rev("a", 3, ago(90), history), rev("b", 2, ago(50))}, ago(3), "rollout finished", true},
		"undo in progress":           {deployRes, cond("a", "ReplicaSetUpdated", ago(3)), []Revision{rev("a", 3, ago(90)), rev("b", 2, ago(50))}, ago(3), "rollout last moved on", true},
		"undo of an undo":            {deployRes, cond("b", "NewReplicaSetAvailable", ago(3)), []Revision{rev("b", 4, ago(50), history), rev("a", 3, ago(90), history)}, ago(3), "rollout finished", true},
		"condition of another":       {deployRes, cond("b", "NewReplicaSetAvailable", ago(3)), []Revision{rev("a", 3, ago(90), history), rev("b", 2, ago(50))}, time.Time{}, "", true},
		"condition older than that":  {deployRes, cond("a", "NewReplicaSetAvailable", ago(80)), []Revision{rev("a", 3, ago(90), history), rev("b", 2, ago(50))}, time.Time{}, "", true},
		"undo, deployment not read":  {deployRes, nil, []Revision{rev("a", 3, ago(90), history), rev("b", 2, ago(50))}, time.Time{}, "", true},
		"controller revision":        {stsRes, nil, []Revision{rev("b", 2, ago(5), numbered(ago(5))), rev("a", 1, ago(90))}, ago(5), "rolled out", false},
		"controller revision again":  {stsRes, nil, []Revision{rev("a", 3, ago(90), numbered(ago(4))), rev("b", 2, ago(50))}, ago(4), "rolled out", true},
		"again, no managed fields":   {stsRes, nil, []Revision{rev("a", 3, ago(90)), rev("b", 2, ago(50))}, time.Time{}, "", true},
		"updated, maybe used before": {stsRes, nil, []Revision{rev("b", 4, ago(50), numbered(ago(4))), rev("a", 3, ago(90))}, time.Time{}, "", false},
	} {
		var obj *unstructured.Unstructured
		if tc.dep != nil {
			o, err := runtime.DefaultUnstructuredConverter.ToUnstructured(tc.dep)
			if err != nil {
				t.Fatal(err)
			}
			obj = &unstructured.Unstructured{Object: o}
		}
		at, step := rolloutTime(tc.res, obj, tc.revs, 0)
		if used := reused(tc.revs, 0); !at.Equal(tc.at) || step != tc.step && !at.IsZero() || used != tc.used {
			t.Errorf("%s: %v %q reused %v, want %v %q %v", name, at, step, used, tc.at, tc.step, tc.used)
		}
	}
}

func TestRolloutEvidence(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	revs := []Revision{{Number: 2, Name: "web-2", Current: true}, {Number: 1, Name: "web-1"}}
	mk := func(rs, state string) PodReport {
		p := pod("default", rs+state, "n", ctrlRef("ReplicaSet", rs, types.UID(rs)))
		s := corev1.ContainerStatus{Name: "app"}
		switch state {
		case "ok":
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
			s.Ready, s.State.Running = true, &corev1.ContainerStateRunning{}
		case "starting":
			s.State.Running = &corev1.ContainerStateRunning{}
		case "between crashes":
			s.State.Running = &corev1.ContainerStateRunning{}
			s.LastTerminationState.Terminated = ended(1, "Error", time.Minute, now)
		case "restarted yesterday":
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
			s.Ready, s.State.Running, s.RestartCount = true, &corev1.ContainerStateRunning{}, 1
			s.LastTerminationState.Terminated = ended(1, "Error", 20*time.Hour, now)
		default:
			s.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
		}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{s}
		if state == "going" {
			p.DeletionTimestamp = &metav1.Time{Time: now}
		}
		return PodReport{Pod: *p, Findings: DiagnosePod(p, nil, nil, now)}
	}
	for name, tc := range map[string]struct {
		pods        []PodReport
		reused      bool
		unknown     bool
		unavailable time.Duration // since the rollout
		want        string
		not         string
	}{
		"old fine, new not": {pods: []PodReport{mk("web-2", "bad"), mk("web-2", "between crashes"), mk("web-1", "ok")},
			want: "The problems started after the rollout: 2 pods of revision 2 with problems, 1 pod of an older revision healthy."},
		"old one restarted long ago": {pods: []PodReport{mk("web-2", "bad"), mk("web-1", "restarted yesterday")},
			want: "The problems started after the rollout: 1 pod of revision 2 with problems, 1 pod of an older revision healthy."},
		"rollback":          {pods: []PodReport{mk("web-2", "bad"), mk("web-1", "ok")}, reused: true, want: "1 pod of revision 2 with", not: "started"},
		"time not known":    {pods: []PodReport{mk("web-2", "bad"), mk("web-1", "ok")}, unknown: true, want: "1 pod of revision 2 with", not: "started"},
		"both fail":         {pods: []PodReport{mk("web-2", "bad"), mk("web-1", "bad"), mk("web-1", "ok")}, want: "they may be older than the rollout"},
		"all fine":          {pods: []PodReport{mk("web-2", "ok"), mk("web-1", "ok")}},
		"only starting":     {pods: []PodReport{mk("web-2", "starting"), mk("web-1", "ok")}},
		"old one going":     {pods: []PodReport{mk("web-2", "bad"), mk("web-1", "going")}},
		"nothing to say":    {pods: []PodReport{mk("web-2", "bad")}},
		"not ours":          {pods: []PodReport{mk("web-2", "bad"), mk("other", "ok")}},
		"unavailable later": {pods: []PodReport{mk("web-2", "bad")}, unavailable: 10 * time.Minute, want: "The deployment stopped being available after the rollout: 50m ago, 10m after it began."},
		"unavailable since": {pods: []PodReport{mk("web-2", "bad")}, unavailable: -10 * time.Minute},
	} {
		ch := &Changes{Res: deployRes, Name: "web", Current: revs[0], Reused: tc.reused, At: now.Add(-time.Hour)}
		if tc.unknown {
			ch.At = time.Time{}
		}
		d := &appsv1.Deployment{}
		if tc.unavailable != 0 {
			d.Status.Conditions = []appsv1.DeploymentCondition{{Type: "Available", Status: "False", LastTransitionTime: metav1.Time{Time: ch.At.Add(tc.unavailable)}}}
		}
		o, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(d)
		got := rolloutEvidence(ch, &unstructured.Unstructured{Object: o}, revs, tc.pods, false, now)
		if tc.want == "" && got != "" || !strings.Contains(got, tc.want) || tc.not != "" && strings.Contains(got, tc.not) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestRevisionOfAControllerRevisionPod(t *testing.T) {
	revs := []Revision{{Number: 3, Name: "db-aaa"}, {Number: 2, Name: "db-bbb"}}
	for hash, want := range map[string]int64{"db-aaa": 3, "bbb": 2, "ccc": 0, "": 0} {
		p := pod("default", "db-0", "n", ctrlRef("StatefulSet", "db", "u"))
		p.Labels = map[string]string{"controller-revision-hash": hash}
		if got := revisionOf(p, "db", revs); got != want {
			t.Errorf("%q: %d, want %d", hash, got, want)
		}
	}
}

func TestStaleConfig(t *testing.T) {
	now := time.Now().UTC()
	var accepts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/secrets/") {
			accepts = append(accepts, r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "application/json")
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		at := now.Add(-time.Minute)
		switch name {
		case "forbidden":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
			return
		case "gone":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
			return
		case "old":
			at = now.Add(-24 * time.Hour)
		}
		fmt.Fprintf(w, `{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":{"name":%q,"managedFields":[
			{"manager":"a","operation":"Update","time":%q,"fieldsType":"FieldsV1","fieldsV1":{"f:data":{}}},
			{"manager":"b","operation":"Update","time":%q,"fieldsType":"FieldsV1","fieldsV1":{"f:metadata":{}}}]}}`,
			name, at.Format(time.RFC3339), now.Format(time.RFC3339))
	}))
	defer srv.Close()
	c := &Client{Config: &rest.Config{Host: srv.URL}}

	yes := true
	from := func(name string) corev1.EnvFromSource {
		return corev1.EnvFromSource{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}, Optional: &yes}}
	}
	mk := func(name string, started time.Duration) PodReport {
		p := pod("default", name, "n", nil)
		p.Spec.Volumes = []corev1.Volume{{Name: "s", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "creds"}}},
			{Name: "unused", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "unused"}}}}
		p.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{from("new"), from("old"), from("forbidden"), from("gone")}
		p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "s"}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Time{Time: now.Add(-started)}}}}}
		return PodReport{Pod: *p}
	}
	stale, unchecked := c.staleConfig(context.Background(), "default", []PodReport{mk("a", time.Hour), mk("b", 0)}, nil)
	got := strings.Join(stale, "\n")
	if len(stale) != 2 || !strings.Contains(got, "config map new was updated 1m ago, after 1 of 2 pods started") || !strings.Contains(got, "secret creds was updated") {
		t.Errorf("stale:\n%s", got)
	}
	if strings.Join(unchecked, ",") != "config map forbidden" {
		t.Errorf("unchecked: %v", unchecked)
	}
	if len(accepts) != 1 || !strings.Contains(accepts[0], "PartialObjectMetadata") {
		t.Errorf("secrets asked for with %q", accepts)
	}
}

func TestWhatChanged(t *testing.T) {
	ctx := context.Background()
	objs := deploymentHistory()
	dep := objs[0].(*appsv1.Deployment)
	dep.TypeMeta = metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}
	now := time.Now().Truncate(time.Second)
	objs[1].(*appsv1.ReplicaSet).CreationTimestamp = metav1.Time{Time: now.Add(-time.Hour)}
	objs[2].(*appsv1.ReplicaSet).CreationTimestamp = metav1.Time{Time: now.Add(-time.Minute)}
	objs[1].(*appsv1.ReplicaSet).UID, objs[2].(*appsv1.ReplicaSet).UID = "web-1", "web-2"
	mk := func(name, rs string, ready bool) *corev1.Pod {
		p := pod("default", name, "n", ctrlRef("ReplicaSet", rs, types.UID(rs)))
		p.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}
		p.Labels = map[string]string{"app": "web"}
		if ready {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		} else {
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}}
		}
		return p
	}
	objs = append(objs, mk("old", "web-1", true), mk("new", "web-2", false), mk("alone", "none", true))
	for _, name := range []string{"web", "old", "new"} {
		c := relClient(objs...)
		r := podsTestRes
		if name == "web" {
			r = deployRes
		}
		rep, err := c.Report(ctx, r, "default", name)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := c.WhatChanged(ctx, r, rep, nil)
		if err != nil || ch == nil {
			t.Fatalf("%s: %v %v", name, ch, err)
		}
		if ch.Name != "web" || ch.Res.ID() != "deployments.apps" || ch.Previous == nil || ch.Previous.Number != 1 || strings.Join(ch.Diff, "|") != "image of web: web:1 → web:2" ||
			!ch.At.Equal(now.Add(-time.Minute)) || (ch.PodRevision == 1) != (name == "old") {
			t.Errorf("%s: %+v", name, ch)
		}
		if strings.Contains(ch.Evidence, "started after the rollout") != (name != "old") {
			t.Errorf("%s: evidence %q", name, ch.Evidence)
		}
	}

	c := relClient(objs...)
	rep, _ := c.Report(ctx, podsTestRes, "default", "alone")
	if ch, err := c.WhatChanged(ctx, podsTestRes, rep, nil); ch != nil || err != nil {
		t.Errorf("a pod without a workload: %+v %v", ch, err)
	}
	// a refused read is an error, not "nothing changed"
	c.Core.(*fake.Clientset).PrependReactor("*", "replicasets", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("refused") })
	for name, r := range map[string]Resource{"web": deployRes, "new": podsTestRes} {
		rep, err := c.Report(ctx, r, "default", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.WhatChanged(ctx, r, rep, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// a single revision: only its age
	c = relClient(dep, objs[2])
	rep, _ = c.Report(ctx, deployRes, "default", "web")
	if ch, err := c.WhatChanged(ctx, deployRes, rep, nil); err != nil || ch.Previous != nil || ch.Diff != nil || ch.At.IsZero() {
		t.Errorf("single: %+v %v", ch, err)
	}
}

func TestConfigTimes(t *testing.T) {
	var asked atomic.Int32
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":%d,"reason":%q}`, status,
				map[int]string{403: "Forbidden", 400: "BadRequest"}[status])
			return
		}
		fmt.Fprintf(w, `{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":{"name":"cfg","managedFields":[
			{"manager":"a","operation":"Update","time":%q,"fieldsType":"FieldsV1","fieldsV1":{"f:data":{}}}]}}`, time.Now().UTC().Format(time.RFC3339))
	}))
	defer srv.Close()
	p := pod("default", "a", "n", nil)
	p.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Time{Time: time.Now().Add(-time.Hour)}}}}}
	pods := []PodReport{{Pod: *p}}
	ctx := context.Background()
	c, other := &Client{Config: &rest.Config{Host: srv.URL}}, &Client{Config: &rest.Config{Host: srv.URL}}
	step := func(what string, c *Client, seen *ConfigTimes, stale, requests int) {
		t.Helper()
		asked.Store(0)
		got, _ := c.staleConfig(ctx, "default", pods, seen)
		if n := int(asked.Load()); len(got) != stale || n != requests {
			t.Errorf("%s: %v with %d requests, want %d", what, got, n, requests)
		}
	}
	seen := &ConfigTimes{}
	step("first", c, seen, 1, 1)
	step("again", c, seen, 1, 0)
	step("another overview", c, &ConfigTimes{}, 1, 1)
	step("another connection", other, seen, 1, 1)
	for k, e := range seen.seen {
		e.read = e.read.Add(-configTimesTTL)
		seen.seen[k] = e
	}
	step("expired", other, seen, 1, 1)

	status = http.StatusForbidden
	seen = &ConfigTimes{}
	step("forbidden", c, seen, 0, 1)
	step("still forbidden", c, seen, 0, 0)
	if _, un := c.staleConfig(ctx, "default", pods, seen); len(un) != 1 {
		t.Errorf("a remembered refusal is not told: %v", un)
	}
	status = http.StatusBadRequest
	seen = &ConfigTimes{}
	step("failed", c, seen, 0, 1)
	step("tried again", c, seen, 0, 1)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() { []*Client{c, other}[i%2].staleConfig(ctx, "default", pods, seen) })
	}
	wg.Wait()
}
