'use strict';

// Opt-in integration smoke for the real Go editor and Gateway. The caller
// supplies only a loopback URL and the temporary local editor login code.
const assert = require('node:assert/strict');
const {execFileSync} = require('node:child_process');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const url = process.env.STREAMBRIDGE_LIVE_URL;
const code = process.env.STREAMBRIDGE_LIVE_CODE;
const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
if (!url || !code || !url.startsWith('http://127.0.0.1:')) {
  throw new Error('the live director smoke requires a loopback editor URL and temporary code');
}

const button = (page, name) => page.getByRole('button', {name, exact: true});
const colors = {
  black: pixel => pixel.every(value => value < 85),
  green: pixel => pixel[0] < 130 && pixel[1] > 130 && pixel[2] < 140,
  cyan: pixel => pixel[0] < 130 && pixel[1] > 130 && pixel[2] > 130,
  red: pixel => pixel[0] > 150 && pixel[1] < 130 && pixel[2] < 130,
};

async function waitFor(page, predicate, message, timeout = 5000, argument) {
  try {
    await page.waitForFunction(predicate, argument, {timeout});
  } catch {
    throw new Error(message + ': ' + await page.locator('#notice').textContent() + ': ' + await page.locator('#page').innerText().catch(() => 'page unavailable'));
  }
}

async function pixelAt(page, x, y) {
  return page.locator('#video-preview canvas').evaluate((canvas, point) => {
    const context = canvas.getContext('2d', {willReadFrequently: true});
    return {pixel: Array.from(context.getImageData(point.x, point.y, 1, 1).data).slice(0, 3), frame: window.previewStats.frames};
  }, {x, y});
}

async function backendPreviewCount(page, code) {
  return page.evaluate(async code => {
    const response = await fetch('/__director_test/preview', {headers: {Authorization: 'Bearer ' + code}, cache: 'no-store'});
    return response.ok ? Number(await response.text()) : -1;
  }, code);
}

async function waitForPixel(page, x, y, matches, label) {
  const deadline = Date.now() + 6000;
  let matchingFrames = 0;
  let lastPixel, lastFrame = 0;
  while (Date.now() < deadline) {
    const sample = await pixelAt(page, x, y);
    lastPixel = sample.pixel;
    if (!matches(lastPixel)) matchingFrames = 0;
    else if (sample.frame > lastFrame) matchingFrames++;
    lastFrame = sample.frame;
    if (matchingFrames >= 2) return lastPixel;
    await new Promise(resolve => setTimeout(resolve, 180));
  }
  assert.ok(lastPixel, label + ' output canvas did not contain a decoded frame');
  assert.fail(label + ' output pixel was not stable across decoded frames: ' + lastPixel.join(','));
}

async function runtimeScene(page, name, timeout = 7000) {
  await waitFor(page, expected => {
    const current = document.querySelector('.director-runtime-summary > div:first-child strong');
    return current?.textContent === expected;
  }, 'director runtime did not select ' + name, timeout, name);
}

