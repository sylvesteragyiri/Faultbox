package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Worker alerts: a queue that had workers has had none for a while. It's
// always about a queue, never about one worker: those come and go with every
// deployment and with --max-time. Like the other queue alerts it's sent once,
// and so is the news that a worker is back.

// Workers describes a worker alert.
type Workers struct {
	Queue        string    `json:"queue"`
	Connection   string    `json:"connection"`
	Recovered    bool      `json:"recovered"`
	Running      int       `json:"running_workers"`
	LastSeenAt   time.Time `json:"last_seen_at"`
	AbsentMs     int64     `json:"absent_ms,omitempty"`
	LimitMinutes int       `json:"limit_minutes"`
	URL          string    `json:"url,omitempty"`
}

// CheckWorkers raises and ends alerts by the workers' last reports. It runs
// every minute; tests call it directly.
func (n *Notifier) CheckWorkers(ctx context.Context) error {
	n.workersMu.Lock()
	defer n.workersMu.Unlock()
	now := n.now()
	// While Faultbox itself was down, nobody could report. Give every worker
	// the time to be heard first.
	if now.Sub(n.startedAt) < store.QueueFresh {
		return nil
	}
	channels, err := n.store.Channels(ctx)
	if err != nil {
		return fmt.Errorf("load channels: %w", err)
	}
	watching := map[int64]store.Channel{}
	for _, c := range channels {
		if c.Enabled && c.WatchesWorkers() {
			watching[c.ID] = c
		}
	}
	stored, err := n.store.WorkerAlerts(ctx)
	if err != nil {
		return fmt.Errorf("load worker alerts: %w", err)
	}
	alerts := make(map[store.WorkerAlertKey]store.WorkerAlert, len(stored))
	for _, a := range stored {
		if _, ok := watching[a.ChannelID]; !ok { // forgotten without a word
			if err := n.store.DeleteWorkerAlert(ctx, a.WorkerAlertKey); err != nil {
				return fmt.Errorf("clear worker alert: %w", err)
			}
			continue
		}
		alerts[a.WorkerAlertKey] = a
	}
	if len(watching) == 0 {
		return nil
	}
	queues, err := n.store.WorkerQueues(ctx, store.TelemetryScope{})
	if err != nil {
		return err
	}
	for _, q := range queues {
		for _, c := range watching {
			if !c.Matches(q.ProjectID, q.Environment) {
				continue
			}
			key := store.WorkerAlertKey{ChannelID: c.ID, QueueID: q.ID}
			a, known := alerts[key]
			missing := q.Unattended() && now.Sub(q.SeenAt) >= time.Duration(c.QueueNoWorkerMinutes)*time.Minute
			cooling := known && now.Sub(a.AlertedAt) < time.Duration(c.Cooldown)*time.Minute
			switch {
			case missing && !a.Active && cooling:
				n.suppressed.Add(1)
			case missing && !a.Active:
				if err := n.sendWorkers(ctx, c, q, false); err != nil {
					return err
				}
				if err := n.store.SaveWorkerAlert(ctx, store.WorkerAlert{WorkerAlertKey: key, Active: true, AlertedAt: now}); err != nil {
					return fmt.Errorf("save worker alert: %w", err)
				}
			case q.Workers > 0 && a.Active:
				if err := n.sendWorkers(ctx, c, q, true); err != nil {
					return err
				}
				a.Active = false // kept until its cooldown ends
				if err := n.store.SaveWorkerAlert(ctx, a); err != nil {
					return fmt.Errorf("save worker alert: %w", err)
				}
			case known && !a.Active && !cooling:
				if err := n.store.DeleteWorkerAlert(ctx, key); err != nil {
					return fmt.Errorf("clear worker alert: %w", err)
				}
			}
		}
	}
	return nil
}

func (n *Notifier) sendWorkers(ctx context.Context, c store.Channel, q store.WorkerQueue, recovered bool) error {
	project, err := n.store.Project(ctx, q.ProjectID)
	if err != nil {
		return fmt.Errorf("load project for worker alert: %w", err)
	}
	msg := workersMessage(c, q, recovered, n.now(), project.Name, n.opts.PublicURL)
	payload, err := msg.encode()
	if err != nil {
		return fmt.Errorf("encode worker alert: %w", err)
	}
	id, err := n.store.InsertNotification(ctx, store.Notification{
		ChannelID: c.ID, ProjectID: q.ProjectID, Trigger: store.TriggerThreshold, Subject: msg.Subject, Payload: payload,
	})
	if err != nil {
		return fmt.Errorf("record worker alert: %w", err)
	}
	n.raised.Add(1)
	n.enqueue(id)
	return nil
}

func workersMessage(c store.Channel, queue store.WorkerQueue, recovered bool, now time.Time, project, publicURL string) Message {
	w := &Workers{
		Queue: queue.Queue, Connection: queue.Connection, Recovered: recovered, Running: queue.Workers,
		LastSeenAt: queue.SeenAt, LimitMinutes: c.QueueNoWorkerMinutes,
	}
	if publicURL != "" {
		w.URL = strings.TrimRight(publicURL, "/") + "/jobs?view=workers"
	}
	title, detail := "Queue "+w.Queue+" has a worker again", plural(w.Running, "worker")+" running"
	if !recovered {
		w.AbsentMs = now.Sub(queue.SeenAt).Milliseconds()
		title, detail = "Queue "+w.Queue+" has no worker", "none for "+waitText(w.AbsentMs)
	}
	return Message{
		Trigger: store.TriggerThreshold, Title: oneLine(title, 120), Channel: c.Name, Environment: queue.Environment,
		Project: &ProjectRef{ID: queue.ProjectID, Name: project}, Workers: w,
		Subject: oneLine("[Faultbox] "+title+" in "+project+" ("+queue.Environment+"): "+detail, 200),
	}
}

// text renders the body of a worker alert's email, up to the signature.
func (w Workers) text(where string) string {
	var b strings.Builder
	if w.Recovered {
		fmt.Fprintf(&b, "The queue %s has a worker again in %s.\n\n", w.Queue, where)
	} else {
		fmt.Fprintf(&b, "No worker is running for the queue %s in %s, so its jobs aren't being picked up.\n\n", w.Queue, where)
	}
	fmt.Fprintf(&b, "Connection:  %s\nRunning:     %s\n", w.Connection, plural(w.Running, "worker"))
	if !w.Recovered {
		fmt.Fprintf(&b, "Last seen:   %s (%s ago)\n", w.LastSeenAt.UTC().Format("2006-01-02 15:04 UTC"), waitText(w.AbsentMs))
		b.WriteString("Limit:       " + waitText(int64(w.LimitMinutes)*60_000) + " without a worker\n")
		b.WriteString("\nCheck that the process or container that runs queue:work or Horizon for this queue is up. Workers also stop taking jobs, and reporting, while the app is in maintenance mode.\n")
	}
	if w.URL != "" {
		b.WriteString("\nOpen in Faultbox: " + w.URL + "\n")
	}
	if !w.Recovered {
		b.WriteString("\nThis is sent once. You'll hear when a worker is back.\n")
	}
	return b.String()
}
