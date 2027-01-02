'use strict';
const assert = require('node:assert/strict');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const url = process.env.STREAMBRIDGE_LIVE_URL;
const code = process.env.STREAMBRIDGE_LIVE_CODE;
const sensor = process.env.STREAMBRIDGE_SENSOR_CODE;
const phone = process.env.STREAMBRIDGE_LAYOUT === 'phone';
if (!url || new URL(url).hostname !== '127.0.0.1' || !code || !sensor) throw new Error('enhancement test requires a loopback gateway');

function observe(forceMJPEG) {
  if (forceMJPEG) Object.defineProperty(window, 'VideoDecoder', {value: undefined});
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  const ref = document.createElement('canvas');
  ref.width = 32;
  ref.height = 18;
  const probe = ref.getContext('2d', {willReadFrequently: true});
  window.enhancementFrames = [];
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = draw.apply(this, args);
    if (!this.canvas.closest('#video-preview') || !(args[0] instanceof ImageBitmap || typeof VideoFrame !== 'undefined' && args[0] instanceof VideoFrame)) return result;
    const name = this.canvas.closest('.comparison-side')?.getAttribute('aria-label') || 'applied';
    draw.call(probe, this.canvas, 0, 0, 32, 18);
    const pixels = probe.getImageData(0, 0, 32, 18).data;
    let sum = 0;
    let color = 0;
    let hash = 0;
    for (let i = 10 * 32 * 4; i < pixels.length; i += 4) {
      sum += pixels[i] + pixels[i + 1] + pixels[i + 2];
      color += Math.abs(pixels[i] - pixels[i + 1]) + Math.abs(pixels[i] - pixels[i + 2]);
      hash = Math.imul(hash, 31) + (pixels[i] >> 3) | 0;
    }
    window.enhancementFrames.push({name, at: performance.now(), brightness: sum / (32 * 8 * 3), color: color / (32 * 8 * 2), hash});
    if (window.enhancementFrames.length > 400) window.enhancementFrames.shift();
    return result;
  };
}

const button = (page, name) => page.getByRole('button', {name, exact: true});
const branch = page => page.evaluate(async () => (await request('status')).processing.find(value => value.filter === 'quality'));
const rows = (page, name, after = 0) => page.evaluate(({name, after}) => window.enhancementFrames.filter(value => value.name === name && value.at > after), {name, after});
const mark = page => page.evaluate(() => performance.now());
const motion = (page, name, after = 0) => page.waitForFunction(({name, after}) => {
  const frames = window.enhancementFrames.filter(value => value.name === name && value.at > after);
  return frames.length >= 7 && new Set(frames.map(value => value.hash)).size >= 4;
}, {name, after}, {timeout: 11000});
const median = data => data.map(value => value.brightness).sort((a, b) => a - b)[data.length >> 1];
const maximumGap = frames => frames.slice(1).reduce((value, row, i) => Math.max(value, Math.round(row.at - frames[i].at)), 0);

async function screenshot(page, name) {
  const dir = process.env.STREAMBRIDGE_ENHANCEMENT_SCREENSHOTS;
  if (!dir) return;
  const path = require('node:path');
  const scroll = await page.evaluate(() => {
    const top = window.scrollY;
    window.scrollTo({top: 0, behavior: 'instant'});
    return top;
  });
  try {
    await page.screenshot({path: path.join(dir, (phone ? 'phone' : 'desktop') + name + '.png'), fullPage: true});
  } finally {
    await page.evaluate(top => window.scrollTo({top, behavior: 'instant'}), scroll);
  }
}

async function apply(page) {
  await button(page, '保存并应用全部配置').click();
  await page.waitForFunction(() => document.querySelector('#edit-state').textContent === '已应用' && !document.querySelector('#workspace').inert, null, {timeout: 8000});
}

async function section(box, key, expanded = true) {
  const group = box.locator('[data-enhancement=' + key + ']');
  if (await group.evaluate(node => node.open) !== expanded) await group.locator('summary').click();
  return group;
}

