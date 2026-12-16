package kube

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
)

func TestPlural(t *testing.T) {
	for in, want := range map[string]string{
		"Pod": "Pods", "Ingress": "Ingresses", "NetworkPolicy": "NetworkPolicies",
		"Gateway": "Gateways", "Mailbox": "Mailboxes", "BanRule": "BanRules", "": "",
	} {
		if got := Plural(in); got != want {
			t.Errorf("Plural(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParsePorts(t *testing.T) {
	cases := []struct {
		in            string
		local, remote int
		bad           bool
	}{
		{"8080:80", 8080, 80, false},
		{"80", 80, 80, false},
		{":80", 0, 80, false},
		{" 9000 : 9090 ", 9000, 9090, false},
		{"abc", 0, 0, true},
		{"8080:0", 0, 0, true},
		{"70000:80", 0, 0, true},
	}
	for _, c := range cases {
		l, r, err := ParsePorts(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("ParsePorts(%q): expected an error", c.in)
			}
			continue
		}
		if err != nil || l != c.local || r != c.remote {
			t.Errorf("ParsePorts(%q) = %d, %d, %v; want %d, %d", c.in, l, r, err, c.local, c.remote)
		}
	}
}

func TestAPIPath(t *testing.T) {
	pods := Resource{Version: "v1", Name: "pods", Namespaced: true}
	deps := Resource{Group: "apps", Version: "v1", Name: "deployments", Namespaced: true}
	nodes := Resource{Version: "v1", Name: "nodes"}
	for _, c := range []struct {
		r    Resource
		ns   string
		want string
	}{
		{pods, "", "/api/v1/pods"},
		{pods, "kube-system", "/api/v1/namespaces/kube-system/pods"},
		{deps, "web", "/apis/apps/v1/namespaces/web/deployments"},
		{nodes, "ignored", "/api/v1/nodes"},
	} {
		if got := apiPath(c.r, c.ns); got != c.want {
			t.Errorf("apiPath(%s, %q) = %q, want %q", c.r.ID(), c.ns, got, c.want)
		}
	}
}

func TestParseTable(t *testing.T) {
	raw := []byte(`{"kind":"Table","apiVersion":"meta.k8s.io/v1","metadata":{"resourceVersion":"42"},
	"columnDefinitions":[{"name":"Name","type":"string"},{"name":"Ready","type":"string"},
	{"name":"Restarts","type":"integer"},{"name":"IP","type":"string","priority":1}],
	"rows":[{"cells":["web-1","1/1",3,"10.0.0.1"],"object":{"kind":"PartialObjectMetadata",
	"metadata":{"name":"web-1","namespace":"default","uid":"u1","creationTimestamp":"2026-01-02T03:04:05Z","labels":{"app":"web"}}}}]}`)
	tb, err := parseTable(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if tb.ResourceVersion != "42" || len(tb.Columns) != 4 || tb.Columns[3].Priority != 1 {
		t.Fatalf("unexpected table header: %+v", tb)
	}
	r := tb.Rows[0]
	if r.Key() != "default/web-1" || r.Cells[2] != "3" || r.Labels["app"] != "web" || r.Created.Year() != 2026 {
		t.Fatalf("unexpected row: %+v", r)
	}
	if _, err := parseTable([]byte(`{"kind":"PodList"}`), false); err == nil {
		t.Fatal("expected an error for a non-table response")
	}
}

func TestArrange(t *testing.T) {
	all := []Resource{
		{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true},
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true},
		{Version: "v1", Name: "nodes", Kind: "Node"},
		{Group: "apiextensions.k8s.io", Version: "v1", Name: "customresourcedefinitions", Kind: "CustomResourceDefinition"},
		{Group: "cert-manager.io", Version: "v1", Name: "issuers", Kind: "Issuer", Custom: true},
		{Group: "cert-manager.io", Version: "v1", Name: "certificates", Kind: "Certificate", Custom: true},
		{Group: "gateway.networking.k8s.io", Version: "v1", Name: "gateways", Kind: "Gateway", Custom: true},
		{Group: "certificates.k8s.io", Version: "v1", Name: "certificatesigningrequests", Kind: "CertificateSigningRequest"},
	}
	secs := arrange(all)
	names := []string{}
	for _, s := range secs {
		names = append(names, s.Name)
	}
	want := []string{"Cluster", "Workloads", SectionCustom, SectionOther}
	if len(names) != len(want) {
		t.Fatalf("sections = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("sections = %v, want %v", names, want)
		}
	}
	cr := secs[2]
	if len(cr.Resources) != 1 || cr.Resources[0].Name != "customresourcedefinitions" {
		t.Errorf("custom section should start with the CRD list: %+v", cr.Resources)
	}
	if len(cr.Groups) != 2 || cr.Groups[0].Name != "cert-manager.io" || cr.Groups[0].Resources[0].Kind != "Certificate" {
		t.Errorf("unexpected CRD groups: %+v", cr.Groups)
	}
	if secs[3].Resources[0].Name != "certificatesigningrequests" {
		t.Errorf("CSRs belong to Other: %+v", secs[3])
	}
}

func TestLookup(t *testing.T) {
	c := &Catalog{All: []Resource{
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", ShortNames: []string{"deploy"}},
	}}
	for _, q := range []string{"deploy", "Deployment", "deployments", "deployments.apps"} {
		if _, ok := c.Lookup(q); !ok {
			t.Errorf("Lookup(%q) failed", q)
		}
	}
}

func TestFormat(t *testing.T) {
	if FormatCPU(250) != "250m" || FormatCPU(3200) != "3.2" {
		t.Error("FormatCPU")
	}
	if FormatMem(512<<20) != "512Mi" || FormatMem(3<<30+400<<20) != "3.4Gi" || FormatMem(20<<30) != "20Gi" {
		t.Errorf("FormatMem: %s %s", FormatMem(512<<20), FormatMem(3<<30+400<<20))
	}
	if Percent(1, 0) != "" || Percent(50, 200) != "25%" {
		t.Error("Percent")
	}
}

var deployRes = Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true,
	Verbs: []string{"get", "list", "watch", "update", "patch", "delete"}}

func fakeClient(readOnly bool) *Client {
	dep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "default"},
		"spec": map[string]any{"replicas": int64(2), "template": map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
			"spec":     map[string]any{"containers": []any{map[string]any{"name": "app", "image": "web:1"}}},
		}},
	}}
	gvrs := map[schema.GroupVersionResource]string{deployRes.GVR(): "DeploymentList"}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), gvrs, dep)
	return &Client{Dyn: dyn, ReadOnly: readOnly}
}

