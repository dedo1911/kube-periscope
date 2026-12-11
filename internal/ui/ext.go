package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// extension is a well-known add-on with its own dashboard.
type extension struct {
	key   string
	name  string
	desc  string
	group string // API group whose presence means "installed" ("" = special)
}

var extensions = []extension{
	{"ext-helm", "Helm", "releases, values, manifests, history, rollback and uninstall", ""},
	{"ext-flux", "Flux", "Kustomizations, HelmReleases and sources: readiness, reconcile, suspend", "kustomize.toolkit.fluxcd.io"},
	{"ext-certmanager", "cert-manager", "certificate expiry and issuer health", "cert-manager.io"},
	{"ext-cnpg", "CloudNativePG", "PostgreSQL clusters, instances and backups", "postgresql.cnpg.io"},
	{"ext-eso", "External Secrets", "sync status of ExternalSecrets and stores, force sync", "external-secrets.io"},
	{"ext-databases", "Databases", "Percona, MariaDB, Zalando, MySQL, MongoDB, Dragonfly, CNPG: health and backups", ""},
	{"ext-gateway", "Gateway API", "gateways, listeners, routes with problems, Envoy Gateway policies", "gateway.networking.k8s.io"},
	{"ext-cilium", "Cilium", "agents, endpoints, LoadBalancer IP pools and L2 announcements, policies", "cilium.io"},
	{"ext-promop", "Prometheus Operator", "targets per ServiceMonitor/PodMonitor, down targets, rule errors", "monitoring.coreos.com"},
	{"ext-arc", "Actions runners", "GitHub Actions runner scale sets, runners and their jobs", "actions.github.com"},
	{"ext-linstor", "LINSTOR", "Piraeus/LINSTOR nodes, storage pools, DRBD replicas, volume snapshots", ""},
	{"ext-keda", "KEDA", "ScaledObjects and ScaledJobs, pause and resume", "keda.sh"},
	{"ext-alerts", "Prometheus alerts", "firing alerts from Alertmanager", ""},
	{"ext-opencost", "OpenCost", "costs by namespace, workload or pod", ""},
}

type extDetectedMsg struct {
	client       *kube.Client
	alertmanager *kube.ServiceRef
	opencost     *kube.ServiceRef
	linstor      *kube.ServiceRef
}

// detectServices looks for Alertmanager and OpenCost services.
func (m *Model) detectServices() tea.Cmd {
	c := m.client
	if c == nil {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		msg := extDetectedMsg{client: c}
		if am, ok := discoverAlertmanager(ctx, c); ok {
			msg.alertmanager = &am
		}
		if oc, ok := discoverOpenCost(ctx, c); ok {
			msg.opencost = &oc
		}
		return msg
	}
}

// installed reports whether an extension is present in the cluster.
func (m *Model) installed(e extension) bool {
	switch e.key {
	case "ext-helm":
		return m.catalog != nil
	case "ext-alerts":
		return m.alertmanager != nil
	case "ext-opencost":
		return m.opencost != nil
	case "ext-databases":
		return installedDatabases(m.catalog)
	case "ext-linstor":
		if m.linstor != nil {
			return true
		}
		_, ok := findKind(m.catalog, piraeusGroup, "LinstorCluster")
		return ok
	}
	if m.catalog == nil {
		return false
	}
	for _, r := range m.catalog.All {
		if r.Group == e.group {
			return true
		}
	}
	return false
}

// extensionViews lists the installed extensions for the sidebar.
func (m *Model) extensionViews() []viewDef {
	var out []viewDef
	for _, e := range extensions {
		if m.installed(e) {
			out = append(out, viewDef{e.key, e.name})
		}
	}
	return append(out, viewDef{"extensions", "All extensions"})
}

