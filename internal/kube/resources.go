package kube

import (
	"context"
	"slices"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
)

// Resource is one listable API resource (built-in or custom).
type Resource struct {
	Group      string
	Version    string
	Name       string // plural, e.g. "deployments"
	Kind       string
	Namespaced bool
	Verbs      []string
	ShortNames []string
	Custom     bool // defined by a CustomResourceDefinition
}

// GVR is the resource's GroupVersionResource.
func (r Resource) GVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: r.Group, Version: r.Version, Resource: r.Name}
}

// GK is the resource's GroupKind.
func (r Resource) GK() schema.GroupKind {
	return schema.GroupKind{Group: r.Group, Kind: r.Kind}
}

// ID identifies the resource independently of its version: "deployments.apps".
func (r Resource) ID() string {
	if r.Group == "" {
		return r.Name
	}
	return r.Name + "." + r.Group
}

// Can reports whether the API server supports verb on the resource.
func (r Resource) Can(verb string) bool { return slices.Contains(r.Verbs, verb) }

// Is reports whether r is the built-in resource group/name.
func (r Resource) Is(group, name string) bool { return r.Group == group && r.Name == name }

// Display is the name shown in lists: the kind, pluralised the simple way.
func (r Resource) Display() string {
	if d, ok := displayNames[r.ID()]; ok {
		return d
	}
	return Plural(r.Kind)
}

// Plural is the simple English plural of a kind: "Policy" → "Policies",
// "Ingress" → "Ingresses".
func Plural(kind string) string {
	l := strings.ToLower(kind)
	switch {
	case kind == "":
		return ""
	case strings.HasSuffix(l, "s"), strings.HasSuffix(l, "x"), strings.HasSuffix(l, "ch"), strings.HasSuffix(l, "sh"):
		return kind + "es"
	case strings.HasSuffix(l, "y") && len(l) > 1 && !strings.ContainsRune("aeiou", rune(l[len(l)-2])):
		return kind[:len(kind)-1] + "ies"
	}
	return kind + "s"
}

var displayNames = map[string]string{
	"ingresses.networking.k8s.io":                                  "Ingresses",
	"ingressclasses.networking.k8s.io":                             "Ingress Classes",
	"networkpolicies.networking.k8s.io":                            "Network Policies",
	"storageclasses.storage.k8s.io":                                "Storage Classes",
	"priorityclasses.scheduling.k8s.io":                            "Priority Classes",
	"runtimeclasses.node.k8s.io":                                   "Runtime Classes",
	"endpointslices.discovery.k8s.io":                              "Endpoint Slices",
	"persistentvolumeclaims":                                       "Persistent Volume Claims",
	"persistentvolumes":                                            "Persistent Volumes",
	"configmaps":                                                   "Config Maps",
	"serviceaccounts":                                              "Service Accounts",
	"replicasets.apps":                                             "Replica Sets",
	"statefulsets.apps":                                            "Stateful Sets",
	"daemonsets.apps":                                              "Daemon Sets",
	"cronjobs.batch":                                               "Cron Jobs",
	"horizontalpodautoscalers.autoscaling":                         "Horizontal Pod Autoscalers",
	"poddisruptionbudgets.policy":                                  "Pod Disruption Budgets",
	"resourcequotas":                                               "Resource Quotas",
	"limitranges":                                                  "Limit Ranges",
	"rolebindings.rbac.authorization.k8s.io":                       "Role Bindings",
	"clusterroles.rbac.authorization.k8s.io":                       "Cluster Roles",
	"clusterrolebindings.rbac.authorization.k8s.io":                "Cluster Role Bindings",
	"customresourcedefinitions.apiextensions.k8s.io":               "Definitions",
	"mutatingwebhookconfigurations.admissionregistration.k8s.io":   "Mutating Webhooks",
	"validatingwebhookconfigurations.admissionregistration.k8s.io": "Validating Webhooks",
	"leases.coordination.k8s.io":                                   "Leases",
	"events":                                                       "Events",
	"events.events.k8s.io":                                         "Events",
}

