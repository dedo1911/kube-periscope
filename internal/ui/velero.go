package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Velero: storage locations, schedules (and whether one missed its run),
// backups and restores that failed, data movers and repositories.

const veleroGroup = "velero.io"

func tsAt(o map[string]any, path ...string) time.Time {
	t, _ := time.Parse(time.RFC3339, str(o, path...))
	return t
}

func agoOr(t time.Time, none string) string {
	if t.IsZero() {
		return none
	}
	return age(t) + " ago"
}

func veleroList(ctx context.Context, env dashEnv, kind string) (kube.Resource, []unstructured.Unstructured) {
	r, ok := findKind(env.catalog, veleroGroup, kind)
	if !ok {
		return r, nil
	}
	items, _ := env.c.List(ctx, r, env.ns)
	return r, items
}

// scheduleOverdue tells whether a schedule missed its last run: the cron's
// last time is more than grace after the last backup.
func scheduleOverdue(cron string, last, now time.Time, grace time.Duration) (bool, time.Time) {
	c, err := parseCron(cron)
	if err != nil {
		return false, time.Time{}
	}
	prev := c.prev(now, last)
	if prev.IsZero() || now.Sub(prev) < grace {
		return false, prev
	}
	return last.IsZero() || last.Before(prev.Add(-time.Minute)), prev
}

