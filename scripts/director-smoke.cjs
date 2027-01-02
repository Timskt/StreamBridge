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
let endOriginal;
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
  if (url.pathname === '/api/preview' && url.searchParams.has('format')) {
    assert.equal(url.searchParams.get('format'), 'mjpeg');
    if (request.method === 'POST') {
      let data = '';
      for await (const chunk of request) data += chunk;
      const draft = JSON.parse(data);
      assert.equal(draft.source, url.searchParams.get('source'));
      assert.ok(Array.isArray(draft.filter.layers));
    }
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
    const finish = () => {
      clearInterval(timer);
      response.end('--director--\r\n');
    };
    if (request.method === 'GET' && url.searchParams.has('compare_id')) endOriginal = finish;
    response.on('close', () => {
      clearInterval(timer);
      if (endOriginal === finish) endOriginal = undefined;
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
      {file: 'panel.ttf', kind: 'font', validated: true, size_bytes: 512},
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
  if (url.pathname === '/api/trial') return sendJSON(response, 200, {valid: true});
  if (url.pathname === '/api/appearance' && request.method === 'GET') return sendJSON(response, 200, {current});
  if (url.pathname === '/api/appearance/simulate' && command.rule?.live_duration) {
    const threshold = command.rule.live_duration.after_seconds;
    const remaining = threshold - command.live_duration.elapsed_seconds;
    return sendJSON(response, 200, {live_duration: {state: 'waiting', threshold_seconds: threshold, remaining_seconds: remaining}});
  }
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

async function movingPixels(canvas, count) {
  return canvas.evaluate(async (node, count) => {
    const context = node.getContext('2d');
    const colors = new Set();
    const start = performance.now();
    let last = start, previous = '', changes = 0, maxGap = 0;
    while (changes < count && performance.now() - start < 5000) {
      await new Promise(resolve => requestAnimationFrame(resolve));
      const pixel = context.getImageData(1, 1, 1, 1).data;
      const now = performance.now();
      if (now - start >= 5000) break;
      // The four fixture colors are opaque. A cleared canvas is not a frame.
      if (pixel[3] !== 255 || !(pixel[0] || pixel[1] || pixel[2])) continue;
      const color = pixel.join(',');
      if (color === previous) continue;
      colors.add(color);
      if (previous) {
        maxGap = Math.max(maxGap, now - last);
        changes++;
      }
      last = now;
      previous = color;
    }
    const observed = {changes, colors: colors.size, maxGapMs: Math.ceil(maxGap)};
    // A frozen final frame has no following frame to close the interval.
    if (changes < count) observed.tailWaitMs = Math.ceil(performance.now() - last);
    return observed;
  }, count);
}

async function verifyPreviewPixels(canvas, mode) {
  // Observe two cycles of the four-color fixture under the same deadline.
  const frames = await movingPixels(canvas, 8);
  assert.ok(frames.changes === 8 && frames.colors >= 4 && frames.maxGapMs < 2000,
    phase + ' · ' + mode + ' ' + JSON.stringify(frames));
  return frames;
}

async function preparePreviewFrames(page) {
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
}

async function verifyEditorPreviews(browser) {
  if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) await fs.mkdir(process.env.STREAMBRIDGE_TEST_ARTIFACTS, {recursive:true});
  const original = structuredClone(config);
  const opened = previewOpened;
  const commandStart = commands.length;
  const events = hotspotWorkflowEvents.length;
  const errors = [];
  const checks = [];
  const filter = config.filters[0];
  filter.layers = [{type:'resize',width:1280,height:720}, {type:'rotate',angle:90}];
  filter.fps = 15;
  const scene = filter.director_scenes[0];
  scene.layers = [{type:'crop', x:24, y:84, width:640, height:360}, {type:'rotate', angle:90, disabled:true}];
  scene.hotspots = [
    {id:'jump', label:'设为广角', action:'scene', target_scene:'wide', x_percent:6,y_percent:8,width_percent:35,height_percent:24},
    {id:'alarm', label:'触发工作流', action:'workflow', workflow_node_id:'alarm', x_percent:55,y_percent:8,width_percent:40,height_percent:24}
  ];
  config.filters.push({id:'protected', layers:[{type:'mask', full_frame:true}]});
  const source = config.sources[0];
  source.rtsp_outputs[0].filter = filter.id;
  source.targets.push({id:'platform',filter:filter.id});
  source.srt_outputs.push({id:'disabled', filter:filter.id, disabled:true});
  config.sources.push({id:'idle',rtsp_outputs:[{path:'paused',filter:filter.id,disabled:true}]});
  try {
    for (const [width,height] of [[1366,768], [390,844], [320,640]]) {
      phase = '预览模式、热点隔离、分支开销 ' + width;
      const mobile = width < 700;
      const page = await browser.newPage({viewport:{width,height}, isMobile:mobile, hasTouch:mobile});
      page.setDefaultTimeout(5000);
      page.on('pageerror', error => errors.push(error.message));
      const activate = node => mobile ? node.tap() : node.click();
      const navigate = async id => {
        if (mobile) await activate(page.locator('#nav-toggle'));
        await activate(page.locator('#' + id));
      };
      const active = page.locator('.director-visual-controls [aria-pressed=true], .filter-preview-actions [aria-pressed=true]');
      const hotspots = page.locator('.director-hotspot-button');
      const canvas = page.locator('#video-preview > canvas:not([hidden])');
      const outputWidth = page.getByLabel('输出宽度（像素）');
      const cost = page.locator('.template-cost');
      const estimate = cost.locator('output');
      async function switchChoice(selector, value) {
        const select = page.locator(selector);
        await select.focus();
        await select.selectOption(value);
        assert.ok(await select.evaluate(node => node === document.activeElement), 'focus lost on ' + selector);
      }
      async function inspect(name, panel) {
        const box = page.locator(panel);
        const issues = await box.evaluate((root, mobile) => Array.from(root.querySelectorAll('button:not(.director-hotspot-button), .switch, select, summary')).filter(node => {
          const rect = node.getBoundingClientRect();
          return rect.width && (mobile && (rect.width < 44 || rect.height < 44) || node.scrollWidth > node.clientWidth + 1);
        }).map(node => node.tagName + ' ' + node.innerText.slice(0,16)), mobile);
        assert.deepEqual(issues, [], name + ' ' + width);
        assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
        if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
          const target = name === 'scene-cost' ? cost : box;
          await target.evaluate(node => {
            const top = document.querySelector('.toolbar').getBoundingClientRect().bottom;
            node.style.scrollMarginTop = Math.ceil(top) + 12 + 'px';
            node.scrollIntoView({block:'start'});
            node.style.removeProperty('scroll-margin-top');
          });
          await page.screenshot({path:path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, name + '-' + width + '.png')});
        }
      }
      async function close(name, expectedFocus) {
        await button(page, name).press('Enter');
        assert.equal(await active.count(), 0);
        assert.ok(await button(page, expectedFocus).evaluate(node => document.activeElement === node));
        for (let i = 0; previewReaders && i < 50; i++) await new Promise(resolve => setTimeout(resolve,20));
        assert.equal(previewReaders, 0, name + ' leaked readers');
      }
      try {
        await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
        await page.goto('http://127.0.0.1:' + server.address().port + '/');
        await page.locator('#code').fill(code);
        await button(page, '登录').click();
        await navigate('director');
        await switchChoice('#director-source', '1');
        assert.equal(await button(page,'实时输出').isDisabled(), true);
        assert.equal(await page.locator('#director-trigger').isDisabled(), true);
        await switchChoice('#director-source', '0');
        await switchChoice('#director-filter', '1');
        await page.locator('.director-canvas-empty').waitFor();
        assert.ok(await button(page,'新增场景').isEnabled());
        await switchChoice('#director-filter', '0');
        assert.equal(await active.innerText(), '定位画布');
        await inspect('canvas', '.director-visual');
        let samples = 0;
        await page.route('**/api/status', route => {
          samples++;
          return route.fulfill({json:{running:true, sources:[{id:source.id, state:'streaming',width:3840,height:2160,fps:30}],
            processing:[{source:source.id,filter:filter.id,state:'encoding',cpu_percent:31.2,rss_mib:77.4}],
            filter_limit:{max:2,active:2,waiting:1,cpu_busy:true}}});
        });
        const beforeCost = previewOpened;
        await cost.locator('summary').press('Enter');
        assert.match(await estimate.innerText(), /640 × 360.*15 fps/);
        assert.match(await cost.innerText(), /2 路已启用输出/);
        const cropBoundary = await page.evaluate(() => [50, 50.1].map(x_percent => presetBudget({layers: [
          {type: 'crop', x_percent, width: 640, height: 360}
        ]}, {width: 1280, height: 720, fps: 25})));
        assert.match(cropBoundary[0], /640 × 360/);
        assert.match(cropBoundary[1], /裁剪超出当前画面/);
        assert.equal(samples,0);
        await activate(button(page,'读取运行数据'));
        await cost.getByText(/正式分支快照.*31.2%.*77.4 MiB.*CPU 已达准入/).waitFor();
        assert.ok(await button(page,'读取运行数据').evaluate(node => document.activeElement === node));
        assert.match(await estimate.innerText(), /解码 248.8 → 编码 3.5/);
        assert.equal(samples,1);
        assert.equal(previewOpened, beforeCost);
        await inspect('scene-cost','.director-visual');
        await cost.locator('summary').press('Enter');
        await activate(button(page,'预览草稿'));
        await canvas.waitFor();
        assert.equal(await active.innerText(), '预览草稿');
        assert.equal(await hotspots.count(), 2);
        assert.equal(await hotspots.first().isVisible(), false);
        await hotspots.evaluateAll(nodes => nodes.forEach(node => node.click()));
        const draft = await verifyPreviewPixels(canvas, '预览草稿');
        await inspect('draft-preview','.director-visual');
        await close('停止预览', '预览草稿');
        await activate(button(page,'实时输出'));
        await hotspots.first().waitFor();
        assert.equal(await active.innerText(), '实时输出');
        const live = await verifyPreviewPixels(canvas, '实时输出');
        // An ended stream may leave the last frame on screen. It must not
        // remain an active command surface or claim that the preview is live.
        await page.evaluate(() => preview.controller.abort());
        assert.equal(await active.count(), 0);
        assert.ok(await hotspots.first().isHidden());
        await hotspots.evaluateAll(nodes => nodes.forEach(node => node.click()));
        await activate(button(page,'原画对比'));
        await page.locator('.comparison-side canvas:not([hidden])').nth(1).waitFor();
        assert.equal(await active.innerText(), '原画对比');
        assert.equal(await hotspots.first().isVisible(), false);
        await inspect('compare-preview','.director-visual');
        await close('关闭对照', '原画对比');
        // A previously protected template suppresses the raw comparison even
        // if this scene has no mask. Only explicit live viewing permits actions.
        await page.evaluate(() => rememberProtectedTemplates([{id:'camera-view',layers:[{type:'mask',full_frame:true}]}], false));
        const beforeFallback = previewOpened;
        await activate(button(page,'原画对比'));
        await canvas.waitFor();
        assert.equal(await active.innerText(), '原画对比');
        assert.equal(await page.locator('.preview-privacy').count(),1);
        assert.ok(await hotspots.first().isHidden());
        await activate(button(page,'实时输出'));
        await hotspots.first().waitFor();
        assert.equal(await active.innerText(), '实时输出');
        assert.equal(await page.locator('.preview-privacy').count(),0);
        assert.equal(previewOpened,beforeFallback + 1);
        // Changing quality reopens the decoder. An existing stream can have
        // switched between live and protected comparison without reopening.
        for (const mode of ['实时输出', '原画对比']) {
          if (mode === '原画对比') await activate(button(page, mode));
          const beforeQuality = previewOpened;
          await activate(page.getByRole('switch', {name: '节省流量'}));
          await canvas.waitFor();
          assert.equal(previewOpened, beforeQuality + 1);
          assert.equal(await active.innerText(), mode);
          const compare = mode === '原画对比';
          assert.equal(await page.locator('.preview-privacy').count(), Number(compare));
          await hotspots.first().waitFor({state:compare ? 'hidden' : 'visible'});
          if (compare) await hotspots.evaluateAll(nodes => nodes.forEach(node => node.click()));
        }
        await activate(button(page, '实时输出'));
        await hotspots.first().waitFor();
        await close('停止预览','实时输出');
        await navigate('filters');
        await switchChoice('.filter-preview-heading select', '1');
        await switchChoice('.filter-preview-heading select', '0');
        await switchChoice('.filter-template-select', '1');
        const beforeProtected = previewOpened;
        await activate(button(page,'原画对比'));
        await canvas.waitFor();
        await activate(button(page,'原画对比'));
        assert.equal(await active.innerText(), '预览草稿');
        assert.equal(await page.locator('.preview-privacy').count(),1);
        assert.equal(await page.locator('.comparison-side').count(),0);
        assert.equal(previewOpened, beforeProtected + 1);
        await page.getByLabel('输出宽度（像素）').fill('320');
        await page.waitForFunction(() => preview?.draft?.width === 320 && !preview.controller.signal.aborted);
        await canvas.waitFor();
        assert.equal(await page.locator('.preview-privacy').count(), 1);
        assert.equal(await page.locator('.comparison-side').count(), 0);
        assert.equal(await active.innerText(), '预览草稿');
        assert.equal(previewOpened, beforeProtected + 2);
        await close('停止预览','预览草稿');
        await switchChoice('.filter-template-select', '0');
        await cost.locator('summary').press('Enter');
        assert.match(await estimate.innerText(), /720 × 1280/);
        await outputWidth.fill('14');
        assert.match(await estimate.innerText(), /16 到 8192 的偶数/);
        await outputWidth.fill('320');
        assert.match(await estimate.innerText(), /320 × 568/);
        await activate(page.locator('#theme'));
        await activate(button(page,'预览草稿'));
        await canvas.waitFor();
        assert.equal(await active.innerText(), '预览草稿');
        await inspect('filter-preview','.filter-visual');
        await close('停止预览','预览草稿');
        assert.equal(samples,1);

        phase = '滑动对照与草稿更新 ' + width;
        // Reset the simulated prior protection on camera-view. The separate
        // protected template must continue to send masked POSTs only.
        await page.evaluate(() => rememberProtectedTemplates(config.filters, true));
        const requests = [];
        await page.route('**/api/preview?**', route => {
          const request = route.request();
          const filter = request.method() === 'POST' ? request.postDataJSON().filter : null;
          const format = new URL(request.url()).searchParams.get('format');
          requests.push({format: format || 'webcodecs', width: filter?.width,
            masked: filter?.layers.some(layer => layer.type === 'mask')});
          if (!format) {
            // Single Annex B SPS to exercise the unsupported codec path.
            return route.fulfill({body: Buffer.from([0, 0, 0, 7, 1, 1, 0, 0, 0, 0, 0, 0, 1, 0x67, 0x42, 0, 0x1f])});
          }
          if (filter?.width === 14) return route.fulfill({status: 400, json: {error: '草稿宽度无效'}});
          return route.continue();
        });
        await activate(button(page,'原画对比'));
        const originalCanvas = page.locator('.comparison-side[aria-label="原画"] canvas');
        const effectCanvas = page.locator('.comparison-side[aria-label="草稿效果"] canvas');
        await originalCanvas.waitFor();
        await effectCanvas.waitFor();
        await activate(button(page,'滑动'));
        const slider = page.getByRole('slider', {name:'原画显示比例'});
        assert.equal(await slider.getAttribute('aria-valuetext'), '原画 50%');
        if (mobile) assert.ok((await slider.boundingBox()).height >= 44);
        await slider.fill('60');
        await activate(button(page,'固定原画'));
        const timing = page.locator('#video-preview > .description');
        assert.match(await timing.innerText(), /静态参考.*不携带视频 PTS/);
        const held = await originalCanvas.evaluate(node => node.toDataURL());
        assert.equal((await movingPixels(effectCanvas, 3)).changes, 3);
        assert.ok(await originalCanvas.evaluate((node, image) => node.toDataURL() === image, held));
        await button(page,'恢复原画').press('Enter');
        assert.ok(await button(page,'固定原画').evaluate(node => document.activeElement === node));
        assert.match(await timing.innerText(), /无法测量时间戳对齐/);
        await outputWidth.fill('14');
        await page.getByText('草稿宽度无效').waitFor();
        assert.ok(await effectCanvas.isHidden());
        assert.ok(await outputWidth.evaluate(node => node === document.activeElement));
        await originalCanvas.scrollIntoViewIfNeeded();
        const exposure = await originalCanvas.evaluate(node => {
          const box = node.getBoundingClientRect();
          return [0.55, 0.65].map(x => document.elementsFromPoint(box.left + box.width * x, box.top + box.height / 2).includes(node));
        });
        assert.deepEqual(exposure, [true, false], 'failed draft exposed the original on the right');
        await inspect('split-rejected','.filter-visual');
        const resumed = await verifyPreviewPixels(originalCanvas, '恢复原画');
        await outputWidth.fill('640');
        await effectCanvas.waitFor();
        const recovered = await verifyPreviewPixels(effectCanvas, '草稿纠正');
        endOriginal();
        await timing.filter({hasText:'对照已停止'}).waitFor();
        assert.equal(await page.locator('.comparison-side').count(),0);
        assert.equal(await active.count(),0);
        assert.ok(await button(page,'固定原画').isHidden());
        await close('关闭对照','原画对比');
        assert.equal(requests.filter(item => item.width === undefined).length, 1, 'draft change reopened the original');
        assert.deepEqual(requests.filter(item => item.width !== undefined).map(item => item.width), [320, 14, 640]);
        requests.length = 0;

        phase = '解码回退期间编辑隐私草稿 ' + width;
        await switchChoice('.filter-template-select', '1');
        await page.evaluate(() => {
          Object.defineProperty(window, 'VideoDecoder', {
            value: {isConfigSupported: async () => ({supported: false})}, configurable: true
          });
        });
        // Hold both the 350 ms fallback and the 550 ms input debounce while
        // entering a partial value, independent of CI scheduling delays.
        await page.clock.install({time:new Date('2026-01-01T12:00:00Z')});
        await page.clock.pauseAt(new Date('2026-01-01T12:00:10Z'));
        await activate(button(page,'原画对比'));
        await page.getByText(/正在切换到兼容预览/).waitFor();
        await outputWidth.fill('4');
        await outputWidth.fill('480');
        await page.clock.runFor(560);
        await page.clock.resume();
        await canvas.waitFor();
        assert.deepEqual(requests.map(item => item.width), [320, 480]);
        assert.ok(await outputWidth.evaluate(node => node === document.activeElement && node.value === '480'));
        assert.ok(await page.locator('.preview-privacy').isVisible());
        assert.equal(await page.locator('.comparison-side').count(),0);
        await outputWidth.fill('384');
        await page.waitForFunction(() => preview?.draft?.width === 384 && !preview.controller.signal.aborted);
        await canvas.waitFor();
        assert.deepEqual(requests.map(item => item.width), [320, 480, 384]);
        assert.deepEqual(requests.map(item => item.format), ['webcodecs', 'mjpeg', 'mjpeg']);
        await outputWidth.fill('720');
        await close('停止预览','预览草稿');
        await page.clock.fastForward(1000);
        assert.equal(requests.length, 3, 'cancelled draft restarted the preview');
        await page.clock.pauseAt(new Date('2026-01-01T12:01:00Z'));
        await activate(button(page,'原画对比'));
        await page.getByText(/正在切换到兼容预览/).waitFor();
        await page.clock.runFor(360);
        await canvas.waitFor();
        assert.deepEqual(requests.slice(3).map(item => item.format), ['webcodecs', 'mjpeg']);
        await close('停止预览','预览草稿');
        await activate(button(page,'原画对比'));
        await page.getByText(/正在切换到兼容预览/).waitFor();
        await navigate('network');
        await page.clock.fastForward(1000);
        assert.deepEqual(requests.slice(5).map(item => item.format), ['webcodecs'], 'navigation did not cancel pending fallback');
        assert.ok(requests.every(item => item.masked), 'protected preview requested an unmasked image');
        assert.equal(previewReaders, 0);
        checks.push({width,draft,live,resumed,recovered,samples,readers:previewReaders});
      } finally {
        await page.close();
      }
    }
    assert.deepEqual(errors, []);
    assert.equal(commands.slice(commandStart).some(command => command.action !== 'status'), false);
    assert.equal(hotspotWorkflowEvents.length, events);
    return {checks,connections:previewOpened - opened};
  } finally {
    Object.assign(config, original);
  }
}

