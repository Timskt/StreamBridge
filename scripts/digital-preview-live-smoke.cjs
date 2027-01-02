'use strict';

// Invoked by the opt-in digital preview and preset loopback gateway tests.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {acceptAction} = require('./browser-controls.cjs');
const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: editor, STREAMBRIDGE_VIEWER_CODE: viewer,
  STREAMBRIDGE_TEST_BROWSER: executablePath, STREAMBRIDGE_SCREENSHOT_DIR: screenshots} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(editor && viewer && editor !== viewer);
const button = (scope, name) => scope.getByRole('button', {name, exact: true});
const errors = [];

// Sample every draw, including transition frames. A thumbnail drawn for
// freeze detection or a disconnected canvas must not count as playback.
function observeFrames({compatibility, library}) {
  if (compatibility) Object.defineProperty(window, 'VideoDecoder', {value: undefined});
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  window.pictures = [];
  CanvasRenderingContext2D.prototype.drawImage = function(...args) {
    draw.apply(this, args);
    if (!this.canvas.isConnected || !this.canvas.closest('#video-preview') || window.pictures.length >= 600) return;
    const at = performance.now();
    const {width, height} = this.canvas;
    const pixels = this.getImageData(0, 0, width, height).data;
    let left = 0, top = 0, contrast;
    if (library) {
      // The library crop removes 32 pixels on the left and 16 at the top.
      // Test both sides of each black/white edge, not only the dark core.
      left = width === 192 ? 16 : 48;
      top = width === 192 ? 16 : 32;
      const red = (x, y) => pixels[4 * (width * y + x)];
      const cx = left + 32, cy = top + 24;
      contrast = Math.min(red(left - 1, cy) - red(left, cy), red(left + 64, cy) - red(left + 63, cy),
        red(cx, top - 1) - red(cx, top), red(cx, top + 48) - red(cx, top + 47));
    }
    let peak = 0;
    for (let y = top + 8; y < top + 40; y++) {
      for (let x = left + 8; x < left + 56; x++) {
        const index = 4 * (width * y + x);
        peak = Math.max(peak, pixels[index], pixels[index + 1], pixels[index + 2]);
      }
    }
    let signature = 0;
    for (let i = 0; i < pixels.length; i += 37) signature = Math.imul(signature, 31) + pixels[i] | 0;
    window.pictures.push({at, width, height, signature, peak, contrast});
  };
}

async function login(page, code) {
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
}

async function capture(page, name) {
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), name + ' overflow');
  if (!screenshots) return;
  await fs.mkdir(screenshots, {recursive: true});
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({path: path.join(screenshots, name + '.png'), fullPage: true, animations: 'disabled'});
}

async function waitForPictures(page, width, height, count, from = 0) {
  try {
    await page.waitForFunction(({width, height, count, from}) => window.pictures.slice(from)
      .filter(p => p.width === width && p.height === height).length >= count, {width, height, count, from});
  } catch {
    const info = await page.evaluate(() => ({feedback: document.querySelector('.digital-view-feedback')?.textContent,
      video: document.querySelector('#video-preview .description')?.textContent,
      sizes: [...new Set(window.pictures.map(frame => frame.width + 'x' + frame.height))]}));
    throw new Error('expected continuous ' + width + 'x' + height + ' frames: ' + JSON.stringify(info));
  }
}

async function checkPictures(page, name, protectedOutput, sizes) {
  const {frames, started} = await page.evaluate(() => ({frames: window.pictures, started: window.started}));
  const dimensions = frames.map(frame => frame.width + 'x' + frame.height);
  assert.deepEqual(dimensions.filter((value, i) => value !== dimensions[i - 1]), sizes);
  let stable = 0, transition = 0, changes = 0;
  for (const [index, frame] of frames.entries()) {
    assert.ok(protectedOutput ? frame.peak <= 24 : frame.peak >= 96, name + ' mask peak ' + frame.peak + ' at frame ' + index);
    if (frame.contrast !== undefined) assert.ok(frame.contrast >= 160, name + ' mask edge shifted at frame ' + index);
    if (!index) continue;
    const last = frames[index - 1];
    const gap = frame.at - last.at;
    if (frame.width === last.width) stable = Math.max(stable, gap);
    else transition = Math.max(transition, gap);
    if (frame.signature !== last.signature) changes++;
  }
  assert.ok(changes >= (frames.length - 1) * 0.9, 'frozen picture in ' + name);
  assert.ok(stable < 1500 && transition < 4500, 'long pause in ' + name);
  console.log(JSON.stringify({name, count: frames.length, changes, firstMs: Math.round(frames[0].at - started),
    stableGapMs: Math.round(stable), transitionGapMs: Math.round(transition)}));
  return frames;
}

