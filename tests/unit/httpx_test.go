package unit

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/httpx"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestClientIP(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.RemoteAddr = "10.0.0.5:51234"
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")

	if got := httpx.ClientIP(r, false, "CF-Connecting-IP"); got != "10.0.0.5" {
		t.Errorf("untrusted proxy: got %q, want the socket address", got)
	}
	if got := httpx.ClientIP(r, true, ""); got != "10.0.0.1" {
		t.Errorf("trusted proxy: got %q, want the address the proxy added", got)
	}
	// A client's own header arrives as a separate line before the proxy's.
	r.Header["X-Forwarded-For"] = []string{"1.1.1.1", "203.0.113.9"}
	if got := httpx.ClientIP(r, true, ""); got != "203.0.113.9" {
		t.Errorf("repeated header: got %q, want the last line's address", got)
	}
	if got := httpx.ClientIP(r, true, "CF-Connecting-IP"); got != "10.0.0.5" {
		t.Errorf("named header missing: got %q, want the socket address", got)
	}
	r.Header.Set("CF-Connecting-IP", "2001:db8::1")
	if got := httpx.ClientIP(r, true, "CF-Connecting-IP"); got != "2001:db8::1" {
		t.Errorf("named header: got %q", got)
	}
	r.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := httpx.ClientIP(r, true, ""); got != "10.0.0.5" {
		t.Errorf("garbage header: got %q, want the socket address", got)
	}
}

func TestIsHTTPS(t *testing.T) {
	t.Parallel()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	if httpx.IsHTTPS(r, false) {
		t.Error("trusted X-Forwarded-Proto without TrustProxy")
	}
	if !httpx.IsHTTPS(r, true) {
		t.Error("ignored X-Forwarded-Proto with TrustProxy")
	}
	r.TLS = &tls.ConnectionState{}
	r.Header.Del("X-Forwarded-Proto")
	if !httpx.IsHTTPS(r, false) {
		t.Error("direct TLS not detected")
	}
}

func TestJSONMuxErrors(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /thing", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	h := httpx.JSONMuxErrors(mux)

	for _, tt := range []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/missing", http.StatusNotFound, "not_found"},
		{http.MethodPost, "/thing", http.StatusMethodNotAllowed, "method_not_allowed"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil))
		if rec.Code != tt.status {
			t.Fatalf("%s %s: status %d, want %d", tt.method, tt.path, rec.Code, tt.status)
		}
		body := testutil.DecodeJSON[httpx.ErrorBody](t, rec.Body)
		if body.Error.Code != tt.code {
			t.Fatalf("%s %s: code %q, want %q", tt.method, tt.path, body.Error.Code, tt.code)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/thing", nil))
	if rec.Body.String() != "ok" {
		t.Fatalf("normal response altered: %q", rec.Body.String())
	}
}

// The bug: requests piled up behind a stall until the server ran out of
// memory. Past the limit they are turned away at once.
func TestLimitInFlightTurnsAwayRequestsPastTheLimit(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}
		<-release
		w.WriteHeader(http.StatusNoContent)
	})
	busy := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	h := httpx.LimitInFlight(1, busy)(slow)
	serve := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		return rec
	}

	first := make(chan *httptest.ResponseRecorder)
	go func() { first <- serve() }()
	<-entered
	if rec := serve(); rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("past the limit: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	close(release)
	if rec := <-first; rec.Code != http.StatusNoContent {
		t.Errorf("the request within the limit = %d", rec.Code)
	}
	// The slot is free again.
	go func() { <-entered }()
	if rec := serve(); rec.Code != http.StatusNoContent {
		t.Errorf("after the first finished = %d", rec.Code)
	}
}
