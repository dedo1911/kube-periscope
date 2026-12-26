package kube

import (
	"context"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

func rbacFixture() []runtime.Object {
	rule := func(verbs, groups, res string, names ...string) rbacv1.PolicyRule {
		return rbacv1.PolicyRule{Verbs: strings.Split(verbs, ","), APIGroups: strings.Split(groups, ","), Resources: strings.Split(res, ","), ResourceNames: names}
	}
	sa := func(ns, name string) rbacv1.Subject {
		return rbacv1.Subject{Kind: "ServiceAccount", Namespace: ns, Name: name}
	}
	return []runtime.Object{
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "admin"}, Rules: []rbacv1.PolicyRule{rule("*", "*", "*")}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "view"}, Rules: []rbacv1.PolicyRule{rule("get,list", ",apps", "pods,deployments")}},
		&rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "one"}, Rules: []rbacv1.PolicyRule{rule("get", "", "secrets", "creds"), rule("create", "", "pods/exec")}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "root"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "admin"}, Subjects: []rbacv1.Subject{{Kind: "User", Name: "ann"}}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "all-sa"}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: "view"}, Subjects: []rbacv1.Subject{{Kind: "Group", Name: "system:serviceaccounts:a"}}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "bot"}, RoleRef: rbacv1.RoleRef{Kind: "Role", Name: "one"}, Subjects: []rbacv1.Subject{sa("", "bot")}},
		&rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: "b", Name: "broken"}, RoleRef: rbacv1.RoleRef{Kind: "Role", Name: "gone"}, Subjects: []rbacv1.Subject{sa("a", "bot")}},
	}
}

func TestWhoCan(t *testing.T) {
	c, _ := typedClient(false, rbacFixture()...)
	for _, x := range []struct {
		q    AccessQuery
		want string
	}{
		{AccessQuery{Verb: "delete", Resource: "pods"}, "User ann"},
		{AccessQuery{Verb: "get", Resource: "pods", Namespace: "b"}, "Group system:serviceaccounts:a; User ann"},
		{AccessQuery{Verb: "get", Group: "apps", Resource: "deployments"}, "Group system:serviceaccounts:a; User ann"},
		{AccessQuery{Verb: "get", Group: "batch", Resource: "deployments"}, "User ann"},
		{AccessQuery{Verb: "get", Resource: "secrets", Namespace: "a"}, "User ann; ServiceAccount a/bot only creds"},
		{AccessQuery{Verb: "get", Resource: "secrets", Name: "other"}, "User ann"},
		{AccessQuery{Verb: "get", Resource: "secrets", Namespace: "b"}, "User ann"},
		{AccessQuery{Verb: "create", Resource: "pods", Subresource: "exec"}, "User ann; ServiceAccount a/bot"},
		{AccessQuery{Verb: "create", Resource: "pods"}, "User ann"},
	} {
		as, err := c.WhoCan(context.Background(), x.q)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, a := range as {
			s := a.Subject.String()
			if len(a.Names) > 0 {
				s += " only " + strings.Join(a.Names, ",")
			}
			got = append(got, s)
		}
		if strings.Join(got, "; ") != x.want {
			t.Errorf("%s in %q: %q, want %q", x.q, x.q.Namespace, got, x.want)
		}
	}
}

func TestSubjectGrants(t *testing.T) {
	c, _ := typedClient(false, rbacFixture()...)
	gs, err := c.SubjectGrants(context.Background(), Subject{Kind: "ServiceAccount", Namespace: "a", Name: "bot"})
	if err != nil || len(gs) != 3 {
		t.Fatalf("%d grants, %v", len(gs), err)
	}
	if gs[0].Role != "Role one" || gs[0].Namespace != "a" || gs[1].Namespace != "b" || !gs[1].Missing || gs[2].Via != "system:serviceaccounts:a" {
		t.Errorf("grants = %+v", gs)
	}
	if v, what := RuleText(rbacv1.PolicyRule{Verbs: []string{"get"}, APIGroups: []string{"", "apps"}, Resources: []string{"x"}, ResourceNames: []string{"n"}}); v != "get" || what != "x, x.apps (only n)" {
		t.Errorf("rule text %q %q", v, what)
	}
}

