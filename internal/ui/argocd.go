package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Argo CD applications are read and synced through their custom resources,
// so neither the Argo CD API server nor a login to it is needed.

const argoGroup = "argoproj.io"

func isArgoApp(r kube.Resource) bool { return r.Group == argoGroup && r.Kind == "Application" }

// hasArgo: other Argo projects (Workflows, Rollouts) share the API group.
func hasArgo(m *Model) bool {
	_, ok := findKind(m.catalog, argoGroup, "Application")
	return ok
}

func argoSync(s string) string {
	switch s {
	case "Synced":
		return styleOK.Render(fmt.Sprintf("%-10s", s))
	case "OutOfSync":
		return styleWarn.Render(fmt.Sprintf("%-10s", s))
	}
	return styleDim.Render(fmt.Sprintf("%-10s", orDefault(s, "Unknown")))
}

func argoHealth(s string) string {
	t := fmt.Sprintf("%-12s", orDefault(s, "Unknown"))
	switch s {
	case "Healthy":
		return styleOK.Render(t)
	case "Degraded", "Missing":
		return styleErr.Render(t)
	case "Progressing", "Suspended":
		return styleWarn.Render(t)
	}
	return styleDim.Render(t)
}

func loadArgo(ctx context.Context, env dashEnv) ([]dashSection, error) {
	r, ok := findKind(env.catalog, argoGroup, "Application")
	if !ok {
		return nil, errors.New("no Argo CD applications in this cluster")
	}
	apps, err := env.c.List(ctx, r, env.ns)
	if err != nil {
		return nil, err
	}
	sort.Slice(apps, func(i, j int) bool { return nsName(apps[i]) < nsName(apps[j]) })
	syncs, healths := map[string]int{}, map[string]int{}
	attention := dashSection{title: "Need attention · sync, health, application, why"}
	running := dashSection{title: "Syncing now"}
	all := dashSection{title: fmt.Sprintf("Applications · %d · sync, health, application, project, destination, revision", len(apps))}
	for _, a := range apps {
		ns, name := a.GetNamespace(), a.GetName()
		sync, health := str(a.Object, "status", "sync", "status"), str(a.Object, "status", "health", "status")
		syncs[orDefault(sync, "Unknown")]++
		healths[orDefault(health, "Unknown")]++
		open := func(m *Model) tea.Cmd { return m.openArgoApp(r, kube.Row{Name: name, Namespace: ns}) }
		head := argoSync(sync) + " " + argoHealth(health) + " " + fmt.Sprintf("%-40s", trunc(nsName(a), 40))
		dest := orDefault(str(a.Object, "spec", "destination", "name"), strings.TrimPrefix(str(a.Object, "spec", "destination", "server"), "https://"))
		if d := str(a.Object, "spec", "destination", "namespace"); d != "" {
			dest += "/" + d
		}
		all.lines = append(all.lines, dashLine{act: open, text: head + fmt.Sprintf(" %-14s %-36s ", trunc(str(a.Object, "spec", "project"), 14), trunc(dest, 36)) +
			styleDim.Render(argoRevision(a.Object))})
		phase := str(a.Object, "status", "operationState", "phase")
		if phase == "Running" || mapAt(a.Object, "operation") != nil {
			running.lines = append(running.lines, dashLine{act: open, text: head + " " + trunc(str(a.Object, "status", "operationState", "message"), 90)})
		}
		if sync != "Synced" || health != "Healthy" {
			attention.lines = append(attention.lines, dashLine{act: open, text: head + " " + styleDim.Render(trunc(argoWhy(a.Object), 90))})
		}
	}
	tally := func(m map[string]int, names ...string) string {
		var out []string
		for _, n := range names {
			if m[n] > 0 {
				out = append(out, fmt.Sprintf("%d %s", m[n], n))
			}
		}
		return strings.Join(out, " · ")
	}
	secs := []dashSection{{title: "Summary", lines: []dashLine{
		{text: kv("Sync", tally(syncs, "Synced", "OutOfSync", "Unknown")), act: openListOf(r)},
		{text: kv("Health", tally(healths, "Healthy", "Progressing", "Degraded", "Suspended", "Missing", "Unknown"))},
	}}, attention}
	if len(running.lines) > 0 {
		secs = append(secs, running)
	}
	return append(secs, all, dashSection{title: "Actions", lines: []dashLine{{text: styleDim.Render(
		"On an application (lists, describe, right click): R sync · u refresh · U hard refresh · = differences")}}}), nil
}

