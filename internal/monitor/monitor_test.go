package monitor

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestEachChecksAllAndJoinsErrors(t *testing.T) {
	t.Parallel()
	var running, most, done atomic.Int64
	bad := errors.New("bad")
	err := Each(t.Context(), []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, func(_ context.Context, n int) error {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		time.Sleep(time.Millisecond)
		done.Add(1)
		if n == 3 {
			return bad
		}
		return nil
	})
	if !errors.Is(err, bad) || done.Load() != 10 || most.Load() > workers {
		t.Fatalf("err %v, %d done, %d at once", err, done.Load(), most.Load())
	}
	if err := Each(t.Context(), nil, func(context.Context, int) error { return bad }); err != nil {
		t.Fatalf("no servers: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Each(ctx, []int{1}, func(context.Context, int) error { return bad }); !errors.Is(err, context.Canceled) || errors.Is(err, bad) {
		t.Fatalf("after the end: %v", err)
	}
}

func TestLoopRunsAtOnceAndStops(t *testing.T) {
	t.Parallel()
	l := NewLoop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	short, stop := context.WithTimeout(t.Context(), time.Millisecond)
	defer stop()
	if err := l.WaitFirstPoll(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("before running: %v", err)
	}
	var rounds atomic.Int64
	done := make(chan struct{})
	go func() { defer close(done); l.Run(ctx, time.Hour, func(context.Context) { rounds.Add(1) }) }()
	if err := l.WaitFirstPoll(t.Context()); err != nil || rounds.Load() != 1 {
		t.Fatalf("%d rounds, %v", rounds.Load(), err)
	}
	cancel()
	<-done
}

func TestDecideWhatIsNews(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_800_000_000, 0)
	active := func(level int64) *store.ServerAlert {
		return &store.ServerAlert{Level: level, Active: true, AlertedAt: now.Add(-time.Hour)}
	}
	cleared := func(level int64, ago time.Duration) *store.ServerAlert {
		return &store.ServerAlert{Level: level, AlertedAt: now.Add(-time.Hour), ClearedAt: now.Add(-ago)}
	}
	const usage, down = "connections", "unreachable"
	for name, tc := range map[string]struct {
		last  *store.ServerAlert
		rule  string
		level int64
		off   bool

		news   news
		keep   bool
		active bool
		at     int64 // the level kept
	}{
		"nothing wrong":                   {rule: usage},
		"new":                             {rule: usage, level: 80, news: send, keep: true, active: true, at: 80},
		"goes on":                         {last: active(80), rule: usage, level: 80, keep: true, active: true, at: 80},
		"gets worse":                      {last: active(80), rule: usage, level: 100, news: send, keep: true, active: true, at: 100},
		"gets better, but not well":       {last: active(100), rule: usage, level: 80, keep: true, active: true, at: 100},
		"ends":                            {last: active(80), rule: usage, keep: true, at: 80},
		"ended a moment ago":              {last: cleared(80, time.Minute), rule: usage, keep: true, at: 80},
		"ended long ago":                  {last: cleared(80, RearmAfter), rule: usage},
		"back at once":                    {last: cleared(80, time.Minute), rule: usage, level: 80, keep: true, active: true, at: 80},
		"back at once and worse":          {last: cleared(80, time.Minute), rule: usage, level: 90, news: send, keep: true, active: true, at: 90},
		"back after a while":              {last: cleared(90, RearmAfter), rule: usage, level: 80, news: send, keep: true, active: true, at: 80},
		"rule turned off":                 {last: active(1), rule: usage, level: 1, off: true},
		"unreachable":                     {rule: down, level: 1, news: send, keep: true, active: true, at: 1},
		"reachable again":                 {last: active(1), rule: down, news: sendRecovered, keep: true, at: 1},
		"down again at once":              {last: cleared(1, time.Minute), rule: down, level: 1, keep: true, at: 1},
		"still down after the time is up": {last: cleared(1, RearmAfter), rule: down, level: 1, news: send, keep: true, active: true, at: 1},
	} {
		next, got := decide(tc.last, Finding{Rule: tc.rule, Level: tc.level, Off: tc.off, Recovers: tc.rule == down}, now)
		if got != tc.news || (next != nil) != tc.keep || (next != nil && (next.Active != tc.active || next.Level != tc.at || next.Active != next.ClearedAt.IsZero())) {
			t.Errorf("%s: news %d, %+v", name, got, next)
		}
	}
}

func TestSettleRemembersOnlyWhatWasSent(t *testing.T) {
	t.Parallel()
	now, failed := time.Unix(1_800_000_000, 0), errors.New("no channel")
	saved := 0
	a := Alerts{
		Send: func(bool) error { return failed }, Save: func(store.ServerAlert) error { saved++; return nil },
		Forget: func(string) error { t.Error("forgotten"); return nil },
	}
	if err := a.Settle(Finding{Rule: "memory", Level: 80}, now); !errors.Is(err, failed) || saved != 0 {
		t.Fatalf("err %v, %d saved: it would never be sent", err, saved)
	}
	a.Send = func(bool) error { return nil }
	if err := a.Settle(Finding{Rule: "memory", Level: 80}, now); err != nil || saved != 1 {
		t.Fatalf("err %v, %d saved", err, saved)
	}
}
