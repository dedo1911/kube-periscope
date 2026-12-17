package kube

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestParseFiles(t *testing.T) {
	fs_ := parseFiles("81a4 12 1700000000 ./b file.txt\n41ed 4096 1700000000 ./etc\na1ff 7 1700000000 ./link\nnoise\n81a4 0 1700000000 ./a\n")
	var got []string
	for _, f := range fs_ {
		got = append(got, f.Name)
	}
	if strings.Join(got, ",") != "etc,a,b file.txt,link" {
		t.Fatalf("order %v", got)
	}
	if !fs_[0].Mode.IsDir() || fs_[2].Size != 12 || fs_[2].Mode != 0o644 || !fs_[3].IsLink() {
		t.Errorf("%+v", fs_)
	}
}

// localClient runs the commands of the container on this machine.
func localClient(t *testing.T) *Client {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	return &Client{exec: func(ctx context.Context, command []string, in io.Reader, out, errOut io.Writer) error {
		cmd := exec.CommandContext(ctx, command[0], command[1:]...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, errOut
		return cmd.Run()
	}}
}

func TestListFilesWithTheRealTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs the stat of Linux")
	}
	c, dir := localClient(t), t.TempDir()
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "-a $(x).txt"), []byte("hello"), 0o600)
	files, err := c.ListFiles(context.Background(), FilePlace{}, dir)
	if err != nil || len(files) != 2 || files[0].Name != "sub" || files[1].Name != "-a $(x).txt" || files[1].Size != 5 || files[1].Mode != 0o600 {
		t.Fatalf("%+v %v", files, err)
	}
	if fs, err := c.ListFiles(context.Background(), FilePlace{}, filepath.Join(dir, "sub")); err != nil || len(fs) != 0 {
		t.Errorf("empty directory: %v %v", fs, err)
	}
}

func TestCopyFiles(t *testing.T) {
	c, remote, local, ctx, at := localClient(t), t.TempDir(), t.TempDir(), context.Background(), FilePlace{}
	content := bytes.Repeat([]byte("0123456789\n"), 20000)
	src := filepath.Join(local, "src")
	os.WriteFile(src, content, 0o600)
	// a name that a shell would expand
	dst := filepath.Join(remote, "it's $(touch pwned) `x`")
	var sent int64
	if err := c.Upload(ctx, at, src, dst, func(n int64) { sent += n }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, content) || sent != int64(len(content)) {
		t.Fatalf("%d bytes arrived, %d counted", len(got), sent)
	}
	if b, err := c.ReadFile(ctx, at, dst, 10); string(b) != "0123456789" || err != nil {
		t.Errorf("read %q %v", b, err)
	}
	back := filepath.Join(local, "back")
	if _, err := c.Download(ctx, at, dst, false, back, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(back); !bytes.Equal(got, content) {
		t.Error("the download differs")
	}
	if _, err := c.Download(ctx, at, dst, false, back, nil); err == nil {
		t.Error("an existing local file was overwritten")
	}
	if _, err := c.Download(ctx, at, remote+"/nope", false, filepath.Join(local, "nope"), nil); err == nil {
		t.Error("no error for a missing file")
	}
	if _, err := os.Stat(filepath.Join(local, "nope")); err == nil {
		t.Error("a failed download left a file")
	}

	// a directory, both ways
	tree := filepath.Join(local, "tree")
	os.MkdirAll(filepath.Join(tree, "a/b"), 0o755)
	os.WriteFile(filepath.Join(tree, "a/b/f"), []byte("deep"), 0o644)
	if err := c.Upload(ctx, at, tree, remote+"/tree", nil); err != nil {
		t.Fatal(err)
	}
	os.Symlink("/etc/passwd", remote+"/tree/link")
	skipped, err := c.Download(ctx, at, remote+"/tree", true, filepath.Join(local, "tree2"), nil)
	if err != nil || len(skipped) != 1 {
		t.Fatalf("skipped %v, %v", skipped, err)
	}
	if got, _ := os.ReadFile(filepath.Join(local, "tree2/a/b/f")); string(got) != "deep" {
		t.Errorf("got %q", got)
	}

	if err := c.MakeDir(ctx, at, remote+"/new"); err != nil {
		t.Error(err)
	}
	if err := c.RemoveFile(ctx, at, remote+"/tree"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(remote + "/tree"); err == nil {
		t.Error("not deleted")
	}
	if c.RemoveFile(ctx, at, "/x/..") == nil {
		t.Error("/ must not be deleted")
	}
	c.ReadOnly = true
	for name, err := range map[string]error{"upload": c.Upload(ctx, at, src, dst, nil), "delete": c.RemoveFile(ctx, at, dst), "mkdir": c.MakeDir(ctx, at, remote+"/z")} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s in read-only mode: %v", name, err)
		}
	}
}