async function verifyConsoleControls(browser) {
  const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
  if (directory) await fs.mkdir(directory, {recursive: true});
  const checks = [];
  const errors = [];
  const original = structuredClone(config);
  const opened = previewOpened;
  config.filters[0].layers = [{type: 'text', text: '门厅', x: 20, y: 24, size: 24}, {type: 'clock', x: 80, y: 100, size: 18}];
  config.sources[0].rtsp_outputs[0].filter = 'camera-view';
  try {
    for (const [width, height] of [[1366, 768], [390, 844], [320, 640]]) {
      const mobile = width < 700;
      const page = await browser.newPage({viewport: {width, height}, isMobile: mobile, hasTouch: mobile});
      page.on('pageerror', error => errors.push(error.message));
      page.setDefaultTimeout(5000);
      const activate = control => mobile ? control.tap() : control.click();
      async function navigate(id) {
        if (mobile) await activate(page.locator('#nav-toggle'));
        await activate(page.locator('#' + id));
      }
      async function themes(name, check) {
        for (const theme of ['light', 'dark']) {
          phase = name + ' ' + theme + ' ' + width;
          const toggle = page.locator('#theme');
          if (await toggle.getAttribute('aria-pressed') !== String(theme === 'dark')) await activate(toggle);
          await check(theme);
          assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), phase + ' horizontal overflow');
          if (directory) {
            // Let mobile tap highlights fade before capturing the final theme.
            if (mobile) await page.waitForTimeout(250);
            await page.screenshot({animations: 'disabled', path: path.join(directory, name + '-' + width + '-' + theme + '.png')});
          }
        }
      }
      const play = page.locator('.live-console-actions .primary');
      async function checkContrast() {
        const ratio = await play.evaluate(node => {
          function luminance(rgb) {
            const [r, g, b] = rgb.match(/[0-9]+/g).map(value => Number(value) / 255)
              .map(v => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4);
            return 0.2126 * r + 0.7152 * g + 0.0722 * b;
          }
          const style = getComputedStyle(node);
          const foreground = luminance(style.color);
          const background = luminance(style.backgroundColor);
          return (Math.max(foreground, background) + 0.05) / (Math.min(foreground, background) + 0.05);
        });
        assert.ok(ratio >= 4.5, phase + ' preview button contrast ' + ratio);
      }
      try {
        await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
        await page.goto('http://127.0.0.1:' + server.address().port + '/');
        await page.locator('#code').fill(code);
        await button(page, '登录').click();
        await navigate('live-console');
        assert.equal(await page.locator('#live-view option:checked').innerText(), '输入画面');
        await themes('console-idle', checkContrast);
        const start = previewOpened;
        await activate(play);
        await waitFor(page, () => document.querySelector('.live-console-state').dataset.state === 'live');
        await themes('console-live', async theme => {
          await play.focus();
          await checkContrast();
          if (mobile) assert.ok((await play.boundingBox()).height >= 44);
          const frames = await verifyPreviewPixels(page.locator('.live-picture canvas'), theme);
          checks.push({width, theme, ...frames});
          assert.equal(previewOpened, start + 1, 'theme switch reopened a live stream');
          assert.equal(previewReaders, 1);
        });
        await navigate('filters');
        const summary = page.locator('.filter-template-menu > summary');
        await themes('console-filters', async () => {
          await summary.press('Enter');
          await page.keyboard.press('Tab');
          await page.keyboard.press('Escape');
          assert.ok(await summary.evaluate(node => !node.parentElement.open && document.activeElement === node));
          await activate(summary);
          await activate(page.locator('.filter-preview-heading h2'));
          assert.ok(await summary.evaluate(node => !node.parentElement.open));
          const centers = await page.locator('.filter-template-bar > *').evaluateAll(nodes => nodes.map(node => {
            const rect = node.getBoundingClientRect();
            return rect.top + rect.height / 2;
          }));
          assert.ok(Math.max(...centers) - Math.min(...centers) <= 1, 'template actions wrapped');
        });
        assert.equal(previewReaders, 0, 'navigation retained the live preview');
        await navigate('director');
        await themes('console-alarm', async () => {
          await activate(button(page, '运行调度 ↓'));
          assert.ok(await page.locator('#director-runtime h2').evaluate(node => document.activeElement === node &&
            node.getBoundingClientRect().top >= document.querySelector('.toolbar').getBoundingClientRect().bottom));
          await activate(page.getByRole('radio', {name: '告警场景'}));
          assert.equal(await button(page, '启动告警场景').isEnabled(), true);
        });
        await activate(page.locator('.director-wizard-templates [data-wizard-layer=video]'));
        assert.ok(await page.locator('.director-asset-picker h4').evaluate(node => node === document.activeElement));
        await page.getByLabel('全屏插播视频素材').selectOption('test.mp4');
        await activate(button(page, '检查并选择'));
        await waitFor(page, () => document.querySelector('#director-layer-strip').innerText.includes('test.mp4'));
        await themes('console-video', async () => {
          const rule = page.locator('#director-inspector details[data-appearance-scope=scene-layer] > summary');
          await rule.evaluate(node => node.scrollIntoView({block: 'center'}));
          assert.ok((await rule.boundingBox()).y < (await page.locator('.director-asset-picker').boundingBox()).y);
          await rule.press('Enter');
          assert.ok(await rule.evaluate(node => node.parentElement.open));
          await rule.press('Enter');
        });
        await activate(button(page, '音频 · 摄像机音频'));
        assert.ok(await page.locator('#director-inspector select[data-field=audio]').evaluate(node => node === document.activeElement));
      } finally {
        await page.close();
      }
    }
    assert.deepEqual(errors, []);
    assert.equal(previewOpened - opened, 3);
    return checks;
  } finally {
    Object.assign(config, original);
  }
}

