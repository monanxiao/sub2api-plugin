"use strict";
const assert = require("node:assert/strict"),
  { test } = require("node:test"),
  fs = require("node:fs"),
  path = require("node:path"),
  net = require("node:net"),
  tls = require("node:tls"),
  http = require("node:http"),
  https = require("node:https");
const { detectProxyProtocol } = require("../lib/proxy-detect.cjs");
const { startSOCKSProxy } = require("./support/proxy-fixture.cjs");
const cert = fs.readFileSync(
    path.join(__dirname, "support/probe-fixture-cert.pem"),
  ),
  key = fs.readFileSync(path.join(__dirname, "support/probe-fixture-key.pem"));
const username = "fixture-proxy-user",
  password = "fixture-proxy-password";
const pause = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
async function listen(t, server) {
  const sockets = new Set();
  server.on("connection", (socket) => {
    sockets.add(socket);
    socket.on("error", () => {});
    socket.on("close", () => sockets.delete(socket));
  });
  server.on("tlsClientError", () => {});
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(async () => {
    for (const socket of sockets) socket.destroy();
    await new Promise((resolve) => server.close(resolve));
  });
  return { port: server.address().port, sockets };
}
async function target(t) {
  let handshakes = 0;
  const listener = await listen(
    t,
    tls.createServer({ key, cert }, (socket) => {
      handshakes++;
      socket.on("error", () => {});
      socket.on("end", () => socket.end());
    }),
  );
  return {
    ...listener,
    get handshakes() {
      return handshakes;
    },
    options: {
      targetHost: "target.fixture.test",
      targetServername: "target.fixture.test",
      targetPort: listener.port,
      ca: cert,
      timeoutMs: 350,
    },
  };
}
async function connectProxy(
  t,
  destination,
  secure = false,
  { fake = false, oversized = false } = {},
) {
  const hits = [];
  const server = secure
    ? https.createServer({ cert, key })
    : http.createServer();
  server.on("clientError", (_error, socket) => socket.destroy());
  server.on("connect", (request, source, head) => {
    const valid =
      request.headers["proxy-authorization"] ===
      `Basic ${Buffer.from(username + ":" + password).toString("base64")}`;
    hits.push({ valid, url: request.url });
    if (!valid)
      return source.end("HTTP/1.1 407 Proxy Authentication Required\r\n\r\n");
    if (request.url !== `target.fixture.test:${destination.port}`)
      return source.end("HTTP/1.1 403 Forbidden\r\n\r\n");
    if (oversized)
      return source.end("HTTP/1.1 200 OK\r\nX-Fill: " + "a".repeat(17000));
    if (fake) {
      source.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      source.on("end", () => source.end());
      source.resume();
      return;
    }
    const outgoing = net.connect({ host: "127.0.0.1", port: destination.port });
    source.on("close", () => outgoing.destroy());
    source.on("error", () => outgoing.destroy());
    outgoing.on("error", () => source.destroy());
    outgoing.on("close", () => source.destroy());
    outgoing.once("connect", () => {
      source.write("HTTP/1.1 200 Connection Established\r\n\r\n");
      if (head.length) outgoing.write(head);
      source.pipe(outgoing).pipe(source);
    });
  });
  return { ...(await listen(t, server)), hits };
}
const proxy = (port, overrides = {}) => ({
  protocol: "auto",
  host: "127.0.0.1",
  port,
  username,
  password,
  ...overrides,
});
async function closed(listener) {
  for (let i = 0; i < 30 && listener.sockets.size; i++) await pause(10);
  assert.equal(listener.sockets.size, 0, "probe sockets must close");
}