async function checkRegionDrag(page, zones, area) {
  const selector = zones.getByRole('combobox', {name: '局部增强选区'});
  assert.ok(await selector.evaluate(node => node === document.activeElement), 'focus the region selector after adding');
  // Test the position left by the UI. Scrolling here can hide a focus bug
  // and does not account for occlusion by the sticky toolbar.
  const points = await area.evaluate(node => {
    const toolbar = document.querySelector('.toolbar').getBoundingClientRect().bottom;
    const map = node.getBoundingClientRect();
    const start = {x: map.left + map.width * .15, y: map.top + map.height * .45};
    const end = {x: map.left + map.width * .6, y: map.top + map.height * .9};
    const hit = point => node.contains(document.elementFromPoint(point.x, point.y));
    return {toolbar, top: map.top, bottom: map.bottom, viewport: innerHeight, start, end, hit: hit(start) && hit(end)};
  });
  console.log('region drag · ' + JSON.stringify(points));
  assert.ok(points.top >= points.toolbar && points.bottom <= points.viewport && points.hit, 'region grid is covered');
  if (phone) {
    const session = await page.context().newCDPSession(page);
    async function touch(type, ...touchPoints) {
      await session.send('Input.dispatchTouchEvent', {type, touchPoints});
      // CDP may acknowledge a touch before Chromium dispatches the corresponding pointer event.
      await page.evaluate(() => new Promise(requestAnimationFrame));
    }
    try {
      const rectangle = area.locator('span');
      const initial = await rectangle.getAttribute('style');
      await touch('touchStart', points.start);
      await touch('touchMove', points.end);
      assert.notEqual(await rectangle.getAttribute('style'), initial, 'touch did not move the box');
      await touch('touchCancel');
      assert.equal(await rectangle.getAttribute('style'), initial, 'cancel did not restore the region');
      await touch('touchStart', points.start);
      await touch('touchMove', points.end);
      await touch('touchEnd');
    } finally {
      await session.detach();
    }
  } else {
    await page.mouse.move(points.start.x, points.start.y);
    await page.mouse.down();
    await page.mouse.move(points.end.x, points.end.y, {steps: 5});
    await page.mouse.up();
  }
  const actual = await zones.locator('.enhancement-coordinates input').evaluateAll(inputs =>
    Object.fromEntries(inputs.map(input => [input.dataset.field, input.valueAsNumber])));
  console.log('region percentages · ' + JSON.stringify(actual));
  for (const [field, expected] of Object.entries({x: 15, y: 45, width: 45, height: 45})) {
    assert.ok(Math.abs(actual[field] - expected) < 1, 'dragged region ' + field + ' = ' + actual[field] + '%');
  }
}

async function waitForBranch(page, ready) {
  const deadline = Date.now() + 7000;
  let status;
  do {
    status = await branch(page);
    if (status?.state === 'encoding' && status.enhancement?.samples && ready(status)) return status;
    await page.waitForTimeout(220);
  } while (Date.now() < deadline);
  throw new Error('enhancement did not settle: ' + JSON.stringify(status));
}

async function checkStableMeter(page, original) {
  const first = await waitForBranch(page, ({enhancement}) => enhancement.coverage === 96);
  let result = first;
  let baseline = 0;
  const deadline = Date.now() + 6000;
  for (;;) {
    assert.equal(result.pid, original.pid, 'gamma and metering changes must keep the same encoder');
    assert.equal(result.starts, original.starts);
    const meter = result.enhancement;
    assert.equal(meter.gamma, 1.8);
    assert.equal(meter.coverage, 96);
    assert.equal(meter.environment, 'fallback');
    baseline = Math.max(baseline, meter.baseline.samples);
    assert.ok(meter.samples >= first.enhancement.samples && Date.parse(meter.sampled_at) > Date.parse(original.enhancement.sampled_at));
    if (meter.samples >= first.enhancement.samples + 2) break;
    assert.ok(Date.now() < deadline, 'meter did not deliver three consecutive samples');
    await page.waitForTimeout(250);
    result = await branch(page);
  }
  // The hourly baseline can start a new bucket during these three samples.
  assert.ok(baseline >= 1);
}

async function checkVariableTTL(page, original) {
  await page.evaluate(() => request('variables', undefined, {operation: 'set', namespace: 'business', key: 'light', type: 'number', value: 64, ttl_seconds: 3}));
  const active = await waitForBranch(page, row => row.enhancement.environment === 'lux');
  const expired = await waitForBranch(page, row => row.enhancement.environment === 'fallback');
  assert.ok(expired.enhancement.samples > active.enhancement.samples);
  assert.equal(active.pid, original.pid);
  assert.equal(expired.pid, original.pid);
  assert.equal(expired.starts, original.starts);
}

async function sensorRequest(page, path, body, expected = 403) {
  const response = await page.request.fetch(url + '/api/' + path, {
    method: body ? 'POST' : 'GET', data: body, maxRedirects: 0,
    headers: {Authorization: 'Bearer ' + sensor, Origin: url}
  });
  assert.equal(response.status(), expected, 'sensor scope on ' + path);
  if (expected === 200) assert.deepEqual(await response.json(), {accepted: true});
  await response.dispose();
}

