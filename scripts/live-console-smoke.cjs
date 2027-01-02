'use strict';

const assert = require('node:assert/strict');
const {mkdtemp, readFile, rm} = require('node:fs/promises');
const {tmpdir} = require('node:os');
const {join} = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const {STREAMBRIDGE_LIVE_URL: lan, STREAMBRIDGE_LIVE_TLS_URL: tls, STREAMBRIDGE_LIVE_CODE: code,
  STREAMBRIDGE_VIEWER_CODE: viewer, STREAMBRIDGE_SECOND_VIEWER_CODE: secondViewer,
  STREAMBRIDGE_TEST_BROWSER: executablePath, STREAMBRIDGE_BROWSER_SCREENSHOTS: screenshots} = process.env;
if (!lan || !tls || !code || !viewer || !secondViewer || !lan.startsWith('http://') || !tls.startsWith('https://127.0.0.1:')) {
  throw new Error('use the local Go live console test to start the gateway and test camera');
}

const button = (page, name) => page.getByRole('button', {name, exact: true});
const screen = page => page.locator('.live-console');
const viewport = page => page.locator('#live-viewport');
const picture = page => page.locator('#live-preview-picture');
const zoom = page => page.locator('.live-digital-zoom input');
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));

async function until(label, predicate, timeout = 8000) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    if (await predicate()) return;
    await delay(90);
  }
  throw new Error(label);
}

async function state(page, action) {
  return page.evaluate(async ({code, action}) => {
    const response = await fetch('/__console_test/state' + (action ? '?action=' + action : ''), {
      headers: {Authorization: 'Bearer ' + code}, method: action ? 'POST' : 'GET'
    });
    return response.json();
  }, {code, action});
}

function instrument() {
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  const stats = window.consoleFrames = {count: 0, changed: 0, maxGap: 0, last: 0, transport: ''};
  const canvas = document.createElement('canvas');
  canvas.width = 16;
  canvas.height = 9;
  const probe = canvas.getContext('2d', {willReadFrequently: true});
  let previous;
  CanvasRenderingContext2D.prototype.drawImage = function (source, ...args) {
    const result = draw.call(this, source, ...args);
    if (this.canvas.id !== 'live-preview-picture') return result;
    const now = performance.now();
    stats.count++;
    if (stats.last) stats.maxGap = Math.max(stats.maxGap, now - stats.last);
    stats.last = now;
    stats.transport = source instanceof ImageBitmap ? 'MJPEG' : 'WebCodecs';
    draw.call(probe, this.canvas, 0, 0, canvas.width, canvas.height);
    const pixels = probe.getImageData(0, 0, canvas.width, canvas.height).data;
    if (previous?.some((value, i) => Math.abs(value - pixels[i]) > 12)) stats.changed++;
    previous = pixels;
    return result;
  };
}

async function login(page, url, loginCode, secure) {
  await page.addInitScript(instrument);
  await page.goto(url, {waitUntil: 'domcontentloaded'});
  assert.equal(await page.evaluate(() => window.isSecureContext), secure);
  await unlock(page, loginCode);
}

async function unlock(page, loginCode) {
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await navigate(page, 'live-console');
}

const savedPresets = page => screen(page).locator('.live-preset-card [data-apply-preset]');

async function savePreset(page, name) {
  await button(page, '保存预览预置位').click();
  const dialog = page.getByRole('dialog', {name: '保存本地预置位'});
  await dialog.getByRole('textbox').fill(name);
  await dialog.getByRole('button', {name: '确定'}).click();
  await savedPresets(page).getByText(name, {exact: true}).waitFor();
}

async function lockConsole(page) {
  await button(page, '锁定').click();
  await page.locator('#login').waitFor();
  await until('lock did not release preview', async () => (await state(page)).active === 0);
}

async function navigate(page, id) {
  if (await page.locator('#nav-toggle').isVisible()) await page.locator('#nav-toggle').click();
  await page.locator('#' + id).click();
}

async function stats(page) {
  return page.evaluate(() => ({...window.consoleFrames}));
}

async function waitForFrames(page, changes = 5) {
  const start = await stats(page);
  await until('preview did not show sustained changing video', async () => {
    const media = await stats(page);
    return media.changed >= start.changed + changes && await picture(page).isVisible();
  }, 10500);
  assert.equal(await viewport(page).getAttribute('aria-busy'), null);
  return stats(page);
}

async function layout(page, tag) {
  const panel = screen(page);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, 'page has horizontal overflow');
  assert.ok((await viewport(page).boundingBox()).height >= 170);
  for (const label of ['停止预览', '截图', '保存预览预置位', '框选区域']) {
    const size = await panel.getByRole('button', {name: label, exact: true}).boundingBox();
    assert.ok(size && size.width > 36 && size.height >= 37, 'missing usable ' + label);
  }
  if (screenshots) {
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.screenshot({path: join(screenshots, tag + '.png')});
  }
}

async function drawBox(page) {
  await button(page, '框选区域').click();
  const bounds = await page.locator('.live-picture').boundingBox();
  await page.mouse.move(bounds.x + bounds.width * .25, bounds.y + bounds.height * .22);
  await page.mouse.down();
  await page.mouse.move(bounds.x + bounds.width * .65, bounds.y + bounds.height * .62, {steps: 6});
  await page.mouse.up();
  assert.equal(await page.locator('.live-region').isVisible(), true);
}

