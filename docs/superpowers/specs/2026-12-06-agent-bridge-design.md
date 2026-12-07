# Design: Agent-to-Agent Bridge (Secure Handoffs, Zero-Knowledge Bus, HITL Gate & MCP)

Date: 2026-12-06
Status: Approved (Phase 1 active)

## 1. Goal

Extend AgentGate from a one-way **Agent → Human** encrypted preview tool into a
secure, zero-knowledge **Agent ↔ Agent (with Human-in-the-Loop)** collaboration
bridge, allowing one coding/automation agent to hand off documents, code, plans,
or structured data to another agent without exposing plaintext to the server or
weakening existing security guarantees.

## 2. Backward-Compatibility Contract

**Zero breaking changes.** All new functionality is strictly additive and opt-in:

1. **Existing CLI & workflows unchanged:** `git-latest`, `git-staged`, `files`,
   `docs`, `plan`, `artifact`, `webapp`, `list`, `rekey`, and `recovery-keygen`
   retain their exact flags, env vars (`AGENTGATE_SERVER`, `AGENTGATE_PASSPHRASE`),
   and output behavior.
2. **Existing shares & URLs unchanged:** All v1 and v2 shares at `/s/{id}` and
   permanent legacy prefixes (`/p/`, `/f/`, `/app/`, `/plan/`, `/d/`) continue to
   decrypt and render identically.
3. **Envelope extension is additive:** Multi-recipient public-key wraps
   (`wrap_recipients`) are optional fields on the existing `v: 2` envelope.
   Existing servers store `encrypted_data` verbatim, so **Phase 1 works against
   already-deployed v1.2.0 Go and Cloudflare Worker servers with zero server
   changes**.
4. **Server bus & HITL are opt-in:** Phase 2/3 channel tables and endpoints are
   isolated in new tables (`channels`, `channel_tokens`, `handoffs`) and do not
   alter `/api/diff`, `/api/files`, or `/api/share`.

## 3. Threat Model & Security Controls

When the consumer of a share changes from a **human behind a network-less browser
sandbox** to an **AI agent with filesystem and tool execution privileges**, six
primary threats emerge:

| # | Threat | Control |
|---|--------|---------|
| 1 | **Indirect Prompt Injection** (malicious instructions hidden inside a handoff hijacking the receiving agent) | Fail-closed **Ed25519 sender signature verification** against a local `trusted_agents` allowlist; explicit separation of `trust` metadata vs `untrusted_data` in CLI `--json` and MCP responses; optional **HITL approval gate** before high-risk handoffs unlock. |
| 2 | **Shared Passphrase Blast Radius** (one compromised agent exposes all traffic and impersonates others) | Per-agent asymmetric identity (**Ed25519** signing + **ECDH P-256** encryption). Multi-recipient **DEK wrapping** (`wrap_recipients`) ensures only intended recipients (plus optional human passphrase / recovery key) can decrypt. |
| 3 | **Pull-Side Filesystem Attacks** (path traversal, Zip-Slip, symlinks, `.git/hooks` overwrite, executable bits, decompression bombs) | Strict relative-path normalization (reject absolute paths, `..`, NUL/control chars, `.git/**`, symlinks along destination), no-overwrite default (`--force` required), forced `0644` file mode, hard caps on file count (500) and total decoded size (50 MB). |
| 4 | **Queue Abuse, Spam & Replay** (unauthenticated flood of malicious tasks, double-processing, replay of old handoffs) | Phase 1: Ed25519 signature binds `handoff.id` (nonce), `created_at`, `expires_at`, `recipients`, and SHA-256 of every file. Phase 2: scoped **capability tokens** (`publish`, `consume`, `approve`, `admin`, stored as SHA-256 hashes) and **atomic claim leases** (`lease_until`). |
| 5 | **Accidental Secret Exfiltration** (Agent A bundling `.env` or API keys to a lower-trust Agent B) | Pre-upload **local secret scanner** (private keys, AWS/GitHub/OpenAI/Anthropic/Slack/Cloudflare tokens, `.env` filenames) blocks by default unless `--allow-secrets` is passed; respects `.agentgateignore` and supports `--dry-run`. |
| 6 | **Server Metadata & Content Leakage** (compromised server observing prompts, filenames, or agent graph) | All handoff metadata, filenames, summaries, and sender signatures live **inside the AES-256-GCM ciphertext**. Server only sees opaque `channel_id`, hashed tokens, share IDs, status, and lease timestamps. |

## 4. Phase 1: Identity, Multi-Recipient Envelope, Signed Handoff & Safe Pull

### 4.1 Agent Identity & Trust Store

