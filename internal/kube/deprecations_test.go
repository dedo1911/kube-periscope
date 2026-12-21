package kube

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	admissionv1beta1 "k8s.io/api/admission/v1beta1"
	apidiscoveryv2beta1 "k8s.io/api/apidiscovery/v2beta1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/kubernetes/scheme"
)

type lifecycle interface {
	APILifecycleDeprecated() (major, minor int)
	APILifecycleRemoved() (major, minor int)
}

// The table is compared with the lifecycle of the types of k8s.io/api, both
// ways: every row that has a type says the same, and every removed type that
// is not an alpha is in the table.
func TestDeprecationTableMatchesClientGo(t *testing.T) {
	// no type in k8s.io/api any more: only the guide knows them
	guideOnly := map[string]bool{
		"extensions/v1beta1 PodSecurityPolicy": true, "policy/v1beta1 PodSecurityPolicy": true,
		"autoscaling/v2beta1 HorizontalPodAutoscaler": true, "autoscaling/v2beta2 HorizontalPodAutoscaler": true,
		"apiextensions.k8s.io/v1beta1 CustomResourceDefinition": true, "apiregistration.k8s.io/v1beta1 APIService": true,
	}
	typed := map[schema.GroupVersionKind]lifecycle{}
	for gvk := range scheme.Scheme.AllKnownTypes() {
		if strings.HasSuffix(gvk.Kind, "List") {
			continue
		}
		obj, err := scheme.Scheme.New(gvk)
		if err != nil {
			continue
		}
		if l, ok := obj.(lifecycle); ok {
			if _, minor := l.APILifecycleRemoved(); minor > 0 && !strings.Contains(gvk.Version, "alpha") {
				typed[gvk] = l
			}
		}
	}
	// k8s.io/api has them, the scheme of client-go does not
	typed[schema.GroupVersionKind{Group: "admission.k8s.io", Version: "v1beta1", Kind: "AdmissionReview"}] = &admissionv1beta1.AdmissionReview{}
	typed[schema.GroupVersionKind{Group: "apidiscovery.k8s.io", Version: "v2beta1", Kind: "APIGroupDiscovery"}] = &apidiscoveryv2beta1.APIGroupDiscovery{}
	if len(typed) < 50 {
		t.Fatalf("only %d removed types found in the scheme", len(typed))
	}
	inTable := map[schema.GroupVersionKind]bool{}
	for _, d := range apiDeprecations {
		gvk := schema.GroupVersionKind{Group: d.Group, Version: d.Version, Kind: d.Kind}
		inTable[gvk] = true
		l, ok := typed[gvk]
		if !ok {
			if !guideOnly[d.APIVersion()+" "+d.Kind] {
				t.Errorf("%s %s is in the table, but k8s.io/api has no such removed type", d.APIVersion(), d.Kind)
			}
			continue
		}
		dm, dn := l.APILifecycleDeprecated()
		rm, rn := l.APILifecycleRemoved()
		if d.Deprecated != (MinorVersion{dm, dn}) || d.Removed != (MinorVersion{rm, rn}) {
			t.Errorf("%s %s: table says deprecated %v removed %v, k8s.io/api says %d.%d and %d.%d",
				d.APIVersion(), d.Kind, d.Deprecated, d.Removed, dm, dn, rm, rn)
		}
	}
	for gvk := range typed {
		if !inTable[gvk] {
			t.Errorf("%s %s is removed by k8s.io/api, but not in the table", gvk.GroupVersion(), gvk.Kind)
		}
	}
	// the guide: removed-in release of each API it lists
	guide := map[string]string{
		"flowcontrol.apiserver.k8s.io/v1beta3 FlowSchema": "1.32", "flowcontrol.apiserver.k8s.io/v1beta2 PriorityLevelConfiguration": "1.29",
		"storage.k8s.io/v1beta1 CSIStorageCapacity": "1.27", "autoscaling/v2beta2 HorizontalPodAutoscaler": "1.26",
		"batch/v1beta1 CronJob": "1.25", "policy/v1beta1 PodSecurityPolicy": "1.25", "extensions/v1beta1 Ingress": "1.22",
		"networking.k8s.io/v1beta1 Ingress": "1.22", "apiextensions.k8s.io/v1beta1 CustomResourceDefinition": "1.22",
		"extensions/v1beta1 NetworkPolicy": "1.16", "apps/v1beta2 StatefulSet": "1.16", "extensions/v1beta1 PodSecurityPolicy": "1.16",
	}
	for k, want := range guide {
		av, kind, _ := strings.Cut(k, " ")
		d, ok := LookupDeprecation(av, kind)
		if !ok || d.Removed.String() != want {
			t.Errorf("guide: %s removed in %s, table %+v", k, want, d)
		}
	}
}

