package ui

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
	"github.com/dedo1911/kube-periscope/internal/metrics"
)

// filesRes is a pseudo-resource so that files can use the list view
// (sorting, filter, mouse, actions menu).
var filesRes = kube.Resource{Group: "files.kscope", Version: "v1", Name: "files", Kind: "File"}

func isFiles(r kube.Resource) bool { return r.Group == filesRes.Group }

// previewLimit is how much of a file is shown.
const previewLimit = 1 << 20

// fileTab browses the files of a container, or of a persistent volume claim
// through a container that mounts it.
type fileTab struct {
	*listTab
	client *kube.Client
	place  kube.FilePlace
	label  string // tab title
	root   string // ".." stops here
	dir    string
	helper *claimPod // the pod started for this tab, if any

	files    map[string]kube.File
	seq      int    // the listing being waited for
	back     string // entry to select once listed: the directory just left
	loading  bool
	transfer *transfer
	ctx      context.Context
	cancel   context.CancelFunc
}

// claimPod is a pod started to read a claim. It is deleted when the last tab
// that uses it closes: the file list, or an editor on one of its files. Only
// the UI's goroutine uses it.
type claimPod struct {
	tabs int
	del  func()
}

func (h *claimPod) hold() *claimPod {
	if h != nil {
		h.tabs++
	}
	return h
}

func (h *claimPod) release() {
	if h == nil {
		return
	}
	if h.tabs--; h.tabs == 0 {
		cleanups.Go(h.del)
	}
}

// transfer is a running upload or download.
type transfer struct {
	what   string
	total  int64 // 0: unknown
	done   atomic.Int64
	cancel context.CancelFunc
}

type filesMsg struct {
	tab, seq int
	dir      string
	files    []kube.File
	err      error
}

func (m *Model) openFiles(place kube.FilePlace, label, root string, helper *claimPod) tea.Cmd {
	l := newListTabNoWatch(m, filesRes)
	l.extra = []button{}
	ctx, cancel := context.WithCancel(context.Background())
	t := &fileTab{listTab: l, client: m.client, place: place, label: label, root: root, helper: helper.hold(), ctx: ctx, cancel: cancel}
	m.applySavedSort("files", l)
	l.toolbar = t.fileButtons
	m.addTab(t)
	return t.open(root)
}

func (t *fileTab) title() string { return "files " + t.label }

func (t *fileTab) boxTitle(m *Model) string {
	s := "Files · " + t.place.Pod + "/" + t.place.Container + " · " + t.dir
	if t.table != nil {
		s += fmt.Sprintf(" · %d", len(t.rows))
	}
	if t.loading {
		s += " · loading…"
	}
	if tr := t.transfer; tr != nil {
		s += " · " + tr.what + " " + metrics.Bytes(float64(tr.done.Load()))
		if tr.total > 0 {
			s += " of " + metrics.Bytes(float64(tr.total))
		}
	}
	return s
}

func (t *fileTab) close() {
	t.cancel()
	t.helper.release()
}

func (t *fileTab) closeWarning() string {
	if t.transfer == nil {
		return ""
	}
	return "the transfer in progress: " + t.transfer.what
}

// open lists a directory.
func (t *fileTab) open(dir string) tea.Cmd {
	t.seq++
	t.loading = true
	c, p, id, seq, ctx := t.client, t.place, t.tabID, t.seq, t.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		fs, err := c.ListFiles(ctx, p, dir)
		return filesMsg{tab: id, seq: seq, dir: dir, files: fs, err: err}
	}
}

