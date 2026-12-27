package unit

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func breakdown(mod func(*store.TimeBreakdown)) *store.TimeBreakdown {
	n := func(v int64) *int64 { return &v }
	b := &store.TimeBreakdown{
		Action: `App\Http\Controllers\InvoiceController@show`, Queries: n(14), QueryUs: n(200_000), Calls: n(1), CallUs: n(300_000),
		Parts: []store.BreakdownPart{
			{Kind: "query", Connection: "mysql", SQL: "select * from invoices where id = ?", Times: 14, Us: 200_000, StartUs: n(0), Origin: "app/Http/Controllers/InvoiceController.php:42"},
			{Kind: "call", Method: "GET", Host: "api.xero.com", Path: "/v1/invoices/*", Times: 1, Us: 300_000, StartUs: n(150_000), Failed: 1, Origin: "app/Services/XeroService.php:88"},
		},
	}
	if mod != nil {
		mod(b)
	}
	return b
}

func TestValidateBreakdowns(t *testing.T) {
	t.Parallel()
	b := requestBatch()
	b.RequestSamples = []ingest.RequestSample{
		requestSample(nil), // an older SDK
		requestSample(func(s *ingest.RequestSample) { s.Breakdown = breakdown(nil) }),
		requestSample(func(s *ingest.RequestSample) { s.Breakdown = &store.TimeBreakdown{Action: "Closure"} }),
		// What a misconfigured client could send is masked, as elsewhere.
		requestSample(func(s *ingest.RequestSample) {
			s.Breakdown = breakdown(func(d *store.TimeBreakdown) {
				d.Parts[0].SQL = "select * from users where email = 'jane@example.com' and pin = 4242"
				d.Parts[1].Path = "/v1/invoices/inv_991"
				d.Parts[1].SQL, d.Parts[0].Host = "select 'secret'", "secret.example.com" // of the other kind: dropped
			})
		}),
	}
	out, err := ingest.ValidateTelemetry(b, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if s := out.RequestSamples; s[0].Breakdown != nil || *s[1].Breakdown.Queries != 14 || s[1].Breakdown.Parts[1].Origin != "app/Services/XeroService.php:88" || *s[1].Breakdown.Parts[1].StartUs != 150_000 || s[2].Breakdown.Queries != nil {
		t.Errorf("samples = %+v", s)
	}
	stored, _ := json.Marshal(out.RequestSamples[3].Breakdown)
	for _, secret := range []string{"jane", "4242", "991", "secret"} {
		if strings.Contains(string(stored), secret) {
			t.Errorf("%q kept: %s", secret, stored)
		}
	}
}

func TestInvalidBreakdownsAreRefused(t *testing.T) {
	t.Parallel()
	for field, mod := range map[string]func(*store.TimeBreakdown){
		"action":              func(d *store.TimeBreakdown) { d.Action = "InvoiceController@show?token=hunter2" },
		"query_us":            func(d *store.TimeBreakdown) { d.QueryUs = nil },
		"calls":               func(d *store.TimeBreakdown) { *d.Calls = -1 },
		"call_us":             func(d *store.TimeBreakdown) { *d.CallUs = 1 << 60 },
		"parts":               func(d *store.TimeBreakdown) { d.Parts = make([]store.BreakdownPart, 21) },
		"parts[0].kind":       func(d *store.TimeBreakdown) { d.Parts[0].Kind = "function" },
		"parts[0].times":      func(d *store.TimeBreakdown) { d.Parts[0].Times = 0 },
		"parts[0].us":         func(d *store.TimeBreakdown) { d.Parts[0].Us = -1 },
		"parts[0].start_us":   func(d *store.TimeBreakdown) { *d.Parts[0].StartUs = -1 },
		"parts[1].start_us":   func(d *store.TimeBreakdown) { *d.Parts[1].StartUs = 1 << 60 },
		"parts[0].sql":        func(d *store.TimeBreakdown) { d.Parts[0].SQL = "" },
		"parts[0].origin":     func(d *store.TimeBreakdown) { d.Parts[0].Origin = "/etc/hunter2" },
		"parts[1].host":       func(d *store.TimeBreakdown) { d.Parts[1].Host = "user:hunter2@example.com" },
		"parts[1].path":       func(d *store.TimeBreakdown) { d.Parts[1].Path = "/v1?key=hunter2" },
		"parts[1].method":     func(d *store.TimeBreakdown) { d.Parts[1].Method = "get" },
		"parts[1].failed":     func(d *store.TimeBreakdown) { d.Parts[1].Failed = 2 },
		"parts[0].connection": func(d *store.TimeBreakdown) { d.Parts[0].Connection = "a b" },
	} {
		b := requestBatch()
		b.RequestSamples = []ingest.RequestSample{requestSample(func(s *ingest.RequestSample) { s.Breakdown = breakdown(mod) })}
		_, err := ingest.ValidateTelemetry(b, nil, now)
		if err == nil || !strings.Contains(err.Error(), "request_samples[0].breakdown."+field) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", field, err)
		}
	}
}
