package feature

import (
	"encoding/base32"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sylvesteragyiri/faultbox/internal/app"
	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

const (
	memberEmail = "member@example.com"
	newPassword = "another-long-password"
)

// loggedIn reports whether the current browser has a session.
func loggedIn(a *testutil.App) bool { return a.Get("/account").Request.URL.Path == "/account" }

// as runs fn with a fresh browser.
func as(t *testing.T, a *testutil.App, fn func()) *http.Client {
	t.Helper()
	old, browser := a.Client, testutil.NewBrowser(t)
	a.Client = browser
	fn()
	a.Client = old
	return browser
}

func auditActions(t *testing.T, a *testutil.App) string {
	t.Helper()
	entries, err := a.Store().AuditLog(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Action)
	}
	return strings.Join(out, " ")
}

func TestChangePassword(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	other := as(t, a, a.LoginAdmin)

	change := func(current, password, again string) testutil.Response {
		return a.PostForm("/account/password", url.Values{
			"current_password": {current}, "password": {password}, "password_again": {again},
		}, a.CSRF("/account"))
	}
	for name, resp := range map[string]testutil.Response{
		"wrong current": change("not-my-password", newPassword, newPassword),
		"mismatch":      change(testutil.AdminPassword, newPassword, newPassword+"x"),
		"too short":     change(testutil.AdminPassword, "short", "short"),
		"too long":      change(testutil.AdminPassword, strings.Repeat("a", 73), strings.Repeat("a", 73)),
		"unchanged":     change(testutil.AdminPassword, testutil.AdminPassword, testutil.AdminPassword),
	} {
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422", name, resp.StatusCode)
		}
	}

	resp := change(testutil.AdminPassword, newPassword, newPassword)
	if resp.StatusCode != http.StatusOK || !contains(resp.Body, "Password changed") {
		t.Fatalf("status %d at %s", resp.StatusCode, resp.Request.URL)
	}
	if !loggedIn(a) {
		t.Error("the browser that changed the password was logged out")
	}
	a.Client = other
	if loggedIn(a) {
		t.Error("another browser is still logged in")
	}
	a.Login(testutil.AdminEmail, newPassword)
	if got := auditActions(t, a); !strings.Contains(got, "password_changed") {
		t.Errorf("audit log: %s", got)
	}
}

func TestPasswordConfirmationIsRateLimited(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	form := func(current string) url.Values {
		return url.Values{"current_password": {current}, "password": {newPassword}, "password_again": {newPassword}}
	}
	for range 5 {
		a.PostForm("/account/password", form("not-my-password"), a.CSRF("/account"))
	}
	if resp := a.PostForm("/account/password", form(testutil.AdminPassword), a.CSRF("/account")); !contains(resp.Body, "Too many failed attempts") {
		t.Fatalf("status %d: the right password worked after 5 wrong ones", resp.StatusCode)
	}
}

func TestLogOutEverywhere(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	other := as(t, a, a.LoginAdmin)
	if page := a.Get("/account"); !contains(page.Body, "logged in on 2 browsers") {
		t.Error("the account page doesn't count both sessions")
	}
	if resp := a.PostForm("/account/logout-everywhere", nil, a.CSRF("/account")); resp.Request.URL.Path != "/login" {
		t.Fatalf("ended at %s", resp.Request.URL)
	}
	if loggedIn(a) {
		t.Error("this browser is still logged in")
	}
	a.Client = other
	if loggedIn(a) {
		t.Error("the other browser is still logged in")
	}
}

var (
	setupKeyRe = regexp.MustCompile(`id="mfa-key"[^>]* value="([A-Z2-7]+)"`)
	recoveryRe = regexp.MustCompile(`[a-z2-7]{4}(?:-[a-z2-7]{4}){3}`)
)

