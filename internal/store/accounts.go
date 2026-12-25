package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Roles. Admins manage projects, alerts, Redis servers, settings and users.
// Members see telemetry and work on issues.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// ValidRole reports whether role is one Faultbox knows.
func ValidRole(role string) bool { return role == RoleAdmin || role == RoleMember }

// ErrLastAdmin is returned when a change would leave no admin.
var ErrLastAdmin = errors.New("there must be at least one admin")

// Users lists the dashboard users by email.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT `+userColumns+` FROM users u ORDER BY u.email COLLATE NOCASE`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UserByID returns a user and their password hash.
func (s *Store) UserByID(ctx context.Context, id int64) (User, string, error) {
	return s.user(ctx, `u.id = ?`, id)
}

// SetUserRole changes a user's role. It refuses to demote the last admin.
func (s *Store) SetUserRole(ctx context.Context, id int64, role string) error {
	if !ValidRole(role) {
		return invalid("Choose a role from the list.")
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if role != RoleAdmin {
			var others int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND id != ?`, id).Scan(&others); err != nil {
				return err
			}
			if others == 0 {
				return ErrLastAdmin
			}
		}
		return affectOne(tx.ExecContext(ctx, `UPDATE users SET role = ? WHERE id = ?`, role, id))
	})
}

// SetPassword replaces a user's password hash and ends every session and
// unfinished login of theirs except keepSession (0 for none).
func (s *Store) SetPassword(ctx context.Context, id int64, hash string, keepSession int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := affectOne(tx.ExecContext(ctx, `UPDATE users SET password_hash = ?, password_changed_at = ? WHERE id = ?`, hash, s.nowMs(), id)); err != nil {
			return err
		}
		return endSessions(ctx, tx, id, keepSession)
	})
}

// DeleteUserSessions logs a user out everywhere.
func (s *Store) DeleteUserSessions(ctx context.Context, userID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return endSessions(ctx, tx, userID, 0) })
}

func endSessions(ctx context.Context, tx *sql.Tx, userID, keep int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ?`, userID, keep); err != nil {
		return fmt.Errorf("end sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("end unfinished logins: %w", err)
	}
	return nil
}

// CountSessions returns how many unexpired sessions a user has.
func (s *Store) CountSessions(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE user_id = ? AND expires_at > ?`, userID, s.nowMs()).Scan(&n)
	return n, err
}

// SessionCounts returns how many unexpired sessions each user has. Users
// without any are left out.
func (s *Store) SessionCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT user_id, COUNT(*) FROM sessions WHERE expires_at > ? GROUP BY user_id`, s.nowMs())
	if err != nil {
		return nil, fmt.Errorf("count sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int{}
	for rows.Next() {
		var (
			id int64
			n  int
		)
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("count sessions: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

// ---- two-factor login ----

// SetPendingTOTP stores a sealed secret that is not in use until EnableTOTP.
// It returns ErrConflict when two-factor login is already on.
func (s *Store) SetPendingTOTP(ctx context.Context, userID int64, sealed []byte) error {
	err := affectOne(s.writer.ExecContext(ctx,
		`UPDATE users SET totp_secret = ?, totp_last_step = 0 WHERE id = ? AND totp_enabled_at IS NULL`, sealed, userID))
	if errors.Is(err, ErrNotFound) {
		return ErrConflict
	}
	return err
}

// TOTPSecret returns a user's sealed secret, nil if there is none, and
// whether it is in use.
func (s *Store) TOTPSecret(ctx context.Context, userID int64) (sealed []byte, enabled bool, err error) {
	err = s.reader.QueryRowContext(ctx, `SELECT totp_secret, totp_enabled_at IS NOT NULL FROM users WHERE id = ?`, userID).Scan(&sealed, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return sealed, enabled, err
}

// EnableTOTP turns on two-factor login with the pending secret, spends the
// code that proved it, stores the recovery codes and ends the user's other
// sessions, which never passed the second step.
func (s *Store) EnableTOTP(ctx context.Context, userID, step int64, recovery [][]byte, keepSession int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		err := affectOne(tx.ExecContext(ctx,
			`UPDATE users SET totp_enabled_at = ?, totp_last_step = ? WHERE id = ? AND totp_secret IS NOT NULL AND totp_enabled_at IS NULL`,
			s.nowMs(), step, userID))
		if errors.Is(err, ErrNotFound) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if err := replaceRecoveryCodes(ctx, tx, userID, recovery); err != nil {
			return err
		}
		return endSessions(ctx, tx, userID, keepSession)
	})
}

// DisableTOTP turns off two-factor login and forgets its secret and codes.
func (s *Store) DisableTOTP(ctx context.Context, userID int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := affectOne(tx.ExecContext(ctx,
			`UPDATE users SET totp_secret = NULL, totp_enabled_at = NULL, totp_last_step = 0 WHERE id = ?`, userID)); err != nil {
			return err
		}
		return replaceRecoveryCodes(ctx, tx, userID, nil)
	})
}

// SpendTOTPStep marks a code's time step as used. It returns false when that
// step or a later one was used before, so a code works only once.
func (s *Store) SpendTOTPStep(ctx context.Context, userID, step int64) (bool, error) {
	return changed(s.writer.ExecContext(ctx,
		`UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_enabled_at IS NOT NULL AND totp_last_step < ?`, step, userID, step))
}

// SpendRecoveryCode uses up a recovery code. It returns false if the user has
// no such code left.
func (s *Store) SpendRecoveryCode(ctx context.Context, userID int64, hash []byte) (bool, error) {
	return changed(s.writer.ExecContext(ctx, `DELETE FROM user_recovery_codes WHERE user_id = ? AND code_hash = ?`, userID, hash))
}

// ReplaceRecoveryCodes swaps a user's recovery codes for new ones.
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID int64, hashes [][]byte) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return replaceRecoveryCodes(ctx, tx, userID, hashes) })
}