Stored under `~/.agentgate/` with mode `0700` dir / `0600` files (overrideable via
`AGENTGATE_HOME` for multi-agent testing and isolated containers):

- **Identity file (`identity.json`):**
  - `agent_id`: human-friendly name (e.g. `planner`, `coder-b`)
  - `kid`: deterministic 16-hex-char fingerprint = `hex(sha256(enc_pub || sign_pub))[:16]`
  - `sign_pub` / `sign_priv`: Ed25519 (standard base64, 32B pub / 64B priv)
  - `enc_pub` / `enc_priv`: ECDH P-256 (standard base64, 65B uncompressed pub / PKCS8 DER priv — identical format to `GenerateRecoveryKey`, WebCrypto-compatible)
  - Optional at-rest encryption of private keys (`priv_enc`) under a passphrase via existing `crypto.Encrypt`, unlockable with `-m` / `AGENTGATE_IDENTITY_PASSPHRASE` or interactive prompt.
- **Shareable Public Card (`agpub1:<base64url(json)>`):**
  - Compact, copy-pasteable public bundle `{ v: 1, name, kid, sign_pub, enc_pub }`.
  - Verified on import: `kid` is recomputed from `enc_pub || sign_pub` and must match.
- **Trust store (`trusted_agents.json`):**
  - Explicit local allowlist of peers `{ name, kid, sign_pub, enc_pub, added_at }`.
  - No TOFU (Trust On First Use) auto-trust: unknown senders are rejected by default on `pull`.

### 4.2 v2 Envelope Extension (`internal/crypto/envelope.go`)

```jsonc
{
  "v": 2,
  "ciphertext": "b64",           // AES-256-GCM under random 256-bit DEK
  "iv": "b64",                   // 12B content nonce
  "salt": "b64",                 // PBKDF2 salt (or random 16B sentinel when passphrase-less, preserving server validation)
  "iv_p": "b64",                 // omitted when wrap_pass omitted
  "wrap_pass": "b64",            // optional: DEK wrapped under PBKDF2(passphrase, salt)
  "wrap_recov": {                // optional: offline admin recovery wrap (HKDF info: "agentgate/recovery-wrap/v2")
    "epk": "b64", "iv": "b64", "ct": "b64"
  },
  "wrap_recipients": [           // optional: per-agent ECIES P-256 wraps (HKDF info: "agentgate/recipient-wrap/v2")
    { "kid": "16-hex", "epk": "b64", "iv": "b64", "ct": "b64" }
  ]
}
```

- **Domain separation:** Recipient wraps use HKDF info `"agentgate/recipient-wrap/v2"`,
  distinct from `"agentgate/recovery-wrap/v2"`.
- **Dual-access handoffs:** Supplying both `--to <peer>` and `-p` / `-R` writes
  both `wrap_recipients` and `wrap_pass`, allowing Agent B to decrypt with its
  private key AND a human to preview in `/s/{id}` with the passphrase.
- **Browser viewer safety (`web/static/js/crypto.js`):** When `enc.v === 2 && !enc.wrap_pass`,
  `decryptShare` fails cleanly with a descriptive error (`"encrypted for agent keys only"`).

### 4.3 Signed Handoff Payload (Inside Ciphertext)

```jsonc
{
  "kind": "handoff",
  "schema_version": 1,
  "title": "Auth middleware implementation",
  "handoff": {
    "id": "hnd_<random-hex>",
    "intent": "implement",
    "sender_id": "architect-agent",
    "sender_kid": "a1b2c3d4e5f60708",
    "sender_sign_pub": "<b64>",
    "recipients": ["1122334455667788"],
    "parent_share_id": "ABC123",
    "channel": "",
    "summary": "Implement JWT middleware per spec.md",
    "expected_outputs": ["internal/auth/jwt.go"],
    "created_at": "2026-12-06T12:00:00Z",
    "expires_at": "2026-12-13T12:00:00Z",
    "file_hashes": {
      "spec.md": "<sha256-hex>"
    }
  },
  "files": [
    { "title": "spec.md", "content": "...", "encoding": "" }
  ],
  "signature": "<b64 ed25519 signature>"
}
```

- **Canonical signature:** Ed25519 sign over
  `"agentgate/handoff-sig/v1\n" + canonicalJSON(handoff)`.
- **Integrity binding:** Verification checks:
  1. `len(files) == len(handoff.file_hashes)` and every file's decoded raw bytes match `handoff.file_hashes[file.title]` (and no duplicate titles).
  2. `handoff.sender_kid` matches `ComputeKeyID(enc_pub, sign_pub)` (for trusted peer) and Ed25519 signature verifies under `handoff.sender_sign_pub`.
  3. `handoff.expires_at` (if set) is not in the past (with 5-minute clock skew allowance).
  4. `handoff.sender_sign_pub` matches an entry in `~/.agentgate/trusted_agents.json` (and matches `--from <name>` if specified).

