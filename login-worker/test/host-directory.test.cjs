"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { test } = require("node:test");
const { Failure } = require("../lib/admin.cjs");
const { createWorker } = require("../lib/worker.cjs");

const libraryAccount = (email, accountID) => ({
  email,
  account_id: accountID,
  password: "fixture-library-password",
  totp_secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
});

const hostAccount = (id, email, overrides = {}) => ({
  id,
  name: `host-${id}`,
  platform: "openai",
  type: "oauth",
  status: "error",
  schedulable: true,
  error_message: "OAuth 401 invalid_grant",
  proxy_id: 5,
  credentials: { email },
  ...overrides,
});

async function hostFixture(t, rows, accounts, { onGet, onBrowserLogin, onExchange } = {}) {
  const stateDir = fs.mkdtempSync(path.join(os.tmpdir(), "host-directory-fixture-"));
  const config = {
    admin_base_url: "http://127.0.0.1:8080",
    worker_token: "fixture-host-directory-token",
    state_dir: stateDir,
    accounts,
  };
  const requests = { pages: [], details: [], logins: [], exchanges: 0, updates: [] };
  const admin = {
    async listOpenAIOAuthAccounts(page, size) {
      requests.pages.push([page, size]);
      const offset = (page - 1) * size;
      return {
        items: structuredClone(rows.slice(offset, offset + size)),
        total: rows.length,
        page,
        page_size: size,
        pages: Math.max(1, Math.ceil(rows.length / size)),
      };
    },
    async get(id) {
      requests.details.push(id);
      onGet?.(requests.details.length);
      const row = rows.find((account) => account.id === id);
      if (!row) throw new Failure("account_unavailable");
      return structuredClone(row);
    },
    async getProxy(id) {
      return { id, protocol: "http", host: "127.0.0.1", port: 8888, status: "active" };
    },
    async generate() {
      return { auth_url: "fixture", session_id: "session" };
    },
    async exchange() {
      requests.exchanges += 1;
      onExchange?.();
      return {
        email: requests.logins.at(-1).email.toLowerCase(),
        access_token: "fixture-access-token",
        refresh_token: "fixture-refresh-token",
      };
    },
    async apply(id, credentials) {
      requests.updates.push(id);
      Object.assign(rows.find((account) => account.id === id), {
        credentials,
        status: "active",
        error_message: "",
      });
    },
  };
  const server = createWorker(config, {
    admin,
    async loginBrowser(_browser, _config, login) {
      requests.logins.push({ email: login.email, accountID: login.account_id });
      onBrowserLogin?.();
      return { code: "fixture-code", state: "fixture-state" };
    },
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(async () => {
    await new Promise((resolve) => server.close(resolve));
    for (const name of fs.readdirSync(stateDir)) {
      fs.unlinkSync(path.join(stateDir, name));
    }
    fs.rmdirSync(stateDir);
  });
  const baseURL = `http://127.0.0.1:${server.address().port}`;
  const headers = {
    Authorization: "Bearer " + config.worker_token,
    "X-Host-Origin": config.admin_base_url,
  };
  return {
    requests,
    async list(page = 1, size = 2) {
      const response = await fetch(`${baseURL}/v1/accounts?page=${page}&page_size=${size}`, { headers });
      assert.equal(response.status, 200);
      const body = await response.json();
      assert.equal(body.code, 0);
      return body.data;
    },
    async login(accountID, jobID = "a".repeat(32)) {
      const response = await fetch(`${baseURL}/v1/login`, {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json" },
        body: JSON.stringify({ job_id: jobID, account_id: accountID, host_origin: config.admin_base_url }),
      });
      assert.equal(response.status, 200);
      return response.json();
    },
  };
}

test("reads each host page and includes new host accounts on the next listing", async (t) => {
  const rows = [
    hostAccount(11, "healthy@example.test", { status: "active", error_message: "" }),
    hostAccount(12, "unmanaged@example.test"),
    hostAccount(13, "matched@example.test"),
  ];
  const fixture = await hostFixture(t, rows, [libraryAccount("matched@example.test", 7)]);

  const first = await fixture.list(1);
  const second = await fixture.list(2);
  assert.equal(first.total, 3);
  assert.equal(second.total, 3);
  assert.deepEqual([...first.items, ...second.items].map((account) => account.id), [11, 12, 13]);
  assert.equal(first.items[1].error_message, "OAuth 401 invalid_grant");
  assert.equal(first.items[1].login_available, false);
  assert.equal(first.items[1].login_issue, "credentials_missing");
  assert.equal(second.items[0].login_available, true);

  rows.push(hostAccount(14, "new@example.test"));
  const updated = await fixture.list(2);
  assert.equal(updated.total, 4);
  assert.deepEqual(updated.items.map((account) => account.id), [13, 14]);
  assert.deepEqual(fixture.requests.pages, [[1, 2], [2, 2], [2, 2]]);
  assert.deepEqual(fixture.requests.details, []);
  assert.deepEqual(fixture.requests.logins, []);
});

test("matches an offline host account by email and applies recovery to its current ID", async (t) => {
  const fixture = await hostFixture(t, [
    hostAccount(7, "other@example.test"),
    hostAccount(13, undefined, { extra: { email: "MATCHED@example.test" } }),
  ], [libraryAccount("matched@example.test", 7)]);

  const { items } = await fixture.list();
  assert.equal(items[0].login_available, false);
  assert.equal(items[1].login_available, true);
  const unmatched = await fixture.login(7);
  assert.equal(unmatched.ok, false);
  assert.equal(unmatched.code, "credentials_missing");
  assert.deepEqual(fixture.requests.logins, []);
  assert.deepEqual(fixture.requests.updates, []);

  const recovered = await fixture.login(13, "b".repeat(32));
  assert.equal(recovered.ok, true);
  assert.equal(recovered.result, "recovered");
  assert.deepEqual(fixture.requests.logins, [{ email: "matched@example.test", accountID: 13 }]);
  assert.deepEqual(fixture.requests.updates, [13]);
});

test("an ambiguous library email stays visible and cannot trigger a login", async (t) => {
  const fixture = await hostFixture(t, [hostAccount(13, "ambiguous@example.test")], [
    libraryAccount("ambiguous@example.test", 13),
    libraryAccount("AMBIGUOUS@example.test", 21),
  ]);

  const { items } = await fixture.list();
  assert.equal(items[0].id, 13);
  assert.equal(items[0].login_available, false);
  assert.equal(items[0].login_issue, "credentials_ambiguous");
  const job = await fixture.login(13);
  assert.equal(job.ok, false);
  assert.equal(job.code, "credentials_ambiguous");
  assert.deepEqual(fixture.requests.logins, []);
  assert.deepEqual(fixture.requests.updates, []);
});

test("missing and conflicting host emails stay visible and cannot trigger a login", async (t) => {
  const fixture = await hostFixture(t, [
    hostAccount(13, undefined),
    hostAccount(14, "credentials@example.test", { extra: { email: "extra@example.test" } }),
  ], [
    libraryAccount("credentials@example.test", 13),
    libraryAccount("extra@example.test", 14),
  ]);

  const { items } = await fixture.list();
  assert.deepEqual(
    items.map(({ id, login_available, login_issue }) => ({ id, login_available, login_issue })),
    [
      { id: 13, login_available: false, login_issue: "email_missing" },
      { id: 14, login_available: false, login_issue: "identity_ambiguous" },
    ],
  );

  const missing = await fixture.login(13);
  assert.equal(missing.ok, false);
  assert.equal(missing.code, "email_missing");
  const conflicted = await fixture.login(14, "b".repeat(32));
  assert.equal(conflicted.ok, false);
  assert.equal(conflicted.code, "identity_ambiguous");
  assert.deepEqual(fixture.requests.logins, []);
  assert.equal(fixture.requests.exchanges, 0);
  assert.deepEqual(fixture.requests.updates, []);
});

const emailChangeStages = [
  {
    name: "before browser login",
    hooks: (changeEmail) => ({
      onGet(callNumber) {
        if (callNumber === 2) changeEmail();
      },
    }),
    browserStarted: false,
    exchanges: 0,
  },
  {
    name: "during browser login",
    hooks: (changeEmail) => ({ onBrowserLogin: changeEmail }),
    browserStarted: true,
    exchanges: 0,
  },
  {
    name: "during token exchange",
    hooks: (changeEmail) => ({ onExchange: changeEmail }),
    browserStarted: true,
    exchanges: 1,
  },
];

for (const stage of emailChangeStages) {
  test(`blocks recovery when extra.email changes ${stage.name}`, async (t) => {
    const originalEmail = "original@example.test";
    const changedEmail = "changed@example.test";
    const row = hostAccount(13, undefined, { extra: { email: originalEmail } });
    const fixture = await hostFixture(t, [row], [
      libraryAccount(originalEmail, 13),
      libraryAccount(changedEmail, 14),
    ], stage.hooks(() => {
      row.extra.email = changedEmail;
    }));

    const job = await fixture.login(13);
    assert.equal(job.ok, false);
    assert.equal(job.code, "account_changed");
    assert.deepEqual(
      fixture.requests.logins,
      stage.browserStarted ? [{ email: originalEmail, accountID: 13 }] : [],
    );
    assert.equal(fixture.requests.exchanges, stage.exchanges);
    assert.deepEqual(fixture.requests.updates, []);
    assert.equal(row.extra.email, changedEmail);
    assert.equal(row.status, "error");
  });
}
