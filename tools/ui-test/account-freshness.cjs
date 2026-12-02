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
const freshQuota = taggedJob("usage", "done", {
  profile: { ...profile, plan_type: "team", checked_at: later, status_source: "upstream_quota" },
  usage: { five_hour: { utilization: 26 } },
}, later);
const olderUsage = taggedJob("usage", "done", {
  profile: { ...profile, plan_type: "free", checked_at: current, status_source: "upstream_quota" },
  usage: { five_hour: { utilization: 10 } },
}, current);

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
      accounts: [profile, { ...profile, account_status: "banned", checked_at: "unknown" }], action_jobs: [oldLogin, unverifiedPlan] });
    await frame.locator("#modules").getByRole("tab", { name: "掉线巡检", exact: true }).click();
    await expectPlatform({ 3: "plus", 4: "2027-06-01", 6: "可用" });
    await expectWarehouse({ link: "已关联", status: "正常", plan: "plus", expiry: "2027-06-01", usage: "未查询" });

    const listingAfterQuota = { ...stored, checked_at: "2026-12-02T03:48:00Z" };
    await update({ platform_accounts: [listingAfterQuota],
      accounts: [{ ...profile, account_status: "banned" }], action_jobs: [oldLogin, freshQuota, olderUsage] });
    await expectPlatform({ 3: "team", 4: "未知", 5: "5小时 26%", 6: "可用" });
    await expectWarehouse({ status: "正常", plan: "team", expiry: "未知", usage: "5小时 26%" });

    await update({ action_jobs: [freshQuota, taggedJob("usage", "failed", {}, "2026-12-02T03:49:00Z")] });
    await expectWarehouse({ plan: "team", usage: "未查询" });
    await update({ action_jobs: [freshQuota, taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00Z")] });
    await expectPlatform({ 3: "未知", 4: "未知" });
    await expectWarehouse({ plan: "未知", expiry: "未知" });

    const successfulRetry = taggedJob("usage", "done", {
      profile: { ...freshQuota.result.profile, plan_type: "business", checked_at: "2026-12-02T03:50:00Z" },
      usage: { five_hour: { utilization: 30 } },
    }, "2026-12-02T03:50:00.700Z");
    await update({ action_jobs: [successfulRetry,
      taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00.400Z"),
      taggedJob("usage", "failed", undefined, "2026-12-02T03:50:00.400Z")] });
    await expectPlatform({ 3: "business", 4: "未知" });
    await expectWarehouse({ plan: "business", usage: "5小时 30%" });

    const recreated = { ...stored, id: 99, plan_type: "free", subscription_expires_at: "", checked_at: later };
    await update({ platform_accounts: [recreated], action_jobs: [freshQuota,
      taggedJob("plan", "failed", undefined, "2026-12-02T03:50:00Z"),
      taggedJob("usage", "failed", {}, "2026-12-02T03:50:00Z")] });
    await expectPlatform({ 3: "free", 4: "未知", 6: "未知" });
    await expectWarehouse({ link: "已关联", plan: "free", usage: "未查询" });
    await update({ platform_accounts: [recreated, { ...stored, login_issue: "identity_ambiguous" }], platform_total: 2 });
    await expectWarehouse({ link: "未关联", status: "未知", plan: "未查询", usage: "未查询" });

    const originalConfig = await page.evaluate(() => window.config.auto_login);
    await tabs("巡检设置").click();
    await login.locator("#interval-seconds").fill("90");
    const nextDirectory = { platform_accounts: [{ ...recreated, plan_type: "host-old" },
      { ...stored, id: 100, email: "warehouse-2@example.test", plan_type: "host-old" }], platform_total: 2,
      platform_last_read: "2026-12-02T03:51:00Z", platform_error: "", platform_loading: false };
    await page.evaluate((directory) => {
      window.holdLoginAction = true;
      window.refreshDirectory = directory;
    }, nextDirectory);
    const warehouseRefresh = login.locator("#warehouse-refresh");
    const platformRefresh = login.locator("#platform-refresh");
    await tabs("账号仓库").click();
    await warehouseRefresh.click();
    await login.locator("#warehouse-refresh-message").getByText("正在刷新平台账号…", { exact: true }).waitFor();
    await page.waitForFunction(() => window.saved.length === 1);
    await tabs("平台账号").click();
    await login.locator("#account-status-rows").getByText("正在读取平台账号", { exact: true }).waitFor();
    assert.equal(await platformRefresh.isDisabled(), true);
    assert.equal(await warehouseRefresh.isDisabled(), true);
    await platformRefresh.evaluate((button) => button.click());
    const commands = await page.evaluate(() => window.saved.map((saved) => saved.auto_login));
    assert.equal(commands.length, 1);
    assert.equal(commands[0].action_type, "refresh");
    assert.equal(commands[0].action_runtime_id, "login-runtime-fixture");
    assert.ok(commands[0].action_request_id);
    assert.equal(Object.hasOwn(commands[0], "action_email"), false);
    assert.equal(commands[0].interval_seconds, originalConfig.interval_seconds);
    assert.deepEqual(commands[0].login_accounts, originalConfig.login_accounts);

    await page.evaluate(() => {
      window.holdLoginAction = false;
      const status = window.statusResponse.auto_login;
      Object.assign(status, window.refreshDirectory, { running: false });
      const finished_at = new Date().toISOString();
      Object.assign(status.action_jobs.at(-1), { status: "done", finished_at,
        message: "平台账号已刷新；1 个账号实时查询失败，请检查账号授权或上游连接",
        result: { profiles: [
          { id: 99, email: "warehouse-1@example.test", plan_type: "pro", subscription_expires_at: "",
            account_status: "available", checked_at: finished_at, status_source: "upstream_quota",
            usage: { five_hour: { utilization: 0 } } },
          { id: 100, email: "warehouse-2@example.test", plan_type: "", subscription_expires_at: "",
            checked_at: finished_at, status_source: "upstream_quota_unavailable", profile_error: "quota_unavailable" },
        ] } });
    });
    await login.locator("#platform-refresh-message").getByText(/1 个账号实时查询失败/u).waitFor();
    assert.match(await login.locator("#platform-refresh-message").getAttribute("class"), /error/u);
    await expectPlatform({ 3: "pro", 4: "未知", 5: "5小时 0%", 6: "可用" });
    const failedPlatform = login.locator("#account-status-rows tr").filter({ hasText: "warehouse-2@example.test" });
    for (const index of [3, 4, 5, 6]) assert.equal(await failedPlatform.locator("td").nth(index).innerText(),
      index === 6 ? "未知\n上游实时查询失败" : "未知");
    await screenshot(page, "platform-account-freshness-desktop.png");
    await expectWarehouse({ link: "已关联", plan: "pro", expiry: "未知", usage: "5小时 0%" });
    await login.locator("#warehouse-refresh-message").getByText(/1 个账号实时查询失败/u).waitFor();
    const failedWarehouse = login.locator("#warehouse-rows tr").filter({ hasText: "warehouse-2@example.test" });
    for (const field of ["status", "plan", "expiry", "usage"]) {
      assert.equal(await failedWarehouse.locator(`[data-warehouse-field="${field}"]`).innerText(), "未知");
    }
    await screenshot(page, "warehouse-account-freshness-desktop.png");
    await tabs("巡检设置").click();
    assert.equal(await login.locator("#interval-seconds").inputValue(), "90");

    await page.evaluate(() => { window.failLoginAction = true; });
    await tabs("平台账号").click();
    await platformRefresh.click();
    await login.locator("#platform-refresh-message").getByText("fixture 账号操作失败", { exact: true }).waitFor();
    await login.locator("#account-status-rows").getByText("平台账号读取失败，fixture 目录读取失败", { exact: true }).waitFor();
    await expectWarehouse({ link: "未知", status: "未知", plan: "未查询", usage: "未查询" });
    assert.equal(await warehouseRefresh.isEnabled(), true);
  } finally {
    await page.close();
  }
}

module.exports = { testAccountFreshness };
