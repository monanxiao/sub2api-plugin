"use strict";
const fs = require("node:fs"),
  path = require("node:path"),
  http = require("node:http"),
  crypto = require("node:crypto");
const {
  Admin,
  Failure,
  eligible,
  healthy,
  identity,
  credentials,
} = require("./admin.cjs");
const { browserLogin } = require("./browser.cjs");
const { proxySelection, validateProxy } = require("./proxy.cjs");
const { profile, ProfileStore, codeStatus } = require("./profile.cjs");
function same(a, b) {
  const x = Buffer.from(a),
    y = Buffer.from(b);
  return x.length === y.length && crypto.timingSafeEqual(x, y);
}
function write(file, value) {
  fs.mkdirSync(path.dirname(file), { recursive: true, mode: 0o700 });
  const tmp = file + ".tmp";
  const fd = fs.openSync(tmp, "w", 0o600);
  try {
    fs.writeFileSync(fd, JSON.stringify(value));
    fs.fsyncSync(fd);
  } finally {
    fs.closeSync(fd);
  }
  fs.renameSync(tmp, file);
}
function createWorker(
  config,
  { chromium, admin = new Admin(config), loginBrowser = browserLogin } = {},
) {
  const jobs = new Map();
  const profiles = config.profile_store || new ProfileStore(config.state_dir);
  let busy = false;
  fs.mkdirSync(config.state_dir, { recursive: true, mode: 0o700 });
  for (const name of fs.readdirSync(config.state_dir)) {
    if (!/^[a-f0-9]{32}\.json$/.test(name)) continue;
    try {
      const j = JSON.parse(
        fs.readFileSync(path.join(config.state_dir, name), "utf8"),
      );
      if (j.result === "running") {
        j.ok = false;
        j.result = "failed";
        j.code = "outcome_unknown";
        j.retryable = false;
        write(path.join(config.state_dir, name), j);
      }
      jobs.set(j.job_id, j);
    } catch {
      throw Error("worker job state is corrupt");
    }
  }
  const save = (j) => {
    write(path.join(config.state_dir, j.job_id + ".json"), j);
    jobs.set(j.job_id, j);
  };
  function resolveLogin(account) {
    const emails = new Set(
      [account?.credentials?.email, account?.extra?.email]
        .filter((x) => typeof x === "string" && x.trim())
        .map((x) => x.trim().toLowerCase()),
    );
    if (emails.size !== 1)
      return { issue: emails.size ? "identity_ambiguous" : "email_missing" };
    const email = [...emails][0];
    const matches = config.accounts.filter(
      (x) =>
        typeof x.email === "string" && x.email.trim().toLowerCase() === email,
    );
    if (matches.length !== 1)
      return {
        email,
        issue: matches.length ? "credentials_ambiguous" : "credentials_missing",
      };
    if (account.parent_account_id || account.is_shadow)
      return { email, issue: "shadow_account" };
    return { email, login: { ...matches[0], account_id: account.id } };
  }
  async function perform(j, login) {
    let applying = false;
    try {
      const before = await admin.get(j.account_id);
      const sameLogin = (account) => {
        const matched = resolveLogin(account);
        return (
          matched.login && matched.email === login.email.trim().toLowerCase()
        );
      };
      if (!sameLogin(before)) throw new Failure("account_changed");
      if (healthy(before)) {
        if (!profiles.get(login.email))
          profiles.set(
            profile({ id: before.id, email: login.email, account: before }),
          );
        j.profile = profiles.get(login.email);
        j.ok = true;
        j.result = "recovered";
        save(j);
        return j;
      }
      if (!eligible(before) || before.id !== j.account_id)
        throw new Failure("account_changed");
      const declaredEmail = before.credentials?.email;
      if (
        declaredEmail &&
        declaredEmail.toLowerCase() !== login.email.toLowerCase()
      )
        throw new Failure("identity_mismatch");
      const proxyID = proxySelection(before, login);
      let resolved;
      try {
        resolved = validateProxy(await admin.getProxy(proxyID), proxyID);
      } catch (e) {
        if (e instanceof Failure && e.code === "admin_auth") throw e;
        throw new Failure(
          e instanceof Failure &&
          ["proxy_invalid", "proxy_expired"].includes(e.code)
            ? e.code
            : "proxy_unavailable",
          false,
        );
      }
      j.proxy_id = proxyID;
      save(j);
      const flow = await admin.generate(proxyID);
      if (!flow.session_id || !flow.auth_url)
        throw new Failure("configuration");
      if (
        validateProxy(await admin.getProxy(proxyID), proxyID).digest !==
        resolved.digest
      )
        throw new Failure("proxy_changed");
      const callback = await loginBrowser(
        chromium,
        config,
        { ...login, resolved_proxy: resolved },
        flow.auth_url,
      );
      const accountAfterLogin = await admin.get(j.account_id);
      if (
        !sameLogin(accountAfterLogin) ||
        (accountAfterLogin.proxy_id || null) !== (before.proxy_id || null) ||
        !eligible(accountAfterLogin)
      )
        throw new Failure("account_changed");
      if (
        validateProxy(await admin.getProxy(proxyID), proxyID).digest !==
        resolved.digest
      )
        throw new Failure("proxy_changed");
      const tokens = await admin.exchange(
        flow.session_id,
        callback.code,
        callback.state,
        // Omit proxy_id so the host uses the proxy snapshot stored in this
        // OAuth session, rather than re-reading a mutable proxy configuration.
      );
      identity(before, login, tokens);
      profiles.set(
        profile({
          id: before.id,
          email: login.email,
          tokens,
          authenticated: true,
        }),
      );
      const current = await admin.get(j.account_id);
      if (
        !sameLogin(current) ||
        current.id !== before.id ||
        current.status !== before.status ||
        !eligible(current) ||
        current.error_message !== before.error_message ||
        current.temp_unschedulable_reason !==
          before.temp_unschedulable_reason ||
        (current.proxy_id || null) !== (before.proxy_id || null)
      )
        throw new Failure("account_changed");
      for (const key of [
        "email",
        "chatgpt_account_id",
        "chatgpt_user_id",
        "organization_id",
      ])
        if (current.credentials?.[key] !== before.credentials?.[key])
          throw new Failure("account_changed");
      if (
        JSON.stringify(current.credentials?.expires_at) !==
        JSON.stringify(before.credentials?.expires_at)
      )
        throw new Failure("account_changed");
      const currentProxy = validateProxy(
        await admin.getProxy(proxyID),
        proxyID,
      );
      if (currentProxy.digest !== resolved.digest)
        throw new Failure("proxy_changed");
      j.stage = "applying";
      save(j);
      applying = true;
      await admin.apply(j.account_id, credentials(tokens));
      const final = await admin.get(j.account_id);
      if (final.id !== j.account_id || !healthy(final))
        throw new Failure("outcome_unknown");
      identity(final, login, tokens);
      j.ok = true;
      j.result = "recovered";
      j.code = "";
      j.retryable = false;
      j.profile = profiles.get(login.email);
    } catch (e) {
      j.ok = false;
      j.result = "failed";
      j.code = applying
        ? "outcome_unknown"
        : e instanceof Failure
          ? e.code
          : "login_failed";
      j.retryable = applying
        ? false
        : e instanceof Failure
          ? e.retryable
          : false;
      const code = e instanceof Failure ? e.code : "";
      if (codeStatus(code) !== "unknown") {
        profiles.set(
          profile({
            id: j.account_id,
            email: login.email,
            code,
            source: e.evidence_source || "upstream_error_code",
          }),
        );
        j.profile = profiles.get(login.email);
      }
    }
    save(j);
    return j;
  }
  const directoryAccount = (a) => {
    const matched = resolveLogin(a);
    return {
      id: a.id,
      name: a.name,
      platform: a.platform,
      type: a.type,
      status: a.status,
      error_message: a.error_message || "",
      schedulable: a.schedulable,
      proxy_id: a.proxy_id || matched.login?.proxy_id || null,
      parent_account_id: a.parent_account_id,
      is_shadow: a.is_shadow,
      expires_at: a.expires_at,
      auto_pause_on_expired: a.auto_pause_on_expired,
      temp_unschedulable_reason: a.temp_unschedulable_reason || "",
      temp_unschedulable_until: a.temp_unschedulable_until,
      rate_limit_reset_at: a.rate_limit_reset_at,
      overload_until: a.overload_until,
      login_revision: String(matched.login?.revision || "unmatched"),
      login_available: !!matched.login,
      login_issue: matched.issue || "",
      credentials_status: {
        has_refresh_token: !!a.credentials_status?.has_refresh_token,
      },
      credentials: {
        expires_at: a.credentials?.expires_at,
        email: a.credentials?.email,
        chatgpt_account_id: a.credentials?.chatgpt_account_id,
        chatgpt_user_id: a.credentials?.chatgpt_user_id,
      },
    };
  };
  const server = http.createServer(async (req, res) => {
    const respond = (status, body) => {
      res.writeHead(status, {
        "Content-Type": "application/json",
        "Cache-Control": "no-store",
      });
      res.end(JSON.stringify(body));
    };
    try {
      if (
        !same(req.headers.authorization || "", "Bearer " + config.worker_token)
      )
        return respond(401, { ok: false, code: "worker_auth" });
      if (req.method === "GET" && req.url === "/health")
        return respond(200, {
          ok: true,
          busy,
          accounts: config.accounts.length,
        });
      if (req.method === "GET" && req.url === "/v1/profiles") {
        if (req.headers["x-host-origin"] !== config.admin_base_url)
          return respond(400, { code: 1 });
        return respond(200, {
          code: 0,
          data: profiles.list(
            (config.imported_accounts || config.accounts).map((a) => a.email),
          ),
        });
      }
      if (req.method === "GET" && req.url.startsWith("/v1/accounts")) {
        if (req.headers["x-host-origin"] !== config.admin_base_url)
          return respond(400, { ok: false, code: "configuration" });
        const u = new URL(req.url, "http://worker");
        if (u.pathname === "/v1/accounts") {
          const page = Number(u.searchParams.get("page") || 1),
            size = Number(u.searchParams.get("page_size") || 100);
          if (
            !Number.isInteger(page) ||
            page < 1 ||
            !Number.isInteger(size) ||
            size < 1 ||
            size > 100
          )
            return respond(400, { ok: false });
          // The host account directory is the source of every scan. The local
          // account library only supplies login credentials after matching email.
          const data = await admin.listOpenAIOAuthAccounts(page, size);
          if (
            !Array.isArray(data?.items) ||
            !Number.isSafeInteger(data.total) ||
            data.total < 0 ||
            data.page !== page
          )
            throw new Failure("account_directory_invalid");
          const items = data.items.map((account) => {
            if (
              !Number.isSafeInteger(account?.id) ||
              account.id <= 0 ||
              account.platform !== "openai" ||
              account.type !== "oauth"
            )
              throw new Failure("account_directory_invalid");
            const matched = resolveLogin(account);
            if (matched.login && !profiles.get(matched.email))
              profiles.set(
                profile({ id: account.id, email: matched.email, account }),
              );
            return directoryAccount(account);
          });
          return respond(200, {
            code: 0,
            data: {
              items,
              total: data.total,
              page,
              page_size: size,
              pages: data.pages,
            },
          });
        }
        const match = u.pathname.match(/^\/v1\/accounts\/(\d+)$/);
        if (match) {
          const account = await admin.get(Number(match[1]));
          if (
            account?.id !== Number(match[1]) ||
            account.platform !== "openai" ||
            account.type !== "oauth"
          )
            return respond(404, { ok: false, code: "account_unavailable" });
          return respond(200, { code: 0, data: directoryAccount(account) });
        }
        return respond(404, { ok: false, code: "account_unavailable" });
      }
      if (req.method === "GET" && /^\/v1\/jobs\/[a-f0-9]{32}$/.test(req.url)) {
        const id = req.url.split("/").at(-1);
        return respond(
          200,
          jobs.get(id) || {
            ok: false,
            job_id: id,
            account_id: 0,
            result: "failed",
            code: "job_unknown",
          },
        );
      }
      if (req.method !== "POST" || req.url !== "/v1/login")
        return respond(404, { ok: false, code: "not_found" });
      let raw = "";
      for await (const part of req) {
        raw += part;
        if (Buffer.byteLength(raw) > 8192)
          return respond(413, { ok: false, code: "invalid_request" });
      }
      const input = JSON.parse(raw);
      if (
        !/^[a-f0-9]{32}$/.test(input.job_id) ||
        !Number.isSafeInteger(input.account_id) ||
        input.account_id <= 0
      )
        return respond(400, { ok: false, code: "invalid_request" });
      if (input.host_origin !== config.admin_base_url)
        return respond(400, {
          ok: false,
          job_id: input.job_id,
          account_id: input.account_id,
          code: "configuration",
        });
      const previous = jobs.get(input.job_id);
      if (previous) {
        if (previous.account_id !== input.account_id)
          return respond(409, { ok: false, code: "identity_mismatch" });
        return respond(200, previous);
      }
      const j = {
        ok: false,
        job_id: input.job_id,
        account_id: input.account_id,
        result: "running",
        code: "",
        retryable: false,
      };
      const candidate = await admin.get(input.account_id);
      if (
        candidate?.id !== input.account_id ||
        candidate.platform !== "openai" ||
        candidate.type !== "oauth"
      )
        throw new Failure("account_unavailable");
      const matched = resolveLogin(candidate),
        login = matched.login;
      if (!login) {
        j.result = "failed";
        j.code = matched.issue || "credentials_missing";
        save(j);
        return respond(200, j);
      }
      if (busy || config.importing) {
        j.result = "failed";
        j.code = "worker_busy";
        j.retryable = true;
        return respond(200, j);
      }
      if (jobs.size >= 2000)
        return respond(507, {
          ok: false,
          job_id: j.job_id,
          account_id: j.account_id,
          code: "storage_full",
        });
      save(j);
      busy = true;
      try {
        return respond(200, await perform(j, login));
      } finally {
        busy = false;
      }
    } catch (e) {
      return respond(
        e instanceof Failure && e.code === "admin_auth" ? 403 : 500,
        { ok: false, code: e instanceof Failure ? e.code : "worker_error" },
      );
    }
  });
  server.requestTimeout = 650000;
  server.isBusy = () => busy;
  return server;
}
module.exports = { createWorker };