func (t *fileTab) loaded(m *Model, msg filesMsg) tea.Cmd {
	if msg.seq != t.seq {
		return nil
	}
	t.loading = false
	if msg.err != nil {
		if t.table == nil {
			t.dir = msg.dir
			t.apply(kube.Update{Err: msg.err})
		}
		return m.setStatus(msg.dir+": "+msg.err.Error(), true)
	}
	if msg.dir != t.dir {
		t.filter.SetValue("")
		t.cursor, t.offset, t.selKey = 0, 0, t.back
	}
	t.back = ""
	t.dir = msg.dir
	t.files = map[string]kube.File{}
	tb := &kube.Table{Columns: []kube.Column{{Name: "Name"}, {Name: "Size", Type: "integer"}, {Name: "Modified"}, {Name: "Mode"}}}
	for _, f := range msg.files {
		t.files[f.Name] = f
		name, size := f.Name, "-"
		switch {
		case f.Mode.IsDir():
			name += "/"
		case f.IsLink():
			name += " →"
		default:
			size = metrics.Bytes(float64(f.Size))
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: f.Name, Created: f.Modified,
			Cells: []string{name, size, f.Modified.Format("2006-01-02 15:04"), f.Mode.String()}})
	}
	t.apply(kube.Update{Table: tb})
	return nil
}

func (t *fileTab) up() tea.Cmd {
	if t.dir == t.root || t.dir == "/" {
		return nil
	}
	t.back = path.Base(t.dir)
	return t.open(path.Dir(t.dir))
}

// enter opens a directory, or shows a file. A link may be either.
func (t *fileTab) enter(m *Model, name string) tea.Cmd {
	f, ok := t.files[name]
	if !ok {
		return nil
	}
	full := path.Join(t.dir, name)
	switch {
	case f.Mode.IsDir():
		return t.open(full)
	case f.IsLink():
		c, p, ctx, list := t.client, t.place, t.ctx, t.open(full)
		return func() tea.Msg {
			lctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if _, err := c.ListFiles(lctx, p, full); err == nil {
				return list()
			}
			return cmdMsg{on: c, fn: func(m *Model) tea.Cmd { t.loading = false; return t.view(m, full) }}
		}
	case !f.Mode.IsRegular():
		return m.setStatus(name+" is not a regular file", true)
	}
	return t.view(m, full)
}

func (t *fileTab) view(m *Model, full string) tea.Cmd {
	c, p := t.client, t.place
	return m.openCustomText(p.Pod+":"+full, "FILE", func(ctx context.Context) (string, error) {
		b, err := c.ReadFile(ctx, p, full, previewLimit+1)
		if err != nil {
			return "", err
		}
		return previewText(b), nil
	})
}

// previewText is the text of a file, unless it is binary.
func previewText(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 || !utf8.Valid(b[:max(len(b)-utf8.UTFMax, 0)]) {
		return "(binary file: d in the file list downloads it)"
	}
	if len(b) > previewLimit {
		return string(b[:previewLimit]) + "\n… (only the first 1 MiB is shown: d in the file list downloads the file)"
	}
	return string(b)
}

func (t *fileTab) fileButtons(m *Model) []button {
	bs := []button{
		{label: "↑ up", act: func(*Model) tea.Cmd { return t.up() }},
		{label: "↻ refresh", act: func(*Model) tea.Cmd { return t.open(t.dir) }},
	}
	if !m.opts.ReadOnly {
		bs = append(bs, button{label: "upload…", act: t.askUpload}, button{label: "+ directory", act: t.askMakeDir})
	}
	if t.transfer != nil {
		bs = append(bs, button{label: "cancel the transfer", on: true, act: func(*Model) tea.Cmd { t.transfer.cancel(); return nil }})
	}
	return bs
}

func (t *fileTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "backspace", "-":
			return true, t.up()
		case "r", "ctrl+r":
			return true, t.open(t.dir)
		case "u":
			return true, t.askUpload(m)
		case "+":
			return true, t.askMakeDir(m)
		case "ctrl+c":
			if t.transfer != nil {
				t.transfer.cancel()
				return true, nil
			}
		}
	}
	return t.listTab.key(m, k)
}

func (t *fileTab) hints(m *Model) []string {
	if t.filtering {
		return t.listTab.hints(m)
	}
	h := []string{keyHint("⏎", "open"), keyHint("⌫", "up"), keyHint("d", "download")}
	if !m.opts.ReadOnly {
		h = append(h, keyHint("e", "edit"), keyHint("u", "upload"), keyHint("+", "new directory"), keyHint("ctrl+d", "delete"))
	}
	return append(h, keyHint("/", "filter"))
}

