package tsmon

import (
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"strings"
)

// A key can't be asked what it may do, so this tries things a monitoring key
// must not be allowed to do. Typesense checks the key before it looks at what a
// request is about and answers 401, so any other answer means the key has the
// right. (While it isn't ready it answers 503 to all of them.)
//
// None of the requests can change anything if it is allowed: they are broken
// JSON, an empty search, or about a collection that doesn't exist. What would
// act without a target, such as a snapshot, is never tried.
var attempts = []struct{ method, path, body, finding string }{
	{http.MethodGet, "/keys", "", "It can list the API keys."},
	{http.MethodPost, "/keys", "{", "It can create API keys, even an admin key."},
	{http.MethodGet, "/collections?limit=1&exclude_fields=fields", "", "It can list the collections."},
	{http.MethodPost, "/collections", "{", "It can create collections."},
	// Names no collection, so it also finds keys limited to certain ones.
	{http.MethodPost, "/multi_search", `{"searches":[]}`, "It can search documents."},
	{http.MethodGet, "/collections/NONE/documents/1", "", "It can read documents."},
	{http.MethodGet, "/collections/NONE/documents/export", "", "It can export documents."},
	{http.MethodPost, "/collections/NONE/documents", "{", "It can add documents."},
	{http.MethodPost, "/collections/NONE/documents/import", "{", "It can import documents."},
	{http.MethodPatch, "/collections/NONE/documents/1", "{", "It can change documents."},
	{http.MethodDelete, "/collections/NONE/documents/1", "", "It can delete documents."},
	{http.MethodPatch, "/collections/NONE", "{", "It can change collections."},
	{http.MethodDelete, "/collections/NONE", "", "It can delete collections."},
}

// checkRights returns a *RightsError if the key can do more than monitor.
func (c *client) checkRights(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, rightsTimeout)
	defer cancel()
	missing := "faultbox_check_" + strings.ToLower(rand.Text())
	var findings []string
	for _, a := range attempts {
		resp, err := c.do(ctx, a.method, strings.Replace(a.path, "NONE", missing, 1), a.body, c.login.Key)
		if err != nil {
			return err
		}
		// The answer itself doesn't matter; reading it keeps the connection.
		_, _ = io.CopyN(io.Discard, resp.Body, 64<<10)
		_ = resp.Body.Close()
		switch s := resp.StatusCode; {
		case s == http.StatusUnauthorized:
		case s == http.StatusForbidden, s == http.StatusTooManyRequests, s >= 300 && s < 400, s >= 500:
			// Not from Typesense's key check, so it says nothing about the key.
			if len(findings) == 0 {
				return errKeyUnknown
			}
		default:
			findings = append(findings, a.finding)
		}
	}
	switch len(findings) {
	case 0:
		return nil
	case len(attempts):
		findings = []string{"It can do everything, like the admin key."}
	}
	return &RightsError{Findings: findings}
}
