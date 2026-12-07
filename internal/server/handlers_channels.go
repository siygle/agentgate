package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/siygle/agentgate/internal/db"
)

const (
	defaultLeaseSeconds = 300
	minLeaseSeconds     = 10
	maxLeaseSeconds     = 3600
	defaultChannelTTL   = 7 * 24 * 60 * 60
)

var validChannelIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{1,63}$`)

var validChannelScopes = map[string]bool{
	"publish": true,
	"consume": true,
	"approve": true,
	"admin":   true,
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func generateChannelToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", "", err
	}
	token = "agch_" + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:]), nil
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeScopes(in []string) ([]string, bool) {
	if len(in) == 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(strings.ToLower(s))
		if !validChannelScopes[s] {
			return nil, false
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, len(out) > 0
}

func tokenHasScope(scopes []string, allowed ...string) bool {
	for _, s := range scopes {
		if s == "admin" {
			return true
		}
		for _, req := range allowed {
			if s == req {
				return true
			}
		}
	}
	return false
}

// authenticateChannelToken validates Authorization: Bearer <token>, checks that
// the token is active, belongs to channelID, and has at least one of allowedScopes.
// Writes the HTTP error response and returns nil on failure.
func (s *Server) authenticateChannelToken(w http.ResponseWriter, r *http.Request, channelID string, allowedScopes ...string) *db.ChannelToken {
	w.Header().Set("Cache-Control", "no-store")
	raw := extractBearerToken(r.Header.Get("Authorization"))
	if raw == "" {
		writeJSON(w, http.StatusUnauthorized, apiResponse{Success: false, Error: "channel token required"})
		return nil
	}
	hash := sha256HexString(raw)
	tok, err := db.GetChannelTokenByHash(s.db, hash)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return nil
	}
	if tok == nil || tok.RevokedAt.Valid {
		writeJSON(w, http.StatusUnauthorized, apiResponse{Success: false, Error: "invalid or revoked channel token"})
		return nil
	}
	if tok.ChannelID != channelID {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "token is not valid for this channel"})
		return nil
	}
	if !tokenHasScope(tok.Scopes, allowedScopes...) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "insufficient token scope"})
		return nil
	}
	return tok
}

// ---------------------------------------------------------------------------
// DTOs
// ---------------------------------------------------------------------------

type channelDTO struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	RequireApproval bool   `json:"require_approval"`
	DefaultTTLSec   int64  `json:"default_ttl_sec"`
	CreatedAt       string `json:"created_at"`
}

type channelSummaryDTO struct {
	channelDTO
	PendingCount          int `json:"pending_count"`
	ClaimedCount          int `json:"claimed_count"`
	AwaitingApprovalCount int `json:"awaiting_approval_count"`
	ActiveTokensCount     int `json:"active_tokens_count"`
}

type channelTokenDTO struct {
	ID        string   `json:"id"`
	ChannelID string   `json:"channel_id"`
	Scopes    []string `json:"scopes"`
	Label     string   `json:"label"`
	CreatedAt string   `json:"created_at"`
	RevokedAt string   `json:"revoked_at,omitempty"`
}

type mintedTokenDTO struct {
	ID        string   `json:"id"`
	ChannelID string   `json:"channel_id,omitempty"`
	Token     string   `json:"token"`
	Scopes    []string `json:"scopes"`
	Label     string   `json:"label,omitempty"`
	CreatedAt string   `json:"created_at,omitempty"`
}

type handoffDTO struct {
	ID               string `json:"id"`
	ChannelID        string `json:"channel_id"`
	ShareID          string `json:"share_id"`
	PreviewURL       string `json:"preview_url"`
	ParentHandoffID  string `json:"parent_handoff_id,omitempty"`
	RecipientKID     string `json:"recipient_kid,omitempty"`
	Status           string `json:"status"`
	RawStatus        string `json:"raw_status,omitempty"`
	RequiresApproval bool   `json:"requires_approval"`
	BurnOnComplete   bool   `json:"burn_on_complete"`
	LeaseUntil       string `json:"lease_until,omitempty"`
	ResultShareID    string `json:"result_share_id,omitempty"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
	ExpiresAt        string `json:"expires_at"`
}

