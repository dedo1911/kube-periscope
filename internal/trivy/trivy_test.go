package trivy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const output = `{"Metadata":{"OS":{"Family":"alpine","Name":"3.9.4","EOSL":true}},"Results":[
 {"Target":"img (alpine 3.9.4)","Class":"os-pkgs","Vulnerabilities":[
  {"VulnerabilityID":"CVE-1","PkgName":"zlib","InstalledVersion":"1","Status":"affected","Severity":"HIGH"},
  {"VulnerabilityID":"CVE-2","PkgName":"zlib","InstalledVersion":"1","FixedVersion":"2","Severity":"HIGH","CVSS":{"nvd":{"V3Score":7.5}}},
  {"VulnerabilityID":"CVE-3","PkgName":"a","InstalledVersion":"1","Severity":"odd"}]},
 {"Target":"app/go.mod","Class":"lang-pkgs","Vulnerabilities":[{"VulnerabilityID":"CVE-4","PkgName":"x/net","InstalledVersion":"1","Severity":"CRITICAL"}]},
 {"Target":"clean","Class":"lang-pkgs"}]}`

func TestParse(t *testing.T) {
	r, err := parse([]byte(output))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range r.Vulnerabilities {
		ids = append(ids, v.ID)
	}
	if strings.Join(ids, " ") != "CVE-4 CVE-2 CVE-1 CVE-3" || r.OS != "alpine 3.9.4" || !r.EndOfLife {
		t.Errorf("%v %+v", ids, r)
	}
	if r.Count("HIGH") != 2 || r.Count("UNKNOWN") != 1 || r.Vulnerabilities[0].Target != "app/go.mod" || r.Vulnerabilities[1].Target != "system packages" {
		t.Errorf("%+v", r)
	}
	if _, err := parse([]byte("oops")); err == nil {
		t.Error("no error")
	}
}

func TestLastError(t *testing.T) {
	const head = "2026-12-24T14:08:07+01:00\tFATAL\tFatal error\trun error: "
	for in, want := range map[string]string{
		"x\tINFO\thello\n" + head + "image scan error: unable to find the image in [\"remote\"]: 1 error occurred:\n\t* remote error: GET https://r.io/v2/a/manifests/1: MANIFEST_UNKNOWN: manifest unknown\n\n\n": "the registry answers: MANIFEST_UNKNOWN: manifest unknown",
		head + "no\tdisk\n": "Fatal error run error: no disk",
		"odd\nlast":         "last",
	} {
		if got := lastError(in); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestScan(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if _, err := Scan(t.Context(), "x", ""); !errors.Is(err, ErrNotInstalled) || Installed() {
		t.Errorf("not installed: %v", err)
	}
	t.Setenv("PATH", dir+":/bin:/usr/bin")
	os.WriteFile(filepath.Join(dir, "out.json"), []byte(output), 0o600)
	script := `#!/bin/sh
for a; do last=$a; done
case "$last" in
slow) exec sleep 30;;
bad) printf '2026-01-01T00:00:00Z\tINFO\thello\n2026-01-01T00:00:00Z\tFATAL\tFatal error\trun error: no access\n' >&2; exit 1;;
esac
echo "$@" > ` + dir + `/args
cat ` + dir + `/out.json
`
	if err := os.WriteFile(filepath.Join(dir, "trivy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if r, err := Scan(t.Context(), "--weird", "linux/arm64"); err != nil || len(r.Vulnerabilities) != 4 {
		t.Errorf("%+v, %v", r, err)
	}
	if args, _ := os.ReadFile(filepath.Join(dir, "args")); !strings.HasSuffix(string(args), "--platform linux/arm64 -- --weird\n") {
		t.Errorf("args %s", args)
	}
	if _, err := Scan(t.Context(), "bad", ""); err == nil || !strings.HasPrefix(err.Error(), "trivy: Fatal error") {
		t.Errorf("error %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Scan(ctx, "slow", ""); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
		t.Errorf("not stopped: %v after %s", err, time.Since(start))
	}
}