func TestRiskOf(t *testing.T) {
	for _, x := range []struct{ verb, group, resource, name, want string }{
		{"*", "*", "*", "", riskAll},
		{"bind", rbacv1.GroupName, "clusterroles", "", riskEscalate},
		{"escalate", rbacv1.GroupName, "roles", "", riskEscalate},
		{"impersonate", "", "users", "", riskImpersonate},
		{"create", "", "serviceaccounts/token", "", riskImpersonate},
		{"create", "", "serviceaccounts/token", "x", ""},
		{"create", "", "serviceaccounts", "", ""},
		{"list", "", "secrets", "", riskSecrets},
		{"watch", "", "secrets", "", riskSecrets},
		{"get", "", "secrets", "x", ""},
		{"create", "", "pods/exec", "", riskExec},
		{"create", "", "*/exec", "", riskExec},
		{"patch", "", "pods/ephemeralcontainers", "", riskExec},
		{"get", "", "nodes/proxy", "", riskExec},
		{"get", "", "nodes", "", ""},
		{"create", "", "pods", "", riskPods},
		{"create", "apps", "deployments", "", riskPods},
		{"patch", "apps", "daemonsets", "", riskPods},
		{"update", "apps", "statefulsets", "", riskPods},
		{"create", "batch", "cronjobs", "", riskPods},
		{"patch", "apps", "deployments", "x", ""},
		{"patch", "apps", "deployments/scale", "", ""},
		{"get", "apps", "deployments", "", ""},
		{"create", "x.io", "deployments", "", ""},
	} {
		r := rbacv1.PolicyRule{Verbs: []string{x.verb}, APIGroups: []string{x.group}, Resources: []string{x.resource}}
		if x.name != "" {
			r.ResourceNames = []string{x.name}
		}
		if got := RiskOf(r); got != x.want {
			t.Errorf("risk of %v = %q, want %q", r, got, x.want)
		}
	}
}

func TestSubjects(t *testing.T) {
	defaults := map[string]string{"kubernetes.io/bootstrapping": "rbac-defaults"}
	crb := func(name, role string, labels map[string]string, subjects ...rbacv1.Subject) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: role}, Subjects: subjects}
	}
	rb := func(ns, role string, s rbacv1.Subject) *rbacv1.RoleBinding {
		return &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: role + "-" + s.Name}, RoleRef: rbacv1.RoleRef{Kind: "ClusterRole", Name: role}, Subjects: []rbacv1.Subject{s}}
	}
	group := func(n string) rbacv1.Subject { return rbacv1.Subject{Kind: "Group", Name: n} }
	dev := group("devs")
	execs := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "exec"}, Rules: []rbacv1.PolicyRule{{Verbs: []string{"create"}, APIGroups: []string{""}, Resources: []string{"pods/exec"}}}}
	c, _ := typedClient(false, append(rbacFixture(), execs,
		// Someone added to the default binding is not a component of Kubernetes.
		crb("cluster-admin", "admin", defaults, group("system:masters"), group("system:authenticated")),
		crb("system:view", "view", defaults, rbacv1.Subject{Kind: "User", Name: "system:x"}),
		crb("wide", "exec", nil, rbacv1.Subject{Kind: "User", Name: "system:serviceaccount:ci:runner"}),
		// Everywhere comes before a worse risk in a namespace.
		rb("a", "admin", dev), rb("b", "admin", dev),
		rb("a", "admin", rbacv1.Subject{Kind: "ServiceAccount", Namespace: "ci", Name: "runner"}),
	)...)
	as, err := c.Subjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range as {
		s := a.Subject.String() + ": " + a.Risk + " " + strings.Join(a.Namespaces, ",")
		if a.Builtin {
			s += " builtin"
		}
		got = append(got, s)
	}
	want := []string{
		"Group system:authenticated: everything ",
		"Group system:masters: everything  builtin",
		"User ann: everything ",
		"ServiceAccount ci/runner: runs commands in pods ",
		"Group devs: everything a,b",
		"ServiceAccount a/bot: runs commands in pods a",
		"Group system:serviceaccounts:a:  ",
		"User system:x:   builtin",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
