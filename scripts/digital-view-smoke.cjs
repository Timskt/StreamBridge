'use strict';

const {acceptAction} = require('./browser-controls.cjs');

// Exercise the embedded digital-view page against local stateful fake APIs.
const assert = require('node:assert/strict');
const {once} = require('node:events');
const fs = require('node:fs/promises');
const http = require('node:http');
const path = require('node:path');
const {randomUUID} = require('node:crypto');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const web = path.resolve(__dirname, '../internal/editor/web');
const code = randomUUID();
const sourceID = 'camera-1';
const filterID = 'camera-view';
let config = {sources: [{id: sourceID, url: '', backup_url: '', targets: [], history: {enabled: true, seconds: 30},
  rtsp_outputs: [{path: '/live', filter: filterID}, {path: '/detail', filter: filterID}, {path: '/raw'}], srt_outputs: [], whip_outputs: [],
  virtual_channels: [{id: 'detail', name: '细节通道', filter: filterID, x: 320, y: 180, width: 640, height: 360, targets: []},
    {id: 'plain', name: '未处理通道', x: 0, y: 0, width: 640, height: 360, targets: []}],
  reconnect: {min_seconds: 2, max_seconds: 30}},
  {id: 'second', targets: [{id: 'office', filter: filterID}], srt_outputs: [{filter: filterID}],
    whip_outputs: [{filter: filterID}], virtual_channels: [{id: 'off', filter: filterID, disabled: true}]},
  {id: 'disabled', disabled: true, rtsp_outputs: [{path: 'off', filter: filterID}]},
  {id: 'personal', virtual_source: {clock: 'viewer'}, rtsp_outputs: [{path: 'personal'}]},
  {id: 'missing', rtsp_outputs: [{path: 'gone', filter: 'gone'}]},
  {id: 'paused', rtsp_outputs: [{path: 'paused', disabled: true, filter: filterID}]}],
  filters: [{id: filterID, layers: [{type: 'mask', width: 64, height: 48}], director_scenes: [
  {id: 'wide', name: '数字广角', layers: [{type: 'crop', x: 0, y: 0, width: 1280, height: 720}],
    audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0},
  {id: 'tele', name: '数字细节', layers: [{type: 'crop', x: 320, y: 180, width: 640, height: 360}],
    audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0}
]}, {id: 'plain', layers: []}]};
const commands = [];
const reads = [];
let holdPreview;
let revision = 'r1';
let applied = structuredClone(config);
let current = {scene: '', activation: '', mode: '', state: 'running', restore_scene: '',
  overlays: [], active: [], pending: [], events: []};

function send(response, status, value) {
  response.writeHead(status, {'Content-Type': 'application/json', 'Cache-Control': 'no-store'});
  response.end(JSON.stringify(value));
}

