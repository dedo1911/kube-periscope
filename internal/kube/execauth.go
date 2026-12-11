package kube

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Exec credential plugins (kubectl oidc-login, aws eks get-token, ...) may
// need the terminal: a browser login, a prompt. Inside the TUI they cannot
// have it, so Periscope runs the plugin once with the terminal before it
// connects (the plugin then caches its credential) and afterwards tells
// client-go never to make it interactive.

// ExecPlugin returns the exec credential plugin of the context's user, or
// nil when the user authenticates otherwise.
func (k *Kubeconfig) ExecPlugin(context string) *clientcmdapi.ExecConfig {
	raw, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(k.rules,
		&clientcmd.ConfigOverrides{CurrentContext: context}).RawConfig()
	if err != nil {
		return nil
	}
	if context == "" {
		context = raw.CurrentContext
	}
	c, ok := raw.Contexts[context]
	if !ok {
		return nil
	}
	u, ok := raw.AuthInfos[c.AuthInfo]
	if !ok || u.Exec == nil {
		return nil
	}
	ec := u.Exec.DeepCopy()
	// A relative command path is relative to the kubeconfig that set it.
	if strings.ContainsAny(ec.Command, `/`+string(filepath.Separator)) && !filepath.IsAbs(ec.Command) && u.LocationOfOrigin != "" {
		ec.Command = filepath.Join(filepath.Dir(u.LocationOfOrigin), ec.Command)
	}
	return ec
}

// PluginCommand describes the plugin for messages: "kubectl oidc-login".
func PluginCommand(ec *clientcmdapi.ExecConfig) string {
	s := filepath.Base(ec.Command)
	if len(ec.Args) > 0 && !strings.HasPrefix(ec.Args[0], "-") {
		s += " " + ec.Args[0]
	}
	return s
}

// ExecLogin runs an exec credential plugin interactively, as client-go
// would (same arguments, environment and KUBERNETES_EXEC_INFO), with stdin
// and stderr on the terminal; stdout, the credential, is only checked.
type ExecLogin struct {
	Context string
	Exec    *clientcmdapi.ExecConfig

	stdin  io.Reader
	stderr io.Writer
}

func (l *ExecLogin) SetStdin(r io.Reader)  { l.stdin = r }
func (l *ExecLogin) SetStdout(w io.Writer) { l.stderr = w } // messages go to the terminal
func (l *ExecLogin) SetStderr(io.Writer)   {}               // os.Stderr is discarded while the TUI runs

// Run runs the plugin and checks that it printed a credential.
func (l *ExecLogin) Run() error {
	ec := l.Exec
	apiVersion := ec.APIVersion
	if apiVersion == "" {
		apiVersion = "client.authentication.k8s.io/v1"
	}
	info, _ := json.Marshal(map[string]any{
		"apiVersion": apiVersion,
		"kind":       "ExecCredential",
		"spec":       map[string]any{"interactive": true},
	})
	cmd := exec.Command(ec.Command, ec.Args...)
	cmd.Env = append(os.Environ(), "KUBERNETES_EXEC_INFO="+string(info))
	for _, e := range ec.Env {
		cmd.Env = append(cmd.Env, e.Name+"="+e.Value)
	}
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = l.stdin, &out, &errOut
	if l.stderr != nil {
		cmd.Stderr = io.MultiWriter(l.stderr, &errOut)
		fmt.Fprintf(l.stderr, "\r\nkscope: authenticating to context %q with %s…\r\n", l.Context, PluginCommand(ec))
	}
	if err := cmd.Run(); err != nil {
		var notFound *exec.Error
		if hint := strings.TrimSpace(ec.InstallHint); hint != "" && errors.As(err, &notFound) {
			return fmt.Errorf("%s: %w\n%s", PluginCommand(ec), err, hint)
		}
		if last := lastLine(errOut.String()); last != "" {
			return fmt.Errorf("%s: %w: %s", PluginCommand(ec), err, last)
		}
		return fmt.Errorf("%s: %w", PluginCommand(ec), err)
	}
	var cred struct {
		Status *struct {
			Token                 string `json:"token"`
			ClientCertificateData string `json:"clientCertificateData"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out.Bytes(), &cred); err != nil || cred.Status == nil ||
		(cred.Status.Token == "" && cred.Status.ClientCertificateData == "") {
		return fmt.Errorf("%s did not return a credential", PluginCommand(ec))
	}
	return nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