// enableMFA turns on two-factor login for the logged-in browser.
func enableMFA(t *testing.T, a *testutil.App) (secret []byte, recovery []string) {
	t.Helper()
	resp := a.PostForm("/account/mfa/setup", url.Values{"current_password": {testutil.AdminPassword}}, a.CSRF("/account"))
	m := setupKeyRe.FindStringSubmatch(resp.Body)
	if m == nil {
		t.Fatalf("no setup key (status %d)", resp.StatusCode)
	}
	if !contains(resp.Body, `<svg class="qr"`) || !contains(resp.Body, `<path d="M4,4h7`) {
		t.Error("the setup page has no QR code")
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(m[1])
	if err != nil {
		t.Fatal(err)
	}
	if resp := a.PostForm("/account/mfa/enable", url.Values{"code": {"000"}}, a.CSRF("/account")); resp.StatusCode != http.StatusUnprocessableEntity || !contains(resp.Body, m[1]) {
		t.Fatalf("wrong setup code: status %d", resp.StatusCode)
	}
	resp = a.PostForm("/account/mfa/enable", url.Values{"code": {auth.TOTPCode(secret, time.Now())}}, a.CSRF("/account"))
	recovery = recoveryRe.FindAllString(resp.Body, -1)
	if resp.StatusCode != http.StatusOK || len(recovery) != 10 {
		t.Fatalf("status %d, %d recovery codes", resp.StatusCode, len(recovery))
	}
	return secret, recovery
}

func TestTwoFactorLogin(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if resp := a.PostForm("/account/mfa/setup", url.Values{"current_password": {"wrong"}}, a.CSRF("/account")); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("setup without the password: status %d", resp.StatusCode)
	}
	secret, recovery := enableMFA(t, a)

	password := func() testutil.Response {
		return a.PostForm("/login", url.Values{"email": {testutil.AdminEmail}, "password": {testutil.AdminPassword}, "next": {"/projects"}}, a.CSRF("/login"))
	}
	code := func(c string) testutil.Response {
		return a.PostForm("/login/code", url.Values{"code": {c}, "next": {"/projects"}}, a.CSRF("/login/code"))
	}

	a.Client = testutil.NewBrowser(t)
	if resp := a.Get("/login/code"); resp.Request.URL.Path != "/login" {
		t.Fatalf("the code page opened without a password: %s", resp.Request.URL)
	}
	if resp := password(); resp.Request.URL.Path != "/login/code" {
		t.Fatalf("after the password: at %s, want the code page", resp.Request.URL)
	}
	if loggedIn(a) {
		t.Fatal("logged in without a code")
	}
	if resp := code("nonsense"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong code: status %d", resp.StatusCode)
	}
	// The next step's code: the current one may have been spent by the setup.
	next := auth.TOTPCode(secret, time.Now().Add(30*time.Second))
	if resp := code(next); resp.Request.URL.Path != "/projects" || resp.StatusCode != http.StatusOK {
		t.Fatalf("right code: status %d at %s", resp.StatusCode, resp.Request.URL)
	}

	// A code works once, and so does a recovery code.
	a.Client = testutil.NewBrowser(t)
	password()
	if resp := code(next); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replayed code: status %d", resp.StatusCode)
	}
	if resp := code(strings.ToUpper(recovery[0])); resp.Request.URL.Path != "/projects" {
		t.Fatalf("recovery code: status %d at %s", resp.StatusCode, resp.Request.URL)
	}
	a.Client = testutil.NewBrowser(t)
	password()
	if resp := code(recovery[0]); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reused recovery code: status %d", resp.StatusCode)
	}
	code(recovery[1])

	// New recovery codes replace the old ones; turning it off needs a code.
	resp := a.PostForm("/account/mfa/codes", url.Values{"current_password": {testutil.AdminPassword}}, a.CSRF("/account"))
	fresh := recoveryRe.FindAllString(resp.Body, -1)
	if len(fresh) != 10 {
		t.Fatalf("%d new recovery codes", len(fresh))
	}
	disable := func(c string) testutil.Response {
		return a.PostForm("/account/mfa/disable", url.Values{"current_password": {testutil.AdminPassword}, "code": {c}}, a.CSRF("/account"))
	}
	if resp := disable(recovery[2]); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("an old recovery code still works: status %d", resp.StatusCode)
	}
	if resp := disable(fresh[0]); !contains(resp.Body, "Two-factor login is off.") {
		t.Fatalf("turn off: status %d", resp.StatusCode)
	}
	a.Client = testutil.NewBrowser(t)
	a.LoginAdmin()

	got := auditActions(t, a)
	for _, want := range []string{"mfa_enabled", "login_failed", "recovery_code_used", "recovery_codes_new", "mfa_disabled"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log lacks %s: %s", want, got)
		}
	}
}

