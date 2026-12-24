package unit

import (
	"strings"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const userQuery = "select * from `users` where `id` = ? limit ?"

func queryCounts() ingest.QueryCounts {
	return ingest.QueryCounts{Count: 4, TotalUs: 130_000, MaxUs: 120_000, Buckets: []int64{1, 0, 0, 2, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0}}
}

func queryItem(mod func(*ingest.QueryItem)) ingest.QueryItem {
	it := ingest.QueryItem{Timestamp: now.Add(-time.Minute).Format(time.RFC3339Nano), Connection: "mysql", SQL: userQuery, QueryCounts: queryCounts(), Repeated: 1, MaxRepeats: 40}
	if mod != nil {
		mod(&it)
	}
	return it
}

func querySource(kind, name string, mod func(*ingest.QuerySourceItem)) ingest.QuerySourceItem {
	it := ingest.QuerySourceItem{Timestamp: now.Format(time.RFC3339), Kind: kind, Name: name, Runs: 2, Queries: 13, TotalUs: 90_000, MaxQueries: 12}
	if mod != nil {
		mod(&it)
	}
	return it
}

func querySample(mod func(*ingest.QuerySample)) ingest.QuerySample {
	us := int64(120_000)
	s := ingest.QuerySample{
		Timestamp: now.Format(time.RFC3339), Kind: "slow", Connection: "mysql", SQL: userQuery, DurationUs: &us, Times: 1,
		Origin: "app/Models/User.php:42", SourceKind: "request", Source: "GET /users/{id}", CorrelationID: "req-42",
	}
	if mod != nil {
		mod(&s)
	}
	return s
}

func TestValidateQueries(t *testing.T) {
	t.Parallel()
	b := requestBatch()
	b.Queries = []ingest.QueryItem{queryItem(nil), queryItem(func(it *ingest.QueryItem) {
		it.SQL, it.Connection, it.Repeated, it.MaxRepeats = "(other)", "(other)", 0, 0
	})}
	b.QueryMinutes = []ingest.QueryMinute{{Timestamp: now.Format(time.RFC3339), Connection: "pgsql::read", QueryCounts: queryCounts()}}
	b.QuerySources = []ingest.QuerySourceItem{
		querySource("request", "GET /users/{id}", nil), querySource("request", "(not found)", nil), querySource("job", `App\Jobs\SyncOrders`, nil),
		querySource("command", "app:sync-orders", nil), querySource("job", "(other)", nil), querySource("", "(other)", nil),
	}
	b.QuerySamples = []ingest.QuerySample{
		querySample(nil),
		querySample(func(s *ingest.QuerySample) {
			s.Kind, s.Times, s.Origin, s.SourceKind, s.Source = "repeated", 40, "resources/views/users/index.blade.php", "", ""
		}),
	}
	out, err := ingest.ValidateTelemetry(b, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Queries) != 2 || len(out.QueryMinutes) != 1 || len(out.QuerySources) != 6 || len(out.QuerySamples) != 2 {
		t.Fatalf("stored %d, %d, %d, %d", len(out.Queries), len(out.QueryMinutes), len(out.QuerySources), len(out.QuerySamples))
	}
	q := out.Queries[0]
	if q.Environment != "production" || q.SQL != userQuery || q.AvgUs() != 32_500 || q.P95Us() != 120_000 || q.Over100ms() != 1 || q.Over100msPercent() != 25 || q.MaxRepeats != 40 {
		t.Errorf("query = %+v", q)
	}
	if s := out.QuerySources[0]; s.PerRun() != 6.5 || s.UsPerRun() != 45_000 || s.Name != "GET /users/{id}" {
		t.Errorf("source = %+v", s)
	}
	for _, i := range []int{4, 5} {
		if out.QuerySources[i].QuerySource != (store.QuerySource{Name: store.QueryOther}) {
			t.Errorf("(other) has no kind: %+v", out.QuerySources[i])
		}
	}
	if s := out.QuerySamples[0]; s.Release != "1.2" || s.DurationUs != 120_000 || s.Origin != "app/Models/User.php:42" || s.Source.Kind != "request" || s.CorrelationID != "req-42" {
		t.Errorf("sample = %+v", s)
	}
}

func TestValidateQueriesRejectsBadFields(t *testing.T) {
	t.Parallel()
	query := func(mod func(*ingest.QueryItem)) func(*ingest.TelemetryBatch) {
		return func(b *ingest.TelemetryBatch) { b.Queries = []ingest.QueryItem{queryItem(mod)} }
	}
	source := func(kind, name string, mod func(*ingest.QuerySourceItem)) func(*ingest.TelemetryBatch) {
		return func(b *ingest.TelemetryBatch) {
			b.QuerySources = []ingest.QuerySourceItem{querySource(kind, name, mod)}
		}
	}
	sample := func(mod func(*ingest.QuerySample)) func(*ingest.TelemetryBatch) {
		return func(b *ingest.TelemetryBatch) { b.QuerySamples = []ingest.QuerySample{querySample(mod)} }
	}
	for name, tc := range map[string]struct {
		field string
		mod   func(*ingest.TelemetryBatch)
	}{
		"no statement":          {"queries[0].sql", query(func(it *ingest.QueryItem) { it.SQL = " /* hunter2 */ " })},
		"long statement":        {"queries[0].sql", query(func(it *ingest.QueryItem) { it.SQL = strings.Repeat("hunter2 ", 600) })},
		"bad encoding":          {"queries[0].sql", query(func(it *ingest.QueryItem) { it.SQL = "select \xff" })},
		"connection":            {"queries[0].connection", query(func(it *ingest.QueryItem) { it.Connection = "mysql://root:hunter2@db" })},
		"no queries":            {"queries[0].count", query(func(it *ingest.QueryItem) { it.Count = 0 })},
		"negative time":         {"queries[0].max_us", query(func(it *ingest.QueryItem) { it.MaxUs = -1 })},
		"total below max":       {"queries[0].total_us", query(func(it *ingest.QueryItem) { it.TotalUs = 5 })},
		"total above max":       {"queries[0].total_us", query(func(it *ingest.QueryItem) { it.TotalUs = 900_000 })},
		"bucket count":          {"queries[0].buckets", query(func(it *ingest.QueryItem) { it.Buckets = []int64{4} })},
		"bucket sum":            {"queries[0].buckets", query(func(it *ingest.QueryItem) { it.Count = 5 })},
		"negative repeats":      {"queries[0].repeated", query(func(it *ingest.QueryItem) { it.Repeated = -1 })},
		"repeats without count": {"queries[0].max_repeats", query(func(it *ingest.QueryItem) { it.Repeated = 0 })},
		"minute's time": {"query_minutes[0].timestamp", func(b *ingest.TelemetryBatch) {
			b.QueryMinutes = []ingest.QueryMinute{{Timestamp: "hunter2", Connection: "mysql", QueryCounts: queryCounts()}}
		}},
		"source kind":        {"query_sources[0].kind", source("hunter2", "x", nil)},
		"query string":       {"query_sources[0].name", source("request", "GET /users?token=hunter2", nil)},
		"job":                {"query_sources[0].name", source("job", "hunter2 hunter2", nil)},
		"command arguments":  {"query_sources[0].name", source("command", "user:create --password=hunter2", nil)},
		"no runs":            {"query_sources[0].runs", source("command", "migrate", func(it *ingest.QuerySourceItem) { it.Runs = 0 })},
		"fewer than runs":    {"query_sources[0].queries", source("command", "migrate", func(it *ingest.QuerySourceItem) { it.Queries, it.MaxQueries = 1, 1 })},
		"more than possible": {"query_sources[0].queries", source("command", "migrate", func(it *ingest.QuerySourceItem) { it.Queries = 25 })},
		"sample kind":        {"query_samples[0].kind", sample(func(s *ingest.QuerySample) { s.Kind = "hunter2" })},
		"slow twice":         {"query_samples[0].times", sample(func(s *ingest.QuerySample) { s.Times = 2 })},
		"no duration":        {"query_samples[0].duration_us", sample(func(s *ingest.QuerySample) { s.DurationUs = nil })},
		"absolute origin":    {"query_samples[0].origin", sample(func(s *ingest.QuerySample) { s.Origin = "/home/hunter2/app/User.php:4" })},
		"windows origin":     {"query_samples[0].origin", sample(func(s *ingest.QuerySample) { s.Origin = `C:\hunter2\User.php:4` })},
		"origin's query":     {"query_samples[0].origin", sample(func(s *ingest.QuerySample) { s.Origin = "a.php?token=hunter2" })},
		"source only":        {"query_samples[0].source_kind", sample(func(s *ingest.QuerySample) { s.SourceKind = "" })},
	} {
		b := requestBatch()
		tc.mod(b)
		_, err := ingest.ValidateTelemetry(b, nil, now)
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: %v, want a problem with %s", name, err, tc.field)
		} else if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: the message repeats the value: %v", name, err)
		}
	}
}

