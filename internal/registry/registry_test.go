package registry

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, x := range []struct{ tag, tags, latest, level string }{
		{"1.27.3", "1.27.1 1.27.4 1.29.0 2.0.0-rc1 1.30 latest 1.29.0-alpine", "1.29.0", "minor"},
		{"1.27.3", "1.27.4 1.27.5", "1.27.5", "patch"},
		{"v1.2.3", "v1.2.3 v2.0.0 3.0.0", "v2.0.0", "major"},
		{"1.27-alpine3.19", "1.27-alpine3.20 1.28-alpine 1.28-debian12", "1.27-alpine3.20", "build"},
		{"7.2.4-debian-12-r5", "7.2.4-debian-12-r16 7.2.4-debian-12-r9", "7.2.4-debian-12-r16", "build"},
		{"16", "17 20240115 16.1", "17", "major"},
		{"1.10.0", "1.9.0 1.10.0", "1.10.0", ""},
		{"2.0.0-rc1", "2.0.0-rc2 2.0.0", "2.0.0-rc2", "build"},
	} {
		latest, level, _, ok := Newer(x.tag, strings.Fields(x.tags))
		if !ok || latest != x.latest || level != x.level {
			t.Errorf("%s: %s %q %v, want %s %q", x.tag, latest, level, ok, x.latest, x.level)
		}
	}
	if _, _, n, _ := Newer("1.0", strings.Fields("1.1 1.2 1.2 0.9")); n != 2 {
		t.Errorf("%d behind, want 2", n)
	}
	for _, tag := range []string{"latest", "main", "1.2.3-0a1b2c3d", "sha-0a1b2c3", "20240101120000999999999999"} {
		if _, _, _, ok := Newer(tag, nil); ok {
			t.Errorf("%s is not a version", tag)
		}
	}
}

func TestPrecise(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "",
		"r:5000/a:latest":                  "r:5000/a:latest",
		"a:1 a:1.27 a:1.27.3 a:latest":     "a:1.27.3",
		"a:latest a:16-alpine a:0a1b2c3d4": "a:16-alpine",
	} {
		if got := Precise(strings.Fields(in)); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestCheck(t *testing.T) {
	lists := 0
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if r.URL.Query().Get("scope") == "repository:team/secret:pull" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprintf(w, `{"token":"t:%s"}`, r.URL.Query().Get("scope"))
			return
		}
		repo := strings.TrimPrefix(strings.Split(r.URL.Path, "/tags/")[0], "/v2/")
		repo = strings.Split(repo, "/manifests/")[0]
		if r.Header.Get("Authorization") != "Bearer t:repository:"+repo+":pull" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="reg"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/v2/team/app/tags/list" && r.URL.Query().Get("last") == "":
			lists++
			w.Header().Set("Link", `</v2/team/app/tags/list?last=1.0&n=1000>; rel="next"`)
			fmt.Fprint(w, `{"tags":["1.0"]}`)
		case r.URL.Path == "/v2/team/app/tags/list":
			fmt.Fprint(w, `{"tags":["1.1"]}`)
		case r.URL.Path == "/v2/team/evil/tags/list":
			w.Header().Set("Link", `<https://elsewhere.example/v2/>; rel="next"`)
			fmt.Fprint(w, `{"tags":[]}`)
		case (r.URL.Path == "/v2/team/app/manifests/latest" || r.URL.Path == "/v2/team/app/manifests/1.1") && r.Method == http.MethodHead:
			w.Header().Set("Docker-Content-Digest", "sha256:new")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "https://")
	c := New()
	c.HTTP = srv.Client()
	check := func(image string, digests ...string) Status { return c.Check(t.Context(), host+"/"+image, digests) }
	if s := check("team/app:1.0"); s.Err != nil || s.Latest != "1.1" || s.Level != "minor" || s.Behind != 1 {
		t.Errorf("%+v", s)
	}
	if s := check("team/app:1.1"); s.Err != nil || s.Level != "" || lists != 1 {
		t.Errorf("%+v, the tags were read %d times", s, lists)
	}
	// The newest version may have been published again.
	if s := check("team/app:1.1", "x@sha256:old"); s.Level != "moved" || s.Latest != "1.1" {
		t.Errorf("version moved: %+v", s)
	}
	if s := check("team/app:1.1", "x@sha256:new"); s.Level != "" || s.Err != nil {
		t.Errorf("version not moved: %+v", s)
	}
	if s := check("team/app:1.0", "x@sha256:old"); s.Level != "minor" {
		t.Errorf("a newer version comes first: %+v", s)
	}
	if s := check("team/app:latest", "x@sha256:old"); s.Level != "moved" {
		t.Errorf("moved: %+v", s)
	}
	if s := check("team/app:latest", "x@sha256:new"); s.Level != "" || s.Err != nil {
		t.Errorf("not moved: %+v", s)
	}
	if s := check("team/secret:1"); !errors.Is(s.Err, ErrPrivate) {
		t.Errorf("private: %+v", s)
	}
	for _, image := range []string{"team/gone:1", "team/evil:1", "team/app@sha256:00", "team/app:latest"} {
		if s := check(image); s.Err == nil {
			t.Errorf("%s: %+v", image, s)
		}
	}
}
