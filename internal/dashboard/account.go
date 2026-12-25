package dashboard

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/config"
	"github.com/sylvesteragyiri/faultbox/internal/qr"
	"github.com/sylvesteragyiri/faultbox/internal/store"
)

const tooManyAttempts = "Too many failed attempts. Wait 15 minutes and try again."

// requireAdmin lets only admins through. The role is read from the database
// with the session, so a change applies to the next request.
func (h *Handler) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u, _ := userFrom(r.Context()); !u.Admin() {
			h.errorPage(w, r, http.StatusForbidden, "Only admins can do this. Ask one to do it or to change your role.")
			return
		}
		next(w, r)
	}
}

// ---- account page ----

func (h *Handler) accountPage(w http.ResponseWriter, r *http.Request) {
	flash := map[string]string{
		"password": "Password changed. Your other browsers were logged out.",
		"mfa-off":  "Two-factor login is off.",
	}[r.URL.Query().Get("done")]
	h.renderAccount(w, r, http.StatusOK, flash, "", "")
}

// renderAccount shows the account page. section names the form errMsg is for.
func (h *Handler) renderAccount(w http.ResponseWriter, r *http.Request, status int, flash, section, errMsg string) {
	u, _ := userFrom(r.Context())
	sessions, err := h.store.CountSessions(r.Context(), u.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	codes, err := h.store.CountRecoveryCodes(r.Context(), u.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	pg := h.newPage(r, "Account", "account", map[string]any{
		"Sessions": sessions, "RecoveryCodes": codes, "MinPassword": config.MinPasswordLength,
		"Section": section, "Error": errMsg,
	})
	pg.Flash = flash
	h.render(w, status, "account", "", pg)
}

// confirmPassword checks the current password before a sensitive change, so
// that a browser left open isn't enough. It returns the message to show, or
// "" when the password is right.
func (h *Handler) confirmPassword(r *http.Request) (string, error) {
	u, _ := userFrom(r.Context())
	key := "confirm:" + strconv.FormatInt(u.ID, 10)
	if h.loginByID.Blocked(key) {
		return tooManyAttempts, nil
	}
	_, hash, err := h.store.UserByID(r.Context(), u.ID)
	if err != nil {
		return "", err
	}
	if !auth.CheckPassword(hash, r.PostFormValue("current_password")) {
		h.loginByID.Fail(key)
		return "Your current password isn't right.", nil
	}
	h.loginByID.Reset(key)
	return "", nil
}

// confirmed runs confirmPassword and shows its message in section's form.
// It returns false when it has written the response.
func (h *Handler) confirmed(w http.ResponseWriter, r *http.Request, section string) bool {
	msg, err := h.confirmPassword(r)
	if err != nil {
		h.serverError(w, err)
		return false
	}
	if msg != "" {
		h.renderAccount(w, r, http.StatusUnprocessableEntity, "", section, msg)
		return false
	}
	return true
}

func (h *Handler) accountPassword(w http.ResponseWriter, r *http.Request) {
	fail := func(msg string) { h.renderAccount(w, r, http.StatusUnprocessableEntity, "", "password", msg) }
	password := r.PostFormValue("password")
	switch {
	case len(password) < config.MinPasswordLength:
		fail("The new password must be at least " + strconv.Itoa(config.MinPasswordLength) + " characters.")
		return
	case password != r.PostFormValue("password_again"):
		fail("The new passwords don't match.")
		return
	case password == r.PostFormValue("current_password"):
		fail("Choose a password that is different from the current one.")
		return
	}
	if !h.confirmed(w, r, "password") {
		return
	}
	hash, err := auth.HashNewPassword(password, h.opts.BcryptCost)
	if errors.Is(err, auth.ErrPasswordTooLong) {
		fail("The new password must be at most 72 bytes.")
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	if err := h.store.SetPassword(r.Context(), h.userID(r), hash, h.sessionID(r)); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "password_changed", "", "")
	http.Redirect(w, r, "/account?done=password", http.StatusSeeOther)
}

// accountLogoutEverywhere ends every session of the user, this one included.
func (h *Handler) accountLogoutEverywhere(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteUserSessions(r.Context(), h.userID(r)); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "logout_everywhere", "", "")
	h.clearSessionCookie(w, r)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (h *Handler) sessionID(r *http.Request) int64 {
	s, _ := r.Context().Value(sessionKey).(store.Session)
	return s.ID
}

// ---- two-factor login ----

// mfaSetup makes a new secret and shows it. It isn't used until a code made
// from it is entered.
func (h *Handler) mfaSetup(w http.ResponseWriter, r *http.Request) {
	if !h.confirmed(w, r, "mfa") {
		return
	}
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		h.serverError(w, err)
		return
	}
	sealed, err := auth.Seal(h.opts.EncryptionKey, secret)
	if err != nil {
		h.serverError(w, err)
		return
	}
	switch err := h.store.SetPendingTOTP(r.Context(), h.userID(r), sealed); {
	case errors.Is(err, store.ErrConflict):
		h.renderAccount(w, r, http.StatusConflict, "", "mfa", "Two-factor login is already on.")
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	h.renderMFASetup(w, r, http.StatusOK, secret, "")
}

func (h *Handler) renderMFASetup(w http.ResponseWriter, r *http.Request, status int, secret []byte, errMsg string) {
	u, _ := userFrom(r.Context())
	link := auth.TOTPURL(secret, u.Email)
	code, err := qr.Encode(link)
	if err != nil {
		// Only a very long email address doesn't fit. The key still works.
		h.logger.Warn("two-factor QR code", "error", err)
	}
	h.render(w, status, "account_mfa", "", h.newPage(r, "Set up two-factor login", "account", map[string]any{
		"QR": code, "Key": auth.TOTPKey(secret), "URL": link, "Error": errMsg,
	}))
}

func (h *Handler) mfaEnable(w http.ResponseWriter, r *http.Request) {
	u, _ := userFrom(r.Context())
	sealed, enabled, err := h.store.TOTPSecret(r.Context(), u.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if enabled || sealed == nil {
		h.renderAccount(w, r, http.StatusConflict, "", "mfa", "Start the two-factor setup again.")
		return
	}
	secret, err := auth.Unseal(h.opts.EncryptionKey, sealed)
	if err != nil {
		h.serverError(w, err)
		return
	}
	step, ok := auth.CheckTOTP(secret, auth.NormalizeCode(r.PostFormValue("code")), time.Now())
	if !ok {
		h.renderMFASetup(w, r, http.StatusUnprocessableEntity, secret,
			"That code isn't right. Check that your phone's clock is correct and enter the current code.")
		return
	}
	codes, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		h.serverError(w, err)
		return
	}
	switch err := h.store.EnableTOTP(r.Context(), u.ID, step, hashes, h.sessionID(r)); {
	case errors.Is(err, store.ErrConflict):
		h.renderAccount(w, r, http.StatusConflict, "", "mfa", "Start the two-factor setup again.")
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	h.audit(r, "mfa_enabled", "", "")
	h.renderRecoveryCodes(w, r, codes, true)
}

// renderRecoveryCodes shows new codes. It is the only time they are shown.
func (h *Handler) renderRecoveryCodes(w http.ResponseWriter, r *http.Request, codes []string, enabled bool) {
	h.render(w, http.StatusOK, "account_codes", "", h.newPage(r, "Recovery codes", "account", map[string]any{
		"Codes": codes, "Enabled": enabled,
	}))
}

func (h *Handler) mfaNewCodes(w http.ResponseWriter, r *http.Request) {
	if u, _ := userFrom(r.Context()); !u.MFA {
		h.renderAccount(w, r, http.StatusConflict, "", "mfa", "Two-factor login is off.")
		return
	}
	if !h.confirmed(w, r, "mfa") {
		return
	}
	codes, hashes, err := auth.NewRecoveryCodes()
	if err != nil {
		h.serverError(w, err)
		return
	}
	if err := h.store.ReplaceRecoveryCodes(r.Context(), h.userID(r), hashes); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "recovery_codes_new", "", "")
	h.renderRecoveryCodes(w, r, codes, false)
}

func (h *Handler) mfaDisable(w http.ResponseWriter, r *http.Request) {
	u, _ := userFrom(r.Context())
	if !h.confirmed(w, r, "mfa") {
		return
	}
	if u.MFA {
		msg, err := h.checkSecondFactor(r, u, "mfa-off:"+strconv.FormatInt(u.ID, 10))
		if err != nil {
			h.serverError(w, err)
			return
		}
		if msg != "" {
			h.renderAccount(w, r, http.StatusUnprocessableEntity, "", "mfa", msg)
			return
		}
	}
	if err := h.store.DisableTOTP(r.Context(), u.ID); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "mfa_disabled", "", "")
	http.Redirect(w, r, "/account?done=mfa-off", http.StatusSeeOther)
}

// checkSecondFactor checks the submitted authenticator or recovery code and
// spends it. Failures are counted under key. It returns the message to show,
// or "" when the code is right.
func (h *Handler) checkSecondFactor(r *http.Request, u store.User, key string) (string, error) {
	if h.loginByID.Blocked(key) {
		return tooManyAttempts, nil
	}
	// Counted before the check, so parallel guesses can't slip past the limit.
	h.loginByID.Fail(key)
	ok, err := h.spendCode(r, u, auth.NormalizeCode(r.PostFormValue("code")))
	if err != nil {
		return "", err
	}
	if !ok {
		return "That code isn't right, or it was used already. Wait for the next one.", nil
	}
	h.loginByID.Reset(key)
	return "", nil
}

func (h *Handler) spendCode(r *http.Request, u store.User, code string) (bool, error) {
	ctx := r.Context()
	if !auth.IsTOTPCode(code) {
		ok, err := h.store.SpendRecoveryCode(ctx, u.ID, auth.HashRecoveryCode(code))
		if ok {
			h.auditAs(r, u, "recovery_code_used", "", "")
		}
		return ok, err
	}
	sealed, enabled, err := h.store.TOTPSecret(ctx, u.ID)
	if err != nil || !enabled {
		return false, err
	}
	secret, err := auth.Unseal(h.opts.EncryptionKey, sealed)
	if err != nil {
		return false, err
	}
	step, ok := auth.CheckTOTP(secret, code, time.Now())
	if !ok {
		return false, nil
	}
	return h.store.SpendTOTPStep(ctx, u.ID, step)
}

// ---- second step of a login ----

const (
	challengeCookie = "faultbox_challenge"
	challengeTTL    = 5 * time.Minute
)

func (h *Handler) setChallengeCookie(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // G124: Secure is conditional on HTTPS (secureCookies)
		Name: challengeCookie, Value: token, Path: "/login", MaxAge: maxAge,
		HttpOnly: true, Secure: h.secureCookies(r), SameSite: http.SameSiteLaxMode,
	})
}

