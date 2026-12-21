package kube

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
)

const mib = 1 << 20

func sized(cpuReq, memReq, cpuLim, memLim string) SizingContainer {
	ct := SizingContainer{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}}
	set := func(l corev1.ResourceList, n corev1.ResourceName, v string) {
		if v != "" {
			l[n] = resource.MustParse(v)
		}
	}
	set(ct.Resources.Requests, corev1.ResourceCPU, cpuReq)
	set(ct.Resources.Requests, corev1.ResourceMemory, memReq)
	set(ct.Resources.Limits, corev1.ResourceCPU, cpuLim)
	set(ct.Resources.Limits, corev1.ResourceMemory, memLim)
	return ct
}

func adviceText(a ContainerAdvice) string {
	var out []string
	for _, v := range a.Values {
		n := "-"
		if v.New != nil {
			n = v.New.String()
		}
		out = append(out, fmt.Sprintf("%s.%s=%s (%s)", v.Section, v.Name, n, v.Reason))
	}
	return strings.Join(out, "\n")
}

func TestSuggestSizes(t *testing.T) {
	week := ContainerUsage{Covered: 7 * 24 * time.Hour, HasCPU: true, CPUP50: 0.05, CPUP95: 0.2, CPUMax: 0.9,
		HasMemory: true, MemP95: 180 * mib, MemMax: 200 * mib, ThrottleKnown: true, OOMKnown: true}
	with := func(f func(u *ContainerUsage)) ContainerUsage { u := week; f(&u); return u }
	for name, c := range map[string]struct {
		ct        SizingContainer
		u         ContainerUsage
		want, not []string
	}{
		"too much": {sized("1", "1Gi", "", "2Gi"), week,
			[]string{"requests.cpu=250m (p95 200m + 20%)", "requests.memory=240Mi (max 200Mi + 20%)", "limits.memory=320Mi (max 200Mi + 50%)"}, []string{"limits.cpu"}},
		"too little": {sized("50m", "64Mi", "", "240Mi"), week,
			[]string{"requests.cpu=250m", "requests.memory=240Mi", "limits.memory=320Mi"}, nil},
		"fits": {sized("220m", "256Mi", "", "300Mi"), week,
			[]string{"requests.cpu=- (fits", "requests.memory=- (fits", "limits.memory=- (fits"}, nil},
		"a loose limit stays": {sized("250m", "240Mi", "", "600Mi"), week, []string{"limits.memory=- (enough room"}, nil},
		"nothing set": {sized("", "", "", ""), week,
			[]string{"requests.cpu=250m (not set, ", "requests.memory=240Mi (not set, ", "limits.memory=- (not set: if you add one, at least 320Mi)"}, []string{"limits.cpu"}},
		"only limits: they are the requests": {sized("", "", "1", "1Gi"), week,
			[]string{"requests.cpu=250m (p95", "requests.memory=240Mi (max", "limits.cpu=- (no throttling)"}, nil},
		"a few hours: no lowering": {sized("1", "1Gi", "", "2Gi"), with(func(u *ContainerUsage) { u.Covered = 5 * time.Hour }),
			[]string{"requests.cpu=- (could be lower", "requests.memory=- (could be lower", "limits.memory=- (could be lower, too little data)"}, nil},
		"a few hours: raising is fine": {sized("50m", "64Mi", "", "128Mi"), with(func(u *ContainerUsage) { u.Covered = 5 * time.Hour }),
			[]string{"requests.cpu=250m", "requests.memory=240Mi", "limits.memory=320Mi"}, nil},
		"history not known": {sized("1", "1Gi", "", ""), with(func(u *ContainerUsage) { u.Covered = 0 }),
			[]string{"requests.cpu=- ", "requests.memory=- "}, nil},
		"OOM killed": {sized("250m", "1Gi", "", "1Gi"), with(func(u *ContainerUsage) { u.OOMPods, u.OOMLimit = 2, 1024*mib }),
			[]string{"requests.memory=- (not lowered: it was OOM killed)", "limits.memory=1536Mi (it was OOM killed at 1024Mi)"}, nil},
		"OOM killed, limit of then not known": {sized("250m", "200Mi", "", "200Mi"), with(func(u *ContainerUsage) { u.OOMPods = 1 }),
			[]string{"limits.memory=320Mi (it was OOM killed at 200Mi)"}, nil},
		"OOM killed, no usage": {sized("", "", "", "128Mi"), ContainerUsage{OOMPods: 1}, []string{"limits.memory=192Mi", "requests.memory=- (no usage known)"}, nil},
		"OOM killed, raised since": {sized("250m", "256Mi", "", "1Gi"), with(func(u *ContainerUsage) { u.OOMPods, u.OOMLimit = 1, 256*mib }),
			[]string{"limits.memory=- (already raised"}, nil},
		"OOM kills not known": {sized("250m", "240Mi", "", "4Gi"), with(func(u *ContainerUsage) { u.OOMKnown = false }),
			[]string{"limits.memory=- (could be lower, but OOM kills are not known)"}, nil},
		"throttled": {sized("500m", "240Mi", "500m", ""), with(func(u *ContainerUsage) { u.Throttled = 0.3 }),
			[]string{"requests.cpu=- (not lowered", "limits.cpu=- (this limit throttles it 30% of the time: raise or remove it)"}, nil},
		"throttling not known":          {sized("250m", "", "1", ""), with(func(u *ContainerUsage) { u.ThrottleKnown = false }), []string{"limits.cpu=- (throttling is not known)"}, nil},
		"request held by the CPU limit": {sized("50m", "240Mi", "200m", ""), week, []string{"requests.cpu=200m (p95 200m + 20%, but not above the limit)"}, nil},
		"idle": {sized("100m", "128Mi", "", "256Mi"), with(func(u *ContainerUsage) { u.CPUP95, u.MemMax = 0.0002, 3*mib }),
			[]string{"requests.cpu=10m (p95 under 1m + 20%)", "requests.memory=32Mi", "limits.memory=64Mi"}, nil},
		"no usage": {sized("1", "1Gi", "1", "1Gi"), ContainerUsage{}, []string{"requests.cpu=- (no usage known)", "requests.memory=- (no usage known)", "limits.memory=- (no usage known)"}, nil},
	} {
		a := SuggestSizes(c.ct, c.u)
		got := adviceText(a)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: lacks %q:\n%s", name, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: has %q:\n%s", name, n, got)
			}
		}
	}
}

