package kube

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Subject is who RBAC grants something to.
type Subject struct {
	Kind      string // User, Group or ServiceAccount
	Namespace string // of a ServiceAccount
	Name      string
}

func (s Subject) String() string {
	if s.Kind == "ServiceAccount" {
		return s.Kind + " " + s.Namespace + "/" + s.Name
	}
	return s.Kind + " " + s.Name
}

// groups are the groups every service account is in.
func (s Subject) groups() []string {
	if s.Kind == "ServiceAccount" {
		return []string{"system:serviceaccounts", "system:serviceaccounts:" + s.Namespace, "system:authenticated"}
	}
	if s.Kind == "User" && s.Name != "system:anonymous" {
		return []string{"system:authenticated"}
	}
	return nil
}

// Grant is a role given to a subject by a binding.
type Grant struct {
	Subject   Subject
	Namespace string // where it applies, "": everywhere
	Role      string // "ClusterRole admin"
	Binding   string // "RoleBinding team-admins"
	Rules     []rbacv1.PolicyRule
	Via       string // the group it comes from, "" when given to the subject itself
	Missing   bool   // the role does not exist
	Builtin   bool   // Kubernetes gives it to a component of its own
}

// AccessQuery is a question to RBAC: who may do this?
type AccessQuery struct {
	Verb        string
	Group       string
	Resource    string // the plural name
	Subresource string
	Name        string // of one object, "": any
	Namespace   string // "": in any namespace, or cluster-scoped
}

func (q AccessQuery) String() string {
	s := q.Verb + " " + q.Resource
	if q.Subresource != "" {
		s += "/" + q.Subresource
	}
	if q.Group != "" {
		s += "." + q.Group
	}
	if q.Name != "" {
		s += " " + q.Name
	}
	return s
}

// grants lists every binding with the rules of its role, one per subject.
func (c *Client) grants(ctx context.Context) ([]Grant, error) {
	api := c.Core.RbacV1()
	crs, err := api.ClusterRoles().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	crbs, err := api.ClusterRoleBindings().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	roles, err := api.Roles("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	rbs, err := api.RoleBindings("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	rules := map[string][]rbacv1.PolicyRule{}
	for _, r := range crs.Items {
		rules["ClusterRole "+r.Name] = r.Rules
	}
	for _, r := range roles.Items {
		rules["Role "+r.Namespace+"/"+r.Name] = r.Rules
	}
	var out []Grant
	add := func(ns, binding string, labels map[string]string, ref rbacv1.RoleRef, subjects []rbacv1.Subject) {
		key := ref.Kind + " " + ref.Name
		if ref.Kind == "Role" {
			key = "Role " + ns + "/" + ref.Name
		}
		rs, ok := rules[key]
		for _, s := range subjects {
			sub := Subject{Kind: s.Kind, Name: s.Name}
			if s.Kind == "ServiceAccount" {
				sub.Namespace = orElse(s.Namespace, ns)
			}
			out = append(out, Grant{Subject: sub, Namespace: ns, Role: ref.Kind + " " + ref.Name, Binding: binding, Rules: rs, Missing: !ok,
				Builtin: builtinGrant(binding, labels, sub)})
		}
	}
	for _, b := range crbs.Items {
		add("", "ClusterRoleBinding "+b.Name, b.Labels, b.RoleRef, b.Subjects)
	}
	for _, b := range rbs.Items {
		add(b.Namespace, "RoleBinding "+b.Name, b.Labels, b.RoleRef, b.Subjects)
	}
	return out, nil
}

// builtinGrant tells the grants the API server creates for the components of
// Kubernetes from those someone added, also when added to a default binding.
func builtinGrant(binding string, labels map[string]string, s Subject) bool {
	if labels["kubernetes.io/bootstrapping"] != "rbac-defaults" {
		return false
	}
	if binding == "ClusterRoleBinding cluster-admin" {
		return s == Subject{Kind: "Group", Name: "system:masters"}
	}
	if s.Kind == "ServiceAccount" {
		return s.Namespace == "kube-system"
	}
	return strings.HasPrefix(s.Name, "system:")
}

func has(list []string, v string) bool {
	return slices.Contains(list, v) || slices.Contains(list, "*")
}

// allows reports whether a rule grants what q asks; names are the objects it
// is limited to, when q does not name one.
func allows(r rbacv1.PolicyRule, q AccessQuery) (ok bool, names []string) {
	if !has(r.Verbs, q.Verb) || !has(r.APIGroups, q.Group) {
		return false, nil
	}
	res := q.Resource
	if q.Subresource != "" {
		res += "/" + q.Subresource
	}
	if !has(r.Resources, res) && (q.Subresource == "" || !slices.Contains(r.Resources, "*/"+q.Subresource)) {
		return false, nil
	}
	if len(r.ResourceNames) == 0 {
		return true, nil
	}
	if q.Name != "" {
		return slices.Contains(r.ResourceNames, q.Name), nil
	}
	return true, r.ResourceNames
}

// WhoAnswer is a subject that may do what was asked.
type WhoAnswer struct {
	Grant
	Names []string // only these objects, nil: all
}

// WhoCan lists the subjects RBAC allows to do q: in its namespace or, when it
// has none, in any. Other authorizers (the node one, webhooks of a cloud)
// and the group system:masters, which may do everything, are not in RBAC.
func (c *Client) WhoCan(ctx context.Context, q AccessQuery) ([]WhoAnswer, error) {
	gs, err := c.grants(ctx)
	if err != nil {
		return nil, err
	}
	var out []WhoAnswer
	for _, g := range gs {
		if g.Namespace != "" && q.Namespace != "" && g.Namespace != q.Namespace {
			continue
		}
		granted, all := false, false
		var names []string
		for _, r := range g.Rules {
			if ok, ns := allows(r, q); ok {
				granted = true
				all = all || ns == nil
				names = append(names, ns...)
			}
		}
		if !granted {
			continue
		}
		if all {
			names = nil
		}
		out = append(out, WhoAnswer{Grant: g, Names: names})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Namespace == "") != (b.Namespace == "") {
			return a.Namespace == "" // everywhere first
		}
		return a.Namespace+a.Subject.String() < b.Namespace+b.Subject.String()
	})
	return out, nil
}

