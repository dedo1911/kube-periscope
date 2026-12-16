package term

import (
	"io"
	"sync"
)

// inputQueue sends input to a program in the order it was typed, without
// blocking the sender: the pipe blocks until the program reads, which over a
// slow connection takes a while.
type inputQueue struct {
	mu     sync.Mutex
	ready  *sync.Cond
	buf    []byte
	closed bool
}

func newInputQueue(w *io.PipeWriter) *inputQueue {
	q := &inputQueue{}
	q.ready = sync.NewCond(&q.mu)
	go q.pump(w)
	return q
}

// push queues a copy of p.
func (q *inputQueue) push(p []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.buf = append(q.buf, p...)
		q.ready.Signal()
	}
}

// close ends the input: the program sees EOF after what was queued.
func (q *inputQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.ready.Signal()
}

func (q *inputQueue) pump(w *io.PipeWriter) {
	defer w.Close()
	for {
		q.mu.Lock()
		for len(q.buf) == 0 && !q.closed {
			q.ready.Wait()
		}
		p := q.buf
		q.buf = nil
		q.mu.Unlock()
		if len(p) == 0 {
			return // closed, and everything was sent
		}
		if _, err := w.Write(p); err != nil {
			q.close() // the program ended
			return
		}
	}
}
