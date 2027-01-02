'use strict';

// Run with Node.js, playwright and its Chromium installed:
// node scripts/editor-smoke.cjs [path/to/streambridge] [--loopback-only] [--layer-position-only|--monitor-only [--lite-web]|--branding-only]
const {execFileSync, spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const {once} = require('node:events');
const http = require('node:http');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');

// Playwright debug traces can include the temporary login code.
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium, firefox, webkit} = require('playwright');

const root = path.resolve(__dirname, '..');
const binary = process.platform === 'win32' ? 'streambridge.exe' : 'streambridge';
const executable = path.resolve(process.argv[2] || path.join(root, 'bin', binary));
const brandingOnly = process.argv.includes('--branding-only');
const loopbackOnly = process.argv.includes('--loopback-only');
const layerPositionOnly = process.argv.includes('--layer-position-only');
const monitorOnly = process.argv.includes('--monitor-only');
const layers = ['text', 'clock', 'image', 'video', 'mask', 'box', 'mosaic', 'blur', 'eq',
  'rotate', 'hflip', 'vflip', 'crop', 'resize', 'sharpen', 'denoise', 'widget', 'dehaze'];
let phase = '启动 Chromium';

function check(ok, detail = '') {
  if (!ok) throw new Error(detail);
}

function editorAddress(child) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(reject, 10000);
    let output = '';
    child.once('error', reject);
    child.once('close', () => {
      clearTimeout(timer);
      reject();
    });
    child.stdout.setEncoding('utf8').on('data', chunk => {
      output += chunk;
      const match = output.match(/^配置与状态页面\r?\n(http:\/\/[^\s]+)\r?\n/m);
      if (match) {
        clearTimeout(timer);
        resolve(match[1]);
      }
    });
  });
}

function lanIPv4() {
  const explicit = process.env.STREAMBRIDGE_TEST_LAN_IP;
  if (explicit) return explicit;
  const candidates = Object.entries(os.networkInterfaces())
    .filter(([name]) => !/docker|br-|veth|virbr/i.test(name))
    .flatMap(([, addresses]) => addresses || [])
    .filter(item => !item.internal && (item.family === 'IPv4' || item.family === 4))
    .map(item => item.address);
  return candidates.find(address => address.startsWith('192.168.')) ||
    candidates.find(address => address.startsWith('10.')) ||
    candidates.find(address => address.startsWith('172.')) || '';
}

const button = (scope, name) => scope.getByRole('button', {name, exact: true});

async function clickMenu(page, toggle, action) {
  if (await page.locator(toggle).isVisible()) await page.locator(toggle).click();
  await page.locator(action).click();
}

async function templateAction(page, name) {
  const menu = page.locator('.filter-template-menu');
  await menu.locator('summary').click();
  await button(menu, name).click();
}

const {checkControlGeometry, acceptAction} = require('./browser-controls.cjs');

async function captureLayout(page, name) {
  await checkControlGeometry(page);
  const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
  if (!directory) return;
  await fs.mkdir(directory, {recursive: true});
  const width = page.viewportSize()?.width || 0;
  const viewport = width === 320 || width === 768 ? String(width) : width <= 500 ? 'mobile' : 'desktop';
  const scrollY = await page.evaluate(() => window.scrollY);
  try {
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.screenshot({path: path.join(directory, name + '-' + viewport + '.png'), fullPage: name !== 'filters' && !name.startsWith('navigation'), animations: 'disabled'});
  } finally {
    await page.evaluate(y => window.scrollTo(0, y), scrollY);
  }
}

async function checkNavigation(page, current) {
  const toggle = page.locator('#nav-toggle');
  if (!await toggle.isVisible()) return;
  await toggle.click();
  check(await toggle.getAttribute('aria-expanded') === 'true');
  check(await page.locator(current).evaluate(node => node === document.activeElement));
  check(await page.locator('.content').evaluate(node => node.inert));
  check(await page.evaluate(() => Math.abs(document.querySelector('#sidebar').getBoundingClientRect().top -
    document.querySelector('.toolbar').getBoundingClientRect().bottom) < 1));
  if (await page.locator('#quick-find').isVisible()) {
    check(await page.evaluate(() => {
      const search = document.querySelector('.nav-search').getBoundingClientRect();
      const items = document.querySelector('.sidebar-items').getBoundingClientRect();
      const selected = document.activeElement.getBoundingClientRect();
      return items.top >= search.bottom && selected.top >= items.top && selected.bottom <= items.bottom && selected.height >= 44;
    }), 'the mobile search overlaps the selected navigation item');
  }
  await captureLayout(page, current === '#topology' ? 'navigation-readonly' : 'navigation');
  await page.keyboard.press('Escape');
  check(await toggle.evaluate(node => node === document.activeElement));
  check(await page.locator('#sidebar').isHidden());
  check(await page.locator('.content').evaluate(node => !node.inert));
}

async function success(page, text) {
  await page.locator('#notice.success').filter({hasText: text}).waitFor();
}

async function login(page, code, marker) {
  check(await page.locator('#code').inputValue() === '');
  await page.locator('#code').fill(code);
  const [response] = await Promise.all([
    page.waitForResponse('**/api/config'),
    page.locator('#signin button[type=submit]').click()
  ]);
  const body = await response.text();
  check(!body.includes(marker) && !body.includes(code));
  await page.locator('#workspace').waitFor();
  check(await page.locator('#reload').isHidden());
  check(await page.locator('#sources button').count() === 2);
}

async function rejectLogin(page) {
  phase = '错误登录码、提交中状态和回焦';
  let finishLogin;
  const loginPending = new Promise(resolve => { finishLogin = resolve; });
  await page.route('**/api/config', async route => {
    await loginPending;
    await route.fulfill({status: 401, json: {error: '登录码无效'}});
  });
  await page.route('**/api/status', route => route.fulfill({status: 200, json: {running: false}}));
  const code = page.locator('#code');
  try {
    await code.fill(randomUUID());
    await code.press('Enter');
    await page.getByRole('button', {name: '正在登录'}).waitFor();
    check(await page.locator('#signin').getAttribute('aria-busy') === 'true');
    check(await code.isDisabled() && await code.inputValue() === '');
  } finally {
    finishLogin();
  }
  await page.getByRole('alert').filter({hasText: '登录码无效'}).waitFor();
  check(await code.evaluate(node => node === document.activeElement && !node.disabled && node.value === ''));
  check(await code.getAttribute('aria-invalid') === 'true' && await code.getAttribute('aria-describedby') === 'login-error');
  await captureLayout(page, 'login-error');
  await code.fill('retry');
  check(await page.locator('#login-error').isHidden());
  check(await code.getAttribute('aria-invalid') === null && await code.getAttribute('aria-describedby') === null);
  await code.clear();
  await page.unroute('**/api/config');
  await page.unroute('**/api/status');
}

