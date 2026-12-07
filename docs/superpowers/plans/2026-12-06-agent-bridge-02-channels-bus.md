# Plan 2: Zero-Knowledge Channel / Inbox Bus & Atomic Claim Leases

Spec: `docs/superpowers/specs/2026-12-06-agent-bridge-design.md` (§5)
Depends on: Plan 1 (`2026-12-06-agent-bridge-01-identity-handoff-pull.md`)

## Goal

Add an opt-in, zero-knowledge asynchronous channel & handoff state machine
identically across both Go/SQLite and Cloudflare Workers/D1 backends, enabling
multi-agent pipelines with scoped capability tokens and atomic claim leases.

## Tasks

### Task 1: Database migrations & store layer (Go SQLite + Worker D1)
- Add idempotent `channels`, `channel_tokens`, and `handoffs` tables + indexes in `internal/db/db.go`.
- Add `worker/migrations/0003_agent_bridge.sql` with matching schema.
- Implement DB queries in `internal/db/channels.go` and `worker/src/channels_store.ts`:
  - Channel CRUD, token mint/verify (SHA-256 constant-time hash) / revoke.
  - Handoff create, list (with status/recipient_kid filters and expired-lease projection), atomic `claim` (conditional `UPDATE ... WHERE status='pending' OR (status='claimed' AND lease_until <= ?)`), `heartbeat`, `complete` (with optional `burn_on_complete` share revocation), `fail` (with optional `requeue`).
  - Integrate expired handoffs into `internal/cleanup` and Worker scheduled GC.

### Task 2: HTTP API endpoints (Go server + Worker)
- Implement `/api/admin/channels*` (same-origin admin session + Origin CSRF check).
- Implement `/api/channels/{ch}/handoffs*` (Bearer capability token auth enforcing exact scopes `publish`/`consume`/`approve`/`admin`).
- Document all endpoints in `docs/api-contract.md`.
- Extend `test/contract/run.mjs` to test channel creation, token scoping, publish, atomic concurrent claim, lease expiry recovery, complete + burn-on-complete, and fail/requeue against BOTH backends.

### Task 3: CLI `inbox` & `channel` commands
- Add `agentgate handoff push --channel <ch> --token <tok>` to publish handoffs directly into a channel.
- Add `agentgate inbox list|watch|claim|complete|fail`.
- Support `AGENTGATE_CHANNEL` and `AGENTGATE_CHANNEL_TOKEN` env vars.

### Task 4: Admin dashboard Channels & Handoffs UI
- Add a Channels & Handoffs view in `web/static/views/admin.html` + `web/static/js/admin.js` (syncing to `worker/public` via `sync-assets`) showing channel tokens, active/pending/claimed handoffs, lineage links, and revoke actions.