async function verifyTimelineEditing(browser) {
  const prior = {sources: config.sources, filters: config.filters, revision, saved};
  const checks = [];
  const errors = [];
  const frames = [{at_ms:0, x:.1, y:.1, opacity:1, ease:'out'}, {at_ms:1200, x:.2, y:.2, opacity:.8}];
  const layers = [
    {type:'text', text:'入口', keyframes:{offset_ms:600, loops:2, frames}},
    {type:'clock', keyframes:{offset_ms:1000, frames}},
    {type:'text', text:'字幕', keyframes:{offset_ms:5200, frames}},
    {type:'mask', full_frame:true}
  ];
  const channel = {id:'program', targets:[], rtsp_outputs:[{path:'program'}], virtual_source:{fps:10, width:320, height:240,
    playlist:[{file:'cover.png', duration_ms:1800}, {file:'test.mp4', start_ms:300, duration_ms:1200, repeat:2},
      {file:'cover.png', duration_ms:2400}]}};
  function resetFixture() {
    config.sources = [...structuredClone(prior.sources), structuredClone(channel)];
    config.filters = [{id:'camera-view', layers:[], director_scenes:[{id:'guard', name:'时间轴测试', audio:'camera', layers:structuredClone(layers)}]}];
  }
  async function open(browserPage, mobile, id) {
    await browserPage.goto('http://127.0.0.1:' + server.address().port + '/');
    await browserPage.locator('#code').fill(code);
    await button(browserPage, '登录').click();
    if (mobile) await browserPage.locator('#nav-toggle').tap();
    await browserPage.locator(id).click();
  }
  async function focused(locator) {
    assert.ok(await locator.evaluate(node => document.activeElement === node), 'lost timeline focus');
  }
  async function gesture(page, cdp, handle, delta, during, how = 'commit') {
    await handle.evaluate(node => node.scrollIntoView({block:'center', inline:'center'}));
    const rect = await handle.boundingBox();
    // The first loop ends exactly in the middle of the two-loop fixture.
    const fraction = await handle.evaluate(node => node.matches('.director-track-clip') ? .75 : .5);
    const x = rect.x + rect.width * fraction, y = rect.y + rect.height / 2;
    assert.equal(await handle.evaluate((node, point) => document.elementFromPoint(...point)?.className, [x, y]), await handle.getAttribute('class'));
    if (cdp) {
      await cdp.send('Input.dispatchTouchEvent', {type:'touchStart', touchPoints:[{x, y}]});
      await cdp.send('Input.dispatchTouchEvent', {type:'touchMove', touchPoints:[{x:x + delta / 2, y}]});
      await cdp.send('Input.dispatchTouchEvent', {type:'touchMove', touchPoints:[{x:x + delta, y}]});
    } else {
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x + delta, y, {steps:4});
    }
    if (during) await during();
    if (how === 'escape') await page.keyboard.press('Escape');
    if (cdp) await cdp.send('Input.dispatchTouchEvent', {type:how === 'cancel' ? 'touchCancel' : 'touchEnd', touchPoints:[]});
    else await page.mouse.up();
  }
  async function saveDraft(page) {
    const before = saved;
    const save = page.locator('#save');
    await save.press('Enter');
    await waitFor(page, () => !document.querySelector('#workspace').inert);
    assert.equal(saved, before + 1, await page.locator('#notice').innerText());
  }
  async function shot(page, selector, name) {
    const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
    if (!directory) return;
    await fs.mkdir(directory, {recursive:true});
    await page.locator(selector).evaluate(node => node.scrollIntoView({block:'center'}));
    await page.screenshot({path:path.join(directory, name + '.png')});
  }
  function overflow(page) {
    return page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);
  }
  async function verifyLayerAlignment(page, cdp, activate, width) {
    phase = '定位画布多选、取消与越界保护 · ' + width;
    const fixture = [
      {type:'box', x:840, y:480, width:240, height:120, group:'area'},
      {type:'text', text:'中庭', x_percent:25, y:300, size:28,
        keyframes:{offset_ms:600, loops:2, frames:[{at_ms:0, x:.2, y:.4, ease:'out'}, {at_ms:1200, x:.8}]}},
      {type:'mask', x:400, y:240, width:144, height:96},
      {type:'box', x:320, y:180, width:128, height:64, group:'area'},
      {type:'hflip'}, {type:'box', x:120, y:240, width:320, height:160},
      {type:'image', file:'cover.png'}, {type:'mask', full_frame:true}
    ];
    config.filters[0].director_scenes[0].layers = structuredClone(fixture);
    await open(page, Boolean(cdp), '#director');
    await activate(button(page, '定位画布'));
    const canvas = page.locator('.director-position canvas');
    const cards = page.locator('#director-layer-strip button[aria-selected]');
    const batch = page.locator('.director-batch-tools');
    const tools = page.locator('.layer-alignment');
    const reference = tools.getByLabel('对齐基准');
    const status = tools.getByRole('status');
    const draft = () => page.evaluate(() => config.filters[0].director_scenes[0].layers);
    const undo = button(page, '撤销');
    const lastSaved = await draft();
    assert.ok(await tools.isHidden());
    assert.ok(await button(page, '抓取原画定位').isHidden());
    await activate(cards.nth(1));
    if (cdp) {
      await activate(batch.locator('summary'));
      await activate(button(batch, '点选多层'));
      await activate(cards.nth(0));
      await activate(batch.locator('summary'));
    } else {
      await cards.nth(0).click({modifiers:['Control']});
    }
    assert.equal(await page.locator('#director-layer-strip button[aria-selected=true]').count(), 2);
    assert.ok(await tools.isVisible());
    assert.equal(await tools.locator('button:enabled').count(), 6);
    await shot(page, '.layer-alignment', 'director-alignment-' + width);
    assert.ok(await overflow(page));
    if (cdp) assert.ok(await tools.locator('button').evaluateAll(nodes => nodes.every(node => node.getBoundingClientRect().height >= 44)));
    await reference.selectOption('canvas');
    await activate(button(tools, '右对齐'));
    assert.match(await status.innerText(), /关键帧将超出/);
    assert.deepEqual(await draft(), lastSaved, 'invalid keyframe shift wrote a partial batch');
    assert.ok(await undo.isDisabled());
    const distance = (await canvas.boundingBox()).width / 10;
    const unchanged = async () => assert.deepEqual(await draft(), lastSaved);
    await gesture(page, cdp, canvas, distance, unchanged, cdp ? 'cancel' : 'escape');
    await unchanged();
    assert.ok(await undo.isDisabled() && await tools.isVisible());
    await gesture(page, cdp, canvas, distance, unchanged);
    const moved = await draft();
    const dx = moved[0].x - 840;
    assert.ok(Math.abs(dx - 192) <= 6 && moved[0].y === 480);
    assert.ok(Math.abs(moved[1].x_percent - 25 - dx * 100 / 1920) < .0001);
    const animation = moved[1].keyframes;
    assert.deepEqual(animation.frames.map(frame => frame.x), [.2 + dx / 1920, .8 + dx / 1920]);
    assert.deepEqual(animation.frames.map(frame => frame.y), [.4, undefined]);
    assert.deepEqual([animation.offset_ms, animation.loops, animation.frames[0].ease], [600, 2, 'out']);
    assert.deepEqual(moved.slice(2), lastSaved.slice(2), 'drag moved an unselected group peer or privacy layer');
    await focused(canvas);
    await page.keyboard.press('Control+z');
    await unchanged();
    await focused(canvas);
    await page.keyboard.press('Control+Shift+z');
    assert.deepEqual(await draft(), moved);
    await page.keyboard.press('Escape');
    await focused(cards.first());
    assert.ok(await tools.isHidden());

    phase = '同组选取、缩放后对齐、锁定及跨变换边界 · ' + width;
    await activate(batch.locator('summary'));
    await activate(button(batch, '选择同组'));
    await activate(batch.locator('summary'));
    await canvas.press('Alt+ArrowRight');
    await reference.selectOption('current');
    await activate(button(tools, '右对齐'));
    const resized = await draft();
    assert.equal(resized[0].width, 241);
    assert.equal(resized[3].x, resized[0].x + 241 - 128);
    await activate(button(page.locator('.director-inspector-body'), '锁定图层'));
    await reference.selectOption('canvas');
    await activate(button(tools, '左对齐'));
    const locked = await draft();
    assert.deepEqual(locked[0], resized[0]);
    assert.equal(locked[3].x, 0);
    await activate(cards.nth(3));
    await cards.nth(5).press('Shift+Enter');
    assert.match(await status.innerText(), /跨越画面变换/);
    assert.equal(await tools.locator('button:enabled').count(), 0);
    await activate(cards.nth(5));
    await cards.nth(6).press('Shift+Enter');
    assert.match(await status.innerText(), /宽度和高度/);
    await activate(cards.nth(7));
    await cards.nth(5).click({modifiers:['Control']});
    assert.equal(await tools.locator('button:enabled').count(), 0);
    assert.deepEqual(await draft(), locked);
    await saveDraft(page);
    assert.deepEqual(config.filters[0].director_scenes[0].layers, locked);
    return dx;
  }
  try {
    for (const width of [1366, 390, 320]) {
      resetFixture();
      const mobile = width < 700;
      const page = await browser.newPage({viewport:{width, height:mobile ? 844 : 900}, hasTouch:mobile, isMobile:mobile});
      const cdp = mobile ? await page.context().newCDPSession(page) : null;
      const activate = locator => mobile ? locator.tap() : locator.click();
      page.on('pageerror', error => errors.push(error.message));
      page.setDefaultTimeout(6000);
      try {
        const layerShift = await verifyLayerAlignment(page, cdp, activate, width);
        resetFixture();
        phase = '跨轨点选与键盘 · ' + width;
        await open(page, mobile, '#director');
        const timeline = page.locator('.director-track-overview');
        const track = timeline.locator('.director-track-row');
        const trackName = index => track.nth(index).locator('.director-track-select');
        const starts = () => track.locator('.director-track-line').evaluateAll(nodes => nodes.map(node =>
          Number(node.getAttribute('aria-label').match(/开始 ([0-9]+) 毫秒/)[1])));
        const selected = () => track.locator('button[aria-pressed=true]').count();
        const expected = [600, 1000, 5200];
        const seek = value => timeline.locator('input[type=range]').fill(String(value));
        const feedback = timeline.locator('.director-track-feedback');
        await trackName(0).press('Enter');
        await focused(trackName(0));
        if (mobile) {
          await activate(button(timeline, '多选轨道'));
          await activate(trackName(1));
          assert.ok((await trackName(1).boundingBox()).height >= 44);
        } else {
          await trackName(1).press('Shift+Enter');
        }
        assert.equal(await selected(), 2);
        await focused(trackName(1));
        await trackName(1).press('Shift+ArrowRight');
        assert.deepEqual(await starts(), [700, 1100, 5200]);
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected);
        await focused(trackName(1));
        await page.keyboard.press('Control+Shift+z');
        assert.deepEqual(await starts(), [700, 1100, 5200]);
        await page.keyboard.press('Control+z');
        await trackName(1).press('Home');
        assert.deepEqual(await starts(), [0, 400, 5200]);
        await trackName(1).press('ArrowLeft');
        assert.deepEqual(await starts(), [0, 400, 5200]);
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected, 'an edit clamped to zero added a history step');
        await trackName(1).press('End');
        assert.deepEqual(await starts(), [4000, 4400, 5200]);
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected);

        phase = '整组拖动与吸附 · ' + width;
        await seek(1600);
        const clip = track.nth(0).locator('.director-track-clip');
        const axis = track.nth(0).locator('.director-track-line');
        const travel = ((await axis.boundingBox()).width - 2) * 1000 / 6400;
        const checkDrag = async () => {
          await page.evaluate(() => new Promise(requestAnimationFrame));
          assert.match(await feedback.textContent(), /吸附 1600 ms/);
          assert.equal(await timeline.evaluate(node => node.style.getPropertyValue('--snap-at')), '25%');
          assert.deepEqual(await starts(), expected, 'drag changed the draft before pointerup');
          assert.equal(await timeline.evaluate(node => node.querySelectorAll('[style*="--track-shift"]').length), 2);
        };
        await gesture(page, cdp, clip, travel, checkDrag, mobile ? 'cancel' : 'escape');
        assert.equal(await feedback.textContent(), '');
        assert.deepEqual(await starts(), expected);
        await gesture(page, cdp, clip, travel, checkDrag);
        assert.deepEqual(await starts(), [1600, 2000, 5200]);
        await focused(trackName(0));
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected);

        await activate(button(timeline, '拖动吸附'));
        await gesture(page, cdp, clip, travel + 2, () => waitFor(page, () => {
          const note = document.querySelector('.director-track-feedback');
          return note?.textContent.includes('+') && !note.textContent.includes('吸附');
        }));
        const free = await starts();
        assert.ok(free[0] > 1600 && free[1] - free[0] === 400 && free[2] === 5200);
        await page.keyboard.press('Control+z');
        await activate(button(timeline, '拖动吸附'));
        await seek(0);
        await gesture(page, cdp, clip, travel * 2.2, () =>
          feedback.filter({hasText:'吸附 5200 ms'}).waitFor());
        assert.deepEqual(await starts(), [2800, 3200, 5200], 'last loop should snap to another track');
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected);

        phase = '对齐边界、锁定与场景配置回读 · ' + width;
        await seek(1000);
        await activate(button(timeline, '终点对齐'));
        assert.deepEqual(await starts(), expected, 'negative aligned start mutated part of the group');
        await seek(4500);
        await activate(button(timeline, '终点对齐'));
        assert.deepEqual(await starts(), [2100, 3300, 5200]);
        await focused(button(timeline, '终点对齐'));
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), expected);
        await page.keyboard.press('Control+Shift+z');
        assert.deepEqual(await starts(), [2100, 3300, 5200]);
        const batch = page.locator('.director-batch-tools');
        await activate(batch.locator('summary'));
        await activate(button(batch, '锁定选择'));
        assert.equal(await button(timeline, '起点对齐').isDisabled(), true);
        assert.equal(await timeline.locator('.director-track-row.locked').count(), 2);
        await activate(button(batch, '解锁选择'));
        await activate(batch.locator('summary'));
        await shot(page, '.director-track-overview', 'director-track-edit-' + width);
        assert.ok(await overflow(page));
        await saveDraft(page);
        const persisted = config.filters[0].director_scenes[0].layers;
        assert.deepEqual(persisted.map(layer => layer.keyframes?.offset_ms), [2100, 3300, 5200, undefined]);
        assert.deepEqual(persisted.slice(0, 3).map(layer => layer.keyframes.frames), [frames, frames, frames]);
        assert.deepEqual(persisted[3], layers[3]);
        await open(page, mobile, '#director');
        assert.deepEqual(await starts(), [2100, 3300, 5200]);
        await trackName(1).press('Enter');
        await activate(batch.locator('summary'));
        await activate(button(batch, '锁定选择'));
        await trackName(0).press('Shift+Enter');
        await seek(1500);
        await activate(button(timeline, '起点对齐'));
        assert.deepEqual(await starts(), [1500, 3300, 5200], 'locked member was moved');
        await page.keyboard.press('Control+z');
        await activate(button(batch, '锁定选择'));
        await activate(button(batch, '解锁选择'));
        const shift = batch.getByRole('spinbutton', {name:'轨道平移量（毫秒）'});
        await shift.fill('3596701');
        await activate(button(batch, '平移轨道'));
        assert.deepEqual(await starts(), [2100, 3300, 5200]);
        await shift.fill('3596700');
        await activate(button(batch, '平移轨道'));
        await trackName(0).press('ArrowRight');
        assert.deepEqual(await starts(), [3598800, 3600000, 5200]);
        await page.keyboard.press('Control+z');
        assert.deepEqual(await starts(), [2100, 3300, 5200]);
        if (!mobile) {
          for (let i = 0; i < 27; i++) await page.keyboard.press('ArrowRight');
          for (let i = 0; i < 26; i++) await page.keyboard.press('Control+z');
          assert.deepEqual(await starts(), [2120, 3320, 5200]);
          assert.ok(await button(page,'撤销').isDisabled(), 'timeline retained more than 25 history entries');
        }

        phase = '节目片段首尾修剪与配置回读 · ' + width;
        await open(page, mobile, '#channel-schedule');
        const program = page.locator('.channel-timeline');
        await activate(program.locator('[data-item="1"]'));
        const head = program.locator('[data-resize-edge=start]');
        const tail = program.locator('[data-resize-edge=end]');
        const start = page.locator('.channel-trim [data-field=start_ms]');
        const length = page.locator('.channel-trim [data-field=duration_ms]');
        const trimValues = () => Promise.all([start.inputValue(), length.inputValue()]);
        const speed = page.locator('.channel-trim [data-field=speed_pct]');
        const undo = button(page, '撤销编排');
        assert.deepEqual(await trimValues(), ['300', '1200']);
        await head.press('ArrowRight');
        assert.deepEqual(await trimValues(), ['400', '1100']);
        await focused(head);
        await activate(undo);
        assert.deepEqual(await trimValues(), ['300', '1200']);
        await head.press('Shift+ArrowLeft');
        assert.deepEqual(await trimValues(), ['0', '1500']);
        await activate(undo);
        const gripRange = (await program.locator('.channel-timeline-axis').boundingBox()).width;
        const gripDistance = gripRange * 400 / 6600;
        const clearGrips = async () => {
          const leading = await head.boundingBox(), trailing = await tail.boundingBox();
          assert.ok(leading.x + leading.width <= trailing.x, 'trim handles overlap');
          if (mobile) assert.ok(leading.height >= 44 && trailing.height >= 44);
        };
        await clearGrips();
        await length.fill('1');
        await clearGrips();
        await head.press('ArrowRight');
        assert.deepEqual(await trimValues(), ['300', '1']);
        await length.fill('1200');
        await speed.fill('150');
        await head.press('ArrowRight');
        assert.deepEqual(await trimValues(), ['450', '1050']);
        await activate(undo);
        await speed.fill('100');
        const mediaPanel = await page.locator('.channel-media').elementHandle();
        const checkTrim = async () => {
          await program.locator('.channel-timeline-resize-note').filter({hasText:'入点 500 毫秒 · 出点 1500 毫秒'}).waitFor();
          assert.deepEqual(await trimValues(), ['300', '1200']);
        };
        await gesture(page, cdp, head, gripDistance, checkTrim, mobile ? 'cancel' : 'escape');
        assert.deepEqual(await trimValues(), ['300', '1200']);
        await gesture(page, cdp, head, gripDistance, checkTrim);
        assert.deepEqual(await trimValues(), ['500', '1000']);
        await focused(head);
        await tail.press('ArrowLeft');
        assert.deepEqual(await trimValues(), ['500', '900']);
        await focused(tail);
        assert.ok(await mediaPanel.evaluate(node => node.isConnected), 'timeline resize replaced the media preview');
        await mediaPanel.dispose();
        await activate(undo);
        assert.deepEqual(await trimValues(), ['500', '1000']);
        await clearGrips();
        await shot(page, '.channel-timeline', 'program-trim-edges-' + width);
        assert.ok(await overflow(page));
        await saveDraft(page);
        const item = config.sources[1].virtual_source.playlist[1];
        assert.deepEqual([item.start_ms, item.duration_ms, item.repeat], [500, 1000, 2]);
        await open(page, mobile, '#channel-schedule');
        await activate(program.locator('[data-item="1"]'));
        assert.deepEqual(await trimValues(), ['500', '1000']);
        await button(page, '频道内容').click();
        await page.locator('.channel-content [data-field=fps]').fill('24');
        await button(page, '节目编排').click();
        await head.press('ArrowRight');
        assert.deepEqual(await trimValues(), ['542', '958']);
        await activate(undo);
        await tail.press('ArrowRight');
        assert.deepEqual(await trimValues(), ['500', '1041']);
        await activate(undo);
        await page.locator('[data-field=order]').selectOption('shuffle');
        assert.equal(await program.locator('.channel-timeline-resize').count(), 0);
        checks.push({width, pointer:mobile ? 'touch' : 'mouse', layerShift, starts:[2100, 3300, 5200], trim:[500, 1500]});
      } finally {
        await cdp?.detach();
        await page.close();
      }
    }
    assert.deepEqual(errors, []);
    return checks;
  } finally {
    config.sources = prior.sources;
    config.filters = prior.filters;
    revision = prior.revision;
    saved = prior.saved;
  }
}

