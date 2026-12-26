package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Queue alerts: the oldest job has waited too long, or too many are waiting.
// Like Octane alerts they aren't about an issue, and each queue is one alert
// until it recovers, which is told too: whoever restarted the workers wants
// to know that it helped. When a queue's reports stop, nothing is known, so
// it is neither raised nor called recovered.

// Queue describes a queue alert.
type Queue struct {
	Queue        string `json:"queue"`
	Connection   string `json:"connection"`
	Rule         string `json:"rule"` // wait or size
	Recovered    bool   `json:"recovered"`
	Waiting      int64  `json:"waiting_jobs"`
	OldestWaitMs int64  `json:"oldest_wait_ms"`
	LimitMs      int64  `json:"limit_ms,omitempty"`
	LimitJobs    int    `json:"limit_jobs,omitempty"`
	URL          string `json:"url,omitempty"`
}

// CheckQueues raises and ends alerts by the queues' last reports. It runs
// every minute; tests call it directly.
func (n *Notifier) CheckQueues(ctx context.Context) error {
	n.queuesMu.Lock()
	defer n.queuesMu.Unlock()
	channels, err := n.store.Channels(ctx)
	if err != nil {
		return fmt.Errorf("load channels: %w", err)
	}
	watching := map[int64]store.Channel{}
	for _, c := range channels {
		if c.Enabled && c.WatchesQueues() {
			watching[c.ID] = c
		}
	}
	stored, err := n.store.QueueAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load queue alerts: %w", err)
	}
	if len(watching) == 0 && len(stored) == 0 {
		return nil
	}
	alerts := make(map[store.QueueAlertKey]store.QueueAlert, len(stored))
	for _, a := range stored {
		alerts[a.QueueAlertKey] = a
		// Nobody watches it any more: forget it without a word.
		if c, ok := watching[a.ChannelID]; !ok || !watchesRule(c, a.Rule) {
			if err := n.store.DeleteQueueAlert(ctx, a.QueueAlertKey); err != nil {
				return fmt.Errorf("clear queue alert: %w", err)
			}
			delete(alerts, a.QueueAlertKey)
		}
	}
	if len(watching) == 0 {
		return nil
	}
	levels, err := n.store.QueueLevels(ctx)
	if err != nil {
		return fmt.Errorf("load queue sizes: %w", err)
	}
	now := n.now()
	for _, q := range levels {
		for _, c := range watching {
			if !c.Matches(q.ProjectID, q.Environment) {
				continue
			}
			for _, rule := range []store.QueueRule{store.QueueRuleWait, store.QueueRuleSize} {
				if !watchesRule(c, rule) {
					continue
				}
				key := store.QueueAlertKey{ChannelID: c.ID, QueueID: q.QueueID, Rule: rule}
				a, known := alerts[key]
				over, under := queueLevel(c, rule, q)
				cooling := known && now.Sub(a.AlertedAt) < time.Duration(c.Cooldown)*time.Minute
				switch {
				case over && !a.Active && cooling:
					n.suppressed.Add(1)
				case over && !a.Active:
					if err := n.sendQueue(ctx, c, rule, q, false); err != nil {
						return err
					}
					if err := n.store.SaveQueueAlert(ctx, store.QueueAlert{QueueAlertKey: key, Active: true, AlertedAt: now}); err != nil {
						return fmt.Errorf("save queue alert: %w", err)
					}
				case under && a.Active:
					if err := n.sendQueue(ctx, c, rule, q, true); err != nil {
						return err
					}
					a.Active = false // kept until its cooldown ends
					if err := n.store.SaveQueueAlert(ctx, a); err != nil {
						return fmt.Errorf("save queue alert: %w", err)
					}
				case known && !a.Active && !cooling:
					if err := n.store.DeleteQueueAlert(ctx, key); err != nil {
						return fmt.Errorf("clear queue alert: %w", err)
					}
				}
			}
		}
	}
	return nil
}

func watchesRule(c store.Channel, rule store.QueueRule) bool {
	if rule == store.QueueRuleWait {
		return c.QueueWaitMinutes > 0
	}
	return c.QueueWaitingJobs > 0
}

// queueLevel compares a queue with a channel's limit: both of its last
// reports have to be over it, or both under.
func queueLevel(c store.Channel, rule store.QueueRule, q store.QueueLevel) (over, under bool) {
	if rule == store.QueueRuleWait {
		limit := waitLimitMs(c)
		return q.MinWaitMs >= limit, q.MaxWaitMs < limit
	}
	limit := int64(c.QueueWaitingJobs)
	return q.MinPending >= limit, q.MaxPending < limit
}

