'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { once } = require('node:events');
const { accountRows, testAccountTable, testAccountPagination } = require('./detect-accounts.cjs');
const root = path.resolve(__dirname, '../..');
process.env.PLAYWRIGHT_BROWSERS_PATH ||= path.join(root, '.tools/browsers');
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || path.join(root, 'login-worker/node_modules/playwright'));
const ui = path.resolve(process.argv[2] || path.join(root, 'ui'));
const token = 'fixture-parent-bridge';
const assetPath = '/api/v1/plugin-ui/fixture-assets/';
const csp = "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; navigate-to 'none'";
const key = 'fixture-restricted-key';
const loginKey = 'fixture-login-admin-key';
const replacementKey = 'fixture-new-shared-admin-key';
const commonHost = 'https://sub2api.example.test';
const replacementHost = 'https://sub2api-new.example.test';
const loginHost = 'https://sub2api-login.example.test';
const loginRunner = 'fixture-login-runner';
const secret = 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ';
const connectionFields = ['admin_base_url', 'admin_api_key'];
const iqConfig = {
  enabled: true, schedule_mode: 'interval', interval_minutes: 31,
  admin_base_url: commonHost, admin_api_key: key, runner_hostname: 'fixture-iq-runner',
};
const iqStatus = {
  host_ready: true, running: false, runtime_id: 'runtime-fixture', enabled: true,
  next_run: '2026-12-01T17:21:00Z',
  account_rows: accountRows, directory_total: accountRows.length,
  history: [{ account_id: 42, account_name: '测试账号', question: '巡检用例', passed: true }],
};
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

