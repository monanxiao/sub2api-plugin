'use strict';

const assert = require('node:assert/strict');

const checkedAt = '2026-12-01T03:45:00Z';
const temporarilyPausedId = 47;
const deniedNormalId = 48;
const readyAccountIds = new Set([42, 43, 45]);
const accountRows = [
  { id: 42, name: '通过账号', can_check: true, state: 'normal', state_label: '正常',
    plan_type: 'Plus', subscription_expires_at: '2027-09-01',
    usage: { five_hour: { utilization: 0 }, seven_day: { utilization: 72.5 }, checked_at: checkedAt },
    check_state: 'normal', check_state_label: '正常', last_checked_at: checkedAt, last_result: 'pass' },
  { id: 43, name: '复检账号', can_check: true, schedulable: false, state: 'normal', state_label: '正常',
    plan_type: 'Team', subscription_expires_at: '2027-09-01T17:15:00Z',
    usage: { seven_day: { utilization: 0 }, checked_at: checkedAt },
    check_state: 'degraded', check_state_label: '降智', last_checked_at: checkedAt, last_result: 'fail' },
  { id: 44, name: '等待账号', can_check: false, state: 'rate_limited', state_label: '限流',
    skip_reason: '账号限流尚未解除' },
  { id: 45, name: '新增账号', can_check: true, state: 'normal', state_label: '正常' },
  { id: 46, name: '状态未知账号', can_check: false, state: 'unknown', state_label: '状态未知',
    skip_reason: '账号状态字段无法解析', check_state: 'skipped', check_state_label: '已跳过',
    check_reason: '无法确认账号是否支持 gpt-5（上游模型列表请求失败或超时），已跳过检测',
    last_checked_at: checkedAt, last_result: 'skipped' },
  // Conflicting fields exercise the frontend guard along with the normal server response.
  { id: temporarilyPausedId, name: '临时暂停账号', can_check: true, state: 'abnormal', state_label: '异常',
    skip_reason: '账号临时异常暂停尚未解除', check_state: 'skipped', check_state_label: '已跳过',
    check_reason: '账号模型列表未包含 gpt-5，已跳过检测', last_checked_at: checkedAt, last_result: 'skipped' },
  { id: deniedNormalId, name: '权限待确认账号', can_check: false, state: 'normal', state_label: '正常',
    skip_reason: '账号当前不可检测', check_state: 'skipped', check_state_label: '已跳过',
    check_reason: '账号出站身份不可用（不支持的身份或账号状态已变化）', last_checked_at: checkedAt, last_result: 'skipped' },
  { id: 49, name: '过载账号', can_check: false, state: 'overloaded', state_label: '过载',
    skip_reason: '账号过载尚未解除', check_state: 'skipped', check_state_label: '已跳过',
    last_checked_at: checkedAt, last_result: 'skipped' },
].map((account) => ({ platform: 'openai', account_type: 'oauth', status: 'active', schedulable: true,
  check_state: 'unchecked', check_state_label: '未检测', ...account }));

