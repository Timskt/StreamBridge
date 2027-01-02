'use strict';

const assert = require('node:assert/strict');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {acceptAction} = require('./browser-controls.cjs');

const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: operatorCode,
  STREAMBRIDGE_VIEWER_CODE: viewerCode, STREAMBRIDGE_TEST_CANDIDATE: candidate,
  STREAMBRIDGE_TEST_BROWSER: browserPath} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(operatorCode && viewerCode && candidate && operatorCode !== viewerCode);
const button = (parent, name) => parent.getByRole('button', {name, exact: true});
const original = 'before.mp4';
const replacement = 'after.mp4';

async function login(page, code) {
  await page.goto(address, {waitUntil: 'domcontentloaded'});
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
}

async function collect(page, condition, description, {timeout = 7000, from = 0} = {}) {
  try {
    await page.waitForFunction(condition, from, {timeout});
  } catch (error) {
    if (error.name !== 'TimeoutError') throw error;
    const summary = await page.evaluate(offset => {
      const frames = window.fixtureFrames?.slice(offset) || [];
      return frames.reduce((counts, frame) => {
        counts[frame.band] = (counts[frame.band] || 0) + 1;
        return counts;
      }, {});
    }, from);
    throw new Error(description + ': decoded frame counts ' + JSON.stringify(summary));
  }
}

// Intercept the image drawn by the real MJPEG reader. A small grid in the
// moving part of the synthetic image distinguishes consecutive video frames.
function observePixels() {
  Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true});
  window.fixtureFrames = [];
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = draw.apply(this, args);
    if (!(args[0] instanceof ImageBitmap) || !this.canvas.closest('#video-preview')) return result;
    const frames = window.fixtureFrames;
    if (frames.length === 512 || this.canvas.width < 32 || this.canvas.height < 32) return result;
    const sample = (x, y) => this.getImageData(
      Math.floor(x * this.canvas.width), Math.floor(y * this.canvas.height), 1, 1).data;
    const [r, g, b] = sample(0.55, 0.26);
    const mask = sample(24 / 320, 24 / 180);
    const masked = mask.subarray(0, 3).every(value => value < 55);
    let band = 'other';
    if (r > 175 && g > 175 && b > 175) band = 'camera';
    else if (r > 155 && g < 85 && b > 140) band = 'magenta';
    else if (r > 180 && g > 100 && g < 210 && b < 95) band = 'orange';
    else if (r > 155 && g < 85 && b < 85) band = 'red';
    else if (b > 145 && r < 85 && g < 85) band = 'blue';
    const motion = [];
    for (const y of [0.58, 0.72, 0.88]) {
      for (const x of [0.12, 0.26, 0.42, 0.58, 0.72, 0.86]) {
        const rgb = sample(x, y);
        motion.push((rgb[0] >> 4) << 8 | (rgb[1] >> 4) << 4 | rgb[2] >> 4);
      }
    }
    frames.push({at: performance.now(), band, masked, signature: motion.join(',')});
    return result;
  };
}

async function inspect(operator) {
  return operator.evaluate(async file => {
    const {revision} = await request('config');
    return request('assets/replace', undefined, {action: 'inspect', revision, file});
  }, replacement);
}

async function trigger(operator) {
  const result = await operator.evaluate(() => request('appearance', undefined,
    {source: 'camera', filter: 'main', rule: 'clip', action: 'trigger'}));
  assert.ok(result.current.appearances.some(rule => rule.id === 'clip' && rule.state === 'active'));
}

function phase(frames, label, band, minimum) {
  const matched = frames.filter(frame => frame.band === band);
  const changed = new Set(matched.map(frame => frame.signature)).size;
  assert.ok(changed >= minimum, label + ': saw ' + changed + ' distinct images in ' + matched.length + ' frames');
  return {frames: matched.length, distinctImages: changed};
}

