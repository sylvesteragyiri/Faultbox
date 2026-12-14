package feature

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

func resendForm() url.Values {
	return url.Values{
		"kind": {"email"}, "provider": {"resend"}, "name": {"On-call"}, "enabled": {"1"}, "api_key": {" re_abc_123 "},
		"from": {"Faultbox <alerts@example.com>"}, "to": {"a@example.com"},
		"on_new_issue": {"1"}, "threshold_count": {"0"}, "threshold_window": {"60"}, "cooldown": {"30"},
	}
}

func TestResendChannelForm(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	const newPath = "/notifications/channels/new?kind=email&provider=resend"
	if page := a.Get(newPath).Body; !contains(page, `value="resend" checked`) || !contains(page, `name="api_key"`) {
		t.Fatal("the link should open the form with Resend chosen")
	}

	for name, tc := range map[string]struct{ field, value, want string }{
		"no key":      {"api_key", "", "Enter a Resend API key"},
		"not a key":   {"api_key", "sk_live_1", "Keys start with re_"},
		"broken key":  {"api_key", "re_a\r\nX: y", "Keys start with re_"},
		"bad from":    {"from", "nobody", "From address"},
		"no provider": {"provider", "pigeon", "Choose SMTP or Resend"},
	} {
		form := resendForm()
		form.Set(tc.field, tc.value)
		if bad := a.PostForm("/notifications/channels", form, a.CSRF(newPath)); bad.StatusCode != http.StatusUnprocessableEntity || !contains(bad.Body, tc.want) {
			t.Errorf("%s: status %d, want 422 with %q", name, bad.StatusCode, tc.want)
		}
	}

	created := a.PostForm("/notifications/channels", resendForm(), a.CSRF(newPath))
	if !contains(created.Body, "Channel saved") || contains(created.Body, "re_abc_123") {
		t.Fatalf("create: status %d; the key must not be shown", created.StatusCode)
	}
	ctx := context.Background()
	channels, err := a.Store().Channels(ctx)
	if err != nil || len(channels) != 1 {
		t.Fatalf("%d channels, %v", len(channels), err)
	}
	c := channels[0]
	if c.Config.Provider != store.ProviderResend || c.Config.Port != 0 || !c.HasSecret() || bytes.Contains(c.Secret, []byte("re_abc_123")) {
		t.Errorf("stored channel %+v", c.Config)
	}
	if !contains(a.Get("/notifications").Body, "Email via Resend") {
		t.Error("the Alerts page should name the provider")
	}

	// A blank key keeps the stored one.
	path := "/notifications/channels/" + strconv.FormatInt(c.ID, 10)
	form := resendForm()
	form.Set("api_key", "")
	a.PostForm(path, form, a.CSRF(path))
	if after, _ := a.Store().Channel(ctx, c.ID); !bytes.Equal(after.Secret, c.Secret) {
		t.Error("a blank key should keep the stored one")
	}

	// The API key must never be sent to an SMTP server, or a password to Resend.
	smtp := resendForm()
	smtp.Set("provider", "smtp")
	smtp.Set("host", "smtp.example.com")
	smtp.Set("port", "587")
	smtp.Set("security", "starttls")
	a.PostForm(path, smtp, a.CSRF(path))
	if after, _ := a.Store().Channel(ctx, c.ID); after.Config.Provider != store.ProviderSMTP || after.HasSecret() {
		t.Error("switching to SMTP should drop the API key")
	}
	smtp.Set("password", "hunter2")
	a.PostForm(path, smtp, a.CSRF(path))
	if back := a.PostForm(path, form, a.CSRF(path)); back.StatusCode != http.StatusUnprocessableEntity || !contains(back.Body, "Enter a Resend API key") {
		t.Errorf("switching to Resend without a key: %d", back.StatusCode)
	}
}

func TestAlertsPageShowsChannelHealth(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if page := a.Get("/notifications").Body; !contains(page, "kind=email&amp;provider=resend") && !contains(page, "kind=email&provider=resend") {
		t.Error("the empty page should offer Resend")
	}
	rc := newReceiver(t)
	rc.setStatus(http.StatusNotFound)
	path, _ := createWebhook(t, a, "Ops", rc.URL, nil)
	if !contains(a.Get("/notifications").Body, "None yet") {
		t.Error("a channel without alerts should say so")
	}

	// "Save and send test" saves, then sends with the saved settings.
	form := url.Values{"name": {"Ops 2"}, "enabled": {"1"}, "url": {rc.URL}, "on_new_issue": {"1"}, "cooldown": {"30"}, "then": {"test"}}
	if saved := a.PostForm(path, form, a.CSRF(path)); !contains(saved.Body, "Channel saved and a test queued") || !contains(saved.Body, "Ops 2") {
		t.Fatalf("save and test: %d", saved.StatusCode)
	}
	flushNotifications(t, a)
	if page := a.Get(path).Body; !contains(page, "Last delivery") || !contains(page, "404 Not Found") || contains(page, "load delay:2s") {
		t.Error("the channel page should show the failure and stop refreshing")
	}
	if !contains(a.Get("/notifications?status=sent").Body, "Nothing has been delivered yet") {
		t.Error("an empty filter should say what is missing")
	}
	a.PostForm(path+"/enabled", url.Values{"enabled": {"0"}}, a.CSRF("/notifications"))
	if !contains(a.Get("/notifications").Body, "Every channel is off") {
		t.Error("the page should warn when no channel is on")
	}
}