func (m *Model) openExtension(key string) tea.Cmd {
	switch key {
	case "extensions":
		return m.openDash("extensions", "Extensions", m.loadExtensionsPage(), nil, nil)
	case "ext-helm":
		return m.openHelm()
	case "ext-flux":
		return m.openDash(key, "Flux", loadFlux, nil, nil)
	case "ext-certmanager":
		return m.openDash(key, "cert-manager", loadCertManager, nil, nil)
	case "ext-cnpg":
		return m.openDash(key, "CloudNativePG", loadCNPG, nil, nil)
	case "ext-eso":
		return m.openDash(key, "External Secrets", loadESO, nil, nil)
	case "ext-databases":
		return m.openDash(key, "Databases", loadDatabases, nil, nil)
	case "ext-gateway":
		return m.openDash(key, "Gateway API", loadGateway, nil, nil)
	case "ext-cilium":
		return m.openDash(key, "Cilium", loadCilium, nil, nil)
	case "ext-promop":
		return m.openDash(key, "Prometheus Operator", loadPromOperator, nil, nil)
	case "ext-arc":
		return m.openDash(key, "Actions runners", loadARC, nil, nil)
	case "ext-linstor":
		return m.openDash(key, "LINSTOR", loadLinstor(m.linstor), nil, nil)
	case "ext-keda":
		return m.openDash(key, "KEDA", loadKEDA, nil, nil)
	case "ext-alerts":
		if m.alertmanager == nil {
			return m.setStatus("no Alertmanager service found", true)
		}
		return m.openDash(key, "Alerts", loadAlerts(*m.alertmanager), nil, nil)
	case "ext-opencost":
		if m.opencost == nil {
			return m.setStatus("no OpenCost service found", true)
		}
		return m.openDash(key, "OpenCost", loadOpenCost(*m.opencost), openCostButtons,
			map[string]string{"window": "7d", "aggregate": "namespace"})
	}
	return nil
}

// loadExtensionsPage lists every known extension and whether it is
// installed (computed now, in the UI goroutine).
func (m *Model) loadExtensionsPage() dashLoader {
	var lines []dashLine
	for _, e := range extensions {
		e := e
		state := styleDim.Render("not installed")
		var act func(m *Model) tea.Cmd
		if m.installed(e) {
			state = styleOK.Render("installed    ")
			act = func(m *Model) tea.Cmd { return m.openExtension(e.key) }
		}
		lines = append(lines, dashLine{text: fmt.Sprintf("%-20s %s  %s", e.name, state, styleDim.Render(e.desc)), act: act})
	}
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		return []dashSection{{title: "Extensions", lines: lines}, {title: "Notes", lines: []dashLine{
			{text: styleDim.Render("Detected from the API groups (CRDs) and, for Alertmanager, OpenCost and LINSTOR, from their services.")},
			{text: styleDim.Render("Prometheus for charts: auto-detected, or set " + "KSCOPE_PROMETHEUS=namespace/service:port.")},
		}}}, nil
	}
}

// ---- shared helpers --------------------------------------------------------------

