// Package ui is the Bubble Tea application: a Lens-like layout with the
// resource tree on the left and tabs (resource lists, YAML, describe, logs,
// shells, port-forwards) on the right, driven by keyboard and mouse.
package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

type focusArea int

const (
	focusSidebar focusArea = iota
	focusMain
)

// PrefixKey introduces a Periscope command inside a shell tab, where every
// other key goes to the remote program.
const PrefixKey = "ctrl+g"

// Options configure the UI at start.
type Options struct {
	Kubeconfig    string
	Context       string
	Namespace     string
	AllNamespaces bool
	ReadOnly      bool
	Mouse         bool
	Version       string
}

// Messages.
type (
	connectedMsg struct {
		client  *kube.Client
		catalog *kube.Catalog
		err     error
	}
	listUpdateMsg struct {
		tab int
		u   kube.Update
	}
	textMsg struct {
		tab  int
		text string
		err  error
	}
	statusMsg struct {
		text string
		err  bool
	}
	clearStatusMsg struct{ seq int }
	dirtyMsg       struct{}
	tickMsg        struct{}
	cmdMsg         struct{ fn func(m *Model) tea.Cmd } // run fn inside Update
)

// Model is the root Bubble Tea model.
type Model struct {
	opts Options
	kc   *kube.Kubeconfig

	client     *kube.Client
	catalog    *kube.Catalog
	connecting bool
	connErr    error
	ns         string // "" = all namespaces

	sidebar sidebar
	tabs    []tab
	active  int
	nextID  int

	prom        *metrics.Prometheus // nil: none found (or not looked for yet)
	promChecked bool
	promPending bool

	alertmanager *kube.ServiceRef
	opencost     *kube.ServiceRef
	linstor      *kube.ServiceRef
	authed       map[string]bool // contexts whose exec plugin already ran with the terminal

	forwards []*kube.Forward
	nextPF   int

	focus       focusArea
	showSidebar bool
	prefix      bool
	overlay     overlay

	status    string
	statusErr bool
	statusSeq int

	w, h int

	send  func(tea.Msg)
	dirty chan struct{}

	// Click areas from the last render.
	tabX      [][3]int // per visible tab: start, close-button start, end
	tabStart  int      // index of the first visible tab
	ctxX      [2]int
	nsX       [2]int
	helpX     [2]int
	lastClick time.Time
	lastKey   string
	mouseBtn  bool
}

// New builds the model; the connection starts in Init.
func New(opts Options) *Model {
	m := &Model{
		opts:        opts,
		kc:          kube.LoadKubeconfig(opts.Kubeconfig),
		connecting:  true,
		showSidebar: true,
		send:        func(tea.Msg) {},
		dirty:       make(chan struct{}, 1),
	}
	m.sidebar.init()
	return m
}

// SetSender lets background work (watches, log streams) post messages to
// the running program. Call it with tea.Program.Send before Run.
func (m *Model) SetSender(send func(tea.Msg)) { m.send = send }

// ping asks for a redraw; it never blocks.
func (m *Model) ping() {
	select {
	case m.dirty <- struct{}{}:
	default:
	}
}

func waitDirty(ch chan struct{}) tea.Cmd {
	return func() tea.Msg {
		<-ch
		// Coalesce bursts of output into one redraw per frame.
		time.Sleep(16 * time.Millisecond)
		return dirtyMsg{}
	}
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.connectCmd(m.opts.Context), waitDirty(m.dirty), tick())
}

type authDoneMsg struct {
	context string
	err     error
}

// connectCmd connects to context. When its user authenticates with an exec
// credential plugin (kubectl oidc-login, ...), the plugin first runs with
// the terminal, so that a browser login or a prompt works and the plugin
// caches its credential; then the connection is made.
func (m *Model) connectCmd(context string) tea.Cmd {
	ec := m.kc.ExecPlugin(context)
	if ec == nil || m.authed[context] {
		return m.dialCmd(context)
	}
	name := context
	if name == "" {
		_, name, _ = m.kc.Contexts()
	}
	login := &kube.ExecLogin{Context: name, Exec: ec}
	return tea.Exec(login, func(err error) tea.Msg { return authDoneMsg{context, err} })
}

