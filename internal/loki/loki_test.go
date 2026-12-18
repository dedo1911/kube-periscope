package loki

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// server answers as Loki does for one stream with a line every second, two
// with the same time at each ten.
func server(t *testing.T, n int, base time.Time, asked *[]string) *Client {
	type line struct {
		ts   int64
		text string
	}
	var all []line
	for i := range n {
		ts := base.Add(time.Duration(i/2) * time.Second).UnixNano() // pairs with the same time
		all = append(all, line{ts, fmt.Sprintf("line %d", i)})
	}
	return &Client{labels: naming[0], podLabel: true, get: func(_ context.Context, path string, p map[string]string) ([]byte, error) {
		*asked = append(*asked, p["query"])
		start, _ := strconv.ParseInt(p["start"], 10, 64)
		end, _ := strconv.ParseInt(p["end"], 10, 64)
		limit, _ := strconv.Atoi(p["limit"])
		if limit > pageSize || p["direction"] != "backward" {
			t.Errorf("request %v", p)
		}
		var values [][]string
		for i := len(all) - 1; i >= 0 && len(values) < limit; i-- {
			if all[i].ts >= start && all[i].ts < end {
				values = append(values, []string{strconv.FormatInt(all[i].ts, 10), all[i].text})
			}
		}
		return json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": []any{
			map[string]any{"stream": map[string]string{"pod": "web-1", "container": "app"}, "values": values}}}})
	}}
}

func TestLinesPages(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var asked []string
	l := server(t, 12001, base, &asked)
	q := Query{Namespace: "demo", PodPattern: "^web-.*$", From: base.Add(-time.Hour), To: base.Add(24 * time.Hour), Limit: 20000}
	lines, more, err := l.Lines(context.Background(), q)
	if err != nil || more || len(lines) != 12001 {
		t.Fatalf("%d lines, more %v, %v", len(lines), more, err)
	}
	seen := map[string]bool{}
	for i, x := range lines {
		if seen[x.Text] || i > 0 && x.Time.Before(lines[i-1].Time) {
			t.Fatalf("line %d (%s) is repeated or out of order", i, x.Text)
		}
		seen[x.Text] = true
	}
	if asked[0] != `{namespace="demo", pod=~"^web-.*$"}` || lines[0].Pod != "web-1" || lines[0].Container != "app" {
		t.Errorf("query %s, first %+v", asked[0], lines[0])
	}
	q.Limit = 6000
	if lines, more, _ = l.Lines(context.Background(), q); len(lines) < 6000 || !more || lines[len(lines)-1].Text != "line 12000" && lines[len(lines)-2].Text != "line 12000" {
		t.Errorf("%d lines, more %v", len(lines), more)
	}
}

func TestLearnLabels(t *testing.T) {
	answer := func(labels ...string) *Client {
		return &Client{get: func(context.Context, string, map[string]string) ([]byte, error) {
			return json.Marshal(map[string]any{"status": "success", "data": labels})
		}}
	}
	for _, c := range []struct {
		l    *Client
		want Labels
		q    string
	}{
		{answer("namespace", "pod", "container"), Labels{}, `{namespace="n", pod=~"p"} | container="c"`},
		{answer("k8s_namespace_name", "service_name"), Labels{}, `{k8s_namespace_name="n"} | k8s_pod_name=~"p" | k8s_container_name="c"`},
		{answer("namespace", "instance"), Labels{Pod: "instance"}, `{namespace="n", instance=~"p"} | container="c"`},
	} {
		if err := c.l.learn(context.Background(), c.want); err != nil {
			t.Fatal(err)
		}
		if got := c.l.logQL(Query{Namespace: "n", PodPattern: "p", Container: "c"}); got != c.q {
			t.Errorf("query %s, want %s", got, c.q)
		}
	}
	html := &Client{get: func(context.Context, string, map[string]string) ([]byte, error) { return []byte("<html>"), nil }}
	if html.learn(context.Background(), Labels{}) == nil {
		t.Error("a web page was taken for Loki")
	}
}

func TestRankService(t *testing.T) {
	var got []string
	for _, n := range []string{"loki", "loki-gateway", "loki-canary", "loki-query-frontend", "loki-ingester", "grafana", "loki-headless"} {
		rank, port := rankService(n, []int32{80, 3100})
		got = append(got, fmt.Sprintf("%s:%d:%d", n, rank, port))
	}
	want := "loki:2:3100 loki-gateway:0:80 loki-canary:-1:0 loki-query-frontend:1:3100 loki-ingester:-1:0 grafana:-1:0 loki-headless:-1:0"
	if s := strings.Join(got, " "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}
}
