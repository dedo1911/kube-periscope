package editor

import (
	"strings"
	"testing"
)

// keys types a sequence: single characters, or <name> for named keys.
func keys(e *Editor, seq string) Result {
	var res Result
	for len(seq) > 0 {
		if seq[0] == '<' {
			if end := strings.IndexByte(seq, '>'); end > 1 {
				res = e.Key(seq[1:end])
				seq = seq[end+1:]
				continue
			}
		}
		r := []rune(seq)[0]
		res = e.Key(string(r))
		seq = seq[len(string(r)):]
	}
	return res
}

func TestMotionsAndOperators(t *testing.T) {
	e := New("alpha beta gamma\n  delta: one\nlast")
	keys(e, "w")
	if e.Cursor() != (Pos{0, 6}) {
		t.Fatalf("w → %v", e.Cursor())
	}
	keys(e, "dw")
	if got := string(e.Line(0)); got != "alpha gamma" {
		t.Errorf("dw → %q", got)
	}
	keys(e, "u")
	if got := string(e.Line(0)); got != "alpha beta gamma" {
		t.Errorf("u → %q", got)
	}
	keys(e, "<ctrl+r>")
	if got := string(e.Line(0)); got != "alpha gamma" {
		t.Errorf("redo → %q", got)
	}
	keys(e, "j^")
	if e.Cursor() != (Pos{1, 2}) {
		t.Errorf("j^ → %v", e.Cursor())
	}
	keys(e, "cwgamma<esc>")
	if got := string(e.Line(1)); got != "  gamma: one" {
		t.Errorf("cw → %q", got)
	}
	keys(e, "ggdd")
	if got := e.Text(); got != "  gamma: one\nlast\n" {
		t.Errorf("dd → %q", got)
	}
	keys(e, "p")
	if got := e.Text(); got != "  gamma: one\nalpha gamma\nlast\n" {
		t.Errorf("p → %q", got)
	}
	keys(e, "G$")
	if e.Cursor() != (Pos{2, 3}) {
		t.Errorf("G$ → %v", e.Cursor())
	}
	keys(e, "2k")
	if e.Cursor().Row != 0 {
		t.Errorf("2k → %v", e.Cursor())
	}
}

func TestInsertAutoIndentAndDot(t *testing.T) {
	e := New("spec:")
	keys(e, "A<enter>replicas: 2<esc>")
	if got := e.Text(); got != "spec:\n  replicas: 2\n" {
		t.Fatalf("auto-indent → %q", got)
	}
	keys(e, "o- name: web<enter>image: x<esc>")
	want := "spec:\n  replicas: 2\n  - name: web\n    image: x\n"
	if got := e.Text(); got != want {
		t.Fatalf("list item indent → %q", got)
	}
	keys(e, "gg0x")
	if got := string(e.Line(0)); got != "pec:" {
		t.Errorf("x → %q", got)
	}
	keys(e, ".")
	if got := string(e.Line(0)); got != "ec:" {
		t.Errorf(". → %q", got)
	}
	keys(e, "jdw")
	keys(e, "j.")
	if got := string(e.Line(2)); got != "- name: web" {
		t.Errorf("dw then . → %q", got)
	}
}

func TestVisualAndShift(t *testing.T) {
	e := New("a: 1\nb: 2\nc: 3")
	keys(e, "Vj>")
	if got := e.Text(); got != "  a: 1\n  b: 2\nc: 3\n" {
		t.Errorf("V> → %q", got)
	}
	keys(e, "<<")
	if got := string(e.Line(0)); got != "a: 1" {
		t.Errorf("<< → %q", got)
	}
	keys(e, "Gvly")
	keys(e, "ggP")
	if got := string(e.Line(0)); got != "c:a: 1" {
		t.Errorf("visual yank + P → %q", got)
	}
}

func TestTextObjectsSearchAndCommands(t *testing.T) {
	e := New(`image: "nginx:1.25"` + "\nname: web\nport: 80")
	keys(e, "f:;")
	keys(e, `ci"busybox<esc>`)
	if got := string(e.Line(0)); got != `image: "busybox"` {
		t.Errorf(`ci" → %q`, got)
	}
	keys(e, "/port<enter>")
	if e.Cursor() != (Pos{2, 0}) {
		t.Errorf("search → %v", e.Cursor())
	}
	keys(e, "N")
	if e.Cursor().Row != 2 { // only one match: wraps to itself
		t.Errorf("N → %v", e.Cursor())
	}
	if res := keys(e, ":wq<enter>"); res.Command != "wq" {
		t.Errorf("command %q", res.Command)
	}
	keys(e, ":1<enter>")
	if e.Cursor().Row != 0 {
		t.Errorf(":1 → %v", e.Cursor())
	}
	if res := keys(e, "K"); !res.Doc {
		t.Error("K asks for docs")
	}
}