function hostFixture(scenario) {
  const stored = { ...iqConfig };
  if (scenario !== '/legacy') {
    stored.auto_login = {
      enabled: false, admin_base_url: scenario === '/conflict' ? loginHost : commonHost,
      admin_api_key: loginKey, runner_hostname: loginRunner,
    };
  }
  if (scenario === '/empty-key') {
    stored.enabled = false;
    stored.connection = { admin_base_url: replacementHost, admin_api_key: '', runner_hostname: '' };
  }
  const directory = scenario === '/' ? loginStatus : {
    ...loginStatus, platform_accounts: [], platform_total: null, platform_last_read: '',
  };
  return `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<style>body{margin:0}iframe{display:block;border:0;width:100%;height:640px}</style>
<iframe sandbox="allow-scripts" src="${assetPath}index.html#bridge_token=${token}"></iframe>
<script>
const frame = document.querySelector('iframe');
window.config = ${JSON.stringify(stored)};
window.saved = [];
window.requests = [];
window.denial = '';
window.statusResponse = ${JSON.stringify({ ...iqStatus, auto_login: directory }).replaceAll('<', '\\u003c')};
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
      if (msg.config.manual_request_id) {
        const jobId = 'manual-' + msg.config.manual_request_id;
        const running = window.holdManual === true;
        window.statusResponse.running = running;
        window.statusResponse.current_job_id = running ? jobId : '';
        window.statusResponse.manual_jobs = [{ job_id: jobId, status: running ? 'running' : 'done' }];
      }
      if (msg.config.clear_records_request_id) {
        window.statusResponse.history = [];
        window.statusResponse.last_clear_records_request_id = msg.config.clear_records_request_id;
        window.statusResponse.last_clear_records_kind = msg.config.clear_records_kind;
      }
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
  if (['/', '/legacy', '/conflict', '/empty-key'].includes(req.url)) {
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    res.end(hostFixture(req.url));
    return;
  }
  const asset = req.url.startsWith(assetPath) ? req.url.slice(assetPath.length) : '';
  if (!['index.html', 'app.js', 'style.css', 'iq/app.js', 'iq/style.css', 'login/account-import.js',
    'login/app.js', 'login/style.css', 'totp/totp.js', 'totp/app.js', 'totp/style.css'].includes(asset)) {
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

function assertSharedConnection(config, expected) {
  assert.deepEqual(config.connection, expected);
  for (const settings of [config, config.connection, config.auto_login])
    assert.equal(Object.hasOwn(settings, 'runner_hostname'), false, 'Removed execution selector was persisted');
  for (const field of connectionFields) {
    assert.equal(Object.hasOwn(config, field), false, `Unexpected top-level ${field}`);
    assert.equal(Object.hasOwn(config.auto_login, field), false, `Unexpected automatic-login ${field}`);
  }
}

async function savedConfig(page, count) {
  try {
    await page.waitForFunction((expected) => window.saved.length === expected, count);
  } catch (error) {
    const message = await page.frameLocator('iframe').locator('#shared-message').textContent({ timeout: 1000 });
    throw new Error(`Expected ${count} saved configurations. Shared configuration status: ${message}`, { cause: error });
  }
  return page.evaluate((index) => window.saved[index], count - 1);
}

async function screenshot(page, name) {
  if (!process.env.UI_VERIFICATION_DIR) return;
  fs.mkdirSync(process.env.UI_VERIFICATION_DIR, { recursive: true });
  await page.screenshot({ path: path.join(process.env.UI_VERIFICATION_DIR, name) });
}

function collectBrowserErrors(page, errors, totpOnly = false) {
  page.on('pageerror', (error) => {
    const stack = error.stack || error.message;
    if (totpOnly && new RegExp(`${assetPath}(iq|login)/`, 'u').test(stack)) return;
    errors.push(stack);
  });
  page.on('console', (message) => {
    if (message.type() === 'error' && /Content Security Policy|Refused to|Blocked form submission/u.test(message.text())) errors.push(message.text());
  });
}

async function testTotp(browser, origin, errors, totpOnly = false) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors, totpOnly);
  const requests = [];
  page.on('request', (request) => requests.push(request.url()));
  try {
    // RFC 6238 Appendix B SHA-1 vector uses the same seed as RFC 4226 Appendix D.
    await page.clock.setFixedTime(new Date(59_000));
    await page.goto(origin);
    const frame = page.frameLocator('iframe');
    const top = frame.locator('#modules');
    const tool = frame.locator('#module-totp');
    const input = tool.getByLabel('2FA密钥', { exact: true });
    const generate = tool.getByRole('button', { name: '生成验证码', exact: true });
    const copy = tool.getByRole('button', { name: '复制验证码', exact: true });
    const clear = tool.getByRole('button', { name: '清空', exact: true });
    const output = tool.locator('#totp-code');
    const remaining = tool.locator('#totp-remaining');
    const message = tool.locator('#totp-message');
    const expectCode = (code) => output.filter({ hasText: new RegExp(`^${code}$`) }).waitFor();
    const configTab = top.getByRole('tab', { name: '配置', exact: true });
    const totpTab = top.getByRole('tab', { name: '2FA工具', exact: true });
    const sharedAddress = frame.getByLabel('宿主管理地址', { exact: true });

    await configTab.click();
    await frame.locator('#shared-save:enabled').waitFor();
    await sharedAddress.fill(replacementHost);
    await totpTab.click();
    assert.equal(await input.getAttribute('type'), 'password');
    assert.equal(await copy.isDisabled(), true);
    await expectCode('------');
    const formattedSeed = secret.toLowerCase().match(/.{4}/g).join(' ');
    await input.fill(formattedSeed);
    await generate.click();
    await expectCode('287082');
    assert.match(await remaining.innerText(), /^1 秒.*6 位.*30 秒/u);
    await screenshot(page, 'totp-desktop.png');

    await page.clock.setFixedTime(new Date(60_000));
    await expectCode('359152');
    assert.match(await remaining.innerText(), /^30 秒/u);

    const invalidSeed = 'fixture-invalid-2fa!';
    await input.fill(invalidSeed);
    await expectCode('------');
    assert.equal(await copy.isDisabled(), true);
    await generate.click();
    assert.equal(await input.getAttribute('aria-invalid'), 'true');
    assert.ok((await message.innerText()).trim());
    assert.equal((await message.innerText()).includes(invalidSeed), false);

    for (const unsupported of [
      `otpauth://hotp/Fixture?secret=${secret}&counter=1`,
      `otpauth://totp/Fixture?secret=${secret}&algorithm=SHA256`,
    ]) {
      await input.fill(unsupported);
      await generate.click();
      assert.equal(await input.getAttribute('aria-invalid'), 'true');
      await expectCode('------');
      assert.equal(await copy.isDisabled(), true);
    }

    await page.clock.setFixedTime(new Date(119_000));
    const uri = `otpauth://totp/Fixture?secret=${secret}&issuer=Fixture&digits=8&period=60&algorithm=SHA1`;
    await input.fill(uri);
    await input.press('Enter');
    await expectCode('94287082');
    assert.match(await remaining.innerText(), /^1 秒.*8 位.*60 秒/u);
    assert.equal(await input.getAttribute('aria-invalid'), null);

    // Fail the Clipboard API after this code expires. The fallback must select the current code.
    await tool.evaluate((element) => {
      Object.defineProperty(navigator, 'clipboard', {
        configurable: true,
        value: { writeText: (value) => new Promise((resolve, reject) => {
          window.attemptedFixtureCode = value;
          window.rejectClipboard = () => reject(new Error('Fixture denies Clipboard API'));
        }) },
      });
      document.execCommand = (command) => {
        const field = element.shadowRoot.activeElement;
        if (command !== 'copy' || !(field instanceof HTMLTextAreaElement) ||
            field.selectionStart !== 0 || field.selectionEnd !== field.value.length) return false;
        window.copiedFixtureCode = field.value;
        return true;
      };
    });
    await copy.click();
    assert.equal(await tool.evaluate(() => window.attemptedFixtureCode), '94287082');
    await page.clock.setFixedTime(new Date(120_000));
    await tool.evaluate(() => window.rejectClipboard());
    await message.filter({ hasText: '验证码已复制' }).waitFor();
    assert.equal(await tool.evaluate(() => window.copiedFixtureCode), '37359152');
    assert.equal(await tool.locator('textarea').count(), 0);

    await page.setViewportSize({ width: 320, height: 750 });
    for (const element of [top, tool, tool.locator('.totp-page')]) {
      assert.equal(await element.evaluate((node) => node.scrollWidth <= node.clientWidth + 1), true);
    }
    await screenshot(page, 'totp-mobile.png');

    await tool.getByRole('button', { name: '显示密钥', exact: true }).click();
    assert.equal(await input.getAttribute('type'), 'text');
    await tool.getByRole('button', { name: '隐藏密钥', exact: true }).click();
    assert.equal(await input.getAttribute('type'), 'password');
    await tool.getByRole('button', { name: '显示密钥', exact: true }).click();
    await clear.click();
    assert.equal(await input.inputValue(), '');
    assert.equal(await input.getAttribute('type'), 'password');
    await expectCode('------');
    assert.equal(await copy.isDisabled(), true);
    await configTab.click();
    assert.equal(await sharedAddress.inputValue(), replacementHost);

    const bridge = await page.evaluate(() => ({ requests: window.requests, saves: window.saved.length }));
    assert.equal(bridge.saves, 0);
    assert.equal(bridge.requests.some((entry) => entry.type === 'config.save'), false);
    const bridgeText = JSON.stringify(bridge.requests);
    for (const inputValue of [secret, formattedSeed, invalidSeed]) {
      assert.equal(bridgeText.includes(inputValue), false, '2FA data reached the host bridge');
      assert.equal(requests.some((request) => decodeURIComponent(request).includes(inputValue)), false,
        '2FA data appeared in a request URL');
    }
    assert.equal(requests.every((request) => request === origin + '/' || request.startsWith(origin + assetPath)), true);

    await totpTab.click();
    await page.clock.setFixedTime(new Date(59_000));
    await input.fill(secret);
    await generate.click();
    await expectCode('287082');
    await tool.getByRole('button', { name: '显示密钥', exact: true }).click();
    await tool.evaluate(() => {
      window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }));
      window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }));
    });
    assert.equal(await input.inputValue(), '');
    assert.equal(await input.getAttribute('type'), 'password');
    await expectCode('------');
    assert.equal(await copy.isDisabled(), true);
    await input.fill(secret);
    await generate.click();
    await expectCode('287082');
    await page.clock.setFixedTime(new Date(60_000));
    await expectCode('359152');
  } finally {
    await page.close();
  }
}