async function touchGestures(page) {
  const cdp = await page.context().newCDPSession(page);
  async function touch(type, ...touchPoints) {
    await cdp.send('Input.dispatchTouchEvent', {type, touchPoints});
    // Headless Chromium can acknowledge a touch before delivering its pointer events.
    await page.evaluate(() => new Promise(requestAnimationFrame));
  }
  const select = button(page, '框选区域');
  const region = page.locator('.live-region');
  const frame = picture(page);
  const before = await stats(page);
  const width = page.viewportSize().width;
  const close = (value, expected, label) => assert.ok(Math.abs(value - expected) <= 2,
    width + ' px ' + label + ': ' + value + ' vs ' + expected);
  try {
    // Leave room for the sticky toolbar while keeping the selection button on screen.
    const scroll = await viewport(page).evaluate(node => {
      const top = document.querySelector('.toolbar').getBoundingClientRect().bottom;
      window.scrollBy(0, node.getBoundingClientRect().top - top - 80);
      return scrollY;
    });
    const surface = await page.locator('.live-picture').boundingBox();
    const cx = surface.x + surface.width / 2, cy = surface.y + surface.height / 2;
    const point = (x, y, id = 1) => ({x: cx + x, y: cy + y, id});
    const start = point(-surface.width * .25, -surface.height * .28);
    const end = point(surface.width * .15, surface.height * .12);
    assert.ok(await frame.evaluate((canvas, points) => points.every(pt => document.elementFromPoint(pt.x, pt.y) === canvas),
      [start, end, point(-58, 0), point(58, 0)]), 'touch points obscured on ' + width + ' px');

    await select.tap();
    await touch('touchStart', start);
    await touch('touchMove', end);
    assert.equal(await region.isVisible(), true);
    await touch('touchCancel');
    assert.equal(await region.isVisible(), false);
    assert.equal(await select.getAttribute('aria-pressed'), 'false');
    assert.equal(await button(page, '框选区域，更多操作').isVisible(), false);
    assert.equal(await page.evaluate(() => scrollY), scroll, 'canceling a selection scrolled the page');

    // Reverse contact order on the narrow viewport. A second finger takes over an unfinished region.
    const sign = width === 320 ? -1 : 1;
    await select.tap();
    const anchor = point(20 - sign * 20, -12);
    await touch('touchStart', point(-35, 25));
    await touch('touchMove', anchor);
    assert.equal(await region.isVisible(), true);
    await touch('touchStart', anchor, point(20 + sign * 20, -12, 2));
    assert.equal(await region.isVisible(), false);
    assert.equal(await select.getAttribute('aria-pressed'), 'false');
    await touch('touchMove', point(32 - sign * 40, 10), point(32 + sign * 40, 10, 2));
    const moved = await frame.boundingBox();
    close(moved.width, surface.width * 2, 'moving pinch magnification');
    close(moved.x + moved.width / 2, cx + 32 - 2 * 20, 'moving pinch anchor X');
    close(moved.y + moved.height / 2, cy + 10 + 2 * 12, 'moving pinch anchor Y');
    await touch('touchCancel');
    assert.equal(await button(page, '框选区域，更多操作').isVisible(), false);
    await button(page, '复位').tap();

    // A symmetric pinch must keep the center fixed.
    const fingers = (x, y = 0) => [point(-sign * x, -sign * y), point(sign * x, sign * y, 2)];
    await touch('touchStart', ...fingers(20));
    await touch('touchMove', ...fingers(58));
    assert.ok(Number(await zoom(page).inputValue()) > 1.5);
    const expanded = await frame.boundingBox();
    close(expanded.width, surface.width * 58 / 20, 'pinch magnification');
    close(expanded.x + expanded.width / 2, cx, 'pinch center X');
    close(expanded.y + expanded.height / 2, cy, 'pinch center Y');
    await touch('touchMove', ...fingers(30, 40));
    const diagonal = await frame.boundingBox();
    close(diagonal.width, surface.width * 50 / 20, 'diagonal pinch magnification');
    close(diagonal.x + diagonal.width / 2, cx, 'diagonal center X');
    close(diagonal.y + diagonal.height / 2, cy, 'diagonal center Y');
    // Vertical and horizontal spans are measured in the same CSS pixels.
    const vertical = fingers(0, 58);
    await touch('touchMove', ...vertical);
    const rotated = await frame.boundingBox();
    close(rotated.width, expanded.width, 'rotation changed magnification');
    close(rotated.x, expanded.x, 'rotation moved X');
    close(rotated.y, expanded.y, 'rotation moved Y');
    await touch('touchEnd', vertical[1]);
    await touch('touchMove', point(28, vertical[0].y - cy + sign * 18));
    const panned = await frame.boundingBox();
    close(panned.x, rotated.x + 28, 'remaining finger pan X');
    close(panned.y, rotated.y + sign * 18, 'remaining finger pan Y');
    close(panned.width, rotated.width, 'remaining finger changed magnification');
    await touch('touchCancel');
    await waitForFrames(page, 2);
    assert.deepEqual(await frame.boundingBox(), panned, 'canceled pan continued moving');
    await button(page, '复位').tap();

    await select.tap();
    await touch('touchStart', start);
    await touch('touchMove', end);
    // End the drag at rest. Chromium treats a one-frame swipe as a fling and consumes the next tap.
    await delay(140);
    await touch('touchEnd');
    assert.equal(await region.isVisible(), true);
    const box = await region.boundingBox();
    close(box.x, start.x, 'region X');
    close(box.y, start.y, 'region Y');
    close(box.width, end.x - start.x, 'region width');
    close(box.height, end.y - start.y, 'region height');
    assert.equal(await page.evaluate(() => scrollY), scroll, 'touch focus scrolled the page');
    assert.ok(await viewport(page).evaluate(node => node === document.activeElement));
    return {width, changed: (await stats(page)).changed - before.changed};
  } finally { await cdp.detach(); }
}

