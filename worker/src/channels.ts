import { Hono, type Context } from "hono";
import type { ContentfulStatusCode } from "hono/utils/http-status";
import type { Env } from "./bindings";
import { SHARE_PATH } from "./routes";
import { generateOwnerToken, sha256Hex, extractBearerToken } from "./owner";
import { getShare, nowSeconds, DEFAULT_TTL_SECONDS } from "./store";
import {
  createChannel,
  getChannel,
  listChannels,
  deleteChannel,
  createChannelToken,
  getChannelTokenByHash,
  listChannelTokens,
  revokeChannelToken,
  createHandoff,
  getHandoff,
  getHandoffByShareId,
  listHandoffs,
  claimHandoff,
  heartbeatHandoff,
  completeHandoff,
  failHandoff,
  approveHandoff,
  rejectHandoff,
  revokeFileBundleNow,
  type ChannelTokenRow,
  type HandoffRow,
} from "./channels_store";

type Ctx = Context<{ Bindings: Env }>;

const DEFAULT_LEASE_SECONDS = 300;
const MIN_LEASE_SECONDS = 10;
const MAX_LEASE_SECONDS = 3600;
const VALID_CHANNEL_ID = /^[a-zA-Z0-9][a-zA-Z0-9_-]{1,63}$/;
const VALID_SCOPES = new Set(["publish", "consume", "approve", "admin"]);

function ok(c: Ctx, data: unknown, status: ContentfulStatusCode = 200) {
  return c.json({ success: true, data }, status);
}
function fail(c: Ctx, error: string, status: ContentfulStatusCode) {
  return c.json({ success: false, error }, status);
}

function randomHex(nBytes: number): string {
  const buf = new Uint8Array(nBytes);
  crypto.getRandomValues(buf);
  let out = "";
  for (let i = 0; i < buf.length; i++) out += buf[i].toString(16).padStart(2, "0");
  return out;
}

async function generateChannelToken(): Promise<{ token: string; hash: string }> {
  const { token: raw } = await generateOwnerToken();
  const token = "agch_" + raw;
  const hash = await sha256Hex(token);
  return { token, hash };
}

function iso(unixSec: number): string {
  return new Date(unixSec * 1000).toISOString().replace(/\.\d{3}Z$/, "Z");
}

function normalizeScopes(input: unknown): string[] | null {
  if (!Array.isArray(input) || input.length === 0) return null;
  const set = new Set<string>();
  for (const item of input) {
    if (typeof item !== "string") return null;
    const s = item.trim().toLowerCase();
    if (!VALID_SCOPES.has(s)) return null;
    set.add(s);
  }
  return Array.from(set).sort();
}

function splitScopes(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
}

function hasScope(scopes: string[], allowed: string[]): boolean {
  if (scopes.includes("admin")) return true;
  return allowed.some((a) => scopes.includes(a));
}

function parseLeaseSeconds(v: unknown): number | null {
  if (v === undefined || v === null || v === 0) return DEFAULT_LEASE_SECONDS;
  if (typeof v !== "number" || !Number.isInteger(v)) return null;
  if (v < MIN_LEASE_SECONDS || v > MAX_LEASE_SECONDS) return null;
  return v;
}

export function toHandoffDTO(env: Env, h: HandoffRow, now: number): Record<string, unknown> {
  let effectiveStatus = h.status;
  let rawStatus: string | undefined;
  let leaseUntil: string | undefined;
  if (h.status === "claimed") {
    if (!h.lease_until || h.lease_until <= now) {
      effectiveStatus = "pending";
      rawStatus = "claimed";
    } else {
      leaseUntil = iso(h.lease_until);
    }
  }
  const dto: Record<string, unknown> = {
    id: h.id,
    channel_id: h.channel_id,
    share_id: h.share_id,
    preview_url: (env.BASE_URL ?? "") + SHARE_PATH + h.share_id,
    status: effectiveStatus,
    requires_approval: h.requires_approval !== 0,
    burn_on_complete: h.burn_on_complete !== 0,
    created_at: iso(h.created_at),
    updated_at: iso(h.updated_at),
    expires_at: iso(h.expires_at),
  };
  if (h.parent_handoff_id) dto.parent_handoff_id = h.parent_handoff_id;
  if (h.recipient_kid) dto.recipient_kid = h.recipient_kid;
  if (rawStatus) dto.raw_status = rawStatus;
  if (leaseUntil) dto.lease_until = leaseUntil;
  if (h.result_share_id) dto.result_share_id = h.result_share_id;
  return dto;
}

