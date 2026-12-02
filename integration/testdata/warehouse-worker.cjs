"use strict";

const assert = require("node:assert/strict");
const http = require("node:http");
const { once } = require("node:events");
const { createWorker } = require("../../login-worker/lib/worker.cjs");

const selectedEmail = "chosen@example.test";
const otherEmail = "other@example.test";
const proxy = { id: 5, status: "active", protocol: "http", host: "192.0.2.7", port: 8080, username: "fixture-proxy-user", password: "fixture-proxy-password" };
const account = (id, email, credentials = { email }) => ({
  id, name: email, platform: "openai", type: "oauth", status: "active", schedulable: true,
  proxy_id: proxy.id, credentials: { chatgpt_account_id: `acct-${id}`, ...credentials },
});
const rows = [account(3, otherEmail)];
const row = (email) => ({
  email, password: "fixture-login-password", totp_secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ", proxy,
});

async function listen(server) {
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return `http://127.0.0.1:${server.address().port}`;
}

async function main() {
  const host = await listen(http.createServer((request, response) => {
    const url = new URL(request.url, "http://127.0.0.1");
    if (request.method !== "GET" ||
        request.headers["x-api-key"] !== "fixture-admin-key") {
      response.writeHead(400).end();
      return;
    }
    let data;
    if (url.pathname === "/api/v1/admin/accounts") {
      data = { items: rows, total: rows.length, page: 1, pages: 1 };
    } else if (/^\/api\/v1\/admin\/accounts\/\d+$/u.test(url.pathname)) {
      data = rows.find((entry) => entry.id === Number(url.pathname.split('/').at(-1)));
    } else if (/^\/api\/v1\/admin\/openai\/accounts\/\d+\/quota$/u.test(url.pathname)) {
      const selected = rows.find((entry) => entry.id === Number(url.pathname.split('/').at(-2)));
      if (selected) data = { account_id: selected.credentials.chatgpt_account_id, plan_type: "pro",
        fetched_at: Math.floor(Date.now() / 1000), rate_limit: {
          primary_window: { limit_window_seconds: 18000, used_percent: 0 },
        } };
    }
    if (!data) return response.writeHead(404).end();
    response.end(JSON.stringify({ code: 0, data }));
  }));
  const worker = await listen(createWorker({
    admin_base_url: host,
    admin_api_key: "fixture-admin-key",
    worker_token: "fixture-worker-token-0123456789",
    state_dir: process.argv[2],
    accounts: [],
    imported_accounts: [row(otherEmail), row(selectedEmail)],
  }, {
    admin: {
      listOpenAIOAuthAccounts: async () => ({ items: structuredClone(rows), total: rows.length, page: 1, pages: 1 }),
      listActiveProxies: async () => [proxy],
      getProxy: async (id) => {
        assert.equal(id, proxy.id);
        return proxy;
      },
      generate: async () => ({ session_id: "fixture-session", auth_url: "fixture-auth" }),
      exchange: async (id, code, state) => {
        assert.deepEqual([id, code, state], ["fixture-session", "fixture-code", "fixture-state"]);
        return {
          email: selectedEmail, access_token: "fixture-access-token", refresh_token: "fixture-refresh-token",
          plan_type: "plus", subscription_expires_at: "2027-12-01T00:00:00Z",
        };
      },
      createOpenAIOAuthAccount: async (email, proxyID, credentials) => {
        assert.equal(email, selectedEmail);
        assert.equal(proxyID, proxy.id);
        assert.equal(rows.length, 1);
        const created = account(7, email, credentials);
        rows.push(created);
        return created;
      },
    },
    loginBrowser: async (_browser, _config, login, authURL) => {
      assert.equal(login.email, selectedEmail);
      assert.equal(login.password, "fixture-login-password");
      assert.equal(login.resolved_proxy.id, proxy.id);
      assert.equal(authURL, "fixture-auth");
      return { code: "fixture-code", state: "fixture-state" };
    },
  }));
  process.stdout.write(JSON.stringify({ host, worker }) + "\n");
}

main().catch((error) => {
  console.error(error);
  process.exit(1);
});
