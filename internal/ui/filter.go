package ui

import (
	"fmt"
	"regexp"
	"strings"

	klabels "k8s.io/apimachinery/pkg/labels"
)

// lineFilter is a parsed filter of a list or of the logs. Its terms are
// separated by spaces and must all match, whatever the case:
//
//	web           contains "web"
//	!web          does not contain "web"
//	~^web-\d+     matches the regular expression (!~ does not)
//	"a b"         contains "a b", with the space
//	l:app=web     has the labels (a label selector, lists only)
type lineFilter struct {
	terms    []filterTerm
	selector klabels.Selector
}

type filterTerm struct {
	text string
	re   *regexp.Regexp // nil: plain text
	not  bool
}

// parseFilter reads a filter; withLabels enables l: terms. With an error the
// filter holds the terms that are valid.
func parseFilter(s string, withLabels bool) (*lineFilter, error) {
	f := &lineFilter{}
	var firstErr error
	fail := func(err error) {
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, tok := range filterTokens(s) {
		if sel, ok := strings.CutPrefix(tok, "l:"); ok && withLabels {
			p, err := klabels.Parse(sel)
			if err != nil {
				fail(fmt.Errorf("label selector: %w", err))
				continue
			}
			reqs, _ := p.Requirements()
			if f.selector == nil {
				f.selector = klabels.NewSelector()
			}
			f.selector = f.selector.Add(reqs...)
			continue
		}
		var t filterTerm
		tok, t.not = strings.CutPrefix(tok, "!")
		if expr, ok := strings.CutPrefix(tok, "~"); ok {
			if expr == "" {
				continue // still typing
			}
			re, err := regexp.Compile("(?i)" + expr)
			if err != nil {
				fail(fmt.Errorf("regular expression %q is not valid", expr))
				continue
			}
			t.re = re
		} else if t.text = strings.ToLower(tok); t.text == "" {
			continue
		}
		f.terms = append(f.terms, t)
	}
	return f, firstErr
}

// filterTokens splits s at spaces, but not inside double quotes or, in a
// label selector, parentheses ("l:env in (a, b)" needs quotes or l:"...").
func filterTokens(s string) []string {
	var out []string
	var b strings.Builder
	quoted, started := false, false
	for _, r := range s {
		switch {
		case r == '"':
			quoted, started = !quoted, true
		case r == ' ' && !quoted:
			if started {
				out = append(out, b.String())
			}
			b.Reset()
			started = false
		default:
			b.WriteRune(r)
			started = true
		}
	}
	if started {
		out = append(out, b.String())
	}
	return out
}

func (f *lineFilter) empty() bool { return f == nil || len(f.terms) == 0 && f.selector == nil }

// match reports whether a line, and the labels of its object, pass.
func (f *lineFilter) match(line string, lbls map[string]string) bool {
	if f.empty() {
		return true
	}
	if f.selector != nil && !f.selector.Matches(klabels.Set(lbls)) {
		return false
	}
	low := strings.ToLower(line)
	for _, t := range f.terms {
		found := false
		if t.re != nil {
			found = t.re.MatchString(line)
		} else {
			found = strings.Contains(low, t.text)
		}
		if found == t.not {
			return false
		}
	}
	return true
}
