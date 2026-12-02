"use strict";
const { test } = require("node:test"),
  assert = require("node:assert/strict"),
  http = require("node:http");
const { browserLogin } = require("../lib/browser.cjs");
const { totp } = require("../lib/totp.cjs");
const { validateProxy } = require("../lib/proxy.cjs");
const { startHTTPProxy } = require("./support/proxy-fixture.cjs");
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || "playwright");
test("real Chromium fixture completes email, password, TOTP, consent and callback", async (t) => {
  const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
  const steps = [];
  const server = http.createServer((req, res) => {
    const u = new URL(req.url, "http://fixture");
    res.setHeader("Content-Type", "text/html");
    const form = (action, html) =>
      res.end(
        `<form action="${action}">${html}<button type="submit">Continue</button></form>`,
      );
    switch (u.pathname) {
      case "/oauth/authorize":
        form("/password", '<input name="email" type="email">');
        break;
      case "/password":
        steps.push("email");
        assert.equal(u.searchParams.get("email"), "fixture@example.test");
        form("/totp", '<input name="password" type="password">');
        break;
      case "/totp":
        steps.push("password");
        assert.equal(u.searchParams.get("password"), "fixture-password");
        form("/consent", '<input name="code" autocomplete="one-time-code">');
        break;
      case "/consent":
        steps.push("totp");
        assert.equal(u.searchParams.get("code"), totp(secret));
        form("/finish", "<p>Allow access?</p>");
        break;
      case "/finish":
        steps.push("consent");
        res
          .writeHead(302, {
            Location:
              "http://localhost:1455/auth/callback?state=fixture-state&code=fixture-code",
          })
          .end();
        break;
      default:
        res.writeHead(404).end();
    }
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const proxy = await startHTTPProxy({
    targetOrigin: `http://127.0.0.1:${server.address().port}`,
    username: "fixture-proxy-user",
    password: "fixture-proxy-password",
  });
  try {
    const origin = `http://127.0.0.1:${server.address().port}`,
      u = new URL(origin + "/oauth/authorize");
    Object.entries({
      state: "fixture-state",
      client_id: "fixture-client",
      redirect_uri: "http://localhost:1455/auth/callback",
      code_challenge: "fixture-challenge",
      code_challenge_method: "S256",
      response_type: "code",
    }).forEach(([k, v]) => u.searchParams.set(k, v));
    const config = {
      authorize_url: origin + "/oauth/authorize",
      allowed_login_origins: [origin],
      headless: true,
      timeout_seconds: 20,
      selectors: {
        email: "input[type=email]",
        password: "input[type=password]",
        totp: "input[autocomplete=one-time-code]",
      },
    };
    const login = {
      email: "fixture@example.test",
      password: "fixture-password",
      totp_secret: secret,
    };
    const resolvedProxy = validateProxy(
      {
        id: 5,
        host: "127.0.0.1",
        port: proxy.port,
        protocol: "http",
        status: "active",
        username: "fixture-proxy-user",
        password: "fixture-proxy-password",
      },
      5,
    );
    const expectedSteps = ["email", "password", "totp", "consent"];
    const expectedCallback = { code: "fixture-code", state: "fixture-state" };

    await t.test("direct login with explicit null avoids the proxy", async () => {
      const directChromium = {
        launch: (options) => {
          assert.equal(Object.hasOwn(options, "proxy"), false);
          assert.ok(options.args.includes("--no-proxy-server"));
          assert.equal(options.args.some((arg) => arg.startsWith("--proxy-bypass-list")), false);
          return chromium.launch(options);
        },
      };
      const result = await browserLogin(directChromium, config, { ...login, resolved_proxy: null }, u.href);
      assert.deepEqual(result, expectedCallback);
      assert.deepEqual(steps.splice(0), expectedSteps);
      assert.deepEqual(proxy.hits, []);
    });

    await t.test("missing proxy resolution keeps the browser closed", async () => {
      let launched = false;
      const chromiumFixture = {
        launch: () => { launched = true; },
      };
      await assert.rejects(
        () => browserLogin(chromiumFixture, config, login, u.href),
        (err) => err.code === "proxy_required",
      );
      assert.equal(launched, false);
      assert.deepEqual(steps, []);
    });

    await t.test("uses the configured authenticated proxy for every login step", async () => {
      const result = await browserLogin(chromium, config, { ...login, resolved_proxy: resolvedProxy }, u.href);
      assert.deepEqual(result, expectedCallback);
      assert.deepEqual(steps, expectedSteps);
      for (const pathname of [
        "/oauth/authorize",
        "/password",
        "/totp",
        "/consent",
        "/finish",
      ])
        assert.ok(
          proxy.hits.some(
            (x) =>
              x.authenticated &&
              new URL(x.url, "http://fixture").pathname === pathname,
          ),
          "missing proxied login request " + pathname,
        );
    });
  } finally {
    await proxy.close();
    server.close();
  }
});

test("explicit deactivated login page is captured as account status through proxy", async () => {
  const server = http.createServer((req, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end("<p>Your account has been deactivated</p>");
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const proxy = await startHTTPProxy({
    targetOrigin: origin,
    username: "fixture-user",
    password: "fixture-password",
  });
  try {
    const u = new URL(origin + "/oauth/authorize");
    Object.entries({
      state: "fixture-state",
      client_id: "fixture-client",
      redirect_uri: "http://localhost:1455/auth/callback",
      code_challenge: "fixture-challenge",
      code_challenge_method: "S256",
      response_type: "code",
    }).forEach(([k, v]) => u.searchParams.set(k, v));
    await assert.rejects(
      () =>
        browserLogin(
          chromium,
          {
            authorize_url: origin + "/oauth/authorize",
            allowed_login_origins: [origin],
            headless: true,
            timeout_seconds: 15,
            selectors: {
              email: "input[type=email]",
              password: "input[type=password]",
              totp: "input[name=code]",
            },
          },
          {
            email: "fixture@example.test",
            password: "fixture-account-password",
            totp_secret: "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ",
            resolved_proxy: validateProxy(
              {
                id: 5,
                status: "active",
                protocol: "http",
                host: "127.0.0.1",
                port: proxy.port,
                username: "fixture-user",
                password: "fixture-password",
              },
              5,
            ),
          },
          u.href,
        ),
      (e) => e.code === "account_deactivated",
    );
    assert.ok(proxy.hits.some((x) => x.authenticated));
  } finally {
    await proxy.close();
    server.close();
  }
});
