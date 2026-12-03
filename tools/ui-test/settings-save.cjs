'use strict';

const assert = require('node:assert/strict');

async function assertFixedSaveBar(footer, layout, { requireScroll = true } = {}) {
  const bounds = await footer.evaluate((bar) => {
    const scroller = bar.getRootNode().getElementById('configuration');
    scroller.scrollTop = 0;
    const topBefore = bar.getBoundingClientRect().top;
    scroller.scrollTop = scroller.scrollHeight;
    const { left, right, top, bottom } = bar.getBoundingClientRect();
    const button = bar.querySelector('button').getBoundingClientRect();
    return {
      left, right, top, bottom, topBefore, scrollTop: scroller.scrollTop,
      width: window.innerWidth, height: window.innerHeight,
      overflow: bar.scrollWidth - bar.clientWidth,
      contentOverflow: scroller.scrollWidth - scroller.clientWidth,
      buttonInside: button.left >= left && button.right <= right && button.top >= top && button.bottom <= bottom,
    };
  });
  if (requireScroll) assert.ok(bounds.scrollTop > 0, `The content should scroll on ${layout}`);
  assert.ok(Math.abs(bounds.top - bounds.topBefore) < 1, `The save bar moves when scrolling on ${layout}`);
  assert.ok(bounds.left >= -1 && bounds.right <= bounds.width + 1 && bounds.top >= 0 && bounds.bottom <= bounds.height + 1,
    `The save bar should fit inside the iframe on ${layout}`);
  assert.ok(bounds.overflow <= 1 && bounds.buttonInside, `The save button overflows its bar on ${layout}`);
  assert.ok(bounds.contentOverflow <= 1, `The content overflows horizontally on ${layout}`);
}

async function assertDetectionLayout(settings, narrow) {
  const rows = [
    [['#schedule-mode', 200], ['#timezone', 180], ['#interval-minutes', 100]],
    [['#question-policy', 200], ['#request-error-policy', 200]],
    [['#failure-mode', 200], ['#consecutive-failures', 100], ['#timeout-seconds', 100], ['#max-history', 100]],
  ];
  for (const row of rows) {
    const bounds = await Promise.all(row.map(async ([selector, maxWidth]) => {
      const box = await settings.locator(selector).boundingBox();
      assert.ok(box, `Cannot measure ${selector}`);
      assert.ok(box.width <= maxWidth, `${selector} is too wide: ${box.width}px`);
      return box;
    }));
    const centers = bounds.map((box) => box.y + box.height / 2);
    const rowName = row.map(([selector]) => selector).join(', ');
    const singleLine = Math.max(...centers) - Math.min(...centers) <= 2;
    assert.equal(singleLine, !narrow, `Unexpected layout for ${rowName}`);
    if (!narrow) {
      assert.ok(bounds.slice(1).every((box, index) => box.x >= bounds[index].x + bounds[index].width),
        `Controls overlap or appear out of order: ${rowName}`);
    }
  }
}