// remoteClient runs commands like localClient, but like client-go it only
// ends the command's input when reading it fails.
func remoteClient(t *testing.T) *Client {
	t.Helper()
	local := localClient(t)
	return &Client{exec: func(ctx context.Context, command []string, in io.Reader, out, errOut io.Writer) error {
		if in == nil {
			return local.exec(ctx, command, in, out, errOut)
		}
		pr, pw := io.Pipe()
		defer pr.Close()
		go func() {
			_, _ = io.Copy(pw, in)
			pw.Close()
		}()
		return local.exec(ctx, command, pr, out, errOut)
	}}
}

func TestUploadOfAnUnreadableDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	c, src, dst := remoteClient(t), t.TempDir(), filepath.Join(t.TempDir(), "dst")
	for _, d := range []string{"a", "b", "c"} {
		os.Mkdir(filepath.Join(src, d), 0o755)
		os.WriteFile(filepath.Join(src, d, "f"), []byte("x"), 0o644)
	}
	os.Chmod(filepath.Join(src, "b"), 0)
	err := c.Upload(t.Context(), FilePlace{}, src, dst, nil)
	os.Chmod(filepath.Join(src, "b"), 0o755)
	if err == nil || !strings.Contains(err.Error(), "only a part") || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a partial upload: %v", err)
	}
	dst = filepath.Join(t.TempDir(), "dst") // the first one has a b that cannot be read either
	if err := c.Upload(t.Context(), FilePlace{}, src, dst, nil); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "c", "f")); err != nil {
		t.Error(err)
	}
	// the container refuses: its reason is shown, and nothing waits forever
	os.WriteFile(filepath.Join(src, "big"), make([]byte, 1<<20), 0o644)
	if err := c.Upload(t.Context(), FilePlace{}, src, filepath.Join(dst, "a", "f"), nil); err == nil || strings.Contains(err.Error(), "only a part") {
		t.Errorf("over a file: %v", err)
	}
}

func TestUploadInterrupted(t *testing.T) {
	c, dir := localClient(t), t.TempDir()
	short := &Client{exec: func(ctx context.Context, command []string, in io.Reader, out, errOut io.Writer) error {
		return c.exec(ctx, command, io.LimitReader(in, 2), out, errOut) // the connection breaks
	}}
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	os.WriteFile(src, []byte("new content"), 0o600)
	if err := short.Upload(t.Context(), FilePlace{}, src, dst, nil); err == nil {
		t.Error("no error")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Error("a partial new file was left")
	}
	os.WriteFile(dst, []byte("old"), 0o640)
	if err := short.Upload(t.Context(), FilePlace{}, src, dst, nil); err == nil || !strings.Contains(err.Error(), "not changed") {
		t.Errorf("%v", err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "old" {
		t.Errorf("the file was lost: %q", got)
	}
	if err := c.Upload(t.Context(), FilePlace{}, src, dst, nil); err != nil {
		t.Error(err)
	}
	st, _ := os.Stat(dst)
	if got, _ := os.ReadFile(dst); string(got) != "new content" || st.Mode().Perm() != 0o640 {
		t.Errorf("%q %v", got, st.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.kscope-*")); len(left) != 0 {
		t.Errorf("copies left behind: %v", left)
	}
}

func TestExtractTarStaysInside(t *testing.T) {
	for _, name := range []string{"../evil", "/abs", "a/../../evil"} {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
		tw.Write([]byte("x"))
		tw.Close()
		if _, err := extractTar(&b, t.TempDir()); err == nil {
			t.Errorf("%s was extracted", name)
		}
	}
	// a link is not followed by a later entry
	var b bytes.Buffer
	outside, dir := t.TempDir(), t.TempDir()
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: outside})
	tw.WriteHeader(&tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
	tw.Write([]byte("x"))
	tw.Close()
	extractTar(&b, dir)
	if _, err := os.Stat(filepath.Join(outside, "f")); err == nil {
		t.Error("written through a link")
	}
}

func TestUnixMode(t *testing.T) {
	if m := unixMode(0o140755); m&fs.ModeSocket == 0 || m.Perm() != 0o755 {
		t.Error(m)
	}
}

func claimPod(name, node string, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "x"},
		Spec: corev1.PodSpec{NodeName: node,
			Volumes:    []corev1.Volume{{Name: "v", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}},
			Containers: []corev1.Container{{Name: "db", VolumeMounts: []corev1.VolumeMount{{Name: "v", MountPath: "/var/lib/db", SubPath: "pg"}}}, {Name: "side"}}},
		Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: "db", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}},
	}
}