async function checkWeatherHints(page, environment, meter, original) {
  const since = await mark(page);
  const select = environment.getByLabel('辅助数据来源');
  const key = environment.getByLabel('变量引用');
  const use = async (kind, name) => {
    await select.selectOption(kind);
    await key.fill(name);
    await apply(page);
  };
  const set = (value, ttl) => page.evaluate(({value, ttl}) => request('variables', undefined, {
    operation: 'set', namespace: 'business', key: 'weather', type: 'string', value, ttl_seconds: ttl
  }), {value, ttl});
  const at = status => Date.parse(status.enhancement.sampled_at);
  const confirm = async (hint, after) => {
    const status = await waitForBranch(page, row => row.enhancement.environment === hint && at(row) > after);
    assert.equal(status.pid, original.pid);
    assert.equal(status.starts, original.starts);
    assert.equal(status.enhancement.gamma, 1.8);
    return status;
  };
  await use('weather', 'business:weather');
  const missing = await confirm('fallback', at(await branch(page)));
  await set('rain', 12);
  const active = await confirm('weather', at(missing));
  await meter.getByText(/画面 \+ 天气/).waitFor();
  await set('unrecognized', 12);
  const invalid = await confirm('fallback', at(active));
  await meter.getByText(/变量过期或无效/).waitFor();
  await set('night', 4);
  const valid = await confirm('weather', at(invalid));
  await confirm('fallback', at(valid));
  await select.selectOption('combined');
  assert.equal(await environment.getByLabel('天气变量').inputValue(), 'business:weather');
  await environment.getByLabel('照度变量').fill('business:light');
  await environment.getByLabel('日照变量').fill('business:day');
  await apply(page);
  assert.equal(await select.inputValue(), 'combined');
  assert.equal(await environment.getByLabel('日照变量').inputValue(), 'business:day');
  assert.equal(await environment.getByLabel('照度变量').inputValue(), 'business:light');
  const lux = {operation: 'set', namespace: 'business', key: 'light', type: 'number', value: 1200, ttl_seconds: 4};
  await sensorRequest(page, 'variables', {...lux, key: 'day'});
  await sensorRequest(page, 'variables', {...lux, namespace: 'camera'});
  await sensorRequest(page, 'variables?namespace=business&key=light');
  await sensorRequest(page, 'status');
  await sensorRequest(page, 'workflow');
  await sensorRequest(page, 'workflow/graphs');
  await sensorRequest(page, 'variables', lux, 200);
  await page.evaluate(() => request('variables', undefined, {operation: 'set', namespace: 'business', key: 'day', type: 'bool', value: true, ttl_seconds: 8}));
  await set('night', 8);
  const inputs = status => (status.enhancement.environment_inputs || []).sort();
  const combined = await waitForBranch(page, row => inputs(row).length === 3);
  assert.deepEqual(inputs(combined), ['daylight', 'lux', 'weather']);
  assert.equal(combined.pid, original.pid);
  assert.equal(combined.enhancement.environment, 'combined');
  await meter.getByText(/画面 \+ .*、.*、/).waitFor();
  const partial = await waitForBranch(page, row => inputs(row).length === 2);
  assert.deepEqual(inputs(partial), ['daylight', 'weather']);
  assert.equal(partial.enhancement.environment_ignored, 1);
  await meter.getByText(/1 项过期或无效/).waitFor();
  await screenshot(page, '-environment');
  if (phone) {
    await page.setViewportSize({width: 320, height: 720});
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'combined inputs overflow at 320 px');
    await page.setViewportSize({width: 390, height: 844});
  }
  const expired = await confirm('fallback', at(partial));
  assert.equal(expired.enhancement.environment_ignored, 3);
  assert.equal(expired.enhancement.environment_inputs, undefined);
  await select.selectOption('lux');
  assert.equal(await key.inputValue(), 'business:light');
  await apply(page);
  await confirm('fallback', at(await branch(page)));
  const frames = await rows(page, 'applied', since);
  assert.ok(new Set(frames.map(frame => frame.hash)).size >= 7, 'weather binding interrupted live output');
  const gap = maximumGap(frames);
  assert.ok(gap < 1200, 'weather hint changes interrupted live preview for ' + gap + ' ms');
  console.log('weather + daylight + lux · ' + frames.length + ' frames · max gap ' + gap + ' ms · missing, recognized, unsupported, partial and full TTL, scoped writes and rebinding');
}