func (s *Server) toHandoffDTO(h db.HandoffItem, now int64) handoffDTO {
	effectiveStatus := h.Status
	rawStatus := ""
	leaseUntil := ""
	if h.Status == "claimed" {
		if !h.LeaseUntil.Valid || h.LeaseUntil.Int64 <= now {
			effectiveStatus = "pending"
			rawStatus = "claimed"
		} else {
			leaseUntil = time.Unix(h.LeaseUntil.Int64, 0).UTC().Format(time.RFC3339)
		}
	}
	return handoffDTO{
		ID:               h.ID,
		ChannelID:        h.ChannelID,
		ShareID:          h.ShareID,
		PreviewURL:       s.baseURL + "/s/" + h.ShareID,
		ParentHandoffID:  h.ParentHandoffID,
		RecipientKID:     h.RecipientKID,
		Status:           effectiveStatus,
		RawStatus:        rawStatus,
		RequiresApproval: h.RequiresApproval,
		BurnOnComplete:   h.BurnOnComplete,
		LeaseUntil:       leaseUntil,
		ResultShareID:    h.ResultShareID,
		CreatedAt:        time.Unix(h.CreatedAt, 0).UTC().Format(time.RFC3339),
		UpdatedAt:        time.Unix(h.UpdatedAt, 0).UTC().Format(time.RFC3339),
		ExpiresAt:        time.Unix(h.ExpiresAt, 0).UTC().Format(time.RFC3339),
	}
}

// ---------------------------------------------------------------------------
// Admin Channel Management (/api/admin/channels*)
// ---------------------------------------------------------------------------

