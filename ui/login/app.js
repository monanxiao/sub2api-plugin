(() => {
  "use strict";
  const panel = window.pluginWorkspace.panel('login');
  const $ = (id) => panel.root.getElementById(id);
  const request = panel.request;
  const hasBridge = panel.connected;
  let timer;
  let storedWorkerKey = "";
  let storedWorkerURL = "";
  let managedRuntime = true;
  let savedAccounts = [];
  let previewAccounts = [];
  const { parseBatch, mergeAccounts } = globalThis.accountImport;
  const tabList = $("plugin-tabs");
  const tabs = Array.from(tabList.querySelectorAll('[role="tab"]'));
  const narrowLayout = matchMedia("(max-width: 700px)");
  const c = {
    enabled: $("enabled"),
    interval_seconds: $("interval-seconds"),
    timeout_seconds: $("timeout-seconds"),
    cooldown_minutes: $("cooldown-minutes"),
    max_attempts: $("max-attempts"),
    login_timeout_seconds: $("login-timeout-seconds"),
  };
  const defaults = {
    enabled: false,
    interval_seconds: 60,
    timeout_seconds: 90,
    cooldown_minutes: 15,
    max_attempts: 3,
    login_worker_url: "http://127.0.0.1:8787",
    login_worker_token: "",
    login_timeout_seconds: 180,
  };
  function selectTab(tab, focus = false) {
    for (const item of tabs) {
      const selected = item === tab;
      item.setAttribute("aria-selected", String(selected));
      item.tabIndex = selected ? 0 : -1;
      $(item.getAttribute("aria-controls")).hidden = !selected;
    }
    if (focus) tab.focus();
    if (hasBridge && tab.id === "tab-account-status") poll();
  }
  function navigateTabs(event) {
    const index = tabs.indexOf(event.target);
    if (index < 0) return;
    const vertical = !narrowLayout.matches;
    let next;
    switch (event.key) {
      case "ArrowUp":
      case "ArrowLeft":
        if (vertical !== (event.key === "ArrowUp")) return;
        next = (index + tabs.length - 1) % tabs.length;
        break;
      case "ArrowDown":
      case "ArrowRight":
        if (vertical !== (event.key === "ArrowDown")) return;
        next = (index + 1) % tabs.length;
        break;
      case "Home":
        next = 0;
        break;
      case "End":
        next = tabs.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    selectTab(tabs[next], true);
  }
  function updateNavigationLayout() {
    tabList.setAttribute(
      "aria-orientation",
      narrowLayout.matches ? "horizontal" : "vertical",
    );
  }
  function msg(s, kind = "") {
    $("message").textContent = safe(s);
    $("message").className = `hint ${kind}`;
  }
  function safe(v) {
    return panel.redact(v);
  }
  function secrets() {
    const values = [storedWorkerKey];
    for (const account of [...savedAccounts, ...previewAccounts]) {
      values.push(account.password, account.totp_secret, account.proxy?.username, account.proxy?.password);
    }
    return values;
  }
  function apply(raw) {
    const x = { ...defaults, ...(raw && typeof raw === "object" ? raw : {}) };
    c.enabled.checked = !!x.enabled;
    c.interval_seconds.value = x.interval_seconds;
    c.timeout_seconds.value = x.timeout_seconds;
    c.cooldown_minutes.value = x.cooldown_minutes;
    c.max_attempts.value = x.max_attempts;
    c.login_timeout_seconds.value = x.login_timeout_seconds;
    savedAccounts = Array.isArray(x.login_accounts) ? x.login_accounts : [];
    previewAccounts = [];
    storedWorkerURL =
      typeof x.login_worker_url === "string" && x.login_worker_url
        ? x.login_worker_url
        : defaults.login_worker_url;
    storedWorkerKey =
      typeof x.login_worker_token === "string" ? x.login_worker_token : "";
    managedRuntime = x.managed_runtime !== false;
    $("account-lines").value = "";
    importMessage("");
    renderAccounts(savedAccounts);
    msg("");
  }
  function importMessage(message, kind = "") {
    $("import-message").textContent = safe(message);
    $("import-message").className = `hint ${kind}`;
  }
  function renderAccounts(accounts, isPreview = false) {
    $("import-count").textContent = isPreview
      ? `保存后共 ${accounts.length} 个账号`
      : `已保存 ${accounts.length} 个账号`;
    const body = $("import-preview");
    body.replaceChildren();
    if (!accounts.length) {
      const td = document.createElement("td");
      td.colSpan = 2;
      td.textContent = "暂无账号";
      const row = document.createElement("tr");
      row.append(td);
      body.append(row);
      return;
    }
    for (const account of accounts) {
      const row = document.createElement("tr");
      const email = document.createElement("td");
      email.textContent = account.email;
      const address = document.createElement("td");
      if (typeof account.proxy?.host === "string") {
        const { protocol, host, port } = account.proxy;
        const displayHost =
          host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
        address.textContent =
          !protocol || protocol === "auto"
            ? `自动识别 · ${displayHost}:${port}（启用导入时检测）`
            : `${protocol}://${displayHost}:${port}`;
      }
      row.append(email, address);
      body.append(row);
    }
  }
  function resetImportPreview() {
    previewAccounts = [];
    importMessage("");
    renderAccounts(savedAccounts);
  }
  function parseInput() {
    previewAccounts = parseBatch($("account-lines").value);
    return mergeAccounts(savedAccounts, previewAccounts);
  }
  function showPreview() {
    try {
      const accounts = parseInput();
      renderAccounts(accounts, previewAccounts.length > 0);
      $("imported-list").open = true;
      importMessage(
        previewAccounts.length
          ? `已校验 ${previewAccounts.length} 行。`
          : "请先粘贴账号。",
      );
    } catch (e) {
      renderAccounts(savedAccounts);
      importMessage(e.message, "error");
    }
  }
  function revealField(tab, field, message) {
    panel.activate();
    selectTab($(tab));
    if (field) {
      field.setAttribute("aria-invalid", "true");
      field.focus();
    }
    msg(message, "error");
  }
  function read(connection) {
    for (const field of [...Object.values(c), $("account-lines")]) field.removeAttribute("aria-invalid");
    let accounts;
    try {
      accounts = $("account-lines").value.trim() ? parseInput() : savedAccounts;
    } catch (error) {
      revealField("tab-accounts", $("account-lines"), error.message);
      throw error;
    }
    if (c.enabled.checked && managedRuntime && !connection.admin_api_key) {
      panel.focusKey();
      throw new Error("启用掉线巡检时必须填写宿主管理密钥。");
    }
    if (c.enabled.checked && managedRuntime && !accounts.length) {
      const message = "启用掉线巡检时至少要导入一个账号。";
      revealField("tab-accounts", $("account-lines"), message);
      throw new Error(message);
    }
    const n = (k) => {
      const field = c[k];
      const value = field.valueAsNumber;
      if (!Number.isInteger(value) || value < Number(field.min) || value > Number(field.max)) {
        const name = field.labels[0]?.textContent.trim() || "数值";
        const message = `请输入 ${field.min}–${field.max} 范围内的${name}。`;
        revealField("tab-settings", field, message);
        throw new Error(message);
      }
      return value;
    };
    return {
      enabled: c.enabled.checked,
      interval_seconds: n("interval_seconds"),
      timeout_seconds: n("timeout_seconds"),
      cooldown_minutes: n("cooldown_minutes"),
      max_attempts: n("max_attempts"),
      login_worker_url: storedWorkerURL,
      login_worker_token: storedWorkerKey,
      managed_runtime: managedRuntime,
      login_accounts: accounts,
      login_timeout_seconds: n("login_timeout_seconds"),
    };
  }
  function revealError(message) {
    const fields = [
      [/巡检间隔/u, c.interval_seconds],
      [/重试间隔/u, c.cooldown_minutes],
      [/尝试次数/u, c.max_attempts],
      [/登录超时/u, c.login_timeout_seconds],
      [/接口超时/u, c.timeout_seconds],
    ];
    if (/账号|代理|TOTP/u.test(message)) revealField("tab-accounts", $("account-lines"), message);
    else revealField("tab-settings", fields.find(([pattern]) => pattern.test(message))?.[1], message);
  }
  function fmt(v) {
    if (!v) return "—";
    const d = new Date(v);
    return Number.isNaN(d.getTime()) ? safe(v) : d.toLocaleString();
  }
  const accountStatusLabels = new Map([
    ["authenticated", "登录成功（封禁状态未知）"],
    ["available", "可用"],
    ["banned", "已封禁"],
    ["deactivated", "已停用"],
    ["suspended", "已暂停"],
    ["auth_failed", "认证失败"],
    ["restricted", "访问受限"],
  ]);
  const blockedAccountStatuses = new Set([
    "banned",
    "deactivated",
    "suspended",
    "auth_failed",
    "restricted",
  ]);
  const platformStatusLabels = new Map([
    ["normal", "正常"],
    ["auth_error", "需重新登录"],
    ["paused", "已停用或停调度"],
    ["restricted", "受限"],
  ]);
  const loginIssueLabels = new Map([
    ["credentials_missing", "未导入"],
    ["email_missing", "平台账号缺少邮箱"],
    ["identity_ambiguous", "平台邮箱冲突"],
    ["credentials_ambiguous", "账号库邮箱重复"],
  ]);
  const accountStatusSources = new Map([
    ["host_oauth_exchange", "OAuth 授权"],
    ["upstream_login_page", "登录页面"],
    ["upstream_error_code", "上游错误码"],
    ["accounts_check", "上游账号检查"],
    ["host_saved_credentials", "宿主账号记录"],
    ["host_stored_credentials", "宿主账号记录"],
    ["unknown", "来源未确认"],
  ]);
  const accountProfileErrors = new Map([
    ["plan_unavailable", "未获取套餐"],
    ["subscription_expiry_unavailable", "上游未返回套餐到期时间"],
    ["upstream_status_unconfirmed", "上游账号状态未确认"],
  ]);
  const accountDateFormat = new Intl.DateTimeFormat("zh-CN", {
    timeZone: "Asia/Shanghai",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  });
  function accountDate(value) {
    if (typeof value !== "string" && typeof value !== "number") return "";
    if (typeof value === "number" && (!Number.isFinite(value) || value <= 0))
      return "";
    const timestamp =
      typeof value === "number" && value < 1e12 ? value * 1000 : value;
    const parsed = new Date(timestamp);
    if (Number.isNaN(parsed.getTime())) return "";
    if (typeof value === "string" && /^\d{4}-\d{2}-\d{2}$/u.test(value)) {
      return parsed.toISOString().startsWith(value) ? value : "";
    }
    return accountDateFormat.format(parsed);
  }
  const emailKey = (value) =>
    typeof value === "string" ? value.trim().toLowerCase() : "";
  const validAccountID = (value) => Number.isSafeInteger(value) && value > 0;
  const record = (value) =>
    !!value && typeof value === "object" && !Array.isArray(value);

  function accountProfiles(accounts, profiles) {
    const emails = new Map();
    for (const account of accounts) {
      const email = emailKey(account.email);
      if (email) emails.set(email, (emails.get(email) || 0) + 1);
    }
    const byIdentity = new Map();
    for (const profile of Array.isArray(profiles) ? profiles.filter(record) : []) {
      const email = emailKey(profile.email);
      if (!email) continue;
      const key = validAccountID(profile.id) ? `${profile.id}:${email}` : email;
      byIdentity.set(key, byIdentity.has(key) ? null : profile);
    }
    return (account) => {
      const email = emailKey(account.email);
      if (!email || account.login_issue === "identity_ambiguous") return null;
      const key = `${account.id}:${email}`;
      if (byIdentity.has(key)) return byIdentity.get(key);
      return emails.get(email) === 1 ? byIdentity.get(email) : null;
    };
  }

  function renderAccountStatuses(state = {}) {
    const body = $("account-status-rows");
    const summary = $("platform-directory-status");
    const directoryError =
      typeof state.platform_error === "string" && state.platform_error;
    const ready =
      !directoryError &&
      Number.isSafeInteger(state.platform_total) &&
      state.platform_total >= 0 &&
      Array.isArray(state.platform_accounts);
    const accounts = ready ? state.platform_accounts.filter(record) : [];
    const lastRead = ready ? accountDate(state.platform_last_read) : "";
    const count = ready ? `${state.platform_total} 个平台账号` : "平台账号数未知";
    summary.textContent = [count, lastRead && `读取于 ${lastRead}`].filter(Boolean).join(" · ");
    summary.classList.toggle("error", Boolean(directoryError));
    const profileFor = accountProfiles(accounts, state.accounts);
    const rows = document.createDocumentFragment();
    for (const account of accounts) {
      const profile = profileFor(account);
      const row = document.createElement("tr");
      const status = profile?.account_status;
      const expiry = accountDate(account.subscription_expires_at) ||
        accountDate(profile?.subscription_expires_at);
      const id = validAccountID(account.id) ? `#${account.id}` : "";
      const identity = account.email || account.name || id || "未知";
      const values = [
        identity,
        platformStatusLabels.get(account.auth_status) ||
          (account.status === "error" ? "异常（原因未知）" : "未知"),
        account.login_available === true ? "已匹配" :
          loginIssueLabels.get(account.login_issue) || "未匹配",
        account.plan_type || profile?.plan_type || "未知",
        expiry || "未知",
        accountStatusLabels.get(status) || "未知",
        accountDate(profile?.checked_at) || "—",
      ];
      const cells = values.map((value) => {
        const cell = document.createElement("td");
        cell.textContent = safe(value);
        return cell;
      });
      const nameAndID = [account.name !== identity && account.name, id !== identity && id]
        .filter(Boolean).join(" · ");
      if (nameAndID) {
        const label = document.createElement("span");
        label.textContent = cells[0].textContent;
        const caption = document.createElement("small");
        caption.textContent = safe(nameAndID);
        cells[0].replaceChildren(label, caption);
      }
      if (account.auth_status === "normal")
        cells[1].classList.add("account-status-available");
      if (account.auth_status === "auth_error")
        cells[1].classList.add("account-status-blocked");
      const tokenExpiry = accountDate(account.token_expires_at) ||
        accountDate(profile?.token_expires_at);
      if (tokenExpiry) cells[4].title = `Token 到期时间 ${tokenExpiry}`;
      if (account.plan_type)
        cells[3].title = accountStatusSources.get(account.status_source) || "宿主账号记录";
      const statusCell = cells[5];
      if (status === "available")
        statusCell.classList.add("account-status-available");
      if (blockedAccountStatuses.has(status))
        statusCell.classList.add("account-status-blocked");
      const source = accountStatusSources.get(profile?.status_source) || "";
      const detail =
        typeof profile?.profile_error === "string"
          ? profile.profile_error
              .split(",")
              .map((code) => accountProfileErrors.get(code) || safe(code))
              .filter(Boolean)
              .join("、")
          : "";
      if (source) {
        const label = document.createElement("span");
        label.textContent = statusCell.textContent;
        const caption = document.createElement("small");
        caption.textContent = source;
        statusCell.replaceChildren(label, caption);
      }
      statusCell.title = [source, detail].filter(Boolean).join("\n");
      row.append(...cells);
      rows.append(row);
    }
    if (!rows.childNodes.length) {
      const row = document.createElement("tr");
      const cell = document.createElement("td");
      cell.colSpan = 7;
      if (directoryError) {
        cell.textContent = `平台账号读取失败，${safe(directoryError)}`;
        cell.className = "error";
      } else if (ready) {
        cell.textContent = "暂无 OpenAI OAuth 平台账号";
      } else if (state.platform_loading) {
        cell.textContent = "正在读取平台账号";
      } else if (!panel.hasSavedKey()) {
        cell.textContent = "请在顶部「配置」填写管理地址和密钥";
      } else {
        cell.textContent = "等待平台账号读取";
      }
      row.append(cell);
      rows.append(row);
    }
    body.replaceChildren(rows);
  }
  function renderStatus(raw) {
    let s;
    try {
      s = JSON.parse(raw || "{}");
      if (!s || typeof s !== "object" || Array.isArray(s)) throw new Error();
    } catch {
      renderAccountStatuses({ platform_error: "插件状态格式无效" });
      msg("插件状态格式无效。", "error");
      return;
    }
    $("runtime").textContent = s.running
      ? "正在恢复"
      : !s.host_ready
        ? "等待宿主存储连接"
        : s.enabled
          ? "自动恢复已启用"
          : "自动恢复未启用";
    $("runtime-status").textContent = safe(s.runtime_status) || "—";
    $("next-run").textContent = s.enabled ? fmt(s.next_run) : "—";
    $("last-run").textContent = fmt(s.last_run);
    $("checked").textContent = Number.isFinite(s.checked)
      ? String(s.checked)
      : "—";
    $("candidates").textContent = Number.isFinite(s.candidates)
      ? String(s.candidates)
      : "—";
    $("last-error").textContent = safe(s.last_error || "");
    renderAccountStatuses(s);
    const rows = Array.isArray(s.history)
      ? s.history.slice().reverse().slice(0, 50)
      : [];
    const labels = {
      recovered: "已恢复宿主状态",
      reauth_required: "需要重新授权",
      login_failed: "自动登录失败",
      retry_later: "等待重试",
      pending: "待核验",
      skipped: "已跳过",
      credentials_missing: "账号库缺少登录资料",
      credentials_ambiguous: "账号库邮箱重复",
      identity_ambiguous: "宿主邮箱冲突",
      email_missing: "宿主账号缺少邮箱",
    };
    const body = $("history");
    body.replaceChildren();
    for (const x of rows) {
      if (!x || typeof x !== "object") continue;
      const tr = document.createElement("tr");
      for (const value of [
        fmt(x.time),
        x.account_name || "#" + x.account_id,
        labels[x.result] || x.result,
        x.attempt,
        x.message,
      ]) {
        const td = document.createElement("td");
        td.textContent = safe(value);
        tr.append(td);
      }
      body.append(tr);
    }
    if (!body.children.length) {
      const tr = document.createElement("tr"),
        td = document.createElement("td");
      td.colSpan = 5;
      td.textContent = "暂无记录";
      tr.append(td);
      body.append(tr);
    }
  }
  let polling = false;
  async function poll() {
    if (polling) return;
    polling = true;
    try {
      const r = await request("plugin.status", {}, 10000);
      if (!r.result?.status_json) {
        $("runtime").textContent =
          safe(r.result?.message) || "请在插件管理中启用插件";
        renderAccountStatuses({
          platform_error: panel.hasSavedKey() ? $("runtime").textContent : "",
        });
        return;
      }
      renderStatus(r.result.status_json);
    } catch (e) {
      renderAccountStatuses({ platform_error: e.message });
      if (!document.hidden) $("last-error").textContent = safe(e.message);
    } finally {
      polling = false;
    }
  }

  $("config").addEventListener("submit", (e) => e.preventDefault());
  for (const tab of tabs) tab.addEventListener("click", () => selectTab(tab));
  tabList.addEventListener("keydown", navigateTabs);
  narrowLayout.addEventListener("change", updateNavigationLayout);
  updateNavigationLayout();
  $("account-lines").addEventListener("input", resetImportPreview);
  $("preview-import").addEventListener("click", showPreview);
  window.addEventListener("pagehide", () => {
    clearInterval(timer);

  });
  if (!hasBridge) {
    msg("请从 sub2api 插件管理页打开此配置。", "error");
    return;
  }
  panel.registerDraft({
    read,
    apply,
    secrets,
    revealError,
    setBusy: (busy) => { $("settings").disabled = busy; },
  });
  document.addEventListener("DOMContentLoaded", () => {
    poll();
    timer = setInterval(poll, 5000);
  }, { once: true });
})();
