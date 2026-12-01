(() => {
  'use strict';

  const params = new URLSearchParams(location.hash.slice(1));
  const bridgeToken = params.get('bridge_token');
  const hostOrigin = location.origin;
  const connected = parent !== window && Boolean(bridgeToken) && /^https?:\/\//u.test(hostOrigin);
  const pending = new Map();
  const rootByModule = new Map();
  const navigation = document.getElementById('modules');
  const tabs = [...navigation.querySelectorAll('[role=tab]')];
  let counter = 0;
  let closed = false;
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
    if (message.ok === true) entry.resolve(message);
    else {
      const reason = message.result?.message || message.error;
      entry.reject(new Error(typeof reason === 'string' ? reason : '宿主未能完成操作。'));
    }
  }

  function splitConfig(config) {
    if (!object(config)) throw new Error('宿主未返回已保存的配置。');
    const { auto_login: login, ...iq } = config;
    if (login !== undefined && !object(login)) throw new Error('自动登录的保存配置格式无效。');
    return { iq, login };
  }

  function moduleConfig(config, module) {
    return splitConfig(config)[module] || {};
  }

  function mergeConfig(config, update, module) {
    const { iq, login } = splitConfig(config);
    if (!object(update)) throw new Error('提交的配置格式无效。');
    if (module === 'iq') return login === undefined ? { ...update } : { ...update, auto_login: login };
    // An IQ command is valid only in its original save request.
    for (const name of ['manual_request_id', 'manual_runtime_id', 'clear_records_request_id',
      'clear_records_runtime_id', 'clear_records_kind']) delete iq[name];
    return { ...iq, auto_login: update };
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
      case 'config.load': {
        const { config } = await ask(type, {}, timeout);
        return { config: moduleConfig(config, module) };
      }
      case 'config.save':
        return serialize(async () => {
          const { config } = await ask('config.load');
          const update = mergeConfig(config, payload.config, module);
          const saved = await ask(type, { config: update }, timeout);
          return { config: moduleConfig(saved.config, module) };
        });
      case 'config.test':
        return serialize(async () => {
          const { result } = await ask(type, {}, timeout);
          return { result: { success: result?.success === true, message: result?.message } };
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
  }

  for (const tab of tabs) {
    const panel = document.getElementById(tab.getAttribute('aria-controls'));
    const template = panel.querySelector('template');
    const root = panel.attachShadow({ mode: 'open' });
    root.append(template.content);
    template.remove();
    const module = panel.id.slice('module-'.length);
    rootByModule.set(module, Object.freeze({
      root,
      connected,
      request: (type, payload = {}, timeout) => request(module, type, payload, timeout),
    }));
    tab.addEventListener('click', () => select(tab));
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
    const message = document.getElementById('workspace-message');
    message.textContent = '请从 sub2api 插件管理页打开配置。';
    message.hidden = false;
    return;
  }
  addEventListener('message', receive);
  addEventListener('pagehide', () => {
    closed = true;
    removeEventListener('message', receive);
    for (const entry of pending.values()) {
      clearTimeout(entry.timer);
      entry.reject(new Error('配置页已关闭。'));
    }
    pending.clear();
  }, { once: true });
  send('sub2api.plugin.ready');
  send('ui.resize', { height: 640 });
})();
