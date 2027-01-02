'use strict';

// Run through TestVirtualSourceBrowserAgainstLiveGateway. It creates two
// temporary authenticated workbenches and a separate controlled asset root.
const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {createHash} = require('node:crypto');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: loginCode,
  STREAMBRIDGE_TEST_PHASE: phase, STREAMBRIDGE_TEST_VIDEO: video, STREAMBRIDGE_TEST_IMAGE: image,
  STREAMBRIDGE_TEST_ARTIFACTS: artifacts, STREAMBRIDGE_TEST_BROWSER: executablePath,
  STREAMBRIDGE_TEST_VIEWER_CODE: viewerCode} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(loginCode && (phase === 'wizard_outputs' || phase.startsWith('wizard_restart_') || image && video));
const button = (parent, name) => parent.getByRole('button', {name, exact: true});
const field = (page, key) => page.locator('#page [data-field=' + key + ']');
const picker = page => page.locator('[aria-label="频道素材"]');
const tab = (page, name) => button(page.locator('.channel-tabs'), name);
const action = (page, name) => button(page.locator('.channel-actions'), name);
const desktop = {width: 1366, height: 900};
const phone = {width: 390, height: 844};

async function nav(page, selector) {
  if (!(await page.locator(selector).isVisible())) await page.locator('#nav-toggle').click();
  await page.locator(selector).click();
}

async function layout(page, label, size) {
  await page.setViewportSize(size);
  await page.evaluate(async () => {
    await document.fonts.ready;
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  });
  if (artifacts) {
    await page.evaluate(() => window.scrollTo(0, 0));
    await fs.mkdir(artifacts, {recursive: true});
    const fullPage = !await page.locator('dialog[open]').count();
    await page.screenshot({path: path.join(artifacts, label + '-' + size.width + '.png'), fullPage, animations: 'disabled'});
  }
  const overflowing = await page.evaluate(() => Array.from(document.querySelectorAll('html, #page, .source-type, .channel-content, .channel-content .panel, .channel-actions, .channel-check, .channel-batch, .batch-body, .batch-body .panel, .channel-batch footer, .channel-wizard-outputs, .channel-wizard-list, .channel-wizard-options, .channel-order, .channel-trim, .channel-clip, .channel-window, .channel-calendar, .channel-rate, .channel-timeline, .channel-effect-track, .channel-seek, .asset-library-optimize, .asset-optimization-presets, .asset-optimization-audio, .schedule-toolbar, .schedule-list, .schedule-detail, .schedule-simulation, .schedule-simulation-inputs, .schedule-comparison-list'))
    .filter(node => node.scrollWidth > node.clientWidth + 2)
    .map(node => node.className || node.id || node.tagName));
  assert.deepEqual(overflowing, [], label + ': page overflow at ' + size.width + 'px (' + overflowing.join(',') + ')');
  if (label.startsWith('mixed-')) {
    const title = page.locator('#source-name');
    assert.equal(await title.textContent(), 'program');
    assert.ok(await title.evaluate(node => node.clientHeight <= parseFloat(getComputedStyle(node).lineHeight) + 1),
      label + ': short channel title wrapped at ' + size.width + 'px');
  }
}

async function expectStatus(page, match) {
  try { await page.locator('#notice').filter({hasText:match}).waitFor(); }
  catch { throw new Error('Expected ' + match + ', got ' + (await page.locator('#notice').textContent()).slice(0, 190)); }
}

// The Playwright predicate runner accepts synchronous results. Evaluate each
// authenticated API read in the page and retry its resolved result in Node.
async function poll(page, predicate, arg, timeout = 6000) {
  const end = performance.now() + timeout;
  do {
    const result = await page.evaluate(predicate, arg);
    if (result) return result;
    await new Promise(resolve => setTimeout(resolve, 150));
  } while (performance.now() < end);
  throw new Error('Timed out waiting for status: ' + predicate.toString());
}

async function upload(page, file) {
  await page.locator('[aria-label="上传频道素材"]').setInputFiles(file);
  await button(page, '上传并选用').click();
  await page.locator('.channel-placed').filter({hasText:path.basename(file)}).waitFor();
  assert.equal(await picker(page).inputValue(), path.basename(file));
}

async function cancelAndRetryUpload(page) {
  const input = page.getByLabel('上传频道素材');
  const selection = page.locator('.channel-upload .choose-logo span');
  const send = button(page, '上传并选用');
  assert.equal(await selection.textContent(), '选择本机文件');
  await input.setInputFiles(video);
  assert.equal(await selection.textContent(), path.basename(video));
  // A valid MP4 free-space box makes the synthetic clip large enough to
  // interrupt mid-upload on a rate-limited loopback connection.
  await input.evaluate(node => {
    const clip = node.files[0];
    const box = new Uint8Array(4 * 1024 * 1024);
    new DataView(box.buffer).setUint32(0, box.length);
    box.set([102, 114, 101, 101], 4);
    const transfer = new DataTransfer();
    transfer.items.add(new File([clip, box], clip.name, {type: 'video/mp4'}));
    node.files = transfer.files;
    node.dispatchEvent(new Event('change'));
  });
  const network = await page.context().newCDPSession(page);
  await network.send('Network.enable');
  const limits = {offline: false, latency: 0, downloadThroughput: -1, uploadThroughput: 192 * 1024};
  await network.send('Network.emulateNetworkConditions', limits);
  const progress = page.getByRole('progressbar', {name:'素材上传进度'});
  try {
    await send.click();
    await progress.waitFor();
    await page.waitForFunction(() => {
      const bar = document.querySelector('.channel-media progress');
      return bar.value > 0 && bar.value < bar.max;
    });
    const cancel = button(page, '取消上传');
    assert.equal(await send.isDisabled(), true);
    await layout(page, 'uploading', {width:320, height:720});
    assert.ok(await cancel.isVisible());
    await cancel.focus();
    await page.keyboard.press('Enter');
    await progress.waitFor({state:'hidden'});
    await page.locator('.channel-media [role=status]').filter({hasText:'已取消上传'}).waitFor();
    await page.waitForFunction(() => document.activeElement?.textContent === '上传并选用');
    assert.equal(await picker(page).inputValue(), '');
    assert.equal(await input.evaluate(node => node.files.length), 1);
    assert.equal(await selection.textContent(), path.basename(video));
  } finally {
    await network.send('Network.emulateNetworkConditions', {...limits, uploadThroughput:-1});
    await network.detach();
  }
  await page.setViewportSize(desktop);
  await send.click();
  await page.locator('.channel-placed').filter({hasText:path.basename(video)}).waitFor();
  assert.equal(await picker(page).inputValue(), path.basename(video));
  assert.equal(await input.evaluate(node => node.files.length), 0);
  assert.equal(await selection.textContent(), '选择本机文件');
}

