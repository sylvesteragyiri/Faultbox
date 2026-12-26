package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/httpx"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The load only means something if it is the D15 one: valid events of about
// 20 KB, up to 256 KB, a tenth of them queue failures.
func TestEventsMatchTheReferenceWorkload(t *testing.T) {
	g, now := newGenerator(1), time.Now()
	const n = 5000
	total, largest, failures, perProject, types := 0, 0, 0, map[int]int{}, map[string]bool{}
	for range n {
		ev := g.event(now)
		body := mustJSON(ev.body)
		p, err := ingest.Decode(bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ingest.Validate(p, ev.kind, 1, environments, now, len(body)); err != nil {
			t.Fatal(err)
		}
		total, largest = total+len(body), max(largest, len(body))
		perProject[ev.project]++
		types[p.Exception.Type+p.Exception.Frames[0].Class] = true
		if ev.kind == ingest.KindQueueFailure {
			failures++
		}
	}
	if avg := total / n; avg < 17_000 || avg > 23_000 {
		t.Errorf("average body is %d bytes, want about 20,000", avg)
	}
	if largest > maxBodyBytes || largest < maxBodyBytes/2 {
		t.Errorf("largest body is %d bytes, want close to but not over %d", largest, maxBodyBytes)
	}
	if failures < n/13 || failures > n/8 {
		t.Errorf("%d of %d are queue failures, want a tenth", failures, n)
	}
	if len(types) < fingerprintCount*8/10 {
		t.Errorf("only %d distinct issues", len(types))
	}
	// A burst must be within each project's own limit of 50 a second.
	for p, c := range perProject {
		if c*200/n >= 50 {
			t.Errorf("project %d gets %d of %d events, over its rate limit in a burst", p, c, n)
		}
	}
}

func TestOutgoingBatchesAreValidAtTheCap(t *testing.T) {
	now := time.Now()
	b := newGenerator(1).outgoing("production", now, store.OutgoingHostCap, 50)
	if len(b.Outgoing) != store.OutgoingHostCap || len(b.OutgoingSamples) != 50 {
		t.Fatalf("%d hosts and %d samples", len(b.Outgoing), len(b.OutgoingSamples))
	}
	if _, err := ingest.ValidateTelemetry(&b, environments, now); err != nil {
		t.Fatal(err)
	}
}

func TestRequestBatchesAreValidAtTheCap(t *testing.T) {
	now := time.Now()
	batches := newGenerator(1).requests("production", now, store.RequestRouteCap)
	if len(batches) != store.RequestRouteCap/routesPerBatch+60/examplesPerBatch {
		t.Fatalf("%d batches", len(batches))
	}
	var routes, minute int64
	for i, b := range batches {
		valid, err := ingest.ValidateTelemetry(&b, environments, now)
		if err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
		for _, r := range valid.Requests {
			routes += r.Requests()
		}
		for _, m := range valid.RequestMinutes {
			minute += m.Requests()
		}
	}
	if routes == 0 || routes != minute {
		t.Errorf("%d requests per route, %d in the minute", routes, minute)
	}
}

func TestPrepareAndRun(t *testing.T) {
	ctx := context.Background()
	cfg := testutil.Config(t)
	cfg.DatabasePath = filepath.Join(t.TempDir(), "load.db")
	st, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		t.Fatal(err)
	}
	tgt, err := prepareEvents(ctx, st, 200, time.Now().UTC(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareOutgoing(ctx, st, tgt, 1, 5, time.Now().UTC(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := prepareRequests(ctx, st, tgt, 1, 5, time.Now().UTC(), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "target.json")
	if err := writeTarget(file, tgt); err != nil {
		t.Fatal(err)
	}
	if tgt, err = readTarget(file); err != nil {
		t.Fatal(err)
	}

	a := testutil.NewAppWithConfig(t, cfg)
	var out strings.Builder
	_, err = run(ctx, tgt, runOptions{
		url: a.Server.URL, duration: 5 * time.Second, rate: 20, burstRate: 60, burstEvery: 5 * time.Second, burstFor: time.Second,
		users: 2, think: 50 * time.Millisecond, outgoing: 1, hosts: 5, requests: 1, routes: 5,
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	// How fast this machine is isn't the point here; that everything was
	// accepted and measured is.
	for _, want := range []string{"events refused at the steady rate: 0", "events refused in or after bursts: 0", "outgoing batches refused: 0", "request batches refused: 0", "request batches  ", "longest backlog after a burst", "/outgoing?range=24h"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
	a.WaitProcessed()
}

// A server that dies overnight mustn't cost the rest of the run.
func TestReportSaysWhenTheServerStoppedAnswering(t *testing.T) {
	r := &results{events: map[string]*timing{steady: {}, burst: {}, drain: {}}, pages: map[string]*timing{}}
	r.events[steady].add(time.Millisecond, 202, true)
	r.events[steady].add(time.Second, 0, false)
	r.problem("the server stopped answering, so the run ended early")
	var out strings.Builder
	if r.report(&out) {
		t.Error("the run passed")
	}
	for _, want := range []string{"FAIL  events refused at the steady rate: 1", "FAIL  the server stopped answering"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRefusesBadFlags(t *testing.T) {
	for _, args := range [][]string{
		nil, {"other"}, {"prepare"}, {"run"},
		{"prepare", "-db", "x.db", "-outgoing", "11"},
		{"prepare", "-db", "x.db", "-requests", "11"},
		{"prepare", "-db", "x.db", "-requests", "1", "-routes", "0"},
		{"run", "-target", "x.json", "-burst-for", "10m"},
		{"run", "-target", filepath.Join(t.TempDir(), "missing.json")},
	} {
		if ok, err := command(context.Background(), args); ok || err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

// D15 allows refusals in a burst only because the queue is full, so the
// report tells a full queue apart from other 503s, such as server_busy.
func TestRefusalsAreToldApart(t *testing.T) {
	code := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteError(w, http.StatusServiceUnavailable, code, "busy")
	}))
	defer srv.Close()
	r := &runner{opt: runOptions{url: srv.URL}, api: srv.Client()}
	for _, want := range []string{ingest.RejectQueueFull, "server_busy"} {
		code = want
		status, _, got := r.post(t.Context(), "/api/v1/events", "key", []byte(`{}`))
		if status != http.StatusServiceUnavailable || got != want {
			t.Errorf("post = %d %q, want 503 %q", status, got, want)
		}
	}
}
