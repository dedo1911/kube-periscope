// Package trivy runs the trivy command to look for known vulnerabilities in
// an image.
package trivy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrNotInstalled says how to get trivy.
var ErrNotInstalled = errors.New("trivy is not installed (macOS: brew install trivy; others: https://trivy.dev)")

// Severities are the levels trivy uses, the worst first.
var Severities = []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN"}

// Vulnerability is one in a package of an image.
type Vulnerability struct {
	ID          string   `json:"VulnerabilityID"`
	Package     string   `json:"PkgName"`
	Path        string   `json:"PkgPath"`
	Installed   string   `json:"InstalledVersion"`
	Fixed       string   `json:"FixedVersion"`
	Status      string   `json:"Status"`
	Severity    string   `json:"Severity"`
	Title       string   `json:"Title"`
	Description string   `json:"Description"`
	URL         string   `json:"PrimaryURL"`
	References  []string `json:"References"`
	Published   string   `json:"PublishedDate"`
	CVSS        map[string]struct {
		V3Score float64 `json:"V3Score"`
	} `json:"CVSS"`
	Target string `json:"-"` // the system packages, or the file it was found in
}

// Report is the result of a scan.
type Report struct {
	OS              string // "alpine 3.9.4"
	EndOfLife       bool   // the OS gets no more fixes
	Vulnerabilities []Vulnerability
}

// Count is how many have a severity.
func (r *Report) Count(severity string) (n int) {
	for _, v := range r.Vulnerabilities {
		if v.Severity == severity {
			n++
		}
	}
	return n
}

func parse(raw []byte) (*Report, error) {
	var in struct {
		Metadata struct {
			OS *struct {
				Family, Name string
				EOSL         bool
			}
		}
		Results []struct {
			Target, Class   string
			Vulnerabilities []Vulnerability
		}
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("the output of trivy: %w", err)
	}
	r := &Report{}
	if o := in.Metadata.OS; o != nil {
		r.OS, r.EndOfLife = strings.TrimSpace(o.Family+" "+o.Name), o.EOSL
	}
	for _, res := range in.Results {
		for _, v := range res.Vulnerabilities {
			v.Target = res.Target
			if res.Class == "os-pkgs" {
				v.Target = "system packages"
			}
			if !slices.Contains(Severities, v.Severity) {
				v.Severity = "UNKNOWN"
			}
			r.Vulnerabilities = append(r.Vulnerabilities, v)
		}
	}
	slices.SortStableFunc(r.Vulnerabilities, func(a, b Vulnerability) int {
		fix := func(v Vulnerability) int { // what can be fixed first
			if v.Fixed != "" {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(slices.Index(Severities, a.Severity), slices.Index(Severities, b.Severity)),
			cmp.Compare(fix(a), fix(b)), cmp.Compare(a.Package, b.Package), cmp.Compare(b.ID, a.ID))
	})
	return r, nil
}

var logPrefix = regexp.MustCompile(`^\S+\s+(FATAL|ERROR)\s+`)

// Scan runs trivy on an image of a registry; platform ("linux/arm64") may be
// "". It downloads the image, with the credentials docker has for it, and the
// database of the vulnerabilities.
func Scan(ctx context.Context, image, platform string) (*Report, error) {
	bin, err := exec.LookPath("trivy")
	if err != nil {
		return nil, ErrNotInstalled
	}
	args := []string{"image", "--format", "json", "--quiet", "--scanners", "vuln", "--image-src", "remote", "--timeout", "10m"}
	if platform != "" {
		args = append(args, "--platform", platform)
	}
	cmd := exec.CommandContext(ctx, bin, append(args, "--", image)...)
	cmd.WaitDelay = 5 * time.Second
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s := lastError(errs.String()); s != "" {
			return nil, errors.New("trivy: " + s)
		}
		return nil, fmt.Errorf("trivy: %w", err)
	}
	return parse(out.Bytes())
}

// cause finds what a registry answered, at the end of the chain of errors.
var cause = regexp.MustCompile(`remote error: (?:(?:GET|HEAD) \S+: )?(.+)`)

// lastError is what trivy says went wrong, without the time, the level and the
// steps that led there.
func lastError(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i, l := range slices.Backward(lines) {
		if logPrefix.MatchString(l) {
			msg := strings.Join(lines[i:], "\n")
			if m := cause.FindStringSubmatch(msg); m != nil {
				return "the registry answers: " + strings.TrimSpace(m[1])
			}
			return strings.Join(strings.Fields(logPrefix.ReplaceAllString(msg, "")), " ")
		}
	}
	return strings.TrimSpace(lines[len(lines)-1])
}

// Installed reports whether there is a trivy to run.
func Installed() bool {
	_, err := exec.LookPath("trivy")
	return err == nil
}
