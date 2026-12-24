package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// Octane demo data: the Shop API runs on Octane, on two hosts. Its workers
// restart after a number of requests, now and then one crashes, and an event
// stream that never notices a closed browser keeps workers busy. The workers
// of the second host have been leaking memory since yesterday. The other
// projects don't run on Octane, so their page shows its empty state.
//
// Reports go through the real validation and ingest code. History is stored
// as one report an hour, holding what the SDK sends in 60.

const (
	octaneProject     = 0 // index into projects
	octaneWorkersHost = 6
	octaneLeakyHost   = "web-2"
	octaneLeakFor     = 26 * time.Hour
	octaneMaxRequests = 2500
	octaneStuckAfter  = 30 * time.Second // the SDK's default FAULTBOX_OCTANE_STUCK_AFTER
	octaneSampleEvery = 5 * time.Minute
)

// octaneRoutes are what gets stuck: how often, for how long, and how it ends.
var octaneRoutes = []struct {
	method, route string
	stream        bool
	end           string
	share         float64
	min, max      time.Duration
}{
	{"GET", "/notifications/stream", true, store.OctaneClientGone, 0.45, 2 * time.Minute, 25 * time.Minute},
	{"GET", "/reports/{report}/export", false, store.OctaneCompleted, 0.3, 32 * time.Second, 140 * time.Second},
	{"GET", "/orders/{order}/tracking", true, store.OctaneLifetime, 0.15, 5 * time.Minute, 5 * time.Minute},
	{"POST", "/checkout/{cart}", false, store.OctaneError, 0.1, 40 * time.Second, 60 * time.Second},
}

var octaneCrashes = []struct{ reason, method, route string }{
	{"memory_limit", "GET", "/reports/{report}/export"},
	{"memory_limit", "POST", "/products/import"},
	{"timeout", "GET", "/search"},
	{"killed", "GET", "/products/{product}"},
}

type octaneRequest struct {
	id, method, route, user, end string
	stream                       bool
	started, ends                time.Time
}

type octaneWorker struct {
	id, host        string
	started, active time.Time
	requests, limit int64
	streams         int64
	base            int64 // memory once warmed up
	leaked          int64
	current         *octaneRequest
	brief           bool // a normal request was running at the last check
}

// octaneSim holds the workers between reports.
type octaneSim struct {
	rng     *rand.Rand
	now     time.Time // when seeding started
	last    time.Time
	workers []*octaneWorker
}

func newOctaneSim(rng *rand.Rand, first, now time.Time) *octaneSim {
	s := &octaneSim{rng: rng, now: now, last: first}
	for _, host := range []string{"web-1", octaneLeakyHost} {
		for range octaneWorkersHost {
			w := s.start(host, first)
			w.requests = rng.Int64N(octaneMaxRequests / 2) // they didn't all start at once
			s.workers = append(s.workers, w)
		}
	}
	return s
}

func (s *octaneSim) start(host string, at time.Time) *octaneWorker {
	return &octaneWorker{
		id: newUUID(), host: host, started: at, active: at,
		limit: octaneMaxRequests + s.rng.Int64N(500), base: 38<<20 + s.rng.Int64N(6<<20),
	}
}

func (s *octaneSim) leaking(w *octaneWorker, at time.Time) bool {
	return w.host == octaneLeakyHost && s.now.Sub(at) < octaneLeakFor
}

func (w *octaneWorker) memory() int64 {
	const cold = 24 << 20 // caches fill up during the first requests
	return cold + (w.base-cold)*min(w.requests, 100)/100 + w.leaked
}

func (w *octaneWorker) item(state, reason string) ingest.OctaneWorkerItem {
	return ingest.OctaneWorkerItem{
		ID: w.id, Host: w.host, State: state, Reason: reason,
		StartedAt: w.started.Format(time.RFC3339Nano), ActiveAt: w.active.Format(time.RFC3339Nano),
		Requests: w.requests, Streams: w.streams, Memory: w.memory(),
	}
}

func (w *octaneWorker) request(r *octaneRequest, end string, until time.Time) ingest.OctaneRequestItem {
	d := until.Sub(r.started)
	return ingest.OctaneRequestItem{
		ID: r.id, WorkerID: w.id, Host: w.host, Method: r.method, Route: r.route, UserID: r.user, Stream: r.stream,
		Stuck: d >= octaneStuckAfter, End: end, StartedAt: r.started.Format(time.RFC3339Nano), DurationMs: d.Milliseconds(),
	}
}

// step plays one minute and adds it to the report.
func (s *octaneSim) step(r *ingest.OctaneReport, at time.Time, load, stuckRate float64, sample bool) {
	busy := map[string]int64{}
	for i, w := range s.workers {
		w.brief = false
		if c := w.current; c != nil && !c.ends.After(at) {
			r.Requests = append(r.Requests, w.request(c, c.end, c.ends))
			w.current, w.active = nil, c.ends
			w.requests++
			if c.stream {
				w.streams++
			}
		}
		if w.current != nil {
			busy[w.host]++
			continue
		}
		served := int64(poisson(s.rng, 9*load))
		w.requests += served
		if served > 0 {
			w.active = at
		}
		if s.leaking(w, at) {
			w.leaked += served * 11 << 10 // about 11 MB per 1,000 requests
			w.limit = 1 << 40             // the release that leaks also dropped --max-requests
		}
		switch {
		case w.requests >= w.limit:
			w.active = at
			r.Workers = append(r.Workers, w.item(store.OctaneStopped, ""))
			s.workers[i] = s.start(w.host, at)
			continue
		case s.rng.Float64() < 0.0001: // one or two crashes a day
			c := octaneCrashes[s.rng.IntN(len(octaneCrashes))]
			q := &octaneRequest{id: newUUID(), method: c.method, route: c.route, started: at.Add(-time.Duration(300+s.rng.IntN(4000)) * time.Millisecond)}
			w.active = at
			r.Workers = append(r.Workers, w.item(store.OctaneCrashed, c.reason))
			r.Requests = append(r.Requests, w.request(q, store.OctaneCrashed, at))
			s.workers[i] = s.start(w.host, at)
			continue
		case s.rng.Float64() < stuckRate*load:
			w.current = s.stuck(at)
			busy[w.host]++
			continue
		}
		if s.rng.Float64() < 0.2*load {
			w.brief = true
			busy[w.host]++
		}
		if sample {
			r.Samples = append(r.Samples, ingest.OctaneSampleItem{WorkerID: w.id, Timestamp: at.Format(time.RFC3339Nano), Memory: w.memory(), Requests: w.requests})
		}
	}
	for _, host := range []string{"web-1", octaneLeakyHost} {
		r.Saturation = append(r.Saturation, ingest.OctaneSaturationItem{Host: host, Timestamp: at.Format(time.RFC3339Nano), Busy: busy[host], Total: octaneWorkersHost})
	}
}

