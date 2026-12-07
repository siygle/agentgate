package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPSetupAllClientsNonDestructiveAndPair(t *testing.T) {
	fakeHome := t.TempDir()
	workDir := t.TempDir()

	// Pre-populate realistic existing configs across clients:
	// 1. Empty mcp_config.json for Antigravity (0 bytes).
	agyPath := filepath.Join(fakeHome, ".gemini", "config", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(agyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyPath, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Existing ~/.claude.json with unrelated keys + another MCP server.
	claudePath := filepath.Join(fakeHome, ".claude.json")
	claudeInit := `{"theme":"dark","mcpServers":{"existing":{"command":"foo"}}}`
	if err := os.WriteFile(claudePath, []byte(claudeInit), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Existing ~/.codex/config.toml with unrelated sections.
	codexPath := filepath.Join(fakeHome, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	codexInit := "[features]\nmulti_agent = true\n\n[tui]\ntheme = \"dark\"\n"
	if err := os.WriteFile(codexPath, []byte(codexInit), 0o600); err != nil {
		t.Fatal(err)
	}

	// 4. Existing ~/.config/opencode/opencode.json with unrelated keys.
	opencodePath := filepath.Join(fakeHome, ".config", "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(opencodePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(opencodePath, []byte(`{"model":"test-model"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Dry-run first must NOT write anything.
	dryRes, err := executeMCPSetup(mcpSetupOpts{
		Clients:  []string{"auto"},
		Server:   "https://gate.example.com",
		Channel:  "eng-bus",
		Token:    "agch_secret_token_0123456789abcdefghijklmnopqrstuvwxyz",
		Workdir:  workDir,
		BinPath:  "/usr/local/bin/agentgate",
		Pair:     true,
		DryRun:   true,
		UserHome: fakeHome,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if len(dryRes) != 4 {
		t.Fatalf("expected 4 auto-detected clients, got %d: %+v", len(dryRes), dryRes)
	}
	if b, _ := os.ReadFile(agyPath); len(b) != 0 {
		t.Fatalf("dry-run should not have modified %s", agyPath)
	}

	// Real setup run with --client auto --pair.
	results, err := executeMCPSetup(mcpSetupOpts{
		Clients:  []string{"auto"},
		Server:   "https://gate.example.com",
		Channel:  "eng-bus",
		Token:    "agch_secret_token_0123456789abcdefghijklmnopqrstuvwxyz",
		Workdir:  workDir,
		BinPath:  "/usr/local/bin/agentgate",
		Pair:     true,
		UserHome: fakeHome,
	})
	if err != nil {
		t.Fatalf("executeMCPSetup failed: %v", err)
	}
	if len(results) != 4 {
		t.Fatalf("expected 4 configured clients, got %d", len(results))
	}

	// Verify output JSON never leaks the token!
	outJSON, _ := json.Marshal(results)
	if strings.Contains(string(outJSON), "agch_secret_token") {
		t.Fatalf("setup result leaked channel token: %s", string(outJSON))
	}

	// Verify Claude config preserved existing keys AND sibling MCP server, with mode 0600.
	st, err := os.Stat(claudePath)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on %s, got %v %v", claudePath, st, err)
	}
	var claudeDoc map[string]any
	rawClaude, _ := os.ReadFile(claudePath)
	if err := json.Unmarshal(rawClaude, &claudeDoc); err != nil {
		t.Fatalf("parse updated claude.json: %v", err)
	}
	if claudeDoc["theme"] != "dark" {
		t.Fatalf("claude.json lost unrelated key: %+v", claudeDoc)
	}
	ms := claudeDoc["mcpServers"].(map[string]any)
	if ms["existing"] == nil || ms["agentgate"] == nil {
		t.Fatalf("claude.json missing sibling or agentgate MCP: %+v", ms)
	}

	// Verify Antigravity empty file became valid JSON with agentgate MCP.
	var agyDoc map[string]any
	rawAgy, _ := os.ReadFile(agyPath)
	if err := json.Unmarshal(rawAgy, &agyDoc); err != nil {
		t.Fatalf("parse updated antigravity mcp_config.json: %v", err)
	}
	if agyDoc["mcpServers"].(map[string]any)["agentgate"] == nil {
		t.Fatalf("missing agentgate in antigravity config: %+v", agyDoc)
	}

	// Verify OpenCode uses `mcp.agentgate` with array command & `environment`.
	var ocDoc map[string]any
	rawOC, _ := os.ReadFile(opencodePath)
	if err := json.Unmarshal(rawOC, &ocDoc); err != nil {
		t.Fatalf("parse updated opencode.json: %v", err)
	}
	if ocDoc["model"] != "test-model" {
		t.Fatalf("opencode.json lost model key")
	}
	ocEntry := ocDoc["mcp"].(map[string]any)["agentgate"].(map[string]any)
	if ocEntry["type"] != "local" || ocEntry["environment"] == nil {
		t.Fatalf("unexpected opencode MCP entry: %+v", ocEntry)
	}

	// Verify Codex TOML preserved [features] and [tui] AND idempotency on second run!
	_, err = executeMCPSetup(mcpSetupOpts{
		Clients:  []string{"codex"},
		Server:   "https://gate2.example.com",
		Workdir:  workDir,
		BinPath:  "/usr/local/bin/agentgate",
		UserHome: fakeHome,
	})
	if err != nil {
		t.Fatalf("idempotent codex re-run failed: %v", err)
	}
	rawCodex, _ := os.ReadFile(codexPath)
	codexStr := string(rawCodex)
	if !strings.Contains(codexStr, "[features]") || !strings.Contains(codexStr, "multi_agent = true") {
		t.Fatalf("codex config lost existing sections:\n%s", codexStr)
	}
	if strings.Count(codexStr, "[mcp_servers.agentgate]") != 1 {
		t.Fatalf("expected exactly one [mcp_servers.agentgate] section after re-run:\n%s", codexStr)
	}
	if !strings.Contains(codexStr, "https://gate2.example.com") {
		t.Fatalf("expected updated server URL in codex config:\n%s", codexStr)
	}

	// Verify --pair mutually trusted claude <-> codex in their isolated homes!
	t.Setenv("AGENTGATE_HOME", filepath.Join(fakeHome, ".agentgate-claude"))
	claudePeers, err := loadTrustedPeers()
	if err != nil {
		t.Fatal(err)
	}
	if len(claudePeers) != 3 {
		t.Fatalf("expected claude to trust 3 paired peers, got %d: %+v", len(claudePeers), claudePeers)
	}
}
