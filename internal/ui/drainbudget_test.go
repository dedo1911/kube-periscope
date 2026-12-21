package ui

import (
	"strings"
	"testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestDrainMessageBudgets(t *testing.T) {
	plan := kube.DrainPlan{
		Evict: []string{"d/w1", "d/w2"},
		Budgets: []kube.BudgetHold{
			{Budget: "d/web", Kind: kube.BudgetBlocks, Pods: []string{"d/w1", "d/w2"}},
			{Budget: "d/db", Kind: kube.BudgetNever, Pods: []string{"d/db-0"}},
		},
		BudgetConflicts: []kube.BudgetConflict{{Pod: "d/x", Budgets: []string{"d/a", "d/b"}}},
	}
	msg := drainMessage("n1", plan)
	for _, want := range []string{"d/web (blocks now)", "d/db (never frees itself)", "d/x is in 2 budgets"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	if drainYes(plan) != "Drain" {
		t.Error("budgets must not turn the drain into a forced one")
	}
	for i := 0; i < 10; i++ {
		plan.Budgets = append(plan.Budgets, kube.BudgetHold{Budget: "d/b", Kind: kube.BudgetSlow, Pods: []string{"d/p"}})
	}
	if msg := drainMessage("n1", plan); !strings.Contains(msg, "… and 8 more") {
		t.Errorf("not bounded:\n%s", msg)
	}
	if msg := drainMessage("n1", kube.DrainPlan{BudgetsInvalid: []string{"d/broken"}}); !strings.Contains(msg, "not checked, unreadable selector: d/broken") {
		t.Errorf("invalid selector not shown:\n%s", msg)
	}
	msg = drainMessage("n1", kube.DrainPlan{BudgetsUnchecked: "forbidden"})
	if !strings.Contains(msg, "could not be checked (forbidden)") {
		t.Errorf("unchecked message:\n%s", msg)
	}
	if msg := drainMessage("n1", kube.DrainPlan{}); strings.Contains(msg, "hold some pods") || strings.Contains(msg, "could not") {
		t.Errorf("noise without budgets:\n%s", msg)
	}
}
