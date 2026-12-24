package ui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/trivy"
)

// The known vulnerabilities of an image, found by the trivy command.

const scanTimeout = 12 * time.Minute

// scanImage runs trivy on the image of a row and shows what it finds.
func (m *Model) scanImage(_ kube.Resource, row kube.Row) tea.Cmd {
	if !trivy.Installed() {
		return m.setStatus(trivy.ErrNotInstalled.Error(), true)
	}
	return m.openScan(row.Name, row.Labels["ref"], row.Labels["arch"], trivy.Scan)
}

type scanner func(ctx context.Context, image, platform string) (*trivy.Report, error)

func (m *Model) openScan(name, ref, platform string, scan scanner) tea.Cmd {
	key := "scan:" + ref + ":" + platform
	for i, t := range m.tabs {
		if d, ok := t.(*dashTab); ok && d.dashKey == key { // r scans again
			m.active, m.focus = i, focusMain
			return nil
		}
	}
	st := &stopper{}
	var mu sync.Mutex
	var last *trivy.Report // shown again when only the filter changes
	load := func(_ context.Context, env dashEnv) ([]dashSection, error) {
		mu.Lock()
		defer mu.Unlock()
		if last == nil || env.opts["again"] == "" {
			// longer than other views may take: the image is downloaded
			ctx, cancel := contextTimeout(scanTimeout)
			defer cancel()
			st.set(cancel)
			rep, err := scan(ctx, ref, platform)
			if err != nil {
				return nil, errors.New(cleanLine(err.Error()))
			}
			last = rep
		}
		return scanSections(name, last, env.opts["fixable"] != ""), nil
	}
	buttons := func(d *dashTab) []button {
		return []button{{label: "only with a fix", on: d.opts["fixable"] != "", act: func(m *Model) tea.Cmd { return toggleFixable(m, d) }}}
	}
	cmd := m.openDash(key, "scan "+name, load, buttons, nil)
	if d, ok := m.activeTab().(*dashTab); ok && d.dashKey == key {
		d.onClose = st.stop
		d.sections = []dashSection{{title: "Scanning " + name, lines: []dashLine{
			{text: styleDim.Render("trivy downloads the image and, now and then, its database of vulnerabilities: it may take some minutes."), wrap: true}}}}
		d.flatten()
	}
	return cmd
}

// toggleFixable shows all the vulnerabilities or those with a fix, without
// scanning again.
func toggleFixable(m *Model, d *dashTab) tea.Cmd {
	if d.busy {
		return nil
	}
	if d.opts["fixable"] == "" {
		d.opts["fixable"] = "1"
	} else {
		delete(d.opts, "fixable")
	}
	d.opts["again"] = "1"
	defer delete(d.opts, "again") // a refresh scans
	d.offset, d.cursor = 0, -1
	return d.fetch(m)
}

func severityStyle(s string) lipgloss.Style {
	switch s {
	case "CRITICAL":
		return styleErr.Bold(true)
	case "HIGH":
		return styleErr
	case "MEDIUM":
		return styleWarn
	}
	return styleDim
}

func scanSections(name string, rep *trivy.Report, fixable bool) []dashSection {
	var counts []string
	for _, s := range trivy.Severities {
		if n := rep.Count(s); n > 0 {
			counts = append(counts, severityStyle(s).Render(fmt.Sprintf("%d %s", n, strings.ToLower(s))))
		}
	}
	fixes := 0
	for _, v := range rep.Vulnerabilities {
		if v.Fixed != "" {
			fixes++
		}
	}
	head := dashSection{title: "Vulnerabilities of " + name}
	if len(counts) == 0 {
		head.lines = append(head.lines, dashLine{text: styleOK.Render("✓ no known vulnerabilities")})
	} else {
		head.lines = append(head.lines, dashLine{text: kv("Found", strings.Join(counts, " · "))},
			dashLine{text: kv("With a fix", fmt.Sprintf("%d of %d", fixes, len(rep.Vulnerabilities)))})
	}
	if rep.OS != "" {
		os := cleanLine(rep.OS)
		if rep.EndOfLife {
			os += styleErr.Render("  no longer supported: it gets no more fixes")
		}
		head.lines = append(head.lines, dashLine{text: kv("System", os)})
	}
	secs := []dashSection{head}
	for _, s := range trivy.Severities {
		sec := dashSection{}
		for _, v := range rep.Vulnerabilities {
			if v.Severity == s && (!fixable || v.Fixed != "") {
				sec.lines = append(sec.lines, vulnLine(v))
			}
		}
		if len(sec.lines) > 0 {
			sec.title = fmt.Sprintf("%s · %d", s, len(sec.lines))
			secs = append(secs, sec)
		}
	}
	return secs
}

func vulnLine(v trivy.Vulnerability) dashLine {
	fix := styleDim.Render(fmt.Sprintf("%-22s", trunc(orDefault(cleanLine(strings.ReplaceAll(v.Status, "_", " ")), "no fix"), 22)))
	if v.Fixed != "" {
		fix = styleOK.Render(fmt.Sprintf("%-22s", trunc("→ "+cleanLine(v.Fixed), 22)))
	}
	title := cleanLine(orDefault(v.Title, v.Description))
	return dashLine{
		text: severityStyle(v.Severity).Render(fmt.Sprintf("%-20s", trunc(cleanLine(v.ID), 20))) +
			fmt.Sprintf(" %-26s %-20s ", trunc(cleanLine(v.Package), 26), trunc(cleanLine(v.Installed), 20)) + fix + " " + trunc(title, 90),
		act: func(m *Model) tea.Cmd {
			return m.openCustomText(cleanLine(v.ID+" "+v.Package), "VULNERABILITY", func(context.Context) (string, error) { return vulnText(v), nil })
		},
	}
}

func vulnText(v trivy.Vulnerability) string {
	var b strings.Builder
	line := func(k, s string) {
		if s != "" {
			fmt.Fprintf(&b, "%-11s %s\n", k+":", s)
		}
	}
	line("id", v.ID)
	line("severity", strings.ToLower(v.Severity))
	var scores []string
	for who, c := range v.CVSS {
		if c.V3Score > 0 {
			scores = append(scores, fmt.Sprintf("%.1f (%s)", c.V3Score, who))
		}
	}
	slices.Sort(scores)
	line("cvss", strings.Join(scores, ", "))
	line("package", v.Package)
	line("found in", strings.TrimSpace(v.Target+" "+v.Path))
	line("installed", v.Installed)
	line("fixed in", orDefault(v.Fixed, "no fix ("+orDefault(v.Status, "unknown")+")"))
	line("published", strings.TrimSuffix(strings.Replace(v.Published, "T", " ", 1), "Z"))
	line("more", v.URL)
	if v.Title != "" {
		b.WriteString("\n" + v.Title + "\n")
	}
	if v.Description != "" {
		b.WriteString("\n" + v.Description + "\n")
	}
	if len(v.References) > 0 {
		b.WriteString("\nreferences:\n  " + strings.Join(v.References, "\n  ") + "\n")
	}
	lines := strings.Split(b.String(), "\n") // written by others: nothing for the terminal
	for i := range lines {
		lines[i] = cleanLine(lines[i])
	}
	return strings.Join(lines, "\n")
}