async function checkQualityAlert(page, diagnosis, regions, original) {
  const since = await mark(page);
  const threshold = diagnosis.locator('input[data-field=alert_below]');
  const height = regions.locator('input[data-field=height]');
  const width = regions.locator('input[data-field=width]');
  const exclusion = regions.getByRole('switch', {name: '排除'});
  // The upper half of the moving fixture has uniform white content. Meter
  // it alone for a deterministic health score without freezing the stream.
  await height.fill('40');
  await width.fill('100');
  await exclusion.uncheck();
  const set = async value => {
    await threshold.fill(String(value));
    await apply(page);
    assert.equal(await threshold.inputValue(), String(value));
  };
  await set(100);
  await page.evaluate(async () => {
    const {current} = await workflowRequest('GET', undefined, undefined, '/api/workflow/graphs');
    await request('workflow/graphs', undefined, {operation: 'save', revision: current.revision, graph: {
      id: 'quality-watch', entry: 'write', paused: false,
      alert: {source: 'camera', filter: 'quality', reason: 'quality_low', edge: 'both'},
      nodes: [{id: 'write', action: 'set_variable', value_path: '/edge', payload: {key: 'quality-edge', type: 'string', ttl_seconds: 60}}]
    }});
  });
  // The sensor can route to this graph but cannot write its output variable.
  await sensorRequest(page, 'workflow/input', {event_id: 'spoof-alert', node_id: 'graph.quality-watch', payload: {edge: 'raised'}});
  const edge = async (name, count) => {
    const deadline = Date.now() + 10000;
    let observed;
    let revision;
    do {
      const response = await page.evaluate(() => workflowRequest('GET'));
      const history = response.history || [];
      assert.ok(history.length <= count && history.every(item => item.node_id === 'graph.quality-watch' && item.origin === 'alert' && item.success), 'unexpected workflow history');
      observed = response.schedules?.find(item => item.id === 'quality-watch')?.quality;
      if (history.length === count && observed?.state === (name === 'raised' ? 'raised' : 'clear')) {
        assert.ok(observed.source === 'camera' && observed.filter === 'quality' && Date.parse(observed.sampled_at));
        assert.ok(name === 'raised' ? observed.score < observed.threshold : observed.score >= observed.threshold);
        const result = await page.evaluate(() => workflowRequest('GET', undefined, undefined, '/api/variables?key=quality-edge'));
        assert.equal(result.variable.value, name);
        revision = result.variable.revision_text;
        break;
      }
      await page.waitForTimeout(200);
    } while (Date.now() < deadline);
    assert.ok(revision, 'no confirmed ' + name + ' edge, last state: ' + observed?.state);
    const row = await waitForBranch(page, row => row.enhancement.alert === (name === 'raised'));
    assert.equal(row.pid, original.pid);
    assert.equal(row.starts, original.starts);
    assert.equal(row.enhancement.alert, name === 'raised');
    return revision;
  };
  const raised = await edge('raised', 1);
  await set(1);
  const cleared = await edge('cleared', 2);
  assert.ok(BigInt(cleared) > BigInt(raised));
  await page.evaluate(async () => {
    const {current} = await workflowRequest('GET', undefined, undefined, '/api/workflow/graphs');
    await request('workflow/graphs', undefined, {operation: 'pause', revision: current.revision, id: 'quality-watch'});
  });
  await height.fill('20');
  await width.fill('20');
  await exclusion.check();
  await set(70);
  const frames = await rows(page, 'applied', since);
  assert.ok(new Set(frames.map(frame => frame.hash)).size >= 7, 'workflow alert interrupted live output');
  const gap = maximumGap(frames);
  assert.ok(gap < 1200, 'workflow alert interrupted live preview for ' + gap + ' ms');
  console.log('quality alert · raised and cleared, blocked unauthorized input · ' + frames.length + ' frames · max gap ' + gap + ' ms');
  return cleared;
}