async function motion(page) {
  const handlers = await state(page);
  await button(page, '保存预览预置位').click();
  const preset = page.getByRole('dialog', {name: '保存本地预置位'});
  await preset.getByRole('textbox').fill('全景');
  await preset.getByRole('button', {name: '确定'}).click();
  await page.getByText('本地运镜与巡航', {exact: true}).click();
  await button(page, '录制运镜').click();
  await viewport(page).focus();
  await page.keyboard.down('Q');
  await until('missing recorded zoom', async () => Number(await zoom(page).inputValue()) > 1.6);
  await page.keyboard.up('Q');
  await button(page, '结束录制').click();
  const file = page.waitForEvent('download');
  await button(page, '导出轨迹').click();
  const doc = await readFile(await (await file).path());
  const decoded = JSON.parse(doc.toString());
  assert.equal(decoded.version, 1);
  assert.ok(decoded.frames.length >= 3 && decoded.frames.length <= 401 && doc.length <= 65536);
  assert.deepEqual(Object.keys(decoded.frames[0]).sort(), ['at_ms', 'x', 'y', 'zoom']);
  const upload = page.locator('.live-motion input[type=file]');
  await upload.setInputFiles({name: 'bad.json', mimeType: 'application/json', buffer: Buffer.from('{"version":1,"frames":[{}]}')});
  await page.getByText(/轨迹文件无效/).waitFor();
  await upload.setInputFiles({name: 'path.json', mimeType: 'application/json', buffer: doc});
  await page.locator('.live-motion').getByText(/已导入/).waitFor();
  await viewport(page).press('Home');
  await button(page, '回放运镜').click();
  await page.getByText('运镜回放完成。', {exact: true}).waitFor({timeout: 4000});
  assert.ok(Number(await zoom(page).inputValue()) > 1.5);
  await button(page, '上移 全景').click();
  await button(page, '开始本地巡航').click();
  await page.locator('.live-motion').getByText(/巡航 1／2 · 全景/).waitFor();
  await until('cruise did not return to the first view', async () => Number(await zoom(page).inputValue()) === 1);
  await viewport(page).press('Space');
  assert.equal(await button(page, '停止回放或巡航').isDisabled(), true);
  await page.getByText('本地运镜与巡航', {exact: true}).click();
  const result = await state(page);
  assert.equal(result.moves, handlers.moves);
  assert.equal(result.opened, handlers.opened, 'local replay opened a second preview');
}

async function outputMotion(browser, errors, viewport, suffix, touch) {
  const page = await browser.newPage({viewport, hasTouch: touch, acceptDownloads: true});
  page.on('pageerror', error => errors.push(error.message));
  await login(page, lan, code, false);
  await openMotionFile(page, suffix);
  const panel = page.locator('.digital-motion-panel');
  const selector = panel.getByRole('combobox', {name: '输出轨迹'});
  const start = panel.getByRole('button', {name: '在此输出播放'});
  const stop = panel.getByRole('button', {name: '停止输出运镜'});
  await panel.getByRole('button', {name: '添加到模板草稿'}).click();
  const dialog = page.getByRole('dialog', {name: '保存到所选输出的模板'});
  await dialog.getByRole('textbox').fill('测试运镜 ' + suffix);
  await dialog.getByRole('button', {name: '确定'}).click();
  await panel.getByText('已添加轨迹。保存并应用后可以播放。').waitFor();
  assert.equal(await start.isDisabled(), true, 'unsaved output track can be started');
  const saved = page.waitForResponse(response => new URL(response.url()).pathname === '/api/save' && response.ok());
  await page.locator('#save').click();
  await saved;
  const applied = page.waitForResponse(response => new URL(response.url()).pathname === '/api/reload' && response.ok());
  await page.locator('#reload').click();
  await applied;
  await selector.selectOption({label: '测试运镜 ' + suffix});
  await start.click();
  await page.getByRole('dialog', {name: '在此输出播放运镜'}).getByRole('button', {name: '播放运镜'}).click();
  await panel.getByRole('status').getByText(/等待点播/).waitFor();
  await stop.click();
  await panel.getByRole('status').getByText(/运镜已结束/).waitFor();
  const dimensions = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth]);
  assert.ok(dimensions[0] <= dimensions[1] + 1, 'output motion control caused horizontal overflow');
  if (screenshots) await panel.screenshot({path: join(screenshots, 'output-motion-' + suffix + '.png')});
  assert.equal((await state(page)).active, 0);
  await page.reload();
  await login(page, lan, code, false);
  await navigate(page, 'digital-view');
  await selector.locator('option').filter({hasText: '测试运镜 ' + suffix}).waitFor({state: 'attached'});
  await page.close();
}

