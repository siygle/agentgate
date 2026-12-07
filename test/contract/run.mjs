// Framework-agnostic HTTP contract test for AgentGate.
// Runs the same assertions against ANY backend (Go self-host or wrangler dev)
// so the two implementations cannot drift. See docs/api-contract.md.
//
// Usage: BASE_URL=http://localhost:8787 node test/contract/run.mjs
//        node test/contract/run.mjs http://localhost:18080

const BASE = (process.argv[2] || process.env.BASE_URL || "http://localhost:8787").replace(/\/$/, "");

let passed = 0;
const failures = [];

function check(name, cond, detail) {
  if (cond) {
    passed++;
    console.log(`  ✓ ${name}`);
  } else {
    failures.push(`${name}${detail ? ` — ${detail}` : ""}`);
    console.log(`  ✗ ${name}${detail ? ` — ${detail}` : ""}`);
  }
}

// The server never decrypts, so any non-empty strings are valid ciphertext.
const sample = () => ({
  encrypted_data: {
    ciphertext: "Y2lwaGVydGV4dA==",
    iv: "aXYtdmFsdWU=",
    salt: "c2FsdC12YWx1ZQ==",
  },
});

async function main() {
  console.log(`Contract test against ${BASE}\n`);

  // --- create (files) ---
  let r = await fetch(`${BASE}/api/files`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(sample()),
  });
  check("POST /api/files -> 201", r.status === 201, `got ${r.status}`);
  let body = await r.json();
  check("create envelope success", body.success === true);
  const fileId = body.data?.id;
  const fileToken = body.data?.owner_token;
  check("create returns id", !!fileId);
  check("create returns owner_token", !!fileToken);
  check("preview_url uses /s/", (body.data?.preview_url || "").includes(`/s/${fileId}`));
  check("manage_url has #owner=", (body.data?.manage_url || "").includes("#owner="));

  // --- get (files) ---
  r = await fetch(`${BASE}/api/files/${fileId}`);
  check("GET /api/files/{id} -> 200", r.status === 200, `got ${r.status}`);
  body = await r.json();
  check("get returns nested encrypted_data.ciphertext", body.data?.encrypted_data?.ciphertext === sample().encrypted_data.ciphertext);
  check("get kind = files", body.data?.kind === "files");
  check("get never_expires = false", body.data?.never_expires === false);
  check("get has expires_at", typeof body.data?.expires_at === "string" && body.data.expires_at.length > 0);

  // --- get missing -> 404 ---
  r = await fetch(`${BASE}/api/files/ZZZZZZ`);
  check("GET missing -> 404", r.status === 404, `got ${r.status}`);

  // --- create (diff) ---
  r = await fetch(`${BASE}/api/diff`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(sample()),
  });
  check("POST /api/diff -> 201", r.status === 201, `got ${r.status}`);
  body = await r.json();
  const diffId = body.data?.id;
  check("diff preview_url uses /s/", (body.data?.preview_url || "").includes(`/s/${diffId}`));
  r = await fetch(`${BASE}/api/diff/${diffId}`);
  body = await r.json();
  check("GET diff kind = diff", body.data?.kind === "diff");

  // --- validation ---
  r = await fetch(`${BASE}/api/files`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ encrypted_data: { ciphertext: "", iv: "x", salt: "y" } }),
  });
  check("POST missing ciphertext -> 400", r.status === 400, `got ${r.status}`);

  // --- patch auth ---
  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Authorization: "Bearer wrong-token" },
    body: JSON.stringify({ never_expires: true }),
  });
  check("PATCH wrong token -> 401", r.status === 401, `got ${r.status}`);

  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ never_expires: true }),
  });
  check("PATCH no token -> 401", r.status === 401, `got ${r.status}`);

  // --- patch never_expires on/off ---
  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${fileToken}` },
    body: JSON.stringify({ never_expires: true }),
  });
  check("PATCH valid token -> 200", r.status === 200, `got ${r.status}`);
  body = await r.json();
  check("PATCH never_expires = true", body.data?.never_expires === true);

  r = await fetch(`${BASE}/api/files/${fileId}`);
  body = await r.json();
  check("GET after patch: never_expires true", body.data?.never_expires === true);
  check("GET after patch: no expires_at", !body.data?.expires_at);

  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PATCH",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${fileToken}` },
    body: JSON.stringify({ never_expires: false }),
  });
  body = await r.json();
  check("PATCH back to expiring -> 200 with reset expires_at", r.status === 200 && typeof body.data?.expires_at === "string" && body.data.expires_at.length > 0);

  // --- put (re-key: replace ciphertext) ---
  const rekeyed = {
    encrypted_data: { ciphertext: "cmVrZXllZA==", iv: "bmV3LWl2AAAA", salt: "bmV3LXNhbHQ=" },
  };
  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json", Authorization: "Bearer wrong-token" },
    body: JSON.stringify(rekeyed),
  });
  check("PUT wrong token -> 401", r.status === 401, `got ${r.status}`);

  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(rekeyed),
  });
  check("PUT no token -> 401", r.status === 401, `got ${r.status}`);

  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${fileToken}` },
    body: JSON.stringify({ encrypted_data: { ciphertext: "abc", iv: "", salt: "y" } }),
  });
  check("PUT missing ciphertext fields -> 400", r.status === 400, `got ${r.status}`);

  r = await fetch(`${BASE}/api/files/${fileId}`, {
    method: "PUT",
    headers: { "Content-Type": "application/json", Authorization: `Bearer ${fileToken}` },
    body: JSON.stringify(rekeyed),
  });
  check("PUT valid token -> 200", r.status === 200, `got ${r.status}`);

  r = await fetch(`${BASE}/api/files/${fileId}`);
  body = await r.json();
  check("GET after put: ciphertext replaced", body.data?.encrypted_data?.ciphertext === rekeyed.encrypted_data.ciphertext);

  // --- pages ---
  r = await fetch(`${BASE}/`);
  check("GET / -> 200 html", r.status === 200 && (r.headers.get("content-type") || "").includes("text/html"));
  // /s/ is the route new shares use; the five kind-specific prefixes are permanent
  // aliases, because a --no-expiry link handed out long ago must keep resolving. All six
  // serve the same shell.
  for (const prefix of ["s", "p", "f", "app", "plan", "d"]) {
    r = await fetch(`${BASE}/${prefix}/${fileId}`);
    check(
      `GET /${prefix}/{id} -> 200 html shell`,
      r.status === 200 && (r.headers.get("content-type") || "").includes("text/html"),
    );
    if (prefix === "s") {
      // Share content runs in a sandboxed iframe, so the host page needs no inline
      // script and no third-party origin. A missing CSP here would be a regression.
      const csp = r.headers.get("content-security-policy") || "";
      check("share shell sends a CSP", csp.includes("default-src 'self'"));
      // 'unsafe-inline' is unavoidable here (a srcdoc iframe inherits this policy and the
      // sandbox is all inline scripts), but no third-party script origin may appear, and
      // connect-src must stay same-origin so nothing can be sent off-site.
      check("share shell CSP allows no third-party script", !/script-src[^;]*https?:/.test(csp));
      check("share shell CSP keeps connect same-origin", csp.includes("connect-src 'self'"));
      check("share shell CSP forbids embedding", csp.includes("frame-ancestors 'none'"));
      check("share shell CSP allows the sandbox frame", csp.includes("frame-src blob: data:"));
    }
  }
  r = await fetch(`${BASE}/static/renderers/doc/frame.html`, { redirect: "manual" });
  check("renderer shell served without a redirect", r.status === 200);
  for (const name of ["diff", "files"]) {
    r = await fetch(`${BASE}/static/renderers/${name}/frame.html`, { redirect: "manual" });
    check(`renderer ${name} shell served`, r.status === 200);
  }

  // --- kind-agnostic lookup (backs /s/{id}) ---
  r = await fetch(`${BASE}/api/share/${fileId}`);
  check("GET /api/share/{id} sends permissive CORS header", r.headers.get("access-control-allow-origin") === "*");
  body = await r.json();
  check("GET /api/share/{id} finds a file bundle", r.status === 200 && body.data?.kind === "files");
  check("GET /api/share/{id} returns the ciphertext", !!body.data?.encrypted_data?.ciphertext);
  r = await fetch(`${BASE}/api/share/${diffId}`);
  body = await r.json();
  check("GET /api/share/{id} finds a diff", r.status === 200 && body.data?.kind === "diff");
  r = await fetch(`${BASE}/api/share/NOPE12`);
  check("GET /api/share/{id} unknown -> 404", r.status === 404);

  // --- llms ---
  r = await fetch(`${BASE}/llms.txt`);
  const txt = await r.text();
  check("GET /llms.txt -> 200 with base url", r.status === 200 && txt.includes(BASE));

  // --- v2 envelope passthrough (server stores encrypted_data verbatim) ---
  const v2ed = {
    v: 2, ciphertext: "djJjdA==", iv: "djJpdg==", salt: "djJzYWx0",
    iv_p: "djJpdnA=", wrap_pass: "djJ3cA==",
    wrap_recov: { epk: "ZXBr", iv: "cml2", ct: "cmN0" },
  };
  r = await fetch(`${BASE}/api/files`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ encrypted_data: v2ed }),
  });
  check("POST v2 envelope -> 201", r.status === 201, `got ${r.status}`);
  const v2id = (await r.json()).data?.id;
  r = await fetch(`${BASE}/api/files/${v2id}`);
  body = await r.json();
  check("v2 get preserves wrap_pass", body.data?.encrypted_data?.wrap_pass === v2ed.wrap_pass);
  check("v2 get preserves wrap_recov.epk", body.data?.encrypted_data?.wrap_recov?.epk === "ZXBr");
  check("v2 get preserves version", body.data?.encrypted_data?.v === 2);

  // --- admin dashboard ---
  // Always: the protected surface must be gated on both backends.
  r = await fetch(`${BASE}/api/admin/shares`);
  check("GET /api/admin/shares without session -> 401", r.status === 401, `got ${r.status}`);
  r = await fetch(`${BASE}/api/admin/session`);
  body = await r.json();
  check("GET /api/admin/session -> 200 status probe", r.status === 200 && body.success === true);

  // Full CRUD assertions run only when a session is available. Provide the owner
  // key via ADMIN_OWNER_KEY (the runner logs in itself) or a ready cookie via
  // ADMIN_SESSION (e.g. "agentgate_admin=...").
  let adminCookie = process.env.ADMIN_SESSION || "";
  const ownerKey = process.env.ADMIN_OWNER_KEY;
  if (ownerKey && !adminCookie) {
    const lr = await fetch(`${BASE}/api/admin/login/owner-key`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ key: ownerKey }),
    });
    if (lr.status === 200) {
      const m = (lr.headers.get("set-cookie") || "").match(/agentgate_admin=([^;]+)/);
      if (m) adminCookie = `agentgate_admin=${m[1]}`;
      check("admin owner-key login -> 200 + cookie", !!adminCookie);
    } else {
      check("admin owner-key login -> 200 + cookie", false, `got ${lr.status}`);
    }
  }

  if (!adminCookie) {
    console.log("  · admin CRUD assertions skipped (set ADMIN_OWNER_KEY or ADMIN_SESSION)");
  } else {
    const H = { Cookie: adminCookie };
    const CT_DIFF = "Y29udHJhY3QtYWRtaW4tZGlmZg==";
    const CT_FILES = "Y29udHJhY3QtYWRtaW4tZmlsZXM=";
    const mk = async (kind, ct) => {
      const rr = await fetch(`${BASE}/api/${kind}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ encrypted_data: { ciphertext: ct, iv: "aXY=", salt: "c2E=" } }),
      });
      return (await rr.json()).data?.id;
    };
    const adDiff = await mk("diff", CT_DIFF);
    const adFiles = await mk("files", CT_FILES);

    r = await fetch(`${BASE}/api/admin/shares?limit=200`, { headers: H });
    check("admin list -> 200", r.status === 200, `got ${r.status}`);
    const listText = await r.text();
    check("admin list never leaks ciphertext", !listText.includes(CT_DIFF) && !listText.includes(CT_FILES));
    const listBody = JSON.parse(listText);
    const items = listBody.data?.items || [];
    const ids = items.map((i) => i.id);
    check("admin list includes created ids", ids.includes(adDiff) && ids.includes(adFiles));
    const di = items.find((i) => i.id === adDiff);
    check("admin list item status active", di?.status === "active");
    check("admin list created_at is RFC3339", typeof di?.created_at === "string" && /\dT\d/.test(di.created_at));
    check("admin list has byte_size field", di && Object.prototype.hasOwnProperty.call(di, "byte_size"));

    r = await fetch(`${BASE}/api/admin/diff/${adDiff}`, {
      method: "PATCH",
      headers: { ...H, "Content-Type": "application/json" },
      body: JSON.stringify({ never_expires: true }),
    });
    body = await r.json();
    check("admin keep-forever -> 200 never_expires", r.status === 200 && body.data?.never_expires === true);

    r = await fetch(`${BASE}/api/admin/files/${adFiles}/revoke`, { method: "POST", headers: H });
    check("admin revoke -> 200", r.status === 200, `got ${r.status}`);
    r = await fetch(`${BASE}/api/files/${adFiles}`);
    check("revoked share GET -> 404", r.status === 404, `got ${r.status}`);
    r = await fetch(`${BASE}/api/admin/shares?limit=200&status=expired`, { headers: H });
    const exIds = ((await r.json()).data?.items || []).map((i) => i.id);
    check("revoked share listed as expired", exIds.includes(adFiles));

    r = await fetch(`${BASE}/api/admin/diff/${adDiff}/reshare`, { method: "POST", headers: H });
    body = await r.json();
    const reshareId = body.data?.id;
    check("admin reshare -> 200 new id", r.status === 200 && !!reshareId && reshareId !== adDiff);
    r = await fetch(`${BASE}/api/diff/${reshareId}`);
    body = await r.json();
    check("reshared GET returns same ciphertext", body.data?.encrypted_data?.ciphertext === CT_DIFF);

    r = await fetch(`${BASE}/api/admin/diff/${adDiff}`, { method: "DELETE", headers: H });
    check("admin delete -> 200", r.status === 200, `got ${r.status}`);
    r = await fetch(`${BASE}/api/diff/${adDiff}`);
    check("deleted share GET -> 404", r.status === 404, `got ${r.status}`);

    r = await fetch(`${BASE}/api/admin/bogus/x`, { method: "DELETE", headers: H });
    check("admin unknown kind -> 404", r.status === 404, `got ${r.status}`);

    // --- reset-reshare (v2) + recovery-dek ---
    const RCT = "cmVzZXQtY3Q=";
    const rr = await fetch(`${BASE}/api/diff`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ encrypted_data: {
        v: 2, ciphertext: RCT, iv: "aXY=", salt: "c2E=",
        iv_p: "aXZw", wrap_pass: "d3A=", wrap_recov: { epk: "ZQ==", iv: "aQ==", ct: "Yw==" },
      } }),
    });
    const rsSrc = (await rr.json()).data?.id;

    r = await fetch(`${BASE}/api/admin/diff/${rsSrc}/recovery-dek`, { headers: H });
    body = await r.json();
    check("recovery-dek -> 200 wrap_recov", r.status === 200 && body.data?.wrap_recov?.epk === "ZQ==");

    r = await fetch(`${BASE}/api/admin/diff/${rsSrc}/reset-reshare`, {
      method: "POST", headers: { ...H, "Content-Type": "application/json" },
      body: JSON.stringify({ salt: "bmV3cw==", iv_p: "bmV3aXZw", wrap_pass: "bmV3d3A=" }),
    });
    body = await r.json();
    const rsNew = body.data?.id;
    check("reset-reshare -> 200 new id", r.status === 200 && !!rsNew && rsNew !== rsSrc);

    r = await fetch(`${BASE}/api/diff/${rsNew}`);
    body = await r.json();
    check("reset-reshare new share: new wrap_pass", body.data?.encrypted_data?.wrap_pass === "bmV3d3A=");
    check("reset-reshare new share: same ciphertext", body.data?.encrypted_data?.ciphertext === RCT);
    check("reset-reshare new share: wrap_recov preserved", body.data?.encrypted_data?.wrap_recov?.epk === "ZQ==");

    r = await fetch(`${BASE}/api/diff/${rsSrc}`);
    check("reset-reshare source revoked -> 404", r.status === 404, `got ${r.status}`);

    // v1 share is not reset-capable.
    const v1r = await fetch(`${BASE}/api/diff`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ encrypted_data: { ciphertext: "djE=", iv: "aXY=", salt: "c2E=" } }),
    });
    const v1id = (await v1r.json()).data?.id;
    r = await fetch(`${BASE}/api/admin/diff/${v1id}/recovery-dek`, { headers: H });
    check("recovery-dek on v1 -> 409", r.status === 409, `got ${r.status}`);
    r = await fetch(`${BASE}/api/admin/diff/${v1id}/reset-reshare`, {
      method: "POST", headers: { ...H, "Content-Type": "application/json" },
      body: JSON.stringify({ salt: "a", iv_p: "b", wrap_pass: "c" }),
    });
    check("reset-reshare on v1 -> 409", r.status === 409, `got ${r.status}`);

    // --- Phase 2: Agent Channels & Handoffs bus ---
    const chName = `contract-ch-${Date.now()}`;
    r = await fetch(`${BASE}/api/admin/channels`, {
      method: "POST", headers: { ...H, "Content-Type": "application/json" },
      body: JSON.stringify({ id: chName, label: "Contract Channel", require_approval: true }),
    });
    body = await r.json();
    check("admin create channel -> 201", r.status === 201 && body.data?.channel?.id === chName);
    const chPubTok = body.data?.tokens?.publish?.token;
    const chConTok = body.data?.tokens?.consume?.token;
    const chConTid = body.data?.tokens?.consume?.id;
    const chAppTok = body.data?.tokens?.approve?.token;
    check("channel mints scoped initial tokens", !!chPubTok && !!chConTok && !!chAppTok);

    const hShareRes = await fetch(`${BASE}/api/files`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ encrypted_data: { v: 2, ciphertext: "aG5k", iv: "aXY=", salt: "c2E=", wrap_recipients: [{ kid: "0123456789abcdef", epk: "ZQ==", iv: "aQ==", ct: "Yw==" }] } }),
    });
    const hShareId = (await hShareRes.json()).data?.id;
    check("POST recipient-only v2 share -> 201", hShareRes.status === 201 && !!hShareId);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs`, {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: hShareId }),
    });
    check("channel publish without token -> 401", r.status === 401, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: hShareId }),
    });
    check("channel publish with consume token -> 403", r.status === 403, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs`, {
      method: "POST", headers: { Authorization: `Bearer ${chPubTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ share_id: hShareId, recipient_kid: "0123456789abcdef", burn_on_complete: true }),
    });
    body = await r.json();
    const hid = body.data?.handoff?.id;
    check("channel publish -> 201 awaiting_approval", r.status === 201 && body.data?.handoff?.status === "awaiting_approval" && !!hid);

    // HITL handoff-status probe: 404 without auth, 200 with approve token or admin session.
    r = await fetch(`${BASE}/api/share/${hShareId}/handoff-status`);
    check("handoff-status without auth -> 404", r.status === 404, `got ${r.status}`);
    r = await fetch(`${BASE}/api/share/${hShareId}/handoff-status`, {
      headers: { Authorization: `Bearer ${chAppTok}` },
    });
    body = await r.json();
    check("handoff-status with approve token -> 200", r.status === 200 && body.data?.auth_mode === "token" && body.data?.handoff?.status === "awaiting_approval");
    r = await fetch(`${BASE}/api/share/${hShareId}/handoff-status`, { headers: H });
    body = await r.json();
    check("handoff-status with admin cookie -> 200", r.status === 200 && body.data?.auth_mode === "admin");

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/claim`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}` },
    });
    check("claim while awaiting_approval -> 409", r.status === 409, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/approve`, {
      method: "POST", headers: { Authorization: `Bearer ${chAppTok}` },
    });
    body = await r.json();
    check("approve transitions to pending -> 200", r.status === 200 && body.data?.handoff?.status === "pending");

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/claim`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ lease_seconds: 60 }),
    });
    body = await r.json();
    const claimTok = body.data?.claim_token;
    check("atomic claim -> 200 + claim_token", r.status === 200 && !!claimTok);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/claim`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}` },
    });
    check("double claim -> 409", r.status === 409, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/heartbeat`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ claim_token: claimTok, lease_seconds: 120 }),
    });
    check("heartbeat -> 200", r.status === 200, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs/${hid}/complete`, {
      method: "POST", headers: { Authorization: `Bearer ${chConTok}`, "Content-Type": "application/json" },
      body: JSON.stringify({ claim_token: claimTok, result_share_id: "DONE1" }),
    });
    body = await r.json();
    check("complete burns source share -> 200", r.status === 200 && body.data?.burned === true);

    r = await fetch(`${BASE}/api/share/${hShareId}`);
    check("burned share GET -> 404", r.status === 404, `got ${r.status}`);

    r = await fetch(`${BASE}/api/admin/channels/${chName}/tokens/${chConTid}`, { method: "DELETE", headers: H });
    check("admin revoke channel token -> 200", r.status === 200, `got ${r.status}`);

    r = await fetch(`${BASE}/api/channels/${chName}/handoffs`, { headers: { Authorization: `Bearer ${chConTok}` } });
    check("revoked channel token -> 401", r.status === 401, `got ${r.status}`);

    r = await fetch(`${BASE}/api/admin/channels/${chName}`, { method: "DELETE", headers: H });
    check("admin delete channel -> 200", r.status === 200, `got ${r.status}`);

    r = await fetch(`${BASE}/api/admin/logout`, { method: "POST", headers: H });
    check("admin logout -> 200", r.status === 200, `got ${r.status}`);
  }

  console.log(`\n${passed} passed, ${failures.length} failed`);
  if (failures.length) {
    console.log("\nFailures:");
    for (const f of failures) console.log(`  - ${f}`);
    process.exit(1);
  }
}

main().catch((e) => {
  console.error("Contract test crashed:", e);
  process.exit(1);
});
