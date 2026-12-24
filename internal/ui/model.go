// Package ui is the Bubble Tea application: a Lens-like layout with the
// resource tree on the left and tabs (resource lists, YAML, describe, logs,
// shells, port-forwards) on the right, driven by keyboard and mouse.
package ui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/loki"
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
	StatePath     string // session state file; "" keeps nothing
	Config        *Config
	ConfigErr     error // shown once connected
}

// Messages.
type (
	connectedMsg struct {
		seq     int // the connection attempt it answers (Model.connSeq)
		client  *kube.Client
		catalog *kube.Catalog
		err     error
		reload  bool // only the API resources were read again
	}
	listUpdateMsg struct {
		tab, watch int // the tab and which of its watches (listTab.watch)
		u          kube.Update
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
	permsMsg       struct{} // permissions checked: redraw
	dirtyMsg       struct{}
	tickMsg        struct{}
	// cmdMsg runs fn inside Update. With on set it is dropped when Periscope
	// has connected elsewhere meanwhile: what it would open or ask is about
	// an object of another cluster.
	cmdMsg struct {
		on *kube.Client
		fn func(m *Model) tea.Cmd
	}
)

// Model is the root Bubble Tea model.
type Model struct {
	opts Options
	kc   *kube.Kubeconfig
	cfg  *Config
	keys keymap

	permQueue []kube.Access // permissions to ask for, found while drawing

	client     *kube.Client
	catalog    *kube.Catalog
	connecting bool
	connSeq    int // the current connection attempt: answers of older ones are dropped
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
	loki         *loki.Client
	authed       map[string]bool         // contexts whose exec plugin already ran with the terminal
	bastions     map[string]kube.Bastion // contexts behind kubectl-bastion

	state        *savedState
	stateSaved   string   // last JSON written
	pendingViews []string // restored views waiting for their service (Alertmanager, OpenCost)

	forwards []*forward
	closing  bool // Shutdown ran: the state was saved with the tabs still open

	focus       focusArea
	showSidebar bool
	prefix      bool
	overlay     overlay
	editorKeys  editor.Keymap // keys of the editor tabs opened next

	status    string
	statusErr bool
	statusSeq int

	w, h int

	send  func(tea.Msg)
	dirty chan struct{}

	// Click areas from the last render.
	tabX     [][3]int // per visible tab: start, close-button start, end
	tabStart int      // index of the first visible tab
	ctxX     [2]int
	nsX      [2]int
	helpX    [2]int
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
	m.cfg = opts.Config
	if m.cfg == nil {
		m.cfg = &Config{}
	}
	m.keys = newKeymap(m.cfg)
	m.editorKeys, _ = editor.ParseKeymap(m.cfg.EditorKeys)
	applyTheme(m.cfg.theme())
	m.state = loadState(opts.StatePath)
	if m.opts.Context == "" && m.state.Context != "" {
		if names, _, err := m.kc.Contexts(); err == nil && slices.Contains(names, m.state.Context) {
			m.opts.Context = m.state.Context
		}
	}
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
	seq     int
	context string
	err     error
}

// connectCmd connects to context. When its user authenticates with an exec
// credential plugin (kubectl oidc-login, ...), the plugin first runs with
// the terminal, so that a browser login or a prompt works and the plugin
// caches its credential; then the connection is made.
func (m *Model) connectCmd(context string) tea.Cmd {
	m.connSeq++
	seq := m.connSeq
	ec := m.kc.ExecPlugin(context)
	if ec == nil || m.authed[context] {
		return m.dialCmd(context)
	}
	name := context
	if name == "" {
		_, name, _ = m.kc.Contexts()
	}
	login := &kube.ExecLogin{Context: name, Exec: ec}
	return m.handOver(tea.Exec(login, func(err error) tea.Msg { return authDoneMsg{seq, context, err} }))
}

// handOver runs cmd, a tea.Exec or tea.ExecProcess that gives the terminal
// to another program, and turns the mouse back on when it returns: Bubble
// Tea turns the mouse off for the other program and does not restore it.
func (m *Model) handOver(cmd tea.Cmd) tea.Cmd {
	if !m.opts.Mouse {
		return cmd
	}
	return tea.Sequence(cmd, tea.EnableMouseCellMotion)
}

func (m *Model) dialCmd(context string) tea.Cmd {
	kc, seq := m.kc, m.connSeq
	name := context
	if name == "" {
		_, name, _ = kc.Contexts()
	}
	ro := m.opts.ReadOnly || m.cfg.contextRule(name).ReadOnly
	return func() tea.Msg {
		c, err := kc.Connect(context, ro)
		if err != nil {
			return connectedMsg{seq: seq, err: err}
		}
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		cat, err := c.Discover(ctx)
		if err != nil {
			return connectedMsg{seq: seq, client: c, err: err}
		}
		return connectedMsg{seq: seq, client: c, catalog: cat}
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
	if msg.seq != m.connSeq {
		// The answer of a connection given up for another one. Taking its
		// client would send the next actions to the wrong cluster.
		return nil
	}
	if msg.reload && msg.err != nil {
		return m.setStatus("cannot reload the API resources: "+msg.err.Error(), true) // still connected
	}
	m.connecting = false
	if msg.err != nil {
		m.connErr = msg.err
		if msg.client != nil {
			m.client = msg.client
		}
		m.bastions = m.kc.BastionContexts()
		name := m.opts.Context
		if name == "" {
			_, name, _ = m.kc.Contexts()
		}
		if _, ok := m.bastions[name]; ok {
			return m.setStatus("cannot connect: "+msg.err.Error()+" · behind a bastion: T in Contexts opens the tunnel with the terminal", true)
		}
		return m.setStatus("cannot connect: "+msg.err.Error(), true)
	}
	m.connErr = nil
	m.bastions = m.kc.BastionContexts()
	first := m.client == nil
	m.client, m.catalog = msg.client, msg.catalog
	if first {
		switch {
		case m.opts.AllNamespaces:
			m.ns = ""
		case m.opts.Namespace != "":
			m.ns = m.opts.Namespace
		default:
			if ns, ok := m.savedNamespace(m.client.Context); ok {
				m.ns = ns
			} else {
				m.ns = m.kc.DefaultNamespace(m.client.Context)
			}
		}
	}
	m.sidebar.setCatalog(m.catalog)
	m.sidebar.setExtensions(m.extensionViews())
	var restore tea.Cmd
	if len(m.tabs) == 0 {
		var ok bool
		if ok, restore = m.restoreTabs(m.client.Context); !ok {
			if r, ok := m.catalog.Find("pods"); ok {
				m.openList(r, false)
			}
		}
	}
	if !msg.reload {
		restore = tea.Batch(restore, m.restoreForwards(m.client.Context))
	}
	status := m.setStatus("connected to "+m.client.Context, false)
	if m.opts.ConfigErr != nil {
		status = m.setStatus("configuration: "+m.opts.ConfigErr.Error(), true)
		m.opts.ConfigErr = nil
	}
	return tea.Batch(restore, m.detectServices(), status)
}

// switchContext closes everything and connects to another context.
func (m *Model) switchContext(name string) tea.Cmd {
	if m.client != nil && name == m.client.Context {
		return nil
	}
	return m.leaveFor(name)
}

// leaveFor connects to another context, asking first when that would lose
// something (unsaved edits, a running drain, open shells).
func (m *Model) leaveFor(name string) tea.Cmd {
	lost := m.wouldLose()
	if len(lost) == 0 {
		return m.connectTo(name)
	}
	m.overlay = newConfirm(lostMessage(lost)+"\nConnect to "+name+" anyway?", "Connect", func(m *Model) tea.Cmd {
		return m.connectTo(name)
	})
	return nil
}

// reconnect connects to the current context again (its kubeconfig entry
// changed: put behind a bastion, ...). The tabs are restored.
func (m *Model) reconnect() tea.Cmd {
	name := m.opts.Context
	if m.client != nil {
		name = m.client.Context
	}
	delete(m.authed, name) // a new exec plugin may need the terminal
	return m.leaveFor(name)
}

func (m *Model) connectTo(name string) tea.Cmd {
	m.saveState() // keep the tabs of the context we leave
	for _, t := range m.tabs {
		t.close()
	}
	m.tabs, m.active = nil, 0
	m.stopForwards()
	m.client, m.catalog = nil, nil
	m.prom, m.promChecked, m.promPending = nil, false, false
	m.alertmanager, m.opencost, m.linstor = nil, nil, nil
	m.loki = nil
	m.sidebar.setCatalog(nil)
	m.connecting = true
	m.opts.Context = name
	m.pendingViews = nil
	m.ns = m.kc.DefaultNamespace(name)
	if ns, ok := m.savedNamespace(name); ok {
		m.ns = ns
	}
	m.opts.Namespace, m.opts.AllNamespaces = "", false
	return m.connectCmd(name)
}

// rediscover reloads the API resources (new CRDs, ...).
func (m *Model) rediscover() tea.Cmd {
	if m.client == nil {
		return nil
	}
	c, seq := m.client, m.connSeq
	return func() tea.Msg {
		ctx, cancel := contextTimeout(20 * time.Second)
		defer cancel()
		cat, err := c.Discover(ctx)
		return connectedMsg{seq: seq, client: c, catalog: cat, err: err, reload: true}
	}
}

// setNamespace changes the namespace of every open list (as in Lens).
func (m *Model) setNamespace(ns string) tea.Cmd {
	m.ns = ns
	var cmds []tea.Cmd
	for _, t := range m.tabs {
		switch t := t.(type) {
		case *listTab:
			if t.res.Namespaced && t.fieldSel == "" {
				t.retarget(m, ns)
			}
		case *topTab:
			cmds = append(cmds, t.retargetNS(m, ns))
		case *helmTab:
			cmds = append(cmds, t.retargetNS(m, ns))
		case *dashTab:
			if !strings.HasPrefix(t.dashKey, "scan:") { // of an image, and slow
				cmds = append(cmds, refetch(m, t))
			}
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

// askCloseTab closes tab i, asking first when that would lose something.
func (m *Model) askCloseTab(i int) {
	if i < 0 || i >= len(m.tabs) {
		return
	}
	t := m.tabs[i]
	w := closeWarning(t)
	if w == "" {
		m.closeTab(i)
		return
	}
	m.overlay = newConfirm(lostMessage([]string{w})+"\nClose the tab anyway?", "Close", func(m *Model) tea.Cmd {
		for j, tb := range m.tabs { // it may have moved meanwhile
			if tb == t {
				m.closeTab(j)
				break
			}
		}
		return nil
	})
}

// closeTab closes tab i at once.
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

// Shutdown saves the state and closes every tab and port-forward, deleting the
// helper pods. Call it again once the program has ended: it may have ended on
// a signal or an error, or have opened something after quitting.
func (m *Model) Shutdown() {
	if !m.closing {
		m.saveState()
		m.closing = true
	}
	for _, t := range m.tabs {
		t.close()
	}
	m.tabs, m.active = nil, 0
	m.stopForwards()
}

func (m *Model) quit() tea.Cmd {
	doQuit := func(m *Model) tea.Cmd {
		m.Shutdown()
		return tea.Quit
	}
	lost := m.wouldLose()
	if len(lost) == 0 {
		return doQuit(m)
	}
	m.overlay = newConfirm(lostMessage(lost)+"\nQuit anyway?", "Quit", doQuit)
	return nil
}

// closeWarner is implemented by tabs whose closing can lose work; the text
// says what ("" when nothing would be lost).
type closeWarner interface{ closeWarning() string }

func closeWarning(t tab) string {
	if w, ok := t.(closeWarner); ok {
		return w.closeWarning()
	}
	return ""
}

// wouldLose lists what closing every tab and connection would lose.
func (m *Model) wouldLose() []string {
	var out []string
	shells := 0
	for _, t := range m.tabs {
		if s, ok := t.(*termTab); ok {
			if dead, _ := s.sess.Exited(); !dead {
				shells++
			}
		}
		if w := closeWarning(t); w != "" {
			out = append(out, w)
		}
	}
	if shells > 0 {
		out = append(out, plural(shells, "open shell", "open shells"))
	}
	if n := m.activeForwards(); n > 0 {
		out = append(out, plural(n, "active port-forward", "active port-forwards"))
	}
	return out
}

func lostMessage(lost []string) string {
	return "This would end:\n  • " + strings.Join(lost, "\n  • ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", one)
	}
	return fmt.Sprintf("%d %s", n, many)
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
	items := append([]string{manageContexts}, names...)
	p := newPicker("Switch context", items, cur, false, func(m *Model, v string) tea.Cmd {
		if v == manageContexts {
			return m.openContexts()
		}
		return m.switchContext(v)
	})
	m.overlay = p
	return nil
}

const allNamespaces = "‹all namespaces›"

const manageContexts = "› Manage contexts (kubeconfig)…"

func (m *Model) pickNamespace() tea.Cmd {
	if m.client == nil {
		return nil
	}
	c := m.client
	return func() tea.Msg {
		ctx, cancel := contextTimeout(10 * time.Second)
		defer cancel()
		names, err := c.Namespaces(ctx)
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd {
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
		// not connected: only what works without a cluster
		m.overlay = newPicker("Go to", []string{"› Switch context", "› Manage contexts (kubeconfig)", "› kubectl plugins (krew)"}, "", false, func(m *Model, v string) tea.Cmd {
			switch v {
			case "› Switch context":
				return m.pickContext()
			case "› kubectl plugins (krew)":
				return m.openPlugins()
			}
			return m.openContexts()
		})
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
	items = append([]string{"› Switch context", "› Manage contexts (kubeconfig)", "› kubectl plugins (krew)", "› Switch namespace", "› Port forwards", "› Top nodes", "› Top pods", "› Overview", "› Images", "› API deprecations", "› Who can… (RBAC)", "› Permissions (RBAC)", "› Extensions"}, items...)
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
		case "› Manage contexts (kubeconfig)":
			return m.openContexts()
		case "› kubectl plugins (krew)":
			return m.openPlugins()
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
		case "› Images":
			return m.openImages()
		case "› API deprecations":
			return m.openDeprecations()
		case "› Who can… (RBAC)":
			return m.askWhoCan()
		case "› Permissions (RBAC)":
			return m.openPermissions()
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
	case "contexts":
		return m.openContexts()
	case "plugins":
		return m.openPlugins()
	case whoCanView:
		return m.askWhoCan()
	case permissionsView:
		return m.openPermissions()
	case imagesView:
		return m.openImages()
	case deprecationsView:
		return m.openDeprecations()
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
	case *imagesTab:
		return imagesView
	case *contextsTab:
		return "contexts"
	case *pluginsTab:
		return "plugins"
	}
	return ""
}