async function openMotionFile(page, suffix) {
  const data = Buffer.from(JSON.stringify({version: 1, frames: [{at_ms: 0, x: .5, y: .5, zoom: 1},
    {at_ms: 3500, x: .25, y: .25, zoom: 2}]}));
  if (suffix === 'desktop') {
    await page.getByText('本地运镜与巡航', {exact: true}).click();
    const upload = page.locator('.live-motion input[type=file]');
    await upload.setInputFiles({name: 'motion.json', mimeType: 'application/json', buffer: data});
    await page.locator('.live-motion').getByText(/已导入/).waitFor();
    await button(page, '配置到指定输出').click();
  } else {
    await navigate(page, 'digital-view');
    const upload = page.locator('.digital-motion-panel input[type=file]');
    await upload.setInputFiles({name: 'motion.json', mimeType: 'application/json', buffer: data});
  }
  await page.locator('.digital-motion-panel').getByText(/待添加/).waitFor();
}

async function onvif(page) {
  const responses = [];
  page.on('response', response => {
    if (new URL(response.url()).pathname === '/api/ptz') {
      responses.push([response.request().postDataJSON().action, response.status()]);
    }
  });
  await button(page, '物理云台').click();
  const dialog = page.getByRole('dialog', {name: '使用物理云台'});
  assert.equal(await dialog.isVisible(), true);
  await page.keyboard.press('Escape');
  assert.equal((await state(page)).moves, 0);
  await button(page, '物理云台').click();
  await dialog.getByRole('button', {name: '进入物理控制'}).click();
  await button(page, '切回数字视角').waitFor();
  await button(page, '查询位置').click();
  await until('camera position missing', async () => (await page.locator('.live-device-coordinate').textContent()).includes('0.375'));
  const stick = page.locator('.live-stick');
  await stick.focus();
  await page.keyboard.down('ArrowRight');
  await until('held keyboard did not move fake camera', async () => (await state(page)).moves >= 2);
  await page.keyboard.up('ArrowRight');
  await until('key release omitted Stop', async () => (await state(page)).stops >= 1);

  const baseline = await state(page, 'hold_move');
  const zoomIn = button(page, '按住放大');
  await zoomIn.scrollIntoViewIfNeeded();
  const nearer = await zoomIn.boundingBox();
  await page.mouse.move(nearer.x + nearer.width / 2, nearer.y + nearer.height / 2);
  await page.mouse.down();
  await until('optical zoom did not reach fake camera', async () => (await state(page)).moves > baseline.moves).catch(async error => {
    throw new Error(error.message + ' · ' + JSON.stringify({responses, note: await page.locator('.live-console-note').textContent()}));
  });
  await page.mouse.up();
  await until('Release did not interrupt a pending ONVIF call and send Stop', async () => {
    const ptz = await state(page);
    return ptz.canceled_moves > baseline.canceled_moves && ptz.stops > baseline.stops;
  });
  await state(page, 'allow_move');
  const beforeBlur = await state(page);
  await stick.focus();
  await page.keyboard.down('ArrowUp');
  await until('second control gesture did not start', async () => (await state(page)).moves > beforeBlur.moves);
  await page.evaluate(() => window.dispatchEvent(new Event('blur')));
  await page.keyboard.up('ArrowUp');
  await until('focus loss omitted Stop', async () => (await state(page)).stops > beforeBlur.stops);
  await button(page, '物理云台').waitFor();
  await button(page, '物理云台').click();
  await dialog.getByRole('button', {name: '进入物理控制'}).click();
  await page.getByText('光学预置位、聚焦与光圈', {exact: true}).click();
  await button(page, '读取光学预置位').click();
  await page.getByRole('combobox', {name: '光学预置位'}).selectOption({label: '门口'});
  const beforePreset = await state(page);
  await button(page, '转到光学预置位').click();
  await until('device did not accept the optical preset', async () => (await state(page)).gotopreset === 1);
  await delay(420);
  assert.equal((await state(page)).stops, beforePreset.stops + 1, 'client stopped the preset just after its Stop preflight');
  await button(page, '停止运动').click();
  await until('preset Stop not sent', async () => (await state(page)).stops === beforePreset.stops + 2);
  const focus = page.getByRole('spinbutton', {name: '聚焦位置'});
  await focus.fill('3');
  assert.equal(await button(page, '设置聚焦位置').isDisabled(), true);
  await focus.fill('0');
  await button(page, '设置聚焦位置').click();
  await until('zero absolute focus not sent', async () => (await state(page)).focus === 1);
  await until('focus watchdog did not stop Imaging', async () => (await state(page)).focus_stops === 2);
  await page.getByRole('spinbutton', {name: '光圈'}).fill('0');
  await button(page, '设置光圈').click();
  await until('zero manual iris not sent', async () => (await state(page)).iris === 1);
  await button(page, '切回数字视角').click();
  return state(page);
}

