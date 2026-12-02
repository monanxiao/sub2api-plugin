'use strict';
const assert = require('node:assert/strict');

async function testWarehouseActions(browser, origin, errors, { collectBrowserErrors, screenshot, desktopOnly = false }) {
  const page = await browser.newPage({ viewport: { width: 1400, height: 800 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(`${origin}/login-accounts`);
    await page.evaluate(() => {
      const state = window.statusResponse.auto_login;
      state.platform_accounts = [
        { id: 10, email: 'warehouse-1@example.test', status: 'active', auth_status: 'normal', plan_type: 'free' },
        { id: 11, email: 'warehouse-2@example.test', status: 'active', auth_status: 'normal' },
      ];
      state.platform_total = 2;
      state.accounts = [{ id: 11, email: 'warehouse-2@example.test', account_status: 'banned' }];
    });
    const frame = page.frameLocator('iframe');
    const top = frame.locator('#modules');
    await top.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    const login = frame.locator('#module-login');
    const warehouse = login.locator('#warehouse-rows');
    const row = (number) => warehouse.locator('tr').filter({ hasText: `warehouse-${number}@example.test` });
    const field = (number, name) => row(number).locator(`[data-warehouse-field="${name}"]`);
    const action = (number, name) => row(number).locator(`[data-warehouse-action="${name}"]`);
    const feedback = login.locator('#warehouse-action-message');
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    await field(1, 'status').filter({ hasText: '正常' }).waitFor();
    assert.equal(await field(1, 'link').innerText(), '已关联');
    assert.equal(await field(2, 'status').innerText(), '封号');
    assert.equal(await field(3, 'link').innerText(), '未关联');
    assert.equal(await field(3, 'status').innerText(), '未知');
    assert.equal(await action(3, 'plan').isDisabled(), true);
    assert.equal(await action(3, 'usage').isDisabled(), true);
    assert.equal(await action(3, 'login').isEnabled(), true);
    assert.equal(await field(1, 'usage').innerText(), '未查询');
    await login.getByRole('tab', { name: '巡检设置', exact: true }).click();
    await login.locator('#interval-seconds').fill('90');
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    await action(1, 'plan').click();
    await feedback.filter({ hasText: '账号操作完成。' }).waitFor();
    await field(1, 'plan').filter({ hasText: 'plus' }).waitFor();
    assert.equal(await field(1, 'expiry').innerText(), '未知');
    let commands = await page.evaluate(() => window.saved);
    assert.equal(commands.length, 1);
    assert.equal(commands[0].auto_login.action_type, 'plan');
    assert.equal(commands[0].auto_login.action_email, 'warehouse-1@example.test');
    assert.equal(commands[0].auto_login.action_runtime_id, 'login-runtime-fixture');
    assert.notEqual(commands[0].auto_login.interval_seconds, 90, 'Row actions must use saved configuration');
    assert.equal(commands[0].manual_request_id || '', '');
    await action(1, 'usage').click();
    await field(1, 'usage').filter({ hasText: '5小时 25% · 7天 40%' }).waitFor();
    assert.equal(await field(1, 'plan').innerText(), 'plus');
    await page.evaluate(() => { window.failLoginAction = true; });
    await action(1, 'plan').click();
    await feedback.filter({ hasText: 'fixture 账号操作失败' }).waitFor();
    await page.evaluate(() => { window.failLoginAction = false; });
    await action(3, 'login').click();
    await field(3, 'link').filter({ hasText: '已关联' }).waitFor();
    assert.equal(await action(3, 'plan').isEnabled(), true);
    await page.evaluate(() => { window.holdLoginAction = true; });
    await action(1, 'usage').click();
    await feedback.filter({ hasText: '查询用量中' }).waitFor();
    assert.equal(await action(2, 'login').isDisabled(), true);
    const before = await page.evaluate(() => window.saved.length);
    await action(2, 'login').evaluate((button) => button.click());
    assert.equal(await page.evaluate(() => window.saved.length), before);
    await page.evaluate(() => {
      window.holdLoginAction = false;
      window.statusResponse.auto_login.running = false;
      window.statusResponse.auto_login.action_jobs.at(-1).status = 'done';
    });
    await login.getByRole('tab', { name: '平台账号', exact: true }).click();
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    await action(1, 'plan').waitFor({ state: 'visible' });
    await page.waitForFunction(() => window.statusResponse.auto_login.running === false);
    // Polling restores action availability after the completion snapshot.
    await action(1, 'plan').click();
    await feedback.filter({ hasText: '账号操作完成。' }).waitFor();
    const beforeChanged = await page.evaluate(() => window.saved.length);
    await page.evaluate(() => { window.config.auto_login.login_accounts[0].password = 'other-window-changed'; });
    await action(1, 'plan').click();
    await feedback.filter({ hasText: '账号资料或共用连接已变更' }).waitFor();
    assert.equal(await page.evaluate(() => window.saved.length), beforeChanged);
    assert.equal(await action(1, 'plan').isEnabled(), true, 'Rejected preflight must not leave row actions locked');
    await page.evaluate(() => { window.config.auto_login.login_accounts[0].password = 'warehouse-fixture-password'; });
    await page.evaluate(() => {
      window.statusResponse.auto_login.platform_accounts.push({ id: 900, email: 'warehouse-1@example.test', status: 'active', auth_status: 'normal' });
      window.statusResponse.auto_login.platform_total++;
    });
    await login.getByRole('tab', { name: '平台账号', exact: true }).click();
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    await field(1, 'link').filter({ hasText: '未关联' }).waitFor();
    assert.equal(await field(1, 'plan').innerText(), '未查询', 'Duplicate-email platform accounts must not borrow an old query result');
    assert.equal(await action(1, 'plan').isDisabled(), true);
    await page.evaluate(() => {
      window.statusResponse.auto_login.platform_accounts = window.statusResponse.auto_login.platform_accounts.filter((account) => account.id !== 900);
      window.statusResponse.auto_login.platform_total--;
    });
    await login.getByRole('tab', { name: '平台账号', exact: true }).click();
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    await screenshot(page, 'warehouse-status-actions-desktop.png');
    await top.getByRole('tab', { name: '配置', exact: true }).click();
    await frame.getByRole('button', { name: '保存配置', exact: true }).click();
    await frame.locator('#shared-message').filter({ hasText: '配置已保存。' }).waitFor();
    commands = await page.evaluate(() => window.saved);
    const saved = commands.at(-1);
    assert.equal(saved.auto_login.interval_seconds, 90);
    for (const key of ['action_request_id', 'action_runtime_id', 'action_email', 'action_type']) {
      assert.equal(Object.hasOwn(saved.auto_login, key), false, 'Ordinary saves must clear one-time account actions');
    }
    await top.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    await login.getByRole('tab', { name: '账号仓库', exact: true }).click();
    if (desktopOnly) return;
    await page.setViewportSize({ width: 390, height: 750 });
    await screenshot(page, 'warehouse-status-actions-mobile.png');
  } finally {
    await page.close();
  }
}

module.exports = { testWarehouseActions };