func argoRevision(o map[string]any) string {
	rev := str(o, "status", "sync", "revision")
	if len(rev) == 40 {
		rev = rev[:8]
	}
	return rev
}

// argoWhy explains why an application is not synced or healthy.
func argoWhy(o map[string]any) string {
	for _, c := range mapsAt(o, "status", "conditions") {
		if strings.HasSuffix(str(c, "type"), "Error") {
			return str(c, "type") + ": " + str(c, "message")
		}
	}
	if p := str(o, "status", "operationState", "phase"); p == "Failed" || p == "Error" {
		return "last sync " + strings.ToLower(p) + ": " + str(o, "status", "operationState", "message")
	}
	if msg := str(o, "status", "health", "message"); msg != "" {
		return msg
	}
	var bad []string
	for _, r := range mapsAt(o, "status", "resources") {
		h := str(r, "health", "status")
		if str(r, "status") == "OutOfSync" || h != "" && h != "Healthy" {
			bad = append(bad, str(r, "kind")+"/"+str(r, "name"))
		}
	}
	return strings.Join(bad, ", ")
}

// openArgoApp shows one application: its state and its resources.
func (m *Model) openArgoApp(r kube.Resource, row kube.Row) tea.Cmd {
	load := func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		a, err := env.c.Get(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return nil, err
		}
		return argoAppSections(env.catalog, r, row, a.Object), nil
	}
	return m.openDash("argo-app:"+row.Key(), "Argo CD "+row.Name, load, func(*dashTab) []button {
		return []button{
			{label: "sync…", act: func(m *Model) tea.Cmd { return m.argoAction("argo-sync", r, row) }},
			{label: "diff", act: func(m *Model) tea.Cmd { return m.argoAction("argo-diff", r, row) }},
			{label: "actions ▾", act: func(m *Model) tea.Cmd { return m.openActionMenuFor(r, row, -1, -1) }},
		}
	}, nil)
}

// argoAction runs an action by its id, with the checks of the menu.
func (m *Model) argoAction(id string, r kube.Resource, row kube.Row) tea.Cmd {
	for _, a := range actionsFor(m, r, row) {
		if a.id == id {
			return m.runAction(a, r, row)
		}
	}
	return nil
}

