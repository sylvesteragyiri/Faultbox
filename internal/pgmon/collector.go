package pgmon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	// Interval is the time between checks.
	Interval = time.Minute
	// MaxServers bounds a round of checks to less than Interval, even if none
	// of the servers answers: 20 in 4 workers, for up to 10 seconds each.
	MaxServers  = 20
	pollWorkers = 4

	maxGap     = 10 * time.Minute // between two checks whose counts are compared
	slowChecks = time.Hour        // between reading sizes and the rights on tables
)

// AlertSender delivers an alert to the notification channels.
type AlertSender interface {
	PostgresAlert(ctx context.Context, targetID int64, p notify.Postgres) error
}

// Collector checks the servers every minute. The retention sweep deletes old
// history.
type Collector struct {
	store  *store.Store
	key    []byte
	logger *slog.Logger
	alerts AlertSender
	now    func() time.Time
	first  chan struct{} // closed once the check made at startup is done

	polling sync.Mutex // one round at a time
	mu      sync.Mutex
	memory  map[int64]remembered // by server
}

// remembered is what the next check of a server needs from the last one.
type remembered struct {
	updated  time.Time // the server's settings it belongs to
	at       time.Time
	counters map[string]counters
	slowAt   time.Time // when the hourly part was last read
}

// New returns a collector that unseals URLs with key.
func New(st *store.Store, key []byte, alerts AlertSender, logger *slog.Logger) *Collector {
	return &Collector{store: st, key: key, logger: logger, alerts: alerts, now: time.Now, first: make(chan struct{}), memory: map[int64]remembered{}}
}

// SetClock replaces the clock. Tests use it.
func (c *Collector) SetClock(now func() time.Time) { c.now = now }

// Run checks at once and then every minute until ctx ends. Call it once.
func (c *Collector) Run(ctx context.Context) {
	c.round(ctx)
	close(c.first)
	t := time.NewTicker(Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.round(ctx)
		}
	}
}

func (c *Collector) round(ctx context.Context) {
	if err := c.Poll(ctx); err != nil && ctx.Err() == nil {
		c.logger.Error("PostgreSQL monitoring", "error", err)
	}
}

// WaitFirstPoll waits until the check that Run makes on startup is done.
func (c *Collector) WaitFirstPoll(ctx context.Context) error {
	select {
	case <-c.first:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Poll checks every enabled server once. A server that can't be checked is a
// result, not an error: errors are about Faultbox's own database.
func (c *Collector) Poll(ctx context.Context) error {
	c.polling.Lock()
	defer c.polling.Unlock()
	statuses, err := c.store.PostgresStatuses(ctx)
	if err != nil {
		return err
	}
	c.forget(statuses)
	var (
		wg   sync.WaitGroup
		errs = make([]error, len(statuses))
		free = make(chan struct{}, pollWorkers)
	)
	for i, st := range statuses {
		if !st.Target.Enabled {
			continue
		}
		free <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-free }()
			if err := c.check(ctx, st.Target); err != nil {
				errs[i] = fmt.Errorf("server %d: %w", st.Target.ID, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// forget drops what is remembered of servers that are gone, paused or changed.
func (c *Collector) forget(statuses []store.PostgresStatus) {
	current := map[int64]time.Time{}
	for _, st := range statuses {
		if st.Target.Enabled {
			current[st.Target.ID] = st.Target.UpdatedAt
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, m := range c.memory {
		if at, ok := current[id]; !ok || !at.Equal(m.updated) {
			delete(c.memory, id)
		}
	}
}

func (c *Collector) check(ctx context.Context, t store.PostgresTarget) error {
	c.mu.Lock()
	last := c.memory[t.ID]
	c.mu.Unlock()
	now := c.now().UTC()
	slow := now.Sub(last.slowAt) >= slowChecks
	var r Reading
	plain, err := auth.Unseal(c.key, t.Endpoint)
	if err != nil {
		err = errUndecrypted
	} else {
		r, err = Inspect(ctx, string(plain), Want{Sizes: slow, Tables: slow})
	}
	if ctx.Err() != nil {
		return nil // Faultbox is stopping: this says nothing about the server
	}
	if err != nil {
		err = c.failed(ctx, t, now, err)
	} else {
		r.State.At = now
		next := remembered{updated: t.UpdatedAt, at: now, counters: r.counters, slowAt: last.slowAt}
		if slow {
			next.slowAt = now
		}
		err = c.succeeded(ctx, t, r, countsBetween(last, next))
		c.mu.Lock()
		c.memory[t.ID] = next
		c.mu.Unlock()
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted meanwhile
	}
	return err
}

func (c *Collector) succeeded(ctx context.Context, t store.PostgresTarget, r Reading, counts store.PostgresCounts) error {
	if err := c.store.RecordPostgresCheck(ctx, store.PostgresCheck{TargetID: t.ID, State: r.State, Counts: counts, Sizes: r.Sizes}); err != nil {
		return err
	}
	return c.alert(ctx, t, r.State.At, reachable(t, r))
}

func (c *Collector) failed(ctx context.Context, t store.PostgresTarget, now time.Time, reason error) error {
	if errors.Is(reason, ServerFull) {
		limit, err := c.store.RecordPostgresFull(ctx, t.ID, now, reason.Error())
		if err != nil {
			return err
		}
		return c.alert(ctx, t, now, full(limit))
	}
	failures, err := c.store.RecordPostgresFailure(ctx, t.ID, now, reason.Error())
	if err != nil {
		return err
	}
	if failures == 1 { // not every minute until someone fixes it
		c.logger.Warn("PostgreSQL check failed", "target_id", t.ID, "reason", reason.Error())
	}
	return c.alert(ctx, t, now, unreachable(failures, reason.Error()))
}

// countsBetween adds up what happened in every database between two checks. A
// database whose statistics were reset, or that is new, counts from the next
// check on.
func countsBetween(last, next remembered) store.PostgresCounts {
	var n store.PostgresCounts
	elapsed := next.at.Sub(last.at)
	if last.counters == nil || elapsed <= 0 || elapsed > maxGap {
		return n
	}
	for name, b := range next.counters {
		a, ok := last.counters[name]
		if !ok || a.reset != b.reset || b.commits < a.commits || b.rollbacks < a.rollbacks || b.hit < a.hit || b.read < a.read ||
			b.temp < a.temp || b.deadlocks < a.deadlocks {
			continue
		}
		n.CoveredMs = elapsed.Milliseconds()
		n.Commits += b.commits - a.commits
		n.Rollbacks += b.rollbacks - a.rollbacks
		n.BlocksHit += b.hit - a.hit
		n.BlocksRead += b.read - a.read
		n.TempBytes += b.temp - a.temp
		n.Deadlocks += b.deadlocks - a.deadlocks
	}
	return n
}