async function testAccountTable(browser, origin, errors, { collectBrowserErrors, savedConfig, screenshot, desktopOnly = false }) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(origin);
    const frame = page.frameLocator('iframe');
    await frame.getByRole('tab', { name: '智商检测', exact: true }).click();
    const panel = frame.locator('#panel-detect');
    const table = panel.getByRole('table', { name: '宿主目录账号', exact: true });
    const body = table.locator('tbody');
    const rowButtons = body.getByRole('button');
    const rowFor = (account) => body.getByRole('row').filter({
      has: frame.getByRole('cell', { name: `${account.name} (#${account.id})`, exact: true }),
    });
    const runAll = panel.getByRole('button', { name: '全部检测', exact: true });
    const refresh = panel.getByRole('button', { name: '刷新', exact: true });
    await panel.locator('#run-now-all:enabled').waitFor();
    assert.equal(await panel.getByText('巡检状态', { exact: true }).count(), 0);
    assert.equal(await panel.locator('#directory-summary, #next-check').count(), 0);
    assert.doesNotMatch(await panel.innerText(), /个可检测|下次检测/u);
    assert.deepEqual(await table.getByRole('columnheader').allTextContents(), [
      '账号', '账号状态', '套餐', '套餐到期', '用量', '检测结果', '最近检测', '说明', '操作',
    ]);
    const platformFields = new Map([
      [42, ['Plus', '2027-09-01', '5小时 0% · 7天 72.5%']],
      [43, ['Team', '2027/9/2 01:15:00', '7天 0%']],
    ]);
    assert.equal(await rowButtons.count(), accountRows.length);
    for (const account of accountRows) {
      const row = rowFor(account);
      const action = row.getByRole('button');
      const cells = row.getByRole('cell');
      assert.equal(await cells.count(), 9);
      assert.equal(await cells.nth(1).innerText(), account.state_label);
      const platformValues = await Promise.all([2, 3, 4].map((index) => cells.nth(index).innerText()));
      assert.deepEqual(platformValues, platformFields.get(account.id) || ['未知', '未知', '未知']);
      const checkCell = cells.nth(5);
      assert.equal(await checkCell.locator('.account-state').innerText(), account.check_state_label);
      const checkReason = checkCell.locator('.detect-check-reason');
      if (account.check_state === 'skipped') {
        assert.equal(await checkReason.isVisible(), true);
        assert.equal(await checkReason.innerText(), account.check_reason || '未记录具体原因，请重新检测');
      } else {
        assert.equal(await checkReason.count(), 0);
      }
      assert.equal(await action.innerText(), '检测');
      const ready = readyAccountIds.has(account.id);
      assert.equal(await action.evaluate((button) => button instanceof HTMLButtonElement && button.disabled),
        !ready, `Unexpected disabled state for account ${account.id}`);
      if (account.skip_reason) assert.equal(await cells.nth(7).innerText(), account.skip_reason);
      if (!ready) {
        const dispatched = await action.evaluate((button) => {
          let clicked = false;
          button.addEventListener('click', () => { clicked = true; }, { once: true });
          button.click();
          return clicked;
        });
        assert.equal(dispatched, false, `Native disabled button accepted a click for account ${account.id}`);
      }
    }

    const temporarilyPaused = rowFor(accountRows.find(({ id }) => id === temporarilyPausedId)).getByRole('button');
    const single = rowFor(accountRows.find(({ id }) => id === 43)).getByRole('button');
    const opacity = (action) => action.evaluate((button) => Number(getComputedStyle(button).opacity));
    assert.ok(await opacity(temporarilyPaused) < await opacity(single), 'Disabled row action should be visually muted');
    assert.equal(await page.evaluate(() => window.requests.filter(({ type }) => type === 'config.save').length), 0);
    const [allBounds, refreshBounds, tableBounds] = await Promise.all([
      runAll.boundingBox(), refresh.boundingBox(), table.boundingBox(),
    ]);
    assert.ok(Math.abs(refreshBounds.x - tableBounds.x) < 1 &&
      allBounds.x > refreshBounds.x && Math.abs(allBounds.y - refreshBounds.y) < 1 && allBounds.y < tableBounds.y,
      'Refresh and all-account detection should be above the table on the left');
    const tableRegion = panel.getByRole('region', { name: '宿主目录账号', exact: true });
    const { clientRight, regionRight, positions } = await tableRegion.evaluate((region) => {
      const firstHeader = region.querySelector('thead th');
      const actionHeader = region.querySelector('thead th:last-child');
      const actionCell = region.querySelector('tbody .detect-row-action');
      const button = actionCell.querySelector('button');
      const bounds = region.getBoundingClientRect();
      const clientRight = bounds.left + region.clientLeft + region.clientWidth;
      const previousScroll = region.scrollLeft;
      region.scrollLeft = region.scrollWidth;
      const maxScroll = region.scrollLeft;
      const positions = [0, maxScroll / 2, maxScroll].map((scrollLeft) => {
        region.scrollLeft = scrollLeft;
        const buttonBounds = button.getBoundingClientRect();
        const buttonCenter = region.getRootNode().elementFromPoint(
          (buttonBounds.left + buttonBounds.right) / 2, (buttonBounds.top + buttonBounds.bottom) / 2,
        );
        return {
          scrollLeft: region.scrollLeft,
          firstLeft: firstHeader.getBoundingClientRect().left,
          headerRight: actionHeader.getBoundingClientRect().right,
          cellRight: actionCell.getBoundingClientRect().right,
          buttonRight: buttonBounds.right,
          buttonReceivesPointer: button.contains(buttonCenter),
        };
      });
      region.scrollLeft = previousScroll;
      return { clientRight, regionRight: bounds.right, positions };
    });
    const [start, middle, end] = positions;
    assert.ok(start.scrollLeft < middle.scrollLeft && middle.scrollLeft < end.scrollLeft, 'Desktop fixture must scroll horizontally');
    assert.ok(start.firstLeft > middle.firstLeft && middle.firstLeft > end.firstLeft, 'The account column should move with horizontal scrolling');
    // The scrollbar gutter can change the reported client width without moving the sticky edge.
    assert.ok(start.headerRight >= clientRight - 1 && start.headerRight <= regionRight + 1, 'The action header should start at the right edge');
    for (const position of positions) {
      assert.ok(Math.abs(position.headerRight - start.headerRight) <= 1, 'The action header should stay at the right edge');
      assert.ok(Math.abs(position.cellRight - position.headerRight) <= 1, 'The action cell should stay aligned with its header');
      assert.ok(Math.abs(position.buttonRight - start.buttonRight) <= 1 && position.buttonRight <= regionRight + 1,
        'The detection button should stay in the fixed action column');
      assert.equal(position.buttonReceivesPointer, true, 'The fixed detection button should stay clickable');
    }
    await screenshot(page, 'detect-accounts-desktop.png');

    if (!desktopOnly) {
      await page.setViewportSize({ width: 390, height: 750 });
      assert.equal(await tableRegion.evaluate((region) => {
        const bounds = region.getBoundingClientRect();
        region.scrollLeft = region.scrollWidth;
        const action = region.querySelector('button').getBoundingClientRect();
        region.scrollLeft = 0;
        return bounds.right <= window.innerWidth + 1 && action.left >= bounds.left - 1 && action.right <= bounds.right + 1;
      }), true, 'Mobile account table and its action column must fit or scroll within the viewport');
      await screenshot(page, 'detect-accounts-mobile.png');
      await page.setViewportSize({ width: 1100, height: 750 });
    }

    await page.evaluate(() => { window.holdManual = true; });
    await single.click();
    const manual = await savedConfig(page, 1);
    assert.deepEqual(manual.manual_account_ids, [43]);
    assert.equal(manual.manual_runtime_id, 'runtime-fixture');
    await panel.locator('#run-now-message').filter({ hasText: /检测正在运行/ }).waitFor();
    assert.equal(await runAll.isDisabled(), true);
    assert.equal(await body.locator('button:enabled').count(), 0);

    await page.evaluate(() => {
      window.holdManual = false;
      window.statusResponse.running = false;
      window.statusResponse.manual_jobs[0].status = 'done';
    });
    await panel.locator('#run-now-all:enabled').waitFor();
    assert.equal(await panel.locator('#run-now-message').textContent(), '');
    await runAll.click();
    const all = await savedConfig(page, 2);
    assert.deepEqual(all.manual_account_ids, []);
    assert.notEqual(all.manual_request_id, manual.manual_request_id);
    await panel.locator('#run-now-all:enabled').waitFor();

    await page.evaluate(({ temporarilyPausedId, deniedNormalId }) => {
      const remaining = new Set([temporarilyPausedId, deniedNormalId]);
      window.statusResponse.account_rows = window.statusResponse.account_rows.filter(({ id }) => remaining.has(id));
      window.statusResponse.directory_total = window.statusResponse.account_rows.length;
    }, { temporarilyPausedId, deniedNormalId });
    await refresh.click();
    await panel.locator('#refresh-status:enabled').waitFor();
    assert.equal(await panel.locator('#directory-message').count(), 0);
    await panel.locator('#run-now-all:disabled').waitFor();
    await panel.locator('#account-page-status').getByText('第 1 / 1 页 · 共 2 条', { exact: true }).waitFor();
    assert.equal(await rowButtons.count(), 2);
    assert.equal(await body.locator('button:enabled').count(), 0);
    assert.equal(await page.evaluate(() => window.saved.length), 2);

    await page.evaluate((id) => {
      const account = window.statusResponse.account_rows.find((row) => row.id === id);
      Object.assign(account, { state: 'normal', state_label: '正常', can_check: true, skip_reason: '' });
    }, temporarilyPausedId);
    await refresh.click();
    await panel.locator('#run-now-all:enabled').waitFor();
    assert.equal(await temporarilyPaused.isEnabled(), true);
    await temporarilyPaused.click();
    const recovered = await savedConfig(page, 3);
    assert.deepEqual(recovered.manual_account_ids, [temporarilyPausedId]);
    await panel.locator('#run-now-all:enabled').waitFor();

    await page.evaluate(() => { window.statusResponse.directory_error = '宿主账号列表读取失败'; });
    await refresh.click();
    await table.getByText('宿主账号列表读取失败', { exact: true }).waitFor();
    assert.equal(await rowButtons.count(), 0, 'A failed refresh must clear stale account actions');
    assert.equal(await panel.locator('#directory-message').count(), 0);
    assert.equal(await runAll.isDisabled(), true);
  } finally {
    await page.close();
  }
}

