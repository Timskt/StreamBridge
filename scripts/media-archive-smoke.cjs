'use strict';

const assert = require('node:assert/strict');
const {createHash} = require('node:crypto');
const {mkdir} = require('node:fs/promises');
const {join} = require('node:path');
const {chromium} = require('playwright-core');
delete process.env.DEBUG;
delete process.env.PWDEBUG;

const {STREAMBRIDGE_ARCHIVE_URL: url, STREAMBRIDGE_HISTORY_CODE: historyCode, STREAMBRIDGE_ARCHIVE_CODE: archiveCode,
  STREAMBRIDGE_ARCHIVE_ITEM: fileName, STREAMBRIDGE_ARCHIVE_DIGEST: expectedDigest,
  STREAMBRIDGE_TEST_BROWSER: executablePath, STREAMBRIDGE_BROWSER_SCREENSHOTS: screenshots} = process.env;
if (!url || !historyCode || !archiveCode || !fileName || !expectedDigest) throw new Error('请运行 Go 本机录像集成测试。');

function instrumentHistory() {
  const original = CanvasRenderingContext2D.prototype.drawImage;
  const probe = document.createElement('canvas');
  probe.width = 24;
  probe.height = 16;
  const sample = probe.getContext('2d', {willReadFrequently: true});
  const stats = window.historySamples = {total: 0, changed: 0, maxGap: 0, last: 0};
  let previous;
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = original.apply(this, args);
    if (!this.canvas.closest('#video-preview') || !(args[0] instanceof ImageBitmap)) return result;
    const now = performance.now();
    if (stats.last) stats.maxGap = Math.max(stats.maxGap, now - stats.last);
    stats.last = now;
    stats.total++;
    original.call(sample, this.canvas, 0, 0, probe.width, probe.height);
    const pixels = sample.getImageData(0, 0, probe.width, probe.height).data;
    if (previous?.some((value, i) => Math.abs(value - pixels[i]) >= 12)) stats.changed++;
    previous = pixels;
    return result;
  };
}

async function login(page, code) {
  await page.goto(url, {waitUntil: 'domcontentloaded'});
  await page.locator('#code').fill(code);
  await page.getByRole('button', {name: '登录', exact: true}).click();
  await page.locator('#workspace').waitFor();
}

async function noOverflow(page, target) {
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
  if (target) assert.equal(await target.evaluate(e => e.scrollWidth <= e.clientWidth + 1), true);
}

async function tryRecording(browser, viewport, tag) {
  const context = await browser.newContext({viewport, acceptDownloads: true, isMobile: tag === 'mobile', hasTouch: tag === 'mobile'});
  try {
    const page = await context.newPage();
    await login(page, archiveCode);
    const open = page.getByRole('button', {name: '查看录像 camera#door', exact: true});
    await open.waitFor();
    assert.equal(await page.getByRole('heading', {name: '历史回放', exact: true}).count(), 0);
    assert.equal(await page.getByRole('button', {name: '预览', exact: true}).count(), 0);
    await open.click();
    const dialog = page.getByRole('dialog', {name: '已完成录像'});
    const download = dialog.getByRole('button', {name: '下载 ' + fileName, exact: true});
    await download.waitFor();
    assert.equal(await dialog.getByRole('button', {name: '关闭', exact: true}).evaluate(e => document.activeElement === e), true);
    assert.equal(await dialog.locator('p').first().innerText(), 'camera#door');
    assert.equal(await page.locator('#live-console').isHidden(), true);
    await noOverflow(page, dialog);
    if (screenshots) {
      await mkdir(screenshots, {recursive: true});
      await page.screenshot({path: join(screenshots, 'media-archive-' + tag + '.png')});
    }
    const completed = page.waitForEvent('download');
    await download.click();
    const saved = await completed;
    assert.match(saved.suggestedFilename(), /^loop-\d{8}T\d{6}\.\d{9}Z-\d+\.ps$/);
    const reader = await saved.createReadStream();
    const buffers = [];
    for await (const chunk of reader) buffers.push(chunk);
    const contents = Buffer.concat(buffers);
    assert.ok(contents.length > 4096, 'recording download was too short');
    assert.ok(contents.subarray(0, 4).equals(Buffer.from([0, 0, 1, 0xba])), 'recording download lacked PS pack header');
    assert.equal(createHash('sha256').update(contents).digest('hex'), expectedDigest, 'browser download differed from the decoded recording');
    if (tag === 'mobile') await dialog.getByRole('button', {name: '关闭', exact: true}).tap();
    else await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'detached'});
    assert.equal(await open.evaluate(e => document.activeElement === e), true, 'focus did not return to the opener');
    await saved.delete();
    console.log('archive ' + tag + ': authorised channel only; complete ' + contents.length + ' byte recording; focus restored');
  } finally { await context.close(); }
}

async function tryHistory(browser) {
  const context = await browser.newContext({viewport: {width: 1366, height: 900}});
  try {
    const page = await context.newPage();
    await page.addInitScript(instrumentHistory);
    await login(page, historyCode);
    assert.equal(await page.evaluate(() => isSecureContext), false);
    const viewer = page.getByRole('button', {name: '历史预览', exact: true});
    await viewer.waitFor();
    assert.equal(await page.getByRole('heading', {name: '本地录像', exact: true}).count(), 0);
    assert.equal(await page.getByRole('button', {name: '预览', exact: true}).count(), 0);
    const result = page.waitForResponse(resp => resp.url().includes('/api/source-history/replay?') && resp.url().includes('format=mjpeg'));
    await viewer.click();
    const response = await result;
    assert.equal(response.status(), 200);
    assert.equal(await response.headerValue('X-Preview-Max-Fps'), '8');
    await page.waitForFunction(() => window.historySamples.changed >= 6, undefined, {timeout: 14000});
    const stats = await page.evaluate(() => ({...window.historySamples}));
    assert.ok(stats.maxGap < 2500, 'history playback had an excessive frame gap');
    assert.ok((await page.locator('#video-preview .description').innerText()).includes('预览上限 8 帧/秒'));
    await page.getByRole('button', {name: '停止预览', exact: true}).click();
    await page.locator('#video-preview').waitFor({state: 'hidden'});
    await noOverflow(page);
    console.log('archive history HTTP LAN: ' + stats.total + ' decoded JPEG frames, ' + stats.changed + ' changed, longest gap ' + Math.round(stats.maxGap) + ' ms');
  } finally { await context.close(); }
}