async function checkDirectorModes(page, name) {
  const wizard = page.locator('.director-wizard-templates');
  const templates = await wizard.evaluate(node => {
    const panel = node.getBoundingClientRect();
    return [...node.children].map(control => {
      const bounds = control.getBoundingClientRect();
      const title = control.querySelector('strong').getBoundingClientRect();
      const detail = control.querySelector('small').getBoundingClientRect();
      return {type: control.dataset.wizardLayer, left: bounds.left - panel.left, right: panel.right - bounds.right,
        detailLeft:detail.left - bounds.left, detailTop:detail.top - bounds.top, height:bounds.height,
        offset: title.left - bounds.left, top: title.top - bounds.top,
        fits: control.scrollWidth <= control.clientWidth + 1 && detail.bottom <= bounds.bottom && detail.right <= bounds.right};
    });
  });
  const wide = templates.filter(card => ['video', 'widget'].includes(card.type));
  const near = (a, b) => Math.abs(a - b) <= 1;
  assert.equal(wide.length, 2);
  assert.ok(wide.every(card => near(card.left, 0) && near(card.right, 0)),
    'each media control must fill its row in ' + name + ': ' + JSON.stringify(wide));
  for (const key of ['detailLeft','detailTop','top','height']) {
    assert.ok(near(wide[0][key], wide[1][key]), 'unaligned full-row media controls in ' + name + ': ' + JSON.stringify(wide));
  }
  assert.ok(templates.every(card => card.fits && near(card.offset, templates[0].offset) &&
    (wide.includes(card) || near(card.top, templates[0].top))), 'unaligned wizard in ' + name + ': ' + JSON.stringify(templates));
  const picker = page.getByRole('radiogroup', {name: '场景触发方式'});
  const modes = picker.getByRole('radio');
  assert.equal(await modes.count(), 4);
  const duration = page.locator('#director-ttl');
  const original = await picker.getByRole('radio', {checked: true}).getAttribute('aria-labelledby');
  const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
  if (directory) {
    await fs.mkdir(directory, {recursive: true});
    await wizard.screenshot({path: path.join(directory, 'director-wizard-' + name + '.png')});
  }
  let firstAction;
  for (const [index, title] of ['常驻切换', '临时场景', '限时叠加', '告警场景'].entries()) {
    await picker.getByRole('radio', {name: title, exact: true}).click();
    const selected = picker.getByRole('radio', {checked: true});
    assert.equal(await selected.count(), 1);
    assert.equal(await selected.locator('strong').innerText(), title);
    assert.equal(await duration.isVisible(), index > 0);
    assert.equal(await page.locator('.director-permanent').isVisible(), index === 0);
    const layout = await modes.evaluateAll(controls => controls.map(control => {
      const bounds = control.getBoundingClientRect();
      const title = control.querySelector('strong').getBoundingClientRect();
      const detail = control.querySelector('small').getBoundingClientRect();
      const dot = control.querySelector('.director-mode-indicator');
      const command = control.closest('.director-command');
      const style = getComputedStyle(command);
      const single = parseFloat(style.width) - parseFloat(style.paddingInlineStart) - parseFloat(style.paddingInlineEnd) - 2 < 270;
      const text = control.querySelector('small');
      return {left: bounds.left, top: bounds.top, height: bounds.height, width: bounds.width, single,
        titleTop: title.top - bounds.top, detailTop: detail.top - bounds.top,
        titleLeft: title.left - bounds.left, contained: detail.bottom <= bounds.bottom && detail.right <= bounds.right &&
          text.offsetHeight <= parseFloat(getComputedStyle(text).lineHeight) + 1 &&
          control.scrollWidth <= control.clientWidth + 1 && bounds.right <= innerWidth + 1,
        dot: getComputedStyle(dot, '::after').content === '""', tabIndex: control.tabIndex};
    }));
    const action = await page.locator('#director-trigger').evaluate(trigger => {
      const card = trigger.closest('.director-command').getBoundingClientRect();
      const bounds = trigger.getBoundingClientRect();
      return {left: bounds.left - card.left, top: bounds.top - card.top, fits: bounds.right <= card.right};
    });
    firstAction ||= action;
    assert.ok(action.fits && near(action.top, firstAction.top) && near(action.left, firstAction.left),
      'trigger moved between modes in ' + name + ': ' + JSON.stringify([firstAction, action]));
    assert.ok(layout.every((card, position) => card.contained && near(card.height, layout[0].height) &&
      near(card.width, layout[0].width) && near(card.titleTop, layout[0].titleTop) &&
      near(card.detailTop, layout[0].detailTop) && near(card.titleLeft, layout[0].titleLeft) &&
      card.dot === (position === index) && card.tabIndex === (position === index ? 0 : -1)),
      'mode cards are not aligned in ' + name + ': ' + JSON.stringify(layout));
    if (layout[0].single) {
      assert.ok(layout.every((card, i) => near(card.left, layout[0].left) && (!i || card.top > layout[i-1].top)),
        'all mode cards must stack together in ' + name);
    } else assert.ok(near(layout[0].top, layout[1].top) && near(layout[2].top, layout[3].top) &&
      near(layout[0].left, layout[2].left) && near(layout[1].left, layout[3].left) &&
      layout[0].top < layout[2].top && layout[0].left < layout[1].left,
      'mode cards must use a 2×2 grid in ' + name);
    if (directory) {
      await page.locator('.director-command').screenshot({path: path.join(directory, 'director-modes-' + name + '-' + index + '.png')});
    }
  }
  await picker.locator('[aria-labelledby="' + original + '"]').click();
}

async function scrollState(page) {
  return page.evaluate(() => {
    const [library, middle, inspector, layers, history] = [
      '#director-scene-list', '.director-editor-main', '.director-inspector-body',
      '#director-layer-strip', '.director-events ol'
    ].map(selector => document.querySelector(selector));
    return {page: scrollY, library: library?.scrollTop || 0, middle: middle?.scrollTop || 0,
      inspector: inspector.scrollTop, layers: layers.scrollLeft, history: history.scrollTop,
      inspectorY: Math.round(inspector.parentElement.getBoundingClientRect().top)};
  });
}

async function wheel(page, selector, x, y) {
  const point = await page.locator(selector).first().evaluate(node => {
    const box = node.getBoundingClientRect();
    const top = Math.max(box.top, document.querySelector('.toolbar').getBoundingClientRect().bottom);
    const bottom = Math.min(box.bottom, innerHeight);
    return {x: Math.round(box.left + box.width / 2), y: Math.round((top + bottom) / 2), visible: bottom > top};
  });
  assert.ok(point.visible, selector + ' is outside the viewport');
  await page.mouse.move(point.x, point.y);
  await page.mouse.wheel(x, y);
  await page.waitForTimeout(115);
  return scrollState(page);
}

