package ui

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/dedo1911/kube-periscope/internal/term"
)

// These tests drive the whole program on a real cluster, through a terminal
// emulator. They change and delete objects: use a throwaway one.
//
//	kind create cluster --name kscope-test --kubeconfig /tmp/kind
//	kubectl --kubeconfig /tmp/kind apply -f internal/ui/testdata/cluster.yaml
//	KSCOPE_TEST_KUBECONFIG=/tmp/kind go test ./internal/ui -run Cluster -v

type liveApp struct {
	t *testing.T
	s *term.Session
	p *tea.Program
	m *Model
}

func startLive(t *testing.T, o Options) *liveApp {
	t.Helper()
	o.Kubeconfig = os.Getenv("KSCOPE_TEST_KUBECONFIG")
	if o.Kubeconfig == "" {
		t.Skip("KSCOPE_TEST_KUBECONFIG is not set")
	}
	a := &liveApp{t: t, m: New(o)}
	a.s = term.New(1, 160, 45, func(in io.Reader, out io.Writer) error {
		a.p = tea.NewProgram(a.m, tea.WithInput(in), tea.WithOutput(out), tea.WithAltScreen(), tea.WithoutSignalHandler())
		a.m.SetSender(a.p.Send)
		go a.p.Send(tea.WindowSizeMsg{Width: 160, Height: 45})
		_, err := a.p.Run()
		return err
	}, nil, func() {})
	a.s.Start()
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("last screen:\n%s", a.screen())
		}
		if a.p != nil {
			a.p.Kill()
		}
		for _, tb := range a.m.tabs {
			tb.close()
		}
		a.m.stopForwards()
		WaitCleanups(20 * time.Second)
	})
	return a
}

func (a *liveApp) screen() string { return ansi.Strip(a.s.Render(160, 45, false)) }

// see waits until every text is on the screen.
func (a *liveApp) see(texts ...string) {
	a.t.Helper()
	a.until("see "+strings.Join(texts, " + "), 60*time.Second, func(s string) bool {
		for _, x := range texts {
			if !strings.Contains(s, x) {
				return false
			}
		}
		return true
	})
}

func (a *liveApp) until(what string, d time.Duration, ok func(string) bool) {
	a.t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok(a.screen()) {
			return
		}
	}
	a.t.Fatalf("timeout: %s", what)
}

// keys types each argument, giving the program the time to react.
func (a *liveApp) keys(ks ...string) {
	for _, k := range ks {
		a.s.Write([]byte(k))
		time.Sleep(250 * time.Millisecond)
	}
}

// list opens a resource through the ":" palette and selects an object.
func (a *liveApp) list(resource, object string) {
	a.t.Helper()
	a.keys(":")
	a.see("Go to resource")
	a.keys(resource, "\r")
	a.until("the list of "+resource, 20*time.Second, func(s string) bool { return !strings.Contains(s, "Go to resource") })
	a.see(object)
	a.keys("/", "\x15", object, "\r")
}

const enter, esc, ctrlD, ctrlG = "\r", "\x1b", "\x04", "\x07"

func TestClusterLogsAndShell(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("web-", "db-0", "crash", "● live")
	a.list("pods (po)", "db-0")
	a.keys("s")
	a.see("sh db-0")
	time.Sleep(2 * time.Second)
	a.keys("echo $((40+2))-ok; cat /data/sub/file.txt\r")
	a.see("42-ok", "content")
	a.keys("false\r", "exit\r")
	a.see("exited")
	a.keys("x")

	a.list("deployments deploy", "web")
	a.keys("l")
	a.see("logger", `"msg":"tick"`, "streaming")
	a.keys("J")
	a.see("INFO tick n=")
	a.keys("&", "n=1", enter)
	a.until("only filtered lines", 10*time.Second, func(s string) bool { return strings.Contains(s, "& n=1") })
	a.keys("w", "x")
	a.keys("l")
	a.see("INFO tick")
	if !a.m.state.Logs.NoWrap || !a.m.state.Logs.JSON {
		t.Error("the preferences of the logs were not kept")
	}
}