// A finite route.fulfill body ends immediately while the frozen side drains
// frames without decoding them. Serve both readers until the UI cancels them.
async function comparisonFeed(frames) {
  const closed = [];
  const server = http.createServer((request, response) => {
    request.resume();
    response.writeHead(200, {'Content-Type': 'multipart/x-mixed-replace; boundary=compare', 'Cache-Control': 'no-store'});
    let index = request.method === 'POST' ? 1 : 0;
    const timer = setInterval(() => {
      if (response.writableNeedDrain) return;
      const jpeg = frames[index++ % frames.length];
      response.write('--compare\r\nContent-Type: image/jpeg\r\nContent-Length: ' + jpeg.length + '\r\n\r\n');
      response.write(jpeg);
      response.write('\r\n');
    }, 100);
    closed.push(new Promise(resolve => response.once('close', () => {
      clearInterval(timer);
      resolve();
    })));
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return {
    url: 'http://127.0.0.1:' + server.address().port + '/compare',
    async released() {
      check(closed.length === 2, 'expected one connection on each side');
      let timeout;
      try {
        await Promise.race([Promise.all(closed), new Promise((_, reject) => {
          timeout = setTimeout(() => reject(new Error('comparison readers stayed connected')), 3000);
        })]);
      } finally {
        clearTimeout(timeout);
      }
    },
    close() {
      server.close();
      server.closeAllConnections();
    }
  };
}

async function exerciseLANComparison(page) {
  await page.evaluate(() => {
    window.__compareTask = compareFrames('camera-1', 'camera-1/draft-smoke', {
      id: 'draft-smoke', layers: [{type: 'eq', brightness: 0.1}]
    });
  });
  await page.waitForFunction(() => {
    const original = document.querySelector('#video-preview section[aria-label="原画"] canvas');
    const draft = document.querySelector('#video-preview section[aria-label="草稿效果"] canvas');
    return original && draft && !original.hidden && !draft.hidden;
  });
  const alignment = page.locator('#video-preview [aria-live="polite"]').first();
  await alignment.filter({hasText: '该格式不携带视频 PTS'}).waitFor();
  check((await alignment.innerText()).includes('该格式不携带视频 PTS') && (await alignment.innerText()).includes('无法测量时间戳对齐'));
  check(await page.locator('#video-preview section[aria-label="原画"] .description').innerText().then(text => text.includes('MJPEG 兼容预览')));
  check(await page.locator('#video-preview section[aria-label="草稿效果"] .description').innerText().then(text => text.includes('MJPEG 兼容预览')));
  await button(page, '滑动').click();
  await page.getByLabel('原画显示比例').press('ArrowRight');
  check(await page.getByLabel('原画显示比例').inputValue() === '51');
  await button(page, '固定原画').click();
  await page.getByText('原画 · 静态参考').waitFor();
  const colors = await page.locator('#video-preview .comparison canvas').evaluateAll(nodes =>
    nodes.map(node => node.getContext('2d').getImageData(2, 2, 1, 1).data[0]));
  check(colors.length === 2);
  await page.waitForFunction(([still, previous]) => {
    const [original, draft] = document.querySelectorAll('#video-preview .comparison canvas');
    const red = canvas => canvas.getContext('2d').getImageData(2, 2, 1, 1).data[0];
    if (red(original) !== still) throw new Error('frozen original changed');
    return red(draft) !== previous;
  }, colors);
  await button(page, '恢复原画').click();
  await page.locator('#video-preview section[aria-label="原画"] canvas').waitFor();
  await page.waitForFunction(still => {
    const original = document.querySelector('#video-preview section[aria-label="原画"] canvas');
    return original.getContext('2d').getImageData(2, 2, 1, 1).data[0] !== still;
  }, colors[0]);
  check(await button(page, '固定原画').getAttribute('aria-disabled') !== 'true');
  await button(page, '并排').click();
  await page.getByRole('button', {name: '关闭对照', exact: true}).click();
  await page.evaluate(() => window.__compareTask);
}

async function lanPreview(page, code) {
  phase = '非安全 HTTP 兼容预览、认证与停止重开';
  await page.route('**/api/status', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({running: true, health_score: 100, sources: [{
      id: 'camera-1', state: 'streaming', fps: 25, kbps: 2048, sessions: 0,
      connected_seconds: 10, last_frame_seconds: 0, retries: 0, lost_packets: 0, overflows: 0, oversized_frames: 1, oversized_access_units: 1
    }]})
  }));
  await page.evaluate(() => navigate('status'));
  check(!(await page.evaluate(() => window.isSecureContext)));
  check(await page.evaluate(() => typeof startPreview === 'function'));
  await page.getByText(/达到或超过队列字节预算/).waitFor();
  await page.getByText(/超过 8 MiB 上限的访问单元/).waitFor();
  const jpegFrames = await page.evaluate(() => {
    const surface = document.createElement('canvas');
    surface.width = 320;
    surface.height = 240;
    const context = surface.getContext('2d');
    return ['#e52b2b', '#254fe8', '#24a65a', '#f0c52a'].map(color => {
      context.fillStyle = color;
      context.fillRect(0, 0, surface.width, surface.height);
      context.fillStyle = '#ffffff';
      context.fillRect(20, 20, 80, 20);
      return surface.toDataURL('image/jpeg', 0.82).split(',')[1];
    });
  });
  phase = 'LAN 预览分片、首帧延迟、停顿恢复与异常回收';
  await page.evaluate(async colors => {
    // Status polling would otherwise consume a simulated preview connection.
    stopPolling();
    const originalFetch = window.fetch;
    const encoder = new TextEncoder();
    let stream, canceled = 0;
    const canvas = document.createElement('canvas');
    const info = document.createElement('p');
    function open(side = null) {
      const body = new ReadableStream({
        start(controller) { stream = controller; },
        cancel() { canceled++; }
      });
      window.fetch = async () => new Response(body, {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary="test"'}});
      return startMJPEGPreview('camera-1', canvas, info, new AbortController(), null, null, '', side);
    }
    function send(color, first) {
      const jpeg = Uint8Array.from(atob(color), value => value.charCodeAt(0));
      const header = (first ? '' : '\r\n') + '--test\r\nContent-Type: image/jpeg\r\nContent-Length: ' + jpeg.length + '\r\n' +
        (first ? '' : 'X-Frame-Gap-Ms: 127\r\nX-Previous-Write-Ms: 8\r\n' +
          'X-Previous-Read-Ms: 19\r\nX-Decoder-Processing-Ms: 21\r\nX-Decoder-Queue-Ms: 37\r\nX-Decoder-Frames: 3\r\nX-Decoder-Gap-Ms: 45\r\nX-Decoder-Write-Ms: 12\r\nX-Decoder-Key-Bytes: 65536\r\n') + '\r\n';
      for (const byte of encoder.encode(header)) stream.enqueue(Uint8Array.of(byte));
      stream.enqueue(jpeg.subarray(0, 10));
      stream.enqueue(jpeg.subarray(10));
    }
    async function until(text, timeout) {
      const deadline = performance.now() + timeout;
      while (!info.textContent.includes(text)) {
        if (performance.now() > deadline) throw new Error('预览未达到 ' + text + '，实际 ' + info.textContent);
        await new Promise(resolve => setTimeout(resolve, 20));
      }
    }
    try {
      const detect = previewCongestion();
      if ([2000, 10, 10, 10, 10].some(ms => detect(ms, 125, 0)) ||
          Array.from({length: 5}).some(() => detect(1000, 1000, 0))) throw new Error('短突发或低帧率误触发节流');
      if (!Array.from({length: 5}).some(() => detect(650, 125, 5))) throw new Error('持续积压未触发节流');
      if (!Array.from({length: 5}).some(() => detect(550, 550, 480))) throw new Error('持续写入阻塞未触发节流');
      if (innerWidth > 600) {
        let partialCanceled = false;
        window.fetch = async (url, options) => new Response(new ReadableStream({
          start(controller) {
            controller.enqueue(encoder.encode('--test\r\nContent-Type: image/jpeg\r\nContent-Length: 1024\r\n\r\npartial'));
            options.signal.addEventListener('abort', () => {
              partialCanceled = true;
              controller.error(new DOMException('stopped', 'AbortError'));
            }, {once: true});
          }
        }), {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test'}});
        const partial = new AbortController();
        const guard = setTimeout(() => partial.abort(), 6500);
        const fallback = await startMJPEGPreview('camera-1', canvas, info, partial, null, null, '', null, true, false, true);
        clearTimeout(guard);
        if (fallback !== 'compact' || !partialCanceled) throw new Error('首张 JPEG 传输停滞后没有提前释放');
        // With no part headers yet, the decoder can still be waiting for an
        // IDR. A slow previous HTTP write should switch only after drawing.
        window.fetch = async () => new Response(new ReadableStream({
          start(controller) { stream = controller; }
        }), {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test'}});
        const waiting = new AbortController();
        const lateCanvas = document.createElement('canvas');
        const late = startMJPEGPreview('camera-1', lateCanvas, document.createElement('p'), waiting, null, null, '', null, true, false, true);
        await new Promise(resolve => setTimeout(resolve, 4300));
        if (waiting.signal.aborted) throw new Error('等待首张 JPEG 头时误判传输超时');
        const bytes = Uint8Array.from(atob(colors[2]), value => value.charCodeAt(0));
        stream.enqueue(encoder.encode('--test\r\nContent-Type: image/jpeg\r\nContent-Length: ' + bytes.length +
          '\r\nX-Previous-Write-Ms: 3800\r\n\r\n'));
        stream.enqueue(bytes);
        stream.close();
        if (await late !== 'compact' || lateCanvas.getContext('2d').getImageData(2, 2, 1, 1).data[1] < 130) {
          throw new Error('慢写降档前未保留已收到的完整画面');
        }
        const attempts = [];
        let released = false;
        window.fetch = async (url, options) => {
          attempts.push({url, options, released});
          return new Response(new ReadableStream({
            start(controller) { stream = controller; },
            async cancel() {
              await new Promise(resolve => setTimeout(resolve, 50));
              released = true;
            }
          }),
            {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test'}});
        };
        const draft = {layers: [{type: 'mask', width: 32, height: 32}]};
        const viewing = startPreview('camera-1', draft);
        try {
          for (let i = 0; i < 6; i++) {
            send(colors[i % 4], i === 0);
            await new Promise(resolve => setTimeout(resolve, 500));
          }
          const deadline = performance.now() + 1500;
          while (attempts.length < 2 && performance.now() < deadline) await new Promise(resolve => setTimeout(resolve, 20));
          if (attempts.length !== 2 || !attempts[1].released || !attempts[0].options.signal.aborted ||
              !attempts[1].url.includes('quality=compact') || attempts[0].options.body !== attempts[1].options.body) {
            throw new Error('节流切换未回收或更改了遮罩草稿');
          }
          send(colors[0], true);
          send(colors[2], false);
          await new Promise(resolve => setTimeout(resolve, 300));
          send(colors[2], false);
          await new Promise(resolve => setTimeout(resolve, 100));
          if (!previewPanel().textContent.includes('画面变化 1 次')) throw new Error('节流切换后缺少变化帧');
        } finally {
          stopPreview();
          stream.close();
          await viewing;
          compactPreview = false;
        }
      }
      if (innerWidth <= 600) {
        const feedback = [];
        let connections = 0;
        let released = 0;
        const compactInfo = document.createElement('p');
        const compactCanvas = document.createElement('canvas');
        window.fetch = async (url, options) => {
          if (url === '/api/preview/rate') {
            feedback.push(options);
            return new Response(null, {status: 204});
          }
          if (!url.includes('quality=compact')) throw new Error('手机没有请求节省流量模式');
          connections++;
          return new Response(new ReadableStream({
            start(controller) { stream = controller; },
            cancel() { released++; }
          }), {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test', 'X-Preview-ID': 'compact-test'}});
        };
        const viewing = liveMJPEGPreview('camera-1', compactCanvas, compactInfo, new AbortController(), null, false, document.createElement('label'));
        const bytes = Uint8Array.from(atob(colors[0]), value => value.charCodeAt(0));
        stream.enqueue(encoder.encode('--test\r\nContent-Type: image/jpeg\r\nContent-Length: ' + bytes.length + '\r\n\r\n'));
        stream.enqueue(bytes.subarray(0, 10));
        await new Promise(resolve => setTimeout(resolve, 4800));
        if (feedback.length !== 1 || feedback[0].method !== 'POST' || feedback[0].headers['X-Preview-ID'] !== 'compact-test' ||
            feedback[0].headers.Authorization !== 'Bearer ' + editCode) throw new Error('节省流量模式未反馈持续传输阻塞');
        stream.enqueue(bytes.subarray(10));
        await new Promise(resolve => setTimeout(resolve, 350));
        const next = Uint8Array.from(atob(colors[1]), value => value.charCodeAt(0));
        stream.enqueue(encoder.encode('\r\n--test\r\nContent-Type: image/jpeg\r\nContent-Length: ' + next.length +
          '\r\nX-Previous-Write-Ms: 3900\r\nX-Preview-Rate: reduced\r\n\r\n'));
        stream.enqueue(next);
        stream.enqueue(encoder.encode('\r\n--test--\r\n'));
        await viewing;
        if (connections !== 1 || released !== 1 || feedback.length !== 1 || !compactInfo.textContent.includes('已降低预览帧率') ||
            !compactInfo.textContent.includes('画面变化 1 次') || compactCanvas.getContext('2d').getImageData(2, 2, 1, 1).data[2] < 180) {
          throw new Error('手机预览降帧后未保持原连接、恢复像素或释放读取器');
        }
      }
      const task = open();
      send(colors[0], true);
      await until('已显示 1 帧', 1500);
      if (!info.textContent.includes('MJPEG 兼容预览') || info.textContent.includes('预览上限')) {
        throw new Error('旧版网关未提供采样上限时，预览应继续播放且不推测帧率上限');
      }
      const pixel = () => canvas.getContext('2d').getImageData(2, 2, 1, 1).data;
      if (pixel()[0] < 180) throw new Error('首帧颜色不符');
      await until('未显示新帧', 5500);
      if (!info.textContent.includes('已显示 1 帧')) throw new Error('等待时丢失预览统计');
      send(colors[1], false);
      await until('已显示 2 帧', 1500);
      if (pixel()[2] < 180 || !info.textContent.includes('画面变化 1 次')) throw new Error('停顿后未恢复新画面');
      await until('送解码器 3 帧，最大送帧间隔 45 ms，管道写入 12 ms，关键帧 64 KiB', 1500);
      await until('接收至 PS 21 ms，预览排队 37 ms', 1500);
      await until('前帧读取 19 ms', 1500);
      await until('网关间隔 127 ms，前帧写出 8 ms，收帧间隔', 1500);
      if (!/等待帧头 \d+ ms，读取图像 \d+ ms，解码绘制 \d+ ms/.test(info.textContent)) throw new Error('缺少绘制时间');
      stream.enqueue(encoder.encode('\r\n--test--\r\n'));
      await task;
      if (canceled !== 1) throw new Error('流结束后仍占用读取器');
      info.textContent = '';
      const interrupted = open();
      send(colors[0], true);
      await until('已显示 1 帧', 1500);
      await until('未显示新帧', 5500);
      stream.error(new Error('模拟连接中断'));
      await interrupted;
      if (!info.textContent.includes('模拟连接中断') || !info.textContent.includes('末帧后等待') ||
          !info.textContent.includes('最长间隔 0 ms')) throw new Error('末帧等待与帧间隔未区分');
      const attempts = [];
      const parent = new AbortController();
      window.fetch = async (_, options) => {
        attempts.push(options);
        if (attempts.length === 1) throw new TypeError('模拟连接失败');
        const body = new ReadableStream({start(controller) { stream = controller; }});
        return new Response(body, {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test'}});
      };
      const draft = {layers: [{type: 'mask', width: 32, height: 32}]};
      const recovered = liveMJPEGPreview('camera-1', canvas, info, parent, draft);
      await until('正在重连', 1000);
      const deadline = performance.now() + 3000;
      while (attempts.length < 2 && performance.now() < deadline) await new Promise(resolve => setTimeout(resolve, 20));
      if (attempts.length !== 2 || !attempts[0].signal.aborted || attempts[0].body !== attempts[1].body ||
          JSON.parse(attempts[1].body).filter.layers[0].type !== 'mask') throw new Error('重连丢失遮罩或旧请求未释放');
      send(colors[0], true);
      send(colors[1], false);
      stream.enqueue(encoder.encode('\r\n--test--\r\n'));
      await recovered;
      if (!parent.signal.aborted || !info.textContent.includes('画面变化 1 次')) throw new Error('重连后未持续出画');
      let calls = 0;
      window.fetch = async () => { calls++; throw new TypeError('模拟中断'); };
      const stopped = new AbortController();
      const pending = liveMJPEGPreview('camera-1', canvas, info, stopped, null);
      await until('正在重连', 1000);
      stopped.abort();
      await pending;
      if (calls !== 1) throw new Error('停止后仍重连');
      if (innerWidth > 500) {
        const starts = [];
        let released = 0;
        window.fetch = async (_, {signal}) => {
          if (starts.length !== released) throw new Error('上一请求仍未结束');
          starts.push(performance.now());
          const body = new ReadableStream({start(controller) {
            stream = controller;
            signal.addEventListener('abort', () => {
              released++;
              controller.error(signal.reason);
            }, {once: true});
          }});
          if (starts.length === 1) send(colors[0], true);
          if (starts.length === 3) stream.close();
          if (starts.length === 4) stream.error(new TypeError('模拟网络故障'));
          return new Response(body, {headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=test'}});
        };
        info.textContent = '';
        const task = liveMJPEGPreview('camera-1', canvas, info, new AbortController(), null);
        await until('已显示 1 帧', 2000);
        await until('末帧后等待', 14000);
        await until('等待首帧超时', 35000);
        await until('重连已达上限', 10000);
        await task;
        if (starts.length !== 4 || released !== 4 || starts[1] - starts[0] < 10900 ||
            starts[2] - starts[1] < 31900 || starts[3] - starts[2] < 3900) throw new Error('超时、退避或连接回收异常');
      }
      const side = {};
      info.textContent = '';
      const paused = open(side);
      send(colors[0], true);
      await until('已显示 1 帧', 1500);
      side.frozen = true;
      side.resetMJPEGTiming();
      await new Promise(resolve => setTimeout(resolve, 300));
      side.frozen = false;
      side.resetMJPEGTiming();
      send(colors[2], false);
      stream.enqueue(encoder.encode('\r\n--test--\r\n'));
      await paused;
      if (!info.textContent.includes('已显示 2 帧') || !info.textContent.includes('最长间隔 0 ms') ||
          pixel()[1] < 120 || side.resetMJPEGTiming) throw new Error('固定原画期间的等待计入停顿，或恢复失败');
      for (const [data, expected] of [
        ['--test\r\nContent-Type: image/jpeg\r\nContent-Length: 8388609\r\n\r\n', '大小或类型无效'],
        ['--test\r\nContent-Length: 7\r\nContent-Length: 5\r\n', '头部重复'],
        ['--test\r\n' + 'a'.repeat(8193), '头部过长'],
        ['--test\r\nContent-Type: image/jpeg\r\nContent-Length: 10\r\n\r\nabc', '帧不完整']
      ]) {
        const malformed = open();
        stream.enqueue(encoder.encode(data));
        stream.close();
        await malformed;
        if (!info.textContent.includes(expected)) throw new Error('异常帧处理失败 ' + expected);
      }
    } finally {
      window.fetch = originalFetch;
    }
  }, jpegFrames).catch(error => {
    const step = error.message.match(/预览未达到 (.*?)，实际|超时、退避或连接回收异常|上一请求仍未结束/);
    if (step) console.error('预览回归失败', step[1] || step[0]);
    else {
      const frame = error.stack?.match(/<anonymous>:(\d+):(\d+)/);
      if (frame) console.error('预览脚本位置', frame[1], frame[2]);
    }
    throw error;
  });
  phase = '非安全 HTTP 兼容预览、认证与停止重开';
  const frames = jpegFrames.map(value => Buffer.from(value, 'base64'));
  let requests = 0;
  let authenticated = true;
  let previewStarted;
  const firstPreviewStarted = new Promise(resolve => { previewStarted = resolve; });
  await page.route('**/api/preview?source=camera-1&format=mjpeg*', async route => {
    requests++;
    if (requests === 3) check(new URL(route.request().url()).searchParams.get('quality') === 'compact');
    if (requests === 1) previewStarted();
    if (route.request().headers().authorization !== 'Bearer ' + code) {
      authenticated = false;
      return route.fulfill({status: 401, body: 'unauthorized'});
    }
    if (requests === 1) await new Promise(resolve => setTimeout(resolve, 350));
    const count = requests === 1 ? 1000 : 8;
    const chunks = [];
    for (let index = 0; index < count; index++) {
      const frame = frames[index % frames.length];
      chunks.push(Buffer.from('--smoke\r\nContent-Type: image/jpeg\r\nContent-Length: ' + frame.length + '\r\n\r\n'), frame, Buffer.from('\r\n'));
    }
    chunks.push(Buffer.from('--smoke--\r\n'));
    return route.fulfill({
      status: 200,
      headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=smoke', 'Cache-Control': 'no-store'},
      body: Buffer.concat(chunks)
    });
  });
  // The preview source is synthetic and is intentionally absent from the
  // status payload. Stop the status poller before opening it so a delayed
  // refresh cannot remove the preview panel while the MJPEG flow is running.
  await page.evaluate(() => {
    stopPolling();
    window.__previewTask = startPreview('camera-1');
  });
  await firstPreviewStarted;
  await page.evaluate(() => action('config'));
  await page.evaluate(() => stopPolling());
  check(await page.evaluate(() => preview && !preview.controller.signal.aborted),
    'configuration reload aborted the active LAN preview');
  try {
    await page.waitForFunction(() => {
      const canvas = document.querySelector('#video-preview canvas');
      return canvas && !canvas.hidden && canvas.width === 320 && canvas.height === 240;
    }, null, {timeout: 3000});
  } catch (error) {
    const state = await page.evaluate(() => ({
      secure: window.isSecureContext,
      info: document.querySelector('#video-preview .description')?.textContent,
      canvas: document.querySelector('#video-preview canvas')?.hidden
    }));
    console.error('局域网预览诊断', JSON.stringify({state, requests, authenticated}));
    throw error;
  }
  const sameCanvas = await page.evaluate(() => {
    window.__previewCanvas = document.querySelector('#video-preview canvas');
    return window.__previewCanvas && preview && !preview.controller.signal.aborted;
  });
  check(sameCanvas && requests === 1, 'configuration reload reopened or discarded the active preview');
  await page.getByRole('button', {name: '停止预览', exact: true}).click();
  await page.evaluate(() => window.__previewTask);
  check(await page.locator('#video-preview').isHidden());
  await page.evaluate(() => { window.__previewTask = startPreview('camera-1'); });
  await page.evaluate(() => window.__previewTask);
  const result = await page.locator('#video-preview .description').innerText();
  check(result.includes('MJPEG 兼容预览') && result.includes('已显示 8 帧') && result.includes('画面变化') && result.includes('连接结束'));
  check(requests === 2 && authenticated);
  const compact = page.getByRole('switch', {name: '节省流量'});
  if (!(await compact.isChecked())) {
    await compact.click();
    await page.waitForFunction(() => document.querySelector('#video-preview .description')?.textContent.includes('连接结束'));
    check(requests === 3 && await compact.isChecked());
  }
  await page.unroute('**/api/preview?source=camera-1&format=mjpeg*');
  await page.unroute('**/api/status');
  phase = 'LAN HTTP 草稿滤镜预览的认证、载荷和停止回收';
  let comparisonURL;
  let draftRequests = 0;
  let rawComparisonRequests = 0;
  let comparisonID = '';
  await page.route('**/api/preview?source=camera-1&format=mjpeg*', async route => {
    const request = route.request();
    const compareID = new URL(request.url()).searchParams.get('compare_id') || '';
    check(request.headers().authorization === 'Bearer ' + code, 'comparison preview was not authenticated');
    if (request.method() === 'POST') {
      draftRequests++;
      const body = request.postDataJSON();
      if (draftRequests > 1) {
        const protectedOnly = body.filter?.layers?.[0]?.full_frame === true;
        if (!protectedOnly) check(Boolean(compareID), 'draft comparison request omitted compare_id');
        comparisonID = compareID;
      }
      check(body.source === 'camera-1' && body.filter.id === 'draft-smoke' && Array.isArray(body.filter.layers),
        'draft preview did not send the selected filter draft');
      if (draftRequests === 1) check(body.filter.layers[0].full_frame === true, 'draft preview lost the selected mask draft');
    } else {
      check(request.method() === 'GET', 'raw comparison preview did not use GET');
      rawComparisonRequests++;
      check(Boolean(compareID), 'raw comparison request omitted compare_id');
      check(!comparisonID || comparisonID === compareID, 'raw and draft comparison IDs differ');
      comparisonID = compareID;
    }
    if (compareID) return route.continue({url: comparisonURL});
    const chunks = [];
    const frameCount = 8;
    for (let index = 0; index < frameCount; index++) {
      const frame = frames[(index + (request.method() === 'POST' ? 1 : 0)) % frames.length];
      chunks.push(Buffer.from('--draft-smoke\r\nContent-Type: image/jpeg\r\nContent-Length: ' + frame.length + '\r\n\r\n'), frame, Buffer.from('\r\n'));
    }
    chunks.push(Buffer.from('--draft-smoke--\r\n'));
    return route.fulfill({status: 200, headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=draft-smoke'}, body: Buffer.concat(chunks)});
  });
  await page.evaluate(() => {
    window.__previewTask = startPreview('camera-1', {id: 'draft-smoke', layers: [{type: 'mask', full_frame: true}]}, 'camera-1/filter-1');
  });
  await page.waitForFunction(() => {
    const canvas = document.querySelector('#video-preview canvas');
    return canvas && !canvas.hidden && canvas.width === 320 && canvas.height === 240;
  });
  await page.getByRole('button', {name: '停止预览', exact: true}).click();
  await page.evaluate(() => window.__previewTask);
  check(draftRequests === 1);
  const feed = await comparisonFeed(frames);
  comparisonURL = feed.url;
  try {
    await exerciseLANComparison(page);
    await feed.released();
  } finally {
    feed.close();
    comparisonURL = undefined;
  }
  check(rawComparisonRequests === 1 && draftRequests === 2 && Boolean(comparisonID), 'comparison did not open and release two streams under one compare_id');
  await page.evaluate(() => {
    window.__privacyCompareTask = compareFrames('camera-1', 'camera-1/draft-smoke', {
      id: 'draft-smoke', layers: [{type: 'mask', full_frame: true}]
    });
  });
  await page.locator('#video-preview .alert').filter({hasText: '已隐藏原画侧'}).waitFor();
  await page.waitForFunction(() => {
    const canvas = document.querySelector('#video-preview canvas');
    return canvas && !canvas.hidden && canvas.width === 320 && canvas.height === 240;
  });
  check(rawComparisonRequests === 1 && draftRequests === 3, 'privacy comparison opened an unmasked source request');
  await page.getByRole('button', {name: '停止预览', exact: true}).click();
  await page.evaluate(() => window.__privacyCompareTask);
  await page.unroute('**/api/preview?source=camera-1&format=mjpeg*');
  phase = '历史回放偏移参数、MJPEG 兼容和 EOF 状态';
  let historyRequests = 0;
  await page.route('**/api/source-history/replay?source=camera-1&seconds=10&offset_seconds=5&format=mjpeg', async route => {
    historyRequests++;
    check(route.request().method() === 'GET', 'history preview must use GET');
    check(route.request().headers().authorization === 'Bearer ' + code, 'history preview was not authenticated');
    const chunks = [];
    for (let index = 0; index < 8; index++) {
      const frame = frames[index % frames.length];
      chunks.push(Buffer.from('--history-smoke\r\nContent-Type: image/jpeg\r\nContent-Length: ' + frame.length + '\r\n\r\n'), frame, Buffer.from('\r\n'));
    }
    chunks.push(Buffer.from('--history-smoke--\r\n'));
    return route.fulfill({status: 200, headers: {'Content-Type': 'multipart/x-mixed-replace; boundary=history-smoke'}, body: Buffer.concat(chunks)});
  });
  await page.evaluate(() => {
    window.__historyTask = startPreview('camera-1', null, 'camera-1/history', {history: {seconds: 10, offsetSeconds: 5}});
  });
  await page.waitForFunction(() => {
    const canvas = document.querySelector('#video-preview canvas');
    return canvas && !canvas.hidden && canvas.width === 320 && canvas.height === 240;
  });
  await page.locator('#video-preview .description').filter({hasText: '历史片段结束'}).waitFor();
  check((await page.locator('#video-preview h2').innerText()).includes('历史预览') && historyRequests === 1,
    'history preview did not show its historical playback state');
  await page.getByRole('button', {name: '停止预览', exact: true}).click();
  await page.evaluate(() => window.__historyTask);
  await page.unroute('**/api/source-history/replay?source=camera-1&seconds=10&offset_seconds=5&format=mjpeg');
  await page.evaluate(() => navigate('source'));
}

async function expandedPTSStatus(page) {
  phase = '扩展视频 PTS 说明与连接时长分离';
  const callStart = Date.now(); // Polling must keep the identity of the same INVITE.
  const gbTargets = [
    {id: 'platform-a', device_id: '34020000001320000001', state: 'retrying', sessions: 0, playback_revision: 1},
    {id: 'platform-b', device_id: '34020000001320000002', state: 'registered', sessions: 1, playback_revision: 2, expires_in: 600}
  ];
  let targets = [];
  await page.route('**/api/status', route => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: JSON.stringify({running: true, uptime_seconds: 600,
      alerts: targets.length ? [{source: 'camera-1', target: 'platform-a', reason: 'registration_retry'}] : [],
      webhooks: [{spooling: true, backlog: 3, replayed: 5, capacity: 2, pending: 1, dropped: 4, failed: 0, sent: 2, retried: 1}],
      webhook_enabled: true, webhook: {sent: 1, failed: 1, recent: [
        {finished_ms: Date.now(), outcome: 'http_status', http_status: 503, attempts: 3, elapsed_ms: 1780},
        {finished_ms: Date.now() - 2000, outcome: 'sent', http_status: 204, attempts: 1, elapsed_ms: 5}
      ]},
      preview_decoders: {active: 2, viewers: 5, cpu_percent: 73.5, rss_mib: 139.2},
      resources: {gc_pause_ms_total: 12.25, cpu_percent: 4.5, max_procs: 4, rss_mib: 31, private_mib: 56, private_rss_mib: 20, live_heap_mib: 5, gc_live_mib: 3.75, heap_released_mib: 0,
        peak_rss_mib: 41, peak_private_mib: 57, go_retained_mib: 22, heap_free_mib: 0, heap_unused_mib: 1.25,
        heap_stacks_mib: 0.5, heap_alloc_mib_per_second: 0.75,
        runtime_sys_mib: 22, goroutines: 18, handles: 280, threads: 20, network_endpoints: 5},
      processing: [{source: 'camera-1', filter: 'main', state: 'encoding', pid: 123, cpu_percent: 125.5,
        startup: {keyframe_ms: 540, launch_ms: 22, output_ms: 87, total_ms: 649, peak_ms: 1320},
        rss_mib: 456.2, output_frames: 1200, input_frames: 1500, input_fps: 25, output_fps: 20, latency_ms: 84, adaptive: true, skipped_frames: 35,
        input_queue: {queued_frames: 4, peak_frames: 13, dropped_frames: 3, age_overflows: 1}}],
      media_window: {start: new Date(Date.now() - 1250).toISOString(), end: new Date().toISOString(), elapsed_ms: 1250,
        inputs: [{source: 'camera-1', frames: 32, ps_queue: {queued: 0, discarded_video: 0}, au_queue: {queued: 4, discarded_video: 3}}],
        encoding: [{source: 'camera-1', filter: 'main', state: 'encoding', input_frames: 29, output_frames: 25, skipped_frames: 4,
          queue: {queued: 4, discarded_video: 3}}],
        playbacks: [{id: 1, filter: 'main', previous_write: true, written_frames: 0, queue: {queued: 6, discarded_video: 8}},
          {id: 2, filter: 'main', written_frames: 25, queue: {queued: 0, discarded_video: 0}}]},
      playbacks: [{id: 1, source: 'camera-1', transport: 'tcp', started_unix_ms: callStart, stage: 'streaming',
        sdp_ms: 1, answer_ms: 2, ack_ms: 24, connected_ms: 40, wait_keyframe_ms: 41, keyframe_ms: 880,
        first_video_ms: 892, second_video_ms: 932, last_video_ms: 1500, sip_status: 200,
        video_timing: {samples: 14, max_processing_ms: 511, max_queue_ms: 24, max_total_ms: 536,
          gap_at_ms: 1500, gap_processing_ms: 458, gap_queue_ms: 7, gap_write_ms: 2},
        video_frames: 14, video_gap_ms: 4010, audio_packets: 45, audio_gap_ms: 50, tcp_write_ms: 207, max_video_gap_ms: 70, max_tcp_write_ms: 310, tcp_slow_writes: 2, queue_peak_frames: 6,
        recoveries: 1, queue: {peak_frames: 6, dropped_frames: 4, frame_overflows: 1}},
        {id: 2, source: 'camera-1', transport: 'udp', started_unix_ms: callStart - 1000,
          stage: 'streaming', video_frames: 500, max_video_gap_ms: 44, queue_peak_frames: 1, recoveries: 0}],
      sources: [{video_codec: 'H264', codec_parameter: 'avc1.640029', profile_idc: 100, level_idc: 41, width: 1920, height: 1080, bit_depth: 8, history_frames: 140, ps_queue: {peak_frames: 5, dropped_frames: 9},
      id: 'camera-1', state: 'streaming', fps: 25, kbps: 2048, connected_seconds: 7384,
      pts_90k: 4294967300, keyframe_requests: 5, keyframe_retries: 4, keyframe_full_rounds: 2, keyframe_write_errors: 1, last_frame_seconds: 0,
      targets, sessions: targets.length ? 1 : 0,
      retries: 0, lost_packets: 0, overflows: 0, using_backup: true,
      primary_probe_attempts: 3, primary_probe_failures: 2,
      primary_probe_last_success_unix_ms: Date.now() - 1000
    }]})
  }));
  await page.evaluate(() => navigate('status'));
  const source = page.locator('.source-status');
  await source.waitFor();
  const feedback = await source.locator('.feedback-summary').innerText();
  check(feedback.includes('重试 4 次') && feedback.includes('写入失败 1 次') && feedback.includes('用满 3 次请求 2 轮'),
    'source feedback counts were missing or inconsistent');
  const recoveryDetails = await source.locator('p.description').first().innerText();
  check(recoveryDetails.includes('正在使用备用地址') && recoveryDetails.includes('主路探测 3 次 · 失败 2 次') &&
    recoveryDetails.includes('上次主路探测成功'), 'source card did not show primary recovery diagnostics');
  const pts = source.locator('.metric').filter({hasText: '扩展视频 PTS（90 kHz）'});
  check(await pts.count() === 1, 'expanded PTS metric was not rendered');
  check((await pts.innerText()).includes('4294967300'), 'expanded PTS value was not displayed');
  check((await pts.getAttribute('title')).includes('扩展视频媒体时间戳，不是运行时长'));
  const descriptionID = await pts.locator('small').getAttribute('aria-describedby');
  check(Boolean(descriptionID));
  const description = await page.locator('#' + descriptionID).innerText();
  check(description.includes('低 32 位') && description.includes('回绕'));
  const connected = source.locator('.metric').filter({hasText: '连接时长'});
  check(await connected.count() === 1 && (await connected.innerText()).includes('2 时 3 分 4 秒'),
    'connection duration was not displayed as a separate metric');
  check(await page.locator('#live').getByText(/GB 已注册|GB 点播会话/).count() === 0,
    'sources without GB targets should omit GB metrics');
  check(await page.locator('.resource-line').getByRole('button', {name: '查看流拓扑', exact: true}).isVisible());
  targets = gbTargets;
  await page.evaluate(() => refreshStatus());
  await source.getByRole('button', {name: '批量管理点播', exact: true}).waitFor();
  const overview = page.locator('#live .summary');
  check(await overview.locator('.metric').filter({hasText: 'GB 已注册 / 启用目标'}).locator('strong').textContent() === '1 / 2');
  check(await overview.locator('.metric').filter({hasText: 'GB 点播会话'}).locator('strong').textContent() === '1');
  check(await source.locator('.stats').getByText('GB 点播会话', {exact: true}).isVisible());
  check(await page.locator('.diagnostic-group').evaluate(node => node.nextElementSibling.matches('.webhook-results')),
    'alerts should precede delivery records');
  await page.evaluate(() => window.scrollTo(0, 0));
  const layout = await page.evaluate(() => ({
    documentWidth: document.documentElement.scrollWidth,
    viewportWidth: window.innerWidth,
    toolbarTop: document.querySelector('.toolbar').getBoundingClientRect().top,
    toolbarWidth: document.querySelector('.toolbar').getBoundingClientRect().width
  }));
  check(layout.documentWidth <= layout.viewportWidth, 'status page overflows its viewport');
  check(Math.abs(layout.toolbarTop) < 1 && layout.toolbarWidth <= layout.viewportWidth,
    'status toolbar is misplaced or wider than its viewport');
  if (layout.viewportWidth <= 700) {
    phase = '手机端实时与历史操作布局';
    const original = page.viewportSize();
    for (const width of new Set([original.width, 320])) {
      await page.setViewportSize({...original, width});
      const history = await source.locator('.history-controls > *').evaluateAll(items => {
        const boxes = items.map(item => item.getBoundingClientRect());
        return {rows: new Set(boxes.map(box => Math.round(box.top))).size,
          touch: boxes.every(box => box.height >= 44 && box.width >= 44 && box.left >= 0 && box.right <= innerWidth),
          labels: items.every(item => item.tagName !== 'BUTTON' || item.scrollWidth <= item.clientWidth),
          order: boxes.every((box, i) => !i || box.top > boxes[i - 1].top || box.left > boxes[i - 1].left)};
      });
      check(history.rows <= 2, 'mobile history controls take more than two rows');
      check(history.touch && history.labels && history.order, 'mobile history actions need visible labels, usable touch sizes and visual tab order');
      const statusActions = '.status-heading button, .resource-line button, .live-source-controls button, .gb-playback-policy button';
      check(await page.locator(statusActions).evaluateAll(items => items.every(item => {
        const box = item.getBoundingClientRect();
        return box.width >= 44 && box.height >= 44 && box.left >= 0 && box.right <= innerWidth && item.scrollWidth <= item.clientWidth;
      })), 'status actions should fit their labels and have a 44 px mobile touch target');
      check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    }
    await page.setViewportSize(original);
  }
  phase = 'Webhook 投递结果与轮询';
  const receipts = page.locator('.webhook-results').first();
  const extraReceipts = page.locator('.webhook-results').nth(1);
  check((await extraReceipts.innerText()).includes('丢弃 4'));
  check((await extraReceipts.innerText()).includes('待补发 3 · 已补发 5'));
  await receipts.locator('summary').press('Enter');
  await page.evaluate(() => refreshStatus());
  check(!await extraReceipts.evaluate(node => node.open));
  check(await receipts.locator('li').count() === 2 && await receipts.locator('ol').isVisible());
  check((await receipts.locator('li').first().innerText()).includes('HTTP 503'));
  check((await receipts.locator('li').first().innerText()).includes('请求 3 次'));
  check((await receipts.locator('li').last().innerText()).includes('HTTP 204'));
  await receipts.locator('summary').click();
  phase = '视频源趋势采样、重连与回收';
  const trendState = await page.evaluate(async () => {
    const now = performance.now();
    const source = {id: 'camera-1', state: 'streaming', using_backup: true, connected_seconds: 10, fps: 25, kbps: 2048};
    sourceHistory.clear();
    const many = Array.from({length: 80}, (_, index) => ({...source, id: 'input-' + index}));
    for (let i = 80; i >= 1; i--) sampleInputs(many, now - i * 5000);
    const count = sourceHistory.size;
    const samples = sourceHistory.get('input-0').length;
    sampleInputs([source], now - 100000);
    sampleInputs([{...source, connected_seconds: 1}], now - 95000);
    const reset = sourceHistory.size === 1 && sourceHistory.get(source.id).length === 1;
    for (const changed of [{retries: 1}, {retries: 1, using_backup: false, video_frames: 44},
        {retries: 1, using_backup: false, video_frames: 3}]) {
      sampleInputs([{...source, ...changed}], now - 94000);
      if (sourceHistory.get(source.id).length !== 1) throw new Error('输入重连后仍显示上次曲线');
    }
    sampleInputs([{...source, state: 'retrying'}], now - 90000);
    const retired = !sourceHistory.size;
    for (let i = 16; i >= 1; i--) {
      sampleInputs([{...source, fps: i === 6 ? 13 : 25, kbps: 2048 + (i % 5) * 400}], now - i * 5000);
    }
    await refreshStatus();
    return {count, samples, reset, retired};
  });
  check(trendState.count === 64 && trendState.samples === 60 && trendState.reset && trendState.retired);
  check(await source.getByRole('img', {name: /输入帧率趋势.*最低 13，最高 25/}).count() === 1);
  check(await source.getByRole('img', {name: /输入码率趋势.*最高 3648/}).count() === 1);
  check(await source.locator('.input-trace').evaluateAll(charts => charts.every(chart => {
    const data = chart.getContext('2d').getImageData(0, 0, chart.width, chart.height).data;
    return data.some((value, index) => index % 4 === 3 && value > 0);
  })));
  phase = '浏览器播放能力与刷新';
  await source.locator('.browser-check summary').click();
  await source.locator('.browser-results .metric').first().waitFor();
  const checks = source.locator('.browser-check');
  check((await checks.innerText()).includes('avc1.640029'));
  check((await checks.innerText()).includes('MSE · MP4 视频'));
  await page.waitForFunction(() => !document.querySelector('.browser-results').textContent.includes('检测中'));
  check((await checks.innerText()).includes('原生 FLV'));
  await captureLayout(page, 'status');
  phase = '队列统计、历史偏移、刷新后焦点';
  await source.locator('.queue-detail summary').click();
  const offset = source.locator('select');
  await offset.selectOption('10');
  await offset.focus();
  await page.evaluate(() => refreshStatus());
  await source.locator('.browser-check[open] .browser-results .metric').first().waitFor();
  check(await offset.inputValue() === '10' && await offset.evaluate(node => document.activeElement === node));
  check((await source.locator('.queue-detail[open]').innerText()).includes('累计丢弃 9 帧'));
  phase = '流拓扑路径、诊断标签与键盘焦点';
  targets = [];
  await button(page.locator('.resource-line'), '查看流拓扑').click();
  const topology = page.locator('.flow[data-source="camera-1"]');
  await topology.waitFor();
  check(await topology.getByText('暂无输出', {exact: true}).isVisible());
  check((await topology.locator('.flow-node').innerText()).includes('25.6 fps'));
  await page.evaluate(() => {
    config.sources.push(newSource({id: 'mixed-preview', composite: {sources: ['camera-1', 'camera-1']}}));
    config.sources.find(s => s.id === 'camera-1').rtsp_outputs.push({path: 'monitor-test', filter: 'main'});
  });
  try {
    await page.evaluate(() => refreshStatus());
    const composite = topology.getByRole('button', {name: /拼接 · mixed-preview/});
    check(await composite.count() === 1 && await topology.locator('[data-branch=""]').count() === 1);
    const branch = await topology.locator('[data-branch="main"] > .flow-node').innerText();
    check(['编码产出 20.0 fps', '排队 4 帧', '自适应跳过 4 帧'].every(part => branch.includes(part)));
    check(await page.evaluate(() => branchSummary({state: 'idle'}, {state: 'encoding', output_frames: 0},
      {elapsed_ms: 1250}).includes('0.0 fps')), 'a later state hid the sampled encoder throughput');
    await composite.focus();
    await page.evaluate(() => refreshStatus());
    check(await composite.evaluate(node => node === document.activeElement));
    await captureLayout(page, 'topology');
    await composite.press('Enter');
    check((await page.locator('#page h1').textContent()).includes('mixed-preview'));
  } finally {
    targets = gbTargets;
    await page.evaluate(() => {
      config.sources.pop();
      config.sources.find(s => s.id === 'camera-1').rtsp_outputs.pop();
    });
  }
  await page.evaluate(() => navigate('playbacks'));
  await page.locator('.call-latency').waitFor();
  const latencyText = await page.locator('.call-latency').innerText();
  check(['511 ms', '24 ms', '536 ms', '1500 ms', '458 ms', '7 ms', '2 ms'].every(value => latencyText.includes(value)));
  const activeCall = page.locator('.call[data-call="1"]');
  check(!(await activeCall.innerText()).includes('undefined'));
  const gaps = await activeCall.innerText();
  check(['最近视频 · 4010 ms 前', '距音频写出', '50 ms', '207 ms', '70 ms'].every(v => gaps.includes(v)));
  const timed = activeCall.locator('.media-window');
  const staged = await timed.innerText();
  check(['1.250 秒', '25.6 fps', '共享编码 · main', '20.0 fps', '0.0 fps', '暂无采样', '仍在写旧分支', '207 ms', '8 帧', '平台侧核实']
    .every(v => staged.includes(v)), 'media stages did not share one interval or distinguish missing values');
  check(await timed.evaluate(node => node.scrollWidth <= node.clientWidth && document.documentElement.scrollWidth <= innerWidth));
  const fast = page.locator('.call[data-call="2"]');
  await fast.locator(':scope > summary').press('Enter');
  const fastStage = fast.locator('.media-window-stage[data-stage="output"]');
  check((await fastStage.innerText()).includes('20.0 fps') && !(await fastStage.innerText()).includes('慢写'));
  await fast.locator(':scope > summary').press('Enter');
  await captureLayout(page, 'playbacks');
  await activeCall.locator('.queue-detail summary').click();
  await page.evaluate(() => refreshStatus());
  check((await page.locator('.call[open] .queue-detail[open]').innerText()).includes('累计丢弃 4 帧'));
  check((await activeCall.locator('.metric').filter({hasText: '最长写入'}).innerText()).includes('310 ms'));
  check(await activeCall.locator('.queue-title').evaluate(node => node === document.activeElement));
  await page.evaluate(start => {
    const calls = Array.from({length: 64}, (_, i) => ({id: i + 1, started_unix_ms: start - i * 1000,
      source: 'camera-' + (i + 1), stage: 'closed', closed_ms: 850, video_frames: 3, queue: {peak_frames: 1}}));
    Object.assign(calls.at(-1), {reason: 'tcp_timeout', transport: 'tcp', tcp_failure: {
      frame_bytes: 2118124, written_bytes: 65044, video: true, keyframe: true,
      socket: {send_mss_bytes: 1296, congestion_window_bytes: 14256, timeouts: 0, send_window_bytes: 0, rtt_us: 820, retransmitted_bytes: 868, unacked_segments: 1, unsent_bytes: 0}
    }});
    showPlaybacks({playbacks: calls});
  }, callStart);
  check(await page.locator('.call').count() === 64);
  check(await page.locator('.call .call-line').count() === 1);
  const lastCall = page.locator('.call').last();
  await lastCall.locator(':scope > summary').press('Enter');
  await lastCall.locator('.call-line').waitFor();
  check(await page.locator('.call .call-line').count() === 2);
  const failure = await lastCall.innerText();
  check(['关键帧写入失败', '65044 / 2118124 字节', '对端接收窗口为零', '0.82 ms', '868 字节',
    '1296 字节', '14256 字节', '连接累计超时次数'].every(s => failure.includes(s)));
  check(!failure.includes('重传退避指数'));
  const timeouts = await lastCall.locator('.metric').filter({hasText:'连接累计超时次数'}).innerText();
  check(/\b0\b/.test(timeouts));
  const openWindow = await page.evaluate(() => tcpFailurePanel({frame_bytes:1000, written_bytes:0,
    socket:{send_window_bytes:64240, retransmitted_bytes:5184, backoff:0}}).textContent);
  check(openWindow.includes('接收窗口仍开放') && openWindow.includes('重传退避指数') && !openWindow.includes('连接累计超时次数'));
  check(await lastCall.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  await lastCall.locator(':scope > summary').press('Enter');
  await lastCall.locator('.call-line').waitFor({state: 'detached'});
  phase = '进程与分支资源、窄屏布局、采样寿命';
  await page.evaluate(() => navigate('resources'));
  await page.locator('.processing-row').waitFor();
  check(await page.locator('.encoder-charts .resource-chart').count() === 6);
  check((await page.locator('.encoder-charts').innerText()).includes('456.2 MiB'));
  check((await page.locator('.processing-row').innerText()).includes('自适应选帧已启用'));
  check(await page.locator('.processing-row .metric').count() === 0);
  check(await page.locator('.branch-queue').innerText() === '排队 4 帧');
  await page.locator('.processing-summary').press('Enter');
  await page.locator('.processing-detail .metric').first().waitFor();
  const processingText = await page.locator('.processing-row').innerText();
  check(['540 ms', '22 ms', '87 ms', '649 ms', '1320 ms'].every(value => processingText.includes(value)),
    'encoder startup timing stages were not displayed');
  check(processingText.includes('125.5%') && processingText.includes('当前处理延迟') &&
    processingText.includes('84 ms'));
  await page.evaluate(() => refreshStatus());
  check(await page.locator('.processing-row details[open]').count() === 1);
  await page.locator('.processing-row .queue-detail summary').click();
  await page.evaluate(() => refreshStatus());
  check(await page.locator('.processing-branch[open] .queue-detail[open]').count() === 1);
  await page.locator('.processing-summary').click();
  await page.evaluate(() => refreshStatus());
  check(await page.locator('.processing-branch[open]').count() === 0);
  await page.locator('.processing-summary').click();
  await page.evaluate(async () => {
    // Start the baseline at the latest poll even on slow runners where
    // several real samples arrived while opening the processing details.
    resourceHistory.splice(0, resourceHistory.length - 1);
    resourceHistory.at(-1).time -= 5000;
    resourceHistory.at(-1).cpu = 1.5;
    resourceHistory.at(-1).gcPauseMS = 11;
    await refreshStatus();
  });
  check(await page.locator('.resource-chart canvas').count() === 23);
  check(await page.locator('[data-measure=privateRSS] strong').textContent() === '20.0 MiB');
  check(await page.locator('[data-measure=gcLive] strong').textContent() === '3.8 MiB');
  check(await page.locator('[data-measure=released] strong').textContent() === '0.0 MiB');
  const memoryDetails = page.locator('.memory-details summary');
  await memoryDetails.press('Enter');
  check(await page.locator('[data-measure=peakRSS] strong').textContent() === '41.00 MiB');
  check(await page.locator('[data-measure=heapAllocRate] strong').textContent() === '0.75 MiB/s');
  check(await page.locator('[data-measure=heapFree] strong').textContent() === '0.00 MiB');
  await page.evaluate(() => refreshStatus());
  check(await page.locator('.memory-details[open]').count() === 1);
  check(await memoryDetails.evaluate(node => document.activeElement === node));
  check(await page.locator('#trend-previewViewers').isVisible());
  check(await page.locator('#trend-endpoints').isVisible() && await page.locator('#trend-threads').isVisible());
  check((await page.locator('.preview-charts').innerText()).includes('139.2 MiB'));
  const originalChart = await page.locator('#trend-cpu').elementHandle();
  await page.evaluate(() => {
    const sample = resourceHistory[0];
    resourceHistory.unshift({...sample, time: sample.time - 600000, cpu: 99});
  });
  const windowButtons = page.getByRole('group', {name: '采样时间范围'});
  await windowButtons.getByText('15 分钟', {exact: true}).click();
  check((await page.locator('#trend-cpu').locator('../..').innerText()).includes('峰值 99.0'));
  check((await page.locator('.resource-toolbar').innerText()).includes('采样中断 1 次'));
  await windowButtons.getByText('5 分钟', {exact: true}).click();
  check(await originalChart.evaluate(node => node === document.getElementById('trend-cpu')));
  check((await page.locator('#trend-cpu').locator('../..').innerText()).includes('变化 +3.0'));
  const [report] = await Promise.all([
    page.waitForEvent('download'),
    page.getByRole('button', {name: '导出采样', exact: true}).click()
  ]);
  const trend = JSON.parse(await fs.readFile(await report.path(), 'utf8'));
  check(trend.samples.every(sample => sample.cpu !== 99));
  check(trend.samples.at(-1).encoderRSS === 456.2 && trend.samples.at(-1).encoderCPU === 125.5);
  const latest = trend.samples.at(-1);
  check(latest.previewViewers === 5 && latest.previewWorkers === 2 && latest.previewCPU === 73.5 && latest.previewRSS === 139.2);
  check(latest.encoderQueue === 4 && latest.encoderLatencyMS === 84 && latest.adaptiveWorkers === 1);
  check(latest.gcIntervalMS === 1.25);
  check(latest.gcLive === 3.75 && latest.released === 0 && latest.privateRSS === 20 && latest.private === 56);
  check(latest.peakRSS === 41 && latest.peakPrivate === 57 && latest.goRetained === 22 && latest.heapFree === 0 &&
    latest.heapUnused === 1.25 && latest.heapStacks === 0.5 && latest.heapAllocRate === 0.75);
  check(latest.streaming === 1 && latest.inputKbps === 2048 && latest.gbSessions === 1);
  check(await page.locator('[data-load=gbSessions]').textContent() === '1');
  check(trend.samples.every(row => Object.values(row).every(value => typeof value === 'number')));
  await report.delete();
  const baseline = page.locator('#resource-baseline');
  await baseline.press('Enter');
  check(await baseline.textContent() === '清除基线');
  check(await page.evaluate(() => visibleResources().length === 1));
  await page.evaluate(async () => {
    resourceHistory.at(-1).time -= 5000;
    resourceHistory.at(-1).rss = 26;
    resourceHistory.at(-1).goRetained = 18;
    resourceHistory.at(-1).gbSessions = 0;
    resourceHistory.at(-1).encoderCPU = undefined;
    resourceHistory.at(-1).at -= 5000;
    await refreshStatus();
  });
  check(await baseline.evaluate(node => document.activeElement === node));
  check((await page.locator('#trend-rss').locator('../..').innerText()).includes('变化 +5.0'));
  const cursor = page.getByRole('slider', {name: '查看历史采样'});
  await cursor.press('Home');
  check(await page.locator('[data-measure=rss] strong').textContent() === '26.0 MiB');
  check(await page.locator('[data-measure=goRetained] strong').textContent() === '18.00 MiB');
  check(await page.locator('[data-measure=cpu] strong').textContent() === '4.5%');
  check(await page.locator('[data-measure=encoderCPU] strong').textContent() === '暂无数据');
  check(await page.locator('[data-load=gbSessions]').textContent() === '0');
  check(await page.locator('.resource-sample-note').isVisible());
  const branch = page.locator('.branch-history .branch-reading');
  check((await branch.innerText()).includes('camera-1 / main') && (await branch.innerText()).includes('84 ms'));
  check(await page.evaluate(() => {
    const original = branchHistory.get(inspectedSample);
    return original?.length === 1 && original[0].pid === 123 && original[0].queue === 4;
  }));
  await page.evaluate(() => refreshStatus());
  check(await cursor.evaluate(node => node === document.activeElement));
  check((await cursor.getAttribute('aria-valuetext')).includes('历史'));
  await captureLayout(page, 'resources');
  await page.getByRole('button', {name: '回到实时'}).click();
  check(await page.locator('[data-measure=rss] strong').textContent() === '31.0 MiB');
  check(await page.locator('[data-load=gbSessions]').textContent() === '1');
  check(await page.locator('.resource-sample-note').isHidden());
  check(await page.locator('.branch-history').isHidden());
  check(await page.locator('[data-measure=encoderCPU] strong').textContent() === '125.5%');
  await baseline.click();
  check(await page.evaluate(() => visibleResources().length >= 3 && !resourceBaseline));
  const scopes = page.getByRole('group', {name: '进程范围'});
  for (const [label, count] of [['滤镜编码', 6], ['预览解码', 4], ['网关', 13], ['全部', 23]]) {
    const scope = scopes.getByRole('button', {name: label, exact: true});
    await scope.focus();
    await scope.press('Enter');
    await page.evaluate(() => refreshStatus());
    check(await scope.getAttribute('aria-pressed') === 'true');
    check(await scope.evaluate(node => node === document.activeElement));
    check(await page.locator('.resource-chart canvas').count() === count);
  }
  const original = page.viewportSize();
  await page.setViewportSize({width: 320, height: 568});
  check(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth));
  await page.setViewportSize(original);
  check(await page.evaluate(() => {
    const sample = resourceHistory.at(-1);
    resourceHistory.push({...sample, time: sample.time - 2000});
    resourceBaseline = sample;
    sampleResources({running: true, resources: {cpu_percent: 0}, uptime_seconds: 1});
    return !resourceBaseline && !branchHistory.size && resourceHistory.length === 1 && resourceHistory[0].cpu === 0;
  }));
  check(await page.evaluate(() => {
    const workers = new Map(Array.from({length: 20}, (_, pid) => [pid, {pid, state: 'encoding', startup: {}, latency_ms: 90}]));
    for (let time = 0; time < 80; time++) sampleBranches({time}, workers);
    const last = [...branchHistory.values()].at(-1);
    const bounded = branchHistory.size === 60 && last.length === 16 && last[0].latency == null;
    sampleBranches({time: 301000}, new Map());
    return bounded && branchHistory.size === 0;
  }));
  await page.unroute('**/api/status');
  await page.evaluate(() => navigate('source'));
}

async function singleCamera(page, address, code, configFile) {
  phase = '单摄像机新建拼接、同源预设和遮罩';
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  await page.goto(address);
  await page.locator('#code').fill(code);
  await page.locator('#signin button[type=submit]').click();
  await page.locator('#workspace').waitFor();
  check(await page.locator('#sources button').count() === 1);
  await clickMenu(page, '#nav-toggle', '#add-composite');
  const views = page.locator('select[aria-label^="机位 "]');
  check(await views.count() === 2 && await views.first().inputValue() === 'single' && await views.last().inputValue() === 'single');
  await button(page, '添加遮罩').click();
  const mask = page.locator('section.panel').filter({has: page.getByRole('heading', {name: '隐私遮罩 · single'})});
  await mask.locator('[data-field=width_percent]').fill('44');
  const picker = page.getByLabel('同源布局预设');
  const chosen = () => page.evaluate(() => config.sources.at(-1).composite);
  const before = await chosen();
  const apply = button(page, '套用布局');
  await picker.selectOption({label: '全景与中心细节'});
  await apply.focus();
  await apply.press('Enter');
  const prompt = page.getByRole('dialog', {name: '套用同源布局'});
  await prompt.waitFor();
  check(await button(prompt, '取消').evaluate(el => document.activeElement === el));
  await page.keyboard.press('Escape');
  await prompt.waitFor({state: 'detached'});
  check(await apply.evaluate(el => document.activeElement === el));
  check(JSON.stringify(before) === JSON.stringify(await chosen()));
  for (const [label, count] of [['全景与中心细节',2], ['全景与三个细节',4], ['四个独立视角',4], ['原画与增强对照',2], ['实时与 5 秒前',2], ['画中画',2]]) {
    await picker.selectOption({label});
    await apply.click();
    await acceptAction(page, '套用同源布局');
    const plan = await chosen();
    check(plan.sources.length === count && plan.sources.every(id => id === 'single'));
    check(plan.tile_transforms.every(t => t.privacy_masks[0].width_percent === 44));
    if (label === '实时与 5 秒前') check(plan.tile_transforms[1].delay_seconds === 5);
    if (label === '原画与增强对照') check(plan.tile_transforms[1].contrast > 0);
    if (label === '全景与中心细节') check(plan.tile_transforms[1].crop_width_percent === 50);
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  const block = button(page, '定位画格 2 · single');
  await block.press('ArrowLeft');
  check((await chosen()).tile_transforms[1].x_percent === 64);
  const pos = await block.boundingBox();
  await page.mouse.move(pos.x + 6, pos.y + 6);
  await page.mouse.down();
  await page.mouse.move(pos.x - 20, pos.y - 15, {steps: 4});
  await page.mouse.up();
  check((await chosen()).tile_transforms[1].x_percent < 64);
  phase = '机位右键、键盘、触屏和原生输入菜单';
  const more = button(page, '画格 2，更多操作');
  await more.press('Shift+F10');
  const menu = page.getByRole('menu', {name: '画格 2'});
  await menu.waitFor();
  await page.keyboard.press('ArrowDown');
  check(await page.evaluate(() => document.activeElement.textContent === '调整裁剪'));
  await page.keyboard.press('Escape');
  check(await more.evaluate(node => document.activeElement === node));
  await page.locator('.composite-source small').nth(1).click({button:'right'});
  await menu.getByRole('menuitem', {name:'复制画格'}).click();
  check(await views.count() === 3);
  const copyMore = button(page, '画格 3，更多操作');
  if (page.viewportSize().width < 500) await copyMore.tap();
  else await copyMore.click();
  await page.getByRole('menuitem', {name:'移除画格'}).click();
  await acceptAction(page, '移除画格');
  check(await views.count() === 2);
  check(await views.first().evaluate(el => el.dispatchEvent(new MouseEvent('contextmenu', {bubbles: true, cancelable: true}))));
  await captureLayout(page, 'composite');
  phase = '单源拼接保存和重新加载';
  const persisted = await chosen();
  const directory = path.join(path.dirname(configFile), 'recordings');
  await button(page, '配置本地录像').click();
  const record = page.getByRole('switch', {name: '启用本地录像'});
  const recordingPath = page.locator('[data-field=directory]');
  await recordingPath.fill(directory);
  await record.press('Space');
  await page.getByRole('dialog', {name:'暂停本地录像'}).waitFor();
  await page.keyboard.press('Escape');
  check(await record.isChecked() && await recordingPath.inputValue() === directory);
  await record.press('Space');
  await acceptAction(page, '暂停本地录像');
  check(!await record.isChecked() && await recordingPath.inputValue() === directory);
  await button(page, 'RTSP 输出 (0)').click();
  await button(page, '新增拉流路径').click();
  await page.locator('[data-field=path]').fill('/live/pip');
  await page.locator('[data-field=username]').fill('reader');
  await page.locator('[data-field=password]').fill(randomUUID());
  phase = '独立暂停拉流、主动发布和来源，保留配置';
  const rtspSwitch = page.getByRole('switch', {name: '启用此 RTSP 输出', exact: true});
  await rtspSwitch.uncheck();
  const publishers = [
    ['RTSP', '新增主动发布', 'publish_url'],
    ['SRT', '新增 SRT 发布', 'url'],
    ['WHIP', '新增 WHIP 发布', 'url']
  ];
  const publisherURL = protocol => '$' + '{TEST_' + protocol + '_PUBLISH_ADDRESS}';
  const publishSwitch = protocol => page.getByRole('switch', {name: '启用此 ' + protocol + ' 输出', exact: true});
  for (const [protocol, add, field] of publishers) {
    if (protocol !== 'RTSP') await button(page, protocol + ' 输出 (0)').click();
    await button(page, add).click();
    await page.locator('#page [data-field=' + field + ']').fill(publisherURL(protocol));
    await publishSwitch(protocol).uncheck();
  }
  const gridEnabled = page.getByRole('switch', {name: '启用拼接源'});
  await gridEnabled.press('Space');
  await acceptAction(page, '暂停视频源');
  await clickMenu(page, '#nav-toggle', '#sources button:first-child');
  const sourceEnabled = page.getByRole('switch', {name: '启用此视频源'});
  await sourceEnabled.press('Space');
  const pauseSource = page.getByRole('dialog', {name: '暂停视频源'});
  await pauseSource.getByText(/暂停依赖拼接/).waitFor();
  await page.keyboard.press('Escape');
  check(await sourceEnabled.isChecked());
  await sourceEnabled.press('Space');
  await acceptAction(page, '暂停视频源');
  check(!await sourceEnabled.isChecked());
  const saving = page.waitForResponse('**/api/save');
  await page.locator('#save').click();
  const response = await saving;
  check(response.ok(), '单源拼接保存失败');
  await success(page, '已保存');
  check((await fs.readFile(configFile, 'utf8')).includes('/live/pip'));
  await page.reload();
  await page.locator('#code').fill(code);
  await page.locator('#signin button[type=submit]').click();
  await page.locator('#workspace').waitFor();
  check(!await sourceEnabled.isChecked());
  if (await page.locator('#nav-toggle').isVisible()) await page.locator('#nav-toggle').click();
  await page.locator('#sources button').last().click();
  check(!await gridEnabled.isChecked());
  await gridEnabled.check();
  await page.getByText('以下输入暂停时，本拼接也会暂停：single').waitFor();
  const restored = await chosen();
  check(restored.layout === 'free' && restored.sources.join(',') === 'single,single');
  check(restored.tile_transforms.every(t => t.privacy_masks[0].width_percent === 44));
  check(restored.tile_transforms[1].x_percent === persisted.tile_transforms[1].x_percent);
  check(!await record.isChecked() && await recordingPath.inputValue() === directory);
  await record.check();
  check(await recordingPath.inputValue() === directory);
  phase = '恢复来源后保留子输出暂停和各发布地址';
  await clickMenu(page, '#nav-toggle', '#sources button:first-child');
  await sourceEnabled.check();
  await clickMenu(page, '#nav-toggle', '#sources button:last-child');
  check(await gridEnabled.isChecked() && await record.isChecked());
  for (const [protocol, , field] of publishers) {
    if (protocol === 'RTSP') {
      await button(page, 'RTSP 输出 (2)').click();
      check(!await rtspSwitch.isChecked() && await page.locator('[data-field=path]').inputValue() === '/live/pip');
      await rtspSwitch.check();
      await page.getByLabel('选择 RTSP 输出', {exact: true}).selectOption({index: 1});
    } else {
      await button(page, protocol + ' 输出 (1)').click();
    }
    check(!await publishSwitch(protocol).isChecked());
    check(await page.locator('#page [data-field=' + field + ']').inputValue() === publisherURL(protocol));
    await publishSwitch(protocol).check();
  }
  const [restoredResponse] = await Promise.all([page.waitForResponse('**/api/save'), page.locator('#save').click()]);
  check(restoredResponse.ok());
  await success(page, '已保存');
  const restoredYAML = await fs.readFile(configFile, 'utf8');
  check(!restoredYAML.includes('disabled: true') && publishers.every(([protocol]) => restoredYAML.includes(publisherURL(protocol))));
  check(errors.length === 0);
  await page.close();
}

async function compositeTiles(page) {
  phase = '重复来源画格与独立色彩调整';
  await clickMenu(page, '#nav-toggle', '#add-composite');
  const tiles = page.locator('select[aria-label^="机位 "]');
  check(await tiles.count() === 2);
  const firstSource = await tiles.nth(0).inputValue();
  check(await tiles.nth(1).inputValue() !== firstSource);
  await tiles.nth(1).selectOption(firstSource);
  const audioSource = page.locator('[data-field=audio_source]');
  check(await audioSource.count() === 1);
  check(await audioSource.locator('option').first().textContent() === '静音（默认）');
  await audioSource.selectOption(firstSource);
  check(await audioSource.inputValue() === firstSource, 'composite audio source was not selectable');
  check(await page.locator('[data-field=brightness]').count() === 2);
  check(await page.locator('[data-field=contrast]').count() === 2);
  check(await page.locator('[data-field=saturation]').count() === 2);
  await button(page, '画格 2').click();
  await page.locator('[data-field=brightness]').nth(1).fill('0.2');
  await button(page, '删除拼接源').click();
  await acceptAction(page);
}

async function outputForms(page) {
  const focused = locator => locator.evaluate(node => document.activeElement === node);
  const desktop = page.viewportSize().width > 900;
  const previousWidth = page.viewportSize();
  if (!desktop) await page.setViewportSize({width: 320, height: 568});
  try {
    for (const [protocol, add, field, description] of [
      ['RTSP', '新增主动发布', 'publish_url', '主动发布'],
      ['SRT', '新增 SRT 发布', 'url', '私有映射'],
      ['WHIP', '新增 WHIP 发布', 'url', '接收端 SDP']
    ]) {
      const empty = button(page, protocol + ' 输出 (0)');
      await empty.press('Enter');
      check(await focused(empty), protocol + ' tab lost focus');
      check((await page.locator('#page').innerText()).includes(description));
      const create = button(page, add);
      const selector = page.getByLabel('选择 ' + protocol + ' 输出', {exact: true});
      const address = page.locator('#page [data-field=' + field + ']');
      const placeholder = '$' + '{TEST_' + protocol + '_ADDRESS}';
      await create.click();
      check(await focused(address) && await address.getAttribute('type') === 'password');
      await address.fill(placeholder);
      await create.click();
      check(await focused(address) && await address.inputValue() === '');
      check(await selector.locator('option').count() === 2);
      await selector.selectOption({index: 0});
      check(await focused(selector) && await address.inputValue() === placeholder);
      check(!(await selector.innerText()).includes(placeholder));
      const enabled = page.getByRole('switch', {name: '启用此 ' + protocol + ' 输出', exact: true});
      await enabled.uncheck();
      check((await selector.locator('option:checked').textContent()).endsWith('已停用'));
      check(await address.inputValue() === placeholder);
      await enabled.check();
      check(!(await selector.locator('option:checked').textContent()).endsWith('已停用'));
      check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
      await captureLayout(page, 'outputs-' + protocol);
      const remove = button(page, '删除输出');
      await remove.press('Enter');
      await page.keyboard.press('Escape');
      check(await focused(remove) && await address.inputValue() === placeholder);
      for (const remaining of [1, 0]) {
        await remove.click();
        await acceptAction(page, '删除 ' + protocol + ' 输出');
        await button(page, protocol + ' 输出 (' + remaining + ')').waitFor();
        check(await focused(remaining ? selector : page.locator('#page .panel button').first()));
      }
    }
  } finally {
    if (!desktop) await page.setViewportSize(previousWidth);
  }
}

async function settings(page, uploadLogo) {
  phase = '摄像机重连、GB 目标和凭据脱敏';
  await page.evaluate(() => navigate('source', 0));
  await page.locator('[data-field=min_seconds]').fill('3');
  const primaryProbe = page.locator('[data-field=primary_probe_seconds]');
  const primaryProbeCount = await primaryProbe.count();
  const primaryProbeValue = primaryProbeCount ? await primaryProbe.inputValue() : '';
  check(primaryProbeCount === 1 && primaryProbeValue === '30',
    'backup source did not expose the 30-second primary recovery probe default: ' + JSON.stringify({count: primaryProbeCount,
      value: primaryProbeValue, backup: await page.evaluate(() => ({stored: config.sources[0]._stored, present: Boolean(config.sources[0].backup_url)}))}));
  await button(page, '移除备用地址').click();
  check(await primaryProbe.count() === 0, 'primary probe remained visible after removing the backup address');
  await page.locator('[data-field=backup_url]').fill('rtsp://127.0.0.1:8554/re-added-backup');
  check(await primaryProbe.count() === 1 && await primaryProbe.inputValue() === '30',
    'adding a backup address did not reveal the default probe interval');
  await primaryProbe.fill('60');
  await page.getByRole('switch', {name: '启用内存历史索引', exact: true}).click();
  check(await page.locator('[data-field=seconds]').inputValue() === '30');
  check(await page.locator('[data-field=max_mib]').inputValue() === '64');
  check(await page.locator('[data-field=max_frames]').inputValue() === '5000');
  phase = '多协议输出添加、切换、删除与键盘焦点';
  await outputForms(page);
  await button(page, 'GB28181 目标 (2)').press('Enter');
  check(await page.locator('.tabs [aria-current=page]').evaluate(node => node === document.activeElement));
  await page.getByLabel('选择 GB28181 目标').selectOption({index: 1});
  check(await page.getByLabel('选择 GB28181 目标').evaluate(node => node === document.activeElement));
  phase = 'GB 单目标与批量启停保留时段';
  const enabled = page.getByRole('switch', {name: '启用此平台', exact: true});
  const schedule = page.getByRole('switch', {name: '按时段注册', exact: true});
  await schedule.check();
  await page.locator('[data-field=start]').fill('08:30');
  await enabled.press('Space');
  check(!(await enabled.isChecked()) && await schedule.isChecked());
  const targets = page.getByLabel('选择 GB28181 目标');
  check((await targets.locator('option:checked').textContent()).endsWith('已停用'));
  await button(page, '全部停用').click();
  await page.keyboard.press('Escape');
  check(await targets.locator('option').filter({hasText: '已停用'}).count() === 1);
  await button(page, '全部停用').click();
  await acceptAction(page, '全部停用');
  check(await targets.locator('option').filter({hasText: '已停用'}).count() === 2);
  check(await targets.evaluate(node => document.activeElement === node));
  await button(page, '全部启用').click();
  await acceptAction(page, '全部启用');
  check(await enabled.isChecked() && await page.locator('[data-field=start]').inputValue() === '08:30');
  await enabled.uncheck();
  await captureLayout(page, 'gb-disabled');
  const password = page.locator('[data-field=password]');
  check(await password.inputValue() === '');
  check(await password.getAttribute('placeholder') === '已设置 · 留空保留');
  await page.locator('[data-field=name]').fill('Camera B');
  phase = 'SIP、RTP 和低配参数';
  await clickMenu(page, '#nav-toggle', '#network');
  await page.locator('[data-field=listen_address]').fill('127.0.0.1:5061');
  await page.locator('[data-field=rtp_port_min]').fill('30010');
  const settingsNav = page.getByRole('navigation', {name: '设置分区'});
  async function checkJump(action, title, section = title) {
    await action.press('Enter');
    check(await button(settingsNav, section).getAttribute('aria-current') === 'location',
      'settings current section did not follow ' + title);
    check(await page.getByRole('heading', {name: title, exact: true}).evaluate(node => {
      const rect = node.getBoundingClientRect();
      const toolbar = document.querySelector('.toolbar').getBoundingClientRect();
      const nav = document.querySelector('.settings-links').getBoundingClientRect();
      return document.activeElement === node && nav.top >= toolbar.bottom - 1 &&
        rect.top >= nav.bottom - 1 && rect.bottom <= innerHeight;
    }), 'settings heading is hidden by toolbar or section navigation ' + title);
  }
  for (const section of ['资源与日志', '自动化与数据', '消息与告警']) {
    await checkJump(button(settingsNav, section), section);
  }
  await checkJump(button(page, '跳到 Webhook'), 'Webhook 告警', '消息与告警');
  await checkJump(button(settingsNav, '连接与端口'), '连接与端口');
  check(await page.locator('[data-field=rtp_port_min]').inputValue() === '30010');
  await captureLayout(page, 'network');
  await checkNavigation(page, '#network');
  await branding(page, uploadLogo);
  await clickMenu(page, '#nav-toggle', '#network');
  await page.getByLabel('资源模式').selectOption('极简');
  await button(page, '填入建议值').click();
  await success(page, '资源参数已填入');
  check(await page.locator('[data-field=memory_limit_mib]').inputValue() === '64');
  check(await page.locator('[data-field=max_procs]').inputValue() === '1');
  check(await page.locator('[data-field=filter_max_workers]').inputValue() === '1');
}

async function brandPixel(page, selector, expected) {
  await page.waitForFunction(({selector, expected}) => {
    const image = document.querySelector(selector);
    if (!image?.complete || !image.naturalWidth) return false;
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 1;
    const ctx = canvas.getContext('2d');
    ctx.drawImage(image, 0, 0, 1, 1);
    const pixel = ctx.getImageData(0, 0, 1, 1).data;
    return expected.every((value, i) => Math.abs(pixel[i] - value) < 12);
  }, {selector, expected});
}

async function checkBrandControls(page) {
  check(await page.evaluate(() => {
    if (document.documentElement.scrollWidth > innerWidth) return false;
    if (!matchMedia('(pointer: coarse)').matches) return true;
    const controls = document.querySelectorAll('.toolbar button, #sidebar :is(button, input), .brand-header button, .brand-forms :is(button, input, select)');
    return [...controls].every(node => {
      const rect = node.getBoundingClientRect();
      return !node.getClientRects().length || rect.width >= 44 && rect.height >= 44;
    });
  }), 'brand or navigation layout overflowed or a touch target was smaller than 44 px');
}

async function checkBrandNavigation(page) {
  phase = '首屏、导航搜索及键盘焦点';
  for (const theme of ['light', 'dark']) {
    check(await page.locator('html').evaluate(node => node.classList.contains('dark')) === (theme === 'dark'));
    check(await page.locator('.toolbar .brand-name').evaluate(node => node.scrollWidth <= node.clientWidth),
      'the default product name is clipped');
    await checkBrandControls(page);
    await captureLayout(page, 'navigation-source-' + theme);
    if (await page.locator('#nav-toggle').isVisible()) {
      await page.locator('#nav-toggle').click();
      await checkBrandControls(page);
      await captureLayout(page, 'navigation-drawer-' + theme);
      await page.keyboard.press('Escape');
    }
    await page.locator('#theme').click();
  }
  if (await page.locator('#nav-collapse').isVisible()) {
    await page.locator('#nav-collapse').click();
    check(await page.locator('#sidebar').isHidden());
  }
  const search = page.locator('#quick-find');
  for (const selectResult of [false, true]) {
    await page.keyboard.press('Control+k');
    check(await search.evaluate(node => node === document.activeElement));
    await search.fill('品牌');
    if (selectResult) {
      await page.keyboard.press('ArrowDown');
      check(await button(page.locator('#quick-results'), '品牌与外观').evaluate(node => node === document.activeElement));
      await checkBrandControls(page);
      await captureLayout(page, 'navigation-search');
    }
    await page.keyboard.press('Enter');
    check(await page.locator('#branding').getAttribute('aria-current') === 'page');
    check(await page.locator('#page h1').evaluate(node => node === document.activeElement));
    check(await page.locator('#quick-results').isHidden());
  }
  await checkNavigation(page, '#branding');
}

async function branding(page, uploadLogo) {
  phase = '品牌入口与双预览布局';
  if (page.viewportSize().width <= 700) {
    check(await page.locator('#brand-settings').isHidden());
    await page.locator('#more-toggle').tap();
    check(await page.locator('#config-tools #brand-settings').textContent() === '品牌与外观');
    await checkBrandControls(page);
  }
  check(await page.locator('#brand-settings .brand-settings-label').isVisible(), 'brand settings has no visible label');
  const brandingButton = page.getByRole('button', {name: '设置名称与 Logo'});
  if (page.viewportSize().width < 700) {
    const rect = await brandingButton.boundingBox();
    check(rect && rect.width >= 44 && rect.height >= 44, 'brand settings touch target is too small');
    await brandingButton.tap();
  } else {
    await brandingButton.press('Enter');
  }
  check(await page.getByRole('heading', {name: '品牌与外观'}).evaluate(node => node === document.activeElement));
  const originalViewport = page.viewportSize();
  if (originalViewport.width < 700) {
    await page.setViewportSize({width: 320, height: originalViewport.height});
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth &&
      [...document.querySelectorAll('.brand-preview-card')].every(node => node.getBoundingClientRect().width >= 260)),
    'brand previews do not fit the narrow mobile layout');
    await page.setViewportSize(originalViewport);
  }
  check(await page.locator('.brand-preview-card').count() === 2, 'workbench and login previews must remain independent');
  await checkBrandControls(page);
  await page.locator('[data-field=name]').last().fill('StreamBridge 值守台');
  check(await page.locator('#edit-state').evaluate(node => {
    const rect = node.getBoundingClientRect();
    return node.textContent === '有未保存的更改' && parseFloat(getComputedStyle(node).fontSize) >= 12 &&
      rect.left >= 0 && rect.right <= innerWidth && rect.bottom <= document.querySelector('.toolbar').getBoundingClientRect().bottom;
  }), 'configuration draft state is unreadable');
  const accent = page.getByRole('textbox', {name: '品牌色', exact: true});
  await page.locator('label[for=brand-accent]').click();
  check(await accent.evaluate(node => node === document.activeElement));
  const swatch = page.getByLabel('选择品牌色', {exact: true});
  await swatch.fill('#804f36');
  check(await accent.inputValue() === '#804f36');
  await accent.fill('#03584f');
  check(await swatch.inputValue() === '#03584f');
  await page.locator('[data-field=theme]').selectOption('light');
  for (const density of ['compact', 'comfortable', 'normal']) {
    await page.locator('[data-field=density]').selectOption(density);
    check(await page.locator('html').getAttribute('data-density') === density);
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  phase = '工作台与登录页 Logo 独立上传和公开尺寸限制';
  const logoSelect = page.getByLabel('选择 Logo', {exact: true});
  const loginLogo = page.getByLabel('选择登录页 Logo', {exact: true});
  await logoSelect.selectOption('logo.png');
  await brandPixel(page, '.toolbar .brand-logo', [0, 128, 128]);
  await page.locator('input[aria-label="选择 Logo 文件"]').setInputFiles(uploadLogo);
  await button(page, '上传 Logo').click();
  await page.waitForFunction(() => document.querySelector('select[aria-label="选择 Logo"]')?.value === 'brand-upload.png');
  check(await logoSelect.inputValue() === 'brand-upload.png', 'uploaded Logo was not selected');
  await brandPixel(page, '.toolbar .brand-logo', [255, 0, 0]);
  await brandPixel(page, '.workspace-sample .brand-logo', [255, 0, 0]);
  check(await page.locator('.login-sample .brand-logo').count() === 0, 'private Logo became public');
  phase = '拖放 Logo、移除和恢复默认标识';
  const dropImage = (await fs.readFile(path.join(path.dirname(uploadLogo), 'login-drop.png'))).toString('base64');
  await page.locator('.branding-logo-picker').nth(1).locator('.choose-logo').evaluate((node, encoded) => {
    const bytes = Uint8Array.from(atob(encoded), character => character.charCodeAt(0));
    const transfer = new DataTransfer();
    transfer.items.add(new File([bytes], 'login-drop.png', {type: 'image/png'}));
    node.dispatchEvent(new DragEvent('drop', {bubbles: true, cancelable: true, dataTransfer: transfer}));
  }, dropImage);
  await page.waitForFunction(() => document.querySelector('select[aria-label="选择登录页 Logo"]')?.value === 'login-drop.png');
  await brandPixel(page, '.login-sample .brand-logo', [0, 0, 255]);
  await button(page.locator('.branding-logo-picker').first(), '移除 Logo').click();
  check(await logoSelect.inputValue() === '', 'removing the workbench Logo did not restore the built-in mark');
  await page.locator('.workspace-sample .brand-logo').waitFor({state: 'detached'});
  await brandPixel(page, '.login-sample .brand-logo', [0, 0, 255]);
  await button(page.locator('.branding-logo-picker').last(), '移除 Logo').click();
  check(await loginLogo.inputValue() === '');
  await page.locator('.login-sample .brand-logo').waitFor({state: 'detached'});
  await logoSelect.selectOption('brand-upload.png');
  await page.locator('.workspace-sample .brand-logo').waitFor();
  await loginLogo.selectOption('logo.png');
  const loginFile = page.getByLabel('选择登录页 Logo 文件', {exact: true});
  await loginFile.setInputFiles(path.join(path.dirname(uploadLogo), 'wide-login.png'));
  await button(page, '上传登录页 Logo').click();
  await page.getByRole('status').filter({hasText: '图片已导入素材库'}).waitFor();
  check(await loginLogo.inputValue() === 'logo.png');
  check(await loginLogo.locator('option[value="wide-login.png"]').isDisabled());
  check(await logoSelect.locator('option[value="wide-login.png"]').isEnabled());
  await loginFile.setInputFiles(path.join(path.dirname(uploadLogo), 'login-upload.png'));
  await button(page, '上传登录页 Logo').click();
  await page.waitForFunction(() => document.querySelector('select[aria-label="选择登录页 Logo"]')?.value === 'login-upload.png');
  check(await logoSelect.inputValue() === 'brand-upload.png', 'public upload replaced the workspace Logo');
  await page.locator('[data-field=login_name]').fill('北区视频中心');
  await page.locator('[data-field=login_title]').fill('值班登录');
  await page.locator('[data-field=login_description]').fill('使用当前网关的登录码');
  await brandPixel(page, '.login-sample .brand-logo', [0, 255, 0]);
  await brandPixel(page, '.workspace-sample .brand-logo', [255, 0, 0]);
  check(await page.locator('.login-sample h3').innerText() === '值班登录');
  await button(page, '预览品牌设置').click();
  check(await page.getByRole('region', {name: '品牌预览'}).evaluate(node => {
    const top = node.getBoundingClientRect().top;
    const toolbarBottom = document.querySelector('.toolbar').getBoundingClientRect().bottom;
    return node === document.activeElement && top >= toolbarBottom && top < innerHeight;
  }), 'the preview jump did not focus the visible preview');
  check(await page.title() === 'StreamBridge 值守台 · 工作台');
  check(await page.locator('.toolbar .brand').innerText() === 'StreamBridge 值守台');
  await captureLayout(page, 'branding');
  await page.locator('#theme').click();
  check(await page.locator('html.dark').count() === 1);
  check(await page.locator('.login-sample .sample-submit').evaluate(node => {
    const style = getComputedStyle(node);
    return style.backgroundColor === 'rgb(3, 88, 79)' && style.color === 'rgb(255, 255, 255)';
  }));
  await captureLayout(page, 'branding-dark');
  await page.locator('#theme').click();
  await button(page, '恢复默认品牌').click();
  check(await page.locator('[data-field=name]').last().inputValue() === '' &&
    await page.locator('[data-field=login_title]').last().inputValue() === '' &&
    await logoSelect.inputValue() === '' && await loginLogo.inputValue() === '',
  'restoring brand defaults did not clear names and Logo selections');
  await page.locator('[data-field=name]').last().fill('StreamBridge 值守台');
  await page.locator('[data-field=accent]').last().fill('#03584f');
  await page.locator('[data-field=theme]').last().selectOption('light');
  await page.locator('[data-field=login_name]').last().fill('北区视频中心');
  await page.locator('[data-field=login_title]').last().fill('值班登录');
  await page.locator('[data-field=login_description]').last().fill('使用当前网关的登录码');
  await logoSelect.selectOption('brand-upload.png');
  await loginLogo.selectOption('login-upload.png');
  phase = '素材目录不可用时的禁用原因';
  await page.route('**/api/assets', route => route.fulfill({status: 200, json: {
    enabled: true, available: false, import_enabled: false, reason: 'directory_not_configured', items: []
  }}));
  await button(page, '刷新素材').first().click();
  await page.getByRole('status').filter({hasText: '素材目录未配置'}).first().waitFor();
  check(await logoSelect.isDisabled(), 'Logo selection must be disabled without the controlled assets directory');
  await page.unroute('**/api/assets');
  await button(page, '刷新素材').first().click();
  await page.waitForFunction(() => !document.querySelector('select[aria-label="选择 Logo"]')?.disabled);
}

async function exerciseBranding(page, address, config, code, marker, uploadLogo) {
  await page.goto(address);
  await login(page, code, marker);
  await checkBrandNavigation(page);
  await branding(page, uploadLogo);
  phase = '保存并核对独立品牌资源';
  await page.locator('#save').click();
  await success(page, '已保存');
  const saved = await fs.readFile(config, 'utf8');
  check(saved.includes('logo_file: brand-upload.png') && saved.includes('login_logo_file: login-upload.png') && !saved.includes(code));
  await page.reload();
  await brandPixel(page, '#login .brand-logo', [0, 255, 0]);
  check(!await page.locator('html').evaluate(node => node.classList.contains('dark')), 'saved light theme was not applied at login');
  check(await page.locator('#login .brand').innerText() === '北区视频中心');
  check(await page.locator('#login-title').innerText() === '值班登录');
  check(await page.locator('#login-description').innerText() === '使用当前网关的登录码');
  check(await page.title() === '北区视频中心 · 登录');
  const brand = await page.request.get(address + '/login-brand.json');
  const publicBrand = await brand.json();
  check(publicBrand.logo && publicBrand.name === '北区视频中心' && !JSON.stringify(publicBrand).includes('brand-upload.png'));
  const privateLogo = await page.request.get(address + '/api/assets/content?file=brand-upload.png', {headers: {Origin: address}});
  check([401, 403].includes(privateLogo.status()), 'public visitor can access the workspace logo');
  await captureLayout(page, 'login');
  await rejectLogin(page);
  phase = '重新登录检查双 Logo 及文本回读';
  await login(page, code, marker);
  phase = '重新登录检查工作台 Logo 像素';
  await brandPixel(page, '.toolbar .brand-logo', [255, 0, 0]);
  if (page.viewportSize().width <= 700) await page.locator('#more-toggle').tap();
  await page.getByRole('button', {name: '设置名称与 Logo'}).click();
  phase = '重新登录检查工作台预览 Logo 像素';
  await brandPixel(page, '.workspace-sample .brand-logo', [255, 0, 0]);
  phase = '重新登录检查登录页预览 Logo 像素';
  await brandPixel(page, '.login-sample .brand-logo', [0, 255, 0]);
  check(await page.getByLabel('选择 Logo', {exact: true}).inputValue() === 'brand-upload.png');
  check(await page.getByLabel('选择登录页 Logo', {exact: true}).inputValue() === 'login-upload.png');
  phase = '长中文、系统主题切换及离开品牌页时释放资源';
  const longName = '现场安全值班与视频调度中心'.repeat(2);
  const longTitle = '华北地区视频巡检与运行监控工作台'.repeat(2);
  const longDescription = '输入由值班管理员提供的登录码，查看本地网关中的摄像机、实时画面和运行状态。'.repeat(2);
  await page.locator('[data-field=name]').fill(longName);
  await page.locator('[data-field=login_name]').fill(longName);
  await page.locator('[data-field=login_title]').fill(longTitle);
  await page.locator('[data-field=login_description]').fill(longDescription);
  await page.locator('[data-field=theme]').selectOption('system');
  await page.locator('#save').click();
  await success(page, '已保存');
  const sampleURL = await page.locator('.login-sample .brand-logo').getAttribute('src');
  await clickMenu(page, '#nav-toggle', '#network');
  check(await page.evaluate(async url => {
    if ([...logoSlots.keys()].some(node => !node.isConnected || node.closest('#page'))) return false;
    try { await fetch(url); return false; }
    catch { return true; }
  }, sampleURL), 'the sample image URL or slot survived leaving the branding page');
  await page.emulateMedia({colorScheme: 'dark'});
  await page.reload();
  await brandPixel(page, '#login .brand-logo', [0, 255, 0]);
  check(await page.locator('html').evaluate(node => node.classList.contains('dark')));
  check(await page.locator('#login-title').innerText() === longTitle && await page.locator('#login-description').innerText() === longDescription);
  check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth &&
    document.querySelector('#login-title').scrollWidth <= document.querySelector('#login-title').clientWidth &&
    document.querySelector('#login-description').scrollWidth <= document.querySelector('#login-description').clientWidth &&
    document.querySelector('#code') === document.activeElement));
  await page.keyboard.press('Tab');
  check(await page.locator('#signin button').evaluate(node => node === document.activeElement));
  await captureLayout(page, 'login-dark-long');
  await page.emulateMedia({colorScheme: 'light'});
  await page.waitForFunction(() => !document.documentElement.classList.contains('dark'));
}

async function download(page, name, click) {
  const [file] = await Promise.all([page.waitForEvent('download'), click()]);
  check(file.suggestedFilename() === name);
  return fs.readFile(await file.path());
}

async function addLayers(page, directory) {
  const uploaded = {};
  async function upload(type, original, name, field) {
    const picker = editor.locator('.director-asset-picker');
    const file = picker.getByLabel('导入本地素材');
    const send = button(picker, '上传并选用');
    const before = await field.inputValue();
    const mimeType = type === 'image' ? 'image/png' : 'video/mp4';
    phase = '拒绝损坏素材 ' + type;
    await file.setInputFiles({name, mimeType, buffer:Buffer.from('invalid')});
    await send.click();
    await picker.locator('[role=status].danger').waitFor();
    check(await field.inputValue() === before, 'invalid file changed the current selection');
    phase = '选用有效素材 ' + type;
    const source = path.join(directory, original);
    const buffer = await fs.readFile(source);
    await file.setInputFiles({name, mimeType, buffer});
    await send.click();
    await picker.getByText('已选用 ', {exact:false}).filter({hasText:/-[0-9a-f]{16}\./}).waitFor();
    const stored = await field.inputValue();
    check(stored !== original && stored !== name && (await fs.readFile(source)).equals(buffer));
    check((await fs.readFile(path.join(directory,stored))).equals(buffer));
    await button(page, '撤销').click();
    check(await field.inputValue() === before, 'undo upload selection');
    await button(page, '重做').click();
    check(await field.inputValue() === stored, 'redo upload selection');
    uploaded[type] = stored;
  }
  await button(page, '新增模板').click();
  const picker = page.getByLabel('新图层类型');
  const list = page.locator('.layer-list button:not(.object-more)');
  const editor = page.locator('.layer-editor');
  check(await picker.locator('option').count() === layers.length);
  for (const [index, type] of layers.entries()) {
    phase = '添加图层 ' + type;
    await picker.selectOption(type);
    await button(page, '添加图层').click();
    check(await list.count() === index + 1);
    check(await list.last().getAttribute('aria-current') === 'true');
    check(await list.last().evaluate(node => {
      const strip = node.closest('.layer-list').getBoundingClientRect();
      const box = node.getBoundingClientRect();
      return box.left >= strip.left - 1 && box.right <= strip.right + 1;
    }), 'selected layer outside the visible strip: ' + type);
    check(await editor.locator('h3').innerText() === await picker.locator('option:checked').innerText());
    await checkControlGeometry(page, true);
    if (type === 'resize') {
      await editor.locator('[data-field=width]').fill('96');
      await editor.locator('[data-field=height]').fill('54');
      check(await page.evaluate(() => {
        const geometry = layerGeometry([{type: 'resize', width: 960, height: 540},
          {type: 'crop', x: 20, y: 10, width: 640, height: 360}], 2, 1920, 1080);
        const point = geometry.transform.transformPoint({x: 80, y: 60});
        return geometry.width === 640 && geometry.height === 360 && point.x === 20 && point.y === 20;
      }), 'resize and crop positions diverged');
    }
    if (type === 'text') {
      const json = editor.getByRole('switch', {name: '按 JSON 字段显示'});
      await json.click();
      if (await page.locator('.action-dialog').count()) await acceptAction(page, '改用 JSON 数据');
      const path = editor.locator('[data-field=field]');
      const binding = editor.locator('[data-field=variable]');
      await binding.fill('camera:temperature');
      check(await path.inputValue() === 'value' && !await path.isEditable());
      await captureLayout(page, 'variable-binding');
      await binding.fill('');
      check(await path.inputValue() === 'sensor.temperature' && await path.isEditable());
      await json.click();
      await editor.locator('textarea').fill('StreamBridge 本地测试');
    }
    if (type === 'image') {
      await editor.getByPlaceholder('logo.png').fill('logo.png');
      await upload('image', 'logo.png', '图像.png', editor.getByPlaceholder('logo.png'));
      await page.getByRole('switch', {name: '全画幅背景（等比 contain）', exact: true}).evaluate(node => {
        node.checked = true;
        node.dispatchEvent(new Event('change', {bubbles: true}));
      });
      await page.getByText('图片按原比例居中填入当前画面', {exact: false}).waitFor();
      check(await editor.locator('[data-field=width], [data-field=height], [data-field=x]').count() === 0);
      await page.getByRole('switch', {name: '全画幅背景（等比 contain）', exact: true}).evaluate(node => {
        node.checked = false;
        node.dispatchEvent(new Event('change', {bubbles: true}));
      });
      await editor.locator('[data-field=x]').waitFor();
    }
    if (type === 'video') {
      const picker = editor.getByRole('combobox', {name: '全屏插播视频素材'});
      await upload('video', 'test.mp4', 'test.mp4', picker);
      const audio = editor.locator('select[data-field=audio]');
      for (const mode of ['camera', 'mute', 'asset', 'mix', '']) {
        await audio.selectOption(mode);
        check(await audio.inputValue() === mode);
      }
      check(await editor.locator('canvas').count() === 0);
    }
    if (type === 'widget') {
      await editor.locator('[data-field=variable]').fill('business:load');
      await editor.locator('[data-field=kind]').selectOption('progress');
      check(await editor.locator('[data-field=variable]').inputValue() === 'business:load');
    }
    if (type === 'mask') {
      const locator = page.locator('.filter-positioning canvas');
      await locator.click({position: {x: 100, y: 70}});
      check(Number(await editor.locator('[data-field=x]').inputValue()) > 0);
      check(Number(await editor.locator('[data-field=y]').inputValue()) > 0);
      const x = Number(await editor.locator('[data-field=x]').inputValue());
      const percent = editor.getByRole('switch', {name: '百分比定位', exact: true});
      await percent.click();
      check(Math.abs(Number(await editor.locator('[data-field=x_percent]').inputValue()) - x / 19.2) < .01);
      await percent.click();
      check(Number(await editor.locator('[data-field=x]').inputValue()) === x);
      await captureLayout(page, 'mask');
    }
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  phase = '键盘选择与图层定位';
  const jump = page.getByLabel('定位图层', {exact: true});
  await list.last().press('Home');
  check(await jump.inputValue() === '0');
  await list.first().press('ArrowRight');
  check(await jump.inputValue() === '1');
  await jump.selectOption(String(layers.length - 1));
  check(await list.last().getAttribute('aria-current') === 'true');
  check(await page.locator('.filter-layer-dock .layer-list').evaluate(strip => {
    const bounds = strip.getBoundingClientRect();
    return [...strip.children].every(item => {
      const box = item.getBoundingClientRect();
      return box.right <= bounds.left + 1 || box.left >= bounds.right - 1 ||
        (box.left >= bounds.left - 1 && box.right <= bounds.right + 1);
    });
  }), 'incomplete card at the end of the layer strip');
  check(await page.evaluate(() => {
    const inspector = document.querySelector('.filter-inspector').getBoundingClientRect();
    const schedule = document.querySelector('.filter-schedule').getBoundingClientRect();
    return Math.abs(schedule.top - inspector.bottom - 12) < 1;
  }), 'schedule should follow the layer controls');
  phase = '撤销、重做、排序、锁定、复制和粘贴';
  await button(page, '撤销').click();
  check(await list.count() === layers.length - 1);
  await button(page, '重做').click();
  check(await list.count() === layers.length);
  await button(editor, '上移').click();
  check(await list.nth(layers.length - 2).getAttribute('aria-current') === 'true');
  await button(editor, '下移').click();
  await button(editor, '锁定').click();
  check(await button(editor, '删除').isDisabled());
  await button(editor, '解锁').click();
  check(await button(editor, '删除').isEnabled());
  const enabled = page.locator('.layer-list [role=switch]').last();
  await enabled.click();
  check(!await enabled.isChecked());
  await enabled.click();
  check(await enabled.isChecked());
  await button(page, '复制').click();
  await button(page, '粘贴').click();
  check(await list.count() === layers.length + 1);
  await button(page, '撤销').click();
  check(await list.count() === layers.length);
  return uploaded;
}

async function exercise(page, address, config, code, marker, testLAN, uploadLogo) {
  phase = '登录和主题切换';
  await page.goto(address);
  await login(page, code, marker);
  check(await page.locator('#page [data-field=queue_max_kib]').inputValue() === '2048' &&
    await page.locator('#page [data-field=queue_max_ms]').inputValue() === '500',
  'the workbench did not show the bounded default queue budgets');
  if (testLAN) await lanPreview(page, code);
  await expandedPTSStatus(page);
  await compositeTiles(page);
  check(await page.locator('html.dark').count() === 0);
  await page.locator('#theme').click();
  check(await page.locator('html.dark').count() === 1);
  await settings(page, uploadLogo);
  phase = '打开滤镜模板';
  await clickMenu(page, '#nav-toggle', '#filters');
  const browse = button(page, '浏览预设');
  const sourceID = await page.evaluate(() => {
    $('reload').hidden = false;
    return config.sources[sourceIndex].id;
  });
  let measuredFPS = 12.5;
  await page.route('**/api/status', route => route.fulfill({json: {running: true, sources: [
    {id: 'other', state: 'streaming', width: 1920, height: 1080, fps: 30},
    {id: sourceID, state: 'streaming', width: 2560, height: 1440, fps: measuredFPS}
  ]}}));
  await browse.click();
  const catalog = page.getByRole('dialog', {name: '滤镜预设'});
  await catalog.waitFor();
  const presetCards = page.locator('.preset-card');
  check(await presetCards.count() === 13);
  const inputProfile = catalog.getByLabel('估算输入规格');
  const estimate = catalog.getByLabel('单分支像素率估算');
  await presetCards.filter({hasText: '低带宽 360p'}).click();
  await button(page, '读取当前源').click();
  await catalog.getByText('采样来源 · ' + sourceID, {exact: true}).waitFor();
  check((await estimate.innerText()).includes('解码 46.1 → 编码 2.3'));
  measuredFPS = 0;
  await button(page, '读取当前源').click();
  await catalog.getByText(/当前源暂无有效分辨率/).waitFor();
  check((await estimate.innerText()).includes('解码 46.1 → 编码 2.3'));
  measuredFPS = 25;
  await button(page, '读取当前源').click();
  await catalog.getByText('采样来源 · ' + sourceID, {exact: true}).waitFor();
  check((await estimate.innerText()).includes('解码 92.2 → 编码 2.3'));
  check(await inputProfile.locator('option').count() === 5);
  await inputProfile.selectOption({index: 2});
  check(await catalog.locator('.preset-source').isHidden());
  await presetCards.filter({hasText: '低带宽 360p'}).click();
  check((await estimate.innerText()).includes('解码 248.8 → 编码 2.3'));
  await presetCards.filter({hasText: '720p 降噪去雾'}).click();
  check((await estimate.innerText()).includes('解码 248.8 → 编码 27.6'));
  await inputProfile.selectOption({index: 3});
  check((await estimate.innerText()).includes('输入尺寸不足'));
  await inputProfile.selectOption({index: 1});
  check(await catalog.evaluate(el => el.scrollWidth <= el.clientWidth));
  const purpose = catalog.getByLabel('按用途筛选预设');
  const search = catalog.getByLabel('搜索预设');
  await purpose.selectOption('水印');
  check(await catalog.locator('.preset-card:visible').count() === 3);
  await search.fill('logo');
  check(await catalog.locator('.preset-card:visible[aria-pressed=true]').count() === 1);
  await search.fill('没有这个预设');
  check(await button(page, '创建可编辑副本').isDisabled());
  await search.fill('');
  await purpose.selectOption('');
  check(await catalog.locator('.preset-card:visible').count() === 13);
  const presetCountBeforeBrowse = await page.evaluate(() => config.filters.length);
  const presetLayers = [
    ['轻量细节增强', 'sharpen'], ['自然色彩微调', 'eq'], ['黑白画面', 'eq'], ['水平镜像', 'hflip'],
    ['暗光降噪', 'denoise'], ['去雾增强', 'dehaze'], ['720p 降噪去雾', 'resize'], ['中文文字水印', 'text'], ['本地时间水印', 'clock'],
    ['Logo 图片水印', 'image'], ['JSON 温度字段', 'text'], ['整帧黑遮罩', 'mask'], ['低带宽 360p', '']
  ];
  for (const [title] of presetLayers) {
    const preset = presetCards.filter({hasText: title});
    check(await preset.count() === 1, 'missing filter preset ' + title);
    await preset.click();
    check(await preset.getAttribute('aria-pressed') === 'true', 'preset selection did not update for ' + title);
    check((await catalog.locator('.preset-detail').innerText()).includes('H.264 / H.265 输入 · H.264 转码'));
    check((await preset.innerText()).includes('图像处理负载'));
  }
  check(await presetCards.evaluateAll(cards => cards.every(card => {
    const box = card.getBoundingClientRect();
    return [...card.children].every(child => {
      const bounds = child.getBoundingClientRect();
      return bounds.bottom <= box.bottom && bounds.right <= box.right && child.scrollWidth <= child.clientWidth + 1;
    });
  })), 'preset text extends beyond its card');
  await captureLayout(page, 'preset');
  await page.keyboard.press('Escape');
  await catalog.waitFor({state: 'detached'});
  await page.unroute('**/api/status');
  await page.evaluate(() => { $('reload').hidden = true; });
  check(await browse.evaluate(node => node === document.activeElement), 'closing preset dialog lost focus');
  check(await page.evaluate(() => config.filters.length) === presetCountBeforeBrowse,
    'browsing filter presets changed the active configuration');
  for (const [title, layerType] of presetLayers) {
    phase = '创建并校验预设 · ' + title;
    await browse.click();
    await presetCards.filter({hasText: title}).click();
    await button(page, '创建可编辑副本').click();
    const created = await page.evaluate(() => structuredClone(config.filters.at(-1)));
    check((created.layers?.[0]?.type || '') === layerType, 'wrong layer created from preset ' + title);
    if (!layerType) check(created.width === 640 && created.height === 360 && created.fps === 10 && created.bitrate_kbps === 450);
    check(await page.locator('.filter-template-select').evaluate(node => node === document.activeElement));
    await clickMenu(page, '#more-toggle', '#validate');
    await success(page, '配置结构校验通过');
    await templateAction(page, '删除模板');
    await acceptAction(page);
    check(await page.evaluate(() => config.filters.length) === presetCountBeforeBrowse,
      'temporary preset copy was not removed after its validation');
  }
  check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  const uploaded = await addLayers(page, path.join(path.dirname(uploadLogo), 'assets'));
  await captureLayout(page, 'filters');
  check(await page.locator('.filter-layer-dock [aria-current]').evaluate(current => {
    const item = current.parentElement.getBoundingClientRect();
    const strip = current.closest('.layer-list').getBoundingClientRect();
    return item.left >= strip.left - 1 && item.right <= strip.right + 1;
  }), 'selected layer was scrolled away after undo');

  phase = '分配输出、校验和预览变更';
  const target = page.locator('select[data-field=filter]').first();
  await target.selectOption('filter-1');
  await clickMenu(page, '#more-toggle', '#validate');
  await success(page, '配置结构校验通过');
  await clickMenu(page, '#more-toggle', '#preview');
  await success(page, '项变更');
  phase = 'Webhook 重试设置';
  await clickMenu(page, '#nav-toggle', '#network');
  await page.locator('[data-field=max_retries]').fill('2');
  await page.getByRole('button', {name: '新增 Webhook 接收方'}).click();
  const extra = page.locator('.webhook-extra');
  await extra.locator('[data-field=endpoint]').fill('$' + '{EXTRA_WEBHOOK_ENDPOINT}');
  await extra.locator('[data-field=max_retries]').fill('1');
  phase = '保存配置和环境变量引用';
  await page.locator('#save').click();
  await success(page, '已保存');
  check(await page.locator('#edit-state').innerText() === '已保存');
  const saved = await fs.readFile(config, 'utf8');
  check(saved.includes('webhooks:') && saved.includes('$' + '{EXTRA_WEBHOOK_ENDPOINT}'));
  check(saved.includes('max_retries: 2'), 'Webhook retry policy was not saved');
  check(saved.includes(marker) && !saved.includes(code));
  check(saved.includes('listen_address: 127.0.0.1:5061') && saved.includes('rtp_port_min: 30010'));
  check(saved.includes('name: Camera B') && saved.includes('min_seconds: 3'));
  check(saved.includes('primary_probe_seconds: 60'), 'primary recovery interval was not saved');
  check(saved.includes('history:') && saved.includes('max_frames: 5000'));
  check(saved.includes('disabled: true') && saved.includes('08:30'), 'GB target switch or timetable was not saved');
  check(saved.includes('name: StreamBridge 值守台') && saved.includes("accent: '#03584f'") && saved.includes('theme: light'));
  check(saved.includes('logo_file: brand-upload.png'));
  check(saved.includes('login_logo_file: login-upload.png'));
  check(saved.includes('${CAMERA_RTSP_URL}') && saved.includes('${GB28181_PASSWORD}'));

  phase = '刷新、重新登录和检查图层';
  await page.reload();
  await page.locator('#login .brand-logo').waitFor();
  check(await page.locator('#login .brand').innerText() === '北区视频中心');
  check(await page.locator('#login-title').innerText() === '值班登录');
  check(await page.locator('#login-description').innerText() === '使用当前网关的登录码');
  await captureLayout(page, 'login');
  await rejectLogin(page);
  phase = '正确登录码与设置回读';
  await login(page, code, marker);
  check(await page.locator('[data-field=min_seconds]').inputValue() === '3');
  check(await page.locator('[data-field=primary_probe_seconds]').inputValue() === '60',
    'primary recovery interval was not restored after reload');
  await button(page, 'GB28181 目标 (2)').click();
  await page.getByLabel('选择 GB28181 目标').selectOption({index: 1});
  check(!(await page.getByRole('switch', {name: '启用此平台', exact: true}).isChecked()));
  check(await page.locator('[data-field=start]').inputValue() === '08:30');
  await clickMenu(page, '#nav-toggle', '#network');
  check(await extra.locator('[data-field=max_retries]').inputValue() === '1');
  await extra.getByRole('button', {name: '移除接收方'}).click();
  check(await page.locator('[data-field=max_retries]').inputValue() === '2', 'Webhook retry policy was not restored');
  check(await page.locator('html.dark').count() === 0);
  await page.locator('#theme').click();
  check(await page.locator('html.dark').count() === 1);
  await page.keyboard.press('Control+k');
  await page.locator('#quick-find').fill('logo');
  await page.keyboard.press('Enter');
  await page.locator('[data-field=login_name]').waitFor();
  await page.waitForFunction(() => document.querySelector('select[aria-label="选择 Logo"]')?.value === 'brand-upload.png');
  check(await page.getByLabel('选择登录页 Logo', {exact: true}).inputValue() === 'login-upload.png');
  check(await page.locator('.toolbar .brand .brand-logo').count() === 1, 'uploaded Logo was not preserved after reload');
  await clickMenu(page, '#nav-toggle', '#filters');
  check(await target.inputValue() === 'filter-1');
  check(await page.locator('.layer-list button:not(.object-more)').count() === layers.length);
  phase = '变量中心集成、认证路由与安全整数编辑';
  await clickMenu(page, '#nav-toggle', '#variables');
  check(await page.getByRole('heading', {name: '变量中心', exact: true}).count() === 1);
  await page.getByRole('button', {name: '新建变量', exact: true}).click();
  await page.getByLabel('变量名', {exact: true}).fill('smoke.counter');
  await page.getByLabel('JSON 类型', {exact: true}).selectOption('number');
  await page.getByLabel('变量 JSON 值', {exact: true}).fill('9007199254740993');
  await page.getByRole('button', {name: '设置值', exact: true}).click();
  await page.locator('#page [role=status]').filter({hasText: '变量已写入'}).waitFor();
  check(await page.getByLabel('变量 JSON 值', {exact: true}).inputValue() === '9007199254740993');
  phase = '滤镜跳转绑定变量';
  await clickMenu(page, '#nav-toggle', '#filters');
  await page.evaluate(() => {
    const host = document.createElement('div');
    host.id = 'bound-asset-probe';
    page.append(host);
    const layer = {type: 'text', file: 'reading.json', data: {field: 'value', variable: 'web:smoke.counter'}};
    const synthetic = {id: 'probe', layers: [layer]};
    config.filters.push(synthetic);
    try { renderOverlay(synthetic, new AbortController().signal, host); }
    finally { config.filters.pop(); }
  });
  const probe = page.locator('#bound-asset-probe');
  check(await probe.locator('textarea[hidden]').count() === 1 && await probe.locator('button[hidden]').count() === 1);
  await button(probe, '查看绑定变量').click();
  await page.waitForFunction(() => document.querySelector('.variables-result pre')?.textContent === '9007199254740993');
  check(await page.locator('.variables-heading').textContent() === 'smoke.counter');
  phase = '有界工作流页面、受控动作与历史';
  await clickMenu(page, '#nav-toggle', '#workflow');
  check(await page.getByRole('heading', {name: '工作流', exact: true}).count() === 1);
  await page.locator('.workflow-card').first().waitFor();
  check(await page.locator('.workflow-card').count() === 3);
  const variableWorkflow = page.locator('.workflow-card').filter({hasText: '更新变量'});
  await variableWorkflow.locator('input').nth(0).fill('smoke.workflow');
  await variableWorkflow.locator('input').nth(1).fill('"ok"');
  await variableWorkflow.locator('input').nth(2).fill('60');
  await variableWorkflow.getByRole('button', {name: '检查载荷', exact: true}).click();
  await success(page, '载荷通过校验，未执行动作');
  check(await page.locator('.workflow-history-item').count() === 0);
  await variableWorkflow.getByRole('button', {name: '触发动作', exact: true}).click();
  await success(page, '工作流动作已应用');
  await page.locator('.workflow-history-item').filter({hasText: 'set_variable'}).first().waitFor();
  await clickMenu(page, '#nav-toggle', '#filters');

  phase = '导出脱敏 YAML';
  const yaml = await download(page, 'gateway.template.yaml', () => clickMenu(page, '#more-toggle', '#export'));
  check(!yaml.includes(marker) && !yaml.includes(code));
  check(yaml.includes('${CAMERA_1_GB_2_PASSWORD}') && yaml.includes('${CAMERA_RTSP_URL}'));
  phase = '导出和导入滤镜模板';
  const name = 'filter-1.json';
  const buffer = await download(page, name, () => templateAction(page, '导出模板'));
  check(!buffer.includes(marker) && !buffer.includes(code));
  const template = JSON.parse(buffer);
  check(template.layers.map(layer => layer.type).join() === layers.join());
  check(template.layers[0].text === 'StreamBridge 本地测试' && template.layers[2].file === uploaded.image);
  check(template.layers[3].type === 'video' && template.layers[3].full_frame === true && template.layers[3].file === uploaded.video);
  check(template.layers[4].x > 0 && template.layers[4].y > 0);
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), templateAction(page, '导入模板')]);
  await chooser.setFiles({name, mimeType: 'application/json', buffer});
  await success(page, '已导入模板「filter-1-2」');
  const templates = page.getByLabel('选择滤镜模板').locator('option');
  check(await templates.count() === 2);
  check(await page.locator('.layer-list button:not(.object-more)').count() === layers.length);
  await page.locator('#save').click();
  await success(page, '已保存');
  check((await fs.readFile(config, 'utf8')).includes('filter-1-2'));

  phase = '恢复历史版本并比对文件';
  await clickMenu(page, '#nav-toggle', '#history');
  const history = page.locator('details.history-entry');
  await history.first().locator('summary').click();
  check(await history.count() === 2);
  await button(history.first(), '恢复此版本').click();
  await acceptAction(page);
  await success(page, '已恢复磁盘配置');
  check(await fs.readFile(config, 'utf8') === saved);
  await clickMenu(page, '#nav-toggle', '#filters');
  check(await templates.count() === 1);
  check(await target.inputValue() === 'filter-1');
  phase = '预设副本、整帧隐私遮罩和默认未分配';
  await browse.click();
  await page.locator('.preset-card').filter({hasText: '整帧黑遮罩'}).click();
  await button(page, '创建可编辑副本').click();
  await page.locator('#notice.error').filter({hasText: '尚未分配到任何输出'}).waitFor();
  const privacySelector = page.getByLabel('选择滤镜模板');
  const privacyID = await privacySelector.locator('option:checked').innerText();
  check(privacyID.startsWith('preset-privacy-full'));
  check(await page.locator('.layer-list button:not(.object-more)').count() === 1);
  check(await page.getByRole('switch', {name: '遮挡整帧（黑屏）'}).isChecked());
  check(await page.locator('select[data-field=filter]').first().inputValue() === 'filter-1');
  await page.locator('#save').click();
  await success(page, '已保存');
  const privacyConfig = await fs.readFile(config, 'utf8');
  check(privacyConfig.includes('full_frame: true') && privacyConfig.includes(privacyID));
  const privacyBuffer = await download(page, privacyID + '.json', () => templateAction(page, '导出模板'));
  const privacyTemplate = JSON.parse(privacyBuffer);
  check(privacyTemplate.layers.length === 1 && privacyTemplate.layers[0].full_frame === true);
  const [privacyChooser] = await Promise.all([page.waitForEvent('filechooser'), templateAction(page, '导入模板')]);
  await privacyChooser.setFiles({name: privacyID + '.json', mimeType: 'application/json', buffer: privacyBuffer});
  const importedPrivacyID = privacyID + '-2';
  await success(page, '已导入模板「' + importedPrivacyID + '」');
  check(await page.getByLabel('选择滤镜模板').locator('option:checked').innerText() === importedPrivacyID);
  check(await page.getByRole('switch', {name: '遮挡整帧（黑屏）'}).isChecked());
  await page.locator('#save').click();
  await success(page, '已保存');
  check((await fs.readFile(config, 'utf8')).includes(importedPrivacyID));
  await templateAction(page, '删除模板');
  await acceptAction(page);
  await page.locator('#save').click();
  await success(page, '已保存');
  check(!(await fs.readFile(config, 'utf8')).includes(importedPrivacyID));
  await page.getByLabel('选择滤镜模板').selectOption({label: privacyID});
  await templateAction(page, '删除模板');
  await acceptAction(page);
  await page.locator('#save').click();
  await success(page, '已保存');
  check(!(await fs.readFile(config, 'utf8')).includes(privacyID));
  await page.getByLabel('选择滤镜模板').selectOption({label: 'filter-1'});
  await templateAction(page, '复制模板');
  check(await page.getByLabel('选择滤镜模板').locator('option:checked').innerText() === 'filter-1-copy');
  check(await page.locator('select[data-field=filter]').first().inputValue() === 'filter-1');
  await templateAction(page, '删除模板');
  await acceptAction(page);
  await page.locator('#save').click();
  await success(page, '已保存');
  check(!(await fs.readFile(config, 'utf8')).includes('filter-1-copy'));
  phase = '配置历史原子回滚入口';
  await clickMenu(page, '#nav-toggle', '#history');
  const rollbackEntry = page.locator('details.history-entry').first();
  await rollbackEntry.locator('summary').click();
  await button(rollbackEntry, '回滚并应用').click();
  await acceptAction(page);
  await success(page, '配置已原子回滚到磁盘');
  check((await fs.readFile(config, 'utf8')).includes('filters:'));
  phase = '虚拟通道和独立 RTSP、GB 输出';
  await clickMenu(page, '#nav-toggle', '#sources button:first-child');
  await button(page, '虚拟通道 (0)').click();
  await button(page, '新增虚拟通道').click();
  const channel = page.locator('.virtual-channel');
  await channel.locator('[data-field=width]').fill('320');
  await channel.locator('[data-field=output_width]').fill('160');
  await channel.locator('[data-field=filter]').selectOption('filter-1');
  await button(channel, '新增 RTSP 输出').click();
  const rtsp = channel.locator('.virtual-output').filter({has: page.getByRole('heading', {name: 'RTSP 输出 1', exact: true})});
  await rtsp.locator('[data-field=path]').fill('/virtual/detail');
  await rtsp.locator('[data-field=username]').fill('fake-reader');
  await rtsp.locator('[data-field=password]').fill(randomUUID());
  const channelEnabled = channel.getByRole('switch', {name: '启用此虚拟通道', exact: true});
  const rtspEnabled = rtsp.getByRole('switch', {name: '启用此 RTSP 输出', exact: true});
  await channelEnabled.uncheck();
  await rtspEnabled.uncheck();
  await button(channel, '新增 GB 目标').click();
  await channel.locator('[data-field=id]').last().fill('gb-detail');
  await channel.locator('[data-field=server]').fill('127.0.0.1:5069');
  await channel.locator('[data-field=server_id]').fill('fake-platform');
  await channel.locator('[data-field=domain]').fill('example');
  await channel.locator('[data-field=device_id]').fill('edge-detail');
  await channel.locator('[data-field=channel_id]').last().fill('channel-detail');
  const gb = channel.locator('.panel').filter({has: page.getByRole('heading', {name: 'GB28181 目标', exact: true})}).first();
  await gb.locator('[data-field=username]').fill('fake-edge');
  await gb.locator('[data-field=password]').fill(marker);
  await gb.getByRole('switch', {name: '按时段注册', exact: true}).check();
  await gb.locator('[data-field=start]').fill('09:00');
  await gb.getByRole('switch', {name: '启用此平台', exact: true}).uncheck();
  const [virtualSave] = await Promise.all([
    page.waitForResponse('**/api/save'),
    page.locator('#save').click()
  ]);
  if (!virtualSave.ok()) {
    const result = await virtualSave.json();
    console.error('本机虚拟通道测试配置保存失败', virtualSave.status(), String(result.error).replaceAll(marker, '[REDACTED]'));
  }
  await success(page, '已保存');
  check(await gb.locator('[data-field=password]').inputValue() === '');
  check(!(await gb.getByRole('switch', {name: '启用此平台', exact: true}).isChecked()));
  check(await gb.locator('[data-field=start]').inputValue() === '09:00');
  check(await rtsp.locator('[data-field=password]').inputValue() === '');
  check(await rtsp.locator('[data-field=path]').inputValue() === '/virtual/detail');
  check(!await channelEnabled.isChecked() && !await rtspEnabled.isChecked());
  check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  phase = '已保存虚拟通道凭据留空、再次保存和多通道草稿';
  check(await channel.locator(':invalid').count() === 0, 'masked credentials blocked a second save');
  await button(channel, '新增主动发布').click();
  const publish = channel.locator('[data-field=publish_url]');
  check(await publish.evaluate(node => node === document.activeElement));
  const publishReference = '$' + '{VIRTUAL_PUBLISH_URL}';
  await publish.fill(publishReference);
  const [resaved] = await Promise.all([page.waitForResponse('**/api/save'), page.locator('#save').click()]);
  check(resaved.ok() && !(await resaved.text()).includes(marker));
  await success(page, '已保存');
  check(await channel.locator(':invalid').count() === 0);
  check(await publish.inputValue() === publishReference && await publish.locator('..').getByText('引用变量 ' + publishReference).isVisible());
  const channelFile = await fs.readFile(config, 'utf8');
  check(channelFile.includes(publishReference) && channelFile.includes(marker));
  await channelEnabled.check();
  check(!await rtspEnabled.isChecked());
  await button(page, '新增虚拟通道').click();
  const second = channel.last();
  check(await page.locator('.virtual-channel[open]').count() === 2);
  check(await second.locator('[data-field=id]').evaluate(node => node === document.activeElement));
  await button(second, '删除').click();
  await acceptAction(page, '删除虚拟通道');
  check(await channel.count() === 1 && await channel.locator(':invalid').count() === 0);
  await page.locator('#save').click();
  await success(page, '已保存');

  phase = '脱敏 YAML 导入预览、取消、并发冲突和保存';
  const templateYAML = await download(page, 'gateway.template.yaml', () => clickMenu(page, '#more-toggle', '#export'));
  check(!templateYAML.includes(marker));
  const beforeYAML = await fs.readFile(config, 'utf8');
  const importYAML = async (buffer, status) => {
    await clickMenu(page, '#more-toggle', '#import-template');
    if (await page.locator('.action-dialog').count()) await acceptAction(page);
    const response = page.waitForResponse(response => new URL(response.url()).pathname === '/api/config/import');
    await page.locator('#template-file').setInputFiles({name: 'gateway.template.yaml', mimeType: 'application/yaml', buffer});
    const imported = await response;
    check(imported.status() === status && !(await imported.text()).includes(marker));
  };
  await importYAML(Buffer.from('unknown_' + marker + ': true\n'), 422);
  await page.locator('#notice').filter({hasText: '请检查 YAML'}).waitFor();
  await importYAML(templateYAML, 200);
  const configDialog = page.getByRole('dialog', {name: '导入脱敏 YAML 模板'});
  await configDialog.waitFor();
  check((await configDialog.innerText()).includes('保存会替换磁盘配置') && (await configDialog.innerText()).includes('环境中配置文件引用的变量'));
  check(!(await configDialog.innerText()).includes(marker));
  check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await captureLayout(page, 'yaml-import');
  await page.keyboard.press('Escape');
  await configDialog.waitFor({state: 'hidden'});
  await page.waitForFunction(() => document.activeElement?.id === 'more-toggle');
  check((await fs.readFile(config, 'utf8')) === beforeYAML);
  await importYAML(templateYAML, 200);
  await configDialog.waitFor();
  await fs.appendFile(config, '\n# simulated external revision\n');
  await page.locator('#bundle-save').click();
  await configDialog.getByRole('alert').filter({hasText: '磁盘配置已更改'}).waitFor();
  check(await page.locator('#bundle-save').isDisabled());
  await page.keyboard.press('Escape');
  await configDialog.waitFor({state: 'hidden'});
  check((await fs.readFile(config, 'utf8')).endsWith('# simulated external revision\n'));
  await button(page.locator('#notice'), '重新加载').click();
  await success(page, '已重新加载磁盘配置');
  await importYAML(templateYAML, 200);
  await configDialog.waitFor();
  await page.locator('#bundle-save').click();
  await success(page, '脱敏 YAML 模板已保存');
  const importedYAML = await fs.readFile(config, 'utf8');
  check(!importedYAML.includes(marker) && importedYAML.includes('$' + '{CAMERA_1_VIRTUAL_1_GB_1_PASSWORD}'));

  phase = '脱敏方案包导入预览、取消和保存';
  const archive = await download(page, 'streambridge-solution.zip', () => clickMenu(page, '#more-toggle', '#export-bundle'));
  const beforeBundle = await fs.readFile(config, 'utf8');
  const uploadBundle = async () => {
    await clickMenu(page, '#more-toggle', '#import-bundle');
    if (await page.locator('.action-dialog').count()) await acceptAction(page);
    const response = page.waitForResponse(response => new URL(response.url()).pathname === '/api/bundle/import');
    await page.locator('#bundle-file').setInputFiles({name: 'test.zip', mimeType: 'application/zip', buffer: archive});
    const imported = await response;
    if (!imported.ok()) {
      phase += ' HTTP ' + imported.status();
      throw new Error('bundle import request failed');
    }
    await page.locator('#bundle-dialog').waitFor();
  };
  await uploadBundle();
  check((await fs.readFile(config, 'utf8')) === beforeBundle);
  await page.keyboard.press('Escape');
  await page.locator('#bundle-dialog').waitFor({state: 'hidden'});
  await uploadBundle();
  await page.locator('#bundle-save').click();
  await success(page, '方案包已保存');
  const bundled = await fs.readFile(config, 'utf8');
  check(!bundled.includes(marker) && bundled.includes('$' + '{CAMERA_1_VIRTUAL_1_GB_1_PASSWORD}'));
  phase = '锁定工作台';
  await page.locator('#logout').click();
  await page.locator('#login').waitFor();
  check(await page.locator('#code').inputValue() === '');
  check(await page.locator('#page').innerHTML() === '');
}

async function openPage(context, address, config, code, marker, testLAN, uploadLogo) {
  let failed = false;
  const failures = [];
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === address) return route.continue();
    failed = true;
    return route.abort();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on('pageerror', error => { failed = true; failures.push('pageerror: ' + error.message); });
  page.on('response', response => {
    if (response.status() >= 400) {
      if (phase === '错误登录码、提交中状态和回焦' && response.status() === 401 && response.request().method() === 'GET' &&
          new URL(response.url()).pathname === '/api/config') return;
      if (phase.startsWith('拒绝损坏素材 ') && response.status() === 422 && response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/assets/import') return;
      if (phase.startsWith('脱敏 YAML 导入') && [409, 422].includes(response.status()) && response.request().method() === 'POST' &&
          new URL(response.url()).pathname === '/api/config/import') return;
      failed = true;
      failures.push(response.request().method() + ' ' + response.status() + ' ' + new URL(response.url()).pathname);
    }
  });
  if (brandingOnly) await exerciseBranding(page, address, config, code, marker, uploadLogo);
  else await exercise(page, address, config, code, marker, testLAN, uploadLogo);
  phase = '检查浏览器异常和非预期请求';
  if (failed) console.error('browser failure indicators', failures);
  check(!failed, failures.join('; '));
}

async function readOnlySmoke(browser) {
  phase = '独立只读账号和监控页面';
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-readonly-'));
  const config = path.join(dir, 'gateway.yaml');
  const editorCodeFile = path.join(dir, 'editor.code');
  const viewerCodeFile = path.join(dir, 'viewer.code');
  const viewerCode = 'viewer-' + randomUUID();
  const accountsFile = path.join(dir, 'accounts.json');
  const accounts = ['observer', 'viewer'].map(role => ({id: role, role, code: randomUUID(), streams: ['north#door', 'north/masked']}));
  await fs.writeFile(accountsFile, JSON.stringify(accounts), {mode: 0o600});
  await fs.writeFile(config, 'schema_version: 1\nsources: []\n', {mode: 0o600});
  await fs.writeFile(viewerCodeFile, viewerCode, {mode: 0o600});
  const child = spawn(executable, [
    'edit', '--config', config, '--web-port', '0', '--web-code-file', editorCodeFile,
    '--web-readonly-login-file', viewerCodeFile, '--web-accounts-file', accountsFile
  ], {stdio: ['ignore', 'pipe', 'ignore']});
  const closed = new Promise(resolve => child.once('close', resolve));
  try {
    phase = '只读·等待网关启动';
    const address = await editorAddress(child);
    const editorCode = (await fs.readFile(editorCodeFile, 'utf8')).trim();
    const context = await browser.newContext({viewport: {width: 1120, height: 780}, serviceWorkers: 'block'});
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.name));
    page.setDefaultTimeout(8000);
    try {
      phase = '只读·页面登录';
      await page.goto(address);
      await page.locator('#code').fill(viewerCode);
      const [configResponse] = await Promise.all([
        page.waitForResponse('**/api/config'),
        page.locator('#signin button[type=submit]').click()
      ]);
      check(configResponse.status() === 200, 'read-only login could not read configuration');
      await page.locator('#workspace').waitFor();
      phase = '只读·状态与导航权限';
      check(await page.locator('#edit-state').innerText() === '只读访问');
      for (const id of ['#status', '#topology', '#playbacks', '#resources']) check(await page.locator(id).isVisible(), id + ' is hidden for read-only');
      for (const id of ['#quick-find', '#sources', '#add-source', '#add-composite', '#filters', '#director', '#digital-view', '#variables', '#workflow', '#branding', '#brand-settings', '#network', '#history', '#more-toggle', '#config-tools', '#save', '#reload']) {
        check(await page.locator(id).isHidden(), id + ' remained visible for read-only');
      }
      await page.keyboard.press('Control+k');
      check(await page.locator('#quick-find').isHidden());
      await page.locator('#resources').click();
      await page.locator('#live .hint').waitFor();
      await page.locator('#topology').click();
      await page.getByRole('heading', {name: '网关尚未运行'}).waitFor();
      await page.setViewportSize({width: 320, height: 568});
      await checkNavigation(page, '#topology');
      await page.evaluate(() => {
        stopPolling();
        config.sources = [newSource({id:'input'})];
        showTopology({running:true, sources:[{id:'input', state:'idle'}]});
      });
      await page.getByRole('button', {name:'链路详情 · input'}).click();
      const flow = page.locator('#flow-details[open]');
      check(await flow.getByText('等待网关的相邻采样。').isVisible());
      check(await flow.locator('button').count() === 1 && await page.locator('button.flow-node').count() === 0);
      check(await flow.evaluate(node => node.scrollWidth <= node.clientWidth));
      await page.keyboard.press('Escape');
      await flow.waitFor({state:'detached'});
      await page.setViewportSize({width: 1120, height: 780});
      phase = '只读·状态 API';
      const statusResponse = await page.request.get(address + '/api/status', {
        headers: {Authorization: 'Bearer ' + viewerCode, Origin: address}
      });
      check(statusResponse.status() === 200 && statusResponse.headers()['x-streambridge-role'] === 'read_only');
      phase = '只读·禁止配置写入';
      const forbidden = await page.request.post(address + '/api/save', {
        headers: {Authorization: 'Bearer ' + viewerCode, Origin: address, 'Content-Type': 'application/json'},
        data: '{}'
      });
      check(forbidden.status() === 403, 'read-only account could write configuration');
      phase = '只读·保留编辑账号';
      const editor = await page.request.get(address + '/api/config', {
        headers: {Authorization: 'Bearer ' + editorCode, Origin: address}
      });
      check(editor.status() === 200 && editor.headers()['x-streambridge-role'] === 'editor',
        'separate editor login did not retain configuration access');
      check(await page.evaluate(() => {
        sampleResources({running: true, resources: {cpu_percent: 0}, uptime_seconds: 1});
        const collected = resourceHistory.length;
        lock();
        return collected === 1 && resourceHistory.length === 0;
      }));
      for (const account of accounts) {
        phase = '分通道监控 · ' + account.role;
        await page.setViewportSize({width: account.role === 'viewer' ? 320 : 1120, height: 780});
        await page.locator('#code').fill(account.code);
        await page.getByRole('button', {name: '登录', exact: true}).click();
        await page.locator('.authorized-stream').first().waitFor();
        check(await page.locator('.authorized-stream').count() === 2);
        check(await page.locator('.authorized-stream button').count() === (account.role === 'viewer' ? 2 : 0));
        check(await page.locator('#save').isHidden() && await page.locator('#resources').isHidden());
        check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
        await page.evaluate(() => lock());
      }
      check(errors.length === 0, 'read-only page raised a browser error');
    } finally {
      await context.close();
    }
  } finally {
    child.kill();
    const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
    await closed;
    clearTimeout(timer);
    await fs.rm(dir, {recursive: true, force: true});
  }
}

function layerPositionConfig() {
  const scene = {id: 'sample', audio: 'camera', layers: [
    {type: 'image', file: 'background.png', full_frame: true},
    {type: 'text', text: '机房标题', x_percent: 25, y_percent: 50, anchor: 'center', size: 28, group: 'header'},
    {type: 'text', text: '机房说明', x_percent: 40, y_percent: 60, anchor: 'center', size: 24, group: 'header'},
    {type: 'text', text: '区域标注', x: 20, y: 30, group: 'area'},
    {type: 'blur', x: 32, y: 48, width: 96, height: 64, group: 'area'},
    {type: 'resize', width: 1280, height: 720, group: 'area'},
    {type: 'text', text: '末层', x_percent: 15, y: 44}
  ]};
  return JSON.stringify({
    schema_version: 1,
    sources: [{id: 'single', url: 'rtsp://127.0.0.1:8554/camera',
      rtsp_outputs: [{path: '/live/single', username: 'reader', password: randomUUID(), filter: 'primary'}]}],
    filters: [
      {id: 'primary', layers: [{type: 'clock'}], director_scenes: [scene]},
      {id: 'secondary', layers: Array.from({length: 7}, (_, i) => ({type: 'text', text: '模板图层 ' + i}))},
      {id: 'alignment', layers: [
        {type: 'box', x: 120, y: 90, width: 120, height: 60},
        {type: 'box', x_percent: 50, y: 360, width: 240, height: 120, anchor: 'center'},
        {type: 'mask', x: 600, y: 260, width: 130, height: 86},
        {type: 'resize', width: 320, height: 240}
      ], scenes: [{schedule: {time_zone: 'UTC', days: ['mon'], start: '09:00', end: '18:00'}, layers: [
        {type: 'box', x: 12, y: 36, width: 32, height: 20},
        {type: 'text', text: '测试', x: 16, y: 60, keyframes: {loops: 2, offset_ms: 200,
          frames: [{at_ms: 0, x: .2, y: .15}, {at_ms: 800, x: .8}]}},
        {type: 'image', file: 'background.png', x_percent: 50, y: 72, width: 48, height: 32}
      ]}]}
    ]
  });
}

// Local PNG fixtures keep image-only checks independent of FFmpeg.
async function writePNG(page, file, color, width = 32, height = 24) {
  const png = await page.evaluate(({color, width, height}) => {
    const canvas = document.createElement('canvas');
    canvas.width = width;
    canvas.height = height;
    const context = canvas.getContext('2d');
    context.fillStyle = color;
    context.fillRect(0, 0, canvas.width, canvas.height);
    return canvas.toDataURL().split(',')[1];
  }, {color, width, height});
  await fs.writeFile(file, Buffer.from(png, 'base64'));
}

async function layerPositionSmoke(page, address, code, assetsDirectory) {
  await writePNG(page, path.join(assetsDirectory, 'background.png'), '#136678', 48, 32);
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(5000);
  async function captureFocus(name) {
    const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
    if (!directory) return;
    await fs.mkdir(directory, {recursive: true});
    const file = name + '-' + page.viewportSize().width + '.png';
    await page.screenshot({path: path.join(directory, file), animations: 'disabled'});
  }
  async function loginAndOpenDirector() {
    await page.goto(address);
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await page.locator('#workspace').waitFor();
    await clickMenu(page, '#nav-toggle', '#director');
  }
  async function checkFocus(control) {
    check(await control.evaluate(node => {
      const rect = node.getBoundingClientRect();
      return node === document.activeElement && node.contains(document.elementFromPoint(
        rect.left + rect.width / 2, rect.top + rect.height / 2));
    }), 'the focused control was not visible');
  }
  async function checkSelectedCard(strip) {
    check(await strip.locator('[aria-current=true]').evaluate(node => {
      const item = node.getBoundingClientRect();
      const bounds = node.closest('.layer-list').getBoundingClientRect();
      return item.left >= bounds.left - 1 && item.right <= bounds.right + 1;
    }), 'selected layer outside strip');
  }
  async function saveFilter(id) {
    const [result] = await Promise.all([page.waitForResponse('**/api/save'), page.locator('#save').click()]);
    check(result.ok());
    await success(page, '已保存');
    return page.evaluate(async id => (await request('config')).config.filters.find(item => item.id === id), id);
  }
  phase = '向导图层坐标与 API 配置回读';
  await loginAndOpenDirector();
  const inspector = page.locator('.director-inspector-body');
  const strip = page.locator('#director-layer-strip');
  const cards = strip.locator('button[aria-selected]');
  const field = name => inspector.locator('[data-field="' + name + '"]');
  const imagePosition = inspector.locator(['x', 'y', 'x_percent', 'y_percent', 'anchor', 'width', 'height', 'opacity']
    .map(key => '[data-field=' + key + ']').join(', '));
  await button(page, '向导').click();
  await cards.nth(3).click();
  check(await field('size').inputValue() === '24' && await field('color').inputValue() === '#ffffff');
  const relative = inspector.getByRole('switch', {name: '百分比定位'});
  await relative.press('Space');
  await checkFocus(relative);
  check(await field('x_percent').count() === 1 && await field('x').count() === 0);
  await page.keyboard.press('Space');
  check(await field('x').inputValue() === '20' && await field('y').inputValue() === '30');
  const canvas = page.locator('.director-position canvas');
  await canvas.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowDown');
  check(await field('x').inputValue() === '22' && await field('y').inputValue() === '31');
  await cards.nth(6).click();
  check(await field('x_percent').inputValue() === '15' && await field('y').inputValue() === '44');
  check(await field('x').count() === 0 && await field('y_percent').count() === 0);
  await field('y').fill('48');
  await cards.nth(1).click();
  check(await field('color').inputValue() === '#ffffff');
  check(await field('x_percent').inputValue() === '25' && await field('y_percent').inputValue() === '50');
  check(await field('x').count() === 0 && await field('anchor').inputValue() === 'center');
  await field('x_percent').fill('27.5');
  await button(page, '专家').click();
  check(await field('x_percent').inputValue() === '27.5' && await field('x').count() === 0);
  await cards.first().click();
  await inspector.locator('.director-asset-preview').waitFor();
  const fullFrame = inspector.getByRole('switch', {name: '全画幅背景（等比 contain）', exact: true});
  check(await fullFrame.isChecked() && await imagePosition.count() === 0);
  await button(page, '向导').click();
  check(await fullFrame.isChecked() && await imagePosition.count() === 0);
  await fullFrame.press('Space');
  await checkFocus(fullFrame);
  await field('width').fill('320');
  await button(page, '专家').click();
  await field('opacity').fill('0.5');
  await fullFrame.press('Space');
  await checkFocus(fullFrame);
  check(await fullFrame.isChecked() && await imagePosition.count() === 0);
  await button(page, '撤销').click();
  check(!await fullFrame.isChecked() && await field('width').inputValue() === '320' && await field('opacity').inputValue() === '0.5');
  await button(page, '重做').click();
  check(await fullFrame.isChecked() && await imagePosition.count() === 0);

  phase = '新增图层、排序回焦和取消删除';
  await button(page, '向导').click();
  await page.locator('[data-wizard-layer=text]').click();
  check(await cards.count() === 8);
  await checkSelectedCard(strip);
  await checkFocus(field('text'));
  await captureFocus('director-new-text');
  await field('text').fill('新增工作台测试');
  await button(inspector, '前移').focus();
  for (const index of [6, 5]) {
    await page.keyboard.press('Enter');
    check(await cards.nth(index).getAttribute('aria-current') === 'true');
    await checkSelectedCard(strip);
    await checkFocus(button(inspector, '前移'));
  }
  await button(inspector, '后移').press('Enter');
  await checkFocus(button(inspector, '后移'));
  await page.keyboard.press('Enter');
  await checkFocus(cards.last());
  await captureFocus('director-order-limit');
  await page.keyboard.press('Enter');
  await checkFocus(cards.last());
  const remove = button(inspector, '删除图层');
  await remove.click();
  await page.locator('.action-dialog').waitFor();
  await page.keyboard.press('Escape');
  check(await cards.count() === 8);
  await checkFocus(remove);
  await button(page, '专家').click();
  await page.getByLabel('编排场景新图层类型').selectOption('image');
  await button(page, '添加图层').click();
  await checkFocus(button(inspector, '打开素材库'));
  await checkSelectedCard(strip);
  await button(page, '撤销').click();
  check(await cards.count() === 8);
  await button(page, '向导').click();

  phase = '同组画布拖动、遮罩与服务端校验';
  await page.locator('[data-wizard-layer=mask]').click();
  const mask = inspector.getByRole('switch', {name: '全画幅遮罩（整幅输出为黑色）', exact: true});
  check(await mask.isChecked());
  await checkFocus(mask);
  await mask.press('Space');
  await checkFocus(mask);
  check(await field('width').inputValue() === '160');
  await page.keyboard.press('Space');
  check(await mask.isChecked() && await imagePosition.count() === 0);
  await cards.nth(1).click();
  await canvas.scrollIntoViewIfNeeded();
  const bounds = await canvas.boundingBox();
  check(bounds?.width > 200);
  await page.mouse.move(bounds.x + bounds.width * .275, bounds.y + bounds.height * .5);
  await page.mouse.down();
  await page.mouse.move(bounds.x + bounds.width * .425, bounds.y + bounds.height * .6, {steps: 5});
  await page.mouse.up();
  const movedX = Number(await field('x_percent').inputValue());
  check(movedX > 27.5, 'the selected coordinate did not move');
  await button(page, '撤销').click();
  check(await field('x_percent').inputValue() === '27.5');
  await button(page, '重做').click();
  const saved = (await saveFilter('primary')).director_scenes[0].layers;
  check(saved.length === 9 && saved[0].full_frame && saved[0].opacity === undefined && !saved[0].width);
  check(saved[1].x_percent === movedX && !saved[1].x && !saved[1].y);
  check(Math.abs(saved[2].x_percent - 40 - (movedX - 27.5)) < 0.011, 'group members moved by different offsets');
  check(saved[4].x === 34 && saved[4].y === 48 && !saved[5].x && !saved[5].y);
  check(saved[6].x_percent === 15 && saved[6].y === 48 && !saved[6].x && saved[6].y_percent === undefined);
  check(saved[8].type === 'mask' && saved[8].full_frame && !saved[8].width && !saved[8].x);
  await loginAndOpenDirector();
  await cards.nth(1).click();
  check(Number(await field('x_percent').inputValue()) === movedX);

  phase = '滤镜图层新增、排序回焦与遮罩回读';
  await clickMenu(page, '#nav-toggle', '#filters');
  await page.locator('.filter-template-select').selectOption({label: 'secondary'});
  const filterStrip = page.locator('.filter-layer-dock .layer-list');
  const filterInspector = page.locator('.filter-inspector');
  await page.getByLabel('新图层类型', {exact: true}).selectOption('mask');
  await button(page, '添加图层').click();
  await checkSelectedCard(filterStrip);
  await checkFocus(filterInspector.locator('[data-field=x]'));
  await captureFocus('filter-new-mask');
  const up = button(filterInspector, '上移');
  await up.press('Enter');
  await checkFocus(up);
  await page.keyboard.press('Enter');
  await checkFocus(up);
  const filterLayers = (await saveFilter('secondary')).layers;
  check(filterLayers.length === 8 && filterLayers[5].type === 'mask' && filterLayers[5].width === 160);

  phase = '常驻图层的混合坐标、对齐基准和键盘多选';
  const mobile = page.viewportSize().width < 500;
  const activate = control => mobile ? control.tap() : control.click();
  const template = page.locator('.filter-template-select');
  await template.selectOption({label: 'alignment'});
  const dock = page.locator('.filter-layer-dock');
  const card = index => filterStrip.locator('button[aria-pressed]').nth(index);
  const tools = dock.locator('.layer-alignment');
  const reference = tools.getByLabel('对齐基准');
  const align = name => activate(button(tools, name));
  const selected = () => filterStrip.locator('[aria-pressed=true]').count();
  const draft = () => page.evaluate(() => config.filters.find(filter => filter.id === 'alignment').layers);
  const stage = page.locator('.filter-positioning canvas');
  await activate(card(0));
  check(await tools.isHidden());
  await card(0).press('Shift+ArrowRight');
  await page.keyboard.press('Shift+ArrowRight');
  check(await selected() === 3);
  await page.keyboard.press('Shift+ArrowLeft');
  check(await selected() === 2);
  await checkSelectedCard(filterStrip);
  await tools.evaluate(node => node.scrollIntoView({block: 'center'}));
  check(await tools.evaluate(node => document.documentElement.scrollWidth <= innerWidth &&
    Array.from(node.querySelectorAll('select, button')).every(item => {
      const rect = item.getBoundingClientRect();
      return rect.left >= 0 && rect.right <= innerWidth && rect.height >= (innerWidth < 500 ? 44 : 34) &&
        item.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2));
    })));
  await captureFocus('filter-alignment');
  await page.locator('#theme').click();
  await captureFocus('filter-alignment-dark');
  await page.locator('#theme').click();
  await align('左对齐');
  check((await draft())[1].x_percent === 12.5);
  check(await stage.evaluate(node => {
    const x = Math.round(120 * node.width / Number(node.dataset.x));
    const pixels = node.getContext('2d').getImageData(x - 1, 0, 2, node.height).data;
    let marked = 0;
    for (let i = 0; i < pixels.length; i += 4) {
      if (pixels[i] > pixels[i + 1] && pixels[i + 1] > pixels[i + 2]) marked++;
    }
    return marked > node.height / 4;
  }), 'left alignment guide was not drawn');
  await align('左对齐');
  await page.keyboard.press('Control+z');
  check((await draft())[1].x_percent === 50 && await button(dock, '撤销').isDisabled());
  await page.keyboard.press('Control+Shift+z');
  await align('顶端对齐');
  check((await draft())[1].y === 150 && (await draft())[1].x_percent === 12.5);
  await reference.selectOption('canvas');
  await align('水平居中');
  await align('垂直居中');
  const centered = await draft();
  check(centered[0].x === 900 && centered[0].y === 510 && centered[1].x_percent === 50 && centered[1].y === 540);
  await align('底端对齐');
  await align('右对齐');
  const corner = await draft();
  check(corner[0].x === 1800 && corner[0].y === 1020 && corner[1].x_percent === 93.75 && corner[1].y === 1020);
  await page.keyboard.press('Escape');
  check(await tools.isHidden());

  phase = '图层组、锁定和隐私遮罩的定位保护';
  for (const index of [0, 1]) {
    await activate(card(index));
    await button(filterInspector, '分组').click();
    await page.getByLabel('分组名称', {exact: true}).fill('标题');
    await acceptAction(page, '图层分组');
  }
  await activate(button(filterInspector, '锁定'));
  await activate(button(dock, '选择同组'));
  check(await selected() === 2);
  await reference.selectOption('canvas');
  await align('左对齐');
  check(!(await draft())[0].x && (await draft())[1].x_percent === 93.75);
  await activate(button(dock, '多选图层'));
  await activate(card(2));
  await reference.selectOption('current');
  await align('左对齐');
  await align('顶端对齐');
  check((await draft())[0].x === 600 && (await draft())[0].y === 260);
  await reference.selectOption('canvas');
  await align('水平居中');
  await stage.press('ArrowDown');
  const protectedLayers = await draft();
  check(protectedLayers[0].x === 900 && protectedLayers[0].y === 260);
  check(protectedLayers[1].x_percent === 93.75 && protectedLayers[2].x === 600 && protectedLayers[2].y === 260);
  check(await stage.evaluate(node => {
    const x = Math.round(665 * node.width / Number(node.dataset.x));
    const y = Math.round(303 * node.height / Number(node.dataset.y));
    return node.getContext('2d').getImageData(x, y, 1, 1).data.join(',') === '0,0,0,255';
  }), 'alignment changed the mask center pixel');
  await page.keyboard.press('Escape');
  check(await selected() === 1 && await tools.isHidden());
  await page.keyboard.press('Control+z');
  await checkFocus(card(2));
  await page.keyboard.press('Control+Shift+z');
  await checkFocus(card(2));
  check((await draft())[0].x === 900);

  phase = '定时图层在小画幅下逐像素移动、撤销及配置回读';
  const segment = page.getByLabel('图层生效时段', {exact: true});
  await segment.selectOption('0');
  await card(0).press('Shift+End');
  check(await stage.getAttribute('data-x') === '320');
  const picker = await filterInspector.locator('.director-asset-picker').elementHandle();
  await stage.press('ArrowRight');
  const imageX = filterInspector.locator('[data-field=x_percent]');
  check(await imageX.inputValue() === '50.3125');
  check(await picker.evaluate(node => node.isConnected), 'static positioning discarded the asset picker');
  await picker.dispose();
  await page.keyboard.press('Control+z');
  check(await imageX.inputValue() === '50' && await stage.evaluate(node => document.activeElement === node));
  await page.keyboard.press('Control+Shift+z');
  check(await imageX.inputValue() === '50.3125');
  const aligned = await saveFilter('alignment');
  check(aligned.layers[0].x === 900 && aligned.layers[0].y === 260 && !aligned.layers[0].group);
  check(aligned.layers[1].x_percent === 93.75 && !aligned.layers[1].x && aligned.layers[1].anchor === 'center');
  check(aligned.layers[2].type === 'mask' && aligned.layers[2].x === 600 && aligned.layers[2].y === 260);
  const timed = aligned.scenes[0].layers;
  check(timed[0].x === 13 && timed[1].x === 17 && timed[2].x_percent === 50.3125);
  check(timed[1].keyframes.loops === 2 && timed[1].keyframes.offset_ms === 200);
  const [first, last] = timed[1].keyframes.frames;
  check(first.x === .2 + 1 / 320 && first.y === .15 && last.x === .8 + 1 / 320 && last.y === undefined);
  await loginAndOpenDirector();
  await clickMenu(page, '#nav-toggle', '#filters');
  await template.selectOption({label: 'alignment'});
  await segment.selectOption('0');
  await activate(card(2));
  check(await tools.isHidden() && await imageX.inputValue() === '50.3125');
  check(errors.length === 0);
}

async function prepareEditorMedia(context, dir, assetsDirectory, uploadLogo) {
  const page = await context.newPage();
  try {
    await writePNG(page, path.join(assetsDirectory, 'logo.png'), 'teal');
    await writePNG(page, uploadLogo, 'red');
    await writePNG(page, path.join(dir, 'login-drop.png'), 'blue');
    await writePNG(page, path.join(dir, 'login-upload.png'), 'lime');
    await writePNG(page, path.join(dir, 'wide-login.png'), 'blue', 1026, 32);
  } finally {
    await page.close();
  }
  if (brandingOnly) return;
  execFileSync(process.env.STREAMBRIDGE_TEST_FFMPEG || 'ffmpeg', [
    '-hide_banner', '-loglevel', 'error', '-f', 'lavfi', '-i', 'testsrc2=size=96x64:rate=5:duration=1',
    '-frames:v', '5', '-an', '-c:v', 'libx264', '-threads', '1', '-preset', 'ultrafast', '-pix_fmt', 'yuv420p',
    '-movflags', '+faststart', '-y', path.join(assetsDirectory, 'test.mp4')
  ], {stdio: 'ignore'});
}

async function run(context, scenario = 'editor') {
  phase = '准备示例文件';
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-editor-'));
  try {
    const config = path.join(dir, 'gateway.yaml');
    const codeFile = path.join(dir, 'editor.code');
    const assetsDirectory = path.join(dir, 'assets');
    const uploadLogo = path.join(dir, 'brand-upload.png');
    const marker = randomUUID();
    const positionTest = scenario === 'layers';
    await fs.mkdir(assetsDirectory);
    let contents;
    if (positionTest) {
      contents = layerPositionConfig();
    } else {
      await prepareEditorMedia(context, dir, assetsDirectory, uploadLogo);
      if (scenario === 'single') {
        contents = 'schema_version: 1\nsources:\n  - id: single\n    url: rtsp://127.0.0.1:8554/camera\n    rtsp_outputs: [{path: /live/single, username: reader, password: ' + randomUUID() + '}]\n';
      } else {
        const example = await fs.readFile(path.join(root, 'configs', 'gateway.example.yaml'), 'utf8');
        contents = example.replace('    # backup_url: ${CAMERA_BACKUP_URL}', '    backup_url: rtsp://127.0.0.1:8554/backup')
          .replace('${GB28181_B_PASSWORD}', marker);
      }
    }
    await fs.writeFile(config, contents, {mode: 0o600});
    phase = '启动标准版 edit';
    const lanAddress = positionTest || brandingOnly || loopbackOnly ? '' : lanIPv4();
    const args = ['edit', '--config', config, '--web-port', '0', '--web-code-file', codeFile];
    if (lanAddress) args.push('--web-listen', '0.0.0.0');
    const child = spawn(executable, args, {
      cwd: dir, stdio: ['ignore', 'pipe', 'ignore'],
      env: {SystemRoot: process.env.SystemRoot, PATH: process.env.PATH, STREAMBRIDGE_ASSETS: assetsDirectory,
        STREAMBRIDGE_FFPROBE: process.env.STREAMBRIDGE_FFPROBE}
    });
    const closed = new Promise(resolve => child.once('close', resolve));
    try {
      const listener = await editorAddress(child);
      const address = new URL(listener);
      if (lanAddress) address.hostname = lanAddress;
      const origin = address.origin;
      const code = (await fs.readFile(codeFile, 'utf8')).trim();
      if (positionTest) {
        if (!monitorOnly) await layerPositionSmoke(await context.newPage(), origin, code, assetsDirectory);
        if (!layerPositionOnly) {
          phase = '大规模运行状态、拓扑与目标定位';
          await require('./monitor-smoke.cjs')(await context.newPage(), origin, code);
        }
      }
      else if (scenario === 'single') await singleCamera(await context.newPage(), origin, code, config);
      else await openPage(context, origin, config, code, marker, Boolean(lanAddress), uploadLogo);
    } finally {
      child.kill();
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      await closed;
      clearTimeout(timer);
    }
  } finally {
    await fs.rm(dir, {recursive: true, force: true});
  }
}

async function main() {
  const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
  const browserKind = process.env.STREAMBRIDGE_TEST_BROWSER_KIND || 'chromium';
  const browserType = {chromium, firefox, webkit}[browserKind];
  if (!browserType) throw new Error('unsupported browser kind');
  phase = '启动 ' + browserKind;
  const browser = await browserType.launch({
    ...(browserPath ? {executablePath: browserPath} : {})
  });
  try {
    if (!brandingOnly) {
      for (const width of [1366, 390, 320]) {
        const mobile = width < 500;
        const context = await browser.newContext({viewport: {width, height: mobile ? 844 : 900}, isMobile: mobile,
          hasTouch: mobile, colorScheme: 'light', serviceWorkers: 'block'});
        try {
          await run(context, 'layers');
          if (!monitorOnly) console.log('图层定位和排序 · ' + width + ' px 通过');
          if (!layerPositionOnly) console.log('运行状态与拓扑 · ' + width + ' px 通过');
        } finally {
          await context.close();
        }
      }
    }
    if (layerPositionOnly || monitorOnly) return;
    const viewports = brandingOnly ? [[1366, 768], [768, 1024], [390, 844], [320, 568]] : [[1366, 900], [390, 844]];
    for (const [width, height] of viewports) {
      const mobile = width <= 768;
      console.log('测试 ' + width + ' px');
      phase = '打开 Chromium 测试窗口';
      const context = await browser.newContext({
        viewport: {width, height},
        isMobile: mobile, hasTouch: mobile, colorScheme: 'light', serviceWorkers: 'block'
      });
      try {
        if (!brandingOnly) await run(context, 'single');
        await run(context);
      } finally {
        await context.close();
      }
      console.log(width + ' px 通过');
    }
    await readOnlySmoke(browser);
    console.log('只读账号通过');
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  // Browser errors may contain form values. Print only the test location.
  if (phase === '大规模运行状态、拓扑与目标定位') {
    const location = error?.stack?.match(/monitor-smoke[.]cjs:[0-9]+/);
    if (location) phase += ' · ' + location[0];
  }
  const frame = error?.stack?.split('\n').find(line => line.includes('editor-smoke.cjs:') && !line.includes('at check '));
  const line = frame?.match(/editor-smoke\.cjs:(\d+)/)?.[1];
  console.error('工作台冒烟测试失败 · ' + phase + (line ? ' · 行 ' + line : ''));
  process.exitCode = 1;
});
