package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

const (
	kyvernoGroup    = "kyverno.io"
	kyvernoCELGroup = "policies.kyverno.io"
)

// isKyvernoPolicy reports whether r is a Kyverno policy kind.
func isKyvernoPolicy(r kube.Resource) bool {
	switch r.Group {
	case kyvernoGroup:
		return r.Kind == "ClusterPolicy" || r.Kind == "Policy"
	case kyvernoCELGroup:
		return strings.HasSuffix(r.Kind, "Policy")
	}
	return false
}

// hasPolicyReports reports whether policy reports are served.
func hasPolicyReports(cat *kube.Catalog) bool {
	for _, rk := range kube.ReportKinds {
		if _, ok := findKind(cat, rk.Group, rk.Kind); ok {
			return true
		}
	}
	return false
}

// policyResults reads every policy report (namespaced ones of ns, "" = all;
// cluster ones always).
func policyResults(ctx context.Context, c *kube.Client, cat *kube.Catalog, ns string) ([]kube.PolicyResult, int, error) {
	var out []kube.PolicyResult
	reports := 0
	var firstErr error
	for _, rk := range kube.ReportKinds {
		r, ok := findKind(cat, rk.Group, rk.Kind)
		if !ok {
			continue
		}
		items, err := c.List(ctx, r, ns)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		reports += len(items)
		for _, it := range items {
			out = append(out, kube.ParseReport(it)...)
		}
	}
	if reports == 0 && firstErr != nil {
		return nil, 0, firstErr
	}
	return out, reports, nil
}

// policyResource finds the policy a report result names: "name" for a
// ClusterPolicy, "namespace/name" for a Policy, or a CEL policy.
func policyResource(cat *kube.Catalog, policy string) (kube.Resource, string, string, bool) {
	if ns, name, ok := strings.Cut(policy, "/"); ok {
		r, found := findKind(cat, kyvernoGroup, "Policy")
		return r, ns, name, found
	}
	if r, ok := findKind(cat, kyvernoGroup, "ClusterPolicy"); ok {
		return r, "", policy, true
	}
	r, ok := findKind(cat, kyvernoCELGroup, "ValidatingPolicy")
	return r, "", policy, ok
}

// resultResource finds the resource a result is about.
func resultResource(cat *kube.Catalog, pr kube.PolicyResult) (kube.Resource, bool) {
	gv, err := schema.ParseGroupVersion(pr.APIVersion)
	if err != nil {
		return kube.Resource{}, false
	}
	return findKind(cat, gv.Group, pr.Kind)
}

func resultMark(result string) string {
	switch result {
	case "pass":
		return styleOK.Render("✓ pass ")
	case "fail":
		return styleErr.Render("✗ fail ")
	case "error":
		return styleErr.Render("! error")
	case "warn":
		return styleWarn.Render("▲ warn ")
	}
	return styleDim.Render("· " + fmt.Sprintf("%-5s", result))
}

func modeLabel(mode string) string {
	switch mode {
	case "Enforce":
		return styleErr.Render("Enforce      ")
	case "Enforce+Audit":
		return styleWarn.Render("Enforce+Audit")
	case "Audit":
		return styleWarn.Render("Audit        ")
	}
	return styleDim.Render("—            ")
}

// ---- dashboard ----------------------------------------------------------------------

