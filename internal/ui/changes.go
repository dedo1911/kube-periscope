package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// changesSection is "What changed?" in the overview of a workload and of its
// pods; none for what has no rollouts.
func changesSection(ctx context.Context, env dashEnv, r kube.Resource, rep *kube.ObjectReport, seen *kube.ConfigTimes) []dashSection {
	// A slow read must not use up the time of the page.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ch, err := env.c.WhatChanged(ctx, r, rep, seen)
	if err != nil {
		return []dashSection{{title: "What changed?", lines: []dashLine{
			{text: styleWarn.Render("! ") + "the rollout history could not be read: " + styleDim.Render(cleanLine(kube.FirstLine(err.Error()))), wrap: true}}}}
	}
	if ch == nil {
		return nil
	}
	return []dashSection{{title: "What changed?", lines: changesLines(env.catalog, ch)}}
}

func changesLines(cat *kube.Catalog, ch *kube.Changes) []dashLine {
	var out []dashLine
	add := func(text string) { out = append(out, dashLine{text: text, wrap: true}) }

	when := "when it was rolled out is not known"
	if !ch.At.IsZero() {
		when = ch.Step + " " + age(ch.At) + " ago"
	}
	s := fmt.Sprintf("Revision %d of %s %s: %s", ch.Current.Number, strings.ToLower(ch.Res.Kind), ch.Name, when)
	if ch.Reused {
		s += styleDim.Render(" (a rollback: an earlier revision is used again)")
	}
	add(s)
	config := func() {
		for _, s := range ch.Stale {
			add(styleWarn.Render("! ") + cleanLine(s))
		}
		if len(ch.Unchecked) > 0 {
			add(styleDim.Render("Could not be checked: " + strings.Join(ch.Unchecked, ", ")))
		}
	}
	prev := ch.Previous
	if prev == nil {
		config()
		return out
	}
	if ch.PodRevision != 0 {
		add(styleWarn.Render("! ") + fmt.Sprintf("This pod is still of revision %d", ch.PodRevision))
	}
	add(styleDim.Render(fmt.Sprintf("Compared with revision %d:", prev.Number)))
	for _, d := range ch.Diff {
		add("· " + cleanLine(d))
	}
	if cause := ch.Current.CauseText(); cause != "" {
		s := "Change cause: " + cleanLine(cause)
		if ch.Current.Cause == prev.Cause {
			s += styleDim.Render(" (the same as before: it may be about an earlier change)")
		}
		add(s)
	}
	if ch.Evidence != "" {
		add(styleWarn.Render("! ") + ch.Evidence)
	}
	config()

	if d := unifiedDiff(prev.Template, ch.Current.Template, 3); len(d) > 0 {
		title := fmt.Sprintf("%s: from revision %d to %d", ch.Name, prev.Number, ch.Current.Number)
		out = append(out, dashLine{text: styleAccent.Render("Show the full diff"), act: func(m *Model) tea.Cmd {
			m.overlay = newDiffView(title, d, nil)
			return nil
		}})
	}
	res := ch.Res
	if r, ok := resourceOfKind(cat, res.Kind); ok {
		res = r
	}
	row := kube.Row{Name: ch.Name, Namespace: ch.Namespace}
	return append(out, dashLine{text: styleAccent.Render("Rollout history / undo…"), act: func(m *Model) tea.Cmd {
		if a := actionByID(m, res, row, "history"); a != nil {
			return m.runAction(*a, res, row)
		}
		return nil
	}})
}
