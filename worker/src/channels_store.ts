import type { Env } from "./bindings";
import { nowSeconds } from "./store";

export interface ChannelRow {
  id: string;
  label: string;
  require_approval: number;
  default_ttl_sec: number;
  created_at: number;
}

export interface ChannelSummaryRow extends ChannelRow {
  pending_count: number;
  claimed_count: number;
  awaiting_count: number;
  active_tokens: number;
}

export interface ChannelTokenRow {
  id: string;
  channel_id: string;
  token_hash: string;
  scopes: string;
  label: string;
  created_at: number;
  revoked_at: number | null;
}

export interface HandoffRow {
  id: string;
  channel_id: string;
  share_id: string;
  parent_handoff_id: string | null;
  recipient_kid: string | null;
  status: string;
  requires_approval: number;
  burn_on_complete: number;
  claimed_by_hash: string | null;
  claim_token_hash: string | null;
  lease_until: number | null;
  result_share_id: string | null;
  created_at: number;
  updated_at: number;
  expires_at: number;
}

export type TransitionResult =
  | { ok: true; handoff: HandoffRow }
  | { ok: false; code: "not_found" | "conflict" | "forbidden" };

export async function createChannel(
  env: Env,
  ch: { id: string; label: string; require_approval: boolean; default_ttl_sec: number; created_at: number },
): Promise<void> {
  await env.DB.prepare(
    `INSERT INTO channels (id, label, require_approval, default_ttl_sec, created_at)
     VALUES (?, ?, ?, ?, ?)`,
  )
    .bind(ch.id, ch.label, ch.require_approval ? 1 : 0, ch.default_ttl_sec, ch.created_at)
    .run();
}

export async function getChannel(env: Env, id: string): Promise<ChannelRow | null> {
  const row = await env.DB.prepare(
    `SELECT id, label, require_approval, default_ttl_sec, created_at FROM channels WHERE id = ?`,
  )
    .bind(id)
    .first<ChannelRow>();
  return row ?? null;
}

export async function listChannels(env: Env, now: number): Promise<ChannelSummaryRow[]> {
  const { results } = await env.DB.prepare(
    `SELECT c.id, c.label, c.require_approval, c.default_ttl_sec, c.created_at,
            (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND (h.status = 'pending' OR (h.status = 'claimed' AND COALESCE(h.lease_until, 0) <= ?))) AS pending_count,
            (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND h.status = 'claimed' AND COALESCE(h.lease_until, 0) > ?) AS claimed_count,
            (SELECT COUNT(*) FROM handoffs h WHERE h.channel_id = c.id AND h.expires_at > ? AND h.status = 'awaiting_approval') AS awaiting_count,
            (SELECT COUNT(*) FROM channel_tokens t WHERE t.channel_id = c.id AND t.revoked_at IS NULL) AS active_tokens
       FROM channels c
      ORDER BY c.created_at DESC`,
  )
    .bind(now, now, now, now, now)
    .all<ChannelSummaryRow>();
  return results ?? [];
}

export async function deleteChannel(env: Env, id: string): Promise<boolean> {
  const ch = await getChannel(env, id);
  if (!ch) return false;
  await env.DB.batch([
    env.DB.prepare(`DELETE FROM handoffs WHERE channel_id = ?`).bind(id),
    env.DB.prepare(`DELETE FROM channel_tokens WHERE channel_id = ?`).bind(id),
    env.DB.prepare(`DELETE FROM channels WHERE id = ?`).bind(id),
  ]);
  return true;
}

export async function createChannelToken(
  env: Env,
  tok: { id: string; channel_id: string; token_hash: string; scopes: string[]; label: string; created_at: number },
): Promise<void> {
  await env.DB.prepare(
    `INSERT INTO channel_tokens (id, channel_id, token_hash, scopes, label, created_at)
     VALUES (?, ?, ?, ?, ?, ?)`,
  )
    .bind(tok.id, tok.channel_id, tok.token_hash, tok.scopes.join(","), tok.label, tok.created_at)
    .run();
}

