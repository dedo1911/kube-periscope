package ui

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// fail8ban: targets (the ban list enforced for a group of pods: mode, size,
// protection, last apply, where the bans come from), sources (feeds, GeoIP
// rules, honeypots), detections (jails, scenarios), log inputs, notifiers,
// and any of its objects that is not ready.

const fail8banGroup = "fail8ban.io"

// humanCount formats big address counts: 398455072 → 398.5M.
func humanCount(s string) string {
	n, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return s
	}
	for _, u := range []struct {
		v float64
		s string
	}{{1e9, "G"}, {1e6, "M"}, {1e3, "k"}} {
		if n >= u.v {
			return fmt.Sprintf("%.1f%s", n/u.v, u.s)
		}
	}
	return fmt.Sprintf("%.0f", n)
}

func f8bList(ctx context.Context, env dashEnv, kind string) (kube.Resource, []unstructured.Unstructured) {
	r, ok := findKind(env.catalog, fail8banGroup, kind)
	if !ok {
		return r, nil
	}
	items, _ := env.c.List(ctx, r, env.ns)
	sort.Slice(items, func(i, j int) bool { return nsName(items[i]) < nsName(items[j]) })
	return r, items
}

func readyCond(o map[string]any) (string, string, string) {
	st, reason, msg, _ := kube.Condition(o, "Ready")
	return st, reason, msg
}

