package integration

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func failedMail(mailable, mailer, message, env string, at time.Time) store.NewAppMail {
	return store.NewAppMail{
		UUID: testutil.NewEventID(), Environment: env, Release: at.Format("15.04.05"), Mailable: mailable, Mailer: mailer, Recipients: 1,
		Failed: true, ErrorType: "TransportException", ErrorMessage: message, OccurredAt: at,
	}
}

func ingestBatch(t *testing.T, st *store.Store, projectID int64, b store.TelemetryBatch) {
	t.Helper()
	b.BatchID = testutil.NewEventID()
	if _, _, err := st.IngestTelemetry(context.Background(), projectID, b); err != nil {
		t.Fatalf("ingest: %v", err)
	}
}

func TestDeliveryFailureGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	other, _ := testutil.NewProjectKey(t, st, "Other")
	now := time.Now().UTC().Truncate(time.Millisecond)
	latest := failedMail("OTP", "smtp", "refused", "production", now.Add(-time.Minute))
	ingestBatch(t, st, shop.ID, store.TelemetryBatch{Mails: []store.NewAppMail{
		failedMail("OTP", "smtp", "refused", "production", now.Add(-3*time.Minute)), latest,
		failedMail("OTP", "smtp", "refused", "production", now.Add(-2*time.Minute)),
		failedMail("OTP", "smtp", "timed out", "staging", now.Add(-30*time.Second)), // another reason
		failedMail("OTP", "ses", "refused", "production", now.Add(-4*time.Minute)),  // another mailer
		failedMail("Old", "smtp", "refused", "production", now.Add(-20*24*time.Hour)),
	}})
	ingestBatch(t, st, other.ID, store.TelemetryBatch{Mails: []store.NewAppMail{failedMail("OTP", "smtp", "refused", "production", now)}})

	groups, err := st.DeliveryFailureGroups(ctx, store.MailDeliveries, store.TelemetryScope{ProjectID: shop.ID}, 7, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 3 {
		t.Fatalf("want 3 reasons inside the week, got %+v", groups)
	}
	if g := groups[0]; g.Count != 3 || g.UUID != latest.UUID || g.Release != latest.Release || !g.OccurredAt.Equal(latest.OccurredAt) {
		t.Errorf("the group should describe its latest failure: %+v", g)
	}
	if groups[1].ErrorMessage != "timed out" || groups[2].Channel != "ses" {
		t.Errorf("equal counts should be ordered by the latest failure: %+v", groups[1:])
	}
	if one, err := st.DeliveryFailureGroups(ctx, store.MailDeliveries, store.TelemetryScope{}, 30, 1); err != nil || len(one) != 1 || one[0].Count != 4 {
		t.Errorf("all projects, limit 1 = %+v, %v", one, err)
	}
	if env, err := st.DeliveryFailureGroups(ctx, store.MailDeliveries, store.TelemetryScope{Environment: "staging"}, 30, 20); err != nil || len(env) != 1 {
		t.Errorf("staging = %+v, %v", env, err)
	}
}

// A failed notification's reason links to the issue it was filed under.
func TestNotificationFailureGroupsCarryTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	fail := func(at time.Time) store.NewAppNotification {
		return store.NewAppNotification{
			UUID: testutil.NewEventID(), Environment: "production", Notification: `App\Notifications\Paid`, Channel: "slack", Notifiable: "User",
			Failed: true, ErrorType: "RequestException", ErrorMessage: "503", OccurredAt: at,
		}
	}
	now := time.Now()
	ingestBatch(t, st, shop.ID, store.TelemetryBatch{Notifications: []store.NewAppNotification{fail(now.Add(-time.Minute)), fail(now)}})
	groups, err := st.DeliveryFailureGroups(ctx, store.NotificationDeliveries, store.TelemetryScope{}, 30, 20)
	if err != nil || len(groups) != 1 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if g := groups[0]; g.Count != 2 || g.IssueID == 0 || g.IssueStatus != "unresolved" || g.Extra != "User" {
		t.Errorf("group = %+v", g)
	}
}