async function checkResources(page, sources, mjpeg = false) {
  const usage = await page.evaluate(async () => {
    const {preview_decoders, processing, filter_limit} = await request('status');
    return {decoders: preview_decoders, active: filter_limit.active,
      encoders: processing.filter(worker => worker.pid).map(worker => ({source: worker.source,
        rssMiB: worker.rss_mib, cpuPercent: worker.cpu_percent}))};
  });
  assert.equal(usage.decoders.active, mjpeg ? 1 : 0);
  assert.equal(usage.active, sources.length);
  assert.deepEqual(usage.encoders.map(branch => branch.source), sources);
  console.log(JSON.stringify(usage));
}

async function checkProtectedShot(page, source, width, height) {
  const [response, download] = await Promise.all([page.waitForResponse('**/api/snapshot?*'),
    page.waitForEvent('download'), button(page.locator('#video-preview'), '截图').click()]);
  assert.equal(response.status(), 200);
  assert.equal(new URL(response.url()).searchParams.get('source'), source);
  const jpeg = await fs.readFile(await download.path());
  await download.delete();
  assert.ok(jpeg.length > 100 && jpeg[0] === 0xff && jpeg[1] === 0xd8, 'expected a downloaded JPEG');
  const result = await page.evaluate(async encoded => {
    const bytes = Uint8Array.from(atob(encoded), c => c.charCodeAt(0));
    const image = await createImageBitmap(new Blob([bytes], {type: 'image/jpeg'}));
    const context = new OffscreenCanvas(image.width, image.height).getContext('2d');
    context.drawImage(image, 0, 0);
    image.close();
    const pixels = context.getImageData(8, 8, 48, 32).data;
    return {width: context.canvas.width, height: context.canvas.height,
      peak: Math.max(...pixels.filter((_, i) => i % 4 !== 3))};
  }, jpeg.toString('base64'));
  assert.deepEqual([result.width, result.height], [width, height]);
  assert.ok(result.peak <= 24, 'missing mask in downloaded JPEG');
}

async function inspectSnapshot(page) {
  await button(page, '历史截图与裁剪').click();
  const dialog = page.getByRole('dialog', {name: '历史截图'});
  await dialog.waitFor();
  assert.equal(await dialog.getByLabel('距今秒数').inputValue(), '1');
  assert.equal(await page.locator('#video-preview canvas').count(), 0);
  async function read(width, height) {
    const [response] = await Promise.all([page.waitForResponse('**/api/source-history/snapshot?*'), button(dialog, '预览截图').click()]);
    assert.equal(response.status(), 200);
    const image = dialog.locator('img');
    await image.waitFor();
    assert.deepEqual(await image.evaluate(async node => {
      await node.decode();
      return [node.naturalWidth, node.naturalHeight];
    }), [width, height]);
    const time = response.headers()['x-streambridge-capture-unix-ms'];
    assert.ok(Number(time) > 0);
    return time;
  }
  const at = await read(320, 180);
  await dialog.getByRole('checkbox', {name: '裁剪区域'}).check();
  await dialog.getByLabel('左边距（%）').fill('10');
  assert.equal(await read(160, 90), at, 'region must come from the same frame');
  await capture(page, 'digital-history-crop');
  await dialog.press('Escape');
  await dialog.waitFor({state: 'hidden'});
  assert.ok(await button(page, '历史截图与裁剪').evaluate(node => node === document.activeElement));
}

