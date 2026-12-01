"use strict";
const net = require("node:net");
const { createHmac } = require("node:crypto");
const { credentials, Failure, identity } = require("./admin.cjs");
const { validateProxy } = require("./proxy.cjs");
const { parseSecret } = require("./totp.cjs");
const { detectProxyProtocol } = require("./proxy-detect.cjs");

const emailKey = (value) =>
  typeof value === "string" ? value.trim().toLowerCase() : "";
const validID = (value) => Number.isSafeInteger(value) && value > 0;
const pageSize = 100;
const maxPages = 500;
const idempotencyKey = (config, scope, payload) =>
  `gpt-auth-${scope}-${createHmac("sha256", config.admin_api_key).update(JSON.stringify(payload)).digest("hex")}`;

async function loadAccounts(admin) {
  const accounts = [];
  for (let page = 1; page <= maxPages; page++) {
    const data = await admin.listOpenAIOAuthAccounts(page, pageSize);
    if (
      !Array.isArray(data?.items) ||
      !Number.isSafeInteger(data.pages) ||
      data.pages < 1 ||
      data.pages > maxPages ||
      data.page !== page
    ) {
      throw new Failure("account_directory_invalid");
    }
    accounts.push(...data.items);
    if (page >= data.pages) return accounts;
  }
  throw new Failure("account_directory_invalid");
}

function accountEmails(account) {
  return new Set(
    [
      emailKey(account?.credentials?.email),
      emailKey(account?.extra?.email),
    ].filter(Boolean),
  );
}

function indexAccounts(rows) {
  const index = new Map();
  for (const account of rows) {
    if (
      !validID(account?.id) ||
      account.platform !== "openai" ||
      account.type !== "oauth" ||
      account.parent_account_id ||
      account.is_shadow === true
    )
      continue;
    const emails = accountEmails(account);
    for (const email of emails) {
      if (!index.has(email)) index.set(email, new Map());
      index.get(email).set(account.id, { account, ambiguous: emails.size > 1 });
    }
  }
  return index;
}

function canonicalProxy(proxy, allowAuto = false) {
  if (!proxy || typeof proxy !== "object") throw new Failure("proxy_invalid");
  let host = typeof proxy.host === "string" ? proxy.host.trim() : "";
  if (host.startsWith("[") && host.endsWith("]")) host = host.slice(1, -1);
  const protocol =
    typeof proxy.protocol === "string" && proxy.protocol
      ? proxy.protocol.toLowerCase()
      : allowAuto
        ? "auto"
        : "";
  const ipVersion = net.isIP(host);
  if (
    !ipVersion ||
    ![
      "http",
      "https",
      "socks5",
      "socks5h",
      ...(allowAuto ? ["auto"] : []),
    ].includes(protocol) ||
    !Number.isInteger(proxy.port) ||
    proxy.port < 1 ||
    proxy.port > 65535
  ) {
    throw new Failure("proxy_invalid");
  }
  if (ipVersion === 6) {
    if (host.includes("%")) throw new Failure("proxy_invalid");
    host = new URL(`http://[${host}]`).hostname.slice(1, -1);
  }
  const username = proxy.username ?? "";
  const password = proxy.password ?? "";
  if (
    typeof username !== "string" ||
    typeof password !== "string" ||
    /[\u0000-\u001f\u007f]/u.test(username + password) ||
    Boolean(username) !== Boolean(password)
  ) {
    throw new Failure("proxy_invalid");
  }
  return { protocol, host, port: proxy.port, username, password };
}

function sameProxy(left, right) {
  try {
    const known = canonicalProxy(left);
    return (
      known.protocol === right.protocol &&
      known.host === right.host &&
      known.port === right.port &&
      known.username === right.username &&
      known.password === right.password
    );
  } catch {
    return false;
  }
}

function usableProxy(proxy) {
  try {
    if (!validID(proxy?.id)) return false;
    validateProxy(proxy, proxy.id);
    return true;
  } catch {
    return false;
  }
}

async function ensureProxy(config, admin, known, desired, boundID) {
  const matching = known.filter(
    (row) => sameProxy(row, desired) && usableProxy(row),
  );
  const bound = matching.find((row) => row.id === boundID);
  if (bound) return bound;
  if (matching.length) return matching[0];

  const hostLabel = desired.host.includes(":")
    ? `[${desired.host}]`
    : desired.host;
  const payload = {
    name: `GPT 自动登录 ${hostLabel}:${desired.port}`,
    ...desired,
    fallback_mode: "none",
  };
  const proxy = await admin.createProxy(
    payload,
    idempotencyKey(config, "proxy", payload),
  );
  if (!usableProxy(proxy) || !sameProxy(proxy, desired)) {
    throw new Failure("proxy_create_unverified");
  }
  known.push(proxy);
  return proxy;
}

function validateRow(row) {
  const email = emailKey(row?.email);
  if (
    !email ||
    !/^[^\s@]+@[^\s@]+$/u.test(email) ||
    typeof row.password !== "string" ||
    !row.password ||
    typeof row.totp_secret !== "string"
  )
    throw new Failure("import_row_invalid");
  try {
    parseSecret(row.totp_secret);
  } catch {
    throw new Failure("import_totp_invalid");
  }
  return {
    email: row.email.trim(),
    password: row.password,
    totp_secret: row.totp_secret,
    revision:
      typeof row.revision === "string" && row.revision ? row.revision : "1",
    proxy: canonicalProxy(row.proxy, true),
  };
}

