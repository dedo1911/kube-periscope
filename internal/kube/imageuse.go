package kube

import (
	"cmp"
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The images on the nodes, and who uses them.

// nodeImagesMax is how many images a kubelet reports by default
// (nodeStatusMaxImages): the largest ones.
const nodeImagesMax = 50

// pauseImage is the image that keeps the network of a pod.
var pauseImage = regexp.MustCompile(`(^|[/-])pause(-[a-z0-9]+)?[:@]`)

// ImageUse is an image in the cluster.
type ImageUse struct {
	Key     string           // its digest or, when it has none, its name
	Names   []string         // as shown: "nginx:1.27"
	Digests []string         // "docker.io/library/nginx@sha256:…"
	Size    int64            // on a node (the largest, if they differ); 0: not reported
	Nodes   map[string]int64 // the nodes that have it, with its size there; 0: not reported
	Arch    string           // "linux/amd64", of a node that has it
	Pods    []ImagePod
	Used    []string // the full names, with a tag, that pods and workloads call it by
	Refs    []string // what may start it again: "CronJob x/backup"
	Repo    int      // images of the same repository, this included
}

// ImagePod is a container that uses an image.
type ImagePod struct{ Namespace, Pod, Container, Node string }

// usedAs records a name that something calls the image by.
func (u *ImageUse) usedAs(image string) {
	if s := normalImage(image); !strings.Contains(s, "@") && !slices.Contains(u.Used, s) {
		u.Used = append(u.Used, s)
	}
}

// Name is the first of the names.
func (u *ImageUse) Name() string {
	if len(u.Names) == 0 {
		return "<none>"
	}
	return u.Names[0]
}

// Total is the space it takes on all the nodes that report it.
func (u *ImageUse) Total() (n int64) {
	for _, s := range u.Nodes {
		n += s
	}
	return n
}

// Unused reports that no pod has it and nothing known may start it.
func (u *ImageUse) Unused() bool { return len(u.Pods) == 0 && len(u.Refs) == 0 }

// Latest reports a tag that moves: latest, or none.
func (u *ImageUse) Latest() bool {
	return slices.ContainsFunc(u.Names, func(n string) bool { return strings.HasSuffix(n, ":latest") })
}

// ImageReport is what is known of the images of a cluster.
type ImageReport struct {
	Images  []*ImageUse
	Partial []string // nodes that report as many images as the default limit: they may have more
	Unread  []string // kinds that could not be read: what only they use looks unused
}

// normalImage is the full name of an image: "nginx" → "docker.io/library/nginx:latest".
func normalImage(s string) string {
	s = strings.TrimPrefix(s, "docker-pullable://")
	first, _, slash := strings.Cut(s, "/")
	switch {
	case !slash:
		s = "docker.io/library/" + s
	case !strings.ContainsAny(first, ".:") && first != "localhost":
		s = "docker.io/" + s
	}
	if repo, digest, ok := strings.Cut(s, "@"); ok {
		return repoOf(repo) + "@" + digest // the tag beside a digest is ignored
	}
	if repoOf(s) == s {
		s += ":latest"
	}
	return s
}

// repoOf is an image without its tag and digest.
func repoOf(s string) string {
	s, _, _ = strings.Cut(s, "@")
	if i := strings.LastIndex(s, ":"); i > strings.LastIndex(s, "/") {
		return s[:i]
	}
	return s
}

// ShortImage drops the parts of a full name that everybody leaves out.
func ShortImage(s string) string {
	s = strings.TrimPrefix(s, "docker.io/")
	return strings.TrimPrefix(s, "library/")
}

type imageIndex struct {
	all      []*ImageUse
	byDigest map[string]*ImageUse // "sha256:…"
	byName   map[string]*ImageUse // of the images without a digest, and as a last resort
	onNode   map[string]*ImageUse // "node name"
}

// add finds or makes the image with these names (full ones).
func (x *imageIndex) add(names []string) *ImageUse {
	var tags, digests []string
	for _, n := range names {
		if strings.Contains(n, "@") {
			digests = append(digests, n)
		} else {
			tags = append(tags, n)
		}
	}
	var u *ImageUse
	for _, d := range digests {
		if u == nil {
			u = x.byDigest[d[strings.Index(d, "@")+1:]]
		}
	}
	if u == nil && len(digests) == 0 {
		for _, n := range tags {
			if v := x.byName[n]; u == nil && v != nil && len(v.Digests) == 0 {
				u = v // the same tag with a digest may be another image
			}
		}
	}
	if u == nil {
		u = &ImageUse{Nodes: map[string]int64{}}
		x.all = append(x.all, u)
	}
	for _, d := range digests {
		x.byDigest[d[strings.Index(d, "@")+1:]] = u
		if !slices.Contains(u.Digests, d) {
			u.Digests = append(u.Digests, d)
		}
	}
	for _, n := range tags {
		if x.byName[n] == nil {
			x.byName[n] = u
		}
		if s := ShortImage(n); !slices.Contains(u.Names, s) {
			u.Names = append(u.Names, s)
		}
	}
	return u
}

// find is the image a container runs, nil when no node reports it.
func (x *imageIndex) find(node, image, id string) *ImageUse {
	if i := strings.LastIndex(id, "sha256:"); i >= 0 {
		if u := x.byDigest[id[i:]]; u != nil {
			return u
		}
	}
	image = normalImage(image)
	if _, d, ok := strings.Cut(image, "@"); ok {
		return x.byDigest[d]
	}
	if u := x.onNode[node+" "+image]; u != nil {
		return u
	}
	if strings.Contains(id, "@sha256:") {
		return nil // another version of that tag
	}
	return x.byName[image]
}

// ImageUses reads the images the nodes report, and which pods and workloads
// use them.
func (c *Client) ImageUses(ctx context.Context) (*ImageReport, error) {
	nodes, err := c.Core.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	pods, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	rep := &ImageReport{}
	x := &imageIndex{byDigest: map[string]*ImageUse{}, byName: map[string]*ImageUse{}, onNode: map[string]*ImageUse{}}
	arch := map[string]string{}
	for _, n := range nodes.Items {
		if i := n.Status.NodeInfo; i.OperatingSystem != "" && i.Architecture != "" {
			arch[n.Name] = i.OperatingSystem + "/" + i.Architecture
		}
		if len(n.Status.Images) == nodeImagesMax {
			rep.Partial = append(rep.Partial, n.Name)
		}
		for _, img := range n.Status.Images {
			var names []string
			for _, s := range img.Names {
				if !strings.Contains(s, "<none>") {
					names = append(names, normalImage(s))
				}
			}
			if len(names) == 0 {
				continue
			}
			u := x.add(names)
			u.Size = max(u.Size, img.SizeBytes)
			u.Nodes[n.Name] = max(u.Nodes[n.Name], img.SizeBytes)
			for _, s := range names {
				x.onNode[n.Name+" "+s] = u
			}
		}
	}

	for i := range pods.Items {
		p := &pods.Items[i]
		ids := map[string]string{}
		for _, l := range [][]corev1.ContainerStatus{p.Status.InitContainerStatuses, p.Status.ContainerStatuses, p.Status.EphemeralContainerStatuses} {
			for _, s := range l {
				ids[s.Name] = s.ImageID
			}
		}
		use := func(container, image string) {
			if image == "" {
				return
			}
			id := ids[container]
			u := x.find(p.Spec.NodeName, image, id)
			if u == nil { // not among the images its node reports
				names := []string{normalImage(image)}
				if repo, d, ok := strings.Cut(id, "@"); ok {
					names = append(names, normalImage(repo+"@"+d))
				}
				u = x.add(names)
			}
			if _, ok := u.Nodes[p.Spec.NodeName]; !ok && id != "" {
				u.Nodes[p.Spec.NodeName] = 0
			}
			u.usedAs(image)
			u.Pods = append(u.Pods, ImagePod{Namespace: p.Namespace, Pod: p.Name, Container: container, Node: p.Spec.NodeName})
		}
		eachContainer(&p.Spec, use)
	}

	// The runtime starts this one for every pod, and no pod says so.
	for _, u := range x.all {
		if len(u.Pods) == 0 && slices.ContainsFunc(u.Names, pauseImage.MatchString) {
			u.Refs = append(u.Refs, "Sandbox of the pods of its nodes")
		}
	}

	// What has no pods now may start them later.
	ref := func(kind string, m metav1.ObjectMeta, s *corev1.PodSpec) {
		eachContainer(s, func(_, image string) {
			name := kind + " " + m.Namespace + "/" + m.Name
			u := x.find("", image, "")
			if u == nil {
				return
			}
			u.usedAs(image)
			if !slices.Contains(u.Refs, name) {
				u.Refs = append(u.Refs, name)
			}
		})
	}
	if l, err := c.Core.BatchV1().CronJobs("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			ref("CronJob", l.Items[i].ObjectMeta, &l.Items[i].Spec.JobTemplate.Spec.Template.Spec)
		}
	} else {
		rep.Unread = append(rep.Unread, "cron jobs")
	}
	if l, err := c.Core.AppsV1().Deployments("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			ref("Deployment", l.Items[i].ObjectMeta, &l.Items[i].Spec.Template.Spec)
		}
	} else {
		rep.Unread = append(rep.Unread, "deployments")
	}
	if l, err := c.Core.AppsV1().StatefulSets("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			ref("StatefulSet", l.Items[i].ObjectMeta, &l.Items[i].Spec.Template.Spec)
		}
	} else {
		rep.Unread = append(rep.Unread, "stateful sets")
	}
	if l, err := c.Core.AppsV1().DaemonSets("").List(ctx, metav1.ListOptions{}); err == nil {
		for i := range l.Items {
			ref("DaemonSet", l.Items[i].ObjectMeta, &l.Items[i].Spec.Template.Spec)
		}
	} else {
		rep.Unread = append(rep.Unread, "daemon sets")
	}

	repos := map[string]int{}
	for _, u := range x.all {
		slices.Sort(u.Names)
		slices.Sort(u.Digests)
		if len(u.Digests) > 0 {
			u.Key = u.Digests[0][strings.Index(u.Digests[0], "@")+1:]
		} else {
			u.Key = u.Name()
		}
		if len(u.Names) == 0 {
			u.Names = []string{ShortImage(u.Digests[0])} // its tag is gone, or it was pulled by digest
		}
		for _, n := range slices.Sorted(maps.Keys(u.Nodes)) {
			if u.Arch == "" {
				u.Arch = arch[n]
			}
		}
		repos[repoOf(u.Name())]++
	}
	for _, u := range x.all {
		u.Repo = repos[repoOf(u.Name())]
	}
	slices.SortFunc(x.all, func(a, b *ImageUse) int {
		return cmp.Or(cmp.Compare(b.Total(), a.Total()), cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.Key, b.Key))
	})
	rep.Images = x.all
	return rep, nil
}

func eachContainer(s *corev1.PodSpec, f func(name, image string)) {
	for _, c := range s.InitContainers {
		f(c.Name, c.Image)
	}
	for _, c := range s.Containers {
		f(c.Name, c.Image)
	}
	for _, c := range s.EphemeralContainers {
		f(c.Name, c.Image)
	}
}

// FullImage is the complete name of an image: registry, repository and tag.
func FullImage(s string) string { return normalImage(s) }