async function output(page, slug) {
  await action(page, '配置 RTSP').click();
  await button(page, '新增拉流路径').click();
  await field(page, 'path').fill('/' + slug);
  await field(page, 'username').fill('$' + '{SB_TEST_CHANNEL_USER}');
  await field(page, 'password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
}

function rtspDecoder(address, route, suffix = '') {
  const endpoint = new URL('rtsp://' + address + route);
  endpoint.username = process.env['SB_TEST_CHANNEL_USER' + suffix];
  endpoint.password = process.env['SB_TEST_CHANNEL_PASSWORD' + suffix];
  const decoder = spawn('ffmpeg', ['-nostdin','-v','error','-rtsp_transport','tcp','-analyzeduration','100000','-probesize','32768','-threads','1','-i',endpoint.href,
    '-map','0:v:0','-an','-vsync','0','-pix_fmt','rgb24','-threads','1','-f','rawvideo','pipe:1'], {stdio:['ignore','pipe','ignore']});
  const frames = [];
  const frameBytes = 320 * 180 * 3;
  let pending = Buffer.alloc(0), ended = false;
  const done = new Promise(resolve => decoder.once('close', code => { ended = true; resolve(code); }));
  decoder.stdout.on('data', data => {
    pending = Buffer.concat([pending, data]);
    while (pending.length >= frameBytes) {
      frames.push({at: performance.now(), hash: createHash('sha256').update(pending.subarray(0, frameBytes)).digest('hex')});
      pending = pending.subarray(frameBytes);
    }
  });
  return {frames, done, ended:() => ended, close:() => { if (!ended) decoder.kill('SIGKILL'); }};
}

async function waitWizardOutput(condition, message, timeout = 6500) {
  const end = performance.now() + timeout;
  while (performance.now() < end) {
    if (condition()) return;
    await new Promise(resolve => setTimeout(resolve, 75));
  }
  assert.fail(message);
}

async function wizard(page) {
  const modal = page.locator('dialog.channel-wizard');
  const read = () => page.evaluate(() => request('config'));
  const initial = await read();
  const open = async () => {
    const inline = page.locator('#page .source-type[data-kind=video]');
    if (await inline.isVisible()) await inline.click();
    else {
      await nav(page, '#add-source');
      await page.locator('dialog.source-types [data-kind=video]').click();
    }
  };
  const fieldIn = (parent, name) => parent.locator('[data-field=' + name + ']');
  await open();
  await fieldIn(modal, 'id').fill('discard');
  await page.keyboard.press('Escape');
  assert.deepEqual(await read(), initial);
  assert.equal(await page.locator('#sources button').count(), 0);
  await open();
  await layout(page, 'channel-wizard-content', desktop);
  await layout(page, 'channel-wizard-content', {width:320,height:740});
  await button(modal, '配置输出').click();
  await modal.getByRole('status').filter({hasText:'请选择或上传频道素材'}).waitFor();
  await upload(modal, video);
  for (const [name,value] of Object.entries({id:'wizard',width:'320',height:'180',bitrate_kbps:'260'})) {
    await fieldIn(modal, name).fill(value);
  }
  await button(modal, '配置输出').click();
  await button(modal, '添加输出').click();
  const routes = modal.locator('.channel-wizard-entry');
  const route = modal.locator('.channel-wizard-outputs .panel:visible');
  assert.equal(await route.getByRole('switch', {name:'启用输出'}).isChecked(), false);
  for (const [i,name] of ['primary','backup'].entries()) {
    await routes.nth(i).click();
    await fieldIn(route, 'path').fill('/live/' + name);
    await fieldIn(route, 'username').fill('$' + '{SB_TEST_CHANNEL_USER}');
    await fieldIn(route, 'password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
  }
  await layout(page, 'channel-wizard-outputs', phone);
  await button(modal, '检查与应用').click();
  await button(modal, '预检').click();
  const commit = button(modal, '保存并应用');
  await modal.getByRole('status').filter({hasText:'预检通过'}).waitFor();
  await layout(page, 'channel-wizard-check', phone);
  await layout(page, 'channel-wizard-check', desktop);
  assert.deepEqual(await read(), initial, 'preflight must leave the disk configuration unchanged');
  await commit.click();
  await modal.waitFor({state:'detached'});
  await expectStatus(page, /已保存并应用配置/);
  await verifyWizardRTSP(page, 'wizard');
}

async function batch_rtsp(page) {
  const modal = page.locator('dialog.channel-batch');
  const edit = name => modal.locator('[data-field=' + name + ']');
  const read = () => page.evaluate(() => request('config'));
  const initial = await read();
  const loopback = initial.config.rtsp_listen;
  const otherListener = loopback === '127.0.0.1:18554' ? '127.0.0.1:18555' : '127.0.0.1:18554';
  const status = modal.getByRole('status').and(modal.locator('footer p'));
  const routes = modal.locator('.batch-device');
  const open = async () => {
    const inline = page.locator('#page .source-type[data-kind=batch]');
    if (await inline.isVisible()) await inline.click();
    else {
      await nav(page, '#add-source');
      await page.locator('dialog.source-types [data-kind=batch]').click();
    }
    await modal.waitFor();
  };
  const credentials = async (suffix = '') => {
    await edit('username').fill('$' + '{SB_TEST_CHANNEL_USER' + suffix + '}');
    await edit('password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD' + suffix + '}');
  };
  const specs = async (start) => {
    for (const [key,value] of Object.entries({width:'320', height:'180', fps:'10', bitrate_kbps:'260', start_ms:start})) {
      await edit(key).fill(value);
    }
  };
  const focused = async (key, message) => {
    await status.filter({hasText:message}).waitFor();
    assert.ok(await edit(key).evaluate(node => node === document.activeElement), key + ' should receive focus');
  };
  const generate = button(modal, '生成清单');
  const preflight = button(modal, '批量预检');

  await open();
  await upload(modal, video);
  await edit('mode').selectOption('individual');
  await edit('offset_ms').fill('400');
  await specs('100');
  await button(modal, '下一步').click();
  await modal.getByRole('switch', {name:'按时段注册'}).click();
  await edit('start').fill('22:15');
  await edit('end').fill('22:15');
  await button(modal, '上一步').click();
  await edit('protocol').selectOption('rtsp');
  await button(modal, '下一步').click();
  await edit('prefix').fill('isolated');
  await edit('path_prefix').fill('/live/');
  await edit('rtsp_listen').fill('127.0.0.1:65536');
  await edit('filter').selectOption('quiet');
  await credentials();
  await generate.click();
  await focused('rtsp_listen', '端口范围');
  await edit('rtsp_listen').fill(otherListener);
  await edit('path_prefix').fill('/live//');
  await generate.click();
  await focused('path_prefix', '各段用 / 分隔');
  await edit('path_prefix').fill('/live/');
  await generate.click();
  assert.equal(await edit('path').inputValue(), '/live/01');
  assert.equal(await edit('filter').inputValue(), 'quiet');
  await edit('path').fill('/live/primary');
  await routes.nth(1).click();
  assert.equal(await edit('start_ms').inputValue(), '500');
  await modal.getByLabel('频道素材类型', {exact: true}).selectOption('image');
  await upload(modal, image);
  assert.ok(await edit('start_ms').isDisabled());
  assert.equal(await edit('start_ms').inputValue(), '0');
  await edit('path').fill('live/primary');
  await preflight.click();
  await focused('path', '此拉流路径已存在');
  await edit('path').fill('/live/backup');
  await preflight.click();
  await status.filter({hasText:'保存后需重启网关'}).waitFor();
  assert.deepEqual(await read(), initial);
  await page.keyboard.press('Escape');
  await modal.waitFor({state:'detached'});
  assert.equal(await page.evaluate(() => dirty), false);
  assert.deepEqual(await read(), initial);

  await open();
  await edit('protocol').selectOption('rtsp');
  await picker(modal).selectOption(path.basename(video));
  await button(modal, '选用素材').click();
  await modal.locator('.channel-placed').filter({hasText:path.basename(video)}).waitFor();
  await specs('0');
  await layout(page, 'batch-rtsp-content', desktop);
  await button(modal, '下一步').click();
  await edit('prefix').fill('wizard');
  assert.equal(await edit('rtsp_listen').inputValue(), loopback);
  await credentials();
  await layout(page, 'batch-rtsp-access', phone);
  await generate.click();
  await edit('path').fill('/live/primary');
  await routes.nth(1).click();
  await edit('path').fill('/live/backup');
  await credentials('_2');
  await modal.getByRole('switch', {name:'启用此路径'}).click();
  await modal.locator('.batch-cost').filter({hasText:'1 路启用 · 1 个播放实例'}).waitFor();
  for (const size of [{width:320, height:740}, phone, desktop]) await layout(page, 'batch-rtsp-review', size);
  await preflight.click();
  await status.filter({hasText:'保存并应用后，可使用配置的路径和凭据拉流'}).waitFor();
  await button(modal, '加入草稿').click();
  await modal.waitFor({state:'detached'});
  await expectStatus(page, /2 路 RTSP 路径加入草稿/);
  assert.deepEqual(await read(), initial, 'batch draft must not write the configuration');
  await applyChannel(page);
  await verifyWizardRTSP(page, 'batch_rtsp', '_2');
}

async function verifyWizardRTSP(page, scenario, backupCredentials = '') {
  const rtsp = (await page.evaluate(() => request('config'))).config.rtsp_listen;
  const primary = rtspDecoder(rtsp, '/live/primary');
  let secondary;
  async function toggle(index, enabled) {
    await tab(page, 'RTSP 输出 (2)').click();
    await page.locator('.outputs > select').selectOption({index});
    const state = page.getByRole('switch', {name:'启用此 RTSP 输出'});
    assert.notEqual(await state.isChecked(), enabled);
    await state.click();
    await applyChannel(page);
  }
  let decode;
  try {
    await waitWizardOutput(() => primary.frames.length >= 12, 'active route did not continuously decode');
    const disabled = rtspDecoder(rtsp, '/live/backup', backupCredentials);
    try {
      await waitWizardOutput(disabled.ended, 'disabled RTSP route still accepted a decoder');
      assert.equal(disabled.frames.length, 0);
    } finally { disabled.close(); }
    await toggle(1, true);
    if (backupCredentials) {
      const denied = rtspDecoder(rtsp, '/live/backup');
      try {
        await waitWizardOutput(denied.ended, 'the first path credentials were accepted on the second path');
        assert.equal(denied.frames.length, 0);
        assert.notEqual(await denied.done, 0);
      } finally { denied.close(); }
    }
    secondary = rtspDecoder(rtsp, '/live/backup', backupCredentials);
    await waitWizardOutput(() => secondary.frames.length >= 12, 'enabled second route did not continuously decode');
    const before = secondary.frames.length;
    await toggle(0, false);
    await waitWizardOutput(primary.ended, 'disabled live route did not release its decoder');
    await waitWizardOutput(() => secondary.frames.length >= before + 12, 'remaining route stopped decoding after a change on its peer');
    const maxGap = frames => Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
    const unique = frames => new Set(frames.map(frame => frame.hash)).size;
    assert.ok(!secondary.ended() && unique(primary.frames) >= 10 && unique(secondary.frames.slice(before)) >= 8);
    assert.ok(maxGap(primary.frames) < 2300 && maxGap(secondary.frames) < 2300, 'capture showed a stall');
    const sharedEncoder = await poll(page, async () => {
      const live = await request('status');
      const program = live.sources.find(source => source.id === 'wizard')?.virtual_program;
      return program?.encoder_starts === 1 && program?.encoder_pid;
    });
    assert.ok(sharedEncoder);
    decode = {frames:[primary.frames.length, secondary.frames.length], distinct:[unique(primary.frames), unique(secondary.frames)],
      maxReceiveGapMS:[maxGap(primary.frames), maxGap(secondary.frames)], sharedEncoder:true};
  } finally {
    primary.close();
    secondary?.close();
    await Promise.all([primary.done, secondary?.done]);
  }
  const idleStart = performance.now();
  await poll(page, async () => {
    const source = (await request('status')).sources.find(source => source.id === 'wizard');
    return source?.state === 'idle' && !source.virtual_program?.encoder_pid;
  }, undefined, 26000);
  const idleMS = Math.round(performance.now() - idleStart);

  const viewer = await page.context().browser().newPage({viewport:phone});
  try {
    await viewer.goto(address, {waitUntil:'domcontentloaded'});
    await viewer.locator('#code').fill(viewerCode);
    await button(viewer, '登录').click();
    await viewer.locator('#workspace').waitFor();
    assert.ok(await viewer.locator('#add-source').isHidden());
    assert.equal(await viewer.evaluate(() => {
      openChannelWizard('video');
      openChannelBatch();
      return document.querySelectorAll('dialog.channel-wizard, dialog.channel-batch').length;
    }), 0);
    assert.equal(await viewer.evaluate(async () => fetch('/api/save', {method:'POST', headers:{Authorization:'Bearer ' + editCode,
      'Content-Type':'application/json'}, body:'{}'}).then(response => response.status)), 403);
  } finally { await viewer.close(); }
  console.log(JSON.stringify({scenario, ...decode, idleMS, independentCredentials:!!backupCredentials, readOnly:true}));
}

async function wizard_outputs(page) {
  const size320 = {width:320,height:740};
  const modal = page.locator('dialog.channel-wizard');
  const card = modal.locator('.channel-wizard-outputs .panel:visible');
  const selected = modal.locator('.channel-wizard-entry[aria-current=true]');
  const control = (parent, key) => parent.locator('[data-field=' + key + ']');
  const route = text => modal.locator('.channel-wizard-entry').filter({hasText:text});
  const add = async type => {
    await modal.getByLabel('新增输出类型').selectOption(type);
    await button(modal, '添加输出').click();
  };
  const assign = async (parent, values) => {
    for (const [key, value] of Object.entries(values)) await control(parent, key).fill(value);
  };
  const read = () => page.evaluate(() => request('config'));
  const initial = await read();
  const env = name => '$' + '{SB_TEST_CHANNEL_' + name + '}';
  const user = env('USER'), password = env('PASSWORD');
  const browserTrial = async () => {
    await button(modal, '预检').click();
    await modal.getByRole('status').filter({hasText:'预检通过'}).waitFor();
    await button(modal, '保存配置').click();
    await modal.waitFor({state:'detached'});
  };
  const open = async id => {
    await nav(page, '#add-source');
    await page.locator('dialog.source-types [data-kind=test]').click();
    await assign(modal, {id, width:'320', height:'180', bitrate_kbps:'260'});
    await control(modal, 'audio').selectOption('g711a');
    await button(modal, '配置输出').click();
  };
  const expectError = async (text, field) => {
    await modal.getByRole('status').filter({hasText:text}).waitFor();
    const focus = modal.locator('[aria-invalid=true]');
    assert.equal(await focus.getAttribute('data-field'), field);
    assert.equal(await focus.evaluate(node => node === document.activeElement), true);
  };
  const prepare = button(modal, '检查与应用');

  await open('cancel-only');
  await add('gb');
  await control(modal, 'listen_address').fill('0.0.0.0:19860');
  await page.keyboard.press('Escape');
  assert.deepEqual(await read(), initial, 'cancel with a network draft must leave the disk configuration unchanged');

  await open('mixed-output');
  await assign(card, {username:user, password});
  await modal.locator('summary').filter({hasText:'共享 RTSP 服务'}).click();
  await control(modal, 'rtsp_listen').fill('127.0.0.1:19854');
  await add('gb');
  const platform = {server:'127.0.0.1:19861', server_id:'registrar', domain:'local', username:user, password};
  await assign(card, {...platform, device_id:'device-1', channel_id:'channel-1'});
  await card.getByRole('switch', {name:'启用输出'}).click();
  await card.getByRole('switch', {name:'按时段注册'}).click();
  await control(card, 'start').fill('09:30');
  await control(modal, 'listen_address').fill('0.0.0.0:19860');
  await add('gb');
  await assign(card, {...platform, device_id:'device-1', channel_id:'channel-2', registration_id:'register-2'});
  assert.ok(!await card.getByRole('switch', {name:'启用输出'}).isChecked());
  await add('push');
  const publish = 'rtsp://127.0.0.1:19883/record';
  await control(card, 'publish_url').fill(publish);
  await add('srt');
  await add('whip');
  await assign(card, {url:env('WHIP')});
  await control(card, 'filter').selectOption('quiet');
  assert.equal(await card.locator('.channel-wizard-format').textContent(), 'H.264 · 静音 · quiet');
  await prepare.click();
  await expectError('此 ID 已用于同一 SIP 服务器', 'device_id');
  assert.match(await selected.innerText(), /gb-2/);
  await control(card, 'device_id').fill('device-2');
  await prepare.click();
  await expectError('请检查SRT 发布 URL', 'url');
  assert.match(await selected.innerText(), /SRT 发布/);
  await control(card, 'url').fill('srt://127.0.0.1:19881?payloadsize=1');
  await prepare.click();
  await expectError('请填写平台可达的单播 IPv4', 'advertised_ip');
  assert.match(await selected.innerText(), /gb-1/);
  await control(modal, 'advertised_ip').fill('127.0.0.1');
  await prepare.click();
  await button(modal, '预检').click();
  await expectError('请检查发布地址、认证和协议参数', 'url');
  assert.match(await selected.innerText(), /SRT 发布/);
  await control(card, 'url').fill(env('SRT'));
  await route(/gb-1/).focus();
  await page.keyboard.press('Enter');
  assert.match(await selected.innerText(), /gb-1/);
  assert.match(await card.innerText(), /按时段注册/);
  for (const size of [desktop, phone, size320]) await layout(page, 'channel-wizard-gb', size);
  // Use the ordinary theme path at both sizes without dismissing the draft.
  await page.evaluate(() => document.getElementById('theme').click());
  for (const size of [desktop, phone]) await layout(page, 'channel-wizard-gb-alt', size);
  await page.evaluate(() => document.getElementById('theme').click());
  await route(/WHIP/).click();
  for (const size of [desktop, phone]) {
    await layout(page, 'channel-wizard-whip', size);
    assert.ok(await selected.evaluate(node => {
      const bounds = node.parentNode.getBoundingClientRect();
      const selected = node.getBoundingClientRect();
      return bounds.top <= selected.top && bounds.bottom >= selected.bottom;
    }), 'the selected target must remain visible when the list shrinks');
  }
  await prepare.click();
  const summary = modal.locator('.channel-wizard-route');
  assert.equal(await summary.count(), 6);
  assert.match(await summary.nth(5).innerText(), /H.264 · 静音 · quiet/);
  assert.match(await modal.innerText(), /SIP 监听 0.0.0.0:19860 · 通告 127.0.0.1/);
  assert.match(await modal.innerText(), /RTSP 监听 127.0.0.1:19854/);
  assert.ok(!(await modal.innerText()).includes(publish), 'review must not render publishing URLs');
  await summary.nth(5).click();
  assert.match(await selected.innerText(), /WHIP/);
  await prepare.click();
  await layout(page, 'channel-wizard-mixed-review', phone);
  await layout(page, 'channel-wizard-mixed-review', desktop);
  assert.deepEqual(await read(), initial, 'failed trial and populated drafts must not alter the file');
  await browserTrial();

  const reopen = await read();
  const stored = reopen.config.sources[0];
  assert.equal(stored.whip_outputs[0].url, env('WHIP'));
  assert.equal(stored.srt_outputs[0].url, env('SRT'));
  assert.equal(stored.rtsp_outputs[1].publish_url, '');
  assert.ok(stored.rtsp_outputs[1]._stored.includes('publish_url'));
  assert.equal(stored.targets[0].schedule.start, '09:30');
  await tab(page, 'WHIP 输出 (1)').click();
  assert.equal(await field(page, 'url').inputValue(), env('WHIP'));

  await open('publish-only');
  await button(card, '移除此输出').click();
  await prepare.click();
  assert.match(await modal.getByRole('status').innerText(), /请至少添加一条输出/);
  await button(modal, '上一步').click();
  await button(modal, '配置输出').click();
  assert.equal(await modal.locator('.channel-wizard-entry').count(), 0);
  await add('push');
  await control(card, 'publish_url').fill('rtsp://127.0.0.1:19883/independent');
  assert.ok(await card.getByRole('switch', {name:'启用输出'}).isChecked());
  await prepare.click();
  await browserTrial();
  assert.equal((await read()).config.rtsp_listen, '127.0.0.1:19854');
  console.log(JSON.stringify({wizardOutputs:6, types:5, focusedInvalidFields:4, viewportWidths:[320,390,1366],
    lightAndDarkBranding:true, credentialsMasked:true, rtspPublishOnly:true}));
}

async function wizard_restart_before(page) {
  const modal = page.locator('dialog.channel-wizard');
  const read = () => page.evaluate(() => request('config'));
  const initial = await read();
  assert.ok(!initial.config.rtsp_listen);
  await nav(page, '#add-source');
  await page.locator('dialog.source-types [data-kind=test]').click();
  const input = key => modal.locator('[data-field='+key+']');
  for (const [key,value] of Object.entries({id:'first-path',width:'320',height:'180',bitrate_kbps:'260'})) {
    await input(key).fill(value);
  }
  await button(modal, '配置输出').click();
  assert.equal(await input('path').inputValue(), '/live/first-path');
  await input('username').fill('$' + '{SB_TEST_CHANNEL_USER}');
  await input('password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
  await button(modal, '检查与应用').click();
  await button(modal, '预检').click();
  await modal.getByRole('status').filter({hasText:'保存后需重启网关'}).waitFor();
  assert.deepEqual(await read(), initial, 'first-path trial wrote to disk');
  await layout(page, 'channel-wizard-restart', phone);
  await button(modal, '保存配置 · 需重启').click();
  await modal.waitFor({state:'detached'});
  await expectStatus(page, /需要重启网关后生效/);
  assert.equal(await page.locator('#edit-state').textContent(), '已保存 · 需重启');
  const saved = await read();
  assert.equal(saved.application, 'restart');
  assert.equal(saved.config.sources[0].id, 'first-path');
  const live = await page.evaluate(() => request('status'));
  assert.ok(!live.sources?.some(source => source.id === 'first-path'), 'pending channel appeared in the active configuration');
  console.log(JSON.stringify({firstPath:true, trialRequiresRestart:true, savedPendingRestart:true}));
}

async function wizard_restart_after(page) {
  const saved = await page.evaluate(() => request('config'));
  assert.equal(saved.application, 'applied');
  assert.equal(await page.locator('#edit-state').textContent(), '已同步');
  const decoder = rtspDecoder('127.0.0.1:8554', '/live/first-path');
  try {
    await waitWizardOutput(() => decoder.frames.length >= 24 && decoder.frames.at(-1).at - decoder.frames[0].at >= 2000,
      'restarted gateway did not continuously decode');
    const distinct = new Set(decoder.frames.map(frame => frame.hash)).size;
    const maxReceiveGapMS = Math.round(Math.max(...decoder.frames.slice(1).map((frame, at) => frame.at - decoder.frames[at].at)));
    assert.ok(distinct >= 18 && maxReceiveGapMS < 1500, 'restarted gateway did not deliver reliably changing pictures');
    console.log(JSON.stringify({restartApplied:true, frames:decoder.frames.length, distinct, maxReceiveGapMS}));
  } finally {
    decoder.close();
    await decoder.done;
  }
}

async function parameters(page, name) {
  for (const [key, value] of Object.entries({id:name, width:320, height:180, bitrate_kbps:200, idle_timeout_seconds:1})) {
    await field(page, key).fill(String(value));
  }
}

async function configureGB(page, ordinal) {
  await button(page, '新增目标').click();
  const fields = {id:'gb-' + ordinal, server:'127.0.0.1:' + (25060 + ordinal), server_id:'test-platform-' + ordinal,
    device_id:'channel-device-' + ordinal, channel_id:'asset-output-' + ordinal, domain:'example.invalid'};
  for (const [key, value] of Object.entries(fields)) await field(page, key).fill(value);
  await field(page, 'username').fill('$' + '{SB_TEST_CHANNEL_USER}');
  await field(page, 'password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
}

async function references(page, count, optimized = '') {
  await button(page, '打开素材库').click();
  await page.locator('.asset-library-jump').nth(count - 1).waitFor();
  assert.equal(await page.locator('.asset-library-jump').count(), count);
  if (optimized) {
    assert.equal(await button(page, '删除素材').count(), 0);
    await button(page, '查看副本清理').click();
    const bill = page.getByRole('region', {name:'优化副本容量账单'});
    const entry = bill.locator('.asset-cleanup-list li').filter({hasText:optimized});
    await entry.getByText(optimized, {exact:true}).waitFor();
    const protection = await entry.locator('.description').innerText();
    for (const reason of ['当前草稿', '已保存配置', '运行配置']) assert.ok(protection.includes(reason), protection);
    assert.equal(await bill.getByRole('button', {name:'预检清理 ' + optimized, exact:true}).count(), 0);
    await button(bill, '关闭账单').click();
  } else {
    assert.equal(await button(page, '删除素材').isDisabled(), true);
  }
  await page.locator('.asset-library-jump').first().click();
  await page.locator('.channel-content').waitFor();
}

async function batchWizard(page, individual) {
  const wizard = page.locator('.channel-batch');
  const edit = name => wizard.locator('[data-field=' + name + ']');
  const open = async () => {
    await nav(page, '#add-source');
    await page.locator('dialog.source-types [data-kind=batch]').click();
    await wizard.waitFor();
  };
  await open();
  if (!individual) {
    await edit('count').fill('6');
    await page.keyboard.press('Escape');
    await wizard.waitFor({state:'detached'});
    assert.equal(await page.evaluate(() => dirty), false, 'cancelled batch modified the workbench draft');
    await open();
  }
  await wizard.locator('[aria-label="频道素材"]').selectOption(path.basename(video));
  await button(wizard, '选用素材').click();
  await wizard.locator('.channel-placed').filter({hasText:path.basename(video)}).waitFor();
  assert.equal(await edit('video_codec').inputValue(), 'h264');
  if (individual) {
    await edit('mode').selectOption('individual');
    await edit('offset_ms').fill('400');
  } else await edit('video_codec').selectOption('h265');
  for (const [name, value] of Object.entries({width:320, height:180, fps:10, bitrate_kbps:200, start_ms:100})) {
    await edit(name).fill(String(value));
  }
  await layout(page, 'batch-setup', individual ? phone : desktop);
  await button(wizard, '下一步').click();
  const device = individual ? '00000000000009007199220' : '34020000001110000010';
  const channel = individual ? '00000000000009007199230' : '34020000001320000010';
  const params = {prefix:individual ? 'own' : 'cast', name:'园区频道', device_id:device, channel_id:channel,
    server:'127.0.0.1:26060', server_id:'test-platform', domain:'example.invalid'};
  for (const [name, value] of Object.entries(params)) await edit(name).fill(value);
  await edit('username').fill('$' + '{SB_TEST_CHANNEL_USER}');
  await edit('password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
  await wizard.getByRole('switch', {name:'按时段注册'}).click();
  await edit('start').fill('22:15');
  await edit('end').fill('06:00');
  await wizard.getByLabel('周日').uncheck();
  await layout(page, 'batch-identity', individual ? phone : desktop);
  await button(wizard, '生成清单').click();
  const rows = wizard.locator('.batch-device');
  await rows.nth(1).click();
  assert.equal(await edit('device_id').inputValue(), device.slice(0, -1) + '1');
  assert.equal(await edit('channel_id').inputValue(), channel.slice(0, -1) + '1');
  await edit('device_id').fill(device);
  await button(wizard, '批量预检').click();
  await wizard.locator('footer .danger').filter({hasText:'重复'}).waitFor();
  await edit('device_id').fill(device.slice(0, -1) + '1');
  await edit('name').fill('园区第二路');
  await edit('end').fill('05:00');
  if (individual) {
    assert.equal(await edit('start_ms').inputValue(), '500');
    await edit('video_codec').selectOption('h265');
    await edit('fps').fill('12');
    await edit('bitrate_kbps').fill('260');
  }
  await wizard.locator('.batch-cost').filter({hasText:individual ? '2 个播放实例' : '1 个播放实例'}).waitFor();
  await layout(page, 'batch-review', individual ? phone : desktop);
  if (!individual) {
    await wizard.getByRole('switch', {name:'启用此设备'}).click();
    await wizard.locator('.batch-cost').filter({hasText:'1 路启用'}).waitFor();
  }
  await button(wizard, '批量预检').click();
  await wizard.locator('footer p').filter({hasText:'预检通过'}).waitFor();
  await button(wizard, '加入草稿').click();
  await wizard.waitFor({state:'detached'});
  await expectStatus(page, /已将 2 路 GB 设备加入草稿/);
  await action(page, '保存配置').click();
  await expectStatus(page, /已保存/);
  const id = individual ? 'own-02' : 'cast';
  await nav(page, '#sources button:last-child');
  await tab(page, '频道内容').click();
  assert.equal(await field(page, 'id').inputValue(), id);
  assert.equal(await field(page, 'video_codec').inputValue(), 'h265');
  assert.equal(await field(page, 'fps').inputValue(), individual ? '12' : '10');
  await action(page, '配置 GB28181').click();
  if (!individual) await page.locator('.outputs > select').selectOption({index:1});
  assert.equal(await field(page, 'name').inputValue(), '园区第二路');
  assert.equal(await field(page, 'end').inputValue(), '05:00');
  assert.ok(await field(page, 'password').inputValue() === '$' + '{SB_TEST_CHANNEL_PASSWORD}', 'saved credential reference changed');
}

async function authoring(page) {
  await page.locator('#page .source-type[data-kind=video]').waitFor();
  assert.equal(await page.locator('#page .source-type').count(), 8);
  assert.ok(await page.locator('#page .source-type[data-kind=composite]').isDisabled());
  for (const size of [{width:320,height:740}, phone, {width:768,height:900}, desktop]) {
    await layout(page, 'empty', size);
    const cards = await page.locator('#page .source-type').evaluateAll(nodes => nodes.map(node => {
      const bounds = node.getBoundingClientRect();
      const title = node.querySelector('strong').getBoundingClientRect();
      const detail = node.querySelector('small').getBoundingClientRect();
      return {row:bounds.top, title:title.top - bounds.top, detail:detail.top - bounds.top, height:bounds.height};
    }));
    assert.equal(cards.filter(card => card.row === cards[0].row).length, size.width >= 1100 ? 4 : 2);
    assert.ok(cards.every(card => ['title','detail','height'].every(key => Math.abs(card[key] - cards[0][key]) <= 1)),
      'source creation geometry differed at ' + size.width + ': ' + JSON.stringify(cards));
  }
  assert.ok(await page.locator('#channel-schedule').isHidden());
  await page.locator('#add-source').focus();
  await page.keyboard.press('Enter');
  await page.locator('dialog.source-types').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('dialog.source-types').waitFor({state:'detached'});
  assert.ok(await page.locator('#add-source').evaluate(button => button === document.activeElement));
  await page.locator('#page .source-type[data-kind=video]').click();
  await button(page, '转到完整编辑').click();
  assert.equal(await field(page, 'url').count(), 0);
  await action(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /请选择或上传频道素材/);
  await cancelAndRetryUpload(page);
  await parameters(page, 'news');
  assert.ok(await page.locator('#channel-console').isHidden());
  assert.equal(await page.locator('#workspace-location').textContent(), 'news / 频道内容');
  await field(page, 'audio').selectOption('g711a');
  await button(page, '预览所选').click();
  await page.waitForFunction(() => document.querySelector('.channel-media-surface video')?.readyState >= 1 ||
    document.querySelector('.channel-media-surface').textContent.includes('浏览器无法解码'));
  const localPreview = await page.locator('.channel-media-surface video').count() > 0;
  if (localPreview) {
    await page.locator('.channel-media-surface video').evaluate(v => { v.muted = true; return v.play(); });
    await page.waitForFunction(() => document.querySelector('.channel-media-surface video')?.currentTime >= 0.3);
  }
  await layout(page, 'video', desktop);
  if (localPreview) await button(page, '关闭素材预览').click();
  await page.locator('[aria-label="上传频道素材"]').setInputFiles({name:'broken.mp4', mimeType:'video/mp4', buffer:Buffer.from('invalid')});
  await button(page, '上传并选用').click();
  await page.locator('.channel-media .danger').waitFor();
  assert.equal(await picker(page).inputValue(), path.basename(video));
  await references(page, 1);
  await output(page, 'news');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存配置').click();
  await expectStatus(page, /已保存/);
  await tab(page, '频道内容').click();
  await references(page, 2);
  await action(page, '配置 GB28181').click();
  await configureGB(page, 1);
  await configureGB(page, 2);
  await page.getByRole('switch', {name:'启用此平台'}).click();
  await tab(page, '检查与应用').click();
  await page.locator('.channel-check').filter({hasText:'1 / 2 已启用'}).waitFor();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存配置').click();
  await expectStatus(page, /已保存/);
  await batchWizard(page, false);
  await batchWizard(page, true);
  console.log(JSON.stringify({phase, localPreview, empty:true, video:true, uploadCancelledAndRetried:true, invalidUploadPreserved:true, pureRTSP:true,
    multiGBConfig:true, trial:true, draftAndSavedReferences:true, sharedBatch:true, independentBatch:true}));
}

function instrumentFrames() {
  // Re-encoding one frozen GOP can move a sampled colour across an exact
  // quantization boundary. Compare all sampled pixel components instead.
  window.samePicture = (a, b) => {
    const left = a.split('.').map(Number), right = b.split('.').map(Number);
    return left.every((value, index) => Math.abs(value - right[index]) <= 1);
  };
  // Exercise the remote HTTP fallback with the same code path as a browser
  // lacking WebCodecs, and sample actual decoded pixels, not network traffic.
  Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true});
  window.observed = [];
  window.cueFrames = [];
  const draw = CanvasRenderingContext2D.prototype.drawImage;
  CanvasRenderingContext2D.prototype.drawImage = function (...args) {
    const result = draw.apply(this, args);
    if (!(args[0] instanceof ImageBitmap)) return result;
    const target = this.canvas.closest('.channel-live-cue') ? window.cueFrames : this.canvas.closest('#video-preview') ? window.observed : null;
    if (!target || target.length > (window.frameLimit || 250)) return result;
    const pixel = (x,y) => this.getImageData(Math.floor(x*this.canvas.width),Math.floor(y*this.canvas.height),1,1).data;
    const [r,g,b] = pixel(.5,.24);
    const color = b > 140 && r < 90 && g < 90 ? 'blue' : g > 120 && b < 155 && r < 75 ? 'green' :
      r > 200 && g > 200 && b > 200 ? 'white' : 'other';
    const leftBlue = [.12,.5,.87].every(y => {
      const [r,g,b] = pixel(.25,y);
      return b > 140 && r < 90 && g < 90;
    });
    const signature = [];
    for (const y of [.57,.72,.88]) {
      for (const x of [.15,.27,.45,.59,.72,.84]) {
        const data = pixel(x,y);
        signature.push(data[0] >> 4, data[1] >> 4, data[2] >> 4);
      }
    }
    const mask = [...pixel(.10, .15)].slice(0, 3).every(component => component < 30);
    const rightMask = window.checkProgramText && [...pixel(.90, .15)].slice(0, 3).every(component => component < 30);
    const swatches = [.07,.21,.36,.50,.64,.79,.93].map(x => [...pixel(x,.24)].slice(0,3));
    let ink = 0;
    if (window.checkProgramText) {
      const {width, height} = this.canvas;
      const region = this.getImageData(width * .29, height * .05, width * .69, height * .16).data;
      for (let i = 0; i < region.length; i += 4) if (region[i] > 180 && region[i+1] > 180 && region[i+2] > 180) ink++;
    }
    const side = this.canvas.closest('.comparison-side')?.getAttribute('aria-label');
    target.push({at:performance.now(), time:Date.now(), color, leftBlue, mask, rightMask, swatches, signature:signature.join('.'), ink, side});
    return result;
  };
}

async function watch(page, color, minimum) {
  const from = await page.evaluate(() => { window.observed = []; return performance.now(); });
  await button(page, '查看已应用画面').click();
  await page.waitForFunction(({color, minimum}) => window.observed.filter(frame => frame.color === color).length >= minimum,
    {color, minimum}, {timeout:14000});
  const frames = await page.evaluate(() => window.observed);
  assert.ok(frames.every(frame => frame.color === color));
  const changed = new Set(frames.map(frame => frame.signature)).size;
  if (color === 'blue') assert.ok(changed >= 6, 'video did not advance');
  const gaps = frames.slice(1).map((frame,i) => frame.at - frames[i].at);
  const longestGap = Math.round(Math.max(...gaps));
  assert.ok(longestGap < 3000, 'preview stalled for ' + longestGap + ' ms');
  return {color, frames:frames.length, distinct:changed, firstMS:Math.round(frames[0].at-from), longestGapMS:longestGap};
}

async function optimizeAsset(page) {
  await nav(page, '#asset-library');
  const original = 'channel-copy.mp4';
  await page.locator('[aria-label="选择素材文件"]').setInputFiles(path.join(path.dirname(video), original));
  await button(page, '上传素材').click();
  await page.locator('.asset-library-filename').filter({hasText:original}).waitFor();
  const panel = page.locator('.asset-library-optimize');
  const open = async () => {
    await button(page, '播放优化').click();
    await panel.filter({hasText:'含 B 帧'}).waitFor();
    assert.match(await panel.textContent(), /1 条源音轨/);
    assert.equal(await panel.getByRole('radio').count(), 3);
    await panel.getByRole('radio', {name:/均衡/}).check();
    await panel.getByRole('radio', {name:/节能/}).check();
  };
  await open();
  for (const size of [desktop, phone, {width:320,height:740}]) await layout(page, 'optimize', size);
  await page.setViewportSize(desktop);
  // Hold the request until the user cancels it. The Go test separately
  // verifies cancellation with a live FFmpeg child and an active slot.
  let release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route('**/api/assets/optimize', async route => {
    await held;
    await route.abort('aborted');
  }, {times:1});
  await Promise.all([page.waitForRequest('**/api/assets/optimize'), button(panel, '生成副本').click()]);
  assert.ok(await button(panel, '生成副本').isDisabled());
  await button(panel, '取消优化').click();
  release();
  await panel.filter({hasText:'已取消优化'}).waitFor();
  assert.ok(await button(panel, '生成副本').isEnabled());
  await button(panel, '关闭').click();
  await panel.waitFor({state:'detached'});
  assert.ok(await button(page, '播放优化').evaluate(node => node === document.activeElement));
  await open();
  await button(panel, '生成副本').click();
  await page.locator('.asset-library-status').filter({hasText:'已生成直播副本'}).waitFor();
  const output = await page.locator('.asset-library-filename').textContent();
  assert.match(output, /^live-v1-eco-[a-f0-9]{32}\.mp4$/);
  await button(page, '播放优化').click();
  await panel.filter({hasText:'符合直传候选'}).waitFor();
  assert.match(await panel.textContent(), /无源音轨/);
  await button(panel, '关闭').click();
  await button(page, '预览素材').click();
  const player = page.locator('video.asset-library-preview');
  await page.waitForFunction(() => document.querySelector('video.asset-library-preview')?.readyState >= 1 ||
    document.querySelector('.asset-library-details').textContent.includes('浏览器无法解码'));
  let changed = 0;
  if (await player.isVisible()) {
    changed = await player.evaluate(async el => {
      const c = document.createElement('canvas'); c.width = 32; c.height = 18;
      const context = c.getContext('2d', {willReadFrequently:true});
      const signatures = new Set();
      el.muted = true;
      await el.play();
      const until = performance.now() + 2000;
      while (!el.ended && performance.now() < until) {
        context.drawImage(el, 0, 0, c.width, c.height);
        signatures.add(context.getImageData(0, 10, c.width, 8).data.join(','));
        await new Promise(requestAnimationFrame);
      }
      return signatures.size;
    });
    assert.ok(changed >= 4, 'the optimized asset did not show changing pixels');
  }
  await page.locator('.asset-library-item').filter({hasText:original}).click();
  await open();
  await button(panel, '生成副本').click();
  await page.locator('.asset-library-status').filter({hasText:'已验证并复用'}).waitFor();
  assert.equal(await page.locator('.asset-library-filename').textContent(), output);
  await button(page, '创建直播频道').click();
  await page.locator('.channel-placed').filter({hasText:output}).waitFor();
  console.log(JSON.stringify({optimization:true, changed, reused:true, muted:true}));
  return output;
}

async function copy_audio(page) {
  await nav(page, '#asset-library');
  await page.locator('[aria-label="选择素材文件"]').setInputFiles(video);
  await button(page, '上传素材').click();
  await page.locator('.asset-library-filename').filter({hasText:path.basename(video)}).waitFor();
  await button(page, '播放优化').click();
  const panel = page.locator('.asset-library-optimize');
  await panel.getByRole('radio', {name:/低带宽/}).check();
  await panel.getByLabel('副本音轨').selectOption('g711u');
  await panel.getByText(/H.265 Main MKV.*64 kbps/).waitFor();
  for (const size of [desktop, {width:320,height:740}, phone]) await layout(page, 'optimize-hevc', size);
  await button(panel, '生成副本').click();
  await page.locator('.asset-library-status').filter({hasText:'已生成直播副本'}).waitFor();
  const copy = await page.locator('.asset-library-filename').textContent();
  assert.match(copy, /^live-v2-low_bandwidth-g711u-[a-f0-9]{32}.mkv$/);
  await button(page, '创建直传频道').click();
  await page.locator('.channel-placed').filter({hasText:copy}).waitFor();
  await field(page, 'id').fill('low-bandwidth');
  await field(page, 'idle_timeout_seconds').fill('1');
  assert.equal(await field(page, 'video_mode').inputValue(), 'copy');
  await page.getByText('素材编码 · H.265', {exact:true}).waitFor();
  const audio = field(page, 'audio');
  assert.equal(await audio.inputValue(), 'g711u');
  await audio.selectOption('g711a');
  await page.locator('.channel-content .danger').filter({hasText:'首音轨必须是对应编码'}).waitFor();
  assert.equal(await audio.inputValue(), 'g711u');
  await audio.selectOption('mute');
  await page.waitForFunction(() => document.querySelector('.channel-content [data-field=audio]').value === 'mute');
  await audio.selectOption('g711u');
  await page.waitForFunction(() => document.querySelector('.channel-content [data-field=audio]').value === 'g711u');
  await layout(page, 'copy-hevc', phone);
  await output(page, 'low-bandwidth');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await page.reload({waitUntil:'domcontentloaded'});
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await nav(page, '#sources button:last-child');
  await tab(page, '频道内容').click();
  assert.equal(await field(page, 'id').inputValue(), 'low-bandwidth');
  assert.equal(await field(page, 'video_mode').inputValue(), 'copy');
  assert.equal(await field(page, 'audio').inputValue(), 'g711u');
  await tab(page, '预备与直播').click();
  const playback = await watch(page, 'blue', 17);
  const runtime = await page.evaluate(async () => {
    const source = (await request('status')).sources.find(entry => entry.id === 'low-bandwidth');
    const {video_mode, video_codec, copy_starts, encoder_pid, encoder_starts} = source.virtual_program;
    return {video_mode, video_codec, copy_starts, encoder_pid:encoder_pid || 0, encoder_starts:encoder_starts || 0};
  });
  assert.deepEqual(runtime, {video_mode:'copy', video_codec:'h265', copy_starts:1, encoder_pid:0, encoder_starts:0});
  await button(page, '停止预览').click();
  await poll(page, async () => (await request('status')).sources.find(entry => entry.id === 'low-bandwidth')?.state === 'idle');
  console.log(JSON.stringify({phase, codec:'h265', audio:'g711u', playback, runtime, released:true}));
}

async function checkOriginalStream(page) {
  const optimized = await optimizeAsset(page);
  await parameters(page, 'passthrough');
  const mode = field(page, 'video_mode');
  const select = async file => {
    await picker(page).selectOption(file);
    await button(page, '选用素材').click();
    await page.locator('.channel-placed').filter({hasText:file}).waitFor();
  };
  await select(path.basename(video));
  await mode.selectOption('copy');
  await page.locator('.channel-content .danger').filter({hasText:'无 B 帧'}).waitFor();
  assert.equal(await mode.inputValue(), 'encode');
  await select(optimized);
  await field(page, 'audio').selectOption('g711u');
  await field(page, 'video_codec').selectOption('h265');
  await mode.selectOption('copy');
  await button(page, '取消').click();
  assert.equal(await mode.inputValue(), 'encode');
  assert.equal(await field(page, 'audio').inputValue(), 'g711u');
  await mode.selectOption('copy');
  await button(page, '切换到直传').click();
  await page.locator('.channel-cost').filter({hasText:'转封装'}).waitFor();
  assert.equal(await field(page, 'width').count(), 0);
  assert.equal(await field(page, 'video_codec').count(), 0);
  await mode.selectOption('encode');
  assert.equal(await field(page, 'video_codec').inputValue(), 'h265');
  assert.equal(await field(page, 'audio').inputValue(), 'g711u');
  assert.equal(await field(page, 'bitrate_kbps').inputValue(), '200');
  await mode.selectOption('copy');
  await button(page, '切换到直传').click();
  await tab(page, '节目编排').click();
  assert.equal(await field(page, 'clock').locator('option').count(), 2);
  assert.ok(await button(page, '添加节目').isDisabled());
  assert.equal(await field(page, 'start_ms').count(), 0);
  await tab(page, '频道内容').click();
  await output(page, 'passthrough');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '预备与直播').click();
  const controls = page.locator('.channel-transport');
  assert.equal(await controls.locator('.channel-playback button:not([aria-pressed])').count(), 1);
  assert.ok(await button(controls, '从头播放').isVisible());
  const original = await watch(page, 'blue', 17);
  await controls.filter({hasText:'转封装 1 次'}).waitFor();
  assert.ok(await page.evaluate(async () => {
    const info = (await request('status')).sources.find(entry => entry.id === 'passthrough')?.virtual_program;
    return info?.video_mode === 'copy' && info.video_codec === 'h264' && info.copy_starts === 1 && !info.encoder_pid && !info.encoder_starts;
  }));
  await button(controls, '从头播放').click();
  const offset = await page.evaluate(() => window.observed.length);
  await poll(page, async start => {
    const info = (await request('status')).sources.find(entry => entry.id === 'passthrough')?.virtual_program;
    return info?.copy_starts === 2 && !info.encoder_starts && new Set(window.observed.slice(start).map(frame => frame.signature)).size >= 4;
  }, offset);
  await button(page, '停止预览').click();
  await tab(page, '节目编排').click();
  await field(page, 'clock').selectOption('viewer');
  await page.locator('.channel-playlist [role=status]').filter({hasText:'独占'}).waitFor();
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '频道内容').click();
  assert.equal(await mode.inputValue(), 'copy');
  await references(page, 3, optimized);
  assert.ok(!/NaN|undefined/.test(await page.locator('.channel-content').textContent()));
  await tab(page, '预备与直播').click();
  await controls.filter({hasText:'观看中 0 人'}).waitFor();
  assert.equal(await controls.locator('button').count(), 0);
  assert.equal(await button(page, '查看已应用画面').count(), 0);
  assert.equal(await tab(page, 'SRT 输出 (0)').count(), 0);
  await tab(page, 'RTSP 输出 (1)').click();
  assert.equal(await button(page, '新增主动发布').count(), 0);
  await tab(page, '预备与直播').click();
  await layout(page, 'viewer', desktop);
  await layout(page, 'viewer', phone);
  await checkProgramStatus(page);
  return {...original, restart:true, encoders:0, viewerConfig:true};
}

async function checkProgramStatus(page) {
  await nav(page, '#status');
  const viewer = page.locator('.source-status[data-source=passthrough]');
  const encoded = page.locator('.source-status[data-source=news]');
  await viewer.locator('.virtual-program-summary').filter({hasText:'独立点播 · 原码直传 · 观看中 0 人'}).waitFor();
  assert.equal(await button(viewer, '预览').count(), 0);
  assert.doesNotMatch(await viewer.locator('.stats').textContent(), /关键帧请求|连接时长|视频 PTS/);
  await button(encoded, '预览').click();
  await poll(page, async () => (await request('status')).sources.find(source => source.id === 'news')?.state === 'streaming');
  await button(page, '立即刷新').click();
  await encoded.locator('.badge').filter({hasText:'节目播出中'}).waitFor();
  await encoded.locator('.virtual-program-summary').filter({hasText:/共享节目 · H.264 编码 · 节目 1 · .+ 秒 · 编码启动 [1-9]/}).waitFor();
  for (const size of [desktop, phone]) await layout(page, 'monitoring', size);
  const labels = await page.evaluate(() => {
    const program = {clock:'shared', video_mode:'encode'};
    return {ended:stateBadge('ended', false, program).textContent,
      retry:diagnostics({state:'retrying', virtual_program:program}), camera:diagnostics({state:'retrying'})};
  });
  assert.equal(labels.ended, '本轮已结束');
  assert.match(labels.retry, /素材/);
  assert.doesNotMatch(labels.retry, /摄像机|RTSP|TCP/);
  assert.match(labels.camera, /RTSP/);
  await button(page, '停止预览').click();
  await nav(page, '#topology');
  await page.locator('.flow[data-source=passthrough] [data-node=素材转封装]').filter({hasText:'独立点播'}).waitFor();
  await page.locator('.flow[data-source=news] [data-node=素材编码]').waitFor();
  await nav(page, '#status');
  await button(viewer, '预备与直播').click();
  await page.locator('.channel-transport').filter({hasText:'观看中 0 人'}).waitFor();
}

async function lease(page) {
  const realtime = process.env.STREAMBRIDGE_VIRTUAL_LEASE_REALTIME === '1';
  const peer = await page.context().browser().newPage({viewport:phone, reducedMotion:'reduce', hasTouch:true});
  const transport = target => target.locator('.channel-transport');
  const control = (target, name) => button(transport(target), name);
  const ownership = (target, state) => transport(target).locator('.channel-ownership[data-state=' + state + ']').waitFor();
  const errors = [];
  const media = [];
  const transmitted = [];
  function record(req) {
    const path = new URL(req.url()).pathname;
    if (path === '/api/preview') media.push(path);
    if (req.headers()['x-program-lease']) transmitted.push(path);
  }
  const command = (target, action, timeout = 6000) => target.waitForResponse(response => {
    const request = response.request();
    return new URL(request.url()).pathname === '/api/virtual-program' && request.postDataJSON()?.action === action;
  }, {timeout});
  async function posted(response, withLease, issued = false) {
    const req = response.request();
    assert.equal(response.status(), 200, 'unexpected result for ' + req.postDataJSON().action);
    assert.ok(req.postDataJSON().control_revision && await req.headerValue('X-Config-Revision'));
    assert.equal(!!(await req.headerValue('X-Program-Lease')), withLease);
    const result = await response.json();
    assert.equal(!!result.lease_token, issued, 'unexpected token issuance');
    assert.ok(result.control_revision);
    if (issued) {
      assert.ok(result.control_lock?.owned);
      assert.ok(result.control_lock.remaining_ms > 117000 && result.control_lock.remaining_ms <= 120000);
      const absent = await response.frame().evaluate(value => {
        return !document.documentElement.outerHTML.includes(value) && !location.href.includes(value) &&
          !JSON.stringify(localStorage).includes(value) && !JSON.stringify(sessionStorage).includes(value);
      }, result.lease_token);
      assert.ok(absent, 'a lease was exposed outside transient request state');
    }
    return {owned:result.control_lock?.owned, until:Date.parse(result.control_lock?.expires_at), revision:result.control_revision, backup:result.backup};
  }
  async function press(target, name, action, withLease, issued = false) {
    const [response] = await Promise.all([command(target, action), control(target, name).click()]);
    return posted(response, withLease, issued);
  }
  async function confirm(target, name, title, accept, action) {
    await control(target, name).click();
    const dialog = target.getByRole('dialog', {name:title});
    const [response] = await Promise.all([command(target, action), button(dialog, accept).click()]);
    return posted(response, false, true);
  }
  async function refreshControls(target, option, revision) {
    const [response] = await Promise.all([
      target.waitForResponse(response => new URL(response.url()).pathname === '/api/virtual-program/status'),
      target.getByLabel('预备节目').selectOption(option)
    ]);
    assert.equal((await response.json()).virtual_program.control_revision, revision);
  }
  peer.setDefaultTimeout(6000);
  peer.on('pageerror', error => errors.push(error.message));
  page.on('request', record);
  peer.on('request', record);
  try {
    await peer.goto(address, {waitUntil:'domcontentloaded'});
    await peer.locator('#code').fill(loginCode);
    await button(peer,'登录').click();
    await peer.locator('#workspace').waitFor();
    for (const target of [page,peer]) {
      await nav(target, '#channel-schedule');
      await target.locator('.channel-list').waitFor();
      await nav(target, '#channel-console');
      await ownership(target, 'shared');
    }
    await page.evaluate(() => { window.frameLimit = 1600; });
    const opened = await startChannelPreview(page);
    await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'blue').length >= 5);
    const claimed = await press(page, '独占导播', 'lock', false, true);
    await ownership(page, 'owned');
    const controls = await page.locator('.channel-transport').elementHandle();
    await page.locator('#nav-collapse').press('Enter');
    assert.ok(await page.locator('#sidebar').isHidden());
    assert.equal(await page.locator('#workspace-location').textContent(), 'lineup / 预备与直播');
    await layout(page, 'lease-compact', desktop);
    await page.keyboard.press('Control+k');
    await page.locator('#quick-find').fill('lineup');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('End');
    await page.keyboard.press('ArrowUp');
    assert.ok(await page.locator('#quick-results button').filter({hasText:'节目单'}).evaluate(node => node === document.activeElement));
    await page.keyboard.press('Escape');
    assert.ok(await page.locator('#quick-find').evaluate(node => node === document.activeElement && !node.value));
    await page.locator('#channel-console').click();
    await ownership(page, 'owned');
    assert.ok(await controls.evaluate(node => node.isConnected), 'navigation rebuilt the active broadcast');
    await ownership(peer, 'other');
    assert.ok(await control(peer, '从头播放').isDisabled());
    assert.ok(await control(peer, '切到预备节目').isDisabled());
    await page.getByLabel('预备节目').selectOption('1');
    await ownership(page, 'owned');
    await peer.getByLabel('预备节目').selectOption('1');
    await ownership(peer, 'other');
    await layout(page, 'lease-owned', desktop);
    await layout(peer, 'lease-occupied', phone);
    await layout(peer, 'lease-occupied', {width:320,height:740});
    await control(peer, '锁定操作').tap();
    assert.ok(await control(peer, '接管导播').isDisabled());
    assert.ok(await control(peer, '紧急备用').isDisabled());
    await control(peer, '解除锁定').tap();
    await control(peer, '接管导播').tap();
    await peer.getByRole('dialog', {name:'接管此频道的导播？'}).waitFor();
    await peer.keyboard.press('Escape');
    await ownership(peer, 'other');
    const outsider = await peer.evaluate(async () => {
      const status = (await request('virtual-program/status?source=lineup')).virtual_program;
      try {
        await request('virtual-program', undefined, {action:'restart', source:'lineup', control_revision:status.control_revision});
      } catch (error) {
        return {status:error.status, code:error.code, owned:status.control_lock?.owned, token:!!status.lease_token};
      }
    });
    assert.deepEqual(outsider, {status:409, code:'program_locked', owned:false, token:false});
    const restart = await press(page, '从头播放', 'restart', true);
    assert.ok(restart.owned && restart.revision !== claimed.revision && restart.until > claimed.until);
    const stale = await peer.evaluate(async revision => {
      try {
        await request('virtual-program', undefined, {source:'lineup', action:'takeover', control_revision:revision});
      } catch (error) { return [error.status, error.code]; }
    }, claimed.revision);
    assert.deepEqual(stale, [409, 'program_control_conflict']);

    // The fast CI path changes only the remaining duration of one GET. The
    // grant, renewal POST, control revision and authorization are real.
    if (!realtime) await page.route('**/api/virtual-program/status?source=lineup', async route => {
      const original = await route.fetch();
      const json = await original.json();
      assert.ok(json.virtual_program.control_lock.owned);
      json.virtual_program.control_lock.remaining_ms = 44000;
      await route.fulfill({response:original, json});
    }, {times:1});
    const renewed = await posted(await command(page, 'renew_lock', realtime ? 90000 : 6000), true);
    const extension = renewed.until - restart.until;
    assert.ok(renewed.owned && renewed.revision === restart.revision && extension >= (realtime ? 75000 : 1));

    // Delay a real command so the other console can take over while it is
    // in flight. Its old token must not fall through to unlocked control.
    await refreshControls(peer, '0', restart.revision);
    let proceed, captured;
    const queued = new Promise(resolve => { proceed = resolve; });
    const intercepted = new Promise(resolve => { captured = resolve; });
    const holdRestart = async route => {
      if (route.request().postDataJSON()?.action === 'restart') {
        captured();
        await queued;
      }
      await route.continue();
    };
    await page.route('**/api/virtual-program', holdRestart);
    const [lost, transfer] = await Promise.all([
      command(page, 'restart', 10000),
      (async () => {
        try {
          await control(page, '从头播放').click();
          await intercepted;
          return await confirm(peer, '接管导播', '接管此频道的导播？', '确认接管', 'takeover');
        } finally { proceed(); }
      })()
    ]).finally(() => page.unroute('**/api/virtual-program', holdRestart));
    assert.ok(transfer.owned);
    assert.equal(lost.status(), 409);
    assert.equal((await lost.json()).code, 'program_lease_lost');
    await ownership(page, 'other');
    await ownership(peer, 'owned');
    await transport(page).locator('.danger').filter({hasText:'独占已结束'}).waitFor();
    await control(page, '紧急备用').click();
    await page.getByRole('dialog', {name:'接管并切到备用图？'}).waitFor();
    await page.keyboard.press('Escape');
    await ownership(peer, 'owned');
    const backup = await confirm(page, '紧急备用', '接管并切到备用图？', '接管并切备用图', 'backup');
    assert.ok(backup.owned && backup.backup);
    await page.waitForFunction(() => window.observed.slice(-4).every(frame => frame.color === 'green'));
    await ownership(peer, 'other');
    const before = await page.evaluate(() => window.observed.length);
    await press(page, '恢复节目', 'restore', true);
    await page.waitForFunction(start => new Set(window.observed.slice(start).filter(frame => frame.color === 'blue').map(frame => frame.signature)).size >= 5, before);
    await press(page, '释放导播', 'unlock', true);
    await ownership(page, 'shared');
    await ownership(peer, 'shared');
    await press(peer, '独占导播', 'lock', false, true);
    await ownership(page, 'other');
    const [left] = await Promise.all([command(peer, 'unlock'), tab(peer, '频道内容').click()]);
    await posted(left, true);
    await ownership(page, 'shared');
    const frames = await page.evaluate(() => window.observed);
    const gapMS = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at - frames[i].at)));
    const distinct = new Set(frames.filter(frame => frame.color === 'blue').map(frame => frame.signature)).size;
    assert.ok(distinct >= 12 && gapMS < 3000, 'program stopped changing during a control transfer');
    assert.equal(media.length, 1, 'a control operation replaced the live reader');
    assert.ok(transmitted.includes('/api/virtual-program/status') && transmitted.every(p => ['/api/virtual-program', '/api/virtual-program/status'].includes(p)));
    assert.deepEqual(errors, []);
    await press(page, '独占导播', 'lock', false, true);
    const [logout] = await Promise.all([command(page, 'unlock'), page.locator('#logout').click()]);
    await posted(logout, true);
    await page.locator('#login').waitFor();
    console.log(JSON.stringify({phase, independentContexts:2, frames:frames.length, distinct, firstMS:Math.round(frames[0].at-opened), gapMS,
      media:media.length, obsoleteTokenRejected:true, staleRevisionRejected:true, realtime, extension, emergencyRecovered:true, logoutReleased:true}));
  } finally {
    page.off('request', record);
    await peer.close();
  }
}

