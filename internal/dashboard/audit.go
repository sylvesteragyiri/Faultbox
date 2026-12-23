package dashboard

import (
	"context"
	"net/http"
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

func (h *Handler) auditPage(w http.ResponseWriter, r *http.Request) {
	before, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if err != nil || before < 0 {
		before = 0
	}
	entries, err := h.store.AuditLog(r.Context(), before, auditPerPage+1)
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
		"Entries": entries, "Older": older, "Before": before, "Days": store.AuditRetentionDays,
	}))
}
