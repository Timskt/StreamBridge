'use strict';

// Run with the Playwright dependencies used by scripts/editor-smoke.cjs.
// This suite serves the real embedded editor against local, stateful fake APIs.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const {spawnSync} = require('node:child_process');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const {randomUUID} = require('node:crypto');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {checkControlGeometry, acceptAction} = require('./browser-controls.cjs');

const web = path.resolve(__dirname, '../internal/editor/web');
const code = randomUUID();
const button = (page, name) => page.getByRole('button', {name, exact: true});
const config = {
  sources: [{id: 'camera-1', targets: [], rtsp_outputs: [{path: 'camera'}],
    srt_outputs: [], whip_outputs: []}],
  filters: [{id: 'camera-view', layers: [], director_scenes: [
    {id: 'guard', name: '值守场景', layers: [{type: 'text', text: '值守画面', x: 24, y: 24, size: 24}],
      audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0},
    {id: 'wide', name: '数字广角', layers: [{type: 'crop', x: 0, y: 0, width: 1280, height: 720}],
      audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0},
    {id: 'tele', name: '数字细节', layers: [{type: 'crop', x: 320, y: 180, width: 640, height: 360}],
      audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0}
  ]}]
};
let current = {scene: '', activation: '', mode: '', state: 'running', restore_scene: '',
  overlays: [], active: [], pending: [], events: []};
let revision = 'r1';
let saved = 0;
let jpegFrames = [];
let previewOpened = 0;
let previewReaders = 0;
let holdSnapshot = false;
let snapshotReaders = 0;
let cancelledSnapshots = 0;
let phase = '启动浏览器';
let dropFirstTriggerResponse = true;
let importedAssets = false;
let importedName = '';
let importCalls = 0;
let deleteCalls = 0;
const deletedAssets = new Set();
let importedImage = Buffer.alloc(0);
let videoFixture = Buffer.alloc(0);
const commands = [];
const hotspotWorkflowEvents = [];
const sockets = new Set();

function sendJSON(response, status, value) {
  response.writeHead(status, {'Content-Type': 'application/json', 'Cache-Control': 'no-store'});
  response.end(JSON.stringify(value));
}

function event(command) {
  return {time: new Date().toISOString(), action: command.action, id: command.id || current.activation,
    scene: command.scene || current.scene, mode: command.mode || current.mode, result: 'running'};
}