async function verifyDirectorScroll(browser) {
  const base = config.filters[0].director_scenes;
  const renderState = current;
  const fixture = structuredClone(base.at(-1));
  fixture.hotspots = Array.from({length: 14}, (_, index) => ({id: 'link-' + index, label: '点位 ' + index,
    action: 'scene', target_scene: fixture.id, x_percent: 8, y_percent: 8, width_percent: 18, height_percent: 10}));
  config.filters[0].director_scenes = [fixture, ...Array.from({length: 13}, (_, index) => ({
    id: 'scene-' + index, name: '场景 ' + index, layers: [{type: 'text', text: '点位'}]
  }))];
  current = {...current, events: Array.from({length: 20}, (_, index) => ({
    time: new Date(1700000000000 + 500 * index).toISOString(), action: 'trigger', scene: fixture.id, result: 'running'
  }))};
  const page = await browser.newPage({viewport: {width: 1366, height: 900}});
  const mobile = await browser.newPage({viewport: {width: 390, height: 844}, isMobile: true, hasTouch: true});
  const errors = [];
  const inspector = '.director-inspector-body';
  const middle = '.director-editor-main';
  const library = '#director-scene-list';
  const schedule = '按时段自动启用场景';
  async function open(target, touch = false) {
    target.on('pageerror', error => errors.push(error.message));
    await target.goto('http://127.0.0.1:' + server.address().port + '/');
    await target.locator('#code').fill(code);
    await button(target, '登录').click();
    if (touch) await target.locator('#nav-toggle').tap();
    await button(target, '场景编排').click();
  }
  try {
    await open(page);
    await button(page, '场景属性').click();
    await page.evaluate(() => window.scrollTo(0, 0));
    const initial = await scrollState(page);
    const mid = await wheel(page, middle, 110, 3500);
    assert.ok(mid.middle > 0, 'center content should reach its own scroll boundary');
    assert.deepEqual(mid, {...initial, middle: mid.middle});
    assert.deepEqual(await wheel(page, middle, 0, 500), mid, 'center wheel escaped at the bottom');
    const prop = await wheel(page, inspector, 0, 3500);
    assert.ok(prop.inspector > 0);
    assert.deepEqual(prop, {...mid, inspector: prop.inspector});
    const propBoundary = await wheel(page, inspector, 45, 16000);
    assert.deepEqual(await wheel(page, inspector, 0, 300), propBoundary, 'property wheel escaped at the bottom');
    const scenes = await wheel(page, library, 0, 2500);
    assert.ok(scenes.library > 0);
    assert.deepEqual(scenes, {...propBoundary, library: scenes.library});
    assert.deepEqual(await wheel(page, library, 0, 300), scenes, 'scene wheel escaped at the bottom');

    const top = await wheel(page, inspector, 0, -18000);
    assert.equal(top.inspector, 0);
    const priority = page.locator(inspector + ' input[data-field=priority]');
    await priority.focus();
    const value = await priority.inputValue();
    const numberWheel = await wheel(page, inspector + ' input[data-field=priority]', 35, 140);
    assert.equal(await priority.inputValue(), value, 'wheel changed the focused numeric field');
    assert.ok(await priority.evaluate(node => document.activeElement === node), 'wheel blurred the numeric field');
    assert.ok(numberWheel.inspector > top.inspector, 'numeric field consumed the scroll gesture');
    const scheduleToggle = page.getByRole('switch', {name: schedule, exact: true});
    await scheduleToggle.focus();
    const schedulePosition = await scrollState(page);
    await page.keyboard.press('Space');
    assert.ok(await scheduleToggle.evaluate(node => document.activeElement === node), 'schedule toggle lost its focus');
    assert.equal((await scrollState(page)).inspector, schedulePosition.inspector);

    const centerPane = page.locator(middle);
    await centerPane.evaluate(node => { node.scrollTop = 0; });
    await centerPane.focus();
    const beforeCenterEnd = await scrollState(page);
    await page.keyboard.press('End');
    await page.waitForFunction(() => {
      const pane = document.querySelector('.director-editor-main');
      return Math.abs(pane.scrollHeight - pane.clientHeight - pane.scrollTop) < 0.5;
    }, undefined, {timeout: 2000});
    const beforeLayerWheel = await scrollState(page);
    assert.equal(beforeLayerWheel.page, beforeCenterEnd.page, 'keyboard End scrolled the page around the center pane');
    const layerVisible = await page.locator('#director-layer-strip').evaluate(node => {
      const surface = node.closest('.director-editor-main').getBoundingClientRect();
      const box = node.getBoundingClientRect();
      return {visible: box.top >= surface.top && box.bottom <= surface.bottom,
        surface: {top: Math.round(surface.top), bottom: Math.round(surface.bottom)},
        layers: {top: Math.round(box.top), bottom: Math.round(box.bottom)}};
    });
    assert.ok(layerVisible.visible, 'keyboard End should expose the horizontal layer bar inside its own pane: ' + JSON.stringify(layerVisible));
    const afterLayerWheel = await wheel(page, '#director-layer-strip', 700, 0);
    assert.ok(afterLayerWheel.layers > beforeLayerWheel.layers, 'horizontal layer strip did not scroll: ' +
      JSON.stringify({beforeLayerWheel, afterLayerWheel, layerVisible}));
    assert.deepEqual(afterLayerWheel, {...beforeLayerWheel, layers: afterLayerWheel.layers});
    const marker = page.locator('.director-track-keyframe').first();
    await page.locator(inspector).evaluate(node => { node.scrollTop = 0; });
    await marker.focus();
    const beforeKeyframe = await scrollState(page);
    await page.keyboard.press('Enter');
    assert.ok(await marker.evaluate(node => document.activeElement === node), 'keyframe did not resume keyboard focus');
    const afterKeyframe = await scrollState(page);
    assert.equal(afterKeyframe.inspector, beforeKeyframe.inspector, 'keyframe selection moved the property scroll');
    await button(page, '查看关键帧属性').click();
    assert.ok(await page.getByRole('heading', {name:'动画时间线', exact:true}).evaluate(node => document.activeElement === node));
    assert.equal((await scrollState(page)).page, beforeKeyframe.page);

    await button(page, '运行调度 ↓').click();
    await page.locator('.director-events summary').click();
    const history = page.locator('.director-events ol');
    await history.focus();
    const beforeHistory = await scrollState(page);
    const historyScroll = await wheel(page, '.director-events ol', 0, 750);
    assert.ok(historyScroll.history > 0);
    assert.deepEqual(historyScroll, {...beforeHistory, history: historyScroll.history});
    current = {...current, state: 'waiting_keyframe', events: current.events.slice(1).concat(event({action: 'activate'}))};
    await waitFor(page, () => document.querySelector('#director-status').textContent === '等待关键帧');
    assert.ok(await history.evaluate(node => document.activeElement === node));
    assert.equal((await scrollState(page)).history, historyScroll.history);

    await button(page, '场景属性').click();
    await button(page, '删除场景').click();
    const dialog = page.getByRole('dialog');
    await dialog.waitFor();
    const beforeModal = await scrollState(page);
    await wheel(page, '.action-dialog', 0, 650);
    assert.deepEqual(await scrollState(page), beforeModal, 'dialog wheel scrolled the workspace behind it');
    await page.keyboard.press('Escape');
    assert.ok(await button(page, '删除场景').evaluate(node => document.activeElement === node));

    const responsive = [];
    let shortDesktopScroll;
    for (const [width, height] of [[1600, 1100], [1366, 649], [1366, 650], [1366, 660],
      [1160, 660], [1161, 660], [1092, 720], [768, 844], [320, 844]]) {
      await page.setViewportSize({width, height});
      await page.evaluate(() => window.scrollTo(0, 0));
      const layout = await page.evaluate(() => {
        const main = document.querySelector('.director-editor-main');
        const props = document.querySelector('.director-inspector');
        return {nested: getComputedStyle(main).overflowY === 'auto',
          propertiesBelow: props.getBoundingClientRect().top >= main.getBoundingClientRect().bottom,
          documentWidth: document.documentElement.scrollWidth};
      });
      assert.equal(layout.documentWidth, width);
      assert.equal(layout.nested, width >= 1161 && height >= 650);
      assert.equal(layout.propertiesBelow, !layout.nested);
      responsive.push({width, height, ...layout});
      if (!layout.nested && (width === 1366 || width === 1160)) {
        const before = await scrollState(page);
        const after = await wheel(page, middle, 42, 240);
        assert.ok(after.page > before.page, width + '×' + height + ' trapped a page scroll in the center');
        assert.equal(after.middle, 0);
        assert.equal(after.inspector, 0);
        await priority.scrollIntoViewIfNeeded();
        await priority.focus();
        const fieldValue = await priority.inputValue();
        const beforeField = await scrollState(page);
        const afterField = await wheel(page, inspector + ' input[data-field=priority]', 35, 140);
        assert.ok(afterField.page > beforeField.page, width + '×' + height + ' trapped a page scroll over a numeric field');
        assert.equal(await priority.inputValue(), fieldValue);
      }
      if (width === 1366 && height === 660) {
        for (const selector of [library, middle, inspector]) {
          await page.locator(selector).evaluate(node => { node.scrollTop = 0; });
        }
        await screenshot(page, 'director-desktop-short');
        const before = await scrollState(page);
        const center = await wheel(page, middle, 55, 270);
        assert.ok(center.middle > 0, 'short desktop center did not scroll diagonally');
        assert.deepEqual(center, {...before, middle: center.middle});
        const centerBoundary = await wheel(page, middle, 55, 18000);
        assert.ok(centerBoundary.middle > center.middle, 'short desktop middle could not reach the end');
        assert.deepEqual(await wheel(page, middle, 55, 350), centerBoundary,
          'short desktop middle wheel escaped at the bottom');
        const props = await wheel(page, inspector, 50, 270);
        assert.ok(props.inspector > 0, 'short desktop properties did not scroll diagonally');
        assert.deepEqual(props, {...centerBoundary, inspector: props.inspector});
        const propBoundary = await wheel(page, inspector, 45, 18000);
        assert.deepEqual(await wheel(page, inspector, 45, 350), propBoundary,
          'short desktop property wheel escaped at the bottom');
        const list = await wheel(page, library, 40, 250);
        assert.ok(list.library > 0, 'short desktop library did not scroll');
        assert.deepEqual(list, {...propBoundary, library: list.library});
        shortDesktopScroll = list;
      }
    }
    await open(mobile, true);
    await mobile.evaluate(() => window.scrollTo(0, 0));
    const headingBox = await mobile.locator('.director-library h2').boundingBox();
    const toolbarBox = await mobile.locator('.toolbar').boundingBox();
    const origin = {x: headingBox.x + headingBox.width / 2, y: headingBox.y + headingBox.height / 2};
    const distance = Math.min(240, origin.y - toolbarBox.height - 12);
    assert.ok(distance >= 90, 'the touch gesture must start below the toolbar');
    const touch = await mobile.context().newCDPSession(mobile);
    const touchStart = await scrollState(mobile);
    await touch.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [origin]});
    for (let step = 1; step <= 8; step++) {
      await touch.send('Input.dispatchTouchEvent', {type: 'touchMove',
        touchPoints: [{x: origin.x, y: origin.y - distance * step / 8}]});
      await mobile.waitForTimeout(20);
    }
    await touch.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: []});
    await touch.detach();
    await mobile.waitForFunction(() => scrollY > 0, undefined, {timeout: 3000}).catch(() => {
      throw new Error('touch gesture did not scroll the narrow viewport');
    });
    const touchEnd = await scrollState(mobile);
    assert.ok(touchEnd.page > touchStart.page);
    assert.equal(touchEnd.middle, 0);
    assert.equal(touchEnd.inspector, 0);
    const mobileModes = mobile.getByRole('radiogroup', {name: '场景触发方式'});
    await mobileModes.getByRole('radio', {name: '临时场景', exact: true}).tap();
    assert.ok(await mobile.locator('#director-ttl').isVisible());
    await mobileModes.getByRole('radio', {name: '常驻切换', exact: true}).tap();
    assert.ok(await mobile.locator('#director-ttl').isHidden());

    const rule = page.locator('#director-inspector details[data-appearance-scope="scene"]');
    if (!(await rule.evaluate(node => node.open))) await rule.locator('summary').first().click();
    await rule.getByLabel('触发方式').selectOption('live_duration');
    const ruleID = await rule.getByLabel('规则 ID').inputValue();
    current = {...current, appearances: [{id: ruleID, state: 'waiting', mode: 'live_duration',
      live_duration: {elapsed_seconds: 1, threshold_seconds: 10, remaining_seconds: 9, runs: 0}}],
      events: [...current.events, {id: ruleID, time: new Date().toISOString(), action: 'appearance', result: 'live_duration'}]};
    const clock = rule.locator('.appearance-live-status');
    await clock.getByText('9 秒', {exact: true}).waitFor({timeout: 5000});
    await page.evaluate(() => {
      window.__directorHistoryItems = [document.querySelector('.director-events ol li'),
        document.querySelector('.appearance-history ol li')];
    });
    current = {...current, appearances: [{...current.appearances[0], live_duration: {
      ...current.appearances[0].live_duration, elapsed_seconds: 2, remaining_seconds: 8}}]};
    await clock.getByText('8 秒', {exact: true}).waitFor({timeout: 5000});
    assert.ok(await page.evaluate(() => window.__directorHistoryItems.every(item => item?.isConnected)),
      'clock-only polling replaced event history items');
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
      await fs.mkdir(directory, {recursive: true});
      await clock.screenshot({path: path.join(directory, 'director-live-duration-status.png')});
    }
    assert.deepEqual(errors, []);
    return {initial, mid, propBoundary, scenes, numberWheel, afterLayerWheel, beforeKeyframe, afterKeyframe,
      historyScroll, responsive, shortDesktopScroll, touchPage: touchEnd.page, preservesHistoryDuringClockUpdates: true};
  } finally {
    await page.close();
    await mobile.close();
    config.filters[0].director_scenes = base;
    current = renderState;
  }
}

