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
			m := store.NewAppMail{UUID: testutil.NewEventID(), Environment: "production", Mailable: command, Mailer: "smtp", OccurredAt: now}
			if i < failed {
				c.ExitCode, m.Failed, m.ErrorType, m.ErrorMessage = 1, true, "E", "m"
			}
			batch.Commands, batch.Mails = append(batch.Commands, c), append(batch.Mails, m)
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
		{store.StatsQuery{Limit: 50, Search: "BRO"}, []string{"app:broken"}},
		{store.StatsQuery{Limit: 50, Search: "_"}, []string{"app:busy_one"}}, // not a wildcard
		{store.StatsQuery{Limit: 50, Search: `\`}, nil},
		{store.StatsQuery{Limit: 50, Search: `' OR 1=1 --`}, nil},
	} {
		stats, err := st.CommandStats(ctx, store.TelemetryScope{ProjectID: shop.ID}, 30, tt.q)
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
	}
	rate, err := st.DeliveryStats(ctx, store.MailDeliveries, store.TelemetryScope{}, 30, store.StatsQuery{Limit: 50, Sort: store.SortRate, Search: "smtp"})
	if err != nil || len(rate) != 3 || rate[0].Name != "app:broken" || rate[2].Name != "app:slow" {
		t.Errorf("by failure rate = %+v, %v", rate, err)
	}
}

func TestRedisTrends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	now := time.Date(2026, 5, 4, 12, 10, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })
	ids := make([]int64, 2)
	for i := range ids {
		var err error
		if ids[i], err = st.SaveRedisTarget(ctx, store.RedisTarget{Name: fmt.Sprintf("r%d", i), Endpoint: []byte("sealed"), Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []struct {
		ago  time.Duration
		used int64
	}{
		{30 * time.Hour, 999},                       // before the window
		{2 * time.Hour, 10}, {125 * time.Minute, 7}, // the same half hour: its peak counts
		{30 * time.Minute, 40}, {0, 50}, // two half hours were missed in between
	} {
		if err := st.RecordRedisCheck(ctx, store.RedisSample{TargetID: ids[0], SampledAt: now.Add(-s.ago), UsedMemory: s.used}, ""); err != nil {
			t.Fatal(err)
		}
	}
	trends, err := st.RedisTrends(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if got := trends[ids[0]]; !slices.Equal(got, []int64{10, 10, 10, 40, 50}) {
		t.Errorf("trend = %v", got)
	}
	if _, ok := trends[ids[1]]; ok {
		t.Error("a server without samples has no trend")
	}
}