func TestCommandFailureGroups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC().Truncate(time.Millisecond)
	run := func(command string, exit int, message string, ms int64, ago time.Duration) store.NewCommandRun {
		c := store.NewCommandRun{UUID: testutil.NewEventID(), Environment: "production", Command: command, ExitCode: exit, DurationMs: ms, StartedAt: now.Add(-ago)}
		if message != "" {
			c.ErrorType, c.ErrorMessage = "QueryException", message
		}
		return c
	}
	ingestBatch(t, st, shop.ID, store.TelemetryBatch{Commands: []store.NewCommandRun{
		run("sync", 1, "deadlock", 10, 3*time.Minute), run("sync", 1, "deadlock", 20, time.Minute),
		run("sync", 2, "", 30, 2*time.Minute), run("sync", 0, "", 40, 0), // no error text; a success
	}})
	groups, err := st.CommandFailureGroups(ctx, store.TelemetryScope{ProjectID: shop.ID}, 30, 20)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	if g := groups[0]; g.Count != 2 || g.DurationMs != 20 || g.ExitCode != 1 || !g.Failed || !g.StartedAt.Equal(now.Add(-time.Minute)) {
		t.Errorf("the group should describe its latest run: %+v", g)
	}
	if g := groups[1]; g.Count != 1 || g.ExitCode != 2 || g.ErrorMessage != "" {
		t.Errorf("second group = %+v", g)
	}
}

func TestStatsQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Now().UTC()
	var batch store.TelemetryBatch
	add := func(command string, runs, failed int, ms int64) {
		for i := range runs {
			c := store.NewCommandRun{UUID: testutil.NewEventID(), Environment: "production", Command: command, DurationMs: ms, StartedAt: now}
			if i < failed {
				c.ExitCode = 1
			}
			batch.Commands = append(batch.Commands, c)
		}
	}
	add("app:busy_one", 9, 2, 10)
	add("app:broken", 1, 1, 50)
	add("app:slow", 2, 0, 900)
	ingestBatch(t, st, shop.ID, batch)

	for _, tt := range []struct {
		q    store.StatsQuery
		want []string
	}{
		{store.StatsQuery{Limit: 50}, []string{"app:busy_one", "app:broken", "app:slow"}},
		{store.StatsQuery{Limit: 50, Sort: "nonsense"}, []string{"app:busy_one", "app:broken", "app:slow"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortSlowest}, []string{"app:slow", "app:broken", "app:busy_one"}},
		{store.StatsQuery{Limit: 1, Sort: store.SortBusiest}, []string{"app:busy_one"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortBusiest, Asc: true}, []string{"app:broken", "app:slow", "app:busy_one"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortCommand, Asc: true}, []string{"app:broken", "app:busy_one", "app:slow"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortTotal}, []string{"app:slow", "app:busy_one", "app:broken"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortMax, Asc: true}, []string{"app:busy_one", "app:broken", "app:slow"}},
		{store.StatsQuery{Limit: 50, Search: "BRO"}, []string{"app:broken"}},
		{store.StatsQuery{Limit: 50, Search: "_"}, []string{"app:busy_one"}}, // not a wildcard
		{store.StatsQuery{Limit: 50, Search: `\`}, nil},
		{store.StatsQuery{Limit: 50, Search: `' OR 1=1 --`}, nil},
	} {
		stats, total, err := st.CommandStats(ctx, store.TelemetryScope{ProjectID: shop.ID}, 30, tt.q)
		if err != nil {
			t.Fatalf("%+v: %v", tt.q, err)
		}
		var got []string
		for _, s := range stats {
			got = append(got, s.Command)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%+v = %v, want %v", tt.q, got, tt.want)
		}
		if tt.q.Limit == 1 && total != 3 || tt.q.Limit > 1 && total != len(tt.want) {
			t.Errorf("%+v matched %d", tt.q, total)
		}
	}
}

func TestDeliveryStatsAndChannels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	other, _ := testutil.NewProjectKey(t, st, "Other")
	now := time.Now()
	send := func(project int64, name, channel string, sent, failed int, ago time.Duration) {
		var b store.TelemetryBatch
		for i := range sent + failed {
			n := store.NewAppNotification{UUID: testutil.NewEventID(), Environment: "production", Notification: name, Channel: channel, Notifiable: "User", OccurredAt: now.Add(-ago)}
			if i < failed {
				n.Failed, n.ErrorType, n.ErrorMessage = true, "E", "m"
			}
			b.Notifications = append(b.Notifications, n)
		}
		ingestBatch(t, st, project, b)
	}
	send(shop.ID, "Paid", "mail", 8, 2, 3*time.Minute)
	send(shop.ID, "paid_twice", "slack", 0, 1, 2*time.Minute)
	send(shop.ID, "Welcome", "mail", 3, 0, time.Minute)
	send(other.ID, "Digest", "database", 20, 0, 0)
	send(shop.ID, "Old", "sms", 1, 0, 10*24*time.Hour)

	mine := store.TelemetryScope{ProjectID: shop.ID}
	for _, tt := range []struct {
		q    store.StatsQuery
		want []string
	}{
		{store.StatsQuery{Limit: 50}, []string{"Paid", "paid_twice", "Welcome"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortSlowest}, []string{"Paid", "paid_twice", "Welcome"}}, // not a column here
		{store.StatsQuery{Limit: 50, Sort: store.SortName}, []string{"Welcome", "paid_twice", "Paid"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortChannel, Asc: true}, []string{"Paid", "Welcome", "paid_twice"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortBusiest}, []string{"Paid", "Welcome", "paid_twice"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortRate}, []string{"paid_twice", "Paid", "Welcome"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortRate, Asc: true}, []string{"Welcome", "Paid", "paid_twice"}},
		{store.StatsQuery{Limit: 50, Sort: store.SortLastRun}, []string{"Welcome", "paid_twice", "Paid"}},
		{store.StatsQuery{Limit: 1}, []string{"Paid"}},
		{store.StatsQuery{Limit: 50, Search: "SLACK"}, []string{"paid_twice"}},
		{store.StatsQuery{Limit: 50, Search: "%"}, nil},
	} {
		stats, total, err := st.DeliveryStats(ctx, store.NotificationDeliveries, mine, 7, tt.q)
		if err != nil {
			t.Fatalf("%+v: %v", tt.q, err)
		}
		var got []string
		for _, s := range stats {
			got = append(got, s.Name)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%+v = %v, want %v", tt.q, got, tt.want)
		}
		if tt.q.Limit == 1 && total != 3 || tt.q.Limit > 1 && total != len(tt.want) {
			t.Errorf("%+v matched %d", tt.q, total)
		}
	}

	channels := func(sc store.TelemetryScope, days, limit int) ([]store.DeliveryChannel, int) {
		t.Helper()
		list, total, err := st.DeliveryChannels(ctx, store.NotificationDeliveries, sc, days, limit)
		if err != nil {
			t.Fatal(err)
		}
		return list, total
	}
	if got, total := channels(mine, 7, 7); total != 2 || !slices.Equal(got, []store.DeliveryChannel{{Name: "mail", Sent: 11, Failed: 2}, {Name: "slack", Failed: 1}}) {
		t.Errorf("channels = %+v of %d", got, total)
	}
	if got, total := channels(store.TelemetryScope{}, 30, 1); total != 4 || len(got) != 1 || got[0].Name != "database" {
		t.Errorf("the busiest of all channels = %+v of %d", got, total)
	}
	if got, total := channels(store.TelemetryScope{Environment: "staging"}, 30, 7); total != 0 || got != nil {
		t.Errorf("staging = %+v of %d", got, total)
	}
}

func TestCommandStatsDescribeTheirScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	billing, _ := testutil.NewProjectKey(t, st, "Billing")
	run := func(project int64, env, command string, exit int, ms int64, ago time.Duration) {
		ingestBatch(t, st, project, store.TelemetryBatch{Commands: []store.NewCommandRun{
			{UUID: testutil.NewEventID(), Environment: env, Command: command, ExitCode: exit, DurationMs: ms, StartedAt: now.Add(-ago)}}})
	}
	run(shop.ID, "production", "sync", 0, 100, 25*time.Hour)
	run(shop.ID, "production", "sync", 255, 300, 3*time.Hour)
	run(shop.ID, "staging", "sync", -1, 50, 2*time.Hour)
	run(billing.ID, "production", "sync", 0, 7000, time.Hour)
	run(shop.ID, "production", "old", 0, 100, 8*24*time.Hour) // outside 7 days

	for _, tc := range []struct {
		sc         store.TelemetryScope
		runs, exit int64
		ago        time.Duration
	}{
		{store.TelemetryScope{}, 4, 0, time.Hour},
		{store.TelemetryScope{ProjectID: shop.ID}, 3, -1, 2 * time.Hour},
		{store.TelemetryScope{ProjectID: shop.ID, Environment: "production"}, 2, 255, 3 * time.Hour},
	} {
		stats, total, err := st.CommandStats(ctx, tc.sc, 7, store.StatsQuery{Limit: 50, Sort: store.SortLastRun})
		if err != nil || total != 1 || len(stats) != 1 {
			t.Fatalf("%+v: %+v, %d, %v", tc.sc, stats, total, err)
		}
		if c := stats[0]; c.Runs != tc.runs || int64(c.LastExit) != tc.exit || !c.LastAt.Equal(now.Add(-tc.ago)) {
			t.Errorf("%+v: the last run should be of this scope: %+v", tc.sc, c)
		}
	}
	sc := store.TelemetryScope{ProjectID: shop.ID, Environment: "production"}
	trend, err := st.CommandTrend(ctx, sc, 7)
	if err != nil || len(trend) != 7 {
		t.Fatalf("trend = %+v, %v", trend, err)
	}
	if d := trend[6]; d.Runs != 1 || d.Failed != 1 || d.AvgMs() != 300 || d.MaxMs != 300 || !d.Day.Equal(now.Truncate(24*time.Hour)) {
		t.Errorf("today = %+v", d)
	}
	if d := trend[0]; d.Runs != 0 || d.AvgMs() != 0 || d.Day.IsZero() {
		t.Errorf("a day without runs = %+v", d)
	}
	if sum, err := st.CommandSummary(ctx, sc, 7); err != nil || sum.Runs != 2 || sum.Failed != 1 || sum.AvgMs() != 200 || sum.MaxMs != 300 {
		t.Errorf("summary = %+v, %v", sum, err)
	}
}

func TestRedisTrends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 5, 4, 12, 10, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	ids := make([]int64, 3)
	for i := range ids {
		var err error
		if ids[i], err = st.SaveRedisTarget(ctx, store.RedisTarget{Name: fmt.Sprintf("r%d", i), Endpoint: []byte("sealed"), Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct {
		target      int
		ago         time.Duration
		used, limit int64
	}{
		{0, 30 * time.Hour, 999, 0},                                   // before the window
		{0, 125 * time.Minute, 90, 1000}, {0, 2 * time.Hour, 80, 100}, // the same half hour: the highest of each figure counts
		{0, 0, 50, 0},
		{1, 0, 5, 10},
	} {
		if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: ids[s.target], SampledAt: now.Add(-s.ago), UsedMemory: s.used, MaxMemory: s.limit, ConnectedClients: s.used / 10, KeyCount: s.used * 2}, ""); err != nil {
			t.Fatal(err)
		}
	}
	w := store.RedisWindow{Step: 30 * time.Minute, Steps: 48}
	trends, err := st.RedisTrends(ctx, w, 0)
	if err != nil || len(trends) != 2 { // the third has no samples
		t.Fatalf("trends = %+v, %v", trends, err)
	}
	got := trends[ids[0]]
	if len(got) != 48 || !got[47].At.Equal(now.Truncate(30*time.Minute)) || !got[0].At.Equal(got[47].At.Add(-47*30*time.Minute)) {
		t.Fatalf("steps = %+v", got)
	}
	if want := (store.RedisPoint{At: got[43].At, Checks: 2, UsedMemory: 90, MaxMemory: 1000, Percent: 80, Clients: 9, Keys: 180}); got[43] != want {
		t.Errorf("two checks = %+v, want %+v", got[43], want)
	}
	if want := (store.RedisPoint{At: got[44].At}); got[44] != want {
		t.Errorf("no checks = %+v", got[44])
	}
	if want := (store.RedisPoint{At: got[47].At, Checks: 1, UsedMemory: 50, Clients: 5, Keys: 100}); got[47] != want {
		t.Errorf("without a limit = %+v", got[47])
	}
	if one, err := st.RedisTrends(ctx, w, ids[1]); err != nil || len(one) != 1 || one[ids[1]][47].Percent != 50 {
		t.Errorf("one server = %+v, %v", one, err)
	}
}