func argoAppSections(cat *kube.Catalog, r kube.Resource, row kube.Row, o map[string]any) []dashSection {
	state := dashSection{title: "State", lines: []dashLine{
		{text: kv("Sync", argoSync(str(o, "status", "sync", "status"))+" "+argoRevision(o))},
		{text: kv("Health", argoHealth(str(o, "status", "health", "status"))+" "+str(o, "status", "health", "message"))},
	}}
	auto := "manual"
	if a := mapAt(o, "spec", "syncPolicy", "automated"); a != nil {
		auto = "automatic"
		if v, _ := a["prune"].(bool); v {
			auto += ", prune"
		}
		if v, _ := a["selfHeal"].(bool); v {
			auto += ", self-heal"
		}
	}
	state.lines = append(state.lines, dashLine{text: kv("Sync policy", auto)})
	sources := mapsAt(o, "spec", "sources")
	if s := mapAt(o, "spec", "source"); s != nil {
		sources = append(sources, s)
	}
	for _, s := range sources {
		state.lines = append(state.lines, dashLine{text: kv("Source", strings.Join(strings.Fields(strings.Join([]string{
			str(s, "repoURL"), str(s, "path"), str(s, "chart"), "@", orDefault(str(s, "targetRevision"), "HEAD")}, " ")), " "))})
	}
	if p := str(o, "status", "operationState", "phase"); p != "" {
		state.lines = append(state.lines, dashLine{text: kv("Last sync", okBad(p != "Failed" && p != "Error", p)+" "+trunc(str(o, "status", "operationState", "message"), 120))})
	}
	for _, c := range mapsAt(o, "status", "conditions") {
		state.lines = append(state.lines, dashLine{text: kv(str(c, "type"), styleWarn.Render(trunc(str(c, "message"), 140)))})
	}
	state.lines = append(state.lines, dashLine{text: kv("Object", "describe the Application"), act: openObject(r, row.Namespace, row.Name)})

	local := str(o, "spec", "destination", "server") == "https://kubernetes.default.svc" || str(o, "spec", "destination", "name") == "in-cluster"
	out, rest := dashSection{title: "Out of sync or not healthy"}, dashSection{title: "Other resources"}
	for _, res := range mapsAt(o, "status", "resources") {
		sync, health := str(res, "status"), str(res, "health", "status")
		l := dashLine{text: argoSync(sync) + " " + fmt.Sprintf("%-12s", "")}
		if health != "" {
			l.text = argoSync(sync) + " " + argoHealth(health)
		}
		name := str(res, "name")
		if ns := str(res, "namespace"); ns != "" {
			name = ns + "/" + name
		}
		l.text += fmt.Sprintf(" %-26s %s", trunc(str(res, "kind"), 26), name)
		if prune, _ := res["requiresPruning"].(bool); prune {
			l.text += styleWarn.Render("  not in the source: needs pruning")
		}
		if kr, ok := findKind(cat, str(res, "group"), str(res, "kind")); ok && local { // else it is in another cluster
			l.act = openObject(kr, str(res, "namespace"), str(res, "name"))
		}
		if sync == "OutOfSync" || health != "" && health != "Healthy" {
			out.lines = append(out.lines, l)
		} else {
			rest.lines = append(rest.lines, l)
		}
	}
	return []dashSection{state, out, rest}
}

// argoActions are the actions on an Application.
func argoActions(patch []kube.Access) []action {
	refresh := func(kind string) func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
		return func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			p := fmt.Sprintf(`{"metadata":{"annotations":{"argocd.argoproj.io/refresh":%q}}}`, kind)
			return m.patchObject(r, row, []byte(p), kind+" refresh requested")
		}
	}
	return []action{
		{id: "argo-app", keys: []string{"enter"}, label: "Open the application", run: (*Model).openArgoApp},
		{id: "argo-sync", keys: []string{"R"}, label: "Sync…", write: true, hint: true, need: patch, run: (*Model).askArgoSync},
		{id: "argo-refresh", keys: []string{"u"}, label: "Refresh", write: true, need: patch, run: refresh("normal")},
		{id: "argo-hard-refresh", keys: []string{"U"}, label: "Hard refresh (without the manifest cache)", write: true, need: patch, run: refresh("hard")},
		{id: "argo-diff", keys: []string{"="}, label: "Differences", hint: true, run: (*Model).argoDiff},
	}
}

func (m *Model) patchObject(r kube.Resource, row kube.Row, patch []byte, done string) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		if err := c.MergePatch(ctx, r, row.Namespace, row.Name, patch); err != nil {
			return statusMsg{err.Error(), true}
		}
		return statusMsg{objName(r, row) + ": " + done, false}
	}
}

func (m *Model) askArgoSync(r kube.Resource, row kube.Row) tea.Cmd {
	const plain, prune, dry = "Sync", "Sync and prune: also delete what is no longer in the source", "Dry run: only check"
	c := m.client
	m.overlay = newPicker("Sync "+objName(r, row), []string{plain, prune, dry}, plain, false, func(m *Model, v string) tea.Cmd {
		run := func(m *Model) tea.Cmd {
			return func() tea.Msg {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				a, err := c.Get(ctx, r, row.Namespace, row.Name)
				if err != nil {
					return statusMsg{err.Error(), true}
				}
				if mapAt(a.Object, "operation") != nil || str(a.Object, "status", "operationState", "phase") == "Running" {
					return statusMsg{row.Name + " is already syncing", true}
				}
				if err := c.MergePatch(ctx, r, row.Namespace, row.Name, argoSyncPatch(a.Object, v == prune, v == dry)); err != nil {
					return statusMsg{err.Error(), true}
				}
				return statusMsg{objName(r, row) + ": sync requested", false}
			}
		}
		if v != prune {
			return run(m)
		}
		m.overlay = newConfirm("Sync "+objName(r, row)+" and prune?\nThe resources that are no longer in its source are deleted.", "Sync and prune", run)
		return nil
	})
	return nil
}