func loadKyverno(ctx context.Context, env dashEnv) ([]dashSection, error) {
	cat, c := env.catalog, env.c

	// policies
	type pol struct {
		r     kube.Resource
		u     unstructured.Unstructured
		mode  string
		ready string
		msg   string
	}
	var pols []pol
	for _, res := range append(resourcesOfGroup(cat, kyvernoGroup), resourcesOfGroup(cat, kyvernoCELGroup)...) {
		if !isKyvernoPolicy(res) {
			continue
		}
		ns := env.ns
		if !res.Namespaced {
			ns = ""
		}
		items, err := c.List(ctx, res, ns)
		if err != nil {
			continue
		}
		for _, it := range items {
			status, _, msg, found := kube.Condition(it.Object, "Ready")
			if !found {
				if b, ok, _ := unstructured.NestedBool(it.Object, "status", "ready"); ok {
					status = map[bool]string{true: "True", false: "False"}[b]
				}
			}
			pols = append(pols, pol{res, it, kube.PolicyMode(it.Object), status, msg})
		}
	}
	sort.Slice(pols, func(i, j int) bool { return nsName(pols[i].u) < nsName(pols[j].u) })

	// reports
	results, nReports, rerr := policyResults(ctx, c, cat, env.ns)
	var total kube.ReportSummary
	byPolicy := map[string]*kube.ReportSummary{}
	byNS := map[string]*kube.ReportSummary{}
	var failing []kube.PolicyResult
	for _, r := range results {
		total.Add(r.Result)
		if byPolicy[r.Policy] == nil {
			byPolicy[r.Policy] = &kube.ReportSummary{}
		}
		byPolicy[r.Policy].Add(r.Result)
		ns := orDefault(r.Namespace, "(cluster)")
		if byNS[ns] == nil {
			byNS[ns] = &kube.ReportSummary{}
		}
		byNS[ns].Add(r.Result)
		if r.Result == "fail" || r.Result == "error" || r.Result == "warn" {
			failing = append(failing, r)
		}
	}
	kube.SortResults(failing)

	// summary
	enforce, audit, notReady := 0, 0, 0
	for _, p := range pols {
		switch p.mode {
		case "Enforce", "Enforce+Audit":
			enforce++
		case "Audit":
			audit++
		}
		if p.ready != "True" {
			notReady++
		}
	}
	sum := dashSection{title: "Kyverno"}
	sum.lines = append(sum.lines,
		dashLine{text: kv("policies", fmt.Sprintf("%d  ·  %s enforce  ·  %s audit  ·  %s", len(pols),
			styleErr.Render(fmt.Sprint(enforce)), styleWarn.Render(fmt.Sprint(audit)), okBad(notReady == 0, fmt.Sprintf("%d not ready", notReady))))},
	)
	if nReports > 0 || rerr == nil {
		sum.lines = append(sum.lines, dashLine{text: kv("report results", fmt.Sprintf("%s  %s  %s  %s  %s",
			styleOK.Render(fmt.Sprintf("%d pass", total.Pass)), okBad(total.Fail == 0, fmt.Sprintf("%d fail", total.Fail)),
			okBad(total.Error == 0, fmt.Sprintf("%d error", total.Error)), styleWarn.Render(fmt.Sprintf("%d warn", total.Warn)),
			styleDim.Render(fmt.Sprintf("%d skip · %s", total.Skip, plural(nReports, "report", "reports")))))})
	} else {
		sum.lines = append(sum.lines, dashLine{text: kv("report results", styleErr.Render(kube.FirstLine(rerr.Error())))})
	}
	sum.lines = append(sum.lines, dashLine{text: styleDim.Render("⏎ on a policy or a result: actions · F on a policy (list): Audit ⇄ Enforce · K on any object: its results")})

	sections := []dashSection{sum}

	// controllers
	ctrl := dashSection{title: "Controllers"}
	if deps, err := c.Core.AppsV1().Deployments("").List(ctx, listOpts("app.kubernetes.io/part-of=kyverno")); err == nil {
		dr, _ := findKind(cat, "apps", "Deployment")
		for _, d := range deps.Items {
			want := int32(1)
			if d.Spec.Replicas != nil {
				want = *d.Spec.Replicas
			}
			ready := d.Status.ReadyReplicas
			ctrl.lines = append(ctrl.lines, dashLine{
				text: fmt.Sprintf("%s %-45s %s", readyMark(map[bool]string{true: "True", false: "False"}[ready >= want && want > 0]),
					trunc(d.Namespace+"/"+d.Name, 45), styleDim.Render(fmt.Sprintf("%d/%d ready", ready, want))),
				act: openObject(dr, d.Namespace, d.Name),
			})
		}
	}
	if len(ctrl.lines) > 0 {
		sections = append(sections, ctrl)
	}

	// policies not ready
	bad := dashSection{title: "Policies not ready"}
	for _, p := range pols {
		if p.ready != "True" {
			p := p
			bad.lines = append(bad.lines, dashLine{
				text: fmt.Sprintf("%s %-45s %s", readyMark(p.ready), trunc(nsName(p.u), 45), styleDim.Render(trunc(p.msg, 80))),
				act:  openObject(p.r, p.u.GetNamespace(), p.u.GetName()),
			})
		}
	}
	if len(bad.lines) > 0 {
		sections = append(sections, bad)
	}

	// policies failing most
	type polCount struct {
		name string
		s    *kube.ReportSummary
	}
	var pcs []polCount
	for n, s := range byPolicy {
		if s.Fail+s.Error+s.Warn > 0 {
			pcs = append(pcs, polCount{n, s})
		}
	}
	sort.Slice(pcs, func(i, j int) bool {
		a, b := pcs[i].s.Fail+pcs[i].s.Error, pcs[j].s.Fail+pcs[j].s.Error
		if a != b {
			return a > b
		}
		return pcs[i].name < pcs[j].name
	})
	if len(pcs) > 0 {
		top := dashSection{title: "Policies with violations"}
		for _, pc := range pcs {
			pc := pc
			var act func(m *Model) tea.Cmd
			if r, ns, name, ok := policyResource(cat, pc.name); ok {
				act = openObject(r, ns, name)
			}
			top.lines = append(top.lines, dashLine{
				text: fmt.Sprintf("%-45s %s  %s  %s", trunc(pc.name, 45), styleErr.Render(fmt.Sprintf("%4d fail", pc.s.Fail+pc.s.Error)),
					styleWarn.Render(fmt.Sprintf("%3d warn", pc.s.Warn)), styleDim.Render(fmt.Sprintf("%d pass", pc.s.Pass))),
				act: act,
			})
		}
		sections = append(sections, top)
	}

	// by namespace
	if len(byNS) > 1 {
		nsSec := dashSection{title: "Violations by namespace"}
		var names []string
		for n, s := range byNS {
			if s.Fail+s.Error+s.Warn > 0 {
				names = append(names, n)
			}
		}
		sort.Slice(names, func(i, j int) bool {
			a, b := byNS[names[i]], byNS[names[j]]
			if a.Fail+a.Error != b.Fail+b.Error {
				return a.Fail+a.Error > b.Fail+b.Error
			}
			return names[i] < names[j]
		})
		for _, n := range names {
			s := byNS[n]
			nsSec.lines = append(nsSec.lines, dashLine{text: fmt.Sprintf("%-30s %s  %s", trunc(n, 30),
				styleErr.Render(fmt.Sprintf("%4d fail", s.Fail+s.Error)), styleWarn.Render(fmt.Sprintf("%3d warn", s.Warn)))})
		}
		if len(nsSec.lines) > 0 {
			sections = append(sections, nsSec)
		}
	}

	// failing resources
	if len(failing) > 0 {
		const limit = 300
		fr := dashSection{title: fmt.Sprintf("Results to look at · %d", len(failing))}
		for i, r := range failing {
			if i == limit {
				fr.lines = append(fr.lines, dashLine{text: styleDim.Render(fmt.Sprintf("… and %d more (pick a namespace to narrow)", len(failing)-limit))})
				break
			}
			r := r
			fr.lines = append(fr.lines, dashLine{
				text: fmt.Sprintf("%s %-50s %-40s %s", resultMark(r.Result), trunc(r.Resource(), 50), trunc(r.Policy+"/"+r.Rule, 40),
					styleDim.Render(trunc(r.Message, 100))),
				act: func(m *Model) tea.Cmd { return m.resultMenu(r) },
			})
		}
		sections = append(sections, fr)
	}

	// all policies
	if len(pols) > 0 {
		all := dashSection{title: fmt.Sprintf("Policies · %d", len(pols))}
		for _, p := range pols {
			p := p
			bg := ""
			if b, ok, _ := unstructured.NestedBool(p.u.Object, "spec", "background"); ok && !b {
				bg = " · no background scan"
			}
			all.lines = append(all.lines, dashLine{
				text: fmt.Sprintf("%s %s %-45s %s", readyMark(p.ready), modeLabel(p.mode), trunc(nsName(p.u), 45),
					styleDim.Render(fmt.Sprintf("%s · %s%s", p.r.Kind, plural(kube.PolicyRules(p.u.Object), "rule", "rules"), bg))),
				act: func(m *Model) tea.Cmd { return m.policyMenu(p.r, p.u.GetNamespace(), p.u.GetName()) },
			})
		}
		sections = append(sections, all)
	}

	// exceptions
	if er, ok := findKind(cat, kyvernoGroup, "PolicyException"); ok {
		if items, err := c.List(ctx, er, env.ns); err == nil && len(items) > 0 {
			ex := dashSection{title: fmt.Sprintf("Policy exceptions · %d", len(items))}
			for _, it := range items {
				var what []string
				exs, _, _ := unstructured.NestedSlice(it.Object, "spec", "exceptions")
				for _, e := range exs {
					em, _ := e.(map[string]any)
					rules, _, _ := unstructured.NestedStringSlice(em, "ruleNames")
					what = append(what, fmt.Sprintf("%s (%s)", str(em, "policyName"), strings.Join(rules, ", ")))
				}
				ex.lines = append(ex.lines, dashLine{
					text: fmt.Sprintf("%-45s %s", trunc(nsName(it), 45), styleDim.Render(trunc(strings.Join(what, "; "), 90))),
					act:  openObject(er, it.GetNamespace(), it.GetName()),
				})
			}
			sections = append(sections, ex)
		}
	}

	// update requests (generate, mutate existing) that failed
	if ur, ok := findKind(cat, kyvernoGroup, "UpdateRequest"); ok {
		if items, err := c.List(ctx, ur, ""); err == nil {
			failed := dashSection{title: "Update requests that failed"}
			for _, it := range items {
				if state := str(it.Object, "status", "state"); state == "Failed" {
					target := str(it.Object, "spec", "resource", "kind") + " " +
						strings.Trim(str(it.Object, "spec", "resource", "namespace")+"/"+str(it.Object, "spec", "resource", "name"), "/")
					failed.lines = append(failed.lines, dashLine{
						text: fmt.Sprintf("%s %-35s %-40s %s", styleErr.Render("✗"), trunc(str(it.Object, "spec", "policy"), 35), trunc(target, 40),
							styleDim.Render(trunc(str(it.Object, "status", "message"), 80))),
						act: openObject(ur, it.GetNamespace(), it.GetName()),
					})
				}
			}
			if len(failed.lines) > 0 {
				sections = append(sections, failed)
			}
		}
	}
	return sections, nil
}

