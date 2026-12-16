package ui

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// helmRes is a pseudo-resource so that Helm releases can use the list view
// (sorting, filter, mouse, actions menu).
var helmRes = kube.Resource{Group: "helm.sh", Version: "v3", Name: "releases", Kind: "Release", Namespaced: true}

func isHelm(r kube.Resource) bool { return r.Group == helmRes.Group && r.Name == helmRes.Name }

type helmMsg struct {
	tab   int
	table *kube.Table
	err   error
}

// helmTab lists the Helm releases.
type helmTab struct {
	*listTab
	refresher
}

func (m *Model) openHelm() tea.Cmd {
	for i, t := range m.tabs {
		if _, ok := t.(*helmTab); ok {
			m.active = i
			m.focus = focusMain
			return nil
		}
	}
	l := newListTabNoWatch(m, helmRes)
	ht := &helmTab{listTab: l, refresher: refresher{kind: "helm", def: dashInterval}}
	l.extra = []button{}
	l.toolbar = func(m *Model) []button { return refreshButtons(m, ht) }
	m.applySavedSort("helm", l)
	m.addTab(ht)
	return ht.fetch(m)
}

func (t *helmTab) title() string { return "Helm releases" }

func (t *helmTab) boxTitle(m *Model) string {
	s := "Helm releases"
	if t.ns == "" {
		s += " · all namespaces"
	} else {
		s += " · " + t.ns
	}
	if t.table != nil {
		s += fmt.Sprintf(" · %d", len(t.rows))
	}
	return s
}

func (t *helmTab) close() {}

func (t *helmTab) retargetNS(m *Model, ns string) tea.Cmd {
	t.ns = ns
	t.table = nil
	return refetch(m, t)
}

func (t *helmTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "r", "ctrl+r":
			return true, t.fetch(m)
		case "i":
			return true, pickRefresh(m, t)
		}
	}
	return t.listTab.key(m, k)
}

func (t *helmTab) fetch(m *Model) tea.Cmd {
	if m.client == nil || !t.begin() {
		return nil
	}
	c, cat, ns, id := m.client, m.catalog, t.ns, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(60 * time.Second)
		defer cancel()
		tb, err := helmTable(ctx, c, cat, ns)
		return helmMsg{tab: id, table: tb, err: err}
	}
}

func (t *helmTab) applyHelm(m *Model, msg helmMsg) tea.Cmd {
	stale, cmd := end(m, t)
	if !stale {
		t.apply(kube.Update{Table: msg.table, Err: msg.err})
	}
	return cmd
}

// fluxManaged maps "storageNamespace/releaseName" to the Flux HelmRelease
// that owns the Helm release.
func fluxManaged(ctx context.Context, c *kube.Client, cat *kube.Catalog) map[string]string {
	out := map[string]string{}
	r, ok := findKind(cat, "helm.toolkit.fluxcd.io", "HelmRelease")
	if !ok {
		return out
	}
	items, err := c.List(ctx, r, "")
	if err != nil {
		return out
	}
	for _, it := range items {
		target := str(it.Object, "spec", "targetNamespace")
		name := str(it.Object, "spec", "releaseName")
		if name == "" {
			name = it.GetName()
			if target != "" {
				name = target + "-" + it.GetName()
			}
		}
		storage := str(it.Object, "spec", "storageNamespace")
		if storage == "" {
			storage = it.GetNamespace()
		}
		out[storage+"/"+name] = it.GetNamespace() + "/" + it.GetName()
		// newer helm-controllers record the release in status.history
		if hist, _, _ := unstructured.NestedSlice(it.Object, "status", "history"); len(hist) > 0 {
			if h, ok := hist[0].(map[string]any); ok {
				if n, _ := h["name"].(string); n != "" {
					ns, _ := h["namespace"].(string)
					if ns == "" {
						ns = storage
					}
					out[ns+"/"+n] = it.GetNamespace() + "/" + it.GetName()
				}
			}
		}
	}
	return out
}

