package kube

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1 "k8s.io/api/apps/v1"
)

// Every value must come back exactly as it was: a secret saved with one
// changed key must not alter the others.
func TestSecretTextRoundTrip(t *testing.T) {
	values := map[string]string{
		"plain": "hunter2", "number": "5432", "bool": "yes", "null": "null", "tilde": "~", "empty": "", "date": "2024-01-01",
		"spaces": "  a  ", "trailing": "a \nb\t\n", "crlf": "a\r\nb\r\n", "noeol": "a\nb", "eols": "a\n\n\n", "onlyeol": "\n",
		"leading": "\n  indented\nnot", "tabs": "\tx\n\ty\n", "quotes": `a "b" 'c' \n`, "hash": "a # b", "colon": "a: b", "dash": "- a",
		"pem": "-----BEGIN KEY-----\nabc=\n-----END KEY-----\n", "json": `{"auths":{"x":{"auth":"YQ=="}}}`, "unicode": "pà ñ 😀", "control": "a\x01b", "nel": "a\u0085b\u2028c",
		"anchor": "&a", "alias": "*a", "tag": "!!int 3", "percent": "%x", "long": strings.Repeat("word ", 100), "hex": "0x1F", "octal": "0644",
	}
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "s"}, Data: map[string][]byte{"blob": {0xff, 0}}}
	for k, v := range values {
		s.Data[k] = []byte(v)
	}
	d := secretDoc(s)
	text, err := d.Text()
	if err != nil {
		t.Fatal(err)
	}
	back, err := parseSecret(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	for k, v := range values {
		if back[k] != v {
			t.Errorf("%s: %q became %q", k, v, back[k])
		}
	}
	if p, _, err := d.patch(text); p != nil || err != nil {
		t.Errorf("an unchanged text gives the patch %s (%v)", p, err)
	}
	if !strings.Contains(text, "left as they are: blob") || !strings.Contains(text, "pem: |\n  -----BEGIN KEY-----") {
		t.Errorf("text:\n%s", text)
	}
}

func TestSaveSecretDoc(t *testing.T) {
	ctx := context.Background()
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "s", ResourceVersion: "7"},
		Data: map[string][]byte{"user": []byte("admin"), "old": []byte("x"), "blob": {0xff}}}
	c, cs := typedClient(false, s)
	d, err := c.SecretDoc(ctx, "default", "s")
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := d.patch("user: admin\nport: 5432\n")
	if err != nil || !strings.Contains(string(p), `"resourceVersion":"7"`) || strings.Contains(string(p), "user") || strings.Contains(string(p), "blob") {
		t.Errorf("patch = %s, %v", p, err)
	}
	if _, err := c.SaveSecretDoc(ctx, d, "user: admin\nport: 5432\n", false); err != nil {
		t.Fatal(err)
	}
	got, _ := cs.CoreV1().Secrets("default").Get(ctx, "s", metav1.GetOptions{})
	if string(got.Data["port"]) != "5432" || string(got.Data["user"]) != "admin" || len(got.Data["blob"]) != 1 {
		t.Errorf("data = %q", got.Data)
	}
	if _, ok := got.Data["old"]; ok {
		t.Error("the key taken out is still there")
	}
	for text, want := range map[string]string{
		"a: 1\na: 2\n": "twice", "a: [1]\n": "must be text", "a:\n  b: c\n": "must be text", "- a\n": "key: value", "a: 'x\n": "invalid YAML", "blob: x\n": "binary",
	} {
		if err := d.CheckSecretText(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	ro, _ := typedClient(true, s)
	if _, err := ro.SaveSecretDoc(ctx, d, "a: b\n", false); err == nil {
		t.Error("saved in read-only mode")
	}
}

func TestPauseAndResize(t *testing.T) {
	ctx := context.Background()
	class, yes := "fast", true
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "data"},
		Spec: corev1.PersistentVolumeClaimSpec{StorageClassName: &class, Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("10Gi")}}},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
	sc := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"}}
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"}}
	c, cs := typedClient(false, pvc, sc, dep)
	size, err := c.ClaimSize(ctx, "default", "data")
	if err != nil || !size.Fixed {
		t.Errorf("a class without expansion: %+v %v", size, err)
	}
	sc.AllowVolumeExpansion = &yes
	cs.StorageV1().StorageClasses().Update(ctx, sc, metav1.UpdateOptions{})
	if size, err = c.ClaimSize(ctx, "default", "data"); err != nil || size.Fixed {
		t.Errorf("a class with expansion: %+v %v", size, err)
	}
	for _, bad := range []string{"5Gi", "10Gi", "big", "-1Gi", ""} {
		if _, err := size.Grow(bad); err == nil {
			t.Errorf("size %q accepted", bad)
		}
	}
	q, err := size.Grow("20Gi")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ResizeClaim(ctx, "default", "data", q); err != nil {
		t.Fatal(err)
	}
	got, _ := cs.CoreV1().PersistentVolumeClaims("default").Get(ctx, "data", metav1.GetOptions{})
	if s := got.Spec.Resources.Requests[corev1.ResourceStorage]; s.String() != "20Gi" {
		t.Errorf("size = %s", s.String())
	}
	if err := c.SetPaused(ctx, "default", "web", true); err != nil {
		t.Fatal(err)
	}
	if p, _ := c.Paused(ctx, "default", "web"); !p {
		t.Error("not paused")
	}
	c.ReadOnly = true
	if c.SetPaused(ctx, "default", "web", false) == nil || c.ResizeClaim(ctx, "default", "data", q) == nil {
		t.Error("allowed in read-only mode")
	}
}
