"use strict";

const assert = require("node:assert/strict");

async function testIQFreshness(browser, origin, errors, { collectBrowserErrors, savedConfig, screenshot }) {
  const page = await browser.newPage({ viewport: { width: 1400, height: 800 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.clock.install();
    await page.goto(origin);
    const frame = page.frameLocator("iframe");
    const iq = frame.locator("#module-iq");
    const iqTab = frame.getByRole("tab", { name: "智商检测", exact: true });
    const settingsTab = iq.getByRole("tab", { name: "检测设置", exact: true });
    const accountsTab = iq.getByRole("tab", { name: "平台账号", exact: true });
    const recordsTab = iq.getByRole("tab", { name: "检测记录", exact: true });
    const refresh = iq.locator("#refresh-status");
    const run = iq.locator("#run-now-all");
    const panel = iq.locator("#panel-detect");
    const rows = panel.locator("#detect-account-rows");
    const history = iq.locator("#history");
    const displayCheck = (row) => {
      const cells = row.getByRole("cell");
      return Promise.all([cells.nth(5).locator('.account-state').innerText(), cells.nth(6).innerText()]);
    };
    const readHistory = async () => {
      await recordsTab.click();
      await history.getByText("移出目录账号的检测题", { exact: true }).waitFor();
      return history.getByRole("row").allTextContents();
    };
    assert.equal(await refresh.getAttribute("title"), "重新读取宿主账号列表");
    const assertNoRefreshMessage = async () => {
      assert.equal(await panel.locator("#directory-message, #runtime-message").count(), 0);
      assert.doesNotMatch(await panel.innerText(), /正在重新读取宿主账号|宿主账号已刷新。/u);
    };
    const waitForRefresh = () => panel.locator("#refresh-status:enabled").waitFor();
    const expectDirectoryError = async (message) => {
      await rows.getByText(message, { exact: true }).waitFor();
      await waitForRefresh();
      assert.equal(await panel.getByText(message, { exact: true }).count(), 1);
      assert.equal(await rows.locator("button").count(), 0);
      assert.equal(await run.isDisabled(), true);
      await assertNoRefreshMessage();
    };
    const statusReadCount = () => page.evaluate(() => window.requests.filter(({ type }) => type === "plugin.status").length);
    const saveSignals = () => page.evaluate(() => ({
      saves: window.requests.filter(({ type }) => type === "config.save").length,
      reads: window.requests.filter(({ type }) => type === "config.test").length,
      notifications: window.saveNotifications,
    }));
    const directoryRead = async (count) => {
      await page.waitForFunction((value) => window.directoryReads.length === value, count);
      return page.evaluate(() => ({ config: window.directoryReads.at(-1), id: window.statusResponse.directory_refresh_request_id }));
    };
    const savedBefore = await page.evaluate(() => window.config);
    await iqTab.click();
    await iq.locator("#run-now-all:enabled").waitFor();

    await page.evaluate(() => {
      const status = window.statusResponse;
      const checked = status.account_rows.find(({ id }) => id === 42);
      const removed = status.account_rows.find(({ id }) => id === 43);
      const skipped = status.account_rows.find(({ id }) => id === 47);
      status.history = [
        { account_id: checked.id, account_name: checked.name, question: "保留账号的检测题",
          time: checked.last_checked_at, passed: true, round_result: "pass" },
        { account_id: removed.id, account_name: removed.name, question: "移出目录账号的检测题",
          time: removed.last_checked_at, passed: false, round_result: "fail" },
        { account_id: skipped.id, account_name: skipped.name, time: skipped.last_checked_at,
          skipped: true, round_result: "skipped", error: skipped.check_reason },
      ];
      window.iqRefreshPrevious = {
        account_rows: status.account_rows,
        directory_total: status.directory_total,
        directory_last_read: status.directory_last_read,
      };
      window.holdIQRefresh = true;
      // The fixture supplies finished backend rows, including the surviving account's last check.
      window.iqRefreshRows = [
        { ...checked, name: "变更后的宿主账号", state: "rate_limited", state_label: "限流", can_check: false,
          skip_reason: "账号限流尚未解除", plan_type: "Team", subscription_expires_at: "2027-10-01",
          usage: { five_hour: { utilization: 40 }, seven_day: { utilization: 0 } } },
        { ...skipped, state: "overloaded", state_label: "过载", can_check: false, skip_reason: "账号过载尚未解除" },
        { id: 999, name: "本次读取的新账号", state: "normal", state_label: "正常", can_check: true,
          check_state: "unchecked", check_state_label: "未检测" },
      ];
    });
    await settingsTab.click();
    const interval = iq.locator("#interval-minutes");
    await interval.fill("93");
    await accountsTab.click();
    await page.clock.runFor(10000);
    assert.equal(await page.evaluate(() => window.saved.length), 0, "Passive status polling must not submit refresh or detection");
    const checkedAccount = rows.locator('tr[data-account-id="42"]');
    const lastCheck = await displayCheck(checkedAccount);
    assert.equal(lastCheck[0], "正常");
    assert.notEqual(lastCheck[1], "—");
    const historicalSkip = rows.locator('tr[data-account-id="47"]');
    const historicalReason = historicalSkip.locator(".detect-check-reason");
    await historicalReason.waitFor();
    const skipReason = await historicalReason.innerText();
    assert.match(skipReason, /账号模型列表未包含 gpt-5/u);
    await rows.locator('tr[data-account-id="43"]').waitFor();
    const historyBefore = await readHistory();
    assert.equal(historyBefore.length, 3);
    await accountsTab.click();
    await checkedAccount.getByRole("button").click();
    const firstDetection = await savedConfig(page, 1);
    assert.deepEqual(firstDetection.manual_account_ids, [42]);
    await refresh.click();
    const requested = await directoryRead(1);
    assert.ok(requested.id);
    assert.equal(await page.evaluate(() => window.statusResponse.directory_refresh_status), "running");
    await assertNoRefreshMessage();
    assert.equal(requested.config.interval_minutes, savedBefore.interval_minutes);
    assert.equal(requested.config.auto_login.interval_seconds, savedBefore.auto_login.interval_seconds);
    assert.equal(await page.evaluate(() => Object.hasOwn(window.requests.find(({ type }) => type === 'config.test'), 'config')), false);
    assert.deepEqual(await saveSignals(), { saves: 1, reads: 1, notifications: ["保存成功"] });
    assert.equal(await refresh.isDisabled(), true);
    assert.equal(await run.isDisabled(), true);
    assert.equal(await rows.locator("button:enabled").count(), 0);
    await refresh.evaluate((button) => button.click());
    await run.evaluate((button) => button.click());
    assert.equal(await page.evaluate(() => window.saved.length), 1);

    await page.evaluate(() => {
      window.holdIQRefresh = false;
      window.completeIQRefresh();
    });
    await page.clock.runFor(2000);
    const added = rows.locator('tr[data-account-id="999"]').filter({ hasText: "本次读取的新账号" });
    await added.waitFor();
    await waitForRefresh();
    await assertNoRefreshMessage();
    const changed = checkedAccount.filter({ hasText: "变更后的宿主账号" });
    assert.equal(await changed.getByRole("button").isDisabled(), true);
    assert.equal(await changed.getByText("限流", { exact: true }).count(), 1);
    assert.deepEqual(await changed.getByRole("cell").allTextContents().then((cells) => cells.slice(2, 5)),
      ["Team", "2027-10-01", "5小时 40% · 7天 0%"]);
    assert.equal(await historicalReason.innerText(), skipReason);
    assert.equal(await historicalSkip.getByRole("cell").nth(7).innerText(), "账号过载尚未解除");
    assert.deepEqual(await displayCheck(changed), lastCheck);
    assert.deepEqual(await displayCheck(added), ["未检测", "—"]);
    assert.equal(await rows.locator('tr[data-account-id="43"]').count(), 0);
    assert.equal(await run.isEnabled(), true);
    await screenshot(page, "iq-account-freshness-desktop.png");
    assert.deepEqual(await readHistory(), historyBefore);
    await accountsTab.click();
    await assertNoRefreshMessage();
    assert.deepEqual(await displayCheck(changed), lastCheck);
    assert.deepEqual(await displayCheck(added), ["未检测", "—"]);

    // Simulate a delayed / cached bridge response after applying the new snapshot.
    await page.evaluate(() => {
      const status = window.statusResponse;
      window.iqRefreshNewest = {
        account_rows: status.account_rows,
        directory_total: status.directory_total,
        directory_last_read: status.directory_last_read,
      };
      Object.assign(status, window.iqRefreshPrevious);
    });
    const statusReads = await statusReadCount();
    await page.clock.runFor(10000);
    assert.ok(await statusReadCount() > statusReads);
    assert.equal(await rows.getByText("本次读取的新账号 (#999)", { exact: true }).count(), 1);
    assert.equal(await rows.getByText("通过账号 (#42)", { exact: true }).count(), 0);
    await page.evaluate(() => Object.assign(window.statusResponse, window.iqRefreshNewest, { directory_loading: true }));
    const beforeBackgroundPoll = await statusReadCount();
    await page.clock.runFor(10000);
    assert.ok(await statusReadCount() > beforeBackgroundPoll);
    assert.equal(await page.evaluate(() => window.statusResponse.directory_refresh_status), "done");
    await assertNoRefreshMessage();
    assert.equal(await refresh.isEnabled(), true, "Background directory polling must not block manual refresh");
    assert.equal(await run.isEnabled(), true);
    await page.evaluate(() => { window.statusResponse.directory_loading = false; });
    await settingsTab.click();
    assert.equal(await interval.inputValue(), "93");
    await accountsTab.click();
    await assertNoRefreshMessage();

    await added.getByRole("button").click();
    const secondDetection = await savedConfig(page, 2);
    assert.deepEqual(secondDetection.manual_account_ids, [999]);
    assert.equal(Object.hasOwn(secondDetection, "refresh_request_id"), false);

    await frame.getByRole("tab", { name: "掉线巡检", exact: true }).click();
    const login = frame.locator("#module-login");
    await page.evaluate(() => { window.omitTestStatus = true; });
    await login.locator("#platform-refresh").click();
    await directoryRead(2);
    await login.locator("#platform-refresh:enabled").waitFor();
    const loginReceipt = await page.evaluate(() => window.statusResponse.auto_login.action_jobs.at(-1));
    assert.equal(loginReceipt.action, "refresh");
    assert.equal(loginReceipt.status, "done");
    assert.equal(await login.locator("#platform-refresh-message").count(), 0);
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 2, notifications: ["保存成功", "保存成功"] });

    await iqTab.click();
    await page.evaluate(() => { window.iqRefreshFailure = "宿主账号实时读取失败"; });
    await refresh.click();
    const failed = await directoryRead(3);
    assert.notEqual(failed.id, requested.id);
    assert.equal(await page.evaluate(() => window.statusResponse.directory_refresh_status), "failed");
    await expectDirectoryError("宿主账号实时读取失败");
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 3, notifications: ["保存成功", "保存成功"] });
    await page.clock.runFor(14000);
    await assertNoRefreshMessage();
    assert.deepEqual(await readHistory(), historyBefore);
    await accountsTab.click();

    await page.evaluate(() => {
      window.iqRefreshFailure = "";
      window.omitTestStatus = true;
      window.statusResponse.directory_error = "";
    });
    await refresh.click();
    const recovered = await directoryRead(4);
    assert.notEqual(recovered.id, failed.id);
    await added.waitFor();
    await waitForRefresh();
    await assertNoRefreshMessage();
    assert.deepEqual(await displayCheck(changed), lastCheck);
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 4, notifications: ["保存成功", "保存成功"] });

    await page.evaluate(() => { window.skipIQRefresh = true; });
    await refresh.click();
    const skipped = await directoryRead(5);
    assert.equal(skipped.id, recovered.id);
    await expectDirectoryError("未能确认宿主账号刷新已启动，请重试。");
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 5, notifications: ["保存成功", "保存成功"] });
    const denial = "宿主拒绝读取账号目录";
    await page.evaluate((message) => {
      window.skipIQRefresh = false;
      window.testDenial = message;
    }, denial);
    await refresh.click();
    await page.waitForFunction(() => window.requests.filter(({ type }) => type === "config.test").length === 6);
    await expectDirectoryError(denial);
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 6, notifications: ["保存成功", "保存成功"] });
    const beforeDenialPoll = await statusReadCount();
    await page.clock.runFor(10000);
    assert.ok(await statusReadCount() > beforeDenialPoll);
    await expectDirectoryError(denial);

    const externalRefresh = "fixture-external-iq-refresh";
    await page.evaluate((id) => {
      window.iqRefreshRequestID = id;
      window.completeIQRefresh();
    }, externalRefresh);
    await page.clock.runFor(10000);
    await added.waitFor();
    assert.deepEqual(await displayCheck(changed), lastCheck);
    await assertNoRefreshMessage();
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 6, notifications: ["保存成功", "保存成功"] });

    await refresh.click();
    await expectDirectoryError(denial);
    await page.evaluate(() => { window.testDenial = ""; });
    await refresh.click();
    const retried = await directoryRead(6);
    assert.notEqual(retried.id, externalRefresh);
    await added.waitFor();
    await waitForRefresh();
    assert.deepEqual(await displayCheck(changed), lastCheck);
    await assertNoRefreshMessage();

    const statusError = "fixture 宿主状态读取失败";
    await page.evaluate((message) => { window.statusDenial = message; }, statusError);
    await refresh.click();
    await expectDirectoryError("插件尚未就绪，请启用插件并配置绑定后重试。");
    assert.equal(await panel.getByText(statusError, { exact: true }).count(), 0);
    assert.deepEqual(await saveSignals(), { saves: 2, reads: 8, notifications: ["保存成功", "保存成功"] });
    await settingsTab.click();
    await iq.locator("#panel-detection-settings #runtime-message").getByText(statusError, { exact: true }).waitFor();
    await page.evaluate(() => { window.statusDenial = ""; });
    await accountsTab.click();
    await refresh.click();
    const afterStatusError = await directoryRead(7);
    assert.notEqual(afterStatusError.id, retried.id);
    await added.waitFor();
    await waitForRefresh();
    await assertNoRefreshMessage();

    await settingsTab.click();
    assert.equal(await interval.inputValue(), "93");
    await iq.locator("#save-settings").click();
    const settings = await savedConfig(page, 3);
    assert.equal(settings.interval_minutes, 93);
    await iq.locator("#settings-save-message").getByText("配置已保存。", { exact: true }).waitFor();
    assert.deepEqual(await saveSignals(), {
      saves: 3, reads: 9,
      notifications: ["保存成功", "保存成功", "保存成功"],
    });

    const iframe = page.locator("iframe");
    const pluginURL = await iframe.getAttribute("src");
    await Promise.all([
      page.waitForEvent("framenavigated", { predicate: (navigated) => navigated.url() === "about:blank" }),
      iframe.evaluate((element) => { element.src = "about:blank"; }),
    ]);
    await iframe.evaluate((element, url) => { element.src = url; }, pluginURL);
    await added.waitFor();
    await waitForRefresh();
    await assertNoRefreshMessage();
    assert.deepEqual(await readHistory(), historyBefore);
  } finally {
    await page.close();
  }
}

module.exports = { testIQFreshness };
