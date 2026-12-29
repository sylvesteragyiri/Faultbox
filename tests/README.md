# Tests

| Folder | What goes here | Speed |
|---|---|---|
| `unit/` | One function or handler at a time, in memory. No network sockets, no files, no database. HTTP handlers are called with `httptest.NewRecorder`. | Milliseconds |
| `integration/` | Components against real dependencies, without HTTP. Today that means `store` against a real SQLite file in `t.TempDir()`: migrations, queries, sessions, concurrent writes. | Fast |
| `feature/` | Behaviour a user or the Laravel SDK would see. Tests run a full Faultbox instance (`testutil.NewApp`) on a local port with a temporary database, and drive it with a cookie-jar "browser" or API calls. | Slowest |
| `testutil/` | Shared helpers, not a test suite: `NewApp`, `Login`, `CreateProject`, `CSRF`, `Fixture`, `Stamp`, `PostEvent`, `WaitProcessed`, and so on. | — |
| `fixtures/laravel/` | Example event payloads modelled on real Laravel errors, in the API wire format, without `event_id` or `timestamp` (call `testutil.Stamp`). The grouping tests use them, and so does the API documentation. | — |

Ingestion is asynchronous. Call `app.WaitProcessed()` after posting events and before checking the database. It flushes the queue, so tests never need to sleep.

These suites can only call exported APIs. A test that needs unexported code goes in a `_test.go` file next to that code in `internal/`.

`testutil.Config` runs bcrypt at its minimum cost, so logging in during tests stays fast. Production uses cost 12.

## Running

```bash
go test ./...                     # everything
go test ./tests/unit/...          # unit only
go test ./tests/integration/...   # integration only
go test ./tests/feature/...       # feature only
go test -race ./...               # with the race detector (needs cgo; on by default in CI)
FAULTBOX_LOAD=5000 go test -run TestIngestLoad -v ./tests/integration/   # opt-in load test
FAULTBOX_SEED=200000 go test -run TestDashboardPerformance -v -timeout 30m ./tests/integration/   # opt-in dashboard timing
FAULTBOX_TEST_POSTGRES_URL='postgres://postgres:fbt-password@localhost/postgres?sslmode=disable' go test -run TestLive ./internal/pgmon/   # opt-in, against a throwaway PostgreSQL
FAULTBOX_TEST_TYPESENSE_URL=http://localhost:8108 FAULTBOX_TEST_TYPESENSE_ADMIN_KEY=fbt-admin-key go test -run TestLive ./internal/tsmon/   # opt-in, against a throwaway Typesense
```

Tests that hold pages to the 300 ms p95 target start with `testutil.SpeedTest(t)` and have names ending in `IsFast` or `AreFast`. The race detector slows SQLite down many times over, so they skip under `-race`, and CI runs them in a step of their own.

The `TestLive` tests check what the PostgreSQL monitoring queries mean, and that every user with too many rights is refused. They create and drop users and databases, so never point them at a server you need. CI runs them against the oldest supported version and the newest. Everything else about PostgreSQL uses `testutil.NewFakePostgres`.

Those of Typesense check that every kind of powerful key is refused, and that finding it out changes nothing. They create keys and a collection, so the same warning applies. Everything else uses `testutil.NewFakeTypesense`, which follows Typesense's source code.

The stress test, with the server limited to 128 MB and half a CPU, is `scripts/stress.ps1`. See `docs/operations/load-testing.md`.
