package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// GitHub Actions Runner Controller (gha-runner-scale-set): scale sets, their
// listeners and the ephemeral runners with the job each one is running.

const arcGroup = "actions.github.com"

const arcScaleSetLabel = "actions.github.com/scale-set-name"

func loadARC(ctx context.Context, env dashEnv) ([]dashSection, error) {
	setR, ok := findKind(env.catalog, arcGroup, "AutoscalingRunnerSet")
	if !ok {
		return nil, fmt.Errorf("Actions Runner Controller CRDs not found")
	}
	sets, err := env.c.List(ctx, setR, env.ns)
	if err != nil {
		return nil, err
	}
	runR, hasRunners := findKind(env.catalog, arcGroup, "EphemeralRunner")
	var runners []unstructured.Unstructured
	if hasRunners {
		runners, _ = env.c.List(ctx, runR, env.ns)
	}
	listeners := map[string]unstructured.Unstructured{}
	if lR, ok := findKind(env.catalog, arcGroup, "AutoscalingListener"); ok {
		ls, _ := env.c.List(ctx, lR, "")
		for _, l := range ls {
			ns := str(l.Object, "spec", "autoscalingRunnerSetNamespace")
			name := str(l.Object, "spec", "autoscalingRunnerSetName")
			listeners[ns+"/"+name] = l
		}
	}

	type counts struct{ running, pending, failed, busy int }
	per := map[string]*counts{}
	failed := dashSection{title: "Failed runners"}
	jobs := dashSection{title: "Runners · job, repository, workflow"}
	sort.Slice(runners, func(i, j int) bool {
		return runners[i].GetCreationTimestamp().Time.Before(runners[j].GetCreationTimestamp().Time)
	})
	for _, r := range runners {
		key := r.GetNamespace() + "/" + r.GetLabels()[arcScaleSetLabel]
		c := per[key]
		if c == nil {
			c = &counts{}
			per[key] = c
		}
		phase := str(r.Object, "status", "phase")
		job := str(r.Object, "status", "jobDisplayName")
		act := openObject(runR, r.GetNamespace(), r.GetName())
		switch phase {
		case "Running":
			c.running++
		case "Failed":
			c.failed++
			msg := str(r.Object, "status", "message")
			if msg == "" {
				msg = str(r.Object, "status", "reason")
			}
			failed.lines = append(failed.lines, dashLine{text: fmt.Sprintf("%s %-45s %s", styleErr.Render("✗"), trunc(nsName(r), 45),
				styleErr.Render(trunc(msg, 100))), act: act})
		default:
			c.pending++
		}
		if job != "" {
			c.busy++
		}
		st := styleWarn
		switch phase {
		case "Running":
			st = styleOK
		case "Failed":
			st = styleErr
		}
		what := styleDim.Render("idle, waiting for a job")
		if job != "" {
			ref := str(r.Object, "status", "jobWorkflowRef")
			if i := strings.Index(ref, ".github/workflows/"); i >= 0 {
				ref = ref[i+len(".github/workflows/"):]
			}
			what = fmt.Sprintf("%-28s %s", trunc(job, 28), styleDim.Render(trunc(str(r.Object, "status", "jobRepositoryName")+"  "+ref, 70)))
		}
		jobs.lines = append(jobs.lines, dashLine{
			text: fmt.Sprintf("%s %-35s %5s  %s", st.Render(fmt.Sprintf("%-8s", phase)), trunc(r.GetName(), 35),
				age(r.GetCreationTimestamp().Time), what),
			act: act,
		})
	}

	setSec := dashSection{title: fmt.Sprintf("Scale sets · %d · min–max, runners, busy", len(sets))}
	for _, s := range sets {
		key := s.GetNamespace() + "/" + str(s.Object, "spec", "runnerScaleSetName")
		if str(s.Object, "spec", "runnerScaleSetName") == "" {
			key = s.GetNamespace() + "/" + s.GetName()
		}
		c := per[key]
		if c == nil {
			c = &counts{}
		}
		minR, _, _ := unstructured.NestedInt64(s.Object, "spec", "minRunners")
		maxR, hasMax, _ := unstructured.NestedInt64(s.Object, "spec", "maxRunners")
		maxS := "∞"
		if hasMax {
			maxS = fmt.Sprint(maxR)
		}
		phase := str(s.Object, "status", "phase")
		url := strings.TrimPrefix(str(s.Object, "spec", "githubConfigUrl"), "https://github.com/")
		lst := styleErr.Render("no listener")
		if _, ok := listeners[s.GetNamespace()+"/"+s.GetName()]; ok {
			lst = styleDim.Render("listener ok")
		}
		healthy := (phase == "" || phase == "Running") && c.failed == 0
		text := fmt.Sprintf("%s %-35s %-30s %3d–%-3s %2d running", okBad(healthy, map[bool]string{true: "✓", false: "✗"}[healthy]),
			trunc(nsName(s), 35), trunc(url, 30), minR, maxS, c.running)
		if c.pending > 0 {
			text += styleWarn.Render(fmt.Sprintf(" %d pending", c.pending))
		}
		if c.failed > 0 {
			text += styleErr.Render(fmt.Sprintf(" %d failed", c.failed))
		}
		text += fmt.Sprintf("  %d busy  %s", c.busy, lst)
		if phase != "" && phase != "Running" {
			text += "  " + styleWarn.Render(phase)
		}
		setSec.lines = append(setSec.lines, dashLine{text: text, act: openObject(setR, s.GetNamespace(), s.GetName())})
	}
	return []dashSection{setSec, failed, jobs}, nil
}