func TestDeprecationTableShape(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range apiDeprecations {
		k := d.APIVersion() + " " + d.Kind
		if seen[k] {
			t.Errorf("%s twice", k)
		}
		seen[k] = true
		if d.Replacement != "" && !strings.Contains(d.Replacement, "/") && !strings.HasPrefix(d.Replacement, "v") {
			t.Errorf("%s: replacement %q", k, d.Replacement)
		}
		if d.Replacement == d.APIVersion() {
			t.Errorf("%s replaces itself", k)
		}
		if d.Removed.Compare(MinorVersion{1, 16}) < 0 || d.Removed.Compare(d.Deprecated) < 0 {
			t.Errorf("%s: deprecated %v, removed %v", k, d.Deprecated, d.Removed)
		}
	}
}

func TestMinorVersions(t *testing.T) {
	for _, x := range []struct {
		git, major, minor string
		want              string
	}{
		{"v1.31.4-gke.100", "1", "31+", "1.31"},
		{"v1.31.4+k3s1", "1", "31", "1.31"},
		{"v1.29.8-eks-a737599", "1", "29+", "1.29"},
		{"", "1", "31+", "1.31"},
		{"v0.0.0-master+$Format:%H$", "1", "28+", "1.28"},
		{"garbage", "", "", ""},
		{"", "1", "", ""},
		{"v0.0.0-master", "0", "0", ""},
	} {
		got, ok := ServerMinor(x.git, x.major, x.minor)
		if (x.want == "") == ok || (ok && got.String() != x.want) {
			t.Errorf("%+v: %v %v, want %q", x, got, ok, x.want)
		}
	}
	if v, ok := ParseMinorVersion("1.9"); !ok || v.Compare(MinorVersion{1, 10}) >= 0 || v.Next().String() != "1.10" {
		t.Errorf("1.9 %v %v", v, ok)
	}
}

func TestDeprecationBuckets(t *testing.T) {
	cur := MinorVersion{1, 31}
	for _, x := range []struct {
		removed string
		known   bool
		want    DeprecationBucket
	}{
		{"1.22", true, BucketRemoved}, {"1.31", true, BucketRemoved}, {"1.32", true, BucketNext},
		{"1.33", true, BucketLater}, {"", true, BucketDeprecatedOnly}, {"1.22", false, BucketLater},
	} {
		d := APIDeprecation{}
		d.Removed, _ = ParseMinorVersion(x.removed)
		if got := d.Bucket(cur, x.known); got != x.want {
			t.Errorf("removed %q known %v: %v, want %v", x.removed, x.known, got, x.want)
		}
	}
}