async function checkTransport(page) {
  const controls = page.locator('.channel-transport');
  const timeline = page.locator('.channel-timeline');
  assert.equal(await timeline.locator('.channel-timeline-resize').count(), 0, 'live monitor must not allow draft edits');
  const seek = controls.locator('.channel-seek');
  const position = seek.getByLabel('跳转位置（毫秒）');
  const slider = seek.getByLabel('选择本轮位置');
  const take = button(controls,'插播一次');
  const menu = page.getByRole('menu', {name:'正式节目'});
  const programResponse = () => page.waitForResponse(response => new URL(response.url()).pathname === '/api/virtual-program');
  const commands = [];
  await seek.locator('summary').click();
  await take.scrollIntoViewIfNeeded();
  await take.press('Shift+F10');
  await menu.getByRole('menuitem', {name:'锁定操作'}).click();
  assert.ok(await take.isDisabled());
  assert.ok(await slider.isDisabled());
  assert.ok(await position.isDisabled());
  const first = await page.evaluate(() => window.observed.length);
  assert.ok(await button(controls, '暂停').isDisabled());
  assert.ok(await button(controls, '切到预备节目').isDisabled());
  await button(controls, '解除锁定').click();
  await slider.press('End');
  assert.equal(await position.inputValue(), '6599');
  await position.fill('6600');
  assert.ok(await button(seek,'执行跳转').isDisabled());
  await button(seek,'跟随进度').click();
  assert.ok(await button(seek,'执行跳转').isDisabled());
  async function press(name, action, color, mode = 'still', viaMenu = false) {
    const control = viaMenu ? menu.getByRole('menuitem', {name}) : button(controls, name);
    if (viaMenu) {
      await control.waitFor();
      assert.ok(await control.isEnabled(), 'disabled program menu entry: ' + name);
    }
    const [response] = await Promise.all([programResponse(), control.click()]);
    const request = response.request();
    const sent = request.postDataJSON().action;
    assert.equal(sent, action, 'Expected ' + action + ' but sent ' + sent + ' after ' + commands.join(', '));
    assert.ok(await request.headerValue('X-Config-Revision'));
    assert.equal(response.status(), 200, 'unexpected transport response to ' + action);
    const status = await response.json();
    assert.equal(typeof status.item_index, 'number');
    assert.equal(typeof status.pending, 'boolean');
    if (action === 'seek') assert.equal(status.position_ms || 0, request.postDataJSON().position_ms);
    if (action === 'insert') {
      assert.ok(status.inserting);
      assert.equal(status.item_index, request.postDataJSON().item_index);
      await controls.locator('.channel-insert-status').filter({hasText:'结束后回到'}).waitFor();
      await timeline.locator('.channel-timeline-next').filter({hasText:'约剩'}).waitFor();
      assert.ok(await button(controls, '上一条').isDisabled());
    }
    const start = await page.evaluate(() => window.observed.length);
    await page.waitForFunction(({start, color, mode}) => {
      const recent = window.observed.slice(start).slice(-4);
      if (recent.length !== 4 || !recent.every(frame => frame.color === color)) return false;
      const unique = new Set(recent.map(frame => frame.signature)).size;
      return mode === 'still' ? recent.every(frame => window.samePicture(frame.signature, recent[0].signature)) : unique >= 3;
    }, {start, color, mode}).catch(async error => {
      const samples = await page.evaluate(start => window.observed.slice(start).slice(-5).map(frame => [frame.color,frame.signature]), start);
      throw new Error(action + ' ' + error.message + ' final samples ' + JSON.stringify(samples));
    });
    commands.push(action);
    return status;
  }
  await press('从头播放', 'restart', 'blue', 'motion');
  const pause = await press('暂停', 'pause', 'blue');
  assert.ok(pause.paused && !pause.backup);
  const standby = await press('切到备用图', 'backup', 'green');
  assert.ok(standby.backup);
  const restored = await press('恢复节目', 'restore', 'blue');
  assert.ok(restored.paused && !restored.backup);
  await timeline.locator('.channel-timeline-clip.is-playing[data-item="0"]').waitFor();
  const frozen = await page.evaluate(() => window.observed.at(-1).signature);
  const cutAt = await page.evaluate(() => window.observed.length);
  const once = await press('插播一次', 'insert', 'green');
  assert.ok(once.return_paused && once.return_item_index === 1);
  assert.equal(once.position_ms, restored.position_ms);
  assert.equal(once.item_duration_ms, 1200, 'insert must ignore playlist repeats');
  await page.waitForFunction(frozen => window.observed.slice(-4).every(frame => window.samePicture(frame.signature, frozen) && frame.color === 'blue'), frozen);
  await controls.locator('.channel-progress').filter({hasText:'已暂停'}).waitFor();
  const recovered = await page.evaluate(async () => (await request('virtual-program/status?source=lineup')).virtual_program);
  assert.ok(recovered.paused && !recovered.inserting);
  assert.equal(recovered.position_ms, restored.position_ms);
  const cut = await page.evaluate(start => window.observed.slice(start), cutAt);
  const begin = cut.findIndex(frame => frame.color === 'green');
  const end = cut.findIndex((frame,i) => i > begin && frame.color === 'blue');
  const insertMS = Math.round(cut[end].at-cut[begin].at);
  assert.ok(insertMS >= 700 && insertMS < 2200, 'one-off insert shown for ' + insertMS + ' ms');
  const playing = await press('继续播放', 'resume', 'blue', 'motion');
  assert.ok(!playing.paused);
  await press('下一条', 'next', 'green');
  await press('上一条', 'previous', 'blue', 'motion');
  await press('切到预备节目', 'jump', 'green');
  await position.fill('0');
  await press('执行跳转', 'seek', 'blue', 'motion');
  await position.fill('4500');
  await press('执行跳转', 'seek', 'green');
  await button(timeline, '放大').click();
  const viewport = timeline.locator('.channel-timeline-viewport');
  const scrolled = await viewport.evaluate(node => {
    node.scrollLeft = node.clientWidth / 3;
    return node.scrollLeft;
  });
  assert.ok(scrolled > 0);
  const firstClip = timeline.locator('.channel-timeline-clip[data-item="0"]');
  await firstClip.evaluate(node => node.focus({preventScroll:true}));
  await page.keyboard.press('Enter');
  assert.equal(await viewport.evaluate(node => node.scrollLeft), scrolled);
  assert.equal(await firstClip.getAttribute('aria-current'), 'true');
  await button(timeline, '适配全部').click();
  assert.equal(await page.getByLabel('预备节目').inputValue(), '0');
  await page.waitForFunction(() => [...document.querySelectorAll('.channel-take button')]
    .some(button => button.textContent === '插播一次' && !button.disabled && !button.hidden));
  await take.scrollIntoViewIfNeeded();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await take.click({button:'right'});
  const temporary = await press('插播一次', 'insert', 'blue', 'motion', true);
  assert.equal(temporary.return_item_index, 2);
  await button(controls, '切到预备节目').click();
  await page.getByRole('dialog', {name:'中止本次插播？'}).waitFor();
  await page.keyboard.press('Escape');
  await controls.getByLabel('正式节目，更多操作').click();
  const cancel = await press('结束插播', 'cancel_insert', 'green', 'still', true);
  assert.ok(!cancel.inserting && !cancel.paused);
  assert.equal(cancel.position_ms, temporary.position_ms);
  const frames = await page.evaluate(i => window.observed.slice(i), first);
  const gapMS = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at - frames[i].at)));
  assert.ok(gapMS < 3000);

  // A second editor updates the on-disk document after the preview opened.
  // The stale page must not silently follow the new revision or issue a jump.
  await page.evaluate(async () => {
    const latest = await request('config');
    latest.config.log_level = latest.config.log_level === 'warn' ? 'info' : 'warn';
    await request('save', undefined, {config:latest.config, revision:latest.revision});
  });
  const [conflict] = await Promise.all([programResponse(), button(controls, '从头播放').click()]);
  assert.equal(conflict.status(), 409);
  await controls.locator('.danger').filter({hasText:'核对节目顺序'}).waitFor();
  assert.ok(await button(controls, '从头播放').isDisabled());
  console.log(JSON.stringify({commands, gapMS, frames:frames.length, insertMS, positionAndPauseRestored:true, staleRevisionRejected:true}));
}

