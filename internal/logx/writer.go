// Package logx keeps log output from slowing the server down.
package logx

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// Writer hands writes to an underlying writer from one goroutine, so a slow
// destination, such as a stalled disk or a full pipe, never blocks the
// caller. A request that waits to log keeps its memory, and enough of them
// waiting at once ran the server out of memory under load.
//
// At most limit bytes wait to be written. Writes past that are dropped and
// counted, and once the destination catches up a line says how many were
// lost. Each Write is kept or dropped whole, so with slog every log line is.
type Writer struct {
	out   io.Writer
	limit int

	mu      sync.Mutex
	pending [][]byte
	size    int
	dropped int64
	closed  bool

	wake chan struct{}
	done chan struct{}
}

// NewWriter starts a Writer that holds at most limit bytes for out.
func NewWriter(out io.Writer, limit int) *Writer {
	w := &Writer{out: out, limit: limit, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go w.run()
	return w
}

// Write queues a copy of p and returns at once. It never fails: a write that
// doesn't fit, or comes after Close, is dropped and counted.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	if w.closed || w.size+len(p) > w.limit {
		w.dropped++
		w.mu.Unlock()
		return len(p), nil
	}
	w.pending = append(w.pending, append([]byte(nil), p...))
	w.size += len(p)
	select { // under the lock, so Close can't close wake in between
	case w.wake <- struct{}{}:
	default: // already woken
	}
	w.mu.Unlock()
	return len(p), nil
}

// Dropped is how many writes have been dropped so far.
func (w *Writer) Dropped() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dropped
}

// Close writes what is waiting and stops the Writer. If the destination
// doesn't take it before ctx ends, the rest is abandoned.
func (w *Writer) Close(ctx context.Context) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.wake)
	}
	w.mu.Unlock()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *Writer) run() {
	defer close(w.done)
	var reported int64
	for range w.wake {
		w.flush(&reported)
	}
	w.flush(&reported) // whatever arrived between the last wake and Close
}

// flush writes everything waiting, then a line for writes dropped since the
// last one, if any.
func (w *Writer) flush(reported *int64) {
	w.mu.Lock()
	batch, dropped := w.pending, w.dropped
	w.pending = nil
	w.mu.Unlock()
	written := 0
	for _, p := range batch {
		_, _ = w.out.Write(p) // nowhere to report a failure to log
		written += len(p)
	}
	// Counted until written, so a stalled batch and the lines behind it
	// stay within limit together.
	w.mu.Lock()
	w.size -= written
	w.mu.Unlock()
	if lost := dropped - *reported; lost > 0 {
		*reported = dropped
		_, _ = w.out.Write(droppedLine(lost))
	}
}

// droppedLine matches the JSON lines slog writes.
func droppedLine(n int64) []byte {
	b, _ := json.Marshal(struct {
		Time    string `json:"time"`
		Level   string `json:"level"`
		Msg     string `json:"msg"`
		Dropped int64  `json:"dropped"`
	}{time.Now().UTC().Format(time.RFC3339Nano), "WARN", "log output fell behind; lines dropped", n})
	return append(b, '\n')
}
