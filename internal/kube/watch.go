package kube

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

// Update is delivered by a Watcher every time the table changes.
type Update struct {
	Table   *Table
	Metrics map[string]Usage // by row key, for pods, nodes, claims and volumes; nil if unavailable
	Err     error
	Polling bool // the list is read again every few seconds: it cannot be watched
}

// Watcher keeps the table of one resource up to date: it lists once, then
// applies the rows the server sends for each change. Resources that cannot
// be watched (or may not, by RBAC) are polled.
type Watcher struct {
	cancel context.CancelFunc
	once   sync.Once
}

const (
	debounce      = 300 * time.Millisecond
	pollInterval  = 5 * time.Second
	metricsPeriod = 15 * time.Second
	volumesPeriod = time.Minute // the kubelets measure volumes that often
	// The whole table is read again now and then: the server computes some
	// cells ("LAST SEEN 5m") only when an object changes.
	resyncPeriod     = 2 * time.Minute
	resyncPeriodAges = 30 * time.Second // tables with a column of that kind
	// A watch that ends sooner than this did not work well: wait longer
	// before the next one.
	shortWatch = 5 * time.Second
)

// Watch starts watching r in ns and calls send with each new table. Stop the
// watcher when the tab closes.
func (c *Client) Watch(r Resource, ns string, send func(Update)) *Watcher {
	return c.WatchSelected(r, ns, "", send)
}

// WatchSelected is Watch limited to the objects matching a field selector
// (e.g. the events about one object).
func (c *Client) WatchSelected(r Resource, ns, fieldSelector string, send func(Update)) *Watcher {
	ctx, cancel := context.WithCancel(context.Background())
	w := &Watcher{cancel: cancel}
	go c.watchLoop(ctx, r, ns, fieldSelector, send)
	return w
}

// Stop ends the watch.
func (w *Watcher) Stop() { w.once.Do(w.cancel) }

func (c *Client) watchLoop(ctx context.Context, r Resource, ns, fsel string, send func(Update)) {
	var (
		mu      sync.Mutex
		metrics map[string]Usage
		last    *Table
		polling = !r.Can("watch")
	)
	wantMetrics := (r.Is("", "pods") || r.Is("", "nodes") || isVolume(r)) && fsel == ""
	period := metricsPeriod
	if isVolume(r) {
		period = volumesPeriod
	}
	emit := func(t *Table, err error) {
		mu.Lock()
		if t != nil {
			last = t
		}
		u := Update{Table: last, Metrics: metrics, Err: err, Polling: polling}
		mu.Unlock()
		if ctx.Err() == nil {
			send(u)
		}
	}
	if wantMetrics {
		go func() {
			for {
				m := c.usage(ctx, r, ns)
				mu.Lock()
				changed := m != nil || metrics != nil
				metrics = m
				has := last != nil
				mu.Unlock()
				if changed && has {
					emit(nil, nil)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(period):
				}
			}
		}()
	}

	store := &tableStore{}
	backoff := time.Second
	for ctx.Err() == nil {
		t, err := c.ListTableSelected(ctx, r, ns, fsel)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			emit(nil, err)
			if !Sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		emit(t, nil)
		if polling {
			backoff = time.Second
			if !Sleep(ctx, pollInterval) {
				return
			}
			continue
		}
		store.reset(t)
		start := time.Now()
		err = c.watchTable(ctx, r, ns, fsel, store, func() { emit(store.table(), nil) })
		if apierrors.IsForbidden(err) || apierrors.IsMethodNotSupported(err) {
			mu.Lock()
			polling = true // listing is allowed, watching is not
			mu.Unlock()
			continue
		}
		if time.Since(start) > shortWatch {
			backoff = time.Second
		}
		if !Sleep(ctx, backoff) {
			return
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// watchTable applies the changes of the collection to store, starting at
// its resource version, and calls changed (debounced). It returns when the
// list has to be read again (expired version, broken connection), with the
// reason if there is one.
func (c *Client) watchTable(ctx context.Context, r Resource, ns, fsel string, store *tableStore, changed func()) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	period := resyncPeriod
	if store.hasAges() {
		period = resyncPeriodAges
	}
	resync := time.NewTicker(period)
	defer resync.Stop()

	relist := func() error {
		t, err := c.ListTableSelected(ctx, r, ns, fsel)
		if err == nil {
			store.reset(t)
			changed()
		}
		return err
	}
	for {
		start := time.Now()
		events, errc, err := c.streamTable(ctx, r, ns, fsel, store.version)
		if err != nil {
			return err
		}
		var timer <-chan time.Time
		for open := true; open; {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case ev, ok := <-events:
				if !ok {
					open = false
					break
				}
				known, err := store.apply(ev, r.Is("", "pods"))
				if err != nil {
					return err // e.g. 410 Gone: the version is too old
				}
				if !known { // the server does not send rows: read the list again
					store.stale = true
				}
				if timer == nil && ev.Type != watch.Bookmark {
					timer = time.After(debounce)
				}
			case <-timer:
				timer = nil
				if !store.stale {
					changed()
				} else if err := relist(); err != nil {
					return err
				}
			case <-resync.C:
				if err := relist(); err != nil {
					return err
				}
			}
		}
		if timer != nil && !store.stale {
			changed()
		}
		if err := <-errc; err != nil || store.stale || time.Since(start) < shortWatch {
			return err
		}
		// The server closes watches regularly: go on from the last version.
	}
}

// tableEvent is a change in a watch of tables.
type tableEvent struct {
	Type   watch.EventType `json:"type"`
	Object json.RawMessage `json:"object"`
}

// streamTable opens a watch whose events carry table rows, as kubectl get
// --watch does. errc gives how it ended once events is closed.
func (c *Client) streamTable(ctx context.Context, r Resource, ns, fsel, version string) (<-chan tableEvent, <-chan error, error) {
	body, err := c.tableRequest(r, ns, fsel).
		Param("watch", "1").
		Param("allowWatchBookmarks", "true").
		Param("resourceVersion", version).
		Stream(ctx)
	if err != nil {
		return nil, nil, err
	}
	events, errc := make(chan tableEvent), make(chan error, 1)
	go func() {
		defer close(events)
		defer body.Close()
		dec := json.NewDecoder(body)
		for {
			var ev tableEvent
			if err := dec.Decode(&ev); err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					err = nil
				}
				errc <- err
				return
			}
			select {
			case events <- ev:
			case <-ctx.Done():
				errc <- nil
				return
			}
		}
	}()
	return events, errc, nil
}

