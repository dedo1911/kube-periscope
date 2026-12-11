package kube

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"testing"
)

func TestDecodeHelmRelease(t *testing.T) {
	js := `{"name":"web","namespace":"apps","version":3,"info":{"status":"deployed","last_deployed":"2026-01-02T03:04:05Z"},
	"chart":{"metadata":{"name":"nginx","version":"1.2.3","appVersion":"1.27"}},"config":{"replicas":2},"manifest":"kind: Service"}`
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(js))
	w.Close()
	for name, payload := range map[string][]byte{"gzip": gz.Bytes(), "plain": []byte(js)} {
		r, err := DecodeHelmRelease([]byte(base64.StdEncoding.EncodeToString(payload)))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.Name != "web" || r.Version != 3 || r.Info.Status != "deployed" || r.Chart.Metadata.AppVersion != "1.27" ||
			r.Config["replicas"] != float64(2) || r.Manifest != "kind: Service" || r.Info.LastDeployed.Year() != 2026 {
			t.Errorf("%s: unexpected release %+v", name, r)
		}
	}
	if _, err := DecodeHelmRelease([]byte("not base64!")); err == nil {
		t.Error("expected an error")
	}
}

func TestParseServiceRef(t *testing.T) {
	r, err := ParseServiceRef("monitoring/prometheus:9090")
	if err != nil || r.Namespace != "monitoring" || r.Name != "prometheus" || r.Port != "9090" {
		t.Errorf("%+v %v", r, err)
	}
	for _, bad := range []string{"prometheus:9090", "monitoring/prometheus", "/x:1"} {
		if _, err := ParseServiceRef(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}
