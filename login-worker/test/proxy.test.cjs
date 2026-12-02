"use strict";
const assert = require("node:assert/strict");
const http = require("node:http");
const net = require("node:net");
const { test } = require("node:test");
const {
  openBrowserProxy,
  proxySelection,
  validateProxy,
} = require("../lib/proxy.cjs");
const {
  start,
  startHTTPProxy,
  startSOCKSProxy,
} = require("./support/proxy-fixture.cjs");

const FIXTURE_ID = 21;
const USERNAME = "proxy-fixture-user";
const PASSWORD = "pa@ss /#?%+";
const dto = (overrides = {}) => ({
  id: FIXTURE_ID,
  host: "127.0.0.1",
  port: 3128,
  status: "active",
  protocol: "http",
  ...overrides,
});
const failure = (code) => ({ code });

function throughBridge(bridge, destination) {
  return new Promise((resolve, reject) => {
    const request = http.request(
      bridge.settings.server,
      {
        path: destination,
        agent: false,
      },
      (response) => {
        response.setEncoding("utf8");
        let body = "";
        response.on("data", (chunk) => (body += chunk));
        response.on("error", reject);
        response.on("end", () =>
          resolve({ status: response.statusCode, body }),
        );
      },
    );
    request.setTimeout(4000, () =>
      request.destroy(new Error("fixture request timed out")),
    );
    request.on("error", reject);
    request.end();
  });
}

async function localTarget(handler) {
  const hits = [];
  const target = await start(
    http.createServer((request, response) => {
      hits.push(request.url);
      if (handler) return handler(request, response);
      response.end("local origin reached");
    }),
  );
  return { ...target, hits };
}

test("selects the bound proxy or a matching configured proxy ID", () => {
  assert.equal(proxySelection({ proxy_id: FIXTURE_ID }, {}), FIXTURE_ID);
  assert.equal(
    proxySelection({ proxy_id: FIXTURE_ID }, { proxy_id: FIXTURE_ID }),
    FIXTURE_ID,
  );
  assert.throws(
    () =>
      proxySelection({ proxy_id: FIXTURE_ID }, { proxy_id: FIXTURE_ID + 1 }),
    failure("proxy_mismatch"),
  );
  assert.throws(
    () => proxySelection({ proxy_id: "21" }, {}),
    failure("proxy_invalid"),
  );
});

test("selects direct login when neither the account nor the worker specifies a proxy ID", () => {
  assert.equal(proxySelection({}, {}), null);
  assert.equal(proxySelection({ proxy_id: null }, { proxy_id: null }), null);
  assert.equal(proxySelection({}, { proxy_id: FIXTURE_ID }), FIXTURE_ID);
  assert.throws(() => proxySelection({}, { proxy_id: 0 }), failure("proxy_invalid"));
});

test("rejects legacy standalone proxy settings for bound and unbound accounts", () => {
  const legacy = { proxy: { server: "http://fixture.test" } };
  assert.throws(() => proxySelection({}, legacy), failure("proxy_legacy_config"));
  assert.throws(
    () => proxySelection({ proxy_id: FIXTURE_ID }, legacy),
    failure("proxy_legacy_config"),
  );
});

test("validates IPv6 proxy URLs and includes authentication changes in the digest", () => {
  const config = dto({
    host: "2001:db8::25",
    protocol: "socks5h",
    username: USERNAME,
    password: PASSWORD,
  });
  const resolved = validateProxy(config, FIXTURE_ID);
  const parsed = new URL(resolved.upstreamURL);
  assert.equal(resolved.id, FIXTURE_ID);
  assert.equal(parsed.protocol, "socks5h:");
  assert.equal(parsed.hostname, "[2001:db8::25]");
  assert.equal(parsed.port, "3128");
  assert.equal(decodeURIComponent(parsed.username), USERNAME);
  assert.equal(decodeURIComponent(parsed.password), PASSWORD);
  assert.match(resolved.digest, /^[a-f\d]{64}$/);
  assert.equal(
    resolved.digest,
    validateProxy({ ...config, host: "[2001:db8::25]" }, FIXTURE_ID).digest,
  );
  assert.notEqual(
    resolved.digest,
    validateProxy({ ...config, password: "rotated" }, FIXTURE_ID).digest,
  );
});

test("rejects invalid, disabled, or expired proxy metadata", () => {
  const now = Date.parse("2026-12-01T00:00:00Z");
  for (const invalid of [
    null,
    dto({ id: FIXTURE_ID + 1 }),
    dto({ status: "disabled" }),
    dto({ protocol: "socks4" }),
    dto({ host: "proxy.test:80" }),
    dto({ host: "user@proxy.test" }),
    dto({ port: 0 }),
    dto({ port: 65536 }),
    dto({ username: USERNAME }),
    dto({ password: PASSWORD }),
    dto({ username: USERNAME, password: "bad\nvalue" }),
  ])
    assert.throws(
      () => validateProxy(invalid, FIXTURE_ID, now),
      failure("proxy_invalid"),
    );
  for (const expires_at of ["2026-12-01T00:00:00Z", "invalid date"]) {
    assert.throws(
      () => validateProxy(dto({ expires_at }), FIXTURE_ID, now),
      failure("proxy_expired"),
    );
  }
  assert.equal(
    validateProxy(dto({ expires_at: "2026-12-01T00:00:01Z" }), FIXTURE_ID, now)
      .id,
    FIXTURE_ID,
  );
});