func replaceRecoveryCodes(ctx context.Context, tx *sql.Tx, userID int64, hashes [][]byte) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_recovery_codes WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("delete recovery codes: %w", err)
	}
	for _, h := range hashes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_recovery_codes (user_id, code_hash) VALUES (?, ?)`, userID, h); err != nil {
			return fmt.Errorf("store recovery code: %w", err)
		}
	}
	return nil
}

// CountRecoveryCodes returns how many unused recovery codes a user has.
func (s *Store) CountRecoveryCodes(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// CreateLoginChallenge records a login that passed the password check and
// still needs a code. Expired ones are swept at the same time.
func (s *Store) CreateLoginChallenge(ctx context.Context, userID int64, tokenHash []byte, ttl time.Duration) error {
	now := s.now()
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM login_challenges WHERE expires_at <= ?`, now.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO login_challenges (token_hash, user_id, expires_at) VALUES (?, ?, ?)`,
			tokenHash, userID, now.Add(ttl).UnixMilli())
		return err
	})
}

// LoginChallengeUser returns the user an unexpired challenge belongs to.
func (s *Store) LoginChallengeUser(ctx context.Context, tokenHash []byte) (User, error) {
	u, _, err := s.user(ctx, `u.id = (SELECT user_id FROM login_challenges WHERE token_hash = ? AND expires_at > ?)`, tokenHash, s.nowMs())
	return u, err
}

// SpendLoginChallenge deletes a challenge. It returns false if it is gone,
// so one challenge can't start two sessions.
func (s *Store) SpendLoginChallenge(ctx context.Context, tokenHash []byte) (bool, error) {
	return changed(s.writer.ExecContext(ctx, `DELETE FROM login_challenges WHERE token_hash = ? AND expires_at > ?`, tokenHash, s.nowMs()))
}

// ---- audit log ----

// AuditRetentionDays is how long audit entries are kept, whatever the
// retention settings say.
const AuditRetentionDays = 365

// AuditEntry records one security-relevant action. It never holds secrets.
type AuditEntry struct {
	ID        int64
	CreatedAt time.Time
	UserID    int64  // 0 for the command line and unknown accounts
	UserEmail string // as it was at the time
	Action    string
	Target    string
	Detail    string
	IP        string
}

// AddAudit appends an entry to the audit log.
func (s *Store) AddAudit(ctx context.Context, e AuditEntry) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO audit_log (created_at, user_id, user_email, action, target, detail, ip) VALUES (?, NULLIF(?, 0), ?, ?, ?, ?, ?)`,
		s.nowMs(), e.UserID, e.UserEmail, e.Action, e.Target, e.Detail, e.IP)
	if err != nil {
		return fmt.Errorf("write audit entry: %w", err)
	}
	return nil
}

// AuditLog returns up to limit entries, newest first, older than the entry
// with ID before (0 for the newest). With actions it returns only those.
func (s *Store) AuditLog(ctx context.Context, before int64, limit int, actions ...string) ([]AuditEntry, error) {
	if before <= 0 {
		before = math.MaxInt64
	}
	where, args := "id < ?", []any{before}
	if len(actions) > 0 {
		where += " AND action IN (?" + strings.Repeat(", ?", len(actions)-1) + ")"
		for _, a := range actions {
			args = append(args, a)
		}
	}
	query := `SELECT id, created_at, COALESCE(user_id, 0), user_email, action, target, detail, ip FROM audit_log WHERE ` + where //nolint:gosec // G202: constant fragments, bound values
	query += ` ORDER BY id DESC LIMIT ?`
	rows, err := s.reader.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("read audit log: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEntry
	for rows.Next() {
		var (
			e  AuditEntry
			at int64
		)
		if err := rows.Scan(&e.ID, &at, &e.UserID, &e.UserEmail, &e.Action, &e.Target, &e.Detail, &e.IP); err != nil {
			return nil, err
		}
		e.CreatedAt = fromMs(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- helpers ----

// changed reports whether a write touched a row.
func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// affectOne turns a write that touched nothing into ErrNotFound.
func affectOne(res sql.Result, err error) error {
	ok, err := changed(res, err)
	if err == nil && !ok {
		return ErrNotFound
	}
	return err
}
