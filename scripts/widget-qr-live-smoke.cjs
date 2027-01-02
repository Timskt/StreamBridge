'use strict';

const assert = require('node:assert/strict');
const {phone, button, branch, mark, run} = require('./masked-layer-browser.cjs');

async function phase(page, after, present) {
  const handle = await page.waitForFunction(({after, present}) => {
    let consecutive = [];
    for (const frame of maskedLayerFrames) {
      if (frame.at <= after) continue;
      const matches = present ? frame.light >= 1100 && frame.dark >= 375 : frame.light < 16 && frame.dark > 1800;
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

run(async page => {
  await page.getByLabel('新图层类型').selectOption('widget');
  await button(page, '添加图层').click();
  const layer = page.locator('.layer-editor');
  const field = name => layer.locator('[data-field=' + name + ']');
  await field('kind').selectOption('qr');
  assert.equal(await field('qr_source').inputValue(), 'fixed');
  assert.equal(await field('variable').count(), 0);
  assert.equal(await field('refresh_ms').count(), 0);
  assert.equal(await field('color').count(), 0);
  assert.equal(await field('title').count(), 0);
  assert.equal(await layer.getByRole('combobox', {name: '受控素材'}).count(), 0);
  await field('text').fill('码'.repeat(33));
  assert.equal(await field('text').evaluate(node => node.validity.valid), false);
  await field('text').fill('北门值守');
  assert.equal(await field('text').evaluate(node => node.validity.valid), true);
  await field('qr_source').selectOption('variable');
  assert.equal(await field('text').count(), 0);
  await button(page, '撤销').click();
  assert.equal(await field('text').inputValue(), '北门值守');
  await button(page, '重做').click();
  assert.equal(await field('qr_source').inputValue(), 'variable');
  assert.equal(await field('text').count(), 0);
  await field('variable').fill('business:public_code');
  await field('width').fill('160');
  await field('height').fill('160');
  await field('refresh_ms').fill('500');
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'horizontal overflow');
  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert);
  assert.equal(await field('variable').inputValue(), 'business:public_code');
  await button(page, '预览已应用效果').click();
  await phase(page, 0, false);
  const original = await branch(page);
  assert.ok(original.pid > 0 && original.starts === 1);
  const before = await mark(page);
  await page.evaluate(() => request('variables', undefined, {operation: 'set', namespace: 'business', key: 'public_code', type: 'string', value: '北门值守', ttl_seconds: 3}));
  const visible = await phase(page, before, true);
  const expired = await phase(page, visible.confirmed, false);
  const current = await branch(page);
  assert.equal(current.pid, original.pid, 'publishing or expiring a QR restarted the encoder');
  assert.equal(current.starts, original.starts);
  const frames = await page.evaluate(() => maskedLayerFrames);
  const moving = new Set(frames.map(frame => frame.hash)).size;
  assert.ok(moving >= 10, 'preview did not sustain picture changes');
  assert.ok(frames.every(frame => frame.mask <= 25), 'protected pixels exposed');
  if (phone) assert.ok(frames.every(frame => frame.mjpeg));
  const maxGap = frames.slice(1).reduce((max, frame, i) => Math.max(max, frame.at - frames[i].at), 0);
  assert.ok(maxGap < 1000, 'preview stopped for ' + Math.round(maxGap) + ' ms');
  assert.ok(expired.first - before < 4500, 'expired QR remained in the live preview until ' + Math.round(expired.first - before) + ' ms');
  assert.ok(expired.confirmed - expired.first < 2600, 'expired placeholder did not sustain moving output');
  await button(page, '停止预览').click();
  console.log((phone ? 'phone MJPEG' : 'desktop ' + (frames[0].mjpeg ? 'MJPEG' : 'WebCodecs')) +
    ': ' + frames.length + ' samples, ' + moving + ' distinct picture hashes, max gap ' + Math.round(maxGap) + ' ms, ' +
    'appeared after ' + Math.round(visible.first - before) + ' ms, expired after ' + Math.round(expired.first - before) +
    ' ms, confirmed after ' + Math.round(expired.confirmed - before) + ' ms');
}, {inspectQR: true}).catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});