async function authenticateChannelToken(
  c: Ctx,
  channelId: string,
  allowedScopes: string[],
): Promise<{ tok: ChannelTokenRow } | { resp: Response }> {
  c.header("Cache-Control", "no-store");
  const raw = extractBearerToken(c.req.header("Authorization") ?? null);
  if (!raw) return { resp: fail(c, "channel token required", 401) };
  const hash = await sha256Hex(raw);
  const tok = await getChannelTokenByHash(c.env, hash);
  if (!tok || tok.revoked_at !== null) {
    return { resp: fail(c, "invalid or revoked channel token", 401) };
  }
  if (tok.channel_id !== channelId) {
    return { resp: fail(c, "token is not valid for this channel", 403) };
  }
  if (!hasScope(splitScopes(tok.scopes), allowedScopes)) {
    return { resp: fail(c, "insufficient token scope", 403) };
  }
  return { tok };
}

// ---------------------------------------------------------------------------
// Agent Channel Bus App (mounted at /api/channels)
// ---------------------------------------------------------------------------

export const channelsApp = new Hono<{ Bindings: Env }>();

channelsApp.post("/:ch/handoffs", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["publish"]);
  if ("resp" in auth) return auth.resp;

  const ch = await getChannel(c.env, chId);
  if (!ch) return fail(c, "channel not found", 404);

  let req: {
    share_id?: string;
    parent_handoff_id?: string;
    recipient_kid?: string;
    requires_approval?: boolean;
    burn_on_complete?: boolean;
    expires_in_seconds?: number;
  };
  try {
    req = await c.req.json();
  } catch {
    return fail(c, "invalid JSON body", 400);
  }
  const shareId = (req.share_id ?? "").trim();
  if (!shareId) return fail(c, "share_id is required", 400);

  const bundle = await getShare(c.env, "files", shareId);
  if (!bundle) return fail(c, "referenced share_id not found or expired", 404);

  const now = nowSeconds();
  const ttl =
    req.expires_in_seconds && req.expires_in_seconds > 0
      ? Math.floor(req.expires_in_seconds)
      : ch.default_ttl_sec > 0
        ? ch.default_ttl_sec
        : DEFAULT_TTL_SECONDS;
  const needsApproval = ch.require_approval !== 0 || !!req.requires_approval;
  const status = needsApproval ? "awaiting_approval" : "pending";
  const hid = "hnd_" + randomHex(8);

  const item: HandoffRow = {
    id: hid,
    channel_id: chId,
    share_id: shareId,
    parent_handoff_id: (req.parent_handoff_id ?? "").trim() || null,
    recipient_kid: (req.recipient_kid ?? "").trim() || null,
    status,
    requires_approval: needsApproval ? 1 : 0,
    burn_on_complete: req.burn_on_complete ? 1 : 0,
    claimed_by_hash: null,
    claim_token_hash: null,
    lease_until: null,
    result_share_id: null,
    created_at: now,
    updated_at: now,
    expires_at: now + ttl,
  };

  await createHandoff(c.env, {
    id: item.id,
    channel_id: item.channel_id,
    share_id: item.share_id,
    parent_handoff_id: item.parent_handoff_id,
    recipient_kid: item.recipient_kid,
    status: item.status,
    requires_approval: needsApproval,
    burn_on_complete: !!req.burn_on_complete,
    created_at: item.created_at,
    updated_at: item.updated_at,
    expires_at: item.expires_at,
  });

  return ok(c, { handoff: toHandoffDTO(c.env, item, now) }, 201);
});

channelsApp.get("/:ch/handoffs", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume", "approve", "publish"]);
  if ("resp" in auth) return auth.resp;

  const status = c.req.query("status") ?? "";
  const recipient = c.req.query("recipient_kid") ?? "";
  const limit = parseInt(c.req.query("limit") ?? "50", 10) || 50;
  const now = nowSeconds();
  const rows = await listHandoffs(c.env, chId, status, recipient, limit, now);
  return ok(c, { items: rows.map((h) => toHandoffDTO(c.env, h, now)) });
});

channelsApp.get("/:ch/handoffs/:hid", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume", "approve", "publish"]);
  if ("resp" in auth) return auth.resp;

  const hid = c.req.param("hid");
  const now = nowSeconds();
  const h = await getHandoff(c.env, chId, hid);
  if (!h || h.expires_at <= now) return fail(c, "handoff not found", 404);
  return ok(c, { handoff: toHandoffDTO(c.env, h, now) });
});

