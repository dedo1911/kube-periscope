package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// LINSTOR (Piraeus) dashboard: nodes, storage pools and DRBD resources read
// from the LINSTOR controller REST API through the API server service proxy,
// plus the Piraeus operator objects when its CRDs are installed.

const piraeusGroup = "piraeus.io"

// discoverLinstor finds the LINSTOR controller API: plain HTTP on 3370
// (preferred) or HTTPS on 3371, which only works without client certificates.
func discoverLinstor(ctx context.Context, c *kube.Client) (kube.ServiceRef, bool) {
	var best kube.ServiceRef
	found := false
	c.FindService(ctx, func(ns, name string, ports []int32, _ []string) (string, bool) {
		n := strings.ToLower(name)
		if !strings.Contains(n, "linstor") || !strings.Contains(n, "controller") {
			return "", false
		}
		for _, p := range ports {
			switch {
			case p == 3370:
				best, found = kube.ServiceRef{Namespace: ns, Name: name, Port: "3370"}, true
				return "", true
			case p == 3371 && !found:
				best, found = kube.ServiceRef{Namespace: ns, Name: name, Port: "3371", Scheme: "https"}, true
			}
		}
		return "", false
	})
	return best, found
}

type lsNode struct {
	Name             string   `json:"name"`
	Type             string   `json:"type"`
	Flags            []string `json:"flags"`
	ConnectionStatus string   `json:"connection_status"`
}

type lsPool struct {
	Name          string `json:"storage_pool_name"`
	Node          string `json:"node_name"`
	Provider      string `json:"provider_kind"`
	FreeCapacity  int64  `json:"free_capacity"`  // KiB
	TotalCapacity int64  `json:"total_capacity"` // KiB
}

type lsResource struct {
	Name  string   `json:"name"`
	Node  string   `json:"node_name"`
	Flags []string `json:"flags"`
	State struct {
		InUse *bool `json:"in_use"`
	} `json:"state"`
	LayerObject struct {
		Drbd *struct {
			Connections map[string]struct {
				Connected bool   `json:"connected"`
				Message   string `json:"message"`
			} `json:"connections"`
		} `json:"drbd"`
	} `json:"layer_object"`
	Volumes []struct {
		Number int `json:"volume_number"`
		State  struct {
			DiskState string `json:"disk_state"`
		} `json:"state"`
		AllocatedKiB int64  `json:"allocated_size_kib"`
		Provider     string `json:"provider_kind"`
	} `json:"volumes"`
}

func (r lsResource) inUse() bool { return r.State.InUse != nil && *r.State.InUse }

func (r lsResource) diskless() bool {
	for _, f := range r.Flags {
		if f == "DISKLESS" || f == "DRBD_DISKLESS" || f == "TIE_BREAKER" {
			return true
		}
	}
	for _, v := range r.Volumes {
		if v.Provider == "DISKLESS" {
			return true
		}
	}
	return false
}

// diskStates lists the distinct disk states of the volumes.
func (r lsResource) diskStates() []string {
	var out []string
	seen := map[string]bool{}
	for _, v := range r.Volumes {
		s := v.State.DiskState
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// problems returns why a replica is not healthy (nil when it is).
func (r lsResource) problems() []string {
	var out []string
	for _, s := range r.diskStates() {
		if s != "UpToDate" && s != "Diskless" && s != "TieBreaker" {
			out = append(out, s)
		}
	}
	if r.LayerObject.Drbd != nil {
		peers := make([]string, 0, len(r.LayerObject.Drbd.Connections))
		for p := range r.LayerObject.Drbd.Connections {
			peers = append(peers, p)
		}
		sort.Strings(peers)
		for _, p := range peers {
			if c := r.LayerObject.Drbd.Connections[p]; !c.Connected {
				msg := c.Message
				if msg == "" {
					msg = "not connected"
				}
				out = append(out, p+": "+msg)
			}
		}
	}
	return out
}

func linstorGet[T any](ctx context.Context, env dashEnv, svc kube.ServiceRef, path string) (T, error) {
	var out T
	raw, err := env.c.ServiceGet(ctx, svc, path, nil)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("linstor %s: %w", path, err)
	}
	return out, nil
}

func kib(n int64) string {
	b := float64(n) * 1024
	for _, u := range []string{"B", "Ki", "Mi", "Gi", "Ti", "Pi"} {
		if b < 1024 || u == "Pi" {
			if u == "B" {
				return fmt.Sprintf("%.0f%s", b, u)
			}
			return fmt.Sprintf("%.1f%s", b, u)
		}
		b /= 1024
	}
	return ""
}

func loadLinstor(svc *kube.ServiceRef) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		var secs []dashSection
		if svc == nil { // opened before service detection finished
			if ls, ok := discoverLinstor(ctx, env.c); ok {
				svc = &ls
			}
		}
		if svc != nil {
			s, err := linstorSections(ctx, env, *svc)
			if err != nil {
				secs = append(secs, dashSection{title: "LINSTOR controller", lines: []dashLine{
					{text: styleErr.Render(trunc(err.Error(), 160))},
					{text: styleDim.Render(svc.String() + " · an API with client certificates (TLS) cannot be read through the API server proxy")},
				}})
			}
			secs = append(secs, s...)
		}
		secs = append(secs, snapshotSections(ctx, env)...)
		secs = append(secs, piraeusSections(ctx, env)...)
		if len(secs) == 0 {
			return nil, fmt.Errorf("no LINSTOR controller service or Piraeus CRDs found")
		}
		return secs, nil
	}
}

