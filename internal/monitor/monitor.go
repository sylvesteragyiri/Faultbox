// Package monitor holds what the collectors of Redis, PostgreSQL and Typesense
// servers share: checking them in rounds, and when an alert is news.
package monitor

import (
	"context"
	"errors"
	"sync"
	"time"
)

// workers is how many servers are checked at the same time.
const workers = 4

// Loop runs rounds of checks. Create it with NewLoop.
type Loop struct {
	first chan struct{} // closed once the round made at startup is done
}

// NewLoop returns a loop that hasn't run yet.
func NewLoop() Loop { return Loop{first: make(chan struct{})} }

// Run calls round at once and then at every interval until ctx ends. Call it
// once.
func (l Loop) Run(ctx context.Context, interval time.Duration, round func(context.Context)) {
	round(ctx)
	close(l.first)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			round(ctx)
		}
	}
}

// WaitFirstPoll waits until the round that Run makes on startup is done.
func (l Loop) WaitFirstPoll(ctx context.Context) error {
	select {
	case <-l.first:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Each calls check for every server, a few at a time, and returns the errors
// of all. When ctx ends it starts no more.
func Each[T any](ctx context.Context, servers []T, check func(context.Context, T) error) error {
	var (
		wg   sync.WaitGroup
		errs = make([]error, len(servers)+1)
		free = make(chan struct{}, workers)
	)
	for i, s := range servers {
		free <- struct{}{}
		if errs[len(servers)] = ctx.Err(); errs[len(servers)] != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-free }()
			errs[i] = check(ctx, s)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