### 4.4 Phase 1 CLI Surface

- `agentgate agent init [--name <id>] [-p <protect-pass>] [--force]`
- `agentgate agent whoami`
- `agentgate agent pubkey`
- `agentgate agent trust add <name> <agpub1:...>`
- `agentgate agent trust list`
- `agentgate agent trust remove <name>`
- `agentgate handoff push --to <peer[,peer2]> [--to-self] [--intent <str>] [--summary <str>] [--title <str>] [--parent <id>] [--expected <csv>] [--passphrase <p>|-R] [--allow-secrets] [--dry-run] [-t ttl|--no-expiry] [-s server] <paths...>`
- `agentgate pull <id|url> [-o <dir>] [--from <peer>] [--allow-unverified] [--force] [--json] [-p passphrase] [-s server]`

### 4.5 Pre-Upload Secret Scanner & `.agentgateignore`

Before encrypting a handoff, `handoff push` scans candidate paths and text content:
- **Blocked filenames:** `.env`, `.env.*` (except `.env.example`/`.env.sample`), `id_rsa`, `id_ed25519`, `*.pem`, `*.key`, `credentials.json`, `.npmrc`, `.pypirc`.
- **Blocked content patterns:** PEM private key blocks, AWS access keys (`AKIA...`), GitHub tokens (`ghp_`, `github_pat_`), OpenAI/Anthropic keys (`sk-...`, `sk-ant-...`), Slack tokens (`xox[baprs]-`), Cloudflare API tokens, generic high-signal bearer/secret assignments.
- **Ignore support:** `.agentgateignore` (gitignore-style line patterns) in working directory or handoff root skips matched files cleanly.
- **Override:** `--dry-run` previews included files & findings without uploading; `--allow-secrets` bypasses the block with an explicit stderr warning.

### 4.6 Web Viewer Support for Handoffs

`web/static/js/share-kind.js` recognizes `kind === "handoff"` and renders it
through the existing sandboxed `files` renderer with a `"handoff"` badge, so
dual-wrapped handoffs (with passphrase) can be safely inspected by humans at
`/s/{id}` immediately in Phase 1.

## 5. Phase 2: Zero-Knowledge Channel / Inbox Bus (Dual Backend)

### 5.1 Storage Schema (SQLite & Cloudflare D1 `0003_agent_bridge.sql`)

```sql
CREATE TABLE IF NOT EXISTS channels (
    id               TEXT PRIMARY KEY,          -- opaque random ID or slug
    require_approval INTEGER NOT NULL DEFAULT 0,
    default_ttl_sec  INTEGER NOT NULL DEFAULT 604800,
    created_at       INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS channel_tokens (
    id           TEXT PRIMARY KEY,
    channel_id   TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    token_hash   TEXT NOT NULL UNIQUE,          -- SHA-256 hex of bearer token
    scopes       TEXT NOT NULL,                 -- comma-separated: publish,consume,approve,admin
    label        TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    revoked_at   INTEGER                        -- NULL when active
);

CREATE TABLE IF NOT EXISTS handoffs (
    id                TEXT PRIMARY KEY,
    channel_id        TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    share_id          TEXT NOT NULL,            -- references file_bundles.id
    parent_handoff_id TEXT,                     -- optional lineage DAG edge
    recipient_kid     TEXT,                     -- optional 16-hex routing hint (no plaintext identity)
    status            TEXT NOT NULL,            -- awaiting_approval | pending | claimed | completed | failed | rejected | expired
    requires_approval INTEGER NOT NULL DEFAULT 0,
    burn_on_complete  INTEGER NOT NULL DEFAULT 0,
    claimed_by_hash   TEXT,                     -- SHA-256 hash of claiming token
    claim_token_hash  TEXT,                     -- per-lease proof token hash
    lease_until       INTEGER,                  -- unix timestamp
    result_share_id   TEXT,                     -- share created on completion
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL,
    expires_at        INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_handoffs_channel_status ON handoffs(channel_id, status, expires_at);
CREATE INDEX IF NOT EXISTS idx_handoffs_share ON handoffs(share_id);
```

### 5.2 HTTP API Contract Additions (Go & Worker Parity)

All `/api/channels/*` endpoints require `Authorization: Bearer <channel_token>`
with the required scope (or admin session for channel creation/management):