async function run() {
  const browser = await chromium.launch({headless: true, ...(browserPath ? {executablePath: browserPath} : {})});
  try {
    const operator = await browser.newPage({viewport: {width: 1440, height: 960}});
    const viewer = await browser.newPage({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
    const pageErrors = [];
    const opened = new Set(), ended = new Set();
    for (const page of [operator, viewer]) {
      page.setDefaultTimeout(6000);
      page.on('pageerror', error => pageErrors.push(error.name));
    }
    viewer.on('request', req => {
      if (req.method() === 'GET' && new URL(req.url()).pathname === '/api/preview') opened.add(req);
    });
    const terminal = req => { if (opened.has(req)) ended.add(req); };
    viewer.on('requestfinished', terminal);
    viewer.on('requestfailed', terminal);
    await viewer.addInitScript(observePixels);
    await login(operator, operatorCode);
    await operator.evaluate(() => request('director', undefined,
      {source: 'camera', filter: 'main', action: 'trigger', mode: 'set', id: 'browser-baseline', scene: 'insert'}));
    await operator.locator('#asset-library').click();
    await operator.locator('.asset-library-item').filter({has: operator.getByText(original, {exact: true})}).click();
    await button(operator, '替换版本').click();
    const panel = operator.locator('.asset-library-replace');
    await panel.getByLabel('上传替换素材').setInputFiles(candidate);
    await button(panel, '上传新版本').click();
    await panel.getByText('已导入并校验 ' + replacement + '。', {exact: true}).waitFor();
    assert.equal(await panel.getByLabel('新版本素材').inputValue(), replacement);
    await button(panel, '检查替换').click();
    await panel.getByText(/替换检查通过 · 1 处引用/).waitFor();

    await login(viewer, viewerCode);
    await button(viewer, '预览 camera/main').tap();
    await collect(viewer, () => new Set(window.fixtureFrames.filter(frame => frame.band === 'camera' && frame.masked)
      .map(frame => frame.signature)).size >= 4, 'preview did not show moving masked camera video');
    assert.equal(opened.size, 1);
    const response = await [...opened][0].response();
    assert.equal(response?.status(), 200);
    assert.match(await response.headerValue('Content-Type'), /multipart\/x-mixed-replace/);
    const decoder = await operator.evaluate(async () => (await request('status')).preview_decoders);
    assert.equal(decoder.active, 1);
    assert.equal(decoder.viewers, 1);

    await trigger(operator);
    await collect(viewer, () => window.fixtureFrames.some(frame => frame.band === 'red' && frame.masked),
      'old clip did not cut into the existing preview');
    await button(panel, '确认替换').click();
    await acceptAction(operator, '替换并应用');
    await operator.locator('#notice').getByText('素材版本已保存并应用。', {exact: true}).waitFor();
    const commitFrame = await viewer.evaluate(() => window.fixtureFrames.length);
    const pinned = await inspect(operator);
    assert.deepEqual(pinned.previous, [{file: original, active: true}], 'live clip version was no longer pinned after commit');
    assert.equal(pinned.references.length, 1);

    await collect(viewer, from => {
      const current = window.fixtureFrames.slice(from);
      const tail = current.findIndex(frame => frame.band === 'magenta');
      return tail > 0 && current.slice(tail).filter(frame => frame.band === 'camera').length >= 6;
    }, 'old clip did not reach its tail and restore the live camera', {from: commitFrame, timeout: 16000});
    const restoredAt = await viewer.evaluate(() => window.fixtureFrames.length);
    const finished = await operator.evaluate(async () => {
      const {current} = await request('appearance?source=camera&filter=main');
      return current.appearances.find(rule => rule.id === 'clip')?.reason;
    });
    assert.equal(finished, 'playback_ended');
    assert.deepEqual((await inspect(operator)).previous, [{file: original, active: false}]);
    const deleteOld = await operator.request.post(address + '/api/assets/delete?file=' + original,
      {headers: {Authorization: 'Bearer ' + operatorCode, Origin: address}});
    assert.equal(deleteOld.status(), 409, 'rollback protection disappeared with the playback pin');

    await trigger(operator);
    await collect(viewer, from => {
      const current = window.fixtureFrames.slice(from);
      const finished = current.findLastIndex(frame => frame.band === 'blue');
      return finished >= 0 && current.slice(finished + 1).filter(frame => frame.band === 'camera').length >= 5;
    }, 'replacement clip failed to cut in and restore the live camera', {from: restoredAt, timeout: 9000});
    const frames = await viewer.evaluate(() => window.fixtureFrames);
    assert.ok(frames.length < 512, 'preview sample exceeded the fixture limit');
    assert.ok(frames.every(frame => frame.masked), 'a rendered frame lost its privacy mask');
    const maxGapMs = Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
    assert.ok(maxGapMs > 0 && maxGapMs <= 2500, 'longest inter-frame gap: ' + maxGapMs + ' ms');
    const duringOld = frames.slice(commitFrame, restoredAt);
    const afterNew = frames.slice(restoredAt);
    const metrics = {
      frames: frames.length, maxGapMs, masked: frames.filter(frame => frame.masked).length,
      oldAfterCommit: phase(duringOld, 'red old clip after commit', 'red', 4),
      oldMiddle: phase(duringOld, 'orange old clip after commit', 'orange', 3),
      oldTail: phase(duringOld, 'magenta old clip after commit', 'magenta', 3),
      cameraRestored: phase(duringOld, 'underlying live camera after old clip EOF', 'camera', 4),
      newOnNextActivation: phase(afterNew, 'blue replacement clip', 'blue', 4),
      cameraRestoredAgain: phase(afterNew, 'underlying live camera after new clip EOF', 'camera', 4),
    };
    assert.equal(duringOld.some(frame => frame.band === 'blue'), false, 'the new version interrupted the old activation');
    assert.equal(afterNew.some(frame => ['red', 'orange', 'magenta'].includes(frame.band)), false);
    assert.equal(opened.size, 1, 'version replacement reopened the preview request');
    assert.equal(ended.size, 0, 'preview request terminated before all clips were rendered');

    const currentRequest = [...opened][0];
    const closed = Promise.any([
      viewer.waitForEvent('requestfinished', req => req === currentRequest),
      viewer.waitForEvent('requestfailed', req => req === currentRequest),
    ]);
    await viewer.locator('#logout').click();
    await closed;
    const deadline = performance.now() + 8000;
    let reclaimed = false;
    do {
      reclaimed = await operator.evaluate(async () => {
        const decoder = (await request('status')).preview_decoders;
        return decoder.active === 0 && !decoder.viewers;
      });
      if (reclaimed) break;
      await new Promise(resolve => setTimeout(resolve, 150));
    } while (performance.now() < deadline);
    assert.ok(reclaimed, 'preview decoder remained active after logout');
    assert.equal(opened.size, 1, 'logout reopened the preview');
    assert.equal(ended.size, 1, 'logout left the preview request open');
    assert.deepEqual(pageErrors, []);
    console.log(JSON.stringify({...metrics, opened: opened.size, closed: ended.size, previewDecodersAfterLogout: 0}));
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});
