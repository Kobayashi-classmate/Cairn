// SPDX-License-Identifier: AGPL-3.0-only

package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// Session cookie settings.
const (
	// CookieName uses the __Host- prefix: Secure, Path=/ and no Domain are
	// enforced by the browser, so no subdomain can set or read it. The
	// browser still sends it to every port of the host, a website on the
	// same host name included, so it never signs anyone in by itself: every
	// use of a session also takes the session key (see CreateSession).
	CookieName    = "__Host-cairn_session"
	tokenBytes    = 32
	touchInterval = time.Minute // throttle last_seen_at writes
)

// Lifetimes are how long sessions and their re-authentications last. They
// are settings of the panel (internal/secset), changeable while it runs:
// every function here that starts, checks, counts or lists sessions takes
// the current ones from its caller, so that a change applies at once to
// the sessions that exist (within what each was given when it started).
// The zero value ends every session not used within the second: it is a
// mistake, never a default.
type Lifetimes struct {
	// Idle: a session ends once it was not used for longer than this.
	Idle time.Duration
	// Absolute: a session ends this long after it started, however busy
	// it is, and never later than the end it was given at sign-in (a
	// longer setting does not extend a session that exists).
	Absolute time.Duration
	// StepUp: how long a re-authentication lasts. It is fixed when the
	// re-authentication is granted.
	StepUp time.Duration
}

// since returns the earliest start and the earliest last use a session
// may have at now to be live. Whole seconds, as the table keeps them: the
// checks in Go and in SQL agree to the second.
func (lt Lifetimes) since(now time.Time) (created, seen int64) {
	return now.Unix() - int64(lt.Absolute/time.Second), now.Unix() - int64(lt.Idle/time.Second)
}

// live reports whether s is live at now: before the end it was given at
// sign-in, within the absolute timeout of its start, and used within the
// idle timeout. liveSQL is the same condition as a filter, with the
// arguments liveArgs gives.
func (lt Lifetimes) live(s *Session, now time.Time) bool {
	created, seen := lt.since(now)
	return s.ExpiresAt >= now.Unix() && s.CreatedAt >= created && s.LastSeenAt >= seen
}

const liveSQL = `expires_at >= ? AND created_at >= ? AND last_seen_at >= ?`

func (lt Lifetimes) liveArgs(now time.Time) []any {
	created, seen := lt.since(now)
	return []any{now.Unix(), created, seen}
}

// ErrSessionInvalid covers unknown, expired and idle-timed-out sessions,
// and a session key (or ticket) that is not the session's.
var ErrSessionInvalid = errors.New("auth: session invalid")

// Session is a signed-in browser.
type Session struct {
	ID            string `json:"id"` // hash of the token; the token itself is never stored
	UserID        int64  `json:"-"`
	CreatedAt     int64  `json:"createdAt"`
	LastSeenAt    int64  `json:"lastSeenAt"`
	ExpiresAt     int64  `json:"-"`
	ElevatedUntil int64  `json:"-"`
	Remote        string `json:"remote"`
	UserAgent     string `json:"userAgent"`
	Current       bool   `json:"current"`
	keyHash       string // hash of the session key
}

// Elevated reports whether a step-up re-authentication is still valid.
func (s *Session) Elevated(now time.Time) bool { return s.ElevatedUntil > now.Unix() }

// SessionID returns the stored identifier of a cookie token.
func SessionID(token string) string { return hashToken(token) }

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// sameHash compares two stored hashes in constant time. An empty hash (a
// row from before the value existed) matches nothing.
func sameHash(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// CreateSession starts a session and returns its two halves: the cookie
// token and the session key. The key goes to the page once, in the answer
// to the sign-in, and comes back in a request header; only its hash is
// stored. The cookie reaches whatever answers on the panel's host name, on
// any port; the key reaches the panel only.
//
// The session ends lt.Absolute after now at the latest: its end is stored,
// and a later, longer setting does not move it.
func CreateSession(ctx context.Context, q queryer, lt Lifetimes, userID int64, remote, userAgent string) (token, key string, err error) {
	if token, err = RandomToken(tokenBytes); err != nil {
		return "", "", err
	}
	if key, err = RandomToken(tokenBytes); err != nil {
		return "", "", err
	}
	now := time.Now()
	if len(userAgent) > 256 {
		userAgent = userAgent[:256]
	}
	_, err = q.ExecContext(ctx,
		`INSERT INTO sessions(id, key_hash, user_id, created_at, last_seen_at, expires_at, remote_addr, user_agent)
		 VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		hashToken(token), hashToken(key), userID, now.Unix(), now.Unix(), now.Add(lt.Absolute).Unix(), remote, userAgent)
	if err != nil {
		return "", "", err
	}
	return token, key, nil
}

const sessionColumns = `id, user_id, created_at, last_seen_at, expires_at, elevated_until, remote_addr, user_agent, key_hash`

func scanSession(row scanner) (*Session, error) {
	var s Session
	err := row.Scan(&s.ID, &s.UserID, &s.CreatedAt, &s.LastSeenAt, &s.ExpiresAt, &s.ElevatedUntil, &s.Remote, &s.UserAgent, &s.keyHash)
	return &s, err
}

// LookupSession validates a cookie token together with the session key and
// returns the session and user. Without the right key the cookie is worth
// nothing, and the attempt leaves the session as it was. Idle and absolute
// timeouts (lt) are enforced here; expired rows are deleted.
func LookupSession(ctx context.Context, q queryer, lt Lifetimes, token, key string) (*Session, *User, error) {
	if token == "" || len(token) > 128 || key == "" || len(key) > 128 {
		return nil, nil, ErrSessionInvalid
	}
	keyHash := hashToken(key)
	return liveSession(ctx, q, lt, hashToken(token), func(s *Session) bool { return sameHash(s.keyHash, keyHash) })
}

// liveSession returns the session with this ID and its user when proof
// accepts it, enforcing the timeouts.
func liveSession(ctx context.Context, q queryer, lt Lifetimes, id string, proof func(*Session) bool) (*Session, *User, error) {
	s, err := scanSession(q.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	if !proof(s) {
		return nil, nil, ErrSessionInvalid
	}
	now := time.Now()
	if !lt.live(s, now) {
		_, _ = q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
		return nil, nil, ErrSessionInvalid
	}
	u, err := UserByID(ctx, q, s.UserID)
	if err != nil || u.Disabled {
		return nil, nil, ErrSessionInvalid
	}
	if now.Sub(time.Unix(s.LastSeenAt, 0)) > touchInterval {
		if _, err := q.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ?`, now.Unix(), id); err == nil {
			s.LastSeenAt = now.Unix()
		}
	}
	return s, u, nil
}

