# AgentGate

Self-hosted, zero-knowledge encrypted sharing **and agent-to-agent handoff bridge** for
the things coding agents produce — diffs, files, documents, plans, interactive artifacts,
runnable prototypes, and signed multi-agent task handoffs.

Content is encrypted on your machine with AES-256-GCM before upload. The server only ever
stores ciphertext, and never sees passphrases or agent private keys. Humans inspect shares
in a network-less browser sandbox at `/s/{id}`; downstream agents pull, verify Ed25519
signatures, and take over via CLI or the built-in MCP server.

Runs as a single Go binary with SQLite, or on Cloudflare Workers (D1 + optional R2).

## How it works

1. **Encrypt locally** — the CLI encrypts before uploading. The server never sees plaintext.
2. **Share a link** — you get `your-server.com/s/ABC123`. The passphrase goes out-of-band.
3. **Auto-expiry** — 7 days by default, overridable per upload, or `--no-expiry`.
4. **Owner controls** — each upload also returns a private Manage URL for retention.

Decrypted content is rendered inside a sandboxed, network-less iframe rather than on the
page holding the decryption key. That boundary is the main design constraint of the project
— see [docs/architecture.md](docs/architecture.md).

## Quick start

Run a server:

```bash
./agentgate-server --port 8080 --base-url https://your-domain.com
# or: docker compose up -d
```

Then share something:

```bash
export AGENTGATE_SERVER=https://your-domain.com
agentgate key-gen && source ~/.zshrc   # first time only

agentgate git-latest              # latest commit diff
agentgate git-staged              # staged changes
agentgate files src/foo.ts        # arbitrary files
agentgate docs ./notes.md         # Markdown/MDX documents (with Mermaid & KaTeX math)
agentgate plan ./plans/my-plan    # a reviewable visual plan
agentgate artifact ./App.tsx      # zero-build React/JSX/TSX, SVG, or Mermaid artifact
agentgate webapp ./dist           # a runnable static prototype

agentgate files -t 24h src/foo.ts     # custom TTL
agentgate files --no-expiry src/foo.ts
```

Every share previews at `/s/{id}`; the viewer works out how to render it from the decrypted
payload.

## What you can share

| Command | Renders as |
|---------|-----------|
| `git-latest`, `git-staged` | Split/unified diff with syntax highlighting, per-file viewed checkboxes, and inline line comments (copyable for your agent) |
| `files` | File browser with markdown preview and per-block copy |
| `docs` | Markdown/MDX document with Mermaid diagrams, KaTeX math, and section review comments |
| `plan` | Visual plan — MDX components, Mermaid diagrams, KaTeX math, and review notes |
| `artifact` | Zero-build interactive React/JSX/TSX apps (Tailwind, Lucide, Recharts, Chart.js, KaTeX), SVG, or Mermaid diagrams — with live source editor, console diagnostics, and offline `window.storage` |
| `webapp` | A self-contained static page run in the sandbox, with live source inspector and console diagnostics |
| `handoff` / `pull` / `inbox` | Ed25519-signed, ECDH P-256 multi-recipient encrypted agent handoffs with secret scanning, safe extraction, zero-knowledge channel queues, atomic leases, burn-on-complete, and optional HITL approval in `/s/{id}` |
| `mcp` / `mcp setup` | Built-in stdio MCP server (`--workdir` sandboxed) and one-command auto-configurator for Antigravity, Claude Code, Codex, OpenCode, and Cursor |

Built-in libraries are vendored and lazy-gated so shares only inline what they use, and the viewer UI supports both English and Traditional Chinese (`EN` / `繁中`).

## Documentation

| | |
|---|---|
| [docs/cli.md](docs/cli.md) | Commands, flags, share URLs, per-kind notes, managing expiry |
| [docs/agents.md](docs/agents.md) | Wiring AgentGate into a coding agent; built-in libraries for webapps |
| [docs/self-host.md](docs/self-host.md) | Server options, Docker, systemd, blob storage, builds, tests |
| [docs/cloudflare.md](docs/cloudflare.md) | Deploying on Workers with D1 (R2 optional) |
| [docs/admin.md](docs/admin.md) | Owner dashboard, and passphrase recovery via an offline key |
| [docs/architecture.md](docs/architecture.md) | How rendering is sandboxed, project layout, encryption |
| [docs/api-contract.md](docs/api-contract.md) | The HTTP contract both backends implement |

A running server also serves `/llms.txt` and `/llms-full.txt` for agents.

## Security

- **AES-256-GCM** content encryption, **PBKDF2-SHA256** key derivation (600,000 iterations)
- Client-side encryption only — the server stores ciphertext and never sees the passphrase
- Decrypted content renders in an opaque-origin iframe under `connect-src 'none'`, so it can
  reach neither the decryption key nor the network
- Owner tokens are returned once, stored only as SHA-256 hashes, and travel in the URL
  fragment so they are not sent to the server on a page load
- Optional offline recovery key for resetting a share whose passphrase was lost
- Everything auto-expires by default

## Tech stack

- **Self-host server** — Go, Chi, SQLite (pure Go, no CGO), embedded assets
- **Cloudflare Worker** — TypeScript, Hono, D1 (+ optional R2), on workerd
- **CLI** — Go, single cross-compiled binary
- **Frontend** — vanilla JS, shared verbatim by both backends

Both backends implement the same contract and are verified against it by
`test/contract/run.mjs`.

## Credits

Rewritten in Go from [diff4](https://github.com/djyde/diff4) by
[Randy Lu](https://x.com/randyloop). The original is built with Next.js, PostgreSQL, and
Prisma; this rewrite swaps that for Go + SQLite to get a lighter, single-binary self-hosted
deployment.
