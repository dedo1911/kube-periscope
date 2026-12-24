package ui

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/registry"
)

// The images on the nodes: which are used, by what, and the space they take.

const imagesView = "images"

// imageRes is a pseudo-resource so that images can use the list view.
var imageRes = kube.Resource{Group: "kscope.images", Version: "v1", Name: "images", Kind: "Image"}

func isImages(r kube.Resource) bool { return r.Group == imageRes.Group }

type imagesMsg struct {
	tab int
	rep *kube.ImageReport
	err error
}

// imagesTab lists the images.
type imagesTab struct {
	*listTab
	refresher
	rep  *kube.ImageReport
	show int // index into imageShows

	vers     map[string]registry.Status // from the registries, by image key; nil: not asked
	checking bool
	check    func(ctx context.Context, image string, digests []string) registry.Status // nil: the real registries
}

var imageShows = []string{"all", "in use", "unused", "outdated"}

func (m *Model) openImages() tea.Cmd {
	for i, t := range m.tabs {
		if _, ok := t.(*imagesTab); ok {
			m.active, m.focus = i, focusMain
			return nil
		}
	}
	l := newListTabNoWatch(m, imageRes)
	t := &imagesTab{listTab: l, refresher: refresher{kind: imagesView, def: time.Minute}}
	l.sortCol, l.desc = "Total", true
	m.applySavedSort(imagesView, l)
	l.extra = []button{
		{label: "show: all ▾", act: func(m *Model) tea.Cmd { t.cycle(); return nil }},
		{label: "check versions", act: t.checkVersions},
		{label: "by node", act: (*Model).openImageNodes},
	}
	l.toolbar = func(m *Model) []button { return refreshButtons(m, t) }
	m.addTab(t)
	return t.fetch(m)
}

func (t *imagesTab) title() string { return "Images" }
func (t *imagesTab) close()        {}

// boxTitle says what can be freed, and what is not known.
func (t *imagesTab) boxTitle(m *Model) string {
	if t.rep == nil {
		return "Images"
	}
	n, size := 0, int64(0)
	for _, u := range t.rep.Images {
		if u.Unused() {
			n++
			size += u.Total()
		}
	}
	s := fmt.Sprintf("Images · %d · %d unused, %s", len(t.rep.Images), n, kube.FormatMem(size))
	if n := len(t.rep.Partial); n > 0 {
		s += fmt.Sprintf(" · %s only the 50 largest", plural(n, "node reports", "nodes report"))
	}
	if len(t.rep.Unread) > 0 {
		s += " · not read: " + strings.Join(t.rep.Unread, ", ")
	}
	return s
}

func (t *imagesTab) cycle() {
	n := len(imageShows)
	if t.vers == nil {
		n-- // what is outdated is not known
	}
	t.show = (t.show + 1) % n
	t.extra[0].label, t.extra[0].on = "show: "+imageShows[t.show]+" ▾", t.show > 0
	t.cursor, t.offset, t.selKey = 0, 0, ""
	t.rebuild()
}

func (t *imagesTab) rebuild() {
	if t.rep != nil {
		t.apply(kube.Update{Table: imageTable(t.rep, t.show, t.vers), Err: t.err})
	}
}

func (t *imagesTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "r", "ctrl+r":
			return true, t.fetch(m)
		case "i":
			return true, pickRefresh(m, t)
		case "u":
			t.cycle()
			return true, nil
		case "b":
			return true, m.openImageNodes()
		case "v":
			return true, t.checkVersions(m)
		}
	}
	return t.listTab.key(m, k)
}

func (t *imagesTab) hints(m *Model) []string {
	h := t.listTab.hints(m)
	if t.filtering {
		return h
	}
	return append([]string{h[0], keyHint("t", "scan"), keyHint("v", "check versions"), keyHint("u", "all/in use/unused"), keyHint("b", "by node")}, h[1:]...)
}

func (t *imagesTab) fetch(m *Model) tea.Cmd {
	if m.client == nil || !t.begin() {
		return nil
	}
	c, id := m.client, t.tabID
	return func() tea.Msg {
		ctx, cancel := contextTimeout(45 * time.Second)
		defer cancel()
		rep, err := c.ImageUses(ctx)
		return imagesMsg{tab: id, rep: rep, err: err}
	}
}

