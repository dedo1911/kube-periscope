package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// CustomCommand is a command of the user's configuration, offered as an
// action on objects. The object is passed in the environment ($NAME,
// $NAMESPACE, ...), so its values are never read as shell code.
type CustomCommand struct {
	Name      string   `json:"name"`
	Key       string   `json:"key,omitempty"`
	Command   string   `json:"command"`
	Resources []string `json:"resources,omitempty"` // plural, kind, short name or ID; none: every resource
	Output    string   `json:"output,omitempty"`    // terminal (default): it gets the terminal; tab: its output goes to a tab
	Confirm   bool     `json:"confirm,omitempty"`
	ReadOnly  bool     `json:"readOnly,omitempty"` // it changes nothing: allowed with --read-only
}

func (c CustomCommand) validate() error {
	switch {
	case strings.TrimSpace(c.Name) == "":
		return errors.New("commands: a command has no name")
	case strings.TrimSpace(c.Command) == "":
		return fmt.Errorf("commands: %s has no command", c.Name)
	case c.Output != "" && c.Output != "terminal" && c.Output != "tab":
		return fmt.Errorf("commands: %s: output is %q, want terminal or tab", c.Name, c.Output)
	}
	return nil
}

func (c CustomCommand) applies(r kube.Resource) bool {
	if len(c.Resources) == 0 {
		return true
	}
	return slices.ContainsFunc(c.Resources, func(s string) bool {
		s = strings.ToLower(strings.TrimSpace(s))
		return s == r.ID() || s == r.Name || s == strings.ToLower(r.Kind) || slices.Contains(r.ShortNames, s)
	})
}

// customActions are the configured commands that apply to r.
func (m *Model) customActions(r kube.Resource) []action {
	var out []action
	for _, c := range m.cfg.Commands {
		if !c.applies(r) {
			continue
		}
		keys := parseKeys(c.Key)
		if len(keys) == 0 {
			keys = []string{""}
		}
		out = append(out, action{keys: keys, label: c.Name, write: !c.ReadOnly, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.runCustom(c, r, row)
		}})
	}
	return out
}

// customEnv is what a command gets to know about the object.
func (m *Model) customEnv(r kube.Resource, row kube.Row) []string {
	env := []string{
		"NAME=" + row.Name, "NAMESPACE=" + row.Namespace, "CONTEXT=" + m.client.Context,
		"KIND=" + r.Kind, "RESOURCE=" + r.Name, "GROUP=" + r.Group, "VERSION=" + r.Version, "OBJECT_UID=" + row.UID,
	}
	if m.opts.Kubeconfig != "" {
		env = append(env, "KUBECONFIG="+m.opts.Kubeconfig)
	}
	return env
}

func shellCommand(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "powershell", "-NoProfile", "-Command", command)
	}
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func (m *Model) runCustom(c CustomCommand, r kube.Resource, row kube.Row) tea.Cmd {
	env := append(os.Environ(), m.customEnv(r, row)...)
	run := func(m *Model) tea.Cmd {
		if c.Output == "tab" {
			t := newOutputTab(m, strings.ToLower(c.Name)+" "+row.Name, "COMMAND", c.Name+" · "+objName(r, row))
			m.addTab(t)
			cmd := shellCommand(t.ctx, c.Command)
			cmd.Env, cmd.Stdout, cmd.Stderr = env, t, t
			go func() { t.finish(cmd.Run()) }()
			return nil
		}
		cmd := shellCommand(context.Background(), c.Command)
		cmd.Env = env
		return m.handOver(tea.ExecProcess(cmd, func(err error) tea.Msg {
			if err != nil {
				return statusMsg{c.Name + ": " + err.Error(), true}
			}
			return statusMsg{c.Name + ": done", false}
		}))
	}
	if !c.Confirm {
		return run(m)
	}
	if c.ReadOnly {
		m.overlay = newConfirm(c.Name+" on "+objName(r, row)+"?\n"+c.Command, "Run", run)
		return nil
	}
	m.ask(row.Name, c.Name+" on "+objName(r, row)+"?\n"+c.Command, "Run", run)
	return nil
}