for (const protocol of ["http", "https", "socks5"]) {
  test(`detects authenticated ${protocol} only after target TLS succeeds`, async (t) => {
    const destination = await target(t);
    let listener;
    if (protocol === "socks5") {
      listener = await startSOCKSProxy({
        targetOrigin: `https://127.0.0.1:${destination.port}`,
        domain: "target.fixture.test",
        username,
        password,
      });
      t.after(() => listener.close());
    } else listener = await connectProxy(t, destination, protocol === "https");
    assert.equal(
      await detectProxyProtocol(proxy(listener.port), destination.options),
      protocol,
    );
    await pause(25);
    assert.equal(
      destination.handshakes,
      1,
      "TLS target must be reached through proxy",
    );
    if (protocol === "socks5") {
      assert.ok(
        listener.hits.some((hit) => hit.stage === "auth" && hit.authenticated),
      );
      assert.ok(
        listener.hits.some(
          (hit) =>
            hit.stage === "connect" && hit.host === "target.fixture.test",
        ),
      );
    } else {
      assert.equal(listener.hits.length, 1);
      assert.equal(listener.hits[0].valid, true);
      await closed(listener);
    }
    await closed(destination);
  });
}
test("wrong credentials do not bypass proxy to an available target", async (t) => {
  const destination = await target(t),
    listener = await connectProxy(t, destination);
  await assert.rejects(
    () =>
      detectProxyProtocol(
        proxy(listener.port, { password: "wrong-private-password" }),
        destination.options,
      ),
    (error) => {
      assert.equal(error.code, "proxy_detection_failed");
      assert.equal(error.retryable, true);
      assert.doesNotMatch(
        error.message,
        /wrong-private-password|fixture-proxy/,
      );
      return true;
    },
  );
  assert.equal(destination.handshakes, 0);
  assert.ok(listener.hits.some((hit) => !hit.valid));
  await closed(listener);
  await closed(destination);
});
test("a fake HTTP 200 without target TLS is not a working proxy", async (t) => {
  const destination = await target(t),
    listener = await connectProxy(t, destination, false, { fake: true });
  await assert.rejects(
    () => detectProxyProtocol(proxy(listener.port), destination.options),
    { code: "proxy_detection_failed" },
  );
  assert.equal(destination.handshakes, 0);
  await closed(listener);
});
test("certificate validation is never disabled for target or HTTPS proxy", async (t) => {
  const destination = await target(t),
    listener = await connectProxy(t, destination);
  await assert.rejects(
    () =>
      detectProxyProtocol(proxy(listener.port), {
        ...destination.options,
        targetServername: "wrong.fixture.test",
      }),
    { code: "proxy_detection_failed" },
  );
  const secure = await connectProxy(t, destination, true);
  const noCA = { ...destination.options };
  delete noCA.ca;
  await assert.rejects(() => detectProxyProtocol(proxy(secure.port), noCA), {
    code: "proxy_detection_failed",
  });
  assert.equal(
    secure.hits.length,
    0,
    "HTTPS proxy certificate rejected before authentication",
  );
  await closed(listener);
  await closed(secure);
});
test("silent endpoints are bounded by timeout and every socket is closed", async (t) => {
  const listener = await listen(
    t,
    net.createServer((socket) => socket.on("data", () => {})),
  );
  const started = Date.now();
  await assert.rejects(
    () => detectProxyProtocol(proxy(listener.port), { timeoutMs: 80 }),
    { code: "proxy_detection_failed" },
  );
  assert.ok(Date.now() - started < 1500);
  await closed(listener);
});
test("oversized proxy responses fail without retaining raw response text", async (t) => {
  const destination = await target(t),
    listener = await connectProxy(t, destination, false, { oversized: true });
  await assert.rejects(
    () => detectProxyProtocol(proxy(listener.port), destination.options),
    { code: "proxy_detection_failed" },
  );
  assert.equal(destination.handshakes, 0);
  await closed(listener);
});

test("four-part paste reaches real detection before host proxy and account creation", async (t) => {
  const { parseBatch } = require("../lib/import.cjs"),
    { provision } = require("../lib/provision.cjs");
  const destination = await target(t),
    listener = await connectProxy(t, destination);
  const [login] = parseBatch(
    `new@example.test----fixture-account-password----GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ|127.0.0.1:${listener.port}:${username}:${password}`,
  );
  assert.equal(login.proxy.protocol, "auto");
  const events = [];
  const admin = {
    listOpenAIOAuthAccounts: async (page) => ({
      items: [],
      total: 0,
      page,
      pages: 1,
    }),
    listActiveProxies: async () => [],
    createProxy: async (input) => {
      events.push("proxy");
      assert.equal(input.protocol, "http");
      return { id: 5, status: "active", ...input };
    },
    createOpenAIOAuthAccount: async (email, proxyID, credentials) => {
      events.push("account");
      return {
        id: 7,
        platform: "openai",
        type: "oauth",
        proxy_id: proxyID,
        credentials,
      };
    },
  };
  const result = await provision(
    { admin_api_key: "fixture-key", imported_accounts: [login] },
    admin,
    {
      detectProtocol: async (desired) => {
        const protocol = await detectProxyProtocol(
          desired,
          destination.options,
        );
        events.push("detected");
        return protocol;
      },
      authorizeNew: async (login, bound) => {
        events.push("oauth");
        assert.equal(bound.protocol, "http");
        return {
          email: login.email,
          access_token: "fixture-at",
          refresh_token: "fixture-rt",
        };
      },
    },
  );
  assert.deepEqual(result.errors, []);
  assert.equal(result.accounts[0].account_id, 7);
  assert.deepEqual(events, ["detected", "proxy", "oauth", "account"]);
  assert.equal(login.proxy.protocol, "auto", "input is not silently rewritten");
  await closed(listener);
  await closed(destination);
});
