package ui

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"sigs.k8s.io/yaml"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

// Config is the user configuration, read from config.yaml next to the
// session state (~/.config/kscope/config.yaml, or $KSCOPE_CONFIG).
//
//	theme:
//	  name: default        # default, light or mono
//	  accent: "39"         # any color of the theme, as an ANSI 256 number or #rrggbb
//	keys:
//	  logs: L              # action or command → key ("" or "none" disables it)
//	  quit: ctrl+q
//	debugImage: nicolaka/netshoot
//	nodeShellImage: busybox:1.37
//	nodeShellNamespace: default
//	confirmApply: true     # :w in the editor shows the diff and asks first
//	filesImage: busybox:1.37 # helper pods that read a volume claim
//	commands:              # your own actions, see CustomCommand
//	  - {name: Stern, key: ctrl+t, resources: [pods], command: 'stern -n "$NAMESPACE" "$NAME"'}
//	contexts:              # protections by context, see ContextRule
//	  - {match: "*prod*", readOnly: true}
//	loki: {service: monitoring/loki:3100} # past logs, see LokiConfig
//	editorKeys: micro      # vim (default) or micro: modeless keys, ctrl+s saves
type Config struct {
	Theme              ThemeConfig       `json:"theme,omitempty"`
	Keys               map[string]string `json:"keys,omitempty"`
	DebugImage         string            `json:"debugImage,omitempty"`
	NodeShellImage     string            `json:"nodeShellImage,omitempty"`
	NodeShellNamespace string            `json:"nodeShellNamespace,omitempty"`
	ConfirmApply       *bool             `json:"confirmApply,omitempty"`
	EditorKeys         string            `json:"editorKeys,omitempty"`
	FilesImage         string            `json:"filesImage,omitempty"`
	Commands           []CustomCommand   `json:"commands,omitempty"`
	Contexts           []ContextRule     `json:"contexts,omitempty"`
	Loki               LokiConfig        `json:"loki,omitempty"`
}

// ThemeConfig picks a built-in theme and overrides some of its colors.
type ThemeConfig struct {
	Name      string   `json:"name,omitempty"`
	Accent    string   `json:"accent,omitempty"`
	Dim       string   `json:"dim,omitempty"`
	Border    string   `json:"border,omitempty"`
	OK        string   `json:"ok,omitempty"`
	Error     string   `json:"error,omitempty"`
	Warning   string   `json:"warning,omitempty"`
	Key       string   `json:"key,omitempty"`
	Text      string   `json:"text,omitempty"`
	OnAccent  string   `json:"onAccent,omitempty"`
	Bar       string   `json:"bar,omitempty"`
	BarText   string   `json:"barText,omitempty"`
	Surface   string   `json:"surface,omitempty"`
	TabBg     string   `json:"tab,omitempty"`
	Section   string   `json:"section,omitempty"`
	ButtonOn  string   `json:"buttonOn,omitempty"`
	String    string   `json:"string,omitempty"`
	Number    string   `json:"number,omitempty"`
	Anchor    string   `json:"anchor,omitempty"`
	LineNo    string   `json:"lineNumber,omitempty"`
	Match     string   `json:"match,omitempty"`
	DiffAdd   string   `json:"diffAdd,omitempty"`
	DiffDel   string   `json:"diffDelete,omitempty"`
	DiffHunk  string   `json:"diffHunk,omitempty"`
	PodColors []string `json:"podColors,omitempty"`
}

// ConfigPath is where the configuration is read: $KSCOPE_CONFIG, else
// config.yaml in kscope's configuration directory (next to state.json).
func ConfigPath() string {
	if p := os.Getenv("KSCOPE_CONFIG"); p != "" {
		return p
	}
	if dir := configDir(); dir != "" {
		return filepath.Join(dir, "config.yaml")
	}
	return ""
}