// Whatever the usage, what is suggested is accepted by the API server, gives
// the memory room, and is not suggested to change again.
func TestSuggestSizesIsStable(t *testing.T) {
	for _, mem := range []float64{1, 30, 43, 100, 250, 700, 1000, 3000, 9000, 70000} {
		for _, cpu := range []float64{0, 0.001, 0.04, 0.09, 0.6, 1.3, 12} {
			for _, ct := range []SizingContainer{sized("", "", "", ""), sized("10m", "32Mi", "20m", "64Mi"), sized("30", "200Gi", "32", "256Gi"), sized("", "", "1", "1Gi")} {
				u := ContainerUsage{Covered: 7 * 24 * time.Hour, HasCPU: true, CPUP95: cpu, CPUMax: cpu, HasMemory: true, MemP95: mem * mib, MemMax: mem * mib, OOMKnown: true, ThrottleKnown: true}
				a := SuggestSizes(ct, u)
				next := SizingContainer{Name: "app", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{}, Limits: corev1.ResourceList{}}}
				for _, v := range a.Values {
					if v.Section == "limits" && v.Name == corev1.ResourceCPU && v.New != nil {
						t.Fatalf("a CPU limit is suggested")
					}
					if v.Section == "limits" && v.New != nil && v.New.AsApproximateFloat64() < mem*mib*memLimitHeadroom-1 {
						t.Errorf("mem %v: limit %s", mem, v.New)
					}
					if q := after(v); q != nil {
						l := next.Resources.Requests
						if v.Section == "limits" {
							l = next.Resources.Limits
						}
						l[v.Name] = *q
					}
				}
				for n, lim := range next.Resources.Limits {
					if req, ok := next.Resources.Requests[n]; ok && req.Cmp(lim) > 0 {
						t.Errorf("mem %v cpu %v: %s request %s above the limit %s", mem, cpu, n, req.String(), lim.String())
					}
				}
				if again := SuggestSizes(next, u); again.Changes() {
					t.Errorf("mem %v cpu %v: changes again:\n%s\nthen\n%s", mem, cpu, adviceText(a), adviceText(again))
				}
			}
		}
	}
}