func TestManifestDocs(t *testing.T) {
	m := `---
# Source: chart/templates/secret.yaml
apiVersion: v1
kind: Secret
metadata:
  name: db
stringData:
  password: hunter2
---
# Source: chart/templates/ingress.yaml
apiVersion: extensions/v1beta1
kind: Ingress
metadata:
  name: web
  namespace: shop
spec:
  rules: []
---
# only a comment
---
apiVersion: [broken
kind: Ingress
---
apiVersion: apps/v1beta2
kind: Deployment
metadata: {name: api}
---
apiVersion: v1
kind: List
items:
- apiVersion: policy/v1beta1
  kind: PodDisruptionBudget
  metadata: {name: web}
---
apiVersion: example.com/v1
kind: Shelf
metadata: {name: odd}
items: {a: 1}
`
	docs, unread := ManifestDocs(m)
	if unread != 1 || len(docs) != 5 || docs[3] != (ManifestDoc{"policy/v1beta1", "PodDisruptionBudget", "web", ""}) || docs[4].Kind != "Shelf" || docs[1] != (ManifestDoc{"extensions/v1beta1", "Ingress", "web", "shop"}) || docs[2].APIVersion != "apps/v1beta2" {
		t.Fatalf("%+v", docs)
	}
	if strings.Contains(fmt.Sprintf("%+v", docs), "hunter2") {
		t.Error("contents kept")
	}
}

func TestParseDeprecatedRequests(t *testing.T) {
	raw := `# HELP apiserver_requested_deprecated_apis Gauge of deprecated APIs that have been requested.
# TYPE apiserver_requested_deprecated_apis gauge
apiserver_requested_deprecated_apis{group="extensions",removed_release="1.22",resource="ingresses",subresource="",version="v1beta1"} 1
apiserver_requested_deprecated_apis{group="policy",removed_release="1.25",resource="poddisruptionbudgets",subresource="status",version="v1beta1"} 1
apiserver_requested_deprecated_apis{group="gone.example",removed_release="",resource="things",subresource="",version="v1beta1"} 0
apiserver_requested_deprecated_apis{group="extensions",removed_release="1.22",resource="ingresses",subresource="",version="v1beta1"} 1
apiserver_request_total{code="200"} 5
`
	rs := ParseDeprecatedRequests([]byte(raw))
	if len(rs) != 2 || rs[0] != (DeprecatedRequest{"extensions", "v1beta1", "ingresses", "", "1.22"}) || rs[1].Subresource != "status" {
		t.Fatalf("%+v", rs)
	}
}

func pmeta(ns, name, last string, writers ...string) metav1.PartialObjectMetadata {
	pm := metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	if last != "" {
		pm.Annotations = map[string]string{lastAppliedAnnotation: last}
	}
	for i := 0; i+1 < len(writers); i += 2 {
		pm.ManagedFields = append(pm.ManagedFields, metav1.ManagedFieldsEntry{APIVersion: writers[i], Manager: writers[i+1]})
	}
	return pm
}

func TestObjectUses(t *testing.T) {
	ing := Resource{Group: "networking.k8s.io", Version: "v1", Name: "ingresses", Kind: "Ingress", Namespaced: true}
	fs := objectUses(ing, pmeta("shop", "web",
		`{"apiVersion":"extensions/v1beta1","kind":"Ingress","metadata":{"name":"web"},"spec":{"secret":"hunter2"}}`,
		"networking.k8s.io/v1", "kube-controller", "extensions/v1beta1", "kubectl-client-side-apply", "extensions/v1beta1", "helm", "extensions/v1beta1", "helm"))
	if len(fs) != 1 {
		t.Fatalf("%+v", fs)
	}
	f := fs[0]
	if !f.LastApplied || strings.Join(f.Managers, ",") != "helm,kubectl-client-side-apply" || f.API.Removed.String() != "1.22" || f.Namespace != "shop" || f.Name != "web" {
		t.Errorf("%+v", f)
	}
	// current versions and a broken annotation: nothing
	for _, pm := range []metav1.PartialObjectMetadata{
		pmeta("a", "b", `{"apiVersion":"networking.k8s.io/v1"}`, "networking.k8s.io/v1", "x"),
		pmeta("a", "b", `not json`),
		pmeta("a", "b", ``, "apps/v1beta1", "x"), // Ingress was never in apps
	} {
		if got := objectUses(ing, pm); len(got) != 0 {
			t.Errorf("%+v", got)
		}
	}
}

func helmManifest(docs ...string) string { return "---\n" + strings.Join(docs, "\n---\n") }