// fileActions are the actions on the files of the active tab.
func fileActions(m *Model, row kube.Row) []action {
	t, ok := m.activeTab().(*fileTab)
	if !ok {
		return nil
	}
	return []action{
		{id: "file-open", keys: []string{"enter"}, label: "Open", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd { return t.enter(m, row.Name) }},
		{id: "file-edit", keys: []string{"e"}, label: "Edit", write: true, run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd { return t.edit(m, row.Name) }},
		{id: "file-edit-external", keys: []string{"E"}, label: "Edit in $EDITOR", write: true, run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd {
			return t.editFileExternal(m, row.Name)
		}},
		{id: "file-download", keys: []string{"d"}, label: "Download…", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd { return t.askDownload(m, row.Name) }},
		{id: "copy", keys: []string{"ctrl+y"}, label: "Copy path", run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd {
			full := path.Join(t.dir, row.Name)
			return m.copyText(full, full)
		}},
		{id: "file-delete", keys: []string{"ctrl+d", "delete"}, label: "Delete…", write: true, run: func(m *Model, _ kube.Resource, row kube.Row) tea.Cmd { return t.askRemove(m, row.Name) }},
	}
}

// start runs a transfer in the background; done runs in the UI when it ends.
func (t *fileTab) start(m *Model, what string, total int64, run func(ctx context.Context, tr *transfer) (string, error)) tea.Cmd {
	if t.transfer != nil {
		return m.setStatus("wait for the transfer in progress: "+t.transfer.what, true)
	}
	ctx, cancel := context.WithCancel(t.ctx)
	tr := &transfer{what: what, total: total, cancel: cancel}
	t.transfer = tr
	dir := t.dir
	return func() tea.Msg {
		defer cancel()
		res, err := run(ctx, tr)
		cancelled := ctx.Err() != nil
		return cmdMsg{fn: func(m *Model) tea.Cmd {
			t.transfer = nil
			switch {
			case cancelled:
				return m.setStatus(what+": cancelled", true)
			case err != nil:
				return m.setStatus(what+": "+err.Error(), true)
			}
			status := m.setStatus(res, false)
			if m.tabByID(t.tabID) != nil && t.dir == dir {
				return tea.Batch(status, t.open(dir))
			}
			return status
		}}
	}
}

func (t *fileTab) askDownload(m *Model, name string) tea.Cmd {
	f, ok := t.files[name]
	if !ok {
		return nil
	}
	if !f.Mode.IsDir() && !f.Mode.IsRegular() && !f.IsLink() {
		return m.setStatus(name+" is not a regular file", true)
	}
	base := localName(name, runtime.GOOS)
	def := base
	if home, err := os.UserHomeDir(); err == nil {
		if st, err := os.Stat(filepath.Join(home, "Downloads")); err == nil && st.IsDir() {
			def = "~/Downloads/" + def
		}
	}
	full := path.Join(t.dir, name)
	m.overlay = newPrompt("Download "+full+" to:", def, func(m *Model, v string) tea.Cmd {
		local := expandHome(strings.TrimSpace(v))
		if local == "" {
			return m.setStatus("no file name given", true)
		}
		if st, err := os.Stat(local); err == nil && st.IsDir() {
			local = filepath.Join(local, base)
		}
		total := f.Size
		if f.Mode.IsDir() || f.IsLink() {
			total = 0
		}
		return t.start(m, "downloading "+name, total, func(ctx context.Context, tr *transfer) (string, error) {
			skipped, err := t.client.Download(ctx, t.place, full, f.Mode.IsDir(), local, func(n int64) { tr.done.Add(n) })
			res := "downloaded to " + local
			if len(skipped) > 0 {
				res += fmt.Sprintf(" (without %s)", plural(len(skipped), "link or special file", "links and special files"))
			}
			return res, err
		})
	})
	return nil
}

