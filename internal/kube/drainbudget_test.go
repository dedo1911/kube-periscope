package kube

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	k8stesting "k8s.io/client-go/testing"
)

func bpod(ns, name string, labels map[string]string, phase corev1.PodPhase, ready bool) corev1.Pod {
	p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: labels}}
	p.Status.Phase = phase
	if ready {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func bpdb(ns, name string, sel *metav1.LabelSelector, mut func(*policyv1.PodDisruptionBudget)) policyv1.PodDisruptionBudget {
	p := policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Generation: 1}}
	p.Spec.Selector = sel
	p.Status.ObservedGeneration = 1
	p.Status.ExpectedPods = 3
	p.Status.CurrentHealthy = 3
	p.Status.DesiredHealthy = 2
	p.Status.DisruptionsAllowed = 1
	if mut != nil {
		mut(&p)
	}
	return p
}

func TestBudgetHolds(t *testing.T) {
	app := map[string]string{"app": "web"}
	appSel := &metav1.LabelSelector{MatchLabels: app}
	two := func() []corev1.Pod {
		return []corev1.Pod{
			bpod("d", "w1", app, corev1.PodRunning, true),
			bpod("d", "w2", app, corev1.PodRunning, true),
		}
	}
	always := policyv1.AlwaysAllow
	tests := []struct {
		name      string
		pods      []corev1.Pod
		pdbs      []policyv1.PodDisruptionBudget
		want      BudgetKind // "" = no hold
		conflicts int
	}{
		{"enough room", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 2 })}, "", 0},
		{"a few at a time", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, nil)}, BudgetSlow, 0},
		{"blocks now", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, BudgetBlocks, 0},
		{"maxUnavailable 0", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
			p.Status.DisruptionsAllowed = 0
			v := intstr.FromInt32(0)
			p.Spec.MaxUnavailable = &v
		})}, BudgetNever, 0},
		{"maxUnavailable 0%", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
			p.Status.DisruptionsAllowed = 0
			v := intstr.FromString("0%")
			p.Spec.MaxUnavailable = &v
		})}, BudgetNever, 0},
		{"minAvailable 100%", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
			p.Status.DisruptionsAllowed = 0
			v := intstr.FromString("100%")
			p.Spec.MinAvailable = &v
		})}, BudgetNever, 0},
		{"minAvailable = expected", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
			p.Status.DisruptionsAllowed = 0
			v := intstr.FromInt32(3)
			p.Spec.MinAvailable = &v
		})}, BudgetNever, 0},
		{"minAvailable below expected only blocks", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
			p.Status.DisruptionsAllowed = 0
			v := intstr.FromInt32(2)
			p.Spec.MinAvailable = &v
		})}, BudgetBlocks, 0},
		{"empty selector matches all", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", &metav1.LabelSelector{}, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, BudgetBlocks, 0},
		{"nil selector matches none", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", nil, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, "", 0},
		{"other namespace", two(), []policyv1.PodDisruptionBudget{bpdb("x", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, "", 0},
		{"stale status", two(), []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Generation = 2; p.Status.DisruptionsAllowed = 2 })}, BudgetStale, 0},
		{"finished and pending skip the budget", []corev1.Pod{
			bpod("d", "done", app, corev1.PodSucceeded, false),
			bpod("d", "failed", app, corev1.PodFailed, false),
			bpod("d", "wait", app, corev1.PodPending, false),
		}, []policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, "", 0},
		{"unready pod goes when the budget is healthy", []corev1.Pod{bpod("d", "w1", app, corev1.PodRunning, false)},
			[]policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0 })}, "", 0},
		{"unready pod blocked when the budget is unhealthy", []corev1.Pod{bpod("d", "w1", app, corev1.PodRunning, false)},
			[]policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 0; p.Status.CurrentHealthy = 1 })}, BudgetBlocks, 0},
		{"unready pod with AlwaysAllow", []corev1.Pod{bpod("d", "w1", app, corev1.PodRunning, false)},
			[]policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) {
				p.Status.DisruptionsAllowed = 0
				p.Status.CurrentHealthy = 0
				p.Spec.UnhealthyPodEvictionPolicy = &always
			})}, "", 0},
		{"conflict comes before the unready bypass", []corev1.Pod{bpod("d", "w1", app, corev1.PodRunning, false)}, []policyv1.PodDisruptionBudget{
			bpdb("d", "a", appSel, nil), bpdb("d", "b", appSel, nil),
		}, "", 1},
		{"unready bypass comes before the stale check", []corev1.Pod{bpod("d", "w1", app, corev1.PodRunning, false)},
			[]policyv1.PodDisruptionBudget{bpdb("d", "p", appSel, func(p *policyv1.PodDisruptionBudget) { p.Generation = 2 })}, "", 0},
		{"two budgets refuse the pod", two(), []policyv1.PodDisruptionBudget{
			bpdb("d", "a", appSel, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 5 }),
			bpdb("d", "b", &metav1.LabelSelector{}, func(p *policyv1.PodDisruptionBudget) { p.Status.DisruptionsAllowed = 5 }),
		}, "", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			holds, conflicts, _ := budgetHolds(tt.pods, tt.pdbs)
			if len(conflicts) != tt.conflicts {
				t.Errorf("conflicts = %v, want %d", conflicts, tt.conflicts)
			}
			if tt.want == "" {
				if len(holds) != 0 {
					t.Errorf("holds = %v, want none", holds)
				}
				return
			}
			if len(holds) != 1 || holds[0].Kind != tt.want {
				t.Errorf("holds = %+v, want one of kind %q", holds, tt.want)
			}
		})
	}
}

