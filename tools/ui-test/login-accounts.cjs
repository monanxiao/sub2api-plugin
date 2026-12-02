'use strict';

const assert = require('node:assert/strict');
const { parseBatch } = require('../../ui/login/account-import.js');

const fixtureSecret = 'GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ';
const fixturePassword = 'warehouse-fixture-password';
const proxyUsername = 'warehouse-fixture-user';
const proxyPassword = 'warehouse-fixture-proxy-password';
const proxyHost = '192.0.2.55';
const warehouseEmail = (index) => `warehouse-${index + 1}@example.test`;
const platformEmail = (index) => `platform-${index + 1}@example.test`;
const sharedEmail = 'duplicate-platform@example.test';
const directLine = (email) => `${email}----${fixturePassword}----${fixtureSecret}`;
const importLine = (email) => `${directLine(email)}|${proxyHost}:443:${proxyUsername}:${proxyPassword}`;
const accountTotal = 62;
const warehouseFixture = Array.from({ length: accountTotal }, (_, index) => ({
  email: warehouseEmail(index), password: fixturePassword, totp_secret: fixtureSecret,
  proxy: { protocol: 'http', host: proxyHost, port: 80, username: proxyUsername, password: proxyPassword },
}));
warehouseFixture[1].proxy = {
  protocol: 'socks5h', host: '2001:db8::55', port: 1080, username: 'fixture:user', password: 'fixture@proxy|pass#word',
};
warehouseFixture[50].imported_at = '2026-12-01T04:00:01Z';
const platformRows = Array.from({ length: accountTotal }, (_, index) => ({
  id: index + 1, email: index === 1 || index === 21 ? sharedEmail : platformEmail(index),
  status: 'active', auth_status: 'normal', login_available: false, login_issue: 'credentials_missing',
}));
const platformFixture = {
  platform_accounts: platformRows, platform_total: platformRows.length,
  accounts: [{ email: sharedEmail, account_status: 'banned' }],
};

