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
  let warehouseDirty = false;
  let formBusy = true;
  let importOpener = null;
  let platformState = {};
  let platformRefreshError = "";
  let platformRefreshErrorReadAt = -Infinity;
  let platformFacts;
  const warehouseSelection = new Set();
  const warehouseRevealed = new Set();
  let warehouseRevision = 0;
  let warehouseCopying = false;
  let persistedAccountRevisions = new Map();
  let actionSubmitting = false;
  let activeAction = null;
  let actionSubmitError = "";
  let pollRequest = null;
  const pageSizes = [20, 50, 100];
  const pages = {
    warehouse: { page: 1, size: 20, total: 0, ready: false },
    platform: { page: 1, size: 20, total: 0, ready: false },
  };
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
    if (tab.id !== "tab-accounts") hideWarehouseCredentials();
    for (const item of tabs) {
      const selected = item === tab;
      item.setAttribute("aria-selected", String(selected));
      item.tabIndex = selected ? 0 : -1;
      $(item.getAttribute("aria-controls")).hidden = !selected;
    }
    $("settings-actions").hidden = !["tab-accounts", "tab-settings"].includes(tab.id);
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
  function markSettingsChanged() {
    if (formBusy) return;
    msg("");
    $("settings-save-message").textContent = "有未保存的修改。";
    $("settings-save-message").className = "hint";
  }
  async function saveSettings() {
    if (formBusy) return;
    msg("");
    const message = $("settings-save-message");
    message.textContent = "正在保存…";
    message.className = "hint";
    try {
      const result = await panel.save();
      message.textContent = safe(result?.message);
      message.className = `hint ${result?.ok ? "success" : "error"}`;
      if (!$("settings-actions").hidden) msg("");
    } catch (error) {
      message.textContent = safe(error.message);
      message.className = "hint error";
    }
  }
  function secrets() {
    const values = [storedWorkerKey];
    for (const account of savedAccounts) {
      values.push(account.password, account.totp_secret, account.proxy?.username, account.proxy?.password);
    }
    return values;
  }
  function apply(raw) {
    const x = { ...defaults, ...(raw && typeof raw === "object" ? raw : {}) };
    c.enabled.checked = !!x.enabled;
    $("login-disabled").checked = !c.enabled.checked;
    c.interval_seconds.value = x.interval_seconds;
    c.timeout_seconds.value = x.timeout_seconds;
    c.cooldown_minutes.value = x.cooldown_minutes;
    c.max_attempts.value = x.max_attempts;
    c.login_timeout_seconds.value = x.login_timeout_seconds;
    savedAccounts = Array.isArray(x.login_accounts) ? x.login_accounts : [];
    persistedAccountRevisions = new Map(savedAccounts.map((account) => [emailKey(account.email), JSON.stringify(account)]));
    warehouseRevision += 1;
    warehouseSelection.clear();
    warehouseRevealed.clear();
    warehouseCopyMessage("");
    warehouseDirty = false;
    storedWorkerURL =
      typeof x.login_worker_url === "string" && x.login_worker_url
        ? x.login_worker_url
        : defaults.login_worker_url;
    storedWorkerKey =
      typeof x.login_worker_token === "string" ? x.login_worker_token : "";
    managedRuntime = x.managed_runtime !== false;
    closeImport();
    renderAccounts();
    renderAccountStatuses(platformState);
    $("settings-save-message").textContent = "";
    msg("");
  }
  function importMessage(message, kind = "") {
    $("import-message").textContent = safe(message);
    $("import-message").className = `hint ${kind}`;
  }
  function updatePager(kind, total, ready = true) {
    const state = pages[kind];
    const previousPage = state.page;
    state.total = total;
    state.ready = ready;
    const count = Math.max(1, Math.ceil(total / state.size));
    state.page = Math.min(Math.max(state.page, 1), count);
    if (state.page !== previousPage) $(`${kind}-table-area`).scrollTop = 0;
    $(`${kind}-page-size`).value = String(state.size);
    $(`${kind}-page-size`).disabled = formBusy || !ready || total === 0;
    $(`${kind}-prev`).disabled = formBusy || !ready || state.page <= 1;
    $(`${kind}-next`).disabled = formBusy || !ready || state.page >= count;
    $(`${kind}-page-status`).textContent = ready ? `第 ${state.page} / ${count} 页 · 共 ${total} 条` : "条数未知";
    return (state.page - 1) * state.size;
  }
  function renderAccounts() {
    $("import-count").textContent = `${warehouseDirty ? "待保存" : "已保存"} ${savedAccounts.length} 个账号`;
    const start = updatePager("warehouse", savedAccounts.length);
    hideWarehouseCredentials();
    const body = $("warehouse-rows");
    body.replaceChildren();
    if (!savedAccounts.length) {
      const row = document.createElement("tr");
      const cell = document.createElement("td");
      cell.colSpan = 12;
      cell.textContent = "暂无账号";
      row.append(cell);
      body.append(row);
    }
    savedAccounts.slice(start, start + pages.warehouse.size).forEach((account, offset) => {
      const index = start + offset;
      const row = document.createElement("tr");
      row.dataset.warehouseIndex = String(index);
      const selectionCell = document.createElement("td");
      const checkbox = document.createElement("input");
      checkbox.type = "checkbox";
      checkbox.dataset.selectAccount = String(index);
      checkbox.setAttribute("aria-label", `选择账号 ${account.email}`);
      checkbox.checked = warehouseSelection.has(emailKey(account.email));
      selectionCell.append(checkbox);
      const identity = document.createElement("td");
      identity.textContent = account.email;
      row.append(selectionCell, identity);
      for (const key of ["password", "totp", "proxy"]) {
        const cell = document.createElement("td");
        const value = document.createElement("span");
        if (key === "proxy" && !account.proxy?.host) {
          value.textContent = "直连";
        } else {
          value.dataset.credential = key;
          value.textContent = "••••••";
        }
        cell.append(value);
        row.append(cell);
      }
      for (const key of ["status", "link", "plan", "expiry", "usage"]) {
        const cell = document.createElement("td");
        cell.dataset.warehouseField = key;
        row.append(cell);
      }
      const importedAt = document.createElement("td");
      importedAt.dataset.importedAt = "";
      importedAt.textContent = importDate(account.imported_at);
      row.append(importedAt);
      const actions = document.createElement("td");
      actions.className = "warehouse-row-actions";
      for (const [action, label] of [["login", "登录"], ["plan", "查询套餐"], ["usage", "查询用量"], ["copy", "复制"], ["reveal", "显示"]]) {
        const button = document.createElement("button");
        button.type = "button";
        button.dataset.warehouseAction = action;
        button.dataset.accountIndex = String(index);
        button.textContent = label;
        if (action === "reveal") button.setAttribute("aria-pressed", "false");
        actions.append(button);
      }
      row.append(actions);
      body.append(row);
    });
    updateWarehouseSelection();
    updateWarehouseStatuses();
  }
  function proxyText(proxy) {
    if (typeof proxy?.host !== "string" || !proxy.host) return "";
    const host = proxy.host.includes(":") && !proxy.host.startsWith("[") ? `[${proxy.host}]` : proxy.host;
    if (!proxy.protocol || proxy.protocol === "auto") {
      return `${host}:${proxy.port}:${proxy.username ?? ""}:${proxy.password ?? ""}`;
    }
    return `${proxy.protocol}://${encodeURIComponent(proxy.username ?? "")}:${encodeURIComponent(proxy.password ?? "")}@${host}:${proxy.port}`;
  }
  function warehouseLine(account) {
    const login = `${account.email}----${account.password ?? ""}----${account.totp_secret ?? ""}`;
    const proxy = proxyText(account.proxy);
    return proxy ? `${login}|${proxy}` : login;
  }
  function warehouseCopyMessage(message, kind = "") {
    $("warehouse-copy-message").textContent = message;
    $("warehouse-copy-message").className = `hint ${kind}`;
  }
  function updateWarehouseSelection() {
    const start = (pages.warehouse.page - 1) * pages.warehouse.size;
    const visible = savedAccounts.slice(start, start + pages.warehouse.size);
    const selectedOnPage = visible.filter((account) => warehouseSelection.has(emailKey(account.email))).length;
    const selectPage = $("warehouse-select-page");
    selectPage.checked = visible.length > 0 && selectedOnPage === visible.length;
    selectPage.indeterminate = selectedOnPage > 0 && selectedOnPage < visible.length;
    selectPage.disabled = formBusy || !visible.length;
    $("select-warehouse-all").disabled = formBusy || !savedAccounts.length;
    $("select-warehouse-all").textContent = savedAccounts.length > 0 && warehouseSelection.size === savedAccounts.length ? "取消全选" : "全选";
    $("copy-warehouse").disabled = formBusy || warehouseCopying || !warehouseSelection.size;
    $("warehouse-selection-count").textContent = `已选 ${warehouseSelection.size} 个账号`;
    for (const checkbox of $("warehouse-rows").querySelectorAll("[data-select-account]")) {
      const account = savedAccounts[Number(checkbox.dataset.selectAccount)];
      checkbox.checked = Boolean(account && warehouseSelection.has(emailKey(account.email)));
    }
    for (const button of $("warehouse-rows").querySelectorAll('[data-warehouse-action="copy"]')) {
      button.disabled = formBusy || warehouseCopying;
    }
  }
  function hideWarehouseCredentials() {
    warehouseRevealed.clear();
    for (const value of $("warehouse-rows").querySelectorAll("[data-credential]")) value.textContent = "••••••";
    for (const button of $("warehouse-rows").querySelectorAll('[data-warehouse-action="reveal"]')) {
      button.textContent = "显示";
      button.setAttribute("aria-pressed", "false");
    }
  }
  function toggleWarehouseCredentials(button, account) {
    const key = emailKey(account.email);
    const visible = !warehouseRevealed.has(key);
    if (visible) warehouseRevealed.add(key);
    else warehouseRevealed.delete(key);
    const row = button.closest("tr");
    for (const [field, value] of [["password", account.password], ["totp", account.totp_secret], ["proxy", proxyText(account.proxy)]]) {
      const cell = row.querySelector(`[data-credential="${field}"]`);
      if (cell) cell.textContent = visible ? String(value ?? "") : "••••••";
    }
    button.textContent = visible ? "隐藏" : "显示";
    button.setAttribute("aria-pressed", String(visible));
  }
  function fallbackWarehouseCopy(value, returnFocus) {
    const field = document.createElement("textarea");
    field.setAttribute("aria-label", "复制账号资料");
    field.value = value;
    field.style.cssText = "position:fixed;left:0;top:0;width:1px;height:1px;opacity:0;";
    panel.root.append(field);
    try {
      field.focus();
      field.select();
      if (!document.execCommand("copy")) throw new Error("Copy unavailable");
    } finally {
      field.value = "";
      field.remove();
      if (!panel.root.host.hidden && returnFocus?.isConnected) returnFocus.focus();
    }
  }
  async function copyWarehouse(accounts, returnFocus) {
    if (formBusy || warehouseCopying || !accounts.length) return;
    const revision = warehouseRevision;
    warehouseCopying = true;
    warehouseCopyMessage("");
    updateWarehouseSelection();
    try {
      const value = accounts.map(warehouseLine).join("\n");
      try {
        if (!navigator.clipboard?.writeText) throw new Error("Clipboard unavailable");
        await navigator.clipboard.writeText(value);
      } catch {
        if (revision !== warehouseRevision) return;
        fallbackWarehouseCopy(value, returnFocus);
      }
      if (revision === warehouseRevision) warehouseCopyMessage(`已复制 ${accounts.length} 个账号。`, "success");
    } catch {
      if (revision === warehouseRevision) warehouseCopyMessage("复制失败，请重试或检查浏览器剪贴板权限。", "error");
    } finally {
      warehouseCopying = false;
      updateWarehouseSelection();
      if (revision === warehouseRevision && !panel.root.host.hidden && returnFocus?.isConnected) returnFocus.focus();
    }
  }
  function updateImportButton() {
    $("confirm-import").disabled = formBusy || !$("account-lines").value.trim();
  }
  function resetImportMessage() {
    importMessage("");
    $("account-lines").removeAttribute("aria-invalid");
    updateImportButton();
  }
  function openImport() {
    if (formBusy || $("import-dialog").open) return;
    importOpener = panel.root.activeElement;
    $("account-lines").value = "";
    resetImportMessage();
    $("import-dialog").showModal();
    $("account-lines").focus();
  }
  function closeImport() {
    const dialog = $("import-dialog");
    const wasOpen = dialog.open;
    if (wasOpen) dialog.close();
    $("account-lines").value = "";
    resetImportMessage();
    if (wasOpen) importOpener?.focus();
    importOpener = null;
  }
  function confirmImport() {
    if (formBusy) return;
    const input = $("account-lines");
    resetImportMessage();
    let importedAccounts;
    let importedCandidates;
    try {
      importedAccounts = parseBatch(input.value);
      if (!importedAccounts.length) throw new Error("请先粘贴账号。");
      importedCandidates = mergeAccounts(savedAccounts, importedAccounts);
    } catch (e) {
      importMessage(e.message, "error");
      input.setAttribute("aria-invalid", "true");
      input.focus();
      return;
    }
    const confirmedAt = new Date().toISOString();
    const previousTimes = new Map(savedAccounts.map((account) => [emailKey(account.email), account.imported_at]));
    const importedEmails = new Set(importedAccounts.map((account) => emailKey(account.email)));
    savedAccounts = importedCandidates.map((account) => importedEmails.has(emailKey(account.email))
      ? { ...account, imported_at: previousTimes.get(emailKey(account.email)) || confirmedAt }
      : account);
    warehouseRevision += 1;
    warehouseSelection.clear();
    warehouseCopyMessage("");
    warehouseDirty = true;
    closeImport();
    renderAccounts();
    renderAccountStatuses(platformState);
    markSettingsChanged();
    msg("已加入账号仓库，点击底部「保存」后生效。");
  }
  function revealField(tab, field, message) {
    panel.activate();
    selectTab($(tab));
    if (field === $("account-lines")) {
      openImport();
      importMessage(message, "error");
    }
    if (field) {
      field.setAttribute("aria-invalid", "true");
      field.focus();
    }
    msg(message, "error");
  }
  function read(connection) {
    for (const field of [...Object.values(c), $("account-lines")]) field.removeAttribute("aria-invalid");
    const accounts = savedAccounts;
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
  const accountStatusSources = new Map([
    ["host_oauth_exchange", "OAuth 授权"],
    ["upstream_login_page", "登录页面"],
    ["upstream_error_code", "上游错误码"],
    ["accounts_check", "上游账号检查"],
    ["host_saved_credentials", "宿主账号记录"],
    ["host_stored_credentials", "宿主账号记录"],
    ["host_usage", "平台账号用量"],
    ["oauth_login", "OAuth 授权"],
    ["upstream_quota", "上游配额查询"],
    ["upstream_quota_unavailable", "上游实时查询失败"],
    ["unknown", "来源未确认"],
  ]);
  const accountProfileErrors = new Map([
    ["quota_unavailable", "本次实时查询失败，请检查账号授权或上游连接"],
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
  const importDateFormat = new Intl.DateTimeFormat("zh-CN", {
    timeZone: "Asia/Shanghai", year: "numeric", month: "2-digit", day: "2-digit",
    hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23",
  });
  function importDate(value) {
    if (typeof value !== "string" || !value) return "—";
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? "—" : importDateFormat.format(date);
  }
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

  function observationTime(value) {
    if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}T/u.test(value)) return -Infinity;
    const time = Date.parse(value);
    return Number.isFinite(time) ? time : -Infinity;
  }
  function newerObservation(current, value, checkedAt, priority = 0, finishedAt) {
    const time = observationTime(checkedAt);
    const finished = observationTime(finishedAt);
    const observation = { value, time, priority, checkedAt, finished };
    if (!current) return observation;
    // Quota timestamps have second precision. Use the verified completion order
    // for two jobs in the same observation second.
    if (Number.isFinite(time) && Number.isFinite(finished) && Number.isFinite(current.finished) &&
        Math.floor(time / 1000) === Math.floor(current.time / 1000) && finished !== current.finished) {
      return finished > current.finished ? observation : current;
    }
    return time > current.time || (time === current.time && priority >= current.priority) ? observation : current;
  }

  function indexPlatformFacts(accounts, state, ready) {
    const byEmail = new Map();
    const byAccount = new Map();
    const warehouseByEmail = new Map();
    for (const account of savedAccounts) {
      const email = emailKey(account.email);
      if (email) warehouseByEmail.set(email, warehouseByEmail.has(email) ? null : account);
    }
    const jobs = Array.isArray(state.action_jobs) ? state.action_jobs : [];
    const refreshedAt = observationTime(state.platform_refreshed_at);
    const beforeRefresh = (time) => Number.isFinite(refreshedAt) && observationTime(time) <= refreshedAt;
    for (const account of accounts) {
      const email = emailKey(account.email);
      const checkedAt = account.checked_at || state.platform_last_read;
      const usage = account.usage?.status_source === "host_usage" ? account.usage : null;
      byAccount.set(account, {
        authorization: null,
        directoryCheckedAt: checkedAt,
        usage: newerObservation(null, { windows: usage, source: usage?.status_source }, checkedAt),
      });
      if (email) byEmail.set(email, byEmail.has(email) || !validAccountID(account.id) || account.login_issue === "identity_ambiguous" ? null : account);
    }

    const apply = (profile, job) => {
      // Explicit refresh uses the platform record as the new baseline. Later
      // single-account queries can add observations until the next refresh.
      if (!record(profile) || (!job && beforeRefresh(profile.checked_at))) return;
      const email = emailKey(profile.email);
      if (!email || (job && email !== emailKey(job.email))) return;
      const account = byEmail.get(email);
      if (!account || !validAccountID(profile.id) || profile.id !== account.id) return;
      const snapshot = byAccount.get(account);
      const checkedAt = profile.checked_at;
      const finishedAt = job?.finished_at;
      const hasObservationTime = Number.isFinite(observationTime(checkedAt));
      const source = profile.status_source;
      if (job?.action === "usage" || source === "host_usage") {
        if (job?.action !== "usage" || source !== "host_usage" || !hasObservationTime) return;
        const usage = job.result?.usage;
        const windows = job.status === "done" && usage?.status_source === source ? usage : null;
        snapshot.usage = newerObservation(snapshot.usage, { windows, source }, checkedAt, 1, finishedAt);
        return;
      }
      if (job?.action === "plan") return;
      const quotaUnavailable = source === "upstream_quota_unavailable";
      const quota = source === "upstream_quota" || quotaUnavailable;
      const successful = !job || job.status === "done";
      const authorizationObserved = quota ? hasObservationTime && !quotaUnavailable :
        successful || blockedAccountStatuses.has(profile.account_status);
      // A passive directory read cannot measure upstream status. Discard older
      // historical failures when the directory already read a newer snapshot.
      const staleFailure = job?.status === "failed" && !quota &&
        observationTime(checkedAt) < observationTime(snapshot.directoryCheckedAt);
      if (authorizationObserved && !staleFailure && (quotaUnavailable || Object.hasOwn(profile, "account_status"))) {
        snapshot.authorization = newerObservation(snapshot.authorization, profile, checkedAt, job ? 1 : 2, finishedAt);
      }
    };
    if (Array.isArray(state.accounts)) state.accounts.forEach((profile) => apply(profile));
    for (const job of jobs) {
      if (!record(job) || !["done", "failed"].includes(job.status) || beforeRefresh(job.finished_at)) continue;
      if (job.action === "refresh") continue;
      const profile = job.result?.profile;
      if (record(profile)) {
        apply(profile, job);
      } else if (job.status === "failed" && job.action === "usage") {
        // Clear usage data only for the account that submitted the failed read.
        const account = byEmail.get(emailKey(job.email));
        if (!account || job.account_id !== account.id || observationTime(job.finished_at) === -Infinity) continue;
        const snapshot = byAccount.get(account);
        snapshot.usage = newerObservation(snapshot.usage, { windows: null, source: "host_usage" }, job.finished_at, 1, job.finished_at);
      }
    }
    return { byEmail, byAccount, warehouseByEmail, ready };
  }

  function platformAccountLink(account) {
    const email = emailKey(account.email);
    if (account.login_issue === "identity_ambiguous") return "平台邮箱冲突";
    if (!email || account.login_issue === "email_missing") return "平台账号缺少邮箱";
    if (platformFacts?.byEmail.get(email) !== account) return "平台邮箱冲突";
    const warehouse = platformFacts?.warehouseByEmail;
    if (!warehouse?.has(email)) return "未导入";
    if (!warehouse.get(email)) return "账号仓库邮箱重复";
    return persistedAccountRevisions.has(email) ? "已关联" : "待保存";
  }

  function warehouseFacts(account) {
    const email = emailKey(account.email);
    const candidate = platformFacts?.byEmail.get(email);
    const matched = candidate && platformFacts?.warehouseByEmail.get(email) === account;
    const linked = matched && persistedAccountRevisions.has(email) ? candidate : null;
    const facts = platformFacts?.byAccount.get(linked);
    const authorization = facts?.authorization?.value;
    const state = authorization?.account_status;
    const hostNormal = (!state || state === "unknown") && linked?.auth_status === "normal";
    const normal = ["normal", "available", "authenticated"].includes(state) || hostNormal;
    const unavailable = authorization?.status_source === "upstream_quota_unavailable";
    const status = unavailable ? "未知" : normal ? "正常" : accountStatusLabels.get(state) || "未知";
    return {
      status,
      blocked: !unavailable && blockedAccountStatuses.has(state),
      link: linked ? "已关联" : matched ? "待保存" : platformFacts?.ready ? "未关联" : "未知",
      plan: linked?.plan_type || (linked ? "未知" : "未查询"),
      expiry: accountDate(linked?.subscription_expires_at) || (linked ? "未知" : "未查询"),
      usage: accountUsage(facts?.usage, "未查询"),
      authorization,
      usageObservation: facts?.usage,
      linked,
    };
  }
  function accountUsage(observation, defaultText) {
    const usage = observation?.value?.windows;
    const missing = observation?.value?.source ? "未知" : defaultText;
    if (typeof usage === "string") return safe(usage);
    if (!record(usage)) return missing;
    if (typeof usage.summary === "string") return safe(usage.summary);
    const limits = [];
    for (const [key, label] of [["primary_window", "短期"], ["secondary_window", "长期"], ["five_hour", "5小时"], ["seven_day", "7天"]]) {
      const window = usage[key] || usage.rate_limit?.[key];
      const used = window?.used_percent ?? window?.utilization;
      if (Number.isFinite(used)) limits.push(`${label} ${used}%`);
    }
    if (Number.isFinite(usage.used_percent)) limits.push(`${usage.used_percent}%`);
    if (Number.isFinite(usage.used) && Number.isFinite(usage.limit)) limits.push(`${usage.used} / ${usage.limit}`);
    return limits.length ? limits.join(" · ") : missing;
  }
  function usageTooltip(observation) {
    const value = observation?.value;
    if (value?.source !== "host_usage") return "";
    const sampledAt = accountDate(value.windows?.checked_at) || "未知";
    return `${accountStatusSources.get(value.source)}\n采样时间 ${sampledAt}`;
  }
  function warehouseActionMessage(message, kind = "", action = "") {
    if (action === "refresh") {
      if (kind === "error") {
        platformRefreshError = safe(platformState.platform_error || message);
        platformRefreshErrorReadAt = Date.parse(platformState.platform_last_read) || -Infinity;
        renderAccountStatuses(platformState);
      }
      return;
    }
    const feedback = $("warehouse-action-message");
    feedback.textContent = safe(message);
    feedback.className = `hint ${kind}`;
  }
  function updateWarehouseStatuses() {
    const busy = actionSubmitting || Boolean(activeAction) || platformState.running === true;
    const runtimeReady = platformState.host_ready === true && typeof platformState.runtime_id === "string" && platformState.runtime_id;
    for (const id of ["platform-refresh", "warehouse-refresh"]) {
      $(id).disabled = formBusy || busy || !runtimeReady || !panel.hasSavedKey();
    }
    for (const row of $("warehouse-rows").querySelectorAll("tr[data-warehouse-index]")) {
      const account = savedAccounts[Number(row.dataset.warehouseIndex)];
      if (!account) continue;
      const facts = warehouseFacts(account);
      for (const key of ["status", "link", "plan", "expiry", "usage"]) {
        const cell = row.querySelector(`[data-warehouse-field="${key}"]`);
        cell.textContent = safe(facts[key]);
        if (key === "plan" || key === "expiry") cell.title = accountStatusSources.get(facts.linked?.status_source) || "";
        if (key === "status") cell.title = accountStatusSources.get(facts.authorization?.status_source) || "";
        if (key === "usage") cell.title = usageTooltip(facts.usageObservation);
        cell.className = key === "status" ? facts.blocked ? "account-status-blocked" : facts.status === "正常" ? "account-status-available" : "" : "";
      }
      for (const button of row.querySelectorAll('[data-warehouse-action="login"], [data-warehouse-action="plan"], [data-warehouse-action="usage"]')) {
        const action = button.dataset.warehouseAction;
        const sameSaved = persistedAccountRevisions.get(emailKey(account.email)) === JSON.stringify(account);
        button.disabled = formBusy || busy || !runtimeReady || !sameSaved || (action !== "login" && !facts.linked);
        button.title = !sameSaved ? "请先保存账号资料" : action !== "login" && !facts.linked ? "请先登录并关联平台账号" : "";
      }
    }
  }
  function updateWarehouseActionState(state) {
    if (!activeAction) return;
    const { label, type } = activeAction;
    if (typeof state.runtime_id === "string" && state.runtime_id !== activeAction.runtimeId) {
      activeAction = null;
      warehouseActionMessage("插件进程已变更，请重新操作。", "error", type);
      return;
    }
    const jobs = Array.isArray(state.action_jobs) ? state.action_jobs : [];
    const job = jobs.find((item) => item?.request_id === activeAction.requestId || item?.job_id === activeAction.requestId);
    if (!job) {
      activeAction.missingSince ||= Date.now();
      if (!state.running && Date.now() - activeAction.missingSince >= 15000) {
        activeAction = null;
        warehouseActionMessage("账号任务结果暂不可用，请重新操作。", "error", type);
      }
      return;
    }
    activeAction.missingSince = 0;
    activeAction.accepted = true;
    if (["queued", "running"].includes(job.status)) {
      warehouseActionMessage(type === "refresh" ? "正在刷新平台账号…" : `${label}中…`, "", type);
      return;
    }
    activeAction = null;
    if (job.status === "done") {
      warehouseActionMessage(job.message || `${label}完成。`, "success", type);
    }
    else warehouseActionMessage(job.message || `${label}失败，请重试。`, "error", type);
  }
  function directoryRefreshIDs(state) {
    const jobs = Array.isArray(state?.action_jobs) ? state.action_jobs : [];
    return jobs.filter((job) => job?.action === "refresh")
      .map((job) => job.request_id || job.job_id)
      .filter((id) => typeof id === "string" && id);
  }
  async function runWarehouseAction(type, account) {
    if (formBusy || actionSubmitting || activeAction) return;
    const label = { login: "登录", plan: "查询套餐", usage: "查询用量", refresh: "刷新平台账号" }[type];
    const refresh = type === "refresh";
    if (!label) return;
    if (!refresh && persistedAccountRevisions.get(emailKey(account.email)) !== JSON.stringify(account)) {
      warehouseActionMessage("请先保存账号资料。", "error");
      return;
    }
    actionSubmitting = true;
    actionSubmitError = "";
    if (refresh) platformRefreshError = "";
    warehouseActionMessage(refresh ? "正在刷新平台账号…" : `正在提交${label}…`, "", type);
    updateWarehouseStatuses();
    try {
      // Finish any older status request before rendering the command preflight.
      await pollRequest;
      await poll();
      const current = platformState;
      if (!current.host_ready || typeof current.runtime_id !== "string" || !current.runtime_id) throw new Error("插件尚未就绪，请稍后重试。");
      if (current.running) throw new Error("已有巡检或账号操作正在运行，请稍后重试。");
      if (refresh) {
        const previousIDs = new Set(directoryRefreshIDs(current));
        const { result } = await request("login.refresh", {}, 31000);
        await pollRequest;
        let accepted;
        if (result?.status_json) {
          accepted = JSON.parse(result.status_json);
        } else {
          await poll();
          accepted = platformState;
        }
        if (accepted?.directory_refresh_accepted === false) {
          throw new Error(accepted.directory_refresh_error || "宿主未受理平台账号刷新，请重试。");
        }
        if (accepted?.runtime_id && accepted.runtime_id !== current.runtime_id) {
          throw new Error("插件进程已变更，请重新操作。");
        }
        const newIDs = directoryRefreshIDs(accepted).filter((id) => !previousIDs.has(id));
        if (accepted?.runtime_id !== current.runtime_id || newIDs.length !== 1) {
          throw new Error(result?.message?.includes("掉线巡检：") ? result.message : "未能确认平台账号刷新已启动，请重试。");
        }
        activeAction = { requestId: newIDs[0], runtimeId: current.runtime_id, type, label, missingSince: 0 };
        await poll();
        return;
      }
      const requestId = `login-${Date.now().toString(36)}-${crypto.getRandomValues(new Uint32Array(2)).join("-")}`;
      activeAction = { requestId, runtimeId: current.runtime_id, type, label, missingSince: 0 };
      const command = { action_request_id: requestId, action_runtime_id: current.runtime_id };
      try {
        await request("login.command", { ...command, action_email: account.email,
          action_type: type, expected_account: account }, 31000);
      } catch (error) {
        if (error.commandRejected) throw error;
        actionSubmitError = error.message;
      }
      await pollRequest;
      await poll();
      if (activeAction) {
        const jobs = Array.isArray(platformState.action_jobs) ? platformState.action_jobs : [];
        if (!jobs.some((job) => job?.request_id === requestId || job?.job_id === requestId)) {
          activeAction.missingSince ||= Date.now();
          warehouseActionMessage(actionSubmitError ? `提交结果待确认：${actionSubmitError}` : `正在确认${label}任务…`, "", type);
        }
      }
    } catch (error) {
      activeAction = null;
      warehouseActionMessage(error.message, "error", type);
    } finally {
      actionSubmitting = false;
      updateWarehouseStatuses();
    }
  }

  function renderAccountStatuses(state = {}) {
    if (platformRefreshError && !state.platform_error &&
        Number.isSafeInteger(state.platform_total) && state.platform_total >= 0 &&
        Array.isArray(state.platform_accounts) &&
        Date.parse(state.platform_last_read) > platformRefreshErrorReadAt) {
      platformRefreshError = "";
    }
    platformState = state;
    const body = $("account-status-rows");
    const directoryError = platformRefreshError ||
      (typeof state.platform_error === "string" && state.platform_error);
    const ready =
      !directoryError &&
      Number.isSafeInteger(state.platform_total) &&
      state.platform_total >= 0 &&
      Array.isArray(state.platform_accounts);
    const accounts = ready ? state.platform_accounts.filter(record) : [];
    platformFacts = indexPlatformFacts(accounts, state, ready);
    const start = updatePager("platform", accounts.length, ready);
    const rows = document.createDocumentFragment();
    for (const account of accounts.slice(start, start + pages.platform.size)) {
      const facts = platformFacts.byAccount.get(account);
      const profile = facts.authorization?.value;
      const row = document.createElement("tr");
      const status = profile?.account_status;
      const expiry = accountDate(account.subscription_expires_at);
      const id = validAccountID(account.id) ? `#${account.id}` : "";
      const identity = account.email || account.name || id || "未知";
      const values = [
        identity,
        platformStatusLabels.get(account.auth_status) ||
          (account.status === "error" ? "异常（原因未知）" : "未知"),
        platformAccountLink(account),
        account.plan_type || "未知",
        expiry || "未知",
        accountUsage(facts.usage, "未知"),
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
      const tokenExpiry = accountDate(account.token_expires_at);
      const subscriptionSource = accountStatusSources.get(account.status_source) || "";
      cells[3].title = subscriptionSource;
      cells[4].title = [subscriptionSource, tokenExpiry && `Token 到期时间 ${tokenExpiry}`].filter(Boolean).join("\n");
      cells[5].title = usageTooltip(facts.usage);
      const statusCell = cells[6];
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
      cell.colSpan = 8;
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
    updateWarehouseActionState(state);
    updateWarehouseStatuses();
  }
  function renderStatus(raw) {
    let s;
    try {
      s = JSON.parse(raw || "{}");
      if (!s || typeof s !== "object" || Array.isArray(s)) throw new Error();
    } catch {
      renderAccountStatuses({ platform_error: "插件状态格式无效" });
      return;
    }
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
      credentials_missing: "账号仓库缺少登录资料",
      credentials_ambiguous: "账号仓库邮箱重复",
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
  async function poll() {
    if (pollRequest) return pollRequest;
    pollRequest = (async () => {
      try {
        const r = await request("plugin.status", {}, 10000);
        if (!r.result?.status_json) {
          renderAccountStatuses({
            platform_error: panel.hasSavedKey() ? safe(r.result?.message) || "请在插件管理中启用插件" : "",
          });
          return;
        }
        renderStatus(r.result.status_json);
      } catch (e) {
        renderAccountStatuses({ platform_error: e.message });
      } finally {
        pollRequest = null;
      }
    })();
    return pollRequest;
  }

  $("config").addEventListener("submit", (e) => e.preventDefault());
  $("save-settings").addEventListener("click", () => void saveSettings());
  for (const control of [...Object.values(c), $("login-disabled")]) {
    control.addEventListener("input", markSettingsChanged);
    control.addEventListener("change", markSettingsChanged);
  }
  for (const tab of tabs) tab.addEventListener("click", () => selectTab(tab));
  tabList.addEventListener("keydown", navigateTabs);
  narrowLayout.addEventListener("change", updateNavigationLayout);
  updateNavigationLayout();
  $("account-lines").addEventListener("input", resetImportMessage);
  $("warehouse-rows").addEventListener("change", (event) => {
    const checkbox = event.target.closest("[data-select-account]");
    if (!checkbox || formBusy) return;
    const account = savedAccounts[Number(checkbox.dataset.selectAccount)];
    if (!account) return;
    const key = emailKey(account.email);
    if (checkbox.checked) warehouseSelection.add(key);
    else warehouseSelection.delete(key);
    warehouseCopyMessage("");
    updateWarehouseSelection();
  });
  $("warehouse-select-page").addEventListener("change", (event) => {
    if (formBusy) return;
    const start = (pages.warehouse.page - 1) * pages.warehouse.size;
    for (const account of savedAccounts.slice(start, start + pages.warehouse.size)) {
      const key = emailKey(account.email);
      if (event.target.checked) warehouseSelection.add(key);
      else warehouseSelection.delete(key);
    }
    warehouseCopyMessage("");
    updateWarehouseSelection();
  });
  $("select-warehouse-all").addEventListener("click", () => {
    if (formBusy) return;
    if (warehouseSelection.size === savedAccounts.length) warehouseSelection.clear();
    else for (const account of savedAccounts) warehouseSelection.add(emailKey(account.email));
    warehouseCopyMessage("");
    updateWarehouseSelection();
  });
  $("copy-warehouse").addEventListener("click", (event) => {
    const accounts = savedAccounts.filter((account) => warehouseSelection.has(emailKey(account.email)));
    void copyWarehouse(accounts, event.currentTarget);
  });
  $("warehouse-rows").addEventListener("click", (event) => {
    const button = event.target.closest("button[data-warehouse-action]");
    if (!button || button.disabled || formBusy) return;
    const account = savedAccounts[Number(button.dataset.accountIndex)];
    if (!account) return;
    if (button.dataset.warehouseAction === "reveal") toggleWarehouseCredentials(button, account);
    else if (button.dataset.warehouseAction === "copy") void copyWarehouse([account], button);
    else void runWarehouseAction(button.dataset.warehouseAction, account);
  });
  for (const id of ["platform-refresh", "warehouse-refresh"]) {
    $(id).addEventListener("click", () => void runWarehouseAction("refresh"));
  }
  $("open-import").addEventListener("click", openImport);
  $("confirm-import").addEventListener("click", confirmImport);
  for (const id of ["close-import", "cancel-import"]) $(id).addEventListener("click", closeImport);
  $("import-dialog").addEventListener("cancel", (event) => {
    event.preventDefault();
    closeImport();
  });
  for (const kind of ["warehouse", "platform"]) {
    const renderPage = () => {
      if (kind === "warehouse") renderAccounts();
      else renderAccountStatuses(platformState);
      $(`${kind}-table-area`).scrollTop = 0;
    };
    for (const [action, change] of [["prev", -1], ["next", 1]]) {
      $(`${kind}-${action}`).addEventListener("click", () => {
        if (formBusy || !pages[kind].ready) return;
        pages[kind].page += change;
        renderPage();
      });
    }
    $(`${kind}-page-size`).addEventListener("change", (event) => {
      const size = Number(event.target.value);
      if (formBusy || !pageSizes.includes(size)) return;
      pages[kind].size = size;
      pages[kind].page = 1;
      renderPage();
    });
  }
  window.addEventListener("pagehide", (event) => {
    clearInterval(timer);
    warehouseRevision += 1;
    hideWarehouseCredentials();
    warehouseSelection.clear();
    if (!event.persisted) visibilityObserver.disconnect();
    closeImport();
  });
  const visibilityObserver = new MutationObserver(() => {
    if (panel.root.host.hidden) hideWarehouseCredentials();
  });
  visibilityObserver.observe(panel.root.host, { attributes: true, attributeFilter: ["hidden"] });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) hideWarehouseCredentials();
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
    setBusy: (busy) => {
      formBusy = busy;
      $("settings").disabled = busy;
      $("save-settings").disabled = busy;
      $("account-lines").disabled = busy;
      updateImportButton();
      for (const kind of ["warehouse", "platform"]) updatePager(kind, pages[kind].total, pages[kind].ready);
      updateWarehouseSelection();
      updateWarehouseStatuses();
    },
  });
  document.addEventListener("DOMContentLoaded", () => {
    poll();
    timer = setInterval(poll, 5000);
  }, { once: true });
})();
