package kube

import (
	"context"
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// BudgetKind says how a PodDisruptionBudget slows a drain down.
type BudgetKind string

const (
	// BudgetBlocks: no disruption is allowed right now, so its pods are
	// refused until the budget frees up.
	BudgetBlocks BudgetKind = "blocks now"
	// BudgetSlow: some disruptions are allowed, but fewer than the pods of
	// this drain it covers, so they leave in turns.
	BudgetSlow BudgetKind = "a few at a time"
	// BudgetNever: its rule can never allow an eviction (maxUnavailable 0,
	// minAvailable 100% or as many as the pods expected).
	BudgetNever BudgetKind = "never frees itself"
	// BudgetStale: its status is behind its spec, so evictions are refused
	// until the disruption controller catches up.
	BudgetStale BudgetKind = "status not up to date"
)

// BudgetHold is a PodDisruptionBudget that holds back pods of a drain.
type BudgetHold struct {
	Budget  string // "namespace/name"
	Kind    BudgetKind
	Pods    []string // "namespace/pod" of this drain it holds back
	Allowed int32    // status.disruptionsAllowed
}

// BudgetConflict is a pod covered by more than one PodDisruptionBudget: the
// Eviction API refuses it outright, whatever the budgets allow.
type BudgetConflict struct {
	Pod     string   // "namespace/pod"
	Budgets []string // "namespace/name"
}

// planBudgets lists the PodDisruptionBudgets of the cluster once. It is
// best effort: a refused list must not stop the drain.
func (c *Client) planBudgets(ctx context.Context, pods []corev1.Pod, plan *DrainPlan) {
	l, err := c.Core.PolicyV1().PodDisruptionBudgets("").List(ctx, metav1.ListOptions{})
	if err != nil {
		plan.BudgetsUnchecked = FirstLine(err.Error())
		return
	}
	plan.Budgets, plan.BudgetConflicts, plan.BudgetsInvalid = budgetHolds(pods, l.Items)
}

// budgetHolds works out which PodDisruptionBudgets hold back which of pods,
// following the rules of the Eviction API: finished and pending pods skip the
// budget, a pod with several budgets is refused, and an unready pod may skip
// its budget depending on unhealthyPodEvictionPolicy.
func budgetHolds(pods []corev1.Pod, pdbs []policyv1.PodDisruptionBudget) ([]BudgetHold, []BudgetConflict, []string) {
	invalid := map[string]bool{}
	byPDB := map[int][]corev1.Pod{}
	var conflicts []BudgetConflict
	for _, p := range pods {
		switch p.Status.Phase {
		case corev1.PodSucceeded, corev1.PodFailed, corev1.PodPending:
			continue // evicted without looking at the budget
		}
		var hit []int
		for i := range pdbs {
			if pdbs[i].Namespace != p.Namespace || pdbs[i].Spec.Selector == nil {
				continue // a nil selector matches no pod
			}
			sel, err := metav1.LabelSelectorAsSelector(pdbs[i].Spec.Selector) // empty matches all
			if err != nil {
				invalid[pdbs[i].Namespace+"/"+pdbs[i].Name] = true
				continue
			}
			if !sel.Matches(labels.Set(p.Labels)) {
				continue
			}
			hit = append(hit, i)
		}
		switch len(hit) {
		case 0:
		case 1:
			byPDB[hit[0]] = append(byPDB[hit[0]], p)
		default:
			cf := BudgetConflict{Pod: p.Namespace + "/" + p.Name}
			for _, i := range hit {
				cf.Budgets = append(cf.Budgets, pdbs[i].Namespace+"/"+pdbs[i].Name)
			}
			sort.Strings(cf.Budgets)
			conflicts = append(conflicts, cf)
		}
	}
	sort.Slice(conflicts, func(i, j int) bool { return conflicts[i].Pod < conflicts[j].Pod })

	var holds []BudgetHold
	for i, covered := range byPDB {
		pdb := &pdbs[i]
		var guarded []string
		for _, p := range covered {
			if !podReady(&p) && unreadyMayGo(pdb) {
				continue
			}
			guarded = append(guarded, p.Namespace+"/"+p.Name)
		}
		if len(guarded) == 0 {
			continue
		}
		sort.Strings(guarded)
		h := BudgetHold{Budget: pdb.Namespace + "/" + pdb.Name, Pods: guarded, Allowed: pdb.Status.DisruptionsAllowed}
		switch {
		case pdb.Status.ObservedGeneration < pdb.Generation:
			h.Kind = BudgetStale
		case pdb.Status.DisruptionsAllowed <= 0 && budgetNeverFrees(pdb):
			h.Kind = BudgetNever
		case pdb.Status.DisruptionsAllowed <= 0:
			h.Kind = BudgetBlocks
		case int(pdb.Status.DisruptionsAllowed) < len(guarded):
			h.Kind = BudgetSlow
		default:
			continue
		}
		holds = append(holds, h)
	}
	sort.Slice(holds, func(i, j int) bool { return holds[i].Budget < holds[j].Budget })
	var bad []string
	for k := range invalid {
		bad = append(bad, k)
	}
	sort.Strings(bad)
	return holds, conflicts, bad
}

// unreadyMayGo tells if an unready pod can be evicted without using the
// budget: always with AlwaysAllow, and with the default IfHealthyBudget only
// when the application is healthy enough on its own.
func unreadyMayGo(pdb *policyv1.PodDisruptionBudget) bool {
	if pol := pdb.Spec.UnhealthyPodEvictionPolicy; pol != nil && *pol == policyv1.AlwaysAllow {
		return true
	}
	return pdb.Status.CurrentHealthy >= pdb.Status.DesiredHealthy && pdb.Status.DesiredHealthy > 0
}

// budgetNeverFrees tells if the rule of pdb cannot allow any eviction, however
// healthy the pods are.
func budgetNeverFrees(pdb *policyv1.PodDisruptionBudget) bool {
	expected := int(pdb.Status.ExpectedPods)
	if v := pdb.Spec.MaxUnavailable; v != nil {
		if v.Type == intstr.Int {
			return v.IntValue() <= 0
		}
		n, err := intstr.GetScaledValueFromIntOrPercent(v, expected, true)
		return err == nil && expected > 0 && n <= 0
	}
	if v := pdb.Spec.MinAvailable; v != nil && expected > 0 {
		n, err := intstr.GetScaledValueFromIntOrPercent(v, expected, true)
		return err == nil && n >= expected
	}
	return false
}

// Describe gives a short reason for a hold, for the confirmation message.
func (h BudgetHold) Describe() string {
	switch h.Kind {
	case BudgetStale:
		return "its status is not up to date, so evictions are refused for now"
	case BudgetNever:
		return "its rule never allows an eviction (a drain cannot finish these pods)"
	case BudgetBlocks:
		return "0 disruptions allowed right now"
	}
	return fmt.Sprintf("%d allowed at a time for %d pods, so the drain takes longer", h.Allowed, len(h.Pods))
}