func loadVelero(ctx context.Context, env dashEnv) ([]dashSection, error) {
	if _, ok := findKind(env.catalog, veleroGroup, "Backup"); !ok {
		return nil, fmt.Errorf("Velero CRDs not found")
	}
	now := time.Now()
	problems := dashSection{title: "Problems"}
	problem := func(text string, act func(m *Model) tea.Cmd) {
		problems.lines = append(problems.lines, dashLine{text: styleErr.Render("✗ ") + text, act: act})
	}

	// Storage locations.
	locs := dashSection{title: "Storage locations"}
	for _, kind := range []string{"BackupStorageLocation", "VolumeSnapshotLocation"} {
		r, items := veleroList(ctx, env, kind)
		for _, it := range items {
			phase := str(it.Object, "status", "phase")
			where := str(it.Object, "spec", "objectStorage", "bucket")
			if url := str(it.Object, "spec", "config", "s3Url"); url != "" {
				where = url + "/" + where
			}
			def := ""
			if d, _, _ := unstructured.NestedBool(it.Object, "spec", "default"); d {
				def = styleDim.Render(" default")
			}
			ok := phase == "Available" || kind == "VolumeSnapshotLocation" && phase == ""
			act := openObject(r, it.GetNamespace(), it.GetName())
			text := fmt.Sprintf("%-23s %-20s %-10s %s  %s%s", kind, trunc(it.GetName(), 20), trunc(str(it.Object, "spec", "provider"), 10),
				okBad(ok, fmt.Sprintf("%-11s", orDash(phase))), styleDim.Render(trunc(where, 50)), def)
			if kind == "BackupStorageLocation" {
				text += styleDim.Render("  validated " + agoOr(tsAt(it.Object, "status", "lastValidationTime"), "never"))
			}
			locs.lines = append(locs.lines, dashLine{text: text, act: act})
			if !ok {
				problem(fmt.Sprintf("%s %s is %s: %s", kind, it.GetName(), orDash(phase), str(it.Object, "status", "message")), act)
			}
		}
	}

	// Schedules.
	schedR, scheds := veleroList(ctx, env, "Schedule")
	sort.Slice(scheds, func(i, j int) bool { return scheds[i].GetName() < scheds[j].GetName() })
	schedSec := dashSection{title: "Schedules · cron (UTC), last backup, retention · B on a schedule: backup now"}
	overdueN := 0
	for _, s := range scheds {
		cron := str(s.Object, "spec", "schedule")
		last := tsAt(s.Object, "status", "lastBackup")
		paused, _, _ := unstructured.NestedBool(s.Object, "spec", "paused")
		phase := str(s.Object, "status", "phase")
		act := openObject(schedR, s.GetNamespace(), s.GetName())
		state := styleOK.Render("✓")
		note := ""
		switch {
		case paused:
			state, note = styleWarn.Render("‖"), styleWarn.Render("paused")
		case phase != "" && phase != "Enabled":
			state, note = styleErr.Render("✗"), styleErr.Render(phase+": "+strings.Join(strs(s.Object, "status", "validationErrors"), "; "))
			problem("schedule "+s.GetName()+" is "+phase, act)
		default:
			if late, prev := scheduleOverdue(cron, last, now, 30*time.Minute); late {
				overdueN++
				state, note = styleErr.Render("✗"), styleErr.Render("missed the run of "+agoOr(prev, ""))
				problem(fmt.Sprintf("schedule %s missed its run of %s (last backup %s)", s.GetName(), agoOr(prev, ""), agoOr(last, "never")), act)
			}
		}
		ns := strings.Join(strs(s.Object, "spec", "template", "includedNamespaces"), ",")
		if ns == "" || ns == "*" {
			ns = "all namespaces"
		}
		schedSec.lines = append(schedSec.lines, dashLine{
			text: fmt.Sprintf("%s %-22s %-16s last %-10s ttl %-7s %s %s", state, trunc(s.GetName(), 22), cron, agoOr(last, "never"),
				trunc(orDash(str(s.Object, "spec", "template", "ttl")), 7), note, styleDim.Render(trunc(ns, 60))),
			act: act,
		})
	}

	// Backups.
	backR, backs := veleroList(ctx, env, "Backup")
	sort.Slice(backs, func(i, j int) bool {
		return backs[i].GetCreationTimestamp().Time.After(backs[j].GetCreationTimestamp().Time)
	})
	recent := dashSection{title: "Recent backups · phase, schedule, items, duration, errors/warnings, expires"}
	ok24, bad24 := 0, 0
	for i, b := range backs {
		phase := str(b.Object, "status", "phase")
		act := openObject(backR, b.GetNamespace(), b.GetName())
		errs := i64(b.Object, "status", "errors")
		warns := i64(b.Object, "status", "warnings")
		created := b.GetCreationTimestamp().Time
		good := phase == "Completed"
		running := phase == "New" || phase == "InProgress" || strings.HasPrefix(phase, "WaitingFor") || phase == "Finalizing"
		if now.Sub(created) < 24*time.Hour {
			if good {
				ok24++
			} else if !running {
				bad24++
			}
		}
		if !good && !running && now.Sub(created) < 7*24*time.Hour {
			why := str(b.Object, "status", "failureReason")
			if why == "" {
				why = strings.Join(strs(b.Object, "status", "validationErrors"), "; ")
			}
			problem(fmt.Sprintf("backup %s %s %s ago, %d errors %s", b.GetName(), phase, age(created), errs, why), act)
		}
		if i >= 25 {
			continue
		}
		start, end := tsAt(b.Object, "status", "startTimestamp"), tsAt(b.Object, "status", "completionTimestamp")
		dur := "-"
		if !start.IsZero() && !end.IsZero() {
			dur = end.Sub(start).Round(time.Second).String()
		} else if !start.IsZero() {
			dur = now.Sub(start).Round(time.Second).String() + "…"
		}
		st := styleWarn
		switch {
		case good:
			st = styleOK
		case !running:
			st = styleErr
		}
		exp := tsAt(b.Object, "status", "expiration")
		expires := "-"
		if !exp.IsZero() {
			expires = fmt.Sprintf("%dd", int(time.Until(exp).Hours()/24))
		}
		ew := fmt.Sprintf("%d/%d", errs, warns)
		if errs > 0 {
			ew = styleErr.Render(ew)
		} else if warns > 0 {
			ew = styleWarn.Render(ew)
		}
		recent.lines = append(recent.lines, dashLine{
			text: fmt.Sprintf("%s %-34s %-15s %6d/%-6d %8s %6s  %-5s exp %s", st.Render(fmt.Sprintf("%-10s", trunc(phase, 15))), trunc(b.GetName(), 34),
				trunc(orDash(b.GetLabels()["velero.io/schedule-name"]), 15), i64(b.Object, "status", "progress", "itemsBackedUp"),
				i64(b.Object, "status", "progress", "totalItems"), dur, age(created), ew, expires),
			act: act,
		})
	}

	// Restores.
	restR, rests := veleroList(ctx, env, "Restore")
	restSec := dashSection{title: "Restores"}
	sort.Slice(rests, func(i, j int) bool {
		return rests[i].GetCreationTimestamp().Time.After(rests[j].GetCreationTimestamp().Time)
	})
	for _, r := range rests {
		phase := str(r.Object, "status", "phase")
		act := openObject(restR, r.GetNamespace(), r.GetName())
		good := phase == "Completed"
		if (phase == "Failed" || phase == "PartiallyFailed" || phase == "FailedValidation") && time.Since(r.GetCreationTimestamp().Time) < 7*24*time.Hour {
			problem(fmt.Sprintf("restore %s %s: %s", r.GetName(), phase, str(r.Object, "status", "failureReason")), act)
		}
		restSec.lines = append(restSec.lines, dashLine{
			text: fmt.Sprintf("%s %-40s from %-40s %5s  %d errors", okBad(good, fmt.Sprintf("%-15s", trunc(phase, 15))), trunc(r.GetName(), 40),
				trunc(str(r.Object, "spec", "backupName"), 40), age(r.GetCreationTimestamp().Time), i64(r.Object, "status", "errors")),
			act: act,
		})
	}

	// Data movers and file-system backups.
	movers := map[string]map[string]int{}
	for _, kind := range []string{"DataUpload", "DataDownload", "PodVolumeBackup", "PodVolumeRestore"} {
		r, items := veleroList(ctx, env, kind)
		for _, it := range items {
			phase := str(it.Object, "status", "phase")
			if movers[kind] == nil {
				movers[kind] = map[string]int{}
			}
			movers[kind][orDash(phase)]++
			if (phase == "Failed" || phase == "Canceled") && time.Since(it.GetCreationTimestamp().Time) < 7*24*time.Hour {
				problem(fmt.Sprintf("%s %s %s: %s", kind, it.GetName(), phase, str(it.Object, "status", "message")), openObject(r, it.GetNamespace(), it.GetName()))
			}
		}
	}
	moverSec := dashSection{title: "Data movers · by phase"}
	for _, kind := range []string{"DataUpload", "DataDownload", "PodVolumeBackup", "PodVolumeRestore"} {
		if len(movers[kind]) == 0 {
			continue
		}
		var parts []string
		for _, p := range sortedKeys(boolKeys(movers[kind])) {
			txt := fmt.Sprintf("%d %s", movers[kind][p], p)
			switch p {
			case "Completed":
				txt = styleOK.Render(txt)
			case "Failed", "Canceled":
				txt = styleErr.Render(txt)
			}
			parts = append(parts, txt)
		}
		moverSec.lines = append(moverSec.lines, dashLine{text: fmt.Sprintf("%-17s %s", kind, strings.Join(parts, "  "))})
	}

	// Repositories.
	repoR, repos := veleroList(ctx, env, "BackupRepository")
	repoSec := dashSection{title: "Repositories · volume namespace, type, last maintenance"}
	for _, r := range repos {
		phase := str(r.Object, "status", "phase")
		act := openObject(repoR, r.GetNamespace(), r.GetName())
		if phase != "Ready" {
			problem(fmt.Sprintf("repository %s %s: %s", r.GetName(), orDash(phase), str(r.Object, "status", "message")), act)
		}
		repoSec.lines = append(repoSec.lines, dashLine{
			text: fmt.Sprintf("%s %-25s %-8s maintenance %s", okBad(phase == "Ready", fmt.Sprintf("%-9s", orDash(phase))),
				trunc(str(r.Object, "spec", "volumeNamespace"), 25), str(r.Object, "spec", "repositoryType"),
				agoOr(tsAt(r.Object, "status", "lastMaintenanceTime"), "never")),
			act: act,
		})
	}

	sum := dashSection{title: "Velero", lines: []dashLine{{text: fmt.Sprintf("last 24h: %s %s   schedules: %d, %s   problems (7 days): %s",
		styleOK.Render(fmt.Sprintf("%d completed", ok24)), okBad(bad24 == 0, fmt.Sprintf("%d not completed", bad24)), len(scheds),
		okBad(overdueN == 0, fmt.Sprintf("%d missed", overdueN)), okBad(len(problems.lines) == 0, fmt.Sprint(len(problems.lines))))}}}
	return []dashSection{sum, problems, locs, schedSec, recent, restSec, moverSec, repoSec}, nil
}

