# Plan 1: Agent Identity, Multi-Recipient Envelope, Signed Handoff & Safe Pull

Spec: `docs/superpowers/specs/2026-12-06-agent-bridge-design.md` (§4)

## Goal

Deliver end-to-end encrypted, cryptographically authenticated Agent-to-Agent
handoffs that work immediately against existing Go and Cloudflare Worker servers
with zero breaking changes.

## Tasks

### Task 1: Multi-recipient v2 envelope & identity crypto (`internal/crypto`)
- Add `RecipientWrap` (`kid`, `epk`, `iv`, `ct`) and `WrapRecipients []RecipientWrap` to `crypto.Envelope`.
- Add `recipientHKDFInfo = "agentgate/recipient-wrap/v2"` for domain separation from `recoveryHKDFInfo`.
- Add `AgentIdentity` key generation (Ed25519 signing keypair + ECDH P-256 encryption keypair + 16-hex `ComputeKeyID`).
- Add `EncryptEnvelopeWithOptions` (supports passphrase wrap, recovery wrap, and/or one or more recipient wraps; populates random 16B `salt` sentinel when passphrase-less so existing server validation passes unchanged).
- Add `DecryptEnvelopePassphrase`, `DecryptEnvelopeRecipient`, `UnwrapDEKRecipient`, and `DecryptPayloadWithDEK`.
- Add `SignEd25519` / `VerifyEd25519` helpers.
- Add unit tests in `internal/crypto/agent_test.go` covering round-trips, wrong recipient rejection, cross-domain rejection (recovery vs recipient HKDF info), dual-wrap (passphrase + recipients), and signature tampering.

### Task 2: Signed handoff payload & canonical verification (`internal/handoff`)
- Define `Payload`, `Metadata`, `File`, `VerifyOptions`, `VerifyResult`.
- Compute deterministic SHA-256 hashes over every file's decoded raw bytes.
- Sign/verify canonical `"agentgate/handoff-sig/v1\n" + canonicalJSON(Metadata)`.
- Enforce file-count parity, duplicate filename rejection, byte-hash verification, signature verification, expiry check (5-min skew), and trusted peer allowlist check (fail-closed by default).
- Implement safe filesystem extraction (`ExtractFiles`): reject empty/absolute/drive-letter/`..`/control-char/`.git/**` paths, reject symlinks along destination, refuse overwrite unless `Force: true`, write files with `0644`, enforce max file count (500) and max total bytes (50 MB).
- Implement local pre-upload secret scanner (`ScanSecrets`) and `.agentgateignore` matcher.
- Add thorough unit tests in `internal/handoff/handoff_test.go` covering path traversal, Zip-Slip, symlink escape, overwrite protection, tampered file bytes, expired handoffs, untrusted senders, and secret scanner detections.

### Task 3: Local identity & trust store (`cmd/agentgate/agent_store.go`)
- Manage `~/.agentgate/identity.json` and `~/.agentgate/trusted_agents.json` (respecting `AGENTGATE_HOME`, `0700` dir / `0600` files, atomic writes).
- Support optional passphrase encryption of identity private keys at rest.
- Encode/decode compact `agpub1:<base64url>` public cards with `kid` verification on import.
- Implement `agentgate agent init|whoami|pubkey|trust add|trust list|trust remove`.

### Task 4: `handoff push` & `pull` CLI commands (`cmd/agentgate/handoff_cmd.go`)
- Wire `agent`, `handoff`, and `pull` subcommands in `cmd/agentgate/main.go`.
- Implement `agentgate handoff push` with multi-recipient `--to`, `--to-self`, `--intent`, `--summary`, `--title`, `--parent`, `--expected`, optional `-p`/`-R` dual-wrap, secret scanner gate (`--allow-secrets`, `--dry-run`), TTL flags, and registry recording.
- Implement `agentgate pull` with `/api/share/{id}` fetch, recipient-key then passphrase decryption, fail-closed signature & trust verification (`--from`, `--allow-unverified`), safe extraction (`-o`, `--force`), and prompt-injection-safe `--json` output separating `trust` vs `untrusted_data`.
- Add end-to-end CLI tests in `cmd/agentgate/handoff_test.go` using `httptest.Server` backed by the real `internal/server`.

### Task 5: Web viewer compatibility & cross-vector verification
- Update `web/static/js/crypto.js` so agent-only v2 envelopes (no `wrap_pass`) produce a clear user-facing error instead of crashing.
- Update `web/static/js/share-kind.js` to classify `kind === "handoff"` cleanly into the `files` renderer with a `"handoff"` label.
- Update `web/static/js/crypto.node.test.mjs`, `web/static/js/share-kind.node.test.mjs`, and `cmd/crossvector` (verifying dual-wrap v2 envelopes with `wrap_recipients` remain 100% decryptable in JS).
- Update `docs/cli.md` and `docs/agents.md` with Phase 1 usage and security guidance.
- Run full `make test` and contract tests.
