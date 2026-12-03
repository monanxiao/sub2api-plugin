'use strict';

const assert = require('node:assert/strict');

async function testAccountLinking(browser, origin, errors, { collectBrowserErrors }) {
  const page = await browser.newPage({ viewport: { width: 1400, height: 800 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    const savedEmail = 'warehouse-1@example.test';
    const caseEmail = 'warehouse-2@example.test';
    const conflictEmail = 'warehouse-3@example.test';
    const duplicateEmail = 'warehouse-4@example.test';
    const draftEmail = 'linked-draft@example.test';
    const unimportedEmail = 'unimported@example.test';
    const platformRow = (id, email, overrides = {}) => ({
      id, email, status: 'active', auth_status: 'normal', login_available: false,
      login_issue: 'credentials_missing', ...overrides,
    });
    const platformRows = [
      platformRow(1, savedEmail),
      platformRow(2, ` ${caseEmail.toUpperCase()} `),
      platformRow(3, draftEmail),
      platformRow(4, unimportedEmail, { login_available: true, login_issue: '' }),
      platformRow(5, '', { name: '平台无邮箱', login_available: true, login_issue: 'email_missing' }),
      platformRow(6, conflictEmail, { login_available: true, login_issue: 'identity_ambiguous' }),
      platformRow(7, duplicateEmail, { login_available: true, login_issue: '' }),
      platformRow(8, duplicateEmail.toUpperCase(), { login_available: true, login_issue: '' }),
      platformRow(9, '', { name: '平台邮箱字段冲突', login_issue: 'identity_ambiguous' }),
    ];
    await page.goto(`${origin}/login-accounts`);
    await page.evaluate((rows) => {
      const state = window.statusResponse.auto_login;
      state.platform_accounts = rows;
      state.platform_total = rows.length;
    }, platformRows);
    const frame = page.frameLocator('iframe');
    await frame.getByRole('tab', { name: '掉线巡检', exact: true }).click();
    const login = frame.locator('#module-login');
    const warehouseTab = login.getByRole('tab', { name: '账号仓库', exact: true });
    const platformTab = login.getByRole('tab', { name: '平台账号', exact: true });
    const warehouseRow = (email) => login.locator('#warehouse-rows tr').filter({ hasText: email });
    const warehouseLink = (email) => warehouseRow(email).locator('[data-warehouse-field="link"]');
    const platformLinks = (identity) => login.locator('#account-status-rows tr')
      .filter({ hasText: identity }).locator('td:nth-child(3)');
    await warehouseTab.click();
    await warehouseLink(savedEmail).getByText('已关联', { exact: true }).waitFor();
    assert.equal(await warehouseLink(caseEmail).innerText(), '已关联');
    assert.equal(await warehouseLink(conflictEmail).innerText(), '未关联');
    assert.equal(await warehouseLink(duplicateEmail).innerText(), '未关联');
    await platformTab.click();
    await platformLinks(savedEmail).waitFor();
    assert.equal(await platformLinks(savedEmail).innerText(), '已关联',
      '两张列表都应显示已保存账号的唯一邮箱关联');
    assert.equal(await platformLinks(caseEmail).innerText(), '已关联');
    assert.equal(await platformLinks(draftEmail).innerText(), '未导入');
    assert.equal(await platformLinks(unimportedEmail).innerText(), '未导入');
    assert.equal(await platformLinks('平台无邮箱').innerText(), '平台账号缺少邮箱');
    assert.equal(await platformLinks('平台邮箱字段冲突').innerText(), '平台邮箱冲突');
    assert.equal(await platformLinks(conflictEmail).innerText(), '平台邮箱冲突');
    assert.deepEqual(await platformLinks(duplicateEmail).allTextContents(), ['平台邮箱冲突', '平台邮箱冲突']);

    await warehouseTab.click();
    await login.locator('#warehouse-page-size').selectOption('100');
    await login.getByRole('button', { name: '导入', exact: true }).click();
    const dialog = login.getByRole('dialog', { name: '导入', exact: true });
    await login.locator('#account-lines').fill(`${draftEmail}----fixture-password----GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ`);
    await dialog.getByRole('button', { name: '确认导入', exact: true }).click();
    await dialog.waitFor({ state: 'hidden' });
    await warehouseLink(draftEmail).getByText('待保存', { exact: true }).waitFor();
    assert.equal(await platformLinks(draftEmail).textContent(), '待保存');
    assert.equal(await warehouseRow(draftEmail).locator('[data-warehouse-action="plan"]').isDisabled(), true);
    assert.equal(await page.evaluate(() => window.saved.length), 0);

    await login.locator('#save-settings').click();
    await login.locator('#settings-save-message').getByText('配置已保存。', { exact: true }).waitFor();
    await warehouseLink(draftEmail).getByText('已关联', { exact: true }).waitFor();
    assert.equal(await platformLinks(draftEmail).textContent(), '已关联');
    assert.equal(await warehouseRow(draftEmail).locator('[data-warehouse-action="plan"]').isEnabled(), true);
    assert.deepEqual(await page.evaluate(() => window.statusResponse.auto_login.platform_accounts), platformRows,
      '保存完成后，平台列表状态即使未更新，两张列表也应同步显示关联结果');
  } finally {
    await page.close();
  }
}

module.exports = { testAccountLinking };