func (s *Server) handleAdminCreateChannel(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		ID              string `json:"id"`
		Label           string `json:"label"`
		RequireApproval bool   `json:"require_approval"`
		DefaultTTLSec   int64  `json:"default_ttl_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid JSON body"})
		return
	}

	chID := strings.TrimSpace(req.ID)
	if chID == "" {
		suffix, err := randomHex(4)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
			return
		}
		chID = "ch_" + suffix
	} else if !validChannelIDRe.MatchString(chID) {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid channel id (use 2-64 chars: letters, digits, '-' or '_')"})
		return
	}

	ttl := req.DefaultTTLSec
	if ttl <= 0 {
		ttl = defaultChannelTTL
	}
	now := time.Now().UTC().Unix()

	existing, err := db.GetChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if existing != nil {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "channel already exists"})
		return
	}

	ch := db.Channel{
		ID:              chID,
		Label:           strings.TrimSpace(req.Label),
		RequireApproval: req.RequireApproval,
		DefaultTTLSec:   ttl,
		CreatedAt:       now,
	}
	if err := db.CreateChannel(s.db, ch); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}

	// Mint initial scoped tokens for immediate use (returned once).
	initialScopes := []string{"publish", "consume", "approve", "admin"}
	minted := make(map[string]mintedTokenDTO, len(initialScopes))
	for _, sc := range initialScopes {
		tokPlain, tokHash, err := generateChannelToken()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
			return
		}
		tidSuffix, err := randomHex(6)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
			return
		}
		tid := "tok_" + tidSuffix
		if err := db.CreateChannelToken(s.db, db.ChannelToken{
			ID:        tid,
			ChannelID: chID,
			TokenHash: tokHash,
			Scopes:    []string{sc},
			Label:     "initial-" + sc,
			CreatedAt: now,
		}); err != nil {
			writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
			return
		}
		minted[sc] = mintedTokenDTO{
			ID:     tid,
			Token:  tokPlain,
			Scopes: []string{sc},
		}
	}

	writeJSON(w, http.StatusCreated, apiResponse{
		Success: true,
		Data: map[string]any{
			"channel": channelDTO{
				ID:              ch.ID,
				Label:           ch.Label,
				RequireApproval: ch.RequireApproval,
				DefaultTTLSec:   ch.DefaultTTLSec,
				CreatedAt:       time.Unix(ch.CreatedAt, 0).UTC().Format(time.RFC3339),
			},
			"tokens": minted,
		},
	})
}

func (s *Server) handleAdminListChannels(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC().Unix()
	rows, err := db.ListChannels(s.db, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	items := make([]channelSummaryDTO, 0, len(rows))
	for _, c := range rows {
		items = append(items, channelSummaryDTO{
			channelDTO: channelDTO{
				ID:              c.ID,
				Label:           c.Label,
				RequireApproval: c.RequireApproval,
				DefaultTTLSec:   c.DefaultTTLSec,
				CreatedAt:       time.Unix(c.CreatedAt, 0).UTC().Format(time.RFC3339),
			},
			PendingCount:          c.PendingCount,
			ClaimedCount:          c.ClaimedCount,
			AwaitingApprovalCount: c.AwaitingApprovalCount,
			ActiveTokensCount:     c.ActiveTokensCount,
		})
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"items": items}})
}

func (s *Server) handleAdminDeleteChannel(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	chID := chi.URLParam(r, "ch")
	deleted, err := db.DeleteChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if !deleted {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "channel not found"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"id": chID, "deleted": true}})
}

func (s *Server) handleAdminListChannelTokens(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	ch, err := db.GetChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if ch == nil {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "channel not found"})
		return
	}
	rows, err := db.ListChannelTokens(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	items := make([]channelTokenDTO, 0, len(rows))
	for _, t := range rows {
		dto := channelTokenDTO{
			ID:        t.ID,
			ChannelID: t.ChannelID,
			Scopes:    t.Scopes,
			Label:     t.Label,
			CreatedAt: time.Unix(t.CreatedAt, 0).UTC().Format(time.RFC3339),
		}
		if t.RevokedAt.Valid {
			dto.RevokedAt = time.Unix(t.RevokedAt.Int64, 0).UTC().Format(time.RFC3339)
		}
		items = append(items, dto)
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"items": items}})
}

func (s *Server) handleAdminCreateChannelToken(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	chID := chi.URLParam(r, "ch")
	ch, err := db.GetChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if ch == nil {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "channel not found"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		Scopes []string `json:"scopes"`
		Label  string   `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid JSON body"})
		return
	}
	scopes, ok := normalizeScopes(req.Scopes)
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "scopes must be a non-empty subset of publish, consume, approve, admin"})
		return
	}

	tokPlain, tokHash, err := generateChannelToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	tidSuffix, err := randomHex(6)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	tid := "tok_" + tidSuffix
	now := time.Now().UTC().Unix()
	if err := db.CreateChannelToken(s.db, db.ChannelToken{
		ID:        tid,
		ChannelID: chID,
		TokenHash: tokHash,
		Scopes:    scopes,
		Label:     strings.TrimSpace(req.Label),
		CreatedAt: now,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}

	writeJSON(w, http.StatusCreated, apiResponse{
		Success: true,
		Data: mintedTokenDTO{
			ID:        tid,
			ChannelID: chID,
			Token:     tokPlain,
			Scopes:    scopes,
			Label:     strings.TrimSpace(req.Label),
			CreatedAt: time.Unix(now, 0).UTC().Format(time.RFC3339),
		},
	})
}

func (s *Server) handleAdminRevokeChannelToken(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	chID := chi.URLParam(r, "ch")
	tid := chi.URLParam(r, "tid")
	revoked, err := db.RevokeChannelToken(s.db, chID, tid, time.Now().UTC().Unix())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if !revoked {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "token not found or already revoked"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"id": tid, "channel_id": chID, "revoked": true}})
}