async function checkProgramEffects(page) {
  // Re-open after the intentional stale-revision check in checkTransport.
  await page.setViewportSize(desktop);
  await page.reload();
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await nav(page, '#sources button:last-child');
  await tab(page, '节目编排').click();
  const items = page.locator('.channel-list li');
  await field(page, 'order').selectOption('shuffle');
  assert.equal(await field(page, 'weight').count(), 0);
  assert.equal(await field(page, 'seed').inputValue(), '1');
  await field(page, 'seed').fill('27');
  await field(page, 'order').selectOption('weighted');
  assert.equal(await field(page, 'seed').inputValue(), '27');
  await field(page, 'weight').fill('2');
  await field(page, 'speed_pct').fill('150');
  await field(page, 'volume_pct').fill('0');
  await field(page, 'rotate').selectOption('90');
  await field(page, 'mirror').selectOption('horizontal');
  await page.locator('.channel-playlist').filter({hasText:'每轮约 8 秒'}).waitFor();
  for (const size of [desktop, phone, {width:320,height:740}]) {
    await layout(page, 'weighted', size);
    const readable = await items.first().locator('.channel-list-name > span').evaluate(label => label.clientWidth >= label.scrollWidth);
    assert.ok(readable, 'program metadata crowded out the filename at ' + size.width);
  }
  await page.setViewportSize(desktop);
  await field(page, 'order').selectOption('sequence');
  assert.equal(await field(page, 'seed').count(), 0);
  assert.equal(await field(page, 'weight').count(), 0);
  await button(page, '撤销编排').click();
  assert.equal(await field(page, 'weight').inputValue(), '2');
  assert.equal(await field(page, 'seed').inputValue(), '27');
  await items.nth(1).locator('.channel-list-select').click();
  await field(page, 'rotate').selectOption('180');
  await field(page, 'fade_in_ms').fill('5001');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /淡入和淡出时长/);
  assert.ok(await field(page,'fade_in_ms').evaluate(input => input === document.activeElement));
  await field(page, 'fade_in_ms').fill('400');
  await field(page, 'fade_out_ms').fill('400');
  assert.equal(await field(page, 'speed_pct').count(), 0);
  assert.equal(await field(page, 'volume_pct').count(), 0);
  await items.first().locator('.channel-list-select').click();
  await field(page, 'speed_pct').fill('201');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /播放速度需要/);
  assert.ok(await field(page, 'speed_pct').evaluate(el => el === document.activeElement));
  await field(page, 'speed_pct').fill('150');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '节目编排').click();
  const fields = {order:'weighted', seed:'27', weight:'2', speed_pct:'150', volume_pct:'0', rotate:'90', mirror:'horizontal'};
  for (const [key,value] of Object.entries(fields)) assert.equal(await field(page,key).inputValue(), value);
  await items.nth(1).locator('.channel-list-select').click();
  for (const key of ['fade_in_ms','fade_out_ms']) assert.equal(await field(page,key).inputValue(), '400');
  await tab(page, '预备与直播').click();
  await button(page, '查看已应用画面').click();
  await page.waitForFunction(() => window.observed.filter(frame => frame.leftBlue).length >= 12, null, {timeout:10000});
  const frames = await page.evaluate(() => window.observed.filter(frame => frame.leftBlue));
  assert.ok(new Set(frames.map(frame => frame.signature)).size >= 5, 'rotated and mirrored video stopped advancing');
  const gap = Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
  assert.ok(gap < 3000);
  // Insert the configured image and measure its actual centre pixel through
  // both transitions. Seeking the playlist is independent of seeded order.
  await page.locator('.channel-timeline-clip[data-item="0"]').click();
  await button(page, '切到预备节目').click();
  await page.waitForFunction(() => window.observed.slice(-4).every(frame => frame.leftBlue));
  await page.locator('.channel-timeline-clip[data-item="1"]').click();
  const start = await page.evaluate(() => window.observed.length);
  await button(page, '插播一次').click();
  await page.waitForFunction(start => {
    const samples = window.observed.slice(start);
    const peak = samples.findIndex(frame => frame.color === 'green');
    return peak > 0 && samples.slice(peak + 1).some(frame => frame.leftBlue);
  }, start);
  const fading = await page.evaluate(start => window.observed.slice(start).filter(frame => !frame.leftBlue).map(frame => frame.swatches[3][1]),start);
  const peak = fading.indexOf(Math.max(...fading));
  assert.ok(peak > 0 && fading[peak] >= 170 && fading[0] < 100 && fading.at(-1) < 100, 'fade samples ' + fading.join(','));
  assert.ok(fading.some(value => value > 25 && value < 160), 'expected a visible intermediate level');
  await button(page, '停止预览').click();
  return {frames:frames.length, gap, leftBlue:true, changed:true, fading};
}

async function checkProgramWindows(page) {
  await tab(page, '节目编排').click();
  const items = page.locator('.channel-list li');
  const item = index => items.nth(index - 1).locator('.channel-list-select');
  const calendar = page.getByRole('switch', {name:'按日历重复'});
  const dates = page.locator('.channel-window input[type=datetime-local]');
  const precise = page.locator('.channel-date-precision > summary');
  async function preflightError(text) {
    await tab(page, '检查与应用').click();
    await action(page, '试运行').click();
    await expectStatus(page, text);
  }
  await item(2).click();
  await page.locator('.channel-window > summary').click();
  await calendar.click();
  await preflightError(/不能兼作常驻备用图/);
  await calendar.click();
  await item(3).click();
  await page.locator('.channel-window > summary').click();
  await dates.first().fill('2031-12-01T20:30:00');
  await dates.first().blur();
  assert.equal(await field(page,'valid_from').inputValue(), await page.evaluate(() => new Date('2031-12-01T20:30:00').toISOString().replace('.000Z','Z')));
  await precise.click();
  await field(page,'valid_until').fill('2031-12-03T25:00:00Z');
  await preflightError(/截止时间须包含/);
  assert.ok(await field(page,'valid_until').evaluate(el => el === document.activeElement));
  const start = '2031-12-01T20:30:00.123456789+08:00';
  const end = '2031-12-18T00:00:00Z';
  await field(page,'valid_from').fill(start);
  await field(page,'valid_until').fill('2031-12-01T12:30:00.123456788Z');
  await preflightError(/截止时间须晚于/);
  await field(page,'valid_until').fill(end);
  await calendar.click();
  await field(page,'start').fill('21:30');
  await field(page,'end').fill('02:15');
  await page.getByRole('checkbox', {name:'周日'}).uncheck();
  const datesBox = page.locator('.channel-calendar');
  const extra = datesBox.getByLabel('额外生效日期 1');
  const omit = datesBox.getByLabel('停用日期 1');
  await button(datesBox,'添加日期').first().click();
  await extra.fill('2031-12-07');
  await extra.blur();
  await button(datesBox,'添加日期').last().click();
  await omit.fill('2031-12-10');
  await omit.blur();
  await button(page,'复制节目').click();
  await field(page,'start').fill('20:00');
  await extra.fill('2031-12-14');
  await extra.blur();
  await item(3).click();
  assert.equal(await field(page,'start').inputValue(), '21:30');
  assert.equal(await extra.inputValue(), '2031-12-07');
  await button(page,'撤销编排').click();
  assert.equal(await items.count(), 3);
  for (const size of [desktop, phone, {width:320,height:740}]) {
    await layout(page,'calendar',size);
    assert.ok(await item(3).locator('.channel-list-name > span').evaluate(label => label.clientWidth >= label.scrollWidth));
  }
  await page.setViewportSize(desktop);
  await tab(page,'检查与应用').click();
  await action(page,'试运行').click();
  await expectStatus(page,/素材检查通过/);
  await action(page,'保存并应用').click();
  await expectStatus(page,/已保存并应用配置/);
  await tab(page,'节目编排').click();
  await item(3).click();
  assert.equal(await field(page,'valid_from').inputValue(), start);
  assert.equal(await field(page,'valid_until').inputValue(), end);
  assert.equal(await field(page,'end').inputValue(), '02:15');
  assert.equal(await omit.inputValue(), '2031-12-10');
  return {windowValidation:true, localTime:true, recurring:true, cloneIndependent:true};
}