func linstorSections(ctx context.Context, env dashEnv, svc kube.ServiceRef) ([]dashSection, error) {
	nodes, err := linstorGet[[]lsNode](ctx, env, svc, "/v1/nodes")
	if err != nil {
		return nil, err
	}
	pools, err := linstorGet[[]lsPool](ctx, env, svc, "/v1/view/storage-pools")
	if err != nil {
		return nil, err
	}
	res, err := linstorGet[[]lsResource](ctx, env, svc, "/v1/view/resources")
	if err != nil {
		return nil, err
	}
	// LINSTOR resources made by the CSI driver are named after their PV:
	// show and open the claim instead.
	claims := map[string][2]string{}
	if pvs, err := env.c.Core.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{}); err == nil {
		for _, pv := range pvs.Items {
			if ref := pv.Spec.ClaimRef; ref != nil {
				claims[pv.Name] = [2]string{ref.Namespace, ref.Name}
			}
		}
	}
	pvR, hasPV := findKind(env.catalog, "", "PersistentVolume")
	pvcR, hasPVC := findKind(env.catalog, "", "PersistentVolumeClaim")
	label := func(name string) string {
		if c, ok := claims[name]; ok {
			return c[0] + "/" + c[1]
		}
		return name
	}
	openRes := func(name string) func(m *Model) tea.Cmd {
		if c, ok := claims[name]; ok && hasPVC {
			return openObject(pvcR, c[0], c[1])
		}
		if hasPV && strings.HasPrefix(name, "pvc-") {
			return openObject(pvR, "", name)
		}
		return nil
	}

	// Resources grouped by definition.
	byName := map[string][]lsResource{}
	perNode := map[string]int{}
	for _, r := range res {
		byName[r.Name] = append(byName[r.Name], r)
		perNode[r.Node]++
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return label(names[i]) < label(names[j]) })

	degraded := dashSection{title: "Degraded replicas"}
	resources := dashSection{title: "Resources · claim, up-to-date replicas, allocated, in use on, LINSTOR name"}
	badRes := 0
	for _, n := range names {
		if c, ok := claims[n]; env.ns != "" && (!ok || c[0] != env.ns) {
			continue
		}
		reps := byName[n]
		sort.Slice(reps, func(i, j int) bool { return reps[i].Node < reps[j].Node })
		diskful, upToDate, primary := 0, 0, "-"
		healthy := true
		var size int64
		for _, r := range reps {
			if r.inUse() {
				primary = r.Node
			}
			if !r.diskless() {
				diskful++
				if st := r.diskStates(); len(st) > 0 && st[0] == "UpToDate" && len(r.problems()) == 0 {
					upToDate++
				}
				for _, v := range r.Volumes {
					size = max(size, v.AllocatedKiB)
				}
			}
			if p := r.problems(); len(p) > 0 {
				healthy = false
				degraded.lines = append(degraded.lines, dashLine{
					text: fmt.Sprintf("%s %-45s %-16s %s", styleErr.Render("✗"), trunc(label(n), 45), trunc(r.Node, 16),
						styleErr.Render(trunc(strings.Join(p, " · "), 90))),
					act: openRes(n),
				})
			}
		}
		if !healthy {
			badRes++
		}
		resources.lines = append(resources.lines, dashLine{
			text: fmt.Sprintf("%s %-45s %s %9s  on %-12s %s", readyMark(map[bool]string{true: "True", false: "False"}[healthy]),
				trunc(label(n), 45), okBad(healthy, fmt.Sprintf("%d/%d UpToDate", upToDate, diskful)), kib(size), trunc(primary, 12),
				styleDim.Render(n)),
			act: openRes(n),
		})
	}

	online := 0
	nodeSec := dashSection{title: fmt.Sprintf("Nodes · %d", len(nodes))}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name < nodes[j].Name })
	for _, n := range nodes {
		ok := n.ConnectionStatus == "ONLINE"
		if ok {
			online++
		}
		extra := ""
		if len(n.Flags) > 0 {
			extra = styleWarn.Render(strings.Join(n.Flags, ","))
		}
		nodeSec.lines = append(nodeSec.lines, dashLine{text: fmt.Sprintf("%s %-30s %-10s %-12s %4d resources  %s",
			readyMark(map[bool]string{true: "True", false: "False"}[ok]), trunc(n.Name, 30), trunc(n.Type, 10),
			okBad(ok, n.ConnectionStatus), perNode[n.Name], extra),
			act: openObject(nodesResource, "", n.Name)})
	}

	poolSec := dashSection{title: "Storage pools"}
	sort.Slice(pools, func(i, j int) bool {
		if pools[i].Name != pools[j].Name {
			return pools[i].Name < pools[j].Name
		}
		return pools[i].Node < pools[j].Node
	})
	var free, total int64
	for _, p := range pools {
		if p.TotalCapacity <= 0 || strings.EqualFold(p.Provider, "DISKLESS") {
			continue
		}
		free += p.FreeCapacity
		total += p.TotalCapacity
		used := float64(p.TotalCapacity-p.FreeCapacity) / float64(p.TotalCapacity)
		poolSec.lines = append(poolSec.lines, dashLine{text: fmt.Sprintf("%-20s %-25s %-10s %s %9s free of %s",
			trunc(p.Name, 20), trunc(p.Node, 25), trunc(p.Provider, 10), usageBar(used), kib(p.FreeCapacity), kib(p.TotalCapacity))})
	}

	sum := dashSection{title: "LINSTOR", lines: []dashLine{{text: fmt.Sprintf("nodes %s   resources %s   storage %s",
		okBad(online == len(nodes), fmt.Sprintf("%d/%d online", online, len(nodes))),
		okBad(badRes == 0, fmt.Sprintf("%d/%d healthy", len(resources.lines)-badRes, len(resources.lines))),
		func() string {
			if total == 0 {
				return "-"
			}
			return usageBar(float64(total-free)/float64(total)) + " " + kib(free) + " free of " + kib(total)
		}())}, {text: styleDim.Render("controller " + svc.String())}}}
	return []dashSection{sum, degraded, nodeSec, poolSec, resources}, nil
}

