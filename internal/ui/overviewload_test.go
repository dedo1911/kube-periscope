package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

func TestOverviewRequestsAndLimits(t *testing.T) {
	m := testModel(t)
	list := func(cpu, mem string) corev1.ResourceList {
		return corev1.ResourceList{"cpu": resource.MustParse(cpu), "memory": resource.MustParse(mem)}
	}
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Allocatable: list("4", "8Gi")}}
	}
	pod := func(ns, name, node string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Status: corev1.PodStatus{Phase: phase},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "a", Resources: corev1.ResourceRequirements{Requests: list("1", "2Gi"), Limits: list("6", "4Gi")}}}}}
	}
	// Half of what each pod asks for is of a sidecar; an init container that ends does not count.
	always := corev1.ContainerRestartPolicyAlways
	split := func(p *corev1.Pod) *corev1.Pod {
		half := corev1.ResourceRequirements{Requests: list("500m", "1Gi"), Limits: list("3", "2Gi")}
		p.Spec.Containers[0].Resources = half
		p.Spec.InitContainers = []corev1.Container{{Name: "side", RestartPolicy: &always, Resources: half}, {Name: "init", Resources: half}}
		return p
	}
	fakeCluster(t, m, node("n1"), node("n2"), split(pod("mine", "a", "n1", corev1.PodRunning)), pod("other", "b", "n1", corev1.PodRunning), pod("other", "done", "n1", corev1.PodFailed))
	srv := httptest.NewServer(http.NotFoundHandler()) // no metrics-server
	defer srv.Close()
	m.client.Metrics = metricsclient.NewForConfigOrDie(&rest.Config{Host: srv.URL})
	text := func(ns string) string {
		secs, err := loadOverview(t.Context(), dashEnv{c: m.client, ns: ns})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, s := range secs {
			b.WriteString(s.title + "\n")
			for _, l := range s.lines {
				b.WriteString(strings.Join(strings.Fields(ansi.Strip(l.text)), " ") + "\n")
			}
		}
		return b.String()
	}
	for ns, wants := range map[string][]string{
		"":     {"limits 12.00 (150%)", "limits 8.0Gi (50%)"},
		"mine": {"CPU requested 1.00 (12%) limits 6.00 (75%)", "Memory requested 2.0Gi (12%) limits 4.0Gi (25%)"},
	} {
		s := text(ns)
		// The nodes count the pods of every namespace, and not the finished ones.
		wants = append(wants, "req 50% lim 300%", "req 50% lim 100%", "req 0% lim 0%", "all nodes", "req 25% lim 150%")
		for _, w := range wants {
			if !strings.Contains(s, w) {
				t.Errorf("namespace %q: no %q in\n%s", ns, w, s)
			}
		}
	}
}