test("bridge authenticates to the configured HTTP proxy and forwards a real request", async (t) => {
  const target = await localTarget((request, response) => {
    assert.equal(request.headers["proxy-authorization"], undefined);
    response.end("via authenticated HTTP proxy");
  });
  t.after(target.close);
  const proxy = await startHTTPProxy({
    targetOrigin: target.origin,
    username: USERNAME,
    password: PASSWORD,
  });
  t.after(proxy.close);
  const bridge = await openBrowserProxy(
    validateProxy(
      dto({ port: proxy.port, username: USERNAME, password: PASSWORD }),
      FIXTURE_ID,
    ),
  );
  t.after(bridge.close);
  const result = await throughBridge(bridge, `${target.origin}/signed-in`);
  assert.deepEqual(result, {
    status: 200,
    body: "via authenticated HTTP proxy",
  });
  assert.deepEqual(proxy.hits, [
    { method: "GET", url: `${target.origin}/signed-in`, authenticated: true },
  ]);
  assert.deepEqual(target.hits, ["/signed-in"]);
});

test("bridge keeps an available origin untouched when the configured HTTP proxy rejects credentials", async (t) => {
  const target = await localTarget();
  t.after(target.close);
  const proxy = await startHTTPProxy({
    targetOrigin: target.origin,
    username: USERNAME,
    password: PASSWORD,
  });
  t.after(proxy.close);
  const direct = await fetch(`${target.origin}/available`);
  assert.equal(await direct.text(), "local origin reached");
  const bridge = await openBrowserProxy(
    validateProxy(
      dto({ port: proxy.port, username: USERNAME, password: "incorrect" }),
      FIXTURE_ID,
    ),
  );
  t.after(bridge.close);
  const result = await throughBridge(
    bridge,
    `${target.origin}/should-not-arrive`,
  );
  assert.ok(result.status >= 400);
  assert.equal(proxy.hits.length, 1);
  assert.equal(proxy.hits[0].authenticated, false);
  assert.deepEqual(target.hits, ["/available"]);
});

test("bridge requires a configured upstream proxy", async () => {
  await assert.rejects(
    () => openBrowserProxy(undefined),
    failure("proxy_required"),
  );
});

for (const protocol of ["socks5", "socks5h"]) {
  test(`bridge authenticates to ${protocol} upstream and tunnels to the local origin`, async (t) => {
    const target = await localTarget();
    t.after(target.close);
    const proxy = await startSOCKSProxy({
      targetOrigin: target.origin,
      username: USERNAME,
      password: PASSWORD,
    });
    t.after(proxy.close);
    const bridge = await openBrowserProxy(
      validateProxy(
        dto({
          protocol,
          port: proxy.port,
          username: USERNAME,
          password: PASSWORD,
        }),
        FIXTURE_ID,
      ),
    );
    t.after(bridge.close);
    const hostname = protocol === "socks5h" ? "fixture.test" : "127.0.0.1";
    const result = await throughBridge(
      bridge,
      `http://${hostname}:${target.port}/signed-in`,
    );
    assert.deepEqual(result, { status: 200, body: "local origin reached" });
    assert.deepEqual(proxy.hits, [
      { stage: "auth", authenticated: true },
      { stage: "connect", host: hostname, port: target.port },
    ]);
    assert.deepEqual(target.hits, ["/signed-in"]);
  });
}

function echoThroughConnect(proxy, authority, payload) {
  return new Promise((resolve, reject) => {
    const request = http.request(proxy.settings.server, {
      method: "CONNECT",
      path: authority,
      agent: false,
    });
    request.on("connect", (response, socket, head) => {
      if (response.statusCode !== 200) {
        socket.destroy();
        reject(new Error(`CONNECT returned HTTP ${response.statusCode}`));
        return;
      }
      let echoed = head;
      socket.setTimeout(4000, () =>
        socket.destroy(new Error("fixture tunnel timed out")),
      );
      socket.once("error", reject);
      socket.on("data", (chunk) => {
        echoed = Buffer.concat([echoed, chunk]);
        if (echoed.length >= payload.length) {
          socket.destroy();
          resolve(echoed);
        }
      });
      socket.write(payload);
    });
    request.on("error", reject);
    request.setTimeout(4000, () =>
      request.destroy(new Error("CONNECT timed out")),
    );
    request.end();
  });
}

for (const protocol of ["http", "socks5", "socks5h"]) {
  test(`CONNECT tunnel carries opaque bytes through authenticated ${protocol}`, async (t) => {
    const payload = Buffer.from([
      0x16, 0x03, 0x01, 0x00, 0x04, 0x00, 0xff, 0x80, 0x0d,
    ]);
    const target = await start(
      net.createServer((socket) => socket.pipe(socket)),
    );
    t.after(target.close);
    const startProxy = protocol === "http" ? startHTTPProxy : startSOCKSProxy;
    const proxy = await startProxy({
      targetOrigin: target.origin,
      username: USERNAME,
      password: PASSWORD,
    });
    t.after(proxy.close);
    const bridge = await openBrowserProxy(
      validateProxy(
        dto({
          protocol,
          port: proxy.port,
          username: USERNAME,
          password: PASSWORD,
        }),
        FIXTURE_ID,
      ),
    );
    t.after(bridge.close);
    const hostname = protocol === "http" ? "127.0.0.1" : "fixture.test";
    const authority = `${hostname}:${target.port}`;
    assert.deepEqual(
      await echoThroughConnect(bridge, authority, payload),
      payload,
    );
    assert.deepEqual(
      proxy.hits,
      protocol === "http"
        ? [{ method: "CONNECT", url: authority, authenticated: true }]
        : [
            { stage: "auth", authenticated: true },
            { stage: "connect", host: hostname, port: target.port },
          ],
    );
  });
}