func waitLimitMs(c store.Channel) int64 {
	return (time.Duration(c.QueueWaitMinutes) * time.Minute).Milliseconds()
}

func (n *Notifier) sendQueue(ctx context.Context, c store.Channel, rule store.QueueRule, q store.QueueLevel, recovered bool) error {
	project, err := n.store.Project(ctx, q.ProjectID)
	if err != nil {
		return fmt.Errorf("load project for queue alert: %w", err)
	}
	msg := queueMessage(c, rule, q, recovered, project.Name, n.opts.PublicURL)
	payload, err := msg.encode()
	if err != nil {
		return fmt.Errorf("encode queue alert: %w", err)
	}
	id, err := n.store.InsertNotification(ctx, store.Notification{
		ChannelID: c.ID, ProjectID: q.ProjectID, Trigger: store.TriggerThreshold, Subject: msg.Subject, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("record queue alert: %w", err)
	}
	n.raised.Add(1)
	n.enqueue(id)
	return nil
}

func queueMessage(c store.Channel, rule store.QueueRule, level store.QueueLevel, recovered bool, project, publicURL string) Message {
	q := &Queue{
		Queue: level.Queue, Connection: level.Connection, Rule: string(rule), Recovered: recovered,
		Waiting: level.Pending, OldestWaitMs: level.WaitMs,
	}
	if publicURL != "" {
		q.URL = strings.TrimRight(publicURL, "/") + "/jobs?view=queues"
	}
	var title, detail string
	if rule == store.QueueRuleWait {
		q.LimitMs = waitLimitMs(c)
		title, detail = "Jobs on "+q.Queue+" wait too long", "the oldest for "+waitText(q.OldestWaitMs)
	} else {
		q.LimitJobs = c.QueueWaitingJobs
		title, detail = "Jobs pile up on "+q.Queue, plural(int(q.Waiting), "job")+" waiting"
	}
	if recovered {
		title, detail = "Queue "+q.Queue+" has recovered", plural(int(q.Waiting), "job")+" waiting"
	}
	return Message{
		Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: c.Name, Environment: level.Environment,
		Project: &ProjectRef{ID: level.ProjectID, Name: project}, Queue: q,
		Subject: oneLine("[Faultbox] "+title+" in "+project+" ("+level.Environment+"): "+detail, 200),
	}
}

// waitText is a wait in its two largest units: waits run to hours and days.
func waitText(ms int64) string {
	s := ms / 1000
	switch {
	case s < 60:
		return fmt.Sprintf("%d s", s)
	case s < 3600:
		return fmt.Sprintf("%d min", s/60)
	case s < 86_400:
		return fmt.Sprintf("%d h %d min", s/3600, s%3600/60)
	}
	return fmt.Sprintf("%d d %d h", s/86_400, s%86_400/3600)
}

// text renders the body of a queue alert's email, up to the signature.
func (q Queue) text(where string) string {
	var b strings.Builder
	limit := fmt.Sprintf("Limit:       %s waiting\n", plural(q.LimitJobs, "job"))
	if store.QueueRule(q.Rule) == store.QueueRuleWait {
		limit = "Limit:       a wait of " + waitText(q.LimitMs) + "\n"
	}
	switch {
	case q.Recovered:
		fmt.Fprintf(&b, "The queue %s is back under its limit in %s.\n\n", q.Queue, where)
	case store.QueueRule(q.Rule) == store.QueueRuleWait:
		fmt.Fprintf(&b, "Jobs on the queue %s wait too long in %s.\n\n", q.Queue, where)
	default:
		fmt.Fprintf(&b, "Jobs pile up on the queue %s in %s.\n\n", q.Queue, where)
	}
	fmt.Fprintf(&b, "Connection:  %s\nWaiting:     %s\n", q.Connection, plural(int(q.Waiting), "job"))
	if q.OldestWaitMs > 0 {
		b.WriteString("Oldest wait: " + waitText(q.OldestWaitMs) + "\n")
	}
	b.WriteString(limit)
	if !q.Recovered {
		b.WriteString("\nCheck that a worker for this queue is running. If one is, it can't keep up: add workers, or move slow jobs to a queue of their own.\n")
	}
	if q.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + q.URL + "\n")
	}
	if !q.Recovered {
		b.WriteString("\nThis is sent once. You'll hear when the queue has recovered.\n")
	}
	return b.String()
}
