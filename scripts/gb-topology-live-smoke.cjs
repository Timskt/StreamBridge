'use strict';

// TestGBTopologyBrowserAgainstLiveGateway closes the selected Catalog call
// after Chromium sends the per-call counters verified in the open dialog.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: operatorCode,
  STREAMBRIDGE_VIEWER_CODE: viewerCode, STREAMBRIDGE_TEST_BROWSER: browserPath,
  STREAMBRIDGE_SCREENSHOT_DIR: screenshotDir} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(operatorCode && viewerCode && operatorCode !== viewerCode);

const button = (scope, name) => scope.getByRole('button', {name, exact: true});
const key = call => 'call:' + call.id + ':' + call.started_unix_ms;
const rate = (value, period) => (value * 1000 / period.elapsed_ms).toFixed(1) + ' fps';
const frames = value => value + ' 帧';

async function snapshot(page, action) {
  const [response] = await Promise.all([page.waitForResponse('**/api/status'), action?.()]);
  assert.equal(response.status(), 200);
  const data = await response.json();
  const window = data.media_window;
  assert.ok(window.elapsed_ms > 0);
  const start = new Date(window.start).toISOString().slice(11, 23);
  const end = new Date(window.end).toISOString().slice(11, 23);
  await page.locator('.topology-description').filter({hasText: start + ' – ' + end}).waitFor();
  const input = window.inputs.find(item => item.source === 'cam');
  assert.equal(data.processing.length, 1);
  assert.equal(data.filter_limit.max, 1);
  assert.equal(data.filter_limit.active, 1);
  assert.equal(data.filter_limit.waiting, 0);
  const worker = data.processing[0];
  assert.equal(worker.source, 'cam#door');
  assert.equal(worker.starts, 1);
  assert.ok(worker.pid > 0);
  assert.equal(window.encoding.length, 1);
  const encoder = window.encoding[0];
  assert.equal(encoder.source, 'cam');
  assert.equal(encoder.channel, 'door');
  assert.equal(encoder.state, 'encoding');
  assert.equal(worker.fps_limit, 5);
  assert.ok(input.frames > encoder.output_frames && encoder.input_frames > encoder.output_frames && encoder.output_frames > 0);
  const shared = data.playbacks.find(call => call.source === 'cam');
  const own = data.playbacks.find(call => call.source === 'cam#door');
  assert.ok(shared && own && shared.id !== own.id);
  assert.equal(own.target, 'main');
  assert.equal(shared.target, 'main');
  const parent = data.sources.find(source => source.id === 'cam');
  const child = data.sources.find(source => source.id === 'cam#door');
  assert.deepEqual(parent.targets[0].virtual_channels, ['door']);
  assert.equal(parent.targets[0].device_id, 'parent-id');
  assert.equal(child.targets[0].device_id, 'door-id');
  return {window, input, encoder, worker, own, shared, sessions: parent.sessions + child.sessions};
}

async function checkDestinations(source, {shared, own, window}) {
  const primary = await source.locator('[data-branch=""] [data-node="GB · main"]').innerText();
  assert.match(primary, /主通道 · 等待平台点播/);
  assert.doesNotMatch(primary, /fps|kbps|首帧|最长间隔/);
  const branch = source.locator('[data-branch="#door"]');
  for (const [title, call] of [['GB 目录 · main', shared], ['GB · main', own]]) {
    const text = await branch.locator('[data-node="' + title + '"]').innerText();
    if (call.stage === 'closed') {
      assert.match(text, /等待平台点播/);
      assert.doesNotMatch(text, /fps/);
      continue;
    }
    const row = window.playbacks.find(item => item.id === call.id);
    assert.equal(row.target_number, 1);
    assert.ok(text.includes('点播 ' + call.id + ' · 写出 ' + rate(row.written_frames, window)));
  }
}