// Section is a sidebar category, as in Lens.
type Section struct {
	Name      string
	Resources []Resource
	// Groups holds custom resources by API group (only for the custom
	// resources section).
	Groups []Group
}

// Group is the set of custom resources of one API group.
type Group struct {
	Name      string
	Resources []Resource
}

// Catalog is the result of discovery.
type Catalog struct {
	All      []Resource // every listable resource, preferred versions
	Sections []Section
}

// Find returns the resource with the given ID ("pods", "deployments.apps").
func (c *Catalog) Find(id string) (Resource, bool) {
	for _, r := range c.All {
		if r.ID() == id {
			return r, true
		}
	}
	return Resource{}, false
}

// Lookup resolves what a user may type: plural, singular, kind, short
// name or full ID (case-insensitive).
func (c *Catalog) Lookup(s string) (Resource, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, r := range c.All {
		if r.ID() == s || r.Name == s || strings.ToLower(r.Kind) == s || slices.Contains(r.ShortNames, s) {
			return r, true
		}
	}
	return Resource{}, false
}

type ref struct{ group, name string }

// layout lists the built-in resources of each section, in display order.
var layout = []struct {
	name string
	refs []ref
}{
	{"Cluster", []ref{{"", "nodes"}, {"", "namespaces"}, {"", "events"}}},
	{"Workloads", []ref{{"", "pods"}, {"apps", "deployments"}, {"apps", "daemonsets"},
		{"apps", "statefulsets"}, {"apps", "replicasets"}, {"batch", "jobs"}, {"batch", "cronjobs"}}},
	{"Config", []ref{{"", "configmaps"}, {"", "secrets"}, {"", "resourcequotas"}, {"", "limitranges"},
		{"autoscaling", "horizontalpodautoscalers"}, {"policy", "poddisruptionbudgets"},
		{"scheduling.k8s.io", "priorityclasses"}, {"node.k8s.io", "runtimeclasses"},
		{"coordination.k8s.io", "leases"},
		{"admissionregistration.k8s.io", "mutatingwebhookconfigurations"},
		{"admissionregistration.k8s.io", "validatingwebhookconfigurations"}}},
	{"Network", []ref{{"", "services"}, {"discovery.k8s.io", "endpointslices"},
		{"networking.k8s.io", "ingresses"}, {"networking.k8s.io", "ingressclasses"},
		{"networking.k8s.io", "networkpolicies"}}},
	{"Storage", []ref{{"", "persistentvolumeclaims"}, {"", "persistentvolumes"},
		{"storage.k8s.io", "storageclasses"}}},
	{"Access Control", []ref{{"", "serviceaccounts"}, {"rbac.authorization.k8s.io", "roles"},
		{"rbac.authorization.k8s.io", "rolebindings"}, {"rbac.authorization.k8s.io", "clusterroles"},
		{"rbac.authorization.k8s.io", "clusterrolebindings"}}},
}

// SectionCustom and SectionOther are the names of the last two sections.
const (
	SectionCustom = "Custom Resources"
	SectionOther  = "Other"
)

