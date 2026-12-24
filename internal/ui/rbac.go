package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// RBAC: who may do something, and what a subject may do.

const (
	whoCanView      = "who-can"
	permissionsView = "permissions"
)

func (m *Model) askWhoCan() tea.Cmd {
	if m.client == nil {
		return nil
	}
	m.overlay = newPrompt("Who can… (a verb and a resource: delete pods, get secrets db-password, create pods/exec, * deployments.apps)", "", func(m *Model, v string) tea.Cmd {
		q, namespaced, err := parseAccess(m.catalog, v)
		if err != nil {
			return m.errStatus(err)
		}
		if namespaced {
			q.Namespace = m.ns
		}
		return m.openWhoCan(q, namespaced)
	})
	return nil
}

// parseAccess reads "verb resource[/subresource] [name]"; the resource may be
// its name, its short name, its kind or name.group.
func parseAccess(cat *kube.Catalog, s string) (q kube.AccessQuery, namespaced bool, err error) {
	f := strings.Fields(s)
	if len(f) < 2 || len(f) > 3 {
		return q, false, fmt.Errorf("write a verb and a resource, such as: delete pods")
	}
	q.Verb = strings.ToLower(f[0])
	if len(f) == 3 {
		q.Name = f[2]
	}
	name, sub, _ := strings.Cut(strings.ToLower(f[1]), "/")
	q.Subresource = sub
	if cat != nil {
		for _, r := range cat.All {
			if r.ID() == name || r.Name == name || strings.ToLower(r.Kind) == name || slices.Contains(r.ShortNames, name) {
				q.Resource, q.Group = r.Name, r.Group
				return q, r.Namespaced, nil
			}
		}
	}
	return q, false, fmt.Errorf("the cluster has no resource %q", name)
}

func (m *Model) openWhoCan(q kube.AccessQuery, namespaced bool) tea.Cmd {
	key := "whocan:" + q.String() + ":" + q.Namespace
	return m.openDash(key, "who can "+q.String(), loadWhoCan(q, namespaced), nil, nil)
}

func loadWhoCan(q kube.AccessQuery, namespaced bool) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		as, err := env.c.WhoCan(ctx, q)
		if err != nil {
			return nil, err
		}
		where := ""
		switch {
		case namespaced && q.Namespace == "":
			where = " · in any namespace"
		case namespaced:
			where = " · in " + q.Namespace
		}
		sec := dashSection{title: fmt.Sprintf("Who can %s%s · %d", q, where, len(as))}
		for _, a := range as {
			scope := "everywhere"
			if a.Namespace != "" {
				scope = "in " + a.Namespace
			}
			text := fmt.Sprintf("%-52s %-24s ", trunc(a.Subject.String(), 52), trunc(scope, 24)) + styleDim.Render(a.Role+" · "+a.Binding)
			if len(a.Names) > 0 {
				text += styleWarn.Render("  only " + strings.Join(a.Names, ", "))
			}
			sub := a.Subject
			sec.lines = append(sec.lines, dashLine{text: text, act: func(m *Model) tea.Cmd { return m.openSubject(sub) }})
		}
		return []dashSection{sec, {title: "Notes", lines: []dashLine{
			{text: styleDim.Render("⏎ shows everything a subject may do. Only RBAC is read: members of system:masters may do"), wrap: true},
			{text: styleDim.Render("everything, and a cloud or webhook authorizer may allow more."), wrap: true},
		}}}, nil
	}
}

// openPermissions shows every subject, those with too much power first.
func (m *Model) openPermissions() tea.Cmd {
	return m.openDash(permissionsView, "Permissions", loadPermissions, nil, nil)
}