func (m *Model) dialCmd(context string) tea.Cmd {
	kc, ro := m.kc, m.opts.ReadOnly
	return func() tea.Msg {
		c, err := kc.Connect(context, ro)
		if err != nil {
			return connectedMsg{err: err}
		}
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		cat, err := c.Discover(ctx)
		if err != nil {
			return connectedMsg{client: c, err: err}
		}
		return connectedMsg{client: c, catalog: cat}
	}
}

func contextTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

func (m *Model) setStatus(msg string, isErr bool) tea.Cmd {
	m.status, m.statusErr = msg, isErr
	m.statusSeq++
	seq := m.statusSeq
	d := 4 * time.Second
	if isErr {
		d = 8 * time.Second
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return clearStatusMsg{seq} })
}

func (m *Model) errStatus(err error) tea.Cmd { return m.setStatus(err.Error(), true) }

// ---- layout ---------------------------------------------------------------

func (m *Model) sidebarWidth() int {
	if !m.showSidebar {
		return 0
	}
	return min(32, max(m.w/4, 22))
}

// contentSize is the inner size of the main panel.
func (m *Model) contentSize() (int, int) {
	return max(m.w-m.sidebarWidth()-2, 10), max(m.h-5, 3)
}

func (m *Model) resizeAll() {
	w, h := m.contentSize()
	for _, t := range m.tabs {
		if r, ok := t.(resizer); ok {
			r.resize(w, h)
		}
	}
}

// ---- connection -----------------------------------------------------------

func (m *Model) onConnected(msg connectedMsg) tea.Cmd {
	m.connecting = false
	if msg.err != nil {
		m.connErr = msg.err
		if msg.client != nil {
			m.client = msg.client
		}
		return m.setStatus("cannot connect: "+msg.err.Error(), true)
	}
	m.connErr = nil
	first := m.client == nil
	m.client, m.catalog = msg.client, msg.catalog
	if first {
		switch {
		case m.opts.AllNamespaces:
			m.ns = ""
		case m.opts.Namespace != "":
			m.ns = m.opts.Namespace
		default:
			m.ns = m.kc.DefaultNamespace(m.client.Context)
		}
	}
	m.sidebar.setCatalog(m.catalog)
	m.sidebar.setExtensions(m.extensionViews())
	if len(m.tabs) == 0 {
		if r, ok := m.catalog.Find("pods"); ok {
			m.openList(r, false)
		}
	}
	return tea.Batch(m.detectServices(), m.setStatus("connected to "+m.client.Context, false))
}

// switchContext closes everything and connects to another context.
func (m *Model) switchContext(name string) tea.Cmd {
	if m.client != nil && name == m.client.Context {
		return nil
	}
	for _, t := range m.tabs {
		t.close()
	}
	m.tabs, m.active = nil, 0
	m.stopForwards()
	m.client, m.catalog = nil, nil
	m.prom, m.promChecked, m.promPending = nil, false, false
	m.alertmanager, m.opencost, m.linstor = nil, nil, nil
	m.sidebar.setCatalog(nil)
	m.connecting = true
	m.opts.Context = name
	m.ns = m.kc.DefaultNamespace(name)
	m.opts.Namespace, m.opts.AllNamespaces = "", false
	return m.connectCmd(name)
}

// rediscover reloads the API resources (new CRDs, ...).
func (m *Model) rediscover() tea.Cmd {
	if m.client == nil {
		return nil
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		cat, err := c.Discover(ctx)
		return connectedMsg{client: c, catalog: cat, err: err}
	}
}