func TestReadOnlyAndCompletion(t *testing.T) {
	e := New("a: 1")
	e.ReadOnly = true
	keys(e, "dd")
	keys(e, "ix")
	if e.Text() != "a: 1\n" || e.Mode() != Normal {
		t.Errorf("read-only changed: %q %v", e.Text(), e.Mode())
	}
	e.ReadOnly = false
	keys(e, "Go")
	keys(e, "re")
	w, from := e.WordBefore()
	if w != "re" || from != 0 {
		t.Fatalf("word %q at %d", w, from)
	}
	e.SetCompletion([]Item{{Label: "replicas", Insert: "replicas: "}, {Label: "revisionHistoryLimit", Insert: "revisionHistoryLimit: "}}, from)
	keys(e, "<ctrl+n><enter>")
	if got := string(e.Line(1)); got != "revisionHistoryLimit: " {
		t.Errorf("completion → %q", got)
	}
	e.SetCompletion([]Item{{Label: "template", Insert: "template:\n  "}}, 0)
	keys(e, "<esc>")
	if len(e.Items) != 0 {
		t.Error("esc closes the popup")
	}
}

func TestMultilineCompletionIndents(t *testing.T) {
	e := New("spec:\n  con")
	keys(e, "GA")
	_, from := e.WordBefore()
	e.SetCompletion([]Item{{Label: "containers", Insert: "containers:\n- "}}, from)
	keys(e, "<enter>")
	if got := e.Text(); got != "spec:\n  containers:\n  - \n" {
		t.Errorf("multi-line completion → %q", got)
	}
	if e.Cursor() != (Pos{2, 4}) {
		t.Errorf("cursor %v", e.Cursor())
	}
}

func TestClipboardRegister(t *testing.T) {
	e := New("alpha beta\nsecond line\nthird")
	// "+yy yanks the line to the clipboard
	if res := keys(e, `"+yy`); res.Clipboard != "alpha beta\n" {
		t.Errorf(`"+yy → clipboard %q`, res.Clipboard)
	}
	// a plain yank does not touch the clipboard
	if res := keys(e, "yw"); res.Clipboard != "" {
		t.Errorf("yw → clipboard %q", res.Clipboard)
	}
	if e.Register() != "alpha " {
		t.Errorf("register = %q", e.Register())
	}
	// "*d in visual mode: the deleted text goes to the clipboard too
	keys(e, "j0v$")
	if res := keys(e, `"*d`); res.Clipboard != "second line" {
		t.Errorf(`v$"*d → clipboard %q`, res.Clipboard)
	}
	// "a (another register) is accepted and ignored
	if res := keys(e, `"ayy`); res.Clipboard != "" || e.Register() == "" {
		t.Errorf(`"ayy → clipboard %q register %q`, res.Clipboard, e.Register())
	}
	// esc forgets a pending register
	keys(e, `"+<esc>`)
	if res := keys(e, "yy"); res.Clipboard != "" {
		t.Errorf("yy after esc → clipboard %q", res.Clipboard)
	}
}

func TestTabsInPlainText(t *testing.T) {
	e := &Editor{Height: 20, Indent: 2, KeepTabs: true, TabIndent: true}
	e.Reset("all:\n\tcc -o x\tx.c\n")
	if got := string(e.Line(1)); got != "\tcc -o x\tx.c" {
		t.Fatalf("tabs changed on load: %q", got)
	}
	keys(e, "j^")
	if e.Cursor() != (Pos{1, 1}) {
		t.Errorf("^ → %v", e.Cursor())
	}
	keys(e, "A<enter>strip x<esc>")
	if got := string(e.Line(2)); got != "\tstrip x" {
		t.Errorf("a new line takes the tab: %q", got)
	}
	keys(e, "o<tab>y<esc>")
	if got := string(e.Line(3)); got != "\t\ty" {
		t.Errorf("o and the tab key: %q", got)
	}
	keys(e, "<<")
	if got := string(e.Line(3)); got != "\ty" {
		t.Errorf("<< → %q", got)
	}
	keys(e, ">>")
	if got := string(e.Line(3)); got != "\t\ty" {
		t.Errorf(">> → %q", got)
	}
	keys(e, "A<backspace><backspace>")
	if got := string(e.Line(3)); got != "\t" {
		t.Errorf("backspace removes one tab: %q", got)
	}
	keys(e, "<esc>")

	// micro keys
	m := &Editor{Height: 20, Indent: 2, KeepTabs: true, TabIndent: true}
	m.SetKeymap(MicroKeys)
	m.Reset("\tx")
	keys(m, "<end><enter>y<tab>z")
	if got := string(m.Line(1)); got != "\ty\tz" {
		t.Errorf("micro: %q", got)
	}
	keys(m, "<shift+tab>")
	if got := string(m.Line(1)); got != "y\tz" {
		t.Errorf("micro shift+tab: %q", got)
	}

	// YAML keeps converting tabs to spaces
	y := New("a:\n\tb: 1")
	if got := string(y.Line(1)); got != "  b: 1" {
		t.Errorf("yaml: %q", got)
	}
}
