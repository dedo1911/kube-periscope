package ui

import (
	"encoding/json"
	"strings"
	"testing"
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
}
