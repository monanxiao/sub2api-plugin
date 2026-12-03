"use strict";
const assert = require("node:assert/strict");

const email = "warehouse-1@example.test";
const older = "2026-12-01T03:45:00Z";
const current = "2026-12-02T03:45:00Z";
const later = "2026-12-02T03:46:00Z";
const stored = {
  id: 10, email, name: "宿主账号", status: "active", auth_status: "normal", login_available: true,
  plan_type: "plus", subscription_expires_at: "2027-06-01", checked_at: current,
  status_source: "host_saved_credentials",
};
const profile = {
  id: 10, email, account_status: "available", checked_at: current, status_source: "accounts_check",
};
const taggedJob = (action, status, result, finished_at) => ({ email, account_id: 10, action, status, result, finished_at });
const oldLogin = taggedJob("login", "failed", {
  profile: { ...profile, account_status: "banned", plan_type: "free", subscription_expires_at: "2027-01-01",
    status_source: "upstream_error_code", checked_at: older },
}, older);
const unverifiedPlan = taggedJob("plan", "done", {
  profile: { ...profile, plan_type: "free", checked_at: "", status_source: "upstream_quota" },
}, "2026-12-02T03:55:00Z");
const freshQuota = taggedJob("plan", "done", {
  profile: { ...profile, plan_type: "team", checked_at: later, status_source: "upstream_quota" },
}, later);
const loginObservation = taggedJob("login", "done", {
  profile: { ...profile, plan_type: "free", subscription_expires_at: "2027-01-01", checked_at: later, status_source: "oauth_login" },
}, later);
const platformUsage = (percent, checked_at) => ({ status_source: "host_usage", five_hour: { utilization: percent }, checked_at });
const recordedUsage = taggedJob("usage", "done", {
  profile: { ...profile, account_status: "banned", plan_type: "free", checked_at: "2026-12-02T03:48:30Z", status_source: "host_usage" },
  usage: platformUsage(0, older),
}, "2026-12-02T03:48:30Z");
const legacyUsage = taggedJob("usage", "done", {
  profile: { ...profile, account_status: "banned", plan_type: "free", checked_at: "2026-12-02T03:48:40Z", status_source: "upstream_quota" },
  usage: { five_hour: { utilization: 10 } },
}, "2026-12-02T03:48:40Z");