func loadPermissions(ctx context.Context, env dashEnv) ([]dashSection, error) {
	as, err := env.c.Subjects(ctx)
	if err != nil {
		return nil, err
	}
	var risky, others, builtin []dashLine
	for _, a := range as {
		text := fmt.Sprintf("%-46s ", trunc(a.Subject.String(), 46))
		if a.Risk == "" {
			text += styleDim.Render(plural(a.Roles, "role", "roles"))
		} else {
			style, where := styleErr, "everywhere"
			if n := len(a.Namespaces); n > 0 {
				style, where = styleWarn, "in "+trunc(a.Namespaces[0], 24)
				if n > 1 {
					where += fmt.Sprintf(" +%d", n-1)
				}
			}
			text += style.Render(fmt.Sprintf("%-36s", a.Risk)) + fmt.Sprintf(" %-24s ", where) + styleDim.Render(a.Worst.Role+" · "+a.Worst.Binding)
		}
		sub := a.Subject
		l := dashLine{text: text, act: func(m *Model) tea.Cmd { return m.openSubject(sub) }}
		switch {
		case a.Builtin:
			builtin = append(builtin, l)
		case a.Risk != "":
			risky = append(risky, l)
		default:
			others = append(others, l)
		}
	}
	return []dashSection{
		{title: fmt.Sprintf("Dangerous permissions · %d", len(risky)), lines: risky},
		{title: fmt.Sprintf("Other subjects · %d", len(others)), lines: others},
		{title: fmt.Sprintf("Kubernetes components, with their default roles · %d", len(builtin)), lines: builtin},
		{title: "Notes", lines: []dashLine{
			{text: styleDim.Render("⏎ shows all the roles of a subject and the bindings that give them. Each line tells the worst risk only; what a group is given counts for its members too, but is listed under the group."), wrap: true},
			{text: styleDim.Render("These are the permissions given, not the ones used: RBAC does not record the use."), wrap: true},
		}},
	}, nil
}

// openSubject shows what a user, group or service account may do.
func (m *Model) openSubject(s kube.Subject) tea.Cmd {
	return m.openDash("subject:"+s.String(), s.Name+" permissions", loadSubject(s), nil, nil)
}

func (m *Model) serviceAccountAccess(r kube.Resource, row kube.Row) tea.Cmd {
	return m.openSubject(kube.Subject{Kind: "ServiceAccount", Namespace: row.Namespace, Name: row.Name})
}

func loadSubject(s kube.Subject) dashLoader {
	return func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		gs, err := env.c.SubjectGrants(ctx, s)
		if err != nil {
			return nil, err
		}
		own := 0
		var secs []dashSection
		for _, g := range gs {
			title := g.Role
			if g.Namespace == "" {
				title += " · everywhere"
			} else {
				title += " · in " + g.Namespace
			}
			if g.Via != "" {
				title += " · as a member of " + g.Via
			} else {
				own++
			}
			sec := dashSection{title: title}
			l := dashLine{text: styleDim.Render("given by " + g.Binding)}
			kind, name, _ := strings.Cut(g.Binding, " ")
			if r, ok := findKind(env.catalog, "rbac.authorization.k8s.io", kind); ok {
				l.act = openObject(r, g.Namespace, name)
			}
			sec.lines = append(sec.lines, l)
			if g.Missing {
				sec.lines = append(sec.lines, dashLine{text: styleErr.Render("the role does not exist: the binding gives nothing")})
			}
			for _, r := range g.Rules {
				verbs, what := kube.RuleText(r)
				text := fmt.Sprintf("%-40s %s", verbs, what)
				if risk := kube.RiskOf(r); risk != "" {
					text += styleWarn.Render("  ⚠ " + risk)
				}
				sec.lines = append(sec.lines, dashLine{text: text, wrap: true})
			}
			secs = append(secs, sec)
		}
		head := dashSection{title: s.String(), lines: []dashLine{{text: plural(own, "role", "roles") + " of its own" +
			styleDim.Render(fmt.Sprintf(", %d through the groups it is in", len(gs)-own))}}}
		if s.Kind != "ServiceAccount" {
			head.lines = append(head.lines, dashLine{text: styleDim.Render("The groups given by the login (certificate, OIDC) are not known to the cluster: they may add more."), wrap: true})
		}
		return append([]dashSection{head}, secs...), nil
	}
}