async function testAccountPagination(browser, origin, errors, { collectBrowserErrors, savedConfig, screenshot, desktopOnly = false }) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(origin);
    const panel = page.frameLocator('iframe').locator('#panel-detect');
    const body = panel.locator('#detect-account-rows');
    const pager = panel.getByRole('navigation', { name: '账号列表分页', exact: true });
    const runAll = panel.getByRole('button', { name: '全部检测', exact: true });
    const refresh = panel.getByRole('button', { name: '刷新', exact: true });
    const previous = pager.getByRole('button', { name: '上一页', exact: true });
    const next = pager.getByRole('button', { name: '下一页', exact: true });
    const pageSize = pager.getByRole('combobox', { name: '每页条数', exact: true });
    const pageStatus = pager.locator('#account-page-status');
    const rowButtons = body.getByRole('button');
    await panel.locator('#run-now-all:enabled').waitFor();

    const rows = Array.from({ length: 24 }, (_, index) => ({
      ...accountRows[index === 20 ? 0 : 2], id: 100 + index, name: `分页账号 ${index + 1}`,
    }));
    const replaceRows = async (accounts) => {
      await page.evaluate((snapshot) => {
        window.statusResponse.account_rows = snapshot;
        window.statusResponse.directory_total = snapshot.length;
      }, accounts);
      await refresh.click();
    };
    const accountButton = (index) => body.getByRole('button', {
      name: `检测 分页账号 ${index + 1} (#${100 + index})`, exact: true,
    });

    await replaceRows(rows);
    await accountButton(19).waitFor();
    assert.equal(await pageSize.inputValue(), '20');
    assert.equal(await pageStatus.textContent(), '第 1 / 2 页 · 共 24 条');
    assert.equal(await rowButtons.count(), 20);
    assert.equal(await previous.isDisabled(), true);
    assert.equal(await next.isEnabled(), true);
    assert.equal(await body.locator('button:enabled').count(), 0);
    assert.equal(await runAll.isEnabled(), true, 'An eligible account on page two must enable all-account detection');

    await runAll.click();
    const all = await savedConfig(page, 1);
    assert.deepEqual(all.manual_account_ids, []);
    await panel.locator('#run-now-all:enabled').waitFor();
    assert.equal(await panel.locator('#run-now-message').textContent(), '');

    await next.click();
    await accountButton(20).waitFor();
    assert.equal(await pageStatus.textContent(), '第 2 / 2 页 · 共 24 条');
    assert.equal(await rowButtons.count(), 4);
    assert.equal(await previous.isEnabled(), true);
    assert.equal(await next.isDisabled(), true);
    assert.equal(await accountButton(19).count(), 0);
    assert.equal(await accountButton(21).isDisabled(), true);
    await screenshot(page, 'detect-pagination-desktop.png');

    await accountButton(20).click();
    const single = await savedConfig(page, 2);
    assert.deepEqual(single.manual_account_ids, [120]);
    await panel.locator('#run-now-all:enabled').waitFor();
    assert.equal(await accountButton(20).isEnabled(), true);
    assert.equal(await panel.locator('#run-now-message').textContent(), '');

    const updatedRows = rows.map((row) => row.id === 120
      ? { ...row, check_state: 'degraded', check_state_label: '降智' }
      : row);
    await replaceRows(updatedRows);
    await body.getByRole('cell', { name: '降智', exact: true }).waitFor();
    assert.equal(await rowButtons.count(), 4, 'Refreshing an updated account must keep the active page');

    if (!desktopOnly) {
      await page.setViewportSize({ width: 390, height: 750 });
      const [pageSizeBounds, nextBounds] = await Promise.all([pageSize.boundingBox(), next.boundingBox()]);
      assert.ok(pageSizeBounds && nextBounds && pageSizeBounds.x >= 0 && nextBounds.x >= 0 &&
        pageSizeBounds.x + pageSizeBounds.width <= 391 && nextBounds.x + nextBounds.width <= 391,
      'Pagination controls should fit on a mobile viewport');
      await screenshot(page, 'detect-pagination-mobile.png');
    }

    const pageSizes = await pageSize.locator('option').evaluateAll((options) => options.map((option) => option.value));
    assert.deepEqual(pageSizes, ['20', '50', '100']);
    await pageSize.selectOption('50');
    await accountButton(0).waitFor();
    assert.equal(await rowButtons.count(), 24);
    assert.equal(await previous.isDisabled(), true);
    assert.equal(await next.isDisabled(), true);
    await pageSize.selectOption('20');
    await next.click();
    await accountButton(20).waitFor();

    await replaceRows(updatedRows.slice(0, 7));
    await accountButton(0).waitFor();
    assert.equal(await rowButtons.count(), 7);
    assert.equal(await previous.isDisabled(), true);
    assert.equal(await next.isDisabled(), true);
    assert.equal(await runAll.isDisabled(), true);

    await replaceRows([]);
    const empty = body.getByRole('cell', { name: '宿主目录暂无账号。', exact: true });
    await empty.waitFor();
    assert.equal(await empty.getAttribute('colspan'), '9');
    assert.equal(await rowButtons.count(), 0);
    assert.equal(await previous.isDisabled(), true);
    assert.equal(await next.isDisabled(), true);
    assert.equal(await pageSize.isDisabled(), true);
  } finally {
    await page.close();
  }
}

module.exports = { accountRows, testAccountTable, testAccountPagination };
