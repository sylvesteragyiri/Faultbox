package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Octane alerts: a stuck request, every worker busy, climbing memory and
// crashing workers. Like host alerts they aren't about an issue. What is wrong
// now is read once a minute, and each route or host is one alert until it's
// over; the state is stored, so a restart doesn't repeat it.

// Octane describes an Octane alert.
type Octane struct {
	Rule     string `json:"rule"` // stuck, saturated, leak or crashes
	Route    string `json:"route,omitempty"`
	Host     string `json:"host,omitempty"`
	Requests int64  `json:"requests,omitempty"` // stuck on this route
	Longest  int64  `json:"longest_ms,omitempty"`
	Stream   bool   `json:"stream,omitempty"`
	Busy     int64  `json:"busy_workers,omitempty"`
	Workers  int64  `json:"workers,omitempty"` // all of the host's, or those that leak
	Leak     int64  `json:"bytes_per_1000_requests,omitempty"`
	Crashes  int64  `json:"crashes,omitempty"` // in the last hour
	Limit    int    `json:"limit,omitempty"`
	URL      string `json:"url,omitempty"`
}

// CheckOctane raises alerts for what is wrong now. It runs every minute;
// tests call it directly.
func (n *Notifier) CheckOctane(ctx context.Context) error {
	n.octaneMu.Lock()
	defer n.octaneMu.Unlock()
	channels, err := n.store.Channels(ctx)
	if err != nil {
		return fmt.Errorf("load channels: %w", err)
	}
	watching := map[int64]store.Channel{}
	for _, c := range channels {
		if c.Enabled && c.WatchesOctane() {
			watching[c.ID] = c
		}
	}
	stored, err := n.store.OctaneAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load Octane alerts: %w", err)
	}
	if len(watching) == 0 && len(stored) == 0 {
		return nil
	}
	alerts := make(map[store.OctaneAlertKey]store.OctaneAlert, len(stored))
	for _, a := range stored {
		alerts[a.OctaneAlertKey] = a
	}
	conditions, err := n.store.OctaneConditions(ctx)
	if err != nil {
		return fmt.Errorf("load Octane state: %w", err)
	}
	now := n.now()
	cooling := func(c store.Channel, a store.OctaneAlert) bool {
		return now.Sub(a.AlertedAt) < time.Duration(c.Cooldown)*time.Minute
	}
	current := map[store.OctaneAlertKey]bool{}
	for _, cond := range conditions {
		for _, c := range watching {
			if !c.Matches(cond.ProjectID, cond.Environment) || !wantsOctane(c, cond) {
				continue
			}
			key := store.OctaneAlertKey{ChannelID: c.ID, ProjectID: cond.ProjectID, Environment: cond.Environment, Rule: cond.Rule, Subject: cond.Subject}
			current[key] = true
			a, known := alerts[key]
			if a.Active {
				continue
			}
			if known && cooling(c, a) {
				n.suppressed.Add(1)
				continue
			}
			if err := n.raiseOctane(ctx, c, cond); err != nil {
				return err
			}
			if err := n.store.SaveOctaneAlert(ctx, store.OctaneAlert{OctaneAlertKey: key, Active: true, AlertedAt: now}); err != nil {
				return fmt.Errorf("save Octane alert: %w", err)
			}
		}
	}
	// It's over, or nobody watches it any more. An alert is remembered until
	// its cooldown ends.
	for key, a := range alerts {
		if current[key] {
			continue
		}
		c, ok := watching[key.ChannelID]
		switch {
		case !ok || !cooling(c, a):
			err = n.store.DeleteOctaneAlert(ctx, key)
		case a.Active:
			a.Active = false
			err = n.store.SaveOctaneAlert(ctx, a)
		}
		if err != nil {
			return fmt.Errorf("clear Octane alert: %w", err)
		}
	}
	return nil
}

func wantsOctane(c store.Channel, cond store.OctaneCondition) bool {
	switch cond.Rule {
	case store.OctaneRuleStuck:
		return c.OctaneStuck
	case store.OctaneRuleSaturated:
		return c.OctaneSaturated
	case store.OctaneRuleLeak:
		return c.OctaneLeak
	case store.OctaneRuleCrashes:
		return c.OctaneCrashes > 0 && cond.Count >= int64(c.OctaneCrashes)
	}
	return false
}