// SubjectGrants lists the roles of a subject, those of the groups it is
// always in included.
func (c *Client) SubjectGrants(ctx context.Context, s Subject) ([]Grant, error) {
	gs, err := c.grants(ctx)
	if err != nil {
		return nil, err
	}
	var out []Grant
	groups := s.groups()
	for _, g := range gs {
		switch {
		case g.Subject == s:
		case g.Subject.Kind == "Group" && slices.Contains(groups, g.Subject.Name):
			g.Via = g.Subject.Name
		case s.Kind == "ServiceAccount" && g.Subject.Kind == "User" && g.Subject.Name == "system:serviceaccount:"+s.Namespace+":"+s.Name:
		default:
			continue
		}
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Via == "") != (b.Via == "") {
			return a.Via == "" // its own first
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Role < b.Role
	})
	return out, nil
}

// SubjectAccess sums up what a subject is given.
type SubjectAccess struct {
	Subject    Subject
	Roles      int      // bindings to a role that exists
	Risk       string   // the worst one, "": none; see RiskOf
	Worst      Grant    // where the risk comes from
	Namespaces []string // where the risk applies, nil: everywhere
	Builtin    bool     // a component of Kubernetes, with only its default roles
}

// Subjects lists every subject of a binding, the most dangerous first: a risk
// in the whole cluster comes before any limited to some namespaces. What a
// subject gets from its groups is counted for the group only.
func (c *Client) Subjects(ctx context.Context) ([]SubjectAccess, error) {
	gs, err := c.grants(ctx)
	if err != nil {
		return nil, err
	}
	by := map[Subject]*SubjectAccess{}
	for _, g := range gs {
		s := g.Subject
		if ns, name, ok := strings.Cut(strings.TrimPrefix(s.Name, "system:serviceaccount:"), ":"); ok && s.Kind == "User" && strings.HasPrefix(s.Name, "system:serviceaccount:") {
			s = Subject{Kind: "ServiceAccount", Namespace: ns, Name: name} // a service account by its user name
		}
		a := by[s]
		if a == nil {
			a = &SubjectAccess{Subject: s, Builtin: true}
			by[s] = a
		}
		a.Builtin = a.Builtin && g.Builtin
		if !g.Missing {
			a.Roles++
		}
		risk := ""
		for _, r := range g.Rules {
			if x := RiskOf(r); riskRank(x) < riskRank(risk) {
				risk = x
			}
		}
		if risk == "" {
			continue
		}
		wide, better := g.Namespace == "", riskRank(risk) < riskRank(a.Risk)
		if a.Risk != "" && wide != (a.Namespaces == nil) {
			better = wide
		}
		switch {
		case better:
			a.Risk, a.Worst, a.Namespaces = risk, g, nil
			if !wide {
				a.Namespaces = []string{g.Namespace}
			}
		case risk == a.Risk && !wide && a.Namespaces != nil && !slices.Contains(a.Namespaces, g.Namespace):
			a.Namespaces = append(a.Namespaces, g.Namespace)
		}
	}
	out := make([]SubjectAccess, 0, len(by))
	for _, a := range by {
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Risk == "") != (b.Risk == "") {
			return a.Risk != ""
		}
		if (a.Namespaces == nil) != (b.Namespaces == nil) {
			return a.Namespaces == nil
		}
		if x, y := riskRank(a.Risk), riskRank(b.Risk); x != y {
			return x < y
		}
		return a.Subject.String() < b.Subject.String()
	})
	return out, nil
}