// Discover lists the API resources the server offers and arranges them in
// sections. Partial discovery failures (an unavailable aggregated API, ...)
// are ignored as long as something was found.
func (c *Client) Discover(ctx context.Context) (*Catalog, error) {
	c.Disc.Invalidate()
	lists, err := c.Disc.ServerPreferredResources()
	if err != nil && len(lists) == 0 {
		return nil, err
	}
	if err != nil && !discovery.IsGroupDiscoveryFailedError(err) {
		return nil, err
	}
	custom := c.customGroups(ctx)

	cat := &Catalog{}
	for _, l := range lists {
		gv, perr := schema.ParseGroupVersion(l.GroupVersion)
		if perr != nil {
			continue
		}
		for _, ar := range l.APIResources {
			if strings.Contains(ar.Name, "/") || !slices.Contains(ar.Verbs, "list") {
				continue // subresource, or not listable
			}
			r := Resource{
				Group: gv.Group, Version: gv.Version, Name: ar.Name, Kind: ar.Kind,
				Namespaced: ar.Namespaced, Verbs: ar.Verbs, ShortNames: ar.ShortNames,
			}
			r.Custom = custom[r.ID()]
			cat.All = append(cat.All, r)
		}
	}
	sort.Slice(cat.All, func(i, j int) bool { return cat.All[i].ID() < cat.All[j].ID() })
	cat.Sections = arrange(cat.All)
	return cat, nil
}

// customGroups returns the IDs of resources defined by CRDs. Without
// permission to list CRDs every non-core group is treated as custom by
// arrange's fallback.
func (c *Client) customGroups(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	gvr := schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	l, err := c.Dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil
	}
	for _, it := range l.Items {
		group, _, _ := unstructuredString(it.Object, "spec", "group")
		plural, _, _ := unstructuredString(it.Object, "spec", "names", "plural")
		out[plural+"."+group] = true
	}
	return out
}

// isBuiltinGroup guesses whether a group ships with Kubernetes, for when
// CRDs cannot be listed.
func isBuiltinGroup(g string) bool {
	return g == "" || !strings.Contains(g, ".") || strings.HasSuffix(g, ".k8s.io") && !strings.HasPrefix(g, "gateway.")
}

func arrange(all []Resource) []Section {
	used := map[string]bool{}
	byID := map[string]Resource{}
	anyCustom := false
	for _, r := range all {
		byID[r.ID()] = r
		anyCustom = anyCustom || r.Custom
	}
	var secs []Section
	for _, l := range layout {
		s := Section{Name: l.name}
		for _, rf := range l.refs {
			id := rf.name
			if rf.group != "" {
				id += "." + rf.group
			}
			if r, ok := byID[id]; ok {
				s.Resources = append(s.Resources, r)
				used[id] = true
			}
		}
		if len(s.Resources) > 0 {
			secs = append(secs, s)
		}
	}
	// events.k8s.io duplicates core events: never list it twice.
	used["events.events.k8s.io"] = true

	cr := Section{Name: SectionCustom}
	if r, ok := byID["customresourcedefinitions.apiextensions.k8s.io"]; ok {
		cr.Resources = append(cr.Resources, r)
		used[r.ID()] = true
	}
	groups := map[string][]Resource{}
	other := Section{Name: SectionOther}
	for _, r := range all {
		if used[r.ID()] {
			continue
		}
		custom := r.Custom || (!anyCustom && !isBuiltinGroup(r.Group))
		if custom {
			groups[r.Group] = append(groups[r.Group], r)
		} else {
			other.Resources = append(other.Resources, r)
		}
	}
	names := make([]string, 0, len(groups))
	for g := range groups {
		names = append(names, g)
	}
	sort.Strings(names)
	for _, g := range names {
		rs := groups[g]
		sort.Slice(rs, func(i, j int) bool { return rs[i].Kind < rs[j].Kind })
		cr.Groups = append(cr.Groups, Group{Name: g, Resources: rs})
	}
	if len(cr.Resources) > 0 || len(cr.Groups) > 0 {
		secs = append(secs, cr)
	}
	sort.Slice(other.Resources, func(i, j int) bool { return other.Resources[i].Display() < other.Resources[j].Display() })
	if len(other.Resources) > 0 {
		secs = append(secs, other)
	}
	return secs
}

func unstructuredString(obj map[string]any, path ...string) (string, bool, error) {
	cur := any(obj)
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false, nil
		}
		cur, ok = m[p]
		if !ok {
			return "", false, nil
		}
	}
	s, ok := cur.(string)
	return s, ok, nil
}
