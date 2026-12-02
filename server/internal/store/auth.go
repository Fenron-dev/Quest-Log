package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// User is an account that can sign in.
type User struct {
	ID           string
	Username     string
	PasswordHash string
	Disabled     bool
}

// CreateUser adds a user. Usernames are unique regardless of case.
func (db *DB) CreateUser(ctx context.Context, id, username, passwordHash string) error {
	_, err := db.pool.Exec(ctx,
		`INSERT INTO users (id, username, password_hash) VALUES ($1, $2, $3)`,
		id, username, passwordHash)
	if isUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

// UserByUsername finds a user regardless of case.
func (db *DB) UserByUsername(ctx context.Context, username string) (User, error) {
	var u User
	err := db.pool.QueryRow(ctx,
		`SELECT id::text, username, password_hash, disabled_at IS NOT NULL
		   FROM users WHERE lower(username) = lower($1)`,
		username).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Disabled)
	return u, notFound(err)
}

// SetPassword replaces a user's password and signs out all their sessions.
// It returns the user's ID.
func (db *DB) SetPassword(ctx context.Context, username, passwordHash string, now time.Time) (string, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id string
	err = tx.QueryRow(ctx,
		`UPDATE users SET password_hash = $2, updated_at = $3
		  WHERE lower(username) = lower($1) RETURNING id::text`,
		username, passwordHash, now).Scan(&id)
	if err != nil {
		return "", notFound(err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE sessions SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL`,
		id, now); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

// NewSession is a session to store; tokens are only kept as hashes.
type NewSession struct {
	ID             string
	UserID         string
	Device         string
	AccessHash     []byte
	AccessExpires  time.Time
	RefreshHash    []byte
	RefreshExpires time.Time
	Now            time.Time
}

// CreateSession stores a new session.
func (db *DB) CreateSession(ctx context.Context, s NewSession) error {
	_, err := db.pool.Exec(ctx,
		`INSERT INTO sessions (id, user_id, device, access_hash, access_expires_at,
		                       refresh_hash, refresh_expires_at, created_at, last_used_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)`,
		s.ID, s.UserID, s.Device, s.AccessHash, s.AccessExpires, s.RefreshHash, s.RefreshExpires, s.Now)
	return err
}

// SessionInfo identifies the user behind a token.
type SessionInfo struct {
	SessionID string
	UserID    string
	Username  string
}

// SessionByAccess finds the live session an access token belongs to.
func (db *DB) SessionByAccess(ctx context.Context, accessHash []byte, now time.Time) (SessionInfo, error) {
	var s SessionInfo
	err := db.pool.QueryRow(ctx,
		`SELECT s.id::text, u.id::text, u.username
		   FROM sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.access_hash = $1 AND s.revoked_at IS NULL
		    AND s.access_expires_at > $2 AND u.disabled_at IS NULL`,
		accessHash, now).Scan(&s.SessionID, &s.UserID, &s.Username)
	return s, notFound(err)
}

// Rotation exchanges a refresh token for a new token pair.
type Rotation struct {
	OldRefreshHash []byte
	AccessHash     []byte
	AccessExpires  time.Time
	RefreshHash    []byte
	RefreshExpires time.Time
	Now            time.Time
}

// Rotate swaps the tokens of the session that holds OldRefreshHash. If the
// hash is one that was already exchanged, the session is revoked and
// ErrTokenReused is returned together with the user ID; a stolen refresh
// token then ends the session for both the thief and the owner.
func (db *DB) Rotate(ctx context.Context, r Rotation) (SessionInfo, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return SessionInfo{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var s SessionInfo
	err = tx.QueryRow(ctx,
		`SELECT s.id::text, u.id::text, u.username
		   FROM sessions s JOIN users u ON u.id = s.user_id
		  WHERE s.refresh_hash = $1 AND s.revoked_at IS NULL
		    AND s.refresh_expires_at > $2 AND u.disabled_at IS NULL
		    FOR UPDATE OF s`,
		r.OldRefreshHash, r.Now).Scan(&s.SessionID, &s.UserID, &s.Username)
	switch {
	case err == nil:
		if _, err := tx.Exec(ctx,
			`UPDATE sessions
			    SET access_hash = $2, access_expires_at = $3,
			        refresh_hash = $4, refresh_expires_at = $5,
			        previous_refresh_hash = $6, last_used_at = $7
			  WHERE id = $1`,
			s.SessionID, r.AccessHash, r.AccessExpires, r.RefreshHash, r.RefreshExpires,
			r.OldRefreshHash, r.Now); err != nil {
			return SessionInfo{}, err
		}
		return s, tx.Commit(ctx)
	case !errors.Is(err, pgx.ErrNoRows):
		return SessionInfo{}, err
	}

	var userID string
	err = tx.QueryRow(ctx,
		`UPDATE sessions SET revoked_at = $2
		  WHERE previous_refresh_hash = $1 AND revoked_at IS NULL
		  RETURNING user_id::text`,
		r.OldRefreshHash, r.Now).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionInfo{}, ErrNotFound
	}
	if err != nil {
		return SessionInfo{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SessionInfo{}, err
	}
	return SessionInfo{UserID: userID}, ErrTokenReused
}

// RevokeSession ends one session.
func (db *DB) RevokeSession(ctx context.Context, sessionID string, now time.Time) error {
	_, err := db.pool.Exec(ctx,
		`UPDATE sessions SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`,
		sessionID, now)
	return err
}

// Audit records an action. userID may be empty when no user is known.
func (db *DB) Audit(ctx context.Context, userID, action string, success bool) error {
	var uid any
	if userID != "" {
		uid = userID
	}
	_, err := db.pool.Exec(ctx,
		`INSERT INTO audit_log (user_id, action, success) VALUES ($1, $2, $3)`,
		uid, action, success)
	return err
}

// Cleanup removes sessions that ended more than 30 days ago and audit
// entries older than one year.
func (db *DB) Cleanup(ctx context.Context, now time.Time) error {
	cutoff := now.AddDate(0, 0, -30)
	if _, err := db.pool.Exec(ctx,
		`DELETE FROM sessions WHERE refresh_expires_at < $1 OR revoked_at < $1`,
		cutoff); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM audit_log WHERE at < $1`, now.AddDate(-1, 0, 0))
	return err
}