func (n *Notifier) raiseOctane(ctx context.Context, c store.Channel, cond store.OctaneCondition) error {
	project, err := n.store.Project(ctx, cond.ProjectID)
	if err != nil {
		return fmt.Errorf("load project for Octane alert: %w", err)
	}
	msg := octaneMessage(c, cond, project.Name, n.opts.PublicURL)
	payload, err := msg.encode()
	if err != nil {
		return fmt.Errorf("encode Octane alert: %w", err)
	}
	id, err := n.store.InsertNotification(ctx, store.Notification{
		ChannelID: c.ID, ProjectID: cond.ProjectID, Trigger: store.TriggerThreshold, Subject: msg.Subject, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("record Octane alert: %w", err)
	}
	n.raised.Add(1)
	n.enqueue(id)
	return nil
}

func octaneMessage(c store.Channel, cond store.OctaneCondition, project, publicURL string) Message {
	o := &Octane{Rule: string(cond.Rule)}
	if publicURL != "" {
		o.URL = strings.TrimRight(publicURL, "/") + "/octane?range=24h"
	}
	var title, detail string
	switch cond.Rule {
	case store.OctaneRuleStuck:
		o.Route, o.Requests, o.Longest, o.Stream = cond.Subject, cond.Count, cond.Value, cond.Stream
		title = cond.Subject + " is stuck"
		if o.Stream {
			title = "A stream on " + cond.Subject + " stays open"
		}
		detail = plural(int(cond.Count), "request") + ", the longest for " + secondsText(cond.Value)
	case store.OctaneRuleSaturated:
		o.Host, o.Busy, o.Workers = cond.Subject, cond.Count, cond.Value
		title = "Every Octane worker is busy"
		detail = fmt.Sprintf("%d of %d on %s", cond.Count, cond.Value, cond.Subject)
	case store.OctaneRuleLeak:
		o.Host, o.Workers, o.Leak = cond.Subject, cond.Count, cond.Value
		title = "Octane memory keeps climbing"
		detail = plural(int(cond.Count), "worker") + " on " + cond.Subject + ", up to " + byteText(cond.Value) + " per 1,000 requests"
	case store.OctaneRuleCrashes:
		o.Crashes, o.Limit = cond.Count, c.OctaneCrashes
		title = "Octane workers are crashing"
		detail = fmt.Sprintf("%d in the last hour", cond.Count)
	}
	return Message{
		Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: c.Name, Environment: cond.Environment,
		Project: &ProjectRef{ID: cond.ProjectID, Name: project}, Octane: o,
		Subject: oneLine("[Faultbox] "+title+" in "+project+" ("+cond.Environment+"): "+detail, 200),
	}
}

func secondsText(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

// text renders the body of an Octane alert's email, up to the signature.
func (o Octane) text(where string) string {
	var b strings.Builder
	switch store.OctaneRule(o.Rule) {
	case store.OctaneRuleStuck:
		fmt.Fprintf(&b, "%s on %s ran past the limit in %s, the longest for %s so far.\n\n", plural(int(o.Requests), "request"), o.Route, where, secondsText(o.Longest))
		b.WriteString("Each one holds an Octane worker until it ends.\n")
		if o.Stream {
			b.WriteString("It's a stream, and the browser may be long gone: PHP only notices when it writes. Faultbox::stream() sends heartbeats and ends a stream by itself.\n")
		}
	case store.OctaneRuleSaturated:
		fmt.Fprintf(&b, "All %d Octane workers on %s are busy in %s. New requests wait until one is free.\n", o.Workers, o.Host, where)
	case store.OctaneRuleLeak:
		fmt.Fprintf(&b, "The memory of %s on %s keeps climbing in %s, by up to %s per 1,000 requests.\n\n", plural(int(o.Workers), "Octane worker"), o.Host, where, byteText(o.Leak))
		b.WriteString("Look for static properties or singletons that collect data from every request. A lower --max-requests limits the damage.\n")
	case store.OctaneRuleCrashes:
		fmt.Fprintf(&b, "%s in %s in the last hour (alert from %d). Clean restarts, such as after --max-requests, aren't counted.\n", crashText(o.Crashes), where, o.Limit)
	}
	if o.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + o.URL + "\n")
	}
	b.WriteString("\nThis is sent once. You'll hear about it again if it stops and then comes back.\n")
	return b.String()
}

func crashText(n int64) string {
	if n == 1 {
		return "1 Octane worker crashed"
	}
	return fmt.Sprintf("%d Octane workers crashed", n)
}