func TestReadOnlyRefusesWrites(t *testing.T) {
	c := fakeClient(true)
	ctx := context.Background()
	checks := map[string]error{
		"delete":  c.Delete(ctx, deployRes, "default", "web"),
		"scale":   c.Scale(ctx, deployRes, "default", "web", 3),
		"restart": c.Restart(ctx, deployRes, "default", "web"),
		"apply":   second(c.SaveYAML(ctx, deployRes, "default", "metadata: {name: web}", false, false)),
		"cordon":  c.SetUnschedulable(ctx, "node1", true),
		"exec":    c.Exec(ctx, "default", "web", "", nil, nil, nil, nil),
	}
	for name, err := range checks {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s in read-only mode: err = %v, want ErrReadOnly", name, err)
		}
	}
	// the object is still there
	if _, err := c.Get(ctx, deployRes, "default", "web"); err != nil {
		t.Fatal(err)
	}
}

func TestWrites(t *testing.T) {
	c := fakeClient(false)
	ctx := context.Background()

	y, err := c.YAML(ctx, deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	edited := replaceOnce(y, "spec:\n", "spec:\n  paused: true\n")
	if _, err := c.SaveYAML(ctx, deployRes, "default", edited, false, false); err != nil {
		t.Fatalf("apply: %v", err)
	}
	obj, _ := c.Get(ctx, deployRes, "default", "web")
	if p, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused"); !p {
		t.Errorf("edit not applied: %v", obj.Object["spec"])
	}
	if _, err := c.SaveYAML(ctx, deployRes, "default", "not: [valid", false, false); err == nil {
		t.Error("invalid YAML should fail")
	}

	if err := c.Restart(ctx, deployRes, "default", "web"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	obj, _ = c.Get(ctx, deployRes, "default", "web")
	ann, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "template", "metadata", "annotations")
	if ann["kubectl.kubernetes.io/restartedAt"] == "" {
		t.Errorf("restart annotation missing: %v", ann)
	}

	if err := c.Delete(ctx, deployRes, "default", "web"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := c.Get(ctx, deployRes, "default", "web"); err == nil {
		t.Error("object still exists after delete")
	}
}

func second[T any](_ T, err error) error { return err }

func replaceOnce(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + s[i+len(old):]
		}
	}
	return s
}
