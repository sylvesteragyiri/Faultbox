package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// hostAlertRig runs host alerts against a clock the test moves one 5-minute
// period at a time.
type hostAlertRig struct {
	*notifyRig
	clock atomic.Int64 // ms
	url   string
}

func newHostAlertRig(t *testing.T) *hostAlertRig {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(srv.Close)
	st := testutil.OpenStore(t)
	r := &hostAlertRig{notifyRig: &notifyRig{t: t, st: st, mailer: &recordingMailer{}}, url: srv.URL}
	r.clock.Store(outgoingClock.UnixMilli())
	st.SetClock(r.now)
	r.shop, _ = testutil.NewProjectKey(t, st, "Shop")
	r.restart()
	return r
}

func (r *hostAlertRig) now() time.Time { return time.UnixMilli(r.clock.Load()).UTC() }

func (r *hostAlertRig) restart() {
	r.t.Helper()
	if r.n != nil {
		if err := r.n.Shutdown(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
	r.n = notify.New(notify.Options{
		Store: r.st, Logger: testutil.Logger(r.t), Key: testKey, PublicURL: "https://errors.example.com/", Version: "test",
		Mailer: r.mailer, Now: r.now,
	})
	if err := r.n.Start(); err != nil {
		r.t.Fatal(err)
	}
	n := r.n
	r.t.Cleanup(func() { _ = n.Shutdown(context.Background()) })
}

func (r *hostAlertRig) channel(name string, edit func(*store.Channel)) int64 {
	r.t.Helper()
	return r.webhook(name, r.url, "secret", func(c *store.Channel) {
		c.OnNewIssue, c.OnRegression, c.OnQueueFailure = false, false, false
		c.OutgoingFailurePercent, c.OutgoingMinCalls, c.Cooldown = 25, 20, 1
		if edit != nil {
			edit(c)
		}
	})
}

// period reports calls, checks them once they're due, moves on to the next 5
// minutes and returns the subjects of the alerts raised.
func (r *hostAlertRig) period(counts ...store.NewOutgoingCount) []string {
	r.t.Helper()
	start := r.now()
	for i := range counts {
		counts[i].At = start
	}
	if len(counts) > 0 {
		ingestCalls(r.t, r.st, r.shop.ID, store.TelemetryBatch{Outgoing: counts})
	}
	before := len(r.history(store.NotificationFilter{Limit: 100}))
	r.clock.Add(store.OutgoingPeriod.Milliseconds())
	check := r.now().Truncate(store.OutgoingPeriod).Add(130 * time.Second)
	r.clock.Store(check.UnixMilli())
	for range 2 { // a period is checked once, however often the timer fires
		if err := r.n.CheckOutgoing(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
	r.flush()
	rows := r.history(store.NotificationFilter{Limit: 100})
	var out []string
	for _, n := range rows[:len(rows)-before] { // newest first
		out = append(out, n.ChannelName+": "+n.Subject)
	}
	return out
}

// calls is ok fast calls and failed server errors.
func calls(host string, ok, failed int64) store.NewOutgoingCount {
	c := store.NewOutgoingCount{Environment: "production", Host: host, OK: ok, ServerError: failed, TotalMs: (ok + failed) * 80, MaxMs: 80}
	c.Buckets[3] = ok + failed
	return c
}

func (r *hostAlertRig) expect(step string, got []string, want int) {
	r.t.Helper()
	if len(got) != want {
		r.t.Fatalf("%s: alerts %q, want %d", step, got, want)
	}
}

func TestFailingHostAlertsOnceUntilItRecovers(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	r.channel("Ops", nil)

	r.expect("healthy", r.period(calls("sms.example.com", 30, 1)), 0)
	got := r.period(calls("sms.example.com", 12, 8), calls("pay.example.com", 90, 2))
	r.expect("crossing", got, 1)
	if want := "Ops: [Faultbox] sms.example.com is failing in Shop (production): 40% of 20 calls"; got[0] != want {
		t.Errorf("subject = %q, want %q", got[0], want)
	}
	r.expect("still failing", r.period(calls("sms.example.com", 0, 50)), 0)
	r.expect("too few calls to tell", r.period(calls("sms.example.com", 3, 0)), 0)
	r.restart()
	r.expect("still failing after a restart", r.period(calls("sms.example.com", 0, 50)), 0)
	r.expect("recovered", r.period(calls("sms.example.com", 40, 0)), 0)
	r.expect("failing again", r.period(calls("sms.example.com", 10, 10)), 1)

	// The stored message, which is also the webhook body.
	var m notify.Message
	last := r.history(store.NotificationFilter{Limit: 1})[0]
	if err := json.Unmarshal([]byte(last.Payload), &m); err != nil {
		t.Fatal(err)
	}
	o := m.Outgoing
	if last.Trigger != store.TriggerThreshold || last.ProjectID != r.shop.ID || last.IssueID != 0 || m.Issue != nil || o == nil {
		t.Fatalf("stored alert = %+v, message %+v", last, m)
	}
	if o.Rule != "failures" || o.Calls != 20 || o.Failed != 10 || o.ServerErrors != 10 || o.LimitPercent != 25 || o.LimitMs != 0 ||
		o.To.Sub(o.From) != store.OutgoingPeriod || o.URL != "https://errors.example.com/outgoing/sms.example.com?range=1h" {
		t.Errorf("outgoing block = %+v", o)
	}
}

func TestHostAlertsNeedEnoughCalls(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	r.channel("Ops", nil)
	r.channel("Eager", func(c *store.Channel) { c.OutgoingMinCalls = 2 })

	r.expect("no calls", r.period(), 0)
	got := r.period(calls("sms.example.com", 1, 1))
	r.expect("one of two failed", got, 1)
	if !strings.HasPrefix(got[0], "Eager: ") {
		t.Errorf("only the channel with a minimum of 2 should hear about it: %q", got)
	}
	r.expect("19 calls", r.period(calls("pay.example.com", 0, 19)), 1) // Eager again
	r.expect("20 calls", r.period(calls("maps.example.com", 0, 20)), 2)
}

func TestSlowHostAlerts(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	r.channel("Ops", func(c *store.Channel) { c.OutgoingFailurePercent, c.OutgoingP95Ms = 0, 1000 })

	slow := func(slower int64) store.NewOutgoingCount { // of 100 calls
		c := store.NewOutgoingCount{Environment: "production", Host: "erp.example.com", OK: 100, MaxMs: 1800, TotalMs: 100 * 500}
		c.Buckets[6], c.Buckets[7] = 100-slower, slower
		return c
	}
	r.expect("exactly 5% slower", r.period(slow(5)), 0)
	got := r.period(slow(6))
	r.expect("over the limit", got, 1)
	if want := "Ops: [Faultbox] erp.example.com is slow in Shop (production): p95 over 1 s"; got[0] != want {
		t.Errorf("subject = %q, want %q", got[0], want)
	}
	r.expect("still slow", r.period(slow(50)), 0)
	r.expect("fast again", r.period(slow(0)), 0)
	r.expect("every call failing, but fast", r.period(calls("erp.example.com", 0, 100)), 0) // that rule is off
}

func TestHostAlertsFollowChannelScopeAndAreOffByDefault(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	other, _ := testutil.NewProjectKey(t, r.st, "Billing")
	r.webhook("Issues only", r.url, "secret", nil) // an ordinary channel: both rules are off
	r.channel("Everything", nil)
	r.channel("Shop staging", func(c *store.Channel) { c.ProjectID, c.Environments = r.shop.ID, []string{"staging"} })
	r.channel("Billing", func(c *store.Channel) { c.ProjectID = other.ID })
	off := r.channel("Turned off", nil)
	if err := r.st.SetChannelEnabled(context.Background(), off, false); err != nil {
		t.Fatal(err)
	}

	staging := calls("sms.example.com", 0, 30)
	staging.Environment = "staging"
	got := r.period(calls("sms.example.com", 0, 30), staging)
	// Environments are judged apart, so "Everything" hears about both.
	if text := strings.Join(got, "\n"); len(got) != 3 || strings.Count(text, "Everything: ") != 2 || strings.Count(text, "Shop staging: ") != 1 {
		t.Errorf("alerts = %q", got)
	}
	// Mixed hosts past the daily cap can't name the one that's failing.
	r.expect("(other)", r.period(calls(store.OutgoingOtherHost, 0, 500)), 0)
}

func TestHostAlertsRespectTheCooldown(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	r.channel("Ops", func(c *store.Channel) { c.Cooldown = 18 })

	failing := func() []string { return r.period(calls("sms.example.com", 0, 30)) }
	r.expect("crossing", failing(), 1)                                  // minute 0
	r.expect("recovered", r.period(calls("sms.example.com", 30, 0)), 0) // 5
	r.expect("failing again within the cooldown", failing(), 0)         // 10
	r.expect("still within it", failing(), 0)                           // 15
	r.expect("still failing when it ends", failing(), 1)                // 20
	r.expect("and then quiet", failing(), 0)                            // 25
	if got := r.n.Stats(); got.Raised != 2 || got.Suppressed != 2 {
		t.Errorf("raised %d, suppressed %d", got.Raised, got.Suppressed)
	}
}

func TestHostAlertsRearmWhenTheAppStopsCalling(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	r.channel("Ops", nil)

	r.expect("crossing", r.period(calls("sms.example.com", 0, 30)), 1)
	for range 13 { // over an hour without enough calls to judge
		r.expect("quiet", r.period(calls("sms.example.com", 0, 1)), 0)
	}
	if left, err := r.st.OutgoingAlerts(context.Background()); err != nil || len(left) != 0 {
		t.Errorf("alerts left = %v, %v", left, err)
	}
	r.expect("a new outage", r.period(calls("sms.example.com", 0, 30)), 1)
}

func TestHostAlertStateGoesWithItsRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newHostAlertRig(t)
	id := r.channel("Ops", func(c *store.Channel) { c.OutgoingP95Ms = 60_000 })
	r.expect("crossing", r.period(calls("sms.example.com", 0, 30)), 1)

	c, err := r.st.Channel(ctx, id)
	if err != nil || c.OutgoingFailurePercent != 25 || c.OutgoingP95Ms != 60_000 || c.OutgoingMinCalls != 20 {
		t.Fatalf("stored channel = %+v, %v", c, err)
	}
	c.OutgoingFailurePercent = 0
	if err := r.st.UpdateChannel(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	r.expect("rule off", r.period(calls("sms.example.com", 0, 30)), 0)
	if left, _ := r.st.OutgoingAlerts(ctx); len(left) != 0 {
		t.Errorf("a rule that's off should leave no state: %v", left)
	}
	c.OutgoingFailurePercent = 50
	if err := r.st.UpdateChannel(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	r.expect("back on during the outage", r.period(calls("sms.example.com", 0, 30)), 1)
	if err := r.st.DeleteChannel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if left, _ := r.st.OutgoingAlerts(ctx); len(left) != 0 {
		t.Errorf("a deleted channel should leave no state: %v", left)
	}
}

func TestHostAlertChannelValidation(t *testing.T) {
	t.Parallel()
	base := store.Channel{Name: "Ops", Kind: store.ChannelWebhook, Config: store.ChannelConfig{URL: "https://hooks.example.com"}, Cooldown: 30}
	for name, tt := range map[string]struct {
		percent int
		p95     int64
		minimum int
		ok      bool
	}{
		"failure rate alone is a trigger": {25, 0, 20, true},
		"p95 alone is a trigger":          {0, 2500, 20, true},
		"nothing on":                      {0, 0, 20, false},
		"over 100 percent":                {101, 0, 20, false},
		"negative percent":                {-1, 0, 20, false},
		"p95 between two buckets":         {0, 2000, 20, false},
		"no minimum":                      {25, 0, 0, false},
		"negative minimum":                {25, 0, -5, false},
	} {
		c := base
		c.OutgoingFailurePercent, c.OutgoingP95Ms, c.OutgoingMinCalls = tt.percent, tt.p95, tt.minimum
		if err := store.NormalizeChannel(&c); (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHostAlertEmailSaysWhatHappened(t *testing.T) {
	t.Parallel()
	r := newHostAlertRig(t)
	c := store.Channel{Name: "On-call", Kind: store.ChannelEmail, Enabled: true, Cooldown: 30, OutgoingFailurePercent: 25, OutgoingP95Ms: 2500, OutgoingMinCalls: 20,
		Config: store.ChannelConfig{Host: "smtp.example.com", Port: 587, Security: store.SMTPStartTLS, From: "faultbox@example.com", To: []string{"oncall@example.com"}}}
	if err := store.NormalizeChannel(&c); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.CreateChannel(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	down := calls("sms.example.com", 11, 8)
	down.TimedOut, down.ConnectionFailed, down.MaxMs, down.TotalMs = 9, 1, 10_000, 100_000
	down.Buckets[9] = 10
	r.expect("failing and slow", r.period(down), 2)

	r.mailer.mu.Lock()
	text := strings.ReplaceAll(strings.Join(r.mailer.msgs, "\n"), "\r\n", "\n")
	r.mailer.mu.Unlock()
	for _, want := range []string{
		"Calls to sms.example.com are failing in Shop (production).",
		"18 of 29 calls, 62.1% (alert from 25%)", "Server errors: 8", "Timed out:     9", "No connection: 1",
		"2026-12-14 15:30 to 15:35 UTC",
		"Calls to sms.example.com are slow in Shop (production).", "about 10 s (alert over 2.5 s)",
		"https://errors.example.com/outgoing/sms.example.com?range=", "Sent by the \"On-call\" channel",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("email is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "channel is set up correctly") {
		t.Error("a host alert isn't a test message")
	}
}
