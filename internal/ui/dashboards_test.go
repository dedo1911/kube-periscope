package ui

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func obj(t *testing.T, s string) map[string]any {
	t.Helper()
	var o map[string]any
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestPoolOwner(t *testing.T) {
	k, ns, n, ok := poolOwner("serviceMonitor/monitoring/kube-state-metrics/0")
	if !ok || k != "ServiceMonitor" || ns != "monitoring" || n != "kube-state-metrics" {
		t.Errorf("%s %s %s %v", k, ns, n, ok)
	}
	if _, _, _, ok := poolOwner("kubernetes-pods"); ok {
		t.Error("static job has no owner")
	}
}

func TestRouteConditions(t *testing.T) {
	o := obj(t, `{"status":{"parents":[{"parentRef":{"name":"public","namespace":"gw"},"conditions":[
		{"type":"Accepted","status":"True","reason":"Accepted"},
		{"type":"BackendsAvailable","status":"False","reason":"EndpointsNotFound","message":"no endpoints"}]}]}}`)
	ps := mapsAt(o, "status", "parents")
	bad := badConds(condsOf(sliceAt(ps[0], "conditions")))
	if len(bad) != 1 || bad[0] != "BackendsAvailable: no endpoints" {
		t.Errorf("%v", bad)
	}
	if got := refName(mapAt(ps[0], "parentRef"), "app"); got != "gw/public" {
		t.Errorf("refName %q", got)
	}
	if got := refName(map[string]any{"name": "web", "port": int64(80)}, "app"); got != "web:80" {
		t.Errorf("backend %q", got)
	}
}

func TestDatabaseStates(t *testing.T) {
	eval := func(kind string) func(map[string]any) dbState {
		for _, k := range dbKinds {
			if k.kind == kind {
				return k.eval
			}
		}
		t.Fatalf("no %s", kind)
		return nil
	}
	s := eval("PerconaServerMongoDB")(obj(t, `{"status":{"state":"ready","ready":9,"size":9,"mongoVersion":"8.0",
		"replsets":{"rs0":{"ready":3,"size":3},"cfg":{"ready":2,"size":3}}}}`))
	if !s.healthy || s.replicas != "9/9" || s.note != "cfg 2/3 rs0 3/3" {
		t.Errorf("psmdb %+v", s)
	}
	s = eval("MariaDB")(obj(t, `{"spec":{"image":"mariadb:11.4"},"status":{"conditions":[{"type":"Ready","status":"False","reason":"Pending","message":"waiting"}]}}`))
	if s.healthy || s.version != "11.4" || !strings.Contains(s.note, "waiting") {
		t.Errorf("mariadb %+v", s)
	}
	if s := eval("Dragonfly")(obj(t, `{"spec":{"replicas":1},"status":{"phase":"Ready"}}`)); !s.healthy {
		t.Errorf("dragonfly Ready %+v", s)
	}
}

func TestCronPrev(t *testing.T) {
	now := time.Date(2026, 12, 13, 15, 0, 0, 0, time.UTC) // Sunday
	c, err := parseCron("40 3 * * 1-6")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.prev(now, time.Time{}); !got.Equal(time.Date(2026, 12, 12, 3, 40, 0, 0, time.UTC)) {
		t.Errorf("weekday cron prev %v", got)
	}
	c, _ = parseCron("@weekly")
	if got := c.prev(now, time.Time{}); !got.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("@weekly prev %v", got)
	}
	c, _ = parseCron("*/15 * * * *")
	if got := c.prev(now.Add(7*time.Minute), time.Time{}); !got.Equal(now) {
		t.Errorf("step prev %v", got)
	}
	if _, err := parseCron("61 * * * *"); err == nil {
		t.Error("out of range minute accepted")
	}
	// daily at 03:40 Mon-Sat; last backup Saturday → on time Sunday, late Monday afternoon.
	last := time.Date(2026, 12, 12, 3, 40, 30, 0, time.UTC)
	if late, _ := scheduleOverdue("40 3 * * 1-6", last, now, 30*time.Minute); late {
		t.Error("not late on Sunday")
	}
	if late, _ := scheduleOverdue("40 3 * * 1-6", last, now.Add(24*time.Hour), 30*time.Minute); !late {
		t.Error("late on Monday")
	}
	if late, _ := scheduleOverdue("@every 6h", now.Add(-5*time.Hour), now, 30*time.Minute); late {
		t.Error("@every not due yet")
	}
}

func TestSmallHelpers(t *testing.T) {
	if humanCount("398455072") != "398.5M" || humanCount("796") != "796" {
		t.Errorf("humanCount %s %s", humanCount("398455072"), humanCount("796"))
	}
	if reverseLabels("a.b.example.com") != "com.example.b.a" || zoneOf("a.b.example.com") != "example.com" {
		t.Error("labels")
	}
}
