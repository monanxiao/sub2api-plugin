'use strict';

const assert = require('node:assert/strict');
const { version: manifestVersion } = require('../../manifest.source.json');

const projectURL = 'https://github.com/monanxiao/sub2api-plugin';
const releasesURL = `${projectURL}/releases`;
const [major, minor, patch] = manifestVersion.split('.');
const nextVersion = `${major}.${minor}.${Number(patch) + 1}`;
const defaultUpdateInfo = Object.freeze({
  current_version: manifestVersion, latest_version: manifestVersion, has_update: false,
  release_url: `${releasesURL}/tag/v${manifestVersion}`, last_checked: '2026-12-01T03:45:00Z',
  checking: false, error: '',
});

async function assertInlineCopyLayout(link, button, status) {
  const bounds = await Promise.all([link, button, ...(status ? [status] : [])].map((element) => element.boundingBox()));
  const [linkBounds, buttonBounds, statusBounds] = bounds;
  const centerY = ({ y, height }) => y + height / 2;
  assert.ok(linkBounds && buttonBounds, 'The link and its copy button are visible');
  assert.ok(buttonBounds.x > linkBounds.x + linkBounds.width, 'The copy button sits to the right of its link');
  assert.ok(Math.abs(centerY(buttonBounds) - centerY(linkBounds)) <= 1, 'The link and copy button are vertically centered');
  if (status) {
    assert.ok(statusBounds, 'The copy result is visible');
    assert.ok(statusBounds.x > buttonBounds.x + buttonBounds.width, 'The copy result sits to the right of its button');
    assert.ok(Math.abs(centerY(statusBounds) - centerY(buttonBounds)) <= 1, 'The copy result and button are vertically centered');
  }
}