async function checkAirtime(page) {
  const clocks = page.locator('.channel-schedule-status');
  const progress = page.locator('.channel-progress');
  const addresses = [];
  const recordRequest = req => {
    if (new URL(req.url()).pathname === '/api/preview') addresses.push(req);
  };
  const imageEnabled = page.getByRole('switch', {name:'启用节目 2'});
  const selectFirst = () => page.locator('.channel-list li').first().locator('.channel-list-select').click();
  const precise = page.locator('.channel-date-precision > summary');
  async function apply() {
    await tab(page, '检查与应用').click();
    await action(page,'保存并应用').click();
    await expectStatus(page,/已保存并应用配置/);
  }
  // Keep the second item as a permanent emergency image. Both video copies
  // have a window, but only the first is enabled. Force both clock edges
  // while a single live HTTP reader continuously samples the output.
  await selectFirst();
  await imageEnabled.uncheck();
  // The window must close before the first item's repeats finish, otherwise
  // the green image might come from the configured end card instead.
  await field(page,'repeat').fill('3');
  await page.locator('.channel-window > summary').click();
  await precise.click();
  const start = Math.ceil(Date.now() / 1000) * 1000 + 7500;
  const until = start + 7800;
  await field(page, 'valid_from').fill(new Date(start).toISOString());
  await field(page, 'valid_until').fill(new Date(until).toISOString());
  await apply();
  await tab(page, '预备与直播').click();
  await page.evaluate(() => { window.observed = []; });
  page.on('request',recordRequest);
  await button(page, '查看已应用画面').click();
  // Status is sampled once a second. The first sample after applying a
  // programme can still predate media startup or the clock boundary.
  async function waitForBackup(offset, deadline) {
    const [sample] = await Promise.all([
      poll(page, async () => {
        const program = (await request('status')).sources.find(s => s.id === 'lineup')?.virtual_program;
        return program?.eligible_items === 0 && program.auto_backup && program;
      }, null, deadline),
      page.waitForFunction(from => window.observed.slice(from).filter(frame => frame.color === 'green').length >= 4,
        offset, {timeout:deadline})
    ]);
    return sample;
  }
  const backup = await waitForBackup(0, 5500);
  assert.equal(backup.eligible_items, 0);
  assert.equal(backup.auto_backup, true);
  assert.equal(Date.parse(backup.next_change_at), start);
  await progress.filter({hasText:'自动备用图'}).waitFor();
  await clocks.filter({hasText:/可新播 0 项.*可播状态下次变化/}).waitFor();
  assert.ok(await button(page,'暂停').isDisabled());
  assert.ok(await button(page,'切到预备节目').isDisabled());
  const rejected = await page.evaluate(async () => {
    try { await request('virtual-program', undefined, {source:'lineup',action:'jump',item_index:1}); }
    catch (error) { return error.status; }
  });
  assert.ok(rejected === 409 || rejected === 422, 'the server accepted a jump before airtime');
  const [playing] = await Promise.all([
    poll(page, async () => {
      const program = (await request('status')).sources.find(s => s.id === 'lineup')?.virtual_program;
      return program?.eligible_items === 1 && program.item_index === 1 && !program.auto_backup && program;
    }, null, 11500),
    page.waitForFunction(() => window.observed.filter(frame => frame.leftBlue).length >= 5, null, {timeout:11500}),
    clocks.filter({hasText:'可新播 1 项'}).waitFor({timeout:11500})
  ]);
  assert.equal(playing.eligible_items,1);
  assert.equal(playing.item_index,1);
  assert.ok(!playing.auto_backup && !playing.backup);
  assert.equal(Date.parse(playing.next_change_at),until);
  const after = await page.evaluate(() => window.observed.length);
  const expired = await waitForBackup(after, 11000);
  assert.equal(expired.eligible_items,0);
  assert.equal(expired.auto_backup,true);
  assert.equal(expired.next_change_at,undefined);
  const frames = await page.evaluate(() => window.observed);
  const first = frames.findIndex(frame => frame.leftBlue);
  const last = frames.findLastIndex(frame => frame.leftBlue);
  assert.ok(first > 0 && last > first && frames.slice(0,first).every(frame => frame.color === 'green'));
  assert.ok(frames.slice(last+1).every(frame => frame.color === 'green'));
  const moving = frames.slice(first,last+1);
  assert.ok(moving.every(frame => frame.leftBlue));
  const startLag = frames[first].time - start;
  const cutoffLag = frames[last + 1].time - until;
  const gap = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at - frames[i].at)));
  const diagnostic = await page.evaluate(async () => {
    const source = (await request('status')).sources.find(s => s.id === 'lineup');
    const {state, max_input_gap_ms, video_frames, retries, virtual_program: program} = source;
    return {state, max_input_gap_ms, video_frames, retries:retries || 0, starts:program.encoder_starts, last:program.last_airtime};
  });
  const evidence = JSON.stringify({startLag,cutoffLag,gap,diagnostic});
  assert.ok(startLag >= 0 && startLag < 2500, 'programme opening ' + evidence);
  assert.ok(cutoffLag >= 0 && cutoffLag < 2500, 'backup cutoff ' + evidence);
  assert.ok(gap < 3000, 'automatic backup or return to air stalled ' + evidence);
  assert.equal(Date.parse(diagnostic.last?.at), start, 'missing scheduled programme timing ' + evidence);
  assert.equal(diagnostic.last.item_index, 1);
  assert.equal(diagnostic.last.admission_ms, 0, 'broadcast relinquished its admission at airtime');
  assert.ok(diagnostic.last.total_ms <= startLag + 5, 'gateway timestamp later than browser drawing ' + evidence);
  const airtime = page.locator('.channel-airtime');
  await airtime.locator('summary').filter({hasText:'上次定时开播 · 节目 1'}).click();
  await airtime.locator('p').filter({hasText:/唤醒.*等待资源.*选择节目.*准备素材.*编码/}).waitFor();
  const distinct = new Set(moving.map(frame => frame.signature)).size;
  assert.ok(distinct >= 6);
  assert.equal(addresses.length,1);
  page.off('request',recordRequest);
  await button(page,'停止预览').click();
  await poll(page, async () => {
    const live = await request('status');
    const source = live.sources.find(s => s.id === 'lineup');
    return !live.preview_decoders.active && !live.preview_decoders.viewers && !source.virtual_program.encoder_pid && source.state === 'idle';
  });
  await tab(page,'节目编排').click();
  await selectFirst();
  await imageEnabled.check();
  await field(page,'repeat').fill('1');
  await precise.click();
  await field(page,'valid_from').fill('');
  await field(page,'valid_until').fill('');
  await apply();
  return {backup:true, resumed:true, expired:true, startLag, cutoffLag, frames:frames.length, moving:moving.length, distinct, gap, diagnostic, requests:addresses.length, reclaimed:true};
}

async function checkPlaylist(page) {
  // Convert a channel created from the global image catalog into a mixed
  // playlist. Author one clip, duplicate, order, disable and undo removal.
  await page.setViewportSize(desktop);
  await nav(page, '#sources button:last-child');
  await parameters(page, 'lineup');
  await field(page, 'fit').selectOption('cover');
  await tab(page, '节目编排').click();
  await button(page, '添加节目').click();
  await picker(page).selectOption(path.basename(video));
  await button(page, '选用素材').click();
  await page.locator('.channel-placed').filter({hasText:path.basename(video)}).waitFor();
  await field(page, 'start_ms').fill('200');
  await field(page, 'duration_ms').fill('4200');
  await button(page, '上移').click();
  const rows = page.locator('.channel-list li');
  await rows.first().filter({hasText:path.basename(video)}).waitFor();
  await button(page, '复制节目').click();
  await button(page, '下移').click();
  await page.getByRole('switch', {name:'启用节目 3'}).click();
  await button(page, '移除节目').click();
  assert.equal(await rows.count(), 2);
  await button(page, '撤销编排').click();
  assert.equal(await rows.count(), 3);
  assert.equal(await page.getByRole('switch', {name:'启用节目 3'}).isChecked(), false);
  await rows.nth(1).locator('.channel-list-select').click();
  await field(page, 'duration_ms').fill('1200');
  await field(page, 'repeat').fill('2');
  const timeline = page.locator('.channel-timeline');
  const clips = timeline.locator('.channel-timeline-clip');
  assert.equal(await clips.count(), 2, 'disabled clips must not occupy the time ruler');
  await timeline.locator('.channel-timeline-scale').filter({hasText:'00:06.600'}).waitFor();
  const ratio = await clips.evaluateAll(nodes => nodes[0].offsetWidth / nodes[1].offsetWidth);
  assert.ok(Math.abs(ratio - 4200 / 2400) < .02);
  await button(timeline, '放大').click();
  assert.ok(await timeline.locator('.channel-timeline-viewport').evaluate(node => node.scrollWidth >= 1.9 * node.clientWidth));
  const handle = timeline.getByRole('button', {name:/调整节目 2 的时长/});
  const trim = field(page, 'duration_ms');
  const viewport = timeline.locator('.channel-timeline-viewport');
  await handle.scrollIntoViewIfNeeded();
  const beforeScroll = await viewport.evaluate(node => node.scrollLeft);
  await handle.press('ArrowLeft');
  assert.equal(await trim.inputValue(), '1100');
  assert.ok(await handle.evaluate(node => node === document.activeElement));
  assert.ok(Math.abs(await viewport.evaluate(node => node.scrollLeft) - beforeScroll) <= 1);
  await handle.press('Shift+ArrowRight');
  assert.equal(await trim.inputValue(), '2100');
  await button(page, '撤销编排').click();
  await button(page, '撤销编排').click();
  assert.equal(await trim.inputValue(), '1200');
  await button(timeline, '适配全部').click();
  await handle.scrollIntoViewIfNeeded();
  const size = await timeline.locator('.channel-timeline-axis').boundingBox();
  const grip = await handle.boundingBox();
  const x = grip.x + grip.width / 2, y = grip.y + grip.height / 2;
  assert.ok(Math.abs(x - (size.x + size.width - grip.width / 2)) <= 2, 'the last clip grip must remain inside the track');
  const threeFrames = size.width * 600 / 6600;
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - threeFrames, y, {steps:4});
  await timeline.locator('.channel-timeline-resize-note').filter({hasText:'900 毫秒'}).waitFor();
  await page.keyboard.press('Escape');
  await page.mouse.up();
  assert.equal(await trim.inputValue(), '1200');
  await page.mouse.move(x, y);
  await page.mouse.down();
  await page.mouse.move(x - threeFrames, y, {steps:4});
  await page.mouse.up();
  assert.equal(await trim.inputValue(), '900');
  await timeline.locator('.channel-timeline-scale').filter({hasText:'00:06.000'}).waitFor();
  await button(page, '撤销编排').click();
  assert.equal(await trim.inputValue(), '1200');
  await field(page, 'order').selectOption('shuffle');
  assert.equal(await timeline.locator('.channel-timeline-resize').count(), 0);
  await field(page, 'order').selectOption('sequence');
  await handle.waitFor();
  await layout(page, 'playlist-trim', desktop);
  await layout(page, 'playlist-trim', {width:320,height:740});
  await handle.scrollIntoViewIfNeeded();
  const track = await timeline.locator('.channel-timeline-axis').boundingBox();
  const touch = await handle.boundingBox();
  const finger = {x:touch.x + touch.width / 2, y:touch.y + touch.height / 2};
  const session = await page.context().newCDPSession(page);
  try {
    await session.send('Input.dispatchTouchEvent', {type:'touchStart', touchPoints:[finger]});
    await session.send('Input.dispatchTouchEvent', {type:'touchMove', touchPoints:[{...finger, x:finger.x - track.width * 600 / 6600}]});
    await session.send('Input.dispatchTouchEvent', {type:'touchEnd', touchPoints:[]});
    await timeline.locator('.channel-timeline-scale').filter({hasText:'00:06.000'}).waitFor();
    assert.equal(await trim.inputValue(), '900');
    await button(page, '撤销编排').click();
    assert.equal(await trim.inputValue(), '1200');
  } finally { await session.detach(); }
  await page.setViewportSize(desktop);
  await tab(page, '频道内容').click();
  await field(page, 'fps').fill('24');
  await tab(page, '节目编排').click();
  await clips.last().click();
  await trim.fill('1000');
  await handle.press('ArrowRight');
  assert.equal(await trim.inputValue(), '1041', '24 fps must step by exactly one frame');
  await button(page, '撤销编排').click();
  await trim.fill('1200');
  await tab(page, '频道内容').click();
  await field(page, 'fps').fill('10');
  await tab(page, '节目编排').click();
  const firstProgram = rows.first().locator('.channel-list-select');
  await firstProgram.scrollIntoViewIfNeeded();
  await firstProgram.focus();
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await firstProgram.press('Shift+F10');
  await page.getByRole('menu', {name:'节目 1'}).waitFor();
  await page.keyboard.press('Escape');
  const focus = await page.evaluate(() => document.activeElement?.className);
  assert.match(focus, /channel-list-select/);
  await clips.first().click();
  assert.equal(await field(page, 'start_ms').inputValue(), '200');
  await clips.last().click();
  assert.equal(await field(page, 'repeat').inputValue(), '2');
  await field(page, 'clock').selectOption('wall');
  await field(page, 'start_at').fill('2030-05-02T09:00:00+08:00');
  await field(page, 'clock').selectOption('advance');
  await field(page, 'clock').selectOption('resume');
  await field(page, 'end_action').selectOption('image');
  await picker(page).selectOption(path.basename(image));
  await button(page, '选用素材').click();
  await page.locator('.channel-media h2').filter({hasText:'片尾图'}).waitFor();
  await button(page, '打开素材库').click();
  const ending = page.locator('.asset-library-jump').filter({hasText:'片尾图'}).first();
  await ending.click();
  await page.locator('.channel-media h2').filter({hasText:'片尾图'}).waitFor();
  await button(page, '返回节目').click();
  await button(page, '编辑备用图').click();
  await picker(page).selectOption(path.basename(image));
  await button(page, '选用素材').click();
  await button(page, '打开素材库').click();
  await page.locator('.asset-library-jump').filter({hasText:'备用图'}).first().click();
  await page.locator('.channel-media h2').filter({hasText:'备用图'}).waitFor();
  await button(page, '返回节目').click();
  await layout(page, 'playlist', desktop);
  await layout(page, 'playlist', phone);
  await rows.nth(1).locator('.object-more').tap();
  await page.getByRole('menu', {name:'节目 2'}).waitFor();
  await page.keyboard.press('Escape');
  await layout(page,'playlist',{width:320,height:740});
  await tab(page, '频道内容').click();
  await output(page, 'lineup');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /素材检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '节目编排').click();
  await rows.first().locator('.channel-list-select').click();
  await button(page, '打开素材库').click();
  await page.locator('.asset-library-jump').filter({hasText:'节目 3'}).first().click();
  await page.locator('.channel-media h2').filter({hasText:'节目 3'}).waitFor();
  assert.equal(await field(page, 'start_ms').inputValue(), '200');
  const requests = [];
  const monitorRequest = req => {
    if (new URL(req.url()).pathname === '/api/preview') requests.push(req);
  };
  page.on('request', monitorRequest);
  await tab(page, '预备与直播').click();
  await page.locator('[aria-label="预备节目"]').selectOption('0');
  await page.evaluate(() => { window.observed = []; });
  await button(page, '查看已应用画面').click();
  await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'blue').length >= 5);
  await page.locator('[aria-label="预备节目"]').selectOption('1');
  await page.waitForFunction(() => document.querySelector('.channel-media-surface img')?.naturalWidth === 96);
  await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'green').length >= 5);
  const frames = await page.evaluate(() => window.observed);
  const firstGreen = frames.findIndex(frame => frame.color === 'green');
  assert.ok(firstGreen > 0 && frames.slice(firstGreen).every(frame => frame.color === 'green'));
  const distinct = new Set(frames.slice(0, firstGreen).map(frame => frame.signature)).size;
  assert.ok(distinct >= 4);
  const gap = Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
  assert.ok(gap < 3000, 'playlist bridge stalled');
  await layout(page, 'monitor', phone);
  await layout(page, 'monitor', desktop);
  const pair = await page.locator('.channel-monitor').evaluate(host => {
    const local = host.querySelector('.channel-media-surface').getBoundingClientRect();
    const live = host.querySelector('#video-preview canvas').getBoundingClientRect();
    return {top:local.top-live.top, width:local.width-live.width, height:local.height-live.height};
  });
  assert.ok(Object.values(pair).every(offset => Math.abs(offset) <= 1), 'monitor alignment: ' + JSON.stringify(pair));
  await page.locator('#theme').click();
  await layout(page, 'monitor-dark', desktop);
  await layout(page, 'monitor-dark', phone);
  await page.locator('#theme').click();
  await checkTransport(page);
  page.off('request', monitorRequest);
  assert.equal(requests.length, 1, 'changing preview, brand theme or program reconnected the live reader');
  await poll(page, async () => {
    const live = await request('status');
    const channel = live.sources.find(source => source.id === 'lineup');
    return live.preview_decoders.active === 1 && live.preview_decoders.viewers === 1 && channel?.virtual_program?.encoder_starts > 0;
  });
  const stopped = await page.evaluate(() => { window.readerSignal = preview.controller.signal; return performance.now(); });
  await button(page, '停止预览').click();
  assert.ok(await page.evaluate(() => window.readerSignal.aborted));
  await poll(page, async () => {
    const live = await request('status');
    return live.preview_decoders.active === 0 && !live.preview_decoders.viewers && live.sources.length === 4 &&
      live.sources.every(source => source.state === 'idle' && !source.virtual_program?.encoder_pid) &&
      live.sources.find(source => source.id === 'lineup')?.virtual_program?.encoder_starts > 0;
  });
  const idleMS = Math.round(await page.evaluate(stopped => performance.now() - stopped, stopped));
  const effects = await checkProgramEffects(page);
  const windows = await checkProgramWindows(page);
  const airtime = await checkAirtime(page);
  await nav(page, '#add-source');
  await page.locator('dialog.source-types [data-kind=playlist]').click();
  await button(page, '转到完整编辑').click();
  assert.equal(await rows.count(), 1);
  return {frames:frames.length, distinct, gap, idleMS, liveRequests:requests.length, ordered:true, endReference:true, disabledReference:true, backupReference:true, effects, windows, airtime};
}