async function testWarehouseCopy(page, login, warehouse, pager) {
  const row = (index) => warehouse.getByRole('row').filter({ hasText: warehouseEmail(index) });
  const button = (index, action) => row(index).locator('[data-warehouse-action="' + action + '"]');
  const copyBatch = login.locator('#copy-warehouse');
  const selectPage = login.locator('#warehouse-select-page');
  const selectAll = login.locator('#select-warehouse-all');
  const selection = login.locator('#warehouse-selection-count');
  const feedback = login.locator('#warehouse-copy-message');
  const expectedProxy = 'socks5h://fixture%3Auser:fixture%40proxy%7Cpass%23word@[2001:db8::55]:1080';
  const expectedLine = [warehouseEmail(1), fixturePassword, fixtureSecret].join('----') + '|' + expectedProxy;
  const credentials = ['password', 'totp', 'proxy'];
  const assertMasked = async () => {
    const cells = await warehouse.locator('[data-credential]').allTextContents();
    assert.equal(cells.length, 60);
    assert.ok(cells.every((value) => value === '••••••'));
    const html = await warehouse.evaluate((element) => element.outerHTML);
    for (const secret of [fixturePassword, fixtureSecret, proxyUsername, proxyPassword, expectedProxy]) {
      assert.equal(html.includes(secret), false, 'Masked credentials must be absent from the table DOM');
    }
  };
  const headers = await login.getByRole('region', { name: '账号仓库列表' }).getByRole('columnheader').allTextContents();
  assert.deepEqual(headers.slice(1).map((label) => label.trim()), ['账号', '密码', '2FA', '代理地址', '账号状态', '关联状态', '套餐', '到期', '用量', '导入时间', '操作']);
  assert.equal(await copyBatch.isDisabled(), true);
  await assertMasked();

  await login.evaluate((module) => {
    const fixture = { fallback: false, denied: false, value: '' };
    window.warehouseClipboardFixture = fixture;
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async (value) => {
        if (fixture.fallback || fixture.denied) throw new Error('Fixture denies Clipboard API');
        fixture.value = value;
      } },
    });
    document.execCommand = (command) => {
      const field = module.shadowRoot.activeElement;
      if (fixture.denied || command !== 'copy' || !(field instanceof HTMLTextAreaElement) ||
          field.selectionStart !== 0 || field.selectionEnd !== field.value.length) return false;
      fixture.value = field.value;
      return true;
    };
  });
  const copied = () => login.evaluate(() => window.warehouseClipboardFixture.value);
  await button(1, 'copy').click();
  await feedback.filter({ hasText: '已复制 1 个账号' }).waitFor();
  assert.equal(await copied(), expectedLine);
  assert.deepEqual(parseBatch(await copied()), [warehouseFixture[1]]);
  await assertMasked();
  await button(1, 'reveal').click();
  for (const [index, value] of [fixturePassword, fixtureSecret, expectedProxy].entries()) {
    assert.equal(await row(1).locator('[data-credential="' + credentials[index] + '"]').textContent(), value);
  }
  await button(1, 'reveal').click();
  await assertMasked();
  await button(1, 'reveal').click();
  await pager.next.click();
  await row(20).locator('[data-select-account]').check();
  await pager.prev.click();
  await assertMasked();
  await row(0).locator('[data-select-account]').check();
  assert.match(await selection.innerText(), /已选 2 个账号/u);
  assert.equal(await selectPage.evaluate((checkbox) => checkbox.indeterminate), true);
  await copyBatch.click();
  await feedback.filter({ hasText: '已复制 2 个账号' }).waitFor();
  assert.deepEqual(parseBatch(await copied()), [warehouseFixture[0], warehouseFixture[20]]);
  await selectPage.check();
  assert.match(await selection.innerText(), /已选 21 个账号/u);
  await selectPage.uncheck();
  assert.match(await selection.innerText(), /已选 1 个账号/u);
  await selectAll.click();
  await copyBatch.click();
  await feedback.filter({ hasText: '已复制 62 个账号' }).waitFor();
  assert.deepEqual(parseBatch(await copied()), warehouseFixture.map(({ imported_at, ...account }) => account));
  await selectAll.click();
  assert.equal(await copyBatch.isDisabled(), true);

  await login.evaluate(() => { window.warehouseClipboardFixture.fallback = true; });
  await button(1, 'copy').click();
  await feedback.filter({ hasText: '已复制 1 个账号' }).waitFor();
  assert.equal(await copied(), expectedLine);
  assert.equal(await login.locator('textarea').count(), 1);
  assert.equal(await button(1, 'copy').evaluate((control) => control.getRootNode().activeElement === control), true);
  await login.evaluate(() => { window.warehouseClipboardFixture.denied = true; });
  await button(1, 'copy').click();
  await feedback.filter({ hasText: '复制失败' }).waitFor();
  assert.equal(await login.locator('textarea').count(), 1);
  assert.equal(await page.evaluate((password) => JSON.stringify(window.requests).includes(password), fixturePassword), false);
  await assertMasked();
  await login.evaluate(() => {
    window.warehouseClipboardFixture.fallback = false;
    window.warehouseClipboardFixture.denied = false;
  });
}

