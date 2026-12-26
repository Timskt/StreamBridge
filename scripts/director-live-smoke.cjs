'use strict';

// Opt-in integration smoke for the real Go editor and Gateway. The caller
// supplies only a loopback URL and the temporary local editor login code.
const assert = require('node:assert/strict');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const url = process.env.STREAMBRIDGE_LIVE_URL;
const code = process.env.STREAMBRIDGE_LIVE_CODE;
const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
if (!url || !code || !url.startsWith('http://127.0.0.1:')) {
  throw new Error('the live director smoke requires a loopback editor URL and temporary code');
}

const button = (page, name) => page.getByRole('button', {name, exact: true});
const colors = {
  black: pixel => pixel.every(value => value < 85),
  green: pixel => pixel[0] < 130 && pixel[1] > 130 && pixel[2] < 140,
  cyan: pixel => pixel[0] < 130 && pixel[1] > 130 && pixel[2] > 130,
  red: pixel => pixel[0] > 150 && pixel[1] < 130 && pixel[2] < 130,
};

async function waitFor(page, predicate, message, timeout = 5000, argument) {
  try {
    await page.waitForFunction(predicate, argument, {timeout});
  } catch {
    throw new Error(message + ': ' + await page.locator('#page').innerText().catch(() => 'page unavailable'));
  }
}

async function pixelAt(page, x, y) {
  return page.locator('#video-preview canvas').evaluate((canvas, point) => {
    const context = canvas.getContext('2d', {willReadFrequently: true});
    return Array.from(context.getImageData(point.x, point.y, 1, 1).data).slice(0, 3);
  }, {x, y});
}

async function backendPreviewCount(page, code) {
  return page.evaluate(async code => {
    const response = await fetch('/__director_test/preview', {headers: {Authorization: 'Bearer ' + code}, cache: 'no-store'});
    return response.ok ? Number(await response.text()) : -1;
  }, code);
}

async function waitForPixel(page, x, y, matches, label) {
  const deadline = Date.now() + 6000;
  let matchingFrames = 0;
  let lastPixel;
  while (Date.now() < deadline) {
    lastPixel = await pixelAt(page, x, y).catch(() => undefined);
    matchingFrames = lastPixel && matches(lastPixel) ? matchingFrames + 1 : 0;
    if (matchingFrames >= 2) return lastPixel;
    await new Promise(resolve => setTimeout(resolve, 180));
  }
  assert.ok(lastPixel, label + ' output canvas did not contain a decoded frame');
  assert.fail(label + ' output pixel was not stable across decoded frames: ' + lastPixel.join(','));
}

async function runtimeScene(page, name) {
  await waitFor(page, () => {
    const summary = document.querySelector('.director-runtime-summary')?.innerText || '';
    return summary.includes('当前主场景') && summary.includes(name);
  }, 'director runtime did not select ' + name, 7000);
}