// tableStore is the table of a collection, changed row by row.
type tableStore struct {
	columns []Column
	rows    map[string]Row
	version string
	stale   bool // a change could not be applied
}

func (s *tableStore) reset(t *Table) {
	s.columns, s.version, s.stale = t.Columns, t.ResourceVersion, false
	s.rows = make(map[string]Row, len(t.Rows))
	for _, r := range t.Rows {
		s.rows[r.Key()] = r
	}
}

// table is a copy of the current table, in the order of the API server.
func (s *tableStore) table() *Table {
	t := &Table{Columns: s.columns, ResourceVersion: s.version, Rows: make([]Row, 0, len(s.rows))}
	for _, r := range s.rows {
		t.Rows = append(t.Rows, r)
	}
	slices.SortFunc(t.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return t
}

// apply updates the rows with an event; known is false when the event has
// no table row. An ERROR event is returned as an error.
func (s *tableStore) apply(ev tableEvent, pods bool) (known bool, err error) {
	if ev.Type == watch.Error {
		var st metav1.Status
		if json.Unmarshal(ev.Object, &st) != nil {
			return false, fmt.Errorf("watch: %s", ev.Object)
		}
		return false, apierrors.FromObject(&st)
	}
	t, err := parseTable(ev.Object, pods)
	if err != nil {
		return ev.Type == watch.Bookmark, nil
	}
	if t.ResourceVersion != "" {
		s.version = t.ResourceVersion
	}
	for _, r := range t.Rows {
		if r.Version != "" {
			s.version = r.Version
		}
		switch {
		case ev.Type == watch.Bookmark:
		case ev.Type == watch.Deleted:
			delete(s.rows, r.Key())
		case len(r.Cells) != len(s.columns): // the columns of a CRD changed
			return false, nil
		default:
			s.rows[r.Key()] = r
		}
	}
	return true, nil
}

// hasAges reports whether cells other than AGE (computed by the UI) change
// with time alone.
func (s *tableStore) hasAges() bool {
	for _, c := range s.columns {
		n := strings.ToLower(c.Name)
		if n != "age" && (c.Type == "date" || strings.Contains(n, "seen") || strings.Contains(n, "duration") || n == "last schedule") {
			return true
		}
	}
	return false
}