func loadFail8ban(ctx context.Context, env dashEnv) ([]dashSection, error) {
	if len(resourcesOfGroup(env.catalog, fail8banGroup)) == 0 {
		return nil, fmt.Errorf("fail8ban CRDs not found")
	}
	now := time.Now()
	attention := dashSection{title: "Needs attention"}
	warn := func(text string, act func(m *Model) tea.Cmd) {
		attention.lines = append(attention.lines, dashLine{text: styleErr.Render("✗ ") + text, act: act})
	}

	// Targets.
	tR, targets := f8bList(ctx, env, "Target")
	tSec := dashSection{title: "Targets · mode, prefixes enforced, last apply, protection"}
	for _, t := range targets {
		act := openObject(tR, t.GetNamespace(), t.GetName())
		mode := str(t.Object, "status", "mode")
		if mode == "" {
			mode = str(t.Object, "spec", "mode")
		}
		st, reason, msg := readyCond(t.Object)
		modeS := styleOK.Render(fmt.Sprintf("%-7s", mode))
		if mode != "Live" {
			modeS = styleWarn.Render(fmt.Sprintf("%-7s", mode))
		}
		prefixes := i64(t.Object, "status", "candidate", "prefixes")
		last := mapAt(t.Object, "status", "lastApply")
		lastS := "-"
		if last != nil {
			lastS = str(last, "outcome") + " " + agoOr(tsAt(last, "time"), "")
		}
		prot := styleDim.Render("protection ok")
		if tripped, _, _ := unstructured.NestedBool(t.Object, "status", "breaker", "tripped"); tripped {
			prot = styleErr.Render("protection STOPPED writes")
			warn(fmt.Sprintf("target %s: %s", t.GetName(), str(t.Object, "status", "breaker", "reason")), act)
		} else if at := tsAt(t.Object, "status", "breaker", "trippedAt"); !at.IsZero() {
			prot = styleDim.Render("protection ok, last stop " + agoOr(at, ""))
		}
		if pa := mapAt(t.Object, "status", "pendingApproval"); pa != nil {
			prot = styleWarn.Render("waiting for approval")
			warn(fmt.Sprintf("target %s waits for approval since %s: %s", t.GetName(), agoOr(tsAt(pa, "since"), ""), str(pa, "reason")), act)
		}
		if st != "True" {
			warn(fmt.Sprintf("target %s not ready: %s %s", t.GetName(), reason, msg), act)
		}
		tSec.lines = append(tSec.lines, dashLine{
			text: fmt.Sprintf("%s %-30s %s %8d prefixes  %-26s %s", readyMark(st), trunc(nsName(t), 30), modeS, prefixes, trunc(lastS, 26), prot),
			act:  act,
		})
		srcs := mapsAt(t.Object, "status", "candidate", "sources")
		sort.Slice(srcs, func(i, j int) bool { return i64(srcs[i], "prefixes") > i64(srcs[j], "prefixes") })
		var parts []string
		for _, s := range srcs {
			parts = append(parts, fmt.Sprintf("%s %d (%s addr)", str(s, "source"), i64(s, "prefixes"), humanCount(str(s, "addresses"))))
		}
		if len(parts) > 0 {
			tSec.lines = append(tSec.lines, dashLine{text: "    " + styleDim.Render(trunc(strings.Join(parts, " · "), 200)), act: act})
		}
		if nb := mapAt(t.Object, "status", "neverBanRemoved"); nb != nil && i64(nb, "prefixes") > 0 {
			var kinds []string
			for _, k := range mapsAt(nb, "kinds") {
				kinds = append(kinds, fmt.Sprintf("%s %d", str(k, "kind"), i64(k, "prefixes")))
			}
			tSec.lines = append(tSec.lines, dashLine{text: "    " + styleDim.Render(fmt.Sprintf("never banned (removed): %d prefixes · %s",
				i64(nb, "prefixes"), strings.Join(kinds, ", "))), act: act})
		}
	}

	// Sources.
	srcSec := dashSection{title: "Sources · prefixes, last success, failures"}
	fR, feeds := f8bList(ctx, env, "Feed")
	for _, f := range feeds {
		act := openObject(fR, f.GetNamespace(), f.GetName())
		st, _, msg := readyCond(f.Object)
		stale, _, _ := unstructured.NestedBool(f.Object, "status", "stale")
		failures := i64(f.Object, "status", "failures")
		note := ""
		if stale {
			note = styleErr.Render("stale")
			warn("feed "+f.GetName()+" is stale", act)
		}
		if failures > 0 {
			note += styleWarn.Render(fmt.Sprintf(" %d failures", failures))
		}
		if st != "True" {
			warn("feed "+f.GetName()+": "+msg, act)
		}
		srcSec.lines = append(srcSec.lines, dashLine{
			text: fmt.Sprintf("%s %-12s %-32s %8d prefixes  success %-10s %s", readyMark(st), "Feed", trunc(f.GetName(), 32),
				i64(f.Object, "status", "prefixes"), agoOr(tsAt(f.Object, "status", "lastSuccess"), "never"), note),
			act: act,
		})
	}
	gR, geos := f8bList(ctx, env, "GeoRule")
	for _, g := range geos {
		st, _, msg := readyCond(g.Object)
		act := openObject(gR, g.GetNamespace(), g.GetName())
		if st != "True" {
			warn("GeoIP rule "+g.GetName()+": "+msg, act)
		}
		srcSec.lines = append(srcSec.lines, dashLine{
			text: fmt.Sprintf("%s %-12s %-32s %8d prefixes", readyMark(st), "GeoRule", trunc(g.GetName(), 32), i64(g.Object, "status", "prefixes")),
			act:  act,
		})
	}
	kR, krawls := f8bList(ctx, env, "KrawlSource")
	for _, k := range krawls {
		st, _, msg := readyCond(k.Object)
		act := openObject(kR, k.GetNamespace(), k.GetName())
		if st != "True" {
			warn("Krawl source "+k.GetName()+": "+msg, act)
		}
		note := ""
		if f := i64(k.Object, "status", "failures"); f > 0 {
			note = styleWarn.Render(fmt.Sprintf("%d failures", f))
		}
		srcSec.lines = append(srcSec.lines, dashLine{
			text: fmt.Sprintf("%s %-12s %-32s %8d addresses polled %-10s %s", readyMark(st), "KrawlSource", trunc(k.GetName(), 32),
				i64(k.Object, "status", "addresses"), agoOr(tsAt(k.Object, "status", "lastPoll"), "never"), note),
			act: act,
		})
	}

	// Detections.
	detSec := dashSection{title: "Detections · lines read, matches, bans (dry-run bans), last activity"}
	for _, kind := range []string{"Jail", "Scenario"} {
		r, items := f8bList(ctx, env, kind)
		for _, it := range items {
			st, _, msg := readyCond(it.Object)
			act := openObject(r, it.GetNamespace(), it.GetName())
			if st != "True" {
				warn(strings.ToLower(kind)+" "+it.GetName()+": "+msg, act)
			}
			hits := fmt.Sprintf("%d matches", i64(it.Object, "status", "matches"))
			if kind == "Scenario" {
				hits = fmt.Sprintf("%d filtered", i64(it.Object, "status", "filtered"))
			}
			bans := i64(it.Object, "status", "bans")
			bansS := fmt.Sprintf("%3d bans", bans)
			if bans > 0 {
				bansS = styleWarn.Render(bansS)
			}
			detSec.lines = append(detSec.lines, dashLine{
				text: fmt.Sprintf("%s %-9s %-30s %9d lines  %-15s %s (%d)  %s", readyMark(st), kind, trunc(it.GetName(), 30),
					i64(it.Object, "status", "lines"), hits, bansS, i64(it.Object, "status", "dryRunBans"),
					styleDim.Render(agoOr(tsAt(it.Object, "status", "lastActivity"), "no activity"))),
				act: act,
			})
		}
	}

	// Log inputs.
	inSec := dashSection{title: "Log inputs · received, parsed, invalid, dropped, last line"}
	lR, inputs := f8bList(ctx, env, "LogInput")
	for _, in := range inputs {
		st, _, msg := readyCond(in.Object)
		act := openObject(lR, in.GetNamespace(), in.GetName())
		dropped := i64(in.Object, "status", "dropped")
		if st != "True" {
			warn("log input "+in.GetName()+": "+msg, act)
		}
		if dropped > 0 {
			warn(fmt.Sprintf("log input %s dropped %d lines", in.GetName(), dropped), act)
		}
		lastLine := tsAt(in.Object, "status", "lastLineTime")
		quiet := ""
		if !lastLine.IsZero() && now.Sub(lastLine) > 24*time.Hour {
			quiet = styleWarn.Render("  quiet for " + age(lastLine))
		}
		inSec.lines = append(inSec.lines, dashLine{
			text: fmt.Sprintf("%s %-30s %9d recv %9d parsed %6d invalid %s  last %s%s", readyMark(st), trunc(in.GetName(), 30),
				i64(in.Object, "status", "received"), i64(in.Object, "status", "parsed"), i64(in.Object, "status", "invalid"),
				okBad(dropped == 0, fmt.Sprintf("%d dropped", dropped)), agoOr(lastLine, "never"), quiet),
			act: act,
		})
	}

	// Notifiers.
	nSec := dashSection{title: "Notifiers"}
	nR, notifiers := f8bList(ctx, env, "Notifier")
	for _, n := range notifiers {
		st, _, _ := readyCond(n.Object)
		act := openObject(nR, n.GetNamespace(), n.GetName())
		lastErr := str(n.Object, "status", "lastError")
		if lastErr != "" {
			warn("notifier "+n.GetName()+": "+lastErr, act)
		}
		nSec.lines = append(nSec.lines, dashLine{
			text: fmt.Sprintf("%s %-30s %d waiting  %d dropped  %d failed attempts  last %s %s", readyMark(st), trunc(n.GetName(), 30),
				i64(n.Object, "status", "waiting"), i64(n.Object, "status", "dropped"), i64(n.Object, "status", "failedAttempts"),
				agoOr(tsAt(n.Object, "status", "lastMessage", "time"), "never"), styleErr.Render(trunc(lastErr, 60))),
			act: act,
		})
	}

	// Everything else: not ready.
	shown := map[string]bool{"Target": true, "Feed": true, "GeoRule": true, "KrawlSource": true, "Jail": true, "Scenario": true, "LogInput": true, "Notifier": true}
	other := dashSection{title: "Other objects · count by kind"}
	var counts []string
	for _, r := range resourcesOfGroup(env.catalog, fail8banGroup) {
		if shown[r.Kind] {
			continue
		}
		items, err := env.c.List(ctx, r, env.ns)
		if err != nil || len(items) == 0 {
			continue
		}
		counts = append(counts, fmt.Sprintf("%s %d", r.Kind, len(items)))
		for _, it := range items {
			if st, reason, msg, found := kube.Condition(it.Object, "Ready"); found && st != "True" {
				warn(fmt.Sprintf("%s %s: %s %s", r.Kind, it.GetName(), reason, msg), openObject(r, it.GetNamespace(), it.GetName()))
			}
		}
	}
	if len(counts) > 0 {
		other.lines = append(other.lines, dashLine{text: styleDim.Render(trunc(strings.Join(counts, " · "), 200))})
	}

	live := 0
	for _, t := range targets {
		if str(t.Object, "status", "mode") == "Live" {
			live++
		}
	}
	sum := dashSection{title: "fail8ban", lines: []dashLine{{text: fmt.Sprintf("%d targets (%d live)   %d sources   %d detections   %s",
		len(targets), live, len(feeds)+len(geos)+len(krawls), len(detSec.lines),
		okBad(len(attention.lines) == 0, fmt.Sprintf("%d need attention", len(attention.lines))))}}}
	return []dashSection{sum, attention, tSec, srcSec, detSec, inSec, nSec, other}, nil
}