async function desktop(browser, errors) {
  const page = await browser.newPage({viewport: {width: 1366, height: 900}, acceptDownloads: true});
  page.on('pageerror', error => errors.push(error.message));
  await login(page, lan, code, false);
  assert.equal((await page.request.get(lan + '/api/preview?source=cam')).status(), 401);
  await button(page, '开始预览').click();
  assert.equal((await waitForFrames(page)).transport, 'MJPEG');
  await layout(page, 'live-console-desktop');
  await viewport(page).focus();
  await page.keyboard.down('Q');
  await until('Q did not zoom locally', async () => Number(await zoom(page).inputValue()) > 1.2);
  await page.keyboard.up('Q');
  const shift = await picture(page).evaluate(canvas => canvas.style.transform);
  await page.keyboard.down('D');
  await until('D did not pan local viewport', async () => await picture(page).evaluate(canvas => canvas.style.transform) !== shift);
  await page.keyboard.up('D');
  await page.keyboard.press('Home');
  assert.equal(Number(await zoom(page).inputValue()), 1);
  await drawBox(page);
  await viewport(page).press('Shift+F10');
  await page.getByRole('menuitem', {name: '保存为预览预置位'}).click();
  const presetDialog = page.getByRole('dialog', {name: '保存本地预置位'});
  await presetDialog.getByRole('textbox').fill('巡检位置');
  await presetDialog.getByRole('button', {name: '确定'}).click();
  await savedPresets(page).getByText('巡检位置', {exact: true}).waitFor();
  await motion(page);
  await viewport(page).press('1');
  assert.ok(Number(await zoom(page).inputValue()) > 2);
  const downloadEvent = page.waitForEvent('download');
  await viewport(page).press('P');
  const download = await downloadEvent;
  assert.ok((await readFile(await download.path())).length > 500);
  await viewport(page).press('F');
  await until('fullscreen did not activate', () => page.evaluate(() => document.fullscreenElement?.className === 'live-console'));
  await drawBox(page);
  await viewport(page).press('Shift+F10');
  const fullMenu = page.locator('.live-console:fullscreen [role=menu]');
  await fullMenu.waitFor();
  assert.equal(await fullMenu.getByRole('menuitem', {name: '创建虚拟通道草稿'}).isDisabled(), true);
  await fullMenu.getByRole('menuitem', {name: '放大所选区域'}).click();
  await button(page, '退出全屏').click();
  assert.equal((await state(page)).moves, 0, 'digital gestures sent physical commands');
  const ptz = await onvif(page);

  await page.getByText('预览质量与诊断', {exact: true}).click();
  const compact = page.getByRole('switch', {name: '节省流量'});
  const initialCompact = await compact.isChecked();
  const opened = (await state(page)).opened;
  await compact.click();
  assert.notEqual(await compact.isChecked(), initialCompact);
  await waitForFrames(page, 3);
  await until('quality switch did not release old reader', async () => {
    const current = await state(page);
    return current.opened > opened && current.active === 1;
  });
  const before = await state(page, 'interrupt');
  await until('clean end of a live segment did not reconnect', async () => (await state(page)).opened > before.opened);
  const recovered = await waitForFrames(page, 4);
  assert.ok(recovered.maxGap < 4000, 'desktop preview stalled during recovery');

  await page.locator('#live-source').selectOption('test');
  await waitForFrames(page, 3);
  await until('new video geometry was not reported', async () => /[0-9]+×[0-9]+/.test(await page.locator('.live-hud').textContent()));
  await drawBox(page);
  await button(page, '框选区域，更多操作').click();
  await page.getByRole('menuitem', {name: '创建虚拟通道草稿'}).click();
  await page.getByRole('switch', {name: '启用此虚拟通道'}).waitFor({timeout: 5000});
  assert.equal(await page.getByRole('switch', {name: '启用此虚拟通道'}).isChecked(), false);
  await until('preview survived navigation', async () => (await state(page)).active === 0);
  await page.close();
  return {recovered, moves: ptz.moves, stops: ptz.stops, presets: ptz.gotopreset, focus: ptz.focus, iris: ptz.iris, focusStops: ptz.focus_stops};
}

async function detections(page) {
  const path = '/api/detections/status?source=';
  const stream = 'cam/mask';
  const url = lan + path + encodeURIComponent(stream);
  const auth = {Authorization: 'Bearer ' + viewer};
  const editor = {Authorization: 'Bearer ' + code};
  assert.equal((await page.request.get(url)).status(), 401);
  assert.equal((await page.request.get(lan + path + 'cam', {headers: auth})).status(), 403);
  const headers = {...editor, Origin: new URL(lan).origin};
  const sample = lan + '/api/snapshot?source=' + encodeURIComponent(stream) + '&detection_sample=1';
  assert.equal((await page.request.get(sample, {headers: auth})).status(), 403);
  const responses = [];
  page.on('response', response => {
    if (new URL(response.url()).pathname === '/api/detections/status') responses.push(response.status());
  });
  const was = await state(page);
  const wasFrames = await stats(page);

  async function publish(ttl, boxes) {
    const result = await page.request.get(sample, {headers: editor});
    assert.equal(result.status(), 200, 'capture of a live selected filter failed');
    const token = result.headers()['x-streambridge-detection-sample'];
    const width = +result.headers()['x-streambridge-detection-width'];
    const height = +result.headers()['x-streambridge-detection-height'];
    assert.equal(width, 320);
    assert.equal(height, 180);
    assert.match(token, /^[0-9a-f]{32}$/);
    const update = {source: 'cam', filter_id: 'mask', ttl_seconds: ttl, sample_token: token, boxes};
    assert.equal((await page.request.post(lan + '/api/detections', {headers, data: update})).status(), 200);
  }

  await page.getByText('检测框与数字跟踪', {exact: true}).tap();
  await button(page, '显示检测框').tap();
  await page.locator('.live-tracking').getByText('当前没有可用的检测目标。').waitFor();
  const tracked = {x: 160, y: 44, width: 60, height: 67, track_id: 'moving'};
  await publish(6, [{x: 10, y: 10, width: 20, height: 24}, tracked]);
  const box = page.locator('.live-detection');
  await box.waitFor();
  assert.equal(await box.count(), 1, 'the fully masked box must stay hidden');
  const original = await box.boundingBox();
  const image = await page.locator('.live-picture').boundingBox();
  assert.ok(Math.abs(original.x - image.x - 160 * image.width / 320) <= 2);
  await button(page, '跟踪所选目标').tap();
  await until('tracking did not zoom the local display', async () => Number(await zoom(page).inputValue()) > 1.7);
  assert.equal(await box.getAttribute('data-tracking'), 'true');
  if (screenshots) await page.screenshot({path: join(screenshots, 'live-console-tracking-390.png')});
  const first = await picture(page).evaluate(canvas => canvas.style.transform);
  await delay(1050);
  await publish(3, [{x: 238, y: 130, width: 20, height: 30}, {...tracked, x: 184}]);
  await until('tracking did not follow the stable ID after changing box order', async () =>
    await page.locator('.live-detection[data-tracking=true]').textContent() === '2' && await picture(page).evaluate(canvas => canvas.style.transform) !== first);
  await until('expired boxes remained visible', async () => await page.locator('.live-detection:visible').count() === 0, 4500);
  assert.equal(await button(page, '结束跟踪').isDisabled(), true);
  await button(page, '隐藏检测框').tap();
  const polls = responses.length;
  await delay(1150);
  assert.equal(responses.length, polls, 'polling continued after detection was hidden');
  assert.ok(responses.length >= 3 && responses.every(status => status === 200));
  assert.ok((await stats(page)).changed > wasFrames.changed + 5);
  const after = await state(page);
  assert.equal(after.opened, was.opened, 'tracking started a new preview');
  assert.equal(after.moves, was.moves, 'tracking sent a physical command');
  await button(page, '复位').tap();
  return responses.length;
}