async function checkCall(dialog, sample, call) {
  const {window, input, encoder, worker, sessions} = sample;
  const output = window.playbacks.find(item => item.id === call.id);
  assert.equal(call.stage, 'streaming');
  assert.ok(output.written_frames > 0);
  const shared = call.source === 'cam';
  assert.equal(output.channel, shared ? 'door' : undefined);
  const label = '点播 ' + call.id + ' · GB main · ' + (shared ? '共享目录' : '独立注册') + ' door · UDP';
  const picker = dialog.getByLabel('点播或处理分支');
  assert.deepEqual(await picker.selectOption({label}), [key(call)]);
  const view = await dialog.evaluate(root => {
    const metrics = container => Object.fromEntries(Array.from(container.querySelectorAll('.metric'), metric =>
      [metric.querySelector('small').textContent, metric.querySelector('strong').textContent]));
    const stages = Array.from(root.querySelectorAll('.media-window-stage'), stage => ({
      id: stage.dataset.stage, title: stage.querySelector('h4').textContent,
      rate: stage.querySelector('.media-window-rate').textContent,
      values: Array.from(stage.querySelectorAll('dd'), node => node.textContent)
    }));
    const branch = root.querySelector('.flow-encoder');
    const target = root.querySelector('.flow-call');
    const action = root.querySelector('.flow-actions button').getBoundingClientRect();
    return {stages, id: target.dataset.playback, source: metrics(root.querySelector('.flow-report > .stats')),
      branch: metrics(branch), target: metrics(target),
      fits: [document.documentElement, root, root.querySelector('.flow-report')].every(node => node.scrollWidth <= node.clientWidth + 1),
      reachable: action.top >= 0 && action.bottom <= innerHeight && action.left >= 0 && action.right <= innerWidth};
  });
  assert.ok(view.fits && view.reachable, 'overflow or inaccessible diagnostic action');
  assert.equal(view.id, key(call));
  assert.equal(view.source['GB 会话'], String(sessions));
  assert.equal(view.branch['进程 ID'], String(worker.pid));
  assert.equal(view.branch['输入 / 输出帧'], worker.input_frames + ' / ' + worker.output_frames);
  assert.equal(view.target['本机写出'], frames(call.video_frames));
  assert.equal(view.target['最长写出间隔'], call.max_video_gap_ms + ' ms');
  assert.equal(view.target['队列峰值'], frames(call.queue_peak_frames));
  assert.equal(view.target['恢复次数'], String(call.recoveries));
  const queue = q => [frames(q.queued), frames(q.discarded_video)];
  assert.deepEqual(view.stages, [
    {id: 'input', title: '来源', rate: rate(input.frames, window),
      values: [frames(input.frames), ...queue(input.ps_queue), ...queue(input.au_queue)]},
    {id: 'encoding', title: '虚拟通道 · door', rate: rate(encoder.output_frames, window),
      values: [frames(encoder.input_frames) + ' · ' + rate(encoder.input_frames, window),
        frames(encoder.output_frames), frames(encoder.skipped_frames), ...queue(encoder.queue)]},
    {id: 'output', title: 'GB 本机写出', rate: rate(output.written_frames, window),
      values: [frames(output.written_frames), ...queue(output.queue)]}
  ]);
  assert.match(await dialog.innerText(), /接收与解码请在平台侧核实/);
}

async function capture(page, label) {
  if (!screenshotDir) return;
  await fs.mkdir(screenshotDir, {recursive: true});
  await page.screenshot({path: path.join(screenshotDir, 'gb-topology-' + label + '.png'), animations: 'disabled'});
}

