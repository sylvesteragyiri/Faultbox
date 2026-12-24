package integration

import (
	"context"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func TestNotificationActivity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })

	if a, err := st.NotificationActivity(ctx, 0, 30); err != nil || a.Total() != 0 || len(a.Days) != 30 || len(a.Channels) != 0 {
		t.Fatalf("without alerts: %+v, %v", a, err)
	}
	if noisy, err := st.AlertedIssues(ctx, 30, 5); err != nil || len(noisy) != 0 {
		t.Fatalf("without alerts: %v, %v", noisy, err)
	}

	res, err := st.IngestBatch(ctx, []store.NewEvent{newEvent(shop.ID, "one", now), jobEvent(shop.ID, "two", "terminal")})
	if err != nil {
		t.Fatal(err)
	}
	one, two := res[0].IssueID, res[1].IssueID
	var channels []int64
	for _, name := range []string{"A", "B"} {
		id, err := st.CreateChannel(ctx, store.Channel{Name: name, Kind: store.ChannelWebhook, Enabled: true, Config: store.ChannelConfig{URL: "https://example.com"}, Cooldown: 30})
		if err != nil {
			t.Fatal(err)
		}
		channels = append(channels, id)
	}
	add := func(channel, issue int64, trigger, status string, at time.Time) {
		t.Helper()
		st.SetClock(func() time.Time { return at })
		defer st.SetClock(func() time.Time { return now })
		id, err := st.InsertNotification(ctx, store.Notification{ChannelID: channel, IssueID: issue, Trigger: trigger, Subject: "s", Payload: "{}"})
		if err != nil {
			t.Fatal(err)
		}
		switch status {
		case store.NotificationSent:
			err = st.MarkNotificationSent(ctx, id, 1)
		case store.NotificationFailed:
			err = st.MarkNotificationFailed(ctx, id, 6, "nope")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	firstDay := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC) // the oldest of 30 days
	add(channels[0], one, store.TriggerNewIssue, store.NotificationSent, now)
	add(channels[0], two, store.TriggerQueueFailure, store.NotificationSent, now.Add(-24*time.Hour))
	add(channels[1], two, store.TriggerQueueFailure, store.NotificationFailed, firstDay)
	add(channels[1], 0, store.TriggerTest, store.NotificationPending, now)
	add(channels[1], one, store.TriggerNewIssue, store.NotificationSent, firstDay.Add(-time.Second)) // too old

	a, err := st.NotificationActivity(ctx, 0, 30)
	if err != nil {
		t.Fatal(err)
	}
	if a.NotificationCounts != (store.NotificationCounts{Sent: 2, Failed: 1, Pending: 1}) || a.Total() != 4 {
		t.Errorf("totals %+v", a.NotificationCounts)
	}
	if !a.Days[0].Day.Equal(firstDay) || a.Days[0].Failed != 1 || a.Days[28].Sent != 1 || a.Days[29].Sent != 1 || a.Days[29].Pending != 1 {
		t.Errorf("days: first %+v, last two %+v", a.Days[0], a.Days[28:])
	}
	if a.Triggers[store.TriggerQueueFailure] != 2 || a.Triggers[store.TriggerNewIssue] != 1 || a.Triggers[store.TriggerTest] != 1 {
		t.Errorf("triggers %v", a.Triggers)
	}
	if a.Channels[channels[0]].Sent != 2 || a.Channels[channels[1]] != (store.NotificationCounts{Failed: 1, Pending: 1}) {
		t.Errorf("channels %+v", a.Channels)
	}
	if b, err := st.NotificationActivity(ctx, channels[1], 30); err != nil || b.Total() != 2 || b.Sent != 0 || len(b.Channels) != 1 {
		t.Errorf("one channel: %+v, %v", b, err)
	}

	noisy, err := st.AlertedIssues(ctx, 30, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(noisy) != 2 || noisy[0] != (store.AlertedIssue{ID: two, Title: `App\Jobs\SyncInvoice`, Alerts: 2}) || noisy[1].Title != "RuntimeException" {
		t.Errorf("noisiest issues %+v", noisy)
	}
	if top, _ := st.AlertedIssues(ctx, 30, 1); len(top) != 1 || top[0].ID != two {
		t.Errorf("the limit should keep the noisiest: %+v", top)
	}

	// Paging walks the same order without gaps.
	all, err := st.ListNotifications(ctx, store.NotificationFilter{})
	if err != nil || len(all) != 5 {
		t.Fatalf("history: %d rows, %v", len(all), err)
	}
	second, err := st.ListNotifications(ctx, store.NotificationFilter{Limit: 2, Offset: 2})
	if err != nil || len(second) != 2 || second[0].ID != all[2].ID || second[1].ID != all[3].ID {
		t.Errorf("second page %+v, %v", second, err)
	}
}
