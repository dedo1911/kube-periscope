package ui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// ContextRule protects the contexts whose name matches: production clusters
// can be made read-only, marked with a color, or ask for more than a y.
//
//	contexts:
//	  - match: "*prod*"
//	    readOnly: true
//	    color: "#b00020"
//	    confirmName: true
type ContextRule struct {
	Match       string `json:"match"` // the name of the context; * is any text, ? one character
	ReadOnly    bool   `json:"readOnly,omitempty"`
	Color       string `json:"color,omitempty"`       // of the top bar
	ConfirmName bool   `json:"confirmName,omitempty"` // a confirmation asks to type the name of the object
}

var colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (r ContextRule) validate() error {
	if strings.TrimSpace(r.Match) == "" {
		return fmt.Errorf("contexts: a rule has no match")
	}
	if n, err := strconv.Atoi(r.Color); r.Color != "" && !colorRe.MatchString(r.Color) && (err != nil || n < 0 || n > 255) {
		return fmt.Errorf("contexts: the color of %q must be an ANSI 256 number or #rrggbb", r.Match)
	}
	return nil
}

func (r ContextRule) matches(context string) bool {
	// Not path.Match: there * stops at a /, which the names of EKS contexts have.
	p := regexp.QuoteMeta(r.Match)
	p = strings.ReplaceAll(strings.ReplaceAll(p, `\*`, `.*`), `\?`, `.`)
	ok, err := regexp.MatchString("(?is)^"+p+"$", context)
	return ok && err == nil
}

// contextRule joins the rules matching a context: a protection is on when
// any of them sets it, the first color wins.
func (c *Config) contextRule(context string) ContextRule {
	var out ContextRule
	if c == nil || context == "" {
		return out
	}
	for _, r := range c.Contexts {
		if !r.matches(context) {
			continue
		}
		out.ReadOnly = out.ReadOnly || r.ReadOnly
		out.ConfirmName = out.ConfirmName || r.ConfirmName
		if out.Color == "" {
			out.Color = r.Color
		}
	}
	return out
}

// contextName is the context in use, or being connected to.
func (m *Model) contextName() string {
	if m.client != nil {
		return m.client.Context
	}
	return m.opts.Context
}

// readOnly reports whether nothing may be changed in the current context:
// --read-only, or a rule of the configuration.
func (m *Model) readOnly() bool {
	if m.client != nil {
		return m.client.ReadOnly
	}
	return m.opts.ReadOnly || m.cfg.contextRule(m.contextName()).ReadOnly
}

// ask asks before changing the cluster. Where the configuration wants it
// (confirmName), name must be typed: a y would be too easy.
func (m *Model) ask(name, msg, yes string, onYes func(m *Model) tea.Cmd) {
	if !m.cfg.contextRule(m.contextName()).ConfirmName {
		m.overlay = newConfirm(msg, yes, onYes)
		return
	}
	title := msg + "\n\nContext " + m.contextName() + " is protected. Type " + name + " to confirm:"
	m.overlay = newPrompt(title, "", func(m *Model, v string) tea.Cmd {
		if strings.TrimSpace(v) != name {
			return m.setStatus(yes+": not done, what was typed is not "+name, true)
		}
		return onYes(m)
	})
}

// topStyles are the styles of the top bar, in the color of the context.
func (m *Model) topStyles() (bar, name lipgloss.Style) {
	color := m.cfg.contextRule(m.contextName()).Color
	if color == "" {
		return styleTop, styleTopName
	}
	st := lipgloss.NewStyle().Background(lipgloss.Color(color)).Foreground(readableOn(color))
	return st, st.Bold(true)
}

// readableOn is black or white, whichever is easier to read on a color.
func readableOn(color string) lipgloss.Color {
	var c termenv.Color = termenv.RGBColor(color)
	if n, err := strconv.Atoi(color); err == nil {
		c = termenv.ANSI256Color(n)
	}
	rgb := termenv.ConvertToRGB(c)
	if 0.299*rgb.R+0.587*rgb.G+0.114*rgb.B > 0.55 {
		return "16"
	}
	return "231"
}

// protectAll is the configuration used when the file with the rules cannot be
// read: a typo must not leave production unprotected.
func protectAll() *Config {
	return &Config{Contexts: []ContextRule{{Match: "*", ReadOnly: true}}}
}

var hasContextRules = regexp.MustCompile(`(?m)^["']?contexts["']?\s*:`)

// brokenConfig is what to use in place of a configuration with an error.
func brokenConfig(raw []byte, path string, err error) (*Config, error) {
	if hasContextRules.Match(raw) {
		return protectAll(), fmt.Errorf("%s: %w · read-only until it is fixed, since it protects contexts", path, err)
	}
	return &Config{}, fmt.Errorf("%s: %w", path, err)
}

// denyReadOnly says that something is not done in read-only mode.
func (m *Model) denyReadOnly(what string) tea.Cmd {
	return m.setStatus(what+": "+kube.ErrReadOnly.Error(), true)
}

// typeName runs fn, asking first for the name of the object where the
// configuration wants it: for changes confirmed in another way (a diff, the
// number of replicas).
func (m *Model) typeName(name, what string, fn func(m *Model) tea.Cmd) tea.Cmd {
	if !m.cfg.contextRule(m.contextName()).ConfirmName {
		return fn(m)
	}
	m.ask(name, what, what, fn)
	return nil
}