// localName is the name a file of a container gets on this machine. The
// container is not trusted, and Windows gives a meaning to characters that
// are allowed in the names of Linux: a\..\b is a path there.
func localName(name, goos string) string {
	base := path.Base(name)
	if goos == "windows" {
		base = strings.Map(func(r rune) rune {
			if r < ' ' || strings.ContainsRune(`<>:"/\|?*`, r) {
				return '_'
			}
			return r
		}, base)
	}
	if !filepath.IsLocal(base) { // .. or a device such as NUL
		base = "_" + base
	}
	return base
}

func (t *fileTab) denyWrite(m *Model) tea.Cmd {
	return m.setStatus("files: "+kube.ErrReadOnly.Error(), true)
}

func (t *fileTab) askUpload(m *Model) tea.Cmd {
	if m.opts.ReadOnly {
		return t.denyWrite(m)
	}
	dir, files := t.dir, t.files // of the directory shown now: another may be loading
	m.overlay = newPrompt("Local file or directory to upload to "+dir+":", "", func(m *Model, v string) tea.Cmd {
		local := expandHome(strings.TrimSpace(v))
		st, err := os.Stat(local)
		if local == "" || err != nil {
			return m.setStatus("cannot read "+orDefault(v, "the file: no name given"), true)
		}
		abs, err := filepath.Abs(local)
		if err != nil {
			return m.errStatus(err)
		}
		name := filepath.Base(abs)
		if t.dir == dir {
			files = t.files // read again meanwhile
		}
		old, exists := files[name]
		if exists && old.Mode.IsDir() != st.IsDir() {
			return m.setStatus(name+" exists there and is of another kind", true)
		}
		if !exists {
			return t.upload(m, abs, path.Join(dir, name), st)
		}
		q := "Replace " + path.Join(dir, name) + " with " + abs + "?"
		if st.IsDir() {
			q = "Upload " + abs + " into the existing " + path.Join(dir, name) + "?\nFiles with the same name are replaced."
		}
		m.overlay = newConfirm(q, "Upload", func(m *Model) tea.Cmd { return t.upload(m, abs, path.Join(dir, name), st) })
		return nil
	})
	return nil
}

func (t *fileTab) upload(m *Model, local, full string, st fs.FileInfo) tea.Cmd {
	total := st.Size()
	if st.IsDir() {
		total = 0
	}
	return t.start(m, "uploading "+filepath.Base(local), total, func(ctx context.Context, tr *transfer) (string, error) {
		return "uploaded to " + full, t.client.Upload(ctx, t.place, local, full, func(n int64) { tr.done.Add(n) })
	})
}

func (t *fileTab) askMakeDir(m *Model) tea.Cmd {
	if m.opts.ReadOnly {
		return t.denyWrite(m)
	}
	dir := t.dir
	m.overlay = newPrompt("New directory in "+dir+":", "", func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		if v == "" || strings.Contains(v, "/") {
			return m.setStatus("invalid name", true)
		}
		return t.start(m, "creating "+v, 0, func(ctx context.Context, _ *transfer) (string, error) {
			return v + " created", t.client.MakeDir(ctx, t.place, path.Join(dir, v))
		})
	})
	return nil
}

func (t *fileTab) askRemove(m *Model, name string) tea.Cmd {
	full := path.Join(t.dir, name)
	what := full
	if t.files[name].Mode.IsDir() {
		what += " and everything in it"
	}
	m.overlay = newConfirm("Delete "+what+"\nfrom "+t.place.Pod+"/"+t.place.Container+"?\nThis cannot be undone.", "Delete", func(m *Model) tea.Cmd {
		return t.start(m, "deleting "+name, 0, func(ctx context.Context, _ *transfer) (string, error) {
			return full + " deleted", t.client.RemoveFile(ctx, t.place, full)
		})
	})
	return nil
}

// ---- opening ------------------------------------------------------------------

// podFiles browses the files of a container of a pod or workload.
func (m *Model) podFiles(r kube.Resource, row kube.Row) tea.Cmd {
	return m.withPod(r, row, func(m *Model, pod string, cs []kube.Container) tea.Cmd {
		var names []string
		for _, c := range cs {
			if !c.Init {
				names = append(names, c.Name)
			}
		}
		open := func(m *Model, ct string) tea.Cmd {
			return m.openFiles(kube.FilePlace{Namespace: row.Namespace, Pod: pod, Container: ct}, pod, "/", nil)
		}
		if len(names) == 1 {
			return open(m, names[0])
		}
		m.overlay = newPicker("Container", names, "", false, open)
		return nil
	})
}