const oldIngress = "apiVersion: extensions/v1beta1\nkind: Ingress\nmetadata:\n  name: web\n"

func testCatalog() *Catalog {
	rs := []Resource{
		{Group: "networking.k8s.io", Version: "v1", Name: "ingresses", Kind: "Ingress", Namespaced: true, Verbs: []string{"list", "get"}},
		{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"list", "get"}},
		{Group: "apps", Version: "v1", Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: []string{"list", "get"}},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Name: "clusterroles", Kind: "ClusterRole", Verbs: []string{"list", "get"}},
		{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true, Verbs: []string{"list", "get"}},
	}
	return &Catalog{All: rs}
}

func fakeEnv() depEnv {
	return depEnv{
		version: func() (*version.Info, error) {
			return &version.Info{Major: "1", Minor: "31+", GitVersion: "v1.31.4-gke.100"}, nil
		},
		releases: func(ctx context.Context) ([]HelmReleaseRef, error) {
			return []HelmReleaseRef{
				{Namespace: "shop", Name: "prod", Version: 3, Status: "deployed", Secret: "s-prod"},
				{Namespace: "shop", Name: "old", Version: 1, Status: "uninstalled", Secret: "s-old"},
				{Namespace: "ops", Name: "roles", Version: 1, Status: "deployed", Secret: "s-roles"},
			}, nil
		},
		manifest: func(ctx context.Context, ref HelmReleaseRef) (string, error) {
			switch ref.Secret {
			case "s-prod":
				return helmManifest(oldIngress, oldIngress, "apiVersion: v1\nkind: Secret\nmetadata: {name: x}\nstringData: {k: hunter2}\n"), nil
			case "s-roles":
				return helmManifest("apiVersion: rbac.authorization.k8s.io/v1beta1\nkind: ClusterRole\nmetadata: {name: reader}\n"), nil
			}
			return "", errors.New("unexpected " + ref.Secret)
		},
		list: func(ctx context.Context, r Resource, cont string, limit int64) (*metav1.PartialObjectMetadataList, error) {
			switch r.Kind {
			case "Ingress":
				return &metav1.PartialObjectMetadataList{Items: []metav1.PartialObjectMetadata{
					pmeta("shop", "web", `{"apiVersion":"extensions/v1beta1"}`, "networking.k8s.io/v1", "x"),
					pmeta("shop", "fine", `{"apiVersion":"networking.k8s.io/v1"}`)}}, nil
			case "Deployment":
				return nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "deployments"}, "", errors.New("no"))
			}
			return &metav1.PartialObjectMetadataList{}, nil
		},
		metrics: func(ctx context.Context) ([]byte, error) {
			return []byte(`apiserver_requested_deprecated_apis{group="policy",removed_release="1.25",resource="poddisruptionbudgets",subresource="",version="v1beta1"} 1` + "\n"), nil
		},
	}
}

