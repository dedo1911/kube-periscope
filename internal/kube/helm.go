package kube

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/metadata"
)

// HelmRelease is one revision of a Helm release, decoded from the secret
// Helm 3 stores it in (sh.helm.release.v1.NAME.vN).
type HelmRelease struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Version   int    `json:"version"`
	Info      struct {
		Status        string    `json:"status"`
		Description   string    `json:"description"`
		FirstDeployed time.Time `json:"first_deployed"`
		LastDeployed  time.Time `json:"last_deployed"`
		Notes         string    `json:"notes"`
	} `json:"info"`
	Chart struct {
		Metadata struct {
			Name       string `json:"name"`
			Version    string `json:"version"`
			AppVersion string `json:"appVersion"`
		} `json:"metadata"`
	} `json:"chart"`
	Config   map[string]any `json:"config"` // user-supplied values
	Manifest string         `json:"manifest"`
}

// HelmReleaseRef identifies a release by its latest revision.
type HelmReleaseRef struct {
	Namespace string
	Name      string
	Version   int
	Status    string
	Secret    string
}

var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// DecodeHelmRelease decodes the "release" field of a Helm secret: base64,
// usually gzip, then JSON.
func DecodeHelmRelease(data []byte) (*HelmRelease, error) {
	raw, err := base64.StdEncoding.DecodeString(string(data))
	if err != nil {
		return nil, fmt.Errorf("helm release: %w", err)
	}
	if len(raw) > 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		raw, err = io.ReadAll(zr)
		if err != nil {
			return nil, err
		}
	}
	var r HelmRelease
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("helm release: %w", err)
	}
	return &r, nil
}

// helmSecrets lists the metadata of the Helm secrets matching selector,
// without downloading their (large) data.
func (c *Client) helmSecrets(ctx context.Context, ns, selector string) ([]metav1.PartialObjectMetadata, error) {
	mc, err := metadata.NewForConfig(c.Config)
	if err != nil {
		return nil, err
	}
	l, err := mc.Resource(secretsGVR).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, err
	}
	return l.Items, nil
}

// HelmReleases returns the latest revision of every release in ns ("" =
// all namespaces).
func (c *Client) HelmReleases(ctx context.Context, ns string) ([]HelmReleaseRef, error) {
	items, err := c.helmSecrets(ctx, ns, "owner=helm")
	if err != nil {
		return nil, err
	}
	latest := map[string]HelmReleaseRef{}
	for _, it := range items {
		l := it.Labels
		v, _ := strconv.Atoi(l["version"])
		key := it.Namespace + "/" + l["name"]
		if cur, ok := latest[key]; !ok || v > cur.Version {
			latest[key] = HelmReleaseRef{Namespace: it.Namespace, Name: l["name"], Version: v, Status: l["status"], Secret: it.Name}
		}
	}
	out := make([]HelmReleaseRef, 0, len(latest))
	for _, r := range latest {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Namespace+"/"+out[i].Name < out[j].Namespace+"/"+out[j].Name })
	return out, nil
}

// HelmRelease fetches and decodes one revision (0: the latest).
func (c *Client) HelmRelease(ctx context.Context, ns, name string, version int) (*HelmRelease, error) {
	if version == 0 {
		h, err := c.HelmHistory(ctx, ns, name, false)
		if err != nil {
			return nil, err
		}
		if len(h) == 0 {
			return nil, fmt.Errorf("release %s/%s not found", ns, name)
		}
		version = h[len(h)-1].Version
	}
	s, err := c.Core.CoreV1().Secrets(ns).Get(ctx, fmt.Sprintf("sh.helm.release.v1.%s.v%d", name, version), metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return DecodeHelmRelease(s.Data["release"])
}

// HelmHistory returns the revisions of a release, oldest first. With
// decode the revisions are fully decoded (for chart and description).
func (c *Client) HelmHistory(ctx context.Context, ns, name string, decode bool) ([]*HelmRelease, error) {
	items, err := c.helmSecrets(ctx, ns, "owner=helm,name="+name)
	if err != nil {
		return nil, err
	}
	out := make([]*HelmRelease, len(items))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, it := range items {
		v, _ := strconv.Atoi(it.Labels["version"])
		out[i] = &HelmRelease{Name: name, Namespace: ns, Version: v}
		out[i].Info.Status = it.Labels["status"]
		if !decode {
			continue
		}
		wg.Add(1)
		go func(i int, secret string) {
			defer wg.Done()
			s, err := c.Core.CoreV1().Secrets(ns).Get(ctx, secret, metav1.GetOptions{})
			if err == nil {
				var r *HelmRelease
				if r, err = DecodeHelmRelease(s.Data["release"]); err == nil {
					out[i] = r
				}
			}
			if err != nil {
				mu.Lock()
				firstErr = err
				mu.Unlock()
			}
		}(i, it.Name)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, firstErr
}