async function checkQualityWorkflow(page, clearedRevision) {
  const open = async id => {
    if (!await page.locator('#' + id).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#' + id).click();
  };
  await open('workflow');
  const panel = page.locator('.workflow-trigger');
  const reason = panel.getByLabel('告警类型');
  const filter = panel.getByLabel('告警滤镜');
  assert.equal(await reason.inputValue(), 'quality_low');
  assert.equal(await filter.inputValue(), 'quality');
  await reason.selectOption('registration_retry');
  assert.equal(await filter.count(), 0);
  await panel.getByLabel('告警目标').waitFor();
  await reason.selectOption('quality_low');
  assert.equal(await panel.getByLabel('告警目标').count(), 0);
  await filter.selectOption('quality');
  assert.match(await filter.locator('option:checked').innerText(), /低于 70 分/);
  await panel.getByLabel('告警时机').selectOption('raised');
  assert.equal(await page.getByLabel('模拟告警边沿').count(), 0);
  await panel.getByLabel('告警时机').selectOption('both');
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'workflow alert inputs overflow');
  await button(page, '保存工作流').click();
  await page.getByText(/工作流已保存，版本/).waitFor();
  // Both simulated edges must leave the live destination revision intact.
  const observedEdge = () => page.evaluate(async () => {
    const result = await workflowRequest('GET', undefined, undefined, '/api/variables?key=quality-edge');
    return {value: result.variable.value, revision: result.variable.revision_text};
  });
  const before = await observedEdge();
  assert.deepEqual(before, {value:'cleared', revision:clearedRevision});
  await button(page, '载入自动触发样本').click();
  const sample = JSON.parse(await page.locator('.workflow-sample textarea').inputValue());
  assert.ok(sample.filter === 'quality' && sample.source === 'camera' && sample.target === '' && sample.score < sample.threshold && sample.threshold === 70);
  await button(page, '模拟执行').click();
  await page.getByText('样本事件通过。', {exact: true}).waitFor();
  await page.getByLabel('模拟告警边沿').selectOption('cleared');
  await button(page, '载入自动触发样本').click();
  const cleared = JSON.parse(await page.locator('.workflow-sample textarea').inputValue());
  assert.ok(cleared.edge === 'cleared' && cleared.score >= cleared.threshold && cleared.threshold === 70);
  await button(page, '模拟执行').click();
  await page.getByText('样本事件通过。', {exact: true}).waitFor();
  assert.deepEqual(await observedEdge(), before, 'simulation changed the live variable');
  assert.equal(await page.evaluate(async () => (await workflowRequest('GET')).history?.length), 2, 'simulation changed the live history');
  await button(page, '启用').click();
  const evidence = page.locator('.workflow-quality-status');
  await button(page, '刷新记录').click();
  await evidence.getByText('等待有效样本').waitFor();
  assert.equal(await evidence.getAttribute('data-state'), 'waiting');
  await screenshot(page, '-workflow');
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  await button(page, '暂停').click();
  await evidence.waitFor({state:'detached'});
  await open('enhancement');
}

async function uploadReference(page, box) {
  const group = await section(box, 'reference');
  const image = await page.evaluate(() => {
    const canvas = document.createElement('canvas');
    canvas.width = 96;
    canvas.height = 64;
    const surface = canvas.getContext('2d');
    surface.fillStyle = '#707070';
    surface.fillRect(0, 0, canvas.width, canvas.height);
    return canvas.toDataURL('image/png').split(',')[1];
  });
  const picker = group.getByLabel('受控素材');
  await picker.selectOption('directory.png');
  await button(group, '选用素材').click();
  await group.getByText('已选用 directory.png', {exact: true}).waitFor();
  await group.getByLabel('导入本地素材').setInputFiles({name: 'invalid.png', mimeType: 'image/png', buffer: Buffer.from('not a picture')});
  await button(group, '上传并选用').click();
  await group.locator('[role=status].danger').waitFor();
  assert.equal(await picker.inputValue(), 'directory.png');
  assert.equal(await page.evaluate(() => config.filters[filterIndex].enhancement.reference_file), 'directory.png');
  await group.getByLabel('导入本地素材').setInputFiles({name: 'sample.png', mimeType: 'image/png', buffer: Buffer.from(image, 'base64')});
  await button(group, '上传并选用').click();
  await group.getByText('已选用 sample.png', {exact: true}).waitFor();
  await group.getByRole('img', {name: '图片素材预览'}).evaluate(img => img.decode());
  assert.equal(await picker.inputValue(), 'sample.png');
  assert.ok(await button(group, '删除所选素材').isDisabled());
  assert.ok(await group.locator('summary').evaluate(node => document.activeElement === node));
}