func helmTable(ctx context.Context, c *kube.Client, cat *kube.Catalog, ns string) (*kube.Table, error) {
	refs, err := c.HelmReleases(ctx, ns)
	if err != nil {
		return nil, err
	}
	flux := fluxManaged(ctx, c, cat)
	rels := make([]*kube.HelmRelease, len(refs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, ref := range refs {
		wg.Add(1)
		go func(i int, ref kube.HelmReleaseRef) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if r, err := c.HelmRelease(ctx, ref.Namespace, ref.Name, ref.Version); err == nil {
				rels[i] = r
			}
		}(i, ref)
	}
	wg.Wait()
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Revision", Type: "integer"}, {Name: "Status"},
		{Name: "Chart"}, {Name: "App Version"}, {Name: "Managed By"}, {Name: "Age"}}}
	for i, ref := range refs {
		chart, app := "?", "?"
		var updated time.Time
		status := ref.Status
		if r := rels[i]; r != nil {
			chart = r.Chart.Metadata.Name + "-" + r.Chart.Metadata.Version
			app = r.Chart.Metadata.AppVersion
			updated = r.Info.LastDeployed
			status = r.Info.Status
		}
		managed := "helm"
		if hr, ok := flux[ref.Namespace+"/"+ref.Name]; ok {
			managed = "flux " + hr
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: ref.Name, Namespace: ref.Namespace, Created: updated,
			Labels: map[string]string{"managed": managed, "revision": strconv.Itoa(ref.Version)},
			Cells:  []string{ref.Name, strconv.Itoa(ref.Version), status, chart, app, managed, ""}})
	}
	return tb, nil
}

// ---- actions ----------------------------------------------------------------------

func helmActions(m *Model, row kube.Row) []action {
	text := func(what string, render func(ctx context.Context, c *kube.Client, ns, name string) (string, error)) func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
		return func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			c := m.client
			return m.openCustomText(what+" "+row.Name, strings.ToUpper(what), func(ctx context.Context) (string, error) {
				return render(ctx, c, row.Namespace, row.Name)
			})
		}
	}
	return []action{
		{keys: []string{"enter", "d"}, label: "Summary", run: text("helm", helmSummary)},
		{keys: []string{"v"}, label: "Values", hint: true, run: text("values", helmValues)},
		{keys: []string{"y"}, label: "Manifest", hint: true, run: text("manifest", helmManifest)},
		{keys: []string{"h"}, label: "History", hint: true, run: text("history", helmHistoryText)},
		{keys: []string{"R"}, label: "Rollback…", write: true, hint: true, run: (*Model).helmRollback},
		{keys: []string{"ctrl+d", "delete"}, label: "Uninstall", write: true, run: (*Model).helmUninstall},
	}
}

func helmSummary(ctx context.Context, c *kube.Client, ns, name string) (string, error) {
	r, err := c.HelmRelease(ctx, ns, name, 0)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\nnamespace: %s\nrevision: %d\nstatus: %s\nchart: %s-%s\napp version: %s\n",
		r.Name, r.Namespace, r.Version, r.Info.Status, r.Chart.Metadata.Name, r.Chart.Metadata.Version, r.Chart.Metadata.AppVersion)
	fmt.Fprintf(&b, "first deployed: %s\nlast deployed: %s (%s ago)\ndescription: %s\n",
		r.Info.FirstDeployed.Local().Format(time.RFC1123), r.Info.LastDeployed.Local().Format(time.RFC1123), age(r.Info.LastDeployed), r.Info.Description)
	if r.Info.Notes != "" {
		b.WriteString("\n# NOTES\n" + r.Info.Notes)
	}
	return b.String(), nil
}