async function exercise(browser, mobile, errors) {
  const page = await browser.newPage({timezoneId: 'UTC', hasTouch: mobile, isMobile: mobile,
    viewport: mobile ? {width: 390, height: 844} : {width: 1366, height: 900}});
  page.setDefaultTimeout(8500);
  page.on('pageerror', error => errors.push(error.name));
  page.on('request', request => {
    const url = new URL(request.url());
    if (/^https?:$/.test(url.protocol) && url.origin !== address) errors.push('external request');
    if (/^\/api\/(preview|gb\/playback)/.test(url.pathname)) errors.push('unexpected media control');
  });
  await page.goto(address, {waitUntil: 'domcontentloaded'});
  await page.locator('#code').fill(mobile ? viewerCode : operatorCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await page.locator('.source-status').first().waitFor();
  if (mobile) await page.locator('#nav-toggle').tap();
  const first = await snapshot(page, () => page.locator('#topology').click());
  if (!mobile) assert.equal(await page.locator('#sources button small').innerText(), '2 输出');
  assert.equal(first.sessions, 2);
  assert.ok(first.shared.video_frames > first.own.video_frames);
  assert.equal(await page.locator('section.flow').count(), 1);
  const source = page.locator('section.flow[data-source="cam"]');
  const branch = source.locator('[data-branch="#door"]');
  assert.equal(await branch.locator('.destinations .flow-node').count(), 2);
  assert.match(await branch.locator('[data-node="GB 目录 · main"]').innerText(), /共用注册 · parent-id/);
  assert.match(await branch.locator('[data-node="GB · main"]').innerText(), /设备 door-id/);
  await checkDestinations(source, first);
  assert.ok((await source.locator('.flow-origin').innerText()).includes(rate(first.input.frames, first.window)));
  assert.ok((await branch.locator('[data-node="虚拟通道 · door"]').innerText()).includes(rate(first.encoder.output_frames, first.window)));
  await capture(page, mobile ? 'mobile' : 'desktop');
  const inspect = button(source, '链路详情 · cam');
  if (mobile) await inspect.tap();
  else await inspect.press('Enter');
  const dialog = page.locator('#flow-details[open]');
  const picker = dialog.getByLabel('点播或处理分支');
  await picker.selectOption({label: '虚拟通道 · door'});
  assert.deepEqual(await dialog.locator('.media-window-stage').evaluateAll(items => items.map(item => item.dataset.stage)), ['input', 'encoding']);
  assert.equal(await button(dialog, '来源配置').count(), mobile ? 0 : 1);
  await checkCall(dialog, first, first.own);
  if (mobile) {
    await dialog.locator('.flow-call summary').tap();
    await dialog.locator('.flow-call details[open]').waitFor();
  }
  await checkCall(dialog, first, first.shared);
  assert.equal(await dialog.locator('.flow-report').evaluate(node => node.scrollTop), 0);
  await capture(page, mobile ? 'mobile-details' : 'desktop-details');
  if (mobile) {
    await button(dialog, '关闭').tap();
    await dialog.waitFor({state: 'detached'});
    await page.close();
    return;
  }

  const refreshed = await snapshot(page);
  await checkDestinations(source, refreshed);
  assert.equal(await picker.inputValue(), key(first.shared));
  assert.equal(refreshed.worker.pid, first.worker.pid);
  assert.ok(refreshed.own.video_frames > first.own.video_frames && refreshed.shared.video_frames > first.shared.video_frames);
  await checkCall(dialog, refreshed, refreshed.own);
  await checkCall(dialog, refreshed, refreshed.shared);
  const counters = ({source, video_frames, video_pts_90k, bytes}) => ({source, video_frames, video_pts_90k, bytes});
  const written = call => refreshed.window.playbacks.find(item => item.id === call.id).written_frames;
  process.stdout.write(JSON.stringify({shared: counters(refreshed.shared), own: counters(refreshed.own),
    windowMS: refreshed.window.elapsed_ms, input: refreshed.input.frames, encoded: refreshed.encoder.output_frames,
    sharedFrames: written(refreshed.shared), ownFrames: written(refreshed.own),
    rssMiB: refreshed.worker.rss_mib, cpuPercent: refreshed.worker.cpu_percent}) + '\n');

  const after = await snapshot(page);
  assert.equal(after.shared.stage, 'closed');
  await checkDestinations(source, after);
  assert.equal(after.sessions, 1);
  assert.equal(after.worker.pid, first.worker.pid);
  assert.equal(after.window.playbacks.length, 1);
  assert.ok(after.own.video_frames > refreshed.own.video_frames + 5);
  assert.equal(await picker.inputValue(), 'input');
  assert.match(await dialog.locator('.flow-notice').innerText(), /已切至来源/);
  assert.equal(await dialog.locator('.flow-call').count(), 0);
  assert.ok(await picker.evaluate(node => node === document.activeElement));
  await checkCall(dialog, after, after.own);
  await capture(page, 'remaining');
  await button(dialog, '点播诊断').click();
  const selected = page.locator('.call[open]');
  await selected.waitFor();
  assert.equal(await selected.getAttribute('data-call'), String(after.own.id));
  assert.ok(await selected.locator(':scope > summary').evaluate(node => node === document.activeElement));
}

async function run() {
  const browser = await chromium.launch({headless: true, ...(browserPath ? {executablePath: browserPath} : {})});
  try {
    const errors = [];
    await exercise(browser, true, errors);
    await exercise(browser, false, errors);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
}

run().catch(error => {
  const message = String(error.stack || error).replaceAll(operatorCode, '[redacted]').replaceAll(viewerCode, '[redacted]');
  console.error(message);
  process.exitCode = 1;
});
