"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict"),
  fs = require("node:fs"),
  os = require("node:os"),
  path = require("node:path");
const { createWorker } = require("../lib/worker.cjs");
const { Failure } = require("../lib/admin.cjs");
async function fixture(
  t,
  {
    wrongIdentity = false,
    failFinal = false,
    missingProxy = false,
    proxyChanged = false,
    organizationChanged = false,
    assignProxyDuringLogin = false,
  } = {},
) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "oauth-worker-fixture-"));
  const calls = [];
  let account = {
    id: 7,
    platform: "openai",
    type: "oauth",
    status: "error",
    schedulable: true,
    proxy_id: missingProxy ? null : 5,
    error_message: "OAuth 401 invalid_grant",
    credentials: {
      email: "fixture@example.test",
      chatgpt_account_id: "workspace",
    },
  };
  let applied = 0,
    proxyReads = 0;
  const admin = {
    listOpenAIOAuthAccounts: async (page, pageSize) => ({
      items: page === 1 ? [structuredClone(account)] : [],
      total: 1,
      page,
      page_size: pageSize,
      pages: 1,
    }),
    get: async (id) => {
      if (id !== 7) throw new Failure("account_unavailable");
      if (failFinal && applied) throw new Failure("admin_unavailable", true);
      return structuredClone(account);
    },
    getProxy: async (id) => {
      assert.equal(id, 5);
      proxyReads++;
      return {
        id: 5,
        protocol: "http",
        host: "127.0.0.1",
        port: proxyChanged && proxyReads > 1 ? 9999 : 8888,
        status: "active",
        username: "proxy-user",
        password: "proxy-secret",
      };
    },
    generate: async (proxyID) => {
      assert.equal(proxyID, missingProxy ? null : 5);
      calls.push("generate");
      return { auth_url: "fixture", session_id: "session" };
    },
    exchange: async (s, c, state, proxyID) => {
      if (organizationChanged)
        account.credentials.organization_id = "changed-workspace";
      assert.equal(proxyID, undefined);
      calls.push("exchange");
      assert.equal(s, "session");
      assert.equal(c, "fixture-code");
      assert.equal(state, "fixture-state");
      return {
        access_token: "private-at",
        refresh_token: "private-rt",
        email: wrongIdentity ? "other@example.test" : "fixture@example.test",
        chatgpt_account_id: "workspace",
        plan_type: "plus",
        subscription_expires_at: "2027-02-01T00:00:00Z",
        expires_at: 1900000000,
      };
    },
    apply: async (id, creds) => {
      calls.push("apply");
      assert.equal(id, 7);
      assert.equal(creds.access_token, "private-at");
      applied++;
      account = {
        ...account,
        status: "active",
        error_message: "",
        temp_unschedulable_reason: "",
        credentials: { ...account.credentials, ...creds },
      };
    },
  };
  const config = {
    admin_base_url: "http://127.0.0.1:8080",
    worker_token: "fixture-worker-token-0123456789",
    state_dir: dir,
    accounts: [
      {
        account_id: 7,
        email: "fixture@example.test",
        password: "secret-password",
        totp_secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
      },
    ],
  };
  const server = createWorker(config, {
    admin,
    loginBrowser: async (_chromium, _config, login) => {
      if (missingProxy) assert.equal(login.resolved_proxy, null);
      else {
        assert.equal(login.resolved_proxy.id, 5);
        assert.ok(login.resolved_proxy.upstreamURL.includes("proxy-user"));
      }
      if (assignProxyDuringLogin) account.proxy_id = 5;
      calls.push("browser");
      return { code: "fixture-code", state: "fixture-state" };
    },
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  t.after(() => {
    server.close();
    fs.rmSync(dir, { recursive: true, force: true });
  });
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    calls,
    config,
    dir,
    get applied() {
      return applied;
    },
  };
}
async function login(f, id = "a".repeat(32)) {
  const r = await fetch(f.url + "/v1/login", {
    method: "POST",
    headers: {
      Authorization: "Bearer " + f.config.worker_token,
      "Content-Type": "application/json",
    },
    body: JSON.stringify({
      job_id: id,
      account_id: 7,
      host_origin: f.config.admin_base_url,
    }),
  });
  return r.json();
}
test("automatic browser login, exchange, apply and verified recovery; idempotent replay", async (t) => {
  const f = await fixture(t);
  const first = await login(f);
  assert.equal(first.result, "recovered");
  assert.equal(first.ok, true);
  assert.deepEqual(f.calls, ["generate", "browser", "exchange", "apply"]);
  assert.equal((await login(f)).result, "recovered");
  assert.equal(f.applied, 1);
  const profileResponse = await fetch(f.url + "/v1/profiles", {
    headers: {
      Authorization: "Bearer " + f.config.worker_token,
      "X-Host-Origin": f.config.admin_base_url,
    },
  });
  const profiles = (await profileResponse.json()).data;
  assert.equal(profiles[0].plan_type, "plus");
  assert.equal(profiles[0].subscription_expires_at, "2027-02-01T00:00:00.000Z");
  assert.equal(profiles[0].account_status, "authenticated");
  const saved = fs.readFileSync(
    path.join(f.dir, "a".repeat(32) + ".json"),
    "utf8",
  );
  for (const secret of [
    "private-at",
    "private-rt",
    "secret-password",
    "GEZDG",
    "proxy-user",
    "proxy-secret",
  ])
    assert.ok(!saved.includes(secret));
});
test("OAuth identity mismatch never writes credentials", async (t) => {
  const f = await fixture(t, { wrongIdentity: true });
  assert.equal((await login(f)).code, "identity_mismatch");
  assert.equal(f.applied, 0);
});
test("unauthenticated request denied", async (t) => {
  const f = await fixture(t);
  assert.equal((await fetch(f.url + "/health")).status, 401);
});