func (t *imagesTab) applyImages(m *Model, msg imagesMsg) tea.Cmd {
	stale, cmd := end(m, t)
	if stale {
		return cmd
	}
	u := kube.Update{Err: msg.err}
	if msg.rep != nil {
		t.rep = msg.rep
		u.Table = imageTable(msg.rep, t.show, t.vers)
	}
	t.apply(u)
	return cmd
}

func sizeOrDash(n int64) string {
	if n <= 0 {
		return "-"
	}
	return kube.FormatMem(n)
}

// imageState is why an image is there.
func imageState(u *kube.ImageUse) string {
	switch {
	case len(u.Pods) > 0:
		return "in use"
	case len(u.Refs) > 0:
		return "referenced"
	}
	return "unused"
}

// imageTable is the list, limited to what show selects.
func imageTable(rep *kube.ImageReport, show int, vers map[string]registry.Status) *kube.Table {
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Use"}, {Name: "Pods", Type: "integer"}, {Name: "Nodes", Type: "integer"},
		{Name: "Size", Type: "number"}, {Name: "Total", Type: "number"}, {Name: "Notes"}, {Name: "Digest", Priority: 1}}}
	if vers != nil {
		tb.Columns = slices.Insert(tb.Columns, 1, kube.Column{Name: "Update"})
	}
	seen := map[string]bool{}
	for _, u := range rep.Images {
		v, checked := vers[u.Key]
		if show == 1 && u.Unused() || show == 2 && !u.Unused() || show == 3 && v.Level == "" {
			continue
		}
		pods := map[string]bool{}
		for _, p := range u.Pods {
			pods[p.Namespace+"/"+p.Pod] = true
		}
		var notes []string
		if u.Latest() {
			notes = append(notes, "latest")
		}
		if u.Repo > 1 {
			notes = append(notes, fmt.Sprintf("%d versions", u.Repo))
		}
		if len(u.Names) > 1 {
			notes = append(notes, "also "+strings.Join(u.Names[1:], ", "))
		}
		digest := ""
		if len(u.Digests) > 0 {
			digest = u.Key
		}
		name := u.Name()
		if seen[name] && digest != "" { // the same tag, moved
			name += "@" + digest
		}
		seen[name] = true
		cells := []string{name, imageState(u), fmt.Sprint(len(pods)), fmt.Sprint(len(u.Nodes)), sizeOrDash(u.Size), sizeOrDash(u.Total()), strings.Join(notes, " · "), digest}
		if vers != nil {
			cells = slices.Insert(cells, 1, versionText(v, checked))
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: name, Labels: map[string]string{"key": u.Key, "ref": imageRef(u), "arch": u.Arch}, Cells: cells})
	}
	return tb
}

// imageRef is what to ask a registry for: exactly what the nodes have.
func imageRef(u *kube.ImageUse) string {
	if len(u.Digests) > 0 {
		return u.Digests[0]
	}
	return kube.FullImage(u.Name())
}

func imageActions() []action {
	return []action{
		{id: "overview", keys: []string{"enter", "V"}, label: "Details", run: (*Model).openImage},
		{id: "scan", keys: []string{"t"}, label: "Scan for vulnerabilities (trivy)", run: (*Model).scanImage},
		{id: "copy", keys: []string{"ctrl+y"}, label: "Copy name", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.copyText(row.Name, "name "+row.Name)
		}},
	}
}

// openImage shows the nodes that have an image and what uses it.
func (m *Model) openImage(_ kube.Resource, row kube.Row) tea.Cmd {
	key := row.Labels["key"]
	return m.openDash("image:"+key, "image "+row.Name, func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		rep, err := env.c.ImageUses(ctx)
		if err != nil {
			return nil, err
		}
		for _, u := range rep.Images {
			if u.Key == key {
				return imageSections(env.catalog, u), nil
			}
		}
		return []dashSection{{title: "Image", lines: []dashLine{{text: styleDim.Render("no node reports " + row.Name + " any more")}}}}, nil
	}, nil, nil)
}

