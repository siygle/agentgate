package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/siygle/agentgate/internal/db"
	"github.com/siygle/agentgate/internal/server"
)

func startAdminTestServer(t *testing.T) (*httptest.Server, *http.Cookie) {
	t.Helper()
	sqlDB, err := db.Open(filepath.Join(t.TempDir(), "inbox.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	srv := server.New(sqlDB, "http://127.0.0.1", fstest.MapFS{}, nil, server.AdminConfig{
		SessionSecret: "inbox-test-secret-0123456789",
		OwnerKey:      "inbox-owner-key",
	})
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)

	resp, err := ts.Client().Post(ts.URL+"/api/admin/login/owner-key", "application/json", bytes.NewBufferString(`{"key":"inbox-owner-key"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin login failed: %v", err)
	}
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == "agentgate_admin" {
			return ts, c
		}
	}
	t.Fatal("missing admin cookie")
	return nil, nil
}

func TestEndToEndChannelInboxWorkflow(t *testing.T) {
	ts, cookie := startAdminTestServer(t)

	// 1. Admin creates a channel.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/channels", bytes.NewBufferString(`{"id":"build-bus","label":"Build Bus"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create channel failed: %v %v", err, resp)
	}
	var chResp struct {
		Data struct {
			Tokens map[string]struct {
				Token string `json:"token"`
			} `json:"tokens"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&chResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	pubTok := chResp.Data.Tokens["publish"].Token
	conTok := chResp.Data.Tokens["consume"].Token

	// 2. Setup Alice & Bob identities and mutual trust.
	aliceHome := filepath.Join(t.TempDir(), "alice")
	bobHome := filepath.Join(t.TempDir(), "bob")

	t.Setenv("AGENTGATE_HOME", aliceHome)
	_, aliceCard, err := initAgentIdentity("alice", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTGATE_HOME", bobHome)
	_, bobCard, err := initAgentIdentity("bob", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addTrustedPeer("alice", aliceCard); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTGATE_HOME", aliceHome)
	if _, err := addTrustedPeer("bob", bobCard); err != nil {
		t.Fatal(err)
	}

	// 3. Alice pushes a signed, encrypted handoff directly to channel "build-bus" with --burn.
	spec := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(spec, []byte("# Ship Phase 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pushRes, err := executeHandoffPush(ts.Client(), handoffPushOpts{
		Server:         ts.URL,
		Recipients:     []string{"bob"},
		Intent:         "implement",
		Summary:        "Deliver channel inbox",
		Channel:        "build-bus",
		ChannelToken:   pubTok,
		BurnOnComplete: true,
		Paths:          []string{spec},
	})
	if err != nil {
		t.Fatalf("push to channel failed: %v", err)
	}
	if pushRes.ChannelHandoffID == "" || pushRes.ChannelStatus != "pending" {
		t.Fatalf("unexpected channel push result: %+v", pushRes)
	}

	// 4. Bob lists his pending inbox items with --mine.
	t.Setenv("AGENTGATE_HOME", bobHome)
	items, err := executeInboxList(ts.Client(), inboxListOpts{
		Server:  ts.URL,
		Channel: "build-bus",
		Token:   conTok,
		Status:  "pending",
		Mine:    true,
	})
	if err != nil || len(items) != 1 || items[0].ID != pushRes.ChannelHandoffID {
		t.Fatalf("inbox list --mine failed: items=%+v err=%v", items, err)
	}

	// 5. Bob claims + pulls + verifies + extracts in one step.
	outDir := filepath.Join(t.TempDir(), "bob-work")
	claimRes, err := executeInboxClaim(ts.Client(), inboxClaimOpts{
		Server:       ts.URL,
		Channel:      "build-bus",
		Token:        conTok,
		HandoffID:    pushRes.ChannelHandoffID,
		OutDir:       outDir,
		ExpectedFrom: "alice",
	})
	if err != nil {
		t.Fatalf("inbox claim failed: %v", err)
	}
	if claimRes.ClaimToken == "" || claimRes.Pull == nil || !claimRes.Pull.Trust.Trusted {
		t.Fatalf("unexpected claim result: %+v", claimRes)
	}
	got, err := os.ReadFile(filepath.Join(outDir, "plan.md"))
	if err != nil || !strings.Contains(string(got), "Ship Phase 2") {
		t.Fatalf("extracted plan.md mismatch: (%q, %v)", string(got), err)
	}

	// 6. Bob completes the handoff -> source share is burned (404)!
	compRes, err := executeInboxComplete(ts.Client(), inboxCompleteOpts{
		Server:        ts.URL,
		Channel:       "build-bus",
		Token:         conTok,
		HandoffID:     pushRes.ChannelHandoffID,
		ClaimToken:    claimRes.ClaimToken,
		ResultShareID: "RES123",
	})
	if err != nil || !compRes.Burned || compRes.Handoff.Status != "completed" {
		t.Fatalf("inbox complete failed: res=%+v err=%v", compRes, err)
	}

	checkResp, err := ts.Client().Get(ts.URL + "/api/share/" + pushRes.ShareID)
	if err != nil {
		t.Fatal(err)
	}
	checkResp.Body.Close()
	if checkResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected burned share to return 404, got %d", checkResp.StatusCode)
	}
}
