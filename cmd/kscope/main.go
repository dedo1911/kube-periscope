// kscope is Periscope: a terminal UI for Kubernetes with a Lens-like layout
// (resource tree on the left, tabs on the right), keyboard and mouse driven.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/klog/v2"

	"github.com/dedo1911/kube-periscope/internal/ui"
)

var version = "dev"

func main() {
	var opts ui.Options
	flag.StringVar(&opts.Context, "context", "", "kubeconfig context to use (default: current context)")
	flag.StringVar(&opts.Namespace, "namespace", "", "namespace to show (default: the context's namespace)")
	flag.StringVar(&opts.Namespace, "n", "", "shorthand for --namespace")
	flag.BoolVar(&opts.AllNamespaces, "all-namespaces", false, "start with all namespaces")
	flag.BoolVar(&opts.AllNamespaces, "A", false, "shorthand for --all-namespaces")
	flag.StringVar(&opts.Kubeconfig, "kubeconfig", "", "kubeconfig file (default: $KUBECONFIG or ~/.kube/config)")
	flag.BoolVar(&opts.ReadOnly, "read-only", false, "disable every action that changes the cluster (edit, delete, scale, restart, shell, cordon)")
	noMouse := flag.Bool("no-mouse", false, "disable mouse support (keeps the terminal's native text selection)")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Periscope %s: a terminal UI for Kubernetes\n\nUsage: kscope [flags]\n\n", version)
		flag.PrintDefaults()
	}
	flag.Parse()

	if *showVersion {
		fmt.Println("kscope", version)
		return
	}
	opts.Mouse = !*noMouse
	opts.Version = version

	// client-go logs to stderr, which would corrupt the screen.
	klog.SetOutput(io.Discard)
	klog.LogToStderr(false)

	m := ui.New(opts)
	topts := []tea.ProgramOption{tea.WithAltScreen()}
	if opts.Mouse {
		topts = append(topts, tea.WithMouseCellMotion())
	}
	p := tea.NewProgram(m, topts...)
	m.SetSender(p.Send)
	// Exec credential plugins that client-go runs (token refresh) write to
	// os.Stderr, which would draw over the screen: discard it while the TUI
	// runs. Interactive logins get the terminal on their own (ExecLogin).
	stderr := os.Stderr
	if null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		os.Stderr = null
	}
	_, err := p.Run()
	os.Stderr = stderr
	if err != nil {
		fmt.Fprintln(os.Stderr, "kscope:", err)
		os.Exit(1)
	}
}