func TestPlanDrainBudgets(t *testing.T) {
	objs := append(drainFixture(), &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", Generation: 1},
		Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{}},
		Status:     policyv1.PodDisruptionBudgetStatus{ObservedGeneration: 1, ExpectedPods: 2, CurrentHealthy: 2, DesiredHealthy: 2},
	})
	c, _ := typedClient(false, objs...)
	plan, err := c.PlanDrain(context.Background(), "n1", DrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// The fixture pods have no Ready condition and the budget is healthy, so
	// they are unready and may go: nothing is held, and nothing is a problem.
	if plan.BudgetsUnchecked != "" || len(plan.Problems) != 0 {
		t.Errorf("plan = %+v", plan)
	}
	// Ready pods are held by a budget with no room.
	for _, o := range objs {
		if p, ok := o.(*corev1.Pod); ok {
			p.Status.Phase = corev1.PodRunning
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
	}
	c, _ = typedClient(false, objs...)
	plan, _ = c.PlanDrain(context.Background(), "n1", DrainOptions{})
	if len(plan.Budgets) != 1 || plan.Budgets[0].Kind != BudgetBlocks || len(plan.Budgets[0].Pods) != 2 {
		t.Errorf("budgets = %+v", plan.Budgets)
	}
	if len(plan.Problems) != 0 {
		t.Errorf("a budget must not be a problem: %v", plan.Problems)
	}
}

func TestPlanDrainBudgetsForbidden(t *testing.T) {
	c, cs := typedClient(false, drainFixture()...)
	cs.PrependReactor("list", "poddisruptionbudgets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "policy", Resource: "poddisruptionbudgets"}, "", errors.New("no access"))
	})
	plan, err := c.PlanDrain(context.Background(), "n1", DrainOptions{})
	if err != nil || len(plan.Evict) != 2 {
		t.Fatalf("the drain must still plan: %v %+v", err, plan)
	}
	if !strings.Contains(plan.BudgetsUnchecked, "forbidden") {
		t.Errorf("unchecked = %q", plan.BudgetsUnchecked)
	}
}

func TestBudgetInvalidSelector(t *testing.T) {
	bad := &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Nope"}}}
	holds, _, invalid := budgetHolds([]corev1.Pod{bpod("d", "w1", nil, corev1.PodRunning, true)}, []policyv1.PodDisruptionBudget{bpdb("d", "broken", bad, nil)})
	if len(holds) != 0 || len(invalid) != 1 || invalid[0] != "d/broken" {
		t.Errorf("holds=%v invalid=%v", holds, invalid)
	}
}

func TestPlanDrainBudgetsCoverProblemPods(t *testing.T) {
	lonely := pod("default", "lonely", "n1", nil, func(p *corev1.Pod) {
		p.Labels = map[string]string{"app": "solo"}
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	})
	objs := []runtime.Object{lonely, &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "solo", Generation: 1},
		Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "solo"}}},
		Status:     policyv1.PodDisruptionBudgetStatus{ObservedGeneration: 1, ExpectedPods: 1, CurrentHealthy: 1, DesiredHealthy: 1},
	}}
	c, _ := typedClient(false, objs...)
	plan, err := c.PlanDrain(context.Background(), "n1", DrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Problems) != 1 || len(plan.Evict) != 0 {
		t.Fatalf("evict/problems changed: %+v", plan)
	}
	if len(plan.Budgets) != 1 || plan.Budgets[0].Pods[0] != "default/lonely" {
		t.Errorf("the problem pod's budget is missing: %+v", plan.Budgets)
	}
}