func (s *Server) handleAdminListChannelHandoffs(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	ch, err := db.GetChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if ch == nil {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "channel not found"})
		return
	}
	status := r.URL.Query().Get("status")
	recipient := r.URL.Query().Get("recipient_kid")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	now := time.Now().UTC().Unix()
	rows, err := db.ListHandoffs(s.db, chID, status, recipient, limit, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	items := make([]handoffDTO, 0, len(rows))
	for _, h := range rows {
		items = append(items, s.toHandoffDTO(h, now))
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"items": items}})
}

func (s *Server) handleAdminApproveHandoff(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	chID := chi.URLParam(r, "ch")
	hid := chi.URLParam(r, "hid")
	now := time.Now().UTC().Unix()
	h, err := db.ApproveHandoff(s.db, chID, hid, now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "handoff is not awaiting approval"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"handoff": s.toHandoffDTO(*h, now)}})
}

func (s *Server) handleAdminRevokeHandoff(w http.ResponseWriter, r *http.Request) {
	if !s.checkOrigin(r) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "bad origin"})
		return
	}
	chID := chi.URLParam(r, "ch")
	hid := chi.URLParam(r, "hid")
	now := time.Now().UTC().Unix()
	h, err := db.RejectHandoff(s.db, chID, hid, now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "handoff cannot be revoked in its current state"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	_ = db.RevokeFileBundleNow(s.db, h.ShareID)
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{
		"handoff":       s.toHandoffDTO(*h, now),
		"share_revoked": true,
	}})
}

// ---------------------------------------------------------------------------
// Agent Channel Bus API (/api/channels/{ch}/handoffs*)
// ---------------------------------------------------------------------------