func TestCheckDeprecations(t *testing.T) {
	rep := checkDeprecations(context.Background(), fakeEnv(), testCatalog())
	if !rep.VersionKnown || rep.Version.String() != "1.31" || rep.GitVersion != "v1.31.4-gke.100" {
		t.Errorf("version %+v", rep)
	}
	var got []string
	for _, f := range rep.Findings {
		got = append(got, fmt.Sprintf("%s %s %s/%s %s rel=%s/%s %s", f.Source, f.Kind, f.Namespace, f.Name, f.API.APIVersion(), f.ReleaseNamespace, f.Release, f.Requested))
	}
	want := []string{
		"object Ingress shop/web extensions/v1beta1 rel=/ ",
		"helm Ingress shop/web extensions/v1beta1 rel=shop/prod ",                   // twice in the manifest: once
		"helm ClusterRole /reader rbac.authorization.k8s.io/v1beta1 rel=ops/roles ", // cluster-scoped: no namespace
		"metric PodDisruptionBudget / policy/v1beta1 rel=/ poddisruptionbudgets",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(rep.Sources) != 3 {
		t.Fatalf("%+v", rep.Sources)
	}
	if h := rep.Sources[0]; h.Problem != "" || !strings.HasPrefix(h.Checked, "2 releases") { // the uninstalled one is left out
		t.Errorf("helm %+v", h)
	}
	if o := rep.Sources[1]; !strings.Contains(o.Problem, "Deployments: not allowed (RBAC)") || !strings.Contains(o.Checked, "2 objects of 2 kinds") {
		t.Errorf("objects %+v", o) // ClusterRole and Ingress read, Deployment refused, ReplicaSet and Pod not looked at
	}
	if m := rep.Sources[2]; m.Problem != "" || !strings.Contains(m.Checked, "1 deprecated API") {
		t.Errorf("metric %+v", m)
	}
}

func TestCheckDeprecationsRefused(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("no"))
	env := fakeEnv()
	env.releases = func(context.Context) ([]HelmReleaseRef, error) { return nil, forbidden }
	env.list = func(context.Context, Resource, string, int64) (*metav1.PartialObjectMetadataList, error) {
		return nil, forbidden
	}
	env.metrics = func(context.Context) ([]byte, error) {
		return nil, apierrors.NewForbidden(schema.GroupResource{}, "", errors.New("no"))
	}
	env.version = func() (*version.Info, error) { return nil, errors.New("down") }
	rep := checkDeprecations(context.Background(), env, testCatalog())
	if len(rep.Findings) != 0 || rep.VersionKnown {
		t.Errorf("%+v", rep)
	}
	for _, s := range rep.Sources {
		if !strings.Contains(s.Problem, "not allowed (RBAC)") {
			t.Errorf("%s: %+v", s.Name, s)
		}
	}
}

func TestCheckDeprecationsOneRefusedRelease(t *testing.T) {
	env := fakeEnv()
	inner := env.manifest
	env.manifest = func(ctx context.Context, ref HelmReleaseRef) (string, error) {
		if ref.Name == "roles" {
			return "", errors.New("boom\nsecond line")
		}
		return inner(ctx, ref)
	}
	rep := checkDeprecations(context.Background(), env, testCatalog())
	if h := rep.Sources[0]; h.Problem != "1 release could not be read: boom" || !strings.HasPrefix(h.Checked, "1 release ") {
		t.Errorf("%+v", h)
	}
}

func TestCheckDeprecationsBounds(t *testing.T) {
	defer func(a int, b int, c int64) { depMaxPages, depMaxReleases, depMaxObjects = a, b, c }(depMaxPages, depMaxReleases, depMaxObjects)
	depMaxPages, depMaxReleases = 2, 1
	pages := 0
	env := fakeEnv()
	env.list = func(ctx context.Context, r Resource, cont string, limit int64) (*metav1.PartialObjectMetadataList, error) {
		if r.Kind != "Ingress" {
			return &metav1.PartialObjectMetadataList{}, nil
		}
		pages++
		l := &metav1.PartialObjectMetadataList{Items: []metav1.PartialObjectMetadata{pmeta("a", fmt.Sprint("i", pages), "")}}
		l.Continue = "more" // never ends
		return l, nil
	}
	rep := checkDeprecations(context.Background(), env, testCatalog())
	if pages != 2 || !strings.Contains(rep.Sources[1].Problem, "Ingresses: only the first 2 objects were read") {
		t.Errorf("pages %d, %+v", pages, rep.Sources[1])
	}
	if !strings.Contains(rep.Sources[0].Problem, "only the first 1 of 2 releases") {
		t.Errorf("%+v", rep.Sources[0])
	}
	// a cancelled context reads nothing and says so
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env = fakeEnv()
	env.list = func(ctx context.Context, r Resource, cont string, limit int64) (*metav1.PartialObjectMetadataList, error) {
		return nil, ctx.Err()
	}
	rep = checkDeprecations(ctx, env, testCatalog())
	if !strings.Contains(rep.Sources[1].Problem, "cancelled") {
		t.Errorf("%+v", rep.Sources[1])
	}
}