// challenge returns the user who passed the password check in this browser.
// It sends the visitor back to the login page and returns false if there is
// none, for example because it expired.
func (h *Handler) challenge(w http.ResponseWriter, r *http.Request) (store.User, []byte, bool) {
	if c, err := r.Cookie(challengeCookie); err == nil && c.Value != "" {
		hash := auth.HashToken(c.Value)
		u, err := h.store.LoginChallengeUser(r.Context(), hash)
		if err == nil {
			return u, hash, true
		}
		if !errors.Is(err, store.ErrNotFound) {
			h.serverError(w, err)
			return store.User{}, nil, false
		}
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
	return store.User{}, nil, false
}

func (h *Handler) loginCodePage(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.challenge(w, r); ok {
		h.renderLoginCode(w, r, http.StatusOK, "")
	}
}

func (h *Handler) renderLoginCode(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	h.render(w, status, "login_code", "", h.newPage(r, "Enter your code", "", map[string]any{
		"Error": errMsg, "Next": safeNext(r.FormValue("next")),
	}))
}

func (h *Handler) loginCode(w http.ResponseWriter, r *http.Request) {
	u, challenge, ok := h.challenge(w, r)
	if !ok {
		return
	}
	ipKey := "ip:" + h.clientIP(r)
	if h.loginByIP.Blocked(ipKey) {
		h.renderLoginCode(w, r, http.StatusTooManyRequests, tooManyAttempts)
		return
	}
	msg, err := h.checkSecondFactor(r, u, "code:"+h.loginKey(r, u.Email))
	if err != nil {
		h.serverError(w, err)
		return
	}
	if msg != "" {
		h.loginByIP.Fail(ipKey)
		status := http.StatusUnauthorized
		if msg == tooManyAttempts {
			status = http.StatusTooManyRequests
		} else {
			h.auditAs(r, u, "login_failed", "", "wrong two-factor code")
		}
		h.renderLoginCode(w, r, status, msg)
		return
	}
	spent, err := h.store.SpendLoginChallenge(r.Context(), challenge)
	if err != nil {
		h.serverError(w, err)
		return
	}
	if !spent {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	h.setChallengeCookie(w, r, "", -1)
	h.startSession(w, r, u)
}

// ---- users ----

func (h *Handler) usersPage(w http.ResponseWriter, r *http.Request) {
	flash := map[string]string{
		"role":     "Role changed.",
		"sessions": "The user was logged out everywhere.",
	}[r.URL.Query().Get("done")]
	h.renderUsers(w, r, http.StatusOK, flash, "")
}

func (h *Handler) renderUsers(w http.ResponseWriter, r *http.Request, status int, flash, errMsg string) {
	users, err := h.store.Users(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	sessions, err := h.store.SessionCounts(r.Context())
	if err != nil {
		h.serverError(w, err)
		return
	}
	admins, withoutMFA := 0, 0
	for _, u := range users {
		if u.Admin() {
			admins++
		}
		if !u.MFA {
			withoutMFA++
		}
	}
	pg := h.newPage(r, "Users", "settings", map[string]any{
		"Users": users, "Sessions": sessions, "Admins": admins, "WithoutMFA": withoutMFA, "Error": errMsg,
	})
	pg.Flash = flash
	h.render(w, status, "users", "", pg)
}

func (h *Handler) loadUser(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		h.notFound(w, r)
		return store.User{}, false
	}
	u, _, err := h.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return store.User{}, false
	}
	if err != nil {
		h.serverError(w, err)
		return store.User{}, false
	}
	return u, true
}

func (h *Handler) userSetRole(w http.ResponseWriter, r *http.Request) {
	u, ok := h.loadUser(w, r)
	if !ok {
		return
	}
	role := r.PostFormValue("role")
	err := h.store.SetUserRole(r.Context(), u.ID, role)
	if msg, ok := validationMessage(err); ok {
		h.renderUsers(w, r, http.StatusUnprocessableEntity, "", msg)
		return
	}
	switch {
	case errors.Is(err, store.ErrLastAdmin):
		h.renderUsers(w, r, http.StatusConflict, "", "Faultbox needs at least one admin. Make someone else an admin first.")
		return
	case err != nil:
		h.serverError(w, err)
		return
	}
	if role != u.Role {
		h.audit(r, "role_changed", u.Email, u.Role+" to "+role)
	}
	if u.ID == h.userID(r) && role != store.RoleAdmin {
		http.Redirect(w, r, "/", http.StatusSeeOther) // no longer allowed on the Users page
		return
	}
	http.Redirect(w, r, "/users?done=role", http.StatusSeeOther)
}

func (h *Handler) userLogoutEverywhere(w http.ResponseWriter, r *http.Request) {
	u, ok := h.loadUser(w, r)
	if !ok {
		return
	}
	if err := h.store.DeleteUserSessions(r.Context(), u.ID); err != nil {
		h.serverError(w, err)
		return
	}
	h.audit(r, "user_sessions_closed", u.Email, "")
	http.Redirect(w, r, "/users?done=sessions", http.StatusSeeOther)
}