// claimFiles browses a persistent volume claim, through a container that
// mounts it or a helper pod.
func (m *Model) claimFiles(_ kube.Resource, row kube.Row) tea.Cmd {
	c, ns, claim := m.client, row.Namespace, row.Name
	return func() tea.Msg {
		ctx, cancel := contextTimeout(15 * time.Second)
		defer cancel()
		use, err := c.ClaimMounts(ctx, ns, claim)
		if err != nil {
			return statusMsg{err.Error(), true}
		}
		return cmdMsg{on: c, fn: func(m *Model) tea.Cmd { return m.pickClaimMount(ns, claim, use) }}
	}
}

const helperPod = "› a helper pod, deleted when the tab is closed"

func (m *Model) pickClaimMount(ns, claim string, use kube.ClaimUse) tea.Cmd {
	if len(use.Mounts) == 0 {
		return m.askClaimPod(ns, claim, use.Node)
	}
	var items []string
	byLabel := map[string]kube.ClaimMount{}
	for _, mt := range use.Mounts {
		l := mt.Pod + "/" + mt.Container + ":" + mt.Path
		if mt.SubPath != "" {
			l += "  (only " + mt.SubPath + " of the volume)"
		}
		if mt.ReadOnly {
			l += "  (read-only)"
		}
		items = append(items, l)
		byLabel[l] = mt
	}
	items = append(items, helperPod)
	m.overlay = newPicker("Read the files of claim "+claim+" through", items, items[0], false, func(m *Model, v string) tea.Cmd {
		if v == helperPod {
			return m.askClaimPod(ns, claim, use.Node)
		}
		mt := byLabel[v]
		return m.openFiles(kube.FilePlace{Namespace: ns, Pod: mt.Pod, Container: mt.Container}, "pvc/"+claim, path.Clean(mt.Path), nil)
	})
	return nil
}

func (m *Model) askClaimPod(ns, claim, node string) tea.Cmd {
	if m.client.ReadOnly {
		return m.setStatus("no running container mounts the claim, and a helper pod cannot be started: "+kube.ErrReadOnly.Error(), true)
	}
	image := m.cfg.filesImage()
	msg := fmt.Sprintf("Start a helper pod to read claim %s?\nA pod (%s) that mounts it is created in namespace %s, and deleted when the tab is closed.", claim, image, ns)
	if node != "" {
		msg += "\nIt runs on node " + node + ", where the volume is in use."
	}
	m.overlay = newConfirm(msg, "Start", func(m *Model) tea.Cmd {
		c := m.client
		return tea.Batch(m.setStatus("starting a pod that mounts "+claim+"…", false), func() tea.Msg {
			ctx, cancel := contextTimeout(3 * time.Minute)
			defer cancel()
			pod, err := c.CreateClaimPod(ctx, ns, claim, node, image)
			if err != nil {
				return statusMsg{"files: " + err.Error(), true}
			}
			cleanup := func() {
				ctx, cancel := contextTimeout(15 * time.Second)
				defer cancel()
				_ = c.DeletePodNow(ctx, ns, pod)
			}
			release := trackStarting(cleanup)
			if err := c.WaitContainerRunning(ctx, ns, pod, "files", 2*time.Minute); err != nil {
				release()
				cleanups.Go(cleanup)
				return statusMsg{"files: " + err.Error(), true}
			}
			return cmdMsg{fn: func(m *Model) tea.Cmd {
				release()
				if m.client != c {
					cleanups.Go(cleanup)
					return nil
				}
				return m.openFiles(kube.FilePlace{Namespace: ns, Pod: pod, Container: "files"}, "pvc/"+claim, kube.ClaimPodPath, &claimPod{del: cleanup})
			}}
		})
	})
	return nil
}