// setNamespace changes the namespace of every open list (as in Lens).
func (m *Model) setNamespace(ns string) tea.Cmd {
	m.ns = ns
	var cmds []tea.Cmd
	for _, t := range m.tabs {
		switch t := t.(type) {
		case *listTab:
			if t.res.Namespaced {
				t.retarget(m, ns)
			}
		case *topTab:
			cmds = append(cmds, t.retargetNS(m, ns))
		case *helmTab:
			cmds = append(cmds, t.retargetNS(m, ns))
		case *dashTab:
			cmds = append(cmds, t.fetch(m))
		}
	}
	if ns == "" {
		return tea.Batch(append(cmds, m.setStatus("all namespaces", false))...)
	}
	return tea.Batch(append(cmds, m.setStatus("namespace "+ns, false))...)
}

func (m *Model) nsLabel() string {
	if m.ns == "" {
		return "all namespaces"
	}
	return m.ns
}

// ---- tabs -----------------------------------------------------------------

func (m *Model) activeTab() tab {
	if m.active < 0 || m.active >= len(m.tabs) {
		return nil
	}
	return m.tabs[m.active]
}

func (m *Model) addTab(t tab) {
	m.tabs = append(m.tabs, t)
	m.active = len(m.tabs) - 1
	m.focus = focusMain
}

func (m *Model) newID() int {
	m.nextID++
	return m.nextID
}

func (m *Model) tabByID(id int) tab {
	for _, t := range m.tabs {
		if t.id() == id {
			return t
		}
	}
	return nil
}

// openList shows the list of r: it switches to a tab already showing it,
// unless newTab is set.
func (m *Model) openList(r kube.Resource, newTab bool) {
	if !newTab {
		for i, t := range m.tabs {
			if l, ok := t.(*listTab); ok && l.res.ID() == r.ID() {
				m.active = i
				m.focus = focusMain
				return
			}
		}
	}
	m.addTab(newListTab(m, r))
}

func (m *Model) selectTab(i int) {
	if i >= 0 && i < len(m.tabs) {
		m.active = i
		m.focus = focusMain
	}
}

func (m *Model) moveTab(delta int) {
	if n := len(m.tabs); n > 0 {
		m.active = ((m.active+delta)%n + n) % n
	}
}

func (m *Model) closeTab(i int) {
	if i < 0 || i >= len(m.tabs) {
		return
	}
	m.tabs[i].close()
	m.tabs = append(m.tabs[:i], m.tabs[i+1:]...)
	if m.active >= len(m.tabs) || m.active > i {
		m.active = max(m.active-1, 0)
	}
	if len(m.tabs) == 0 {
		m.focus = focusSidebar
		m.showSidebar = true
		m.resizeAll()
	}
}

// ---- port-forwards --------------------------------------------------------

func (m *Model) stopForwards() {
	for _, f := range m.forwards {
		f.Stop()
	}
	m.forwards = nil
}

func (m *Model) activeForwards() int {
	n := 0
	for _, f := range m.forwards {
		if done, _ := f.State(); !done {
			n++
		}
	}
	return n
}

func (m *Model) openForwardsTab() {
	for i, t := range m.tabs {
		if _, ok := t.(*pfTab); ok {
			m.active = i
			m.focus = focusMain
			return
		}
	}
	m.addTab(&pfTab{tabID: m.newID()})
}

// ---- quit -----------------------------------------------------------------

