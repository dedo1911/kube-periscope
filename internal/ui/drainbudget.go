package ui

import (
	"fmt"
	"strings"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// budgetLines is the part of the drain confirmation about PodDisruptionBudgets.
// It only informs: budgets are never bypassed, and they do not make the drain
// need force.
func budgetLines(plan kube.DrainPlan) string {
	if plan.BudgetsUnchecked != "" {
		return "\n\nPodDisruptionBudgets could not be checked (" + plan.BudgetsUnchecked + "); evictions they refuse are retried."
	}
	var lines []string
	if len(plan.BudgetsInvalid) > 0 {
		lines = append(lines, "not checked, unreadable selector: "+strings.Join(plan.BudgetsInvalid, ", "))
	}
	for _, c := range plan.BudgetConflicts {
		lines = append(lines, fmt.Sprintf("%s is in %d budgets (%s): eviction refuses it outright", c.Pod, len(c.Budgets), strings.Join(c.Budgets, ", ")))
	}
	for _, h := range plan.Budgets {
		lines = append(lines, fmt.Sprintf("%s (%s): %s; holds %s (%s)", h.Budget, h.Kind, h.Describe(),
			plural(len(h.Pods), "pod", "pods"), podList(h.Pods)))
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nPodDisruptionBudgets hold some pods back (refused evictions are retried until the drain times out):")
	for i, l := range lines {
		if i == 5 {
			fmt.Fprintf(&b, "\n  … and %d more", len(lines)-i)
			break
		}
		b.WriteString("\n  • " + l)
	}
	return b.String()
}

func podList(pods []string) string {
	if len(pods) <= 3 {
		return strings.Join(pods, ", ")
	}
	return strings.Join(pods[:3], ", ") + fmt.Sprintf(", … %d more", len(pods)-3)
}