async function verifyTouchPositioning(browser) {
  const original = structuredClone(config);
  const originalRevision = revision;
  const originalSaved = saved;
  const originalCancelled = cancelledSnapshots;
  const measurements = [];
  const errors = [];
  const region = {type: 'crop', x: 320, y: 180, width: 640, height: 360};

  async function touch(page, cdp, type, ...touchPoints) {
    await cdp.send('Input.dispatchTouchEvent', {type, touchPoints});
    await page.evaluate(() => new Promise(requestAnimationFrame));
  }

  async function touchDrag(page, cdp, from, to) {
    await touch(page, cdp, 'touchStart', from);
    for (let index = 1; index <= 4; index++) {
      await touch(page, cdp, 'touchMove', {
        id: from.id ?? 0,
        x: from.x + (to.x - from.x) * index / 4, y: from.y + (to.y - from.y) * index / 4
      });
    }
    await touch(page, cdp, 'touchEnd');
  }

  async function canvasBox(canvas) {
    await canvas.evaluate(node => node.scrollIntoView({block: 'center', behavior: 'instant'}));
    return canvas.evaluate(node => {
      const rect = node.getBoundingClientRect();
      const toolbar = document.querySelector('.toolbar').getBoundingClientRect();
      return {x: rect.left, y: rect.top, width: rect.width, height: rect.height,
        mediaWidth: Number(node.dataset.x), mediaHeight: Number(node.dataset.y),
        scroll: scrollY, toolbarBottom: toolbar.bottom};
    });
  }

  async function readRegion(inspector) {
    const axes = ['x', 'y', 'width', 'height'];
    const values = await Promise.all(axes.map(async axis => Number(await inspector.locator('[data-field=' + axis + ']').inputValue())));
    return Object.fromEntries(axes.map((axis, index) => [axis, values[index]]));
  }

  async function saveDraft(page, label) {
    const saveButton = page.locator('#save');
    await saveButton.focus();
    assert.ok(await saveButton.evaluate(node => {
      const rect = node.getBoundingClientRect();
      return document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2) === node;
    }), label + ' sticky save action is occluded');
    await page.keyboard.press('Enter');
    await waitFor(page, () => document.querySelector('#edit-state').className !== 'pending').catch(async () => {
      const invalid = await page.locator('#page :invalid').evaluateAll(nodes => nodes.map(node => node.dataset.field));
      throw new Error(label + ' save did not complete: ' + await page.locator('#notice').textContent() +
        JSON.stringify({invalid, errors}));
    });
  }

  function assertFullMask(layer, label) {
    assert.deepEqual(layer, {type: 'mask', full_frame: true}, label + ' full-frame mask saved with region geometry');
  }

  function touchPoint(box, x, y) {
    return {x: box.x + x * box.width / box.mediaWidth, y: box.y + y * box.height / box.mediaHeight};
  }

  async function verifyCanvas(page, canvas, cdp, inspector, label) {
    const initial = await readRegion(inspector);
    const box = await canvasBox(canvas);
    assert.ok(box.width >= 200 && box.y >= box.toolbarBottom, label + ' canvas covered: ' + JSON.stringify(box));
    const start = touchPoint(box, initial.x + initial.width / 2, initial.y + initial.height / 2);
    const end = touchPoint(box, initial.x + initial.width / 2 + 226, initial.y + initial.height / 2 + 112);
    assert.ok(await canvas.evaluate((node, point) => document.elementFromPoint(point.x, point.y) === node, start),
      label + ' cannot touch the center of the crop');
    const editState = await page.locator('#edit-state').getAttribute('class');
    await touch(page, cdp, 'touchStart', start);
    await touch(page, cdp, 'touchMove', end);
    await touch(page, cdp, 'touchCancel');
    assert.deepEqual(await readRegion(inspector), initial, label + ' cancelled move changed crop');
    assert.equal(await page.locator('#edit-state').getAttribute('class'), editState, label + ' cancelled move marked draft dirty');
    assert.ok(await button(page, '撤销').isDisabled(), label + ' cancelled move created history');
    await touchDrag(page, cdp, start, end);
    assert.ok(await canvas.evaluate(node => document.activeElement === node), label + ' canvas lost focus on commit');
    const moved = await readRegion(inspector);
    assert.deepEqual({width: moved.width, height: moved.height}, {width: initial.width, height: initial.height}, label + ' moving resized the crop');
    assert.ok(Math.abs(moved.x - initial.x - 226) <= 6 && Math.abs(moved.y - initial.y - 112) <= 6,
      label + ' touch move missed the expected media position: ' + JSON.stringify({box, initial, moved}));
    const updatedBox = await canvasBox(canvas);
    const corner = touchPoint(updatedBox, moved.x + moved.width, moved.y + moved.height);
    const enlarged = touchPoint(updatedBox, moved.x + moved.width + 166, moved.y + moved.height + 92);
    await touchDrag(page, cdp, corner, enlarged);
    const resized = await readRegion(inspector);
    assert.equal(resized.x, moved.x, label + ' resize moved crop X');
    assert.equal(resized.y, moved.y, label + ' resize moved crop Y');
    assert.ok(Math.abs(resized.width - moved.width - 166) <= 6 && Math.abs(resized.height - moved.height - 92) <= 6,
      label + ' resize missed the expected size: ' + JSON.stringify({moved, resized}));
    assert.ok(Object.values(resized).every(value => value % 2 === 0), label + ' crop lost even alignment');

    await canvas.focus();
    assert.ok(await canvas.evaluate(node => document.activeElement === node), label + ' canvas lost keyboard focus');
    await page.keyboard.press('ArrowRight');
    await page.keyboard.press('Alt+ArrowDown');
    const keyboard = await readRegion(inspector);
    assert.deepEqual(keyboard, {...resized, x: resized.x + 2, height: resized.height + 2}, label + ' keyboard position/resize');

    await button(page, '撤销').tap();
    await button(page, '撤销').tap();
    assert.deepEqual(await readRegion(inspector), resized, label + ' keyboard steps each create one undo entry');
    await button(page, '撤销').tap();
    assert.deepEqual(await readRegion(inspector), moved, label + ' one undo should revert the whole resize gesture');
    const capture = canvas.locator('..').getByRole('button', {name: '抓取原画定位', exact: true});
    assert.ok(await capture.isVisible(), label + ' could not position crop against a raw capture before adding a mask');
    return {moved, resized};
  }

  try {
    for (const width of [390, 320]) {
      for (const surface of ['director', 'filters']) {
        config.filters = structuredClone(original.filters);
        const template = config.filters[0];
        if (surface === 'director') template.director_scenes = [{id: 'touch', name: '触屏编排', audio: 'camera', layers: [{...region}]}];
        else {
          delete template.director_scenes;
          template.layers = [{...region}];
        }
        const page = await browser.newPage({viewport: {width, height: 844}, isMobile: true, hasTouch: true});
        const cdp = await page.context().newCDPSession(page);
        const label = width + ' px / ' + surface;
        const inspector = page.locator(surface === 'director' ? '.director-inspector-body' : '.filter-inspector');
        page.on('pageerror', error => errors.push(error.message));
        try {
          await page.goto('http://127.0.0.1:' + server.address().port + '/');
          await page.locator('#code').fill(code);
          await button(page, '登录').tap();
          await page.locator('#nav-toggle').tap();
          await page.locator('#' + surface).tap();
          if (surface === 'director') {
            await button(page, '定位画布').tap();
            await button(page, '图层属性').tap();
          } else {
            await page.locator('.filter-positioning > summary').tap();
          }
          const canvas = page.locator(surface === 'director' ? '.director-position canvas' : '.filter-positioning canvas');
          const values = await verifyCanvas(page, canvas, cdp, inspector, label);
          const capture = canvas.locator('..').getByRole('button', {name: '抓取原画定位', exact: true});
          holdSnapshot = true;
          await capture.tap();
          for (let index = 0; snapshotReaders === 0 && index < 50; index++) await new Promise(resolve => setTimeout(resolve, 20));
          assert.equal(snapshotReaders, 1, label + ' did not start the positioning snapshot');
          if (surface === 'director') {
            await button(page, '向导').tap();
            await page.locator('[data-wizard-layer=mask]').tap();
          } else {
            await page.getByLabel('新图层类型', {exact: true}).selectOption('mask');
            await button(page, '添加图层').tap();
          }
          assert.ok(await capture.isHidden(), label + ' exposed raw capture after adding a mask');
          for (let index = 0; snapshotReaders > 0 && index < 50; index++) await new Promise(resolve => setTimeout(resolve, 20));
          assert.equal(snapshotReaders, 0, label + ' left a raw capture request open after adding a mask');
          holdSnapshot = false;
          if (surface === 'director') {
            const fullFrame = page.getByRole('switch', {name: '全画幅遮罩（整幅输出为黑色）', exact: true});
            assert.ok(await fullFrame.isChecked(), label + ' mask wizard did not start at full-frame');
            assert.equal(await inspector.locator('[data-field=x]').count(), 0);
            const box = await canvasBox(canvas);
            const corners = await canvas.evaluate(node => {
              const context = node.getContext('2d');
              return [[.2, .2], [.8, .8]].map(([x, y]) => [...context.getImageData(Math.floor(x * node.width), Math.floor(y * node.height), 1, 1).data]);
            });
            assert.deepEqual(corners, [[0, 0, 0, 255], [0, 0, 0, 255]], label + ' full-frame positioning mask did not cover the frame');
            await touchDrag(page, cdp, touchPoint(box, 200, 100), touchPoint(box, 500, 350));
            assert.match(await canvas.locator('..').locator('.description').innerText(), /不能拖动/);
            assert.ok(await fullFrame.isChecked());
            await saveDraft(page, label);
            assertFullMask(config.filters[0].director_scenes[0].layers[1], label + ' new');
            await fullFrame.uncheck();
          }
          assert.ok(await capture.isHidden(), label + ' exposed raw capture during region positioning');
          // Move the mask ahead of the crop. At full HD the default region is smaller
          // than a 36 px touch target, so its center must not activate the resize handle.
          await button(inspector, surface === 'director' ? '前移' : '上移').tap();
          const maskBefore = await readRegion(inspector);
          const box = await canvasBox(canvas);
          assert.deepEqual([box.mediaWidth, box.mediaHeight], [1920, 1080]);
          assert.ok(maskBefore.width * box.width / box.mediaWidth < 36);
          const image = await canvas.evaluate(node => [...node.getContext('2d').getImageData(18, 18, 1, 1).data]);
          assert.deepEqual(image, [0, 0, 0, 255], label + ' mask overlay pixel is not opaque black');
          assert.deepEqual({width: maskBefore.width, height: maskBefore.height}, {width: 160, height: 96});
          const center = (dx, dy) => ({...touchPoint(box, maskBefore.x + 80 + dx, maskBefore.y + 48 + dy), id: 1});
          const other = {...touchPoint(box, 520, 300), id: 2};
          const start = center(0, 0);
          await touch(page, cdp, 'touchStart', start);
          assert.ok(await canvas.evaluate(node => document.activeElement === node), label + ' canvas lacks touch focus');
          await touch(page, cdp, 'touchStart', start, other);
          await touch(page, cdp, 'touchEnd', other);
          await touch(page, cdp, 'touchMove', center(120, 72));
          const displaced = await readRegion(inspector);
          assert.ok(Math.abs(displaced.x - maskBefore.x - 120) <= 6 && Math.abs(displaced.y - maskBefore.y - 72) <= 6,
            label + ' default mask did not move after releasing the second finger: ' + JSON.stringify({maskBefore, displaced}));
          assert.deepEqual({width: displaced.width, height: displaced.height}, {width: 160, height: 96}, label + ' mask center resized');
          await touch(page, cdp, 'touchCancel');
          assert.deepEqual(await readRegion(inspector), maskBefore, label + ' cancel changed the mask draft');

          await touchDrag(page, cdp, start, center(120, 72));
          assert.deepEqual(await readRegion(inspector), displaced, label + ' primary drag did not commit');
          await button(page, '撤销').tap();
          assert.deepEqual(await readRegion(inspector), maskBefore, label + ' one undo did not restore the mask');
          const cancelBox = await canvasBox(canvas);
          await touch(page, cdp, 'touchStart', touchPoint(cancelBox, maskBefore.width, maskBefore.height));
          await touch(page, cdp, 'touchMove', touchPoint(cancelBox, 400, 236));
          assert.ok((await readRegion(inspector)).width > maskBefore.width, label + ' mask did not start resizing');
          await touch(page, cdp, 'touchCancel');
          assert.deepEqual(await readRegion(inspector), maskBefore, label + ' cancel committed a mask resize');
          assert.ok(await button(page, '重做').isEnabled(), label + ' cancel cleared redo history');
          await button(inspector, surface === 'director' ? '后移' : '下移').tap();
          const resizedBox = await canvasBox(canvas);
          const origin = touchPoint(resizedBox, maskBefore.x + maskBefore.width, maskBefore.y + maskBefore.height);
          await touchDrag(page, cdp, origin, touchPoint(resizedBox, maskBefore.x + maskBefore.width + 240, maskBefore.y + maskBefore.height + 140));
          const mask = await readRegion(inspector);
          assert.ok(Math.abs(mask.width - maskBefore.width - 240) <= 8 && Math.abs(mask.height - maskBefore.height - 140) <= 8,
            label + ' could not resize privacy mask: ' + JSON.stringify({maskBefore, mask}));
          assert.equal(mask.x, maskBefore.x);
          assert.equal(mask.y, maskBefore.y);
          const field = inspector.locator('[data-field=height]');
          await field.focus();
          const focus = await field.evaluate(node => {
            const rect = node.getBoundingClientRect();
            const toolbar = document.querySelector('.toolbar').getBoundingClientRect();
            const center = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
            return {active: document.activeElement === node, hit: center === node, top: Math.round(rect.top),
              toolbar: Math.round(toolbar.bottom), height: Math.round(window.visualViewport.height),
              bottom: Math.round(rect.bottom), documentWidth: document.documentElement.scrollWidth};
          });
          assert.ok(focus.active && focus.hit && focus.top >= focus.toolbar && focus.bottom <= focus.height && focus.documentWidth === width,
            label + ' focused mask field is occluded: ' + JSON.stringify(focus));
          await saveDraft(page, label);
          const savedLayers = surface === 'director' ? config.filters[0].director_scenes[0].layers : config.filters[0].layers;
          assert.deepEqual(savedLayers[0], {type: 'crop', ...values.moved}, label + ' saved crop geometry');
          const savedMask = savedLayers[1];
          assert.equal(savedMask.type, 'mask');
          assert.ok(!savedMask.full_frame);
          assert.deepEqual({x: savedMask.x || 0, y: savedMask.y || 0, width: savedMask.width, height: savedMask.height}, mask,
            label + ' saved mask geometry');
          if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
            const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
            await fs.mkdir(directory, {recursive: true});
            await canvasBox(canvas);
            await page.screenshot({path: path.join(directory, surface + '-touch-' + width + '.png')});
          }
          const fullFrameLabel = surface === 'director' ? '全画幅遮罩（整幅输出为黑色）' : '遮挡整帧（黑屏）';
          await page.getByRole('switch', {name: fullFrameLabel, exact: true}).check();
          await saveDraft(page, label);
          const updatedLayers = surface === 'director' ? config.filters[0].director_scenes[0].layers : config.filters[0].layers;
          assertFullMask(updatedLayers[1], label + ' re-enabled');
          measurements.push({width, surface, ...values, mask, focus});
        } finally {
          holdSnapshot = false;
          await cdp.detach();
          await page.close();
        }
      }
    }
    assert.deepEqual(errors, []);
    return measurements;
  } finally {
    config.filters = original.filters;
    config.sources = original.sources;
    revision = originalRevision;
    saved = originalSaved;
    cancelledSnapshots = originalCancelled;
  }
}