export async function getChannelTokenByHash(env: Env, hash: string): Promise<ChannelTokenRow | null> {
  const row = await env.DB.prepare(
    `SELECT id, channel_id, token_hash, scopes, label, created_at, revoked_at
     FROM channel_tokens WHERE token_hash = ?`,
  )
    .bind(hash)
    .first<ChannelTokenRow>();
  return row ?? null;
}

export async function listChannelTokens(env: Env, channelId: string): Promise<ChannelTokenRow[]> {
  const { results } = await env.DB.prepare(
    `SELECT id, channel_id, token_hash, scopes, label, created_at, revoked_at
     FROM channel_tokens WHERE channel_id = ? ORDER BY created_at DESC`,
  )
    .bind(channelId)
    .all<ChannelTokenRow>();
  return results ?? [];
}

export async function revokeChannelToken(env: Env, channelId: string, tokenId: string, now: number): Promise<boolean> {
  const res = await env.DB.prepare(
    `UPDATE channel_tokens SET revoked_at = ? WHERE id = ? AND channel_id = ? AND revoked_at IS NULL`,
  )
    .bind(now, tokenId, channelId)
    .run();
  return (res.meta?.changes ?? 0) > 0;
}

export async function createHandoff(
  env: Env,
  h: {
    id: string;
    channel_id: string;
    share_id: string;
    parent_handoff_id: string | null;
    recipient_kid: string | null;
    status: string;
    requires_approval: boolean;
    burn_on_complete: boolean;
    created_at: number;
    updated_at: number;
    expires_at: number;
  },
): Promise<void> {
  await env.DB.prepare(
    `INSERT INTO handoffs (
      id, channel_id, share_id, parent_handoff_id, recipient_kid,
      status, requires_approval, burn_on_complete,
      created_at, updated_at, expires_at
    ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
  )
    .bind(
      h.id,
      h.channel_id,
      h.share_id,
      h.parent_handoff_id || null,
      h.recipient_kid || null,
      h.status,
      h.requires_approval ? 1 : 0,
      h.burn_on_complete ? 1 : 0,
      h.created_at,
      h.updated_at,
      h.expires_at,
    )
    .run();
}

export async function getHandoff(env: Env, channelId: string, id: string): Promise<HandoffRow | null> {
  const row = await env.DB.prepare(
    `SELECT id, channel_id, share_id, parent_handoff_id, recipient_kid,
            status, requires_approval, burn_on_complete,
            claimed_by_hash, claim_token_hash, lease_until,
            result_share_id, created_at, updated_at, expires_at
       FROM handoffs WHERE id = ? AND channel_id = ?`,
  )
    .bind(id, channelId)
    .first<HandoffRow>();
  return row ?? null;
}

export async function getHandoffByShareId(env: Env, shareId: string): Promise<HandoffRow | null> {
  const row = await env.DB.prepare(
    `SELECT id, channel_id, share_id, parent_handoff_id, recipient_kid,
            status, requires_approval, burn_on_complete,
            claimed_by_hash, claim_token_hash, lease_until,
            result_share_id, created_at, updated_at, expires_at
       FROM handoffs WHERE share_id = ? ORDER BY created_at DESC LIMIT 1`,
  )
    .bind(shareId)
    .first<HandoffRow>();
  return row ?? null;
}

export async function listHandoffs(
  env: Env,
  channelId: string,
  status: string,
  recipientKid: string,
  limit: number,
  now: number,
): Promise<HandoffRow[]> {
  const lim = limit > 0 && limit <= 200 ? limit : 50;
  const conds = ["channel_id = ?", "expires_at > ?"];
  const args: unknown[] = [channelId, now];

  if (status === "pending" || status === "claimable") {
    conds.push("(status = 'pending' OR (status = 'claimed' AND COALESCE(lease_until, 0) <= ?))");
    args.push(now);
  } else if (status === "claimed") {
    conds.push("(status = 'claimed' AND COALESCE(lease_until, 0) > ?)");
    args.push(now);
  } else if (
    status === "awaiting_approval" ||
    status === "completed" ||
    status === "failed" ||
    status === "rejected"
  ) {
    conds.push("status = ?");
    args.push(status);
  }

  if (recipientKid) {
    conds.push("(recipient_kid IS NULL OR recipient_kid = '' OR recipient_kid = ?)");
    args.push(recipientKid);
  }

  args.push(lim);
  const { results } = await env.DB.prepare(
    `SELECT id, channel_id, share_id, parent_handoff_id, recipient_kid,
            status, requires_approval, burn_on_complete,
            claimed_by_hash, claim_token_hash, lease_until,
            result_share_id, created_at, updated_at, expires_at
       FROM handoffs
      WHERE ${conds.join(" AND ")}
      ORDER BY created_at DESC LIMIT ?`,
  )
    .bind(...args)
    .all<HandoffRow>();
  return results ?? [];
}

export async function claimHandoff(
  env: Env,
  channelId: string,
  id: string,
  claimedByHash: string,
  claimTokenHash: string,
  now: number,
  leaseUntil: number,
): Promise<TransitionResult> {
  const res = await env.DB.prepare(
    `UPDATE handoffs
        SET status = 'claimed',
            claimed_by_hash = ?,
            claim_token_hash = ?,
            lease_until = ?,
            updated_at = ?
      WHERE id = ?
        AND channel_id = ?
        AND expires_at > ?
        AND (status = 'pending' OR (status = 'claimed' AND COALESCE(lease_until, 0) <= ?))`,
  )
    .bind(claimedByHash, claimTokenHash, leaseUntil, now, id, channelId, now, now)
    .run();

  if ((res.meta?.changes ?? 0) === 0) {
    const existing = await getHandoff(env, channelId, id);
    if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
    return { ok: false, code: "conflict" };
  }
  const updated = await getHandoff(env, channelId, id);
  if (!updated) return { ok: false, code: "not_found" };
  return { ok: true, handoff: updated };
}

export async function heartbeatHandoff(
  env: Env,
  channelId: string,
  id: string,
  claimTokenHash: string,
  now: number,
  newLeaseUntil: number,
): Promise<TransitionResult> {
  const existing = await getHandoff(env, channelId, id);
  if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
  if (existing.status !== "claimed" || !existing.lease_until || existing.lease_until <= now) {
    return { ok: false, code: "conflict" };
  }
  if (existing.claim_token_hash !== claimTokenHash) return { ok: false, code: "forbidden" };

  const res = await env.DB.prepare(
    `UPDATE handoffs
        SET lease_until = ?, updated_at = ?
      WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
  )
    .bind(newLeaseUntil, now, id, channelId, claimTokenHash, now)
    .run();
  if ((res.meta?.changes ?? 0) === 0) return { ok: false, code: "conflict" };
  const updated = await getHandoff(env, channelId, id);
  return updated ? { ok: true, handoff: updated } : { ok: false, code: "not_found" };
}