func resourcesOfGroup(cat *kube.Catalog, suffix string) []kube.Resource {
	var out []kube.Resource
	if cat == nil {
		return out
	}
	for _, r := range cat.All {
		if r.Group == suffix || strings.HasSuffix(r.Group, "."+suffix) {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

func findKind(cat *kube.Catalog, group, kind string) (kube.Resource, bool) {
	if cat == nil {
		return kube.Resource{}, false
	}
	for _, r := range cat.All {
		if r.Group == group && r.Kind == kind {
			return r, true
		}
	}
	return kube.Resource{}, false
}

func str(obj map[string]any, path ...string) string {
	s, _, _ := unstructured.NestedString(obj, path...)
	return s
}

func readyMark(status string) string {
	switch status {
	case "True":
		return styleOK.Render("✓")
	case "False":
		return styleErr.Render("✗")
	}
	return styleWarn.Render("?")
}

func nsName(u unstructured.Unstructured) string {
	if u.GetNamespace() == "" {
		return u.GetName()
	}
	return u.GetNamespace() + "/" + u.GetName()
}

// ---- Flux ------------------------------------------------------------------------

var fluxReconcilable = map[string]bool{
	"Kustomization": true, "HelmRelease": true, "GitRepository": true, "OCIRepository": true,
	"HelmRepository": true, "HelmChart": true, "Bucket": true, "ImageRepository": true,
	"ImagePolicy": true, "ImageUpdateAutomation": true, "Receiver": true,
}

func isFlux(r kube.Resource) bool {
	return strings.HasSuffix(r.Group, ".toolkit.fluxcd.io") && fluxReconcilable[r.Kind]
}

func loadFlux(ctx context.Context, env dashEnv) ([]dashSection, error) {
	summary := dashSection{title: "Objects"}
	notReady := dashSection{title: "Not ready"}
	suspended := dashSection{title: "Suspended"}
	for _, r := range resourcesOfGroup(env.catalog, "toolkit.fluxcd.io") {
		if !fluxReconcilable[r.Kind] {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		ok, bad, susp := 0, 0, 0
		for _, it := range items {
			status, reason, msg, found := kube.Condition(it.Object, "Ready")
			if !found && r.Kind == "HelmRepository" && str(it.Object, "spec", "type") == "oci" {
				status = "True" // OCI Helm repositories are static: no Ready condition
			}
			isSusp, _, _ := unstructured.NestedBool(it.Object, "spec", "suspend")
			line := dashLine{act: openObject(r, it.GetNamespace(), it.GetName())}
			if isSusp {
				susp++
				line.text = fmt.Sprintf("%-15s %s", r.Kind, nsName(it))
				suspended.lines = append(suspended.lines, line)
			}
			if status == "True" {
				ok++
				continue
			}
			bad++
			if !isSusp {
				why := strings.TrimPrefix(reason+": "+msg, ": ")
				if !found {
					why = "no Ready condition yet"
				}
				line.text = fmt.Sprintf("%s %-15s %-45s %s", readyMark(status), r.Kind, trunc(nsName(it), 45),
					styleDim.Render(trunc(why, 90)))
				notReady.lines = append(notReady.lines, line)
			}
		}
		if len(items) == 0 {
			continue
		}
		text := fmt.Sprintf("%-22s %3d  %s", kube.Plural(r.Kind), len(items), styleOK.Render(fmt.Sprintf("%d ready", ok)))
		if bad > 0 {
			text += "  " + styleErr.Render(fmt.Sprintf("%d not ready", bad))
		}
		if susp > 0 {
			text += "  " + styleWarn.Render(fmt.Sprintf("%d suspended", susp))
		}
		summary.lines = append(summary.lines, dashLine{text: text, act: openListOf(r)})
	}
	help := dashSection{title: "Actions", lines: []dashLine{{text: styleDim.Render(
		"On any Flux object (lists, describe, right click): R reconcile · S suspend · U resume")}}}
	return []dashSection{summary, notReady, suspended, help}, nil
}

func (m *Model) fluxPatch(r kube.Resource, row kube.Row, verb string) tea.Cmd {
	c := m.client
	now := time.Now().Format(time.RFC3339Nano)
	var patch string
	switch verb {
	case "reconcile":
		patch = fmt.Sprintf(`{"metadata":{"annotations":{"reconcile.fluxcd.io/requestedAt":%q}}}`, now)
	case "suspend":
		patch = `{"spec":{"suspend":true}}`
	case "resume":
		patch = fmt.Sprintf(`{"spec":{"suspend":false},"metadata":{"annotations":{"reconcile.fluxcd.io/requestedAt":%q}}}`, now)
	}
	do := func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			if err := c.MergePatch(ctx, r, row.Namespace, row.Name, []byte(patch)); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{fmt.Sprintf("%s: %s requested", objName(r, row), verb), false}
		}
	}
	if verb == "reconcile" {
		return do(m)
	}
	m.overlay = newConfirm(strings.ToUpper(verb[:1])+verb[1:]+" "+objName(r, row)+"?", strings.ToUpper(verb[:1])+verb[1:], do)
	return nil
}

// ---- cert-manager ----------------------------------------------------------------

func loadCertManager(ctx context.Context, env dashEnv) ([]dashSection, error) {
	certR, ok := findKind(env.catalog, "cert-manager.io", "Certificate")
	if !ok {
		return nil, fmt.Errorf("cert-manager CRDs not found")
	}
	certs, err := env.c.List(ctx, certR, env.ns)
	if err != nil {
		return nil, err
	}
	type cert struct {
		u        unstructured.Unstructured
		notAfter time.Time
		ready    string
		msg      string
	}
	var cs []cert
	for _, it := range certs {
		na, _ := time.Parse(time.RFC3339, str(it.Object, "status", "notAfter"))
		status, _, msg, _ := kube.Condition(it.Object, "Ready")
		cs = append(cs, cert{it, na, status, msg})
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].notAfter.IsZero() != cs[j].notAfter.IsZero() {
			return cs[i].notAfter.IsZero() // unknown expiry first: likely broken
		}
		return cs[i].notAfter.Before(cs[j].notAfter)
	})
	expiry := dashSection{title: fmt.Sprintf("Certificates by expiry · %d", len(cs))}
	notReady := dashSection{title: "Not ready"}
	for _, c := range cs {
		left := "unknown"
		st := styleWarn
		if !c.notAfter.IsZero() {
			d := time.Until(c.notAfter)
			left = fmt.Sprintf("%dd", int(d.Hours()/24))
			switch {
			case d < 0:
				left, st = "expired", styleErr
			case d < 7*24*time.Hour:
				st = styleErr
			case d < 21*24*time.Hour:
				st = styleWarn
			default:
				st = styleOK
			}
		}
		line := dashLine{
			text: fmt.Sprintf("%s %s %-50s %s", readyMark(c.ready), st.Render(fmt.Sprintf("%8s", left)), trunc(nsName(c.u), 50),
				styleDim.Render(trunc(strings.Join(dnsNames(c.u), ", "), 60))),
			act: openObject(certR, c.u.GetNamespace(), c.u.GetName()),
		}
		expiry.lines = append(expiry.lines, line)
		if c.ready != "True" {
			notReady.lines = append(notReady.lines, dashLine{text: fmt.Sprintf("%-50s %s", trunc(nsName(c.u), 50), styleDim.Render(trunc(c.msg, 90))), act: line.act})
		}
	}
	issuers := dashSection{title: "Issuers"}
	for _, kind := range []string{"ClusterIssuer", "Issuer"} {
		r, ok := findKind(env.catalog, "cert-manager.io", kind)
		if !ok {
			continue
		}
		ns := env.ns
		items, err := env.c.List(ctx, r, ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			status, _, msg, _ := kube.Condition(it.Object, "Ready")
			issuers.lines = append(issuers.lines, dashLine{
				text: fmt.Sprintf("%s %-14s %-40s %s", readyMark(status), kind, trunc(nsName(it), 40), styleDim.Render(trunc(msg, 70))),
				act:  openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	return []dashSection{notReady, expiry, issuers}, nil
}

func dnsNames(u unstructured.Unstructured) []string {
	s, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "dnsNames")
	return s
}

// ---- CloudNativePG ---------------------------------------------------------------

func loadCNPG(ctx context.Context, env dashEnv) ([]dashSection, error) {
	clR, ok := findKind(env.catalog, "postgresql.cnpg.io", "Cluster")
	if !ok {
		return nil, fmt.Errorf("CloudNativePG CRDs not found")
	}
	cls, err := env.c.List(ctx, clR, env.ns)
	if err != nil {
		return nil, err
	}
	sec := dashSection{title: fmt.Sprintf("Clusters · %d", len(cls))}
	for _, it := range cls {
		inst, _, _ := unstructured.NestedInt64(it.Object, "status", "instances")
		readyI, _, _ := unstructured.NestedInt64(it.Object, "status", "readyInstances")
		phase := str(it.Object, "status", "phase")
		primary := str(it.Object, "status", "currentPrimary")
		lastBackup := str(it.Object, "status", "lastSuccessfulBackup")
		lb := "no backup"
		if t, err := time.Parse(time.RFC3339, lastBackup); err == nil {
			lb = "backup " + age(t) + " ago"
		}
		healthy := phase == "Cluster in healthy state" && readyI == inst
		sec.lines = append(sec.lines, dashLine{
			text: fmt.Sprintf("%s %-40s %s  primary %-24s %s", okBad(healthy, fmt.Sprintf("%d/%d", readyI, inst)), trunc(nsName(it), 40),
				styleDim.Render(fmt.Sprintf("%-28s", trunc(phase, 28))), trunc(primary, 24), styleDim.Render(lb)),
			act: openObject(clR, it.GetNamespace(), it.GetName()),
		})
	}
	secs := []dashSection{sec}
	if bR, ok := findKind(env.catalog, "postgresql.cnpg.io", "Backup"); ok {
		if bs, err := env.c.List(ctx, bR, env.ns); err == nil {
			failed := dashSection{title: "Failed backups (last 7 days)"}
			for _, b := range bs {
				if str(b.Object, "status", "phase") == "failed" && time.Since(b.GetCreationTimestamp().Time) < 7*24*time.Hour {
					failed.lines = append(failed.lines, dashLine{
						text: fmt.Sprintf("%-50s %s %s", trunc(nsName(b), 50), styleDim.Render(age(b.GetCreationTimestamp().Time)),
							styleErr.Render(trunc(str(b.Object, "status", "error"), 70))),
						act: openObject(bR, b.GetNamespace(), b.GetName()),
					})
				}
			}
			secs = append(secs, failed)
		}
	}
	return secs, nil
}

// ---- External Secrets ------------------------------------------------------------

func isESO(r kube.Resource) bool {
	return r.Group == "external-secrets.io" && r.Kind == "ExternalSecret"
}

func loadESO(ctx context.Context, env dashEnv) ([]dashSection, error) {
	esR, ok := findKind(env.catalog, "external-secrets.io", "ExternalSecret")
	if !ok {
		return nil, fmt.Errorf("External Secrets CRDs not found")
	}
	items, err := env.c.List(ctx, esR, env.ns)
	if err != nil {
		return nil, err
	}
	bad := dashSection{title: "Not synced"}
	okN := 0
	for _, it := range items {
		status, reason, msg, _ := kube.Condition(it.Object, "Ready")
		if status == "True" {
			okN++
			continue
		}
		bad.lines = append(bad.lines, dashLine{
			text: fmt.Sprintf("%s %-50s %s", readyMark(status), trunc(nsName(it), 50), styleDim.Render(trunc(reason+": "+msg, 90))),
			act:  openObject(esR, it.GetNamespace(), it.GetName()),
		})
	}
	sum := dashSection{title: "ExternalSecrets", lines: []dashLine{{
		text: fmt.Sprintf("%d total  %s  %s", len(items), styleOK.Render(fmt.Sprintf("%d synced", okN)), okBad(len(bad.lines) == 0, fmt.Sprintf("%d not synced", len(bad.lines)))),
		act:  openListOf(esR),
	}, {text: styleDim.Render("R on an ExternalSecret forces a sync")}}}
	stores := dashSection{title: "Stores"}
	for _, kind := range []string{"ClusterSecretStore", "SecretStore"} {
		r, ok := findKind(env.catalog, "external-secrets.io", kind)
		if !ok {
			continue
		}
		its, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			continue
		}
		for _, it := range its {
			status, _, msg, _ := kube.Condition(it.Object, "Ready")
			stores.lines = append(stores.lines, dashLine{
				text: fmt.Sprintf("%s %-19s %-40s %s", readyMark(status), kind, trunc(nsName(it), 40), styleDim.Render(trunc(msg, 70))),
				act:  openObject(r, it.GetNamespace(), it.GetName()),
			})
		}
	}
	return []dashSection{sum, bad, stores}, nil
}

func (m *Model) esoSync(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	patch := fmt.Sprintf(`{"metadata":{"annotations":{"force-sync":%q}}}`, fmt.Sprint(time.Now().Unix()))
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		if err := c.MergePatch(ctx, r, row.Namespace, row.Name, []byte(patch)); err != nil {
			return statusMsg{err.Error(), true}
		}
		return statusMsg{objName(r, row) + ": sync requested", false}
	}
}

// ---- KEDA ------------------------------------------------------------------------

const kedaPaused = "autoscaling.keda.sh/paused"

func isKEDA(r kube.Resource) bool {
	return r.Group == "keda.sh" && (r.Kind == "ScaledObject" || r.Kind == "ScaledJob")
}

func loadKEDA(ctx context.Context, env dashEnv) ([]dashSection, error) {
	var secs []dashSection
	for _, kind := range []string{"ScaledObject", "ScaledJob"} {
		r, ok := findKind(env.catalog, "keda.sh", kind)
		if !ok {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil {
			return nil, err
		}
		sec := dashSection{title: fmt.Sprintf("%s · %d", kube.Plural(kind), len(items))}
		for _, it := range items {
			ready, _, msg, _ := kube.Condition(it.Object, "Ready")
			active, _, _, _ := kube.Condition(it.Object, "Active")
			minR, _, _ := unstructured.NestedInt64(it.Object, "spec", "minReplicaCount")
			maxR, _, _ := unstructured.NestedInt64(it.Object, "spec", "maxReplicaCount")
			target := str(it.Object, "spec", "scaleTargetRef", "name")
			var triggers []string
			ts, _, _ := unstructured.NestedSlice(it.Object, "spec", "triggers")
			for _, t := range ts {
				if tm, ok := t.(map[string]any); ok {
					if ty, ok := tm["type"].(string); ok {
						triggers = append(triggers, ty)
					}
				}
			}
			state := styleDim.Render("idle  ")
			if active == "True" {
				state = styleOK.Render("active")
			}
			if it.GetAnnotations()[kedaPaused] == "true" {
				state = styleWarn.Render("paused")
			}
			text := fmt.Sprintf("%s %s %-45s", readyMark(ready), state, trunc(nsName(it), 45))
			if kind == "ScaledObject" {
				text += fmt.Sprintf(" → %-25s %d–%d", trunc(target, 25), minR, maxR)
			}
			text += "  " + styleDim.Render(strings.Join(triggers, ","))
			if ready != "True" && msg != "" {
				text += "  " + styleErr.Render(trunc(msg, 60))
			}
			sec.lines = append(sec.lines, dashLine{text: text, act: openObject(r, it.GetNamespace(), it.GetName())})
		}
		secs = append(secs, sec)
	}
	if len(secs) == 0 {
		return nil, fmt.Errorf("KEDA CRDs not found")
	}
	return append(secs, dashSection{title: "Actions", lines: []dashLine{{text: styleDim.Render("On a ScaledObject/ScaledJob: S pause autoscaling · U resume")}}}), nil
}

func (m *Model) kedaPause(r kube.Resource, row kube.Row, pause bool) tea.Cmd {
	c := m.client
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:"true"}}}`, kedaPaused)
	verb := "Pause"
	if !pause {
		patch = fmt.Sprintf(`{"metadata":{"annotations":{%q:null}}}`, kedaPaused)
		verb = "Resume"
	}
	m.overlay = newConfirm(verb+" autoscaling of "+objName(r, row)+"?", verb, func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			if err := c.MergePatch(ctx, r, row.Namespace, row.Name, []byte(patch)); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{objName(r, row) + ": " + strings.ToLower(verb) + "d", false}
		}
	})
	return nil
}

// ---- Alertmanager ----------------------------------------------------------------

type amAlert struct {
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	Status      struct {
		State string `json:"state"`
	} `json:"status"`
}

func discoverAlertmanager(ctx context.Context, c *kube.Client) (kube.ServiceRef, bool) {
	var best kube.ServiceRef
	found := false
	c.FindService(ctx, func(ns, name string, ports []int32, _ []string) (string, bool) {
		if !strings.Contains(strings.ToLower(name), "alertmanager") {
			return "", false
		}
		for _, p := range ports {
			if p == 9093 && (!found || best.Name == "alertmanager-operated") {
				best, found = kube.ServiceRef{Namespace: ns, Name: name, Port: "9093"}, true
			}
		}
		return "", false
	})
	return best, found
}

func fetchAlerts(ctx context.Context, c *kube.Client, am kube.ServiceRef) ([]amAlert, error) {
	raw, err := c.ServiceGet(ctx, am, "/api/v2/alerts", nil)
	if err != nil {
		return nil, err
	}
	var out []amAlert
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("alertmanager: %w", err)
	}
	return out, nil
}

var severityOrder = map[string]int{"critical": 0, "error": 1, "warning": 2, "info": 3, "none": 4}

func loadAlerts(am kube.ServiceRef) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		alerts, err := fetchAlerts(ctx, env.c, am)
		if err != nil {
			return nil, err
		}
		bySev := map[string][]amAlert{}
		silenced := 0
		for _, a := range alerts {
			if a.Status.State != "active" {
				silenced++
				continue
			}
			if env.ns != "" && a.Labels["namespace"] != "" && a.Labels["namespace"] != env.ns {
				continue
			}
			sev := a.Labels["severity"]
			if sev == "" {
				sev = "none"
			}
			bySev[sev] = append(bySev[sev], a)
		}
		sevs := make([]string, 0, len(bySev))
		for s := range bySev {
			sevs = append(sevs, s)
		}
		sort.Slice(sevs, func(i, j int) bool {
			oi, ok1 := severityOrder[sevs[i]]
			oj, ok2 := severityOrder[sevs[j]]
			if !ok1 {
				oi = 5
			}
			if !ok2 {
				oj = 5
			}
			return oi < oj
		})
		var secs []dashSection
		for _, s := range sevs {
			list := bySev[s]
			sort.Slice(list, func(i, j int) bool { return list[i].StartsAt.After(list[j].StartsAt) })
			st := styleDim
			switch s {
			case "critical", "error":
				st = styleErr
			case "warning":
				st = styleWarn
			}
			sec := dashSection{title: fmt.Sprintf("%s · %d", s, len(list))}
			for _, a := range list {
				a := a
				summary := a.Annotations["summary"]
				if summary == "" {
					summary = a.Annotations["description"]
				}
				where := a.Labels["namespace"]
				for _, k := range []string{"job_name", "deployment", "statefulset", "daemonset", "persistentvolumeclaim", "pod", "node", "instance"} {
					if v := a.Labels[k]; v != "" {
						where += "/" + v
						break
					}
				}
				sec.lines = append(sec.lines, dashLine{
					text: fmt.Sprintf("%s %-6s %-40s %s", st.Render(fmt.Sprintf("%-28s", trunc(a.Labels["alertname"], 28))),
						styleDim.Render(age(a.StartsAt)), trunc(where, 40), styleDim.Render(trunc(summary, 80))),
					act: func(m *Model) tea.Cmd { return m.openAlert(a) },
				})
			}
			secs = append(secs, sec)
		}
		secs = append(secs, dashSection{title: "Alertmanager", lines: []dashLine{{text: styleDim.Render(
			fmt.Sprintf("%s · %d silenced or inhibited not shown", am.String(), silenced))}}})
		return secs, nil
	}
}

func (m *Model) openAlert(a amAlert) tea.Cmd {
	var b strings.Builder
	fmt.Fprintf(&b, "alert: %s\nstate: %s\nsince: %s (%s)\nlabels:\n", a.Labels["alertname"], a.Status.State,
		a.StartsAt.Local().Format(time.RFC1123), age(a.StartsAt))
	keys := func(mp map[string]string) []string {
		var ks []string
		for k := range mp {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return ks
	}
	for _, k := range keys(a.Labels) {
		fmt.Fprintf(&b, "  %s: %s\n", k, a.Labels[k])
	}
	b.WriteString("annotations:\n")
	for _, k := range keys(a.Annotations) {
		fmt.Fprintf(&b, "  %s: |\n", k)
		for _, l := range strings.Split(a.Annotations[k], "\n") {
			b.WriteString("    " + l + "\n")
		}
	}
	text := b.String()
	return m.openCustomText("alert "+a.Labels["alertname"], "ALERT", func(ctx context.Context) (string, error) { return text, nil })
}

// ---- OpenCost --------------------------------------------------------------------

func discoverOpenCost(ctx context.Context, c *kube.Client) (kube.ServiceRef, bool) {
	return c.FindService(ctx, func(ns, name string, ports []int32, _ []string) (string, bool) {
		if !strings.Contains(strings.ToLower(name), "opencost") || strings.Contains(name, "ui") {
			return "", false
		}
		for _, p := range ports {
			if p == 9003 {
				return "9003", true
			}
		}
		return "", false
	})
}

type ocAllocation struct {
	Name            string  `json:"name"`
	TotalCost       float64 `json:"totalCost"`
	CPUCost         float64 `json:"cpuCost"`
	RAMCost         float64 `json:"ramCost"`
	PVCost          float64 `json:"pvCost"`
	NetworkCost     float64 `json:"networkCost"`
	GPUCost         float64 `json:"gpuCost"`
	LBCost          float64 `json:"loadBalancerCost"`
	TotalEfficiency float64 `json:"totalEfficiency"`
}

// ParseOpenCost decodes an /allocation response (accumulated: one set).
func parseOpenCost(raw []byte) ([]ocAllocation, error) {
	var resp struct {
		Code    int                       `json:"code"`
		Message string                    `json:"message"`
		Data    []map[string]ocAllocation `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("opencost: %w", err)
	}
	if resp.Code != 0 && resp.Code != 200 {
		return nil, fmt.Errorf("opencost: %s", resp.Message)
	}
	var out []ocAllocation
	for _, set := range resp.Data {
		for name, a := range set {
			if a.Name == "" {
				a.Name = name
			}
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TotalCost > out[j].TotalCost })
	return out, nil
}

