package ui

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLinstorResourceHealth(t *testing.T) {
	raw := []byte(`[
	{"name":"pvc-1","node_name":"a","state":{"in_use":true},
	 "layer_object":{"drbd":{"connections":{"b":{"connected":true,"message":"Connected"},"c":{"connected":false,"message":"Connecting"}}}},
	 "volumes":[{"volume_number":0,"state":{"disk_state":"UpToDate"},"allocated_size_kib":1048576}]},
	{"name":"pvc-1","node_name":"b","volumes":[{"state":{"disk_state":"Outdated"}}]},
	{"name":"pvc-1","node_name":"c","flags":["DRBD_DISKLESS","TIE_BREAKER"],"volumes":[{"state":{"disk_state":"Diskless"}}]}]`)
	var res []lsResource
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	if !res[0].inUse() || res[1].inUse() {
		t.Error("in_use")
	}
	if p := strings.Join(res[0].problems(), "|"); p != "c: Connecting" {
		t.Errorf("a problems %q", p)
	}
	if p := strings.Join(res[1].problems(), "|"); p != "Outdated" {
		t.Errorf("b problems %q", p)
	}
	if !res[2].diskless() || len(res[2].problems()) != 0 {
		t.Errorf("tiebreaker should be healthy: %v", res[2].problems())
	}
	if kib(1048576) != "1.0Gi" {
		t.Errorf("kib %s", kib(1048576))
	}
}
