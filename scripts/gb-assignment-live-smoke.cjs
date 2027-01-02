'use strict';

// The Go test supplies both SIP peers and decodes their captures. Return only
// the counters needed to locate each status observation in each RTP stream.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: code,
  STREAMBRIDGE_TEST_BROWSER: executablePath, STREAMBRIDGE_SCREENSHOT_DIR: shots} = process.env;
delete process.env.STREAMBRIDGE_LIVE_CODE;
const button = (root, name) => root.getByRole('button', {name, exact: true});
let phase = 'login';

async function exercise(page) {
  const errors = [];
  const samples = [];
  let encoderPID;
  page.setDefaultTimeout(7000);
  page.on('pageerror', err => errors.push(err.name));
  page.on('request', request => {
    const url = new URL(request.url());
    if (/^https?:$/.test(url.protocol) && url.origin !== address) errors.push('external');
    if (/^\/api\/(gb\/playback|director|preview\/)/.test(url.pathname)) errors.push('media control');
  });
  await page.goto(address);
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
  await page.locator('#filters').click();
  const picker = page.getByLabel('选择滤镜模板');
  const outputs = page.locator('.filter-assignments [data-field=filter]');
  const dialog = page.locator('dialog.assignment-picker');
  async function observe(left, right) {
    const expected = [left, right];
    assert.deepEqual(await outputs.evaluateAll(nodes => nodes.map(node => node.value)), expected);
    // A complete window on each new route proves progress past the handoff.
    // Discard the unpaired observation immediately after each reload.
    async function observation(expected) {
      const s = await request('status');
      const window = s.media_window;
      if (s.playbacks?.some(call => call.stage === 'closed')) {
        return {closed: true, capacity: s.playbacks.some(call => call.reason === 'reload_media_capacity')};
      }
      if (!s.running || s.sources.length !== 1 || s.sources[0].sessions !== 2 || s.playbacks?.length !== 2 ||
          window?.playbacks?.length !== 2 || !(window.inputs[0].frames >= 4)) return false;
      const calls = [];
      for (const [index, target] of ['left', 'right'].entries()) {
        const call = s.playbacks.find(item => item.target === target);
        const row = window.playbacks.find(entry => entry.id === call?.id);
        if (call?.stage !== 'streaming' || row?.target_number !== index + 1 || (row.filter || '') !== expected[index] ||
            !(row.written_frames >= 4) || row.queue.discarded_video !== 0) return false;
        const {id, started_unix_ms, source, target: label, video_frames, video_pts_90k, bytes} = call;
        calls.push({id, started_unix_ms, source, target: label, video_frames, video_pts_90k, bytes});
      }
      const workers = s.processing || [];
      const active = Number(expected.some(Boolean));
      if (s.filter_limit.max !== 1 || s.filter_limit.active !== active || s.filter_limit.waiting || workers.length > 1) return false;
      const worker = workers[0];
      if (active && (!worker?.pid || worker.source !== 'cam' || worker.filter !== 'privacy' || worker.starts !== 1 ||
          worker.state !== 'encoding' || !(window.encoding?.[0].output_frames >= 4))) return false;
      if (!active && worker && (worker.pid || worker.state !== 'idle')) return false;
      return {calls, pid: worker?.pid, rss: worker?.rss_mib, cpu: worker?.cpu_percent, starts: worker?.starts || 0};
    }
    let sample;
    for (let i = 0; i < 32; i++) {
      sample = await page.evaluate(observation, expected);
      if (sample) break;
      await page.waitForTimeout(250);
    }
    assert.ok(sample, 'missing stable media window');
    if (sample.closed) {
      phase += sample.capacity ? ' · reload_media_capacity' : ' · premature close';
      throw new Error('dialog closed');
    }
    if (sample.pid) {
      encoderPID ||= sample.pid;
      assert.equal(sample.pid, encoderPID);
    }
    if (sample.starts !== (samples.length ? 1 : 0)) {
      phase += ' · starts ' + Number(sample.starts) + ' in step ' + samples.length;
      throw new Error('encoder start count');
    }
    samples.push(sample);
  }

  async function apply(left, right) {
    const [applied] = await Promise.all([page.waitForResponse('**/api/reload'), button(page, '保存并应用全部配置').click()]);
    assert.equal(applied.status(), 200);
    await page.waitForFunction(() => document.getElementById('edit-state').textContent === '已应用' &&
      !document.getElementById('workspace').inert);
    await observe(left, right);
  }

  async function assign(target) {
    phase = 'assign ' + target;
    await button(page, '批量分配').click();
    await dialog.getByLabel('按协议筛选').selectOption('GB28181');
    await dialog.getByRole('searchbox').fill(target);
    await button(dialog, '全选筛选结果').click();
    await button(dialog, '核对分配').click();
    const row = dialog.getByRole('listitem');
    assert.ok((await row.innerText()).includes(target));
    const extra = target === 'left' ? 1 : 0;
    assert.ok((await dialog.locator('.assignment-summary').innerText()).includes('新增 ' + extra + ' 个'));
    await button(dialog, '校验并写入草稿').click();
    await button(page, '撤销批量分配').waitFor();
    await apply('privacy', target === 'left' ? '' : 'privacy');
  }

  phase = 'original';
  await picker.selectOption({label: 'privacy'});
  await observe('', '');
  await assign('left');
  await assign('right');
  phase = 'protected';
  await picker.selectOption({label: 'other'});
  await button(page, '批量分配').click();
  assert.equal(await dialog.locator('label').filter({hasText: '隐私保护'}).count(), 2);
  assert.equal(await dialog.locator('input[type=checkbox]:disabled').count(), 2);
  assert.ok(await button(dialog, '全选筛选结果').isDisabled());
  assert.ok(await button(dialog, '核对分配').isDisabled());
  if (shots) {
    await fs.mkdir(shots, {recursive: true});
    await page.screenshot({path: path.join(shots, 'gb-assignment-protected.png'), animations: 'disabled'});
  }
  await button(dialog, '关闭').click();
  await picker.selectOption({label: 'privacy'});
  // This fixture uses synthetic pixels. Only a deliberate per-output edit
  // can detach a protected binding. The batch selector must refuse it.
  phase = 'release left';
  await outputs.nth(0).selectOption('');
  await apply('', 'privacy');
  phase = 'release right';
  await outputs.nth(1).selectOption('');
  await apply('', '');
  assert.deepEqual(errors, []);
  return samples;
}

async function main() {
  assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
  assert.ok(code);
  const browser = await chromium.launch({executablePath: executablePath || undefined});
  try {
    const page = await browser.newPage({viewport: {width: 1366, height: 900}});
    const samples = await exercise(page);
    process.stdout.write(JSON.stringify(samples));
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  const line = error?.stack?.match(/gb-assignment-live-smoke[.]cjs:[0-9]+/);
  console.error('GB assignment failed at ' + phase + ' · ' + error.name + (line ? ' · ' + line[0] : ''));
  process.exitCode = 1;
});
