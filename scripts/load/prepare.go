package main

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/app"
	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// target is what a run needs to know about a prepared database. It is
// written next to the database.
type target struct {
	Email    string
	Password string
	Projects []targetProject
}

type targetProject struct {
	ID  int64
	Key string
}

const historyDays = 28

// prepareEvents creates the projects and a dashboard user, and stores the
// events a busy server would already hold, spread over historyDays. Events go
// through the real pipeline, each validated against its own time.
func prepareEvents(ctx context.Context, st *store.Store, events int, now time.Time, progress io.Writer) (target, error) {
	secret := make([]byte, 16)
	_, _ = crand.Read(secret)
	t := target{Email: "load@example.com", Password: hex.EncodeToString(secret)}
	if _, err := app.CreateUser(ctx, st, t.Email, t.Password, store.RoleAdmin, 12); err != nil {
		return t, fmt.Errorf("create user: %w", err)
	}
	for i := range projectCount {
		key, hash, hint, err := auth.NewAPIKey()
		if err != nil {
			return t, err
		}
		p, err := st.CreateProject(ctx, fmt.Sprintf("Load %d", i+1), environments, hash, hint)
		if err != nil {
			return t, fmt.Errorf("create project: %w", err)
		}
		t.Projects = append(t.Projects, targetProject{ID: p.ID, Key: key})
	}

	q := ingest.NewQueue(2000, 256<<20)
	metrics := &ingest.Metrics{}
	proc := ingest.NewProcessor(q, st, metrics, slog.New(slog.NewTextHandler(progress, nil)), ingest.ProcessorOptions{BatchSize: 500})
	proc.Start()
	g := newGenerator(1)
	const period = historyDays * 24 * time.Hour
	started, reported := time.Now(), time.Now()
	for i := range events {
		at := now.Add(-period + time.Duration(int64(period)/int64(events)*int64(i)))
		ev := g.event(at)
		body := mustJSON(ev.body)
		pl, err := ingest.Decode(bytes.NewReader(body))
		if err != nil {
			return t, err
		}
		valid, err := ingest.Validate(pl, ev.kind, t.Projects[ev.project].ID, environments, at.Add(time.Minute), len(body))
		if err != nil {
			return t, err
		}
		for err = q.Enqueue(valid); errors.Is(err, ingest.ErrQueueFull); err = q.Enqueue(valid) {
			if err := proc.Flush(ctx); err != nil {
				return t, err
			}
		}
		if err != nil {
			return t, err
		}
		if time.Since(reported) > 15*time.Second {
			reported = time.Now()
			_, _ = fmt.Fprintf(progress, "  %d / %d events (%.0f/s)\n", i, events, float64(i)/time.Since(started).Seconds())
		}
	}
	if err := proc.Shutdown(ctx); err != nil {
		return t, err
	}
	if n := metrics.Processed.Load(); n != int64(events) {
		return t, fmt.Errorf("stored %d of %d events", n, events)
	}
	return t, nil
}

// prepareOutgoing stores what `projects` projects that call `hosts` hosts
// all day would hold: 48 hours of 5-minute totals, 30 days of daily ones,
// and samples. It also adds a channel that watches every host, with limits
// nothing reaches, so that the alert check has its full work to do.
func prepareOutgoing(ctx context.Context, st *store.Store, t target, projects, hosts int, now time.Time, progress io.Writer) error {
	ch := store.Channel{
		Name: "Load", Kind: store.ChannelWebhook, Enabled: true, Config: store.ChannelConfig{URL: "http://127.0.0.1:9/load"},
		OutgoingFailurePercent: 90, OutgoingP95Ms: store.OutgoingP95Limits[len(store.OutgoingP95Limits)-1], Cooldown: 60,
	}
	ch.OutgoingMinCalls = store.DefaultOutgoingMinCalls
	if err := store.NormalizeChannel(&ch); err != nil {
		return err
	}
	if _, err := st.CreateChannel(ctx, ch); err != nil {
		return fmt.Errorf("create channel: %w", err)
	}
	g := newGenerator(2)
	post := func(p targetProject, at time.Time, samples int) error {
		for _, env := range environments {
			b := g.outgoing(env, at, hosts, samples)
			valid, err := ingest.ValidateTelemetry(&b, environments, at)
			if err != nil {
				return err
			}
			if _, _, err := st.IngestTelemetry(ctx, p.ID, valid); err != nil {
				return err
			}
		}
		return nil
	}
	for i, p := range t.Projects[:projects] {
		for d := 29; d >= 3; d-- {
			if err := post(p, now.AddDate(0, 0, -d), 500); err != nil {
				return err
			}
		}
		for at := now.Add(-48 * time.Hour); at.Before(now); at = at.Add(store.OutgoingPeriod) {
			if err := post(p, at, 5); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(progress, "  outgoing calls for %d of %d projects\n", i+1, projects)
	}
	return nil
}

// prepareRequests stores what `projects` projects that answer `routes` routes
// all day would hold: 48 hours of totals per minute, 30 days of daily ones
// and examples.
func prepareRequests(ctx context.Context, st *store.Store, t target, projects, routes int, now time.Time, progress io.Writer) error {
	g := newGenerator(3)
	for i, p := range t.Projects[:projects] {
		post := func(b ingest.TelemetryBatch, at time.Time) error {
			valid, err := ingest.ValidateTelemetry(&b, environments, at)
			if err != nil {
				return err
			}
			_, _, err = st.IngestTelemetry(ctx, p.ID, valid)
			return err
		}
		for _, env := range environments {
			for d := 29; d >= 0; d-- {
				at := now.AddDate(0, 0, -d)
				for _, b := range g.requests(env, at, routes) {
					b.RequestMinutes = nil // below
					if err := post(b, at); err != nil {
						return err
					}
				}
			}
			for at := now.Add(-48 * time.Hour); at.Before(now); at = at.Add(time.Hour) {
				b := ingest.TelemetryBatch{BatchID: newUUID(), Environment: env}
				for m := range 60 {
					one := g.requests(env, at.Add(time.Duration(m-59)*time.Minute), 20)
					b.RequestMinutes = append(b.RequestMinutes, one[0].RequestMinutes...)
				}
				if err := post(b, at); err != nil {
					return err
				}
			}
		}
		_, _ = fmt.Fprintf(progress, "  requests for %d of %d projects\n", i+1, projects)
	}
	return nil
}

func readTarget(path string) (target, error) {
	var t target
	b, err := os.ReadFile(path) //nolint:gosec // G304: the path is the operator's own flag
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal(b, &t); err != nil {
		return t, fmt.Errorf("%s: %w", path, err)
	}
	if len(t.Projects) != projectCount {
		return t, fmt.Errorf("%s: has %d projects, want %d", path, len(t.Projects), projectCount)
	}
	return t, nil
}

func writeTarget(path string, t target) error {
	b, err := json.MarshalIndent(t, "", "  ") //nolint:gosec // G117: throwaway credentials for a load-test database
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600) //nolint:gosec // G703: the path is the operator's own flag
}
