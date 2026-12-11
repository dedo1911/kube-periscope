package kube

import (
	"context"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

// Update is delivered by a Watcher every time the table changes.
type Update struct {
	Table   *Table
	Metrics map[string]Usage // by row key, for pods and nodes; nil if unavailable
	Err     error
}

// Watcher keeps the table of one resource up to date: it lists once, then
// watches the collection and re-fetches the table (debounced) on every
// change. Resources that cannot be watched are polled.
type Watcher struct {
	cancel context.CancelFunc
	once   sync.Once
}

const (
	debounce      = 300 * time.Millisecond
	pollInterval  = 5 * time.Second
	resyncPeriod  = 30 * time.Second // refreshes columns like STATUS computed server-side
	metricsPeriod = 15 * time.Second
)

// Watch starts watching r in ns and calls send with each new table. Stop the
// watcher when the tab closes.
func (c *Client) Watch(r Resource, ns string, send func(Update)) *Watcher {
	ctx, cancel := context.WithCancel(context.Background())
	w := &Watcher{cancel: cancel}
	go c.watchLoop(ctx, r, ns, send)
	return w
}

// Stop ends the watch.
func (w *Watcher) Stop() { w.once.Do(w.cancel) }

func (c *Client) watchLoop(ctx context.Context, r Resource, ns string, send func(Update)) {
	var (
		mu      sync.Mutex
		metrics map[string]Usage
		last    *Table
	)
	wantMetrics := r.Is("", "pods") || r.Is("", "nodes")
	emit := func(t *Table, err error) {
		mu.Lock()
		if t != nil {
			last = t
		}
		u := Update{Table: last, Metrics: metrics, Err: err}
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
				case <-time.After(metricsPeriod):
				}
			}
		}()
	}

	backoff := time.Second
	for ctx.Err() == nil {
		t, err := c.ListTable(ctx, r, ns)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			emit(nil, err)
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		backoff = time.Second
		emit(t, nil)

		if !r.Can("watch") {
			if !sleep(ctx, pollInterval) {
				return
			}
			continue
		}
		c.watchChanges(ctx, r, ns, t.ResourceVersion, func() {
			t, err := c.ListTable(ctx, r, ns)
			if ctx.Err() == nil {
				emit(t, err)
			}
		})
		// The watch ended (expired resourceVersion, timeout, network):
		// start again with a fresh list.
		if !sleep(ctx, time.Second) {
			return
		}
	}
}

// watchChanges runs one watch and calls refresh (debounced) on every event,
// and every resyncPeriod. It returns when the watch ends.
func (c *Client) watchChanges(ctx context.Context, r Resource, ns, rv string, refresh func()) {
	ri := c.Dyn.Resource(r.GVR())
	opts := metav1.ListOptions{ResourceVersion: rv, AllowWatchBookmarks: true}
	var wi watch.Interface
	var err error
	if r.Namespaced && ns != "" {
		wi, err = ri.Namespace(ns).Watch(ctx, opts)
	} else {
		wi, err = ri.Watch(ctx, opts)
	}
	if err != nil {
		return
	}
	defer wi.Stop()

	var timer <-chan time.Time
	resync := time.NewTicker(resyncPeriod)
	defer resync.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-wi.ResultChan():
			if !ok {
				return
			}
			switch ev.Type {
			case watch.Bookmark:
				continue
			case watch.Error:
				return
			}
			if timer == nil {
				timer = time.After(debounce)
			}
		case <-timer:
			timer = nil
			refresh()
		case <-resync.C:
			refresh()
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