func listOpts(selector string) metav1.ListOptions { return metav1.ListOptions{LabelSelector: selector} }

// ---- menus ---------------------------------------------------------------------------

// resultMenu offers what can be done with a report result.
func (m *Model) resultMenu(r kube.PolicyResult) tea.Cmd {
	mn := &menu{title: trunc(r.Resource(), 50), atX: -1, atY: -1}
	if res, ok := resultResource(m.catalog, r); ok {
		row := kube.Row{Name: r.Name, Namespace: r.Namespace, UID: r.UID}
		mn.items = append(mn.items,
			menuItem{label: "Describe " + strings.ToLower(r.Kind), key: "d", run: func(m *Model) tea.Cmd { return m.openText(kindDescribe, res, row) }},
			menuItem{label: "Its policy results", key: "K", run: func(m *Model) tea.Cmd { return m.openPolicyResults(res, row) }},
		)
	}
	if pr, ns, name, ok := policyResource(m.catalog, r.Policy); ok {
		mn.items = append(mn.items, menuItem{label: "Open policy " + r.Policy, key: "p", run: openObject(pr, ns, name)})
	}
	if er, ok := findKind(m.catalog, kyvernoGroup, "PolicyException"); ok && r.Result != "pass" {
		mn.items = append(mn.items, menuItem{label: "Create a PolicyException…", key: "x",
			why: func(m *Model) string {
				if m.client != nil && m.client.ReadOnly {
					return kube.ErrReadOnly.Error()
				}
				return ""
			},
			run: func(m *Model) tea.Cmd { return m.newPolicyException(er, r) }})
	}
	if len(mn.items) == 0 {
		return nil
	}
	m.overlay = mn
	return nil
}