const server = http.createServer(async (request, response) => {
  const url = new URL(request.url, 'http://localhost');
  if (!url.pathname.startsWith('/api/')) {
    if (url.pathname === '/favicon.ico') {
      response.writeHead(204).end();
      return;
    }
    const name = url.pathname === '/' ? 'index.html' : url.pathname.slice(1);
    if (!/^[a-z][a-z0-9-]*\.(?:html|css|js)$/.test(name)) return response.writeHead(404).end();
    const mime = name.endsWith('.html') ? 'text/html' : name.endsWith('.css') ? 'text/css' : 'text/javascript';
    try {
      const body = await fs.readFile(path.join(web, name));
      response.writeHead(200, {'Content-Type': mime + '; charset=utf-8', 'Cache-Control': 'no-store',
        'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; media-src blob:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"});
      response.end(body);
    } catch { response.writeHead(404).end(); }
    return;
  }
  if (request.headers.authorization !== 'Bearer ' + code) return sendJSON(response, 401, {error: '测试认证失败'});
  if (url.pathname === '/api/snapshot' && request.method === 'GET') {
    assert.equal(url.searchParams.get('source'), 'camera-1');
    if (holdSnapshot) {
      snapshotReaders++;
      response.on('close', () => {
        snapshotReaders--;
        cancelledSnapshots++;
      });
      return;
    }
    response.writeHead(200, {'Content-Type': 'image/jpeg', 'Cache-Control': 'no-store'});
    response.end(jpegFrames[0]);
    return;
  }
  if (url.pathname === '/api/preview' && request.method === 'GET') {
    assert.equal(url.searchParams.get('format'), 'mjpeg');
    previewOpened++;
    previewReaders++;
    response.writeHead(200, {'Content-Type': 'multipart/x-mixed-replace; boundary=director', 'Cache-Control': 'no-store'});
    let frame = 0;
    const timer = setInterval(() => {
      const jpeg = jpegFrames[frame++ % jpegFrames.length];
      response.write(Buffer.from('--director\r\nContent-Type: image/jpeg\r\nContent-Length: ' + jpeg.length + '\r\n\r\n'));
      response.write(jpeg);
      response.write('\r\n');
    }, 90);
    response.on('close', () => {
      clearInterval(timer);
      previewReaders--;
    });
    return;
  }
  if (url.pathname === '/api/assets/import' && request.method === 'POST') {
    assert.equal(request.headers['content-type'], 'application/octet-stream');
    importedName = url.searchParams.get('file');
    assert.match(importedName, /^smoke-[a-z0-9-]+[.]png$/);
    let data = Buffer.alloc(0);
    for await (const chunk of request) data = Buffer.concat([data, chunk]);
    assert.ok(data.length > 0 && data.length < 8 * 1024 * 1024);
    importedImage = data;
    importedAssets = true;
    importCalls++;
    return sendJSON(response, 201, {imported: true, asset: {file: importedName, kind: 'image', validated: true}});
  }
  if (url.pathname === '/api/assets/delete' && request.method === 'POST') {
    const file = url.searchParams.get('file');
    assert.equal(file, 'unused.mp4');
    deleteCalls++;
    deletedAssets.add(file);
    return sendJSON(response, 200, {deleted: true, file});
  }
  if (url.pathname === '/api/assets/content' && request.method === 'GET') {
    if (url.searchParams.get('file') === 'test.mp4') {
      response.writeHead(200, {'Content-Type': 'video/mp4', 'Content-Length': videoFixture.length, 'Cache-Control': 'no-store'});
      response.end(videoFixture);
      return;
    }
    response.writeHead(200, {'Content-Type': 'image/png', 'Content-Length': importedImage.length, 'Cache-Control': 'no-store'});
    response.end(importedImage);
    return;
  }
  if (url.pathname === '/api/workflow/input' && request.method === 'POST') {
    let data = '';
    for await (const chunk of request) data += chunk;
    hotspotWorkflowEvents.push(JSON.parse(data || '{}'));
    return sendJSON(response, 200, {execution: {success: true, pending: false}, input: {accepted: hotspotWorkflowEvents.length}});
  }
  let command = {};
  if (request.method === 'POST') {
    let data = '';
    for await (const chunk of request) data += chunk;
    command = JSON.parse(data || '{}');
  }
  if (url.pathname === '/api/config') return sendJSON(response, 200, {config, revision});
  if (url.pathname === '/api/status') return sendJSON(response, 200, {
    running: true, filter_enabled: true, onvif_enabled: true, recording_enabled: true, sources: [], targets: []
  });
  if (url.pathname === '/api/assets' && request.method === 'GET') return sendJSON(response, 200, {
    enabled: true, available: true, read_only: false, import_enabled: true, video_probe_available: true, truncated: false,
    items: [
      {file: 'status.txt', kind: 'text', validated: true, size_bytes: 18},
      ...(importedAssets ? [{file: importedName, kind: importedName.endsWith('.png') ? 'image' : 'video', validated: true, width: 32, height: 24, size_bytes: 128}] : []),
      ...(!deletedAssets.has('unused.mp4') ? [{file:'unused.mp4',kind:'video',validated:false,probe_required:true}] : []),
      ...(!deletedAssets.has('test.mp4') ? [{file: 'test.mp4', kind: 'video', validated: false, probe_required: true, size_bytes: 4096}] : [])
    ]
  });
  if (url.pathname === '/api/assets/probe') return sendJSON(response, 200, {
    asset: {file: 'test.mp4', kind: 'video', validated: true, video_codec: 'h264', width: 1280, height: 720, fps: 25, duration_seconds: 10}, read_only: true
  });
  if (url.pathname === '/api/preview') return sendJSON(response, 200, {changes: [], restart: false});
  if (url.pathname === '/api/save') {
    config.sources = command.config.sources;
    config.filters = command.config.filters;
    revision = 'r' + (++saved + 1);
    return sendJSON(response, 200, {config, revision});
  }
  if (url.pathname === '/api/reload') return sendJSON(response, 200, {running: true});
  if (url.pathname !== '/api/director') return sendJSON(response, 404, {error: '测试接口未配置'});
  assert.equal(command.source, 'camera-1');
  assert.equal(command.filter, 'camera-view');
  commands.push(command);
  if (command.action === 'trigger') {
    assert.match(command.id || '', /^(?:web-[a-z0-9-]{10,60}|digital-[A-Za-z0-9_.-]{1,57})$/);
    assert.ok(command.id.length <= 64);
    const prior = current.events.find(item => item.id === command.id && item.action === 'trigger');
    if (prior) return sendJSON(response, 200, {source: command.source, filter: command.filter, configured: true, current});
  }
  if (command.action === 'trigger') {
    const id = 'activation-' + commands.length;
    const temporary = command.mode !== 'set';
    current = {...current, scene: command.scene, activation: id, mode: command.mode,
      restore_scene: temporary ? 'guard' : '',
      active: [{id, scene: command.scene, mode: command.mode, priority: 10, activated_at: new Date().toISOString(),
        ...(temporary ? {expires_at: new Date(Date.now() + command.ttl_seconds * 1000).toISOString()} : {})}]};
    current.events.push(event(command));
    if (dropFirstTriggerResponse && command.mode === 'insert') {
      dropFirstTriggerResponse = false;
      return sendJSON(response, 503, {error: '模拟触发已接受但响应失败'});
    }
  } else if (command.action === 'renew') {
    current.active = current.active.map(item => item.id === command.id ?
      {...item, expires_at: new Date(Date.now() + command.ttl_seconds * 1000).toISOString()} : item);
    current.events.push(event(command));
  } else if (command.action === 'cancel') {
    current.events.push(event(command));
    current = {...current, active: current.active.filter(item => item.id !== command.id), scene: '', activation: '', mode: ''};
  }
  sendJSON(response, 200, {source: command.source, filter: command.filter, configured: true, current});
});

server.on('connection', socket => {
  sockets.add(socket);
  socket.on('close', () => sockets.delete(socket));
});

async function waitFor(page, assertion) {
  await page.waitForFunction(assertion, undefined, {timeout: 5000});
}

async function screenshot(page, name) {
  const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
  if (!directory) return;
  await fs.mkdir(directory, {recursive: true});
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({path: path.join(directory, name + '.png'), fullPage: true});
}

async function smoke() {
  let browser;
  const fixtureDirectory = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-director-video-'));
  const errors = [];
  try {
    const fixturePath = path.join(fixtureDirectory, 'test.mp4');
    const encoded = spawnSync(process.env.STREAMBRIDGE_TEST_FFMPEG || 'ffmpeg', [
      '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', 'testsrc2=size=320x240:rate=10',
      '-t', '2', '-an', '-threads', '1', '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p',
      '-movflags', '+faststart', '-y', fixturePath
    ], {encoding: 'utf8', timeout: 15000});
    assert.equal(encoded.status, 0, 'could not generate local H.264 MP4 browser fixture');
    videoFixture = await fs.readFile(fixturePath);
    assert.ok(videoFixture.length > 0 && videoFixture.length < 8 * 1048576);
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    browser = await chromium.launch({headless: true,
      ...(process.env.STREAMBRIDGE_TEST_BROWSER ? {executablePath: process.env.STREAMBRIDGE_TEST_BROWSER} : {})});
    const page = await browser.newPage({viewport: {width: 1600, height: 1100}});
    page.on('pageerror', error => errors.push(error.message));
    await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
    await page.goto('http://127.0.0.1:' + server.address().port + '/');
    jpegFrames = (await page.evaluate(() => {
      const canvas = document.createElement('canvas');
      canvas.width = 480;
      canvas.height = 270;
      const context = canvas.getContext('2d');
      return ['#d04949', '#4463cc', '#239c7b', '#d2a72c'].map((color, index) => {
        context.fillStyle = color;
        context.fillRect(0, 0, 480, 270);
        context.fillStyle = '#ffffff';
        context.fillRect(20 + index * 80, 90, 60, 60);
        return canvas.toDataURL('image/jpeg', 0.8).split(',')[1];
      });
    })).map(value => Buffer.from(value, 'base64'));

    phase = '登录与场景编排导航';
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    phase = '数字视角在未分配输出时禁用';
    await button(page, '数字视角').click();
    await page.getByRole('combobox', {name: '复制来源模板'}).selectOption('camera-view');
    assert.equal(await button(page, '调用').last().isDisabled(), true);
    assert.equal(await button(page, '开始巡航').isDisabled(), true);
    await button(page, '场景编排').click();
    assert.equal(await page.locator('#director-status').innerText(), '未分配输出');
    assert.equal(await page.locator('#director-trigger').isDisabled(), true);
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 3);
    assert.equal(await page.locator('#director-assignments').count(), 1,
      'target assignment panel missing from Director screen: ' + (await page.locator('#page').innerText()));

    phase = '目标分配后保存应用';
    await page.locator('#director-assignments summary').click();
    await page.locator('#director-assignments [data-field=filter]').selectOption('camera-view');
    assert.equal(await page.locator('#director-trigger').isDisabled(), true);
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    assert.equal(await page.locator('#director-trigger').isDisabled(), false);
    await waitFor(page, () => document.querySelector('#director-status')?.textContent === '运行中');
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 3);

    phase = '数字视角预置位与巡航';
    await button(page, '数字视角').click();
    await page.getByRole('combobox', {name: '数字视角输出'}).selectOption('rtsp:0');
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    await button(page, '调用').last().click();
    await waitFor(page, () => document.querySelector('#digital-view-status')?.textContent.includes('已调用'));
    phase = '数字视角巡航开始';
    await page.getByLabel('每个预置位停留（秒）').fill('5');
    await button(page, '开始巡航').click();
    await page.waitForTimeout(200);
    await page.waitForTimeout(5200);
    await waitFor(page, () => document.querySelector('#digital-view-status')?.textContent.includes('数字细节'));
    phase = '数字视角巡航停止';
    await button(page, '停止巡航').click();
    phase = '数字视角返回基础视角';
    await button(page, '返回基础视角').click();
    await waitFor(page, () => document.querySelector('#digital-view-status')?.textContent.includes('返回基础视角'));
    assert.ok(commands.some(item => item.action === 'trigger' && item.scene === 'wide'), 'digital view did not trigger crop scene');
    assert.ok(commands.some(item => item.action === 'cancel'), 'digital view did not cancel to base view');
    await button(page, '场景编排').click();

    phase = '四种触发、取消、续期、倒计时与事件';
    await page.locator('#director-ttl').fill('12');
    for (const [index, mode] of ['set', 'insert', 'overlay', 'fault'].entries()) {
      await page.locator('#director-mode button').nth(index).click();
      await page.locator('#director-trigger').click();
      if (mode === 'set') {
        await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'));
      } else if (mode === 'insert' && dropFirstTriggerResponse) {
        throw new Error('mock 失败响应没有触发重试路径');
      } else if (mode === 'insert') {
        await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.includes('模拟触发已接受'));
        const attemptedID = commands.findLast(item => item.action === 'trigger').id;
        await page.locator('#director-trigger').click();
        await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'));
        assert.equal(commands.filter(item => item.action === 'trigger' && item.mode === 'insert').length, 2);
        assert.equal(commands.filter(item => item.action === 'trigger' && item.mode === 'insert')[1].id, attemptedID);
      } else {
        await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'));
      }
      assert.equal(commands.findLast(item => item.action === 'trigger').mode, mode);
      if (mode !== 'set') {
        assert.match(await page.locator('.director-active-list').innerText(), /剩余 \d+ 秒/);
        await button(page, '续期 12 秒').click();
        await waitFor(page, () => document.querySelector('#director-feedback')?.textContent === '已延长场景持续时间。');
        assert.equal(commands.findLast(item => item.action === 'renew').ttl_seconds, 12);
      }
      await button(page, '取消激活').click();
      await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('已取消激活'));
    }
    await page.locator('.director-events summary').click();
    assert.equal(await page.locator('.director-events li').count(), 14);

    phase = '场景草稿、图层编辑、排序、撤销、锁定与校验';
    await button(page, '新增场景').click();
    assert.equal(await page.locator('#director-trigger').isDisabled(), true);
    await page.locator('#director-scene-name').fill('夜间巡检');
    await page.locator('#director-scene-id').fill('guard');
    await button(page, '保存草稿').click();
    assert.match(await page.locator('#notice').innerText(), /重复场景 ID/);
    assert.equal(saved, 1);
    await page.locator('#director-scene-id').fill('..');
    await button(page, '保存草稿').click();
    assert.match(await page.locator('#notice').innerText(), /不能是/);
    assert.equal(saved, 1);
    await page.locator('#director-scene-id').fill('night');
    await page.locator('#director-inspector [data-field=audio]').selectOption('asset');
    await button(page, '保存草稿').click();
    assert.match(await page.locator('#notice').innerText(), /启用带音轨的视频图层/);
    assert.equal(saved, 1);
    await page.locator('#director-inspector [data-field=audio]').selectOption('mute');
    phase = '图层多选、分组、批量显示锁定和分组拖动';
    await page.locator('.director-wizard-templates [data-wizard-layer="text"]').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').first().click();
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').nth(1).click({modifiers: ['Shift']});
    await page.locator('.director-batch-tools summary').click();
    await page.getByRole('textbox', {name: '图层组名称'}).fill('值守标注');
    await button(page, '组合选择').click();
    assert.equal(await page.locator('#director-layer-strip button[aria-selected="true"]').count(), 2);
    assert.equal(await page.locator('#director-layer-strip button small').filter({hasText: '组 值守标注'}).count(), 2);
    await button(page, '选择同组').click();
    assert.equal(await page.locator('#director-selection-count').innerText(), '2 个图层已选中');
    await button(page, '隐藏选择').click();
    assert.equal(await page.locator('#director-layer-strip .switch input:checked').count(), 0);
    await button(page, '显示选择').click();
    assert.equal(await page.locator('#director-layer-strip .switch input:checked').count(), 2);
    await button(page, '锁定选择').click();
    assert.equal(await button(page, '解锁选择').isVisible(), true);
    assert.equal(await button(page, '隐藏选择').isDisabled(), true);
    await button(page, '解锁选择').click();
    const groupPositionsBefore = await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.slice(0, 2).map(layer => ({x: layer.x, y: layer.y})));
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').first().click();
    const groupCanvas = await page.locator('.director-position canvas').boundingBox();
    assert.ok(groupCanvas && groupCanvas.width > 200, 'scene position canvas was unavailable for group drag');
    await screenshot(page, 'director-group-drag-before');
    const visibleGroupCanvas = page.locator('.director-position canvas');
    await visibleGroupCanvas.scrollIntoViewIfNeeded();
    const visibleGroupBounds = await visibleGroupCanvas.boundingBox();
    assert.ok(visibleGroupBounds && visibleGroupBounds.y >= 0, 'scene position canvas was not scrolled into view');
    await page.evaluate(() => {
      window.__stageEvents = [];
      const canvas = document.querySelector('.director-position canvas');
      for (const type of ['pointerdown', 'pointermove', 'pointerup']) {
        canvas.addEventListener(type, event => window.__stageEvents.push({type, x: event.clientX, y: event.clientY}));
      }
    });
    await page.mouse.move(visibleGroupBounds.x + 24, visibleGroupBounds.y + 22);
    await page.mouse.down();
    await page.mouse.move(visibleGroupBounds.x + 94, visibleGroupBounds.y + 74, {steps: 5});
    await page.mouse.up();
    const groupPositionsAfter = await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.slice(0, 2).map(layer => ({x: layer.x, y: layer.y})));
    assert.ok(groupPositionsAfter[0].x > groupPositionsBefore[0].x && groupPositionsAfter[1].x > groupPositionsBefore[1].x,
      'dragging a group member did not move both group members: ' + JSON.stringify({before: groupPositionsBefore, after: groupPositionsAfter, canvas: visibleGroupBounds, events: await page.evaluate(() => window.__stageEvents), errors}));
    assert.equal(groupPositionsAfter[0].x - groupPositionsBefore[0].x, groupPositionsAfter[1].x - groupPositionsBefore[1].x,
      'group members moved by different horizontal offsets');
    assert.equal(groupPositionsAfter[0].y - groupPositionsBefore[0].y, groupPositionsAfter[1].y - groupPositionsBefore[1].y,
      'group members moved by different vertical offsets');
    await button(page, '撤销').click();
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.slice(0, 2).map(layer => ({x: layer.x, y: layer.y}))), groupPositionsBefore);
    await button(page, '重做').click();
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.slice(0, 2).map(layer => ({x: layer.x, y: layer.y}))), groupPositionsAfter);
    phase = '向导与专家模式切换和中文模板';
    await button(page, '专家').click();
    assert.equal(await page.locator('.director-layer-tools').isVisible(), true);
    assert.equal(await page.locator('.director-wizard').isVisible(), false);
    await button(page, '向导').click();
    assert.equal(await page.locator('.director-layer-tools').isVisible(), false);
    assert.equal(await page.locator('.director-wizard').isVisible(), true);
    assert.equal(await page.locator('.director-wizard-templates [data-wizard-layer]').count(), 7);
    await page.locator('[data-wizard-layer="resize"]').click();
    assert.equal(await page.locator('#director-inspector [data-field=width]').inputValue(), '1280');
    await button(page, '撤销').click();
    await page.locator('.director-wizard-templates [data-wizard-layer="clock"]').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 3);
    assert.equal(await page.locator('#director-inspector h3').innerText(), '本地时间');
    assert.match(await page.locator('#director-inspector .director-wizard-hint').innerText(), /网关本地时钟/);
    await button(page, '撤销').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    await button(page, '专家').click();
    assert.equal(await page.locator('.director-layer-tools').isVisible(), true);
    assert.ok(await page.evaluate(() => localStorage.getItem('streambridge.director.edit-mode') === 'expert'));
    await page.locator('select[aria-label="编排场景新图层类型"]').selectOption('mask');
    await button(page, '添加图层').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 3);
    assert.equal(await page.locator('.director-position .stage button').first().isHidden(), true,
      'privacy protection must hide the raw positioning capture');
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').first().click();
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').nth(2).click();
    await button(page, '前移').click();
    await button(page, '前移').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '隐私遮罩');
    await button(page, '撤销').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '文字水印');
    await button(page, '重做').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '隐私遮罩');
    const layerMenu = page.locator('#director-layer-strip [role=listitem]').first();
    await layerMenu.locator('button[aria-selected]').click({button: 'right'});
    await page.getByRole('menuitem', {name: '锁定图层'}).click();
    await layerMenu.locator('.object-more').press('Shift+F10');
    assert.ok(await page.getByRole('menuitem', {name:'删除图层'}).isDisabled());
    await page.getByRole('menuitem', {name:'解锁图层'}).click();
    await button(page, '锁定图层').click();
    assert.equal(await button(page, '前移').isDisabled(), true);
    await button(page, '解锁图层').click();
    const layerTypes = {text: '文字水印', clock: '本地时间', image: '图片水印', mask: '隐私遮罩',
      box: '矩形标注', mosaic: '马赛克', blur: '区域模糊', eq: '色彩调整', rotate: '旋转',
      hflip: '水平镜像', vflip: '垂直镜像', crop: '裁剪', resize: '缩小画面', sharpen: '锐化', denoise: '降噪', dehaze: '去雾', video: '全屏视频插播'};
    for (const [type, name] of Object.entries(layerTypes)) {
      await page.locator('select[aria-label="编排场景新图层类型"]').selectOption(type);
      await button(page, '添加图层').click();
      assert.equal(await page.locator('#director-inspector h3').innerText(), name);
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 4);
      if (type === 'video') {
        await page.locator('#director-inspector [data-field="file"]').fill('test.mp4');
        await button(page, '检查并选择视频').click();
        await waitFor(page, () => document.querySelector('#director-inspector')?.innerText.includes('已选择。'));
        await button(page, '撤销').click();
      }
      await button(page, '撤销').click();
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 3);
    }
    phase = '向导全屏视频插播选择本地素材';
    await button(page, '向导').click();
    await page.locator('.director-wizard-templates [data-wizard-layer="video"]').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 4);
    await page.getByRole('combobox', {name: '全屏插播视频素材'}).waitFor();
    await waitFor(page, () => document.querySelector('select[aria-label="全屏插播视频素材"] option[value="test.mp4"]'));
    await page.getByRole('combobox', {name: '全屏插播视频素材'}).selectOption('test.mp4');
    await button(page, '浏览器预览视频').click();
    await page.locator('.director-asset-picker .description').filter({hasText:'浏览器已解码首帧'}).waitFor();
    assert.ok(await page.locator('.director-asset-video-preview').evaluate(video => video.videoWidth === 320 && video.videoHeight === 240));
    await page.locator('.director-asset-video-preview').evaluate(video => { window.__retiredAssetVideo = video; });
    await button(page, '检查并选择').click();
    await waitFor(page, () => document.querySelector('#director-layer-strip')?.innerText.includes('test.mp4'));
    assert.deepEqual(await page.evaluate(() => ({paused: window.__retiredAssetVideo.paused,
      source: window.__retiredAssetVideo.getAttribute('src'), readyState: window.__retiredAssetVideo.readyState})),
      {paused: true, source: null, readyState: 0}, 'leaving the video asset editor did not release local playback');
    assert.ok(await button(page, '删除所选素材').isDisabled());
    await page.getByRole('combobox', {name:'全屏插播视频素材'}).selectOption('unused.mp4');
    await button(page, '删除所选素材').click();
    await acceptAction(page);
    await waitFor(page, () => !document.querySelector('select[aria-label="全屏插播视频素材"] option[value="unused.mp4"]'));
    assert.equal(deleteCalls, 1);
    assert.match(await page.locator('#director-inspector').innerText(), /素材音轨、混音或静音/);
    assert.ok(await page.evaluate(() => localStorage.getItem('streambridge.director.edit-mode') === 'wizard'));
    await button(page, '专家').click();
    assert.equal(await page.locator('.director-layer-tools').isVisible(), true);
    await button(page, '向导').click();
    await button(page, '场景属性').click();
    for (const mode of ['camera', 'asset', 'mix', 'mute']) {
      await page.locator('#director-inspector [data-field=audio]').selectOption(mode);
      assert.equal(await page.evaluate(() => {
        const filter = config.filters[0];
        const scene = filter.director_scenes.find(item => item.id === 'night');
        const draft = directorPreviewFilter(filter, scene);
        return draft.layers.find(layer => layer.type === 'video').audio;
      }), mode);
    }
    await button(page, '复制场景').click();
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 5);
    await button(page, '删除场景').click();
    await acceptAction(page);
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 4);
    await page.locator('#director-scene-list .director-scene').last().click();

    phase = '拦截遮罩上方的全屏素材';
    await button(page, '保存并应用').click();
    assert.match(await page.locator('#notice').innerText(), /全屏素材前移到隐私遮罩之前/);
    assert.equal(saved, 1);
    await button(page, '专家').click();
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').last().click();
    for (let i = 0; i < 3; i++) {
      assert.equal(await button(page, '前移').isEnabled(), true, await page.locator('#director-layer-strip').innerText());
      await button(page, '前移').click();
    }

    phase = '保存应用与目标分配回读';
    await button(page, '保存并应用').click();
    try {
      await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    } catch (error) {
      const state = await page.evaluate(() => ({
        draft: document.querySelector('#director-draft')?.textContent,
        notice: document.querySelector('#notice')?.textContent,
        invalid: Array.from(document.querySelectorAll('#page :invalid'), node =>
          ({field: node.dataset.field, title: node.getAttribute('aria-label'), error: node.validationMessage}))
      }));
      throw new Error(error.message + '\n' + JSON.stringify({state, saves: saved, errors}));
    }
    assert.equal(saved, 2);
    assert.equal(config.filters[0].director_scenes[3].id, 'night');
    assert.equal(config.filters[0].director_scenes[3].audio, 'mute');
    assert.equal(config.filters[0].director_scenes[3].layers.length, 4);
    assert.deepEqual(config.filters[0].director_scenes[3].layers.map(layer => layer.type), ['video', 'mask', 'text', 'text']);
    assert.equal(config.filters[0].director_scenes[3].layers.filter(layer => layer.group === '值守标注').length, 2);
    assert.deepEqual(config.filters[0].director_scenes[3].layers.find(layer => layer.type === 'video'),
      {type: 'video', full_frame: true, file: 'test.mp4'});
    assert.equal(await page.locator('#director-trigger').isDisabled(), false);
    phase = '实时输出的首批变化画面';
    await button(page, '实时输出').click();
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 5;
    });
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await screenshot(page, 'director-desktop-light');
    phase = '切主题与重选场景后的持续预览';
    await page.locator('#theme').click();
    await page.locator('#director-scene-list .director-scene').nth(3).click();
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 14;
    });
    await button(page, '场景属性').click();
    await page.locator('#director-scene-name').fill('夜间巡检更新');
    phase = '场景属性开关、键盘与星期控件';
    const alertSwitch = page.getByRole('switch', {name: 'GB 注册重试', exact: true});
    const scheduleSwitch = page.getByRole('switch', {name: '按时段自动启用场景', exact: true});
    await checkControlGeometry(page, true);
    await scheduleSwitch.press('Space');
    assert.ok(await scheduleSwitch.isChecked());
    assert.equal(await page.locator('#director-inspector .weekday-option input').count(), 7);
    for (const width of [390, 1600]) {
      await page.setViewportSize({width, height: width === 390 ? 844 : 1100});
      for (const theme of ['light', 'dark']) {
        if (await page.locator('#theme').getAttribute('aria-pressed') !== String(theme === 'dark')) await page.locator('#theme').click();
        await checkControlGeometry(page, true);
        await alertSwitch.press('Space');
        assert.ok(await alertSwitch.isChecked());
        await checkControlGeometry(page, true);
        await alertSwitch.press('Space');
        assert.ok(!await alertSwitch.isChecked());
        const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
        if (directory) await page.locator('.director-alert-triggers').first().screenshot({path: path.join(directory, 'switches-' + width + '-' + theme + '.png')});
      }
    }
    await alertSwitch.check();
    await button(page, '添加日期').nth(0).click();
    await page.getByLabel('额外生效日期 1', {exact: true}).fill('2026-12-24');
    await button(page, '添加日期').nth(1).click();
    await page.getByLabel('停用日期 1', {exact: true}).fill('2026-12-25');
    await button(page, '图层属性').click();
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').nth(2).click();
    await page.getByRole('switch', {name: '启用关键帧', exact: true}).evaluate(node => {
      node.checked = true;
      node.dispatchEvent(new Event('change', {bubbles: true}));
    });
    await page.locator('.director-keyframes').waitFor();
    await checkControlGeometry(page, true);
    assert.match(await page.locator('.director-timeline > p.description').innerText(),
      /编码器重启或输入恢复时延续当前相位/, 'animation lifecycle guidance is stale');
    const animationFields = await page.locator('#director-inspector [data-field]').evaluateAll(nodes => nodes.map(node => node.dataset.field));
    assert.ok(animationFields.includes('offset_ms'), 'animation offset control was missing: ' + JSON.stringify(animationFields));
    await button(page, '添加关键帧').click();
    await button(page, '添加关键帧').click();
    await page.locator('#director-inspector [data-field="offset_ms"]').fill('500');
    const keyframeCount = await page.locator('.director-keyframes [role=listitem]').count();
    assert.equal(keyframeCount, 4, 'timeline keyframe count after adding two frames is ' + JSON.stringify({
      count: keyframeCount,
      frames: await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.find(layer => layer.type === 'text').keyframes?.frames)
    }));
    assert.equal(await page.locator('.director-track-row').count(), 1, 'the scene overview should list its first animated layer');
    assert.match(await page.locator('.director-track-line').getAttribute('aria-label'), /开始 500 毫秒/);
    const secondTrack = page.locator('#director-layer-strip [role=listitem] button[aria-selected]').nth(3);
    await secondTrack.click();
    await page.getByRole('switch', {name: '启用关键帧', exact: true}).evaluate(node => {
      node.checked = true;
      node.dispatchEvent(new Event('change', {bubbles: true}));
    });
    await page.locator('#director-inspector [data-field="offset_ms"]').fill('5000');
    assert.equal(await page.locator('.director-track-row').nth(1).locator('.director-track-keyframe').count(), 2,
      'base keyframe marks should be shown once per loop');
    await page.locator('#director-inspector [data-field="loops"]').fill('100');
    assert.equal(await page.locator('.director-track-row').nth(1).locator('.director-track-keyframe').count(), 2,
      'loop count created repeated DOM keyframe markers');
    assert.match(await page.locator('.director-track-line').nth(1).getAttribute('aria-label'), /播放 100 次/);
    assert.ok(Number(await page.getByRole('slider', {name: '场景共同媒体时间'}).getAttribute('max')) > 150000,
      'shared duration omitted the bounded loop count');
    await page.locator('#director-inspector [data-field="loops"]').fill('0');
    assert.equal(await page.locator('.director-track-row').count(), 2, 'both animated layers should share the scene overview');
    assert.match(await page.locator('.director-track-line').nth(1).getAttribute('aria-label'), /开始 5000 毫秒/);
    assert.equal(await page.locator('.director-track-select small').first().innerText(), '延迟 0.50 秒');
    assert.equal(await page.locator('.director-track-select small').nth(1).innerText(), '延迟 5.00 秒');
    const rulerBounds = await page.locator('.director-track-ruler-scale').boundingBox();
    const rulerTickBounds = await page.locator('.director-track-ruler-scale > span').evaluateAll(nodes => nodes.map(node => {
      const rect = node.getBoundingClientRect();
      return {x: rect.x, right: rect.right, text: node.textContent};
    }));
    assert.ok(rulerBounds && rulerTickBounds.length === 5, 'shared timeline ruler ticks were not rendered');
    assert.ok(Math.abs(rulerTickBounds[0].x - rulerBounds.x) < 3 &&
      Math.abs(rulerTickBounds.at(-1).right - (rulerBounds.x + rulerBounds.width)) < 3,
    'timeline ruler endpoints do not align with the keyframe tracks');
    assert.match(await page.locator('.director-track-overview > .description').innerText(), /预览草稿.*FFmpeg.*完整组合输出/,
      'the UI did not identify the complete filter composition preview entry point');
    const scenePlayhead = page.getByRole('slider', {name: '场景共同媒体时间'});
    assert.ok(Number(await scenePlayhead.getAttribute('max')) >= 6500, 'shared duration did not include the delayed second track');
    await page.locator('.director-track-select').nth(1).click();
    assert.equal(await page.locator('.director-track-select').nth(1).getAttribute('aria-current'), 'true',
      'selecting a scene track did not select its layer');
    await page.locator('.director-track-select').first().click();
    await scenePlayhead.evaluate(node => {
      node.value = '2500';
      node.dispatchEvent(new Event('input', {bubbles: true}));
    });
    assert.equal(await page.locator('.director-scene-time').innerText(), '2.50 秒');
    assert.ok(Number(await scenePlayhead.getAttribute('max')) >= 6500);
    phase = '多轨平移、对齐、边界与历史';
    const batch = page.locator('.director-batch-tools');
    if (!await batch.evaluate(node => node.open)) await batch.locator('summary').click();
    const trackLayers = page.locator('#director-layer-strip [role=listitem] button[aria-selected]');
    await trackLayers.nth(2).click();
    await trackLayers.nth(3).click({modifiers:['Shift']});
    const shift = page.getByRole('spinbutton', {name: '轨道平移量（毫秒）'});
    const trackStarts = () => page.locator('.director-track-select small').allTextContents();
    const originalStarts = ['延迟 0.50 秒', '延迟 5.00 秒'];
    await shift.fill('-501');
    await button(page, '平移轨道').click();
    assert.match(await page.locator('#notice').innerText(), /轨道开始时间/);
    assert.deepEqual(await trackStarts(), originalStarts);
    await shift.fill('-250');
    await button(page, '平移轨道').click();
    assert.deepEqual(await trackStarts(), ['延迟 0.25 秒', '延迟 4.75 秒']);
    await button(page, '撤销').click();
    assert.deepEqual(await trackStarts(), originalStarts);
    await button(page, '重做').click();
    assert.deepEqual(await trackStarts(), ['延迟 0.25 秒', '延迟 4.75 秒']);
    await button(page, '撤销').click();
    await scenePlayhead.evaluate(node => {
      node.value = '2500';
      node.dispatchEvent(new Event('input', {bubbles:true}));
    });
    await button(page, '对齐到播放头').click();
    assert.deepEqual(await trackStarts(), ['延迟 2.50 秒', '延迟 2.50 秒']);
    await button(page, '撤销').click();
    assert.deepEqual(await trackStarts(), originalStarts);
    await button(page, '锁定选择').click();
    assert(await shift.isDisabled() && await button(page, '对齐到播放头').isDisabled());
    await button(page, '解锁选择').click();
    await trackLayers.nth(2).click();
    phase = '多轨关键帧编辑、控制曲线与历史';
    const firstTrack = page.locator('.director-track-row').first();
    const editMarker = firstTrack.locator('[data-keyframe="1"]');
    const editorTime = page.locator('#director-inspector [data-field="at_ms"]');
    await editMarker.click();
    assert.equal(await scenePlayhead.inputValue(), '2000', 'selected keyframe did not include track offset');
    assert.equal(await page.getByRole('slider', {name: '动画预览播放头'}).inputValue(), '2000');
    assert.equal(await editMarker.getAttribute('aria-current'), 'true');
    await editMarker.press('ArrowRight');
    assert.equal(await editorTime.inputValue(), '1510');
    await page.keyboard.press('Shift+ArrowLeft');
    assert.equal(await editorTime.inputValue(), '1410');
    await button(page, '撤销').click();
    assert.equal(await editorTime.inputValue(), '1510');
    await button(page, '重做').click();
    assert.equal(await editorTime.inputValue(), '1410');
    await editMarker.scrollIntoViewIfNeeded();
    const dragFrom = await editMarker.boundingBox();
    const dragWidth = (await firstTrack.locator('.director-track-line').boundingBox()).width;
    await page.mouse.move(dragFrom.x + dragFrom.width / 2, dragFrom.y + dragFrom.height / 2);
    await page.mouse.down();
    await page.mouse.move(dragFrom.x + dragFrom.width / 2 + dragWidth * 0.04, dragFrom.y + dragFrom.height / 2, {steps: 4});
    await page.mouse.up();
    const draggedTime = Number(await editorTime.inputValue());
    assert.ok(draggedTime > 1640 && draggedTime < 1690, 'dragged frame did not move by the shared timeline ratio: ' + draggedTime);
    await button(page, '撤销').click();
    assert.equal(await editorTime.inputValue(), '1410', 'one undo should restore all pointer moves');
    await button(page, '重做').click();
    assert.equal(Number(await editorTime.inputValue()), draggedTime);
    await firstTrack.locator('[data-keyframe="3"]').click();
    await editorTime.fill('3650');
    assert.equal(await page.getByRole('slider', {name: '动画预览播放头'}).getAttribute('max'), '4150',
      'changing the last keyframe did not update the single-track duration');
    await editorTime.fill('3500');
    const firstMarker = firstTrack.locator('[data-keyframe="0"]');
    await firstMarker.click();
    await firstMarker.press('ArrowRight');
    assert.equal(await editorTime.inputValue(), '0', 'the first keyframe must stay at the track origin');
    assert.equal(await editorTime.isDisabled(), true);
    await page.getByRole('combobox', {name: '缓动到下一帧'}).selectOption('bezier');
    await page.locator('#director-inspector [data-field="y1"]').fill('15');
    await page.locator('#director-inspector [data-field="y2"]').fill('75');
    assert.equal(await page.locator('.director-curve-chart').isVisible(), true);
    const curve = page.locator('.director-curve-chart');
    await curve.scrollIntoViewIfNeeded();
    const curveBounds = await curve.boundingBox();
    await page.mouse.move(curveBounds.x + curveBounds.width / 3, curveBounds.y + curveBounds.height * 0.78);
    await page.mouse.down();
    await page.mouse.move(curveBounds.x + curveBounds.width / 5, curveBounds.y + curveBounds.height * 0.5, {steps: 5});
    await page.mouse.up();
    const movedTime = Number(await page.locator('#director-inspector [data-field="x1"]').inputValue());
    assert.ok(movedTime >= 17 && movedTime <= 21, 'horizontal time did not update');
    const movedCurve = Number(await page.locator('#director-inspector [data-field="y1"]').inputValue());
    assert.ok(movedCurve >= 48 && movedCurve <= 52, 'dragging the first Bezier control did not update the curve: ' + movedCurve);
    await button(page, '撤销').click();
    assert.equal(await page.locator('#director-inspector [data-field="y1"]').inputValue(), '15',
      'one undo should restore the Bezier control before dragging');
    const time1 = page.locator('#director-inspector [data-field="x1"]');
    const time2 = page.locator('#director-inspector [data-field="x2"]');
    assert.equal(await time1.inputValue(), '');
    await time1.fill('0');
    await time2.fill('0');
    assert.ok(Math.abs(await page.evaluate(() => keyframeProgress({ease:'bezier', bezier:{x1:0,x2:0,y1:100,y2:100}}, .25)) - .94933) < .00002);
    await screenshot(page, 'director-curve-editor');
    await button(page, '播放预览').click();
    const retiredCanvas = await page.locator('.director-animation-canvas').elementHandle();
    await button(page, '场景属性').click();
    const stoppedTime = await scenePlayhead.inputValue();
    await page.waitForTimeout(120);
    assert.equal(await scenePlayhead.inputValue(), stoppedTime, 'leaving the inspector kept advancing a retired preview');
    assert.equal(await retiredCanvas.evaluate(canvas => canvas.isConnected), false);
    await retiredCanvas.dispose();
    await page.locator('.director-track-select').first().click();
    await scenePlayhead.evaluate(node => {
      node.value = '2500';
      node.dispatchEvent(new Event('input', {bubbles: true}));
    });
    phase = '关键帧播放头、播放暂停、逐帧和后台命令隔离';
    const triggerCountBeforePreview = commands.filter(item => item.action === 'trigger').length;
    const playhead = page.getByRole('slider', {name: '动画预览播放头'});
    const previewTime = page.locator('.director-animation-time');
    await button(page, '播放预览').click();
    assert.equal(await button(page, '暂停预览').getAttribute('aria-pressed'), 'true', 'play button did not start animation');
    await waitFor(page, () => Number(document.querySelector('.director-animation-playhead')?.value) > 100);
    assert.equal(await button(page, '暂停预览').getAttribute('aria-pressed'), 'true');
    await button(page, '暂停预览').click();
    assert.equal(await button(page, '播放预览').getAttribute('aria-pressed'), 'false', 'pause button did not stop animation');
    const pausedAt = Number(await playhead.inputValue());
    await new Promise(resolve => setTimeout(resolve, 120));
    assert.equal(Number(await playhead.inputValue()), pausedAt, 'pause kept advancing the edit-only timeline');
    await button(page, '下一帧').click();
    assert.equal(Number(await playhead.inputValue()), pausedAt + 40, 'frame step was not deterministic');
    assert.equal(await scenePlayhead.inputValue(), await playhead.inputValue(), 'editing playhead did not synchronize the shared scene cursor');
    await playhead.evaluate(node => {
      node.value = String(Math.floor(Number(node.max) * 0.65));
      node.dispatchEvent(new Event('input', {bubbles: true}));
    });
    assert.ok(Number(await playhead.inputValue()) > 2000, await previewTime.innerText());
    assert.match(await previewTime.innerText(), /2\.\d+ \/ 4\.00 秒/);
    await playhead.scrollIntoViewIfNeeded();
    const sliderBounds = await playhead.boundingBox();
    assert.ok(sliderBounds?.width > 200, 'timeline playhead is too narrow to scrub');
    await page.mouse.move(sliderBounds.x + 18, sliderBounds.y + sliderBounds.height / 2);
    await page.mouse.down();
    await page.mouse.move(sliderBounds.x + sliderBounds.width * 0.38, sliderBounds.y + sliderBounds.height / 2, {steps: 4});
    await page.mouse.up();
    assert.ok(Number(await playhead.inputValue()) > 1000 && Number(await playhead.inputValue()) < 2200,
      'dragging the timeline did not move the playhead');
    await playhead.focus();
    const keyboardStart = Number(await playhead.inputValue());
    await page.keyboard.press('ArrowRight');
    assert.equal(Number(await playhead.inputValue()), keyboardStart + 1, 'keyboard scrub did not move by one millisecond');
    await page.keyboard.press('Space');
    assert.equal(await button(page, '暂停预览').getAttribute('aria-pressed'), 'true',
      'Space did not start the focused animation timeline');
    await page.keyboard.press('Space');
    assert.equal(await button(page, '播放预览').getAttribute('aria-pressed'), 'false',
      'Space did not pause the focused animation timeline');
    assert.equal(commands.filter(item => item.action === 'trigger').length, triggerCountBeforePreview,
      'the edit preview sent a runtime scene trigger');
    await screenshot(page, 'director-timeline-editor');
    await page.getByRole('combobox', {name: '受控素材'}).selectOption('status.txt');
    await button(page, '选用素材').click();
    await button(page, '专家').click();
    await page.locator('select[aria-label="编排场景新图层类型"]').selectOption('image');
    await button(page, '添加图层').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 5);
    const localImage = await page.evaluate(() => {
      const canvas = document.createElement('canvas');
      canvas.width = 32;
      canvas.height = 24;
      const context = canvas.getContext('2d');
      context.fillStyle = '#2563eb';
      context.fillRect(0, 0, canvas.width, canvas.height);
      return canvas.toDataURL('image/png');
    });
    await page.locator('.director-asset-import input[type=file]').setInputFiles({
      name: 'smoke-import.png', mimeType: 'image/png', buffer: Buffer.from(localImage.split(',')[1], 'base64')
    });
    await button(page, '上传并选用').click();
    await waitFor(page, () => document.querySelector('.director-asset-picker .description')?.textContent.includes('已选用 smoke-import.png'));
    assert.equal(importCalls, 1);
    await page.getByRole('combobox', {name: '受控素材'}).selectOption('smoke-import.png');
    await page.getByRole('switch', {name: '启用关键帧', exact: true}).evaluate(node => {
      node.checked = true;
      node.dispatchEvent(new Event('change', {bubbles: true}));
    });
    const scale = page.locator('#director-inspector [data-field="scale"]');
    const rotation = page.locator('#director-inspector [data-field="rotation"]');
    await scale.waitFor();
    assert.ok(await rotation.count(), 'image keyframes did not expose a rotation control');
    await scale.fill('1');
    await rotation.fill('0');
    await page.locator('.director-keyframes [role=listitem] button').nth(1).click();
    await page.locator('#director-inspector [data-field="scale"]').fill('2');
    await page.locator('#director-inspector [data-field="rotation"]').fill('90');
    await page.locator('select[aria-label="编排场景新图层类型"]').selectOption('crop');
    await button(page, '添加图层').click();
    await page.locator('#director-inspector [data-field="x"]').fill('320');
    await page.locator('#director-inspector [data-field="y"]').fill('180');
    await page.getByRole('switch', {name: '启用关键帧', exact: true}).evaluate(node => {
      node.checked = true;
      node.dispatchEvent(new Event('change', {bubbles: true}));
    });
    assert.match(await page.locator('#director-inspector [data-field="x"]').last().locator('xpath=..').innerText(), /裁剪水平位置/);
    assert.match(await page.locator('#director-inspector [data-field="y"]').last().locator('xpath=..').innerText(), /裁剪垂直位置/);
    assert.ok(Math.abs(Number(await page.locator('#director-inspector [data-field="x"]').last().inputValue()) - 320 / (1920 - 160)) < 0.001,
      'enabling crop animation did not preserve its static horizontal position');
    assert.ok(Math.abs(Number(await page.locator('#director-inspector [data-field="y"]').last().inputValue()) - 180 / (1080 - 96)) < 0.001,
      'enabling crop animation did not preserve its static vertical position');
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.at(-1).keyframes.frames.map(frame => Object.hasOwn(frame, 'opacity'))),
      [false, false], 'crop keyframes unexpectedly included opacity');
    assert.equal(await page.locator('#director-inspector [data-field="opacity"]').count(), 0,
      'crop pan animation exposed an unsupported opacity control');
    await button(page, '删除图层').click();
    await acceptAction(page);
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 5,
      'temporary crop keyframe coverage changed the saved scene layer count');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    assert.equal(saved, 3);
    assert.equal(config.filters[0].director_scenes[3].layers.length, 5);
    const animatedImage = config.filters[0].director_scenes[3].layers.find(layer => layer.type === 'image');
    assert.equal(animatedImage?.file, 'smoke-import.png', JSON.stringify(config.filters[0].director_scenes[3].layers));
    assert.equal(animatedImage?.keyframes?.frames[0].scale, 1);
    assert.equal(animatedImage?.keyframes?.frames[1].scale, 2);
    assert.equal(animatedImage?.keyframes?.frames[1].rotation, 90);
    assert.deepEqual(config.filters[0].director_scenes[3].trigger_alerts, ['registration_retry']);
    assert.equal(config.filters[0].director_scenes[3].trigger_schedule.time_zone, 'Asia/Shanghai');
    assert.deepEqual(config.filters[0].director_scenes[3].trigger_schedule.include_dates, ['2026-12-24']);
    assert.deepEqual(config.filters[0].director_scenes[3].trigger_schedule.exclude_dates, ['2026-12-25']);
    phase = '网页热点与烧录图层隔离';
    await button(page, '场景属性').click();
    await button(page, '新增网页热点').click();
    const hotspots = page.locator('.director-hotspot');
    assert.equal(await hotspots.count(), 1);
    await hotspots.last().locator('[data-field="id"]').fill('view-wide');
    await hotspots.last().locator('[data-field="label"]').fill('切换广角');
    await hotspots.last().locator('[data-field="target_scene"]').selectOption('wide');
    await button(page, '新增网页热点').click();
    assert.equal(await hotspots.count(), 2);
    await hotspots.nth(1).locator('[data-field="id"]').fill('guard-flow');
    await hotspots.nth(1).locator('[data-field="label"]').fill('执行值守工作流');
    await hotspots.nth(1).locator('[data-field="action"]').selectOption('workflow');
    await hotspots.nth(1).locator('[data-field="workflow_node_id"]').fill('graph.guard');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    assert.equal(config.filters[0].director_scenes[3].hotspots.length, 2);
    await button(page, '实时输出').click();
    await waitFor(page, () => document.querySelector('.director-hotspot-button')?.offsetWidth > 0 &&
      [...document.querySelectorAll('.director-hotspot-button')].every(button => !button.disabled));
    assert.equal(await page.locator('.director-hotspot-button').count(), 2,
      'browser-only hotspots did not appear over the preview');
    const triggersBeforeHotspot = commands.filter(item => item.action === 'trigger').length;
    const hotspotTrigger = page.waitForResponse('**/api/director');
    await page.getByRole('button', {name: '切换广角', exact: true}).click();
    const hotspotResponse = await hotspotTrigger;
    assert.equal(hotspotResponse.status(), 200);
    assert.equal(commands.filter(item => item.action === 'trigger').length, triggersBeforeHotspot + 1);
    assert.equal(commands.findLast(item => item.action === 'trigger').scene, 'wide');
    await page.getByRole('button', {name: '执行值守工作流', exact: true}).click();
    assert.equal(hotspotWorkflowEvents.length, 1);
    assert.equal(hotspotWorkflowEvents[0].node_id, 'graph.guard');
    assert.equal(hotspotWorkflowEvents[0].payload.hotspot, 'guard-flow');
    assert.equal(config.filters[0].director_scenes[3].hotspots.length, 2,
      'browser-only hotspots were folded into the encoded scene layer list');
    const animatedText = config.filters[0].director_scenes[3].layers.find(layer => layer.type === 'text');
    assert.equal(animatedText.file, 'status.txt');
    assert.equal(animatedText.keyframes.frames.length, 4);
    assert.equal(animatedText.keyframes.offset_ms, 500);
    assert.equal(animatedText.keyframes.frames[0].ease, 'bezier');
    assert.deepEqual(animatedText.keyframes.frames[0].bezier, {x1: 0, x2: 0, y1: 15, y2: 75});
    assert.equal(animatedText.keyframes.frames[1].at_ms, draggedTime);
    assert.equal(commands.filter(item => item.action === 'trigger').length, triggerCountBeforePreview + 1,
      'only the explicit browser hotspot should trigger a runtime scene');
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await screenshot(page, 'director-desktop');

    phase = '窄屏、键盘与会话回收';
    const mobileLayouts = [];
    for (const viewport of [320, 390, 768]) {
      await page.setViewportSize({width: viewport, height: 844});
      await waitFor(page, () => {
        const overlay = document.querySelector('.director-hotspot-overlay:not([hidden])');
        const canvas = document.querySelector('#video-preview > canvas:not([hidden])');
        if (!overlay || !canvas) return false;
        const box = canvas.getBoundingClientRect();
        const target = overlay.getBoundingClientRect();
        const scale = Math.min(box.width / canvas.width, box.height / canvas.height);
        return Math.abs(target.width - canvas.width * scale) <= 1 && target.right <= innerWidth;
      });
      const layout = await page.evaluate(() => ({viewport: innerWidth, document: document.documentElement.scrollWidth,
        overflow: [...document.querySelectorAll('#page *')].filter(node => node.getBoundingClientRect().right > innerWidth + 1 &&
          !node.closest('.director-scene-list, .director-layer-strip')).slice(0, 14).map(node => ({tag: node.tagName,
            className: String(node.className || ''), width: Math.round(node.getBoundingClientRect().width),
            right: Math.round(node.getBoundingClientRect().right)})),
        horizontalScrollAreas: [...document.querySelectorAll('body *')].filter(node => {
          const style = getComputedStyle(node);
          return ['auto', 'scroll'].includes(style.overflowX) && node.scrollWidth > node.clientWidth + 1;
        }).map(node => ({className: String(node.className || ''), clientWidth: node.clientWidth, scrollWidth: node.scrollWidth}))}));
      if (layout.document > layout.viewport + 1) await screenshot(page, 'director-overflow-' + viewport);
      assert.ok(layout.document <= layout.viewport + 1, JSON.stringify(layout));
      mobileLayouts.push(layout);
    }
    await page.setViewportSize({width: 390, height: 844});
    const width = mobileLayouts.find(layout => layout.viewport === 390);
    assert.equal(await page.locator('.director-track-row').count(), 3, 'mobile view lost an animated layer track');
    const mobileTrackBounds = await page.locator('.director-track-overview').boundingBox();
    assert.ok(mobileTrackBounds && mobileTrackBounds.width <= width.viewport, 'scene timeline exceeds the mobile viewport');
    const sharedScrubberBounds = await page.getByRole('slider', {name: '场景共同媒体时间'}).boundingBox();
    assert.ok(sharedScrubberBounds?.width >= 150,
      'shared scene scrubber is too narrow on mobile: ' + JSON.stringify(sharedScrubberBounds));
    phase = '手机触摸拖动关键帧';
    await editMarker.scrollIntoViewIfNeeded();
    const touchMarker = await editMarker.boundingBox();
    const touchTrack = await firstTrack.locator('.director-track-line').boundingBox();
    const touch = {x: touchMarker.x + touchMarker.width / 2, y: touchMarker.y + touchMarker.height / 2};
    const cdp = await page.context().newCDPSession(page);
    await cdp.send('Emulation.setTouchEmulationEnabled', {enabled: true, maxTouchPoints: 1});
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [touch]});
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchMove', touchPoints: [{...touch, x: touch.x + touchTrack.width * 0.06}]});
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: []});
    await cdp.send('Emulation.setTouchEmulationEnabled', {enabled: false});
    await cdp.detach();
    assert.ok(Number(await editorTime.inputValue()) > draggedTime + 300,
      'touch drag did not move the selected keyframe');
    await button(page, '撤销').click();
    await editMarker.click();
    assert.equal(Number(await editorTime.inputValue()), draggedTime, 'one undo should restore the touch drag');
    await button(page, '向导').click();
    assert.equal(await page.locator('.director-wizard').isVisible(), true);
    assert.equal(await page.locator('.director-layer-tools').isVisible(), false);
    const wizardWidth = await page.evaluate(() => ({viewport: innerWidth, document: document.documentElement.scrollWidth}));
    assert.ok(wizardWidth.document <= wizardWidth.viewport + 1, JSON.stringify(wizardWidth));
    await screenshot(page, 'director-mobile-wizard');
    await button(page, '专家').click();
    await button(page, '图层属性').click();
    const animatedLayer = page.locator('#director-layer-strip [role=listitem]').filter({hasText: '文字水印'}).locator('button').first();
    await animatedLayer.click();
    await page.locator('.director-keyframes').waitFor();
    const mobilePlayhead = page.getByRole('slider', {name: '动画预览播放头'});
    assert.ok((await mobilePlayhead.boundingBox())?.width >= 180, 'mobile scrubber is too narrow');
    const mobileTime = Number(await mobilePlayhead.inputValue());
    await mobilePlayhead.focus();
    await page.keyboard.press('ArrowRight');
    assert.equal(Number(await mobilePlayhead.inputValue()), mobileTime + 1, 'mobile keyboard scrub failed');
    await button(page, '播放预览').click();
    await button(page, '暂停预览').click();
    const mobilePaused = Number(await mobilePlayhead.inputValue());
    await new Promise(resolve => setTimeout(resolve, 100));
    assert.equal(Number(await mobilePlayhead.inputValue()), mobilePaused, 'mobile pause kept advancing');
    assert.equal(commands.filter(item => item.action === 'trigger').length, triggerCountBeforePreview + 1,
      'mobile timeline preview sent an additional scene trigger beyond the tested hotspot');
    await button(page, '定位画布').click();
    await animatedLayer.click();
    const x = page.getByRole('spinbutton', {name: '水平位置 X', exact: true});
    const original = Number(await x.inputValue());
    await page.locator('.director-position canvas').focus();
    await page.keyboard.press('ArrowRight');
    assert.equal(Number(await x.inputValue()), original + 1);
    await screenshot(page, 'director-mobile');
    phase = '窄屏多选与动画轨道选择';
    if (!await batch.evaluate(node => node.open)) await batch.locator('summary').click();
    await button(page, '点选多层').click();
    await trackLayers.nth(3).click();
    assert.equal(await page.locator('#director-selection-count').innerText(), '2 个图层已选中');
    await trackLayers.nth(2).click();
    assert.equal(await trackLayers.nth(3).getAttribute('aria-current'), 'true');
    await button(page, '选择动画轨道').click();
    assert.equal(await page.locator('#director-layer-strip button[aria-selected=true]').count(),
      await page.locator('.director-track-row').count());
    assert.ok(await shift.isVisible());
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await batch.locator('summary').click();
    await batch.locator('summary').click();
    assert.equal(await button(page, '点选多层').getAttribute('aria-pressed'), 'false');
    await page.locator('#nav-toggle').click();
    await button(page, '网络与日志').click();
    await waitFor(page, () => !document.querySelector('#director-runtime'));
    const before = commands.filter(item => item.action === 'status').length;
    await new Promise(resolve => setTimeout(resolve, 3300));
    assert.equal(commands.filter(item => item.action === 'status').length, before);
    assert.equal(previewReaders, 0);
    await page.close();

    phase = '新增遮挡后清除原画与取消截图请求';
    config.filters[0].layers = [];
    config.filters[0].director_scenes = [config.filters[0].director_scenes[0]];
    const privacyPage = await browser.newPage({viewport: {width: 1366, height: 900}});
    privacyPage.on('pageerror', error => errors.push(error.message));
    await privacyPage.goto('http://127.0.0.1:' + server.address().port + '/');
    await privacyPage.locator('#code').fill(code);
    await button(privacyPage, '登录').click();
    await button(privacyPage, '场景编排').click();
    await button(privacyPage, '定位画布').click();
    await button(privacyPage, '专家').click();
    const capture = privacyPage.locator('.director-position .stage button').first();
    const dimensions = privacyPage.locator('.director-position .stage small').first();
    const newLayer = privacyPage.locator('select[aria-label="编排场景新图层类型"]');
    for (const type of ['mask', 'blur', 'mosaic']) {
      await capture.click();
      await waitFor(privacyPage, () => document.querySelector('.director-position .stage small')?.textContent === '原画定位 · 480 × 270');
      await newLayer.selectOption(type);
      await button(privacyPage, '添加图层').click();
      assert.equal(await capture.isHidden(), true, type + ' exposed the raw positioning control');
      assert.match(await dimensions.innerText(), /^参考网格/, type + ' retained the cached source bitmap');
      await button(privacyPage, '撤销').click();
      assert.equal(await capture.innerText(), '抓取原画定位', type + ' undo reused the stale source bitmap');
      holdSnapshot = true;
      await capture.click();
      for (let i = 0; snapshotReaders === 0 && i < 100; i++) await new Promise(resolve => setTimeout(resolve, 20));
      assert.equal(snapshotReaders, 1);
      await newLayer.selectOption(type);
      await button(privacyPage, '添加图层').click();
      for (let i = 0; snapshotReaders > 0 && i < 100; i++) await new Promise(resolve => setTimeout(resolve, 20));
      assert.equal(snapshotReaders, 0, type + ' left a raw snapshot request running');
      assert.equal(await capture.isHidden(), true);
      assert.match(await dimensions.innerText(), /^参考网格/);
      await button(privacyPage, '撤销').click();
      holdSnapshot = false;
    }
    assert.equal(cancelledSnapshots, 3);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({passed: true, scope: 'real editor, local stateful fake APIs and changing MJPEG frames',
      triggers: commands.filter(item => item.action === 'trigger').length,
      cancellations: commands.filter(item => item.action === 'cancel').length,
      renewals: commands.filter(item => item.action === 'renew').length,
      hotspot_scene_triggers: commands.filter(item => item.action === 'trigger').length - triggerCountBeforePreview,
      layer_control_types: Object.keys(layerTypes).length,
      saves: saved, preview_connections: previewOpened, preview_readers_after_navigation: previewReaders,
      mobile_layouts: mobileLayouts, touch_keyframe_drag: true,
      cancelled_raw_snapshots: cancelledSnapshots, page_errors: errors}, null, 2));
  } finally {
    await browser?.close();
    for (const socket of sockets) socket.destroy();
    await new Promise(resolve => server.close(resolve));
    await fs.rm(fixtureDirectory, {recursive: true, force: true});
  }
}

smoke().catch(error => {
  console.error('场景编排浏览器验收失败，阶段为' + phase);
  console.error(error.message);
  process.exitCode = 1;
});