func TestSizingDelta(t *testing.T) {
	u := ContainerUsage{Covered: 7 * 24 * time.Hour, HasCPU: true, CPUP95: 0.2, HasMemory: true, MemMax: 200 * mib, OOMKnown: true}
	cpu, mem := SizingDelta([]ContainerAdvice{SuggestSizes(sized("1", "1Gi", "", ""), u), SuggestSizes(sized("", "240Mi", "", ""), u)})
	if math.Round(cpu*1000) != -500 || mem != (240-1024)*mib {
		t.Errorf("cpu %v, mem %vMi", cpu, mem/mib)
	}
	// without a request the limit is the request: raising it counts
	_, mem = SizingDelta([]ContainerAdvice{SuggestSizes(sized("", "", "", "128Mi"), ContainerUsage{OOMPods: 1})})
	if mem != 64*mib {
		t.Errorf("mem %vMi", mem/mib)
	}
	if !LosesGuaranteed([]ContainerAdvice{SuggestSizes(sized("1", "1Gi", "1", "1Gi"), u)}) {
		t.Error("leaving the Guaranteed class is not seen")
	}
	if LosesGuaranteed([]ContainerAdvice{SuggestSizes(sized("1", "1Gi", "2", "1Gi"), u)}) || LosesGuaranteed(nil) {
		t.Error("it was not Guaranteed")
	}
}

func TestExactPods(t *testing.T) {
	long := strings.Repeat("a", 50) // the hash does not fit in the name of the pod
	for _, c := range []struct {
		kind, name, pod string
		want            bool
	}{
		{"Deployment", "web", "web-7d9f8c6b5-x7k2p", true},
		{"Deployment", "web", "web-api-x7k2p", false}, // the daemon set web-api
		{"Deployment", "web", "web-api-7d9f8c6b5-x7k2p", false},
		{"Deployment", "web", "myweb-7d9f8c6b5-x7k2p", false},
		{"Deployment", "we.b", "wexb-7d9f8c6b5-x7k2p", false},
		{"Deployment", long, (long + "-7d9f8c6b59-")[:58] + "x7k2p", true},
		{"Deployment", long, long + "-7d9f8-x7k2p", true},
		{"Deployment", strings.Repeat("a", 60), strings.Repeat("a", 58) + "x7k2p", true},
		{"Deployment", strings.Repeat("a", 57), strings.Repeat("a", 57) + "-x7k2p", true},
		{"StatefulSet", "db", "db-12", true},
		{"StatefulSet", "db", "db-replica-0", false},
		{"DaemonSet", "agent", "agent-x7k2p", true},
		{"DaemonSet", "agent", "agent-node-x7k2p", false},
		{"DaemonSet", strings.Repeat("b", 60), strings.Repeat("b", 58) + "x7k2p", true},
	} {
		if got := regexp.MustCompile(exactPods(c.kind, c.name)).MatchString(c.pod); got != c.want {
			t.Errorf("%s %s, pod %s: %v (%s)", c.kind, c.name, c.pod, got, exactPods(c.kind, c.name))
		}
	}
}

func sizingDeployment() *appsv1.Deployment {
	always, three := corev1.ContainerRestartPolicyAlways, int32(3)
	return &appsv1.Deployment{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: appsv1.DeploymentSpec{Replicas: &three, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "migrate", Image: "m"}, {Name: "proxy", Image: "p", RestartPolicy: &always}},
			Containers:     []corev1.Container{{Name: "app", Image: "a", Resources: sized("1", "1Gi", "", "2Gi").Resources}},
		}}}}
}