export async function completeHandoff(
  env: Env,
  channelId: string,
  id: string,
  claimTokenHash: string,
  resultShareId: string | null,
  now: number,
): Promise<TransitionResult> {
  const existing = await getHandoff(env, channelId, id);
  if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
  if (existing.status !== "claimed" || !existing.lease_until || existing.lease_until <= now) {
    return { ok: false, code: "conflict" };
  }
  if (existing.claim_token_hash !== claimTokenHash) return { ok: false, code: "forbidden" };

  const res = await env.DB.prepare(
    `UPDATE handoffs
        SET status = 'completed',
            result_share_id = ?,
            lease_until = NULL,
            updated_at = ?
      WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
  )
    .bind(resultShareId || null, now, id, channelId, claimTokenHash, now)
    .run();
  if ((res.meta?.changes ?? 0) === 0) return { ok: false, code: "conflict" };
  const updated = await getHandoff(env, channelId, id);
  return updated ? { ok: true, handoff: updated } : { ok: false, code: "not_found" };
}

export async function failHandoff(
  env: Env,
  channelId: string,
  id: string,
  claimTokenHash: string,
  requeue: boolean,
  now: number,
): Promise<TransitionResult> {
  const existing = await getHandoff(env, channelId, id);
  if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
  if (existing.status !== "claimed" || !existing.lease_until || existing.lease_until <= now) {
    return { ok: false, code: "conflict" };
  }
  if (existing.claim_token_hash !== claimTokenHash) return { ok: false, code: "forbidden" };

  const res = requeue
    ? await env.DB.prepare(
        `UPDATE handoffs
            SET status = 'pending',
                claimed_by_hash = NULL,
                claim_token_hash = NULL,
                lease_until = NULL,
                updated_at = ?
          WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
      )
        .bind(now, id, channelId, claimTokenHash, now)
        .run()
    : await env.DB.prepare(
        `UPDATE handoffs
            SET status = 'failed',
                lease_until = NULL,
                updated_at = ?
          WHERE id = ? AND channel_id = ? AND status = 'claimed' AND claim_token_hash = ? AND lease_until > ?`,
      )
        .bind(now, id, channelId, claimTokenHash, now)
        .run();

  if ((res.meta?.changes ?? 0) === 0) return { ok: false, code: "conflict" };
  const updated = await getHandoff(env, channelId, id);
  return updated ? { ok: true, handoff: updated } : { ok: false, code: "not_found" };
}

