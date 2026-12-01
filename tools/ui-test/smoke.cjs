'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { once } = require('node:events');
const root = path.resolve(__dirname, '../..');
process.env.PLAYWRIGHT_BROWSERS_PATH ||= path.join(root, '.tools/browsers');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'login-worker/node_modules/playwright'));
const ui = path.resolve(process.argv[2] || path.join(root, 'ui'));
const token = 'fixture-parent-bridge';
const assetPath = '/api/v1/plugin-ui/fixture-assets/';
const csp = "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; navigate-to 'none'";
const key = 'fixture-restricted-key';
const loginKey = 'fixture-login-admin-key';
const secret = 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ';
const iqConfig = { enabled: true, admin_api_key: key, interval_minutes: 31 };
const iqStatus = { host_ready: true, running: false, runtime_id: 'runtime-fixture', enabled: true };
const checkedAt = '2026-12-01T03:45:00Z';
const platformAccounts = [
  { id: 7, name: '主账号', email: 'main@example.test', status: 'active', auth_status: 'normal',
    login_available: false, login_issue: 'credentials_missing', plan_type: 'Plus',
    subscription_expires_at: '2027-01-02T00:00:00Z', status_source: 'host_saved_credentials' },
  { id: 8, name: '账号需重新授权', email: 'offline@example.test', status: 'error', auth_status: 'auth_error',
    login_available: false, login_issue: 'credentials_missing', token_expires_at: '2027-02-02T00:00:00Z' },
  { id: 9, name: '暂停调度账号', email: 'paused@example.test', status: 'inactive', auth_status: 'paused',
    login_available: false, login_issue: 'credentials_missing' },
  { id: 10, name: '受限账号', email: 'limited@example.test', status: 'active', auth_status: 'restricted',
    login_available: false, login_issue: 'credentials_missing' },
];
const loginStatus = {
  host_ready: true, enabled: false, running: false, checked: 0,
  platform_accounts: platformAccounts, platform_total: 4, platform_loading: false,
  platform_error: '', platform_last_read: checkedAt,
  accounts: [],
};

