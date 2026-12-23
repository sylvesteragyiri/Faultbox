package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
)

func requestCounts() ingest.RequestCounts {
	return ingest.RequestCounts{OK: 2, ServerError: 1, TotalMs: 900, MaxMs: 700, Buckets: []int64{0, 0, 0, 2, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}}
}

func requestItem(mod func(*ingest.RequestItem)) ingest.RequestItem {
	it := ingest.RequestItem{Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano), Method: "GET", Route: "/bookings/{id}", RequestCounts: requestCounts()}
	if mod != nil {
		mod(&it)
	}
	return it
}

func requestSample(mod func(*ingest.RequestSample)) ingest.RequestSample {
	ms := int64(700)
	s := ingest.RequestSample{
		Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano), Method: "GET", Route: "/bookings/{id}",
		Status: 503, Kind: "failed", DurationMs: &ms, CorrelationID: "req-42",
	}
	if mod != nil {
		mod(&s)
	}
	return s
}

func requestBatch() *ingest.TelemetryBatch {
	return &ingest.TelemetryBatch{BatchID: "0192f3a4-5b6c-7d8e-9f01-aaaaaaaaaaaa", Environment: "Production", Release: "1.2"}
}

func TestValidateRequests(t *testing.T) {
	t.Parallel()
	b := requestBatch()
	routes := []string{
		"/", "/bookings/{id}", "/bookings/{id?}", "/posts/{post:slug}", "/käse/@{name}", "/v1.2/a-b_c~d",
		"{tenant}.example.com/home", "api.example.com:8443/", "(not found)", "(other)",
	}
	for _, r := range routes {
		b.Requests = append(b.Requests, requestItem(func(it *ingest.RequestItem) { it.Route = r }))
	}
	b.Requests = append(b.Requests, requestItem(func(it *ingest.RequestItem) { it.Method = "HEAD" }))
	b.RequestMinutes = []ingest.RequestMinute{{Timestamp: now.Format(time.RFC3339), RequestCounts: requestCounts()}}
	b.RequestSamples = []ingest.RequestSample{
		requestSample(nil),
		requestSample(func(s *ingest.RequestSample) { s.Status, s.Kind = 404, "slow" }),
	}
	out, err := ingest.ValidateTelemetry(b, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Requests) != len(routes)+1 || len(out.RequestMinutes) != 1 || len(out.RequestSamples) != 2 {
		t.Fatalf("%d routes, %d minutes, %d samples", len(out.Requests), len(out.RequestMinutes), len(out.RequestSamples))
	}
	c := out.Requests[1]
	if c.Environment != "production" || c.Method != "GET" || c.Requests() != 3 || c.ServerError != 1 || c.AvgMs() != 300 || c.P50Ms() != 100 || c.P95Ms() != 700 || c.ErrorPercent() != 33.3 {
		t.Errorf("total = %+v", c)
	}
	if out.Requests[8].Method != "" || out.Requests[9].Method != "" {
		t.Error("the groups in brackets have no method")
	}
	if out.Requests[10].Method != "GET" {
		t.Error("HEAD should count as GET")
	}
	if s := out.RequestSamples[0]; s.Release != "1.2" || s.DurationMs != 700 || s.CorrelationID != "req-42" || s.Status != 503 {
		t.Errorf("sample = %+v", s)
	}
}

func TestValidateRequestsRejectsBadFields(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		field string
		mod   func(*ingest.RequestItem)
	}{
		"old":            {"timestamp", func(it *ingest.RequestItem) { it.Timestamp = now.Add(-25 * time.Hour).Format(time.RFC3339) }},
		"method":         {"method", func(it *ingest.RequestItem) { it.Method = "get" }},
		"no method":      {"method", func(it *ingest.RequestItem) { it.Method = "" }},
		"query string":   {"route", func(it *ingest.RequestItem) { it.Route = "/bookings?token=hunter2" }},
		"scheme":         {"route", func(it *ingest.RequestItem) { it.Route = "https://example.com/hunter2" }},
		"user info":      {"route", func(it *ingest.RequestItem) { it.Route = "user:hunter2@example.com/" }},
		"fragment":       {"route", func(it *ingest.RequestItem) { it.Route = "/a#hunter2" }},
		"space":          {"route", func(it *ingest.RequestItem) { it.Route = "/a hunter2" }},
		"control":        {"route", func(it *ingest.RequestItem) { it.Route = "/a\x00hunter2" }},
		"no slash":       {"route", func(it *ingest.RequestItem) { it.Route = "hunter2" }},
		"empty route":    {"route", func(it *ingest.RequestItem) { it.Route = "" }},
		"long route":     {"route", func(it *ingest.RequestItem) { it.Route = "/" + strings.Repeat("a", 255) }},
		"negative":       {"client_error", func(it *ingest.RequestItem) { it.ClientError = -1 }},
		"nothing":        {"ok", func(it *ingest.RequestItem) { it.RequestCounts = ingest.RequestCounts{Buckets: make([]int64, 14)} }},
		"too fast":       {"total_ms", func(it *ingest.RequestItem) { it.TotalMs = 600 }},
		"too slow":       {"total_ms", func(it *ingest.RequestItem) { it.TotalMs = 5000 }},
		"max":            {"max_ms", func(it *ingest.RequestItem) { it.MaxMs = -5 }},
		"few buckets":    {"buckets", func(it *ingest.RequestItem) { it.Buckets = []int64{3} }},
		"bucket sum":     {"buckets", func(it *ingest.RequestItem) { it.Buckets[0] = 4 }},
		"bucket missing": {"buckets", func(it *ingest.RequestItem) { it.Buckets[3] = 0 }},
	} {
		b := requestBatch()
		b.Requests = []ingest.RequestItem{requestItem(tc.mod)}
		_, err := ingest.ValidateTelemetry(b, nil, now)
		got := fieldErrors(t, err)
		if len(got) != 1 || got["requests[0]."+tc.field] == "" || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: errors %v", name, got)
		}
	}
	for name, tc := range map[string]struct {
		field string
		mod   func(*ingest.RequestSample)
	}{
		"status":      {"status", func(s *ingest.RequestSample) { s.Status = 99 }},
		"kind":        {"kind", func(s *ingest.RequestSample) { s.Kind = "fast" }},
		"not failed":  {"kind", func(s *ingest.RequestSample) { s.Status = 200 }},
		"failed":      {"kind", func(s *ingest.RequestSample) { s.Kind = "slow" }},
		"no duration": {"duration_ms", func(s *ingest.RequestSample) { s.DurationMs = nil }},
		"route":       {"route", func(s *ingest.RequestSample) { s.Route = "/a?b" }},
	} {
		b := requestBatch()
		b.RequestSamples = []ingest.RequestSample{requestSample(tc.mod)}
		_, err := ingest.ValidateTelemetry(b, nil, now)
		if got := fieldErrors(t, err); len(got) != 1 || got["request_samples[0]."+tc.field] == "" {
			t.Errorf("sample %s: errors %v", name, got)
		}
	}
	b := requestBatch()
	b.RequestMinutes = []ingest.RequestMinute{{Timestamp: "yesterday", RequestCounts: requestCounts()}}
	if _, err := ingest.ValidateTelemetry(b, nil, now); fieldErrors(t, err)["request_minutes[0].timestamp"] == "" {
		t.Error("a bad minute should be refused")
	}
	b = requestBatch()
	b.Requests = make([]ingest.RequestItem, ingest.MaxItemsPerList+1)
	if _, err := ingest.ValidateTelemetry(b, nil, now); fieldErrors(t, err)["requests"] == "" {
		t.Error("a list past the limit should be refused")
	}
}
