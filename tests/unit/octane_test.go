package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func octanePoints(n int, memory func(i int) int64) []store.OctanePoint {
	out := make([]store.OctanePoint, n)
	for i := range out {
		out[i] = store.OctanePoint{Requests: int64(i+1) * 100, Memory: 40<<20 + memory(i)}
	}
	return out
}

func TestOctaneLeak(t *testing.T) {
	t.Parallel()
	const mb = int64(1 << 20)
	for name, tc := range map[string]struct {
		points []store.OctanePoint
		leak   bool
	}{
		"none":                 {nil, false},
		"steady":               {octanePoints(40, func(i int) int64 { return int64(i%5) * mb }), false},
		"10 MB per 1,000":      {octanePoints(40, func(i int) int64 { return int64(i) * mb }), true},
		"2 MB per 1,000":       {octanePoints(60, func(i int) int64 { return int64(i) * mb / 5 }), false},
		"warmed up, then flat": {octanePoints(40, func(i int) int64 { return min(int64(i), 10) * 3 * mb }), false},
		"noisy but climbing":   {octanePoints(40, func(i int) int64 { return int64(i)*mb + int64(i%3)*mb }), true},
		"too few samples":      {octanePoints(5, func(i int) int64 { return int64(i) * 10 * mb }), false},
		"no requests between":  {make([]store.OctanePoint, 20), false},
	} {
		if got := store.OctaneLeak(tc.points); (got > 0) != tc.leak {
			t.Errorf("%s: leak = %d", name, got)
		}
	}
	// A quiet app's new worker: 20 MB of classes and caches over its first
	// 100 requests, sampled every 10.
	var fresh []store.OctanePoint
	for i := range int64(11) {
		fresh = append(fresh, store.OctanePoint{Requests: i * 10, Memory: 24<<20 + i*2*mb})
	}
	if got := store.OctaneLeak(fresh); got != 0 {
		t.Errorf("warming up counted as a leak of %d", got)
	}
	if got := store.OctaneLeak(octanePoints(40, func(i int) int64 { return int64(i) * mb })); got != 10*mb {
		t.Errorf("rate = %d, want 10 MB", got)
	}
}

func TestOctaneReportValidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := now.Format(time.RFC3339)
	const id = "01900000-0000-7000-8000-000000000001"
	valid := func() *ingest.OctaneReport {
		return &ingest.OctaneReport{
			Workers:    []ingest.OctaneWorkerItem{{ID: id, Host: "web-1", State: "idle", StartedAt: now.AddDate(0, -2, 0).Format(time.RFC3339), ActiveAt: at, Memory: 1}},
			Samples:    []ingest.OctaneSampleItem{{WorkerID: id, Timestamp: at, Memory: 1, Requests: 1}},
			Requests:   []ingest.OctaneRequestItem{{ID: id, WorkerID: id, Host: "web-1", Method: "GET", Route: "/orders/{order}/{page?}", End: "running", StartedAt: at, DurationMs: 1}},
			Saturation: []ingest.OctaneSaturationItem{{Host: "web-1", Timestamp: at, Busy: 1, Total: 1}},
		}
	}
	validate := func(r *ingest.OctaneReport) (store.TelemetryBatch, error) {
		return ingest.ValidateTelemetry(&ingest.TelemetryBatch{BatchID: id, Environment: "production", Octane: r}, nil, now)
	}
	out, err := validate(valid())
	if err != nil || out.Octane == nil || out.Octane.Environment != "production" || len(out.Octane.Workers) != 1 {
		t.Fatalf("valid report: %+v, %v", out.Octane, err)
	}
	if _, err := validate(&ingest.OctaneReport{}); err == nil {
		t.Error("an empty report should be refused")
	}
	for field, edit := range map[string]func(*ingest.OctaneReport){
		"octane.workers[0].id":           func(r *ingest.OctaneReport) { r.Workers[0].ID = "1" },
		"octane.workers[0].host":         func(r *ingest.OctaneReport) { r.Workers[0].Host = "web 1" },
		"octane.workers[0].state":        func(r *ingest.OctaneReport) { r.Workers[0].State = "sleeping" },
		"octane.workers[0].reason":       func(r *ingest.OctaneReport) { r.Workers[0].State = "crashed" },
		"octane.workers[0].started_at":   func(r *ingest.OctaneReport) { r.Workers[0].StartedAt = "2020-01-01T00:00:00Z" },
		"octane.workers[0].memory":       func(r *ingest.OctaneReport) { r.Workers[0].Memory = -1 },
		"octane.samples[0].timestamp":    func(r *ingest.OctaneReport) { r.Samples[0].Timestamp = "yesterday" },
		"octane.requests[0].method":      func(r *ingest.OctaneReport) { r.Requests[0].Method = "get" },
		"octane.requests[0].route":       func(r *ingest.OctaneReport) { r.Requests[0].Route = "/orders?token=hunter2" },
		"octane.requests[0].end":         func(r *ingest.OctaneReport) { r.Requests[0].End = "" },
		"octane.requests[0].duration_ms": func(r *ingest.OctaneReport) { r.Requests[0].DurationMs = -1 },
		"octane.saturation[0].busy":      func(r *ingest.OctaneReport) { r.Saturation[0].Busy = 2 },
		"octane.saturation[0].total":     func(r *ingest.OctaneReport) { r.Saturation[0].Total = 0 },
		"octane.workers":                 func(r *ingest.OctaneReport) { r.Workers = make([]ingest.OctaneWorkerItem, 501) },
	} {
		r := valid()
		edit(r)
		_, err := validate(r)
		if err == nil || !hasField(err, field) {
			t.Errorf("%s: %v", field, err)
		}
	}
	// Values in place of parameters are masked, words stay.
	r := valid()
	r.Requests[0].Route = "/oauth2/users/991/01900000-0000-7000-8000-000000000001"
	if out, err = validate(r); err != nil || out.Octane.Requests[0].Route != "/oauth2/users/*/*" {
		t.Errorf("masked route: %v %v", out.Octane, err)
	}
	r.Requests[0].Route = "/users/jane@example.com"
	if _, err := validate(r); err == nil || strings.Contains(err.Error(), "jane") {
		t.Errorf("an email address in a route: %v", err)
	}
}

func hasField(err error, field string) bool {
	ve, ok := err.(*ingest.ValidationError) //nolint:errorlint // returned unwrapped
	if !ok {
		return false
	}
	for _, f := range ve.Fields {
		if f.Field == field {
			return true
		}
	}
	return false
}