// LoadConfig reads the configuration; a missing file is an empty one.
func LoadConfig(path string) (*Config, error) {
	cfg := &Config{}
	if path == "" {
		return cfg, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := yaml.UnmarshalStrict(raw, cfg); err != nil {
		return brokenConfig(raw, path, err)
	}
	if err := cfg.validate(); err != nil {
		return brokenConfig(raw, path, err)
	}
	return cfg, nil
}

func (c *Config) validate() error {
	if c.Theme.Name != "" {
		if _, ok := Themes[c.Theme.Name]; !ok {
			return fmt.Errorf("unknown theme %q (themes: %s)", c.Theme.Name, strings.Join(themeNames(), ", "))
		}
	}
	if _, ok := editor.ParseKeymap(c.EditorKeys); !ok {
		return fmt.Errorf("editorKeys: %q is neither vim nor micro", c.EditorKeys)
	}
	for _, cmd := range c.Commands {
		if err := cmd.validate(); err != nil {
			return err
		}
	}
	for _, r := range c.Contexts {
		if err := r.validate(); err != nil {
			return err
		}
	}
	if err := c.Loki.validate(); err != nil {
		return err
	}
	var unknown []string
	for k := range c.Keys {
		if !knownCommand(k) {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("keys: unknown commands %s (docs/configuration.md lists them)", strings.Join(unknown, ", "))
	}
	return nil
}

func themeNames() []string {
	var out []string
	for n := range Themes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// theme builds the palette: the named theme with the overrides.
func (c *Config) theme() Theme {
	name := c.Theme.Name
	if name == "" {
		name = "default"
	}
	t := Themes[name]
	t.PodColors = append([]lipgloss.Color(nil), t.PodColors...)
	set := func(dst *lipgloss.Color, v string) {
		if v = strings.TrimSpace(v); v != "" {
			*dst = lipgloss.Color(v)
		}
	}
	tc := c.Theme
	set(&t.Accent, tc.Accent)
	set(&t.Dim, tc.Dim)
	set(&t.Border, tc.Border)
	set(&t.OK, tc.OK)
	set(&t.Error, tc.Error)
	set(&t.Warning, tc.Warning)
	set(&t.Key, tc.Key)
	set(&t.Text, tc.Text)
	set(&t.OnAccent, tc.OnAccent)
	set(&t.Bar, tc.Bar)
	set(&t.BarText, tc.BarText)
	set(&t.Surface, tc.Surface)
	set(&t.TabBg, tc.TabBg)
	set(&t.Section, tc.Section)
	set(&t.ButtonOn, tc.ButtonOn)
	set(&t.String, tc.String)
	set(&t.Number, tc.Number)
	set(&t.Anchor, tc.Anchor)
	set(&t.LineNo, tc.LineNo)
	set(&t.Match, tc.Match)
	set(&t.DiffAdd, tc.DiffAdd)
	set(&t.DiffDel, tc.DiffDel)
	set(&t.DiffHunk, tc.DiffHunk)
	if len(tc.PodColors) > 0 {
		t.PodColors = nil
		for _, pc := range tc.PodColors {
			t.PodColors = append(t.PodColors, lipgloss.Color(pc))
		}
	}
	return t
}

func (c *Config) debugImage() string {
	if c != nil && c.DebugImage != "" {
		return c.DebugImage
	}
	return kube.DefaultDebugImage
}

func (c *Config) nodeShellImage() string {
	if c != nil && c.NodeShellImage != "" {
		return c.NodeShellImage
	}
	return kube.DefaultNodeShellImage
}

func (c *Config) filesImage() string {
	if c != nil && c.FilesImage != "" {
		return c.FilesImage
	}
	return kube.DefaultDebugImage
}

func (c *Config) nodeShellNamespace() string {
	if c != nil && c.NodeShellNamespace != "" {
		return c.NodeShellNamespace
	}
	return "default"
}

func (c *Config) confirmApply() bool {
	return c == nil || c.ConfirmApply == nil || *c.ConfirmApply
}

// ---- key bindings -------------------------------------------------------------

// globalCommands are the keys handled everywhere (but in shells), by name;
// the value is the default key, as handled in globalKey.
var globalCommands = map[string]string{
	"quit": "q", "help": "?", "focus": "tab", "toggle-sidebar": "ctrl+b",
	"prev-tab": "[", "next-tab": "]", "close-tab": "x", "goto": ":",
	"context": "c", "namespace": "n", "all-namespaces": "A", "port-forwards": "P",
	"reload": "ctrl+r",
}

// actionIDs are the actions on objects that can be bound to other keys.
var actionIDs = map[string]bool{
	"describe": true, "yaml": true, "metrics": true, "metrics-endpoint": true, "top-pods": true, "logs": true, "shell": true,
	"port-forward": true, "reconcile": true, "suspend": true, "resume": true, "sync": true,
	"backup": true, "vm-start": true, "vm-stop": true, "vm-restart": true, "edit": true,
	"edit-external": true, "duplicate": true, "scale": true, "restart": true, "cordon": true,
	"uncordon": true, "drain": true, "node-shell": true, "debug": true, "trigger": true,
	"history": true, "decode": true, "events": true, "related": true, "copy": true, "delete": true,
	"switch-context": true, "use-context": true, "context-namespace": true, "rename-context": true,
	"export-context": true, "delete-context": true, "policy-reports": true, "policy-mode": true,
	"duplicate-context": true, "edit-kubeconfig": true,
	"bastion-add": true, "bastion-connect": true, "bastion-stop": true, "bastion-remove": true,
	"files": true, "file-download": true, "file-delete": true, "file-edit": true, "file-edit-external": true, "db-client": true, "set-image": true,
	"overview": true, "force-delete": true, "pause": true, "resize": true, "edit-decoded": true, "past-logs": true, "permissions": true, "network-access": true, "sizing": true, "report": true, "scan": true,
	"argo-sync": true, "argo-refresh": true, "argo-hard-refresh": true, "argo-diff": true,
	"plugin-info": true, "plugin-install": true, "plugin-upgrade": true, "plugin-homepage": true, "plugin-uninstall": true,
}

func knownCommand(name string) bool {
	_, global := globalCommands[name]
	return global || actionIDs[name]
}

// keymap is the configured key bindings.
type keymap struct {
	global  map[string]string   // configured key → default key of a global command
	off     map[string]bool     // default keys of global commands that were moved or disabled
	actions map[string][]string // action id → its keys
}

func newKeymap(c *Config) keymap {
	km := keymap{global: map[string]string{}, off: map[string]bool{}, actions: map[string][]string{}}
	if c == nil {
		return km
	}
	for name, key := range c.Keys {
		keys := parseKeys(key)
		if def, ok := globalCommands[name]; ok {
			km.off[def] = true
			for _, k := range keys {
				km.global[k] = def
			}
			continue
		}
		if actionIDs[name] {
			if keys == nil {
				keys = []string{} // disabled
			}
			km.actions[name] = keys
		}
	}
	return km
}

// parseKeys reads "L", "ctrl+l, f5" or "none".
func parseKeys(s string) []string {
	var out []string
	for _, k := range strings.Split(s, ",") {
		k = strings.TrimSpace(k)
		if k == "" || k == "none" {
			continue
		}
		if k == "space" {
			k = " "
		}
		out = append(out, k)
	}
	return out
}

// globalKey maps a pressed key to the default key of the global command
// bound to it ("" when the command was moved elsewhere or disabled).
func (km keymap) globalKey(k string) string {
	if def, ok := km.global[k]; ok {
		return def
	}
	if km.off[k] {
		return ""
	}
	return k
}

// apply sets the configured keys on the actions.
func (km keymap) apply(as []action) []action {
	if len(km.actions) == 0 {
		return as
	}
	out := as[:0]
	for _, a := range as {
		if a.keys[0] == "enter" {
			out = append(out, a)
			continue
		}
		if keys, ok := km.actions[a.id]; ok {
			if len(keys) == 0 {
				keys = []string{""} // no key: still in the actions menu
			}
			a.keys = keys
		}
		out = append(out, a)
	}
	return out
}