channelsApp.post("/:ch/handoffs/:hid/claim", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  let req: { lease_seconds?: number } = {};
  const rawBody = await c.req.text();
  if (rawBody.trim() !== "") {
    try {
      req = JSON.parse(rawBody);
    } catch {
      return fail(c, "invalid JSON body", 400);
    }
  }
  const leaseSec = parseLeaseSeconds(req.lease_seconds);
  if (leaseSec === null) return fail(c, "lease_seconds must be between 10 and 3600", 400);

  const { token: claimTok, hash: claimHash } = await generateOwnerToken();
  const now = nowSeconds();
  const leaseUntil = now + leaseSec;
  const res = await claimHandoff(c.env, chId, hid, auth.tok.token_hash, claimHash, now, leaseUntil);
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    return fail(c, "handoff cannot be claimed (awaiting approval, already claimed, or completed)", 409);
  }
  return ok(c, {
    handoff: toHandoffDTO(c.env, res.handoff, now),
    claim_token: claimTok,
    lease_until: iso(leaseUntil),
  });
});

channelsApp.post("/:ch/handoffs/:hid/heartbeat", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  let req: { claim_token?: string; lease_seconds?: number };
  try {
    req = await c.req.json();
  } catch {
    return fail(c, "claim_token is required", 400);
  }
  if (!req.claim_token) return fail(c, "claim_token is required", 400);
  const leaseSec = parseLeaseSeconds(req.lease_seconds);
  if (leaseSec === null) return fail(c, "lease_seconds must be between 10 and 3600", 400);

  const now = nowSeconds();
  const newLease = now + leaseSec;
  const res = await heartbeatHandoff(c.env, chId, hid, await sha256Hex(req.claim_token), now, newLease);
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    if (res.code === "forbidden") return fail(c, "invalid claim_token", 403);
    return fail(c, "lease expired or handoff not claimed", 409);
  }
  return ok(c, {
    handoff: toHandoffDTO(c.env, res.handoff, now),
    lease_until: iso(newLease),
  });
});

channelsApp.post("/:ch/handoffs/:hid/complete", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  let req: { claim_token?: string; result_share_id?: string };
  try {
    req = await c.req.json();
  } catch {
    return fail(c, "claim_token is required", 400);
  }
  if (!req.claim_token) return fail(c, "claim_token is required", 400);

  const now = nowSeconds();
  const res = await completeHandoff(
    c.env,
    chId,
    hid,
    await sha256Hex(req.claim_token),
    (req.result_share_id ?? "").trim() || null,
    now,
  );
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    if (res.code === "forbidden") return fail(c, "invalid claim_token", 403);
    return fail(c, "lease expired or handoff not claimed", 409);
  }
  let burned = false;
  if (res.handoff.burn_on_complete !== 0) {
    await revokeFileBundleNow(c.env, res.handoff.share_id);
    burned = true;
  }
  return ok(c, {
    handoff: toHandoffDTO(c.env, res.handoff, now),
    burned,
  });
});

channelsApp.post("/:ch/handoffs/:hid/fail", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["consume"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  let req: { claim_token?: string; requeue?: boolean };
  try {
    req = await c.req.json();
  } catch {
    return fail(c, "claim_token is required", 400);
  }
  if (!req.claim_token) return fail(c, "claim_token is required", 400);

  const now = nowSeconds();
  const res = await failHandoff(c.env, chId, hid, await sha256Hex(req.claim_token), !!req.requeue, now);
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    if (res.code === "forbidden") return fail(c, "invalid claim_token", 403);
    return fail(c, "lease expired or handoff not claimed", 409);
  }
  return ok(c, { handoff: toHandoffDTO(c.env, res.handoff, now) });
});

channelsApp.post("/:ch/handoffs/:hid/approve", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["approve"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  const now = nowSeconds();
  const res = await approveHandoff(c.env, chId, hid, now);
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    return fail(c, "handoff is not awaiting approval", 409);
  }
  return ok(c, { handoff: toHandoffDTO(c.env, res.handoff, now) });
});

