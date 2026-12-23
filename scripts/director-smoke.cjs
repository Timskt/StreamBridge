'use strict';

// Run with the Playwright dependencies used by scripts/editor-smoke.cjs.
// This suite serves the real embedded editor against local, stateful fake APIs.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const http = require('node:http');
const path = require('node:path');
const {randomUUID} = require('node:crypto');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const web = path.resolve(__dirname, '../internal/editor/web');
const code = randomUUID();
const button = (page, name) => page.getByRole('button', {name, exact: true});
const config = {
  sources: [{id: 'camera-1', targets: [], rtsp_outputs: [{path: 'camera'}],
    srt_outputs: [], whip_outputs: []}],
  filters: [{id: 'camera-view', layers: [{type: 'mask', full_frame: true}], director_scenes: [
    {id: 'guard', name: '值守场景', layers: [{type: 'text', text: '值守画面', x: 24, y: 24, size: 24}],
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
let phase = '启动浏览器';
let dropFirstTriggerResponse = true;
const commands = [];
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
    if (!/^[a-z-]+\.(?:html|css|js)$/.test(name)) return response.writeHead(404).end();
    const mime = name.endsWith('.html') ? 'text/html' : name.endsWith('.css') ? 'text/css' : 'text/javascript';
    try {
      const body = await fs.readFile(path.join(web, name));
      response.writeHead(200, {'Content-Type': mime + '; charset=utf-8', 'Cache-Control': 'no-store',
        'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"});
      response.end(body);
    } catch { response.writeHead(404).end(); }
    return;
  }
  if (request.headers.authorization !== 'Bearer ' + code) return sendJSON(response, 401, {error: '测试认证失败'});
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
    assert.match(command.id || '', /^web-[a-z0-9-]{10,60}$/);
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
  const errors = [];
  try {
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

    phase = '登录与场景导演导航';
    await page.locator('#code').fill(code);
    await button(page, '进入工作台').click();
    await button(page, '场景导演').click();
    assert.equal(await page.locator('#director-status').innerText(), '未分配输出');
    assert.equal(await page.locator('#director-trigger').isDisabled(), true);
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 1);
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
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 1);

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
    assert.equal(await page.locator('.director-events li').count(), 11);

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
    await page.locator('#director-inspector [data-field=audio]').selectOption('mute');
    await page.locator('select[aria-label="导演场景新图层类型"]').selectOption('mask');
    await button(page, '添加图层').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    await page.locator('#director-layer-strip [role=listitem] button').first().click();
    await button(page, '后移').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '隐私遮罩');
    await button(page, '撤销').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '文字水印');
    await button(page, '重做').click();
    assert.equal(await page.locator('#director-layer-strip strong').first().innerText(), '隐私遮罩');
    await button(page, '锁定图层').click();
    assert.equal(await button(page, '前移').isDisabled(), true);
    await button(page, '解锁图层').click();
    const layerTypes = {text: '文字水印', clock: '本地时间', image: '图片水印', mask: '隐私遮罩',
      box: '矩形标注', mosaic: '马赛克', blur: '区域模糊', eq: '色彩调整', rotate: '旋转',
      hflip: '水平镜像', vflip: '垂直镜像', crop: '裁剪', sharpen: '锐化', denoise: '降噪', dehaze: '去雾'};
    for (const [type, name] of Object.entries(layerTypes)) {
      await page.locator('select[aria-label="导演场景新图层类型"]').selectOption(type);
      await button(page, '添加图层').click();
      assert.equal(await page.locator('#director-inspector h3').innerText(), name);
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 3);
      await button(page, '撤销').click();
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    }
    await button(page, '场景属性').click();
    await button(page, '复制场景').click();
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 3);
    page.once('dialog', dialog => dialog.accept());
    await button(page, '删除场景').click();
    assert.equal(await page.locator('#director-scene-list [role=listitem]').count(), 2);

    phase = '保存应用、目标分配与持续预览';
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    assert.equal(saved, 2);
    assert.equal(config.filters[0].layers[0].full_frame, true);
    assert.equal(config.filters[0].director_scenes[1].id, 'night');
    assert.equal(config.filters[0].director_scenes[1].audio, 'mute');
    assert.equal(config.filters[0].director_scenes[1].layers.length, 2);
    assert.equal(await page.locator('#director-trigger').isDisabled(), false);
    await button(page, '实时输出').click();
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 5;
    });
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await screenshot(page, 'director-desktop-light');
    await page.locator('#theme').click();
    await page.locator('#director-scene-list button').nth(1).click();
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 14;
    });
    await button(page, '场景属性').click();
    await page.locator('#director-scene-name').fill('夜间巡检更新');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
    assert.equal(saved, 3);
    assert.equal(previewOpened, 1);
    assert.equal(previewReaders, 1);
    await screenshot(page, 'director-desktop');

    phase = '窄屏、键盘与会话回收';
    await page.setViewportSize({width: 390, height: 844});
    const width = await page.evaluate(() => ({viewport: innerWidth, document: document.documentElement.scrollWidth}));
    assert.ok(width.document <= width.viewport + 1, JSON.stringify(width));
    await button(page, '定位画布').click();
    await page.locator('#director-layer-strip [role=listitem] button').first().click();
    const x = page.locator('#director-inspector [data-field=x]');
    const original = Number(await x.inputValue());
    await page.locator('.director-position canvas').focus();
    await page.keyboard.press('ArrowRight');
    assert.equal(Number(await x.inputValue()), original + 1);
    await screenshot(page, 'director-mobile');
    await page.locator('#nav-toggle').click();
    await button(page, '网络与日志').click();
    await waitFor(page, () => !document.querySelector('#director-runtime'));
    const before = commands.filter(item => item.action === 'status').length;
    await new Promise(resolve => setTimeout(resolve, 3300));
    assert.equal(commands.filter(item => item.action === 'status').length, before);
    assert.equal(previewReaders, 0);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({passed: true, scope: 'real editor, local stateful fake APIs and changing MJPEG frames',
      triggers: commands.filter(item => item.action === 'trigger').length,
      cancellations: commands.filter(item => item.action === 'cancel').length,
      renewals: commands.filter(item => item.action === 'renew').length,
      layer_control_types: Object.keys(layerTypes).length,
      saves: saved, preview_connections: previewOpened, preview_readers_after_navigation: previewReaders,
      mobile_width: width, page_errors: errors}, null, 2));
  } finally {
    await browser?.close();
    for (const socket of sockets) socket.destroy();
    await new Promise(resolve => server.close(resolve));
  }
}

smoke().catch(error => {
  console.error('场景导演浏览器验收失败，阶段为' + phase);
  console.error(error.message);
  process.exitCode = 1;
});
