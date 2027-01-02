'use strict';

const assert = require('node:assert/strict');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const url = process.env.STREAMBRIDGE_LIVE_URL;
const code = process.env.STREAMBRIDGE_LIVE_CODE;
const mode = process.env.STREAMBRIDGE_COMPARE_MODE;
if (!url || new URL(url).hostname !== '127.0.0.1' || !code || !['webcodecs', 'mjpeg'].includes(mode)) {
  throw new Error('comparison smoke requires a loopback gateway, local login code, and preview mode');
}

function instrumentPreview(compat) {
  if (compat) Object.defineProperty(window, 'VideoDecoder', {value: undefined});
  const originalDraw = CanvasRenderingContext2D.prototype.drawImage;
  const probe = document.createElement('canvas');
  probe.width = 32;
  probe.height = 18;
  const sample = probe.getContext('2d', {willReadFrequently: true});
  const observations = window.compareObservations = {original: [], effect: [], protected: []};
  window.comparePixelColors = {
    green: ([r, g, b]) => r < 110 && g > 160 && b < 110,
    blue: ([r, g, b]) => r < 110 && g < 110 && b > 160,
    red: ([r, g, b]) => r > 160 && g < 110 && b < 110,
    yellow: ([r, g, b]) => r > 150 && g > 150 && b < 110,
    black: rgb => rgb.every(v => v < 65),
  };
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = originalDraw.apply(this, args);
    if (!this.canvas.closest('#video-preview') || !(args[0] instanceof ImageBitmap || typeof VideoFrame !== 'undefined' && args[0] instanceof VideoFrame)) return result;
    const side = this.canvas.closest('.comparison-side');
    const name = !side ? 'protected' : side.getAttribute('aria-label') === '原画' ? 'original' : 'effect';
    originalDraw.call(sample, this.canvas, 0, 0, 32, 18);
    const pixels = sample.getImageData(0, 0, 32, 18).data;
    const pixel = (x, y) => [...pixels.slice((y * 32 + x) * 4, (y * 32 + x) * 4 + 3)];
    const motion = Array.from(pixels.slice(11 * 32 * 4)).filter((_, i) => i % 4 !== 3).map(value => Math.floor(value / 16)).join('');
    observations[name].push({at: performance.now(), privacy: pixel(2, 2), box: pixel(13, 7), motion,
      pts90k: compat ? null : Math.round(args[0].timestamp * 9 / 100),
      width: this.canvas.width, height: this.canvas.height});
    if (!compat && !window.firstCompareStatus && observations.original.length && observations.effect.length) {
      queueMicrotask(() => {
        window.firstCompareStatus = document.querySelector('#video-preview > .description').textContent;
      });
    }
    if (observations[name].length > 384) observations[name].shift();
    return result;
  };
}

async function collect(page, name, after, color, point = 'box') {
  try {
    await page.waitForFunction(({name, after, color, point}) => {
      const test = window.comparePixelColors[color];
      const frames = window.compareObservations[name].filter(row => row.at > after).slice(-8);
      return frames.length >= 6 && frames.slice(-6).every(row => test(row[point])) && new Set(frames.map(row => row.motion)).size >= 4;
    }, {name, after, color, point}, {timeout: 8500});
  } catch (error) {
    const state = await page.locator('#video-preview').innerText().catch(() => 'no preview panel');
    const observed = await page.evaluate(name => window.compareObservations[name].slice(-3).map(({box, privacy}) => ({box, privacy})), name);
    throw new Error(name + ' did not sustain ' + color + ' frames, pixels ' + JSON.stringify(observed) + '\n' + state, {cause: error});
  }
}

function observeRequests(page) {
  const requests = [];
  const active = new Set();
  page.on('request', request => {
    const parsed = new URL(request.url());
    if (parsed.pathname !== '/api/preview' || request.method() === 'POST' && !request.postDataJSON()?.filter) return;
    const role = request.method() === 'POST' ? 'draft' : 'original';
    requests.push({request, role, compare: parsed.searchParams.get('compare_id'), format: parsed.searchParams.get('format')});
    active.add(request);
  });
  page.on('requestfailed', request => active.delete(request));
  page.on('requestfinished', request => active.delete(request));
  return {requests, active};
}

async function backend(page, expectedDecoders, expectedWorkers) {
  let status;
  for (let attempt = 0; attempt < 40; attempt++) {
    status = await page.evaluate(() => request('status'));
    if (status.preview_decoders?.active === expectedDecoders && status.filter_limit?.active === expectedWorkers) return status;
    await new Promise(resolve => setTimeout(resolve, 125));
  }
  assert.fail('gateway previews or encoders not reclaimed: ' + JSON.stringify({preview: status.preview_decoders, filters: status.filter_limit}));
}

async function waitForReclaim(page, active) {
  await backend(page, 0, 1);
  for (let attempt = 0; active.size && attempt < 20; attempt++) await new Promise(resolve => setTimeout(resolve, 100));
  assert.equal(active.size, 0, 'the browser did not close the preview GET and POST');
}