func (s *Server) handleChannelPublishHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "publish") == nil {
		return
	}
	ch, err := db.GetChannel(s.db, chID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if ch == nil {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "channel not found"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		ShareID          string `json:"share_id"`
		ParentHandoffID  string `json:"parent_handoff_id"`
		RecipientKID     string `json:"recipient_kid"`
		RequiresApproval bool   `json:"requires_approval"`
		BurnOnComplete   bool   `json:"burn_on_complete"`
		ExpiresInSeconds int64  `json:"expires_in_seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid JSON body"})
		return
	}
	req.ShareID = strings.TrimSpace(req.ShareID)
	if req.ShareID == "" {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "share_id is required"})
		return
	}

	// Verify the referenced encrypted file bundle exists and is not expired.
	bundle, err := db.GetFileBundle(s.db, req.ShareID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if bundle == nil || (!bundle.NeverExpires && !bundle.ExpiredAt.After(time.Now().UTC())) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "referenced share_id not found or expired"})
		return
	}

	hidSuffix, err := randomHex(8)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	now := time.Now().UTC().Unix()
	ttl := req.ExpiresInSeconds
	if ttl <= 0 {
		ttl = ch.DefaultTTLSec
	}
	if ttl <= 0 {
		ttl = defaultChannelTTL
	}
	needsApproval := ch.RequireApproval || req.RequiresApproval
	status := "pending"
	if needsApproval {
		status = "awaiting_approval"
	}

	item := db.HandoffItem{
		ID:               "hnd_" + hidSuffix,
		ChannelID:        chID,
		ShareID:          req.ShareID,
		ParentHandoffID:  strings.TrimSpace(req.ParentHandoffID),
		RecipientKID:     strings.TrimSpace(req.RecipientKID),
		Status:           status,
		RequiresApproval: needsApproval,
		BurnOnComplete:   req.BurnOnComplete,
		CreatedAt:        now,
		UpdatedAt:        now,
		ExpiresAt:        now + ttl,
	}
	if err := db.CreateHandoff(s.db, item); err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}

	writeJSON(w, http.StatusCreated, apiResponse{
		Success: true,
		Data:    map[string]any{"handoff": s.toHandoffDTO(item, now)},
	})
}

func (s *Server) handleChannelListHandoffs(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "consume", "approve", "publish") == nil {
		return
	}
	status := r.URL.Query().Get("status")
	recipient := r.URL.Query().Get("recipient_kid")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	now := time.Now().UTC().Unix()
	rows, err := db.ListHandoffs(s.db, chID, status, recipient, limit, now)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	items := make([]handoffDTO, 0, len(rows))
	for _, h := range rows {
		items = append(items, s.toHandoffDTO(h, now))
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"items": items}})
}

func (s *Server) handleChannelGetHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "consume", "approve", "publish") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")
	now := time.Now().UTC().Unix()
	h, err := db.GetHandoff(s.db, chID, hid)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if h == nil || h.ExpiresAt <= now {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"handoff": s.toHandoffDTO(*h, now)}})
}

func parseLeaseSeconds(v int64) (int64, bool) {
	if v == 0 {
		return defaultLeaseSeconds, true
	}
	if v < minLeaseSeconds || v > maxLeaseSeconds {
		return 0, false
	}
	return v, true
}

func (s *Server) handleChannelClaimHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	tok := s.authenticateChannelToken(w, r, chID, "consume")
	if tok == nil {
		return
	}
	hid := chi.URLParam(r, "hid")

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		LeaseSeconds int64 `json:"lease_seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid JSON body"})
		return
	}
	leaseSec, ok := parseLeaseSeconds(req.LeaseSeconds)
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "lease_seconds must be between 10 and 3600"})
		return
	}

	claimTok, claimHash, err := generateOwnerToken()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	now := time.Now().UTC().Unix()
	leaseUntil := now + leaseSec
	h, err := db.ClaimHandoff(s.db, chID, hid, tok.TokenHash, claimHash, now, leaseUntil)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "handoff cannot be claimed (awaiting approval, already claimed, or completed)"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data: map[string]any{
			"handoff":     s.toHandoffDTO(*h, now),
			"claim_token": claimTok,
			"lease_until": time.Unix(leaseUntil, 0).UTC().Format(time.RFC3339),
		},
	})
}

func (s *Server) handleChannelHeartbeatHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "consume") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		ClaimToken   string `json:"claim_token"`
		LeaseSeconds int64  `json:"lease_seconds"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ClaimToken == "" {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "claim_token is required"})
		return
	}
	leaseSec, ok := parseLeaseSeconds(req.LeaseSeconds)
	if !ok {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "lease_seconds must be between 10 and 3600"})
		return
	}
	now := time.Now().UTC().Unix()
	newLease := now + leaseSec
	h, err := db.HeartbeatHandoff(s.db, chID, hid, sha256HexString(req.ClaimToken), now, newLease)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrClaimForbidden) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "invalid claim_token"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "lease expired or handoff not claimed"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data: map[string]any{
			"handoff":     s.toHandoffDTO(*h, now),
			"lease_until": time.Unix(newLease, 0).UTC().Format(time.RFC3339),
		},
	})
}

func (s *Server) handleChannelCompleteHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "consume") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		ClaimToken    string `json:"claim_token"`
		ResultShareID string `json:"result_share_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ClaimToken == "" {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "claim_token is required"})
		return
	}

	now := time.Now().UTC().Unix()
	h, err := db.CompleteHandoff(s.db, chID, hid, sha256HexString(req.ClaimToken), strings.TrimSpace(req.ResultShareID), now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrClaimForbidden) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "invalid claim_token"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "lease expired or handoff not claimed"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}

	burned := false
	if h.BurnOnComplete {
		if err := db.RevokeFileBundleNow(s.db, h.ShareID); err == nil {
			burned = true
		}
	}
	writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data: map[string]any{
			"handoff": s.toHandoffDTO(*h, now),
			"burned":  burned,
		},
	})
}