channelsApp.post("/:ch/handoffs/:hid/reject", async (c) => {
  const chId = c.req.param("ch");
  const auth = await authenticateChannelToken(c, chId, ["approve"]);
  if ("resp" in auth) return auth.resp;
  const hid = c.req.param("hid");

  let revokeShare = true;
  const rawBody = await c.req.text();
  if (rawBody.trim() !== "") {
    try {
      const parsed = JSON.parse(rawBody) as { revoke_share?: boolean };
      if (typeof parsed.revoke_share === "boolean") revokeShare = parsed.revoke_share;
    } catch {
      return fail(c, "invalid JSON body", 400);
    }
  }

  const now = nowSeconds();
  const res = await rejectHandoff(c.env, chId, hid, now);
  if (!res.ok) {
    if (res.code === "not_found") return fail(c, "handoff not found", 404);
    return fail(c, "handoff cannot be rejected in its current state", 409);
  }
  let revoked = false;
  if (revokeShare) {
    await revokeFileBundleNow(c.env, res.handoff.share_id);
    revoked = true;
  }
  return ok(c, { handoff: toHandoffDTO(c.env, res.handoff, now), share_revoked: revoked });
});

// ---------------------------------------------------------------------------
// Admin Channel Routes (registered onto admin.ts behind requireAdmin)
// ---------------------------------------------------------------------------

export function registerAdminChannelRoutes(
  admin: Hono<{ Bindings: Env }>,
  requireAdmin: (c: Ctx, next: () => Promise<void>) => Promise<Response | void>,
  checkOrigin: (c: Ctx) => boolean,
) {
  admin.post("/channels", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    let req: { id?: string; label?: string; require_approval?: boolean; default_ttl_sec?: number } = {};
    const raw = await c.req.text();
    if (raw.trim() !== "") {
      try {
        req = JSON.parse(raw);
      } catch {
        return fail(c, "invalid JSON body", 400);
      }
    }
    let chId = (req.id ?? "").trim();
    if (!chId) {
      chId = "ch_" + randomHex(4);
    } else if (!VALID_CHANNEL_ID.test(chId)) {
      return fail(c, "invalid channel id (use 2-64 chars: letters, digits, '-' or '_')", 400);
    }
    const existing = await getChannel(c.env, chId);
    if (existing) return fail(c, "channel already exists", 409);

    const ttl = req.default_ttl_sec && req.default_ttl_sec > 0 ? Math.floor(req.default_ttl_sec) : DEFAULT_TTL_SECONDS;
    const now = nowSeconds();
    const label = (req.label ?? "").trim();
    const requireApproval = !!req.require_approval;
    await createChannel(c.env, {
      id: chId,
      label,
      require_approval: requireApproval,
      default_ttl_sec: ttl,
      created_at: now,
    });

    const initialScopes = ["publish", "consume", "approve", "admin"];
    const minted: Record<string, unknown> = {};
    for (const sc of initialScopes) {
      const { token, hash } = await generateChannelToken();
      const tid = "tok_" + randomHex(6);
      await createChannelToken(c.env, {
        id: tid,
        channel_id: chId,
        token_hash: hash,
        scopes: [sc],
        label: "initial-" + sc,
        created_at: now,
      });
      minted[sc] = { id: tid, token, scopes: [sc] };
    }

    return ok(
      c,
      {
        channel: {
          id: chId,
          label,
          require_approval: requireApproval,
          default_ttl_sec: ttl,
          created_at: iso(now),
        },
        tokens: minted,
      },
      201,
    );
  });

  admin.get("/channels", requireAdmin, async (c) => {
    const now = nowSeconds();
    const rows = await listChannels(c.env, now);
    return ok(c, {
      items: rows.map((r) => ({
        id: r.id,
        label: r.label,
        require_approval: r.require_approval !== 0,
        default_ttl_sec: r.default_ttl_sec,
        created_at: iso(r.created_at),
        pending_count: r.pending_count,
        claimed_count: r.claimed_count,
        awaiting_approval_count: r.awaiting_count,
        active_tokens_count: r.active_tokens,
      })),
    });
  });

  admin.delete("/channels/:ch", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    const chId = c.req.param("ch") ?? "";
    const deleted = await deleteChannel(c.env, chId);
    if (!deleted) return fail(c, "channel not found", 404);
    return ok(c, { id: chId, deleted: true });
  });

  admin.get("/channels/:ch/tokens", requireAdmin, async (c) => {
    const chId = c.req.param("ch") ?? "";
    const ch = await getChannel(c.env, chId);
    if (!ch) return fail(c, "channel not found", 404);
    const rows = await listChannelTokens(c.env, chId);
    return ok(c, {
      items: rows.map((t) => {
        const dto: Record<string, unknown> = {
          id: t.id,
          channel_id: t.channel_id,
          scopes: splitScopes(t.scopes),
          label: t.label,
          created_at: iso(t.created_at),
        };
        if (t.revoked_at !== null) dto.revoked_at = iso(t.revoked_at);
        return dto;
      }),
    });
  });

  admin.post("/channels/:ch/tokens", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    const chId = c.req.param("ch") ?? "";
    const ch = await getChannel(c.env, chId);
    if (!ch) return fail(c, "channel not found", 404);

    let req: { scopes?: unknown; label?: string };
    try {
      req = await c.req.json();
    } catch {
      return fail(c, "invalid JSON body", 400);
    }
    const scopes = normalizeScopes(req.scopes);
    if (!scopes) {
      return fail(c, "scopes must be a non-empty subset of publish, consume, approve, admin", 400);
    }

    const { token, hash } = await generateChannelToken();
    const tid = "tok_" + randomHex(6);
    const now = nowSeconds();
    const label = (req.label ?? "").trim();
    await createChannelToken(c.env, {
      id: tid,
      channel_id: chId,
      token_hash: hash,
      scopes,
      label,
      created_at: now,
    });
    return ok(
      c,
      { id: tid, channel_id: chId, token, scopes, label, created_at: iso(now) },
      201,
    );
  });

  admin.delete("/channels/:ch/tokens/:tid", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    const chId = c.req.param("ch") ?? "";
    const tid = c.req.param("tid") ?? "";
    const revoked = await revokeChannelToken(c.env, chId, tid, nowSeconds());
    if (!revoked) return fail(c, "token not found or already revoked", 404);
    return ok(c, { id: tid, channel_id: chId, revoked: true });
  });

  admin.get("/channels/:ch/handoffs", requireAdmin, async (c) => {
    const chId = c.req.param("ch") ?? "";
    const ch = await getChannel(c.env, chId);
    if (!ch) return fail(c, "channel not found", 404);
    const status = c.req.query("status") ?? "";
    const recipient = c.req.query("recipient_kid") ?? "";
    const limit = parseInt(c.req.query("limit") ?? "50", 10) || 50;
    const now = nowSeconds();
    const rows = await listHandoffs(c.env, chId, status, recipient, limit, now);
    return ok(c, { items: rows.map((h) => toHandoffDTO(c.env, h, now)) });
  });

  admin.post("/channels/:ch/handoffs/:hid/approve", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    const chId = c.req.param("ch") ?? "";
    const hid = c.req.param("hid") ?? "";
    const now = nowSeconds();
    const res = await approveHandoff(c.env, chId, hid, now);
    if (!res.ok) {
      if (res.code === "not_found") return fail(c, "handoff not found", 404);
      return fail(c, "handoff is not awaiting approval", 409);
    }
    return ok(c, { handoff: toHandoffDTO(c.env, res.handoff, now) });
  });

  admin.post("/channels/:ch/handoffs/:hid/revoke", requireAdmin, async (c) => {
    if (!checkOrigin(c)) return fail(c, "bad origin", 403);
    const chId = c.req.param("ch") ?? "";
    const hid = c.req.param("hid") ?? "";
    const now = nowSeconds();
    const res = await rejectHandoff(c.env, chId, hid, now);
    if (!res.ok) {
      if (res.code === "not_found") return fail(c, "handoff not found", 404);
      return fail(c, "handoff cannot be revoked in its current state", 409);
    }
    await revokeFileBundleNow(c.env, res.handoff.share_id);
    return ok(c, { handoff: toHandoffDTO(c.env, res.handoff, now), share_revoked: true });
  });
}