async function clip(page) {
  await nav(page, '#sources button:first-child');
  await tab(page, '节目编排').click();
  const rows = page.locator('.channel-list-select');
  const panel = page.getByRole('region', {name:'视频选段'});
  const player = page.getByLabel('频道本地视频预览');
  const pin = panel.getByRole('slider', {name:'原片播放头'});
  const bounds = panel.locator('.channel-clip-times');
  const start = field(page, 'start_ms');
  const duration = field(page, 'duration_ms');
  async function open() {
    await picker(page).filter({has:page.locator('option[value="' + path.basename(video) + '"]')}).waitFor();
    await button(page, '预览所选').click();
    await panel.waitFor();
    await page.waitForFunction(() => !document.querySelector('.channel-clip input').disabled);
    assert.equal(await pin.getAttribute('max'), '4000', 'the video track defines the clip ruler');
  }
  async function seek(ms) {
    await pin.fill(String(ms));
    await page.waitForFunction(time => {
      const node = document.querySelector('.channel-media video');
      return node && !node.seeking && Math.abs(node.currentTime * 1000 - time) <= 2;
    }, ms);
  }
  await open();
  await bounds.filter({hasText:'选段 00:00.200–00:02.800'}).waitFor();
  await layout(page, 'clip-selection', desktop);
  await seek(699);
  await pin.press('ArrowRight');
  await bounds.filter({hasText:'原片 00:00.700'}).waitFor();
  await button(panel, '设为入点').press('Enter');
  assert.equal(await start.inputValue(), '700');
  assert.equal(await duration.inputValue(), '2100');
  await seek(2100);
  await button(panel, '设为出点').click();
  assert.equal(await duration.inputValue(), '1400');
  await bounds.filter({hasText:'选段 00:00.700–00:02.100'}).waitFor();
  await layout(page, 'clip-selection', phone);
  await page.locator('#theme').click();
  await layout(page, 'clip-selection-dark', {width:320,height:740});
  const usable = await panel.locator('button, input').evaluateAll(controls => controls.every(node => {
    const box = node.getBoundingClientRect();
    return box.width >= 44 && box.height >= 44 && box.right <= innerWidth + 1 && node.scrollWidth <= node.clientWidth;
  }));
  assert.ok(usable, 'clip editor buttons and scrubber must remain usable at 320 px');

  await player.evaluate(node => {
    window.clipFrames = [];
    const buffer = document.createElement('canvas');
    buffer.width = 32;
    buffer.height = 18;
    const ctx = buffer.getContext('2d', {willReadFrequently:true});
    const sample = (at, metadata) => {
      if (node.paused) {
        if (!window.clipFrames.length) node.requestVideoFrameCallback(sample);
        return;
      }
      ctx.drawImage(node, 0, 0, 32, 18);
      const rgba = ctx.getImageData(0, 10, 32, 8).data;
      window.clipFrames.push({at, time:metadata.mediaTime, signature:Array.from(rgba, value => value >> 5).join('')});
      node.requestVideoFrameCallback(sample);
    };
    node.requestVideoFrameCallback(sample);
  });
  await button(panel, '试听选段').tap();
  await page.waitForFunction(() => document.querySelector('.channel-media video').playbackRate === 1.5);
  await button(panel, '试听选段').waitFor();
  const stopped = await player.evaluate(node => ({paused:node.paused, time:node.currentTime, rate:node.playbackRate, frames:window.clipFrames}));
  assert.ok(stopped.paused && Math.abs(stopped.time - 2.1) < 0.025 && stopped.rate === 1);
  const distinct = new Set(stopped.frames.map(frame => frame.signature)).size;
  assert.ok(distinct >= 6 && stopped.frames.every(frame => frame.time >= .6 && frame.time <= 2.2), 'local audition did not decode changing pictures inside the clip');
  const longestGapMS = Math.round(Math.max(...stopped.frames.slice(1).map((frame, i) => frame.at - stopped.frames[i].at)));
  assert.ok(longestGapMS < 600, 'local audition stalled');

  await seek(100);
  assert.ok(await button(panel, '设为出点').isDisabled());
  await seek(3800);
  assert.ok(await button(panel, '设为入点').isDisabled());
  await duration.fill('4000');
  await panel.getByRole('status').filter({hasText:'选段超出原片范围'}).waitFor();
  assert.ok(await button(panel, '试听选段').isDisabled());
  await duration.fill('1400');
  await button(panel, '播至片尾').tap();
  assert.equal(await duration.inputValue(), '0');
  await bounds.filter({hasText:'选段 00:00.700–00:04.000（片尾）'}).waitFor();
  assert.ok(await pin.evaluate(node => node === document.activeElement));
  await button(page, '撤销编排').click();
  await panel.waitFor({state:'hidden'});
  assert.equal(await duration.inputValue(), '1400');
  await open();
  const cropPanel = page.getByRole('region', {name:'画面裁剪'});
  const cropBox = page.locator('.channel-crop-box:visible');
  const cropEnabled = field(page, 'crop');
  await cropEnabled.press('Space');
  for (const [name, value] of Object.entries({x:9,y:7,width:80,height:52})) {
    await field(page, 'crop_' + name).fill(String(value));
    await field(page, 'crop_' + name).blur();
  }
  await cropBox.waitFor();
  const cropMatchesVideo = () => page.waitForFunction(() => {
    const video = document.querySelector('.channel-media video');
    const marker = document.querySelector('.channel-crop-box');
    if (!video?.videoWidth || !marker || marker.hidden) return false;
    const v = video.getBoundingClientRect(), m = marker.getBoundingClientRect();
    const scale = Math.min(v.width / video.videoWidth, v.height / video.videoHeight);
    return Math.abs(m.width - 80 * scale) < 1 && Math.abs(m.height - 52 * scale) < 1 &&
      Math.abs(m.left - v.left - (v.width - video.videoWidth * scale) / 2 - 9 * scale) < 1 &&
      Math.abs(m.top - v.top - (v.height - video.videoHeight * scale) / 2 - 7 * scale) < 1;
  });
  for (const viewport of [desktop, phone, {width:320,height:740}]) {
    await layout(page, 'clip-spatial-crop', viewport);
    await cropMatchesVideo();
  }
  await field(page, 'crop_width').fill('4096');
  await field(page, 'crop_width').blur();
  await cropPanel.getByRole('status').filter({hasText:'裁剪区域超出画面'}).waitFor();
  await cropBox.waitFor({state:'hidden'});
  await button(page, '撤销编排').click();
  assert.equal(await field(page, 'crop_width').inputValue(), '80');
  await open();
  await cropMatchesVideo();
  await button(panel, '试听选段').click();
  await player.evaluate(node => {
    window.releasedClip = node;
    window.releasedClipURL = node.currentSrc;
    window.releasedCropBox = node.parentElement.querySelector('.channel-crop-box');
  });
  await rows.nth(1).click();
  await panel.waitFor({state:'hidden'});
  await page.waitForFunction(() => !window.releasedClip.isConnected && window.releasedClip.paused && !window.releasedClip.src &&
    window.releasedCropBox && !window.releasedCropBox.isConnected);
  assert.ok(await page.evaluate(async () => fetch(window.releasedClipURL).then(() => false, () => true)), 'leaving the playlist item kept the old Blob URL');
  assert.equal(await field(page, 'start_ms').isDisabled(), true);
  async function checkStillCrop(label) {
    await button(page, '预览所选').click();
    await cropBox.waitFor();
    const preview = page.locator('.channel-media-surface img');
    const points = await preview.evaluate(node => {
      node.scrollIntoView({block:'center', behavior:'instant'});
      const marker = node.parentElement.querySelector('.channel-crop-box');
      const left = marker.offsetLeft - node.offsetLeft;
      const top = marker.offsetTop - node.offsetTop;
      const scale = Math.min(node.clientWidth / 96, node.clientHeight / 48);
      const rawLeft = (node.clientWidth - 96 * scale) / 2;
      const rawTop = (node.clientHeight - 48 * scale) / 2;
      if (getComputedStyle(node).imageOrientation !== 'none' ||
          Math.abs(left - (rawLeft + 55 * scale)) > 1 || Math.abs(top - (rawTop + 11 * scale)) > 1 ||
          Math.abs(marker.offsetWidth - 40 * scale) > 1 || Math.abs(marker.offsetHeight - 24 * scale) > 1) return null;
      return [{x:left + marker.offsetWidth / 2, y:top + marker.offsetHeight / 2},
        {x:rawLeft + 24 * scale, y:rawTop + 23 * scale}];
    });
    assert.ok(points, 'EXIF preview crop marker does not follow stored pixels');
    const screenshot = await preview.screenshot({scale:'css'});
    if (artifacts) await fs.writeFile(path.join(artifacts, label + '.png'), screenshot);
    const png = screenshot.toString('base64');
    const [light, dark] = await page.evaluate(async ({png, points}) => {
      const bytes = Uint8Array.from(atob(png), char => char.charCodeAt(0));
      const pic = await createImageBitmap(new Blob([bytes], {type:'image/png'}));
      const canvas = document.createElement('canvas');
      canvas.width = pic.width;
      canvas.height = pic.height;
      const ctx = canvas.getContext('2d');
      ctx.drawImage(pic, 0, 0);
      pic.close();
      return points.map(({x,y}) => ctx.getImageData(Math.floor(x), Math.floor(y), 1, 1).data[0]);
    }, {png, points});
    assert.ok(light > 185 && dark < 30, label + ': rendered image does not expose the selected stored pixels: ' + light + '/' + dark);
  }
  await checkStillCrop('clip-still-source');
  await tab(page, '预备与直播').click();
  await layout(page, 'clip-still-cue', phone);
  await checkStillCrop('clip-still-cue-preview');
  await tab(page, '节目编排').click();

  await rows.nth(0).click();
  const rate = page.locator('.channel-rate');
  await rate.locator('summary').press('Enter');
  await rate.getByRole('switch', {name:'限制节目开始次数'}).press('Space');
  assert.equal(await field(page, 'starts').inputValue(), '1');
  await field(page, 'starts').fill('2');
  await field(page, 'window_seconds').fill('45');
  await field(page, 'window_seconds').press('Tab');
  for (const viewport of [desktop, phone, {width:320,height:740}]) {
    await layout(page, 'clip-rate', viewport);
  }
  await field(page, 'starts').fill('101');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /播放次数需要 1 至 100 之间的整数/);
  assert.ok(await field(page, 'starts').evaluate(node => node === document.activeElement));
  await button(page, '撤销编排').click();
  assert.equal(await field(page, 'starts').inputValue(), '2');

  await rows.nth(2).click();
  const filter = field(page, 'filter');
  assert.equal(await filter.inputValue(), 'safety');
  assert.equal(await filter.locator('option[value="plain"]').count(), 0, 'protected input offered a filter with no permanent mask');
  await filter.selectOption('safety-plus');
  await rows.nth(2).getByText('滤镜 · safety-plus', {exact:true}).waitFor();
  await layout(page, 'clip-live-filter', phone);
  await applyChannel(page);
  // Read the saved channel in a fresh login context instead of relying on
  // draft state retained by the current workbench.
  const browser = page.context().browser();
  const fresh = await browser.newPage({viewport:phone, hasTouch:true});
  try {
    await fresh.goto(address);
    await fresh.locator('#code').fill(loginCode);
    await button(fresh, '登录').click();
    await fresh.locator('#workspace').waitFor();
    await nav(fresh, '#sources button:first-child');
    await tab(fresh, '节目编排').click();
    assert.equal(await field(fresh, 'start_ms').inputValue(), '700');
    assert.equal(await field(fresh, 'duration_ms').inputValue(), '1400');
    assert.equal(await field(fresh, 'starts').inputValue(), '2');
    assert.equal(await field(fresh, 'window_seconds').inputValue(), '45');
    assert.ok(await field(fresh, 'crop').isChecked());
    for (const [name, value] of Object.entries({x:9,y:7,width:80,height:52})) {
      assert.equal(await field(fresh, 'crop_' + name).inputValue(), String(value));
    }
    await fresh.locator('.channel-list-select').nth(2).click();
    assert.equal(await field(fresh, 'filter').inputValue(), 'safety-plus');
  } finally { await fresh.close(); }
  console.log(JSON.stringify({phase, firstMS:700, endMS:2100, previewFrames:stopped.frames.length, distinct, longestGapMS, browserPauseMS:Math.round(stopped.time * 1000), idleOutput:true, released:true, cropRoundTrip:true, cropViewports:[1366,390,320], exifRenderedPixels:true, rateRoundTrip:true, rateValidationFocus:true}));
}

async function runtime(page) {
  await nav(page, '#sources button');
  await page.locator('.channel-content').waitFor();
  await references(page, 3);
  const stream = await watch(page, 'blue', 18);
  await layout(page, 'live', desktop);
  await field(page, 'fps').fill('12');
  await action(page, '检查与应用').click();
  await page.waitForFunction(() => typeof preview === 'undefined' || preview == null);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '频道内容').click();
  assert.equal(await field(page, 'fps').inputValue(), '12');
  const reopened = await watch(page, 'blue', 9);
  const copy = await checkOriginalStream(page);
  await page.setViewportSize(phone);
  await nav(page, '#add-source');
  await layout(page, 'chooser', phone);
  await page.locator('dialog.source-types [data-kind=image]').click();
  await button(page, '转到完整编辑').click();
  await upload(page, image);
  await page.waitForFunction(() => document.querySelector('.channel-media-surface img')?.naturalWidth === 96);
  await parameters(page, 'poster');
  for (const size of [phone, {width:320,height:720}, {width:768,height:1024}, desktop]) await layout(page, 'picture', size);
  await page.setViewportSize(phone);
  await output(page, 'poster');
  await tab(page, '检查与应用').click();
  await layout(page, 'review', phone);
  assert.ok(await tab(page, '检查与应用').evaluate(button => {
    const view = button.parentNode.getBoundingClientRect(), tab = button.getBoundingClientRect();
    return tab.left >= view.left - 1 && tab.right <= view.right + 1;
  }), 'current tab is clipped after navigating on mobile');
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await tab(page, '频道内容').click();
  const still = await watch(page, 'green', 5);
  await references(page, 3);
  await button(page, '打开素材库').click();
  await button(page, '创建直播频道').click();
  await page.locator('.channel-placed').filter({hasText:path.basename(image)}).waitFor();
  assert.notEqual(await field(page, 'id').inputValue(), 'poster');
  await references(page, 4);
  const playlist = await checkPlaylist(page);
  console.log(JSON.stringify({phase, stream, reopened, still, copy, playlist, drafts:true, viewport:[320,390,768,1366], savedAndRunningReferences:true}));
}

async function create(page, type) {
  await nav(page, '#add-source');
  await page.locator('dialog.source-types [data-kind=' + type + ']').click();
  if (['video', 'image', 'playlist', 'solid', 'test'].includes(type)) await button(page, '转到完整编辑').click();
}

async function applyChannel(page) {
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /检查通过/);
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
}

async function startChannelPreview(page) {
  const opened = await page.evaluate(() => { window.observed = []; return performance.now(); });
  await button(page, '查看已应用画面').click();
  return opened;
}

async function releaseChannelPreview(page, id) {
  const closed = await page.evaluate(() => performance.now());
  await button(page, '停止预览').click();
  return await poll(page, async ({id, closed}) => {
    const live = await request('status');
    const program = live.sources.find(source => source.id === id);
    return !live.preview_decoders.active && !live.preview_decoders.viewers && program?.state === 'idle' &&
      !program.virtual_program?.encoder_pid && Math.round(performance.now() - closed);
  }, {id, closed}, 12000);
}

async function program_condition(page) {
  const rule = page.locator('.channel-condition');
  const branch = path => rule.locator('[data-condition-path="root' + path + '"]');
  async function predicate(row, key, operator, value) {
    await row.locator('[data-field=key]').fill(key);
    await row.locator('[data-field=operator]').selectOption(operator);
    await row.locator('[data-field=value]').fill(value);
  }
  const set = (namespace, key, value, ttl = 45) => page.evaluate(async ({namespace, key, value, ttl}) => {
    await request('variables', undefined, {operation:'set', namespace, key, type:typeof value, value, ttl_seconds:ttl});
    return performance.now();
  }, {namespace, key, value, ttl});
  await nav(page, '#sources button');
  await tab(page, '节目编排').click();
  await rule.locator('summary').click();
  await rule.getByRole('switch', {name:'按变量选材'}).click();
  await predicate(branch(''), 'business:visitors', 'gt', '10');
  await button(rule, '组合条件').click();
  await predicate(branch('-1'), 'web:state', 'eq', 'closed');
  await button(branch('-1'), '取反').click();
  for (const size of [desktop, phone, {width:320, height:740}]) {
    await layout(page, 'program-condition', size);
    const panes = await page.evaluate(() => {
      const bounds = selector => document.querySelector(selector).getBoundingClientRect().toJSON();
      return {list:bounds('.channel-playlist > .panel:first-child'), media:bounds('.channel-playlist .channel-media'),
        properties:bounds('.channel-program .channel-properties'), policy:bounds('.channel-program > .panel:last-child')};
    });
    assert.ok(panes.media.top > panes.list.bottom, 'list overlapped the chosen media');
    if (size.width > 700) {
      assert.ok(panes.properties.left > panes.list.right && Math.abs(panes.properties.top - panes.list.top) < 1,
        'desktop properties must open alongside the playlist');
      assert.ok(panes.policy.top > panes.media.bottom);
    } else {
      assert.ok(panes.properties.top > panes.media.bottom && panes.policy.top > panes.properties.bottom,
        'phone order must be list, media, selected properties, playback policy');
    }
    assert.ok(await rule.evaluate(root => root.scrollWidth <= root.clientWidth + 2), 'condition overflow at ' + size.width);
    assert.ok(await branch('-1-n').locator('[data-field=key]').evaluate(input => input.offsetWidth >= 100));
  }
  await applyChannel(page);
  await page.reload({waitUntil:'domcontentloaded'});
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await nav(page, '#sources button');
  await tab(page, '节目编排').click();
  assert.equal(await branch('-1-n').locator('[data-field=key]').inputValue(), 'web:state');
  await tab(page, '预备与直播').click();
  await set('business', 'visitors', 11);
  let streams = 0;
  const countStream = event => { if (new URL(event.url()).pathname === '/api/preview') streams++; };
  page.on('request', countStream);
  await startChannelPreview(page);
  await page.waitForFunction(() => window.observed.length >= 3, null, {timeout:10000});
  assert.ok(await page.evaluate(() => window.observed.every(frame => frame.color === 'white')), 'missing, negated variable enabled the program');
  await page.locator('.channel-condition-status').filter({hasText:'变量条件未满足'}).waitFor();
  assert.ok(await button(page, '切到预备节目').isDisabled());
  async function motion(since) {
    await page.waitForFunction(since => new Set(window.observed.filter(frame => frame.at >= since && frame.color === 'blue').map(frame => frame.signature)).size >= 6,
      since, {timeout:8500});
  }
  const start = await set('web', 'state', 'open', 3);
  await motion(start);
  await page.waitForFunction(start => window.observed.at(-1)?.at > start + 2700 && window.observed.slice(-3).every(frame => frame.color === 'white'),
    start, {timeout:7000});
  const expired = await page.evaluate(() => performance.now());
  const restart = await set('web', 'state', 'open');
  await motion(restart);
  const revoke = await set('business', 'visitors', 2);
  await page.waitForFunction(revoke => window.observed.filter(frame => frame.at >= revoke && frame.color === 'white').length >= 4,
    revoke, {timeout:6500});
  const frames = await page.evaluate(() => window.observed);
  const phases = frames.filter((frame, i) => i === 0 || frame.color !== frames[i-1].color);
  assert.deepEqual(phases.map(frame => frame.color), ['white','blue','white','blue','white']);
  const gapMS = Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
  const transitions = phases.slice(1).map((frame,i) => Math.round(frame.at - [start,start+3000,restart,revoke][i]));
  assert.ok(gapMS < 1600 && transitions.every(ms => ms > -175 && ms < 1800) && expired < restart);
  assert.equal(streams, 1, 'conditional transitions recreated the live preview');
  const idleMS = await releaseChannelPreview(page, 'lineup');
  page.off('request', countStream);
  await tab(page, '节目编排').click();
  const clone = button(page, '复制为独立频道');
  const dialog = page.getByRole('dialog', {name:'复制为独立频道'});
  await clone.click();
  await dialog.getByLabel('新频道 ID').fill('lineup');
  await button(dialog, '创建草稿').click();
  await dialog.getByRole('alert').filter({hasText:'此 ID 已被使用'}).waitFor();
  await page.keyboard.press('Escape');
  assert.ok(await clone.evaluate(node => document.activeElement === node));
  await clone.click();
  await dialog.getByLabel('新频道 ID').fill('lineup-local');
  await button(dialog, '创建草稿').click();
  assert.equal(await page.locator('#source-name').textContent(), 'lineup-local');
  assert.ok(await page.evaluate(() => {
    const [a,b] = config.sources;
    return !b._key && !b.rtsp_outputs.length && !b.targets.length && !b.recording.directory &&
      b.virtual_source.playlist[0].condition !== a.virtual_source.playlist[0].condition &&
      b.virtual_source.backup_file === a.virtual_source.backup_file;
  }), 'clone reused output metadata or shared mutable settings');
  await branch('-0').locator('[data-field=key]').fill('business:local');
  await tab(page, '频道内容').click();
  await output(page, 'local');
  await applyChannel(page);
  const isolated = await page.evaluate(async () => {
    const [a,b] = (await request('config')).config.sources;
    return a.virtual_source.playlist[0].condition.all[0].key === 'business:visitors' &&
      b.virtual_source.playlist[0].condition.all[0].key === 'business:local' &&
      b.rtsp_outputs[0].password === '$' + '{SB_TEST_CHANNEL_PASSWORD}' &&
      a.rtsp_outputs[0]._stored.includes('password');
  });
  assert.ok(isolated, 'independent channel conditions or credential references were not isolated');
  await button(page, '删除频道').click();
  await button(page.getByRole('dialog', {name:'删除视频源'}), '删除来源').click();
  await applyChannel(page);
  assert.equal(await page.evaluate(async () => (await request('config')).config.sources.length),1);
  console.log(JSON.stringify({phase, frames:frames.length, streams, gapMS, transitions, idleMS, isolated}));
}