async function phone(browser, errors, directory) {
  const page = await browser.newPage({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true, acceptDownloads: true});
  page.on('pageerror', error => errors.push(error.message));
  let ptzRequests = 0;
  page.on('request', request => { if (new URL(request.url()).pathname === '/api/ptz') ptzRequests++; });
  await login(page, lan, viewer, false);
  await until('viewer range did not load', () => page.locator('#live-view').inputValue().then(value => value === 'cam/mask'));
  assert.deepEqual(await page.locator('#live-view option').evaluateAll(items => items.map(option => option.value)), ['cam/mask']);
  assert.deepEqual(await page.locator('#live-source option').evaluateAll(items => items.map(option => option.value)), ['cam']);
  assert.equal((await page.request.get(lan + '/api/preview?source=cam', {headers: {Authorization: 'Bearer ' + viewer}})).status(), 403);
  await button(page, '开始预览').tap();
  await waitForFrames(page);
  await layout(page, 'live-console-390');
  assert.equal(await button(page, '物理云台').isVisible(), false);
  assert.equal(await button(page, '输出预置与巡航').isVisible(), false);
  assert.equal(await button(page, '事件录像').isVisible(), false);
  const detectionPolls = await detections(page);
  const baseline = await state(page);
  assert.equal(baseline.active, 1);
  const gestures = [await touchGestures(page)];
  await button(page, '框选区域，更多操作').tap();
  await page.getByRole('menuitem', {name: '放大所选区域'}).waitFor();
  assert.equal(await page.getByRole('menuitem', {name: /草稿/}).count(), 0);
  await page.keyboard.press('Escape');
  await button(page, '复位').tap();
  await until('masked region missing from navigator', () => page.locator('.live-map').evaluate(canvas =>
    [...canvas.getContext('2d').getImageData(10, 12, 1, 1).data.slice(0, 3)].every(value => value < 45)));
  const exported = page.waitForEvent('download');
  await button(page, '截图').tap();
  const file = join(directory, 'masked.jpg');
  await (await exported).saveAs(file);
  const bytes = [...await readFile(file)];
  assert.equal(await page.evaluate(async bytes => {
    const b = await createImageBitmap(new Blob([new Uint8Array(bytes)], {type: 'image/jpeg'}));
    const c = document.createElement('canvas'); c.width = b.width; c.height = b.height;
    const ctx = c.getContext('2d'); ctx.drawImage(b, 0, 0); b.close();
    return [...ctx.getImageData(12, 12, 1, 1).data.slice(0, 3)].every(value => value < 45) &&
      [...ctx.getImageData(c.width >> 1, c.height >> 1, 1, 1).data.slice(0, 3)].some(value => value > 50);
  }, bytes), true, 'download did not preserve filtered pixels');
  await page.setViewportSize({width: 320, height: 740});
  await layout(page, 'live-console-320');
  gestures.push(await touchGestures(page));
  const media = await waitForFrames(page, 3);
  assert.deepEqual(await state(page), baseline, 'digital touch changed preview readers or physical camera counters');
  await button(page, '停止预览').tap();
  await button(page, '开始预览').waitFor();
  await until('stop left viewer preview and decoder active', async () => (await state(page)).active === 0);
  assert.equal(ptzRequests, 0, 'viewer sent physical camera requests');
  await page.close();
  return {...media, detectionPolls, gestures, ptzRequests};
}