async function run() {
  let browser;
  const errors = [];
  const previewRequests = new Set();
  const previewTerminals = new Set();
  const previewEvents = [];
  try {
    browser = await chromium.launch({headless: true, ...(browserPath ? {executablePath: browserPath} : {})});
    const page = await browser.newPage({viewport: {width: 1440, height: 960}});
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => {
      if (request.method() === 'GET' && new URL(request.url()).pathname === '/api/preview') {
        previewRequests.add(request);
        previewEvents.push('opened');
      }
    });
    const markTerminal = request => {
      if (previewRequests.has(request)) {
        previewTerminals.add(request);
        previewEvents.push(request.failure()?.errorText || 'finished');
      }
    };
    page.on('requestfinished', markTerminal);
    page.on('requestfailed', markTerminal);
    await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
    await page.goto(url, {waitUntil: 'domcontentloaded', timeout: 4000});
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await button(page, '场景编排').click();
    await waitFor(page, () => document.querySelector('#director-status')?.textContent === '运行中', 'live editor did not report a running gateway');
    assert.equal(await page.locator('#director-trigger').isDisabled(), false, 'the RTSP output was not assigned to the shared filter');

    await button(page, '实时输出').click();
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 5;
    }, 'the live Gateway preview did not show sustained changing decoded frames', 7000);
    assert.equal(previewRequests.size, 1, 'one browser view should keep one MJPEG request');
    await waitForPixel(page, 15, 15, colors.black, 'privacy-mask baseline');

    // Set the permanent restoration scene, then apply a scene name and layer edit
    // while the decoded view remains open. The two pixel locations prove both
    // that changes reached encoded video and that the baseline mask stayed active.
    await page.locator('#director-scene-list button').nth(0).click();
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'set scene did not reach the real Director API');
    await runtimeScene(page, '值守场景');
    await waitForPixel(page, 104, 100, colors.green, 'guard scene');

    await page.locator('#director-inspector [data-field=name]').fill('值守场景·热更新');
    await page.locator('#director-layer-strip [role=listitem] button').first().click();
    await button(page, '专家').click();
    await page.locator('#director-inspector [data-field=x]').fill('110');
    await page.locator('#director-inspector [data-field=color]').fill('#00ffff');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用', 'real save/apply did not finish');
    await waitForPixel(page, 114, 100, colors.cyan, 'hot-applied guard layer');
    assert.equal(previewRequests.size, 1, 'metadata and layer apply restarted the browser preview request');

    // A temporary scene must support renewal and cancellation with restoration.
    await page.locator('#director-scene-list button').nth(1).click();
    await page.locator('#director-mode button').nth(1).click();
    await page.locator('#director-ttl').fill('4');
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'temporary scene trigger failed');
    await runtimeScene(page, '告警场景');
    await waitForPixel(page, 214, 100, colors.red, 'temporary alert scene');
    await button(page, '续期 4 秒').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent === '已延长场景持续时间。', 'scene renewal failed');
    await button(page, '取消激活').last().click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('已取消激活'), 'scene cancellation failed');
    await runtimeScene(page, '值守场景·热更新');
    await waitForPixel(page, 114, 100, colors.cyan, 'cancel restoration');

    await page.locator('#director-ttl').fill('2');
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'second temporary scene trigger failed');
    await runtimeScene(page, '告警场景');
    await waitForPixel(page, 214, 100, colors.red, 'short-lived alert scene');
    await runtimeScene(page, '值守场景·热更新', 7000);
    await waitForPixel(page, 114, 100, colors.cyan, 'TTL automatic restoration');
    await waitForPixel(page, 15, 15, colors.black, 'privacy mask after scene restoration');
    assert.equal(previewRequests.size, 1, 'scene trigger, renewal, cancellation or expiry restarted preview');

    await button(page, '网络与日志').click();
    await waitFor(page, () => !document.querySelector('#director-runtime'), 'leaving the Director page did not release its runtime view');
    const cancellationDeadline = Date.now() + 8000;
    let backendPreviewHandlers = -1;
    let consecutiveZeroSamples = 0;
    while (Date.now() < cancellationDeadline && consecutiveZeroSamples < 4) {
      backendPreviewHandlers = await backendPreviewCount(page, code);
      consecutiveZeroSamples = backendPreviewHandlers === 0 ? consecutiveZeroSamples + 1 : 0;
      if (consecutiveZeroSamples < 4) await new Promise(resolve => setTimeout(resolve, 150));
    }
    assert.equal(backendPreviewHandlers, 0, 'the actual Go preview handler remained active after navigation');
    assert.equal(consecutiveZeroSamples, 4, 'the backend preview did not remain closed after navigation');
    assert.equal(previewRequests.size, 1, 'navigation reopened the browser preview stream');
    assert.deepEqual(errors, [], 'browser raised a page exception');
    console.log(JSON.stringify({
      passed: true,
      scope: 'real Go Gateway/editor, loopback generated H.264 RTSP camera, filtered RTSP output, Chromium MJPEG preview',
      preview_requests: previewRequests.size,
      browser_preview_requests_closed: previewTerminals.size,
      backend_preview_handlers_after_navigation: backendPreviewHandlers,
      checks: ['decoded moving frames', 'mask pixels', 'scene pixels', 'metadata and layer save/apply', 'renew', 'cancel restoration', 'TTL restoration'],
      page_errors: errors,
    }, null, 2));
  } finally {
    await browser?.close();
  }
}

run().catch(error => {
  console.error('real Gateway scene director browser smoke failed');
  console.error(error.message);
  process.exitCode = 1;
});
