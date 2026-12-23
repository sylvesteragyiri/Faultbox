package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// User is a dashboard user.
type User struct {
	ID                int64
	Email             string
	Role              string // RoleAdmin or RoleMember
	MFA               bool   // two-factor login is on
	CreatedAt         time.Time
	LastLoginAt       time.Time
	PasswordChangedAt time.Time // zero if never changed
}

// Admin reports whether the user may manage Faultbox.
func (u User) Admin() bool { return u.Role == RoleAdmin }

const userColumns = `u.id, u.email, u.role, u.totp_enabled_at IS NOT NULL, u.created_at, u.last_login_at, u.password_changed_at`

// scanUser reads userColumns, then any extra columns.
func scanUser(scan func(...any) error, extra ...any) (User, error) {
	var (
		u                  User
		created            int64
		lastLogin, changed sql.NullInt64
	)
	err := scan(append([]any{&u.ID, &u.Email, &u.Role, &u.MFA, &created, &lastLogin, &changed}, extra...)...)
	u.CreatedAt, u.LastLoginAt, u.PasswordChangedAt = fromMs(created), fromNullMs(lastLogin), fromNullMs(changed)
	return u, err
}

func (s *Store) user(ctx context.Context, where string, args ...any) (User, string, error) {
	var hash string
	u, err := scanUser(s.reader.QueryRowContext(ctx, `SELECT `+userColumns+`, u.password_hash FROM users u WHERE `+where, args...).Scan, &hash) //nolint:gosec // G202: where is a constant
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, "", ErrNotFound
	}
	if err != nil {
		return User{}, "", err
	}
	return u, hash, nil
}

// Session is a logged-in dashboard session.
type Session struct {
	ID         int64
	UserID     int64
	ExpiresAt  time.Time
	LastSeenAt time.Time
}

// CreateUser adds a dashboard user. Emails are unique, ignoring case.
func (s *Store) CreateUser(ctx context.Context, email, passwordHash, role string) (User, error) {
	if !ValidRole(role) {
		return User{}, invalid("The role must be admin or member.")
	}
	email = strings.TrimSpace(email)
	now := s.nowMs()
	res, err := s.writer.ExecContext(ctx,
		`INSERT INTO users (email, password_hash, role, created_at) VALUES (?, ?, ?, ?)`, email, passwordHash, role, now)
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, ErrConflict
		}
		return User{}, fmt.Errorf("create user: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	return User{ID: id, Email: email, Role: role, CreatedAt: fromMs(now)}, nil
}

// CountUsers returns the number of dashboard users.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

// UserByEmail returns a user and their password hash.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, string, error) {
	return s.user(ctx, `u.email = ?`, strings.TrimSpace(email))
}

// CreateSession starts a session for a user and records the login time.
// Expired sessions are swept at the same time.
func (s *Store) CreateSession(ctx context.Context, userID int64, tokenHash []byte, ttl time.Duration) (Session, error) {
	now := s.now()
	nowMs := now.UnixMilli()
	expires := now.Add(ttl).UnixMilli()
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, nowMs); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO sessions (user_id, token_hash, expires_at, last_seen_at, created_at) VALUES (?, ?, ?, ?, ?)`,
			userID, tokenHash, expires, nowMs, nowMs)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, nowMs, userID)
		return err
	})
	if err != nil {
		return Session{}, fmt.Errorf("create session: %w", err)
	}
	return Session{ID: id, UserID: userID, ExpiresAt: fromMs(expires), LastSeenAt: fromMs(nowMs)}, nil
}

// SessionUser resolves a session token hash to its unexpired session and user.
func (s *Store) SessionUser(ctx context.Context, tokenHash []byte) (Session, User, error) {
	var (
		sess              Session
		expires, lastSeen int64
	)
	u, err := scanUser(s.reader.QueryRowContext(ctx,
		`SELECT `+userColumns+`, s.id, s.expires_at, s.last_seen_at
		   FROM sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.token_hash = ? AND s.expires_at > ?`,
		tokenHash, s.nowMs(),
	).Scan, &sess.ID, &expires, &lastSeen)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, User{}, ErrNotFound
	}
	if err != nil {
		return Session{}, User{}, err
	}
	sess.UserID, sess.ExpiresAt, sess.LastSeenAt = u.ID, fromMs(expires), fromMs(lastSeen)
	return sess, u, nil
}

// ExtendSession slides a session's expiry forward after activity.
func (s *Store) ExtendSession(ctx context.Context, id int64, ttl time.Duration) error {
	now := s.now()
	return s.execOne(ctx, `UPDATE sessions SET expires_at = ?, last_seen_at = ? WHERE id = ?`,
		now.Add(ttl).UnixMilli(), now.UnixMilli(), id)
}

// DeleteSession ends a session (logout). Missing sessions are not an error.
func (s *Store) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.writer.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}