async function exercise(browser, mobile) {
  const page = await browser.newPage({viewport: mobile ? {width: 390, height: 844} : {width: 1366, height: 900}, hasTouch: mobile});
  page.setDefaultTimeout(9000);
  page.on('pageerror', error => errors.push(error.message));
  await page.addInitScript(observeFrames, {compatibility: mobile});
  const reads = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname.startsWith('/api/') && /onvif|ptz/i.test(url.pathname)) errors.push('unexpected physical control');
    if (['/api/preview', '/api/source-history/replay', '/api/source-history/snapshot'].includes(url.pathname)) {
      reads.push({source: url.searchParams.get('source'), format: url.searchParams.get('format'), path: url.pathname});
    }
  });
  await page.goto(address);
  await login(page, editor);
  if (mobile) await page.locator('#nav-toggle').tap();
  await page.locator('#digital-view').click();
  assert.deepEqual(reads, []);
  const output = page.getByLabel('数字视角输出');
  const panel = page.locator('#video-preview');
  const watch = button(page, '查看输出');
  const replay = button(page, '历史预览');
  async function select(key) {
    await output.selectOption(key);
    assert.ok(await panel.isHidden());
    assert.equal(await panel.locator('canvas').count(), 0);
    assert.equal(await replay.isVisible(), key === 'rtsp:0');
  }
  async function start(control) {
    await page.evaluate(() => { window.pictures = []; window.started = performance.now(); });
    if (mobile) await control.tap();
    else await control.press('Enter');
    await panel.waitFor();
    assert.equal(await control.getAttribute('aria-pressed'), 'true');
  }
  if (!mobile) {
    await select('rtsp:0');
    await start(watch);
    await waitForPictures(page, 320, 180, 14);
    await checkResources(page, []);
    await capture(page, 'digital-raw-desktop');
    await checkPictures(page, 'raw', false, ['320x180']);
    await select('rtsp:1');
    await start(watch);
    await waitForPictures(page, 320, 180, 1);
    await page.evaluate(async () => { await request('status'); });
    await waitForPictures(page, 320, 180, 14);
    await checkResources(page, ['cam']);
    await capture(page, 'digital-mask-desktop');
    await checkProtectedShot(page, 'cam/privacy', 320, 180);
    await button(page, '调用').click();
    await waitForPictures(page, 128, 80, 10);
    const beforeRestore = await page.evaluate(() => window.pictures.length);
    await button(page, '返回基础视角').click();
    await waitForPictures(page, 320, 180, 10, beforeRestore);
    await checkPictures(page, 'protected, crop, restore', true, ['320x180', '128x80', '320x180']);
    assert.deepEqual(reads.map(read => read.source), ['cam', 'cam/privacy']);
  }
  await select('virtual:door');
  await start(watch);
  await waitForPictures(page, 160, 100, 1);
  await page.evaluate(async () => { await request('status'); });
  await waitForPictures(page, 160, 100, 14);
  if (mobile) {
    assert.ok(await panel.locator('canvas').evaluate(node => {
      const rect = node.getBoundingClientRect();
      return rect.top >= document.querySelector('.toolbar').getBoundingClientRect().bottom && rect.bottom <= innerHeight;
    }), 'first picture must be visible without scrolling');
  }
  if (!mobile) await checkProtectedShot(page, 'cam#door', 160, 100);
  if (mobile) await page.locator('#theme').tap();
  await capture(page, mobile ? 'digital-door-mobile' : 'digital-door-desktop');
  await checkResources(page, ['cam#door'], mobile);
  if (mobile) {
    await button(page, '调用').tap();
    await waitForPictures(page, 128, 80, 6);
    const beforeRestore = await page.evaluate(() => window.pictures.length);
    await button(page, '返回基础视角').tap();
    await waitForPictures(page, 160, 100, 6, beforeRestore);
    await checkPictures(page, 'door MJPEG, crop, restore', true, ['160x100', '128x80', '160x100']);
    await button(panel, '停止预览').tap();
    await page.setViewportSize({width: 320, height: 568});
  } else {
    await checkPictures(page, 'door', true, ['160x100']);
  }
  await select('rtsp:0');
  await page.getByLabel('距今秒数').fill('1');
  await start(replay);
  await waitForPictures(page, 320, 180, 8);
  await capture(page, mobile ? 'digital-history-mobile' : 'digital-history-desktop');
  await checkPictures(page, mobile ? 'history MJPEG' : 'history', false, ['320x180']);
  assert.deepEqual(reads.map(item => item.source), mobile ? ['cam#door', 'cam'] : ['cam', 'cam/privacy', 'cam#door', 'cam']);
  assert.equal(reads.at(-1).path, '/api/source-history/replay');
  assert.equal(reads.at(-1).format, mobile ? 'mjpeg' : 'preview');
  if (!mobile) {
    await inspectSnapshot(page);
    assert.deepEqual(reads.slice(-2).map(item => item.source), ['cam', 'cam']);
  }
  await page.locator('#logout').click();
  await page.locator('#login').waitFor();
  assert.equal(await panel.count(), 0);
  if (mobile) {
    await login(page, viewer);
    await page.locator('#nav-toggle').tap();
    assert.ok(await page.locator('#digital-view').isHidden(), 'read-only role can enter the control screen');
  }
  await page.close();
}