async function testAbout(browser, origin, errors, { collectBrowserErrors, screenshot, desktopOnly = false }) {
  const page = await browser.newPage({ viewport: { width: 1100, height: 750 }, colorScheme: 'light' });
  page.setDefaultTimeout(7000);
  collectBrowserErrors(page, errors);
  const externalRequests = [];
  const popups = [];
  page.on('popup', (popup) => { popups.push(popup); });
  await page.context().route('**/*', (route) => {
    const url = route.request().url();
    if (new URL(url).origin === origin) return route.continue();
    externalRequests.push(url);
    return route.abort();
  });
  try {
    const iframeResponse = page.waitForResponse((response) => response.url().endsWith('/index.html'));
    await page.goto(origin);
    assert.equal(await page.locator('iframe').getAttribute('sandbox'), 'allow-scripts');
    assert.match((await iframeResponse).headers()['content-security-policy'], /(?:^|; )connect-src 'none'(?:;|$)/u);
    const frame = page.frameLocator('iframe');
    const top = frame.locator('#modules');
    const configTab = top.getByRole('tab', { name: '配置', exact: true });
    const aboutTab = top.getByRole('tab', { name: '关于', exact: true });
    const panel = frame.locator('#module-about');
    const project = panel.locator('#about-project-url');
    const currentVersion = panel.locator('#about-current-version');
    const versionStatus = panel.locator('#about-version-status');
    const release = panel.locator('#about-release-url');
    const copyURL = panel.locator('#about-copy-url');
    const copyStatus = panel.locator('#about-copy-status');
    const copyReleaseURL = panel.locator('#about-copy-release-url');
    const releaseCopyStatus = panel.locator('#about-release-copy-status');
    const address = frame.locator('#shared-admin-base-url');
    const password = frame.locator('#shared-admin-api-key');
    const draftAddress = 'https://draft.example.test';
    const draftKey = 'fixture-about-draft';
    const update = async (overrides) => {
      await page.evaluate((info) => { window.statusResponse.update_info = info; }, { ...defaultUpdateInfo, ...overrides });
      await aboutTab.click();
    };

    await configTab.click();
    await address.fill(draftAddress);
    await password.fill(draftKey);
    await configTab.press('ArrowRight');
    await panel.waitFor();
    assert.equal(await aboutTab.getAttribute('aria-selected'), 'true');
    await panel.getByRole('heading', { name: 'gpt工具包', exact: true }).waitFor();
    await panel.getByText('2182133474', { exact: true }).waitFor();
    await panel.getByText('作者将会持续更新，欢迎联系作者提需求。', { exact: true }).waitFor();
    assert.equal(await project.getAttribute('href'), projectURL);
    assert.equal(await project.innerText(), projectURL);
    for (const link of [project, release]) {
      assert.equal(await link.getAttribute('target'), '_blank');
      const rel = (await link.getAttribute('rel')).split(/\s+/u);
      assert.ok(rel.includes('noopener') && rel.includes('noreferrer'));
    }
    await currentVersion.filter({ hasText: manifestVersion }).waitFor();
    assert.equal(await currentVersion.innerText(), manifestVersion);
    await versionStatus.filter({ hasText: /^已是 GitHub 最新发布版本$/u }).waitFor();
    assert.equal(await release.isHidden(), true);
    assert.equal(await copyReleaseURL.isHidden(), true);
    assert.equal(await copyURL.isVisible(), true);
    assert.equal(await copyURL.innerText(), '复制链接');
    assert.equal(await copyStatus.innerText(), '');
    await assertInlineCopyLayout(project, copyURL);
    assert.equal(await panel.locator('#about-external').count(), 0);
    await panel.evaluate(() => {
      document.execCommand = (command) => {
        const input = document.activeElement;
        if (command !== 'copy' || input?.tagName !== 'INPUT' || !input.readOnly ||
            input.selectionStart !== 0 || input.selectionEnd !== input.value.length) return false;
        window.copiedFixtureURL = input.value;
        return true;
      };
    });
    await copyURL.click();
    await copyStatus.filter({ hasText: /^复制成功$/u }).waitFor();
    await assertInlineCopyLayout(project, copyURL, copyStatus);
    assert.equal(await panel.evaluate(() => window.copiedFixtureURL), projectURL);
    await project.click();
    assert.equal(await copyStatus.innerText(), '复制成功');
    assert.equal(await panel.getByText('当前宿主限制外链跳转，请复制地址在浏览器中访问。', { exact: true }).count(), 0);

    await update({ current_version: '0.3.19', latest_version: '0.3.12', has_update: false });
    await versionStatus.getByText('当前版本高于 GitHub 最新发布版本（0.3.12）', { exact: true }).waitFor();
    assert.equal(await currentVersion.innerText(), '0.3.19');
    assert.equal(await release.isHidden(), true);
    assert.equal(await copyReleaseURL.isHidden(), true);
    await screenshot(page, 'about-local-version-ahead-desktop.png');

    await update({ checking: true });
    await versionStatus.getByText('正在检查版本更新…', { exact: true }).waitFor();
    await update({ latest_version: '', release_url: '' });
    await versionStatus.getByText('暂未发布正式版本', { exact: true }).waitFor();

    const availableRelease = `${releasesURL}/tag/v${nextVersion}`;
    const availableUpdate = { latest_version: nextVersion, has_update: true, release_url: availableRelease };
    const availableLabel = `有新版本 ${nextVersion}，点击查看`;
    await update(availableUpdate);
    await release.filter({ hasText: availableLabel }).waitFor();
    assert.equal(await release.innerText(), availableLabel);
    assert.equal(await release.getAttribute('href'), availableRelease);
    assert.equal(await release.evaluate((node) => node.classList.contains('about-new-version')), true);
    assert.equal(await versionStatus.isHidden(), true);
    await screenshot(page, 'about-new-version.png');
    await release.click();
    assert.equal(await copyReleaseURL.isVisible(), true);
    assert.equal(await releaseCopyStatus.innerText(), '');
    await assertInlineCopyLayout(release, copyReleaseURL);
    await copyReleaseURL.click();
    await releaseCopyStatus.filter({ hasText: /^复制成功$/u }).waitFor();
    await assertInlineCopyLayout(release, copyReleaseURL, releaseCopyStatus);
    assert.equal(await panel.evaluate(() => window.copiedFixtureURL), availableRelease);
    await copyURL.click();
    assert.equal(await panel.evaluate(() => window.copiedFixtureURL), projectURL, 'Release links never change the project copy target');
    await screenshot(page, 'about-copy-link.png');

    await update({ ...availableUpdate, error: 'fixture GitHub request failed' });
    await versionStatus.filter({ hasText: /显示上次结果/u }).waitFor();
    assert.equal(await release.isVisible(), true);
    assert.equal(await release.getAttribute('href'), availableRelease);

    await update({ error: 'fixture GitHub request failed' });
    await versionStatus.filter({ hasText: /^暂时无法检查更新，请稍后重试。$/u }).waitFor();
    assert.equal(await release.isHidden(), true);

    await update({ ...availableUpdate, release_url: `https://example.test/releases/v${nextVersion}` });
    await release.filter({ hasText: availableLabel }).waitFor();
    assert.equal(await release.getAttribute('href'), `${releasesURL}/latest`);

    await copyReleaseURL.click();
    assert.equal(await panel.evaluate(() => window.copiedFixtureURL), `${releasesURL}/latest`);
    await panel.evaluate(() => { document.execCommand = () => false; });
    await copyURL.click();
    await copyStatus.filter({ hasText: /^复制失败，请手动复制链接。$/u }).waitFor();
    assert.equal(await copyURL.evaluate((button) => document.activeElement === button), true);
    await panel.evaluate(() => { document.execCommand = () => { throw new Error('Fixture copy denied'); }; });
    await copyURL.click();
    assert.equal(await copyStatus.innerText(), '复制失败，请手动复制链接。');
    assert.equal(await panel.evaluate(() => document.querySelectorAll('input[style*="-9999px"]').length), 0);

    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      const { actual, danger } = await release.evaluate((link) => {
        const sample = document.createElement('span');
        sample.style.color = 'var(--danger)';
        link.after(sample);
        const colors = { actual: getComputedStyle(link).color, danger: getComputedStyle(sample).color };
        sample.remove();
        return colors;
      });
      assert.equal(actual, danger, `New version emphasis in ${colorScheme} mode`);
      assert.notEqual(actual, await project.evaluate((link) => getComputedStyle(link).color));
      for (const width of desktopOnly ? [1100] : [1100, 390, 320]) {
        await page.setViewportSize({ width, height: 750 });
        for (const element of [frame.locator('body'), top, panel]) {
          assert.equal(await element.evaluate((node) => node.scrollWidth <= node.clientWidth + 1), true,
            `No horizontal overflow at ${width}px in ${colorScheme} mode`);
        }
      }
    }

    await aboutTab.press('ArrowLeft');
    assert.equal(await configTab.getAttribute('aria-selected'), 'true');
    assert.equal(await panel.isHidden(), true);
    assert.equal(await address.inputValue(), draftAddress);
    assert.equal(await password.inputValue(), draftKey);
    assert.equal(await page.evaluate(() => window.saved.length), 0);
    const messageTypes = await page.evaluate(() => [...new Set(window.requests.map(({ type }) => type))].sort());
    assert.deepEqual(messageTypes, ['config.load', 'plugin.status', 'sub2api.plugin.ready', 'ui.resize']);
    assert.deepEqual(popups, []);
    assert.deepEqual(externalRequests, []);
  } finally {
    await page.close();
  }
}

module.exports = { defaultUpdateInfo, testAbout };