async function checkLivePresets(page, box) {
  const picker = box.getByLabel('画质预设');
  const presets = await page.evaluate(() => enhancementPresets.map(([, title, spec]) => ({title, mode: spec.mode})));
  const preview = await page.locator('#video-preview').elementHandle();
  let longest = 0;
  let count = 0;
  let peakRSS = 0;
  const timing = ({state, starts, startup, input_frames, output_frames, input_queue, latency_ms, max_gap_ms}) =>
    ({state, starts, startup, input_frames, output_frames, input_queue, latency_ms, max_gap_ms});
  for (const [index, {title, mode}] of presets.entries()) {
    const before = (await rows(page, 'applied')).at(-1);
    const previous = await branch(page);
    await picker.selectOption(String(index));
    await apply(page);
    const applied = await waitForBranch(page, ({enhancement}) => enhancement.mode === mode &&
      Date.parse(enhancement.sampled_at) > Date.parse(previous.enhancement.sampled_at));
    const start = await mark(page);
    await motion(page, 'applied', start);
    const frames = await rows(page, 'applied', start);
    const gap = maximumGap(await rows(page, 'applied', before.at - 1));
    if (gap >= 1500) {
      console.log(JSON.stringify({title, gap, untilSample: Math.round(start - before.at),
        previous: timing(previous), applied: timing(applied), current: timing(await branch(page))}));
    }
    assert.ok(gap < 2500, title + ' interrupted live playback for ' + gap + ' ms');
    assert.ok(await preview.evaluate(node => node === document.querySelector('#video-preview')), title + ' replaced the preview');
    const colors = frames.slice(-4).map(frame => frame.color);
    if (title === '黑白' || title === '红外灰阶') assert.ok(Math.max(...colors) < 5, title + ' still has color');
    else assert.ok(Math.min(...colors) > 15, title + ' lost color');
    count += frames.length;
    longest = Math.max(longest, gap);
    peakRSS = Math.max(peakRSS, applied.rss_mib || 0);
  }
  console.log('desktop applied ' + presets.length + ' presets · dynamic frames ' + count + ' · max gap ' + longest + ' ms · max sampled encoder RSS ' + peakRSS.toFixed(1) + ' MiB');
  await button(box, '恢复默认').click();
  await button(box, '手动').click();
  await box.getByRole('slider', {name: 'Gamma'}).fill('0.8');
  await box.getByRole('slider', {name: '强度', exact: true}).fill('100');
  const diagnosis = await section(box, 'diagnostics');
  await diagnosis.locator('input[data-field=sample_seconds]').fill('1');
  await apply(page);
  await waitForBranch(page, ({enhancement}) => enhancement.mode === 'manual' && enhancement.gamma === .8);
}

async function checkReferenceLink(page, box) {
  await button(box, '打开素材库').click();
  await page.getByRole('heading', {name: 'sample.png', exact: true}).waitFor();
  const links = page.locator('.asset-library-references');
  for (const stage of ['当前草稿', '已保存', '运行中']) await links.getByText(stage, {exact: true}).waitFor();
  assert.ok(await button(page, '删除素材').isDisabled());
  const status = await page.evaluate(async () => (await fetch('/api/assets/delete?file=sample.png', {method: 'POST', headers: {Authorization: 'Bearer ' + editCode}})).status);
  assert.equal(status, 409, 'server must protect the reference even if the browser skips the draft guard');
  await links.getByRole('button', {name: 'quality / 画质参考图'}).first().click();
  await box.getByText('已选用 sample.png', {exact: true}).waitFor();
  assert.equal(await page.locator('#enhancement').getAttribute('aria-current'), 'page');
}

async function checkEnvironmentReference(page, box) {
  const environment = await section(box, 'environment');
  const select = environment.getByLabel('辅助数据来源');
  await select.selectOption('combined');
  await environment.getByLabel('天气变量').fill('business:weather');
  await apply(page);
  await page.evaluate(() => request('variables', undefined, {operation: 'set', namespace: 'business', key: 'weather', type: 'string', value: 'rain', ttl_seconds: 60}));
  if (phone) await page.locator('#nav-toggle').click();
  await page.locator('#variables').click();
  await page.getByLabel('命名空间', {exact: true}).selectOption('business');
  await button(page.locator('.variables-keys'), 'weather').click();
  if (phone) await button(page.getByRole('navigation', {name: '变量中心视图'}), '历史').click();
  await button(page.locator('.variables-references'), 'quality · 画质增强 · 环境辅助').click();
  const input = environment.getByLabel('天气变量');
  assert.equal(await input.inputValue(), 'business:weather');
  assert.ok(await input.evaluate(node => node === document.activeElement && node.closest('details').open));
  assert.equal(await page.locator('#enhancement').getAttribute('aria-current'), 'page');
  await select.selectOption('lux');
  await apply(page);
}