func isVeleroSchedule(r kube.Resource) bool { return r.Group == veleroGroup && r.Kind == "Schedule" }

// veleroBackupNow creates a Backup from a schedule's template, like
// `velero backup create --from-schedule`.
func (m *Model) veleroBackupNow(r kube.Resource, row kube.Row) tea.Cmd {
	c := m.client
	backupR, ok := findKind(m.catalog, veleroGroup, "Backup")
	if !ok {
		return m.setStatus("Velero Backup CRD not found", true)
	}
	m.overlay = newConfirm("Start a backup now from schedule "+row.Name+"?", "Backup", func(m *Model) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := contextTimeout(15 * time.Second)
			defer cancel()
			s, err := c.Get(ctx, r, row.Namespace, row.Name)
			if err != nil {
				return statusMsg{err.Error(), true}
			}
			tmpl, _, _ := unstructured.NestedMap(s.Object, "spec", "template")
			name := fmt.Sprintf("%s-%s", row.Name, time.Now().UTC().Format("20060102150405"))
			obj := map[string]any{
				"apiVersion": backupR.Group + "/" + backupR.Version,
				"kind":       "Backup",
				"metadata": map[string]any{
					"name":      name,
					"namespace": row.Namespace,
					"labels":    map[string]any{"velero.io/schedule-name": row.Name},
				},
				"spec": tmpl,
			}
			if err := c.Create(ctx, backupR, row.Namespace, obj); err != nil {
				return statusMsg{err.Error(), true}
			}
			return statusMsg{"backup " + name + " created", false}
		}
	})
	return nil
}
