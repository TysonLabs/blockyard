package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"time"
)

// Session lifetimes. A session ends at its absolute expiry, or when it has
// not been used for SessionIdle, whichever comes first.
const (
	SessionLifetime = 30 * 24 * time.Hour
	SessionIdle     = 7 * 24 * time.Hour
	// sessionTouchEvery bounds how often a request writes last_seen_at.
	sessionTouchEvery = time.Minute
)

// Session is a signed-in browser. TokenHash identifies the row; the cookie
// value itself is never stored.
type Session struct {
	TokenHash []byte
	UserID    int64
	CSRFToken string
	CreatedAt int64
	ExpiresAt int64
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken is the stored form of a session cookie value.
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// CreateSession signs userID in with the password hash that was just verified
// and returns the cookie value. It refuses a disabled or missing account, or
// an account whose password changed since verification, inside the same
// transaction as the insert. A sign-in that races a disable or password reset
// therefore cannot leave a session behind.
func (s *Store) CreateSession(ctx context.Context, userID int64, verifiedHash string) (token string, sess *Session, err error) {
	token, err = randomToken()
	if err != nil {
		return "", nil, err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", nil, err
	}
	now := s.now()
	sess = &Session{
		TokenHash: HashToken(token),
		UserID:    userID,
		CSRFToken: csrf,
		CreatedAt: now.UnixMilli(),
		ExpiresAt: now.Add(SessionLifetime).UnixMilli(),
	}
	err = s.tx(ctx, func(tx *sql.Tx) error {
		var disabled int
		var username, currentHash string
		if err := tx.QueryRowContext(ctx, "SELECT disabled, username, password_hash FROM users WHERE id = ?", userID).
			Scan(&disabled, &username, &currentHash); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if disabled != 0 || verifiedHash == "" || currentHash != verifiedHash {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)",
			sess.TokenHash, userID, csrf, sess.CreatedAt, sess.CreatedAt, sess.ExpiresAt); err != nil {
			return err
		}
		return audit(ctx, tx, sess.CreatedAt, Actor{ID: userID, Name: username}, "session.login", username, "")
	})
	if err != nil {
		return "", nil, err
	}
	return token, sess, nil
}

// SessionUser resolves a cookie value to its session and account. It returns
// ErrNotFound for an unknown, expired or idle session and for a disabled
// account, so a disable takes effect on the next request.
func (s *Store) SessionUser(ctx context.Context, token string) (*Session, *User, error) {
	if token == "" {
		return nil, nil, ErrNotFound
	}
	hash := HashToken(token)
	now := s.now()
	var sess Session
	var lastSeen int64
	err := s.db.QueryRowContext(ctx,
		"SELECT user_id, csrf_token, created_at, last_seen_at, expires_at FROM sessions WHERE token_hash = ?", hash).
		Scan(&sess.UserID, &sess.CSRFToken, &sess.CreatedAt, &lastSeen, &sess.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	sess.TokenHash = hash
	nowMs := now.UnixMilli()
	if nowMs >= sess.ExpiresAt || nowMs-lastSeen >= SessionIdle.Milliseconds() {
		// Best effort: the row is dead either way.
		s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", hash)
		return nil, nil, ErrNotFound
	}
	u, err := s.UserByID(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u.Disabled {
		return nil, nil, ErrNotFound
	}
	if nowMs-lastSeen >= sessionTouchEvery.Milliseconds() {
		// Best effort: a missed touch only shortens the idle window.
		s.db.ExecContext(ctx, "UPDATE sessions SET last_seen_at = ? WHERE token_hash = ?", nowMs, hash)
	}
	return &sess, u, nil
}

// DeleteSession signs one browser out.
func (s *Store) DeleteSession(ctx context.Context, actor Actor, tokenHash []byte) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil
		}
		return audit(ctx, tx, s.nowMillis(), actor, "session.logout", actor.Name, "")
	})
}

// PruneSessions deletes expired and idle sessions and returns how many.
func (s *Store) PruneSessions(ctx context.Context) (int64, error) {
	now := s.nowMillis()
	res, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ? OR last_seen_at <= ?",
		now, now-SessionIdle.Milliseconds())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