// policyMenu offers the actions of a policy (from the dashboard).
func (m *Model) policyMenu(r kube.Resource, ns, name string) tea.Cmd {
	return m.openActionMenuFor(r, kube.Row{Name: name, Namespace: ns}, -1, -1)
}

// newPolicyException opens the editor on a PolicyException for the result.
func (m *Model) newPolicyException(er kube.Resource, r kube.PolicyResult) tea.Cmd {
	ns := r.Namespace
	if ns == "" {
		ns = "kyverno"
	}
	text := kube.PolicyExceptionYAML(er.Group+"/"+er.Version, ns, r)
	return m.openCreate(er, ns, text)
}

// openCreate opens the editor to create an object from text.
func (m *Model) openCreate(r kube.Resource, ns, text string) tea.Cmd {
	if m.client == nil {
		return nil
	}
	t := &editTab{tabID: m.newID(), res: r, ns: ns, create: true, ed: m.newEditor()}
	t.ed.Reset(text)
	t.original = t.ed.Text()
	m.addTab(t)
	if m.client.ReadOnly {
		t.ed.Message = "read-only mode: the object cannot be created"
	} else {
		t.ed.Message = "review it, then :w creates it"
	}
	return t.loadSchema(m)
}

// ---- results of one object ---------------------------------------------------------------

