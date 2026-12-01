"use strict";
// The plugin owns this process. Configuration arrives over an anonymous pipe;
// account passwords, TOTP seeds and the host key are never written to a file.
const fs = require("node:fs"),
  path = require("node:path");
const { normalizeConfig } = require("./lib/config.cjs");
const { createWorker } = require("./lib/worker.cjs");
async function main() {
  const chunks = [];
  let bytes = 0;
  for await (const data of process.stdin) {
    chunks.push(data);
    bytes += data.length;
    if (bytes > 4 * 1024 * 1024) throw Error("config too large");
  }
  const raw = Buffer.concat(chunks).toString("utf8");
  const input = JSON.parse(raw),
    config = normalizeConfig({ ...input, accounts: [] }, process.cwd());
  const { ProfileStore, profile, codeStatus } = require("./lib/profile.cjs");
  const profiles = new ProfileStore(config.state_dir);
  config.profile_store = profiles;
  config.imported_accounts = input.imported_accounts;
  const { provision } = require("./lib/provision.cjs");
  const { Admin } = require("./lib/admin.cjs");
  config.listen_port = 0;
  const root = process.env.MANAGED_CHROMIUM_ROOT;
  if (root) {
    const chrome = [
      "usr/lib/chromium/chrome",
      "usr/lib/chromium/headless_shell",
      "usr/lib/chromium/chromium",
      "usr/bin/chromium-headless-shell",
    ]
      .map((p) => path.join(root, p))
      .find((p) => fs.existsSync(p));
    if (!chrome) throw Error("bundled browser unavailable");
    const wrapper = path.join(config.state_dir, "browser-launch.sh");
    fs.mkdirSync(config.state_dir, { recursive: true, mode: 0o700 });
    const quote = (s) => "'" + s.replaceAll("'", "'\\''") + "'";
    // Execute Chromium's ELF directly: its renderer processes locate /proc/self/exe.
    // Invoking the musl loader as the executable would make that path point to libc.
    // The supported host is sub2api's Alpine image with /lib/ld-musl installed.
    fs.writeFileSync(
      wrapper,
      "#!/bin/sh\nexport LD_LIBRARY_PATH=" +
        quote(process.env.MANAGED_CHROMIUM_LIBS + ":" + path.dirname(chrome)) +
        "\nexec " +
        quote(chrome) +
        ' "$@"\n',
      { mode: 0o700 },
    );
    config.executable_path = wrapper;
    const fontDir = path.join(root, "usr/share/fonts");
    const fontConfig = path.join(config.state_dir, "fonts.conf");
    fs.writeFileSync(
      fontConfig,
      '<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig><dir>' +
        fontDir.replaceAll("&", "&amp;").replaceAll("<", "&lt;") +
        "</dir><cachedir>" +
        path.join(config.state_dir, "font-cache") +
        "</cachedir></fontconfig>",
    );
    process.env.FONTCONFIG_FILE = fontConfig;
  }
  if (
    process.platform === "win32" &&
    process.env.AUTHRECOVERY_TEST_NODE &&
    process.env.AUTHRECOVERY_TEST_AUTH_ORIGIN
  ) {
    const u = new URL(process.env.AUTHRECOVERY_TEST_AUTH_ORIGIN);
    if (u.hostname !== "127.0.0.1") throw Error("test origin must be local");
    config.authorize_url = u.origin + "/oauth/authorize";
    config.allowed_login_origins = [u.origin];
  }
  const { chromium } = require("playwright"),
    { browserLogin } = require("./lib/browser.cjs"),
    { validateProxy } = require("./lib/proxy.cjs");
  const admin = new Admin(config);
  const authorizationOptions = {
    onProfile: async (info) => {
      const previous = profiles.get(info.email);
      if (info.account && previous) return;
      if (info.code && previous && codeStatus(info.code) === "unknown") return;
      profiles.set(profile(info));
    },
    authorizeNew: async (login, proxy) => {
      const resolved = validateProxy(proxy, proxy.id),
        flow = await admin.generate(proxy.id);
      const callback = await browserLogin(
        chromium,
        config,
        { ...login, resolved_proxy: resolved },
        flow.auth_url,
      );
      if (
        validateProxy(await admin.getProxy(proxy.id), proxy.id).digest !==
        resolved.digest
      )
        throw Error("proxy_changed");
      return admin.exchange(flow.session_id, callback.code, callback.state);
    },
  };
  const imported = await provision(
    { ...config, imported_accounts: input.imported_accounts },
    admin,
    authorizationOptions,
  );
  config.accounts = imported.accounts;
  // Keep the status endpoint alive even if every first login was rejected,
  // so explicit deactivation/ban results remain visible in the plugin UI.
  const server = createWorker(config, { chromium });
  const retryCodes = new Set([
    "proxy_unavailable",
    "admin_unavailable",
    "login_timeout",
    "proxy_or_browser_unavailable",
    "proxy_detection_failed",
  ]);
  let failedRows =
    imported.errors?.filter((e) => retryCodes.has(e.code)).length || 0;
  const retryTimer = setInterval(
    async () => {
      if (!failedRows || config.importing || server.isBusy()) return;
      config.importing = true;
      try {
        const next = await provision(
          { ...config, imported_accounts: input.imported_accounts },
          admin,
          authorizationOptions,
        );
        config.accounts = next.accounts;
        failedRows = next.errors.filter((e) => retryCodes.has(e.code)).length;
        process.stdout.write(
          JSON.stringify({
            progress: `内置运行中：${config.accounts.length} 个账号，${failedRows} 行导入失败`,
          }) + "\n",
        );
      } catch {
        process.stdout.write(
          '{"progress":"部分账号导入重试失败，请检查宿主和代理"}\n',
        );
      } finally {
        config.importing = false;
      }
    },
    Math.max(60, Number(input.cooldown_minutes || 15) * 60) * 1000,
  );
  server.on("error", () => process.exit(1));
  server.listen(0, "127.0.0.1", () =>
    process.stdout.write(
      JSON.stringify({
        ready: true,
        port: server.address().port,
        imported: config.accounts.length,
        failed: imported.errors?.length || 0,
        errors: imported.errors,
      }) + "\n",
    ),
  );
  for (const sig of ["SIGTERM", "SIGINT"])
    process.on(sig, () => {
      clearInterval(retryTimer);
      server.close(() => process.exit(0));
    });
}
main().catch(() => {
  process.stdout.write(
    '{"ready":false,"error":"managed_initialization_failed"}\n',
  );
  process.exitCode = 1;
});
