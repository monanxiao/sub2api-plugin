"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict"),
  fs = require("node:fs"),
  os = require("node:os"),
  path = require("node:path"),
  http = require("node:http"),
  { once } = require("node:events"),
  { spawn } = require("node:child_process"),
  { createInterface } = require("node:readline");
const { Failure } = require("../lib/admin.cjs");
const { createWorker } = require("../lib/worker.cjs");

const selectedEmail = "selected@example.test";
const otherEmail = "other@example.test";
const workerToken = "fixture-worker-token-0123456789";
const requestID = "c".repeat(32);
const proxy = {
  id: 5,
  status: "active",
  host: "192.0.2.7",
  port: 8080,
  protocol: "http",
  username: "private-proxy-user",
  password: "private-proxy-password",
};
const row = (email) => ({
  email,
  password: "private-login-password",
  totp_secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
  proxy: {
    host: proxy.host,
    port: proxy.port,
    protocol: proxy.protocol,
    username: proxy.username,
    password: proxy.password,
  },
});
const account = (id, email) => ({
  id,
  platform: "openai",
  type: "oauth",
  status: "active",
  schedulable: true,
  credentials: { email, chatgpt_account_id: "workspace-" + id },
  proxy_id: proxy.id,
});

function temp(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "oauth-warehouse-fixture-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  return dir;
}

async function serve(t, server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => server.close());
  return `http://127.0.0.1:${server.address().port}`;
}

async function fixture(t, { accounts, failure, onExchange, direct = false } = {}) {
  const rows = accounts ?? [account(3, otherEmail), account(7, selectedEmail)];
  const calls = [];
  const config = {
    admin_base_url: "http://127.0.0.1:8080",
    admin_api_key: "fixture-admin-key",
    worker_token: workerToken,
    state_dir: temp(t),
    imported_accounts: [row(otherEmail), { ...row(selectedEmail), ...(direct ? { proxy: null } : {}) }],
    accounts: [],
  };
  const get = (id) => rows.find((entry) => entry.id === id);
  const admin = {
    listOpenAIOAuthAccounts: async (page, size) => ({
      page,
      pages: Math.max(rows.length, 1),
      page_size: size,
      total: rows.length,
      items: structuredClone(rows.slice(page - 1, page)),
    }),
    get: async (id) => structuredClone(get(id)),
    listActiveProxies: async () => {
      assert.equal(direct, false, "Direct import must not access the proxy directory");
      return [proxy];
    },
    setAccountProxy: async (id, proxyID) => {
      assert.equal(direct, true);
      assert.equal(id, 7);
      assert.equal(proxyID, null);
      calls.push("direct:7");
      get(id).proxy_id = null;
      return structuredClone(get(id));
    },
    getProxy: async (id) => {
      assert.equal(direct, false, "Direct login must not resolve a proxy");
      assert.equal(id, proxy.id);
      return proxy;
    },
    generate: async (id) => {
      assert.equal(id, direct ? null : proxy.id);
      calls.push("generate");
      return { session_id: "session", auth_url: "fixture" };
    },
    exchange: async (id, code, state, proxyID) => {
      assert.deepEqual([id, code, state, proxyID], ["session", "code", "state", undefined]);
      calls.push("exchange");
      if (onExchange) onExchange(rows);
      return {
        email: failure === "mismatch" ? otherEmail : selectedEmail,
        access_token: "private-access-token",
        refresh_token: "private-refresh-token",
        chatgpt_account_id: "workspace-7",
        plan_type: "plus",
        subscription_expires_at: "2027-12-01T00:00:00Z",
      };
    },
    apply: async (id, credentials) => {
      assert.equal(id, 7);
      calls.push("apply:7");
      get(id).credentials = credentials;
    },
    createOpenAIOAuthAccount: async (email, proxyID, credentials, idempotencyKey) => {
      assert.equal(email, selectedEmail);
      assert.equal(proxyID, direct ? null : proxy.id);
      assert.equal(credentials.email, selectedEmail);
      assert.match(idempotencyKey, /^gpt-auth-account-[a-f0-9]{64}$/);
      calls.push("create:7");
      const created = { ...account(7, email), credentials, proxy_id: proxyID };
      rows.push(created);
      return created;
    },
  };
  const url = await serve(t, createWorker(config, {
    admin,
    loginBrowser: async (_chromium, _config, login) => {
      calls.push("browser:" + login.email);
      if (failure === "deactivated") throw new Failure("account_deactivated");
      assert.equal(login.email, selectedEmail);
      assert.equal(login.password, "private-login-password");
      if (direct) assert.equal(login.resolved_proxy, null);
      else assert.equal(login.resolved_proxy.id, proxy.id);
      return { code: "code", state: "state" };
    },
  }));
  const action = ({ token = workerToken, ...input } = {}) => fetch(url + "/v1/warehouse-action", {
    method: "POST",
    headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
    body: JSON.stringify({
      action: "login",
      request_id: requestID,
      email: selectedEmail,
      host_origin: config.admin_base_url,
      ...input,
    }),
  });
  return { calls, action, config, rows };
}