func helmValues(ctx context.Context, c *kube.Client, ns, name string) (string, error) {
	r, err := c.HelmRelease(ctx, ns, name, 0)
	if err != nil {
		return "", err
	}
	if len(r.Config) == 0 {
		return "# no user-supplied values (chart defaults)\n", nil
	}
	y, err := yaml.Marshal(r.Config)
	return "# user-supplied values, revision " + strconv.Itoa(r.Version) + "\n" + string(y), err
}

func helmManifest(ctx context.Context, c *kube.Client, ns, name string) (string, error) {
	r, err := c.HelmRelease(ctx, ns, name, 0)
	if err != nil {
		return "", err
	}
	return r.Manifest, nil
}

func helmHistoryText(ctx context.Context, c *kube.Client, ns, name string) (string, error) {
	h, err := c.HelmHistory(ctx, ns, name, true)
	if err != nil && len(h) == 0 {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-9s %-26s %-12s %-34s %-14s %s\n", "REVISION", "UPDATED", "STATUS", "CHART", "APP VERSION", "DESCRIPTION")
	for i := len(h) - 1; i >= 0; i-- {
		r := h[i]
		fmt.Fprintf(&b, "%-9d %-26s %-12s %-34s %-14s %s\n", r.Version, r.Info.LastDeployed.Local().Format("2006-01-02 15:04:05"),
			r.Info.Status, r.Chart.Metadata.Name+"-"+r.Chart.Metadata.Version, r.Chart.Metadata.AppVersion, r.Info.Description)
	}
	return b.String(), nil
}

// helmCLI runs the helm binary against the current context.
func (m *Model) helmCLI(args ...string) tea.Cmd {
	path, err := exec.LookPath("helm")
	if err != nil {
		return m.setStatus("rollback and uninstall need the helm CLI in PATH", true)
	}
	args = append(args, "--kube-context", m.client.Context)
	if m.opts.Kubeconfig != "" {
		args = append(args, "--kubeconfig", m.opts.Kubeconfig)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, path, args...).CombinedOutput()
		msg := strings.TrimSpace(string(out))
		if err != nil {
			if msg == "" {
				msg = err.Error()
			}
			return statusMsg{"helm: " + kube.FirstLine(msg), true}
		}
		return statusMsg{"helm: " + kube.FirstLine(msg), false}
	}
}

func fluxWarning(row kube.Row) string {
	if m := row.Labels["managed"]; strings.HasPrefix(m, "flux ") {
		return "\nWarning: managed by Flux (" + strings.TrimPrefix(m, "flux ") + "), which may undo this change."
	}
	return ""
}

func (m *Model) helmRollback(r kube.Resource, row kube.Row) tea.Cmd {
	cur, _ := strconv.Atoi(row.Labels["revision"])
	def := ""
	if cur > 1 {
		def = strconv.Itoa(cur - 1)
	}
	m.overlay = newPrompt(fmt.Sprintf("Roll back %s/%s (now revision %d) to revision:%s", row.Namespace, row.Name, cur, fluxWarning(row)), def,
		func(m *Model, v string) tea.Cmd {
			rev, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil || rev < 1 {
				return m.setStatus("invalid revision: "+v, true)
			}
			m.overlay = newConfirm(fmt.Sprintf("Roll back %s in %s to revision %d?%s", row.Name, row.Namespace, rev, fluxWarning(row)), "Rollback",
				func(m *Model) tea.Cmd { return m.helmCLI("rollback", row.Name, strconv.Itoa(rev), "-n", row.Namespace) })
			return nil
		})
	return nil
}

func (m *Model) helmUninstall(r kube.Resource, row kube.Row) tea.Cmd {
	m.overlay = newConfirm(fmt.Sprintf("Uninstall release %s from %s?\nEvery resource of the release is deleted.%s", row.Name, row.Namespace, fluxWarning(row)),
		"Uninstall", func(m *Model) tea.Cmd { return m.helmCLI("uninstall", row.Name, "-n", row.Namespace) })
	return nil
}