// argoSyncPatch starts a sync as the Argo CD API server does: the controller
// runs what it finds in the operation field, with the options and retries of
// the application's policy.
func argoSyncPatch(app map[string]any, prune, dryRun bool) []byte {
	sync := map[string]any{"prune": prune, "dryRun": dryRun, "syncStrategy": map[string]any{"hook": map[string]any{}}}
	policy := mapAt(app, "spec", "syncPolicy")
	if o, ok := policy["syncOptions"]; ok {
		sync["syncOptions"] = o
	}
	op := map[string]any{"initiatedBy": map[string]any{"username": "kscope"}, "sync": sync}
	if o, ok := policy["retry"]; ok {
		op["retry"] = o
	}
	b, _ := json.Marshal(map[string]any{"operation": op})
	return b
}

// argoDiff shows the differences between the live objects and the source.
// Only Argo CD can render the source: the argocd CLI does it, when it is
// installed, with the credentials of the context.
func (m *Model) argoDiff(r kube.Resource, row kube.Row) tea.Cmd {
	c, kc := m.client, m.kc
	return m.openCustomText("diff "+row.Name, "ARGO CD", func(ctx context.Context) (string, error) {
		bin, err := exec.LookPath("argocd")
		if err != nil {
			a, err := c.Get(ctx, r, row.Namespace, row.Name)
			if err != nil {
				return "", err
			}
			out := "# Install the argocd CLI to see the differences line by line:\n# only Argo CD can render the source of an application.\n\n# Out of sync:\n"
			n := 0
			for _, res := range mapsAt(a.Object, "status", "resources") {
				if str(res, "status") == "OutOfSync" {
					out += fmt.Sprintf("%s %s/%s\n", str(res, "kind"), str(res, "namespace"), str(res, "name"))
					n++
				}
			}
			if n == 0 {
				out += "nothing\n"
			}
			return out, nil
		}
		return argocdDiff(ctx, c, kc, bin, row)
	})
}

// argocdDiff runs "argocd app diff --core". It reads Argo CD's settings from
// the namespace of the kubeconfig's context: it gets a copy with that set.
func argocdDiff(ctx context.Context, c *kube.Client, kc *kube.Kubeconfig, bin string, row kube.Row) (string, error) {
	svc, ok := c.FindService(ctx, func(_, name string, _ []int32, _ []string) (string, bool) {
		return "", strings.HasSuffix(name, "argocd-repo-server") || strings.HasSuffix(name, "argo-cd-repo-server")
	})
	if !ok {
		return "", errors.New("Argo CD's repo server was not found in this cluster")
	}
	dir, err := os.MkdirTemp("", "kscope-argocd-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir) // it holds credentials
	cfg := filepath.Join(dir, "config")
	if err := kc.ExportContext(c.Context, cfg); err != nil {
		return "", err
	}
	if err := kube.LoadKubeconfig(cfg).SetContextNamespace(c.Context, svc.Namespace); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, bin, "app", "diff", row.Name, "--core", "--app-namespace", row.Namespace)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+cfg)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil && out.Len() == 0:
		return "no differences\n", nil
	case err == nil, errors.As(err, &ee) && ee.ExitCode() == 1 && out.Len() > 0: // 1: there are differences
		return out.String(), nil
	case strings.TrimSpace(errOut.String()) != "":
		return "", errors.New(strings.TrimSpace(errOut.String()))
	}
	return "", err
}
