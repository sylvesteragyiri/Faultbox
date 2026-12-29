package tsmon

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sylvesteragyiri/faultbox/internal/netguard"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const (
	checkTimeout  = 5 * time.Second  // for all four requests together
	rightsTimeout = 10 * time.Second // for finding out what a key may do
	dialTimeout   = 3 * time.Second
	maxAnswer     = 1 << 20
	maxVersionLen = 40
)

// client talks to one server for the length of a check.
type client struct {
	http  *http.Client
	login Login
}

func newClient(l Login) *client {
	dialer := &net.Dialer{Timeout: dialTimeout, Control: netguard.CheckAddress}
	return &client{login: l, http: &http.Client{
		// Without a Proxy: settings from the environment are ignored.
		Transport: &http.Transport{DialContext: dialer.DialContext, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: dialTimeout, MaxConnsPerHost: 1},
		// Following one would send the key along to the new address.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *client) close() { c.http.CloseIdleConnections() }

func (c *client) do(ctx context.Context, method, path, body, key string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.login.URL+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Faultbox")
	if key != "" {
		req.Header.Set("X-TYPESENSE-API-KEY", key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.http.Do(req)
}

// read decodes the JSON answer of a request into v and returns its status.
func (c *client) read(ctx context.Context, path, key string, v any) (int, error) {
	resp, err := c.do(ctx, http.MethodGet, path, "", key)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	switch {
	case err != nil:
		return 0, err
	case len(b) > maxAnswer:
		return 0, Problem("Typesense's answer was too large.")
	}
	if json.Unmarshal(b, v) != nil && resp.StatusCode == http.StatusOK {
		return 0, errNotTypesense
	}
	return resp.StatusCode, nil
}

// statistics reads an endpoint that needs the key.
func (c *client) statistics(ctx context.Context, path string, v any) error {
	status, err := c.read(ctx, path, c.login.Key, v)
	if err == nil && status != http.StatusOK {
		err = explainStatus(status)
	}
	return err
}

// Inspect reads a server's figures. Its errors are Problems. A server that
// answers but isn't ready is a result, not an error.
func Inspect(ctx context.Context, l Login) (store.TypesenseState, error) {
	c := newClient(l)
	defer c.close()
	s, err := c.inspect(ctx)
	if err != nil {
		return store.TypesenseState{}, explain(err)
	}
	return s, nil
}

// Verify is Inspect for a key that isn't used yet: it returns a *RightsError
// when the key could do more than that.
func Verify(ctx context.Context, l Login) (store.TypesenseState, error) {
	c := newClient(l)
	defer c.close()
	s, err := c.inspect(ctx)
	if err == nil {
		err = c.checkRights(ctx)
	}
	if err != nil {
		return store.TypesenseState{}, explain(err)
	}
	return s, nil
}

func (c *client) inspect(ctx context.Context) (store.TypesenseState, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	var (
		s      store.TypesenseState
		health struct {
			OK    *bool  `json:"ok"`
			Error string `json:"resource_error"`
		}
		debug struct {
			Version string `json:"version"`
			State   *int   `json:"state"`
		}
		metrics, stats map[string]json.RawMessage
	)
	// Health needs no key, so it isn't sent before this looks like Typesense.
	status, err := c.read(ctx, "/health", "", &health)
	if err != nil {
		return s, err
	}
	if health.OK == nil || (status != http.StatusOK && status != http.StatusServiceUnavailable) {
		if status == http.StatusOK {
			return s, errNotTypesense
		}
		return s, explainStatus(status)
	}
	if err := c.statistics(ctx, "/debug", &debug); err != nil {
		return s, err
	}
	if err := c.statistics(ctx, "/metrics.json", &metrics); err != nil {
		return s, err
	}
	if err := c.statistics(ctx, "/stats.json", &stats); err != nil {
		return s, err
	}
	s = figures(metrics, stats)
	s.Version = cleanVersion(debug.Version)
	leaderless := false
	if debug.State != nil {
		switch *debug.State { // the states of its Raft library
		case 1:
			s.Role = store.TypesenseLeader
		case 4:
			s.Role = store.TypesenseFollower
		default:
			leaderless = true
		}
	}
	switch {
	case health.Error == "OUT_OF_MEMORY":
		s.Problem = store.TypesenseOutOfMemory
	case health.Error == "OUT_OF_DISK":
		s.Problem = store.TypesenseOutOfDisk
	case !*health.OK || health.Error != "":
		s.Problem = store.TypesenseNotReady
	case leaderless:
		s.Problem = store.TypesenseNoLeader
	}
	return s, nil
}

// figures picks the numbers out of /metrics.json and /stats.json. The second
// also has figures per endpoint, whose names can contain collections: those
// are never looked at.
func figures(metrics, stats map[string]json.RawMessage) store.TypesenseState {
	whole := func(name string) int64 { return scaled(metrics[name], 1) }
	s := store.TypesenseState{
		MemoryUsed: whole("system_memory_used_bytes"), MemoryTotal: whole("system_memory_total_bytes"), ProcessMemory: whole("typesense_memory_active_bytes"),
		SwapUsed: whole("system_memory_used_swap_bytes"), DiskUsed: whole("system_disk_used_bytes"), DiskTotal: whole("system_disk_total_bytes"),
		CPUPercent: whole("system_cpu_active_percentage"), SearchRate: scaled(stats["search_requests_per_second"], 10), SearchUs: -1, WriteRate: -1, WriteUs: -1,
		QueuedWrites: scaled(stats["pending_write_batches"], 1),
	}
	if s.SearchRate > 0 {
		s.SearchUs = scaled(stats["search_latency_ms"], 1000)
	}
	// Single documents, imports and deletions, whose times are averaged by
	// how many there were.
	var requests, time float64
	for _, kind := range []string{"write", "import", "delete"} {
		n := number(stats[kind+"_requests_per_second"])
		if n < 0 {
			continue
		}
		requests += n
		time += n * max(0, number(stats[kind+"_latency_ms"]))
		s.WriteRate = int64(math.Round(requests * 10))
	}
	if requests > 0 {
		s.WriteUs = int64(math.Round(time / requests * 1000))
	}
	return s
}

// number reads a figure, which can be a JSON number or a string with one. A
// missing or unreadable one is -1, which is not the same as 0.
func number(raw json.RawMessage) float64 {
	n, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(raw), `"`)), 64)
	if err != nil || math.IsNaN(n) || n < 0 || n > 1e15 {
		return -1
	}
	return n
}

func scaled(raw json.RawMessage, by float64) int64 {
	n := number(raw)
	if n < 0 {
		return -1
	}
	return int64(math.Round(n * by))
}

func cleanVersion(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, v)
	if r := []rune(v); len(r) > maxVersionLen {
		v = string(r[:maxVersionLen])
	}
	return strings.TrimSpace(v)
}