// Elevate opens the step-up window of a session for lt.StepUp and returns
// its end. The end is stored: a later change of the setting does not move
// it.
func Elevate(ctx context.Context, q queryer, lt Lifetimes, sessionID string) (int64, error) {
	until := time.Now().Add(lt.StepUp).Unix()
	_, err := q.ExecContext(ctx, `UPDATE sessions SET elevated_until = ? WHERE id = ?`, until, sessionID)
	return until, err
}

// ListSessions returns a user's live sessions, newest activity first, marking
// the one identified by currentID.
func ListSessions(ctx context.Context, q queryer, lt Lifetimes, userID int64, currentID string) ([]*Session, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+sessionColumns+` FROM sessions WHERE user_id = ? AND `+liveSQL+`
		 ORDER BY last_seen_at DESC`, append([]any{userID}, lt.liveArgs(time.Now())...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		s, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		s.Current = s.ID == currentID
		out = append(out, s)
	}
	return out, rows.Err()
}

// DeleteSession signs a browser out by cookie token.
func DeleteSession(ctx context.Context, q queryer, token string) error {
	_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, hashToken(token))
	return err
}

// DeleteSessionByID revokes one of the user's own sessions. It reports
// whether a session was removed; other users' sessions are never touched.
func DeleteSessionByID(ctx context.Context, q queryer, userID int64, id string) (bool, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteOtherSessions signs a user out everywhere except keepID. keepID
// must name a session: an empty one (an API token's request has none)
// would sign the user out everywhere.
func DeleteOtherSessions(ctx context.Context, q queryer, userID int64, keepID string) (int64, error) {
	if keepID == "" {
		return 0, errors.New("auth: no session to keep")
	}
	res, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id != ?`, userID, keepID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DeleteUserSessions signs a user out everywhere.
func DeleteUserSessions(ctx context.Context, q queryer, userID int64) error {
	_, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID)
	return err
}

// PurgeExpired removes stale sessions (those LookupSession would refuse
// with lt; their tickets go with them), spent tickets' leftovers, MFA
// challenges and quiet throttle counters.
func PurgeExpired(ctx context.Context, q queryer, lt Lifetimes) error {
	now := time.Now()
	if _, err := q.ExecContext(ctx, `DELETE FROM sessions WHERE NOT (`+liveSQL+`)`, lt.liveArgs(now)...); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM session_tickets WHERE expires_at < ?`, now.Unix()); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM mfa_challenges WHERE expires_at < ?`, now.Unix()); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM known_devices WHERE expires_at < ?`, now.Unix()); err != nil {
		return err
	}
	return purgeFailures(ctx, q, now)
}

// SessionAlive reports whether a session still exists and has timed out
// neither absolutely nor idle, as LookupSession would find it. Things a
// session opened (terminals) end with it.
func SessionAlive(ctx context.Context, q queryer, lt Lifetimes, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM sessions WHERE id = ? AND `+liveSQL,
		append([]any{id}, lt.liveArgs(time.Now())...)...).Scan(&n)
	return n > 0, err
}

// SessionExpiresAt returns the end a session was given at sign-in (Unix
// seconds): it lives no longer, whatever the lifetimes become. An unknown
// session is ErrSessionInvalid.
func SessionExpiresAt(ctx context.Context, q queryer, id string) (int64, error) {
	var end int64
	err := q.QueryRowContext(ctx, `SELECT expires_at FROM sessions WHERE id = ?`, id).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrSessionInvalid
	}
	return end, err
}

// TouchSession counts use of a live session made outside API requests
// (typing in a terminal) as activity, so it does not time out idle
// meanwhile. A session already timed out stays so.
func TouchSession(ctx context.Context, q queryer, lt Lifetimes, id string) error {
	now := time.Now()
	_, err := q.ExecContext(ctx, `UPDATE sessions SET last_seen_at = ? WHERE id = ? AND `+liveSQL,
		append([]any{now.Unix(), id}, lt.liveArgs(now)...)...)
	return err
}
