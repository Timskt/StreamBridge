'use strict';

const assert = require('node:assert/strict');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const url = process.env.STREAMBRIDGE_LIVE_URL;
const code = process.env.STREAMBRIDGE_LIVE_CODE;
const phone = process.env.STREAMBRIDGE_LAYOUT === 'phone';
if (!url || new URL(url).hostname !== '127.0.0.1' || !code) throw new Error('filter test requires a loopback gateway');

function observe({forceMJPEG, inspectQR}) {
  if (forceMJPEG) Object.defineProperty(window, 'VideoDecoder', {value: undefined});
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  const probe = document.createElement('canvas');
  probe.width = 320;
  probe.height = 180;
  const context = probe.getContext('2d', {willReadFrequently: true});
  window.maskedLayerFrames = [];
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = draw.apply(this, args);
    if (!this.canvas.closest('#video-preview') || !(args[0] instanceof ImageBitmap ||
      typeof VideoFrame !== 'undefined' && args[0] instanceof VideoFrame)) return result;
    draw.call(context, this.canvas, 0, 0, 320, 180);
    const pixels = context.getImageData(0, 0, 320, 180).data;
    let fill = 0;
    let white = 0;
    let mask = 0;
    let hash = 0;
    for (let y = 64; y < 72; y++) {
      for (let x = 100; x < 172; x++) {
        const i = (y * 320 + x) * 4;
        white += pixels[i + 1];
        if (pixels[i + 1] > 140 && pixels[i + 1] - pixels[i] > 42) fill++;
      }
    }
    for (let y = 16; y < 48; y += 4) {
      for (let x = 268; x < 300; x += 4) {
        const i = (y * 320 + x) * 4;
        mask = Math.max(mask, pixels[i], pixels[i + 1], pixels[i + 2]);
      }
    }
    for (let i = 100 * 320 * 4; i < pixels.length; i += 80) hash = Math.imul(hash, 31) + (pixels[i] >> 3) | 0;
    const frame = {at: performance.now(), fill, brightness: white / (8 * 72), mask, hash, mjpeg: args[0] instanceof ImageBitmap};
    if (inspectQR) {
      frame.qr = 0;
      frame.dark = 0;
      frame.light = 0;
      for (let y = 0; y < 160; y += 3) {
        for (let x = 0; x < 160; x += 3) {
          const level = pixels[(y * 320 + x) * 4];
          if (level < 40) frame.dark++;
          if (level > 210) frame.light++;
          frame.qr = Math.imul(frame.qr, 31) + (level >> 6) | 0;
        }
      }
    }
    window.maskedLayerFrames.push(frame);
    if (window.maskedLayerFrames.length > 180) window.maskedLayerFrames.shift();
    return result;
  };
}

const button = (parent, name) => parent.getByRole('button', {name, exact: true});
const branch = page => page.evaluate(async () => (await request('status')).processing.find(value => value.filter === 'panel'));
const mark = page => page.evaluate(() => performance.now());

async function run(exercise, {inspectQR = false} = {}) {
  const browser = await chromium.launch({executablePath: process.env.STREAMBRIDGE_TEST_BROWSER || undefined, args: ['--no-proxy-server']});
  try {
    const page = await browser.newPage({viewport: phone ? {width: 390, height: 844} : {width: 1366, height: 900}, isMobile: phone, hasTouch: phone});
    page.setDefaultTimeout(9000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.addInitScript(observe, {forceMJPEG: phone, inspectQR});
    await page.goto(url, {waitUntil: 'domcontentloaded'});
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await page.locator('#workspace').waitFor();
    const templates = page.locator('#filters');
    if (!await templates.isVisible()) await page.locator('#nav-toggle').click();
    await templates.focus();
    await page.keyboard.press('Enter');
    await exercise(page);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}

async function phase(page, after, present) {
  const handle = await page.waitForFunction(({after, present}) => {
    let consecutive = [];
    for (const frame of maskedLayerFrames) {
      if (frame.at <= after) continue;
      const matches = frame.light === undefined
        ? (present ? frame.fill >= 150 : frame.fill <= 10)
        : (present ? frame.light >= 1100 && frame.dark >= 375 : frame.light < 16 && frame.dark > 1800);
      if (!matches) {
        consecutive = [];
        continue;
      }
      consecutive.push(frame);
      if (consecutive.length >= 4 && new Set(consecutive.map(sample => sample.hash)).size >= 3) {
        return {first: consecutive[0].at, confirmed: frame.at};
      }
    }
    return false;
  }, {after, present}, {timeout: 9000});
  return handle.jsonValue();
}

module.exports = {phone, button, branch, mark, phase, run};