async function checkPresetControls(page, box) {
  const preset = box.getByLabel('画质预设');
  const choices = await preset.locator('optgroup option').evaluateAll(list => list.map(node => node.value));
  assert.equal(choices.length, 32);
  for (const value of choices) {
    await preset.selectOption(value);
    assert.ok(await page.evaluate(index => {
      const e = config.filters[filterIndex].enhancement;
      return e.auto_color && e.persist_baseline && e.reference_file === 'sample.png' && e.zones.length === 1 && e.environment.variable === 'business:light' &&
        Object.entries(enhancementPresets[index][2]).every(([key, value]) => e[key] === value);
    }, Number(value)), 'preset failed: ' + value);
  }
  await button(box, '仅分析').click();
  assert.equal(await box.getByRole('slider', {name: 'Gamma'}).count(), 0);
  await button(box, '自动').click();
  await button(box, '手动覆盖 5 分钟').click();
  await button(box, '恢复自动').click();
  await box.getByRole('switch', {name: '锁定参数'}).check();
  assert.ok(await button(box, '手动覆盖 5 分钟').isDisabled());
  await button(box, '关闭').click();
  assert.equal(await box.locator('.enhancement-details').count(), 0);
  await button(box, '自动').click();
  assert.ok(await page.evaluate(() => {
    const e = config.filters[filterIndex].enhancement;
    return e.reference_file === 'sample.png' && e.zones.length === 1 && e.environment.variable === 'business:light';
  }), 'temporary off/on discarded metering and reference settings');
  await button(box, '恢复默认').click();
  assert.equal(await box.getByRole('slider', {name: '强度', exact: true}).inputValue(), '65');
}

