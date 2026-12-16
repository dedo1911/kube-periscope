package kube

import (
	"context"
	"encoding/json"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// ContainerImage is a container of a workload's pod template.
type ContainerImage struct {
	Name  string
	Image string
	path  string // JSON pointer to the container
}

// templateSpec is the path of the pod template's spec.
func (r Resource) templateSpec() []string {
	switch r.ID() {
	case "deployments.apps", "statefulsets.apps", "daemonsets.apps":
		return []string{"spec", "template", "spec"}
	case "cronjobs.batch":
		return []string{"spec", "jobTemplate", "spec", "template", "spec"}
	}
	return nil
}

// HasImages reports whether the images of r can be changed.
func (r Resource) HasImages() bool { return r.templateSpec() != nil }

// Images lists the containers of a workload's pod template, the init
// containers last.
func (c *Client) Images(ctx context.Context, r Resource, ns, name string) ([]ContainerImage, error) {
	obj, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	base := r.templateSpec()
	var out []ContainerImage
	for _, list := range []string{"containers", "initContainers"} {
		cs, _, _ := unstructured.NestedSlice(obj.Object, append(append([]string(nil), base...), list)...)
		for i, v := range cs {
			ct, _ := v.(map[string]any)
			n, _ := ct["name"].(string)
			img, _ := ct["image"].(string)
			ptr := ""
			for _, p := range base {
				ptr += "/" + p
			}
			out = append(out, ContainerImage{Name: n, Image: img, path: fmt.Sprintf("%s/%s/%d", ptr, list, i)})
		}
	}
	return out, nil
}

// SetImage changes the image of one container. It fails when the containers
// changed since Images was called.
func (c *Client) SetImage(ctx context.Context, r Resource, ns, name string, ct ContainerImage, image string) error {
	patch, err := json.Marshal([]map[string]any{
		{"op": "test", "path": ct.path + "/name", "value": ct.Name},
		{"op": "test", "path": ct.path + "/image", "value": ct.Image},
		{"op": "replace", "path": ct.path + "/image", "value": image},
	})
	if err != nil {
		return err
	}
	return c.Patch(ctx, r, ns, name, types.JSONPatchType, patch)
}