const button = (page, name) => page.getByRole('button', {name, exact: true});
const maxGap = rows => rows.slice(1).reduce((max, value, index) => Math.max(max, Math.round(value.at - rows[index].at)), 0);

async function main() {
  const browser = await chromium.launch({executablePath: process.env.STREAMBRIDGE_TEST_BROWSER || undefined, args: ['--no-proxy-server']});
  try {
    const errors = [];
    const page = await browser.newPage({viewport: mode === 'mjpeg' ? {width: 390, height: 844} : {width: 1366, height: 900}, isMobile: mode === 'mjpeg', hasTouch: mode === 'mjpeg'});
    page.on('pageerror', error => errors.push(error.message));
    const {requests, active} = observeRequests(page);
    await page.addInitScript(instrumentPreview, mode === 'mjpeg');
    await page.goto(url, {waitUntil: 'domcontentloaded'});
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await page.locator('#workspace').waitFor();
    const sidebar = page.locator('#filters');
    if (!await sidebar.isVisible()) await page.locator('#nav-toggle').click();
    await sidebar.click();
    await page.locator('.filter-inspector [data-field=color]').waitFor();
    const compare = button(page, '原画对比');
    const mark = () => page.evaluate(() => performance.now());
    const opened = await mark();
    await compare.click();
    await collect(page, 'original', opened, 'yellow', 'privacy');
    await collect(page, 'effect', opened, 'green');
    assert.equal(active.size, 2, 'original and draft streams must both stay open');
    assert.ok(requests.length === 2 && requests[0].compare && requests[0].compare === requests[1].compare);
    assert.ok(requests.every(row => row.format === (mode === 'mjpeg' ? 'mjpeg' : null)));
    const alignment = page.locator('#video-preview > .description');
    if (mode === 'webcodecs') {
      assert.match(await page.evaluate(() => window.firstCompareStatus), /原画 PTS.*效果 PTS.*ms/,
        'the first decoded pair must publish both timestamps before the next frame');
    }
    assert.match(await alignment.textContent(), mode === 'mjpeg' ? /不携带视频 PTS/ : /原画 PTS.*效果 PTS.*ms/);
    for (const {request} of requests) {
      const response = await request.response();
      assert.equal(await response.headerValue('X-Preview-Max-Fps'), mode === 'mjpeg' ? '8' : null);
    }
    const sideStatus = page.locator('#video-preview .comparison-side .description');
    assert.equal(await sideStatus.count(), 2);
    for (const status of await sideStatus.all()) {
      assert.equal((await status.innerText()).includes('预览上限 8 帧/秒'), mode === 'mjpeg');
    }
    const activeResources = await backend(page, mode === 'mjpeg' ? 2 : 0, 2);

    await button(page, '滑动').click();
    const slider = page.getByRole('slider', {name: '原画显示比例'});
    await slider.fill('75');
    assert.equal(await slider.getAttribute('aria-valuetext'), '原画 75%');
    await button(page, '并排').click();
    await button(page, '固定原画').click();
    const held = await mark();
    await collect(page, 'effect', held, 'green');
    assert.equal(await page.evaluate(held => window.compareObservations.original.filter(row => row.at > held).length, held), 0);
    const fixed = await alignment.textContent();
    assert.match(fixed, /静态参考/);
    assert.doesNotMatch(fixed, /偏差|PTS 接近/);
    if (mode === 'webcodecs') {
      const pinned = await page.evaluate(() => window.compareObservations.original.at(-1).pts90k);
      assert.ok(fixed.includes('原画 PTS ' + pinned));
      assert.ok((await sideStatus.first().innerText()).includes('扩展 PTS ' + pinned));
    }
    await button(page, '恢复原画').click();
    const resumed = await mark();
    await collect(page, 'original', resumed, 'yellow', 'privacy');
    assert.match(await alignment.textContent(), mode === 'mjpeg' ? /无法测量时间戳对齐/ : /原画 PTS.*效果 PTS.*ms/);

    const color = page.locator('.filter-inspector [data-field=color]');
    const edited = await mark();
    await color.fill('#ff2020');
    await collect(page, 'effect', edited, 'red');
    await collect(page, 'original', edited, 'yellow', 'privacy');
    const selector = page.getByLabel('选择滤镜模板');
    const switched = await mark();
    await selector.selectOption({label: 'alternate'});
    await collect(page, 'effect', switched, 'blue');
    await collect(page, 'original', switched, 'yellow', 'privacy');
    const returned = await mark();
    await selector.selectOption({label: 'main'});
    await collect(page, 'effect', returned, 'red');
    const beforeApply = await page.evaluate(({opened, held, resumed, edited, switched, returned}) => {
      const rows = window.compareObservations;
      return {
        originalStartMS: Math.round(rows.original[0].at - opened),
        draftStartMS: Math.round(rows.effect[0].at - opened),
        originalFrames: rows.original.length, draftFrames: rows.effect.length,
        originalContinuous: rows.original.filter(row => row.at > resumed).map(row => row.at),
        frozen: rows.original.filter(row => row.at > held && row.at < resumed).length,
        segments: [[opened, edited, 'green'], [edited, switched, 'red'], [switched, returned, 'blue'], [returned, Infinity, 'red']]
          .map(([start, end, color]) => rows.effect.filter(row => row.at > start && row.at < end && window.comparePixelColors[color](row.box))),
      };
    }, {opened, held, resumed, edited, switched, returned});
    assert.equal(requests.filter(row => row.role === 'original').length, 1, 'editing or selecting a template restarted the original');
    assert.equal(requests.filter(row => row.role === 'draft').length, 4);
    assert.equal(active.size, 2);
    assert.ok(requests.every(row => row.compare === requests[0].compare));
    assert.ok(beforeApply.originalFrames > 25 && beforeApply.draftFrames >= 24);
    const rawGap = maxGap(beforeApply.originalContinuous.map(at => ({at})));
    assert.ok(rawGap < 1600, 'original canvas froze while the effect decoder changed: ' + rawGap + ' ms');

    const width = page.getByLabel('输出宽度（像素）');
    await width.fill('17');
    const rightStatus = page.locator('#video-preview section[aria-label="草稿效果"] .description');
    await rightStatus.getByText('滤镜草稿无效，请检查图层、编码器和参数', {exact: true}).waitFor();
    const rejected = await mark();
    await collect(page, 'original', rejected, 'yellow', 'privacy');
    assert.equal(active.size, 1, 'a rejected draft disconnected the original');
    assert.equal(await page.evaluate(rejected => window.compareObservations.effect.filter(row => row.at > rejected).length, rejected), 0,
      'an invalid draft kept rendering frames');
    let busyReplies = 0;
    let correctedDraftRequests = 0;
    // Keep the real gateway and streams. Delay only the first corrected POST
    // with the same response the gateway uses while retiring an old worker.
    await page.route('**/api/preview?*', route => {
      const request = route.request();
      if (request.method() !== 'POST' || request.postDataJSON()?.filter?.width !== 320) return route.continue();
      correctedDraftRequests++;
      if (busyReplies) return route.continue();
      busyReplies++;
      return route.fulfill({status: 429, headers: {'Retry-After': '1'}, json: {error: '已有草稿预览正在运行'}});
    });
    const corrected = await mark();
    await width.fill('320');
    await collect(page, 'effect', corrected, 'red');
    await collect(page, 'original', corrected, 'yellow', 'privacy');
    assert.equal(requests.filter(row => row.role === 'original').length, 1);
    assert.equal(correctedDraftRequests, 2, 'one retry must recover an explicitly busy draft');
    assert.equal(active.size, 2);

    await button(page, '保存并应用全部配置').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已应用');
    const applied = await mark();
    await collect(page, 'effect', applied, 'red');
    assert.equal(requests.filter(row => row.role === 'original').length, 1, 'apply restarted the unchanged original');

    const layers = page.getByLabel('新图层类型');
    const privacy = await mark();
    await layers.selectOption('mask');
    await button(page, '添加图层').click();
    assert.equal(await page.locator('#video-preview .comparison-side').count(), 0, 'existing unmasked canvas remained in the DOM');
    await waitForReclaim(page, active);
    const protectedOpened = await mark();
    await compare.click();
    await page.getByText('此模板含隐私处理，已隐藏原画侧。仅显示受保护的画面。').waitFor();
    await collect(page, 'protected', protectedOpened, 'black', 'privacy');
    assert.equal(await page.evaluate(privacy => window.compareObservations.original.filter(row => row.at > privacy + 100).length, privacy), 0);
    assert.ok(await page.evaluate(protectedOpened => window.compareObservations.protected.filter(row => row.at > protectedOpened)
      .every(row => row.privacy.every(value => value < 65)), protectedOpened), 'a protected frame revealed the unmasked sentinel');
    assert.equal(requests.filter(row => row.role === 'original').length, 1);
    assert.equal(active.size, 1, 'protected mode must use one stream');
    await button(page, '停止预览').click();
    await waitForReclaim(page, active);
    assert.equal(errors.length, 0, errors.join('\n'));
    console.log(JSON.stringify({mode, requests: requests.length, busyReplies, originalFrames: beforeApply.originalFrames, draftFrames: beforeApply.draftFrames,
      originalStartMS: beforeApply.originalStartMS, draftStartMS: beforeApply.draftStartMS, originalMaxGapMS: rawGap,
      draftMaxPlayingGapMS: Math.max(...beforeApply.segments.map(maxGap)),
      draftReplacementsMS: beforeApply.segments.slice(1).map((segment, index) => Math.round(segment[0].at - [edited, switched, returned][index])),
      freezeFrames: beforeApply.frozen, concurrentPreviewDecoders: activeResources.preview_decoders.active,
      previewDecoderRSSMiB: activeResources.preview_decoders.rss_mib, gatewayRSSMiB: activeResources.resources?.rss_mib,
      gatewayLiveHeapMiB: activeResources.resources?.live_heap_mib, previewDecodersAfterClose: 0, openPreviewRequestsAfterClose: active.size}));
  } finally {
    await browser.close();
  }
}

main().catch(error => {console.error(error); process.exitCode = 1;});