async function run() {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await chromium.launch({ headless: true });
  try {
    const errors = [];
    if (process.env.TOTP_ONLY === '1') {
      await testTotp(browser, origin, errors, true);
      assert.deepEqual(errors, []);
      console.log('2FA UI PASS: local generation, code rollover, sandboxed copy fallback, input clearing and page restoration.');
      return;
    }
    const accountTestHelpers = { collectBrowserErrors, savedConfig, screenshot };
    await testAccountTable(browser, origin, errors, accountTestHelpers);
    await testAccountPagination(browser, origin, errors, accountTestHelpers);
    if (process.env.DETECT_ACCOUNTS_ONLY === '1') {
      assert.deepEqual(errors, []);
      console.log('Detection account table PASS: row states, disabled actions, quiet completion, page navigation, page size, refresh clamping, one/all targeting, mobile layout and empty states.');
      return;
    }
    const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
    page.setDefaultTimeout(7000);
    collectBrowserErrors(page, errors);
    await page.goto(origin);
    const frame = page.frameLocator('iframe');
    const iq = frame.locator('#module-iq');
    const login = frame.locator('#module-login');
    const top = frame.locator('#modules');
    const iqTab = top.getByRole('tab', { name: '智商检测', exact: true });
    const loginTab = top.getByRole('tab', { name: '掉线巡检', exact: true });
    const totpTab = top.getByRole('tab', { name: '2FA工具', exact: true });
    const configTab = top.getByRole('tab', { name: '配置', exact: true });
    const shared = frame.locator(`#${await configTab.getAttribute('aria-controls')}`);
    const address = shared.getByLabel('宿主管理地址', { exact: true });
    const password = shared.locator('input[type=password]');
    const clearKey = shared.getByRole('checkbox', { name: /清除.*密钥/ });
    const save = shared.getByRole('button', { name: '保存配置', exact: true });
    const verify = shared.getByRole('button', { name: '校验已保存配置', exact: true });
    const select = (section, name) => section.getByRole('tab', { name, exact: true }).click();
    const status = login.locator('#account-status-rows');
    const directory = login.locator('#platform-directory-status');
    const iqSwitch = iq.locator('#enabled');
    const iqInterval = iq.locator('#interval-minutes');
    const loginSwitch = login.locator('#enabled');
    const loginInterval = login.locator('#interval-seconds');
    const accountInput = login.locator('#account-lines');
    const firstConnection = { admin_base_url: commonHost, admin_api_key: loginKey };
    const replacementConnection = { admin_base_url: replacementHost, admin_api_key: replacementKey };

    assert.deepEqual((await top.getByRole('tab').allTextContents()).map((value) => value.trim()), ['智商检测', '掉线巡检', '2FA工具', '配置']);
    assert.equal(await frame.locator('iframe').count(), 0);
    assert.equal(await frame.locator('[name="runner_hostname"], #shared-runner-hostname, #hostname-panel, #runtime-hostname, #hostname').count(), 0);
    for (const module of [iq, login]) {
      assert.equal(await module.getByRole('tab', { name: '配置', exact: true, includeHidden: true }).count(), 0);
      assert.equal(await module.getByRole('button', { name: '保存配置', exact: true, includeHidden: true }).count(), 0);
      assert.equal(await module.getByRole('button', { name: '校验已保存配置', exact: true, includeHidden: true }).count(), 0);
    }
    await configTab.click();
    assert.equal(await frame.getByLabel('宿主管理地址', { exact: true }).count(), 1);
    assert.equal(await shared.locator('input[type=password]').count(), 1);
    await shared.locator('input[type=password]:enabled').waitFor();
    assert.equal(await address.inputValue(), commonHost);
    assert.equal(await password.inputValue(), '');
    assert.equal(await page.evaluate(() => window.saved.length), 0);
    await screenshot(page, 'shared-config-desktop.png');

    await iqTab.click();
    assert.equal(await iq.locator('#plugin-tabs').evaluate((node) => getComputedStyle(node).flexDirection), 'column');
    await select(iq, '定时设置');
    assert.equal(await iqSwitch.isChecked(), true, errors.join('\n'));
    assert.equal(await iqInterval.inputValue(), '31');
    await iqInterval.fill('47');
    await iqSwitch.uncheck();
    await loginTab.click();
    await select(login, '账号状态');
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
    await screenshot(page, 'platform-accounts-desktop.png');

    await page.evaluate((savedKey) => {
      window.statusResponse.auto_login.platform_error = '管理 API HTTP 401 ' + savedKey;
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
    await page.evaluate((lastRead) => {
      Object.assign(window.statusResponse.auto_login, { platform_total: 0, platform_loading: false, platform_last_read: lastRead });
    }, checkedAt);
    await status.getByText('暂无 OpenAI OAuth 平台账号', { exact: true }).waitFor();
    assert.match(await directory.innerText(), /^0 个平台账号/);

    await select(login, '巡检设置');
    assert.equal(await loginSwitch.isChecked(), false);
    await loginSwitch.check();
    await loginInterval.fill('75');
    await select(login, '账号库');
    const accountLine = `new@example.test----fixture-password----${secret}|192.0.2.55:443:test-proxy:fixture-proxy-password`;
    await accountInput.fill(accountLine);
    await login.getByRole('button', { name: '预览导入' }).click();
    assert.match(await login.locator('#import-count').innerText(), /1 个账号/);
    await totpTab.click();
    await frame.getByLabel('2FA密钥', { exact: true }).waitFor();
    await iqTab.click();
    assert.equal(await iqInterval.inputValue(), '47');
    await loginTab.click();
    assert.equal(await accountInput.inputValue(), accountLine);
    await configTab.click();
    await save.click();
    const firstSave = await savedConfig(page, 1);
    assertSharedConnection(firstSave, firstConnection);
    assert.equal(firstSave.enabled, false);
    assert.equal(firstSave.interval_minutes, 47);
    assert.equal(firstSave.auto_login.enabled, true);
    assert.equal(firstSave.auto_login.interval_seconds, 75);
    assert.equal(firstSave.auto_login.login_accounts[0].email, 'new@example.test');
    assert.equal(firstSave.auto_login.login_accounts[0].proxy.protocol, 'auto');
    assert.equal(await password.inputValue(), '');
    await verify.click();
    await shared.getByText('已保存的配置有效', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => Object.hasOwn(window.requests.find((item) => item.type === 'config.test'), 'config')), false);
    assert.equal(await page.evaluate(() => window.saved.length), 1);

    await page.evaluate(({ platformAccounts, checkedAt, loginKey }) => {
      Object.assign(window.statusResponse.auto_login, {
        platform_accounts: platformAccounts.map((entry) => entry.id === 9 ? { ...entry,
          name: '<img alt="fixture"> ' + loginKey, login_available: true, login_issue: '' } : entry),
        platform_total: platformAccounts.length, platform_last_read: checkedAt,
        accounts: [
          { id: 9, email: 'paused@example.test', account_status: 'banned', status_source: 'upstream_error_code', checked_at: checkedAt },
          { id: 8, email: 'replaced@example.test', account_status: 'banned' },
          { id: 99, email: 'offline@example.test', account_status: 'banned' },
          { id: 11, email: 'only-profile@example.test', account_status: 'banned' },
        ],
      });
    }, { platformAccounts, checkedAt, loginKey });
    await loginTab.click();
    await select(login, '账号状态');
    await status.getByText('已封禁', { exact: true }).waitFor();
    assert.match(await status.innerText(), /Plus/);
    assert.match(await status.innerText(), /\[已隐藏\]/);
    assert.equal(await status.getByText('已封禁', { exact: true }).count(), 1);
    assert.equal(await status.getByText('only-profile@example.test', { exact: true }).count(), 0);
    assert.match(await status.getByRole('row').filter({ hasText: 'paused@example.test' }).innerText(), /已匹配/);
    assert.equal(await status.locator('img').count(), 0);

    await select(login, '巡检设置');
    await loginInterval.fill('95');
    await iqTab.click();
    await select(iq, '定时设置');
    await iqInterval.fill('52');
    await iqSwitch.check();
    await configTab.click();
    await address.fill(replacementHost);
    await password.fill(replacementKey);
    await iqTab.click();
    await select(iq, '检测');
    await iq.getByRole('button', { name: '全部检测', exact: true }).click();
    const manual = await savedConfig(page, 2);
    assertSharedConnection(manual, firstConnection);
    assert.ok(manual.manual_request_id);
    assert.equal(manual.manual_runtime_id, 'runtime-fixture');
    assert.deepEqual(manual.manual_account_ids, []);
    assert.equal(manual.interval_minutes, 47);
    assert.equal(manual.enabled, false);
    assert.equal(manual.auto_login.interval_seconds, 75);
    await iq.locator('#run-now-all:enabled').waitFor();
    assert.equal(await iq.locator('#run-now-message').textContent(), '');
    await select(iq, '检测记录');
    await iq.getByRole('button', { name: '清空巡检历史', exact: true }).click();
    await iq.getByRole('button', { name: '确认清空', exact: true }).click();
    const clear = await savedConfig(page, 3);
    assertSharedConnection(clear, firstConnection);
    assert.ok(clear.clear_records_request_id);
    assert.equal(clear.clear_records_kind, 'history');
    assert.equal(clear.interval_minutes, 47);
    assert.equal(clear.auto_login.interval_seconds, 75);
    await iq.getByText('巡检历史已清空。', { exact: true }).waitFor();

    await page.setViewportSize({ width: 390, height: 750 });
    await iqTab.focus();
    await iqTab.press('ArrowRight');
    assert.equal(await loginTab.getAttribute('aria-selected'), 'true');
    assert.equal(await login.locator('#plugin-tabs').getAttribute('aria-orientation'), 'horizontal');
    await loginTab.press('ArrowRight');
    assert.equal(await totpTab.getAttribute('aria-selected'), 'true');
    await totpTab.press('ArrowRight');
    assert.equal(await configTab.getAttribute('aria-selected'), 'true');
    assert.equal(await shared.evaluate((node) => node.scrollWidth <= node.clientWidth + 1), true);
    assert.equal(await address.inputValue(), replacementHost);
    assert.equal(await password.inputValue(), replacementKey);
    await save.click();
    const replacement = await savedConfig(page, 4);
    assertSharedConnection(replacement, replacementConnection);
    assert.equal(replacement.enabled, true);
    assert.equal(replacement.auto_login.enabled, true);
    assert.equal(replacement.interval_minutes, 52);
    assert.equal(replacement.auto_login.interval_seconds, 95);
    assert.equal(replacement.manual_request_id || '', '');
    assert.equal(replacement.clear_records_request_id || '', '');
    assert.equal(await password.inputValue(), '');
    await screenshot(page, 'shared-config-mobile.png');

    const display = '<img alt="fixture"> ' + replacementKey;
    await page.evaluate((line) => {
      window.statusResponse.last_error = line;
      window.statusResponse.auto_login.platform_error = line;
      window.denial = line;
    }, display);
    await save.click();
    await shared.getByText(/\[已隐藏\]/).waitFor();
    assert.equal(await shared.locator('img').count(), 0);
    assert.equal(await page.evaluate(() => window.saved.length), 4);
    await iqTab.click();
    await select(iq, '检测');
    await iq.locator('#refresh-status').click();
    await iq.getByText(/\[已隐藏\]/).waitFor();
    await select(iq, '定时设置');
    await iqSwitch.uncheck();
    await loginTab.click();
    await select(login, '账号状态');
    await status.getByText(/平台账号读取失败.*\[已隐藏\]/).waitFor();
    await select(login, '巡检设置');
    await loginSwitch.uncheck();
    await configTab.click();
    await clearKey.check();
    await save.click();
    const cleared = await savedConfig(page, 5);
    assertSharedConnection(cleared, { ...replacementConnection, admin_api_key: '' });
    assert.equal(cleared.enabled, false);
    assert.equal(cleared.auto_login.enabled, false);
    assert.equal(cleared.auto_login.login_accounts[0].email, 'new@example.test');

    await page.goto(`${origin}/legacy`);
    await select(iq, '定时设置');
    await iqInterval.fill('58');
    await configTab.click();
    await save.click();
    const legacy = await savedConfig(page, 1);
    assertSharedConnection(legacy, { admin_base_url: commonHost, admin_api_key: key });
    assert.equal(legacy.interval_minutes, 58);
    assert.equal(legacy.auto_login.enabled, false);

    await page.goto(`${origin}/conflict`);
    await configTab.click();
    const migration = shared.locator('#shared-migration-source');
    await migration.waitFor();
    assert.equal(await migration.inputValue(), '');
    assert.equal(await page.evaluate(() => window.saved.length), 0);
    await migration.selectOption('login');
    assert.equal(await address.inputValue(), loginHost);
    assert.equal(await password.inputValue(), '');
    await save.click();
    const confirmed = await savedConfig(page, 1);
    assertSharedConnection(confirmed, { admin_base_url: loginHost, admin_api_key: loginKey });
    assert.equal(confirmed.interval_minutes, 31);

    await page.goto(`${origin}/empty-key`);
    await loginTab.click();
    await select(login, '账号状态');
    await status.getByText(/在顶部.*配置.*填写.*管理地址.*密钥/).waitFor();
    await configTab.click();
    assert.equal(await address.inputValue(), replacementHost);
    assert.equal(await password.inputValue(), '');
    await save.click();
    const emptyKey = await savedConfig(page, 1);
    assertSharedConnection(emptyKey, { admin_base_url: replacementHost, admin_api_key: '' });
    await testTotp(browser, origin, errors);
    assert.deepEqual(errors, []);
    console.log('Combined UI PASS: host sandbox and CSP, single shared connection and save, legacy key migration, cleared key, independent command snapshots, platform profiles, detection account table and commands, draft retention, mobile navigation, local 2FA generation and rollover, copy fallback, invalid input and clearing.');
  } finally {
    await browser.close();
  }
}

run().catch((error) => { console.error(error); process.exitCode = 1; }).finally(() => server.close());