// Keep one real viewer on the original revision while a second operator
// saves a crop. Neither reloading the viewer nor replacing its canvas can
// hide a stream interruption, an unprotected frame or a stale command.
async function exercisePreset(browser, mobile) {
  const opened = new Set(), ended = new Set();
  const desktop = await browser.newPage({viewport: {width: 1366, height: 900}});
  const phone = await browser.newPage({viewport: {width: 390, height: 844}, hasTouch: true, isMobile: true});
  const [watcher, operator] = mobile ? [phone, desktop] : [desktop, phone];
  await watcher.addInitScript(observeFrames, {compatibility: mobile, library: true});
  const terminal = req => { if (opened.has(req)) ended.add(req); };
  for (const page of [watcher, operator]) {
    page.setDefaultTimeout(9000);
    page.on('pageerror', err => errors.push(err.name));
    page.on('request', req => {
      const url = new URL(req.url());
      if (url.pathname.startsWith('/api/') && /onvif|ptz/i.test(url.pathname)) errors.push('unexpected physical control');
      if (req.method() === 'GET' && url.pathname === '/api/preview') opened.add(req);
    });
    page.on('requestfinished', terminal);
    page.on('requestfailed', terminal);
    await page.goto(address);
    await login(page, editor);
    if (page === phone) await page.locator('#nav-toggle').tap();
    await page.locator('#digital-view').click();
  }
  assert.equal(opened.size, 0);
  const panel = watcher.locator('#video-preview');
  const trigger = (page, name) => button(page.locator('.digital-view-preset').filter({hasText: name}), '调用');
  await watcher.evaluate(() => { window.started = performance.now(); });
  await button(watcher, '查看输出').click();
  await waitForPictures(watcher, 320, 180, 14);
  const canvas = await panel.locator('canvas').elementHandle();
  const stream = [...opened][0];
  assert.equal(new URL(stream.url()).searchParams.get('source'), 'cam/privacy');
  assert.equal(new URL(stream.url()).searchParams.get('format') === 'mjpeg', mobile);
  await checkResources(watcher, ['cam'], mobile);

  const name = mobile ? '手机近景' : '门厅近景';
  const id = mobile ? 'near-phone' : 'near-desktop';
  const dialog = operator.locator('dialog.action-dialog[open]');
  await button(operator, '新建视角').click();
  await dialog.getByLabel('取自当前预置位').selectOption('corner');
  await dialog.getByLabel('视角名称').fill(name);
  await dialog.getByLabel('视角 ID').fill(id);
  await dialog.getByLabel('左边距').fill('32');
  await dialog.getByLabel('上边距').fill('16');
  await dialog.getByLabel('宽度').fill('192');
  await dialog.getByLabel('高度').fill('112');
  await acceptAction(operator, '新建视角');
  await button(operator, '复制到当前输出').click();
  await acceptAction(operator, '复制到当前输出');
  const recall = trigger(operator, name);
  assert.ok(await recall.isDisabled());
  await operator.locator('#save').click();
  await operator.waitForFunction(() => document.querySelector('#edit-state').textContent === '已保存 · 待应用');
  assert.ok(await recall.isDisabled());
  await operator.locator('#reload').click();
  await operator.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用');
  assert.ok(await recall.isEnabled());
  const saved = await operator.evaluate(async id => {
    const result = await request('config');
    const entry = result.config.digital_presets.find(p => p.id === id);
    return {state: result.application, entry};
  }, id);
  assert.deepEqual(saved, {state: 'applied', entry: {id, name, x: 32, y: 16, width: 192, height: 112}});

  const [stale] = await Promise.all([watcher.waitForResponse('**/api/director'), trigger(watcher, '入口特写').click()]);
  assert.equal(stale.status(), 409, 'old revision changed a live view');
  await watcher.locator('#digital-view-status').getByText(/重新加载/).waitFor();
  assert.equal(await watcher.locator('#edit-state').textContent(), '版本冲突');
  assert.ok(await button(watcher.locator('#notice'), '重新加载').isVisible());
  assert.ok(await trigger(watcher, '入口特写').isDisabled());
  const afterStale = await watcher.evaluate(() => window.pictures.length);
  await waitForPictures(watcher, 320, 180, 8, afterStale);
  assert.ok(await watcher.evaluate(() => window.pictures.every(frame => frame.width === 320 && frame.height === 180)),
    'the draft, application or stale command changed the protected view');
  const requested = await watcher.evaluate(() => performance.now());
  await recall.click();
  await waitForPictures(watcher, 192, 112, 14);
  await capture(watcher, mobile ? 'digital-library-mjpeg' : 'digital-library-webcodecs');
  await checkResources(watcher, ['cam'], mobile);
  const restore = await watcher.evaluate(() => ({at: performance.now(), from: window.pictures.length}));
  await button(operator, '返回基础视角').click();
  await waitForPictures(watcher, 320, 180, 14, restore.from);
  const frames = await checkPictures(watcher, mobile ? 'library MJPEG' : 'library WebCodecs', true,
    ['320x180', '192x112', '320x180']);
  const first = frames.findIndex(frame => frame.width === 192);
  const restored = frames.findIndex((frame, index) => index > first && frame.width === 320);
  assert.ok(frames[first].at >= requested && frames[restored].at >= restore.at,
    'a scene switched before an explicit command');
  const phases = [frames.slice(0, first), frames.slice(first, restored), frames.slice(restored)].map(part => {
    const changes = part.filter((frame, i) => i && frame.signature !== part[i - 1].signature).length;
    assert.ok(changes >= 0.9 * (part.length - 1), 'a preset phase stopped updating');
    return {frames: part.length, changes};
  });
  assert.ok(await canvas.evaluate(node => node === document.querySelector('#video-preview canvas')));
  assert.equal(opened.size, 1);
  assert.equal(ended.size, 0);
  const closed = Promise.any([watcher.waitForEvent('requestfinished', req => req === stream),
    watcher.waitForEvent('requestfailed', req => req === stream)]);
  await button(panel, '停止预览').click();
  await closed;
  await button(watcher.locator('#notice'), '重新加载').click();
  await watcher.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
  assert.ok(await trigger(watcher, name).isEnabled());
  assert.ok(await button(watcher, '查看输出').isEnabled());
  assert.equal(opened.size, 1);
  assert.equal(ended.size, 1);
  assert.equal(await panel.locator('canvas').count(), 0);
  console.log(JSON.stringify({phases, stale: stale.status(), opened: opened.size, closed: ended.size,
    recallMs: Math.round(frames[first].at - requested), restoreMs: Math.round(frames[restored].at - restore.at),
    maxMaskRGB: Math.max(...frames.map(frame => frame.peak)), minEdgeContrast: Math.min(...frames.map(frame => frame.contrast))}));
  await watcher.close();
  await operator.close();
}

async function main() {
  const browser = await chromium.launch({headless: true, ...(executablePath ? {executablePath} : {})});
  try {
    const run = process.argv[2] === '--library' ? exercisePreset : exercise;
    await run(browser, false);
    await run(browser, true);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