export async function approveHandoff(
  env: Env,
  channelId: string,
  id: string,
  now: number,
): Promise<TransitionResult> {
  const res = await env.DB.prepare(
    `UPDATE handoffs
        SET status = 'pending', updated_at = ?
      WHERE id = ? AND channel_id = ? AND status = 'awaiting_approval' AND expires_at > ?`,
  )
    .bind(now, id, channelId, now)
    .run();
  if ((res.meta?.changes ?? 0) === 0) {
    const existing = await getHandoff(env, channelId, id);
    if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
    return { ok: false, code: "conflict" };
  }
  const updated = await getHandoff(env, channelId, id);
  return updated ? { ok: true, handoff: updated } : { ok: false, code: "not_found" };
}

export async function rejectHandoff(
  env: Env,
  channelId: string,
  id: string,
  now: number,
): Promise<TransitionResult> {
  const res = await env.DB.prepare(
    `UPDATE handoffs
        SET status = 'rejected', lease_until = NULL, updated_at = ?
      WHERE id = ? AND channel_id = ? AND status IN ('awaiting_approval', 'pending', 'claimed') AND expires_at > ?`,
  )
    .bind(now, id, channelId, now)
    .run();
  if ((res.meta?.changes ?? 0) === 0) {
    const existing = await getHandoff(env, channelId, id);
    if (!existing || existing.expires_at <= now) return { ok: false, code: "not_found" };
    return { ok: false, code: "conflict" };
  }
  const updated = await getHandoff(env, channelId, id);
  return updated ? { ok: true, handoff: updated } : { ok: false, code: "not_found" };
}

export async function revokeFileBundleNow(env: Env, shareId: string): Promise<void> {
  await env.DB.prepare(`UPDATE file_bundles SET never_expires = 0, expired_at = ? WHERE id = ?`)
    .bind(nowSeconds(), shareId)
    .run();
}

export async function deleteExpiredHandoffs(env: Env, now: number): Promise<number> {
  const res = await env.DB.prepare(`DELETE FROM handoffs WHERE expires_at <= ?`).bind(now).run();
  return res.meta?.changes ?? 0;
}
