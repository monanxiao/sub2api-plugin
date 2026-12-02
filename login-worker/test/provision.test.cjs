"use strict";
const assert = require("node:assert/strict");
const { test } = require("node:test");
const { Admin, Failure } = require("../lib/admin.cjs");
const { provision } = require("../lib/provision.cjs");

const seed = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
const config = (imported_accounts) => ({
  admin_api_key: "fixture-admin-key",
  imported_accounts,
});
const row = (email, proxy = {}) => ({
  email,
  password: "fixture-account-secret",
  totp_secret: seed,
  proxy: {
    protocol: "http",
    host: "192.0.2.7",
    port: 443,
    username: "fixture-proxy-user",
    password: "fixture-proxy-secret",
    ...proxy,
  },
});
const account = (id, email, proxy_id = null) => ({
  id,
  platform: "openai",
  type: "oauth",
  credentials: { email },
  proxy_id,
});
const tokens = (email) => ({
  email,
  access_token: "fixture-access-token",
  refresh_token: "fixture-refresh-token",
});
const proxy = (id, desired, status = "active") => ({ id, status, ...desired });

function host(accounts = [], proxies = []) {
  const writes = [];
  return {
    accounts,
    proxies,
    writes,
    listOpenAIOAuthAccounts: async (page, pageSize) => {
      assert.equal(pageSize, 100);
      // Put each entry on its own page to exercise pagination.
      return {
        page,
        pages: Math.max(accounts.length, 1),
        items: accounts.slice(page - 1, page),
      };
    },
    listActiveProxies: async () => proxies,
    get: async (id) => accounts.find((entry) => entry.id === id),
    createProxy: async (desired, idempotencyKey) => {
      assert.match(idempotencyKey, /^gpt-auth-proxy-[a-f\d]{64}$/);
      assert.equal(desired.fallback_mode, "none");
      const created = proxy(100 + proxies.length, desired);
      writes.push(["createProxy", created.id]);
      proxies.push(created);
      return created;
    },
    setAccountProxy: async (id, proxyID) => {
      writes.push(["setAccountProxy", id, proxyID]);
      const changed = accounts.find((entry) => entry.id === id);
      changed.proxy_id = proxyID;
      return changed;
    },
    createOpenAIOAuthAccount: async (
      email,
      proxyID,
      credentials,
      idempotencyKey,
    ) => {
      assert.match(idempotencyKey, /^gpt-auth-account-[a-f\d]{64}$/);
      assert.deepEqual(credentials, tokens(email));
      writes.push(["createOpenAIOAuthAccount", email, proxyID]);
      const created = account(200 + accounts.length, email, proxyID);
      accounts.push(created);
      return created;
    },
  };
}

test("matches paginated OAuth accounts by email and preserves their other settings", async () => {
  const first = row("Second@example.test");
  const shared = proxy(12, first.proxy);
  const subject = {
    ...account(2, "second@example.test", 33),
    concurrency: 17,
    schedulable: false,
  };
  const admin = host([account(1, "first@example.test"), subject], [shared]);
  const output = await provision(config([first]), admin);
  assert.deepEqual(admin.writes, [["setAccountProxy", 2, 12]]);
  assert.deepEqual(output.errors, []);
  assert.deepEqual(output.pending, []);
  assert.equal(output.accounts[0].account_id, 2);
  assert.equal(output.accounts[0].proxy_id, 12);
  assert.equal(output.accounts[0].password, first.password);
  assert.equal(output.accounts[0].proxy, undefined);
  assert.equal(subject.concurrency, 17);
  assert.equal(subject.schedulable, false);
  await provision(config([first]), admin);
  assert.equal(admin.writes.length, 1);
});

test("creates a proxy once, and only creates a new account after matching authorized tokens", async () => {
  const existing = row("existing@example.test");
  const fresh = row("fresh@example.test");
  const admin = host([account(1, existing.email)]);
  const output = await provision(config([existing, fresh]), admin, {
    authorizeNew: async (login, currentProxy) => {
      assert.equal(login.email, fresh.email);
      assert.equal(currentProxy.id, 100);
      assert.deepEqual(admin.writes, [
        ["createProxy", 100],
        ["setAccountProxy", 1, 100],
      ]);
      return tokens(login.email);
    },
  });
  assert.deepEqual(output.errors, []);
  assert.deepEqual(admin.writes, [
    ["createProxy", 100],
    ["setAccountProxy", 1, 100],
    ["createOpenAIOAuthAccount", fresh.email, 100],
  ]);
  assert.deepEqual(
    output.accounts.map(({ account_id, proxy_id }) => [account_id, proxy_id]),
    [
      [1, 100],
      [201, 100],
    ],
  );
});

