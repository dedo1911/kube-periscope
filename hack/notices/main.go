// Command notices writes the licenses of the modules linked into kscope, as
// they ask for when the binary is distributed. It fails when a module has no
// license, or one that is not known to be compatible with the AGPL.
//
//	go run ./hack/notices THIRD_PARTY_NOTICES
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const usage = "usage: notices FILE"

type module struct{ path, version, dir string }

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(out string) error {
	mods, err := modules()
	if err != nil {
		return err
	}
	var b bytes.Buffer
	b.WriteString("Periscope (kscope) includes the following third-party software.\n")
	var bad []string
	kinds := map[string]int{}
	for _, m := range mods {
		files, err := legalFiles(m.dir)
		if err != nil {
			return err
		}
		var text strings.Builder
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			fmt.Fprintf(&text, "\n--- %s\n\n%s\n", filepath.Base(f), strings.TrimSpace(string(raw)))
		}
		if len(files) == 0 { // some only name their license in the README
			if raw, err := os.ReadFile(filepath.Join(m.dir, "README.md")); err == nil && readmeMIT.Match(raw) {
				fmt.Fprintf(&text, "\nLicense stated in its README: MIT\n\n%s\n", mitText)
			}
		}
		k := kind(text.String())
		if k == "" {
			bad = append(bad, m.path)
			continue
		}
		kinds[k]++
		fmt.Fprintf(&b, "\n%s\n%s %s (%s)\n%s", strings.Repeat("=", 78), m.path, m.version, k, text.String())
	}
	if len(bad) > 0 {
		return fmt.Errorf("no known compatible license in: %s", strings.Join(bad, ", "))
	}
	fmt.Println(len(mods), "modules:", kinds)
	return os.WriteFile(out, b.Bytes(), 0o644)
}

// modules lists the modules linked into the binary on any of the systems it
// is released for.
func modules() ([]module, error) {
	seen := map[string]module{}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/kscope")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		for l := range strings.Lines(string(raw)) {
			if f := strings.Split(strings.TrimSpace(l), "\t"); len(f) == 3 {
				seen[f[0]] = module{f[0], f[1], f[2]}
			}
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("no modules found")
	}
	var out []module
	for _, m := range seen {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b module) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

var readmeMIT = regexp.MustCompile(`(?im)^#+ *licen[sc]e\s+MIT\b`)

const mitText = `Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.`

var legalName = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice|copyright)([.\-_].*)?$`)

func legalFiles(dir string) ([]string, error) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range es {
		if e.Type().IsRegular() && legalName.MatchString(e.Name()) && !strings.HasSuffix(e.Name(), ".go") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// kind recognises the licenses in use, all compatible with the AGPL v3.
func kind(text string) string {
	t := strings.Join(strings.Fields(text), " ")
	for _, k := range []struct{ name, mark string }{
		{"Apache-2.0", "Apache License"},
		{"Apache-2.0", "Licensed under the Apache License, Version 2.0"},
		{"MPL-2.0", "Mozilla Public License"},
		{"MIT", "Permission is hereby granted, free of charge"},
		{"ISC", "Permission to use, copy, modify, and/or distribute this software"},
		{"ISC", "Permission to use, copy, modify, and distribute this software"},
		{"BSD", "Redistribution and use in source and binary forms"},
	} {
		if strings.Contains(t, k.mark) {
			return k.name
		}
	}
	return ""
}