// handleShareHandoffStatus serves GET /api/share/:id/handoff-status (same-origin
// admin session OR Bearer approve token; returns 404 otherwise so unauthenticated
// visitors cannot probe whether a share belongs to a channel).
export async function handleShareHandoffStatus(
  c: Ctx,
  authenticateAdmin: (c: Ctx) => Promise<string | null>,
): Promise<Response> {
  c.header("Cache-Control", "no-store");
  const shareId = c.req.param("id") ?? "";
  const now = nowSeconds();
  const h = await getHandoffByShareId(c.env, shareId);
  if (!h || h.expires_at <= now) {
    return fail(c, "not found", 404);
  }

  let authMode = "";
  const raw = extractBearerToken(c.req.header("Authorization") ?? null);
  if (raw) {
    const tok = await getChannelTokenByHash(c.env, await sha256Hex(raw));
    if (tok && tok.revoked_at === null && tok.channel_id === h.channel_id && hasScope(splitScopes(tok.scopes), ["approve"])) {
      authMode = "token";
    }
  }
  if (!authMode && (await authenticateAdmin(c))) {
    authMode = "admin";
  }
  if (!authMode) {
    return fail(c, "not found", 404);
  }
  return ok(c, { handoff: toHandoffDTO(c.env, h, now), auth_mode: authMode });
}
