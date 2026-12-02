(() => {
  'use strict';

  const panel = window.pluginWorkspace?.panel('totp');
  const totp = window.GptTotp;
  if (!panel || !totp) return;
  const root = panel.root;
  const find = (id) => root.getElementById(id);
  const input = find('totp-secret');
  const code = find('totp-code');
  const remaining = find('totp-remaining');
  const message = find('totp-message');
  const copy = find('totp-copy');
  const reveal = find('totp-reveal');
  let config = null;
  let counter = null;
  let revision = 0;

  function status(text = '', kind = '') {
    message.textContent = text;
    message.className = kind;
  }

  function reset() {
    revision += 1;
    config?.key.fill(0);
    config = null;
    counter = null;
    code.textContent = '------';
    remaining.textContent = '输入密钥后点击生成';
    copy.disabled = true;
    input.removeAttribute('aria-invalid');
    status();
  }

  function refresh() {
    if (!config) return;
    const now = Date.now();
    try {
      const nextCounter = Math.floor(now / (config.period * 1000));
      if (nextCounter !== counter) {
        code.textContent = totp.generate(config, now);
        counter = nextCounter;
        status();
      }
      remaining.textContent = `${totp.remaining(config, now)} 秒后更新 · ${config.digits} 位 · ${config.period} 秒周期`;
      copy.disabled = false;
    } catch {
      reset();
      status('无法生成验证码，请检查密钥和设备时间。', 'error');
    }
  }

  function generate() {
    reset();
    try {
      config = totp.parseSecret(input.value);
      refresh();
    } catch (error) {
      input.setAttribute('aria-invalid', 'true');
      status(error.message || '密钥格式无效。', 'error');
      input.focus();
    }
  }

  find('totp-form').addEventListener('submit', (event) => event.preventDefault());
  find('totp-generate').addEventListener('click', generate);
  input.addEventListener('keydown', (event) => {
    if (event.key !== 'Enter' || event.isComposing) return;
    event.preventDefault();
    generate();
  });

  input.addEventListener('input', reset);
  function setSecretVisible(visible) {
    input.type = visible ? 'text' : 'password';
    const label = visible ? '隐藏密钥' : '显示密钥';
    reveal.setAttribute('aria-label', label);
    reveal.title = label;
    reveal.setAttribute('aria-pressed', String(visible));
  }
  reveal.addEventListener('click', () => {
    setSecretVisible(input.type === 'password');
  });
  find('totp-clear').addEventListener('click', () => {
    reset();
    input.value = '';
    setSecretVisible(false);
    input.focus();
  });

  function legacyCopy(value) {
    const field = document.createElement('textarea');
    field.value = value;
    field.setAttribute('aria-label', '复制当前验证码');
    field.style.cssText = 'position:fixed;left:0;top:0;width:1px;height:1px;opacity:0;';
    root.append(field);
    try {
      field.focus();
      field.select();
      if (!document.execCommand('copy')) throw new Error('Copy unavailable');
    } finally {
      field.remove();
      copy.focus();
    }
  }

  copy.addEventListener('click', async () => {
    refresh();
    if (!config) return;
    const version = revision;
    const value = code.textContent;
    try {
      try {
        if (!navigator.clipboard?.writeText) throw new Error('Clipboard unavailable');
        await navigator.clipboard.writeText(value);
      } catch {
        if (revision !== version) return;
        refresh();
        if (revision !== version || !config) return;
        legacyCopy(code.textContent);
      }
      if (revision === version) status('验证码已复制。', 'success');
    } catch {
      if (revision === version) status('复制失败，请手动选择验证码复制。', 'error');
    }
  });

  let timer = null;
  function start() {
    if (timer === null) timer = setInterval(refresh, 250);
    document.addEventListener('visibilitychange', refresh);
  }
  start();
  window.addEventListener('pageshow', start);
  window.addEventListener('pagehide', () => {
    clearInterval(timer);
    timer = null;
    document.removeEventListener('visibilitychange', refresh);
    reset();
    input.value = '';
    setSecretVisible(false);
  });
})();