(async () => {
  const browser = await chromium.launch({executablePath: process.env.STREAMBRIDGE_TEST_BROWSER || undefined, args: ['--no-proxy-server']});
  try {
    const page = await browser.newPage({viewport: phone ? {width: 390, height: 844} : {width: 1366, height: 900}, isMobile: phone, hasTouch: phone});
    page.setDefaultTimeout(9000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await page.addInitScript(observe, phone);
    await page.goto(url, {waitUntil: 'domcontentloaded'});
    await page.locator('#code').fill(code);
    await button(page, '登录').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#enhancement').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#enhancement').focus();
    await page.keyboard.press('Enter');
    const box = page.locator('.enhancement-card');
    const meter = page.locator('.enhancement-meter');
    await box.getByRole('heading', {name: '画质增强'}).waitFor();
    const before = await page.locator('.filter-visual').boundingBox();
    const side = await box.boundingBox();
    assert.ok(phone ? side.y > before.y : side.x > before.x + before.width - 3, 'preview and settings layout');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'horizontal overflow');
    await button(page, '预览已应用效果').click();
    await motion(page, 'applied');
    await meter.getByRole('img').waitFor();
    assert.equal(await meter.locator('.enhancement-histogram > span').count(), 16);
    assert.match(await meter.textContent(), /置信度.*P10/);
    if (!phone) await checkLivePresets(page, box);
    const darkStart = await mark(page);
    await motion(page, 'applied', darkStart);
    const original = await branch(page);
    assert.ok(original.pid > 0 && original.enhancement.samples > 0);
    const dark = median(await rows(page, 'applied', darkStart));
    const lastBefore = (await rows(page, 'applied')).at(-1).at;
    const preview = await page.locator('#video-preview').elementHandle();
    await button(page, '编辑图层').click();
    await button(page, '调整画质').click();
    assert.ok(await preview.evaluate(node => node === document.querySelector('#video-preview')), 'lost preview while changing tools');
    const gamma = box.getByRole('slider', {name: 'Gamma'});
    await gamma.fill('1.8');
    const diagnosis = await section(box, 'diagnostics');
    const baseline = diagnosis.getByRole('switch', {name: '按小时维护基线'});
    const persist = diagnosis.getByRole('switch', {name: '重启后恢复基线'});
    assert.ok(await persist.isDisabled());
    await baseline.check();
    await persist.check();
    await baseline.uncheck();
    assert.ok(await persist.isDisabled() && !await persist.isChecked());
    await baseline.check();
    await persist.check();
    await diagnosis.locator('input[data-field=alert_below]').fill('70');
    const environment = await section(box, 'environment');
    await environment.getByLabel('辅助数据来源').selectOption('lux');
    await environment.locator('input[data-field=variable]').fill('business:light');
    const regions = await section(box, 'regions');
    await button(page, '添加测光区').click();
    assert.equal(await box.getByRole('switch', {name: '排除'}).isChecked(), true);
    await apply(page);
    assert.ok(await regions.evaluate(node => node.open), 'saving unexpectedly collapsed the edited metering region');
    const updated = await mark(page);
    await motion(page, 'applied', updated);
    await checkStableMeter(page, original);
    await checkVariableTTL(page, original);
    assert.equal(await page.locator('#enhancement').getAttribute('aria-current'), 'page');
    await meter.getByRole('img').waitFor();
    await meter.getByText(/时亮度基线/).waitFor();
    await meter.getByText('等待首次保存').waitFor();
    const hotEdit = await rows(page, 'applied', lastBefore - 1);
    const gap = maximumGap(hotEdit);
    assert.ok(gap < 1200, 'gamma hot edit interrupted live preview for ' + gap + ' ms');
    const pixels = await rows(page, 'applied', updated);
    const bright = median(pixels);
    assert.ok(bright > dark + 24, 'decoded output did not brighten: ' + dark + ' → ' + bright);
    await checkWeatherHints(page, environment, meter, original);
    const clearedRevision = await checkQualityAlert(page, diagnosis, regions, original);
    await diagnosis.getByRole('switch', {name: '色温检测与自动校正'}).check();
    await section(box, 'environment', false);
    await section(box, 'diagnostics', false);
    await section(box, 'regions', false);
    const zones = await section(box, 'zones');
    await button(zones, '添加增强区').click();
    const area = zones.locator('.enhancement-map');
    await checkRegionDrag(page, zones, area);
    const left = zones.locator('input[data-field=x]');
    await left.fill('16');
    await left.press('ArrowUp');
    assert.equal(await left.inputValue(), '16.1');
    for (const action of ['original', 'highlights', 'shadows', 'detail']) await zones.locator('select[data-field=action]').selectOption(action);
    await zones.getByRole('slider', {name: '柔边 %'}).fill('20');
    await uploadReference(page, box);
    await screenshot(page, '-zone');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'expanded settings overflow');
    const reconfigureAt = (await rows(page, 'applied')).at(-1).at;
    await apply(page);
    const reference = await waitForBranch(page, row => row.enhancement.reference?.mean === 112);
    assert.ok(reference.starts > original.starts && reference.enhancement.coverage === 96);
    assert.ok(reference.enhancement.color?.state);
    assert.equal(reference.enhancement.color.correction, 0, 'manual mode must keep the configured warmth');
    await motion(page, 'applied', await mark(page));
    const graphGap = maximumGap(await rows(page, 'applied', reconfigureAt - 1));
    assert.ok(graphGap < 2500, 'zone change stalled playback: ' + graphGap);
    assert.ok(await preview.evaluate(node => node === document.querySelector('#video-preview')));
    await meter.getByText('与参考差值').waitFor();
    await meter.getByText('自动冷暖补偿').waitFor();
    const evidence = meter.locator('[aria-label=判定依据]');
    // The reference is a flat gray image. Depending on the moving source,
    // exposure or displacement may invalidate it before the texture check.
    assert.ok(['insufficient', 'exposure_changed', 'view_changed'].includes(reference.enhancement.detail.state));
    assert.ok(!reference.enhancement.detail_area && !reference.enhancement.detail.samples);
    await evidence.getByText(/可比较区域不足|暂停比较/).waitFor();
    console.log('reference decision · ' + reference.enhancement.detail.state);
    await evidence.getByText(/时基线/).waitFor();
    await section(box, 'reference', false);
    await screenshot(page, '-active');
    if (phone) {
      await page.setViewportSize({width: 320, height: 720});
      assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), 'diagnostic evidence overflow at 320 px');
      await page.setViewportSize({width: 390, height: 844});
    }
    await button(page, '停止预览').click();
    await button(page, '原画对比').click();
    await motion(page, '原画');
    await motion(page, '草稿效果');
    await button(page, '滑动').click();
    const slider = page.getByRole('slider', {name: '原画显示比例'});
    await slider.fill('67');
    assert.equal(await slider.getAttribute('aria-valuetext'), '原画 67%');
    await button(page, '并排').click();
    await button(zones, '取对照原画').click();
    await area.locator('canvas').waitFor();
    assert.equal(await area.locator('canvas').evaluate(node => node.width), 320);
    await screenshot(page, '');
    await button(page, '关闭对照').click();
    assert.equal(await area.locator('canvas').evaluate(node => node.width), 0, 'reference frame retained after comparison closed');
    await section(box, 'reference');
    await checkReferenceLink(page, box);
    await section(box, 'reference', false);
    await checkEnvironmentReference(page, box);
    await checkQualityWorkflow(page, clearedRevision);
    await checkPresetControls(page, box);
    assert.deepEqual(errors, []);
    console.log((phone ? 'phone MJPEG' : 'desktop WebCodecs') + ' · dynamic frames ' + pixels.length + ' · median image brightness ' + dark.toFixed(1) + ' → ' + bright.toFixed(1) + ' · same encoder max gap ' + gap + ' ms · graph change max gap ' + graphGap + ' ms · TTL and asset references verified');
  } finally {
    await browser.close();
  }
})().catch(error => {console.error(error.stack);process.exitCode = 1;});