func imageSections(cat *kube.Catalog, u *kube.ImageUse) []dashSection {
	state := imageState(u)
	if u.Unused() {
		state = styleWarn.Render(state)
	}
	head := dashSection{title: "Image", lines: []dashLine{
		{text: styleAccent.Render("Scan for vulnerabilities (trivy)"), act: func(m *Model) tea.Cmd {
			return m.scanImage(imageRes, kube.Row{Name: u.Name(), Labels: map[string]string{"ref": imageRef(u), "arch": u.Arch}})
		}},
		{text: kv("Names", strings.Join(u.Names, ", ")), wrap: true},
		{text: kv("Use", state)},
		{text: kv("Size", sizeOrDash(u.Size)+", "+sizeOrDash(u.Total())+" on "+plural(len(u.Nodes), "node", "nodes"))},
	}}
	for _, d := range u.Digests {
		head.lines = append(head.lines, dashLine{text: kv("Digest", d), wrap: true})
	}
	if u.Arch != "" {
		head.lines = append(head.lines, dashLine{text: kv("Platform", u.Arch)})
	}
	pods := dashSection{title: fmt.Sprintf("Containers · %d", len(u.Pods))}
	podsR := podsIn(cat)
	for _, p := range u.Pods {
		pods.lines = append(pods.lines, dashLine{text: fmt.Sprintf("%-60s %-24s %s", trunc(p.Namespace+"/"+p.Pod, 60), trunc(p.Container, 24), styleDim.Render(p.Node)),
			act: openObject(podsR, p.Namespace, p.Pod)})
	}
	refs := dashSection{title: fmt.Sprintf("Workloads · %d", len(u.Refs))}
	for _, s := range u.Refs {
		l := dashLine{text: s}
		kind, full, _ := strings.Cut(s, " ")
		ns, name, _ := strings.Cut(full, "/")
		if r, ok := resourceOfKind(cat, kind); ok {
			l.act = openObject(r, ns, name)
		}
		refs.lines = append(refs.lines, l)
	}
	nodes := dashSection{title: fmt.Sprintf("Nodes · %d", len(u.Nodes))}
	nodesR := find(cat, "nodes")
	for _, n := range slices.Sorted(maps.Keys(u.Nodes)) {
		size := sizeOrDash(u.Nodes[n])
		if u.Nodes[n] == 0 {
			size = styleDim.Render("size not reported")
		}
		nodes.lines = append(nodes.lines, dashLine{text: fmt.Sprintf("%-40s %s", trunc(n, 40), size),
			act: func(m *Model) tea.Cmd { return m.openObjectOverview(nodesR, kube.Row{Name: n}) }})
	}
	return []dashSection{head, pods, refs, nodes}
}

// openImageNodes shows the space of the images on each node.
func (m *Model) openImageNodes() tea.Cmd {
	return m.openDash("image:nodes", "Images by node", func(ctx context.Context, env dashEnv) ([]dashSection, error) {
		rep, err := env.c.ImageUses(ctx)
		if err != nil {
			return nil, err
		}
		return imageNodeSections(env.catalog, rep), nil
	}, nil, nil)
}

func imageNodeSections(cat *kube.Catalog, rep *kube.ImageReport) []dashSection {
	type sum struct {
		images, unused   int
		size, unusedSize int64
	}
	by := map[string]*sum{}
	for _, u := range rep.Images {
		for n, size := range u.Nodes {
			if by[n] == nil {
				by[n] = &sum{}
			}
			by[n].images++
			by[n].size += size
			if u.Unused() {
				by[n].unused++
				by[n].unusedSize += size
			}
		}
	}
	nodesR := find(cat, "nodes")
	sec := dashSection{title: fmt.Sprintf("Images by node · %d", len(by))}
	for _, n := range slices.Sorted(maps.Keys(by)) {
		s := by[n]
		text := fmt.Sprintf("%-30s %-12s %-8s unused %-4d %-8s", trunc(n, 30), plural(s.images, "image", "images"), sizeOrDash(s.size), s.unused, sizeOrDash(s.unusedSize))
		if slices.Contains(rep.Partial, n) {
			text += styleWarn.Render("  only the 50 largest are reported")
		}
		sec.lines = append(sec.lines, dashLine{text: text, act: func(m *Model) tea.Cmd { return m.openObjectOverview(nodesR, kube.Row{Name: n}) }})
	}
	notes := dashSection{title: "Notes", lines: []dashLine{
		{text: styleDim.Render("A kubelet reports 50 images unless it is configured otherwise (nodeStatusMaxImages): there may be more. Images share layers, so removing one may free less than its size."), wrap: true},
		{text: styleDim.Render("Unused means that no pod has it and that no workload or cron job names it. The kubelet removes unused images by itself when its disk fills up."), wrap: true},
	}}
	if len(rep.Unread) > 0 {
		notes.lines = append(notes.lines, dashLine{text: styleWarn.Render("Not read: " + strings.Join(rep.Unread, ", ") + ". What only they use looks unused."), wrap: true})
	}
	return []dashSection{sec, notes}
}
