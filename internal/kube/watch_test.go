package kube

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// tableServer is an API server with one list of widgets: lists counts how
// often it was read, and watches are served by the given function.
type tableServer struct {
	mu    sync.Mutex
	names []string
	lists int
	watch func(w http.ResponseWriter, n int)
	opens int
}

func widgetTable(version string, columns bool, names ...string) string {
	var rows []string
	for _, n := range names {
		rows = append(rows, fmt.Sprintf(`{"cells":[%q],"object":{"metadata":{"name":%q,"namespace":"default","resourceVersion":%q}}}`, n, n, version))
	}
	cols := "null"
	if columns {
		cols = `[{"name":"Name","type":"string"}]`
	}
	return fmt.Sprintf(`{"kind":"Table","metadata":{"resourceVersion":%q},"columnDefinitions":%s,"rows":[%s]}`, version, cols, strings.Join(rows, ","))
}

func (s *tableServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if r.URL.Query().Get("watch") == "" {
		s.lists++
		body := widgetTable("10", true, s.names...)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
		return
	}
	s.opens++
	n := s.opens
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	s.watch(w, n)
}

func (s *tableServer) listCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lists
}

func sendEvent(w http.ResponseWriter, typ, object string) {
	b, _ := json.Marshal(map[string]any{"type": typ, "object": json.RawMessage(object)})
	w.Write(append(b, '\n'))
	w.(http.Flusher).Flush()
}

func watchWidgets(t *testing.T, s *tableServer) (<-chan Update, func()) {
	t.Helper()
	srv := httptest.NewServer(s)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{Core: cs}
	ch := make(chan Update, 100)
	r := Resource{Group: "example.com", Version: "v1", Name: "widgets", Kind: "Widget", Namespaced: true, Verbs: []string{"list", "watch"}}
	w := c.Watch(r, "default", func(u Update) { ch <- u })
	// Close waits for the handlers, which may wait for the end of the test.
	return ch, func() { w.Stop(); go srv.Close() }
}

func rowNames(u Update) string {
	var out []string
	if u.Table != nil {
		for _, r := range u.Table.Rows {
			out = append(out, r.Name)
		}
	}
	return strings.Join(out, ",")
}

func waitRows(t *testing.T, ch <-chan Update, want string) Update {
	t.Helper()
	last := ""
	for deadline := time.After(5 * time.Second); ; {
		select {
		case u := <-ch:
			if last = rowNames(u); last == want {
				return u
			}
		case <-deadline:
			t.Fatalf("rows are %q, want %q", last, want)
		}
	}
}

func TestWatchAppliesRowsWithoutListingAgain(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	s := &tableServer{names: []string{"a", "c"}, watch: func(w http.ResponseWriter, _ int) {
		sendEvent(w, "ADDED", widgetTable("11", true, "b"))
		sendEvent(w, "DELETED", widgetTable("12", false, "c"))
		sendEvent(w, "BOOKMARK", widgetTable("13", false))
		<-done
	}}
	ch, stop := watchWidgets(t, s)
	defer stop()
	waitRows(t, ch, "a,c")
	u := waitRows(t, ch, "a,b")
	if u.Polling || u.Table.ResourceVersion != "13" {
		t.Errorf("polling %v, version %s", u.Polling, u.Table.ResourceVersion)
	}
	if n := s.listCount(); n != 1 {
		t.Errorf("the list was read %d times, want once", n)
	}
}

func TestWatchForbiddenPolls(t *testing.T) {
	s := &tableServer{names: []string{"a"}, watch: func(w http.ResponseWriter, _ int) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"no watch"}`)
	}}
	ch, stop := watchWidgets(t, s)
	defer stop()
	for deadline := time.After(3 * time.Second); ; {
		select {
		case u := <-ch:
			if !u.Polling {
				continue
			}
		case <-deadline:
			t.Fatal("the list is not reported as polled")
		}
		break
	}
	time.Sleep(1500 * time.Millisecond)
	if n := s.listCount(); n > 2 {
		t.Errorf("the list was read %d times in about a second", n)
	}
}

func TestWatchExpiredListsAgain(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	s := &tableServer{names: []string{"a"}}
	s.watch = func(w http.ResponseWriter, n int) {
		if n == 1 {
			s.mu.Lock()
			s.names = []string{"z"}
			s.mu.Unlock()
			sendEvent(w, "ERROR", `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Expired","code":410,"message":"too old"}`)
			return
		}
		<-done
	}
	ch, stop := watchWidgets(t, s)
	defer stop()
	waitRows(t, ch, "z")
}

// A server that answers a watch of tables with plain objects.
func TestWatchWithoutRowsListsAgain(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	s := &tableServer{names: []string{"a"}}
	s.watch = func(w http.ResponseWriter, _ int) {
		s.mu.Lock()
		s.names = []string{"a", "b"}
		s.mu.Unlock()
		sendEvent(w, "ADDED", `{"kind":"Widget","metadata":{"name":"b","resourceVersion":"11"}}`)
		<-done
	}
	ch, stop := watchWidgets(t, s)
	defer stop()
	waitRows(t, ch, "a,b")
}

func TestPodsWatchKeepsContainers(t *testing.T) {
	st := &tableStore{}
	st.reset(&Table{Columns: []Column{{Name: "Name"}}, ResourceVersion: "1"})
	ev := tableEvent{Type: "ADDED", Object: json.RawMessage(`{"kind":"Table","rows":[{"cells":["p"],"object":{"metadata":{"name":"p","namespace":"x","resourceVersion":"2"},
		"spec":{"containers":[{"name":"c"}]},"status":{"containerStatuses":[{"name":"c","ready":true,"state":{"running":{}}}]}}}]}`)}
	if known, err := st.apply(ev, true); !known || err != nil {
		t.Fatal(known, err)
	}
	if r := st.table().Rows[0]; len(r.Containers) != 1 || r.Containers[0] != ContainerRunning || st.version != "2" {
		t.Errorf("row %+v version %s", r, st.version)
	}
}