test("keeps an unprovisioned row pending without an OAuth callback and writes nothing", async () => {
  const pending = row("pending@example.test");
  const admin = host();
  const output = await provision(config([pending]), admin);
  assert.deepEqual(admin.writes, []);
  assert.deepEqual(output.pending, [
    { line: 1, email: pending.email, code: "import_authorization_required" },
  ]);
});

test("blocks duplicate and ambiguous emails while keeping independent import rows", async () => {
  const ambiguous = row("ambiguous@example.test");
  const fine = row("fine@example.test");
  const admin = host([
    account(1, ambiguous.email),
    account(2, ambiguous.email),
    account(3, fine.email),
  ]);
  const output = await provision(
    config([ambiguous, fine, { ...fine, email: fine.email.toUpperCase() }]),
    admin,
  );
  assert.deepEqual(output.errors, [
    { line: 1, code: "import_ambiguous_account" },
    { line: 3, code: "import_duplicate_email" },
  ]);
  assert.deepEqual(
    output.accounts.map((entry) => entry.account_id),
    [3],
  );
});

test("rejects mismatched OAuth and suppresses raw errors even if they contain secrets", async () => {
  const wrong = row("wrong@example.test");
  const rejected = row("rejected@example.test");
  const admin = host();
  const output = await provision(config([wrong, rejected]), admin, {
    authorizeNew: async (login) => {
      if (login.email === rejected.email) throw new Error(login.password);
      return tokens("different@example.test");
    },
  });
  assert.deepEqual(output, {
    accounts: [],
    pending: [],
    errors: [
      { line: 1, code: "identity_mismatch" },
      { line: 2, code: "import_failed" },
    ],
  });
  assert.deepEqual(admin.writes, [["createProxy", 100]]);
});

test("does not treat a changed proxy password as a match", async () => {
  const desired = row("changed@example.test", { host: "[2001:db8:0::10]" });
  const admin = host(
    [account(1, desired.email, 44)],
    [
      proxy(44, {
        ...desired.proxy,
        host: "2001:db8::10",
        password: "old-secret",
      }),
      proxy(45, { ...desired.proxy, host: "2001:db8::10" }),
    ],
  );
  const output = await provision(config([desired]), admin);
  assert.equal(output.accounts[0].proxy_id, 45);
  assert.deepEqual(admin.writes, [["setAccountProxy", 1, 45]]);
});

test("uses the expected host API paths and sends idempotency keys for creation", async () => {
  const admin = new Admin({});
  const requests = [];
  admin.call = async (...args) => requests.push(args);
  await admin.listOpenAIOAuthAccounts(2, 100);
  await admin.listActiveProxies();
  await admin.createProxy({}, "fixture-proxy-key");
  await admin.setAccountProxy(7, 3);
  await admin.setAccountProxy(7, null);
  await admin.createOpenAIOAuthAccount(
    "fixture@example.test",
    3,
    {},
    "fixture-account-key",
  );
  assert.deepEqual(requests, [
    [
      "GET",
      "/api/v1/admin/accounts?page=2&page_size=100&platform=openai&type=oauth&sort_by=id&sort_order=asc",
    ],
    ["GET", "/api/v1/admin/proxies/all"],
    ["POST", "/api/v1/admin/proxies", {}, "fixture-proxy-key"],
    ["PUT", "/api/v1/admin/accounts/7", { proxy_id: 3 }],
    ["PUT", "/api/v1/admin/accounts/7", { proxy_id: 0 }],
    [
      "POST",
      "/api/v1/admin/accounts",
      {
        name: "fixture@example.test",
        platform: "openai",
        type: "oauth",
        credentials: {},
        proxy_id: 3,
        concurrency: 1,
        priority: 1,
      },
      "fixture-account-key",
    ],
  ]);
});

test("stops the import when the host directory is incomplete", async () => {
  const admin = host();
  admin.listOpenAIOAuthAccounts = async () => ({ items: [] });
  await assert.rejects(
    () => provision(config([row("fixture@example.test")]), admin),
    { code: "account_directory_invalid" },
  );
  assert.deepEqual(admin.writes, []);
});

