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
    if (payload.revision !== revision) return send(response, 409, {error: '配置版本冲突'});
    config = payload.config;
    revision = randomUUID();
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
  if (['trigger', 'motion_start'].includes(command.action) && command.revision !== revision) {
    return send(response, 409, {code: 'scene_config_conflict', error: '配置已变更，请重新加载。'});
  }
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
    assert.equal(command.revision, revision, 'digital controls must send the saved revision');
    assert.ok(sceneTemplate.director_scenes.some(scene => scene.id === command.scene));
    current = {...current, scene: command.scene, activation: command.id, mode: 'set',
      active: [{id: command.id, scene: command.scene, mode: 'set', priority: 10, activated_at: new Date().toISOString()}]};
    current.events.push({action: 'trigger', id: command.id, scene: command.scene, result: 'running', time: new Date().toISOString()});
  } else if (command.action === 'cancel') {
    if (current.activation === command.id) current = {...current, scene: '', activation: '', mode: '', active: []};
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
    if (override.revision) {
      assert.equal(await page.locator('#edit-state').textContent(), '版本冲突');
      assert.ok(await live.isDisabled());
      await page.locator('#notice').getByRole('button', {name: '重新加载'}).click();
      await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
    } else assert.equal(await page.locator('#edit-state').textContent(), '已同步');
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

async function checkCruiseAndMotionConflict(page) {
  const reload = page.locator('#notice').getByRole('button', {name: '重新加载'});
  const status = page.locator('#digital-view-status');
  const invoke = page.getByRole('button', {name: '调用', exact: true}).first();
  const sent = [];
  page.on('request', request => {
    if (new URL(request.url()).pathname !== '/api/director') return;
    const {action} = request.postDataJSON();
    if (action !== 'status') sent.push(action);
  });
  await page.clock.install();
  await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
  await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
  await page.getByLabel('每个预置位停留（秒）').fill('5');
  await page.getByRole('button', {name: '开始巡航'}).click();
  await status.getByText(/巡航已开始.*数字广角/).waitFor();
  revision = randomUUID();
  await page.clock.fastForward(5100);
  await reload.waitFor();
  assert.ok(await invoke.isDisabled());
  assert.ok(await page.getByRole('button', {name: '停止巡航'}).isDisabled());
  assert.equal(await page.locator('#digital-cruise-runtime').textContent(), '等待重新加载配置');
  await page.clock.fastForward(15000);
  assert.deepEqual(sent, ['trigger', 'trigger'], 'stale cruise retried a rejected preset');
  await reload.click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
  await page.getByLabel('数字视角输出').selectOption('rtsp:1');
  await page.getByRole('button', {name: '返回基础视角'}).click();
  await status.getByText(/关键帧边界恢复/).waitFor();

  const motion = page.locator('.digital-motion-panel');
  const play = motion.getByRole('button', {name: '在此输出播放'});
  await play.click();
  revision = randomUUID();
  await acceptAction(page, '在此输出播放运镜');
  await reload.waitFor();
  assert.equal(await page.locator('#edit-state').textContent(), '版本冲突');
  assert.ok(await play.isDisabled());
  assert.ok(await invoke.isDisabled());
  assert.equal(sent.filter(action => action === 'motion_start').length, 1);
  assert.equal(sent.filter(action => action === 'motion_cancel').length, 0);
  await reload.click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
  assert.ok(await play.isEnabled());
}

async function checkPresetOwnership(signIn) {
  const first = await signIn(390);
  const second = await signIn(1366);
  async function invoke(page) {
    const [response] = await Promise.all([page.waitForResponse('**/api/director'),
      page.locator('.digital-view-preset').filter({hasText: '入口特写'}).getByRole('button').click()]);
    assert.equal(response.status(), 200);
    await response.finished();
    return response.request().postDataJSON().id;
  }
  const previous = await invoke(first);
  assert.equal(await invoke(first), previous, 'same-tab retries must be idempotent');
  const owner = await invoke(second);
  assert.notEqual(previous, owner, 'two tabs shared an activation');
  await first.getByRole('button', {name: '返回基础视角'}).tap();
  await first.locator('#digital-view-status').getByText(/其他活动控制/).waitFor();
  assert.equal(current.activation, owner);
  await invoke(first);
  await invoke(second);
  await Promise.all([first.waitForResponse('**/api/director'), first.locator('#logout').tap()]);
  await first.locator('#login').waitFor();
  assert.equal(commands.at(-1).action, 'cancel');
  assert.equal(commands.at(-1).id, previous);
  assert.equal(current.activation, owner);
  await first.close();
  await second.goto('about:blank');
  const deadline = Date.now() + 3000;
  while (current.activation && Date.now() < deadline) await second.waitForTimeout(25);
  assert.equal(current.activation, '', 'the last owner did not release its preset on pagehide');
  await second.close();
}

async function checkPresetLibrary(browser, errors, templateID) {
  const count = commands.length, previews = reads.length;
  const selected = config.filters.find(filter => filter.id === templateID);
  selected.mute = true;
  const mask = {type: 'mask', width: 64, height: 48};
  const crop = {type: 'crop', x: 24, y: 12, width: 224, height: 164};
  selected.director_scenes.push({id: 'animated', audio: 'camera', layers: [{...crop, keyframes: {frames: [
    {at_ms: 0, x: 0}, {at_ms: 250, x: 100}]}}]});
  const guards = [
    {id: 'full', layers: [{type: 'mask', full_frame: true}]},
    {id: 'scene-mask', director_scenes: [{id: 'private', audio: 'mute', layers: [mask, crop]}]},
    {id: 'small', layers: [{type: 'resize', width: 160, height: 90}]},
    {id: 'busy', layers: Array(32).fill(mask)},
    {id: 'other-use', layers: [mask]},
    {id: 'conditional', appearance: {id: 'manual', mode: 'manual'}, layers: [mask]},
    {id: 'scheduled', scenes: [{schedule: {time_zone: 'UTC', days: ['mon'], start: '09:00', end: '18:00'}, layers: [mask]}]}
  ];
  config.filters.push(...guards);
  for (const guard of guards) config.sources[0].rtsp_outputs.push({path: guard.id, filter: guard.id});
  config.sources.push({id: 'standby', disabled: true, targets: [], rtsp_outputs: [{path: 'standby', filter: 'other-use'}]});
  applied = structuredClone(config);
  revision = randomUUID();
  const ptz = [];
  async function signIn(width) {
    const page = await browser.newPage({viewport: {width, height: width === 320 ? 640 : 900},
      hasTouch: width < 600, isMobile: width < 600});
    page.setDefaultTimeout(6000);
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => {
      const path = new URL(request.url()).pathname;
      if (path.startsWith('/api/') && /ptz|onvif/i.test(path)) ptz.push(path);
    });
    await page.goto('http://127.0.0.1:' + server.address().port);
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '登录'}).click();
    if (width < 600) await page.locator('#nav-toggle').tap();
    await page.locator('#digital-view').click();
    await page.getByLabel('数字视角输出').selectOption('rtsp:1');
    return page;
  }
  async function checkLayout(page, region, file) {
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
    assert.ok(await region.evaluate(node => node.scrollWidth <= node.clientWidth &&
      [...node.querySelectorAll('button, input, select')].every(control => !control.getClientRects().length ||
        (control.getBoundingClientRect().width >= 32 && (innerWidth > 600 || control.getBoundingClientRect().height >= 36)))));
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      await region.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, file + '.png')});
    }
  }
  async function save(page) {
    await page.locator('#save').click();
    await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已保存 · 待应用');
    assert.ok(await page.getByRole('button', {name: '复制到当前输出'}).isDisabled());
    await page.locator('#reload').click();
    await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用');
  }
  const desktop = await signIn(1366);
  const dialog = desktop.locator('.action-dialog');
  const add = desktop.getByRole('button', {name: '新建视角'});
  await desktop.getByRole('button', {name: '管理视角库'}).press('Enter');
  assert.ok(await add.evaluate(node => node === document.activeElement));
  await add.press('Enter');
  await dialog.press('Escape');
  assert.ok(await add.evaluate(node => node === document.activeElement));
  assert.ok(await desktop.evaluate(() => !dirty && !config.digital_presets));
  await add.click();
  const from = dialog.getByLabel('取自当前预置位');
  assert.deepEqual(await from.locator('option').evaluateAll(options => options.map(item => item.value)), ['', 'wide', 'tele']);
  await from.selectOption('tele');
  assert.equal(await dialog.getByLabel('视角名称').inputValue(), '数字细节');
  assert.equal(await dialog.getByLabel('左边距').inputValue(), '320');
  await dialog.getByLabel('视角名称').fill('走廊入口');
  await dialog.getByLabel('视角 ID').fill('tele');
  await dialog.getByLabel('左边距').fill('24');
  await dialog.getByLabel('上边距').fill('12');
  await dialog.getByLabel('宽度').fill('223');
  await dialog.getByLabel('高度').fill('164');
  await dialog.locator('[type=submit]').click();
  assert.ok(await dialog.getByLabel('宽度').evaluate(input => input.validity.stepMismatch));
  await dialog.getByLabel('宽度').fill('224');
  await checkLayout(desktop, dialog, 'library-dialog-1366');
  await acceptAction(desktop, '新建视角');
  assert.ok(!config.digital_presets, 'editing geometry must not write the file');
  await add.click();
  await dialog.getByLabel('视角 ID').fill('tele');
  await dialog.locator('[type=submit]').click();
  await dialog.getByRole('alert').getByText('视角 ID 已存在。').waitFor();
  await dialog.press('Escape');
  await checkLayout(desktop, desktop.locator('#digital-library'), 'library-1366');
  await save(desktop);
  assert.deepEqual(applied.digital_presets, [{id: 'tele', name: '走廊入口', x: 24, y: 12, width: 224, height: 164}]);
  await desktop.close();

  const phone = await signIn(320);
  const library = phone.locator('#digital-library');
  const output = phone.getByLabel('数字视角输出');
  const search = library.getByLabel('搜索视角');
  const copy = library.getByRole('button', {name: '复制到当前输出'});
  const modal = phone.locator('.action-dialog');
  await phone.locator('#theme').tap();
  assert.equal(await library.getByLabel('库内视角').inputValue(), 'tele');
  await search.fill('未匹配');
  assert.ok(await copy.isHidden());
  await search.fill('走廊');
  await checkLayout(phone, library, 'library-320');
  for (const [key, reason] of [['rtsp:0', '其他用途'], ['rtsp:3', '隐私保护'], ['rtsp:4', '隐私保护'],
    ['rtsp:5', '超出当前画幅'], ['rtsp:6', '已满'], ['rtsp:7', '其他用途'],
    ['rtsp:8', '隐私保护'], ['rtsp:9', '隐私保护']]) {
    await output.selectOption(key);
    assert.ok(await copy.isDisabled());
    assert.ok((await library.innerText()).includes(reason));
  }
  await output.selectOption('rtsp:1');
  await copy.tap();
  await modal.getByRole('button', {name: '取消'}).tap();
  assert.ok(await phone.evaluate(() => !dirty));
  await copy.tap();
  await modal.getByLabel('预置位名称').fill('数字广角');
  await modal.locator('[type=submit]').tap();
  await modal.getByText(/模板已有同名场景/).waitFor();
  await modal.getByLabel('预置位名称').fill('入口特写');
  await acceptAction(phone, '复制到当前输出');
  const recall = phone.locator('.digital-view-preset').filter({hasText: '入口特写'}).getByRole('button');
  assert.ok(await recall.isDisabled());
  await output.selectOption('virtual:plain');
  await copy.tap();
  await acceptAction(phone, '复制到当前输出');
  await output.selectOption('rtsp:1');
  await save(phone);
  const template = id => applied.filters.find(item => item.id === id);
  const snapshot = {id: 'tele-2', name: '入口特写', audio: 'mute', priority: 0, layers: [crop]};
  assert.deepEqual(template(templateID).director_scenes.at(-1), snapshot);
  assert.deepEqual(template(templateID).layers, [mask]);
  assert.equal(template(filterID).director_scenes.length, 2, 'copy changed a shared source template');
  const virtual = template(applied.sources[0].virtual_channels[1].filter);
  assert.deepEqual(virtual.director_scenes.at(-1), {...snapshot, audio: 'camera', name: '走廊入口'});
  assert.equal(commands.length, count, 'saving or applying a library entry triggered live output');
  await recall.tap();
  await phone.locator('#digital-view-status').getByText(/已调用.*入口特写/).waitFor();
  assert.equal(commands.at(-1).scene, snapshot.id);
  assert.equal(commands.at(-1).filter, templateID);
  await phone.getByRole('button', {name: '返回基础视角'}).tap();
  await phone.locator('#digital-view-status').getByText(/关键帧边界恢复/).waitFor();
  await library.getByRole('button', {name: '编辑视角'}).tap();
  await modal.getByLabel('宽度').fill('160');
  await checkLayout(phone, modal, 'library-dialog-320');
  await acceptAction(phone, '编辑视角');
  await save(phone);
  assert.equal(applied.digital_presets[0].width, 160);
  assert.deepEqual(template(templateID).director_scenes.at(-1), snapshot);
  await phone.close();

  const mobile = await signIn(390);
  await checkLayout(mobile, mobile.locator('#digital-library'), 'library-390');
  const invoke = mobile.locator('.digital-view-preset').filter({hasText: '入口特写'}).getByRole('button');
  const reload = mobile.locator('#notice').getByRole('button', {name: '重新加载'});
  const state = mobile.locator('#edit-state');
  const sent = commands.length;
  await mobile.route('**/api/director', route => route.fulfill({status: 409, json: {error: '场景活动 ID 冲突'}}), {times: 1});
  await invoke.tap();
  await mobile.locator('#digital-view-status').getByText('场景活动 ID 冲突').waitFor();
  assert.equal(await state.textContent(), '已同步');
  assert.ok(await invoke.isEnabled());
  assert.ok(await reload.isHidden());

  revision = randomUUID();
  await invoke.tap();
  await reload.waitFor();
  assert.equal(await state.textContent(), '版本冲突');
  assert.ok(await mobile.locator('#reload').isDisabled());
  assert.ok(await invoke.isDisabled());
  assert.ok(await mobile.getByRole('button', {name: '查看输出'}).isDisabled());
  await checkLayout(mobile, mobile.locator('#notice'), 'library-conflict-390');
  await reload.tap();
  await mobile.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
  await mobile.getByLabel('数字视角输出').selectOption('rtsp:1');
  assert.ok(await invoke.isEnabled());
  assert.ok(await mobile.locator('#reload').isEnabled());

  await mobile.getByRole('button', {name: '编辑视角'}).tap();
  await mobile.locator('.action-dialog').getByLabel('视角名称').fill('冲突草稿');
  await acceptAction(mobile, '编辑视角');
  revision = randomUUID();
  await mobile.locator('#save').tap();
  await reload.waitFor();
  assert.equal(await state.textContent(), '版本冲突 · 草稿未保存');
  if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
    await mobile.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, 'library-stale-draft-390.png')});
  }
  await reload.tap();
  await mobile.getByRole('dialog', {name: '重新加载配置'}).press('Escape');
  assert.ok(await mobile.evaluate(() => dirty && config.digital_presets[0].name === '冲突草稿'));
  assert.equal(config.digital_presets[0].name, '走廊入口');
  assert.ok(await invoke.isDisabled());
  await reload.tap();
  await acceptAction(mobile, '重新加载配置');
  await mobile.waitForFunction(() => document.querySelector('#edit-state').textContent === '已同步');
  assert.ok(await mobile.evaluate(() => !dirty && config.digital_presets[0].name === '走廊入口'));
  assert.equal(commands.length, sent, 'reload must not retry rejected commands');
  const remove = mobile.getByRole('button', {name: '删除视角'});
  await remove.tap();
  await mobile.locator('.action-dialog').press('Escape');
  assert.ok(await mobile.evaluate(() => !dirty));
  await remove.tap();
  await acceptAction(mobile, '删除视角');
  await mobile.locator('#save').tap();
  await mobile.waitForFunction(() => document.querySelector('#edit-state').textContent === '已保存 · 待应用');
  await mobile.locator('#reload').tap();
  await mobile.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用');
  assert.deepEqual(applied.digital_presets, []);
  assert.deepEqual(template(templateID).director_scenes.at(-1), snapshot);
  await mobile.close();
  await checkPresetOwnership(signIn);

  config.filters.find(item => item.id === templateID).output_motions = [{id: 'pan', track: {version: 1,
    frames: [{at_ms: 0, x: 0.5, y: 0.5, zoom: 1}, {at_ms: 2000, x: 0.25, y: 0.25, zoom: 2}]}}];
  revision = randomUUID();
  applied = structuredClone(config);
  const conflicted = await signIn(1366);
  await checkCruiseAndMotionConflict(conflicted);
  await conflicted.close();
  assert.equal(reads.length, previews);
  assert.deepEqual(ptz, []);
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
    await other.close();
    await checkPresetLibrary(browser, errors, clonedFilterID);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({passed: true, triggers: commands.filter(command => command.action === 'trigger').map(command => command.scene),
      cancels: commands.filter(command => command.action === 'cancel').length, cruiseStopped: true,
      navigationStopped: true, persistentCruiseInAnotherBrowser: true, libraryViewports: [1366, 320, 390], pageErrors: errors.length}));
  } finally {
    await browser?.close();
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
