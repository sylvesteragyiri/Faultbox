package dashboard

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/sylvesteragyiri/faultbox/internal/store"
)

// auditPerPage is how many entries the audit log page lists.
const auditPerPage = 100

// auditLabels names the actions in the audit log. Commands in cmd/faultbox
// write some of them too.
var auditLabels = map[string]string{ //nolint:gosec // G101: labels, not credentials
	"login":                "Logged in",
	"login_failed":         "Failed login",
	"logout":               "Logged out",
	"logout_everywhere":    "Logged out everywhere",
	"password_changed":     "Changed password",
	"password_reset":       "Reset password",
	"mfa_enabled":          "Turned on two-factor login",
	"mfa_disabled":         "Turned off two-factor login",
	"recovery_code_used":   "Used a recovery code",
	"recovery_codes_new":   "Made new recovery codes",
	"user_created":         "Created user",
	"role_changed":         "Changed role",
	"project_created":      "Created project",
	"project_updated":      "Updated project",
	"project_status":       "Changed project status",
	"project_key_rotated":  "Regenerated API key",
	"channel_created":      "Created alert channel",
	"channel_updated":      "Updated alert channel",
	"channel_enabled":      "Turned alert channel on",
	"channel_disabled":     "Turned alert channel off",
	"channel_deleted":      "Deleted alert channel",
	"channel_secret":       "Rotated webhook secret",
	"redis_created":        "Added Redis server",
	"redis_updated":        "Updated Redis server",
	"redis_deleted":        "Deleted Redis server",
	"postgres_created":     "Added PostgreSQL server",
	"postgres_updated":     "Updated PostgreSQL server",
	"postgres_deleted":     "Deleted PostgreSQL server",
	"typesense_created":    "Added Typesense server",
	"typesense_updated":    "Updated Typesense server",
	"typesense_deleted":    "Deleted Typesense server",
	"retention_changed":    "Changed retention",
	"retention_from_env":   "Reset retention",
	"user_sessions_closed": "Logged user out everywhere",
}

func auditLabel(action string) string {
	if l, ok := auditLabels[action]; ok {
		return l
	}
	return action
}

// audit records an action the logged-in user completed.
func (h *Handler) audit(r *http.Request, action, target, detail string) {
	u, _ := userFrom(r.Context())
	h.auditAs(r, u, action, target, detail)
}

// auditAs records an action by u, for requests without a session yet. The
// action has already happened, so a failed write is logged, not returned, and
// a client that hangs up can't prevent it.
func (h *Handler) auditAs(r *http.Request, u store.User, action, target, detail string) {
	err := h.store.AddAudit(context.WithoutCancel(r.Context()), store.AuditEntry{
		UserID: u.ID, UserEmail: u.Email, Action: action, Target: target, Detail: detail, IP: h.clientIP(r),
	})
	if err != nil {
		h.logger.Error("audit log", "action", action, "user_id", u.ID, "error", err)
	}
}

// The parts of the log the page can show.
const (
	auditShowFailed   = "failed"
	auditShowAccounts = "accounts"
	auditShowChanges  = "changes"
)

// accountActions are the actions about logging in and users' accounts.
var accountActions = []string{
	"login", "login_failed", "logout", "logout_everywhere", "password_changed", "password_reset", "mfa_enabled", "mfa_disabled",
	"recovery_code_used", "recovery_codes_new", "user_created", "role_changed", "user_sessions_closed",
}

// auditForm is the page's state: the part shown, and where it starts.
type auditForm struct {
	Show   string // "" for everything
	Before int64  // entries older than this ID; 0 for the newest
}

func parseAuditForm(r *http.Request) auditForm {
	q := r.URL.Query()
	f := auditForm{Show: q.Get("show")}
	if f.actions() == nil {
		f.Show = ""
	}
	f.Before, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	f.Before = max(0, f.Before)
	return f
}

// actions are the ones to list, nil for all of them.
func (f auditForm) actions() []string {
	switch f.Show {
	case auditShowFailed:
		return []string{"login_failed"}
	case auditShowAccounts:
		return accountActions
	case auditShowChanges: // to projects, alerts, monitored servers and settings
		var out []string
		for action := range auditLabels {
			if !slices.Contains(accountActions, action) {
				out = append(out, action)
			}
		}
		return out
	}
	return nil
}

// ShowURL shows another part from its newest entry, and OlderURL goes on
// below an entry.
func (f auditForm) ShowURL(show string) string { return auditForm{Show: show}.url() }
func (f auditForm) OlderURL(before int64) string {
	return auditForm{Show: f.Show, Before: before}.url()
}

func (f auditForm) url() string {
	q := url.Values{}
	if f.Show != "" {
		q.Set("show", f.Show)
	}
	if f.Before > 0 {
		q.Set("before", strconv.FormatInt(f.Before, 10))
	}
	if len(q) == 0 {
		return "/audit"
	}
	return "/audit?" + q.Encode()
}

func (h *Handler) auditPage(w http.ResponseWriter, r *http.Request) {
	form := parseAuditForm(r)
	entries, err := h.store.AuditLog(r.Context(), form.Before, auditPerPage+1, form.actions()...)
	if err != nil {
		h.serverError(w, err)
		return
	}
	var older int64
	if len(entries) > auditPerPage {
		entries = entries[:auditPerPage]
		older = entries[auditPerPage-1].ID
	}
	h.render(w, http.StatusOK, "audit", "", h.newPage(r, "Audit log", "settings", map[string]any{
		"Entries": entries, "Older": older, "Form": form, "Days": store.AuditRetentionDays,
	}))
}