async function testLoginAccounts(browser, origin, errors, { collectBrowserErrors, savedConfig, screenshot }) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(`${origin}/login-accounts`);
    const frame = page.frameLocator('iframe');
    const login = frame.locator('#module-login');
    const tab = (name) => login.getByRole('tab', { name, exact: true });
    const warehouseTab = tab('账号仓库');
    const platformTab = tab('平台账号');
    const warehouse = login.locator('#warehouse-rows');
    const platform = login.locator('#account-status-rows');
    const openImport = login.getByRole('button', { name: '导入', exact: true });
    const dialog = login.getByRole('dialog', { name: '导入', exact: true });
    const editor = login.locator('#account-lines');
    const confirm = dialog.getByRole('button', { name: '确认导入', exact: true });
    const importMessage = dialog.locator('#import-message');
    const assertDialogFillsViewport = async (layout) => {
      const { left, top, right, bottom, viewportWidth, viewportHeight } = await dialog.evaluate((element) => {
        const { left, top, right, bottom } = element.getBoundingClientRect();
        return { left, top, right, bottom, viewportWidth: window.innerWidth, viewportHeight: window.innerHeight };
      });
      assert.ok(Math.abs(left) <= 1 && Math.abs(top) <= 1, `Import dialog should start at the viewport origin on ${layout}`);
      assert.ok(Math.abs(right - viewportWidth) <= 1 && Math.abs(bottom - viewportHeight) <= 1,
        `Import dialog should fill the viewport on ${layout}`);
    };
    const pager = (name) => ({
      size: login.locator(`#${name}-page-size`),
      prev: login.locator(`#${name}-prev`),
      next: login.locator(`#${name}-next`),
      status: login.locator(`#${name}-page-status`),
    });
    const warehousePager = pager('warehouse');
    const platformPager = pager('platform');
    const cell = (table, name) => table.getByText(name, { exact: true });
    const importTime = (email) => warehouse.locator('tr').filter({ hasText: email }).locator('[data-imported-at]');
    const updatePlatform = async (snapshot) => {
      await page.evaluate((state) => Object.assign(window.statusResponse.auto_login, state), snapshot);
      await platformTab.click();
    };

    await frame.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    await warehouseTab.click();
    await cell(warehouse, warehouseEmail(0)).waitFor();
    assert.equal(await warehouse.getByRole('row').count(), 20);
    assert.equal(await importTime(warehouseEmail(0)).textContent(), '—');
    await testWarehouseCopy(page, login, warehouse, warehousePager);
    assert.equal(await editor.isVisible(), false);
    assert.deepEqual(await warehousePager.size.locator('option').evaluateAll((options) => options.map((option) => option.value)), ['20', '50', '100']);
    await warehousePager.next.click();
    await cell(warehouse, warehouseEmail(20)).waitFor();
    assert.match(await warehousePager.status.innerText(), /第 2 \/ 4 页/);
    await warehousePager.size.selectOption('50');
    await cell(warehouse, warehouseEmail(0)).waitFor();
    assert.equal(await warehouse.getByRole('row').count(), 50);
    await warehousePager.next.click();
    await cell(warehouse, warehouseEmail(50)).waitFor();
    assert.equal(await warehouse.getByRole('row').count(), 12);
    assert.equal(await importTime(warehouseEmail(50)).textContent(), '2026/12/01 12:00:01');
    assert.equal(await importTime(warehouseEmail(51)).textContent(), '—');
    assert.equal(await warehousePager.next.isDisabled(), true);

    await platformTab.click();
    await cell(platform, platformEmail(0)).waitFor();
    assert.equal(await platform.getByRole('row').count(), 20);
    assert.deepEqual(await platformPager.size.locator('option').evaluateAll((options) => options.map((option) => option.value)), ['20', '50', '100']);
    await platformPager.next.click();
    await cell(platform, sharedEmail).waitFor();
    assert.equal(await platform.getByText('已封禁', { exact: true }).count(), 0,
      'Email-only profile must not map to an account duplicated on another page');
    await platformPager.size.selectOption('100');
    await cell(platform, platformEmail(accountTotal - 1)).waitFor();
    assert.equal(await platform.getByRole('row').count(), accountTotal);
    assert.equal(await platformPager.next.isDisabled(), true);
    await warehouseTab.click();
    assert.equal(await warehousePager.size.inputValue(), '50');
    assert.match(await warehousePager.status.innerText(), /第 2 \/ 2 页/);
    await platformTab.click();
    assert.equal(await platformPager.size.inputValue(), '100');
    await platformPager.size.selectOption('20');
    await platformPager.next.click();
    const refreshedRows = platformRows.map((row) => row.id === 21 ? { ...row, plan_type: '刷新后的套餐' } : row);
    await updatePlatform({ platform_accounts: refreshedRows, platform_loading: true });
    await cell(platform, '刷新后的套餐').waitFor();
    assert.match(await platformPager.status.innerText(), /第 2 \/ 4 页/);
    assert.equal(await platformPager.next.isEnabled(), true);
    await updatePlatform({ platform_accounts: refreshedRows.slice(0, 5), platform_total: 5, platform_loading: false });
    await cell(platform, platformEmail(0)).waitFor();
    assert.equal(await platform.getByRole('row').count(), 5);
    assert.match(await platformPager.status.innerText(), /第 1 \/ 1 页/);
    for (const [state, text] of [
      [{ platform_accounts: [], platform_total: null, platform_loading: true }, '正在读取平台账号'],
      [{ platform_loading: false, platform_total: 0 }, '暂无 OpenAI OAuth 平台账号'],
      [{ platform_error: '分页测试读取失败' }, '平台账号读取失败，分页测试读取失败'],
    ]) {
      await updatePlatform(state);
      await cell(platform, text).waitFor();
      assert.equal(await platformPager.status.innerText(), state.platform_total === 0 && !state.platform_error ? '第 1 / 1 页 · 共 0 条' : '条数未知');
      for (const control of [platformPager.size, platformPager.prev, platformPager.next]) {
        assert.equal(await control.isDisabled(), true);
      }
    }

    await warehouseTab.click();
    await openImport.click();
    await dialog.waitFor();
    await assertDialogFillsViewport('desktop');
    assert.equal(await dialog.getByRole('button', { name: '预览导入', exact: true }).count(), 0);
    assert.equal(await dialog.locator('#import-preview, #import-preview-area').count(), 0);
    assert.equal(await editor.evaluate((field) => field.getRootNode().activeElement === field), true);
    assert.equal(await confirm.isDisabled(), true);
    await editor.fill(' \n ');
    assert.equal(await confirm.isDisabled(), true);
    assert.match(await login.locator('#import-count').innerText(), /已保存 62 个账号/u);
    await screenshot(page, 'login-import-desktop.png');

    await page.setViewportSize({ width: 390, height: 750 });
    await assertDialogFillsViewport('mobile');
    const invalidBatch = `${directLine('rejected@example.test')}\n${directLine('invalid-proxy@example.test')}|192.0.2.55:443`;
    await editor.fill(invalidBatch);
    await confirm.click();
    await importMessage.filter({ hasText: /第 2 行.*代理/u }).waitFor();
    assert.equal(await dialog.isVisible(), true);
    assert.equal(await confirm.isEnabled(), true);
    assert.equal(await editor.inputValue(), invalidBatch);
    assert.equal(await cell(warehouse, 'rejected@example.test').count(), 0);
    assert.match(await login.locator('#import-count').innerText(), /已保存 62 个账号/u);
    await editor.fill(importLine('changed@example.test'));
    await screenshot(page, 'login-import-mobile.png');
    await editor.press('Escape');
    await dialog.waitFor({ state: 'hidden' });
    assert.equal(await openImport.evaluate((button) => button.getRootNode().activeElement === button), true);
    assert.equal(await editor.inputValue(), '');
    assert.equal(await cell(warehouse, 'changed@example.test').count(), 0);
    assert.match(await login.locator('#import-count').innerText(), /已保存 62 个账号/u);
    assert.equal(await page.evaluate(() => window.saved.length), 0);

    const confirmedAt = '2026-12-02T04:34:56.789Z';
    await page.clock.setFixedTime(new Date('2026-12-02T04:34:55Z'));
    await openImport.click();
    const directEmail = 'direct@example.test';
    await editor.fill([
      importLine(warehouseEmail(50)),
      `${directLine(warehouseEmail(51))}|`,
      importLine('imported@example.test'),
      directLine(directEmail),
    ].join('\n'));
    assert.equal(await cell(warehouse, 'imported@example.test').count(), 0);
    assert.equal(await importTime(warehouseEmail(51)).textContent(), '—');
    await page.clock.setFixedTime(new Date(confirmedAt));
    await confirm.click();
    await dialog.waitFor({ state: 'hidden' });
    await cell(warehouse, 'imported@example.test').waitFor();
    assert.equal(await importTime(warehouseEmail(50)).textContent(), '2026/12/01 12:00:01');
    assert.equal(await importTime(warehouseEmail(51)).textContent(), '2026/12/02 12:34:56');
    assert.equal(await importTime('imported@example.test').textContent(), '2026/12/02 12:34:56');
    assert.equal(await importTime(directEmail).textContent(), '2026/12/02 12:34:56');
    assert.match(await login.locator('#import-count').innerText(), /待保存 64 个账号/u);
    assert.equal(await editor.inputValue(), '');
    assert.equal(await page.evaluate(() => window.saved.length), 0);
    const warehouseText = await warehouse.textContent();
    for (const secret of [fixturePassword, fixtureSecret, proxyUsername, proxyPassword]) {
      assert.equal(warehouseText.includes(secret), false);
    }
    await screenshot(page, 'login-warehouse-mobile.png');
    const importedRow = warehouse.getByRole('row').filter({ hasText: 'imported@example.test' });
    await importedRow.locator('[data-select-account]').check();
    await login.locator('#copy-warehouse').click();
    await login.locator('#warehouse-copy-message').filter({ hasText: '已复制 1 个账号' }).waitFor();
    assert.equal(await login.evaluate(() => window.warehouseClipboardFixture.value), importLine('imported@example.test'));
    await importedRow.locator('[data-warehouse-action="reveal"]').click();
    const directRow = warehouse.getByRole('row').filter({ hasText: directEmail });
    assert.equal(await cell(directRow, '直连').isVisible(), true);
    assert.equal(await directRow.locator('[data-credential="password"]').textContent(), '••••••');
    await directRow.locator('[data-warehouse-action="reveal"]').click();
    assert.equal(await cell(directRow, '直连').isVisible(), true);
    assert.equal(await directRow.locator('[data-credential="password"]').textContent(), fixturePassword);
    await directRow.locator('[data-warehouse-action="copy"]').click();
    await login.locator('#warehouse-copy-message').filter({ hasText: '已复制 1 个账号' }).waitFor();
    const copied = await login.evaluate(() => window.warehouseClipboardFixture.value);
    assert.equal(copied, directLine(directEmail));
    assert.deepEqual(parseBatch(copied), [{ email: directEmail, password: fixturePassword, totp_secret: fixtureSecret }]);

    await frame.getByRole('tab', { name: '配置', exact: true }).click();
    assert.equal(await warehouse.locator('tr').filter({ hasText: 'imported@example.test' }).locator('[data-credential="password"]').textContent(), '••••••');
    await frame.getByRole('button', { name: '保存配置', exact: true }).click();
    const saved = await savedConfig(page, 1);
    assert.equal(saved.auto_login.login_accounts.length, accountTotal + 2);
    const savedAccount = (email) => saved.auto_login.login_accounts.find((account) => account.email === email);
    assert.equal(savedAccount(warehouseEmail(50)).proxy.port, 443);
    assert.equal(savedAccount(warehouseEmail(50)).imported_at, warehouseFixture[50].imported_at);
    assert.equal(savedAccount(warehouseEmail(51)).imported_at, confirmedAt);
    assert.equal(savedAccount(warehouseEmail(51)).proxy?.host || '', '');
    assert.equal(savedAccount('imported@example.test').imported_at, confirmedAt);
    assert.equal(savedAccount(directEmail).proxy?.host || '', '');
    assert.equal(savedAccount(directEmail).imported_at, confirmedAt);
    assert.equal(savedAccount(warehouseEmail(0)).imported_at, undefined);
    assert.equal(saved.auto_login.login_accounts.at(-1).email, directEmail);
    assert.equal(saved.auto_login.login_accounts.some((account) =>
      ['changed@example.test', 'rejected@example.test', 'invalid-proxy@example.test'].includes(account.email)), false);
    await frame.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    await login.locator('#import-count').filter({ hasText: /已保存 64 个账号/u }).waitFor();
    assert.match(await login.locator('#warehouse-selection-count').innerText(), /已选 0 个账号/u);
    assert.equal(await login.locator('#copy-warehouse').isDisabled(), true);
    assert.equal(await editor.isVisible(), false);

    await Promise.all([
      page.waitForEvent('framenavigated', (navigated) => navigated.parentFrame() !== null),
      frame.locator('#modules').evaluate(() => { setTimeout(() => window.location.reload(), 0); }),
    ]);
    await frame.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    await warehouseTab.click();
    await cell(warehouse, warehouseEmail(0)).waitFor();
    await warehousePager.size.selectOption('100');
    assert.equal(await importTime('imported@example.test').textContent(), '2026/12/02 12:34:56');
    assert.equal(await importTime(directEmail).textContent(), '2026/12/02 12:34:56');
    assert.equal(await importTime(warehouseEmail(50)).textContent(), '2026/12/01 12:00:01');
    assert.equal(await importTime(warehouseEmail(0)).textContent(), '—');
  } finally {
    await page.close();
  }
}

module.exports = { warehouseFixture, platformFixture, testLoginAccounts };
