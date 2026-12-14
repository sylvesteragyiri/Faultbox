package feature

import (
	"net/http"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func outgoingPayload(host string) map[string]any {
	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	return map[string]any{
		"batch_id": testutil.NewEventID(), "environment": "production",
		"outgoing": []any{map[string]any{
			"timestamp": at, "host": host, "ok": 3, "client_error": 0, "rate_limited": 0, "server_error": 1, "timed_out": 0,
			"connection_failed": 0, "total_ms": 2100, "max_ms": 1800, "buckets": []int{0, 0, 0, 3, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0},
		}},
		"outgoing_samples": []any{map[string]any{
			"timestamp": at, "method": "POST", "host": host, "path": "/v1/charges/*", "status": 503,
			"outcome": "server_error", "duration_ms": 1800, "correlation_id": "req-42",
		}},
	}
}

func TestOutgoingCallsAreAcceptedAndValidated(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	_, key := testutil.NewProjectKey(t, a.Store(), "Shop")

	body := testutil.MustJSON(t, outgoingPayload("api.example.com"))
	if resp := a.Post(telemetryPath, key, body); resp.StatusCode != http.StatusAccepted || !contains(resp.Body, `"status":"accepted","count":2`) {
		t.Fatalf("accept: %d %s", resp.StatusCode, resp.Body)
	}
	if resp := a.Post(telemetryPath, key, body); !contains(resp.Body, `"status":"duplicate"`) {
		t.Fatalf("retry: %s", resp.Body)
	}
	resp := a.Post(telemetryPath, key, testutil.MustJSON(t, outgoingPayload("user:hunter2@api.example.com")))
	if resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, "outgoing[0].host") || contains(resp.Body, "hunter2") {
		t.Fatalf("credentials in a host: %d %s", resp.StatusCode, resp.Body)
	}
}

func TestTelemetryHasItsOwnRateLimit(t *testing.T) {
	t.Parallel()
	cfg := testutil.Config(t)
	cfg.RateLimit, cfg.RateBurst = 1, 2
	a := testutil.NewAppWithConfig(t, cfg)
	_, key := testutil.NewProjectKey(t, a.Store(), "Noisy")

	limited := false
	for range 10 {
		resp := a.Post(telemetryPath, key, testutil.MustJSON(t, outgoingPayload("api.example.com")))
		if resp.StatusCode == http.StatusTooManyRequests {
			limited = resp.Header.Get("Retry-After") != ""
			break
		}
	}
	if !limited {
		t.Fatal("telemetry should be rate limited, with a Retry-After")
	}
	// A project that used up its telemetry allowance can still report errors.
	a.PostEvent(eventsPath, key, testutil.Stamp(testutil.Fixture(t, "model_not_found")))
}