async function https(browser, errors) {
  const page = await browser.newPage({ignoreHTTPSErrors: true, viewport: {width: 1366, height: 900}});
  page.on('pageerror', error => errors.push(error.message));
  await login(page, tls, code, true);
  await button(page, '开始预览').click();
  const media = await waitForFrames(page);
  assert.ok(['WebCodecs', 'MJPEG'].includes(media.transport));
  await navigate(page, 'status');
  await until('HTTPS preview was not released on navigation', async () => (await state(page)).active === 0);
  await page.close();
  return media;
}

async function persistence(browser, errors) {
  const context = await browser.newContext({viewport: {width: 1366, height: 900}, hasTouch: true});
  const page = await context.newPage();
  page.on('pageerror', error => errors.push(error.message));
  try {
    await login(page, lan, viewer, false);
    await button(page, '开始预览').click();
    await waitForFrames(page);
    const before = await state(page);
    const processing = async () => {
      const response = await page.request.get(lan + '/api/status', {headers: {Authorization: 'Bearer ' + code}});
      assert.equal(response.status(), 200);
      const result = await response.json();
      return {first: result.processing?.find(item => item.source === 'cam' && item.filter === 'mask'), preview: result.preview_decoders};
    };
    const encoder = await processing();
    assert.ok(encoder.first?.pid > 0, 'masked stream encoder missing');
    await savePreset(page, '值守全景');
    await savedPresets(page).locator('img').waitFor();
    await zoom(page).fill('2.50');
    await savePreset(page, '细节跟踪');
    assert.equal(await screen(page).getByText('已保存到此浏览器', {exact: true}).isVisible(), true);
    await page.getByText('本地运镜与巡航', {exact: true}).click();
    const route = page.getByRole('list', {name: '本地巡航顺序'});
    const dwell = page.getByRole('spinbutton', {name: '每站停留（秒）'});
    await button(page, '上移 细节跟踪').press('Enter');
    await dwell.fill('8');
    // Validate the origin store without outputting names, keys or credentials.
    assert.equal(await page.evaluate(({viewer, secondViewer, code}) => {
      const raw = Object.entries(localStorage).find(([key]) => key.startsWith('streambridge.live-presets.'))?.[1] || '';
      if (!raw || [viewer, secondViewer, code, 'blob:', 'data:', 'frames', 'thumbnail'].some(value => raw.includes(value))) return false;
      const data = JSON.parse(raw);
      return raw.length < 2048 && data.length === 1 && data[0].scope === 'viewer:guest' && data[0].stream === 'cam/mask' &&
        data[0].route.join(',') === '1,0' && data[0].seconds === 8;
    }, {viewer, secondViewer, code}), true);
    await button(page, '开始本地巡航').click();
    await screen(page).getByText('巡航 1／2 · 细节跟踪', {exact: true}).waitFor();
    await waitForFrames(page, 5);
    const after = await state(page);
    const current = await processing();
    assert.equal(after.opened, before.opened, 'saving and running a local cruise opened a preview');
    assert.equal(after.moves, before.moves, 'a local cruise sent a physical command');
    assert.equal(current.first.pid, encoder.first.pid);
    assert.equal(current.first.starts, encoder.first.starts);
    assert.equal(current.preview.active, encoder.preview.active);

    await button(page, '停止预览').click();
    assert.equal(await savedPresets(page).count(), 2);
    assert.equal(await savedPresets(page).locator('img').count(), 0);
    assert.equal(await button(page, '开始本地巡航').isDisabled(), true);
    await page.reload();
    await unlock(page, viewer);
    await savedPresets(page).getByText('细节跟踪', {exact: true}).waitFor();
    assert.equal(await button(page, '开始预览').isEnabled(), true);
    assert.equal((await state(page)).active, 0, 'stored view started playback on reload');
    await page.getByText('本地运镜与巡航', {exact: true}).click();
    assert.equal(await dwell.inputValue(), '8');
    assert.deepEqual(await route.getByRole('checkbox').evaluateAll(items => items.map(item => item.parentElement.textContent)), ['细节跟踪', '值守全景']);

    await lockConsole(page);
    await page.setViewportSize({width: 390, height: 844});
    await unlock(page, secondViewer);
    await button(page, '开始预览').click();
    await waitForFrames(page, 3);
    assert.equal(await savedPresets(page).count(), 0, 'another account saw the first account’s entries for the same stream');
    await savePreset(page, '访客位置');
    await page.locator('#live-source').selectOption('test');
    await waitForFrames(page, 3);
    assert.equal(await savedPresets(page).count(), 0, 'another stream saw preset metadata');
    await savePreset(page, '信号源位置');
    await page.locator('#live-source').selectOption('cam');
    await savedPresets(page).getByText('访客位置', {exact: true}).waitFor();
    await waitForFrames(page, 3);
    assert.equal(await savedPresets(page).getByText('信号源位置', {exact: true}).count(), 0);
    await layout(page, 'live-console-preset-390');
    if (screenshots) await page.locator('.live-preset-panel').screenshot({path: join(screenshots, 'live-presets-390.png')});
    await button(page, '删除预置位 访客位置').click();
    const remove = page.getByRole('dialog', {name: '删除本地预置位'});
    await remove.getByRole('button', {name: '删除', exact: true}).press('Enter');
    await savedPresets(page).getByText('访客位置', {exact: true}).waitFor({state: 'detached'});
    await lockConsole(page);
    await page.setViewportSize({width: 320, height: 740});
    await unlock(page, viewer);
    await savedPresets(page).getByText('细节跟踪', {exact: true}).waitFor();
    assert.deepEqual(await page.locator('#live-view option').evaluateAll(items => items.map(option => option.value)), ['cam/mask']);
    await button(page, '开始预览').click();
    await waitForFrames(page, 3);
    await viewport(page).press('2');
    assert.equal(Number(await zoom(page).inputValue()), 2.5);
    await layout(page, 'live-console-preset-320');
    if (screenshots) await page.locator('.live-preset-panel').screenshot({path: join(screenshots, 'live-presets-320.png')});
    await button(page, '清除此画面预置位').press('Enter');
    const clear = page.getByRole('dialog', {name: '清除此画面的本地预置位'});
    await clear.getByRole('button', {name: '清除', exact: true}).press('Enter');
    await savedPresets(page).getByText('细节跟踪', {exact: true}).waitFor({state: 'detached'});
    assert.equal(await button(page, '保存预览预置位').evaluate(item => item === document.activeElement), true);
    await lockConsole(page);
    await unlock(page, viewer);
    assert.equal(await savedPresets(page).count(), 0, 'per-stream clear did not survive relogin');
    // A second tab changing site data must not repopulate or keep stale
    // presets visible. Only origin-local state is affected.
    await lockConsole(page);
    await unlock(page, secondViewer);
    await page.locator('#live-source').selectOption('test');
    await savedPresets(page).getByText('信号源位置', {exact: true}).waitFor();
    const other = await context.newPage();
    await other.goto(lan);
    await other.evaluate(() => localStorage.clear());
    await savedPresets(page).getByText('信号源位置', {exact: true}).waitFor({state: 'detached'});
    await other.close();
    await lockConsole(page);
    await unlock(page, secondViewer);
    await page.locator('#live-source').selectOption('test');
    assert.equal(await savedPresets(page).count(), 0);
    await button(page, '开始预览').click();
    await waitForFrames(page, 3);
    await page.evaluate(() => {
      const write = Storage.prototype.setItem;
      Storage.prototype.setItem = function (key, ...args) {
        if (key.startsWith('streambridge.live-presets.')) throw new DOMException('test storage policy', 'QuotaExceededError');
        return write.call(this, key, ...args);
      };
    });
    await savePreset(page, '临时位置');
    assert.equal(await screen(page).getByText('仅本次打开有效', {exact: true}).isVisible(), true);
    assert.equal(await page.evaluate(() => Object.keys(localStorage).some(key => key.startsWith('streambridge.live-presets.'))), false);
    await lockConsole(page);
    await unlock(page, secondViewer);
    await page.locator('#live-source').selectOption('test');
    assert.equal(await savedPresets(page).count(), 0);
    const media = await stats(page);
    return {widths: [1366, 390, 320], changedFrames: media.changed, maxGap: media.maxGap,
      encoderStable: true, previewUnchanged: true, keyboardView: true, storageCleared: true, storageFallback: true};
  } finally { await context.close(); }
}

