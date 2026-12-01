"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict"),
  http = require("node:http");
const { Admin, identity } = require("../lib/admin.cjs");
test("reject a different OpenAI identity before writing", () => {
  assert.throws(
    () =>
      identity(
        {
          credentials: {
            email: "a@example.test",
            chatgpt_account_id: "workspace-a",
          },
        },
        { email: "a@example.test" },
        {
          access_token: "at",
          refresh_token: "rt",
          email: "a@example.test",
          chatgpt_account_id: "workspace-b",
        },
      ),
    (e) => e.code === "identity_mismatch",
  );
});
test("legacy organization workspace must match the newly authorized workspace", () => {
  const account = {
      credentials: {
        email: "legacy@example.test",
        organization_id: "workspace-original",
      },
    },
    login = { email: "legacy@example.test" },
    tokens = {
      email: login.email,
      access_token: "fixture-at",
      refresh_token: "fixture-rt",
    };
  for (const identityFields of [
    { organization_id: "workspace-other" },
    {
      chatgpt_account_id: "workspace-other",
      organization_id: "workspace-original",
    },
    {},
  ])
    assert.throws(
      () => identity(account, login, { ...tokens, ...identityFields }),
      (e) => e.code === "identity_mismatch",
    );
  for (const identityFields of [
    { organization_id: "workspace-original" },
    { chatgpt_account_id: "workspace-original" },
  ])
    assert.doesNotThrow(() =>
      identity(account, login, { ...tokens, ...identityFields }),
    );
});

test("admin methods send actual OAuth payloads", async () => {
  const calls = [];
  const server = http.createServer(async (req, res) => {
    let raw = "";
    for await (const b of req) raw += b;
    calls.push({
      url: req.url,
      method: req.method,
      body: raw ? JSON.parse(raw) : null,
      key: req.headers["x-api-key"],
    });
    res.setHeader("Content-Type", "application/json");
    res.end('{"code":0,"data":{"id":7}}');
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  try {
    const a = new Admin({
      admin_base_url: `http://127.0.0.1:${server.address().port}`,
      admin_api_key: "fixture",
    });
    await a.generate(5);
    await a.exchange("session", "code", "state", 5);
    await a.apply(7, {
      access_token: "fixture-at",
      refresh_token: "fixture-rt",
    });
    assert.equal(calls[0].body.proxy_id, 5);
    assert.equal(calls[1].body.session_id, "session");
    assert.equal(
      calls[2].url,
      "/api/v1/admin/accounts/7/apply-oauth-credentials",
    );
    assert.equal(calls[2].body.credentials.refresh_token, "fixture-rt");
    assert.ok(calls.every((x) => x.key === "fixture"));
  } finally {
    server.close();
  }
});

test("OAuth error code identifies deactivation, generic admin 401 is not a ban", async () => {
  let upstream = true;
  const server = http.createServer((req, res) => {
    res.writeHead(401, { "Content-Type": "application/json" });
    res.end(
      JSON.stringify(
        upstream
          ? {
              code: 502,
              reason: "OPENAI_OAUTH_TOKEN_EXCHANGE_FAILED",
              message:
                'token exchange failed: status 401, body: {"error":{"code":"account_deactivated"}}',
            }
          : { code: 401, message: "invalid admin key" },
      ),
    );
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  try {
    const a = new Admin({
      admin_base_url: `http://127.0.0.1:${server.address().port}`,
      admin_api_key: "fixture",
    });
    await assert.rejects(
      () => a.exchange("session", "code", "state"),
      (e) => e.code === "account_deactivated",
    );
    upstream = false;
    await assert.rejects(
      () => a.exchange("session", "code", "state"),
      (e) => e.code === "admin_auth",
    );
  } finally {
    server.close();
  }
});