func (s *Server) handleChannelFailHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "consume") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		ClaimToken string `json:"claim_token"`
		Requeue    bool   `json:"requeue"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ClaimToken == "" {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "claim_token is required"})
		return
	}
	now := time.Now().UTC().Unix()
	h, err := db.FailHandoff(s.db, chID, hid, sha256HexString(req.ClaimToken), req.Requeue, now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrClaimForbidden) {
		writeJSON(w, http.StatusForbidden, apiResponse{Success: false, Error: "invalid claim_token"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "lease expired or handoff not claimed"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"handoff": s.toHandoffDTO(*h, now)}})
}

func (s *Server) handleChannelApproveHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "approve") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")
	now := time.Now().UTC().Unix()
	h, err := db.ApproveHandoff(s.db, chID, hid, now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "handoff is not awaiting approval"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{"handoff": s.toHandoffDTO(*h, now)}})
}

func (s *Server) handleChannelRejectHandoff(w http.ResponseWriter, r *http.Request) {
	chID := chi.URLParam(r, "ch")
	if s.authenticateChannelToken(w, r, chID, "approve") == nil {
		return
	}
	hid := chi.URLParam(r, "hid")

	r.Body = http.MaxBytesReader(w, r.Body, maxControlBodyBytes)
	var req struct {
		RevokeShare *bool `json:"revoke_share"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, apiResponse{Success: false, Error: "invalid JSON body"})
		return
	}
	revokeShare := true
	if req.RevokeShare != nil {
		revokeShare = *req.RevokeShare
	}

	now := time.Now().UTC().Unix()
	h, err := db.RejectHandoff(s.db, chID, hid, now)
	if errors.Is(err, db.ErrHandoffNotFound) {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "handoff not found"})
		return
	}
	if errors.Is(err, db.ErrHandoffConflict) {
		writeJSON(w, http.StatusConflict, apiResponse{Success: false, Error: "handoff cannot be rejected in its current state"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	revoked := false
	if revokeShare {
		if err := db.RevokeFileBundleNow(s.db, h.ShareID); err == nil {
			revoked = true
		}
	}
	writeJSON(w, http.StatusOK, apiResponse{Success: true, Data: map[string]any{
		"handoff":       s.toHandoffDTO(*h, now),
		"share_revoked": revoked,
	}})
}

// handleShareHandoffStatus returns the handoff status associated with a share
// for the /s/{id} HITL approval banner. To prevent metadata probing by
// unauthenticated visitors, it returns 404 unless the caller presents either a
// valid admin session OR a Bearer channel token with approve/admin scope for
// the handoff's channel.
func (s *Server) handleShareHandoffStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	shareID := chi.URLParam(r, "id")
	now := time.Now().UTC().Unix()

	h, err := db.GetHandoffByShareID(s.db, shareID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, apiResponse{Success: false, Error: "internal server error"})
		return
	}
	if h == nil || h.ExpiresAt <= now {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "not found"})
		return
	}

	authMode := ""
	if raw := extractBearerToken(r.Header.Get("Authorization")); raw != "" {
		tok, err := db.GetChannelTokenByHash(s.db, sha256HexString(raw))
		if err == nil && tok != nil && !tok.RevokedAt.Valid && tok.ChannelID == h.ChannelID && tokenHasScope(tok.Scopes, "approve") {
			authMode = "token"
		}
	}
	if authMode == "" {
		if _, ok := s.authenticateAdmin(r); ok {
			authMode = "admin"
		}
	}
	if authMode == "" {
		writeJSON(w, http.StatusNotFound, apiResponse{Success: false, Error: "not found"})
		return
	}

	writeJSON(w, http.StatusOK, apiResponse{
		Success: true,
		Data: map[string]any{
			"handoff":   s.toHandoffDTO(*h, now),
			"auth_mode": authMode,
		},
	})
}