func usageBar(frac float64) string {
	b := bar(frac, 12)
	switch {
	case frac >= volumeFull:
		return styleErr.Render(b)
	case frac >= volumeFilling:
		return styleWarn.Render(b)
	}
	return b
}

// piraeusSections shows the Piraeus operator objects and their conditions.
func piraeusSections(ctx context.Context, env dashEnv) []dashSection {
	var secs []dashSection
	for _, kind := range []string{"LinstorCluster", "LinstorSatellite", "LinstorNodeConnection"} {
		r, ok := findKind(env.catalog, piraeusGroup, kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, "")
		if err != nil || len(items) == 0 {
			continue
		}
		sec := dashSection{title: "Piraeus " + kube.Plural(kind)}
		for _, it := range items {
			status, reason, msg, found := kube.Condition(it.Object, "Available")
			if !found {
				status, reason, msg, _ = kube.Condition(it.Object, "Applied")
			}
			why := strings.TrimPrefix(reason+": "+msg, ": ")
			if status == "True" {
				why = ""
			}
			sec.lines = append(sec.lines, dashLine{
				text: fmt.Sprintf("%s %-40s %s", readyMark(status), trunc(nsName(it), 40), styleDim.Render(trunc(why, 90))),
				act:  openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
		secs = append(secs, sec)
	}
	return secs
}

// snapshotSections lists CSI volume snapshots: ready or failed, source
// claim, class, size and age.
func snapshotSections(ctx context.Context, env dashEnv) []dashSection {
	r, ok := findKind(env.catalog, "snapshot.storage.k8s.io", "VolumeSnapshot")
	if !ok {
		return nil
	}
	items, err := env.c.List(ctx, r, env.ns)
	if err != nil || len(items) == 0 {
		return nil
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].GetCreationTimestamp().Time.After(items[j].GetCreationTimestamp().Time)
	})
	sec := dashSection{title: fmt.Sprintf("Volume snapshots · %d · source claim, class, size, age", len(items))}
	for _, it := range items {
		ready, found, _ := unstructured.NestedBool(it.Object, "status", "readyToUse")
		mark := styleWarn.Render("…")
		switch {
		case ready:
			mark = styleOK.Render("✓")
		case found:
			mark = styleErr.Render("✗")
		}
		errMsg := str(it.Object, "status", "error", "message")
		if errMsg != "" {
			mark = styleErr.Render("✗")
		}
		sec.lines = append(sec.lines, dashLine{
			text: fmt.Sprintf("%s %-42s %-26s %-24s %6s %5s  %s", mark, trunc(nsName(it), 42),
				trunc(str(it.Object, "spec", "source", "persistentVolumeClaimName"), 26),
				trunc(str(it.Object, "spec", "volumeSnapshotClassName"), 24), str(it.Object, "status", "restoreSize"),
				age(it.GetCreationTimestamp().Time), styleErr.Render(trunc(errMsg, 80))),
			act: openObject(r, it.GetNamespace(), it.GetName()),
		})
	}
	return []dashSection{sec}
}
