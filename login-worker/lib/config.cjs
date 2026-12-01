"use strict";
const path = require("node:path");
const { parseSecret } = require("./totp.cjs");
function normalizeConfig(c, root) {
  if (typeof c.worker_token !== "string" || c.worker_token.length < 24)
    throw Error("worker_token must contain at least 24 characters");
  const u = new URL(c.admin_base_url);
  if (u.username || u.password || u.search || u.hash || u.pathname !== "/")
    throw Error("invalid admin base URL");
  if (
    u.protocol !== "https:" &&
    !(
      u.protocol === "http:" &&
      ["127.0.0.1", "localhost", "[::1]"].includes(u.hostname)
    )
  )
    throw Error("admin URL requires HTTPS or loopback HTTP");
  if (
    typeof c.admin_api_key !== "string" ||
    !c.admin_api_key.trim() ||
    /[\r\n]/.test(c.admin_api_key)
  )
    throw Error("admin key required");
  c.admin_base_url = u.origin;
  c.listen_host = c.listen_host || "127.0.0.1";
  c.listen_port = c.listen_port || 8787;
  c.timeout_seconds = c.timeout_seconds || 180;
  c.headless = c.headless !== false;
  c.state_dir = path.resolve(root, c.state_dir || "worker-data");
  if (
    !Number.isInteger(c.listen_port) ||
    c.listen_port < 1 ||
    c.listen_port > 65535 ||
    c.timeout_seconds < 15 ||
    c.timeout_seconds > 600
  )
    throw Error("invalid listen port/timeout");
  if (!Array.isArray(c.accounts)) throw Error("accounts must be an array");
  const seen = new Set();
  if (c.accounts.length > 2000) throw Error("too many configured accounts");
  for (const a of c.accounts) {
    if (
      !Number.isSafeInteger(a.account_id) ||
      a.account_id <= 0 ||
      seen.has(a.account_id) ||
      typeof a.email !== "string" ||
      !a.email.includes("@") ||
      typeof a.password !== "string" ||
      !a.password
    )
      throw Error("invalid/duplicate account configuration");
    parseSecret(a.totp_secret);
    if (a.proxy)
      throw Error(
        "use sub2api bound proxy or proxy_id instead of a standalone proxy URL",
      );
    if (
      a.proxy_id != null &&
      (!Number.isSafeInteger(a.proxy_id) || a.proxy_id <= 0)
    )
      throw Error("invalid proxy_id");
    seen.add(a.account_id);
  }
  c.authorize_url = "https://auth.openai.com/oauth/authorize";
  c.token_url = "https://auth.openai.com/oauth/token";
  c.allowed_login_origins = [
    "https://auth.openai.com",
    "https://auth0.openai.com",
    "https://login.openai.com",
  ];
  c.selectors = {
    email:
      'input[type="email"], input[name="email"], input[name="username"], input[autocomplete="username"]',
    password: 'input[type="password"]',
    totp: 'input[autocomplete="one-time-code"], input[name="totp"], input[name="code"], input[name="otp"], input[inputmode="numeric"]',
    ...(c.selectors || {}),
  };
  return c;
}
module.exports = { normalizeConfig };