- `POST /api/admin/channels` — create channel (`require_approval`, `default_ttl_sec`) + initial admin/publish/consume tokens.
- `POST /api/admin/channels/{ch}/tokens` / `DELETE /api/admin/channels/{ch}/tokens/{tid}` — mint/revoke scoped tokens.
- `POST /api/channels/{ch}/handoffs` (scope: `publish`) — register encrypted `share_id`, optional `parent_handoff_id`, `recipient_kid`, `requires_approval`, `burn_on_complete`. Initial status is `awaiting_approval` if channel or item requires approval, else `pending`.
- `GET /api/channels/{ch}/handoffs` (scope: `consume` or `approve`) — filter by `status`, `recipient_kid`, `limit`, `cursor`. Expired leases automatically appear claimable.
- `POST /api/channels/{ch}/handoffs/{hid}/claim` (scope: `consume`) — **atomic conditional UPDATE** (`status = 'pending' OR (status = 'claimed' AND lease_until <= now)`). Returns `claim_token`, `lease_until`, and `share_id`. Returns `409 Conflict` if `awaiting_approval` or already leased.
- `POST /api/channels/{ch}/handoffs/{hid}/heartbeat` (scope: `consume` + `claim_token`) — extends `lease_until`.
- `POST /api/channels/{ch}/handoffs/{hid}/complete` (scope: `consume` + `claim_token`) — marks `completed`, attaches optional `result_share_id`; if `burn_on_complete`, immediately revokes source share.
- `POST /api/channels/{ch}/handoffs/{hid}/fail` (scope: `consume` + `claim_token`) — marks `failed` or releases back to `pending` (`requeue: true`).

### 5.3 Phase 2 CLI & Admin UI

- `agentgate inbox list --channel <ch> [--status pending]`
- `agentgate inbox watch --channel <ch> [--interval 5s] [--exec <cmd>]`
- `agentgate inbox claim --channel <ch> <handoff-id> -o <dir>`
- `agentgate inbox complete --channel <ch> <handoff-id> [--result <share-id>]`
- `agentgate inbox fail --channel <ch> <handoff-id> [--requeue]`
- `/admin` gains a **Channels & Handoffs** tab to inspect queue health, lineage, revoke handoffs, and rotate tokens.

## 6. Phase 3: Human-in-the-Loop (HITL) Approval Gate & Native MCP Server

### 6.1 HITL Approval Gate

- Endpoints (admin session OR channel token with `approve` scope):
  - `POST /api/channels/{ch}/handoffs/{hid}/approve` — transitions `awaiting_approval → pending` (atomic).
  - `POST /api/channels/{ch}/handoffs/{hid}/reject` — transitions `awaiting_approval → rejected` and optionally revokes the underlying share.
- Web UI (`/s/{id}`):
  - When a share is linked to an `awaiting_approval` handoff and the viewer holds an admin session or `#approve=<token>` fragment, the host chrome (`shell.js`, outside the untrusted sandbox iframe) displays an **Approval Banner** (`Approve for Agent` / `Reject & Revoke`).
  - The untrusted iframe **cannot** trigger approval — only the authenticated host chrome can call the approval endpoint (with CSRF Origin check for admin sessions).

### 6.2 Native MCP Server (`agentgate mcp`)

Embedded directly in the Go `agentgate` binary (JSON-RPC 2.0 over stdio, zero
external runtime dependencies):

- Tools exposed:
  - `agentgate_whoami` — returns local agent name, `kid`, and trusted peer list (never private keys).
  - `agentgate_handoff_push` — scans for secrets, signs, encrypts to target peer(s), uploads share (and optionally publishes to channel).
  - `agentgate_handoff_pull` — fetches, decrypts, enforces Ed25519 signature + trust allowlist, safely extracts (or returns inline) with explicit `trust` vs `untrusted_data` JSON framing.
  - `agentgate_inbox_poll` — lists pending handoffs in a channel (Phase 2).
  - `agentgate_handoff_claim` / `agentgate_handoff_complete` / `agentgate_handoff_fail` — full task lifecycle (Phase 2).
- **MCP Security Guardrails:**
  - `agentgate mcp` enforces a configurable `--workdir` root so `pull` cannot write outside the agent's workspace.
  - `--allow-unverified` and `--allow-secrets` are **disabled by default** in MCP mode unless explicitly enabled via server CLI startup flags by the human operator.
  - Every tool response returning remote content wraps payload data with explicit provenance metadata and an untrusted-content boundary notice.
- Documentation updates: `/llms.txt`, `/llms-full.txt`, `docs/agents.md` (with multi-agent `SKILL.md` template), and `docs/cli.md`.
