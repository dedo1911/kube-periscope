package ui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func depReport(t *testing.T, git, major, minor string) *kube.DeprecationReport {
	t.Helper()
	ing, _ := kube.LookupDeprecation("extensions/v1beta1", "Ingress")
	vap, _ := kube.LookupDeprecation("admissionregistration.k8s.io/v1beta1", "ValidatingAdmissionPolicy")
	res := kube.Resource{Group: "networking.k8s.io", Version: "v1", Name: "ingresses", Kind: "Ingress", Namespaced: true}
	v, ok := kube.ServerMinor(git, major, minor)
	return &kube.DeprecationReport{
		GitVersion: git, Version: v, VersionKnown: ok,
		Findings: []kube.DeprecationFinding{
			{Source: kube.DepFromHelm, API: ing, Kind: "Ingress", Namespace: "shop", Name: "web", Release: "prod", ReleaseNamespace: "shop", Resource: res},
			{Source: kube.DepFromObject, API: ing, Kind: "Ingress", Namespace: "shop", Name: "old", LastApplied: true, Managers: []string{"helm"}, Resource: res},
			{Source: kube.DepFromObject, API: vap, Kind: "ValidatingAdmissionPolicy", Name: "p", Managers: []string{"kubectl"}},
			{Source: kube.DepFromMetric, API: ing, Kind: "Ingress", Requested: "ingresses"},
		},
		Sources: []kube.SourceStatus{
			{Name: "Helm releases", Checked: "3 releases"},
			{Name: "Objects", Checked: "10 objects of 4 kinds", Problem: "Deployments: not allowed (RBAC)"},
			{Name: "API server metric", Problem: "not allowed (RBAC)"},
		},
	}
}

func TestDeprecationPage(t *testing.T) {
	m := testModel(t)
	m.openView(deprecationsView)
	d, ok := m.activeTab().(*dashTab)
	if !ok || d.dashKey != deprecationsView || d.refresher.def != 0 {
		t.Fatalf("tab %T, auto-refresh %v", m.activeTab(), d)
	}
	d.apply(m, dashMsg{sections: deprecationSections(depReport(t, "v1.31.4-gke.100", "1", "31+"), nil)})
	scr := strings.Join(screen(m), "\n")
	for _, want := range []string{
		"API deprecations", "v1.31.4-gke.100", "release 1.31, next 1.32",
		"Already removed in 1.31 · 3", "release prod · Ingress web", "extensions/v1beta1 → networking.k8s.io/v1", "removed in 1.22",
		"last applied with it;", "was last written with it by helm", "was last written with it by kubectl",
		"✓ Helm releases: 3 releases", "⚠ Objects: 10 objects of 4 kinds, but Deployments: not allowed (RBAC)",
		"⚠ API server metric: not checked, not allowed (RBAC)", "requested since the",
	} {
		if !strings.Contains(scr, want) {
			t.Errorf("missing %q in:\n%s", want, scr)
		}
	}
	// an API the table does not know, as the metric reports v1 endpoints
	unknown := kube.DeprecationFinding{Source: kube.DepFromMetric, API: kube.APIDeprecation{Version: "v1", Kind: "endpoints"}, Kind: "endpoints", Requested: "endpoints"}
	if l := deprecationLine(unknown, nil).text; !strings.Contains(l, "v1 → replacement not known") || !strings.Contains(l, "deprecated, no removal date") {
		t.Errorf("an API the table does not know: %q", l)
	}
	// the cluster is 1.31, so 1.34 is later, not the next minor
	if strings.Contains(scr, "the next minor)") || !strings.Contains(scr, "Removed later · 1") {
		t.Errorf("buckets:\n%s", scr)
	}
	// enter on a Helm line opens the release, "o" the object
	d.moveCursor(1)
	if l := d.flat[d.cursor]; !strings.Contains(l.text, "release prod") || l.act == nil || len(l.keys) != 1 {
		t.Errorf("line %+v", l)
	}
}

func TestDeprecationPageVersions(t *testing.T) {
	// the next minor of 1.33 is 1.34
	secs := deprecationSections(depReport(t, "v1.33.0+k3s1", "1", "33"), nil)
	var titles []string
	for _, s := range secs {
		titles = append(titles, s.title)
	}
	if got := strings.Join(titles, "|"); !strings.Contains(got, "Removed in 1.34 (the next minor) · 1") || !strings.Contains(got, "Already removed in 1.33 · 3") {
		t.Errorf("%s", got)
	}
	// an unknown version is said, and nothing is called removed
	secs = deprecationSections(depReport(t, "v0.0.0-master", "", ""), nil)
	if !strings.Contains(secs[0].lines[0].text, "not known") {
		t.Errorf("%q", secs[0].lines[0].text)
	}
	for _, s := range secs {
		if strings.HasPrefix(s.title, "Already removed") {
			t.Errorf("removed without a version: %s", s.title)
		}
	}
	// nothing found, everything read
	secs = deprecationSections(&kube.DeprecationReport{VersionKnown: true, Sources: []kube.SourceStatus{{Name: "Helm releases", Checked: "2 releases"}}}, nil)
	if !strings.Contains(secs[0].lines[len(secs[0].lines)-1].text, "Nothing found in what was checked") {
		t.Errorf("%+v", secs[0].lines)
	}
	// nothing found, a source refused: not "all is well"
	secs = deprecationSections(&kube.DeprecationReport{VersionKnown: true, Sources: []kube.SourceStatus{{Name: "Helm releases", Problem: "not allowed (RBAC)"}}}, nil)
	if !strings.Contains(secs[0].lines[len(secs[0].lines)-1].text, "not everything could be checked") {
		t.Errorf("%+v", secs[0].lines)
	}
}

func TestDeprecationTabStopsOnClose(t *testing.T) {
	m := testModel(t)
	m.openDeprecations()
	d := m.activeTab().(*dashTab)
	if d.onClose == nil {
		t.Fatal("closing the tab does not stop the read")
	}
	st := &stopper{}
	n := 0
	st.set(func() { n++ })
	st.stop()
	st.set(func() { n += 10 }) // a read that starts after the close is stopped at once
	if n != 11 {
		t.Errorf("cancelled %d", n)
	}
}

func TestDeprecationPageIsRestored(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kscope", "state.json")
	m := testModel(t)
	m.opts.StatePath = path
	m.openDeprecations()
	m.client = &kube.Client{Context: "ctx1"}
	m.saveState()
	m2 := testModel(t)
	m2.opts.StatePath = path
	m2.state = loadState(path)
	if ok, _ := m2.restoreTabs("ctx1"); !ok || len(m2.tabs) != 1 {
		t.Fatalf("restored %d tabs", len(m2.tabs))
	}
	if d, ok := m2.tabs[0].(*dashTab); !ok || d.dashKey != deprecationsView || d.onClose == nil {
		t.Errorf("tab %T", m2.tabs[0])
	}
}
