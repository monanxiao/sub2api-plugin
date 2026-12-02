(() => {
  'use strict';

  const params = new URLSearchParams(location.hash.slice(1));
  const bridgeToken = params.get('bridge_token');
  const hostOrigin = location.origin;
  const connected = parent !== window && Boolean(bridgeToken) && /^https?:\/\//u.test(hostOrigin);
  const pending = new Map();
  const rootByModule = new Map();
  const drafts = new Map();
  const navigation = document.getElementById('modules');
  const tabs = [...navigation.querySelectorAll('[role=tab]')];
  const element = (id) => document.getElementById(id);
  const shared = {
    form: element('shared-config'),
    fields: element('shared-fields'),
    address: element('shared-admin-base-url'),
    key: element('shared-admin-api-key'),
    clear: element('shared-clear-admin-key'),
    keyState: element('shared-key-state'),
    clearRow: element('shared-clear-key-row'),
    migration: element('shared-migration'),
    source: element('shared-migration-source'),
    save: element('shared-save'),
    test: element('shared-test'),
    reload: element('shared-reload'),
    message: element('shared-message'),
  };
  const defaultAddress = 'http://127.0.0.1:8080';
  const operationFields = ['manual_request_id', 'manual_runtime_id', 'manual_account_ids', 'clear_records_request_id',
    'clear_records_runtime_id', 'clear_records_kind', 'refresh_request_id', 'refresh_runtime_id'];
  const loginOperationFields = ['action_request_id', 'action_runtime_id', 'action_email', 'action_type'];
  const releasePage = 'https://github.com/monanxiao/sub2api-plugin/releases/';
  let aboutRequest = null;
  let aboutLoaded = false;
  let counter = 0;
  let closed = false;
  let loaded = false;
  let busy = false;
  let storedConnection = connectionFrom({});
  let previousConnections = null;
  const knownKeys = new Set();
  let writeQueue = Promise.resolve();

  function object(value) {
    return value !== null && typeof value === 'object' && !Array.isArray(value);
  }

  function send(type, payload = {}) {
    parent.postMessage({ ...payload, source: 'sub2api-plugin-ui', bridge_token: bridgeToken, type }, hostOrigin);
  }

  function ask(type, payload = {}, timeout = 12000) {
    if (!connected || closed) return Promise.reject(new Error('配置页未连接到宿主。'));
    return new Promise((resolve, reject) => {
      const id = `workspace-${Date.now().toString(36)}-${++counter}`;
      const timer = setTimeout(() => {
        pending.delete(id);
        reject(new Error('宿主响应超时，请重试。'));
      }, timeout);
      pending.set(id, { type, resolve, reject, timer });
      send(type, { ...payload, request_id: id });
    });
  }

  function receive(event) {
    if (event.source !== parent || event.origin !== hostOrigin) return;
    const message = event.data;
    if (!object(message) || message.source !== 'sub2api-plugin-host' ||
        message.bridge_token !== bridgeToken || typeof message.request_id !== 'string') return;
    const entry = pending.get(message.request_id);
    if (!entry || message.type !== `${entry.type}.result`) return;
    clearTimeout(entry.timer);
    pending.delete(message.request_id);
    if (message.ok === true) {
      if (entry.type === 'plugin.status') {
        try {
          const status = JSON.parse(message.result?.status_json || '{}');
          renderAboutVersion(status.update_info);
        } catch {
          // A malformed module status is handled by its requesting module.
        }
      }
      entry.resolve(message);
    }
    else {
      const reason = message.result?.message || message.error;
      entry.reject(new Error(typeof reason === 'string' ? reason : '宿主未能完成操作。'));
    }
  }

  function renderAboutVersion(info) {
    const status = element('about-version-status');
    const link = element('about-release-url');
    if (!object(info) || typeof info.current_version !== 'string') {
      if (!aboutLoaded) {
        element('about-current-version').textContent = '未知';
        status.textContent = '当前运行文件未提供版本更新信息。';
      }
      return;
    }
    aboutLoaded = true;
    element('about-current-version').textContent = info.current_version;
    element('about-release').hidden = info.has_update !== true;
    status.hidden = false;
    if (info.has_update === true) {
      const url = typeof info.release_url === 'string' ? info.release_url : '';
      link.href = url.startsWith(`${releasePage}tag/`) ? url : `${releasePage}latest`;
      link.textContent = `有新版本 ${info.latest_version || ''}，点击查看`;
      status.hidden = !info.error;
      status.textContent = info.error ? '暂时无法检查更新，显示上次结果。' : '';
    } else if (info.error) {
      status.textContent = '暂时无法检查更新，请稍后重试。';
    } else if (info.checking || !info.last_checked) {
      status.textContent = '正在检查版本更新…';
    } else if (info.latest_version) {
      const current = info.current_version.replace(/^v/u, '');
      const latest = String(info.latest_version).replace(/^v/u, '');
      status.textContent = current === latest ? '已是 GitHub 最新发布版本' : `当前版本高于 GitHub 最新发布版本（${info.latest_version}）`;
    } else {
      status.textContent = '暂未发布正式版本';
    }
  }

  function refreshAbout() {
    if (!connected || aboutRequest || closed) return;
    aboutRequest = ask('plugin.status').catch(() => {
      if (!closed && !aboutLoaded) element('about-version-status').textContent = '暂时无法检查更新，请稍后重试。';
    }).finally(() => { aboutRequest = null; });
  }

  for (const [linkID, buttonID, statusID] of [
    ['about-project-url', 'about-copy-url', 'about-copy-status'],
    ['about-release-url', 'about-copy-release-url', 'about-release-copy-status'],
  ]) {
    const link = element(linkID);
    const button = element(buttonID);
    link.addEventListener('click', (event) => {
      if (connected) event.preventDefault();
    });
    button.addEventListener('click', () => {
      const input = document.createElement('input');
      input.value = link.href;
      input.readOnly = true;
      input.style.cssText = 'position:fixed;left:-9999px;top:0';
      document.body.append(input);
      let copied = false;
      try {
        input.focus();
        input.select();
        copied = document.execCommand('copy');
      } catch { /* Report copy failures beside the button. */ }
      finally {
        input.remove();
        button.focus();
      }
      element(statusID).textContent = copied ? '复制成功' : '复制失败，请手动复制链接。';
    });
  }

  function connectionFrom(raw) {
    const string = (value) => typeof value === 'string' ? value.trim() : '';
    return { admin_base_url: string(raw.admin_base_url) || defaultAddress,
      admin_api_key: string(raw.admin_api_key) };
  }

  function withoutConnection(raw) {
    const { admin_base_url, admin_api_key, runner_hostname, ...business } = raw;
    return business;
  }

  function addressOrigin(address) {
    try {
      return new URL(address).origin;
    } catch {
      return address;
    }
  }

  function splitConfig(config) {
    if (!object(config)) throw new Error('宿主未返回已保存的配置。');
    const { connection, auto_login: login, ...iq } = config;
    if (login !== undefined && !object(login)) throw new Error('掉线巡检的保存配置格式无效。');
    if (connection !== undefined && !object(connection)) throw new Error('共用配置格式无效。');
    const saved = { iq: withoutConnection(iq), login: withoutConnection(login || {}) };
    for (const value of [connection, iq, login]) {
      if (typeof value?.admin_api_key === 'string' && value.admin_api_key.trim()) {
        knownKeys.add(value.admin_api_key.trim());
      }
    }
    if (connection !== undefined) return { ...saved, connection: connectionFrom(connection) };

    const legacy = { iq: connectionFrom(iq), login: connectionFrom(login || {}) };
    const hasIQConnection = ['admin_base_url', 'admin_api_key'].some((key) =>
      typeof iq[key] === 'string' && iq[key].trim());
    if (legacy.iq.admin_api_key && legacy.login.admin_api_key &&
        typeof iq.admin_base_url === 'string' && iq.admin_base_url.trim() &&
        typeof login?.admin_base_url === 'string' && login.admin_base_url.trim() &&
        addressOrigin(legacy.iq.admin_base_url) !== addressOrigin(legacy.login.admin_base_url)) {
      return { ...saved, connection: null, legacy };
    }
    return { ...saved, connection: legacy.login.admin_api_key || !hasIQConnection ? legacy.login : legacy.iq };
  }

  function redact(value) {
    let text = String(value ?? '');
    const keys = new Set([...knownKeys, shared.key.value.trim()]);
    for (const draft of drafts.values()) {
      for (const secret of draft.secrets?.() || []) keys.add(secret);
    }
    const values = [...keys].filter((key) => typeof key === 'string' && key);
    for (const key of values.sort((a, b) => b.length - a.length)) {
      text = text.replaceAll(key, '[已隐藏]');
      try {
        text = text.replaceAll(encodeURIComponent(key), '[已隐藏]');
      } catch {
        // The original key was already removed above.
      }
    }
    return text;
  }

  function clearOperations(iq) {
    for (const field of operationFields) delete iq[field];
    return iq;
  }

  function clearLoginOperations(login) {
    for (const field of loginOperationFields) delete login[field];
    return login;
  }

  function loginAccountSnapshot(account) {
    if (!object(account)) return '';
    const proxy = object(account.proxy) ? account.proxy : {};
    return JSON.stringify([String(account.email || '').trim().toLowerCase(), account.password, account.totp_secret,
      proxy.protocol || 'auto', proxy.host, proxy.port, proxy.username, proxy.password]);
  }

  function sharedMessage(value = '', kind = '') {
    shared.message.textContent = redact(value);
    shared.message.className = kind;
  }

  function focusConnection(field) {
    select(element('tab-config'));
    field.setAttribute('aria-invalid', 'true');
    field.focus();
  }

  function updateKeyState() {
    const hasStoredKey = Boolean(storedConnection.admin_api_key);
    shared.clearRow.hidden = !hasStoredKey;
    const sameAddress = addressOrigin(shared.address.value.trim() || defaultAddress) === addressOrigin(storedConnection.admin_base_url);
    if (!hasStoredKey) shared.keyState.textContent = '掉线巡检需完整权限管理密钥。';
    else if (!sameAddress) shared.keyState.textContent = '管理地址已变更，请填写该宿主的密钥。';
    else shared.keyState.textContent = '已保存密钥，留空保留。';
  }

  function fillConnection(connection) {
    storedConnection = connection;
    shared.address.value = connection.admin_base_url;
    shared.key.value = '';
    shared.clear.checked = false;
    updateKeyState();
  }

  function applyConfig(config) {
    const saved = splitConfig(config);
    previousConnections = saved.legacy || null;
    shared.migration.hidden = !previousConnections;
    shared.source.value = '';
    for (const option of [...shared.source.options].slice(1)) {
      const name = option.value === 'iq' ? '原智商检测连接' : '原掉线巡检连接';
      option.textContent = previousConnections ? `${name}（${previousConnections[option.value].admin_base_url}）` : name;
    }
    fillConnection(saved.connection || connectionFrom({}));
    for (const [name, draft] of drafts) draft.apply(saved[name]);
  }

  function setBusy(active) {
    busy = active;
    shared.fields.disabled = active || !loaded;
    shared.save.disabled = active || !loaded;
    shared.test.disabled = active || !loaded;
    for (const draft of drafts.values()) draft.setBusy(active || !loaded);
  }

  function readConnection() {
    for (const field of [shared.address, shared.key, shared.source]) field.removeAttribute('aria-invalid');
    if (previousConnections && !shared.source.value) {
      focusConnection(shared.source);
      throw new Error('请选择要共用的旧连接。');
    }
    const address = shared.address.value.trim() || defaultAddress;
    const retainKey = !shared.clear.checked && addressOrigin(address) === addressOrigin(storedConnection.admin_base_url);
    return { admin_base_url: address,
      admin_api_key: shared.key.value.trim() || (retainKey ? storedConnection.admin_api_key : '') };
  }

  async function loadConfig() {
    if (busy) return;
    setBusy(true);
    shared.reload.hidden = true;
    sharedMessage('正在读取插件配置…');
    try {
      const { config } = await ask('config.load');
      if (closed) return;
      applyConfig(config);
      loaded = true;
      sharedMessage('');
    } catch (error) {
      if (closed) return;
      shared.reload.hidden = false;
      sharedMessage(error.message, 'error');
      select(element('tab-config'));
    } finally {
      if (!closed) setBusy(false);
    }
  }

  async function saveConfig() {
    if (busy || !loaded) return;
    let connection, iq, login;
    try {
      connection = readConnection();
      iq = clearOperations(drafts.get('iq').read(connection));
      login = clearLoginOperations(drafts.get('login').read(connection));
    } catch (error) {
      sharedMessage(error.message, 'error');
      return { ok: false, message: redact(error.message) };
    }
    setBusy(true);
    sharedMessage('正在保存配置…');
    try {
      const saved = await serialize(() => ask('config.save', { config: { ...iq, auto_login: login, connection } }, 31000));
      if (closed) return;
      applyConfig(saved.config);
      sharedMessage('配置已保存。', 'success');
      return { ok: true, message: '配置已保存。' };
    } catch (error) {
      if (closed) return;
      sharedMessage(error.message, 'error');
      setBusy(false);
      if (/密钥/u.test(error.message)) focusConnection(shared.key);
      else if (/管理地址|管理 API/u.test(error.message)) focusConnection(shared.address);
      else if (error.message.startsWith('智商检测：')) drafts.get('iq').revealError(error.message);
      else if (error.message.startsWith('掉线巡检：')) drafts.get('login').revealError(error.message);
      return { ok: false, message: redact(error.message) };
    } finally {
      if (!closed) setBusy(false);
    }
  }

  async function testConfig() {
    if (busy || !loaded) return;
    setBusy(true);
    try {
      const { result } = await serialize(() => ask('config.test', {}, 31000));
      if (!closed) sharedMessage(result?.message || '校验完成。', result?.success ? 'success' : 'error');
    } catch (error) {
      if (!closed) sharedMessage(error.message, 'error');
    } finally {
      if (!closed) setBusy(false);
    }
  }

  function moduleStatus(result, module) {
    if (!object(result) || !result.status_json) return result;
    const { auto_login: login, ...iq } = JSON.parse(result.status_json);
    return { ...result, status_json: JSON.stringify(module === 'iq' ? iq : login || {}) };
  }

  function serialize(operation) {
    const next = writeQueue.then(operation);
    writeQueue = next.catch(() => {});
    return next;
  }

  async function request(module, type, payload, timeout) {
    switch (type) {
      case 'iq.command':
      case 'iq.refresh':
        if (module !== 'iq') throw new Error('不支持此配置页操作。');
        return serialize(async () => {
          const { config } = await ask('config.load');
          const saved = splitConfig(config);
          if (!saved.connection) {
            select(element('tab-config'));
            throw new Error('请先确认并保存共用连接。');
          }
          const command = type === 'iq.refresh' ? { refresh_request_id: payload.refresh_request_id,
            refresh_runtime_id: payload.refresh_runtime_id } : payload;
          return ask('config.save', { config: { ...clearOperations(saved.iq), ...command,
            auto_login: clearLoginOperations(saved.login), connection: saved.connection } }, timeout);
        });
      case 'login.command':
      case 'login.refresh':
        if (module !== 'login') throw new Error('不支持此配置页操作。');
        return serialize(async () => {
          const { config } = await ask('config.load');
          const saved = splitConfig(config);
          if (!saved.connection) {
            select(element('tab-config'));
            throw new Error('请先确认并保存共用连接。');
          }
          const refresh = type === 'login.refresh';
          const accounts = Array.isArray(saved.login.login_accounts) ? saved.login.login_accounts.filter((account) =>
            typeof account?.email === 'string' && account.email.trim().toLowerCase() === String(payload.action_email || '').trim().toLowerCase()) : [];
          if ((!refresh && (accounts.length !== 1 || loginAccountSnapshot(accounts[0]) !== loginAccountSnapshot(payload.expected_account))) ||
              JSON.stringify(connectionFrom(saved.connection)) !== JSON.stringify(storedConnection)) {
            const error = new Error('账号资料或共用连接已变更，请重新加载页面后重试。');
            error.commandRejected = true;
            throw error;
          }
          const command = refresh ? { action_request_id: payload.action_request_id,
            action_runtime_id: payload.action_runtime_id, action_type: 'refresh' } :
            Object.fromEntries(loginOperationFields.map((name) => [name, payload[name]]));
          return ask('config.save', { config: { ...clearOperations(saved.iq),
            auto_login: { ...clearLoginOperations(saved.login), ...command }, connection: saved.connection } }, timeout);
        });
      case 'plugin.status': {
        const { result } = await ask(type, {}, timeout);
        return { result: moduleStatus(result, module) };
      }
      default:
        throw new Error('不支持此配置页操作。');
    }
  }

  function select(tab, focus = false) {
    for (const item of tabs) {
      const active = item === tab;
      item.setAttribute('aria-selected', String(active));
      item.tabIndex = active ? 0 : -1;
      document.getElementById(item.getAttribute('aria-controls')).hidden = !active;
    }
    if (focus) tab.focus();
    if (tab.id === 'tab-about') refreshAbout();
  }

  for (const tab of tabs) {
    tab.addEventListener('click', () => select(tab));
    const panel = document.getElementById(tab.getAttribute('aria-controls'));
    const template = panel.querySelector('template');
    if (!template) continue;
    const root = panel.attachShadow({ mode: 'open' });
    root.append(template.content);
    template.remove();
    const module = panel.id.slice('module-'.length);
    rootByModule.set(module, Object.freeze({
      root,
      connected,
      registerDraft: (draft) => drafts.set(module, draft),
      save: saveConfig,
      activate: () => select(tab),
      focusKey: () => focusConnection(shared.key),
      hasSavedKey: () => Boolean(storedConnection.admin_api_key) && (!previousConnections || loaded && Boolean(shared.source.value)),
      redact,
      request: (type, payload = {}, timeout) => request(module, type, payload, timeout),
    }));
  }
  // Deferred module scripts are served with this entrypoint and mount once.
  window.pluginWorkspace = Object.freeze({ panel: (name) => rootByModule.get(name) });
  document.addEventListener('DOMContentLoaded', () => { delete window.pluginWorkspace; }, { once: true });

  navigation.addEventListener('keydown', (event) => {
    const index = tabs.indexOf(event.target);
    if (index < 0) return;
    let next;
    switch (event.key) {
      case 'ArrowLeft': next = (index + tabs.length - 1) % tabs.length; break;
      case 'ArrowRight': next = (index + 1) % tabs.length; break;
      case 'Home': next = 0; break;
      case 'End': next = tabs.length - 1; break;
      default: return;
    }
    event.preventDefault();
    select(tabs[next], true);
  });

  if (!connected) {
    element('about-current-version').textContent = '未连接宿主';
    element('about-version-status').textContent = '连接宿主后自动检查版本更新。';
    const message = document.getElementById('workspace-message');
    message.textContent = '请从 sub2api 插件管理页打开配置。';
    message.hidden = false;
    return;
  }
  addEventListener('message', receive);
  addEventListener('pagehide', () => {
    closed = true;
    knownKeys.clear();
    previousConnections = null;
    storedConnection = connectionFrom({});
    shared.key.value = '';
    removeEventListener('message', receive);
    for (const entry of pending.values()) {
      clearTimeout(entry.timer);
      entry.reject(new Error('配置页已关闭。'));
    }
    pending.clear();
  }, { once: true });
  shared.form.addEventListener('submit', (event) => event.preventDefault());
  shared.save.addEventListener('click', saveConfig);
  shared.test.addEventListener('click', testConfig);
  shared.reload.addEventListener('click', loadConfig);
  shared.source.addEventListener('change', () => fillConnection(previousConnections?.[shared.source.value] || connectionFrom({})));
  shared.address.addEventListener('input', updateKeyState);
  shared.key.addEventListener('input', () => { if (shared.key.value) shared.clear.checked = false; });
  shared.clear.addEventListener('change', () => { if (shared.clear.checked) shared.key.value = ''; });
  document.addEventListener('DOMContentLoaded', loadConfig, { once: true });
  send('sub2api.plugin.ready');
  send('ui.resize', { height: 640 });
})();
