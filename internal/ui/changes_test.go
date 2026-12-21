package ui

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func rolledOut(revisions int) []runtime.Object {
	yes := true
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	tmpl := func(image, secret string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: sel.MatchLabels},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: image, Env: []corev1.EnvVar{{Name: "PASSWORD", Value: secret}}}}}}
	}
	rs := func(name, rev string, t corev1.PodTemplateSpec, ago time.Duration) runtime.Object {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, UID: types.UID(name), Labels: sel.MatchLabels,
			CreationTimestamp: metav1.Time{Time: time.Now().Add(-ago)}, Annotations: map[string]string{"deployment.kubernetes.io/revision": rev, "kubernetes.io/change-cause": "release " + rev},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "dep", Controller: &yes}}},
			Spec: appsv1.ReplicaSetSpec{Selector: sel, Template: t}}
	}
	objs := []runtime.Object{
		&appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "dep", Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}},
			Spec:       appsv1.DeploymentSpec{Selector: sel, Template: tmpl("web:2", "s3cret")}},
		rs("web-2", "2", tmpl("web:2", "s3cret"), 5*time.Minute),
	}
	if revisions > 1 {
		objs = append(objs, rs("web-1", "1", tmpl("web:1", "hunter2"), time.Hour))
	}
	return objs
}

// onLine runs the line of the overview with that text.
func onLine(t *testing.T, m *Model, text string) {
	t.Helper()
	d := m.activeTab().(*dashTab)
	for i, l := range d.flat {
		if l.act != nil && strings.Contains(l.text, text) {
			d.cursor = i
			press(m, "enter")
			return
		}
	}
	t.Fatalf("no line %q", text)
}

func TestE2EWhatChanged(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m, rolledOut(2)...)
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "enter")
	lines := screen(m)
	text := strings.Join(lines, "\n")
	for _, want := range []string{"Diagnosis", "What changed?", "Revision 2 of deployment web: rolled out 5m", "image of app: web:1 → web:2", "variables of app: PASSWORD changed", "Change cause: release 2"} {
		if !contains(lines, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hunter2") || strings.Contains(text, "s3cret") {
		t.Errorf("a value is shown:\n%s", text)
	}
	onLine(t, m, "full diff")
	if v, ok := m.overlay.(*diffView); !ok || v.onYes != nil || !contains(v.lines, "web:1") {
		t.Fatalf("diff: %T", m.overlay)
	}
	m.overlay = nil
	onLine(t, m, "undo")
	if _, ok := m.overlay.(*picker); !ok {
		t.Fatalf("history: %T, status %q", m.overlay, m.status)
	}
	m.overlay = nil
	// read-only: the same flow only compares
	m.client.ReadOnly = true
	onLine(t, m, "undo")
	press(m, "down", "enter")
	if v, ok := m.overlay.(*diffView); !ok || v.onYes != nil {
		t.Errorf("read-only: %T", m.overlay)
	}
}

func TestE2EWhatChangedWithoutHistory(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m, rolledOut(1)...)
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "enter")
	if lines := screen(m); !contains(lines, "Revision 2 of deployment web: rolled out 5m") || contains(lines, "undo") || contains(lines, "Compared") {
		t.Errorf("single revision:\n%s", strings.Join(lines, "\n"))
	}

	m = testModel(t)
	cs, _ := fakeCluster(t, m, rolledOut(2)...)
	cs.PrependReactor("list", "replicasets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("refused by the server")
	})
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "enter")
	if lines := screen(m); !contains(lines, "Diagnosis") || !contains(lines, "Pods · 0") || !contains(lines, "could not be read: refused by the server") {
		t.Errorf("failed read:\n%s", strings.Join(lines, "\n"))
	}
}

// With a single revision a config map is the only thing that may have changed.
// It is not read again at every refresh.
func TestE2EStaleConfigOfASingleRevision(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"kind":"PartialObjectMetadata","apiVersion":"meta.k8s.io/v1","metadata":{"name":"cfg","managedFields":[
			{"manager":"a","operation":"Update","time":%q,"fieldsType":"FieldsV1","fieldsV1":{"f:data":{}}}]}}`, time.Now().UTC().Format(time.RFC3339))
	}))
	defer srv.Close()
	m := testModel(t)
	yes := true
	p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-2-a", Labels: map[string]string{"app": "web"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-2", UID: "web-2", Controller: &yes}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", EnvFrom: []corev1.EnvFromSource{
			{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "cfg"}}}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Time{Time: time.Now().Add(-time.Hour)}}}}}}}
	fakeCluster(t, m, append(rolledOut(1), p)...)
	m.client.Config = &rest.Config{Host: srv.URL}
	showList(m, deploysRes, kube.Row{Name: "web", Namespace: "default", Cells: []string{"web"}})
	press(m, "enter")
	d := m.activeTab().(*dashTab)
	for range 2 {
		if lines := screen(m); !contains(lines, "config map cfg was updated") || contains(lines, "Compared") {
			t.Errorf("screen:\n%s", strings.Join(lines, "\n"))
		}
		d.busy = false
		runCmd(m, d.fetch(m))
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the config map was read %d times", n)
	}
}