async function run() {
  let browser;
  const errors = [];
  const previewRequests = new Set();
  const previewTerminals = new Set();
  const previewEvents = [];
  try {
    browser = await chromium.launch({headless: true, ...(browserPath ? {executablePath: browserPath} : {})});
    const page = await browser.newPage({viewport: {width: 1440, height: 960}});
    page.on('pageerror', error => errors.push(error.message));
    page.on('request', request => {
      if (request.method() === 'GET' && new URL(request.url()).pathname === '/api/preview') {
        previewRequests.add(request);
        previewEvents.push('opened');
      }
    });
    const markTerminal = request => {
      if (previewRequests.has(request)) {
        previewTerminals.add(request);
        previewEvents.push(request.failure()?.errorText || 'finished');
      }
    };
    page.on('requestfinished', markTerminal);
    page.on('requestfailed', markTerminal);
    const instrumentPreview = () => {
      Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true});
      const stats = window.previewStats = {frames: 0, maxGapMs: 0};
      const draw = CanvasRenderingContext2D.prototype.drawImage;
      let previous;
      CanvasRenderingContext2D.prototype.drawImage = function (...args) {
        const result = draw.apply(this, args);
        if (this.canvas.closest('#video-preview') && args[0] instanceof ImageBitmap) {
          const now = performance.now();
          if (stats.frames) stats.maxGapMs = Math.max(stats.maxGapMs, Math.round(now - previous));
          if (window.temperatureVideoStats && window.temperatureVideoStats.frames++) {
            window.temperatureVideoStats.maxGapMs = Math.max(window.temperatureVideoStats.maxGapMs, Math.round(now - previous));
          }
          previous = now;
          stats.frames++;
        }
        return result;
      };
    };
    await page.addInitScript(instrumentPreview);
    await page.goto(url, {waitUntil: 'domcontentloaded', timeout: 4000});
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await button(page, '场景编排').click();
    await waitFor(page, () => document.querySelector('#director-status')?.textContent === '运行中', 'live editor did not report a running gateway');
    assert.equal(await page.locator('#director-trigger').isDisabled(), false, 'the RTSP output was not assigned to the shared filter');

    await button(page, '实时输出').click();
    await waitFor(page, () => {
      const text = document.querySelector('#video-preview .description')?.textContent || '';
      const changes = text.match(/画面变化 (\d+) 次/);
      return changes && Number(changes[1]) >= 5;
    }, 'the live Gateway preview did not show sustained changing decoded frames', 7000);
    assert.equal(previewRequests.size, 1, 'one browser view should keep one MJPEG request');
    const {preview_decoders: decoder, sources} = await page.evaluate(() => request('status'));
    assert.match(sources.find(source => source.id === 'cam').codec_parameter, /^avc1\.[a-f0-9]{6}$/);
    assert.equal(decoder.active, 1, 'MJPEG decoder was missing from resource accounting');
    if (['linux', 'win32'].includes(process.platform)) assert.ok(decoder.rss_mib > 0);
    await waitForPixel(page, 15, 15, colors.black, 'privacy-mask baseline');
    const peer = await browser.newPage({viewport: {width: 1024, height: 844}});
    peer.on('pageerror', error => errors.push(error.message));
    await peer.addInitScript(instrumentPreview);
    await peer.goto(url, {waitUntil: 'domcontentloaded', timeout: 4000});
    await peer.locator('#code').fill(process.env.STREAMBRIDGE_VIEWER_CODE);
    await button(peer, '登录').click();
    await button(peer, '预览 cam/main').click({timeout: 5000});
    const changing = () => /画面变化 ([5-9]|\d{2,}) 次/.test(document.querySelector('#video-preview .description')?.textContent);
    await waitFor(peer, changing, 'second viewer did not receive changing video', 8000);
    await waitForPixel(peer, 24, 24, colors.black, 'second viewer mask');
    const shared = await page.evaluate(async () => (await request('status')).preview_decoders);
    assert.equal(shared.active, 1);
    assert.equal(shared.viewers, 2);
    await peer.setViewportSize({width: 390, height: 844});
    await peer.getByRole('switch', {name: '节省流量'}).click();
    await waitFor(page, async () => (await request('status')).preview_decoders.active === 2, 'compact preview missing');
    await waitFor(peer, changing, 'compact viewer stopped', 9000);
    await waitForPixel(peer, 24, 24, colors.black, 'compact viewer mask');
    const concurrent = await peer.evaluate(() => window.previewStats);
    await peer.close();
    await waitFor(page, async () => {
      const status = (await request('status')).preview_decoders;
      return status.active === 1 && status.viewers === 1;
    }, 'second decoder was not released');
    const before = await page.evaluate(() => window.previewStats.frames);
    await waitFor(page, n => window.previewStats.frames >= n + 5, 'first viewer stalled after peer disconnected', 5000, before);
    console.log('concurrent MJPEG', JSON.stringify(concurrent));
    const branch = await page.evaluate(async () => {
      const {processing} = await request('status');
      return processing.find(entry => entry.state === 'encoding' && entry.output_frames > 0);
    });
    assert.ok(branch?.pid > 0 && branch.input_frames > 0 && branch.starts >= 1,
      'the actual shared encoder did not report its process and frame counters');

    // Set the permanent restoration scene, then apply a scene name and layer edit
    // while the decoded view remains open. The two pixel locations prove both
    // that changes reached encoded video and that the baseline mask stayed active.
    await page.locator('#director-scene-list .director-scene').nth(0).click();
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'set scene did not reach the real Director API');
    await runtimeScene(page, '值守场景');
    await waitForPixel(page, 104, 100, colors.green, 'guard scene');

    await page.locator('#director-inspector [data-field=name]').fill('值守场景·热更新');
    await page.locator('#director-layer-strip [role=listitem] button[aria-selected]').first().click();
    await button(page, '专家').click();
    await page.locator('#director-inspector [data-field=x]').fill('110');
    await page.locator('#director-inspector [data-field=color]').fill('#00ffff');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用', 'real save/apply did not finish');
    await waitForPixel(page, 114, 100, colors.cyan, 'hot-applied guard layer');
    assert.equal(previewRequests.size, 1, 'metadata and layer apply restarted the browser preview request');

    // Upload through the actual asset API, then verify the encoded preview.
    await page.getByLabel('编排场景新图层类型').selectOption('image');
    await button(page, '添加图层').click();
    const png = await page.evaluate(() => {
      const canvas = document.createElement('canvas');
      canvas.width = 48;
      canvas.height = 40;
      const context = canvas.getContext('2d');
      context.fillStyle = '#ff00ff';
      context.fillRect(0, 0, canvas.width, canvas.height);
      return canvas.toDataURL().split(',')[1];
    });
    await page.locator('.director-asset-import input[type=file]').setInputFiles({
      name:'live-mark.png', mimeType:'image/png', buffer:Buffer.from(png, 'base64')
    });
    await button(page, '上传并选用').click();
    await page.getByText('已选用 live-mark.png', {exact:true}).waitFor();
    for (const [key, value] of Object.entries({x:150, y:10, width:48, height:40})) {
      await page.locator('#director-inspector [data-field=' + key + ']').fill(String(value));
    }
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用', 'asset apply failed');
    await waitForPixel(page, 172, 30, rgb => rgb[0] > 165 && rgb[1] < 85 && rgb[2] > 165, 'uploaded watermark');
    await waitForPixel(page, 15, 15, colors.black, 'privacy mask after upload');
    assert.equal(previewRequests.size, 1, 'upload and apply restarted preview');

    // A temporary scene must support renewal and cancellation with restoration.
    await page.locator('#director-scene-list .director-scene').nth(1).click();
    await page.locator('#director-mode button').nth(1).click();
    await page.locator('#director-ttl').fill('4');
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'temporary scene trigger failed');
    await runtimeScene(page, '告警场景');
    await waitForPixel(page, 214, 100, colors.red, 'temporary alert scene');
    await button(page, '续期 4 秒').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent === '已延长场景持续时间。', 'scene renewal failed');
    await button(page, '取消激活').last().click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('已取消激活'), 'scene cancellation failed');
    await runtimeScene(page, '值守场景·热更新');
    await waitForPixel(page, 114, 100, colors.cyan, 'cancel restoration');

    await page.locator('#director-ttl').fill('2');
    await page.locator('#director-trigger').click();
    await waitFor(page, () => document.querySelector('#director-feedback')?.textContent.startsWith('场景已提交'), 'second temporary scene trigger failed');
    await runtimeScene(page, '告警场景');
    await waitForPixel(page, 214, 100, colors.red, 'short-lived alert scene');
    await runtimeScene(page, '值守场景·热更新', 7000);
    await waitForPixel(page, 114, 100, colors.cyan, 'TTL automatic restoration');
    await waitForPixel(page, 15, 15, colors.black, 'privacy mask after scene restoration');
    assert.equal(previewRequests.size, 1, 'scene trigger, renewal, cancellation or expiry restarted preview');

    // The output reader and preview must survive a separate browser saving a
    // gateway route. Its next step must run after that browser has closed.
    await button(page, '取消激活').first().click();
    await waitFor(page, () => !document.querySelector('.director-runtime-summary')?.innerText.includes('值守场景·热更新'),
      'the persistent scene did not relinquish the branch');
    const control = await browser.newPage({viewport: {width: 1366, height: 900}});
    control.on('pageerror', error => errors.push(error.message));
    await control.goto(url);
    await control.locator('#code').fill(code);
    await button(control, '登录').click();
    await button(control, '数字视角').click();
    await control.getByRole('checkbox', {name: '巡航预置位 巡航全景'}).check();
    await control.getByRole('checkbox', {name: '巡航预置位 巡航细节'}).check();
    await control.getByLabel('每个预置位停留（秒）').fill('5');
    await button(control, '保存并启用巡航').click();
    await waitFor(control, () => document.querySelector('#digital-cruise-runtime')?.textContent.includes('巡航全景'),
      'the real gateway did not apply the digital cruise');
    await control.close();
    await waitForPixel(page, 104, 100, colors.green, 'first gateway cruise preset');
    await waitForPixel(page, 15, 15, colors.black, 'cruise baseline mask');
    await runtimeScene(page, '巡航细节');
    await waitForPixel(page, 104, 100, colors.red, 'next gateway cruise preset after the controller closed');
    await waitForPixel(page, 24, 24, colors.black, 'mask during digital zoom');
    assert.equal(previewRequests.size, 1, 'gateway cruise reopened the preview stream');
    const previewStats = await page.evaluate(() => window.previewStats);
    assert.ok(previewStats.maxGapMs > 0 && previewStats.maxGapMs <= 2500, 'browser preview gap: ' + previewStats.maxGapMs + ' ms');

    await button(page, '网络与日志').click();
    await waitFor(page, () => !document.querySelector('#director-runtime'), 'leaving the Director page did not release its runtime view');
    const cancellationDeadline = Date.now() + 8000;
    let backendPreviewHandlers = -1;
    let consecutiveZeroSamples = 0;
    while (Date.now() < cancellationDeadline && consecutiveZeroSamples < 4) {
      backendPreviewHandlers = await backendPreviewCount(page, code);
      consecutiveZeroSamples = backendPreviewHandlers === 0 ? consecutiveZeroSamples + 1 : 0;
      if (consecutiveZeroSamples < 4) await new Promise(resolve => setTimeout(resolve, 150));
    }
    assert.equal(backendPreviewHandlers, 0, 'the actual Go preview handler remained active after navigation');
    assert.deepEqual(await page.evaluate(async () => (await request('status')).preview_decoders), {active: 0});
    assert.equal(consecutiveZeroSamples, 4, 'the backend preview did not remain closed after navigation');
    assert.equal(previewRequests.size, 1, 'navigation reopened the browser preview stream');
    // The cruise controller saved a new revision from a second browser.
    // Fetch it before starting the next edit, preserving optimistic locking.
    await page.evaluate(() => action('config'));
    // Two distinct colors at the guard marker distinguish clip playback from
    // both a frozen first frame and an early return to the underlying camera.
    const clip = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',
      'color=yellow:s=320x180:r=10:d=3,drawbox=color=blue:t=fill:enable=gte(t\\,1.5)',
      '-threads','1','-an','-c:v','libx264','-pix_fmt','yuv420p','-movflags','frag_keyframe+empty_moov','-f','mp4','pipe:1']);
    await button(page, '场景编排').click();
    await page.locator('#director-filter').selectOption({label:'clip'});
    await page.locator('#director-mode button').first().click();
    await page.locator('#director-trigger').click();
    await runtimeScene(page, '插播测试');
    await button(page, '实时输出').click();
    await waitForPixel(page, 114, 100, colors.cyan, 'clip baseline');
    const clipRequests = previewRequests.size;
    assert.equal(clipRequests, 2, 'the insert template needs one additional preview');
    await page.getByLabel('编排场景新图层类型').selectOption('video');
    await button(page, '添加图层').click();
    await page.locator('.director-asset-import input[type=file]').setInputFiles({
      name:'live-clip.mp4', mimeType:'video/mp4', buffer:clip
    });
    await button(page, '上传并选用').click();
    await page.getByText('已选用 live-clip.mp4', {exact:true}).waitFor();
    await button(page, '保存并应用').click();
    await page.locator('#notice').filter({hasText:'前移到隐私遮罩之前'}).waitFor();
    await waitForPixel(page, 15, 15, colors.black, 'mask after rejected save');
    await button(page, '前移').click();
    const layerRule = page.locator('#director-inspector details[data-appearance-scope="scene-layer"]');
    await layerRule.locator('summary').first().click();
    await layerRule.getByLabel('触发方式').selectOption('manual');
    assert.equal(await layerRule.getByLabel('视频播放方式').inputValue(), 'once');
    await layerRule.getByLabel('重复触发').selectOption('restart');
    const ruleID = await layerRule.getByLabel('规则 ID').inputValue();
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用', 'video apply failed');
    await waitForPixel(page, 114, 100, colors.cyan, 'saved manual insert remains gated');
    await layerRule.getByRole('button', {name:'立即触发', exact:true}).click();
    await waitForPixel(page, 114, 100, ([r,g,b]) => r > 170 && g > 170 && b < 80, 'insert first half');
    await waitForPixel(page, 15, 15, colors.black, 'mask during clip');
    await waitForPixel(page, 114, 100, ([r,g,b]) => r < 80 && g < 80 && b > 160, 'insert second half');
    await waitForPixel(page, 114, 100, colors.cyan, 'EOF guard restoration');
    await waitForPixel(page, 15, 15, colors.black, 'mask after EOF');
    await waitFor(page, async id => {
      const {current} = await request('appearance?source=cam&filter=clip');
      return current.appearances.some(rule => rule.id === id && rule.reason === 'playback_ended');
    }, 'clip finished without recording EOF', 6000, ruleID);

    await layerRule.getByRole('button', {name:'立即触发', exact:true}).click();
    await waitForPixel(page, 114, 100, ([r,g,b]) => r > 170 && g > 170 && b < 80, 'manual replay');
    await layerRule.getByRole('button', {name:'取消本次', exact:true}).click();
    await waitForPixel(page, 114, 100, colors.cyan, 'manual cancel restoration');
    await waitForPixel(page, 15, 15, colors.black, 'mask after manual cancel');
    assert.equal(previewRequests.size, clipRequests, 'video upload, manual trigger, cancel or EOF restarted preview');

    // A second browser reads the saved rule on a narrow viewport. The draft
    // simulation shares server validation and leaves the applied rule intact.
    const narrow = await browser.newPage({viewport: {width:390, height:844}});
    narrow.on('pageerror', error => errors.push(error.message));
    await narrow.goto(url);
    await narrow.locator('#code').fill(code);
    await button(narrow, '登录').click();
    await narrow.locator('#nav-toggle').click();
    await button(narrow, '场景编排').click();
    await narrow.locator('#director-filter').selectOption({label:'clip'});
    await narrow.locator('#director-layer-strip [role=listitem] button').filter({hasText:'视频'}).click();
    const narrowRule = narrow.locator('#director-inspector details[data-appearance-scope="scene-layer"]');
    assert.equal(await narrowRule.getByLabel('触发方式').inputValue(), 'manual');
    const narrowMode = narrowRule.getByLabel('触发方式');
    await narrowMode.selectOption('interval');
    assert.ok(await narrowMode.evaluate(input => document.activeElement === input));
    await narrowRule.getByLabel('首次时间').fill('');
    await narrowRule.getByLabel('仅在指定时段内触发').check();
    await narrowRule.getByText('模拟触发', {exact:true}).click();
    await narrowRule.getByLabel('模拟时间（RFC 3339）').fill('2026-12-28T12:00:00Z');
    await narrowRule.getByRole('button', {name:'计算规则', exact:true}).click();
    await narrowRule.locator('.appearance-feedback').filter({hasText:'后续命中'}).waitFor();
    assert.equal(await narrow.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    const applied = await page.evaluate(async () => (await request('appearance?source=cam&filter=clip')).current.appearances);
    assert.ok(applied.some(rule => rule.id === ruleID && rule.mode === 'manual' && rule.state === 'suppressed'));
    await narrow.close();

    // Drive the same real output via a sensor event rather than by pressing
    // the director button. The indicator is a dynamic text layer rendered in
    // video. Its wider hot label must extend into a formerly blank region.
    await layerRule.getByLabel('触发方式').selectOption('event');
    await layerRule.getByLabel('事件名称').fill('temperature');
    await button(page, '保存并应用').click();
    await waitFor(page, () => document.querySelector('#director-draft')?.textContent === '配置已应用', 'temperature rule apply failed');
    await waitForPixel(page, 114, 100, colors.cyan, 'event rule waits for a reading');
    await page.evaluate(async rule => {
      const {current} = await workflowRequest('GET', undefined, undefined, '/api/workflow/graphs');
      const graph = {id:'temperature-to-media', entry:'threshold', nodes:[
        {id:'threshold', hysteresis:{namespace:'business',key:'temperature.hot',path:'/temperature',high:30,low:27,ttl_seconds:60}, next:'format'},
        {id:'format', script:'temperature = read("/event/temperature")\nhot = read("/hot")\nedge = read("/edge")\nlabel = choose(hot, "OVER TEMPERATURE ", "OK ") + text(temperature)', next:'overlay'},
        {id:'overlay', action:'set_variable', value_path:'/label', payload:{namespace:'business',key:'temperature.display',type:'string',ttl_seconds:60}, next:'rising'},
        {id:'rising', when:{path:'/edge',operator:'eq',value:'raised'}, next:'play'},
        {id:'play', action:'appearance', payload:{source:'cam',filter:'clip',rule,action:'trigger',event:'temperature'}}
      ]};
      await workflowRequest('POST', {operation:'save',revision:current.revision,graph}, undefined, '/api/workflow/graphs');
    }, ruleID);

    const temperature = (suffix, value) => page.evaluate(({suffix,value}) => workflowRequest('POST', {
      event_id:'clip-temperature-'+suffix,node_id:'graph.temperature-to-media',payload:{temperature:value}
    }, undefined, '/api/workflow/input'), {suffix,value});
    async function indicator(hasHighLabel) {
      await waitFor(page, high => {
        const canvas = document.querySelector('#video-preview canvas');
        if (!canvas || canvas.width < 180 || canvas.height < 163) return false;
        const context = canvas.getContext('2d', {willReadFrequently:true});
        const matches = x => {
          const data = context.getImageData(x,135,56,28).data;
          let green = 0;
          for (let i=0; i<data.length; i+=4) {
            if (data[i] > 55 && data[i] < 180 && data[i+1] > 175 && data[i+1]-data[i] > 55 && data[i+1]-data[i+2] > 55) green++;
          }
          return green;
        };
        return matches(18) > 30 && (high ? matches(110) > 30 : matches(110) < 8);
      }, 'temperature text pixels did not update', 5000, hasHighLabel);
    }
    await temperature('cold', 26);
    await indicator(false);
    await temperature('between-cold', 29);
    await waitForPixel(page, 114, 100, colors.cyan, 'in-band reading did not insert');
    await page.evaluate(() => { window.temperatureVideoStats = {frames:0,maxGapMs:0}; });
    const raised = await temperature('raised', 30);
    assert.ok(raised.execution.trace.some(step => step.id === 'play' && step.outcome === 'completed'));
    await waitForPixel(page, 114, 100, ([r,g,b]) => r > 170 && g > 170 && b < 80, 'temperature insert begins');
    await waitForPixel(page, 15, 15, colors.black, 'temperature insert retains mask');
    const inBand = await temperature('between-hot', 28);
    assert.ok(inBand.execution.trace.some(step => step.id === 'rising' && step.outcome === 'unmatched'));
    await waitForPixel(page, 114, 100, ([r,g,b]) => r < 80 && g < 80 && b > 160, 'temperature insert second half');
    await waitForPixel(page, 114, 100, colors.cyan, 'temperature EOF restored previous scene');
    await indicator(true);
    const cleared = await temperature('cleared', 27);
    assert.ok(cleared.execution.trace.some(step => step.id === 'rising' && step.outcome === 'unmatched'));
    await indicator(false);
    await waitForPixel(page, 15, 15, colors.black, 'temperature return retains mask');
    const thermalVideo = await page.evaluate(() => {
      const result = window.temperatureVideoStats;
      delete window.temperatureVideoStats;
      return result;
    });
    assert.ok(thermalVideo.frames >= 12 && thermalVideo.maxGapMs <= 2500, 'temperature transition did not sustain decoded output: ' + JSON.stringify(thermalVideo));
    assert.equal(previewRequests.size, clipRequests, 'temperature changes reopened preview');

    await page.locator('#logout').click();
    await page.setViewportSize({width: 360, height: 740});
    await page.locator('#code').fill(process.env.STREAMBRIDGE_VIEWER_CODE);
    await button(page, '登录').click();
    await page.evaluate(() => Object.assign(window.previewStats, {frames: 0, maxGapMs: 0}));
    // Delay delivery of six real JPEGs in the viewer. The server must
    // change cadence on the existing authenticated request and retain masks.
    await page.evaluate(() => {
      const decode = window.createImageBitmap;
      let remaining = 6;
      window.createImageBitmap = async function (...args) {
        if (remaining > 0 && args[0] instanceof Blob && args[0].type === 'image/jpeg') {
          remaining--;
          await new Promise(resolve => setTimeout(resolve, 570));
        }
        return decode.apply(window, args);
      };
    });
    await button(page, '预览 cam/main').click({timeout: 5000});
    await waitFor(page, () => window.previewStats.frames >= 8 &&
      /画面变化 ([5-9]|\d{2,}) 次/.test(document.querySelector('#video-preview .description')?.textContent),
      'scoped viewer did not decode changing frames', 8000);
    await waitFor(page, () => document.querySelector('#video-preview .description')?.textContent.includes('已降低预览帧率'),
      'viewer feedback was not acknowledged in the live stream', 5000);
    assert.equal(previewRequests.size, clipRequests + 1, 'rate feedback reopened the MJPEG request');
    await waitForPixel(page, 24, 24, colors.black, 'viewer privacy mask');
    const viewerShot = await page.evaluate(async () => {
      const image = await createImageBitmap(await request('snapshot?source=cam%2Fmain'));
      const ctx = document.createElement('canvas').getContext('2d');
      ctx.drawImage(image, 0, 0);
      image.close();
      return Array.from(ctx.getImageData(24, 24, 1, 1).data).slice(0, 3);
    });
    assert.ok(colors.black(viewerShot), 'scoped JPEG did not contain the privacy mask');
    await page.waitForTimeout(5100);
    const viewerStats = await page.evaluate(() => window.previewStats);
    assert.ok(viewerStats.frames >= 20 && viewerStats.maxGapMs <= 2500, JSON.stringify(viewerStats));
    assert.equal(previewRequests.size, clipRequests + 1, 'status refresh restarted scoped preview');
    const segmentStart = Date.now();
    const nextPreview = page.waitForRequest(req => new URL(req.url()).pathname === '/api/preview', {timeout: 8000});
    const retired = await page.evaluate(async code => {
      const response = await fetch('/__director_test/preview', {method: 'POST', headers: {Authorization: 'Bearer ' + code}});
      return response.ok;
    }, code);
    assert.ok(retired);
    await waitFor(page, () => document.querySelector('#video-preview .description')?.textContent.includes('正在重连'),
      'clean decoder shutdown did not trigger bounded recovery');
    assert.equal(await backendPreviewCount(page, code), 0);
    await nextPreview;
    const reopenMs = Date.now() - segmentStart;
    const beforeRecovery = await page.evaluate(() => window.previewStats.frames);
    await waitFor(page, before => window.previewStats.frames >= before + 10 &&
      /画面变化 ([5-9]|\d{2,}) 次/.test(document.querySelector('#video-preview .description')?.textContent),
      'reopened live decoder did not sustain changing frames', 10000, beforeRecovery);
    await waitForPixel(page, 24, 24, colors.black, 'viewer privacy mask after decoder recovery');
    assert.equal(previewRequests.size, clipRequests + 2);
    assert.equal(await backendPreviewCount(page, code), 1);
    const recoveryStats = await page.evaluate(() => window.previewStats);
    let compactID;
    page.on('response', response => {
      const url = new URL(response.url());
      if (url.pathname === '/api/preview' && url.searchParams.get('quality') === 'compact' && response.ok()) {
        compactID = response.headers()['x-preview-id'];
      }
    });
    const quality = page.getByRole('switch', {name: '节省流量'});
    for (const compact of [true, false]) {
      const startFrames = await page.evaluate(() => window.previewStats.frames);
      await quality.click();
      await waitFor(page, before => window.previewStats.frames >= before + 8 &&
        /画面变化 ([5-9]|\d{2,}) 次/.test(document.querySelector('#video-preview .description')?.textContent),
        'viewer quality switch did not recover', 9000, startFrames);
      assert.equal(await quality.isChecked(), compact);
      assert.equal(new URL([...previewRequests].at(-1).url()).searchParams.get('quality'), compact ? 'compact' : null);
      if (compact) {
        // A quality change may retry a 429 while the preceding decoder exits.
        // Measure new requests only after the compact stream has rendered.
        const requestsBeforeFeedback = previewRequests.size;
        assert.ok(compactID, 'compact stream has no feedback ID');
        const status = await page.evaluate(async id => {
          const response = await fetch('/api/preview/rate', {method: 'POST',
            headers: {Authorization: 'Bearer ' + editCode, 'X-Preview-ID': id}});
          return response.status;
        }, compactID);
        assert.equal(status, 204);
        await waitFor(page, () => document.querySelector('#video-preview .description')?.textContent.includes('已降低预览帧率'),
          'compact viewer did not receive rate feedback', 6000);
        const before = await page.evaluate(() => window.previewStats.frames);
        await waitFor(page, frames => window.previewStats.frames >= frames + 4, 'compact viewer stopped after feedback', 5000, before);
        assert.equal(previewRequests.size, requestsBeforeFeedback, 'compact feedback reopened the stream');
      }
      await waitForPixel(page, 24, 24, colors.black, 'privacy after quality switch');
      assert.equal(await backendPreviewCount(page, code), 1);
    }
    await page.locator('#logout').click();
    const releaseDeadline = Date.now() + 6000;
    while (await backendPreviewCount(page, code) && Date.now() < releaseDeadline) await page.waitForTimeout(100);
    assert.equal(await backendPreviewCount(page, code), 0, 'lock retained viewer preview');
    assert.deepEqual(errors, [], 'browser raised a page exception');
    console.log(JSON.stringify({
      passed: true,
      scope: 'real Go Gateway/editor, loopback generated H.264 RTSP camera, filtered RTSP output, Chromium MJPEG preview',
      preview_requests: previewRequests.size,
      previewStats,
      viewerStats,
      recoveryStats, reopenMs,
      thermalVideo,
      browser_preview_requests_closed: previewTerminals.size,
      backend_preview_handlers_after_navigation: backendPreviewHandlers,
      checks: ['decoded moving frames', 'mask pixels', 'scene pixels', 'metadata and layer save/apply', 'MP4 upload, playback and EOF restoration', 'temperature workflow, live text pixels, insert and restore', 'renew', 'cancel restoration', 'TTL restoration', 'cruise after controller closed', 'digital zoom mask'],
      page_errors: errors,
    }, null, 2));
  } finally {
    await browser?.close();
  }
}

run().catch(error => {
  console.error('real Gateway scene director browser smoke failed');
  console.error(error.message);
  process.exitCode = 1;
});