async function testSettingsSave(browser, origin, errors, { collectBrowserErrors, savedConfig, screenshot }) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(origin);
    const frame = page.frameLocator('iframe');
    const menu = frame.locator('#modules');
    const iq = frame.locator('#module-iq');
    const login = frame.locator('#module-login');
    const tab = (section, name) => section.getByRole('tab', { name, exact: true });
    const footer = (section) => section.locator('#settings-actions');
    const save = (section) => footer(section).getByRole('button', { name: '保存', exact: true });
    const feedback = (section, text) => section.locator('#settings-save-message').filter({ hasText: text });
    const success = (section) => feedback(section, '配置已保存。').waitFor();
    const countSaveRequests = () => page.evaluate(() => window.requests.filter(({ type }) => type === 'config.save').length);
    const reloadPlugin = () => Promise.all([
      page.waitForEvent('framenavigated', (navigated) => navigated.parentFrame() !== null),
      menu.evaluate(() => { setTimeout(() => window.location.reload(), 0); }),
    ]);
    const questionTab = tab(iq, '题目与答案');
    const detectionTab = tab(iq, '检测设置');
    const detectionSettings = iq.getByRole('tabpanel', { name: '检测设置', exact: true });
    const scheduleMode = detectionSettings.getByLabel('检测时间', { exact: true });
    const detectionInterval = detectionSettings.getByLabel('间隔（分钟）', { exact: true });
    const radios = (name) => {
      const group = detectionSettings.getByRole('radiogroup', { name, exact: true });
      return {
        enabled: group.getByRole('radio', { name: '启用', exact: true }),
        stopped: group.getByRole('radio', { name: '停止', exact: true }),
      };
    };
    const schedule = radios('定时检测');
    const dispatch = radios('调度处理');
    const assertRadioState = async (group, enabled) => {
      assert.equal(await group.enabled.isChecked(), enabled);
      assert.equal(await group.stopped.isChecked(), !enabled);
    };
    const questionPolicy = detectionSettings.getByLabel('一轮检测怎样算通过', { exact: true });
    const failureMode = detectionSettings.getByLabel('何时停止', { exact: true });
    const failureCount = detectionSettings.getByLabel('连续失败轮数', { exact: true });
    const timeout = detectionSettings.getByLabel('单题超时（秒）', { exact: true });
    const maxHistory = detectionSettings.getByLabel('保留历史条数', { exact: true });
    const model = iq.getByLabel('检测模型', { exact: true });
    const firstQuestion = iq.locator('#questions > .question').first();
    const name = firstQuestion.getByLabel('题目', { exact: true });
    const prompt = firstQuestion.getByLabel('问题', { exact: true });
    const answer = firstQuestion.getByLabel('答案', { exact: true });
    const match = firstQuestion.getByRole('combobox', { name: '判定规则', exact: true });
    const editedModel = 'test-model';
    const editedQuestion = { name: '问答保存回归', prompt: '请回答三加五等于几。', answer: '8', match: 'contains', case_sensitive: true };

    assert.deepEqual((await iq.getByRole('tab').allTextContents()).map((label) => label.trim()),
      ['平台账号', '题目与答案', '检测设置', '检测记录', '使用说明']);
    await questionTab.click();
    await model.fill(editedModel);
    await name.fill(editedQuestion.name);
    await prompt.fill(editedQuestion.prompt);
    await match.selectOption(editedQuestion.match);
    await answer.fill('');
    await feedback(iq, '有未保存的修改。').waitFor();
    await save(iq).click();
    await feedback(iq, '题目 1 缺少答案。').waitFor();
    assert.equal(await countSaveRequests(), 0);
    assert.equal(await answer.getAttribute('aria-invalid'), 'true');
    assert.equal(await answer.evaluate((field) => field.getRootNode().activeElement === field), true);

    await answer.fill(editedQuestion.answer);
    await page.evaluate(() => { window.denial = 'fixture 保存失败'; });
    await save(iq).click();
    await feedback(iq, 'fixture 保存失败').waitFor();
    assert.equal(await countSaveRequests(), 1);
    assert.equal(await page.evaluate(() => window.saved.length), 0);
    assert.equal(await model.inputValue(), editedModel);
    assert.equal(await prompt.inputValue(), editedQuestion.prompt);
    assert.equal(await answer.inputValue(), editedQuestion.answer);

    await save(iq).click();
    await success(iq);
    const firstSave = await savedConfig(page, 1);
    assert.equal(firstSave.model, editedModel);
    assert.deepEqual(firstSave.questions, [editedQuestion]);
    assert.equal(await countSaveRequests(), 2);
    assert.equal(await questionTab.getAttribute('aria-selected'), 'true');

    await reloadPlugin();
    await questionTab.click();
    await iq.locator('#save-settings:enabled').waitFor();
    assert.equal(await model.inputValue(), editedModel);
    assert.equal(await name.inputValue(), editedQuestion.name);
    assert.equal(await prompt.inputValue(), editedQuestion.prompt);
    assert.equal(await answer.inputValue(), editedQuestion.answer);
    assert.equal(await match.inputValue(), editedQuestion.match);

    await detectionTab.click();
    assert.equal(await detectionSettings.locator('input[type="radio"]').count(), 4);
    await assertRadioState(schedule, true);
    await assertRadioState(dispatch, true);
    await scheduleMode.selectOption('daily');
    assert.equal(await detectionSettings.getByRole('button', { name: '添加时间', exact: true }).isVisible(), true);
    assert.equal(await detectionInterval.isVisible(), false);
    await scheduleMode.selectOption('cron');
    assert.equal(await detectionSettings.getByLabel('Cron 表达式', { exact: true }).isVisible(), true);
    assert.equal(await detectionInterval.isVisible(), false);
    await scheduleMode.selectOption('interval');
    await detectionInterval.fill('0');
    await questionTab.click();
    await save(iq).click();
    await feedback(iq, '检测间隔必须是 1–10080 之间的整数。').waitFor();
    assert.equal(await countSaveRequests(), 2);
    assert.equal(await detectionTab.getAttribute('aria-selected'), 'true');
    assert.equal(await detectionInterval.getAttribute('aria-invalid'), 'true');
    assert.equal(await detectionInterval.evaluate((field) => field.getRootNode().activeElement === field), true);

    await detectionInterval.fill('47');
    await schedule.stopped.check();
    await assertRadioState(schedule, false);
    await assertRadioState(dispatch, true);
    await questionPolicy.selectOption('any');
    await failureMode.selectOption('consecutive');
    await failureCount.fill('3');
    await timeout.fill('85');
    await feedback(iq, '有未保存的修改。').waitFor();
    await save(iq).click();
    await success(iq);
    const detectionSave = await savedConfig(page, 2);
    assert.equal(await countSaveRequests(), 3);
    assert.equal(detectionSave.interval_minutes, 47);
    assert.equal(detectionSave.enabled, false);
    assert.equal(detectionSave.disable_on_failure, true);
    assert.equal(detectionSave.question_policy, 'any');
    assert.equal(detectionSave.consecutive_failures, 3);
    assert.equal(detectionSave.timeout_seconds, 85);
    assert.deepEqual(detectionSave.questions, [editedQuestion]);
    assert.equal(await detectionTab.getAttribute('aria-selected'), 'true');
    assert.equal(await detectionInterval.getAttribute('aria-invalid'), null);
    for (const label of ['平台账号', '检测记录', '使用说明']) {
      await tab(iq, label).click();
      assert.equal(await footer(iq).isVisible(), false, `Unexpected save bar on ${label}`);
    }

    await tab(menu, '掉线巡检').click();
    await tab(login, '账号仓库').click();
    const email = 'inline-save@example.test';
    const account = login.locator('#warehouse-rows').getByText(email, { exact: true });
    const dialog = login.locator('#import-dialog');
    await login.getByRole('button', { name: '导入', exact: true }).click();
    await dialog.locator('#account-lines').fill(`${email}----fixture-password----GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ`);
    await dialog.getByRole('button', { name: '确认导入', exact: true }).click();
    await dialog.waitFor({ state: 'hidden' });
    await feedback(login, '有未保存的修改。').waitFor();
    assert.equal(await countSaveRequests(), 3);
    await account.waitFor();
    await save(login).click();
    await success(login);
    const warehouseSave = await savedConfig(page, 3);
    assert.deepEqual(warehouseSave.auto_login.login_accounts.map((entry) => entry.email), [email]);

    const interval = login.getByLabel('巡检间隔（秒）', { exact: true });
    const loginMode = login.getByRole('radiogroup', { name: '自动登录', exact: true });
    const automaticLogin = {
      enabled: loginMode.getByRole('radio', { name: '自动登录', exact: true }),
      stopped: loginMode.getByRole('radio', { name: '停止自动登录', exact: true }),
    };
    await tab(login, '巡检设置').click();
    await assertRadioState(automaticLogin, false);
    await automaticLogin.enabled.check();
    await assertRadioState(automaticLogin, true);
    await feedback(login, '有未保存的修改。').waitFor();
    assert.equal(await countSaveRequests(), 4);
    await interval.fill('14');
    await save(login).click();
    await feedback(login, '15–86400').waitFor();
    assert.equal(await countSaveRequests(), 4);
    assert.equal(await login.locator('#message').textContent(), '');
    assert.equal(await interval.evaluate((field) => field.getRootNode().activeElement === field), true);
    await interval.fill('77');
    await feedback(login, '有未保存的修改。').waitFor();
    assert.equal(await login.locator('#message').textContent(), '');
    await save(login).click();
    await success(login);
    const loginSave = await savedConfig(page, 4);
    assert.equal(loginSave.auto_login.interval_seconds, 77);
    assert.equal(loginSave.auto_login.enabled, true);
    for (const label of ['平台账号', '巡检记录', '使用说明']) {
      await tab(login, label).click();
      assert.equal(await footer(login).isVisible(), false, `Unexpected save bar on ${label}`);
    }

    await reloadPlugin();
    await tab(menu, '掉线巡检').click();
    await tab(login, '账号仓库').click();
    await account.waitFor();
    await tab(login, '巡检设置').click();
    assert.equal(await interval.inputValue(), '77');
    await assertRadioState(automaticLogin, true);
    await screenshot(page, 'login-settings-desktop.png');
    await tab(menu, '智商检测').click();
    await detectionTab.click();
    assert.equal(await scheduleMode.inputValue(), 'interval');
    assert.equal(await detectionInterval.inputValue(), '47');
    await assertRadioState(schedule, false);
    await assertRadioState(dispatch, true);
    assert.equal(await questionPolicy.inputValue(), 'any');
    assert.equal(await failureMode.inputValue(), 'consecutive');
    assert.equal(await failureCount.inputValue(), '3');
    assert.equal(await timeout.inputValue(), '85');
    await assertDetectionLayout(detectionSettings, false);
    await assertFixedSaveBar(footer(iq), 'desktop detection settings', { requireScroll: false });
    await screenshot(page, 'iq-detection-settings-desktop.png');

    await questionTab.click();
    const add = iq.getByRole('button', { name: '添加题目', exact: true });
    for (let index = 0; index < 5; index += 1) await add.click();
    await assertFixedSaveBar(footer(iq), 'desktop questions');
    await screenshot(page, 'iq-fixed-save-desktop.png');
    await page.setViewportSize({ width: 390, height: 750 });
    await assertFixedSaveBar(footer(iq), 'mobile questions');
    await screenshot(page, 'iq-fixed-save-mobile.png');
    const addedQuestions = iq.locator('#questions > .question');
    for (let index = 0; index < 5; index += 1) {
      await addedQuestions.last().getByRole('button', { name: '移除', exact: true }).click();
    }
    await detectionTab.click();
    await assertDetectionLayout(detectionSettings, true);
    await assertFixedSaveBar(footer(iq), 'mobile detection settings', { requireScroll: false });
    await screenshot(page, 'iq-detection-settings-mobile.png');

    await dispatch.stopped.check();
    await assertRadioState(schedule, false);
    await assertRadioState(dispatch, false);
    assert.equal(await failureMode.isVisible(), true);
    assert.equal(await failureMode.isDisabled(), true);
    assert.equal(await failureCount.isDisabled(), true);
    assert.equal(await timeout.isEnabled(), true);
    assert.equal(await maxHistory.isEnabled(), true);
    await timeout.fill('92');
    await maxHistory.fill('65');
    await save(iq).click();
    await success(iq);
    const stoppedSave = await savedConfig(page, 5);
    assert.equal(stoppedSave.enabled, false);
    assert.equal(stoppedSave.disable_on_failure, false);
    assert.equal(stoppedSave.consecutive_failures, 1);
    assert.equal(stoppedSave.timeout_seconds, 92);
    assert.equal(stoppedSave.max_history, 65);

    await reloadPlugin();
    await detectionTab.click();
    await iq.locator('#save-settings:enabled').waitFor();
    await assertRadioState(schedule, false);
    await assertRadioState(dispatch, false);
    assert.equal(await timeout.inputValue(), '92');
    assert.equal(await maxHistory.inputValue(), '65');
    await schedule.enabled.check();
    await assertRadioState(dispatch, false);
    await dispatch.stopped.press('ArrowLeft');
    await assertRadioState(dispatch, true);
    await failureMode.selectOption('consecutive');
    await failureCount.fill('4');
    await save(iq).click();
    await success(iq);
    const enabledSave = await savedConfig(page, 6);
    assert.equal(enabledSave.enabled, true);
    assert.equal(enabledSave.disable_on_failure, true);
    assert.equal(enabledSave.consecutive_failures, 4);

    await reloadPlugin();
    await detectionTab.click();
    await iq.locator('#save-settings:enabled').waitFor();
    await assertRadioState(schedule, true);
    await assertRadioState(dispatch, true);
    assert.equal(await failureCount.inputValue(), '4');
    assert.equal(await countSaveRequests(), 7);

    await tab(menu, '掉线巡检').click();
    await tab(login, '巡检设置').click();
    await automaticLogin.enabled.press('ArrowRight');
    await assertRadioState(automaticLogin, false);
    await feedback(login, '有未保存的修改。').waitFor();
    assert.equal(await countSaveRequests(), 7);
    await save(login).click();
    await success(login);
    assert.equal((await savedConfig(page, 7)).auto_login.enabled, false);

    await reloadPlugin();
    await tab(menu, '掉线巡检').click();
    await tab(login, '巡检设置').click();
    await login.locator('#save-settings:enabled').waitFor();
    await assertRadioState(automaticLogin, false);
    await screenshot(page, 'login-settings-mobile.png');
    assert.equal(await countSaveRequests(), 8);
  } finally {
    await page.close();
  }
}

module.exports = { testSettingsSave };