test("imports proxy-free accounts directly without using the proxy directory", async () => {
  for (const empty of [undefined, null, {}, { protocol: "", host: "", port: 0, username: "", password: "" }]) {
    const imported = { ...row("direct@example.test"), proxy: empty };
    const admin = host();
    admin.listActiveProxies = async () => { throw Error("Proxy directory must not be called"); };
    const output = await provision(config([imported]), admin, {
      authorizeNew: async (login, selectedProxy) => {
        assert.equal(selectedProxy, null);
        return tokens(login.email);
      },
    });
    assert.deepEqual(output.errors, []);
    assert.equal(output.accounts[0].proxy_id, null);
    assert.deepEqual(admin.writes, [["createOpenAIOAuthAccount", imported.email, null]]);
  }
});

test("explicit direct import clears a previous proxy binding and preserves other account settings", async () => {
  const subject = { ...account(7, "direct@example.test", 12), concurrency: 9, schedulable: false };
  const admin = host([subject]);
  admin.listActiveProxies = async () => { throw Error("Proxy directory must not be called"); };
  const output = await provision(config([{ ...row(subject.credentials.email), proxy: null }]), admin);
  assert.deepEqual(output.errors, []);
  assert.deepEqual(admin.writes, [["setAccountProxy", 7, null]]);
  assert.equal(subject.proxy_id, null);
  assert.equal(subject.concurrency, 9);
  assert.equal(subject.schedulable, false);
  assert.equal(output.accounts[0].proxy_id, null);
});

test("partially configured proxies never become direct logins", async () => {
  for (const incomplete of [{ protocol: "auto" }, { host: "192.0.2.7" }, { port: 8080 }, { username: "user" }]) {
    const admin = host();
    const output = await provision(config([{ ...row("invalid@example.test"), proxy: incomplete }]), admin, {
      authorizeNew: () => { throw Error("Malformed proxies must not launch OAuth"); },
    });
    assert.deepEqual(output.errors, [{ line: 1, code: "proxy_invalid" }]);
    assert.deepEqual(admin.writes, []);
  }
});

test("auto protocol probes once per identical proxy and only stores detected protocol", async () => {
  const rows = [
    row("first@example.test", { protocol: "auto" }),
    row("second@example.test", { protocol: "auto" }),
  ];
  const admin = host(rows.map((r, index) => account(index + 1, r.email)));
  let probes = 0;
  const output = await provision(config(rows), admin, {
    detectProtocol: async (desired) => {
      probes++;
      assert.equal(desired.protocol, "auto");
      return "socks5";
    },
  });
  assert.equal(probes, 1);
  assert.deepEqual(output.errors, []);
  assert.equal(output.accounts.length, 2);
  assert.equal(admin.proxies.length, 1);
  assert.equal(admin.proxies[0].protocol, "socks5");
  assert.equal(output.accounts[0].proxy_id, output.accounts[1].proxy_id);
});

test("explicit protocol is preserved and skips automatic detection", async () => {
  const login = row("explicit@example.test", { protocol: "https" });
  const admin = host([account(7, login.email)]);
  const output = await provision(config([login]), admin, {
    detectProtocol: () => {
      throw Error("must not probe");
    },
  });
  assert.deepEqual(output.errors, []);
  assert.equal(admin.proxies[0].protocol, "https");
});

test("failed detection never creates or binds proxy, never logs in, and does not block independent rows", async () => {
  const bad = row("bad@example.test", { protocol: "auto" }),
    good = row("good@example.test");
  const admin = host([account(7, good.email)]);
  let logins = 0;
  const output = await provision(config([bad, good]), admin, {
    detectProtocol: async () => {
      throw Error(bad.proxy.password);
    },
    authorizeNew: () => {
      logins++;
      throw Error();
    },
  });
  assert.deepEqual(output.errors, [
    { line: 1, code: "proxy_detection_failed" },
  ]);
  assert.equal(logins, 0);
  assert.equal(output.accounts.length, 1);
  assert.equal(output.accounts[0].account_id, 7);
  assert.deepEqual(admin.writes, [
    ["createProxy", 100],
    ["setAccountProxy", 7, 100],
  ]);
  assert.ok(!JSON.stringify(output).includes(bad.proxy.password));
});

test("absent protocol also detects and invalid detector results never reach host writes", async () => {
  for (const detected of ["auto", "ftp", undefined]) {
    const login = row("absent@example.test");
    delete login.proxy.protocol;
    const admin = host([account(7, login.email)]);
    const output = await provision(config([login]), admin, {
      detectProtocol: async (desired) => {
        assert.equal(desired.protocol, "auto");
        return detected;
      },
    });
    assert.deepEqual(output.errors, [
      { line: 1, code: "proxy_detection_failed" },
    ]);
    assert.deepEqual(admin.writes, []);
  }
});
