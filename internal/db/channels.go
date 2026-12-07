package db

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Channel represents a zero-knowledge routing channel for agent handoffs.
type Channel struct {
	ID              string
	Label           string
	RequireApproval bool
	DefaultTTLSec   int64
	CreatedAt       int64
}

// ChannelSummary extends Channel with live queue/token counts for /admin.
type ChannelSummary struct {
	Channel
	PendingCount          int
	ClaimedCount          int
	AwaitingApprovalCount int
	ActiveTokensCount     int
}

// ChannelToken represents a scoped capability token bound to one channel.
// Plaintext tokens are never persisted; only SHA-256 hex TokenHash is stored.
type ChannelToken struct {
	ID        string
	ChannelID string
	TokenHash string
	Scopes    []string
	Label     string
	CreatedAt int64
	RevokedAt sql.NullInt64
}

// HandoffItem represents one queued/tracked encrypted handoff inside a channel.
type HandoffItem struct {
	ID               string
	ChannelID        string
	ShareID          string
	ParentHandoffID  string
	RecipientKID     string
	Status           string // awaiting_approval | pending | claimed | completed | failed | rejected
	RequiresApproval bool
	BurnOnComplete   bool
	ClaimedByHash    string
	ClaimTokenHash   string
	LeaseUntil       sql.NullInt64
	ResultShareID    string
	CreatedAt        int64
	UpdatedAt        int64
	ExpiresAt        int64
}

var (
	ErrChannelNotFound = errors.New("channel not found")
	ErrHandoffNotFound = errors.New("handoff not found")
	ErrHandoffConflict = errors.New("handoff state conflict")
	ErrClaimForbidden  = errors.New("invalid claim token")
)

func CreateChannel(dbc *sql.DB, ch Channel) error {
	_, err := dbc.Exec(
		`INSERT INTO channels (id, label, require_approval, default_ttl_sec, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		ch.ID, ch.Label, boolToInt(ch.RequireApproval), ch.DefaultTTLSec, ch.CreatedAt,
	)
	return err
}

func GetChannel(dbc *sql.DB, id string) (*Channel, error) {
	var ch Channel
	var reqApp int
	err := dbc.QueryRow(
		`SELECT id, label, require_approval, default_ttl_sec, created_at
		 FROM channels WHERE id = ?`,
		id,
	).Scan(&ch.ID, &ch.Label, &reqApp, &ch.DefaultTTLSec, &ch.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	ch.RequireApproval = reqApp != 0
	return &ch, nil
}

func ListChannels(dbc *sql.DB, now int64) ([]ChannelSummary, error) {
	rows, err := dbc.Query(`
		SELECT c.id, c.label, c.require_approval, c.default_ttl_sec, c.created_at,
		       (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND (h.status = 'pending' OR (h.status = 'claimed' AND COALESCE(h.lease_until, 0) <= ?))) AS pending_count,
		       (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND h.status = 'claimed' AND COALESCE(h.lease_until, 0) > ?) AS claimed_count,
		       (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND h.status = 'awaiting_approval') AS awaiting_count,
		       (SELECT COUNT(*) FROM channel_tokens t WHERE t.channel_id = c.id AND t.revoked_at IS NULL) AS active_tokens
		  FROM channels c
		 ORDER BY c.created_at DESC
	`, now, now, now, now, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ChannelSummary{}
	for rows.Next() {
		var cs ChannelSummary
		var reqApp int
		if err := rows.Scan(
			&cs.ID, &cs.Label, &reqApp, &cs.DefaultTTLSec, &cs.CreatedAt,
			&cs.PendingCount, &cs.ClaimedCount, &cs.AwaitingApprovalCount, &cs.ActiveTokensCount,
		); err != nil {
			return nil, err
		}
		cs.RequireApproval = reqApp != 0
		out = append(out, cs)
	}
	return out, rows.Err()
}

func DeleteChannel(dbc *sql.DB, id string) (bool, error) {
	tx, err := dbc.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM handoffs WHERE channel_id = ?`, id); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM channel_tokens WHERE channel_id = ?`, id); err != nil {
		return false, err
	}
	res, err := tx.Exec(`DELETE FROM channels WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return n > 0, nil
}