func (s *octaneSim) stuck(at time.Time) *octaneRequest {
	roll, spec := s.rng.Float64(), octaneRoutes[0]
	for _, o := range octaneRoutes {
		if spec = o; roll < o.share {
			break
		}
		roll -= o.share
	}
	q := &octaneRequest{id: newUUID(), method: spec.method, route: spec.route, stream: spec.stream, end: spec.end, started: at}
	q.ends = at.Add(spec.min + time.Duration(s.rng.Int64N(int64(spec.max-spec.min)+1)))
	if s.rng.IntN(3) > 0 {
		q.user = fmt.Sprint(1 + s.rng.IntN(4000))
	}
	return q
}

// hold keeps a worker busy with a stuck request that started a while ago, so
// the newest report has something to show.
func (s *octaneSim) hold(worker, route int, at time.Time, ago, more time.Duration) {
	w, o := s.workers[worker], octaneRoutes[route]
	if w.current == nil {
		w.current = &octaneRequest{id: newUUID(), method: o.method, route: o.route, stream: o.stream, end: o.end, started: at.Add(-ago), ends: at.Add(more)}
	}
}

// report plays the time since the last one, minute by minute, up to `to`.
func (s *octaneSim) report(to time.Time) *ingest.OctaneReport {
	r := &ingest.OctaneReport{}
	for at := s.last.Add(time.Minute); !at.After(to); at = at.Add(time.Minute) {
		// Streams pile up during the project's incident (telemetryFor), and
		// for half an hour this day, so the shortest range shows it too.
		in, ago := telemetryFor[octaneProject].incident, s.now.Sub(at).Hours()
		rate := 0.0004
		if ago <= float64(in.startAgo) && ago > float64(in.startAgo-in.hours) || ago < 6.5 && ago > 6 {
			rate = 0.3
		}
		s.step(r, at, diurnal(at), rate, at.Minute()%int(octaneSampleEvery.Minutes()) == 0)
		s.last = at
	}
	for _, w := range s.workers {
		state := store.OctaneIdle
		if w.current != nil {
			state = store.OctaneBusy
			if q := w.request(w.current, store.OctaneRunning, to); q.Stuck {
				r.Requests = append(r.Requests, q)
			}
		} else if w.brief {
			state = store.OctaneBusy
		}
		r.Workers = append(r.Workers, w.item(state, ""))
	}
	return r
}

// seedOctane stores the history of the last `days` days, ending in a report
// about this moment. It returns the simulation, for liveOctane.
func seedOctane(ctx context.Context, st *store.Store, rng *rand.Rand, days int) (*octaneSim, int, error) {
	defer st.SetClock(time.Now)
	now := time.Now().UTC()
	first := now.Add(-time.Duration(days) * 24 * time.Hour)
	s := newOctaneSim(rng, first, now)
	reports := 0
	for to := first.Truncate(time.Hour).Add(time.Hour - time.Second); ; to = to.Add(time.Hour) {
		done := !to.Before(now)
		if done {
			to = now
			s.hold(0, 0, now, 14*time.Minute, 6*time.Minute)
			s.hold(1, 1, now, 48*time.Second, 90*time.Second)
			s.hold(octaneWorkersHost, 0, now, 4*time.Minute, 9*time.Minute)
		}
		if err := s.send(ctx, st, to); err != nil {
			return nil, reports, err
		}
		reports++
		if done {
			return s, reports, nil
		}
	}
}

func (s *octaneSim) send(ctx context.Context, st *store.Store, to time.Time) error {
	p := projects[octaneProject]
	st.SetClock(func() time.Time { return to })
	b := &ingest.TelemetryBatch{BatchID: newUUID(), Environment: "production", Release: releases[len(releases)-1], Octane: s.report(to)}
	valid, err := ingest.ValidateTelemetry(b, p.envs, to)
	if err != nil {
		return fmt.Errorf("octane report of %s at %s: %w", p.name, to.Format(time.RFC3339), err)
	}
	_, _, err = st.IngestTelemetry(ctx, p.id, valid)
	return err
}

// liveOctane keeps reporting once a minute, as faultbox:flush does, until the
// program is stopped. Without it, the page says after 3 minutes that no
// workers are reporting.
func liveOctane(ctx context.Context, st *store.Store, s *octaneSim) error {
	defer st.SetClock(time.Now)
	fmt.Fprintln(os.Stderr, "Reporting Octane workers every minute. Press Ctrl+C to stop.")
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := s.send(ctx, st, time.Now().UTC()); err != nil {
				return err
			}
		}
	}
}
