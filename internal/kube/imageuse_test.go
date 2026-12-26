package kube

import (
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestImageNames(t *testing.T) {
	for in, want := range map[string]string{
		"nginx":                          "docker.io/library/nginx:latest",
		"bitnami/redis:7":                "docker.io/bitnami/redis:7",
		"localhost/x":                    "localhost/x:latest",
		"reg:5000/x":                     "reg:5000/x:latest",
		"ghcr.io/a/b:v1@sha256:00":       "ghcr.io/a/b@sha256:00",
		"docker-pullable://a/b@sha256:0": "docker.io/a/b@sha256:0",
	} {
		if got := FullImage(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if s := ShortImage("docker.io/library/nginx:1"); s != "nginx:1" {
		t.Error(s)
	}
}

func TestImageUses(t *testing.T) {
	image := func(size int64, names ...string) corev1.ContainerImage {
		return corev1.ContainerImage{Names: names, SizeBytes: size}
	}
	node := func(name string, images ...corev1.ContainerImage) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Status: corev1.NodeStatus{Images: images,
			NodeInfo: corev1.NodeSystemInfo{OperatingSystem: "linux", Architecture: "arm64"}}}
	}
	uses := func(name, node, image, id string) *corev1.Pod {
		return pod("x", name, node, nil, func(p *corev1.Pod) {
			p.Spec.Containers[0].Image = image
			p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", ImageID: id}}
		})
	}
	const lib = "docker.io/library/"
	var many []corev1.ContainerImage
	for i := range nodeImagesMax {
		many = append(many, image(1, "r.io/many@sha256:m"+strings.Repeat("1", i)))
	}
	objs := []runtime.Object{
		node("n1", image(100, lib+"web@sha256:a", lib+"web:latest"), image(50, lib+"old@sha256:o", lib+"old:1"), image(5, "<none>@<none>", "<none>:<none>"),
			image(30, lib+"job@sha256:j", lib+"job:1"), image(20, "local:1"), image(1, "registry.k8s.io/pause@sha256:p", "registry.k8s.io/pause:3.10")),
		node("n2", image(110, lib+"web@sha256:b", lib+"web:latest"), image(50, lib+"old@sha256:o", lib+"old:1")),
		node("n3", many...),
		uses("a", "n1", "web", lib+"web@sha256:a"), uses("b", "n2", "web", "sha256:config-id"),
		uses("c", "n3", "ghcr.io/x/hidden:2", "ghcr.io/x/hidden@sha256:h"), uses("d", "n1", "docker.io/library/local:1", ""),
		uses("pending", "", "ghcr.io/x/missing:1", ""),
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "nightly"}, Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "j", Image: "job:1"}}}}}}}},
	}
	c, cs := typedClient(false, objs...)
	cs.PrependReactor("list", "daemonsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, ErrReadOnly
	})
	rep, err := c.ImageUses(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*ImageUse{}
	for _, u := range rep.Images {
		by[u.Key] = u
	}
	check := func(key string, pods, nodes int, total int64, unused bool) {
		t.Helper()
		u := by[key]
		if u == nil {
			t.Errorf("no image %s", key)
			return
		}
		if len(u.Pods) != pods || len(u.Nodes) != nodes || u.Total() != total || u.Unused() != unused {
			t.Errorf("%s: %+v", key, u)
		}
	}
	// The same tag with another digest is another image.
	check("sha256:a", 1, 1, 100, false)
	check("sha256:b", 1, 1, 110, false)
	check("sha256:o", 0, 2, 100, true)
	check("sha256:j", 0, 1, 30, false)
	check("local:1", 1, 1, 20, false)
	check("sha256:p", 0, 1, 1, false) // every pod has it
	check("sha256:h", 1, 1, 0, false) // its node reports only the largest
	check("ghcr.io/x/missing:1", 1, 0, 0, false)
	if u := by["sha256:a"]; u.Name() != "web:latest" || !u.Latest() || u.Repo != 2 || u.Arch != "linux/arm64" {
		t.Errorf("web %+v", u)
	}
	for key, want := range map[string]string{"sha256:a": lib + "web:latest", "sha256:j": lib + "job:1", "sha256:o": ""} {
		if got := strings.Join(by[key].Used, " "); got != want {
			t.Errorf("%s is used as %q, want %q", key, got, want)
		}
	}
	if by["sha256:j"].Refs[0] != "CronJob x/nightly" {
		t.Errorf("refs %v", by["sha256:j"].Refs)
	}
	if !slices.Equal(rep.Partial, []string{"n3"}) || !slices.Equal(rep.Unread, []string{"daemon sets"}) {
		t.Errorf("partial %v, unread %v", rep.Partial, rep.Unread)
	}
}