func loadOpenCost(svc kube.ServiceRef) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		window, agg := env.opts["window"], env.opts["aggregate"]
		params := map[string]string{"window": window, "aggregate": agg, "accumulate": "true"}
		if env.ns != "" {
			params["filter"] = fmt.Sprintf(`namespace:"%s"`, env.ns)
		}
		raw, err := env.c.ServiceGet(ctx, svc, "/allocation", params)
		if err != nil {
			return nil, err
		}
		allocs, err := parseOpenCost(raw)
		if err != nil {
			return nil, err
		}
		var total float64
		for _, a := range allocs {
			total += a.TotalCost
		}
		sec := dashSection{title: fmt.Sprintf("Cost by %s · last %s · total %.2f", agg, window, total)}
		sec.lines = append(sec.lines, dashLine{text: styleHeader.Render(fmt.Sprintf("%-40s %10s %9s %9s %9s %9s %6s", "NAME", "TOTAL", "CPU", "RAM", "PV", "NET", "EFF"))})
		for _, a := range allocs {
			sec.lines = append(sec.lines, dashLine{text: fmt.Sprintf("%-40s %10.2f %9.2f %9.2f %9.2f %9.2f %5.0f%%",
				trunc(a.Name, 40), a.TotalCost, a.CPUCost, a.RAMCost, a.PVCost, a.NetworkCost, a.TotalEfficiency*100)})
		}
		return []dashSection{sec}, nil
	}
}

func openCostButtons(t *dashTab) []button {
	var bs []button
	for _, w := range []string{"1d", "7d", "30d"} {
		w := w
		bs = append(bs, button{label: w, on: t.opts["window"] == w, act: func(m *Model) tea.Cmd {
			t.opts["window"] = w
			return t.fetch(m)
		}})
	}
	for _, a := range []string{"namespace", "controller", "pod", "node"} {
		a := a
		bs = append(bs, button{label: "by " + a, on: t.opts["aggregate"] == a, act: func(m *Model) tea.Cmd {
			t.opts["aggregate"] = a
			return t.fetch(m)
		}})
	}
	return bs
}
