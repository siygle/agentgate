# Plan 3: Human-in-the-Loop (HITL) Approval Gate & Native MCP Server

Spec: `docs/superpowers/specs/2026-12-06-agent-bridge-design.md` (§6)
Depends on: Plan 1 & Plan 2

## Goal

Add optional human approval gates inside the existing `/s/{id}` host chrome for
high-risk agent handoffs, and ship a built-in `agentgate mcp` stdio MCP server
so MCP-capable coding agents can exchange verified handoffs natively.

## Tasks

### Task 1: HITL Approval API (Go server + Worker)
- Add `POST /api/channels/{ch}/handoffs/{hid}/approve` and `POST /api/channels/{ch}/handoffs/{hid}/reject` (admin session or `approve`-scoped channel token).
- Add `GET /api/share/{id}/handoff-status` (authenticated via admin session or approve token; returns `404` otherwise to prevent metadata probing) so the `/s/{id}` host chrome can render the approval banner when applicable.
- Enforce `409 Conflict` on `claim` while status is `awaiting_approval` or `rejected`.
- Add contract tests in `test/contract/run.mjs`.

### Task 2: HITL Approval Banner in `/s/{id}` host chrome
- Update `web/static/js/shell.js` (host chrome only — never inside the untrusted iframe) to detect `#approve=<token>` or active admin session for an `awaiting_approval` handoff and render an Approval Banner (`Approve for Agent` / `Reject & Revoke`) with EN / zh-TW i18n strings.
- Ensure iframe `postMessage` bridge has zero capability to invoke approval or read the approve token.

### Task 3: Built-in stdio MCP Server (`agentgate mcp`)
- Implement lightweight JSON-RPC 2.0 MCP server in `internal/mcp` (no heavy external dependencies) exposing:
  - `agentgate_whoami`
  - `agentgate_handoff_push`
  - `agentgate_handoff_pull`
  - `agentgate_inbox_poll`
  - `agentgate_handoff_claim`
  - `agentgate_handoff_complete`
  - `agentgate_handoff_fail`
- Enforce `--workdir` sandbox boundary on `pull` writes, fail-closed signature verification, secret scanning, and structured `trust` / `untrusted_data` response framing.
- Add unit & stdio integration tests in `internal/mcp/mcp_test.go`.

### Task 4: Agent discovery & documentation
- Update `/llms.txt` and `/llms-full.txt` (both Go `internal/server/handlers_llms.go` and Worker `worker/src/llms.ts`).
- Add multi-agent `SKILL.md` and MCP configuration snippets to `docs/agents.md`.
