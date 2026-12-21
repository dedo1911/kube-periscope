package ui

import (
	"context"
	"fmt"
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// API deprecations: what breaks when the cluster is upgraded.

const deprecationsView = "deprecations"

// stopper cancels a read in progress, when its tab is closed.
type stopper struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	closed bool
}

func (s *stopper) set(c context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel = c
	if s.closed {
		c()
	}
}

func (s *stopper) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}
}

func (m *Model) openDeprecations() tea.Cmd {
	st := &stopper{}
	load := func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		st.set(cancel)
		return deprecationSections(env.c.Deprecations(ctx, env.catalog), env.c), nil
	}
	cmd := m.openDash(deprecationsView, "API deprecations", load, nil, nil)
	for _, t := range m.tabs {
		if d, ok := t.(*dashTab); ok && d.dashKey == deprecationsView && d.onClose == nil {
			d.onClose = st.stop
		}
	}
	return cmd
}

// deprecationSections lays the report out: the cluster and what was read,
// then the findings by how soon they break.
func deprecationSections(rep *kube.DeprecationReport, c *kube.Client) []dashSection {
	head := dashSection{title: "Cluster"}
	if rep.VersionKnown {
		head.lines = append(head.lines, dashLine{text: kv("Version", rep.GitVersion+styleDim.Render(" · release "+rep.Version.String()+", next "+rep.Version.Next().String()))})
	} else {
		head.lines = append(head.lines, dashLine{text: styleWarn.Render("The version of the cluster is not known: removals are not compared with it."), wrap: true})
	}
	complete := true
	for _, s := range rep.Sources {
		var text string
		switch {
		case s.Problem == "":
			text = styleOK.Render("✓ ") + s.Name + styleDim.Render(": "+s.Checked)
		case s.Checked == "":
			complete = false
			text = styleWarn.Render("⚠ " + s.Name + ": not checked, " + s.Problem)
		default:
			complete = false
			text = styleWarn.Render("⚠ "+s.Name+": ") + s.Checked + styleWarn.Render(", but "+s.Problem)
		}
		head.lines = append(head.lines, dashLine{text: text, wrap: true})
	}
	switch {
	case len(rep.Findings) > 0:
		head.lines = append(head.lines, dashLine{text: plural(len(rep.Findings), "use of a deprecated API", "uses of deprecated APIs") + " found"})
	case complete:
		head.lines = append(head.lines, dashLine{text: styleOK.Render("Nothing found in what was checked.")})
	default:
		head.lines = append(head.lines, dashLine{text: styleWarn.Render("Nothing found, but not everything could be checked."), wrap: true})
	}
	secs := []dashSection{head}

	buckets := map[kube.DeprecationBucket][]dashLine{}
	for _, f := range rep.Findings {
		b := f.API.Bucket(rep.Version, rep.VersionKnown)
		buckets[b] = append(buckets[b], deprecationLine(f, c))
	}
	cur, next := "this version", "the next minor"
	if rep.VersionKnown {
		cur, next = rep.Version.String(), rep.Version.Next().String()
	}
	for _, b := range []struct {
		bucket kube.DeprecationBucket
		title  string
		note   string
	}{
		{kube.BucketRemoved, "Already removed in " + cur, "The cluster does not serve these any more: a Helm release with them cannot be upgraded, and an old file cannot be applied."},
		{kube.BucketNext, "Removed in " + next + " (the next minor)", "Fix these before upgrading."},
		{kube.BucketLater, "Removed later", ""},
		{kube.BucketDeprecatedOnly, "Deprecated, no removal date", ""},
	} {
		lines := buckets[b.bucket]
		if len(lines) == 0 {
			continue
		}
		if b.note != "" {
			lines = append([]dashLine{{text: styleDim.Render(b.note), wrap: true}}, lines...)
		}
		secs = append(secs, dashSection{title: fmt.Sprintf("%s · %d", b.title, len(buckets[b.bucket])), lines: lines})
	}
	return append(secs, dashSection{title: "Notes", lines: []dashLine{
		{text: styleDim.Render("The API server converts objects, so listing one shows the new version. The last-applied annotation and the field managers show what a client wrote with."), wrap: true},
		{text: styleDim.Render("A field manager entry can be old: it says the object was last written with that version, not that a client still does."), wrap: true},
		{text: styleDim.Render("The metric counts since the API server started, only on the API server that answered, and does not say who asked."), wrap: true},
		{text: styleDim.Render("Only the names of objects are shown, never the contents of a manifest."), wrap: true},
	}})
}

func deprecationLine(f kube.DeprecationFinding, c *kube.Client) dashLine {
	var what, ns, detail string
	switch f.Source {
	case kube.DepFromHelm:
		what, ns = "release "+f.Release+" · "+strings.TrimSpace(f.Kind+" "+f.Name), f.ReleaseNamespace
		detail = "in the Helm manifest"
	case kube.DepFromMetric:
		what, ns = "requests of "+f.Requested, "-"
		detail = "requested since the API server started"
	default:
		what, ns = strings.TrimSpace(f.Kind+" "+f.Name), f.Namespace
		var parts []string
		if f.LastApplied {
			parts = append(parts, "last applied with it")
		}
		if len(f.Managers) > 0 {
			parts = append(parts, "was last written with it by "+strings.Join(f.Managers, ", "))
		}
		detail = strings.Join(parts, "; ")
	}
	if ns == "" {
		ns = "-"
	}
	when := "removed in " + f.API.Removed.String()
	switch {
	case !f.API.Removed.IsZero():
	case f.API.Deprecated.IsZero():
		when = "deprecated, no removal date"
	default:
		when = "deprecated in " + f.API.Deprecated.String()
	}
	text := fmt.Sprintf("%-52s %-18s %s → %s", trunc(what, 52), trunc(ns, 18), f.API.APIVersion(), f.API.ReplacementText()) +
		styleDim.Render("  "+when+" · "+detail)
	l := dashLine{text: text, wrap: true}
	open := func(m *Model) tea.Cmd { return nil }
	hasObject := f.Resource.Name != "" && f.Name != ""
	if hasObject {
		open = openObject(f.Resource, f.Namespace, f.Name)
	}
	switch f.Source {
	case kube.DepFromHelm:
		rel, relNS := f.Release, f.ReleaseNamespace
		l.act = func(m *Model) tea.Cmd {
			return m.openCustomText("helm "+rel, "HELM", func(ctx context.Context) (string, error) {
				return helmSummary(ctx, c, relNS, rel)
			})
		}
		if hasObject {
			l.keys = []lineKey{{key: "o", label: "object", act: open}}
		}
	case kube.DepFromObject:
		if hasObject {
			l.act = open
		}
	}
	return l
}