func (m *Model) quit() tea.Cmd {
	shells := 0
	for _, t := range m.tabs {
		if s, ok := t.(*termTab); ok {
			if dead, _ := s.sess.Exited(); !dead {
				shells++
			}
		}
	}
	pfs := m.activeForwards()
	doQuit := func(m *Model) tea.Cmd {
		for _, t := range m.tabs {
			t.close()
		}
		m.stopForwards()
		return tea.Quit
	}
	if shells+pfs == 0 {
		return doQuit(m)
	}
	var what []string
	if shells > 0 {
		what = append(what, plural(shells, "shell", "shells"))
	}
	if pfs > 0 {
		what = append(what, plural(pfs, "port-forward", "port-forwards"))
	}
	m.overlay = newConfirm(fmt.Sprintf("%s still open. Quit?", joinAnd(what)), "Quit", doQuit)
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func joinAnd(s []string) string {
	switch len(s) {
	case 0:
		return ""
	case 1:
		return s[0]
	}
	return fmt.Sprintf("%s and %s", s[0], s[1])
}

// ---- pickers --------------------------------------------------------------

func (m *Model) pickContext() tea.Cmd {
	names, cur, err := m.kc.Contexts()
	if err != nil {
		return m.errStatus(err)
	}
	if m.client != nil {
		cur = m.client.Context
	}
	p := newPicker("Switch context", names, cur, false, func(m *Model, v string) tea.Cmd {
		return m.switchContext(v)
	})
	m.overlay = p
	return nil
}

const allNamespaces = "‹all namespaces›"

func (m *Model) pickNamespace() tea.Cmd {
	if m.client == nil {
		return nil
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(10 * time.Second)
		defer cancel()
		names, err := c.Namespaces(ctx)
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			if err != nil {
				// Without permission to list namespaces the name can still
				// be typed.
				names = nil
			}
			sort.Strings(names)
			items := append([]string{allNamespaces}, names...)
			cur := m.ns
			if cur == "" {
				cur = allNamespaces
			}
			m.overlay = newPicker("Switch namespace", items, cur, true, func(m *Model, v string) tea.Cmd {
				if v == allNamespaces {
					v = ""
				}
				return m.setNamespace(v)
			})
			return nil
		}}
	}
}

// pickResource is the ":" palette: jump to any resource by name.
func (m *Model) pickResource() tea.Cmd {
	if m.catalog == nil {
		return nil
	}
	items := []string{}
	index := map[string]kube.Resource{}
	for _, r := range m.catalog.All {
		label := r.Display() + "  " + r.ID()
		if len(r.ShortNames) > 0 {
			label += " (" + joinComma(r.ShortNames) + ")"
		}
		items = append(items, label)
		index[label] = r
	}
	sort.Slice(items, func(i, j int) bool { return naturalLess(items[i], items[j]) })
	items = append([]string{"› Switch context", "› Switch namespace", "› Port forwards", "› Top nodes", "› Top pods", "› Overview", "› Extensions"}, items...)
	for _, v := range m.extensionViews() {
		if v.key != "extensions" {
			items = append(items, "› "+v.label)
			index["› "+v.label] = kube.Resource{Name: "view:" + v.key}
		}
	}
	m.overlay = newPicker("Go to resource", items, "", false, func(m *Model, v string) tea.Cmd {
		switch v {
		case "› Switch context":
			return m.pickContext()
		case "› Switch namespace":
			return m.pickNamespace()
		case "› Port forwards":
			m.openForwardsTab()
			return nil
		case "› Top nodes":
			return m.openTop(true, "")
		case "› Top pods":
			return m.openTop(false, "")
		case "› Overview":
			return m.openOverview()
		case "› Extensions":
			return m.openExtension("extensions")
		}
		if r, ok := index[v]; ok && strings.HasPrefix(r.Name, "view:") {
			return m.openView(strings.TrimPrefix(r.Name, "view:"))
		}
		if r, ok := index[v]; ok {
			m.openList(r, false)
			m.sidebar.reveal(r)
		}
		return nil
	})
	return nil
}

func joinComma(s []string) string {
	out := ""
	for i, x := range s {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

// openView opens a built-in view by key.
func (m *Model) openView(key string) tea.Cmd {
	switch key {
	case "top-nodes":
		return m.openTop(true, "")
	case "top-pods":
		return m.openTop(false, "")
	case "overview":
		return m.openOverview()
	}
	return m.openExtension(key)
}

// activeViewKey is the key of the built-in view in the active tab.
func (m *Model) activeViewKey() string {
	switch t := m.activeTab().(type) {
	case *topTab:
		if t.nodes {
			return "top-nodes"
		}
		if t.node == "" {
			return "top-pods"
		}
	case *dashTab:
		return t.dashKey
	case *helmTab:
		return "ext-helm"
	}
	return ""
}
