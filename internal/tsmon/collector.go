package tsmon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/monitor"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	// Interval is the time between checks.
	Interval = time.Minute
	// MaxServers bounds a round of checks to less than Interval, even if none
	// of the servers answers: 20, 4 at a time, for up to 5 seconds each.
	MaxServers = 20
)

// AlertSender delivers an alert to the notification channels.
type AlertSender interface {
	TypesenseAlert(ctx context.Context, targetID int64, a notify.Typesense) error
}

// Collector checks the servers every minute. The retention sweep deletes old
// history.
type Collector struct {
	monitor.Loop
	store  *store.Store
	key    []byte
	logger *slog.Logger
	alerts AlertSender
	now    func() time.Time

	polling sync.Mutex // one round at a time
}

// New returns a collector that unseals logins with key.
func New(st *store.Store, key []byte, alerts AlertSender, logger *slog.Logger) *Collector {
	return &Collector{Loop: monitor.NewLoop(), store: st, key: key, logger: logger, alerts: alerts, now: time.Now}
}

// SetClock replaces the clock. Tests use it.
func (c *Collector) SetClock(now func() time.Time) { c.now = now }

// Run checks at once and then every minute until ctx ends. Call it once.
func (c *Collector) Run(ctx context.Context) {
	c.Loop.Run(ctx, Interval, func(ctx context.Context) {
		if err := c.Poll(ctx); err != nil && ctx.Err() == nil {
			c.logger.Error("Typesense monitoring", "error", err)
		}
	})
}

// Poll checks every enabled server once. A server that can't be checked is a
// result, not an error: errors are about Faultbox's own database.
func (c *Collector) Poll(ctx context.Context) error {
	c.polling.Lock()
	defer c.polling.Unlock()
	statuses, err := c.store.TypesenseStatuses(ctx)
	if err != nil {
		return err
	}
	return monitor.Each(ctx, statuses, func(ctx context.Context, st store.TypesenseStatus) error {
		if !st.Target.Enabled {
			return nil
		}
		if err := c.check(ctx, st.Target); err != nil && !errors.Is(err, store.ErrNotFound) { // deleted meanwhile
			return fmt.Errorf("server %d: %w", st.Target.ID, err)
		}
		return nil
	})
}

func (c *Collector) check(ctx context.Context, t store.TypesenseTarget) error {
	now := c.now().UTC()
	var state store.TypesenseState
	login, err := OpenLogin(c.key, t.Endpoint)
	if err == nil {
		state, err = Inspect(ctx, login)
	}
	if ctx.Err() != nil {
		return nil // Faultbox is stopping: this says nothing about the server
	}
	if err != nil {
		failures, dbErr := c.store.RecordTypesenseFailure(ctx, t.ID, now, err.Error())
		if dbErr != nil {
			return dbErr
		}
		if failures == 1 { // not every minute until someone fixes it
			c.logger.Warn("Typesense check failed", "target_id", t.ID, "reason", err.Error())
		}
		return c.alert(ctx, t, now, unreachable(failures, err.Error()))
	}
	state.At = now
	streaks, err := c.store.RecordTypesenseCheck(ctx, t.ID, state)
	if err != nil {
		return err
	}
	return c.alert(ctx, t, now, answered(t, state, streaks))
}