func CreateChannelToken(dbc *sql.DB, tok ChannelToken) error {
	_, err := dbc.Exec(
		`INSERT INTO channel_tokens (id, channel_id, token_hash, scopes, label, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		tok.ID, tok.ChannelID, tok.TokenHash, strings.Join(tok.Scopes, ","), tok.Label, tok.CreatedAt,
	)
	return err
}

func GetChannelTokenByHash(dbc *sql.DB, hash string) (*ChannelToken, error) {
	var tok ChannelToken
	var scopesRaw string
	err := dbc.QueryRow(
		`SELECT id, channel_id, token_hash, scopes, label, created_at, revoked_at
		 FROM channel_tokens WHERE token_hash = ?`,
		hash,
	).Scan(&tok.ID, &tok.ChannelID, &tok.TokenHash, &scopesRaw, &tok.Label, &tok.CreatedAt, &tok.RevokedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tok.Scopes = splitScopes(scopesRaw)
	return &tok, nil
}

func ListChannelTokens(dbc *sql.DB, channelID string) ([]ChannelToken, error) {
	rows, err := dbc.Query(
		`SELECT id, channel_id, token_hash, scopes, label, created_at, revoked_at
		 FROM channel_tokens WHERE channel_id = ? ORDER BY created_at DESC`,
		channelID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ChannelToken{}
	for rows.Next() {
		var tok ChannelToken
		var scopesRaw string
		if err := rows.Scan(&tok.ID, &tok.ChannelID, &tok.TokenHash, &scopesRaw, &tok.Label, &tok.CreatedAt, &tok.RevokedAt); err != nil {
			return nil, err
		}
		tok.Scopes = splitScopes(scopesRaw)
		out = append(out, tok)
	}
	return out, rows.Err()
}

func RevokeChannelToken(dbc *sql.DB, channelID, tokenID string, now int64) (bool, error) {
	res, err := dbc.Exec(
		`UPDATE channel_tokens SET revoked_at = ? WHERE id = ? AND channel_id = ? AND revoked_at IS NULL`,
		now, tokenID, channelID,
	)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func CreateHandoff(dbc *sql.DB, h HandoffItem) error {
	_, err := dbc.Exec(
		`INSERT INTO handoffs (
			id, channel_id, share_id, parent_handoff_id, recipient_kid,
			status, requires_approval, burn_on_complete,
			created_at, updated_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.ID, h.ChannelID, h.ShareID, nullableString(h.ParentHandoffID), nullableString(h.RecipientKID),
		h.Status, boolToInt(h.RequiresApproval), boolToInt(h.BurnOnComplete),
		h.CreatedAt, h.UpdatedAt, h.ExpiresAt,
	)
	return err
}

func GetHandoff(dbc *sql.DB, channelID, id string) (*HandoffItem, error) {
	row := dbc.QueryRow(
		`SELECT id, channel_id, share_id, COALESCE(parent_handoff_id, ''), COALESCE(recipient_kid, ''),
		        status, requires_approval, burn_on_complete,
		        COALESCE(claimed_by_hash, ''), COALESCE(claim_token_hash, ''), lease_until,
		        COALESCE(result_share_id, ''), created_at, updated_at, expires_at
		   FROM handoffs WHERE id = ? AND channel_id = ?`,
		id, channelID,
	)
	return scanHandoffRow(row)
}

func GetHandoffByShareID(dbc *sql.DB, shareID string) (*HandoffItem, error) {
	row := dbc.QueryRow(
		`SELECT id, channel_id, share_id, COALESCE(parent_handoff_id, ''), COALESCE(recipient_kid, ''),
		        status, requires_approval, burn_on_complete,
		        COALESCE(claimed_by_hash, ''), COALESCE(claim_token_hash, ''), lease_until,
		        COALESCE(result_share_id, ''), created_at, updated_at, expires_at
		   FROM handoffs WHERE share_id = ? ORDER BY created_at DESC LIMIT 1`,
		shareID,
	)
	return scanHandoffRow(row)
}

func scanHandoffRow(row *sql.Row) (*HandoffItem, error) {
	var h HandoffItem
	var reqApp, burn int
	err := row.Scan(
		&h.ID, &h.ChannelID, &h.ShareID, &h.ParentHandoffID, &h.RecipientKID,
		&h.Status, &reqApp, &burn,
		&h.ClaimedByHash, &h.ClaimTokenHash, &h.LeaseUntil,
		&h.ResultShareID, &h.CreatedAt, &h.UpdatedAt, &h.ExpiresAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.RequiresApproval = reqApp != 0
	h.BurnOnComplete = burn != 0
	return &h, nil
}

func ListHandoffs(dbc *sql.DB, channelID, status, recipientKID string, limit int, now int64) ([]HandoffItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	conds := []string{"channel_id = ?", "expires_at > ?"}
	args := []interface{}{channelID, now}

	switch status {
	case "pending", "claimable":
		conds = append(conds, "(status = 'pending' OR (status = 'claimed' AND COALESCE(lease_until, 0) <= ?))")
		args = append(args, now)
	case "claimed":
		conds = append(conds, "(status = 'claimed' AND COALESCE(lease_until, 0) > ?)")
		args = append(args, now)
	case "awaiting_approval", "completed", "failed", "rejected":
		conds = append(conds, "status = ?")
		args = append(args, status)
	}

	if recipientKID != "" {
		conds = append(conds, "(recipient_kid IS NULL OR recipient_kid = '' OR recipient_kid = ?)")
		args = append(args, recipientKID)
	}

	args = append(args, limit)
	q := `SELECT id, channel_id, share_id, COALESCE(parent_handoff_id, ''), COALESCE(recipient_kid, ''),
	             status, requires_approval, burn_on_complete,
	             COALESCE(claimed_by_hash, ''), COALESCE(claim_token_hash, ''), lease_until,
	             COALESCE(result_share_id, ''), created_at, updated_at, expires_at
	        FROM handoffs
	       WHERE ` + strings.Join(conds, " AND ") + `
	       ORDER BY created_at DESC LIMIT ?`

	rows, err := dbc.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []HandoffItem{}
	for rows.Next() {
		var h HandoffItem
		var reqApp, burn int
		if err := rows.Scan(
			&h.ID, &h.ChannelID, &h.ShareID, &h.ParentHandoffID, &h.RecipientKID,
			&h.Status, &reqApp, &burn,
			&h.ClaimedByHash, &h.ClaimTokenHash, &h.LeaseUntil,
			&h.ResultShareID, &h.CreatedAt, &h.UpdatedAt, &h.ExpiresAt,
		); err != nil {
			return nil, err
		}
		h.RequiresApproval = reqApp != 0
		h.BurnOnComplete = burn != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

// ClaimHandoff atomically acquires a lease on a pending (or lease-expired)
// handoff. Returns ErrHandoffNotFound if missing/expired, ErrHandoffConflict
// if awaiting_approval, already leased, or terminal.
func ClaimHandoff(dbc *sql.DB, channelID, id, claimedByHash, claimTokenHash string, now, leaseUntil int64) (*HandoffItem, error) {
	res, err := dbc.Exec(
		`UPDATE handoffs
		    SET status = 'claimed',
		        claimed_by_hash = ?,
		        claim_token_hash = ?,
		        lease_until = ?,
		        updated_at = ?
		  WHERE id = ?
		    AND channel_id = ?
		    AND expires_at > ?
		    AND (status = 'pending' OR (status = 'claimed' AND COALESCE(lease_until, 0) <= ?))`,
		claimedByHash, claimTokenHash, leaseUntil, now,
		id, channelID, now, now,
	)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		h, gerr := GetHandoff(dbc, channelID, id)
		if gerr != nil {
			return nil, gerr
		}
		if h == nil || h.ExpiresAt <= now {
			return nil, ErrHandoffNotFound
		}
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

func HeartbeatHandoff(dbc *sql.DB, channelID, id, claimTokenHash string, now, newLeaseUntil int64) (*HandoffItem, error) {
	h, err := GetHandoff(dbc, channelID, id)
	if err != nil {
		return nil, err
	}
	if h == nil || h.ExpiresAt <= now {
		return nil, ErrHandoffNotFound
	}
	if h.Status != "claimed" || !h.LeaseUntil.Valid || h.LeaseUntil.Int64 <= now {
		return nil, ErrHandoffConflict
	}
	if h.ClaimTokenHash != claimTokenHash {
		return nil, ErrClaimForbidden
	}
	res, err := dbc.Exec(
		`UPDATE handoffs
		    SET lease_until = ?, updated_at = ?
		  WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
		newLeaseUntil, now, id, channelID, claimTokenHash, now,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

func CompleteHandoff(dbc *sql.DB, channelID, id, claimTokenHash, resultShareID string, now int64) (*HandoffItem, error) {
	h, err := GetHandoff(dbc, channelID, id)
	if err != nil {
		return nil, err
	}
	if h == nil || h.ExpiresAt <= now {
		return nil, ErrHandoffNotFound
	}
	if h.Status != "claimed" || !h.LeaseUntil.Valid || h.LeaseUntil.Int64 <= now {
		return nil, ErrHandoffConflict
	}
	if h.ClaimTokenHash != claimTokenHash {
		return nil, ErrClaimForbidden
	}
	res, err := dbc.Exec(
		`UPDATE handoffs
		    SET status = 'completed',
		        result_share_id = ?,
		        lease_until = NULL,
		        updated_at = ?
		  WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
		nullableString(resultShareID), now, id, channelID, claimTokenHash, now,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

func FailHandoff(dbc *sql.DB, channelID, id, claimTokenHash string, requeue bool, now int64) (*HandoffItem, error) {
	h, err := GetHandoff(dbc, channelID, id)
	if err != nil {
		return nil, err
	}
	if h == nil || h.ExpiresAt <= now {
		return nil, ErrHandoffNotFound
	}
	if h.Status != "claimed" || !h.LeaseUntil.Valid || h.LeaseUntil.Int64 <= now {
		return nil, ErrHandoffConflict
	}
	if h.ClaimTokenHash != claimTokenHash {
		return nil, ErrClaimForbidden
	}

	var res sql.Result
	if requeue {
		res, err = dbc.Exec(
			`UPDATE handoffs
			    SET status = 'pending',
			        claimed_by_hash = NULL,
			        claim_token_hash = NULL,
			        lease_until = NULL,
			        updated_at = ?
			  WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
			now, id, channelID, claimTokenHash, now,
		)
	} else {
		res, err = dbc.Exec(
			`UPDATE handoffs
			    SET status = 'failed',
			        lease_until = NULL,
			        updated_at = ?
			  WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
			now, id, channelID, claimTokenHash, now,
		)
	}
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

func ApproveHandoff(dbc *sql.DB, channelID, id string, now int64) (*HandoffItem, error) {
	res, err := dbc.Exec(
		`UPDATE handoffs
		    SET status = 'pending', updated_at = ?
		  WHERE id = ? AND channel_id = ? AND status = 'awaiting_approval' AND expires_at > ?`,
		now, id, channelID, now,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		h, gerr := GetHandoff(dbc, channelID, id)
		if gerr != nil {
			return nil, gerr
		}
		if h == nil || h.ExpiresAt <= now {
			return nil, ErrHandoffNotFound
		}
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

func RejectHandoff(dbc *sql.DB, channelID, id string, now int64) (*HandoffItem, error) {
	res, err := dbc.Exec(
		`UPDATE handoffs
		    SET status = 'rejected', lease_until = NULL, updated_at = ?
		  WHERE id = ? AND channel_id = ? AND status IN ('awaiting_approval', 'pending', 'claimed') AND expires_at > ?`,
		now, id, channelID, now,
	)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		h, gerr := GetHandoff(dbc, channelID, id)
		if gerr != nil {
			return nil, gerr
		}
		if h == nil || h.ExpiresAt <= now {
			return nil, ErrHandoffNotFound
		}
		return nil, ErrHandoffConflict
	}
	return GetHandoff(dbc, channelID, id)
}

// RevokeFileBundleNow immediately expires a file bundle share (used by
// burn_on_complete and admin handoff revoke).
func RevokeFileBundleNow(dbc *sql.DB, shareID string) error {
	_, err := dbc.Exec(
		`UPDATE file_bundles SET never_expires = 0, expired_at = ? WHERE id = ?`,
		time.Now().UTC(), shareID,
	)
	return err
}

func DeleteExpiredHandoffs(dbc *sql.DB, now int64) (int64, error) {
	res, err := dbc.Exec(`DELETE FROM handoffs WHERE expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func splitScopes(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