// openPolicyResults shows the Kyverno results about one object.
func (m *Model) openPolicyResults(r kube.Resource, row kube.Row) tea.Cmd {
	key := "kyverno-obj:" + r.ID() + "/" + row.Namespace + "/" + row.Name
	kind, ns, name, uid := r.Kind, row.Namespace, row.Name, row.UID
	load := func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		results, _, err := policyResults(ctx, env.c, env.catalog, ns)
		if err != nil {
			return nil, err
		}
		if uid == "" {
			if obj, err := env.c.Get(ctx, r, ns, name); err == nil {
				uid = string(obj.GetUID())
			}
		}
		mine := kube.ResultsAbout(results, kind, ns, name, uid)
		var sum kube.ReportSummary
		for _, pr := range mine {
			sum.Add(pr.Result)
		}
		head := dashSection{title: "Kyverno · " + strings.ToLower(kind) + "/" + name, lines: []dashLine{{text: fmt.Sprintf("%s  %s  %s  %s",
			styleOK.Render(fmt.Sprintf("%d pass", sum.Pass)), okBad(sum.Fail+sum.Error == 0, fmt.Sprintf("%d fail", sum.Fail+sum.Error)),
			styleWarn.Render(fmt.Sprintf("%d warn", sum.Warn)), styleDim.Render(fmt.Sprintf("%d skip", sum.Skip)))}}}
		if len(mine) == 0 {
			head.lines = append(head.lines, dashLine{text: styleDim.Render("No policy results for this object (not matched by any policy, or not scanned yet).")})
			return []dashSection{head}, nil
		}
		head.lines = append(head.lines, dashLine{text: styleDim.Render("⏎ on a result: open the policy, create an exception")})
		res := dashSection{title: "Results"}
		for _, pr := range mine {
			pr := pr
			sev := ""
			if pr.Severity != "" {
				sev = " [" + pr.Severity + "]"
			}
			res.lines = append(res.lines, dashLine{
				text: fmt.Sprintf("%s %-45s %s", resultMark(pr.Result), trunc(pr.Policy+"/"+pr.Rule, 45), styleDim.Render(trunc(pr.Message, 110)+sev)),
				act:  func(m *Model) tea.Cmd { return m.resultMenu(pr) },
			})
		}
		return []dashSection{head, res}, nil
	}
	return m.openDash(key, "policies "+name, load, nil, nil)
}

// ---- Audit ⇄ Enforce ----------------------------------------------------------------------

func (m *Model) togglePolicyMode(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		obj, err := c.Get(ctx, r, row.Namespace, row.Name)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		cur := kube.PolicyMode(obj.Object)
		if cur == "" {
			return statusMsg{objName(r, row) + " has no validation rules", true}
		}
		next := "Enforce"
		if cur == "Enforce" || cur == "Enforce+Audit" {
			next = "Audit"
		}
		pt, patch, err := kube.ModePatch(obj.Object, next)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
			msg := fmt.Sprintf("Switch %s from %s to %s?", objName(r, row), cur, next)
			if next == "Enforce" {
				msg += "\nRequests that violate it will be refused, deployments included. Check its report results first."
			} else {
				msg += "\nViolations will only be reported, no longer blocked."
			}
			m.overlay = newConfirm(msg, "Switch to "+next, func(m *Model) tea.Cmd {
				return func() tea.Msg {
					ctx, cancel := contextTimeout(15 * time.Second)
					defer cancel()
					if err := c.Patch(ctx, r, row.Namespace, row.Name, pt, patch); err != nil {
						return statusMsg{err.Error(), true}
					}
					return statusMsg{objName(r, row) + " now in " + next + " mode", false}
				}
			})
			return nil
		}}
	}
}
