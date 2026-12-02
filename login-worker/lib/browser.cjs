"use strict";
const { totp, parseSecret } = require("./totp.cjs");
const { Failure } = require("./admin.cjs");
const { openBrowserProxy } = require("./proxy.cjs");
const { pageAccountCode } = require("./profile.cjs");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
async function visible(page, selector) {
  const xs = page.locator(selector);
  for (let i = 0; i < Math.min(await xs.count(), 12); i++) {
    const x = xs.nth(i);
    if ((await x.isVisible()) && (await x.isEnabled())) return x;
  }
  return null;
}
async function submit(page, input) {
  const form = input.locator("xpath=ancestor::form[1]");
  if (await form.count()) {
    const target = await form.getAttribute("action");
    const action = new URL(target || page.url(), page.url());
    if (action.origin !== new URL(page.url()).origin)
      throw new Failure("unexpected_origin");
  }
  const button = await visible(
    page,
    'button[type="submit"], input[type="submit"]',
  );
  if (button) return button.click({ timeout: 5000 });
  await input.press("Enter", { timeout: 5000 });
}
function validateAuthURL(raw, config) {
  const u = new URL(raw),
    expected = new URL(config.authorize_url);
  if (
    u.origin !== expected.origin ||
    u.pathname !== expected.pathname ||
    u.username ||
    u.password
  )
    throw new Failure("configuration");
  for (const k of ["state", "client_id", "redirect_uri", "code_challenge"])
    if (!u.searchParams.get(k)) throw new Failure("configuration");
  if (
    u.searchParams.get("response_type") !== "code" ||
    u.searchParams.get("code_challenge_method") !== "S256"
  )
    throw new Failure("configuration");
  const callback = new URL(u.searchParams.get("redirect_uri"));
  if (
    callback.protocol !== "http:" ||
    !["localhost", "127.0.0.1", "[::1]"].includes(callback.hostname) ||
    callback.pathname !== "/auth/callback" ||
    callback.search ||
    callback.hash
  )
    throw new Failure("configuration");
  return { url: u, callback, state: u.searchParams.get("state") };
}
async function browserLogin(chromium, config, login, authURL) {
  const auth = validateAuthURL(authURL, config);
  // Only an explicit null selects direct login. A missing resolution fails closed.
  const direct = login.resolved_proxy === null;
  const proxy = direct ? null : await openBrowserProxy(login.resolved_proxy);
  const networkError = direct ? "direct_login_unavailable" : "proxy_unavailable";
  let browser;
  try {
    browser = await chromium.launch({
      headless: config.headless,
      ...(config.executable_path
        ? { executablePath: config.executable_path }
        : {}),
      ...(proxy ? { proxy: proxy.settings } : {}),
      args: [
        direct ? "--no-proxy-server" : "--proxy-bypass-list=<-loopback>",
        "--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
      ],
    });
  } catch {
    await proxy?.close().catch(() => {});
    throw new Failure(direct ? networkError : "proxy_or_browser_unavailable", true);
  }
  let code = "",
    failure,
    context;
  try {
    context = await browser.newContext({ serviceWorkers: "block" });
    const capture = (raw) => {
      const u = new URL(raw);
      if (
        u.origin !== auth.callback.origin ||
        u.pathname !== auth.callback.pathname
      )
        return false;
      if (
        u.searchParams.get("state") !== auth.state ||
        !u.searchParams.get("code") ||
        u.searchParams.has("error")
      )
        failure = new Failure("oauth_callback_invalid");
      else code = u.searchParams.get("code");
      return true;
    };
    context.on("request", (req) => {
      if (req.isNavigationRequest()) capture(req.url());
    });
    context.on("response", (res) => {
      const req = res.request();
      if (
        !req.isNavigationRequest() ||
        !config.allowed_login_origins.includes(new URL(res.url()).origin)
      )
        return;
      const location = res.headers()["location"];
      if (location) capture(new URL(location, res.url()).href);
    });
    await context.route("**/*", async (route) => {
      const req = route.request();
      if (req.isNavigationRequest() || req.method() === "POST") {
        const u = new URL(req.url());
        if (capture(u.href)) {
          return route.fulfill({
            status: 200,
            contentType: "text/plain",
            body: "Authorization received.",
          });
        }
        if (!config.allowed_login_origins.includes(u.origin)) {
          failure = new Failure("unexpected_origin");
          return route.abort();
        }
      }
      return route.continue();
    });
    const page = await context.newPage();
    page.setDefaultTimeout(5000);
    const deadline = Date.now() + config.timeout_seconds * 1000;
    let emailSent = false,
      passwordSent = false,
      totpSent = false,
      consents = 0;
    let initialResponse;
    try {
      initialResponse = await page.goto(auth.url.href, {
        waitUntil: "domcontentloaded",
        timeout: 45000,
      });
    } catch {
      if (failure) throw failure;
      if (!code) throw new Failure(networkError, true);
    }
    if (
      initialResponse &&
      (initialResponse.status() === 407 || initialResponse.status() >= 500)
    )
      throw new Failure(networkError, true);
    while (Date.now() < deadline) {
      if (failure) throw failure;
      if (code) return { code, state: auth.state };
      const origin = new URL(page.url()).origin;
      if (origin === auth.callback.origin) {
        if (code) return { code, state: auth.state };
        await sleep(50);
        continue;
      }
      if (!config.allowed_login_origins.includes(origin))
        throw new Failure("unexpected_origin");
      const text = await page
        .locator("body")
        .innerText({ timeout: 3000 })
        .catch(() => "");
      const accountCode = pageAccountCode(text);
      if (accountCode) {
        const error = new Failure(accountCode);
        error.evidence_source = "upstream_login_page";
        throw error;
      }
      if (
        /verify you are human|checking your browser|complete the security check|验证您是真人|人机验证/i.test(
          text,
        )
      )
        throw new Failure("human_verification");
      if (
        /incorrect password|wrong password|invalid email or password|密码错误|密码不正确/i.test(
          text,
        )
      )
        throw new Failure("invalid_credentials");
      if (
        passwordSent &&
        /check your inbox|check your email|code.*(?:sent|email)|sent.*(?:code|email)|检查您的邮箱|发送.*邮箱|邮箱验证码/i.test(
          text,
        ) &&
        !/authenticator|authentication app|验证器/i.test(text)
      )
        throw new Failure("email_verification_required");
      if (
        totpSent &&
        /invalid code|incorrect code|code is incorrect|验证码错误|验证码无效/i.test(
          text,
        )
      )
        throw new Failure("totp_rejected");
      const email = await visible(page, config.selectors.email);
      if (email && !emailSent) {
        await email.fill(login.email);
        emailSent = true;
        await submit(page, email);
        await sleep(350);
        continue;
      }
      const password = await visible(page, config.selectors.password);
      if (password && !passwordSent) {
        await password.fill(login.password);
        passwordSent = true;
        await submit(page, password);
        await sleep(350);
        continue;
      }
      const otp = await visible(page, config.selectors.totp);
      if (otp && !totpSent) {
        const params = parseSecret(login.totp_secret);
        let remaining =
          params.period - (Math.floor(Date.now() / 1000) % params.period);
        if (remaining < 5) await sleep((remaining + 1) * 1000);
        await otp.fill(totp(login.totp_secret));
        totpSent = true;
        await submit(page, otp);
        await sleep(350);
        continue;
      }
      // A fresh browser context avoids selecting a different cached OpenAI identity.
      // Only explicit continue/allow controls are clicked; never an arbitrary button.
      if (passwordSent && consents < 4) {
        const buttons = page.getByRole("button", {
          name: /^(continue|allow|authorize|accept|继续|允许|授权|同意)$/i,
        });
        for (let i = 0; i < (await buttons.count()); i++) {
          const b = buttons.nth(i);
          if ((await b.isVisible()) && (await b.isEnabled())) {
            consents++;
            await b.click();
            await sleep(500);
            break;
          }
        }
      }
      await sleep(250);
    }
    throw new Failure("login_timeout", true);
  } finally {
    if (context) await context.close().catch(() => {});
    await browser.close().catch(() => {});
    await proxy?.close().catch(() => {});
  }
}
module.exports = { browserLogin, validateAuthURL };
