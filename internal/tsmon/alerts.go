package tsmon

import (
	"context"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/monitor"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	// UnreachableAfter is how many checks in a row must fail.
	UnreachableAfter = 3
	// NotReadyAfter is how many in a row must find the server not ready: a
	// normal restart stays quiet.
	NotReadyAfter = 5
	// SlowAfter is how many in a row must see slow searches.
	SlowAfter = 5
)

// Thresholds are the percentages of memory and disk that raise an alert. A
// machine at 100% may already have lost the process.
var Thresholds = []int64{80, 90, 95}

// finding comes with the alert to send if it's news. A rule a check can't
// judge has none.
type finding struct {
	monitor.Finding
	alert notify.Typesense
}

func found(rule string, level int64, alert notify.Typesense) finding {
	return finding{Finding: monitor.Finding{Rule: rule, Level: level, Recovers: rule == store.TypesenseUnreachable || rule == store.TypesenseUnhealthy}, alert: alert}
}

func unreachable(failures int, reason string) []finding {
	if failures < UnreachableAfter {
		return nil
	}
	return []finding{found(store.TypesenseUnreachable, 1, notify.Typesense{Reason: reason})}
}

func answered(t store.TypesenseTarget, s store.TypesenseState, streaks store.TypesenseStreaks) []finding {
	out := []finding{found(store.TypesenseUnreachable, 0, notify.Typesense{})}
	about := notify.Typesense{Problem: s.Problem}
	switch {
	case s.Problem == "":
		out = append(out, found(store.TypesenseUnhealthy, 0, about))
	case s.Problem == store.TypesenseOutOfMemory, s.Problem == store.TypesenseOutOfDisk:
		out = append(out, found(store.TypesenseUnhealthy, 2, about))
	case streaks.Unhealthy >= NotReadyAfter:
		out = append(out, found(store.TypesenseUnhealthy, 1, about))
	}
	memory := notify.Typesense{UsedBytes: s.MemoryUsed, TotalBytes: s.MemoryTotal}
	if t.MemoryLimit > 0 {
		memory = notify.Typesense{UsedBytes: s.ProcessMemory, TotalBytes: t.MemoryLimit}
	}
	out = append(out, room(store.TypesenseMemory, s.MemoryPercent(t.MemoryLimit), memory)...)
	out = append(out, room(store.TypesenseDisk, s.DiskPercent(), notify.Typesense{UsedBytes: s.DiskUsed, TotalBytes: s.DiskTotal})...)
	switch {
	case t.SlowSearchMs <= 0:
		off := found(store.TypesenseSlow, 0, notify.Typesense{})
		off.Off = true
		out = append(out, off)
	case s.SearchUs < 0: // no searches: nothing to say about their speed
	case streaks.Slow >= SlowAfter:
		out = append(out, found(store.TypesenseSlow, 1, notify.Typesense{SearchMs: float64(s.SearchUs) / 1000, LimitMs: t.SlowSearchMs}))
	case streaks.Slow == 0:
		out = append(out, found(store.TypesenseSlow, 0, notify.Typesense{}))
	}
	return out
}

// room is about memory or disk, unless the server didn't say how full it is.
func room(rule string, percent int64, alert notify.Typesense) []finding {
	if percent < 0 {
		return nil
	}
	level := int64(0)
	for _, threshold := range Thresholds {
		if percent >= threshold {
			level = threshold
		}
	}
	alert.Percent, alert.Threshold = percent, level
	return []finding{found(rule, level, alert)}
}

// alert sends what is news among the findings, and remembers it.
func (c *Collector) alert(ctx context.Context, t store.TypesenseTarget, now time.Time, findings []finding) error {
	if !t.AlertEnabled || c.alerts == nil || len(findings) == 0 {
		return nil
	}
	known, err := c.store.TypesenseAlerts(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, f := range findings {
		alerts := monitor.Alerts{
			Known: known,
			Send: func(recovered bool) error {
				f.alert.Server, f.alert.Rule, f.alert.Recovered = t.Name, f.Rule, recovered
				return c.alerts.TypesenseAlert(ctx, t.ID, f.alert)
			},
			Save:   func(a store.ServerAlert) error { return c.store.SaveTypesenseAlert(ctx, t.ID, a) },
			Forget: func(rule string) error { return c.store.DeleteTypesenseAlert(ctx, t.ID, rule) },
		}
		if err := alerts.Settle(f.Finding, now); err != nil {
			return err
		}
	}
	return nil
}
