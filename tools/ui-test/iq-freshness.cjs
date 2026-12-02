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
    const settingsTab = iq.getByRole("tab", { name: "检测设置", exact: true });
    const accountsTab = iq.getByRole("tab", { name: "账号库", exact: true });
    const refresh = iq.locator("#refresh-status");
    const run = iq.locator("#run-now-all");
    const message = iq.locator("#directory-message");
    const rows = iq.locator("#detect-account-rows");
    const refreshMessage = (value) => message.getByText(value, { exact: true }).waitFor();
    const savedBefore = await page.evaluate(() => window.config);
    await frame.getByRole("tab", { name: "智商检测", exact: true }).click();
    await iq.locator("#run-now-all:enabled").waitFor();

    await page.evaluate(() => {
      window.iqRefreshPrevious = {
        account_rows: window.statusResponse.account_rows,
        directory_total: window.statusResponse.directory_total,
        directory_last_read: window.statusResponse.directory_last_read,
      };
      window.holdIQRefresh = true;
      window.iqRefreshRows = [
        { id: 42, name: "变更后的宿主账号", state: "model_unavailable", state_label: "模型未确认", can_check: false },
        { id: 999, name: "本次读取的新账号", state: "normal", state_label: "正常", can_check: true },
      ];
    });
    await settingsTab.click();
    const interval = iq.locator("#interval-minutes");
    await interval.fill("93");
    await accountsTab.click();
    await page.clock.runFor(10000);
    assert.equal(await page.evaluate(() => window.saved.length), 0, "Passive status polling must not submit refresh or detection");
    await rows.locator('[data-account-id="42"]').getByRole("button").click();
    const firstDetection = await savedConfig(page, 1);
    assert.deepEqual(firstDetection.manual_account_ids, [42]);
    await refresh.click();
    await refreshMessage("正在重新读取宿主账号并确认模型…");
    const requested = await savedConfig(page, 2);
    assert.equal(requested.refresh_runtime_id, "runtime-fixture");
    assert.match(requested.refresh_request_id, /^[0-9a-f]{32}$/u);
    assert.equal(requested.interval_minutes, savedBefore.interval_minutes);
    assert.equal(requested.auto_login.interval_seconds, savedBefore.auto_login.interval_seconds);
    assert.equal(Object.hasOwn(requested, "manual_request_id"), false);
    assert.equal(Object.hasOwn(requested, "manual_account_ids"), false);
    assert.equal(Object.hasOwn(requested, "clear_records_request_id"), false);
    assert.equal(Object.hasOwn(requested.auto_login, "action_request_id"), false);
    assert.equal(await refresh.isDisabled(), true);
    assert.equal(await run.isDisabled(), true);
    assert.equal(await rows.locator("button:enabled").count(), 0);
    await refresh.evaluate((button) => button.click());
    await run.evaluate((button) => button.click());
    assert.equal(await page.evaluate(() => window.saved.length), 2);

    await page.evaluate(() => {
      window.holdIQRefresh = false;
      window.completeIQRefresh();
    });
    await page.clock.runFor(2000);
    await refreshMessage("宿主账号已刷新。");
    await rows.getByText("本次读取的新账号 (#999)", { exact: true }).waitFor();
    const changed = rows.locator('[data-account-id="42"]').filter({ hasText: "变更后的宿主账号" });
    assert.equal(await changed.getByRole("button").isDisabled(), true);
    assert.equal(await changed.getByText("模型未确认", { exact: true }).count(), 1);
    assert.equal(await run.isEnabled(), true);
    await screenshot(page, "iq-account-freshness-desktop.png");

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
    const statusReads = await page.evaluate(() => window.requests.filter((request) => request.type === "plugin.status").length);
    await page.clock.runFor(10000);
    assert.ok(await page.evaluate((before) => window.requests.filter((request) => request.type === "plugin.status").length > before, statusReads));
    assert.equal(await rows.getByText("本次读取的新账号 (#999)", { exact: true }).count(), 1);
    assert.equal(await rows.getByText("通过账号 (#42)", { exact: true }).count(), 0);
    await page.evaluate(() => Object.assign(window.statusResponse, window.iqRefreshNewest, { directory_loading: true }));
    const beforeBackgroundPoll = await page.evaluate(() => window.requests.filter((request) => request.type === "plugin.status").length);
    await page.clock.runFor(10000);
    assert.ok(await page.evaluate((before) => window.requests.filter((request) => request.type === "plugin.status").length > before, beforeBackgroundPoll));
    await refreshMessage("宿主账号已刷新。");
    assert.equal(await refresh.isEnabled(), true, "Background model scanning must not block manual refresh");
    assert.equal(await run.isEnabled(), true);
    await page.evaluate(() => { window.statusResponse.directory_loading = false; });
    await settingsTab.click();
    assert.equal(await interval.inputValue(), "93");
    await accountsTab.click();

    await rows.locator('[data-account-id="999"]').getByRole("button").click();
    const secondDetection = await savedConfig(page, 3);
    assert.deepEqual(secondDetection.manual_account_ids, [999]);
    assert.equal(Object.hasOwn(secondDetection, "refresh_request_id"), false);

    await frame.getByRole("tab", { name: "掉线巡检", exact: true }).click();
    const login = frame.locator("#module-login");
    await login.locator("#platform-refresh").click();
    const loginRefresh = await savedConfig(page, 4);
    assert.equal(loginRefresh.auto_login.action_type, "refresh");
    assert.equal(Object.hasOwn(loginRefresh, "manual_request_id"), false);
    assert.equal(Object.hasOwn(loginRefresh, "manual_account_ids"), false);
    assert.equal(Object.hasOwn(loginRefresh, "refresh_request_id"), false);
    await login.locator("#platform-refresh-message").getByText("平台账号已刷新", { exact: true }).waitFor();

    await frame.getByRole("tab", { name: "智商检测", exact: true }).click();
    await page.evaluate(() => { window.iqRefreshFailure = "宿主账号实时读取失败"; });
    await refresh.click();
    const failed = await savedConfig(page, 5);
    assert.notEqual(failed.refresh_request_id, requested.refresh_request_id);
    await refreshMessage("宿主账号实时读取失败");
    await rows.getByText("暂未取得宿主目录账号。", { exact: true }).waitFor();
    assert.equal(await rows.locator("button").count(), 0);
    assert.equal(await run.isDisabled(), true);
    assert.equal(await refresh.isEnabled(), true);
    assert.equal(await page.evaluate(() => window.requests.filter(({ type }) => type === "config.save").length), 5);
    for (const name of ["manual_request_id", "manual_account_ids", "clear_records_request_id"]) {
      assert.equal(Object.hasOwn(failed, name), false);
    }
    assert.equal(Object.hasOwn(failed.auto_login, "action_request_id"), false);
  } finally {
    await page.close();
  }
}

module.exports = { testIQFreshness };