func TestClaimMounts(t *testing.T) {
	pvc := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "x"},
		Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}}}
	pending := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "pending", Namespace: "x"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimPending}}
	cs := fake.NewClientset(pvc, pending, claimPod("db-0", "n1", corev1.PodRunning), claimPod("old", "n2", corev1.PodSucceeded))
	c, ctx := &Client{Core: cs}, context.Background()
	use, err := c.ClaimMounts(ctx, "x", "data")
	if err != nil || len(use.Mounts) != 1 || use.Node != "n1" {
		t.Fatalf("%+v %v", use, err)
	}
	if m := use.Mounts[0]; m.Pod != "db-0" || m.Container != "db" || m.Path != "/var/lib/db" || m.SubPath != "pg" {
		t.Errorf("%+v", m)
	}
	if _, err := c.ClaimMounts(ctx, "x", "pending"); err == nil {
		t.Error("a pending claim has no files")
	}
	name, err := c.CreateClaimPod(ctx, "x", "data", "n1", "busybox")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods("x").Get(ctx, name, metav1.GetOptions{})
	if p.Spec.ActiveDeadlineSeconds == nil || p.Spec.NodeName != "n1" || *p.Spec.AutomountServiceAccountToken {
		t.Errorf("%+v", p.Spec)
	}
	ns, _ := c.CreateNodeShellPod(ctx, "x", "n1", "busybox")
	if p, _ := cs.CoreV1().Pods("x").Get(ctx, ns, metav1.GetOptions{}); p.Spec.ActiveDeadlineSeconds == nil {
		t.Error("a node shell pod without a deadline survives a crash")
	}
}

func TestShellExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip()
	}
	// leaving the shell after a failed command must not open another one
	cmd := exec.Command(ShellCommand[0], ShellCommand[1:]...)
	cmd.Stdin = strings.NewReader("false\nexit\necho again\n")
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "again") || err == nil {
		t.Errorf("output %q, %v", out, err)
	}
}

func TestSetImage(t *testing.T) {
	c, ctx := fakeClient(false), context.Background()
	cts, err := c.Images(ctx, deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(cts) != 1 || cts[0].Image != "web:1" {
		t.Fatalf("%+v", cts)
	}
	if err := c.SetImage(ctx, deployRes, "default", "web", cts[0], "web:9"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetImage(ctx, deployRes, "default", "web", cts[0], "web:10"); err == nil {
		t.Error("changed although the image is no longer the one shown")
	}
	if cts, _ = c.Images(ctx, deployRes, "default", "web"); cts[0].Image != "web:9" {
		t.Errorf("%+v", cts)
	}
}

// The API server keeps a port-forward open after its pod is deleted.
func TestForwardEndsWithItsPod(t *testing.T) {
	for what, p := range map[string]*corev1.Pod{
		"deleted":     nil,
		"terminating": {ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "x", DeletionTimestamp: &metav1.Time{}, Finalizers: []string{"x/y"}}},
		"finished":    {ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "x"}, Status: corev1.PodStatus{Phase: corev1.PodFailed}},
	} {
		cs := fake.NewClientset()
		if p != nil {
			cs = fake.NewClientset(p)
		}
		f := &Forward{Namespace: "x", Pod: "p", stop: make(chan struct{})}
		(&Client{Core: cs}).endWithPod(t.Context(), f)
		select {
		case <-f.stop:
		default:
			t.Errorf("%s: the forward goes on", what)
		}
		if _, err := f.State(); err == nil {
			t.Errorf("%s: no reason given", what)
		}
	}
}

