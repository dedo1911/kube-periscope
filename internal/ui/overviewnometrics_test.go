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

// Without metrics-server the use is not known: it is not zero.
func TestOverviewWithoutMetrics(t *testing.T) {
	m := testModel(t)
	fakeCluster(t, m, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{
		Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")}}})
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	m.client.Metrics = metricsclient.NewForConfigOrDie(&rest.Config{Host: srv.URL})
	secs, err := loadOverview(t.Context(), dashEnv{c: m.client, catalog: m.catalog})
	if err != nil {
		t.Fatal(err)
	}
	var text []string
	for _, s := range secs[:2] {
		for _, l := range s.lines {
			text = append(text, ansi.Strip(l.text))
		}
	}
	s := strings.Join(text, "\n")
	if strings.Count(s, "not known: metrics-server") != 2 || !strings.Contains(s, "cpu -             req") || strings.Contains(s, "NaN") {
		t.Errorf("overview:\n%s", s)
	}
}