function hostFixture(legacy) {
  const stored = { ...iqConfig, ...(legacy ? {} : { auto_login: { enabled: false, admin_api_key: loginKey } }) };
  return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<style>body{margin:0}iframe{display:block;border:0;width:100%;height:640px}</style>
<iframe sandbox="allow-scripts" src="${assetPath}index.html#bridge_token=${token}"></iframe>
<script>
const frame = document.querySelector('iframe');
window.config = ${JSON.stringify(stored)};
window.saved = [];
window.requests = [];
window.denial = '';
window.statusResponse = ${JSON.stringify({ ...iqStatus, auto_login: legacy ? { ...loginStatus,
  platform_accounts: [], platform_total: null, platform_last_read: '',
} : loginStatus }).replaceAll('<', '\\u003c')};
addEventListener('message', (event) => {
  const msg = event.data;
  if (event.source !== frame.contentWindow || event.origin !== 'null' ||
      msg?.source !== 'sub2api-plugin-ui' || msg.bridge_token !== '${token}') return;
  window.requests.push(msg);
  let payload = { ok: true };
  switch (msg.type) {
    case 'config.load': payload.config = window.config; break;
    case 'config.save': {
      if (window.denial) {
        payload = { ok: false, error: window.denial };
        window.denial = '';
        break;
      }
      window.config = msg.config;
      window.saved.push(window.config);
      payload.config = window.config;
      break;
    }
    case 'config.test': payload.result = { success: true, message: '已保存的配置有效' }; break;
    case 'plugin.status': payload.result = { healthy: true, status_json: JSON.stringify(window.statusResponse) }; break;
    default: return;
  }
  frame.contentWindow.postMessage({ ...payload, source: 'sub2api-plugin-host', bridge_token: '${token}',
    request_id: msg.request_id, type: msg.type + '.result' }, '*');
});
</script>`;
}

const server = http.createServer((req, res) => {
  if (req.url === '/' || req.url === '/legacy') {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    res.end(hostFixture(req.url === '/legacy'));
    return;
  }
  const asset = req.url.startsWith(assetPath) ? req.url.slice(assetPath.length) : '';
  if (!['index.html', 'app.js', 'style.css', 'iq/app.js', 'iq/style.css', 'login/account-import.js',
    'login/app.js', 'login/style.css'].includes(asset)) {
    res.writeHead(404).end();
    return;
  }
  const contentType = { '.html': 'text/html', '.css': 'text/css', '.js': 'text/javascript' }[path.extname(asset)];
  res.writeHead(200, {
    'Content-Type': `${contentType}; charset=utf-8`,
    'Content-Security-Policy': csp,
    'X-Frame-Options': 'SAMEORIGIN',
    'Cross-Origin-Resource-Policy': 'cross-origin',
    'Referrer-Policy': 'no-referrer',
    'X-Content-Type-Options': 'nosniff',
    'Cache-Control': 'private, no-store',
  });
  res.end(fs.readFileSync(path.join(ui, asset)));
});

async function run() {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await chromium.launch({ headless: true });
  try {
    const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
    page.setDefaultTimeout(7000);
    const errors = [];
    page.on('pageerror', (error) => errors.push(error.message));
    page.on('console', (message) => {
      if (message.type() === 'error' && /Content Security Policy|Refused to/u.test(message.text())) errors.push(message.text());
    });
    await page.goto(origin);
    const frame = page.frameLocator('iframe');
    const iq = frame.locator('#module-iq');
    const login = frame.locator('#module-login');
    const iqTab = frame.getByRole('tab', { name: '智商检测', exact: true });
    const loginTab = frame.getByRole('tab', { name: '自动登录', exact: true });
    const saveIq = iq.locator('#save');
    const saveLogin = login.locator('#save');
    const select = (section, name) => section.getByRole('tab', { name, exact: true }).click();
    await page.waitForFunction(() => window.requests.filter((item) => item.type === 'config.load').length >= 2);
    assert.equal(await frame.locator('iframe').count(), 0);
    assert.equal(await iq.locator('#plugin-tabs').evaluate((node) => getComputedStyle(node).flexDirection), 'column');
    assert.equal(await saveIq.isVisible(), false);
    await select(iq, '定时设置');
    assert.equal(await iq.locator('#enabled').isChecked(), true);
    assert.equal(await iq.locator('#interval-minutes').inputValue(), '31');
    await iq.locator('#interval-minutes').fill('47');
    await iq.locator('#enabled').uncheck();
    await loginTab.click();
    await select(login, '账号状态');
    const status = login.locator('#account-status-rows');
    const directory = login.locator('#platform-directory-status');
    await status.getByText('offline@example.test', { exact: true }).waitFor();
    assert.match(await directory.innerText(), /4 个平台账号/);
    assert.match(await directory.innerText(), /2026\/12\/01 11:45/);
    assert.equal(await page.evaluate(() => Object.hasOwn(window.config.auto_login, 'login_accounts')), false);
    const offline = status.getByRole('row').filter({ hasText: 'offline@example.test' });
    assert.deepEqual((await offline.locator('td').allTextContents()).slice(1), [
      '需重新登录', '未导入', '未知', '未知', '未知', '—',
    ]);
    assert.equal(await status.getByRole('row').filter({ hasText: 'main@example.test' }).locator('td').nth(1).innerText(), '正常');
    assert.equal(await status.getByRole('row').filter({ hasText: 'paused@example.test' }).locator('td').nth(1).innerText(), '已停用或停调度');
    assert.equal(await status.getByRole('row').filter({ hasText: 'limited@example.test' }).locator('td').nth(1).innerText(), '受限');
    assert.equal(await saveLogin.isVisible(), false);
    if (process.env.UI_VERIFICATION_DIR) {
      fs.mkdirSync(process.env.UI_VERIFICATION_DIR, { recursive: true });
      await page.screenshot({ path: path.join(process.env.UI_VERIFICATION_DIR, 'platform-accounts-desktop.png') });
    }

    await page.evaluate((loginKey) => {
      const login = window.statusResponse.auto_login;
      login.platform_error = '管理 API HTTP 401 ' + loginKey;
      // An erroneous response cannot keep its previous rows or total visible.
    }, loginKey);
    await status.getByText(/平台账号读取失败/).waitFor();
    assert.equal(await directory.innerText(), '平台账号数未知');
    assert.equal(await status.getByText('offline@example.test', { exact: true }).count(), 0);
    assert.match(await status.innerText(), /HTTP 401 \[已隐藏\]/);
    await page.evaluate(() => {
      Object.assign(window.statusResponse.auto_login, { platform_error: '', platform_accounts: [],
        platform_total: null, platform_loading: true, platform_last_read: '' });
    });
    await status.getByText('正在读取平台账号', { exact: true }).waitFor();
    assert.equal(await directory.innerText(), '平台账号数未知');
    await page.evaluate((checkedAt) => {
      Object.assign(window.statusResponse.auto_login, { platform_total: 0, platform_loading: false, platform_last_read: checkedAt });
    }, checkedAt);
    await status.getByText('暂无 OpenAI OAuth 平台账号', { exact: true }).waitFor();
    assert.match(await directory.innerText(), /^0 个平台账号/);

    await select(login, '巡检设置');
    assert.equal(await login.locator('#enabled').isChecked(), false);
    assert.equal(await saveLogin.isVisible(), false);
    await login.locator('#enabled').check();
    await login.locator('#interval-seconds').fill('75');
    await select(login, '账号库');
    const accountLine = `new@example.test----fixture-password----${secret}|192.0.2.55:443:test-proxy:fixture-proxy-password`;
    await login.locator('#account-lines').fill(accountLine);
    await login.getByRole('button', { name: '预览导入' }).click();
    assert.match(await login.locator('#import-count').innerText(), /1 个账号/);
    await iqTab.click();
    assert.equal(await iq.locator('#interval-minutes').inputValue(), '47');
    await saveIq.click();
    await page.waitForFunction(() => window.saved.length === 1);
    assert.deepEqual(await page.evaluate(() => window.saved[0].auto_login), { enabled: false, admin_api_key: loginKey });
    assert.equal(await page.evaluate(() => window.saved[0].admin_api_key), key);
    await loginTab.click();
    assert.equal(await login.locator('#account-lines').inputValue(), accountLine);
    await select(login, '配置');
    assert.equal(await login.locator('#admin-api-key').inputValue(), '');
    await saveLogin.click();
    await page.waitForFunction(() => window.saved.length === 2);
    const saved = await page.evaluate(() => window.saved[1]);
    assert.equal(saved.enabled, false);
    assert.equal(saved.interval_minutes, 47);
    assert.equal(saved.admin_api_key, key);
    assert.equal(saved.auto_login.admin_api_key, loginKey);
    assert.equal(saved.auto_login.enabled, true);
    assert.equal(saved.auto_login.interval_seconds, 75);
    assert.equal(saved.auto_login.login_accounts[0].proxy.protocol, 'auto');
    assert.equal(Object.hasOwn(saved, '_module'), false);
    await login.getByRole('button', { name: '校验已保存配置' }).click();
    await login.getByText('已保存的配置有效', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => Object.hasOwn(window.requests.find((item) => item.type === 'config.test'), 'config')), false);
    const unsafeName = `<img src=x onerror="window.injected=1"> ${loginKey}`;
    await page.evaluate(({ platformAccounts, checkedAt, unsafeName }) => {
      Object.assign(window.statusResponse.auto_login, {
        platform_accounts: platformAccounts.map((entry) => entry.id === 9 ? { ...entry, name: unsafeName,
          login_available: true, login_issue: '' } : entry),
        platform_total: platformAccounts.length, platform_last_read: checkedAt,
        accounts: [
          { id: 9, email: 'paused@example.test', account_status: 'banned', status_source: 'upstream_error_code', checked_at: checkedAt },
          { id: 8, email: 'replaced@example.test', account_status: 'banned' },
          { id: 99, email: 'offline@example.test', account_status: 'banned' },
          { id: 11, email: 'only-profile@example.test', account_status: 'banned' },
        ],
      });
    }, { platformAccounts, checkedAt, unsafeName });
    await select(login, '账号状态');
    await status.getByText('已封禁').waitFor();
    assert.match(await status.innerText(), /Plus/);
    assert.match(await status.innerText(), /\[已隐藏\]/);
    assert.equal(await status.getByText('已封禁', { exact: true }).count(), 1);
    assert.equal(await status.getByText('only-profile@example.test', { exact: true }).count(), 0);
    assert.match(await status.getByRole('row').filter({ hasText: 'paused@example.test' }).innerText(), /已匹配/);
    assert.doesNotMatch(await status.innerText(), new RegExp(loginKey));
    assert.equal(await status.locator('img').count(), 0);
    assert.equal(await saveLogin.isVisible(), false);
    assert.equal(await iq.isVisible(), false);

    await select(login, '配置');
    const rejection = `<img src=x onerror="window.injected=1"> ${loginKey}`;
    await page.evaluate((value) => { window.denial = value; }, rejection);
    await saveLogin.click();
    await login.locator('#message.error').waitFor();
    const message = await login.locator('#message').innerText();
    assert.match(message, /\[已隐藏\]/);
    assert.equal(await login.locator('#message img').count(), 0);
    assert.equal(await page.evaluate(() => window.saved.length), 2);

    await page.setViewportSize({ width: 390, height: 750 });
    await iqTab.focus();
    await iqTab.press('ArrowRight');
    assert.equal(await loginTab.getAttribute('aria-selected'), 'true');
    assert.equal(await login.locator('#plugin-tabs').getAttribute('aria-orientation'), 'horizontal');
    assert.equal(await login.evaluate((node) => node.scrollWidth <= node.clientWidth + 1), true);
    await login.locator('#timeout-seconds').evaluate((node) => { node.closest('details').open = true; });
    await login.locator('#timeout-seconds').fill('95');
    await saveLogin.click();
    await page.waitForFunction(() => window.saved.length === 3);
    assert.equal(await page.evaluate(() => window.saved[2].auto_login.timeout_seconds), 95);
    assert.equal(await page.evaluate(() => window.saved[2].interval_minutes), 47);

    await page.goto(`${origin}/legacy`);
    await select(iq, '定时设置');
    await iq.locator('#interval-minutes').fill('52');
    await saveIq.click();
    await page.waitForFunction(() => window.saved.length === 1);
    assert.equal(await page.evaluate(() => window.saved[0].interval_minutes), 52);
    await loginTab.click();
    await select(login, '账号状态');
    await status.getByText('先在「配置」填写管理地址和密钥', { exact: true }).waitFor();
    await select(login, '巡检设置');
    assert.equal(await login.locator('#enabled').isChecked(), false);
    assert.deepEqual(errors, []);
    console.log('Combined UI PASS: host sandbox and CSP, read-only platform directory, loading/error/empty states, identity-safe profiles, independent saves, draft retention, mobile navigation.');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { console.error(error); process.exitCode = 1; }).finally(() => server.close());
