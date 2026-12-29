package monitor

import (
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// RearmAfter is how long a problem must be gone to be news again.
const RearmAfter = 15 * time.Minute

// Finding is what a check says about one rule: how bad it is, and 0 when all
// is well.
type Finding struct {
	Rule     string
	Level    int64
	Off      bool // the rule is turned off
	Recovers bool // its end is news too
}

type news int

const (
	silent news = iota
	send
	sendRecovered
)

// Alerts is where a server's alerts are remembered and sent.
type Alerts struct {
	Known  map[string]store.ServerAlert // by rule
	Send   func(recovered bool) error
	Save   func(store.ServerAlert) error
	Forget func(rule string) error
}

// Settle sends a finding if it's news, and remembers it.
func (a Alerts) Settle(f Finding, now time.Time) error {
	var last *store.ServerAlert
	if known, ok := a.Known[f.Rule]; ok {
		last = &known
	}
	next, what := decide(last, f, now)
	if what != silent {
		if err := a.Send(what == sendRecovered); err != nil {
			return err
		}
	}
	switch {
	case next == nil && last != nil:
		return a.Forget(f.Rule)
	case next != nil && (last == nil || *next != *last):
		return a.Save(*next)
	}
	return nil
}

// decide compares a finding with what was last alerted about, and returns
// what to remember (nil for nothing) and what to send. A problem that comes
// back within RearmAfter isn't news, unless it's worse.
func decide(last *store.ServerAlert, f Finding, now time.Time) (*store.ServerAlert, news) {
	if f.Off {
		return nil, silent
	}
	raised := &store.ServerAlert{Rule: f.Rule, Level: f.Level, Active: true, AlertedAt: now}
	if last == nil {
		if f.Level == 0 {
			return nil, silent
		}
		return raised, send
	}
	next := *last
	gone := !last.Active && now.Sub(last.ClearedAt) >= RearmAfter
	switch {
	case f.Level == 0 && last.Active:
		next.Active, next.ClearedAt = false, now
		if f.Recovers {
			return &next, sendRecovered
		}
	case f.Level == 0 && gone:
		return nil, silent
	case f.Level == 0:
	case gone, f.Level > last.Level:
		return raised, send
	case !last.Active && !f.Recovers:
		next.Active, next.ClearedAt = true, time.Time{}
	}
	// A server that was called well again and isn't stays "cleared", so that
	// this is told once the time is up.
	return &next, silent
}
