'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {phone, button, branch, mark, run} = require('./masked-layer-browser.cjs');

async function phase(page, after, dark) {
  const result = await page.waitForFunction(({after, dark}) => {
    const frames = maskedLayerFrames.filter(frame => frame.at > after && (dark ? frame.brightness < 155 : frame.brightness > 228));
    if (frames.length >= 4 && new Set(frames.map(frame => frame.hash)).size >= 3) return frames[0].at;
    return false;
  }, {after, dark}, {timeout: 9000});
  return result.jsonValue();
}

const set = (page, namespace, key, type, literal, ttl = 45) => page.evaluate(({namespace, key, type, literal, ttl}) => {
  const fields = JSON.stringify({operation: 'set', namespace, key, type, ttl_seconds: ttl});
  return request('variables', undefined, undefined, fields.slice(0, -1) + ',"value":' + literal + '}');
}, {namespace, key, type, literal, ttl});

run(async page => {
  await page.getByLabel('新图层类型').selectOption('eq');
  await button(page, '添加图层').click();
  const layer = page.locator('.layer-editor');
  await layer.locator('[data-field=brightness]').fill('-0.5');
  const rule = layer.locator('.appearance-editor[data-appearance-scope=filter-layer]');
  await rule.locator(':scope > summary').click();
  await rule.locator('[data-field=appearance_mode]').selectOption('variable');
  await rule.locator('[data-field=id]').fill('notice');
  const block = (...parts) => rule.locator('[data-condition-path="root' + parts.map(part => '-' + part).join('') + '"]');
  const comparison = (...parts) => block(...parts).locator(':scope > .appearance-comparison');
  const action = (parent, name) => button(parent.locator(':scope > .appearance-condition-actions'), name);
  const key = (terminal, name) => terminal.locator('[data-field=' + name + ']');
  async function predicate(terminal, reference, operator, value) {
    await key(terminal, 'key').fill(reference);
    await key(terminal, 'operator').selectOption(operator);
    if (value !== undefined) await key(terminal, 'value').fill(value);
  }
  await predicate(comparison(), 'business:count', 'gt', '9007199254740992');
  await action(block(), '组合条件').click();
  assert.equal(await block().locator(':scope > select').inputValue(), 'all');
  await predicate(comparison(1), 'camera:visible', 'eq', 'true');
  await action(block(1), '组合条件').click();
  await block(1).locator(':scope > select').selectOption('any');
  await predicate(comparison(1, 1), 'web:mode', 'eq', 'quiet');
  await action(block(1, 1), '取反').click();
  assert.ok(await action(block(1, 1, 'n'), '取反').isDisabled(), 'limit nesting to four levels');
  await button(block(1, 1), '取消取反').click();
  assert.equal(await key(comparison(1, 1), 'value').inputValue(), 'quiet');
  await action(block(1, 1), '取反').click();
  await action(block(), '添加条件').click();
  const remove = action(block(2), '移除');
  await remove.click();
  const dialog = page.getByRole('dialog', {name: '移除条件'});
  await dialog.waitFor();
  await page.keyboard.press('Escape');
  await dialog.waitFor({state: 'detached'});
  assert.equal(await remove.evaluate(element => document.activeElement === element), true);
  await remove.click();
  await button(dialog, '移除').click();
  assert.equal(await block(2).count(), 0);
  assert.equal(await key(comparison(1, 1, 'n'), 'key').inputValue(), 'web:mode');

  await rule.getByText('模拟触发', {exact: true}).click();
  const samples = rule.locator('.appearance-samples');
  const sample = (name, literal) => samples.getByLabel(name, {exact: true}).fill(literal);
  async function simulate(matches) {
    await button(rule, '计算规则').click();
    await rule.locator('.appearance-feedback').filter({hasText: matches ? '变量条件成立' : '变量条件未成立'}).waitFor();
  }
  await sample('business:count', '9007199254740993');
  await simulate(false);
  await sample('camera:visible', 'true');
  await simulate(true);
  await sample('business:count', '9007199254740992');
  await simulate(false);
  await sample('business:count', '"9007199254740993"');
  await simulate(false);
  await sample('business:count', '9007199254740993');
  await sample('camera:visible', 'false');
  await sample('web:mode', '"loud"');
  await simulate(true);
  await sample('web:mode', '"quiet"');
  await simulate(false);
  if (phone) {
    await page.setViewportSize({width: 320, height: 700});
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), '320 px overflow');
    assert.ok(await key(comparison(1, 1, 'n'), 'key').evaluate(node => node.offsetWidth >= 116));
    await page.setViewportSize({width: 390, height: 844});
  }
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'document overflow');
  const fits = await rule.locator('.appearance-conditions').evaluate(element => [...element.querySelectorAll('input,select,button')].every(field => {
    const outer = field.closest('.appearance-condition').getBoundingClientRect();
    const bounds = field.getBoundingClientRect();
    return !bounds.width || (field.tagName === 'BUTTON' || bounds.width >= 64) && bounds.right <= outer.right;
  }));
  assert.ok(fits, 'a condition control is cramped or overflows');
  const shots = process.env.STREAMBRIDGE_APPEARANCE_SCREENSHOTS;
  if (shots) {
    await page.evaluate(() => window.scrollTo({top: 0, behavior: 'instant'}));
    const clip = await rule.locator('.appearance-conditions').boundingBox();
    await page.screenshot({path: path.join(shots, (phone ? 'phone' : 'desktop') + '.png'), clip, fullPage: true});
  }

  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert);
  assert.equal(await key(comparison(1, 1, 'n'), 'value').inputValue(), 'quiet');
  let connections = 0;
  page.on('request', entry => {
    const url = new URL(entry.url());
    // The configuration diff also POSTs /api/preview, without a media source.
    if (url.pathname === '/api/preview' && url.searchParams.has('source')) connections++;
  });
  await button(page, '预览已应用效果').click();
  await phase(page, 0, false);
  const original = await branch(page);
  assert.ok(original.pid > 0);
  const initial = await mark(page);
  await set(page, 'business', 'count', 'number', '9007199254740993');
  const trigger = await mark(page);
  await set(page, 'camera', 'visible', 'bool', 'true', 4);
  const activated = await phase(page, trigger, true);
  const expired = await phase(page, activated + 2100, false);
  const retrigger = await mark(page);
  await set(page, 'web', 'mode', 'string', '"loud"');
  await phase(page, retrigger, true);
  await key(comparison(0), 'value').fill('9007199254740993');
  const edited = await mark(page);
  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert);
  const disabledByEdit = await phase(page, edited, false);
  await key(comparison(0), 'value').fill('9007199254740992');
  const restored = await mark(page);
  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert);
  const enabledByEdit = await phase(page, restored, true);
  const turnOff = await mark(page);
  await set(page, 'web', 'mode', 'string', '"quiet"');
  await phase(page, turnOff, false);
  const frames = await page.evaluate(() => maskedLayerFrames);
  assert.ok(frames.filter(frame => frame.at > initial).length >= 20, 'too few rendered frames');
  assert.ok(frames.every(frame => frame.mask <= 25), 'protected pixels exposed');
  if (phone) assert.ok(frames.every(frame => frame.mjpeg));
  const gap = Math.max(...frames.slice(1).map((frame, index) => frame.at - frames[index].at));
  assert.ok(gap < 2400, 'preview freeze for ' + gap.toFixed(0) + ' ms');
  assert.ok(expired - trigger >= 3000 && expired - trigger < 5900, 'expiry did not remove effect in time');
  assert.equal(connections, 1, 'unexpected preview connection count ' + connections);
  await button(page, '停止预览').click();

  await button(comparison(0), '查看变量').click();
  await page.locator('#variables[aria-current=page]').waitFor({state:'attached'});
  await page.waitForFunction(() => document.querySelector('#automation-variable-detail input[aria-label="变量名"]')?.value === 'count');
  if (phone) await button(page.getByRole('navigation', {name: '变量中心视图'}), '历史').click();
  await button(page, 'panel · 滤镜图层 · 第 2 层 · 出现规则 notice').click();
  assert.equal(await key(comparison(0), 'key').evaluate(element => document.activeElement === element), true);
  console.log((phone ? 'phone MJPEG' : 'desktop ' + (frames[0].mjpeg ? 'MJPEG' : 'WebCodecs')) +
    ': ' + frames.length + ' frames, max gap ' + gap.toFixed(0) + ' ms, onset ' + (activated - trigger).toFixed(0) +
    ' ms, TTL cleared in ' + (expired - trigger).toFixed(0) + ' ms, live edits in ' +
    (disabledByEdit - edited).toFixed(0) + '/' + (enabledByEdit - restored).toFixed(0) + ' ms');
}).catch(error => {
  console.error(error.message);
  process.exitCode = 1;
});
