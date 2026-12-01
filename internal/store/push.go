package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// pushSchema stores the server's VAPID key pair and each browser's Web Push
// subscription. Both live in boardDB so every account shares one VAPID key
// pair and a shared browser switching accounts moves its endpoint cleanly.
const pushSchema = `
CREATE TABLE IF NOT EXISTS push_vapid (
	id          INTEGER PRIMARY KEY CHECK (id = 1),
	public_key  TEXT NOT NULL,
	private_key TEXT NOT NULL,
	created_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS push_subscriptions (
	user_id    INTEGER NOT NULL,
	endpoint   TEXT NOT NULL UNIQUE,
	p256dh     TEXT NOT NULL,
	auth       TEXT NOT NULL,
	user_agent TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_ok_at INTEGER
);
CREATE INDEX IF NOT EXISTS push_subscriptions_user ON push_subscriptions(user_id);
`

// VAPIDKeys holds the server's P-256 VAPID key pair (base64url, unpadded).
type VAPIDKeys struct {
	Public  string
	Private string
}

// VAPID returns the stored VAPID key pair, or zero values if none is saved yet.
func (s *Store) VAPID(ctx context.Context) (VAPIDKeys, error) {
	var k VAPIDKeys
	err := s.boardDB().QueryRowContext(ctx, `SELECT public_key, private_key FROM push_vapid WHERE id=1`).Scan(&k.Public, &k.Private)
	if errors.Is(err, sql.ErrNoRows) {
		return VAPIDKeys{}, nil
	}
	return k, err
}

// SaveVAPID persists k when no VAPID key pair is stored yet, and returns the
// stored pair so concurrent first-time callers agree on one pair.
func (s *Store) SaveVAPID(ctx context.Context, k VAPIDKeys, now time.Time) (VAPIDKeys, error) {
	if now.IsZero() {
		now = time.Now()
	}
	if _, err := s.boardDB().ExecContext(ctx,
		`INSERT OR IGNORE INTO push_vapid(id, public_key, private_key, created_at) VALUES(1, ?, ?, ?)`,
		k.Public, k.Private, now.Unix()); err != nil {
		return VAPIDKeys{}, err
	}
	return s.VAPID(ctx)
}

// PushSubscription is one browser endpoint registered for Web Push.
type PushSubscription struct {
	UserID    int64
	Endpoint  string
	P256dh    string
	Auth      string
	UserAgent string
	CreatedAt time.Time
	LastOKAt  time.Time
}

// MaxPushSubscriptionsPerUser caps how many browser endpoints one user can
// keep registered. Saving past the cap evicts the least recently OK/created
// subscriptions so the new one fits.
const MaxPushSubscriptionsPerUser = 20

// UpsertPushSubscription stores or updates a subscription. If another user
// previously owned the same endpoint (a shared browser after a sign-in switch),
// ownership moves to sub.UserID. When a user exceeds MaxPushSubscriptionsPerUser,
// the least recently OK/created subscriptions are deleted so the new one fits.
func (s *Store) UpsertPushSubscription(ctx context.Context, sub PushSubscription) error {
	now := sub.CreatedAt
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := s.boardDB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO push_subscriptions(user_id, endpoint, p256dh, auth, user_agent, created_at)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(endpoint) DO UPDATE SET
			user_id    = excluded.user_id,
			p256dh     = excluded.p256dh,
			auth       = excluded.auth,
			user_agent = excluded.user_agent,
			created_at = CASE WHEN user_id != excluded.user_id THEN excluded.created_at ELSE created_at END,
			last_ok_at = CASE WHEN user_id != excluded.user_id THEN NULL ELSE last_ok_at END`,
		sub.UserID, sub.Endpoint, sub.P256dh, sub.Auth, sub.UserAgent, now.Unix()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM push_subscriptions
		WHERE user_id = ?
		  AND endpoint NOT IN (
			SELECT endpoint FROM push_subscriptions
			WHERE user_id = ?
			ORDER BY (endpoint = ?) DESC, COALESCE(last_ok_at, created_at) DESC, created_at DESC, rowid DESC
			LIMIT ?
		  )`,
		sub.UserID, sub.UserID, sub.Endpoint, MaxPushSubscriptionsPerUser); err != nil {
		return err
	}
	return tx.Commit()
}

// PushSubscriptions lists a user's registered push subscriptions, oldest first.
func (s *Store) PushSubscriptions(ctx context.Context, userID int64) ([]PushSubscription, error) {
	rows, err := s.boardDB().QueryContext(ctx,
		`SELECT user_id, endpoint, p256dh, auth, user_agent, created_at, last_ok_at
		 FROM push_subscriptions WHERE user_id = ? ORDER BY created_at ASC, endpoint ASC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PushSubscription{}
	for rows.Next() {
		var sub PushSubscription
		var created int64
		var lastOK sql.NullInt64
		if err := rows.Scan(&sub.UserID, &sub.Endpoint, &sub.P256dh, &sub.Auth, &sub.UserAgent, &created, &lastOK); err != nil {
			return nil, err
		}
		sub.CreatedAt = time.Unix(created, 0)
		if lastOK.Valid && lastOK.Int64 > 0 {
			sub.LastOKAt = time.Unix(lastOK.Int64, 0)
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// DeletePushSubscription removes endpoint if it belongs to userID.
func (s *Store) DeletePushSubscription(ctx context.Context, userID int64, endpoint string) error {
	_, err := s.boardDB().ExecContext(ctx, `DELETE FROM push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

// CheckPushEndpoint reports whether endpoint belongs to userID. If endpoint is
// stored for a different user (for example, a shared browser after a sign-in
// switch), that row is deleted so the previous user no longer receives pushes
// on this browser, and owned is false. Ownership is never moved to userID.
func (s *Store) CheckPushEndpoint(ctx context.Context, userID int64, endpoint string) (owned bool, err error) {
	tx, err := s.boardDB().BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ? AND user_id != ?`, endpoint, userID); err != nil {
		return false, err
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM push_subscriptions WHERE endpoint = ? AND user_id = ?`, endpoint, userID).Scan(&n); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

// PrunePushSubscription removes endpoint regardless of user, after a 404 or 410.
func (s *Store) PrunePushSubscription(ctx context.Context, endpoint string) error {
	_, err := s.boardDB().ExecContext(ctx, `DELETE FROM push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// CountPushSubscriptions returns how many push subscriptions userID has.
func (s *Store) CountPushSubscriptions(ctx context.Context, userID int64) (int, error) {
	var n int
	err := s.boardDB().QueryRowContext(ctx, `SELECT count(*) FROM push_subscriptions WHERE user_id = ?`, userID).Scan(&n)
	return n, err
}

// MarkPushSubscriptionOK records the last successful delivery time for endpoint.
func (s *Store) MarkPushSubscriptionOK(ctx context.Context, endpoint string, at time.Time) error {
	if at.IsZero() {
		at = time.Now()
	}
	_, err := s.boardDB().ExecContext(ctx, `UPDATE push_subscriptions SET last_ok_at = ? WHERE endpoint = ?`, at.Unix(), endpoint)
	return err
}
