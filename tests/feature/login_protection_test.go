package feature

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sylvesteragyiri/faultbox/tests/testutil"
)

// The bug: anyone who knew an admin's email could keep them locked out by
// failing five logins every 15 minutes.
func TestStrangersCannotLockOutAKnownBrowser(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	a.LoginAdmin()
	a.PostForm("/logout", nil, a.CSRF("/"))
	owner := a.Client

	login := func(password string) testutil.Response {
		return a.PostForm("/login", url.Values{"email": {testutil.AdminEmail}, "password": {password}}, a.CSRF("/login"))
	}
	a.Client = testutil.NewBrowser(t)
	for range 5 {
		login("wrong-password-here")
	}
	if resp := login(testutil.AdminPassword); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("stranger: status %d, want 429", resp.StatusCode)
	}

	a.Client = owner
	a.LoginAdmin()
	a.PostForm("/logout", nil, a.CSRF("/"))
	// A known browser is still limited.
	for range 5 {
		login("wrong-password-here")
	}
	if resp := login(testutil.AdminPassword); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("known browser after 5 failures: status %d, want 429", resp.StatusCode)
	}
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// The bug: forms are parsed before login, so a few large ones could use up
// the container's memory.
func TestLargeFormsAreCutOffBeforeLogin(t *testing.T) {
	t.Parallel()
	a := testutil.NewApp(t)
	big := strings.Repeat("a", 8<<20)

	for _, tt := range []struct {
		name, contentType, body string
		status                  int
	}{
		{"urlencoded", "application/x-www-form-urlencoded", "email=" + big, http.StatusRequestEntityTooLarge},
		{"multipart", "multipart/form-data; boundary=x",
			"--x\r\nContent-Disposition: form-data; name=\"email\"\r\n\r\n" + big + "\r\n--x--\r\n", http.StatusForbidden},
	} {
		body := &countingReader{r: strings.NewReader(tt.body)}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/login", body)
		req.Header.Set("Content-Type", tt.contentType)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		if rec.Code != tt.status {
			t.Errorf("%s: status %d, want %d", tt.name, rec.Code, tt.status)
		}
		if body.n > 512<<10 {
			t.Errorf("%s: read %d bytes of the body", tt.name, body.n)
		}
	}
}
