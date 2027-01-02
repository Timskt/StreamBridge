'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: operatorCode,
  STREAMBRIDGE_VIEWER_CODE: viewerCode, STREAMBRIDGE_TEST_BROWSER: browserPath,
  STREAMBRIDGE_SCREENSHOT_DIR: screenshotDir} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(operatorCode && viewerCode && operatorCode !== viewerCode);

const button = (scope, name) => scope.getByRole('button', {name, exact: true});

async function openStatus(page, code) {
  await page.goto(address, {waitUntil: 'domcontentloaded'});
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  if (await page.locator('#nav-toggle').isVisible()) await page.locator('#nav-toggle').click();
  await page.locator('#status').click();
  await page.locator('.target-state').first().waitFor();
}

async function policy(page, target, label) {
  await page.locator('.target-state').filter({hasText: target}).locator('.playback-policy').getByText(label, {exact: true}).waitFor();
}

async function submit(page, dialog) {
  const [response] = await Promise.all([
    page.waitForResponse('**/api/gb/playback'), button(dialog, '应用操作').click()
  ]);
  return response;
}

async function capture(page, name) {
  if (!screenshotDir) return;
  await fs.mkdir(screenshotDir, {recursive: true});
  await page.screenshot({path: path.join(screenshotDir, name + '.png'), animations: 'disabled'});
}

async function run() {
  const browser = await chromium.launch({headless: true, ...(browserPath ? {executablePath: browserPath} : {})});
  try {
    const desktop = await browser.newPage({viewport: {width: 1366, height: 900}});
    const mobile = await browser.newPage({viewport: {width: 390, height: 844}, hasTouch: true, isMobile: true});
    const readOnly = await browser.newPage({viewport: {width: 390, height: 844}, hasTouch: true, isMobile: true});
    const errors = [];
    for (const page of [desktop, mobile, readOnly]) {
      page.setDefaultTimeout(6000);
      page.on('pageerror', error => errors.push(error.name));
    }
    await openStatus(desktop, operatorCode);
    const first = desktop.locator('.target-state').filter({hasText: 'device-one'});
    const manage = button(first, '管理点播');
    await policy(desktop, 'device-one', '允许点播 · 默认');
    await policy(desktop, 'device-two', '点播已暂停 · 默认');
    await manage.press('Enter');
    const single = desktop.locator('#gb-playback[open]');
    await single.waitFor();
    assert.equal(await single.getByRole('checkbox').count(), 1);
    assert.equal(await single.getByRole('checkbox').isChecked(), true);
    assert.equal(await single.getByLabel('操作').inputValue(), 'pause');
    await desktop.keyboard.press('Escape');
    await single.waitFor({state: 'detached'});
    await desktop.waitForFunction(() => document.activeElement?.dataset.node === 'gb-target-playback');
    await manage.press('Enter');
    await capture(desktop, 'gb-playback-desktop');
    assert.equal((await submit(desktop, single)).status(), 200);
    await single.waitFor({state: 'detached'});
    await policy(desktop, 'device-one', '点播已暂停 · 临时设置');
    await policy(desktop, 'device-two', '点播已暂停 · 默认');

    await openStatus(mobile, operatorCode);
    await policy(mobile, 'device-one', '点播已暂停 · 临时设置');
    const batch = button(mobile, '批量管理点播');
    await batch.tap();
    const group = mobile.locator('#gb-playback[open]');
    assert.equal(await button(group, '应用操作').isDisabled(), true);
    await group.getByRole('checkbox').first().check();
    await group.getByRole('checkbox').last().check();
    await group.getByLabel('操作').selectOption('resume');
    const geometry = await group.evaluate(dialog => {
      const bounds = dialog.getBoundingClientRect();
      const row = dialog.querySelector('.gb-playback-choice').getBoundingClientRect();
      return bounds.left >= 0 && bounds.right <= innerWidth && bounds.top >= 0 && bounds.bottom <= innerHeight && row.height >= 44;
    });
    assert.ok(geometry, 'mobile dialog or checkbox rows do not fit');
    await capture(mobile, 'gb-playback-mobile');
    assert.equal((await submit(mobile, group)).status(), 200);
    await group.waitFor({state: 'detached'});
    await policy(mobile, 'device-one', '允许点播 · 临时设置');
    await policy(mobile, 'device-two', '允许点播 · 临时设置');

    await openStatus(readOnly, viewerCode);
    await policy(readOnly, 'device-two', '允许点播 · 临时设置');
    assert.equal(await button(readOnly, '批量管理点播').count(), 0);
    assert.equal(await button(readOnly, '管理点播').count(), 0);

    await batch.tap();
    await group.getByRole('checkbox').first().check();
    await group.getByRole('checkbox').last().check();
    await group.getByLabel('操作').selectOption('reset');
    const reset = await submit(mobile, group);
    assert.equal(reset.status(), 200);
    const stale = (await reset.json()).targets[0];
    await policy(mobile, 'device-one', '允许点播 · 默认');
    await policy(mobile, 'device-two', '点播已暂停 · 默认');
    await batch.tap();
    await group.getByRole('checkbox').first().check();
    const revised = await desktop.evaluate(target => request('gb/playback', undefined, {source: 'cam', action: 'resume', targets: [
      {id: target.id, device_id: target.device_id, revision: target.playback_revision}
    ]}), stale);
    assert.notEqual(revised.targets[0].playback_revision, stale.playback_revision);
    assert.equal((await submit(mobile, group)).status(), 409);
    await group.getByRole('alert').filter({hasText: '点播策略已变化'}).waitFor();
    assert.equal(await button(group, '应用操作').isDisabled(), true);
    await button(group, '取消').click();
    await group.waitFor({state: 'detached'});
    assert.deepEqual(errors, []);
    console.log('GB 点播管理通过 Chrome 1366 / 390 px：单路、批量、默认恢复、版本冲突、只读、键盘焦点和触摸。');
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  const safe = String(error.stack || error).replaceAll(operatorCode, '[redacted]').replaceAll(viewerCode, '[redacted]');
  console.error(safe);
  process.exitCode = 1;
});
