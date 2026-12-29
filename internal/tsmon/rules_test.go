package tsmon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

func TestLoginRules(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"http://typesense:8108": "http://typesense:8108", " https://search.example.com/ ": "https://search.example.com", "http://[::1]:8108": "http://[::1]:8108",
	} {
		if l, err := NewLogin(in, " key "); err != nil || l.URL != want || l.Key != "key" {
			t.Errorf("%q: %+v, %v", in, l, err)
		}
	}
	for name, in := range map[string][2]string{ //nolint:gosec // G101: made-up keys that must not show up in errors
		"empty": {"", "hunter2"}, "scheme": {"redis://ts", "hunter2"}, "no scheme": {"typesense:8108", "hunter2"}, "no host": {"http://:8108", "hunter2"},
		"path": {"http://ts/keys", "hunter2"}, "key in the address": {"http://ts/?x-typesense-api-key=hunter2", "hunter2"}, "user": {"http://u:hunter2@ts", "hunter2"},
		"fragment": {"http://ts#hunter2", "hunter2"}, "port": {"http://ts:0", "hunter2"}, "big port": {"http://ts:70000", "hunter2"}, "too long": {"http://" + strings.Repeat("x", maxURLLen), "hunter2"},
		"no key": {"http://ts", " "}, "whole command": {"http://ts", `hunter2" -d`}, "line break": {"http://ts", "hunter2\r\nX: y"}, "long key": {"http://ts", strings.Repeat("hunter2", 100)},
	} {
		if _, err := NewLogin(in[0], in[1]); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSealedLogin(t *testing.T) {
	t.Parallel()
	key, want := make([]byte, 32), Login{URL: "http://ts:8108", Key: "hunter2"}
	sealed, err := want.Seal(key)
	if err != nil || strings.Contains(string(sealed), "hunter2") || strings.Contains(string(sealed), "ts:8108") {
		t.Fatalf("sealed = %q, %v", sealed, err)
	}
	if got, err := OpenLogin(key, sealed); err != nil || got != want {
		t.Fatalf("opened = %+v, %v", got, err)
	}
	for name, sealed := range map[string][]byte{"garbage": []byte("x"), "empty": nil} {
		if _, err := OpenLogin(key, sealed); err != errUndecrypted { //nolint:errorlint // the exact sentence
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNumbersCanBeTextOrMissing(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]float64{`"1234"`: 1234, `12.5`: 12.5, `"12.40"`: 12.4, `0`: 0, `"0"`: 0, ``: -1, `null`: -1, `""`: -1, `"n/a"`: -1, `"NaN"`: -1, `-5`: -1, `"Inf"`: -1, `1e300`: -1, `{}`: -1, `[1]`: -1, `true`: -1} {
		if got := number(json.RawMessage(in)); got != want {
			t.Errorf("%s = %v, want %v", in, got, want)
		}
	}
}

func TestFigures(t *testing.T) {
	t.Parallel()
	parse := func(s string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	got := figures(parse(`{"system_memory_used_bytes":"50","system_memory_total_bytes":"200","system_disk_used_bytes":"9","system_cpu_active_percentage":"12.60"}`),
		parse(`{"search_requests_per_second":0.4,"search_latency_ms":0.35,"write_requests_per_second":3,"write_latency_ms":1,"import_requests_per_second":1,"import_latency_ms":9,"pending_write_batches":7}`))
	want := store.TypesenseState{MemoryUsed: 50, MemoryTotal: 200, ProcessMemory: -1, SwapUsed: -1, DiskUsed: 9, DiskTotal: -1, CPUPercent: 13,
		SearchRate: 4, SearchUs: 350, WriteRate: 40, WriteUs: 3000, QueuedWrites: 7}
	if got != want {
		t.Errorf("figures = %+v\nwant      %+v", got, want)
	}
	if got.MemoryPercent(0) != 25 || got.DiskPercent() != -1 || got.MemoryPercent(100) != -1 {
		t.Errorf("percentages: %d, %d, %d", got.MemoryPercent(0), got.DiskPercent(), got.MemoryPercent(100))
	}
	// Nothing happened: that has no average time. Nothing reported: unknown.
	idle := figures(nil, parse(`{"search_requests_per_second":0,"search_latency_ms":0,"write_requests_per_second":0,"write_latency_ms":0}`))
	if idle.SearchRate != 0 || idle.SearchUs != -1 || idle.WriteRate != 0 || idle.WriteUs != -1 || idle.MemoryUsed != -1 {
		t.Errorf("idle = %+v", idle)
	}
	if none := figures(nil, nil); none.SearchRate != -1 || none.WriteRate != -1 || none.QueuedWrites != -1 {
		t.Errorf("nothing reported = %+v", none)
	}
}

func TestVersionIsBoundedAndClean(t *testing.T) {
	t.Parallel()
	if got := cleanVersion(" 30.2\x00\n\xff" + strings.Repeat("é", 100)); strings.ContainsAny(got, "\x00\n\uFFFD") || len([]rune(got)) > maxVersionLen || !strings.HasPrefix(got, "30.2") {
		t.Errorf("version = %q", got)
	}
}

// levels lists the findings as rule=level, in order.
func levels(findings []finding) string {
	var out []string
	for _, f := range findings {
		s := f.Rule + "=" + string(rune('0'+f.Level%10))
		if f.Level >= 10 {
			s = f.Rule + "=" + map[int64]string{80: "80", 90: "90", 95: "95"}[f.Level]
		}
		if f.Off {
			s = f.Rule + " off"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestFindings(t *testing.T) {
	t.Parallel()
	healthy := store.TypesenseState{MemoryUsed: 50, MemoryTotal: 100, ProcessMemory: 40, DiskUsed: 10, DiskTotal: 100, SearchRate: 10, SearchUs: 2000}
	with := func(change func(*store.TypesenseState)) store.TypesenseState {
		s := healthy
		change(&s)
		return s
	}
	target := store.TypesenseTarget{SlowSearchMs: 1}
	for name, tc := range map[string]struct {
		target  store.TypesenseTarget
		state   store.TypesenseState
		streaks store.TypesenseStreaks
		want    string
	}{
		"healthy":              {target, healthy, store.TypesenseStreaks{}, "unreachable=0 unhealthy=0 memory=0 disk=0 slow=0"},
		"no limit for slow":    {store.TypesenseTarget{}, healthy, store.TypesenseStreaks{}, "unreachable=0 unhealthy=0 memory=0 disk=0 slow off"},
		"out of disk":          {target, with(func(s *store.TypesenseState) { s.Problem, s.DiskUsed = store.TypesenseOutOfDisk, 96 }), store.TypesenseStreaks{Unhealthy: 1}, "unreachable=0 unhealthy=2 memory=0 disk=95 slow=0"},
		"restarting":           {target, with(func(s *store.TypesenseState) { s.Problem = store.TypesenseNotReady }), store.TypesenseStreaks{Unhealthy: 4}, "unreachable=0 memory=0 disk=0 slow=0"},
		"not ready for long":   {target, with(func(s *store.TypesenseState) { s.Problem = store.TypesenseNoLeader }), store.TypesenseStreaks{Unhealthy: 5}, "unreachable=0 unhealthy=1 memory=0 disk=0 slow=0"},
		"memory":               {target, with(func(s *store.TypesenseState) { s.MemoryUsed = 94 }), store.TypesenseStreaks{}, "unreachable=0 unhealthy=0 memory=90 disk=0 slow=0"},
		"memory of the limit":  {store.TypesenseTarget{MemoryLimit: 50, SlowSearchMs: 1}, healthy, store.TypesenseStreaks{}, "unreachable=0 unhealthy=0 memory=80 disk=0 slow=0"},
		"unknown memory, disk": {target, with(func(s *store.TypesenseState) { s.MemoryTotal, s.DiskUsed = -1, -1 }), store.TypesenseStreaks{}, "unreachable=0 unhealthy=0 slow=0"},
		"slow at first":        {target, healthy, store.TypesenseStreaks{Slow: 4}, "unreachable=0 unhealthy=0 memory=0 disk=0"},
		"slow":                 {target, healthy, store.TypesenseStreaks{Slow: 5}, "unreachable=0 unhealthy=0 memory=0 disk=0 slow=1"},
		"slow, no searches":    {target, with(func(s *store.TypesenseState) { s.SearchUs = -1 }), store.TypesenseStreaks{Slow: 5}, "unreachable=0 unhealthy=0 memory=0 disk=0"},
	} {
		if got := levels(answered(tc.target, tc.state, tc.streaks)); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	if unreachable(2, "x") != nil || levels(unreachable(3, "x")) != "unreachable=1" {
		t.Error("unreachable after the wrong number of failures")
	}
}