async function file_program_filter(page) {
  const template = page.locator('.channel-item-effects select');
  const title = page.locator('[data-program-variable=title]');
  const value = 'STREAMBRIDGE 17';
  async function edit() {
    await nav(page, '#sources button');
    await tab(page, '节目编排').click();
  }
  await edit();
  await template.selectOption('program-protected');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /请填写 title/);
  assert.ok(await title.evaluate(el => el === document.activeElement));
  await title.fill('汉'.repeat(86));
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /256 个 UTF-8 字节/);
  await title.fill(value);
  await template.selectOption('');
  assert.equal(await title.count(), 0);
  await template.selectOption('program-protected');
  assert.equal(await title.inputValue(), '');
  await title.fill(value);
  for (const size of [desktop, phone, {width:320,height:740}]) await layout(page, 'file-program-filter', size);
  await applyChannel(page);
  await page.reload({waitUntil:'domcontentloaded'});
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await edit();
  assert.equal(await template.inputValue(), 'program-protected');
  assert.equal(await title.inputValue(), value);
  await tab(page, '预备与直播').click();
  await page.evaluate(() => { window.checkProgramText = true; });
  await startChannelPreview(page);
  await page.waitForFunction(() => window.observed.length >= 12, null, {timeout:12000});
  const frames = await page.evaluate(() => window.observed);
  const different = new Set(frames.map(frame => frame.signature)).size;
  const gapMS = Math.round(Math.max(...frames.slice(1).map((frame, i) => frame.at - frames[i].at)));
  const minInk = Math.min(...frames.map(frame => frame.ink));
  assert.ok(frames.every(frame => frame.mask), 'program privacy mask missing');
  assert.ok(minInk > 100, 'program label missing: ' + minInk);
  assert.ok(different >= 6 && gapMS < 1200, 'frozen program: ' + JSON.stringify({different, gapMS}));
  const readChannel = async () => (await request('status')).sources.find(source => source.id === 'lineup');
  const before = await page.evaluate(readChannel);
  let reopened = 0;
  const countPreview = event => {
    if (new URL(event.url()).pathname === '/api/preview') reopened++;
  };
  page.on('request', countPreview);
  const switchAt = await page.evaluate(async () => {
    const latest = await request('config');
    const program = latest.config.sources.find(source => source.id === 'lineup').virtual_source.playlist[0];
    program.filter = 'program-revised';
    program.variables.title = 'I';
    const saved = await request('save', undefined, {config:latest.config, revision:latest.revision, check_runtime:true});
    await request('reload', undefined, {revision:saved.revision});
    return performance.now();
  });
  await page.waitForFunction(start => window.observed.filter(frame => frame.at >= start && frame.rightMask).length >= 8,
    switchAt, {timeout:12000});
  const after = await page.evaluate(start => window.observed.filter(frame => frame.at >= start), switchAt);
  const switched = after.slice(after.findIndex(frame => frame.rightMask));
  const postSwitchDifferent = new Set(switched.map(frame => frame.signature)).size;
  const switchMS = Math.round(switched[0].at - switchAt);
  const current = await page.evaluate(readChannel);
  page.off('request', countPreview);
  assert.equal(reopened, 0, 'live preview opened a new HTTP session');
  assert.ok(current.video_frames > before.video_frames && current.pts_90k > before.pts_90k, 'shared input restarted');
  assert.ok(current.virtual_program.encoder_starts > before.virtual_program.encoder_starts, 'old encoder was retained');
  assert.ok(switched.every(frame => frame.rightMask && frame.ink > 0 && frame.ink < minInk), 'stale mask or label after switch');
  assert.ok(postSwitchDifferent >= 5 && switchMS < 2500, 'preview did not continue after the switch');
  await page.evaluate(async original => {
    const latest = await request('config');
    const program = latest.config.sources.find(source => source.id === 'lineup').virtual_source.playlist[0];
    program.filter = 'program-protected';
    program.variables.title = original;
    const saved = await request('save', undefined, {config:latest.config, revision:latest.revision, check_runtime:true});
    await request('reload', undefined, {revision:saved.revision});
  }, value);
  const idleMS = await releaseChannelPreview(page, 'lineup');
  console.log(JSON.stringify({phase, frames:frames.length, different, gapMS, minInk, switchMS, postSwitchDifferent, reopened, idleMS}));
}

async function trial_clock(page) {
  const requests = [];
  page.on('request', event => {
    const url = new URL(event.url());
    if (url.pathname === '/api/preview') requests.push({method:event.method(), pair:url.searchParams.get('compare_id'), trial:url.searchParams.get('trial')});
  });
  await nav(page,'#filters');
  await page.getByText(/草稿与原画对比从片头独立试播/).waitFor();
  await button(page, '原画对比').click();
  await page.waitForFunction(() => ['原画','草稿效果'].every(side =>
    new Set(window.observed.filter(row => row.side === side).map(row => row.signature)).size >= 6));
  const paused = async () => {
    const source = (await request('status')).sources.find(entry => entry.id === 'lineup');
    return source?.state === 'idle' && !source.video_frames && !source.history_frames && !source.virtual_program.encoder_starts &&
      !source.virtual_program.position_ms && !source.virtual_program.rate_limits?.length;
  };
  assert.ok(await page.evaluate(paused), 'comparing a draft advanced the on-air channel');
  for (const size of [desktop, phone]) await layout(page, 'clock-compare', size);
  const rows = await page.evaluate(() => window.observed);
  assert.ok(rows.every(row => row.mask), 'programme-level mask missing in a draft');
  const summarize = (side,color) => {
    const frames = rows.filter(row => row.side === side);
    assert.ok(frames.length >= 6 && frames.every(row => row.color === color), side + ' preview did not sustain ' + color);
    const gap = Math.round(Math.max(...frames.slice(1).map((row,i) => row.at - frames[i].at)));
    assert.ok(gap < 1500, 'comparison stalled: ' + gap + 'ms');
    return {frames:frames.length,gap};
  };
  const original = summarize('原画','blue'), effect = summarize('草稿效果','green');
  assert.ok(requests.length === 2 && requests[0].pair && requests[0].pair === requests[1].pair);
  assert.equal(requests.find(entry => entry.method === 'GET').trial, '1');
  await button(page,'关闭对照').click();
  await poll(page,async () => {
    const status = await request('status');
    return !status.preview_decoders.active && !status.filter_limit.active;
  });
  assert.ok(await page.evaluate(paused));
  await nav(page, '#sources button');
  await tab(page, '节目编排').click();
  const progress = field(page, 'persist_progress');
  assert.equal(await progress.isChecked(), false);
  await progress.check();
  await field(page, 'clock').selectOption('shared');
  assert.ok(await progress.isHidden());
  await field(page, 'clock').selectOption('advance');
  assert.ok(await progress.isVisible() && !await progress.isChecked());
  await page.getByText(/包含关机时间/).waitFor();
  await field(page, 'clock').selectOption('resume');
  await progress.focus();
  await progress.press('Space');
  assert.ok(await progress.isChecked());
  for (const size of [desktop, phone]) await layout(page, 'clock-progress', size);
  await tab(page, '检查与应用').click();
  await action(page, '保存并应用').click();
  await expectStatus(page, /已保存并应用配置/);
  await page.reload();
  await page.locator('#code').fill(loginCode);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
  await nav(page, '#sources button');
  assert.equal(await field(page, 'idle_timeout_seconds').count(), 0);
  await tab(page, '节目编排').click();
  assert.ok(await progress.isChecked());
  assert.ok(await page.evaluate(paused));
  await poll(page, async () => {
    const program = (await request('virtual-program/status?source=lineup')).virtual_program;
    return program?.progress_checkpoint === 'ready' && !program.progress_restored;
  });
  await tab(page, '预备与直播').click();
  await page.getByText(/查看已应用画面会启动正式频道/).waitFor();
  await page.getByText(/重启续播已启用/).waitFor();
  await startChannelPreview(page);
  await page.waitForFunction(() => new Set(window.observed.filter(row => !row.side && row.mask && row.color === 'blue').map(row => row.signature)).size >= 5);
  await poll(page,async () => {
    const source = (await request('status')).sources.find(entry => entry.id === 'lineup');
    return source?.history_frames > 0 && source.virtual_program.encoder_starts === 1 && source.virtual_program.rate_limits?.[0]?.starts === 1;
  });
  const idleMS = await releaseChannelPreview(page,'lineup');
  console.log(JSON.stringify({phase, original, effect, idleMS, formalStarts:1, draftStartsOnFormalChannel:0}));
}

async function rate(page) {
  await nav(page, '#sources button');
  await tab(page, '预备与直播').click();
  let previewRequests = 0;
  const count = event => {
    if (new URL(event.url()).pathname === '/api/preview') previewRequests++;
  };
  page.on('request', count);
  await startChannelPreview(page);
  const readStarted = async () => {
    const program = (await request('status')).sources.find(source => source.id === 'lineup')?.virtual_program;
    return program?.rate_limits?.[0]?.starts === 1 && program.item_index === 1 && program;
  };
  const running = await poll(page, readStarted);
  assert.equal(running.eligible_items, 0);
  assert.equal(running.rate_limits[0].limit, 1);
  const frequency = page.locator('.channel-rate-status');
  await frequency.filter({hasText:/已播 1 \/ 1 次.*额度恢复/}).waitFor();
  assert.ok(await button(page, '切到预备节目').isDisabled());
  assert.ok(await button(page, '插播一次').isDisabled());
  await layout(page, 'rate-active', phone);
  await poll(page, async () => {
    const entry = (await request('status')).sources.find(source => source.id === 'lineup');
    return entry?.virtual_program?.auto_backup && !entry.virtual_program.encoder_pid;
  });
  await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'green').length >= 5);
  await page.locator('.channel-progress').filter({hasText:'自动备用图'}).waitFor();
  await layout(page, 'rate-standby', desktop);
  await page.waitForFunction(() => {
    const backup = window.observed.findIndex(frame => frame.color === 'green');
    return backup >= 0 && window.observed.slice(backup).filter(frame => frame.color === 'blue').length >= 4;
  }, null, {timeout:12000});
  const resumed = await poll(page, readStarted);
  assert.ok(Date.parse(resumed.rate_limits[0].next_available_at) > Date.parse(running.rate_limits[0].next_available_at));
  const frames = await page.evaluate(() => window.observed);
  const backup = frames.findIndex(frame => frame.color === 'green');
  const recovery = frames.findIndex((frame, index) => index > backup && frame.color === 'blue');
  assert.ok(backup >= 4 && recovery - backup >= 5);
  assert.ok(frames.slice(0,backup).every(frame => frame.color === 'blue'));
  assert.ok(frames.slice(backup,recovery).every(frame => frame.color === 'green'));
  assert.ok(frames.slice(recovery).every(frame => frame.color === 'blue'));
  assert.ok(new Set(frames.slice(0,backup).map(frame => frame.signature)).size >= 4);
  assert.ok(new Set(frames.slice(recovery).map(frame => frame.signature)).size >= 3);
  const gapMS = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at - frames[i].at)));
  assert.ok(gapMS < 1500, 'preview stalled between rate-limited programme and backup: ' + gapMS);
  assert.equal(previewRequests, 1, 'rate limit changed the formal preview connection');
  const idleMS = await releaseChannelPreview(page, 'lineup');
  page.off('request', count);
  console.log(JSON.stringify({phase, frames:frames.length, backupFrames:recovery-backup, gapMS, idleMS, previewRequests}));
}

async function rate_navigation(page) {
  await nav(page, '#sources button');
  await tab(page, '预备与直播').click();
  let previewRequests = 0;
  const count = event => {
    if (new URL(event.url()).pathname === '/api/preview') previewRequests++;
  };
  page.on('request', count);
  await startChannelPreview(page);
  const frequency = page.locator('.channel-rate-status');
  await frequency.filter({hasText:/已播 1.*1 次.*额度恢复/}).waitFor();
  await page.waitForFunction(() => new Set(window.observed.filter(frame => frame.color === 'blue').map(frame => frame.signature)).size >= 4);
  assert.ok(await button(page, '切到预备节目').isDisabled());
  await layout(page, 'rate-navigation', phone);
  async function transport(label, action) {
    const [response] = await Promise.all([
      page.waitForResponse(response => new URL(response.url()).pathname === '/api/virtual-program'),
      button(page, label).click(),
    ]);
    assert.equal(response.request().postDataJSON().action, action);
    assert.equal(response.status(), 200);
    const status = await response.json();
    assert.equal(status.item_index, 2);
    assert.equal(status.item_position_ms || 0, 0);
  }
  await transport('下一条', 'next');
  await page.waitForFunction(() => new Set(window.observed.filter(frame => frame.color === 'white').map(frame => frame.signature)).size >= 4);
  const before = await poll(page, async () => {
    const program = (await request('status')).sources.find(source => source.id === 'lineup')?.virtual_program;
    return program?.item_index === 2 && !program.pending && program;
  });
  assert.equal(before.eligible_items, 1);
  await transport('从头播放', 'restart');
  const after = await poll(page, async starts => {
    const program = (await request('status')).sources.find(source => source.id === 'lineup')?.virtual_program;
    return program?.item_index === 2 && !program.pending && program.encoder_starts > starts && program;
  }, before.encoder_starts);
  assert.equal(after.rate_limits[0].starts, 1);
  const frames = await page.evaluate(() => window.observed);
  const cut = frames.findIndex(frame => frame.color === 'white');
  assert.ok(cut >= 4 && frames.slice(cut).every(frame => frame.color === 'white'));
  const gapMS = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at - frames[i].at)));
  assert.ok(gapMS < 1500, 'navigation stalled the programme: ' + gapMS);
  assert.equal(previewRequests, 1, 'navigation replaced the formal preview connection');
  const idleMS = await releaseChannelPreview(page, 'lineup');
  page.off('request', count);
  console.log(JSON.stringify({phase, frames:frames.length, gapMS, idleMS, previewRequests, restrictedEntrySkipped:true}));
}

async function signals(page) {
  const results = [];
  for (const kind of ['solid', 'bars', 'test']) {
    await create(page, kind === 'bars' ? 'test' : kind);
    const name = 'signal-' + kind;
    await parameters(page, name);
    await field(page, 'signal').selectOption(kind);
    const codec = kind === 'test' ? 'h265' : 'h264';
    assert.equal(await field(page, 'video_codec').inputValue(), 'h264');
    if (codec === 'h265') {
      await field(page,'video_codec').selectOption(codec);
      await page.locator('.channel-content small').filter({hasText:'libx265'}).waitFor();
      await page.locator('.channel-cost').filter({hasText:'H.265'}).waitFor();
      await field(page, 'width').fill('321');
      await page.locator('.channel-cost.danger').filter({hasText:'偶数'}).waitFor();
      await field(page, 'width').fill('3840');
      await field(page, 'height').fill('2160');
      await field(page, 'fps').fill('16');
      await page.locator('.channel-cost.danger').filter({hasText:'像素率'}).waitFor();
      await field(page, 'fps').fill('15');
      await page.locator('.channel-cost:not(.danger)').waitFor();
      await field(page, 'fps').fill('10');
      await parameters(page, name);
    }
    if (kind === 'solid') {
      const background = field(page, 'background');
      await background.fill('#bad');
      await tab(page, '检查与应用').click();
      await action(page, '试运行').click();
      await expectStatus(page, /六位十六进制/);
      assert.equal(await background.getAttribute('aria-invalid'), 'true');
      await background.fill('');
      assert.equal(await background.getAttribute('aria-invalid'), 'false');
      await page.getByLabel('选择画布颜色').fill('#a91d44');
      assert.equal(await background.inputValue(), '#a91d44');
    } else assert.equal(await field(page, 'background').isVisible(), false);
    for (const size of [desktop, phone, {width:320,height:740}]) await layout(page,'signal-' + kind,size);
    await page.setViewportSize(desktop);
    await field(page, 'audio').selectOption('g711u');
    await output(page, name);
    await applyChannel(page);
    await tab(page, '频道内容').click();
    assert.equal(await field(page,'signal').inputValue(), kind);
    assert.equal(await field(page,'video_codec').inputValue(), codec);
    const opened = await startChannelPreview(page);
    await page.waitForFunction(() => window.observed.length >= 16);
    const frames = await page.evaluate(() => window.observed);
    const distinct = new Set(frames.map(frame => frame.signature)).size;
    if (kind === 'solid') assert.ok(frames.every(frame => frame.swatches.every(([r,g,b]) =>
      Math.abs(r - 169) <= 12 && Math.abs(g - 29) <= 12 && Math.abs(b - 68) <= 12)), 'solid color did not survive encoding');
    if (kind === 'bars') assert.ok(frames.every(frame => new Set(frame.swatches.map(rgb => rgb.map(value => value > 100 ? 1 : 0).join(''))).size === 7), 'missing SMPTE bars');
    if (kind === 'test') assert.ok(distinct >= 8, 'test signal stopped advancing');
    else assert.equal(distinct, 1);
    const actual = await page.evaluate(async name => {
      const source = (await request('status')).sources.find(item => item.id === name);
      const state = source.virtual_program;
      return {codec:state.video_codec, output:source.video_codec, profile:source.profile_idc, depth:source.bit_depth,
        encoder:Boolean(state.encoder_pid), starts:state.encoder_starts, summary:virtualStatusDetails(state)[1]};
    }, name);
    assert.equal(actual.codec, codec);
    assert.equal(actual.output, codec.toUpperCase());
    assert.equal(actual.summary, codec === 'h265' ? 'H.265 编码' : 'H.264 编码');
    if (codec === 'h265') {
      assert.equal(actual.profile, 1);
      assert.equal(actual.depth, 8);
    }
    assert.equal(actual.encoder, kind === 'test');
    assert.equal(actual.starts, 1);
    const idleMS = await releaseChannelPreview(page, name);
    results.push({kind, actual, frames:frames.length, distinct, idleMS, firstMS:Math.round(frames[0].at-opened),
      longestGapMS:Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at-frames[i].at)))});
  }
  console.log(JSON.stringify({phase, results, viewport:[320,390,1366]}));
}

