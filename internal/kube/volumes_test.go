package kube

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func TestVolumesUsage(t *testing.T) {
	down := false
	var mu sync.Mutex
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		pod := func(name, node, phase, claim string) string {
			return fmt.Sprintf(`{"metadata":{"namespace":"x","name":%q},"spec":{"nodeName":%q,"volumes":[{"name":"v","persistentVolumeClaim":{"claimName":%q}}]},"status":{"phase":%q}}`, name, node, claim, phase)
		}
		pv := func(name, phase, claim string) string {
			return fmt.Sprintf(`{"metadata":{"name":%q},"spec":{"claimRef":{"namespace":"x","name":%q}},"status":{"phase":%q}}`, name, claim, phase)
		}
		node, summary := strings.CutPrefix(r.URL.Path, "/api/v1/nodes/")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pods"):
			fmt.Fprintf(w, `{"kind":"PodList","apiVersion":"v1","items":[%s,%s,%s,{"metadata":{"namespace":"x","name":"none"},"spec":{"nodeName":"n4"},"status":{"phase":"Running"}}]}`,
				pod("a", "n1", "Running", "data"), pod("b", "n2", "Running", "other"), pod("c", "n3", "Succeeded", "data"))
		case r.URL.Path == "/api/v1/persistentvolumes":
			fmt.Fprintf(w, `{"kind":"PersistentVolumeList","apiVersion":"v1","items":[%s,%s]}`, pv("pv-data", "Bound", "data"), pv("pv-old", "Released", "data"))
		case summary && strings.HasPrefix(node, "n1/") && !down:
			asked["n1"]++
			fmt.Fprint(w, `{"pods":[{"volume":[
				{"name":"v","pvcRef":{"name":"data","namespace":"x"},"usedBytes":80,"availableBytes":20,"capacityBytes":110,"inodes":10,"inodesUsed":4},
				{"name":"block","pvcRef":{"name":"raw","namespace":"x"},"capacityBytes":110},
				{"name":"token","usedBytes":1,"availableBytes":1,"capacityBytes":2}]}]}`)
		default: // n2 does not answer
			asked[strings.Split(node, "/")[0]]++
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","message":"nodes/proxy is forbidden","code":403}`)
		}
	}))
	defer srv.Close()
	c := &Client{Core: kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL, QPS: -1})}
	pvc := Resource{Name: "persistentvolumeclaims", Version: "v1", Namespaced: true}
	pv := Resource{Name: "persistentvolumes", Version: "v1"}

	us, err := c.ClaimUsage(t.Context(), "x", "data")
	if err != nil || len(us) != 1 {
		t.Fatalf("%v, %v", us, err)
	}
	if u := us["x/data"]; u.Fraction() != 0.8 || u.InodeFraction() != 0.4 || u.Capacity != 110 {
		t.Errorf("usage %+v", u)
	}
	if asked["n2"]+asked["n3"]+asked["n4"] != 0 {
		t.Errorf("asked nodes without the claim: %v", asked)
	}
	// One node that does not answer does not hide the others.
	if m := c.usage(t.Context(), pvc, "x"); len(m) != 1 || m["x/data"].Volume == nil {
		t.Errorf("claims %+v", m)
	}
	if m := c.usage(t.Context(), pv, ""); len(m) != 1 || m["pv-data"].Volume == nil {
		t.Errorf("volumes %+v", m)
	}
	down = true
	if _, err := c.ClaimUsage(t.Context(), "x", ""); err == nil || !apierrors.IsForbidden(err) {
		t.Errorf("no kubelet answers: %v", err)
	}
	if m := c.usage(t.Context(), pvc, "x"); m != nil {
		t.Errorf("usage without kubelets: %v", m)
	}
}
