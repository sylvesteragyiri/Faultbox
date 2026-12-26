package notify

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Host alerts: "smsc.example.com is failing". They are about a host and not
// an issue, so they don't go through evaluateBatch. Instead the totals of
// each finished 5-minute period are checked once against every channel that
// asks for it, and the alerts join the same delivery queue.
//
// A host over a channel's limit is one alert until it recovers. The state is
// stored, so a restart in the middle of an outage doesn't repeat it.

const (
	outgoingInterval = time.Minute
	// outgoingGrace is how long after a period ends it is checked. The SDK
	// sends its totals about once a minute.
	outgoingGrace = 2 * time.Minute
	// outgoingQuiet re-arms an alert when there were too few calls to judge
	// the host for this long. An app that stopped calling a failing host
	// would otherwise never hear about its next outage.
	outgoingQuiet = time.Hour
)

func (n *Notifier) watchOutgoing() {
	defer n.workersDone.Done()
	t := time.NewTicker(outgoingInterval)
	defer t.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-t.C:
			if err := n.CheckOutgoing(n.ctx); err != nil && !errors.Is(err, context.Canceled) {
				n.logger.Error("check outgoing calls for alerts", "error", err)
			}
			if err := n.CheckOctane(n.ctx); err != nil && !errors.Is(err, context.Canceled) {
				n.logger.Error("check Octane workers for alerts", "error", err)
			}
			if err := n.CheckQueues(n.ctx); err != nil && !errors.Is(err, context.Canceled) {
				n.logger.Error("check queue sizes for alerts", "error", err)
			}
			if err := n.CheckWorkers(n.ctx); err != nil && !errors.Is(err, context.Canceled) {
				n.logger.Error("check queue workers for alerts", "error", err)
			}
		}
	}
}

// CheckOutgoing checks the latest finished period, once. It runs every
// minute; tests call it directly.
func (n *Notifier) CheckOutgoing(ctx context.Context) error {
	n.outgoingMu.Lock()
	defer n.outgoingMu.Unlock()
	period := n.now().UTC().Add(-outgoingGrace).Truncate(store.OutgoingPeriod).Add(-store.OutgoingPeriod)
	if period.Equal(n.outgoingChecked) {
		return nil
	}
	if err := n.checkOutgoing(ctx, period); err != nil {
		return err // not marked as checked, so the next run tries again
	}
	n.outgoingChecked = period
	return nil
}

func (n *Notifier) checkOutgoing(ctx context.Context, period time.Time) error {
	channels, err := n.store.Channels(ctx)
	if err != nil {
		return fmt.Errorf("load channels: %w", err)
	}
	watching := map[int64]store.Channel{}
	minCalls := 0
	for _, c := range channels {
		if c.Enabled && c.WatchesOutgoing() {
			if len(watching) == 0 || c.OutgoingMinCalls < minCalls {
				minCalls = c.OutgoingMinCalls
			}
			watching[c.ID] = c
		}
	}
	stored, err := n.store.OutgoingAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load host alerts: %w", err)
	}
	alerts := make(map[store.OutgoingAlertKey]store.OutgoingAlert, len(stored))
	for _, a := range stored {
		alerts[a.OutgoingAlertKey] = a
	}

	judged := map[store.OutgoingAlertKey]bool{}
	if len(watching) > 0 {
		stats, err := n.store.OutgoingPeriodStats(ctx, period, minCalls)
		if err != nil {
			return fmt.Errorf("load outgoing calls: %w", err)
		}
		for _, p := range stats {
			for _, c := range watching {
				if !c.Matches(p.ProjectID, p.Environment) || p.Calls < int64(c.OutgoingMinCalls) {
					continue
				}
				for _, rule := range outgoingRules(c) {
					key := store.OutgoingAlertKey{ChannelID: c.ID, ProjectID: p.ProjectID, Environment: p.Environment, Host: p.Host, Rule: rule}
					judged[key] = true
					prev, known := alerts[key]
					if !known {
						prev.OutgoingAlertKey = key
					}
					if overLimit(c, rule, p) {
						err = n.hostOverLimit(ctx, c, p, period, prev)
					} else if known {
						err = n.hostRecovered(ctx, c, prev)
					}
					if err != nil {
						return err
					}
				}
			}
		}
	}

	// What's left had too few calls to judge, or nobody watches it any more.
	for key, a := range alerts {
		if judged[key] {
			continue
		}
		c, ok := watching[key.ChannelID]
		switch {
		case !ok || (key.Rule == store.OutgoingRuleFailures && c.OutgoingFailurePercent == 0) ||
			(key.Rule == store.OutgoingRuleSlow && c.OutgoingP95Ms == 0):
			err = n.store.DeleteOutgoingAlert(ctx, key)
		case !a.Active || n.now().Sub(a.OverAt) > outgoingQuiet:
			err = n.hostRecovered(ctx, c, a)
		}
		if err != nil {
			return fmt.Errorf("clear host alert: %w", err)
		}
	}
	return nil
}

