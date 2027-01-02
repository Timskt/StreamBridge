'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {phone, button, branch, mark, run} = require('./masked-layer-browser.cjs');

async function phase(page, after, filled) {
  const test = ({after, filled}) => {
    const frames = window.maskedLayerFrames.filter(value => value.at > after && (filled ? value.fill >= 150 : value.fill <= 10));
    if (frames.length >= 4 && new Set(frames.map(value => value.hash)).size >= 3) return frames.at(-1).at;
    return false;
  };
  const result = await page.waitForFunction(test, {after, filled}, {timeout: 9000});
  return result.jsonValue();
}

run(async page => {
  const picker = page.getByLabel('新图层类型');
  await picker.selectOption('widget');
  await button(page, '添加图层').click();
  const layer = page.locator('.layer-editor');
  const field = name => layer.locator('[data-field=' + name + ']');
  await field('variable').fill('business:load');
  await field('title').fill('设备负载');
  for (const kind of ['line', 'gauge', 'table', 'alerts', 'progress']) {
    await field('kind').selectOption(kind);
    const numeric = ['line', 'gauge', 'progress'].includes(kind);
    assert.equal(await field('min').count(), Number(numeric));
    assert.equal(await field('max').count(), Number(numeric));
    assert.equal(await field('unit').count(), Number(numeric));
    assert.equal(await field('variable').inputValue(), 'business:load');
    if (kind === 'gauge') await field('max').fill('120');
    if (kind === 'progress') assert.equal(await field('max').inputValue(), '');
  }
  await field('refresh_ms').fill('500');
  await field('height').fill('96');
  await field('unit').fill('%');
  assert.ok(await button(layer, '在变量中心查看').isEnabled());
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'horizontal overflow');
  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert);
  assert.equal(await field('kind').inputValue(), 'progress', 'the selected layer should survive save and reapply');
  assert.equal(await field('variable').inputValue(), 'business:load');
  await button(page, '预览已应用效果').click();
  await phase(page, 0, false);
  const original = await branch(page);
  assert.ok(original.pid > 0 && original.starts === 1);
  const before = await mark(page);
  await page.evaluate(() => request('variables', undefined, {operation: 'set', namespace: 'business', key: 'load', type: 'number', value: 82, ttl_seconds: 3}));
  const filled = await phase(page, before, true);
  const shots = process.env.STREAMBRIDGE_WIDGET_SCREENSHOTS;
  if (shots) await page.screenshot({path: path.join(shots, (phone ? 'phone' : 'desktop') + '.png'), fullPage: true});
  const expired = await phase(page, filled, false);
  const current = await branch(page);
  assert.equal(current.pid, original.pid, 'variable update or expiry restarted the encoder');
  assert.equal(current.starts, original.starts);
  const frames = await page.evaluate(() => maskedLayerFrames);
  assert.ok(frames.every(frame => frame.mask <= 25), 'protected pixels exposed');
  if (phone) assert.ok(frames.every(frame => frame.mjpeg));
  const maxGap = frames.slice(1).reduce((max, frame, i) => Math.max(max, frame.at - frames[i].at), 0);
  assert.ok(maxGap < 1000, 'preview stopped for ' + Math.round(maxGap) + ' ms');
  assert.ok(expired - before < 4900, 'expired value remained in the live preview');
  await button(page, '停止预览').click();
  let releaseScopes;
  const scopeReady = new Promise(resolve => {releaseScopes = resolve;});
  await page.route('**/api/variables?view=namespaces*', async route => {
    await scopeReady;
    await route.continue();
  });
  await button(layer, '在变量中心查看').click();
  await page.locator('#variables[aria-current=page]').waitFor({state: 'attached'});
  await page.waitForFunction(() => document.querySelector('#automation-variable-detail input[aria-label="变量名"]')?.value === 'load');
  const scope = page.getByLabel('命名空间', {exact: true});
  try {
    assert.ok(await scope.isDisabled());
    assert.equal(await scope.inputValue(), 'business');
  } finally {
    releaseScopes();
  }
  await page.waitForFunction(() => !document.querySelector('select[aria-label="命名空间"]').disabled);
  assert.equal(await scope.inputValue(), 'business');
  if (phone) await button(page.getByRole('navigation', {name: '变量中心视图'}), '历史').click();
  await button(page, 'panel · 滤镜图层 · 第 2 层').click();
  assert.equal(await field('kind').inputValue(), 'progress');
  assert.equal(await field('variable').inputValue(), 'business:load');
  console.log((phone ? 'phone MJPEG' : 'desktop ' + (frames[0].mjpeg ? 'MJPEG' : 'WebCodecs')) +
    ': ' + frames.length + ' frames, max gap ' + Math.round(maxGap) + ' ms, TTL cleared in ' + Math.round(expired - before) + ' ms');
}).catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});