async function tryHistorySnapshot(browser, viewport, tag) {
  const context = await browser.newContext({viewport, acceptDownloads: true, isMobile: tag === 'mobile', hasTouch: tag === 'mobile'});
  try {
    const page = await context.newPage();
    await login(page, historyCode);
    const open = page.getByRole('button', {name: '历史截图', exact: true});
    await open.click();
    const dialog = page.getByRole('dialog', {name: '历史截图', exact: true});
    const preview = dialog.getByRole('button', {name: '预览截图', exact: true});
    const download = dialog.getByRole('button', {name: '下载 JPEG', exact: true});
    const picture = dialog.getByRole('img', {name: 'camera 历史截图'});
    const status = dialog.getByRole('status');
    const mode = dialog.getByRole('combobox', {name: '截图时间', exact: true});
    assert.equal(await download.isDisabled(), true);
    await mode.selectOption('absolute');
    assert.equal(await dialog.getByLabel('本地日期和时间', {exact: true}).isVisible(), true);
    assert.equal(await dialog.getByLabel('距今秒数', {exact: true}).isHidden(), true);
    await mode.selectOption('relative');

    let pending = page.waitForResponse(resp => resp.url().includes('/api/source-history/snapshot?'));
    await preview.click();
    const first = await pending;
    assert.equal(first.status(), 200);
    const time = first.headers()['x-streambridge-capture-unix-ms'];
    assert.match(time, /^\d{13}$/);
    const size = () => picture.evaluate(async img => { await img.decode(); return [img.naturalWidth, img.naturalHeight]; });
    assert.deepEqual(await size(), [320, 180]);
    assert.match(await status.innerText(), /已定位到/);

    const cropSwitch = dialog.getByRole('checkbox', {name: '裁剪区域', exact: true});
    const switchAppearance = () => cropSwitch.evaluate(input => {
      const {width, height} = input.getBoundingClientRect();
      const style = getComputedStyle(input, '::before');
      return [width, height, style.width, style.transform];
    });
    assert.deepEqual(await switchAppearance(), [38, 22, '16px', 'none']);
    if (tag === 'mobile') await cropSwitch.tap();
    else await cropSwitch.press('Space');
    assert.equal(await cropSwitch.isChecked(), true);
    assert.deepEqual(await switchAppearance(), [38, 22, '16px', 'matrix(1, 0, 0, 1, 16, 0)']);
    await dialog.getByLabel('左边距（%）', {exact: true}).fill('75');
    await preview.click();
    assert.match(await status.innerText(), /区域超出画面/);
    await dialog.getByLabel('左边距（%）', {exact: true}).fill('25');
    await dialog.getByLabel('上边距（%）', {exact: true}).fill('25');
    pending = page.waitForResponse(resp => resp.url().includes('/api/source-history/snapshot?'));
    await preview.click();
    const cropped = await pending;
    assert.equal(cropped.status(), 200);
    assert.equal(new URL(cropped.url()).searchParams.get('at_unix_ms'), time);
    assert.equal(cropped.headers()['x-streambridge-capture-unix-ms'], time);
    assert.deepEqual(await size(), [160, 90]);
    await noOverflow(page, dialog);
    if (screenshots) {
      await mkdir(screenshots, {recursive: true});
      await page.screenshot({path: join(screenshots, 'history-snapshot-' + tag + '.png')});
    }

    const complete = page.waitForEvent('download');
    await download.click();
    const saved = await complete;
    assert.equal(saved.suggestedFilename(), 'streambridge-history-' + time + '-region.jpg');
    const buffers = [];
    for await (const chunk of await saved.createReadStream()) buffers.push(chunk);
    const reference = await context.request.get(cropped.url(), {headers: {Authorization: 'Bearer ' + historyCode}});
    assert.equal(reference.status(), 200);
    const digest = bytes => createHash('sha256').update(bytes).digest('hex');
    assert.equal(digest(Buffer.concat(buffers)), digest(await reference.body()), 'download differed from pinned request');
    await saved.delete();
    if (tag === 'mobile') await dialog.getByRole('button', {name: '关闭', exact: true}).tap();
    else await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'detached'});
    assert.equal(await open.evaluate(e => document.activeElement === e), true);
    console.log('history snapshot ' + tag + ': exact pinned 320×180 frame and 160×90 crop, JPEG download and focus restored');
  } finally { await context.close(); }
}

(async () => {
  const browser = await chromium.launch({executablePath, headless: true, args: ['--no-sandbox', '--no-proxy-server']});
  try {
    await tryRecording(browser, {width: 1366, height: 900}, 'desktop');
    await tryRecording(browser, {width: 390, height: 844}, 'mobile');
    await tryHistorySnapshot(browser, {width: 1366, height: 900}, 'desktop');
    await tryHistorySnapshot(browser, {width: 390, height: 844}, 'mobile');
    await tryHistory(browser);
  } finally { await browser.close(); }
})().catch(error => { console.error(error.message); process.exitCode = 1; });