// What a rule lets its holder do, as told by RiskOf.
const (
	riskAll         = "everything"
	riskEscalate    = "can give itself any role"
	riskImpersonate = "can act as someone else"
	riskSecrets     = "reads secrets"
	riskExec        = "runs commands in pods"
	riskPods        = "starts pods with any service account"
)

// riskRank orders the risks, the worst first and "" last.
func riskRank(risk string) int {
	return slices.Index([]string{riskAll, riskEscalate, riskImpersonate, riskSecrets, riskExec, riskPods, ""}, risk)
}

// podMakers are the built-in kinds with a pod template.
var podMakers = []schema.GroupResource{
	{Group: "apps", Resource: "deployments"}, {Group: "apps", Resource: "daemonsets"}, {Group: "apps", Resource: "statefulsets"},
	{Group: "apps", Resource: "replicasets"}, {Resource: "replicationcontrollers"},
	{Group: "batch", Resource: "jobs"}, {Group: "batch", Resource: "cronjobs"},
}

// RiskOf says why a rule deserves attention ("" when it does not): it lets
// its holder become someone else, read every secret or run what it likes.
func RiskOf(r rbacv1.PolicyRule) string {
	can := func(verb, group, res string) bool {
		res, sub, _ := strings.Cut(res, "/")
		ok, names := allows(r, AccessQuery{Verb: verb, Group: group, Resource: res, Subresource: sub})
		return ok && names == nil
	}
	switch {
	case slices.Contains(r.Verbs, "*") && slices.Contains(r.APIGroups, "*") && slices.Contains(r.Resources, "*"):
		return riskAll
	case can("escalate", rbacv1.GroupName, "clusterroles"), can("escalate", rbacv1.GroupName, "roles"),
		can("bind", rbacv1.GroupName, "clusterroles"), can("bind", rbacv1.GroupName, "roles"):
		return riskEscalate
	case can("impersonate", "", "users"), can("impersonate", "", "groups"), can("impersonate", "", "serviceaccounts"),
		can("create", "", "serviceaccounts/token"):
		return riskImpersonate
	case can("get", "", "secrets"), can("list", "", "secrets"), can("watch", "", "secrets"):
		return riskSecrets
	case can("create", "", "pods/exec"), can("update", "", "pods/ephemeralcontainers"), can("patch", "", "pods/ephemeralcontainers"),
		can("get", "", "nodes/proxy"), can("create", "", "nodes/proxy"): // the kubelet runs commands too
		return riskExec
	case can("create", "", "pods"):
		return riskPods
	}
	// Who writes a workload chooses the service account of its pods.
	for _, w := range podMakers {
		if can("create", w.Group, w.Resource) || can("update", w.Group, w.Resource) || can("patch", w.Group, w.Resource) {
			return riskPods
		}
	}
	return ""
}

// RuleText is a rule in one line: "get, list  pods, services".
func RuleText(r rbacv1.PolicyRule) (verbs, what string) {
	verbs = strings.Join(r.Verbs, ", ")
	if len(r.NonResourceURLs) > 0 {
		return verbs, strings.Join(r.NonResourceURLs, ", ")
	}
	var rs []string
	for _, res := range r.Resources {
		for _, g := range r.APIGroups {
			switch {
			case g == "" || res == "*" && g == "*":
				rs = append(rs, res)
			default:
				rs = append(rs, res+"."+g)
			}
		}
	}
	what = strings.Join(rs, ", ")
	if len(r.ResourceNames) > 0 {
		what += fmt.Sprintf(" (only %s)", strings.Join(r.ResourceNames, ", "))
	}
	return verbs, what
}
