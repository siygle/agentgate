package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/siygle/agentgate/internal/db"
)

func newChannelTestServer(t *testing.T) (*Server, *http.Cookie) {
	t.Helper()
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "ch.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	srv := New(sqlDB, "http://example.com", fstest.MapFS{}, nil, AdminConfig{
		SessionSecret: "test-secret-0123456789",
		OwnerKey:      "owner-secret",
	})

	// Login as admin.
	req := httptest.NewRequest(http.MethodPost, "/api/admin/login/owner-key", bytes.NewBufferString(`{"key":"owner-secret"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == adminCookieName {
			adminCookie = c
		}
	}
	if adminCookie == nil {
		t.Fatal("missing admin session cookie")
	}
	return srv, adminCookie
}

func doJSON(t *testing.T, srv http.Handler, method, path, body, bearer string, cookie *http.Cookie) (int, map[string]any) {
	t.Helper()
	var rBody *bytes.Reader
	if body != "" {
		rBody = bytes.NewReader([]byte(body))
	} else {
		rBody = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rBody)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var parsed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
	return rec.Code, parsed
}

func TestChannelHandoffLifecycleAndSecurity(t *testing.T) {
	srv, cookie := newChannelTestServer(t)

	// 1. Create a file share first.
	code, shareResp := doJSON(t, srv, http.MethodPost, "/api/files",
		`{"encrypted_data":{"ciphertext":"Y3Q=","iv":"aXY=","salt":"c2FsdA=="}}`, "", nil)
	if code != http.StatusCreated {
		t.Fatalf("create share: %d %v", code, shareResp)
	}
	shareID := shareResp["data"].(map[string]any)["id"].(string)

	// 2. Admin creates channel (with require_approval=false).
	code, chResp := doJSON(t, srv, http.MethodPost, "/api/admin/channels",
		`{"id":"eng-pipe","label":"Engineering Pipeline"}`, "", cookie)
	if code != http.StatusCreated {
		t.Fatalf("create channel: %d %v", code, chResp)
	}
	tokens := chResp["data"].(map[string]any)["tokens"].(map[string]any)
	pubTok := tokens["publish"].(map[string]any)["token"].(string)
	conTok := tokens["consume"].(map[string]any)["token"].(string)
	conTokID := tokens["consume"].(map[string]any)["id"].(string)
	appTok := tokens["approve"].(map[string]any)["token"].(string)

	// 3. Scope enforcement: consume token CANNOT publish (403); missing token -> 401.
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs", `{"share_id":"`+shareID+`"}`, "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", code)
	}
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs", `{"share_id":"`+shareID+`"}`, conTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 for consume token publishing, got %d", code)
	}

	// 4. Publish handoff with burn_on_complete=true and requires_approval=true.
	code, pubResp := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs",
		`{"share_id":"`+shareID+`","recipient_kid":"1122334455667788","requires_approval":true,"burn_on_complete":true}`,
		pubTok, nil)
	if code != http.StatusCreated {
		t.Fatalf("publish handoff: %d %v", code, pubResp)
	}
	hData := pubResp["data"].(map[string]any)["handoff"].(map[string]any)
	hid := hData["id"].(string)
	if hData["status"] != "awaiting_approval" {
		t.Fatalf("expected awaiting_approval, got %v", hData["status"])
	}

	// 5. Claim MUST fail with 409 while awaiting_approval!
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/claim", `{}`, conTok, nil)
	if code != http.StatusConflict {
		t.Fatalf("expected 409 claiming awaiting_approval handoff, got %d", code)
	}

	// 6. Approve token transitions awaiting_approval -> pending.
	code, appResp := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/approve", `{}`, appTok, nil)
	if code != http.StatusOK || appResp["data"].(map[string]any)["handoff"].(map[string]any)["status"] != "pending" {
		t.Fatalf("approve failed: %d %v", code, appResp)
	}

	// 7. Claim succeeds atomically; second concurrent claim gets 409 Conflict!
	code, claimResp := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/claim", `{"lease_seconds":60}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("claim failed: %d %v", code, claimResp)
	}
	claimToken := claimResp["data"].(map[string]any)["claim_token"].(string)

	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/claim", `{}`, conTok, nil)
	if code != http.StatusConflict {
		t.Fatalf("expected 409 on double claim, got %d", code)
	}

	// 8. Wrong claim_token rejected with 403 on heartbeat/complete.
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/heartbeat", `{"claim_token":"wrong"}`, conTok, nil)
	if code != http.StatusForbidden {
		t.Fatalf("expected 403 on wrong claim_token, got %d", code)
	}

	// 9. Valid heartbeat succeeds.
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/heartbeat", `{"claim_token":"`+claimToken+`","lease_seconds":120}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("heartbeat failed: %d", code)
	}

	// 10. Fail with requeue=true returns handoff to pending, then re-claim works!
	code, failResp := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/fail", `{"claim_token":"`+claimToken+`","requeue":true}`, conTok, nil)
	if code != http.StatusOK || failResp["data"].(map[string]any)["handoff"].(map[string]any)["status"] != "pending" {
		t.Fatalf("fail requeue failed: %d %v", code, failResp)
	}

	code, claimResp2 := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/claim", `{}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("re-claim failed: %d %v", code, claimResp2)
	}
	claimToken2 := claimResp2["data"].(map[string]any)["claim_token"].(string)

	// 11. Complete with burn_on_complete=true marks completed AND immediately revokes source share!
	code, compResp := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid+"/complete",
		`{"claim_token":"`+claimToken2+`","result_share_id":"RES999"}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("complete failed: %d %v", code, compResp)
	}
	if compResp["data"].(map[string]any)["burned"] != true {
		t.Fatalf("expected burned=true, got %v", compResp)
	}
	code, _ = doJSON(t, srv, http.MethodGet, "/api/share/"+shareID, "", "", nil)
	if code != http.StatusNotFound {
		t.Fatalf("expected burned share to return 404, got %d", code)
	}

	// 12. Lease expiry recovery test: force lease_until in the past and verify re-claim works!
	code, shareResp2 := doJSON(t, srv, http.MethodPost, "/api/files",
		`{"encrypted_data":{"ciphertext":"Y3Qy","iv":"aXY=","salt":"c2FsdA=="}}`, "", nil)
	shareID2 := shareResp2["data"].(map[string]any)["id"].(string)
	code, pubResp2 := doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs", `{"share_id":"`+shareID2+`"}`, pubTok, nil)
	hid2 := pubResp2["data"].(map[string]any)["handoff"].(map[string]any)["id"].(string)
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid2+"/claim", `{"lease_seconds":10}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("claim hid2 failed: %d", code)
	}
	// Expire lease in DB directly.
	if _, err := srv.db.Exec(`UPDATE handoffs SET lease_until = ? WHERE id = ?`, time.Now().UTC().Unix()-5, hid2); err != nil {
		t.Fatal(err)
	}
	code, listResp := doJSON(t, srv, http.MethodGet, "/api/channels/eng-pipe/handoffs?status=pending", "", conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("list pending: %d", code)
	}
	items := listResp["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != hid2 {
		t.Fatalf("expected expired-lease handoff in pending list, got %v", items)
	}
	code, _ = doJSON(t, srv, http.MethodPost, "/api/channels/eng-pipe/handoffs/"+hid2+"/claim", `{}`, conTok, nil)
	if code != http.StatusOK {
		t.Fatalf("expected expired lease to be re-claimable, got %d", code)
	}

	// 13. Revoke consume token -> subsequent calls return 401!
	code, _ = doJSON(t, srv, http.MethodDelete, "/api/admin/channels/eng-pipe/tokens/"+conTokID, "", "", cookie)
	if code != http.StatusOK {
		t.Fatalf("revoke token failed: %d", code)
	}
	code, _ = doJSON(t, srv, http.MethodGet, "/api/channels/eng-pipe/handoffs", "", conTok, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revocation, got %d", code)
	}
}
