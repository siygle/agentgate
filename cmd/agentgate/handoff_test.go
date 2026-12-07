package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/siygle/agentgate/internal/db"
	"github.com/siygle/agentgate/internal/server"
)

func startTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	sqlDB, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	var ts *httptest.Server
	srv := server.New(sqlDB, "http://127.0.0.1", fstest.MapFS{}, nil, server.AdminConfig{})
	ts = httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts
}

func TestEndToEndAgentHandoffFlow(t *testing.T) {
	ts := startTestServer(t)

	aliceHome := filepath.Join(t.TempDir(), "alice-home")
	bobHome := filepath.Join(t.TempDir(), "bob-home")
	eveHome := filepath.Join(t.TempDir(), "eve-home")

	// 1. Initialize three separate agent identities using AGENTGATE_HOME isolation.
	t.Setenv("AGENTGATE_HOME", aliceHome)
	aliceRec, aliceCard, err := initAgentIdentity("architect-alice", "", false)
	if err != nil {
		t.Fatalf("alice init: %v", err)
	}

	t.Setenv("AGENTGATE_HOME", bobHome)
	bobRec, bobCard, err := initAgentIdentity("coder-bob", "bob-identity-pass", false)
	if err != nil {
		t.Fatalf("bob init: %v", err)
	}

	t.Setenv("AGENTGATE_HOME", eveHome)
	if _, _, err := initAgentIdentity("eve", "", false); err != nil {
		t.Fatalf("eve init: %v", err)
	}

	// 2. Mutual trust exchange between Alice and Bob.
	t.Setenv("AGENTGATE_HOME", aliceHome)
	if _, err := addTrustedPeer("bob", bobCard); err != nil {
		t.Fatalf("alice trust bob: %v", err)
	}
	t.Setenv("AGENTGATE_HOME", bobHome)
	if _, err := addTrustedPeer("alice", aliceCard); err != nil {
		t.Fatalf("bob trust alice: %v", err)
	}

	// 3. Prepare workspace files (including a secret file to test scanner + .agentgateignore).
	workDir := t.TempDir()
	specPath := filepath.Join(workDir, "spec.md")
	if err := os.WriteFile(specPath, []byte("# Design\nBuild auth middleware.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(workDir, ".env")
	if err := os.WriteFile(envPath, []byte("SECRET_KEY=supersecretvalue123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Secret scanner MUST block uploading workDir when .env is present.
	t.Setenv("AGENTGATE_HOME", aliceHome)
	if _, err := executeHandoffPush(ts.Client(), handoffPushOpts{
		Server:     ts.URL,
		Recipients: []string{"bob"},
		Intent:     "implement",
		Paths:      []string{workDir},
	}); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected secret scanner to block .env upload, got err=%v", err)
	}

	// 5. Add .agentgateignore for .env, then push succeeds (dual-wrapped with passphrase for human preview too!).
	if err := os.WriteFile(filepath.Join(workDir, ".agentgateignore"), []byte(".env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pushRes, err := executeHandoffPush(ts.Client(), handoffPushOpts{
		Server:     ts.URL,
		Recipients: []string{"bob"},
		Intent:     "implement",
		Title:      "Auth Middleware Spec",
		Summary:    "Implement JWT middleware per spec.md",
		Passphrase: "human-preview-pass",
		Paths:      []string{workDir},
	})
	if err != nil {
		t.Fatalf("executeHandoffPush failed: %v", err)
	}
	if pushRes.ShareID == "" || pushRes.HandoffID == "" || pushRes.SenderKID != aliceRec.KID {
		t.Fatalf("unexpected push result: %+v", pushRes)
	}
	if len(pushRes.Recipients) != 1 || pushRes.Recipients[0] != bobRec.KID {
		t.Fatalf("unexpected recipients: %+v", pushRes.Recipients)
	}

	// 6. Eve CANNOT decrypt the handoff (wrong key, no passphrase).
	t.Setenv("AGENTGATE_HOME", eveHome)
	if _, err := executePull(ts.Client(), pullOpts{
		Ref:    pushRes.PreviewURL,
		Server: ts.URL,
	}); err == nil {
		t.Fatal("expected Eve to fail decryption")
	}

	// 7. Bob pulls, unlocks his passphrase-protected identity, verifies Alice's Ed25519 signature,
	//    and safely extracts into bobOutDir.
	t.Setenv("AGENTGATE_HOME", bobHome)
	bobOut := filepath.Join(t.TempDir(), "inbox")
	pullRes, err := executePull(ts.Client(), pullOpts{
		Ref:          pushRes.PreviewURL,
		Server:       ts.URL,
		OutDir:       bobOut,
		ExpectedFrom: "alice",
		IdentityPass: "bob-identity-pass",
	})
	if err != nil {
		t.Fatalf("bob pull failed: %v", err)
	}
	if !pullRes.Trust.SignatureValid || !pullRes.Trust.Trusted || pullRes.Trust.TrustedName != "alice" {
		t.Fatalf("unexpected trust info: %+v", pullRes.Trust)
	}
	if pullRes.UntrustedData.Handoff == nil || pullRes.UntrustedData.Handoff.Intent != "implement" {
		t.Fatalf("unexpected handoff metadata: %+v", pullRes.UntrustedData.Handoff)
	}
	gotSpec, err := os.ReadFile(filepath.Join(bobOut, "spec.md"))
	if err != nil || !strings.Contains(string(gotSpec), "Build auth middleware.") {
		t.Fatalf("extracted spec.md mismatch: (%q, %v)", string(gotSpec), err)
	}
	if _, err := os.Stat(filepath.Join(bobOut, ".env")); !os.IsNotExist(err) {
		t.Fatal(".env should have been excluded by .agentgateignore")
	}

	// 8. If Bob removes Alice from trust store, pull MUST fail closed!
	if _, err := removeTrustedPeer("alice"); err != nil {
		t.Fatalf("removeTrustedPeer: %v", err)
	}
	if _, err := executePull(ts.Client(), pullOpts{
		Ref:          pushRes.PreviewURL,
		Server:       ts.URL,
		IdentityPass: "bob-identity-pass",
	}); err == nil || !strings.Contains(err.Error(), "untrusted sender") {
		t.Fatalf("expected fail-closed untrusted sender error, got: %v", err)
	}

	// 9. Human with passphrase can still decrypt (dual-wrap), and if untrusted, must pass --allow-unverified.
	t.Setenv("AGENTGATE_HOME", eveHome)
	humanPull, err := executePull(ts.Client(), pullOpts{
		Ref:             pushRes.PreviewURL,
		Server:          ts.URL,
		Passphrase:      "human-preview-pass",
		AllowUnverified: true,
	})
	if err != nil {
		t.Fatalf("dual-wrap passphrase pull failed: %v", err)
	}
	if !humanPull.Trust.SignatureValid || humanPull.Trust.Trusted {
		t.Fatalf("expected valid signature but untrusted peer for human fallback: %+v", humanPull.Trust)
	}
}

func TestRecipientOnlyHandoffWorksOnRealServer(t *testing.T) {
	ts := startTestServer(t)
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

	file := filepath.Join(t.TempDir(), "task.txt")
	if err := os.WriteFile(file, []byte("hello bob"), 0o600); err != nil {
		t.Fatal(err)
	}

	// No passphrase at all — pure public-key recipient-only envelope!
	pushRes, err := executeHandoffPush(ts.Client(), handoffPushOpts{
		Server:     ts.URL,
		Recipients: []string{"bob"},
		Intent:     "review",
		Paths:      []string{file},
	})
	if err != nil {
		t.Fatalf("recipient-only push failed: %v", err)
	}

	t.Setenv("AGENTGATE_HOME", bobHome)
	pullRes, err := executePull(ts.Client(), pullOpts{
		Ref:    pushRes.ShareID,
		Server: ts.URL,
	})
	if err != nil {
		t.Fatalf("recipient-only pull failed: %v", err)
	}
	if len(pullRes.UntrustedData.Files) != 1 || pullRes.UntrustedData.Files[0].Content != "hello bob" {
		t.Fatalf("unexpected pulled files: %+v", pullRes.UntrustedData.Files)
	}
}