func outgoingRules(c store.Channel) []store.OutgoingRule {
	var rules []store.OutgoingRule
	if c.OutgoingFailurePercent > 0 {
		rules = append(rules, store.OutgoingRuleFailures)
	}
	if c.OutgoingP95Ms > 0 {
		rules = append(rules, store.OutgoingRuleSlow)
	}
	return rules
}

func overLimit(c store.Channel, rule store.OutgoingRule, p store.OutgoingPeriodStat) bool {
	if rule == store.OutgoingRuleSlow {
		return p.OverP95(c.OutgoingP95Ms)
	}
	return p.OverFailureRate(c.OutgoingFailurePercent)
}

func outgoingCooling(c store.Channel, a store.OutgoingAlert, now time.Time) bool {
	return now.Sub(a.AlertedAt) < time.Duration(c.Cooldown)*time.Minute
}

// hostOverLimit alerts about a host unless the channel already knows. One
// that recovered and failed again within the cooldown waits for the cooldown
// to end, and alerts then if it's still over the limit.
func (n *Notifier) hostOverLimit(ctx context.Context, c store.Channel, p store.OutgoingPeriodStat, period time.Time, a store.OutgoingAlert) error {
	now := n.now()
	if !a.Active {
		if outgoingCooling(c, a, now) {
			n.suppressed.Add(1)
			return nil
		}
		if err := n.raiseOutgoing(ctx, c, a.Rule, p, period); err != nil {
			return err
		}
		a.Active, a.AlertedAt = true, now
	}
	a.OverAt = period.Add(store.OutgoingPeriod)
	if err := n.store.SaveOutgoingAlert(ctx, a); err != nil {
		return fmt.Errorf("save host alert: %w", err)
	}
	return nil
}

// hostRecovered re-arms an alert. It's remembered until the cooldown ends.
func (n *Notifier) hostRecovered(ctx context.Context, c store.Channel, a store.OutgoingAlert) error {
	if !outgoingCooling(c, a, n.now()) {
		return n.store.DeleteOutgoingAlert(ctx, a.OutgoingAlertKey)
	}
	if !a.Active {
		return nil
	}
	a.Active = false
	return n.store.SaveOutgoingAlert(ctx, a)
}

func (n *Notifier) raiseOutgoing(ctx context.Context, c store.Channel, rule store.OutgoingRule, p store.OutgoingPeriodStat, period time.Time) error {
	project, err := n.store.Project(ctx, p.ProjectID)
	if err != nil {
		return fmt.Errorf("load project for host alert: %w", err)
	}
	msg := outgoingMessage(c, rule, p, project.Name, period, n.opts.PublicURL)
	payload, err := msg.encode()
	if err != nil {
		return fmt.Errorf("encode host alert: %w", err)
	}
	// Like the Redis alerts, this is a threshold alert without an issue.
	id, err := n.store.InsertNotification(ctx, store.Notification{
		ChannelID: c.ID, ProjectID: p.ProjectID, Trigger: store.TriggerThreshold, Subject: msg.Subject, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("record host alert: %w", err)
	}
	n.raised.Add(1)
	n.enqueue(id)
	return nil
}