test("directory reads host accounts and never returns login secrets", async (t) => {
  const f = await fixture(t);
  const res = await fetch(f.url + "/v1/accounts?page=1&page_size=100", {
    headers: {
      Authorization: "Bearer " + f.config.worker_token,
      "X-Host-Origin": f.config.admin_base_url,
    },
  });
  const raw = await res.text();
  const body = JSON.parse(raw);
  assert.equal(body.data.total, 1);
  assert.equal(body.data.items[0].id, 7);
  assert.equal(body.data.items[0].login_available, true);
  for (const secret of [
    "secret-password",
    "GEZDGNB",
    "private-at",
    "private-rt",
  ])
    assert.ok(!raw.includes(secret));
});

test("restart preserves uncertain job without launching another browser", async (t) => {
  const f = await fixture(t);
  const id = "b".repeat(32);
  fs.writeFileSync(
    path.join(f.dir, id + ".json"),
    JSON.stringify({ job_id: id, account_id: 7, result: "running", ok: false }),
  );
  let launched = 0;
  const second = createWorker(f.config, {
    admin: {},
    loginBrowser: async () => {
      launched++;
    },
  });
  await new Promise((r) => second.listen(0, "127.0.0.1", r));
  t.after(() => second.close());
  const res = await fetch(
    `http://127.0.0.1:${second.address().port}/v1/jobs/${id}`,
    { headers: { Authorization: "Bearer " + f.config.worker_token } },
  );
  assert.equal((await res.json()).code, "outcome_unknown");
  assert.equal(launched, 0);
});

test("query failure after apply is uncertain and never repeats authorization", async (t) => {
  const f = await fixture(t, { failFinal: true });
  const first = await login(f);
  assert.equal(first.code, "outcome_unknown");
  assert.equal(first.retryable, false);
  assert.equal((await login(f)).code, "outcome_unknown");
  assert.equal(f.applied, 1);
});

test("deleted configured account is absent from the live host directory", async (t) => {
  const f = await fixture(t);
  f.config.accounts.unshift({ account_id: 6, email: "deleted@example.test" });
  const res = await fetch(f.url + "/v1/accounts?page=1&page_size=100", {
    headers: {
      Authorization: "Bearer " + f.config.worker_token,
      "X-Host-Origin": f.config.admin_base_url,
    },
  });
  const body = await res.json();
  assert.equal(body.data.items.length, 1);
  assert.equal(body.data.items[0].id, 7);
});

test("unbound account logs in directly and verifies recovered credentials", async (t) => {
  const f = await fixture(t, { missingProxy: true });
  const result = await login(f);
  assert.equal(result.ok, true);
  assert.equal(result.proxy_id, null);
  assert.deepEqual(f.calls, ["generate", "browser", "exchange", "apply"]);
  assert.equal(f.applied, 1);
});

test("a proxy assigned during direct login blocks credential writeback", async (t) => {
  const f = await fixture(t, { missingProxy: true, assignProxyDuringLogin: true });
  assert.equal((await login(f)).code, "account_changed");
  assert.equal(f.applied, 0);
});
test("changed proxy configuration blocks credential writeback", async (t) => {
  const f = await fixture(t, { proxyChanged: true });
  assert.equal((await login(f)).code, "proxy_changed");
  assert.equal(f.applied, 0);
});

test("changed legacy organization metadata blocks credential writeback", async (t) => {
  const f = await fixture(t, { organizationChanged: true });
  assert.equal((await login(f)).code, "account_changed");
  assert.equal(f.applied, 0);
});
