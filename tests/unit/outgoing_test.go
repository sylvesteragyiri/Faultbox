package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
)

func outgoingItem(mod func(*ingest.OutgoingItem)) ingest.OutgoingItem {
	it := ingest.OutgoingItem{
		Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano), Host: "api.example.com",
		OK: 2, ServerError: 1, TotalMs: 900, MaxMs: 700, Buckets: []int64{0, 0, 0, 2, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
	}
	if mod != nil {
		mod(&it)
	}
	return it
}

func outgoingSample(mod func(*ingest.OutgoingSample)) ingest.OutgoingSample {
	ms, status := int64(700), 503
	it := ingest.OutgoingSample{
		Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano), Method: "POST", Host: "api.example.com",
		Path: "/v1/customers/*", Status: &status, Outcome: "server_error", DurationMs: &ms, CorrelationID: "req-42",
	}
	if mod != nil {
		mod(&it)
	}
	return it
}

func outgoingBatch(items []ingest.OutgoingItem, samples []ingest.OutgoingSample) *ingest.TelemetryBatch {
	return &ingest.TelemetryBatch{BatchID: "0192f3a4-5b6c-7d8e-9f01-aaaaaaaaaaaa", Environment: "Production", Release: "1.2", Outgoing: items, OutgoingSamples: samples}
}

func TestValidateOutgoing(t *testing.T) {
	t.Parallel()
	var items []ingest.OutgoingItem
	hosts := []string{"api.example.com", "api.example.com:8443", "10.0.0.4:9200", "[::1]:8080", "*.myshopify.com", "(other)", "my_service"}
	for _, h := range hosts {
		items = append(items, outgoingItem(func(it *ingest.OutgoingItem) { it.Host = h }))
	}
	out, err := ingest.ValidateTelemetry(outgoingBatch(items, []ingest.OutgoingSample{
		outgoingSample(nil),
		outgoingSample(func(s *ingest.OutgoingSample) { s.Outcome, s.Status, s.Path = "timed_out", nil, "/" }),
		// A client that sends raw paths: IDs are masked here too.
		outgoingSample(func(s *ingest.OutgoingSample) { s.Path = "/v2/users/42/tokens/tok_9s6/list" }),
	}), nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Outgoing) != len(hosts) || len(out.OutgoingSamples) != 3 {
		t.Fatalf("%d totals, %d samples", len(out.Outgoing), len(out.OutgoingSamples))
	}
	c := out.Outgoing[0]
	if c.Environment != "production" || c.Calls() != 3 || c.ServerError != 1 || c.MaxMs != 700 || c.Buckets[3] != 2 || c.Buckets[6] != 1 {
		t.Errorf("total = %+v", c)
	}
	s := out.OutgoingSamples[0]
	if !s.Failed() || s.Release != "1.2" || *s.Status != 503 || s.DurationMs != 700 || s.CorrelationID != "req-42" || s.Path != "/v1/customers/*" {
		t.Errorf("sample = %+v", s)
	}
	if got := out.OutgoingSamples[2].Path; got != "/v2/users/*/tokens/*/list" {
		t.Errorf("raw path stored as %q", got)
	}
}