const server = http.createServer(async (request, response) => {
  const url = new URL(request.url, 'http://localhost');
  if (!url.pathname.startsWith('/api/')) {
    if (url.pathname === '/favicon.ico') return response.writeHead(204).end();
    const name = url.pathname === '/' ? 'index.html' : url.pathname.slice(1);
    if (!/^[a-z][a-z0-9-]*\.(?:html|css|js)$/.test(name)) return response.writeHead(404).end();
    try {
      const body = await fs.readFile(path.join(web, name));
      response.writeHead(200, {'Content-Type': name.endsWith('.html') ? 'text/html; charset=utf-8' :
        name.endsWith('.css') ? 'text/css; charset=utf-8' : 'text/javascript; charset=utf-8',
        'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; media-src blob:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"});
      return response.end(body);
    } catch { return response.writeHead(404).end(); }
  }
  if (request.headers.authorization !== 'Bearer ' + code) return send(response, 401, {error: 'authentication failed'});
  if (url.pathname === '/api/config') return send(response, 200, {config, revision, application: 'applied'});
  if (url.pathname === '/api/status') return send(response, 200, {running: true, uptime_seconds: 5, filter_enabled: true,
    onvif_enabled: true, recording_enabled: true, variables_enabled: true, sources: [], targets: []});
  if ((url.pathname === '/api/preview' && request.method === 'GET') || url.pathname === '/api/source-history/replay') {
    reads.push({path: url.pathname, ...Object.fromEntries(url.searchParams)});
    if (holdPreview) {
      holdPreview(response);
      holdPreview = undefined;
      response.writeHead(200, {'Content-Type': url.searchParams.get('format') === 'mjpeg' ?
        'multipart/x-mixed-replace; boundary=ffmpeg' : 'application/octet-stream'});
      return response.flushHeaders();
    }
    if (url.pathname === '/api/source-history/replay') return response.writeHead(204).end();
    return send(response, 409, {error: '测试分支不可用'});
  }
  if (url.pathname === '/api/preview') return send(response, 200, {changes: [], restart: false});
  if (url.pathname === '/api/save') {
    const payload = await readJSON(request);
    config = payload.config;
    revision = 'r2';
    return send(response, 200, {config, revision});
  }
  if (url.pathname === '/api/reload') {
    applied = structuredClone(config);
    return send(response, 200, {ok: true});
  }
  if (url.pathname !== '/api/director' || request.method !== 'POST') return send(response, 404, {error: 'unknown endpoint'});
  let command;
  try { command = await readJSON(request); }
  catch { return send(response, 400, {error: 'invalid command'}); }
  const virtualID = command.source.startsWith(sourceID + '#') ? command.source.slice(sourceID.length + 1) : '';
  const virtual = virtualID ? applied.sources[0].virtual_channels.find(channel => channel.id === virtualID) : undefined;
  assert.ok(!virtualID || virtual, 'virtual channel must exist in applied configuration');
  assert.ok(!virtual || command.filter === 'virtual-' + sourceID + '-' + virtualID, 'virtual channel must use its own rendition ID');
  const sceneTemplate = applied.filters.find(filter => filter.id === (virtual?.filter || command.filter));
  assert.ok(virtual ? sceneTemplate : applied.filters.some(filter => filter.id === command.filter),
    'director filter must exist in applied configuration');
  commands.push(command);
  if (command.action === 'status') {
    const route = applied.digital_cruises?.find(item => item.source === command.source && item.filter === sceneTemplate.id);
    const cruise = route?.enabled ? {preset: route.presets[0], position: 1, total: route.presets.length,
      interval_seconds: route.interval_seconds, paused: Boolean(current.activation),
      next_change: new Date(Date.now() + route.interval_seconds * 1000).toISOString()} : null;
    return send(response, 200, {current: {...current, cruise}});
  }
  if (command.action === 'trigger') {
    assert.equal(command.mode, 'set');
    assert.ok(sceneTemplate.director_scenes.some(scene => scene.id === command.scene));
    current = {...current, scene: command.scene, activation: command.id, mode: 'set',
      active: [{id: command.id, scene: command.scene, mode: 'set', priority: 10, activated_at: new Date().toISOString()}]};
    current.events.push({action: 'trigger', id: command.id, scene: command.scene, result: 'running', time: new Date().toISOString()});
  } else if (command.action === 'cancel') {
    current = {...current, scene: '', activation: '', mode: '', active: []};
    current.events.push({action: 'cancel', id: command.id, scene: '', result: 'running', time: new Date().toISOString()});
  } else {
    return send(response, 422, {error: 'unsupported action'});
  }
  return send(response, 200, {source: sourceID, filter: command.filter, configured: true, current});
});

function readJSON(request) {
  return new Promise((resolve, reject) => {
    let body = '';
    request.on('data', chunk => { body += chunk; if (body.length > 4 * 1024 * 1024) reject(new Error('body too large')); });
    request.on('end', () => { try { resolve(JSON.parse(body)); } catch (error) { reject(error); } });
    request.on('error', reject);
  });
}

async function checkPreview(page) {
  const source = page.getByLabel('数字视角视频源');
  const output = page.getByLabel('数字视角输出');
  const live = page.getByRole('button', {name: '查看输出', exact: true});
  const history = page.locator('.digital-view-history');
  const replay = history.getByRole('button', {name: '历史预览'});
  const seconds = history.getByLabel('距今秒数');
  const panel = page.locator('#video-preview');
  assert.equal(reads.length, 0, 'opening the digital view must not start a stream');
  for (const [camera, key, branch] of [['0', 'rtsp:0', sourceID + '/' + filterID], ['0', 'virtual:detail', sourceID + '#detail'],
    ['0', 'virtual:plain', sourceID + '#plain'], ['1', 'gb:0', 'second/' + filterID], ['1', 'srt:0', 'second/' + filterID],
    ['1', 'whip:0', 'second/' + filterID]]) {
    await source.selectOption(camera);
    await output.selectOption(key);
    assert.ok(await panel.isHidden());
    assert.ok(await history.isHidden(), 'the branch has no raw history permission');
    const before = reads.length;
    await live.press('Enter');
    await panel.getByText('测试分支不可用').waitFor();
    assert.deepEqual(reads.slice(before).map(read => read.source), [branch], 'failed preview must not fall back to raw');
    await panel.getByRole('button', {name: '停止预览'}).click();
    assert.ok(await live.evaluate(node => node === document.activeElement));
  }
  await output.selectOption('virtual:off');
  for (const camera of ['1', '2', '3', '4', '5']) {
    if (camera !== '1') await source.selectOption(camera);
    assert.ok(await live.isDisabled());
    assert.ok(await page.getByRole('button', {name: '开始巡航'}).isDisabled());
    assert.ok(await page.getByRole('button', {name: '调用', exact: true}).first().isDisabled());
  }
  await source.selectOption('0');
  await output.selectOption('rtsp:2');
  assert.ok(await history.isVisible());
  const before = reads.length;
  for (const bad of ['-1', '3601', '0.5', '', '1e2']) {
    await seconds.fill(bad);
    await replay.click();
    assert.equal(await seconds.getAttribute('aria-invalid'), 'true');
    assert.equal(await page.locator('#page input:invalid').count(), 0, 'offset blocked a configuration save');
  }
  await seconds.fill('3600');
  await replay.click();
  await panel.getByText(/没有可解码的历史关键帧/).waitFor();
  assert.equal(await panel.getByRole('button', {name: '截图', exact: true}).count(), 0, 'empty history offered a blank JPEG');
  assert.match(await panel.getByRole('heading').innerText(), /截至 3600 秒前/);
  assert.equal(reads.length, before + 1);
  const read = reads.at(-1);
  assert.deepEqual([read.path, read.source, read.seconds, read.offset_seconds], ['/api/source-history/replay', sourceID, '10', '3600']);
  await history.getByRole('button', {name: '历史截图与裁剪'}).click();
  const dialog = page.getByRole('dialog', {name: '历史截图'});
  assert.equal(await dialog.getByLabel('距今秒数').inputValue(), '3600');
  assert.ok(await panel.isHidden());
  await dialog.press('Escape');
  await dialog.waitFor({state: 'hidden'});

  const rebound = structuredClone(config);
  rebound.sources[0].rtsp_outputs[2].filter = filterID;
  for (const override of [{revision: 'stale'}, {application: 'pending'}, {restart_required: true}, {config: rebound}]) {
    await page.route('**/api/config', route => route.fulfill({json: {config, revision, application: 'applied', ...override}}), {times: 1});
    await live.click();
    await page.locator('.digital-view-feedback').getByText(/与运行配置不一致/).waitFor();
    await output.selectOption('rtsp:0');
    await output.selectOption('rtsp:2');
  }
  let release;
  const blocked = new Promise(resolve => { release = resolve; });
  await page.route('**/api/config', async route => {
    await blocked;
    await route.fulfill({json: {config, revision, application: 'applied'}});
  }, {times: 1});
  await live.click();
  await page.locator('.digital-view-feedback').getByText(/正在核对/).waitFor();
  await output.selectOption('virtual:detail');
  release();
  await live.click();
  await panel.getByText('测试分支不可用').waitFor();
  assert.deepEqual(reads.slice(before + 1).map(read => read.source), [sourceID + '#detail'], 'stale configuration opened another output');
  assert.equal(commands.length, 0, 'preview must not send director commands');
  let endCheck;
  const delayed = new Promise(resolve => { endCheck = resolve; });
  await page.route('**/api/config', async route => {
    await delayed;
    await route.fulfill({json: {config, revision, application: 'applied'}});
  }, {times: 1});
  await live.click();
  await page.locator('.digital-view-feedback').getByText(/正在核对/).waitFor();
  await panel.getByRole('button', {name: '停止预览'}).click();
  endCheck();
  assert.ok(await panel.isHidden());
  await page.route('**/api/config', route => route.fulfill({json: {}, headers: {'X-StreamBridge-Role': 'observer'}}), {times: 1});
  await live.click();
  await page.locator('#login-error').getByText(/访问权限已变更/).waitFor();
  assert.equal(reads.length, before + 2);
}

async function checkReaderClosed(page, action) {
  const ready = new Promise(resolve => { holdPreview = resolve; });
  const [reader] = await Promise.all([ready, page.waitForResponse('**/api/preview?*'),
    page.getByRole('button', {name: '查看输出'}).click()]);
  await Promise.all([once(reader, 'close', {signal: AbortSignal.timeout(5000)}), action()]);
  assert.equal(await page.locator('#video-preview canvas').count(), 0);
}

async function main() {
  let browser;
  const errors = [];
  try {
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    browser = await chromium.launch({headless: true, ...(process.env.STREAMBRIDGE_TEST_BROWSER ?
      {executablePath: process.env.STREAMBRIDGE_TEST_BROWSER} : {})});
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    page.setDefaultTimeout(6000);
    page.on('pageerror', error => { errors.push(error.message); console.error('browser page error:', error.message); });
    await page.goto('http://127.0.0.1:' + server.address().port);
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '登录'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await checkPreview(page);
    // Drop the deliberately incomplete and disabled preview fixtures before editing.
    config.sources.splice(1);
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '登录'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:2');
    assert.match(await page.locator('#digital-view-status').innerText(), /未绑定滤镜模板/);
    assert.equal(await page.getByRole('button', {name: '开始巡航'}).isDisabled(), true);
    await page.getByRole('combobox', {name: '复制来源模板'}).selectOption('plain');
    await checkReaderClosed(page, () => page.getByRole('button', {name: '复制模板并绑定到此输出'}).click());
    assert.ok(await page.getByRole('button', {name: '查看输出'}).isDisabled());
    assert.equal(await page.getByRole('button', {name: '调用', exact: true}).count(), 0, 'plain template must not create crop controls');
    assert.equal(await page.getByRole('button', {name: '开始巡航'}).isDisabled(), true);
    await page.locator('#save').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已保存 · 待应用');
    assert.ok(await page.getByRole('button', {name: '查看输出'}).isDisabled());
    await page.locator('#reload').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已应用');
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:2');
    assert.match(await page.locator('#digital-view-status').innerText(), /没有裁剪预置位/);
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:1');
    assert.match(await page.locator('#digital-view-output-info').innerText(), /2 个输出共享此模板/);
    assert.ok(await page.getByRole('button', {name: '调用', exact: true}).first().isDisabled(), 'shared branch cannot be steered as one output');
    const beforeInvalid = commands.length;
    await page.getByRole('button', {name: '复制模板并绑定到此输出'}).click();
    assert.match(await page.locator('#digital-view-status').innerText(), /保存并应用后生效/);
    assert.equal(await page.getByRole('button', {name: '调用', exact: true}).first().isDisabled(), true,
      'unapplied digital-view binding must not send a live command');
    const clonedFilterID = await page.getByRole('combobox', {name: '复制来源模板'}).inputValue();
    assert.notEqual(clonedFilterID, filterID);
    assert.equal(config.sources[0].rtsp_outputs[1].filter, filterID, 'draft should not affect disk');
    await page.locator('#save').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已保存 · 待应用');
    assert.equal(config.sources[0].rtsp_outputs[0].filter, filterID, 'copy changed the other output binding');
    assert.equal(config.sources[0].rtsp_outputs[1].filter, clonedFilterID);
    assert.deepEqual(config.filters.find(filter => filter.id === clonedFilterID).director_scenes, config.filters[0].director_scenes);
    assert.equal(applied.sources[0].rtsp_outputs[1].filter, filterID, 'save must not replace the live binding');
    assert.ok(await page.getByRole('button', {name: '调用', exact: true}).first().isDisabled(), 'saved but not applied');
    assert.equal(commands.length, beforeInvalid, 'invalid filter selection triggered a runtime action');
    await page.locator('#reload').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已应用');
    const output = page.getByRole('combobox', {name: '数字视角输出'});
    assert.equal(await output.inputValue(), 'rtsp:1');
    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    assert.equal(commands.at(-1).filter, clonedFilterID, 'isolated output did not use its copied filter');
    await output.selectOption('rtsp:0');
    assert.ok(await page.getByRole('button', {name: '返回基础视角', exact: true}).isDisabled(), 'another target should not be cancelled');
    await output.selectOption('rtsp:1');
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:0');
    assert.equal(commands.at(-1).filter, clonedFilterID);
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    const editorStateBeforeInterval = await page.locator('#edit-state').innerText();
    await page.getByLabel('每个预置位停留（秒）').fill('5');
    assert.equal(await page.locator('#edit-state').innerText(), editorStateBeforeInterval,
      'ephemeral cruise interval marked configuration as unsaved');
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      await fs.mkdir(process.env.STREAMBRIDGE_TEST_ARTIFACTS, {recursive: true});
      await page.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, 'digital-view-desktop.png'), fullPage: true});
    }
    await page.setViewportSize({width: 390, height: 844});
    await page.waitForTimeout(120);
    const dimensions = await page.evaluate(() => ({viewport: innerWidth, document: document.documentElement.scrollWidth}));
    assert.ok(dimensions.document <= dimensions.viewport + 1, JSON.stringify(dimensions));
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      await fs.mkdir(process.env.STREAMBRIDGE_TEST_ARTIFACTS, {recursive: true});
      await page.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, 'digital-view-mobile.png'), fullPage: true});
    }
    await page.setViewportSize({width: 1280, height: 900});

    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    await page.getByRole('button', {name: '开始巡航', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('巡航已开始'));
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字细节'), undefined, {timeout: 7500});
    assert.ok(commands.some(command => command.action === 'trigger' && command.scene === 'wide'));
    assert.ok(commands.some(command => command.action === 'trigger' && command.scene === 'tele'),
      'cruise did not advance to the next crop preset');

    await page.getByRole('button', {name: '停止巡航', exact: true}).click();
    const count = commands.length;
    await page.waitForTimeout(5300);
    assert.equal(commands.length, count, 'stopped cruise scheduled another scene');
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));
    const activeTrigger = commands.findLast(command => command.action === 'trigger' && command.scene === 'tele');
    assert.ok(activeTrigger, 'expected the last cruise preset to be active');
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activeTrigger.id);
    assert.equal(current.scene, '');
    assert.ok(commands.some(command => command.action === 'cancel'));
    assert.deepEqual(errors, []);

    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    const activationBeforeNavigation = commands.findLast(command => command.action === 'trigger').id;
    await checkReaderClosed(page, () => page.getByRole('button', {name: '网络与日志'}).click());
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activationBeforeNavigation,
      'reopening Digital View canceled a different activation');

    await page.getByRole('button', {name: '调用', exact: true}).last().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字细节'));
    const activationBeforeLock = commands.findLast(command => command.action === 'trigger').id;
    await checkReaderClosed(page, async () => {
      await page.locator('#logout').click();
      if (await page.locator('.action-dialog').count()) await acceptAction(page);
    });
    await page.waitForFunction(() => document.querySelector('#workspace').hidden);
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activationBeforeLock,
      'locking the workbench did not best-effort cancel its Digital View preset');
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '登录'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('virtual:detail');
    assert.equal(await page.getByRole('button', {name: '调用', exact: true}).count(), 2,
      'configured virtual channel did not expose its inherited crop presets');
    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    assert.equal(commands.at(-1).source, sourceID + '#detail');
    assert.equal(commands.at(-1).filter, 'virtual-' + sourceID + '-detail');
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));

    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('virtual:plain');
    assert.match(await page.locator('#digital-view-status').innerText(), /没有画面模板/);
    await page.getByRole('combobox', {name: '复制来源模板'}).selectOption(filterID);
    await page.getByRole('button', {name: '复制模板并绑定到此输出'}).click();
    const plainTemplateID = await page.evaluate(() => config.sources[0].virtual_channels.find(channel => channel.id === 'plain').filter);
    assert.ok(plainTemplateID && plainTemplateID !== filterID);
    assert.equal(await page.evaluate(() => config.sources[0].virtual_channels.find(channel => channel.id === 'detail').filter), filterID,
      'copying a template changed the other virtual channel binding');
    await page.locator('#save').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已保存 · 待应用');
    await page.locator('#reload').click();
    await page.waitForFunction(() => document.querySelector('#edit-state')?.textContent === '已应用');
    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    assert.equal(commands.at(-1).source, sourceID + '#plain');
    assert.equal(commands.at(-1).filter, 'virtual-' + sourceID + '-plain');

    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:1');
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    await page.getByRole('button', {name: '开始巡航', exact: true}).click();
    await page.waitForTimeout(100);
    await page.getByRole('button', {name: '网络与日志'}).click();
    const afterNavigation = commands.length;
    await page.waitForTimeout(5300);
    assert.equal(commands.length, afterNavigation, 'page navigation left a cruise timer active');
    await page.getByRole('button', {name: '数字视角'}).click();
    await output.selectOption('virtual:detail');
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    assert.equal(await page.getByRole('button', {name: '保存并启用巡航'}).isDisabled(), true);
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByLabel('每个预置位停留（秒）').fill('7');
    await page.getByRole('button', {name: '保存并启用巡航'}).click();
    await page.waitForFunction(() => document.querySelector('#digital-cruise-runtime')?.textContent.includes('数字细节'));
    assert.deepEqual(applied.digital_cruises, [{source: sourceID + '#detail', filter: filterID,
      interval_seconds: 7, enabled: true, presets: ['tele', 'wide']}]);
    assert.equal(commands.at(-1).filter, 'virtual-camera-1-detail');
    await page.close();
    const other = await browser.newPage({viewport: {width: 390, height: 844}});
    other.setDefaultTimeout(7000);
    other.on('pageerror', error => errors.push(error.message));
    await other.goto('http://127.0.0.1:' + server.address().port);
    await other.locator('#code').fill(code);
    await other.getByRole('button', {name: '登录'}).click();
    await other.locator('#nav-toggle').click();
    await other.getByRole('button', {name: '数字视角'}).click();
    await other.getByRole('combobox', {name: '数字视角输出'}).selectOption('virtual:detail');
    await other.waitForFunction(() => document.querySelector('#digital-cruise-runtime')?.textContent.includes('数字细节'));
    assert.equal(await other.getByLabel('每个预置位停留（秒）').inputValue(), '7');
    assert.equal(await other.getByRole('checkbox', {name: '巡航预置位 数字细节'}).isChecked(), true);
    assert.equal(await other.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), true);
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      await other.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, 'digital-view-persistent.png'), fullPage: true});
    }
    await other.getByRole('button', {name: '停用并保存'}).click();
    await other.waitForFunction(() => document.querySelector('#digital-cruise-runtime')?.textContent.includes('巡航已停用'));
    assert.equal(applied.digital_cruises[0].enabled, false);
    await other.getByRole('button', {name: '保存并启用巡航'}).click();
    await other.waitForFunction(() => document.querySelector('#digital-cruise-runtime')?.textContent.includes('数字细节'));
    assert.deepEqual(applied.digital_cruises[0].presets, ['tele', 'wide']);
    await other.getByRole('button', {name: '删除巡航'}).click();
    await acceptAction(other);
    await other.waitForFunction(() => document.querySelector('#digital-cruise-runtime')?.textContent === '未配置网关巡航');
    assert.equal(applied.digital_cruises.length, 0);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({passed: true, triggers: commands.filter(command => command.action === 'trigger').map(command => command.scene),
      cancels: commands.filter(command => command.action === 'cancel').length, cruiseStopped: true,
      navigationStopped: true, persistentCruiseInAnotherBrowser: true, pageErrors: errors.length}));
  } finally {
    await browser?.close();
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