async function drafts(browser, errors) {
  for (const mask of [true, false]) {
    const page = await browser.newPage({viewport: {width: 1366, height: 900}});
    page.on('pageerror', error => errors.push(error.message));
    await login(page, lan, code, false);
    await page.locator('#live-source').selectOption('test');
    await button(page, '开始预览').click();
    await waitForFrames(page, 3);
    await until('missing input size for region', async () => /[0-9]+×[0-9]+/.test(await page.locator('.live-hud').textContent()));
    await drawBox(page);
    await button(page, '框选区域，更多操作').click();
    await page.getByRole('menuitem', {name: mask ? '创建遮罩模板草稿' : '创建画中画草稿'}).click();
    if (mask) {
      await page.locator('.filter-workspace').waitFor({timeout: 5000});
      const layer = await page.evaluate(() => config.filters.at(-1).layers[0]);
      assert.ok(layer.type === 'mask' && layer.width >= 126 && layer.x <= 82 && layer.x + layer.width >= 206);
      assert.equal(await page.evaluate(() => Boolean(config.sources[1].rtsp_outputs[0].filter)), false);
    } else {
      await page.locator('.composite-outline').waitFor({timeout: 5000});
      const source = await page.evaluate(() => {
        const {disabled, composite} = config.sources.at(-1);
        return {disabled, composite};
      });
      assert.equal(source.disabled, true);
      assert.equal(source.composite.layout, 'free');
      assert.deepEqual(source.composite.sources, ['test', 'test']);
      assert.ok(Math.abs(source.composite.tile_transforms[1].crop_width_percent - 40) <= 2);
    }
    await until('stale reader after region action', async () => (await state(page)).active === 0);
    await page.close();
  }
}

async function main() {
  const errors = [];
  const directory = await mkdtemp(join(tmpdir(), 'streambridge-console-'));
  let browser;
  try {
    browser = await chromium.launch({headless: true, executablePath, args: ['--no-proxy-server']});
    const desktopResult = await desktop(browser, errors);
    const phoneResult = await phone(browser, errors, directory);
    const httpsResult = await https(browser, errors);
    const stored = await persistence(browser, errors);
    await drafts(browser, errors);
    await outputMotion(browser, errors, {width: 1366, height: 900}, 'desktop', false);
    await outputMotion(browser, errors, {width: 390, height: 844}, 'phone', true);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({desktop: desktopResult, phone: phoneResult, https: httpsResult, persistence: stored}));
  } finally {
    await browser?.close();
    await rm(directory, {recursive: true, force: true});
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