func TestValidateOutgoingRejectsBadFields(t *testing.T) {
	t.Parallel()
	neg := int64(-1)
	for field, mod := range map[string]func(*ingest.OutgoingItem){
		"timestamp":    func(it *ingest.OutgoingItem) { it.Timestamp = now.Add(-25 * time.Hour).Format(time.RFC3339) },
		"host":         func(it *ingest.OutgoingItem) { it.Host = "user:pass@api.example.com" },
		"server_error": func(it *ingest.OutgoingItem) { it.ServerError = -1 },
		"ok": func(it *ingest.OutgoingItem) {
			it.OK, it.ServerError, it.TotalMs, it.MaxMs, it.Buckets = 0, 0, 0, 0, make([]int64, 14)
		},
		"max_ms":   func(it *ingest.OutgoingItem) { it.MaxMs = -5 },
		"total_ms": func(it *ingest.OutgoingItem) { it.TotalMs = 600 }, // less than the slowest call
	} {
		_, err := ingest.ValidateTelemetry(outgoingBatch([]ingest.OutgoingItem{outgoingItem(mod)}, nil), nil, now)
		if got := fieldErrors(t, err); len(got) != 1 || got["outgoing[0]."+field] == "" {
			t.Errorf("bad %s: errors %v", field, got)
		}
	}
	// 3 calls of at most 700 ms can't take 5 s.
	_, err := ingest.ValidateTelemetry(outgoingBatch([]ingest.OutgoingItem{outgoingItem(func(it *ingest.OutgoingItem) { it.TotalMs = 5000 })}, nil), nil, now)
	if fieldErrors(t, err)["outgoing[0].total_ms"] == "" {
		t.Error("an impossible total should be rejected")
	}

	for name, buckets := range map[string][]int64{
		"missing": nil, "too few": {3}, "too many": make([]int64, 15),
		"sum too low":  {0, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"sum too high": {0, 0, 0, 2, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0},
		"negative":     {4, -1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"overflowing":  {1<<63 - 1, 1<<63 - 1, 5, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	} {
		_, err := ingest.ValidateTelemetry(outgoingBatch([]ingest.OutgoingItem{outgoingItem(func(it *ingest.OutgoingItem) { it.Buckets = buckets })}, nil), nil, now)
		if fieldErrors(t, err)["outgoing[0].buckets"] == "" {
			t.Errorf("%s buckets should be rejected", name)
		}
	}

	ok, odd := 200, 99
	for _, tc := range []struct {
		field string
		mod   func(*ingest.OutgoingSample)
	}{
		{"timestamp", func(s *ingest.OutgoingSample) { s.Timestamp = "yesterday" }},
		{"method", func(s *ingest.OutgoingSample) { s.Method = "get" }},
		{"host", func(s *ingest.OutgoingSample) { s.Host = "" }},
		{"host", func(s *ingest.OutgoingSample) { s.Host = strings.Repeat("a", 256) }},
		{"path", func(s *ingest.OutgoingSample) { s.Path = "/v1/customers?token=s3cret" }},
		{"path", func(s *ingest.OutgoingSample) { s.Path = "/users/jane@example.com" }},
		{"path", func(s *ingest.OutgoingSample) { s.Path = "/users/jane%40example.com" }},
		{"path", func(s *ingest.OutgoingSample) { s.Path = "https://api.example.com/x" }},
		{"path", func(s *ingest.OutgoingSample) { s.Path = "/" + strings.Repeat("a", 200) }},
		{"outcome", func(s *ingest.OutgoingSample) { s.Outcome = "failed" }},
		{"status", func(s *ingest.OutgoingSample) { s.Status = nil }},
		{"status", func(s *ingest.OutgoingSample) { s.Status = &odd }},
		{"status", func(s *ingest.OutgoingSample) { s.Outcome, s.Status = "connection_failed", &ok }},
		{"duration_ms", func(s *ingest.OutgoingSample) { s.DurationMs = nil }},
		{"duration_ms", func(s *ingest.OutgoingSample) { s.DurationMs = &neg }},
	} {
		_, err := ingest.ValidateTelemetry(outgoingBatch(nil, []ingest.OutgoingSample{outgoingSample(tc.mod)}), nil, now)
		if got := fieldErrors(t, err); len(got) != 1 || got["outgoing_samples[0]."+tc.field] == "" {
			t.Errorf("bad %s: errors %v", tc.field, got)
		}
	}

	many := make([]ingest.OutgoingItem, ingest.MaxItemsPerList+1)
	for i := range many {
		many[i] = outgoingItem(nil)
	}
	if _, err := ingest.ValidateTelemetry(outgoingBatch(many, nil), nil, now); fieldErrors(t, err)["outgoing"] == "" {
		t.Error("more than 500 totals in one batch should be rejected")
	}
	if _, err := ingest.ValidateTelemetry(outgoingBatch(nil, nil), nil, now); fieldErrors(t, err)["notifications"] == "" {
		t.Error("an empty batch should be rejected")
	}
}
