package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

type resendCall struct {
	Auth, Agent, Key string
	Body             struct {
		From    string            `json:"from"`
		To      []string          `json:"to"`
		Subject string            `json:"subject"`
		Text    string            `json:"text"`
		Headers map[string]string `json:"headers"`
	}
}

type resendReply struct {
	code int
	body string
}

// fakeResend answers with each reply in turn, then with success.
type fakeResend struct {
	*httptest.Server
	mu      sync.Mutex
	calls   []resendCall
	replies []resendReply
}

func (f *fakeResend) got() []resendCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resendCall(nil), f.calls...)
}

// newResendRig starts a notifier that sends to a fake Resend API, with one
// Resend channel, and returns the channel's ID.
func newResendRig(t *testing.T, replies ...resendReply) (*notifyRig, *fakeResend, int64) {
	t.Helper()
	f := &fakeResend{replies: replies}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := resendCall{Auth: r.Header.Get("Authorization"), Agent: r.Header.Get("User-Agent"), Key: r.Header.Get("Idempotency-Key")}
		_ = json.NewDecoder(r.Body).Decode(&c.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, c)
		reply := resendReply{http.StatusOK, `{"id":"49a3999c"}`}
		if len(f.replies) > 0 {
			reply, f.replies = f.replies[0], f.replies[1:]
		}
		w.WriteHeader(reply.code)
		_, _ = w.Write([]byte(reply.body))
	}))
	t.Cleanup(f.Close)

	st := testutil.OpenStore(t)
	shop, _ := testutil.NewProjectKey(t, st, "Shop")
	r := &notifyRig{t: t, st: st, mailer: &recordingMailer{}, shop: shop}
	r.n = notify.New(notify.Options{
		Store: st, Logger: testutil.Logger(t), Key: testKey, Version: "test", Mailer: r.mailer, ResendURL: f.URL,
		SweepInterval: 10 * time.Millisecond, Backoff: []time.Duration{time.Millisecond, time.Millisecond},
	})
	if err := r.n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.n.Shutdown(context.Background()) })

	sealed, err := auth.Seal(testKey, []byte("re_test_key"))
	if err != nil {
		t.Fatal(err)
	}
	c := store.Channel{Name: "Resend", Kind: store.ChannelEmail, Enabled: true, Secret: sealed, OnNewIssue: true, Cooldown: 30,
		Config: store.ChannelConfig{Provider: store.ProviderResend, From: "Équipe <alerts@example.com>", To: []string{"a@example.com", "b@example.com"}}}
	if err := store.NormalizeChannel(&c); err != nil {
		t.Fatal(err)
	}
	id, err := st.CreateChannel(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return r, f, id
}

func (r *notifyRig) test(channelID int64) store.Notification {
	r.t.Helper()
	id, err := r.n.SendTest(context.Background(), channelID)
	if err != nil {
		r.t.Fatal(err)
	}
	r.flush()
	n, err := r.st.Notification(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

func TestResendDeliversEmail(t *testing.T) {
	t.Parallel()
	r, f, id := newResendRig(t)
	if n := r.test(id); n.Status != store.NotificationSent {
		t.Fatalf("status %s: %s", n.Status, n.LastError)
	}
	calls := f.got()
	if len(calls) != 1 || len(r.mailer.subjects()) != 0 {
		t.Fatalf("%d API calls and %d SMTP messages, want 1 and 0", len(calls), len(r.mailer.subjects()))
	}
	c := calls[0]
	if c.Auth != "Bearer re_test_key" || c.Agent != "Faultbox/test" {
		t.Errorf("authorization %q, user agent %q", c.Auth, c.Agent)
	}
	if c.Body.From != `"Équipe" <alerts@example.com>` || strings.Join(c.Body.To, ",") != "a@example.com,b@example.com" {
		t.Errorf("from %q to %v", c.Body.From, c.Body.To)
	}
	if !strings.Contains(c.Body.Subject, "Test notification") || !strings.Contains(c.Body.Text, "set up correctly") ||
		c.Body.Headers[notify.EventHeader] != store.TriggerTest {
		t.Errorf("message %+v", c.Body)
	}

	// A second, identical alert is a new email, not a repeat of the first.
	r.test(id)
	if calls = f.got(); len(calls) != 2 || calls[0].Key == "" || calls[0].Key == calls[1].Key {
		t.Errorf("each alert needs its own idempotency key: %+v", calls)
	}
}

func TestResendRetriesWithTheSameIdempotencyKey(t *testing.T) {
	t.Parallel()
	r, f, id := newResendRig(t,
		resendReply{http.StatusTooManyRequests, `{"statusCode":429,"name":"rate_limit_exceeded","message":"Too many requests"}`},
		resendReply{http.StatusConflict, `{"statusCode":409,"name":"concurrent_idempotent_requests","message":"In progress"}`},
	)
	if n := r.test(id); n.Status != store.NotificationSent || n.Attempts != 3 {
		t.Fatalf("status %s after %d attempts: %s", n.Status, n.Attempts, n.LastError)
	}
	calls := f.got()
	if len(calls) != 3 || calls[0].Key != calls[1].Key || calls[1].Key != calls[2].Key {
		t.Errorf("retries must reuse the idempotency key: %+v", calls)
	}
}

func TestResendRefusalsFailAtOnce(t *testing.T) {
	t.Parallel()
	for name, reply := range map[string]resendReply{
		"The example.com domain is not verified": {http.StatusForbidden, `{"statusCode":403,"name":"validation_error","message":"The example.com domain is not verified"}`},
		"monthly_quota_exceeded":                 {http.StatusTooManyRequests, `{"statusCode":429,"name":"monthly_quota_exceeded","message":"Quota reached"}`},
		"not JSON":                               {http.StatusBadRequest, `not JSON`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, f, id := newResendRig(t, reply)
			n := r.test(id)
			if n.Status != store.NotificationFailed || !strings.Contains(n.LastError, name) || len(f.got()) != 1 {
				t.Errorf("status %s, error %q, %d calls", n.Status, n.LastError, len(f.got()))
			}
			if strings.Contains(n.LastError, "re_test_key") {
				t.Error("the error shows the API key")
			}
			last, err := r.st.LastDeliveries(context.Background())
			if err != nil || last[id].Status != store.NotificationFailed || last[id].LastError != n.LastError {
				t.Errorf("last delivery %+v, %v", last[id], err)
			}
		})
	}
}

// Channels saved before Resend was added have no provider.
func TestEmailChannelsWithoutAProviderUseSMTP(t *testing.T) {
	t.Parallel()
	r, f, _ := newResendRig(t)
	id, err := r.st.CreateChannel(context.Background(), store.Channel{Name: "Old", Kind: store.ChannelEmail, Enabled: true,
		Config: store.ChannelConfig{Host: "smtp.example.com", Port: 587, Security: store.SMTPStartTLS, From: "a@example.com", To: []string{"b@example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	if n := r.test(id); n.Status != store.NotificationSent || len(r.mailer.subjects()) != 1 || len(f.got()) != 0 {
		t.Errorf("status %s, %d SMTP messages, %d API calls", n.Status, len(r.mailer.subjects()), len(f.got()))
	}
}