func TestClusterFilesAndClaim(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("● live")
	a.list("persistentvolumeclaims", "data-db-0")
	a.keys("F")
	a.see("Read the files of claim", "db-0/db:/data")
	a.keys(enter)
	a.see("Files · db-0/db · /data", "sub/", "link →")
	a.keys(enter)
	a.see("file.txt")

	// upload, then download it again
	dir := t.TempDir()
	content := strings.Repeat("0123456789abcdef\n", 100000)
	src := filepath.Join(dir, "up load.txt")
	if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	a.keys("u", src, enter)
	a.see("uploaded to /data/sub/up load.txt", "1.6Mi")
	a.keys("/", "\x15", "up", enter, "d")
	a.see("Download /data/sub/up load.txt")
	back := filepath.Join(dir, "back")
	a.keys("\x15", back, enter)
	a.see("downloaded to")
	if got, err := os.ReadFile(back); err != nil || string(got) != content {
		t.Errorf("%d bytes came back, %v", len(got), err)
	}
	a.keys(ctrlD, "y")
	a.see("deleted")
	a.keys(esc, "\x7f")
	a.see("Files · db-0/db · /data")

	// the directory, as an archive
	a.keys("/", "\x15", "sub", enter, "d", "\x15", filepath.Join(dir, "tree"), enter)
	a.see("downloaded to")
	if got, _ := os.ReadFile(filepath.Join(dir, "tree", "file.txt")); string(got) != "content\n" {
		t.Errorf("file.txt holds %q", got)
	}

	// through a helper pod, with the tools of busybox
	a.list("persistentvolumeclaims", "data-db-0")
	a.keys("F")
	a.see("a helper pod")
	a.keys("helper", enter)
	a.see("Start a helper pod")
	a.keys("y")
	a.see("Files · kscope-files-", "sub/", "link →")
	a.keys("/", "link", enter, enter)
	a.see("/data/link", "file.txt")
	a.keys(enter)
	a.see("FILE · ", "content")
	a.keys("x") // the file
	a.see("/data/link")
	f, ok := a.m.activeTab().(*fileTab)
	if !ok || !strings.HasPrefix(f.place.Pod, "kscope-files-") {
		t.Fatalf("active tab %T", a.m.activeTab())
	}
	a.keys("x") // the browser: its pod goes with it
	a.until("the helper pod deleted", 30*time.Second, func(string) bool {
		_, err := f.client.Core.CoreV1().Pods("demo").Get(t.Context(), f.place.Pod, metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	})

	a.list("pods (po)", "distroless")
	a.keys("F")
	a.see("the container has no shell")
}

func TestClusterForwardFollowsThePod(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("● live")
	a.list("pods (po)", "web-")
	a.keys("f")
	a.see("Port forward pod/web-")
	a.keys("\x15", "18080:8080", enter)
	a.see("forwarding localhost:18080")
	pod := a.m.forwards[0].name
	a.keys("/", "\x15", pod, enter, ctrlD)
	a.see("Delete pod/" + pod)
	a.keys("y")
	a.see("deleted")
	a.keys("P")
	a.until("the new pod", 60*time.Second, func(s string) bool {
		return strings.Contains(s, "● active web-") // a pod with another name
	})
	a.keys("d")
	a.see("No port-forwards")
}

func TestClusterBulkImageAndHistory(t *testing.T) {
	a := startLive(t, Options{Namespace: "demo"})
	a.see("● live")
	a.list("deployments deploy", "web")
	a.keys("i")
	a.see("Change the image of", "http", "logger")
	a.keys("logger", enter)
	a.see("New image of container logger")
	a.keys("\x15", "busybox:1.36", enter)
	a.see("logger now uses busybox:1.36")
	time.Sleep(time.Second)
	a.keys("h")
	a.see("Rollout history", "busybox:1.36")
	a.keys("\x1b[B", enter)
	a.see("Roll deployment/web in demo back to revision", "-    image: busybox:1.36", "+    image: busybox:1.37")
	a.keys("y")
	a.see("rolled back to revision")
	a.keys(" ", "S")
	a.see("Scale 1 deployments to replicas")
	a.keys("3", enter)
	a.see("demo/web")
	a.keys("y")
	a.see("✓ demo/web", "✓ done")
	a.keys("x")
	a.see("3/3")
	a.keys(":", "overview", enter)
	a.see("Capacity", "auto: 10s")
}

// Needs Argo CD and an application called guestbook, not synced yet.
func TestClusterArgoCD(t *testing.T) {
	if os.Getenv("KSCOPE_TEST_ARGOCD") == "" {
		t.Skip("KSCOPE_TEST_ARGOCD is not set")
	}
	a := startLive(t, Options{Namespace: "argocd"})
	a.see("● live")
	a.keys(":", "argo cd", enter)
	a.see("Applications · 1", "OutOfSync", "guestbook")
	a.list("applications", "guestbook")
	a.keys("=")
	a.see("Out of sync:", "guestbook-ui")
	a.keys("x", enter)
	a.see("Out of sync or not healthy", "Deployment", "default/guestbook-ui", "manual")
	a.keys("x", "R")
	a.see("Sync application/guestbook", "Dry run")
	a.keys("\x1b[B", "\x1b[A", enter)
	a.see("sync requested")
	a.keys(enter)
	a.until("synced", 90*time.Second, func(s string) bool {
		return strings.Contains(s, "Synced") && strings.Contains(s, "Last sync") && strings.Contains(s, "Succeeded")
	})
}