func TestSizingOf(t *testing.T) {
	seventy := int32(70)
	meta := func(n string) metav1.ObjectMeta { return metav1.ObjectMeta{Namespace: "default", Name: n} }
	hpa := func(name, target string, m ...autoscalingv2.MetricSpec) *autoscalingv2.HorizontalPodAutoscaler {
		return &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: meta(name), Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: target}, Metrics: m}}
	}
	cpu := autoscalingv2.MetricSpec{Type: "Resource", Resource: &autoscalingv2.ResourceMetricSource{Name: "cpu", Target: autoscalingv2.MetricTarget{AverageUtilization: &seventy}}}
	vpaRes := Resource{Group: "autoscaling.k8s.io", Version: "v1", Name: "verticalpodautoscalers", Kind: "VerticalPodAutoscaler", Namespaced: true}
	vpa := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "autoscaling.k8s.io/v1", "kind": "VerticalPodAutoscaler",
		"metadata": map[string]any{"name": "v", "namespace": "default"},
		"spec":     map[string]any{"targetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web"}}}}

	c := relClient(sizingDeployment(), hpa("h", "web", cpu), hpa("plain", "web"), hpa("foreign", "web2", cpu),
		&appsv1.DaemonSet{ObjectMeta: meta("web-db")}, &appsv1.DaemonSet{ObjectMeta: meta("web-api")}, &appsv1.DaemonSet{ObjectMeta: meta("other")},
		&batchv1.CronJob{ObjectMeta: meta("web")})
	cat := &Catalog{All: []Resource{vpaRes}}
	dyn := c.Dyn
	c.Dyn = dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, map[schema.GroupVersionResource]string{vpaRes.GVR(): "VerticalPodAutoscalerList"}, vpa, sizingDeployment())
	got, err := c.SizingOf(context.Background(), cat, deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Containers) != 2 || !got.Containers[0].Sidecar || got.Containers[0].Name != "proxy" || got.OneShot != 1 || got.Replicas != 3 {
		t.Errorf("%+v", got)
	}
	not := regexp.MustCompile(got.NotPods)
	for pod, want := range map[string]bool{"web-db-x7k2p": true, "web-29824567-x7k2p": true, "web-7d9f8c6b5-x7k2p": false} {
		if not.MatchString(pod) != want {
			t.Errorf("%s excluded: %v (%s)", pod, !want, got.NotPods)
		}
	}
	w := strings.Join(got.Warnings, "\n")
	for _, want := range []string{"HorizontalPodAutoscaler h scales it at 70% of the CPU request", "plain changes the number of pods", "VerticalPodAutoscaler v already manages"} {
		if !strings.Contains(w, want) {
			t.Errorf("lacks %q:\n%s", want, w)
		}
	}
	if strings.Contains(w, "foreign") {
		t.Errorf("the autoscaler of another workload:\n%s", w)
	}

	// what may not be read is said, and the page still works
	c.Dyn = dyn
	c.Core.(*fake.Clientset).PrependReactor("list", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})
	got, err = c.SizingOf(context.Background(), nil, deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	w = strings.Join(got.Warnings, "\n")
	for _, want := range []string{"Could not check whether a HorizontalPodAutoscaler", "Could not read the daemon sets, jobs, cron jobs"} {
		if !strings.Contains(w, want) {
			t.Errorf("lacks %q:\n%s", want, w)
		}
	}
}

func TestApplySizes(t *testing.T) {
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(sizingDeployment())
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{Object: raw}
	was := obj.DeepCopy()
	u := ContainerUsage{Covered: 7 * 24 * time.Hour, HasCPU: true, CPUP95: 0.2, HasMemory: true, MemMax: 200 * mib, OOMKnown: true}
	as := []ContainerAdvice{
		SuggestSizes(sized("1", "1Gi", "", "2Gi"), u),
		SuggestSizes(SizingContainer{Name: "proxy", Sidecar: true}, u),
	}
	if err := ApplySizes(obj, as); err != nil {
		t.Fatal(err)
	}
	res := func(field string, i int) map[string]any {
		cs, _, _ := unstructured.NestedSlice(obj.Object, "spec", "template", "spec", field)
		return cs[i].(map[string]any)["resources"].(map[string]any)
	}
	if got := res("containers", 0); !reflect.DeepEqual(got, map[string]any{
		"requests": map[string]any{"cpu": "250m", "memory": "240Mi"}, "limits": map[string]any{"memory": "320Mi"}}) {
		t.Errorf("app: %v", got)
	}
	if got := res("initContainers", 1); !reflect.DeepEqual(got, map[string]any{"requests": map[string]any{"cpu": "250m", "memory": "240Mi"}}) {
		t.Errorf("proxy: %v", got)
	}
	// nothing but the resources differs
	strip := func(o *unstructured.Unstructured) *unstructured.Unstructured {
		o = o.DeepCopy()
		for _, f := range []string{"containers", "initContainers"} {
			cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", f)
			for _, ct := range cs {
				delete(ct.(map[string]any), "resources")
			}
			_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "template", "spec", f)
		}
		return o
	}
	if !reflect.DeepEqual(strip(was).Object, strip(obj).Object) {
		t.Error("more than the resources changed")
	}
	// done again, the values are no longer those of the suggestions
	before := obj.DeepCopy()
	if err := ApplySizes(obj, as); err == nil || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Errorf("err = %v", err)
	}
	as[0].Container.Name = "gone"
	if err := ApplySizes(obj, as); err == nil || !strings.Contains(err.Error(), "not there any more") {
		t.Errorf("err = %v", err)
	}
	if !reflect.DeepEqual(before.Object, obj.Object) {
		t.Error("an error left the object changed")
	}
}
