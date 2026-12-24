package ui

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestVolumeColumns(t *testing.T) {
	const gi = 1 << 30
	m := testModel(t)
	pvc := kube.Resource{Version: "v1", Name: "persistentvolumeclaims", Kind: "PersistentVolumeClaim", Namespaced: true}
	row := func(n string) kube.Row { return kube.Row{Namespace: "default", Name: n, Cells: []string{n, "Bound"}} }
	l := showList(m, pvc)
	l.apply(kube.Update{
		Table: &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Status"}}, Rows: []kube.Row{row("full"), row("half"), row("idle")}},
		Metrics: map[string]kube.Usage{
			"default/full": {Volume: &kube.VolumeUsage{Used: 19 * gi, Available: gi, Capacity: 20 * gi}},
			"default/half": {Volume: &kube.VolumeUsage{Used: 5 * gi, Available: 5 * gi, Capacity: 10 * gi, Inodes: 100, InodesUsed: 7}},
		}})
	s := strings.Join(screen(m), "\n")
	for _, want := range []string{"USED", "AVAILABLE", "USE%", "19Gi", "1.0Gi", "95%", "50%"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "INODES%") {
		t.Error("inodes shown without the wide mode")
	}
	l.toggleWide(m)
	if s := strings.Join(screen(m), "\n"); !strings.Contains(s, "INODES%") || !strings.Contains(s, "7%") {
		t.Errorf("wide:\n%s", s)
	}
	l.setSort("Use%")
	l.setSort("Use%") // descending: the fullest first, the unknown last
	var got []string
	for _, i := range l.rows {
		got = append(got, l.table.Rows[i].Name)
	}
	if strings.Join(got, " ") != "full half idle" {
		t.Errorf("sorted %v", got)
	}
	if _, colored := l.rowStyle(row("full")); !colored {
		t.Error("a full volume is not colored")
	}
	if _, colored := l.rowStyle(row("half")); colored {
		t.Error("a half empty volume is colored")
	}
}

func TestSpaceOfUnboundVolume(t *testing.T) {
	pv := &unstructured.Unstructured{Object: map[string]any{"kind": "PersistentVolume", "metadata": map[string]any{"name": "v"},
		"spec":   map[string]any{"claimRef": map[string]any{"namespace": "x", "name": "data"}},
		"status": map[string]any{"phase": "Released"}}}
	if s := spaceSection(t.Context(), nil, pv); len(s.lines) != 1 || !strings.Contains(s.lines[0].text, "not bound") {
		t.Errorf("%+v", s)
	}
}