func TestTwoFactorCodesAreRateLimited(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	_, recovery := enableMFA(t, a)
	a.Client = testutil.NewBrowser(t)
	a.PostForm("/login", url.Values{"email": {testutil.AdminEmail}, "password": {testutil.AdminPassword}}, a.CSRF("/login"))
	for range 5 {
		a.PostForm("/login/code", url.Values{"code": {"nonsense"}}, a.CSRF("/login/code"))
	}
	if resp := a.PostForm("/login/code", url.Values{"code": {recovery[0]}}, a.CSRF("/login/code")); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", resp.StatusCode)
	}
}

func TestMembersCannotManage(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	key, _ := a.CreateProject("Shop", "")
	u, err := app.CreateUser(t.Context(), a.Store(), memberEmail, testutil.AdminPassword, store.RoleMember, bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	admin := a.Client
	a.Client = testutil.NewBrowser(t)
	a.Login(memberEmail, testutil.AdminPassword)

	for _, path := range []string{"/", "/issues", "/projects", "/redis", "/jobs", "/account"} {
		resp := a.Get(path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status %d", path, resp.StatusCode)
		}
		for _, link := range []string{`href="/settings"`, `href="/notifications"`, `href="/projects/new"`, `href="/projects/1"`, `href="/redis/new"`} {
			if contains(resp.Body, link) {
				t.Errorf("GET %s shows a member %s", path, link)
			}
		}
	}
	for _, path := range []string{"/settings", "/users", "/audit", "/notifications", "/notifications/channels/new", "/projects/new", "/projects/1", "/redis/new"} {
		if resp := a.Get(path); resp.StatusCode != http.StatusForbidden {
			t.Errorf("GET %s: status %d, want 403", path, resp.StatusCode)
		}
	}
	// Without settings to open, a member's row opens the project's issues.
	if body := a.Get("/projects").Body; !contains(body, `class="link-button row-button"`) || !contains(body, `name="next" value="/issues"`) {
		t.Error("a member's project rows should open the project's issues")
	}
	csrf := a.CSRF("/account")
	self := "/users/" + strconv.FormatInt(u.ID, 10)
	for _, path := range []string{
		"/projects", "/projects/1", "/projects/1/status", "/projects/1/key", "/settings/retention", "/redis", "/redis/test", "/redis/1", "/redis/1/test", "/redis/1/delete",
		"/notifications/channels", "/notifications/channels/1", "/notifications/channels/1/enabled", "/notifications/channels/1/delete",
		"/notifications/channels/1/test", "/notifications/channels/1/secret", "/notifications/history/1/retry", self + "/role", self + "/logout-everywhere",
	} {
		if resp := a.PostForm(path, url.Values{"name": {"x"}, "role": {store.RoleAdmin}, "status": {"disabled"}}, csrf); resp.StatusCode != http.StatusForbidden {
			t.Errorf("POST %s: status %d, want 403", path, resp.StatusCode)
		}
	}
	if resp := a.API(http.MethodGet, "/api/v1/projects/me", key); resp.StatusCode != http.StatusOK {
		t.Errorf("a member changed the project: status %d", resp.StatusCode)
	}

	// A new role applies to the session that is already open.
	member := a.Client
	a.Client = admin
	if resp := a.PostForm(self+"/role", url.Values{"role": {store.RoleAdmin}}, a.CSRF("/users")); !contains(resp.Body, "Role changed.") {
		t.Fatalf("promote: status %d", resp.StatusCode)
	}
	a.Client = member
	if resp := a.Get("/settings"); resp.StatusCode != http.StatusOK {
		t.Errorf("after the promotion: status %d", resp.StatusCode)
	}
	a.Client = admin
	a.PostForm(self+"/logout-everywhere", nil, a.CSRF("/users"))
	a.Client = member
	if loggedIn(a) {
		t.Error("the user is still logged in")
	}
}

func TestLastAdminCannotStepDown(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	resp := a.PostForm("/users/1/role", url.Values{"role": {store.RoleMember}}, a.CSRF("/users"))
	if resp.StatusCode != http.StatusConflict || !contains(resp.Body, "at least one admin") {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestUsersPageCountsSessions(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	if _, err := app.CreateUser(t.Context(), a.Store(), memberEmail, testutil.AdminPassword, store.RoleMember, bcrypt.MinCost); err != nil {
		t.Fatal(err)
	}
	as(t, a, a.LoginAdmin)
	page := a.Get("/users").Body
	for _, want := range []string{"2 users", "1 admin ·", "2 without two-factor login", "2 open", ">None<", `<a href="/users" aria-current="page">`} {
		if !contains(page, want) {
			t.Errorf("the users page lacks %q", want)
		}
	}
	if contains(page, `action="/users/2/logout-everywhere"`) {
		t.Error("someone without sessions can't be logged out")
	}
}

func TestAuditLogShowsWhoDidWhat(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	const typed = "my-password-typed-as-email"
	a.PostForm("/login", url.Values{"email": {typed}, "password": {"x"}}, a.CSRF("/login"))
	a.LoginAdmin()
	key, _ := a.CreateProject("Shop <b>", "")

	page := a.Get("/audit")
	for _, want := range []string{"Failed login", "unknown account", "Logged in", "Created project", "Shop &lt;b&gt;", testutil.AdminEmail, "127.0.0.1"} {
		if !contains(page.Body, want) {
			t.Errorf("audit page lacks %q", want)
		}
	}
	if contains(page.Body, typed) || contains(page.Body, key) {
		t.Error("the audit page shows something secret")
	}
	// Filters.
	if failed := a.Get("/audit?show=failed").Body; !contains(failed, "unknown account") || contains(failed, "Created project") || contains(failed, "Logged in") {
		t.Error("the failed logins should stand alone")
	}
	if accounts := a.Get("/audit?show=accounts").Body; !contains(accounts, "Logged in") || contains(accounts, "Created project") {
		t.Error("the accounts filter should leave out projects")
	}
	if changes := a.Get("/audit?show=changes").Body; !contains(changes, "Created project") || contains(changes, "Failed login<") {
		t.Error("the changes filter should leave out logins")
	}
	if odd := a.Get("/audit?show=nope").Body; !contains(odd, "Created project") || !contains(odd, "Failed login<") {
		t.Error("an unknown filter should show everything")
	}
	for range 100 {
		if err := a.Store().AddAudit(t.Context(), store.AuditEntry{Action: "login_failed", Target: "unknown account"}); err != nil {
			t.Fatal(err)
		}
	}
	older := regexp.MustCompile(`href="/audit\?before=(\d+)&amp;show=failed">Older`).FindStringSubmatch(a.Get("/audit?show=failed").Body)
	if older == nil {
		t.Fatal("the second page should keep the filter")
	}
	if last := a.Get("/audit?show=failed&before=" + older[1]).Body; !contains(last, "Older entries") || !contains(last, `href="/audit?show=failed">Newest`) || contains(last, ">Older</a>") {
		t.Error("the last page should lead back to the newest")
	}

	if resp := a.Get("/audit?before=1"); resp.StatusCode != http.StatusOK || !contains(resp.Body, "No entries") {
		t.Errorf("past the end: status %d", resp.StatusCode)
	}
	if resp := a.Get("/audit?before=junk"); resp.StatusCode != http.StatusOK {
		t.Errorf("bad page: status %d", resp.StatusCode)
	}
}