async function mixed(page) {
  await create(page, 'playlist');
  await tab(page, '频道内容').click();
  await parameters(page, 'program');
  await field(page, 'audio').selectOption('g711u');
  await output(page, 'program');
  await field(page, 'filter').selectOption('program-graphics');
  await button(page, '新增拉流路径').click();
  await field(page, 'path').fill('/program-alt');
  await field(page, 'filter').selectOption('program-graphics');
  await field(page, 'username').fill('$' + '{SB_TEST_CHANNEL_USER}');
  await field(page, 'password').fill('$' + '{SB_TEST_CHANNEL_PASSWORD}');
  await tab(page, '节目编排').click();
  async function selectFile(name) {
    await picker(page).selectOption(name);
    await button(page, '选用素材').click();
    await page.locator('.channel-placed').filter({hasText:name}).waitFor();
  }
  await selectFile(path.basename(video));
  await field(page, 'duration_ms').fill('2500');
  await button(page, '添加直播节目').click();
  await field(page, 'source').selectOption('camera');
  await field(page, 'duration_ms').fill('3200');
  await tab(page, '检查与应用').click();
  await action(page, '试运行').click();
  await expectStatus(page, /常驻遮罩/);
  assert.ok(await field(page, 'filter').evaluate(node => node === document.activeElement));
  await field(page, 'filter').selectOption('protected');
  await button(page, '添加节目').click();
  await page.getByLabel('频道素材类型').selectOption('image');
  await selectFile(path.basename(image));
  await field(page, 'duration_ms').fill('3000');
  await field(page, 'end_action').selectOption('source');
  await field(page, 'end_source').selectOption('camera');
  await field(page, 'end_filter').selectOption('protected');
  for (const size of [desktop, phone, {width:320,height:740}]) await layout(page,'mixed-edit',size);
  await page.setViewportSize(desktop);
  await nav(page, '#sources button:first-child');
  await button(page,'删除摄像机').click();
  await expectStatus(page, /更换频道.*直播节目来源/);
  const enabled = page.locator('[data-source-enabled]');
  await enabled.click();
  await expectStatus(page, /更换频道.*直播节目来源/);
  assert.equal(await enabled.isChecked(), true);
  await field(page, 'id').fill('studio');
  await nav(page, '#filters');
  const menu = page.locator('.filter-template-menu');
  await menu.locator('summary').click();
  await button(menu, '删除模板').click();
  await expectStatus(page, /先更换使用此模板/);
  await menu.locator('summary').click();
  await button(menu, '修改 ID').click();
  const rename = page.getByRole('dialog');
  await rename.getByLabel('模板 ID').fill('live-mask');
  await rename.locator('button[type=submit]').click();
  await rename.waitFor({state:'hidden'});
  await nav(page, '#sources button:last-child');
  await applyChannel(page);
  await tab(page, '预备与直播').click();
  const urls = [];
  const cues = [];
  page.on('request', req => {
    if (new URL(req.url()).pathname === '/api/preview') urls.push(req);
    if (new URL(req.url()).pathname === '/api/virtual-program-preview') cues.push(req);
  });
  await page.getByLabel('预备节目').selectOption('1');
  await page.locator('.channel-live-cue').filter({hasText:'直播 · studio'}).waitFor();
  await poll(page, async () => (await request('status')).sources.some(source => source.id === 'program'));
  assert.equal(cues.length, 0, 'selection must not start the camera');
  const checked = await page.evaluate(async () => {
    const check = async (source, item_index, rev = revision, extra = {}) => {
      const reply = await fetch('/api/virtual-program-preview', {method:'POST',
        headers:{Authorization:'Bearer '+editCode, 'Content-Type':'application/json', 'X-Config-Revision':rev},
        body:JSON.stringify({source,item_index,...extra})});
      await reply.body?.cancel();
      return reply.status;
    };
    const results = [await check('program',2, 'stale'), await check('program', 2, revision, {filter:''}),
      await check('program', 1), await check('studio', 2), await check('program', 8)];
    const live = await request('status');
    return {results, active:live.preview_decoders.active, starts:live.sources.find(s => s.id === 'program')?.virtual_program?.encoder_starts || 0};
  });
  assert.deepEqual(checked, {results:[409,400,422,422,422],active:0,starts:0});
  const cueStart = await page.evaluate(() => performance.now());
  await button(page, '打开预备画面').click();
  await page.waitForFunction(() => window.cueFrames.length >= 6, null, {timeout:9000});
  const inputOnly = await page.evaluate(async () => {
    const live = await request('status');
    return {active:live.preview_decoders.active, viewers:live.preview_decoders.viewers,
      starts:live.sources.find(s => s.id === 'program').virtual_program?.encoder_starts || 0};
  });
  assert.deepEqual(inputOnly,{active:1,viewers:1,starts:0});
  const opened = await startChannelPreview(page);
  await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'blue').length >= 5);
  const limit = await page.evaluate(async () => {
    const reply = await fetch('/api/preview?source=signal-bars&format=mjpeg', {headers:{Authorization:'Bearer '+editCode}});
    await reply.body?.cancel();
    return reply.status;
  });
  assert.equal(limit,429);
  await layout(page,'mixed-live',phone);
  await layout(page,'mixed-live',desktop);
  await page.waitForFunction(() => window.observed.filter(frame => frame.color === 'white').length >= 6);
  const cueTiming = page.locator('.channel-cue-timing');
  await cueTiming.getByText('查看收帧与解码耗时').waitFor();
  assert.equal(await cueTiming.locator('details').getAttribute('open'), null);
  await cueTiming.getByText('查看收帧与解码耗时').click();
  await cueTiming.locator('details[open] .description').filter({hasText:'解码绘制'}).waitFor();
  await cueTiming.getByText('查看收帧与解码耗时').click();
  const cue = await page.evaluate(() => window.cueFrames);
  assert.ok(cue.length >= 12 && cue.every(frame => frame.color === 'white' && frame.mask));
  const cueDistinct = new Set(cue.map(frame => frame.signature)).size;
  assert.ok(cueDistinct >= 6);
  const cueGap = Math.round(Math.max(...cue.slice(1).map((frame,i) => frame.at-cue[i].at)));
  assert.ok(cueGap < 2500);
  await page.getByLabel('预备节目').selectOption('2');
  await poll(page, async () => {
    const slots = (await request('status')).preview_decoders;
    return slots.active === 1 && slots.viewers === 1;
  });
  assert.equal(cues.length,6, 'preview requests must be explicit');
  assert.deepEqual(cues[5].postDataJSON(),{source:'program',item_index:2});
  await page.waitForFunction(() => {
    const frames = window.observed;
    const poster = frames.findIndex(frame => frame.color === 'green');
    return poster > 0 && frames.slice(poster).filter(frame => frame.color === 'white' && frame.mask).length >= 12;
  }, null, {timeout:14000});
  await poll(page, async () => (await request('status')).sources.find(source => source.id === 'program')?.virtual_program?.live_source === 'studio');
  await page.locator('.channel-progress').filter({hasText:'片尾直播 · studio'}).waitFor({timeout:6000});
  assert.ok(await button(page, '暂停').isDisabled());
  await page.getByLabel('预备节目').selectOption('1');
  await button(page, '打开预备画面').click();
  await page.waitForFunction(count => window.cueFrames.length >= count + 4, cue.length);
  await layout(page,'mixed-ending',{width:320,height:740});
  const close = button(page, '关闭预备画面');
  await close.focus();
  await close.press('Enter');
  assert.equal(await page.locator('.channel-live-cue canvas').isVisible(),false);
  await page.waitForFunction(count => window.observed.length > count + 4, await page.evaluate(() => window.observed.length));
  const frames = await page.evaluate(() => window.observed);
  const phases = frames.map(frame => frame.color).filter((color, index, all) => index === 0 || color !== all[index - 1]);
  const switches = frames.flatMap((frame, index) => {
    const previous = frames[index - 1];
    if (previous?.color === frame.color) return [];
    const transition = {index, color:frame.color, atMS:Math.round(frame.at - opened),
      gapMS:previous ? Math.round(frame.at - previous.at) : 0};
    if (frame.color === 'other') Object.assign(transition, {mask:frame.mask, swatches:frame.swatches, signature:frame.signature});
    return [transition];
  });
  assert.deepEqual(phases, ['blue','white','green','white'], JSON.stringify(switches));
  const camera = frames.filter(frame => frame.color === 'white');
  const distinct = new Set(camera.map(frame => frame.signature)).size;
  assert.ok(camera.length >= 20 && distinct >= 9 && camera.every(frame => frame.mask));
  assert.equal(urls.filter(req => new URL(req.url()).searchParams.get('source') === 'program').length,1);
  const gap = Math.round(Math.max(...frames.slice(1).map((frame,i) => frame.at-frames[i].at)));
  assert.ok(gap < 3000);
  const idleMS = await releaseChannelPreview(page, 'program');
  const effects = await checkChannelGraphics(page, path.basename(video));
  const schedule = await checkScheduleMonitor(page);
  console.log(JSON.stringify({phase, phases, frames:frames.length, camera:camera.length, distinct, gap, idleMS,
    firstMS:Math.round(frames[0].at-opened), protected:true, retainedReader:true, referencesRenamed:true,
    cue:{frames:cue.length, distinct:cueDistinct, gap:cueGap, firstMS:Math.round(cue[0].at-cueStart)}, effects, schedule}));
}

async function checkChannelGraphics(page, clip) {
  const tracks = page.locator('.channel-effect-tracks');
  const branch = tracks.locator('details');
  const summary = branch.locator('summary');
  const requests = [];
  const rulePath = url => new URL(url).pathname === '/api/appearance';
  page.on('request', req => { if (rulePath(req.url())) requests.push(req.url()); });
  assert.equal(await branch.count(), 1, 'both paths must share their programmed branch');
  for (const label of ['program-graphics', '/program', '/program-alt']) assert.ok((await summary.textContent()).includes(label));
  assert.equal(await branch.getAttribute('open'), null);
  const [response] = await Promise.all([page.waitForResponse(response => rulePath(response.url())), summary.click()]);
  assert.equal(response.status(), 200);
  const state = await response.json();
  assert.equal(state.current.appearances.find(rule => rule.id === 'manual-video')?.state, 'waiting');
  const requestURL = new URL(requests[0]);
  assert.equal(requestURL.searchParams.get('source'), 'program');
  assert.equal(requestURL.searchParams.get('filter'), 'program-graphics');
  assert.equal(requests.length, 1);
  for (const label of ['视频插播', '图片叠加', '字幕与数据', '滤镜效果', '场景切换']) {
    await tracks.getByText(label, {exact:true}).waitFor();
  }
  await tracks.getByText('手动 · manual-video · 等待触发').waitFor();
  await layout(page, 'program-output-tracks', {width:320,height:740});
  await layout(page, 'program-output-tracks', desktop);
  await summary.press('Enter');
  assert.equal(await branch.getAttribute('open'), null);
  // Longer than a rule refresh period. A closed disclosure has no reader.
  const closed = requests.length;
  await page.waitForTimeout(4200);
  assert.equal(requests.length, closed);
  await summary.press('Enter');
  await button(tracks, clip).click();
  await page.locator('.filter-layer-dock .layer-list').getByRole('button', {name:/全屏视频插播/}).first().waitFor();
  await nav(page, '#sources button:last-child');
  await tab(page, '预备与直播').click();
  await summary.press('Enter');
  await button(tracks, '今日节目已结束').click();
  assert.equal(await page.locator('#director-source option:checked').textContent(), 'program');
  assert.equal(await page.locator('#director-filter option:checked').textContent(), 'program-graphics');
  assert.equal(await page.locator('#director-scene-name').inputValue(), '今日节目已结束');
  assert.equal(await button(page.locator('.director-inspector-tabs'), '场景属性').getAttribute('aria-pressed'), 'true');
  return {sharedPaths:2, tracks:5, collapsedStopsPolling:true, ruleState:'waiting', linkedVideo:true, linkedScene:true};
}

async function checkScheduleMonitor(page) {
  const at = path => response => new URL(response.url()).pathname === path;
  const requests = [];
  const observe = request => {
    const route = new URL(request.url()).pathname;
    if (route === '/api/appearance' || route === '/api/appearance/simulate' || route === '/api/appearance/compare') requests.push([request.method(), route]);
  };
  page.on('request', observe);
  await nav(page, '#schedule-monitor');
  const entry = id => page.locator('.schedule-rows button[data-rule=' + id + ']');
  const detail = page.getByRole('complementary', {name:'规则详情'});
  const dialog = page.locator('.schedule-simulation');
  const state = dialog.locator('.schedule-simulation-result');
  const simulationButton = button(page, '模拟时间');
  await page.getByLabel('来源 / 频道').selectOption('program');
  await entry('manual-video').locator('.schedule-badge').filter({hasText:'等待手动执行'}).waitFor();
  assert.equal(await page.locator('.schedule-rows [data-rule]').count(), 6, 'same branch on two outputs must list each rule once');
  await entry('closing-event').click();
  const outputs = await detail.textContent();
  assert.ok(outputs.includes('/program，') && outputs.includes('/program-alt'));
  async function operate(action, label) {
    const control = detail.locator('[data-schedule-action=' + action + ']');
    await control.click();
    const [response] = await Promise.all([page.waitForResponse(response => at('/api/appearance')(response) && response.request().method() === 'POST'),
      button(page.locator('dialog.action-dialog'), label).click()]);
    assert.equal(response.status(), 200, action + ' command failed');
    return (await response.json()).current;
  }
  const started = await operate('trigger', '立即执行');
  assert.equal(started.appearances.find(rule => rule.id === 'closing-event').today_runs, 1);
  const history = started.appearances.find(rule => rule.id === 'closing-event').history;
  assert.equal(history.checkpoint, 'ready');
  assert.deepEqual(history.events.map(event => event.action), ['appearance_trigger']);
  await detail.getByText('历史留存', {exact:true}).waitFor();
  await detail.getByText('已启用', {exact:true}).waitFor();
  await entry('closing-event').locator('.schedule-count').filter({hasText:'1'}).waitFor();
  await operate('cancel', '结束当前出现');
  await detail.locator('.schedule-history').getByText(/结束当前出现/).waitFor();
  await entry('weekday-clock').click();
  await operate('skip_next', '跳过下一次');
  assert.match(await detail.textContent(), /下一次符合条件时跳过/);
  await operate('undo_skip', '撤销跳过');
  await operate('pause', '暂停调度');
  await entry('weekday-clock').locator('.schedule-badge').filter({hasText:'已暂停'}).waitFor();
  await operate('resume', '恢复调度');
  await detail.locator('.schedule-history').getByText(/恢复调度/).waitFor();
  const beforeSimulation = requests.filter(([method, route]) => method === 'POST' && route === '/api/appearance').length;
  await simulationButton.click();
  await dialog.getByLabel('起点（含时区）').fill('2026-12-27T23:59:30+08:00');
  const [before] = await Promise.all([page.waitForResponse(at('/api/appearance/simulate')), button(dialog, '计算').click()]);
  const outside = await before.json();
  assert.equal(outside.in_window, false);
  assert.equal(new Date(outside.next[0]).getTime(), Date.parse('2026-12-28T09:00:00+08:00'));
  await state.getByText(/时段外/).waitFor();
  await dialog.getByLabel('单步时长').selectOption('86400');
  const [after] = await Promise.all([page.waitForResponse(at('/api/appearance/simulate')), button(dialog, '单步').click()]);
  assert.equal((await after.json()).evaluated_at, '2026-12-28T15:59:30Z');
  await dialog.getByLabel('时钟倍率').selectOption('60');
  const [playing] = await Promise.all([page.waitForResponse(at('/api/appearance/simulate')), button(dialog, '播放时钟').click()]);
  assert.equal((await playing.json()).evaluated_at, '2026-12-28T15:59:30Z');
  const advanced = await page.waitForResponse(at('/api/appearance/simulate'));
  assert.equal((await advanced.json()).evaluated_at, '2026-12-28T16:00:30Z');
  await button(dialog, '暂停时钟').click();
  const paused = requests.filter(([, route]) => route === '/api/appearance/simulate').length;
  await page.waitForTimeout(1300);
  assert.equal(requests.filter(([, route]) => route === '/api/appearance/simulate').length, paused, 'paused simulated clock must stop ticking');
  const [reset] = await Promise.all([page.waitForResponse(at('/api/appearance/simulate')), button(dialog, '回到起点').click()]);
  assert.equal((await reset.json()).evaluated_at, '2026-12-27T15:59:30Z');
  await layout(page, 'schedule-clock', {width:320,height:740});
  await page.keyboard.press('Escape');
  await dialog.waitFor({state:'detached'});
  assert.ok(await simulationButton.evaluate(node => node === document.activeElement), 'simulator should return focus');
  const back = button(detail, '返回规则列表');
  if (await back.isVisible()) await back.click();
  await entry('sensor-notice').click();
  await simulationButton.click();
  await dialog.getByLabel('模拟变量 JSON').fill('9007199254740993');
  await button(dialog, '计算').click();
  await state.getByText(/变量条件成立/).waitFor();
  await button(dialog, '关闭').click();
  await back.click();
  assert.ok(await entry('sensor-notice').evaluate(node => node === document.activeElement));
  await entry('live-sharpen').click();
  await simulationButton.click();
  await dialog.getByLabel('有效直播起点（秒）').fill('3599');
  await button(dialog, '计算').click();
  await state.getByText(/等待达到阈值/).waitFor();
  await dialog.getByLabel('单步时长').selectOption('1');
  await button(dialog, '单步').click();
  await state.getByText(/已满足触发阈值/).waitFor();
  await button(dialog, '关闭').click();
  const compareButton = button(detail, '比较同模板规则');
  const compare = page.getByRole('dialog', {name:'比较同模板规则'});
  await compareButton.click();
  await compare.getByLabel('模拟时间（含时区）').fill('2026-12-27T09:00:00+08:00');
  await compare.getByText('添加模拟信号与变量', {exact:true}).click();
  await compare.getByLabel('事件 · closing', {exact:true}).check();
  await compare.getByLabel('事件 · notice', {exact:true}).check();
  await compare.getByLabel('business:threshold（JSON）').fill('9007199254740993');
  await compare.getByLabel('直播秒数').fill('3600');
  const [sampleBefore] = await Promise.all([page.waitForResponse(at('/api/appearance/compare')), button(compare, '计算').click()]);
  assert.equal(sampleBefore.status(), 200);
  const beforeAll = await sampleBefore.json();
  assert.equal(beforeAll.winner, 'notice');
  assert.equal(beforeAll.rules.find(rule => rule.id === 'closing-event').blocked_by, 'notice');
  assert.equal(beforeAll.rules.find(rule => rule.id === 'weekday-clock').state, 'outside_window');
  await compare.locator('[data-compared-rule=closing-event]').getByText(/主场景竞争落选/).waitFor();
  await compare.locator('[data-compared-rule=sensor-notice]').getByText('画面候选', {exact:true}).waitFor();
  await compare.locator('[data-compared-rule=live-sharpen]').getByText('画面候选', {exact:true}).waitFor();
  await compare.getByLabel('手动触发 · manual-video').check();
  await compare.getByText('添加模拟信号与变量', {exact:true}).click();
  await compare.getByLabel('单步时长').selectOption('86400');
  const [sampleAfter] = await Promise.all([page.waitForResponse(at('/api/appearance/compare')), button(compare, '下一步').click()]);
  assert.equal((await sampleAfter.json()).evaluated_at, '2026-12-28T01:00:00Z');
  await compare.locator('[data-compared-rule=weekday-clock]').getByText('画面候选', {exact:true}).waitFor();
  await compare.locator('[data-compared-rule=sensor-notice]').getByText('被后续全屏素材覆盖 · manual-video', {exact:true}).waitFor();
  for (const size of [desktop, phone]) await layout(page, 'schedule-comparison', size);
  await page.keyboard.press('Escape');
  await compare.waitFor({state:'detached'});
  assert.ok(await compareButton.evaluate(node => node === document.activeElement), 'comparison should return focus');
  const live = await page.evaluate(async () => request('appearance?source=program&filter=program-graphics'));
  assert.equal(live.current.appearances.find(rule => rule.id === 'notice-event').today_runs, 0);
  assert.equal(live.current.appearances.find(rule => rule.id === 'manual-video').today_runs, 0);
  assert.equal(requests.filter(([method, route]) => method === 'POST' && route === '/api/appearance').length, beforeSimulation,
    'simulation must never issue a live rule command');
  await back.click();
  await entry('weekday-clock').click();
  assert.equal(await entry('weekday-clock').locator('.schedule-count').textContent(), '0');
  for (const size of [{width:320,height:740}, phone, desktop]) await layout(page, 'schedule-monitor', size);
  await page.locator('#theme').click();
  for (const size of [desktop, phone]) await layout(page, 'schedule-monitor-alt', size);
  await page.locator('#theme').click();
  await layout(page, 'schedule-monitor', desktop);
  await page.getByLabel('搜索规则').fill('weekday-clock');
  assert.equal(await page.locator('.schedule-rows [data-rule]').count(), 1);
  await page.getByLabel('搜索规则').fill('');
  await entry('live-sharpen').click();
  await button(detail, '编辑规则').click();
  const leftMonitor = requests.filter(([method, route]) => method === 'GET' && route === '/api/appearance').length;
  const editor = page.locator('.appearance-editor[open]').filter({has:page.locator('[data-field=restart]')});
  const restart = editor.locator('[data-field=restart]');
  const continuity = editor.locator('[data-field=continuity]');
  const retention = editor.getByRole('switch', {name:'重启后保留执行记录'});
  assert.equal(await retention.isChecked(), false);
  await retention.check();
  await restart.selectOption('resume');
  await continuity.selectOption('continuous');
  assert.ok(await restart.isDisabled());
  await continuity.selectOption('cumulative');
  assert.equal(await restart.inputValue(), 'reset');
  await restart.selectOption('resume');
  await nav(page, '#sources button:last-child');
  await applyChannel(page);
  await page.waitForTimeout(4000);
  assert.equal(requests.filter(([method, route]) => method === 'GET' && route === '/api/appearance').length, leftMonitor,
    'leaving the monitor must stop rule polling');
  page.off('request', observe);
  return {rules:6, sharedPaths:2, controls:6, verifiedSamples:['calendar', 'strict JSON integer', 'live duration'], comparison:'two competing scenes, simultaneous layers, and full-frame coverage',
    restartForm:true, playbackClock:true, simulationIsolated:true, leavesWithoutPolling:true};
}

(async () => {
  const browser = await chromium.launch({headless:true, ...(executablePath ? {executablePath} : {})});
  try {
    const page = await browser.newPage({viewport:desktop, reducedMotion:'reduce', hasTouch:true});
    const errors = [];
    page.on('pageerror', e => errors.push(e.message));
    page.setDefaultTimeout(6000);
    await page.addInitScript(instrumentFrames);
    await page.goto(address, {waitUntil:'domcontentloaded'});
    await page.locator('#code').fill(loginCode);
    await button(page,'登录').click();
    await page.locator('#workspace').waitFor();
    try {
      await {authoring, runtime, clip, rate, rate_navigation, file_program_filter, program_condition, trial_clock, wizard, batch_rtsp, wizard_outputs, wizard_restart_before, wizard_restart_after, copy_audio, signals, mixed, lease}[phase](page);
    } catch (err) {
      const state = await page.evaluate(() => Array.from(document.querySelectorAll('#page h1, #notice, .channel-media [role=status], .channel-wizard [role=status], .channel-batch [role=status], #video-preview .description'))
        .map(node => node.textContent.slice(0, 160)));
      throw new Error(err.stack + '\n' + JSON.stringify({errors, state}));
    }
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
  }
})().catch(error => {
  console.error(error.message.split(loginCode).join('[redacted]'));
  process.exitCode = 1;
});