// The caller supplies the interactive OAuth stage for a new account. The plugin
// writes new host records only after receiving tokens for the requested identity.
async function provision(
  config,
  admin,
  { authorizeNew, onProfile, detectProtocol = detectProxyProtocol } = {},
) {
  const imported = config.imported_accounts ?? [];
  if (!Array.isArray(imported) || imported.length > 500) {
    throw new Failure("import_directory_invalid");
  }
  const result = { accounts: [], errors: [], pending: [] };
  if (!imported.length) return result;
  const [hostAccounts, hostProxies] = await Promise.all([
    loadAccounts(admin),
    admin.listActiveProxies(),
  ]);
  if (!Array.isArray(hostProxies)) throw new Failure("proxy_directory_invalid");
  const knownProxies = [...hostProxies];
  const byEmail = indexAccounts(hostAccounts);
  const seen = new Set();
  // Deduplicate protocol probes within this import without retaining raw
  // proxy credentials in map keys or reporting them in failures.
  const detections = new Map();

  for (const [index, row] of imported.entries()) {
    const line = index + 1;
    try {
      const login = validateRow(row);
      const key = emailKey(login.email);
      if (seen.has(key)) throw new Failure("import_duplicate_email");
      seen.add(key);
      const matches = Array.from(byEmail.get(key)?.values() ?? []);
      if (matches.length > 1 || matches[0]?.ambiguous) {
        throw new Failure("import_ambiguous_account");
      }
      let account = matches[0]?.account;
      const { proxy: requestedProxy, ...privateLogin } = login;
      if (!account && !authorizeNew) {
        result.pending.push({
          line,
          email: login.email,
          code: "import_authorization_required",
        });
        continue;
      }
      if (account) {
        const current = await admin.get(account.id);
        const emails = accountEmails(current);
        if (
          current?.id !== account.id ||
          current.platform !== "openai" ||
          current.type !== "oauth" ||
          current.parent_account_id ||
          current.is_shadow === true ||
          emails.size !== 1 ||
          !emails.has(key)
        ) {
          throw new Failure("account_changed");
        }
        if (onProfile)
          await onProfile({
            id: current.id,
            email: login.email,
            account: current,
          });
        account = current;
      }
      let effectiveProxy = requestedProxy;
      if (requestedProxy.protocol === "auto") {
        const detectionKey = idempotencyKey(config, "protocol", requestedProxy);
        if (!detections.has(detectionKey)) {
          detections.set(
            detectionKey,
            Promise.resolve().then(() => detectProtocol(requestedProxy)),
          );
        }
        let protocol;
        try {
          protocol = await detections.get(detectionKey);
          if (!["http", "https", "socks5", "socks5h"].includes(protocol))
            throw Error();
        } catch {
          throw new Failure("proxy_detection_failed", true);
        }
        effectiveProxy = canonicalProxy({ ...requestedProxy, protocol });
      }
      const proxy = await ensureProxy(
        config,
        admin,
        knownProxies,
        effectiveProxy,
        account?.proxy_id,
      );
      if (account) {
        if (account.proxy_id !== proxy.id) {
          const updated = await admin.setAccountProxy(account.id, proxy.id);
          if (updated?.id !== account.id || updated.proxy_id !== proxy.id) {
            throw new Failure("proxy_binding_unverified");
          }
        }
      } else {
        const tokens = await authorizeNew(privateLogin, proxy);
        if (!tokens) throw new Failure("import_authorization_failed");
        identity({}, privateLogin, tokens);
        // Recheck because another admin may have imported the same email during OAuth.
        const existing = indexAccounts(await loadAccounts(admin)).get(key);
        if (existing?.size)
          throw new Failure("import_account_created_concurrently");
        const oauthCredentials = credentials(tokens);
        account = await admin.createOpenAIOAuthAccount(
          login.email,
          proxy.id,
          oauthCredentials,
          idempotencyKey(config, "account", key),
        );
        if (
          !validID(account?.id) ||
          account.platform !== "openai" ||
          account.type !== "oauth" ||
          account.proxy_id !== proxy.id ||
          !accountEmails(account).has(key)
        ) {
          throw new Failure("import_account_unverified");
        }
        if (onProfile)
          await onProfile({
            id: account.id,
            email: login.email,
            tokens,
            authenticated: true,
          });
      }
      const revision = idempotencyKey(config, "revision", [
        privateLogin,
        requestedProxy,
      ]);
      result.accounts.push({
        ...privateLogin,
        account_id: account.id,
        proxy_id: proxy.id,
        revision,
      });
    } catch (err) {
      if (onProfile)
        await onProfile({
          email: typeof row?.email === "string" ? row.email : "",
          code: err instanceof Failure ? err.code : "import_failed",
          source: err.evidence_source,
        });
      // The UI receives line and error code only. An exception can contain secrets.
      result.errors.push({
        line,
        code: err instanceof Failure ? err.code : "import_failed",
      });
    }
  }
  return result;
}

module.exports = { provision };
