import { SELF } from "cloudflare:test";
import { describe, it, expect } from "vitest";

const BASE = "http://localhost";

async function body(res: Response): Promise<any> {
  return (await res.json()) as any;
}

async function login(): Promise<string> {
  const res = await SELF.fetch(`${BASE}/api/admin/login/owner-key`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ key: "hunter2" }),
  });
  expect(res.status).toBe(200);
  const m = (res.headers.get("Set-Cookie") ?? "").match(/agentgate_admin=([^;]+)/);
  expect(m).not.toBeNull();
  return `agentgate_admin=${m![1]}`;
}

async function createFilesShare(ct: string): Promise<string> {
  const res = await SELF.fetch(`${BASE}/api/files`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ encrypted_data: { ciphertext: ct, iv: "iv", salt: "salt" } }),
  });
  expect(res.status).toBe(201);
  return (await body(res)).data.id;
}

describe("channels and handoffs bus", () => {
  it("enforces token scopes, HITL approval, atomic claim, burn-on-complete, and revocation", async () => {
    const cookie = await login();
    const shareId = await createFilesShare("HANDOFF-CT-1");

    // Create channel
    const chId = `worker-ch-${Date.now()}`;
    let res = await SELF.fetch(`${BASE}/api/admin/channels`, {
      method: "POST",
      headers: { Cookie: cookie, "Content-Type": "application/json" },
      body: JSON.stringify({ id: chId, label: "Worker Pipeline", require_approval: true }),
    });
    expect(res.status).toBe(201);
    const created = (await body(res)).data;
    const pubTok = created.tokens.publish.token as string;
    const conTok = created.tokens.consume.token as string;
    const conTokId = created.tokens.consume.id as string;
    const appTok = created.tokens.approve.token as string;

    // Missing token -> 401; wrong scope -> 403
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: shareId }),
    });
    expect(res.status).toBe(401);

    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs`, {
      method: "POST",
      headers: { Authorization: `Bearer ${conTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: shareId }),
    });
    expect(res.status).toBe(403);

    // Publish handoff -> awaiting_approval
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs`, {
      method: "POST",
      headers: { Authorization: `Bearer ${pubTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: shareId, recipient_kid: "aabbccddeeff0011", burn_on_complete: true }),
    });
    expect(res.status).toBe(201);
    const hid = (await body(res)).data.handoff.id as string;

    // Claim blocked while awaiting_approval (409)
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs/${hid}/claim`, {
      method: "POST",
      headers: { Authorization: `Bearer ${conTok}` },
    });
    expect(res.status).toBe(409);

    // Approve unlocks handoff
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs/${hid}/approve`, {
      method: "POST",
      headers: { Authorization: `Bearer ${appTok}` },
    });
    expect(res.status).toBe(200);
    expect((await body(res)).data.handoff.status).toBe("pending");

    // Atomic claim succeeds once, second claim returns 409
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs/${hid}/claim`, {
      method: "POST",
      headers: { Authorization: `Bearer ${conTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ lease_seconds: 60 }),
    });
    expect(res.status).toBe(200);
    const claimToken = (await body(res)).data.claim_token as string;

    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs/${hid}/claim`, {
      method: "POST",
      headers: { Authorization: `Bearer ${conTok}` },
    });
    expect(res.status).toBe(409);

    // Complete burns source share
    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs/${hid}/complete`, {
      method: "POST",
      headers: { Authorization: `Bearer ${conTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ claim_token: claimToken, result_share_id: "DONE123" }),
    });
    expect(res.status).toBe(200);
    expect((await body(res)).data.burned).toBe(true);

    // Source share is now 404
    res = await SELF.fetch(`${BASE}/api/share/${shareId}`);
    expect(res.status).toBe(404);

    // Revoking consume token immediately blocks access (401)
    res = await SELF.fetch(`${BASE}/api/admin/channels/${chId}/tokens/${conTokId}`, {
      method: "DELETE",
      headers: { Cookie: cookie },
    });
    expect(res.status).toBe(200);

    res = await SELF.fetch(`${BASE}/api/channels/${chId}/handoffs`, {
      headers: { Authorization: `Bearer ${conTok}` },
    });
    expect(res.status).toBe(401);
  });
});