func TestWriteFile(t *testing.T) {
	c, dir, ctx, at := localClient(t), t.TempDir(), context.Background(), FilePlace{}
	file := filepath.Join(dir, "it's $(x).conf")
	os.WriteFile(file, []byte("old content, longer than the new one\n"), 0o640)
	link := filepath.Join(dir, "link")
	os.Symlink(file, link)
	if err := c.WriteFile(ctx, at, link, []byte("new\tline\r\n")); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(file)
	st, _ := os.Lstat(link)
	fst, _ := os.Stat(file)
	if string(got) != "new\tline\r\n" || st.Mode()&fs.ModeSymlink == 0 || fst.Mode().Perm() != 0o640 {
		t.Fatalf("%q, link %v, mode %v", got, st.Mode(), fst.Mode())
	}
	if err := c.WriteFile(ctx, at, file, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); len(got) != 0 {
		t.Errorf("emptied: %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.kscope-*")); len(left) != 0 {
		t.Errorf("copies left behind: %v", left)
	}
	// a directory that cannot take the copy: the copy goes to the temporary directory
	if os.Getuid() != 0 {
		ro := filepath.Join(dir, "ro")
		os.Mkdir(ro, 0o755)
		f := filepath.Join(ro, "f")
		os.WriteFile(f, []byte("x"), 0o600)
		os.Chmod(ro, 0o555)
		defer os.Chmod(ro, 0o755)
		if err := c.WriteFile(ctx, at, f, []byte("yz")); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(f); string(got) != "yz" {
			t.Errorf("%q", got)
		}
	}
	// a directory that cannot take the copy, and the input ends early: the
	// copy goes to the temporary directory and the file stays as it was
	if os.Getuid() != 0 {
		f := filepath.Join(dir, "ro", "f")
		os.Chmod(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte("keep"), 0o600)
		os.Chmod(filepath.Dir(f), 0o555)
		short := &Client{exec: func(ctx context.Context, command []string, in io.Reader, out, errOut io.Writer) error {
			command[len(command)-1] = "100"
			return c.exec(ctx, command, in, out, errOut)
		}}
		if err := short.WriteFile(ctx, at, f, []byte("new")); err == nil || !strings.Contains(err.Error(), "not changed") {
			t.Errorf("%v", err)
		}
		if got, _ := os.ReadFile(f); string(got) != "keep" {
			t.Errorf("a partial write changed the file: %q", got)
		}
	}
	// the input ends early: the file stays as it was
	os.WriteFile(file, []byte("keep"), 0o600)
	short := &Client{exec: func(ctx context.Context, command []string, in io.Reader, out, errOut io.Writer) error {
		command[len(command)-1] = "100" // more than the bytes sent
		return c.exec(ctx, command, in, out, errOut)
	}}
	if err := short.WriteFile(ctx, at, file, []byte("new")); err == nil || !strings.Contains(err.Error(), "not changed") {
		t.Errorf("%v", err)
	}
	if got, _ := os.ReadFile(file); string(got) != "keep" {
		t.Errorf("a partial write changed the file: %q", got)
	}
	if err := (&Client{ReadOnly: true}).WriteFile(ctx, at, file, nil); !errors.Is(err, ErrReadOnly) {
		t.Errorf("read-only: %v", err)
	}
}
