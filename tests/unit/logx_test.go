package unit

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/logx"
)

// stalledOutput is a destination that takes nothing until released, like a
// disk that has frozen.
type stalledOutput struct {
	release chan struct{}
	mu      sync.Mutex
	got     strings.Builder
}

func newStalledOutput() *stalledOutput { return &stalledOutput{release: make(chan struct{})} }

func (s *stalledOutput) Write(p []byte) (int, error) {
	<-s.release
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.Write(p)
}

func (s *stalledOutput) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.got.String()
}

func TestLogWriterKeepsOrderAndFlushesOnClose(t *testing.T) {
	t.Parallel()
	out := newStalledOutput()
	close(out.release)
	w := logx.NewWriter(out, 1<<10)
	for _, line := range []string{"one\n", "two\n", "three\n"} {
		if n, err := w.Write([]byte(line)); n != len(line) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "one\ntwo\nthree\n" || w.Dropped() != 0 {
		t.Errorf("output %q, dropped %d", got, w.Dropped())
	}
	// After Close a write is dropped, not a panic.
	if n, err := w.Write([]byte("late\n")); n != 5 || err != nil || w.Dropped() != 1 {
		t.Errorf("write after Close = %d, %v, dropped %d", n, err, w.Dropped())
	}
}

// The bug: a request logged straight to stdout, so when the disk stalled
// every request waited, holding its memory, until the server ran out.
func TestLogWriterNeverWaitsForAStalledOutput(t *testing.T) {
	t.Parallel()
	out := newStalledOutput()
	w := logx.NewWriter(out, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			_, _ = w.Write([]byte("line\n")) // 5 bytes: two fit while the output is stalled
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Write waited for a stalled output")
	}
	if d := w.Dropped(); d != 98 {
		t.Errorf("dropped %d of 100 lines with room for 2", d)
	}

	close(out.release)
	if err := w.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.HasPrefix(got, "line\nline\n") || !strings.Contains(got, `"level":"WARN"`) || !strings.Contains(got, `"dropped":`) {
		t.Errorf("output after the stall:\n%s", got)
	}
}

func TestLogWriterCloseGivesUpOnAStalledOutput(t *testing.T) {
	t.Parallel()
	out := newStalledOutput()
	defer close(out.release)
	w := logx.NewWriter(out, 1<<10)
	_, _ = w.Write([]byte("stuck\n"))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := w.Close(ctx); err == nil {
		t.Error("Close returned while the output was stalled")
	}
}