// The SDK takes values out. This is for a client that didn't.
func TestStatementsAreMasked(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		userQuery: userQuery,
		`select "u"."id" from "public"."users" as "u" where "id" = $1 and x = :name`: `select "u"."id" from "public"."users" as "u" where "id" = $1 and x = :name`,
		"select *\n  from\tt1 where a2 = 5":                                          "select * from t1 where a2 = ?",
		"where email = 'jo@example.com' and n in (1, 2.5, 0x1F)":                     "where email = ? and n in (?, ?, ?)",
		"where a = 'it''s hunter2' and b = 1":                                        "where a = ? and b = ?",
		`where a = 'it\'s hunter2' and b = 'x'`:                                      "where a = ?",
		`where a = "jo@example.com" and b = "it's hunter2"`:                          "where a = ? and b = ?",
		"where a = 'hunter2":                                                         "where a = ?",
		"select 1 -- hunter2\n+ 2":                                                   "select ? + ?",
		"/* user:hunter2 */ select a/*hunter2*/from b /* hunter2":                    "select a from b",
		"where a = -5 and b=-1.5e-3 and `c 1` = 2":                                   "where a = -? and b=-?-? and `c 1` = ?",
		"select größe2 from käse where é = 'é'":                                      "select größe2 from käse where é = ?",
		"insert into t values (?, ?), ('hunter2', 12345678901234)":                   "insert into t values (?, ?), (?, ?)",
	} {
		b := requestBatch()
		b.Queries = []ingest.QueryItem{queryItem(func(it *ingest.QueryItem) { it.SQL = in })}
		out, err := ingest.ValidateTelemetry(b, nil, now)
		if err != nil {
			t.Errorf("%s: %v", in, err)
		} else if got := out.Queries[0].SQL; got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}
