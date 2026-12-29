package testutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TypesenseKey is the monitoring key of a FakeTypesense, and TypesenseAdminKey
// its admin key.
const (
	TypesenseKey      = "hunter2-monitoring"
	TypesenseAdminKey = "hunter2-admin"
)

// TypesenseAnswers is what a FakeTypesense answers.
type TypesenseAnswers struct {
	Keys map[string][]string // what each key may do, as in Typesense; "*" is everything

	Ready         bool
	ResourceError string
	Version       string
	State         int
	Metrics       map[string]any
	Stats         map[string]any

	Override http.HandlerFunc // answers instead of all the above
}

// FakeTypesense answers like Typesense does, as far as the checks of
// internal/tsmon go. Its key check follows Typesense's source (http_server.cpp
// and auth_manager.cpp, the same from 0.25 to 30.2): not ready comes first,
// then the key, and only then what the request is about. That the real one
// does so is tested in that package's TestLive tests.
type FakeTypesense struct {
	URL string

	mu       sync.Mutex
	answers  TypesenseAnswers
	requests []string
	changed  []string // requests that would have changed something
}

// NewFakeTypesense starts a healthy leader with half its memory in use.
func NewFakeTypesense(t *testing.T) *FakeTypesense {
	t.Helper()
	f := &FakeTypesense{answers: HealthyTypesense()}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// HealthyTypesense returns the answers a FakeTypesense starts with.
func HealthyTypesense() TypesenseAnswers {
	return TypesenseAnswers{
		Keys:  map[string][]string{TypesenseKey: {"metrics.json:list", "stats.json:list", "debug:list"}, TypesenseAdminKey: {"*"}},
		Ready: true, Version: "30.2", State: 1,
		// Text, as Typesense sends them.
		Metrics: map[string]any{
			"system_memory_total_bytes": "17179869184", "system_memory_used_bytes": "8589934592", "typesense_memory_active_bytes": "6442450944",
			"system_memory_total_swap_bytes": "0", "system_memory_used_swap_bytes": "0", "system_disk_total_bytes": "107374182400", "system_disk_used_bytes": "42949672960",
			"system_cpu_active_percentage": "12.40", "system_cpu1_active_percentage": "9.00", "typesense_memory_fragmentation_ratio": "0.05",
		},
		Stats: map[string]any{
			"search_requests_per_second": 24.6, "search_latency_ms": 3.25, "write_requests_per_second": 1.5, "write_latency_ms": 2.0,
			"import_requests_per_second": 0.5, "import_latency_ms": 10.0, "delete_requests_per_second": 0, "delete_latency_ms": 0, "pending_write_batches": 0,
			"latency_ms": map[string]any{"GET /collections/secret-collection": 1.0}, "requests_per_second": map[string]any{"GET /collections/secret-collection": 0.1},
		},
	}
}

// Answer changes what the server answers from now on.
func (f *FakeTypesense) Answer(change func(*TypesenseAnswers)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.answers)
}

// Requests lists the method and path of the requests since the last call.
func (f *FakeTypesense) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

// Changed lists the requests that would have changed something.
func (f *FakeTypesense) Changed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.changed)
}

func (f *FakeTypesense) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	a := f.answers
	if a.Override != nil {
		a.Override(w, r)
		return
	}
	answer := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.URL.Path == "/health" {
		out, status := map[string]any{"ok": a.Ready}, http.StatusOK
		if a.ResourceError != "" {
			out["resource_error"] = a.ResourceError
		}
		if !a.Ready {
			status = http.StatusServiceUnavailable
		}
		answer(status, out)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	statistics := slices.Contains([]string{"debug", "stats.json", "metrics.json"}, parts[0])
	if !statistics && !a.Ready {
		answer(http.StatusServiceUnavailable, map[string]any{"message": "Not Ready or Lagging"})
		return
	}
	action := typesenseAction(r.Method, parts)
	resource, _, _ := strings.Cut(action, ":")
	if may := a.Keys[r.Header.Get("X-TYPESENSE-API-KEY")]; !slices.Contains(may, "*") && !slices.Contains(may, action) && !slices.Contains(may, resource+":*") {
		answer(http.StatusUnauthorized, map[string]any{"message": "Forbidden - a valid `x-typesense-api-key` header must be sent."})
		return
	}
	switch parts[0] {
	case "debug":
		answer(http.StatusOK, map[string]any{"version": a.Version, "state": a.State})
	case "metrics.json":
		answer(http.StatusOK, a.Metrics)
	case "stats.json":
		answer(http.StatusOK, a.Stats)
	case "multi_search":
		answer(http.StatusOK, map[string]any{"results": []any{}})
	case "keys", "collections":
		switch {
		case len(parts) > 1:
			answer(http.StatusNotFound, map[string]any{"message": "Collection not found"})
		case r.Method == http.MethodGet:
			answer(http.StatusOK, []any{})
		case !json.Valid(body):
			answer(http.StatusBadRequest, map[string]any{"message": "Bad JSON."})
		default:
			f.changed = append(f.changed, r.Method+" "+r.URL.Path)
			answer(http.StatusCreated, map[string]any{})
		}
	default:
		answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// typesenseAction names the right a request needs, like Typesense's
// route_path::_get_action.
func typesenseAction(method string, parts []string) string {
	resource, named := parts[0], len(parts) == 2
	if len(parts) > 2 {
		resource, named = parts[2], len(parts) > 3
		if named && (parts[3] == "import" || parts[3] == "export") {
			return resource + ":" + parts[3]
		}
	}
	switch {
	case resource == "multi_search":
		return "documents:search"
	case method == http.MethodGet && named:
		return resource + ":get"
	}
	return resource + ":" + map[string]string{http.MethodGet: "list", http.MethodPost: "create", http.MethodPut: "upsert", http.MethodPatch: "update", http.MethodDelete: "delete"}[method]
}
