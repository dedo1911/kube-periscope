package ui

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/registry"
)

// The images with a newer version in their registry.

type imageVersionsMsg struct {
	tab  int
	vers map[string]registry.Status // by image key
}

// checkVersions asks the registries for the versions of the images in use.
func (t *imagesTab) checkVersions(m *Model) tea.Cmd {
	if t.rep == nil || t.checking {
		return nil
	}
	type job struct {
		key, image string
		digests    []string
	}
	var jobs []job
	hosts := map[string]bool{}
	for _, u := range t.rep.Images {
		if u.Unused() {
			continue
		}
		// The tag in use, not another one the same image happens to have.
		full := registry.Precise(u.Used)
		if full == "" {
			full = kube.FullImage(u.Name())
		}
		host, _, _ := strings.Cut(full, "/")
		hosts[host] = true
		jobs = append(jobs, job{u.Key, full, u.Digests})
	}
	if len(jobs) == 0 {
		return m.setStatus("no images in use", false)
	}
	t.checking = true
	id, check := t.tabID, t.check
	if check == nil {
		check = registry.New().Check
	}
	return tea.Batch(m.setStatus("asking "+strings.Join(slices.Sorted(maps.Keys(hosts)), ", ")+" for newer versions…", false), func() tea.Msg {
		ctx, cancel := contextTimeout(2 * time.Minute)
		defer cancel()
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 6)
		out := map[string]registry.Status{}
		for _, j := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				s := check(ctx, j.image, j.digests)
				mu.Lock()
				defer mu.Unlock()
				out[j.key] = s
			}()
		}
		wg.Wait()
		return imageVersionsMsg{tab: id, vers: out}
	})
}

func (t *imagesTab) applyVersions(m *Model, msg imageVersionsMsg) tea.Cmd {
	t.checking = false
	t.vers = msg.vers
	old, failed := 0, 0
	for _, s := range msg.vers {
		switch {
		case s.Err != nil:
			failed++
		case s.Level != "":
			old++
		}
	}
	t.sortCol, t.desc = "Update", false // the most outdated first
	t.rebuild()
	return m.setStatus(fmt.Sprintf("%s outdated, %d not compared", plural(old, "image is", "images are"), failed), false)
}

// versionLevels are the kinds of update, the largest first.
var versionLevels = []string{"major", "minor", "patch", "build", "moved"}

// versionText is the cell of an image, empty when it was not checked.
func versionText(s registry.Status, checked bool) string {
	s.Latest = cleanLine(s.Latest) // written by others: nothing for the terminal
	switch {
	case !checked:
		return ""
	case s.Err != nil:
		return "? " + cleanLine(kube.FirstLine(s.Err.Error()))
	case s.Level == "":
		return "up to date"
	case s.Level == "moved":
		return "moved: " + s.Latest + " is another image now"
	case s.Behind > 1:
		return fmt.Sprintf("%s → %s (%d newer)", s.Level, s.Latest, s.Behind)
	}
	return s.Level + " → " + s.Latest
}

// versionRank sorts the cells: outdated, up to date, not compared, not checked.
func versionRank(cell string) float64 {
	for i, l := range versionLevels {
		if strings.HasPrefix(cell, l) {
			return float64(i)
		}
	}
	switch {
	case cell == "up to date":
		return 10
	case cell != "":
		return 11
	}
	return 12
}
