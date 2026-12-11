package kube

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeKubeconfig(t *testing.T, plugin string) *Kubeconfig {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.sh"), []byte(plugin), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `apiVersion: v1
kind: Config
current-context: c
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
contexts: [{name: c, context: {cluster: c, user: u}}, {name: plain, context: {cluster: c, user: p}}]
users:
- name: u
  user: {exec: {apiVersion: client.authentication.k8s.io/v1, command: ./plugin.sh, args: [get-token], env: [{name: FOO, value: bar}]}}
- name: p
  user: {token: abc}
`
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadKubeconfig(path)
}

func TestExecLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake plugin is a shell script")
	}
	kc := writeKubeconfig(t, `#!/bin/sh
read code
echo "prompted $FOO" >&2
case "$KUBERNETES_EXEC_INFO" in *'"interactive":true'*) ;; *) exit 3;; esac
printf '{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":"t-%s"}}' "$code"
`)
	if kc.ExecPlugin("plain") != nil {
		t.Error("token user has no plugin")
	}
	ec := kc.ExecPlugin("")
	if ec == nil || !filepath.IsAbs(ec.Command) || PluginCommand(ec) != "plugin.sh get-token" {
		t.Fatalf("plugin %+v", ec)
	}
	var term bytes.Buffer
	l := &ExecLogin{Context: "c", Exec: ec}
	l.SetStdin(strings.NewReader("42\n"))
	l.SetStdout(&term)
	if err := l.Run(); err != nil {
		t.Fatal(err, term.String())
	}
	if !strings.Contains(term.String(), "prompted bar") {
		t.Errorf("terminal output %q", term.String())
	}

	bad := writeKubeconfig(t, "#!/bin/sh\necho nope\n")
	l = &ExecLogin{Context: "c", Exec: bad.ExecPlugin("c")}
	l.SetStdin(strings.NewReader(""))
	if err := l.Run(); err == nil || !strings.Contains(err.Error(), "did not return a credential") {
		t.Errorf("want credential error, got %v", err)
	}
}
