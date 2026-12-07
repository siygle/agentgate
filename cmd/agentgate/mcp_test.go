package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func callMCPStdio(t *testing.T, cfg mcpConfig, requests ...string) []jsonRPCResponse {
	t.Helper()
	in := strings.NewReader(strings.Join(requests, "\n") + "\n")
	var out bytes.Buffer
	if err := serveMCPStdio(in, &out, cfg); err != nil {
		t.Fatalf("serveMCPStdio: %v", err)
	}
	var resps []jsonRPCResponse
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r jsonRPCResponse
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func TestMCPStdioEndToEndAndGuardrails(t *testing.T) {
	ts, cookie := startAdminTestServer(t)

	// Create channel via admin API.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/channels", bytes.NewBufferString(`{"id":"mcp-bus"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	resp, err := ts.Client().Do(req)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create channel: %v", err)
	}
	var chData struct {
		Data struct {
			Tokens map[string]struct {
				Token string `json:"token"`
			} `json:"tokens"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&chData)
	resp.Body.Close()
	pubTok := chData.Data.Tokens["publish"].Token
	conTok := chData.Data.Tokens["consume"].Token

	// Setup Alice (planner) and Bob (coder) with separate AGENTGATE_HOME + workdirs.
	aliceHome := filepath.Join(t.TempDir(), "alice-home")
	bobHome := filepath.Join(t.TempDir(), "bob-home")
	aliceWD := t.TempDir()
	bobWD := t.TempDir()
	outsideFile := filepath.Join(t.TempDir(), "secret-outside.txt")
	if err := os.WriteFile(outsideFile, []byte("cannot escape"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGENTGATE_HOME", aliceHome)
	_, aliceCard, err := initAgentIdentity("mcp-alice", "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTGATE_HOME", bobHome)
	_, bobCard, err := initAgentIdentity("mcp-bob", "", false)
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

	if err := os.WriteFile(filepath.Join(aliceWD, "design.md"), []byte("# MCP Handoff\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	aliceCfg := mcpConfig{
		Server:       ts.URL,
		Channel:      "mcp-bus",
		ChannelToken: pubTok,
		Workdir:      aliceWD,
		HTTPClient:   ts.Client(),
	}

	// 1. Handshake + tools/list + whoami + push outside workdir (blocked) + valid push.
	resps := callMCPStdio(t, aliceCfg,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"agentgate_whoami","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"agentgate_handoff_push","arguments":{"to":["bob"],"paths":[`+jsonStr(outsideFile)+`]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"agentgate_handoff_push","arguments":{"to":["bob"],"paths":["design.md"],"intent":"implement","burn_on_complete":true}}}`,
	)
	if len(resps) != 5 {
		t.Fatalf("expected 5 responses (notification skipped), got %d", len(resps))
	}

	// Verify whoami does NOT expose private keys.
	whoamiJSON, _ := json.Marshal(resps[2].Result)
	if strings.Contains(string(whoamiJSON), "sign_priv") || strings.Contains(string(whoamiJSON), "enc_priv") {
		t.Fatalf("whoami leaked private keys: %s", string(whoamiJSON))
	}

	// Verify outside-workdir push was blocked (isError: true).
	r4 := resps[3].Result.(map[string]any)
	if r4["isError"] != true {
		t.Fatalf("expected workdir escape push to fail, got %+v", r4)
	}

	// Parse successful push result.
	r5 := resps[4].Result.(map[string]any)
	if r5["isError"] == true {
		t.Fatalf("expected valid MCP push to succeed, got %+v", r5)
	}
	pushText := r5["content"].([]any)[0].(map[string]any)["text"].(string)
	var pushRes handoffPushResult
	if err := json.Unmarshal([]byte(pushText), &pushRes); err != nil {
		t.Fatalf("parse push text: %v", err)
	}
	if pushRes.ChannelHandoffID == "" {
		t.Fatalf("expected channel_handoff_id, got %+v", pushRes)
	}

	// 2. Bob uses MCP to poll, try escaping workdir (blocked), claim + extract, and complete!
	t.Setenv("AGENTGATE_HOME", bobHome)
	bobCfg := mcpConfig{
		Server:       ts.URL,
		Channel:      "mcp-bus",
		ChannelToken: conTok,
		Workdir:      bobWD,
		HTTPClient:   ts.Client(),
	}

	bobResps := callMCPStdio(t, bobCfg,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"agentgate_inbox_poll","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"agentgate_handoff_claim","arguments":{"handoff_id":`+jsonStr(pushRes.ChannelHandoffID)+`,"out_dir":"../escape"}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"agentgate_handoff_claim","arguments":{"handoff_id":`+jsonStr(pushRes.ChannelHandoffID)+`,"out_dir":"inbox","from":"alice"}}}`,
	)
	if len(bobResps) != 3 {
		t.Fatalf("expected 3 bob responses, got %d", len(bobResps))
	}
	if bobResps[1].Result.(map[string]any)["isError"] != true {
		t.Fatalf("expected ../escape out_dir to be blocked by workdir boundary, got %+v", bobResps[1].Result)
	}
	claimContent := bobResps[2].Result.(map[string]any)
	if claimContent["isError"] == true {
		t.Fatalf("expected MCP claim to succeed, got %+v", claimContent)
	}
	claimText := claimContent["content"].([]any)[0].(map[string]any)["text"].(string)
	var claimRes inboxClaimResult
	if err := json.Unmarshal([]byte(claimText), &claimRes); err != nil {
		t.Fatalf("parse claim result: %v", err)
	}
	if claimRes.ClaimToken == "" || claimRes.Pull == nil || !claimRes.Pull.Trust.Trusted {
		t.Fatalf("unexpected MCP claim result: %+v", claimRes)
	}
	gotDesign, err := os.ReadFile(filepath.Join(bobWD, "inbox", "design.md"))
	if err != nil || !strings.Contains(string(gotDesign), "MCP Handoff") {
		t.Fatalf("extracted design.md mismatch: (%q, %v)", string(gotDesign), err)
	}

	// Complete via MCP -> burns share!
	compResps := callMCPStdio(t, bobCfg,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"agentgate_handoff_complete","arguments":{"handoff_id":`+jsonStr(pushRes.ChannelHandoffID)+`,"claim_token":`+jsonStr(claimRes.ClaimToken)+`}}}`,
	)
	if compResps[0].Result.(map[string]any)["isError"] == true {
		t.Fatalf("MCP complete failed: %+v", compResps[0].Result)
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

func jsonStr(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