async function testAccountFreshness(browser, origin, errors, { collectBrowserErrors, screenshot }) {
  const page = await browser.newPage({ viewport: { width: 1400, height: 800 } });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  try {
    await page.goto(`${origin}/login-accounts`);
    const frame = page.frameLocator("iframe");
    const login = frame.locator("#module-login");
    const tabs = (name) => login.getByRole("tab", { name, exact: true });
    const warehouse = login.locator("#warehouse-rows tr").filter({ hasText: email }).first();
    const platform = login.locator("#account-status-rows tr").filter({ hasText: email }).first();
    const warehouseCell = (key) => warehouse.locator(`[data-warehouse-field="${key}"]`);
    const platformCell = (index) => platform.locator("td").nth(index);
    const expectWarehouse = async (expected) => {
      await tabs("账号仓库").click();
      for (const [key, value] of Object.entries(expected)) await warehouseCell(key).getByText(value, { exact: true }).waitFor();
    };
    const expectPlatform = async (expected) => {
      await tabs("平台账号").click();
      for (const [index, value] of Object.entries(expected)) await platformCell(Number(index)).getByText(value, { exact: true }).waitFor();
    };
    const update = (changes) => page.evaluate((snapshot) => Object.assign(window.statusResponse.auto_login, snapshot), changes);

    await update({ platform_accounts: [stored], platform_total: 1, platform_last_read: current,
      accounts: [profile, { ...profile, account_status: "banned", checked_at: "unknown" }], action_jobs: [oldLogin, unverifiedPlan, loginObservation] });
    await frame.locator("#modules").getByRole("tab", { name: "掉线巡检", exact: true }).click();
    await expectPlatform({ 3: "plus", 4: "2027-06-01", 6: "可用" });
    await expectWarehouse({ link: "已关联", status: "正常", plan: "plus", expiry: "2027-06-01", usage: "未查询" });

    const listingAfterQuota = { ...stored, checked_at: "2026-12-02T03:48:00Z", usage: platformUsage(26, current) };
    await update({ platform_accounts: [listingAfterQuota],
      accounts: [profile], action_jobs: [oldLogin, freshQuota, legacyUsage] });
    await expectPlatform({ 3: "plus", 4: "2027-06-01", 5: "5小时 26%", 6: "可用" });
    await expectWarehouse({ status: "正常", plan: "plus", expiry: "2027-06-01", usage: "5小时 26%" });
    assert.equal(await warehouseCell("expiry").getAttribute("title"), "宿主账号记录");
    assert.match(await warehouseCell("usage").getAttribute("title"), /平台账号用量\n采样时间 .*11:45/u);

    await update({ platform_accounts: [{ ...listingAfterQuota, plan_type: "team", subscription_expires_at: "2027-08-01" }],
      action_jobs: [oldLogin, freshQuota, recordedUsage, legacyUsage] });
    await expectPlatform({ 3: "team", 4: "2027-08-01", 5: "5小时 0%", 6: "可用" });
    await expectWarehouse({ status: "正常", plan: "team", expiry: "2027-08-01", usage: "5小时 0%" });
    assert.match(await warehouseCell("usage").getAttribute("title"), /平台账号用量\n采样时间 .*11:45/u);

    await update({ action_jobs: [freshQuota, recordedUsage, taggedJob("usage", "failed", {}, "2026-12-02T03:49:00Z")] });
    await expectWarehouse({ status: "正常", plan: "team", usage: "未知" });
    await update({ action_jobs: [freshQuota, taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00Z")] });
    await expectPlatform({ 3: "team", 4: "2027-08-01" });
    await expectWarehouse({ plan: "team", expiry: "2027-08-01" });

    const successfulRetry = taggedJob("usage", "done", {
      profile: { ...recordedUsage.result.profile, checked_at: "2026-12-02T03:50:00.600Z" },
      usage: platformUsage(30),
    }, "2026-12-02T03:50:00.700Z");
    await update({ action_jobs: [freshQuota, successfulRetry,
      taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00.400Z"),
      taggedJob("usage", "failed", undefined, "2026-12-02T03:50:00.400Z")] });
    await expectPlatform({ 3: "team", 4: "2027-08-01", 5: "5小时 30%" });
    await expectWarehouse({ plan: "team", expiry: "2027-08-01", usage: "5小时 30%" });
    assert.equal(await warehouseCell("usage").getAttribute("title"), "平台账号用量\n采样时间 未知");

    const recreated = { ...stored, id: 99, plan_type: "free", subscription_expires_at: "", token_expires_at: "2027-12-31", checked_at: later };
    await update({ platform_accounts: [recreated], action_jobs: [freshQuota,
      taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00Z"),
      taggedJob("usage", "failed", {}, "2026-12-02T03:50:00Z")] });
    await expectPlatform({ 3: "free", 4: "未知", 6: "未知" });
    await expectWarehouse({ link: "已关联", plan: "free", expiry: "未知", usage: "未查询" });
    await update({ platform_accounts: [recreated, { ...stored, login_issue: "identity_ambiguous" }], platform_total: 2 });
    await expectWarehouse({ link: "未关联", status: "未知", plan: "未查询", usage: "未查询" });

    const originalConfig = await page.evaluate(() => window.config.auto_login);
    await tabs("巡检设置").click();
    await login.locator("#interval-seconds").fill("90");
    const refreshedAt = "2026-12-02T03:51:00Z";
    const secondEmail = "warehouse-2@example.test";
    const previousAt = new Date(Date.now() - 60_000).toISOString();
    const previousQuota = { ...taggedJob("plan", "done", {
      profile: { ...freshQuota.result.profile, id: 99, plan_type: "business", checked_at: previousAt },
    }, previousAt), account_id: 99 };
    const previousUsage = { ...taggedJob("usage", "done", {
      profile: { ...recordedUsage.result.profile, id: 99, checked_at: previousAt },
      usage: platformUsage(26, older),
    }, previousAt), account_id: 99 };
    await update({ action_jobs: [previousQuota, previousUsage], accounts: [
      { id: 100, email: secondEmail, account_status: "banned", checked_at: previousAt, status_source: "accounts_check" },
    ] });
    const nextDirectory = { platform_accounts: [
      { ...recreated, plan_type: "team", subscription_expires_at: "2027-09-01", checked_at: refreshedAt },
      { ...stored, id: 100, email: secondEmail, plan_type: "", subscription_expires_at: "", checked_at: refreshedAt },
    ], platform_total: 2, platform_last_read: refreshedAt, platform_error: "", platform_loading: false };
    await page.evaluate((directory) => {
      window.holdLoginAction = true;
      window.refreshDirectory = directory;
    }, nextDirectory);
    const warehouseRefresh = login.locator("#warehouse-refresh");
    const platformRefresh = login.locator("#platform-refresh");
    const actionMessage = login.locator("#warehouse-action-message");
    const assertNoRefreshMessages = async () => {
      assert.equal(await login.locator("#warehouse-refresh-message, #platform-refresh-message").count(), 0);
      assert.doesNotMatch(await actionMessage.textContent(), /正在刷新平台账号|平台账号已刷新|fixture 账号操作失败/u);
    };
    await tabs("账号仓库").click();
    await warehouseRefresh.click();
    await page.waitForFunction(() => window.directoryReads.length === 1);
    await tabs("平台账号").click();
    await login.locator("#account-status-rows").getByText("正在读取平台账号", { exact: true }).waitFor();
    assert.equal(await platformRefresh.isDisabled(), true);
    assert.equal(await warehouseRefresh.isDisabled(), true);
    await assertNoRefreshMessages();
    await platformRefresh.evaluate((button) => button.click());
    const commands = await page.evaluate(() => window.directoryReads.map((saved) => saved.auto_login));
    assert.equal(commands.length, 1);
    assert.equal(await page.evaluate(() => window.saved.length), 0, "Refreshing never saves configuration");
    assert.equal(await page.evaluate(() => window.saveNotifications.length), 0);
    assert.equal(Object.hasOwn(commands[0], "action_type"), false);
    assert.equal(Object.hasOwn(commands[0], "action_runtime_id"), false);
    assert.equal(Object.hasOwn(commands[0], "action_request_id"), false);
    assert.equal(Object.hasOwn(commands[0], "action_email"), false);
    assert.equal(commands[0].interval_seconds, originalConfig.interval_seconds);
    assert.deepEqual(commands[0].login_accounts, originalConfig.login_accounts);

    await page.evaluate(() => {
      window.holdLoginAction = false;
      const status = window.statusResponse.auto_login;
      const finished_at = new Date().toISOString();
      Object.assign(status, window.refreshDirectory, { running: false, platform_refreshed_at: finished_at });
      const refresh = { ...status.action_jobs.at(-1), status: "done", finished_at, message: "平台账号已刷新" };
      // A legacy batch result must not override the directory just returned by the host.
      status.action_jobs.splice(-1, 1, { request_id: "legacy-batch-refresh-fixture", action: "refresh", status: "done", finished_at,
        result: { profiles: [{ id: 99, email: "warehouse-1@example.test", plan_type: "pro", checked_at: finished_at,
          account_status: "available", status_source: "upstream_quota", usage: { five_hour: { utilization: 0 } } }] },
      }, refresh);
    });
    await expectPlatform({ 3: "team", 4: "2027-09-01", 5: "未知", 6: "未知" });
    await login.locator("#platform-refresh:enabled").waitFor();
    await assertNoRefreshMessages();
    const secondPlatform = login.locator("#account-status-rows tr").filter({ hasText: secondEmail });
    for (const index of [3, 4, 5, 6]) assert.equal(await secondPlatform.locator("td").nth(index).innerText(), "未知");
    await screenshot(page, "platform-account-freshness-desktop.png");
    await expectWarehouse({ link: "已关联", status: "正常", plan: "team", expiry: "2027-09-01", usage: "未查询" });
    await login.locator("#warehouse-refresh:enabled").waitFor();
    await assertNoRefreshMessages();
    const secondWarehouse = login.locator("#warehouse-rows tr").filter({ hasText: secondEmail });
    assert.equal(await secondWarehouse.locator('[data-warehouse-field="status"]').innerText(), "正常");
    for (const field of ["plan", "expiry"]) {
      assert.equal(await secondWarehouse.locator(`[data-warehouse-field="${field}"]`).innerText(), "未知");
    }
    assert.equal(await secondWarehouse.locator('[data-warehouse-field="usage"]').innerText(), "未查询");
    await screenshot(page, "warehouse-account-freshness-desktop.png");

    // Simulate history eviction while the older account profile remains in the status snapshot.
    const updatedName = "宿主更新的账号名称";
    await page.evaluate(({ email, name }) => {
      const status = window.statusResponse.auto_login;
      status.action_jobs = [];
      status.platform_accounts.find((account) => account.email === email).name = name;
    }, { email: secondEmail, name: updatedName });
    await expectPlatform({ 3: "team", 4: "2027-09-01", 5: "未知", 6: "未知" });
    await secondPlatform.getByText(updatedName).waitFor();
    assert.equal(await secondPlatform.locator("td").nth(6).innerText(), "未知");
    await tabs("账号仓库").click();
    assert.equal(await secondWarehouse.locator('[data-warehouse-field="status"]').innerText(), "正常");

    await warehouse.locator('[data-warehouse-action="usage"]').click();
    await login.locator("#warehouse-action-message").getByText("账号操作完成。", { exact: true }).waitFor();
    await expectPlatform({ 3: "team", 4: "2027-09-01", 5: "5小时 25% · 7天 40%", 6: "未知" });
    await expectWarehouse({ status: "正常", plan: "team", expiry: "2027-09-01", usage: "5小时 25% · 7天 40%" });
    await tabs("巡检设置").click();
    assert.equal(await login.locator("#interval-seconds").inputValue(), "90");

    const rejection = "fixture 宿主拒绝刷新平台账号";
    await page.evaluate((message) => { window.testDenial = message; }, rejection);
    await tabs("账号仓库").click();
    await warehouseRefresh.click();
    await tabs("平台账号").click();
    const rejectedTable = login.locator("#account-status-rows").getByText(`平台账号读取失败，${rejection}`, { exact: true });
    await rejectedTable.waitFor();
    await login.locator("#platform-refresh:enabled").waitFor();
    assert.equal(await page.evaluate(() => window.directoryReads.length), 1);
    assert.equal(await login.getByText(rejection).count(), 1);
    assert.equal(await platform.count(), 0);
    assert.equal(await actionMessage.textContent(), "账号操作完成。");
    await assertNoRefreshMessages();

    await expectWarehouse({ link: "未知", status: "未知", plan: "未查询", usage: "未查询" });
    await tabs("平台账号").click();
    await rejectedTable.waitFor();

    const newerRead = new Date(Date.parse(refreshedAt) + 1000).toISOString();
    await update({ platform_last_read: newerRead });
    await expectPlatform({ 3: "team", 4: "2027-09-01" });
    assert.equal(await rejectedTable.count(), 0);
    assert.equal(await page.evaluate(() => window.directoryReads.length), 1);
    await assertNoRefreshMessages();
    await expectWarehouse({ link: "已关联", status: "正常", plan: "team", expiry: "2027-09-01" });

    await tabs("平台账号").click();
    await platformRefresh.click();
    await rejectedTable.waitFor();
    await page.evaluate(() => { window.testDenial = ""; });
    await platformRefresh.click();
    await page.waitForFunction(() => window.directoryReads.length === 2);
    await expectPlatform({ 3: "team", 4: "2027-09-01" });
    await login.locator("#platform-refresh:enabled").waitFor();
    await assertNoRefreshMessages();
    assert.equal(await rejectedTable.count(), 0);
    await expectWarehouse({ link: "已关联", status: "正常", plan: "team", expiry: "2027-09-01" });

    await page.evaluate(() => { window.failLoginAction = true; });
    await tabs("平台账号").click();
    await platformRefresh.click();
    await login.locator("#account-status-rows").getByText("平台账号读取失败，fixture 目录读取失败", { exact: true }).waitFor();
    await expectWarehouse({ link: "未知", status: "未知", plan: "未查询", usage: "未查询" });
    await login.locator("#warehouse-refresh:enabled").waitFor();
    await assertNoRefreshMessages();
  } finally {
    await page.close();
  }
}

module.exports = { testAccountFreshness };