test("warehouse login renews only the selected healthy account and masks credentials", async (t) => {
  const f = await fixture(t);
  const raw = await (await f.action({ email: " SELECTED@example.test " })).text();
  const result = JSON.parse(raw);
  assert.equal(result.ok, true);
  assert.equal(result.request_id, requestID);
  assert.equal(result.account_id, 7);
  assert.equal(result.email, selectedEmail);
  assert.equal(result.profile.account_status, "authenticated");
  assert.equal(result.profile.plan_type, "plus");
  assert.equal(result.profile.subscription_expires_at, "2027-12-01T00:00:00.000Z");
  assert.doesNotMatch(raw, /private-|GEZDG|other@example/);
  assert.deepEqual(await (await f.action()).json(), result);
  assert.equal((await f.action({ email: otherEmail })).status, 409);
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail, "exchange", "apply:7"]);
});

test("warehouse login creates only the selected account after verifying its OAuth identity", async (t) => {
  const f = await fixture(t, { accounts: [account(3, otherEmail)] });
  const result = await (await f.action()).json();
  assert.equal(result.ok, true);
  assert.equal(result.account_id, 7);
  assert.equal(result.profile.email, selectedEmail);
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail, "exchange", "create:7"]);
});

test("warehouse login switches only the selected account to explicit direct access", async (t) => {
  const f = await fixture(t, { direct: true });
  const result = await (await f.action()).json();
  assert.equal(result.ok, true);
  assert.equal(f.rows.find((entry) => entry.id === 7).proxy_id, null);
  assert.equal(f.rows.find((entry) => entry.id === 3).proxy_id, proxy.id);
  assert.deepEqual(f.calls, ["direct:7", "generate", "browser:" + selectedEmail, "exchange", "apply:7"]);
});

test("warehouse login creates an account directly without listing or creating proxies", async (t) => {
  const f = await fixture(t, { direct: true, accounts: [account(3, otherEmail)] });
  const result = await (await f.action()).json();
  assert.equal(result.ok, true);
  assert.equal(f.rows.find((entry) => entry.id === 7).proxy_id, null);
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail, "exchange", "create:7"]);
});

test("warehouse direct login rejects concurrent proxy changes before applying tokens", async (t) => {
  const f = await fixture(t, { direct: true, onExchange: (rows) => { rows.find((entry) => entry.id === 7).proxy_id = 9; } });
  const result = await (await f.action()).json();
  assert.equal(result.ok, false);
  assert.equal(result.code, "account_changed");
  assert.equal(f.calls.includes("apply:7"), false);
});

test("warehouse login rejects unconfigured, cross-host, unauthorized, and ambiguous requests before OAuth", async (t) => {
  const f = await fixture(t, { accounts: [account(7, selectedEmail), account(8, selectedEmail)] });
  assert.equal((await f.action({ token: "wrong" })).status, 401);
  assert.equal((await f.action({ host_origin: "http://127.0.0.1:1234" })).status, 400);
  assert.equal((await (await f.action({ email: "absent@example.test", request_id: "b".repeat(32) })).json()).code, "credentials_missing");
  assert.equal((await (await f.action()).json()).code, "identity_ambiguous");
  assert.deepEqual(f.calls, []);
});

test("warehouse login rejects a mismatched OAuth identity without creating credentials", async (t) => {
  const f = await fixture(t, { accounts: [], failure: "mismatch" });
  const result = await (await f.action()).json();
  assert.equal(result.ok, false);
  assert.equal(result.code, "identity_mismatch");
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail, "exchange"]);
});

test("warehouse login rechecks for a concurrent association before creating credentials", async (t) => {
  const f = await fixture(t, {
    accounts: [],
    onExchange: (rows) => rows.push(account(9, selectedEmail)),
  });
  const result = await (await f.action()).json();
  assert.equal(result.ok, false);
  assert.equal(result.code, "import_account_created_concurrently");
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail, "exchange"]);
});

test("warehouse login reports an explicit upstream deactivation as account status", async (t) => {
  const f = await fixture(t, { accounts: [], failure: "deactivated" });
  const result = await (await f.action()).json();
  assert.equal(result.ok, false);
  assert.equal(result.code, "account_deactivated");
  assert.equal(result.profile.account_status, "deactivated");
  assert.deepEqual(f.calls, ["generate", "browser:" + selectedEmail]);
});

test("manual managed startup never provisions the warehouse", async (t) => {
  const dir = temp(t);
  let hostRequests = 0;
  const host = await serve(t, http.createServer((_req, res) => {
    hostRequests++;
    res.writeHead(500).end();
  }));
  const child = spawn(process.execPath, [path.join(__dirname, "../managed.cjs")], {
    stdio: ["pipe", "pipe", "inherit"],
    windowsHide: true,
  });
  const done = once(child, "exit");
  const output = createInterface({ input: child.stdout });
  try {
    const line = once(output, "line", { signal: AbortSignal.timeout(5000) });
    child.stdin.end(JSON.stringify({
      admin_base_url: host,
      admin_api_key: "fixture-admin-key",
      worker_token: workerToken,
      manual_only: true,
      state_dir: dir,
      imported_accounts: [row(selectedEmail), row(otherEmail)],
    }));
    const ready = JSON.parse((await line)[0]);
    assert.equal(ready.ready, true);
    assert.equal(ready.imported, 0);
    const res = await fetch(`http://127.0.0.1:${ready.port}/health`, {
      headers: { Authorization: "Bearer " + workerToken },
    });
    assert.equal(res.status, 200);
    assert.equal(hostRequests, 0);
  } finally {
    child.kill();
    await done;
    output.close();
  }
});