async function verifyLiveOutputForm(browser) {
  const prior = {sources: config.sources, filters: config.filters, current, revision, saved, commands: commands.length};
  const filter = 'camera-view';
  const longID = 'uplink-' + 'x'.repeat(121);
  const ruleID = 'guard-timer';
  const selected = {protocol: 'rtsp_publish', id: 'main-push'};
  const applied = {protocol: 'gb28181', id: 'local'};
  const errors = [];
  const page = await browser.newPage({viewport: {width: 1366, height: 900}});
  page.setDefaultTimeout(6000);
  page.on('pageerror', error => errors.push(error.message));
  const rule = page.locator('#director-inspector details[data-appearance-scope=scene]');
  const select = rule.getByLabel('计时输出');
  const field = rule.locator('.appearance-live-output');
  const status = rule.locator('.appearance-live-status');
  const savedRule = () => config.filters[0].director_scenes[0].appearance.live_duration;
  const open = async () => {
    await page.goto('http://127.0.0.1:' + server.address().port + '/');
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await button(page, '场景编排').click();
    await button(page, '场景属性').click();
    await select.waitFor();
  };
  const apply = async () => {
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用');
  };
  try {
    phase = '直播计时输出候选与运行状态';
    config.sources = [{id: 'camera-1',
      targets: [{id: 'local', filter}, {id: 'catalog', virtual_channels: ['detail']}, {id: 'disabled', disabled: true, filter}],
      rtsp_outputs: [{path: 'camera', filter}, {publish_url: 'rtsp://example.invalid/primary', id: selected.id, filter},
        {publish_url: 'rtsp://example.invalid/anonymous', filter}],
      srt_outputs: [{url: 'srt://example.invalid:8800', id: 'relay', filter}],
      whip_outputs: [{url: 'https://example.invalid/primary', id: longID, filter},
        {url: 'https://example.invalid/unassigned', id: 'unassigned'}],
      virtual_channels: [{id: 'detail', channel_id: 'crop', x: 0, y: 0, width: 320, height: 180, filter,
        targets: [{id: 'virtual-gb', server: '127.0.0.1:15060', server_id: 'registrar', domain: 'local',
          device_id: 'detail-device', _stored: ['username', 'password']}],
        rtsp_outputs: [{path: '/detail/crop'}, {publish_url: 'rtsp://example.invalid/detail', id: 'detail-push'}]}]
    }];
    config.filters = structuredClone(config.filters);
    config.filters[0].director_scenes[0].appearance = {id: ruleID, mode: 'live_duration',
      duration_seconds: 10, live_duration: {after_seconds: 90}};
    current = {...current, appearances: [{id: ruleID, state: 'waiting', mode: 'live_duration', today_runs: 0,
      live_duration: {output: applied, targets: [applied], elapsed_seconds: 1, threshold_seconds: 90,
        remaining_seconds: 89, runs: 0}}]};
    await open();
    assert.equal(await select.inputValue(), '', 'legacy rules should count the union of all outputs');
    const values = await select.locator('option').evaluateAll(options => options.map(option => option.value));
    assert.deepEqual(values.sort(), ['', 'gb28181:local', 'rtsp:/camera', 'rtsp_publish:main-push', 'srt:relay',
      'whip:' + longID, 'gb28181:virtual-gb', 'rtsp:/detail/crop', 'rtsp_publish:detail-push', 'gb28181:catalog'].sort());
    assert.doesNotMatch(await field.textContent(), /example[.]invalid|anonymous|unassigned|disabled/);
    await status.getByText('仅 GB28181 · local', {exact: true}).waitFor();
    await status.getByText('GB28181 · local', {exact: true}).waitFor();
    await status.getByText('camera-1 · 主分支', {exact: true}).waitFor();

    phase = '同模板跨来源与多虚拟通道的独立计时范围';
    config.sources[0].targets[1].virtual_channels.push('wide');
    config.sources[0].virtual_channels.push({id:'wide', channel_id:'all', filter, width:320, height:180});
    config.sources.push({id:'other', targets:[{id:'catalog', filter}], rtsp_outputs:[{path:'/other', filter}]});
    await open();
    await select.selectOption('gb28181:catalog');
    assert.match(await select.locator('option:checked').textContent(), /3 条分支/);
    assert.match(await field.locator('small').textContent(), /camera-1#detail、camera-1#wide、other.*分别计时/);
    assert.equal(await select.locator('option[value="rtsp:/other"]').count(), 1);
    assert.equal(await page.evaluate(() => validateLiveOutputDraft()), '');
    await page.evaluate(() => config.sources[0].virtual_channels[1].targets = [{id:'catalog', disabled:true}]);
    await button(page, '保存并应用').click();
    await page.getByText(/camera-1#wide.*多个 GB28181 输出.*catalog/).waitFor();
    config.sources.pop();
    config.sources[0].virtual_channels.pop();
    config.sources[0].targets[1].virtual_channels.pop();
    await open();

    phase = '直播计时输出窄屏长 ID 与键盘操作';
    await select.focus();
    await select.selectOption('whip:' + longID);
    assert.ok(await select.evaluate(node => document.activeElement === node));
    assert.ok((await field.locator('small').textContent()).includes(longID));
    for (const width of [1366, 390, 320]) {
      await page.setViewportSize({width, height: 900});
      await select.scrollIntoViewIfNeeded();
      assert.ok(await field.evaluate(node => {
        const box = node.getBoundingClientRect();
        return box.left >= 0 && box.right <= innerWidth + 1 && node.scrollWidth <= node.clientWidth + 1 &&
          document.documentElement.scrollWidth <= innerWidth + 1;
      }), 'timing selector overflow at width ' + width);
      const directory = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
      if (directory) {
        await fs.mkdir(directory, {recursive: true});
        await page.screenshot({path: path.join(directory, 'live-output-' + width + '.png')});
      }
    }
    await page.setViewportSize({width: 1366, height: 900});
    phase = '更改分配后保留指定输出，模拟、保存应用并回读';
    await select.selectOption('rtsp_publish:main-push');
    await page.locator('#director-assignments summary').click();
    const assignment = page.locator('#director-assignments').getByLabel(/main-push/);
    await assignment.focus();
    await assignment.selectOption('');
    assert.ok(await assignment.evaluate(node => document.activeElement === node));
    assert.match(await select.locator('option:checked').textContent(), /未绑定.*main-push/);
    await assignment.selectOption(filter);
    assert.doesNotMatch(await select.locator('option:checked').textContent(), /未绑定/);
    await rule.getByText('模拟触发', {exact: true}).click();
    await rule.getByLabel('本轮有效秒数').fill('80');
    const simulation = page.waitForRequest(request => request.url().endsWith('/api/appearance/simulate'));
    await button(rule, '计算规则').click();
    assert.deepEqual((await simulation).postDataJSON().rule.live_duration.output, selected);
    await rule.getByText(/还需有效直播 10 秒/).waitFor();
    await apply();
    assert.deepEqual(savedRule().output, selected);
    await open();
    assert.equal(await select.inputValue(), 'rtsp_publish:main-push');
    await status.getByText('仅 GB28181 · local', {exact: true}).waitFor();
    await button(page, '调度监控').click();
    const facts = page.locator('.schedule-facts');
    await facts.getByText('仅 GB28181 · local', {exact: true}).waitFor();
    await facts.getByText('GB28181 · local', {exact: true}).waitFor();
    assert.match(await facts.textContent(), /影响输出.*main-push/);
    assert.doesNotMatch(await facts.textContent(), /example[.]invalid/);
    await button(page, '场景编排').click();
    await button(page, '场景属性').click();
    await select.selectOption('');
    await apply();
    assert.equal(Object.hasOwn(savedRule(), 'output'), false);

    phase = '滤镜模板内调整输出分配';
    await button(page, '滤镜模板').click();
    const template = page.locator('details[data-appearance-scope=template]');
    await template.locator('summary').first().click();
    await template.getByLabel('触发方式').selectOption('live_duration');
    const templateOutput = template.getByLabel('计时输出');
    await templateOutput.selectOption('srt:relay');
    const relay = page.locator('.filter-assignments').getByLabel(/relay/);
    await relay.selectOption('');
    assert.match(await templateOutput.locator('option:checked').textContent(), /未绑定.*relay/);
    await relay.selectOption(filter);
    assert.doesNotMatch(await templateOutput.locator('option:checked').textContent(), /未绑定/);

    phase = '主动输出 ID 编辑、格式限制与清除';
    await page.locator('#sources button').first().click();
    for (const [protocol, count, id] of [['RTSP', 3, 'main-push'], ['WHIP', 2, longID], ['SRT', 1, 'relay']]) {
      await button(page, protocol + ' 输出 (' + count + ')').click();
      const selector = page.getByLabel('选择 ' + protocol + ' 输出');
      const input = page.getByLabel(/输出 ID（可选）/);
      if (protocol === 'RTSP') {
        assert.equal(await input.count(), 0);
        await selector.selectOption('1');
      }
      assert.equal(await input.inputValue(), id);
      assert.equal(await input.getAttribute('maxlength'), '128');
      for (const bad of ['..', 'x/y']) {
        await input.fill(bad);
        assert.equal(await input.evaluate(node => node.validity.patternMismatch), true);
      }
      await input.fill('relay_1.test-2');
      assert.equal(await input.evaluate(node => node.validity.valid), true);
      assert.match(await selector.locator('option:checked').textContent(), /relay_1[.]test-2/);
      await input.fill(protocol === 'SRT' ? '' : id);
    }
    await button(page, '虚拟通道 (1)').click();
    const virtual = page.locator('.virtual-output [data-field=id]');
    assert.equal(await virtual.inputValue(), 'detail-push');
    await virtual.fill('main-push');
    await page.locator('#save').click();
    await page.getByText(/RTSP 发布输出 ID.*main-push.*重复.*camera-1#detail/).waitFor();
    await virtual.fill('detail-new');
    assert.deepEqual(await page.locator('#page input:invalid').evaluateAll(nodes => nodes.map(node => node.dataset.field)), []);
    await page.locator('#save').click();
    await waitFor(page, () => document.querySelector('#edit-state')?.textContent === '已保存 · 待应用');
    assert.equal(Object.hasOwn(config.sources[0].srt_outputs[0], 'id'), false);
    assert.equal(config.sources[0].virtual_channels[0].rtsp_outputs[1].id, 'detail-new');
    assert.deepEqual(config.filters[0].appearance.live_duration.output, {protocol: 'srt', id: 'relay'});

    phase = '频道向导跨来源校验发布 ID';
    await page.locator('#add-source').click();
    await page.locator('dialog.source-types [data-kind=test]').click();
    const wizard = page.locator('dialog.channel-wizard');
    await wizard.locator('[data-field=id]').fill('trial-channel');
    await button(wizard, '配置输出').click();
    const card = wizard.locator('.channel-wizard-outputs .panel:visible');
    await card.locator('[data-field=username]').fill('$' + '{TEST_USER}');
    await card.locator('[data-field=password]').fill('$' + '{TEST_PASSWORD}');
    for (const type of ['push', 'srt', 'whip']) {
      await wizard.getByLabel('新增输出类型').selectOption(type);
      await button(wizard, '添加输出').click();
      await card.locator('[data-field=publish_url], [data-field=url]').fill('$' + '{TEST_PUBLISH_URL}');
      await card.locator('[data-field=id]').fill('detail-new');
    }
    await button(wizard, '检查与应用').click();
    await wizard.getByRole('status').filter({hasText: '此协议的输出 ID 已存在'}).waitFor();
    assert.equal(await wizard.locator('[aria-invalid=true]').getAttribute('data-field'), 'id');
    await card.locator('[data-field=id]').fill('new-route');
    await button(wizard, '检查与应用').click();
    await button(wizard, '预检').click();
    await wizard.getByRole('status').filter({hasText: '预检通过'}).waitFor();
    await button(wizard, '保存并应用').click();
    await wizard.waitFor({state: 'detached'});
    const channel = config.sources[1];
    assert.equal(channel.rtsp_outputs[1].id, 'new-route');
    assert.equal(channel.srt_outputs[0].id, 'detail-new');
    assert.equal(channel.whip_outputs[0].id, 'detail-new');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
    config.sources = prior.sources;
    config.filters = prior.filters;
    current = prior.current;
    revision = prior.revision;
    saved = prior.saved;
    commands.length = prior.commands;
  }
}

async function smoke() {
  let browser;
  const fixtureDirectory = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-director-video-'));
  const errors = [];
  const touchOnly = process.env.STREAMBRIDGE_TOUCH_POSITIONING_ONLY === '1';
  try {
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    browser = await chromium.launch({headless: true,
      ...(process.env.STREAMBRIDGE_TEST_BROWSER ? {executablePath: process.env.STREAMBRIDGE_TEST_BROWSER} : {})});
    if (process.env.STREAMBRIDGE_PREVIEW_CONTROLS_ONLY === '1') {
      const fixture = await browser.newPage();
      await preparePreviewFrames(fixture);
      await fixture.close();
      const previews = await verifyEditorPreviews(browser);
      console.log(JSON.stringify({passed:true, scope:'editor controls, local fake APIs and MJPEG', previews}));
      return;
    }
    let timelineEditing;
    if (!touchOnly && process.env.STREAMBRIDGE_LIVE_OUTPUT_ONLY !== '1') {
      timelineEditing = await verifyTimelineEditing(browser);
      if (process.env.STREAMBRIDGE_TIMELINE_ONLY === '1') {
        console.log(JSON.stringify({passed:true, scope:'local timeline editing without media', timelineEditing}));
        return;
      }
    }
    if (!touchOnly) {
      await verifyLiveOutputForm(browser);
      if (process.env.STREAMBRIDGE_LIVE_OUTPUT_ONLY === '1') {
        console.log(JSON.stringify({passed: true, scope: 'live output form, local fake APIs', widths: [1366, 390, 320]}));
        return;
      }
    }
    phase = '手机触摸定位、隐私遮罩与焦点遮挡';
    const touchPositioning = await verifyTouchPositioning(browser);
    if (touchOnly) {
      console.log(JSON.stringify({passed: true, scope: 'touch positioning, local fake APIs', touchPositioning}));
      return;
    }
    phase = '生成本机视频素材';
    const fixturePath = path.join(fixtureDirectory, 'test.mp4');
    const encoded = spawnSync(process.env.STREAMBRIDGE_TEST_FFMPEG || 'ffmpeg', [
      '-nostdin', '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', 'testsrc2=size=320x240:rate=10',
      '-t', '2', '-an', '-threads', '1', '-c:v', 'libx264', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p',
      '-movflags', '+faststart', '-y', fixturePath
    ], {encoding: 'utf8', timeout: 15000});
    assert.equal(encoded.status, 0, 'could not generate local H.264 MP4 browser fixture');
    videoFixture = await fs.readFile(fixturePath);
    assert.ok(videoFixture.length > 0 && videoFixture.length < 8 * 1048576);
    const page = await browser.newPage({viewport: {width: 1600, height: 1100}});
    page.on('pageerror', error => errors.push(error.message));
    await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
    await page.goto('http://127.0.0.1:' + server.address().port + '/');
    await preparePreviewFrames(page);
    const editorPreviews = await verifyEditorPreviews(browser);

    phase = '实时控制台、滤镜与场景编排布局';
    const consoleLayouts = await verifyConsoleControls(browser);
    const consoleConnections = previewOpened;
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

    phase = '四种调度卡片的响应式、主题、缩放与键盘';
    const modeLayouts = [];
    for (const width of [1600, 1366, 1161, 1160, 768, 390, 360, 320]) {
      await page.setViewportSize({width, height: width === 1600 ? 1100 : 844});
      for (const theme of ['light', 'dark']) {
        if (await page.locator('#theme').getAttribute('aria-pressed') !== String(theme === 'dark')) await page.locator('#theme').click();
        const name = width + '-' + theme;
        await checkDirectorModes(page, name);
        modeLayouts.push(name);
      }
    }
    await page.setViewportSize({width: 1600, height: 1100});
    // CSS zoom exercises scaled reflow without changing device pixel density.
    try {
      for (const zoom of [125, 150, 200]) {
        await page.evaluate(value => { document.body.style.zoom = value + '%'; }, zoom);
        await checkDirectorModes(page, 'zoom-' + zoom + '-dark');
        modeLayouts.push('zoom-' + zoom + '-dark');
      }
    } finally {
      await page.evaluate(() => { document.body.style.zoom = ''; });
    }
    await page.locator('#theme').click();
    const radios = page.getByRole('radiogroup', {name: '场景触发方式'}).getByRole('radio');
    await radios.first().press('ArrowRight');
    assert.equal(await radios.nth(1).getAttribute('aria-checked'), 'true');
    assert.ok(await radios.nth(1).evaluate(node => node === document.activeElement));
    await page.keyboard.press('End');
    assert.equal(await radios.last().getAttribute('aria-checked'), 'true');
    await page.keyboard.press('ArrowDown');
    assert.equal(await radios.first().getAttribute('aria-checked'), 'true');
    await page.keyboard.press('Space');
    assert.equal(await radios.first().getAttribute('aria-checked'), 'true');

    phase = '四种触发、取消、续期、倒计时与事件';
    const duration = page.locator('#director-ttl');
    for (const [index, mode] of ['set', 'insert', 'overlay', 'fault'].entries()) {
      await radios.nth(index).click();
      if (mode === 'insert') {
        await duration.fill('0');
        const triggerCount = commands.filter(item => item.action === 'trigger').length;
        await page.locator('#director-trigger').click();
        assert.equal(await duration.evaluate(node => node.validity.rangeUnderflow), true);
        assert.equal(commands.filter(item => item.action === 'trigger').length, triggerCount);
        await duration.fill('12');
      }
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
      const sent = commands.findLast(item => item.action === 'trigger');
      assert.equal(sent.mode, mode);
      assert.equal(sent.ttl_seconds, mode === 'set' ? undefined : 12);
      if (mode !== 'set') {
        assert.match(await page.locator('.director-active-list').innerText(), /剩余 \d+ 秒/);
        if (mode === 'insert') {
          await radios.first().click();
          assert.ok(await duration.isHidden());
        }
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
    assert.equal(await page.locator('.director-wizard-templates [data-wizard-layer]').count(), 8);
    await page.locator('[data-wizard-layer="resize"]').click();
    assert.equal(await page.locator('#director-inspector [data-field=width]').inputValue(), '1280');
    await button(page, '撤销').click();
    await page.locator('.director-wizard-templates [data-wizard-layer="clock"]').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 3);
    assert.equal(await page.locator('#director-inspector h3').innerText(), '本地时间');
    assert.match(await page.locator('#director-inspector .director-wizard-hint').innerText(), /网关本地时钟/);
    await button(page, '撤销').click();
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    phase = '向导数据组件、字体、关键帧与副本';
    await page.locator('[data-wizard-layer="widget"]').click();
    const widgetPanel = page.locator('#director-inspector');
    await widgetPanel.locator('[data-field="kind"]').selectOption('progress');
    await widgetPanel.locator('[data-field="variable"]').fill('business:level');
    await widgetPanel.locator('[data-field="title"]').fill('水位');
    for (const [axis, min, max, value] of [['width', '96', '640', '240'], ['height', '64', '360', '120']]) {
      const input = widgetPanel.locator('[data-field=' + axis + ']');
      assert.deepEqual(await input.evaluate(node => [node.min, node.max, node.step, node.value]), [min, max, '2', value]);
    }
    await widgetPanel.getByRole('combobox', {name: '受控素材'}).selectOption('panel.ttf');
    await button(page, '选用素材').click();
    await waitFor(page, () => document.querySelector('#director-inspector [data-field=font]')?.value === 'panel.ttf');
    await widgetPanel.getByRole('switch', {name: '启用关键帧', exact: true}).evaluate(node => {
      node.checked = true;
      node.dispatchEvent(new Event('change', {bubbles: true}));
    });
    const widgetLayer = await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.at(-1));
    assert.equal(widgetLayer.type, 'widget');
    assert.equal(widgetLayer.widget.kind, 'progress');
    assert.equal(widgetLayer.widget.variable, 'business:level');
    assert.equal(widgetLayer.widget.title, '水位');
    assert.equal(widgetLayer.font, 'panel.ttf');
    assert.equal(widgetLayer.keyframes.frames.length, 2);
    assert.ok(widgetLayer.keyframes.frames.every(frame => frame.opacity === 1 && frame.x >= 0 && frame.y >= 0));
    await button(page, '复制图层').click();
    await button(page, '粘贴图层').click();
    await widgetPanel.locator('[data-field="title"]').fill('备用水位');
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.slice(-2)
      .map(layer => layer.widget.title)), ['水位', '备用水位']);
    await screenshot(page, 'director-widget');
    for (let count = 3; count >= 2; count--) {
      await button(page, '删除图层').click();
      await acceptAction(page);
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), count);
    }
    phase = '场景二维码、固定内容、撤销和回读';
    await page.locator('[data-wizard-layer="widget"]').click();
    await widgetPanel.locator('[data-field="kind"]').selectOption('qr');
    assert.equal(await widgetPanel.getByRole('combobox', {name: '受控素材'}).count(), 0);
    await widgetPanel.locator('[data-field="text"]').fill('北门值守');
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.at(-1).widget),
      {kind: 'qr', text: '北门值守'});
    await widgetPanel.locator('[data-field="qr_source"]').selectOption('variable');
    await widgetPanel.locator('[data-field="variable"]').fill('business:public_code');
    assert.deepEqual(await page.evaluate(() => config.filters[0].director_scenes.find(item => item.id === 'night').layers.at(-1).widget),
      {kind: 'qr', variable: 'business:public_code'});
    await button(page, '撤销').click();
    await button(page, '撤销').click();
    assert.equal(await widgetPanel.locator('[data-field="text"]').inputValue(), '北门值守');
    await button(page, '删除图层').click();
    await acceptAction(page);
    assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 2);
    phase = '专家模式图层与隐私遮罩';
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
    const layerTypes = {text: '文字水印', clock: '本地时间', image: '图片水印', mask: '隐私遮罩', widget: '数据组件',
      box: '矩形标注', mosaic: '马赛克', blur: '区域模糊', eq: '色彩调整', rotate: '旋转',
      hflip: '水平镜像', vflip: '垂直镜像', crop: '裁剪', resize: '缩小画面', sharpen: '锐化', denoise: '降噪', dehaze: '去雾', video: '全屏视频插播'};
    for (const [type, name] of Object.entries(layerTypes)) {
      await page.locator('select[aria-label="编排场景新图层类型"]').selectOption(type);
      await button(page, '添加图层').click();
      assert.equal(await page.locator('#director-inspector h3').innerText(), name);
      assert.equal(await page.locator('#director-layer-strip [role=listitem]').count(), 4);
      if (type === 'video') {
        assert.equal(await page.locator('#director-inspector .director-asset-picker').count(), 1);
        assert.equal(await page.locator('#director-inspector [data-field="file"]').count(), 0,
          'the video layer should use one controlled asset selection instead of duplicating a raw filename editor');
        const picker = page.getByLabel('全屏插播视频素材');
        await picker.selectOption('test.mp4');
        await button(page, '检查并选择').click();
        await waitFor(page, () => document.querySelector('#director-layer-strip')?.innerText.includes('test.mp4'));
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
    assert.equal(previewOpened - consoleConnections, 1);
    assert.equal(previewReaders, 1);
    await screenshot(page, 'director-desktop-light');
    phase = '切主题与重选场景后的持续预览';
    await page.locator('#theme').click();
    await page.locator('#director-scene-list .director-scene').nth(3).click();
    assert.equal(previewOpened - consoleConnections, 1);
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
    assert.equal(previewOpened - consoleConnections, 1);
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

    phase = '长场景独立滚动、事件刷新与手机触控';
    const scroll = await verifyDirectorScroll(browser);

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
      saves: saved, editor_previews: editorPreviews, console_connections: consoleConnections - editorPreviews.connections,
      preview_connections: previewOpened - consoleConnections,
      preview_readers_after_navigation: previewReaders,
      timeline_editing: timelineEditing, console_layouts: consoleLayouts, schedule_mode_layouts: modeLayouts,
      mobile_layouts: mobileLayouts, scroll, touch_keyframe_drag: true,
      cancelled_raw_snapshots: cancelledSnapshots, touch_positioning: touchPositioning, page_errors: errors}, null, 2));
  } finally {
    await browser?.close();
    for (const socket of sockets) socket.destroy();
    await new Promise(resolve => server.close(resolve));
    await fs.rm(fixtureDirectory, {recursive: true, force: true});
  }
}

smoke().catch(error => {
  console.error('场景编排浏览器验收失败，阶段为' + phase);
  console.error(error.stack || error.message);
  process.exitCode = 1;
});
