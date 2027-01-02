'use strict';

// The editor-smoke harness supplies an authenticated loopback gateway. Only
// status samples and the matching draft are synthetic. Never start a stream.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');

function sample() {
  const result = {running: true, health_score: 75, uptime_seconds: 300, alerts: []};
  result.sources = Array.from({length: 256}, (_, i) => {
    const suffix = String(i).padStart(3, '0');
    const id = 'camera-' + suffix;
    const active = i % 4 !== 1;
    const issue = i % 7 === 6;
    const sessions = i % 4 === 0 ? 1 : 0;
    const targets = ['main-', 'reserve-'].map((name, j) => ({
      id: name + suffix, device_id: '3402000000132000' + j + suffix,
      state: !j && issue ? 'retrying' : 'registered', expires_in: 580,
      sessions: j ? 0 : sessions, playback_revision: i * 2 + j + 1
    }));
    if (issue) result.alerts.push({source: id, target: targets[0].id, reason: 'registration_retry'});
    return {id, state: active ? 'streaming' : 'idle', video_codec: 'H264', fps: active ? 25 : 0,
      kbps: active ? 2048 : 0, last_frame_seconds: active ? 0 : -1, connected_seconds: 90,
      retries: 0, lost_packets: 0, overflows: 0, sessions, targets};
  });
  result.sources[0].targets[1].id = '门口';
  result.sources[0].targets[1].signaling = {
    registrations: 2, keepalives: 3, last_keepalive_unix: 1700000000,
    catalog_queries: 2, catalog_responses: 1, catalog_failures: 1
  };
  result.sources[0].targets[0].invites = 1;
  result.sources[0].targets[0].accepted_invites = 1;
  result.sources[0].targets[0].confirmed_calls = 1;
  return result;
}

async function checkTCPReading(page, selected, layout) {
  const panel = selected.locator('.tcp-sample');
  const action = panel.getByRole('button');
  const routePattern = /\/api\/gb\/tcp\?/;
  const requests = [];
  let reply;
  await page.route(routePattern, route => {
    requests.push(route.request());
    if (reply) return reply(route);
    return route.abort();
  });
  const read = async result => {
    reply = route => route.fulfill({json: {playback_id:7, started_unix_ms:200, ...result}});
    const previous = requests.length;
    if (page.viewportSize().width < 700) await action.tap();
    else await action.press('Enter');
    await panel.locator('button[aria-disabled=false]').waitFor();
    assert.equal(requests.length, previous + 1);
    assert.equal(requests.at(-1).method(), 'GET');
    assert.equal(new URL(requests.at(-1).url()).search, '?playback_id=7&started_unix_ms=200');
  };
  try {
    await page.evaluate(() => {
      window.sample.playbacks[1].connected_ms = 0;
      window.drawSample();
    });
    assert.equal(await action.innerText(), '查看 TCP 状态');
    assert.equal(requests.length, 0);
    assert.ok(await action.evaluate(node => node.offsetHeight >= 44));
    const result = {state:'sampled', sampled_unix_ms:1798761600123,
      socket:{rtt_us:820, retransmitted_bytes:0, send_window_bytes:0, unsent_bytes:67460,
        unacked_segments:1, backoff:0, congestion_window_bytes:655360, send_mss_bytes:65483}};
    await read(result);
    const first = await panel.innerText();
    assert.match(first, /待发送\s*67460 字节/);
    assert.match(first, /重传退避指数\s*0/);
    assert.match(first, /对端接收窗口为零/);
    assert.doesNotMatch(first, /在途数据|累计超时|undefined|NaN/);
    await action.focus();
    await page.evaluate(() => { window.sample.playbacks.reverse(); window.drawSample(); });
    assert.equal(await panel.innerText(), first);
    assert.equal(requests.length, 1, 'automatic status redraw issued a TCP query');
    assert.ok(await action.evaluate(node => node === document.activeElement));
    await panel.evaluate(node => node.scrollIntoView({block:'center'}));
    await layout('monitor-tcp');
    await read({...result, socket:{rtt_us:250, retransmitted_bytes:0, bytes_in_flight:0, timeouts:5}});
    assert.match(await panel.innerText(), /在途数据\s*0 字节/);
    assert.doesNotMatch(await panel.innerText(), /待发送|未确认段/);
    for (const [response, label] of [[{state:'busy'}, '采样繁忙'], [{state:'inactive'}, '连接已失效'],
      [{state:'unavailable'}, '暂时无法提供'], [{...result, started_unix_ms:201}, '读取失败']]) {
      await read(response);
      assert.ok((await panel.innerText()).includes(label));
      assert.equal(await panel.locator('.metric').count(), 0);
    }
    // Hiding the tab cancels polling. The previously rendered controls must
    // also recover when the next status refresh is offline.
    const sleeping = new Promise(resolve => { reply = resolve; });
    await action.click();
    const hiddenRoute = await sleeping;
    await page.evaluate(() => stopPolling());
    await hiddenRoute.fulfill({json:{...result, playback_id:7, started_unix_ms:200}});
    assert.equal(await action.getAttribute('aria-disabled'), 'false');
    assert.equal(await action.innerText(), '查看 TCP 状态');
    assert.equal(await panel.locator('.metric').count(), 0);
    // Hold the response past a redraw, then fold the call. An old sample
    // must not reappear when the same call is opened again.
    const delayed = new Promise(resolve => { reply = resolve; });
    await action.click();
    const route = await delayed;
    await page.evaluate(() => window.drawSample());
    assert.equal(await action.getAttribute('aria-disabled'), 'true');
    const summary = selected.locator(':scope > summary');
    await summary.press('Enter');
    // [open] disappears synchronously. Wait for the browser's subsequent
    // toggle event to run the cleanup on the actual (now closed) detail.
    await page.locator('.call[data-call="7"] .tcp-sample').waitFor({state:'detached'});
    await route.fulfill({json:{...result, playback_id:7, started_unix_ms:200}});
    await page.locator('.call[data-call="7"] > summary').press('Enter');
    assert.equal(await action.innerText(), '查看 TCP 状态');
    await page.evaluate(() => {
      window.sample.playbacks.reverse();
      window.drawSample();
    });
    assert.equal(await panel.locator('.metric').count(), 0);
  } finally {
    await page.unroute(routePattern);
  }
}

module.exports = async function monitorSmoke(page, origin, code) {
  const errors = [];
  const width = page.viewportSize().width;
  page.on('pageerror', error => errors.push(error.name));
  page.on('request', request => {
    if (request.url().includes('/api/preview') || request.url().includes('/api/gb/playback')) errors.push('unexpected media request');
  });
  page.setDefaultTimeout(7000);
  await page.goto(origin);
  await page.locator('#code').fill(code);
  await page.locator('#signin button[type=submit]').click();
  await page.locator('#workspace').waitFor();
  const live = page.locator('#live');
  const controls = live.locator('.monitor-tools');
  const search = controls.getByRole('searchbox');
  const cards = live.locator('.monitor-cards [data-source]');
  const filter = name => controls.locator('[data-filter="' + name + '"]');
  const focused = locator => locator.evaluate(el => document.activeElement === el);
  const refresh = () => page.evaluate(() => window.drawSample());
  async function layout(name) {
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (width <= 700) {
      assert.ok(await live.locator('.monitor-tools :is(input, button):visible, .diagnostic-group button:visible').evaluateAll(items => items.every(item => {
        const box = item.getBoundingClientRect();
        return box.width >= 44 && box.height >= 44 && box.left >= 0 && box.right <= innerWidth;
      })));
    }
    const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
    if (directory) {
      await fs.mkdir(directory, {recursive: true});
      await page.screenshot({path: path.join(directory, name + '-' + width + '.png'), animations: 'disabled'});
    }
  }
  await page.evaluate(result => {
    window.sample = result;
    config.sources = result.sources.map(item => newSource({id: item.id, targets: structuredClone(item.targets)}));
    window.drawSample = () => {
      if (screen === 'topology') showTopology(window.sample);
      else if (screen === 'playbacks') showPlaybacks(window.sample);
      else showStatus(window.sample);
    };
    window.openSample = name => {
      navigate(name);
      stopPolling();
      $('updated').textContent = '运行 5 分钟';
      window.drawSample();
    };
    window.openSample('status');
  }, sample());
  const signaling = cards.first().locator('.signaling');
  assert.match(await signaling.first().textContent(), /累计 INVITE 1.*收到 ACK 1/);
  assert.doesNotMatch(await signaling.first().textContent(), /尚未收到|目录确认/);
  assert.match(await signaling.last().textContent(), /注册确认 2.*心跳确认 3.*目录确认 1 \/ 2.*目录失败 1.*尚未收到 INVITE/);
  assert.match(await signaling.last().getByText('心跳确认 3').getAttribute('title'), /^最近确认 /);
  for (const name of ['status','topology']) {
    if (name === 'topology') await page.evaluate(() => window.openSample('topology'));
    assert.equal(await cards.count(), 10);
    assert.equal(await filter('all').textContent(), '全部 256');
    assert.equal(await filter('alerts').textContent(), '有告警 36');
    assert.equal(await filter('streaming').textContent(), '活跃 192');
    assert.equal(await filter('sessions').textContent(), 'GB 点播 64');
    await layout('monitor-' + name);
    await controls.getByText('下一页').click();
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-010');
    await refresh();
    assert.ok(await focused(controls.getByText('下一页')));
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-010');
    await live.locator('.monitor-cards + .monitor-pager').getByText('下一页').click();
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-020');
    assert.ok(await focused(controls.getByText('下一页')));
    await filter('sessions').click();
    assert.equal(await filter('sessions').getAttribute('aria-pressed'), 'true');
    assert.equal(await cards.nth(1).getAttribute('data-source'), 'camera-004');
    await search.fill('RESERVE-252');
    await refresh();
    assert.equal(await cards.count(), 1);
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-252');
    assert.ok(await focused(search));
    await search.fill('34020000001320001248');
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-248');
    await filter('alerts').click();
    await live.getByText('清除筛选').click();
    assert.ok(await focused(search));
    await search.evaluate(node => {
      node.value = 'men';
      node.dispatchEvent(new InputEvent('input', {isComposing: true, bubbles: true}));
    });
    await refresh();
    assert.equal(await cards.count(), 10);
    assert.equal(await search.inputValue(), 'men');
    await search.evaluate(node => {
      node.value = '门口';
      node.dispatchEvent(new CompositionEvent('compositionend', {bubbles: true}));
    });
    assert.equal(await cards.count(), 1);
    assert.equal(await cards.first().getAttribute('data-source'), 'camera-000');
    await search.fill('');
    if (name === 'topology') break;
    assert.equal(await live.locator('.alert').count(), 2);
    const more = live.locator('.monitor-more-alerts');
    await more.locator('summary').click();
    await more.getByRole('button', {name: '下一页告警'}).click();
    await refresh();
    assert.equal(await live.locator('.alert').count(), 10);
    assert.ok(await focused(more.getByRole('button', {name: '下一页告警'})));
    await more.getByRole('button', {name: '定位视频源 camera-076'}).click();
    const located = live.locator('.source-status[data-source="camera-076"]');
    const arrived = await located.evaluate(node => node.getBoundingClientRect().top);
    for (let i = 0; i < 3; i++) {
      await refresh();
      assert.ok(await focused(located));
      const visible = await located.evaluate((node, top) => {
        const card = node.getBoundingClientRect();
        const heading = node.querySelector('h2').getBoundingClientRect();
        return Math.abs(card.top - top) < 1 && card.top >= document.querySelector('.toolbar').getBoundingClientRect().bottom &&
          heading.bottom <= innerHeight && node.contains(document.elementFromPoint(heading.x + 5, heading.y + 5));
      }, arrived);
      assert.ok(visible, 'alert destination must stay visible across refreshes');
    }
    assert.ok(await located.locator('.target-identity > small').evaluateAll(items => items.length === 2 && items.every(item => {
      const range = document.createRange();
      range.selectNodeContents(item);
      return range.getClientRects().length === 1 && range.getBoundingClientRect().right <= innerWidth;
    })), '20-digit device ID fits on one line');
    await layout('monitor-located');
    await page.evaluate(() => {
      const original = window.sample.alerts;
      window.sample.alerts = original.slice(0, 6);
      window.drawSample();
      window.sample.alerts = original;
    });
    assert.equal(await more.getAttribute('data-page'), '0');
    assert.equal(await more.locator('.alert').count(), 4);
    assert.equal(await more.locator('.monitor-pager').count(), 0);
    await page.evaluate(() => {
      const event = {finished_ms: Date.now(), outcome: 'sent', attempts: 1, elapsed_ms: 2};
      window.sample.webhook_enabled = true;
      window.sample.webhook = {id: 'primary', recent: [event]};
      window.sample.webhooks = ['primary','backup'].map(id => ({id, recent: [event], sent: 1, retried: 0, failed: 0, capacity: 4, pending: 0, dropped: 0}));
      window.drawSample();
    });
    const backup = live.locator('.webhook-results summary').filter({hasText: 'backup'});
    await backup.click();
    await page.evaluate(() => { window.sample.webhooks.reverse(); window.drawSample(); });
    assert.ok(await focused(backup));
    assert.equal(await live.locator('.webhook-results[open]').count(), 1);
    assert.equal(await live.locator('.webhook-results[open] summary').filter({hasText:'backup'}).count(), 1);
    await page.evaluate(() => { window.sample.webhook_enabled = false; window.sample.webhooks = []; });
  }
  // A simultaneously edited draft must never route controls to the first
  // similarly named target or to the parent of an independent virtual route.
  await page.evaluate(() => {
    const source = window.sample.sources[0];
    source.targets.push({...source.targets[0], playback_revision: 201});
    const draft = config.sources[1];
    draft.targets.push({...draft.targets[0]});
    draft.targets[1].device_id = 'changed';
    window.sample.sources[2].targets[1].playback_revision = '1';
    delete window.sample.sources[2].targets[0].id;
    window.drawSample();
  });
  assert.equal(await cards.first().locator('button[data-target]').count(), 1);
  assert.equal(await cards.nth(1).locator('button[data-target]').count(), 0);
  await page.evaluate(() => window.openSample('status'));
  assert.equal(await cards.first().locator('[data-node=gb-target-playback]').count(), 1);
  assert.equal(await cards.nth(1).locator('[data-node=gb-target-playback]').count(), 0);
  assert.equal(await cards.nth(2).locator('[data-node=gb-target-playback]').count(), 0);
  await cards.first().locator('[data-node=gb-source-playback]').click();
  assert.equal(await page.locator('#gb-playback input:disabled').count(), 2);
  await page.keyboard.press('Escape');
  await page.locator('#gb-playback').waitFor({state:'detached'});
  await page.evaluate(() => {
    stopPolling();
    window.sample.sources = [];
    window.sample.alerts = [];
    window.drawSample();
  });
  assert.equal(await controls.count(), 0);
  const inspect = page.getByRole('button', {name:'链路详情 · cam'});
  const dialog = page.locator('#flow-details');
  const picker = dialog.locator('select');
  const liteWeb = process.argv.includes('--lite-web');
  assert.equal(await page.evaluate(() => filterEnabled), !liteWeb);
  if (liteWeb) {
    await page.evaluate(() => {
      const targets = [{id:'main', device_id:'direct-id', state:'registered', sessions:1}];
      config.sources = [newSource({id:'cam', targets:structuredClone(targets)})];
      window.sample = {running:true, sources:[{id:'cam', state:'streaming', targets, sessions:1}],
        playbacks:[{id:7, source:'cam', target:'main', transport:'tcp', stage:'streaming',
          started_unix_ms:200, video_frames:10, max_video_gap_ms:125}]};
      window.openSample('topology');
    });
    assert.equal(await cards.count(), 1);
    assert.equal(await cards.first().locator('[data-branch="#door"]').count(), 0);
  } else {
    await checkVirtualRoutes(page, {live, cards, filter, search, focused, layout, inspect, dialog, picker});
  }
  await inspect.click();
  await picker.selectOption('call:7:200');
  await page.route('**/api/status', async route => route.fulfill({json:await page.evaluate(() => window.sample)}));
  await dialog.getByRole('button', {name:'点播诊断'}).click();
  const selectedCall = page.locator('.call[open]');
  await selectedCall.waitFor();
  assert.equal(await selectedCall.getAttribute('data-call'), '7');
  const summary = selectedCall.locator(':scope > summary');
  assert.ok(await focused(summary));
  // Concurrent invitations can have the same route and timestamp. A branch
  // change keeps both the local call number and the cumulative frame count.
  await page.evaluate(() => {
    stopPolling();
    const call = window.sample.playbacks.find(item => item.id === 7);
    call.video_gap_ms = 41;
    window.sample.playbacks = [{...call, id:8}, call,
      {id:5, stage:'rejected', started_unix_ms:90, reason:'conflicting_channel'},
      {id:4, stage:'rejected', started_unix_ms:80, reason:'oversized'}];
    window.drawSample();
  });
  assert.deepEqual(await live.locator('.call-id').allTextContents(), ['点播 8', '点播 7', '点播 5', '点播 4']);
  assert.deepEqual(await live.locator('.call > summary .danger').allTextContents(), ['已拒绝 · 点播通道标识冲突', '已拒绝 · INVITE 报文过大']);
  for (const [stage, label] of [['streaming','最近视频 · 41 ms 前'], ['waiting_keyframe','等待关键帧'],
    ['first_video','当前分支首帧 · 41 ms 前'], ['streaming','最近视频 · 41 ms 前']]) {
    await page.evaluate(stage => {
      const call = window.sample.playbacks[1];
      call.stage = stage;
      if (stage !== 'waiting_keyframe') call.video_frames++;
      window.drawSample();
    }, stage);
    assert.ok(await focused(summary));
    assert.equal(await summary.locator('.call-id').innerText(), '点播 7');
    assert.equal(await summary.locator('strong').innerText(), label);
  }
  assert.equal(await selectedCall.locator('.tcp-sample').count(), 0, 'shown before TCP is connected');
  await checkTCPReading(page, selectedCall, layout);
  await summary.press('Enter');
  assert.ok(await live.locator('.call > summary').evaluateAll(nodes => nodes.every(n => n.offsetHeight >= 44)));
  await layout('monitor-calls');
  await page.evaluate(() => window.openSample('topology'));
  await inspect.click();
  await page.evaluate(() => { window.sample.sources.splice(0, 2); window.drawSample(); });
  await dialog.waitFor({state:'detached'});
  assert.ok(await focused(page.locator('.status-heading button').first()), 'source removal did not return focus to the monitor toolbar');
  await page.evaluate(() => {
    const targets = [1, 2, 3].map(i => ({id:i === 1 ? 'main' : 'output-' + 'm'.repeat(46),
      device_id:'3402000000132000000' + i, channel_id:'channel-' + i, name:'大厅入口', playback_revision:i,
      state:'registered', expires_in:120, sessions:0}));
    config.sources = [newSource({id:'lobby', targets:structuredClone(targets)})];
    targets[2].last_rejection = 'conflicting_channel';
    targets[2].state = 'retrying';
    targets[2].last_reject_unix = Math.floor(Date.now() / 1000);
    window.sample = {running:true, health_score:90, sources:[{id:'lobby', state:'idle', targets,
      last_frame_seconds:-1, retries:0, lost_packets:0, overflows:0}],
      alerts:[{source:'lobby', target:targets[2].id, device:targets[2].device_id, reason:'registration_retry'}]};
    window.openSample('status');
  });
  const destination = live.locator('.target-state').filter({hasText:'34020000001320000003'});
  const locate = live.getByRole('button', {name:/定位视频源 lobby .*34020000001320000003/});
  if (width <= 700) await locate.tap();
  else await locate.press('Enter');
  const top = await destination.evaluate(node => node.getBoundingClientRect().top);
  assert.match(await destination.innerText(), /点播通道标识冲突/);
  for (let i = 0; i < 3; i++) {
    await page.evaluate(() => { window.sample.sources[0].targets.reverse(); window.drawSample(); });
    assert.ok(await focused(destination));
    assert.ok(await destination.evaluate((node, top) => {
      const title = node.querySelector('.target-link').getBoundingClientRect();
      return Math.abs(node.getBoundingClientRect().top - top) < 1 && title.top >= document.querySelector('.toolbar').getBoundingClientRect().bottom &&
        title.bottom <= innerHeight && node.contains(document.elementFromPoint(title.x + 5, title.y + 5));
    }, top), 'GB alert moved away after refresh');
  }
  await layout('monitor-located-target');
  const title = destination.locator('.target-link');
  assert.ok(await title.evaluate(node => {
    const tail = document.createRange();
    tail.selectNodeContents(node.lastChild);
    const box = node.getBoundingClientRect();
    return box.height <= 45 && node.title === node.textContent && tail.getClientRects().length === 1 &&
      tail.getBoundingClientRect().right <= box.right + 1;
  }), 'long target must keep its suffix visible on one line');
  await page.keyboard.press('Tab');
  await refresh();
  assert.ok(await focused(title));
  assert.ok(await title.evaluate(node => node.firstChild.scrollWidth <= node.clientWidth && node.scrollWidth <= node.clientWidth));
  await destination.focus();
  await page.evaluate(() => {
    window.scrollTo(0, 0);
    const targets = window.sample.sources[0].targets;
    targets.reverse();
    window.drawSample();
  });
  assert.equal(await page.evaluate(() => scrollY), 0);
  await page.evaluate(() => {
    const targets = window.sample.sources[0].targets;
    targets.push({...targets[2], playback_revision:4});
    window.drawSample();
  });
  await locate.click();
  assert.ok(await focused(cards.first()), 'ambiguous GB target should locate only the source');
  const unlinked = live.locator('.target-identity h3.monitor-id').first();
  if (width <= 700) {
    assert.ok((await unlinked.boundingBox()).height >= 44);
    await unlinked.tap();
  } else await unlinked.focus();
  await refresh();
  assert.ok(await focused(unlinked));
  assert.ok(await unlinked.evaluate(node => node.title === node.textContent && node.scrollWidth === node.clientWidth &&
    getComputedStyle(node).whiteSpace === 'normal'));
  await page.keyboard.press('Control+k');
  const quick = page.locator('#quick-find');
  const entries = page.locator('#quick-results button');
  await quick.fill('GB28181');
  assert.equal(await entries.count(), 3);
  await quick.fill('大厅入口');
  const labels = await entries.allInnerTexts();
  assert.ok(labels.length === 3 && labels.every((text, i) => text.includes('3402000000132000000' + (i + 1))));
  assert.match(labels[1], /output-m{46}/);
  assert.ok(await entries.evaluateAll(nodes => nodes.every(n => n.scrollWidth <= n.clientWidth && n.offsetHeight >= 44)));
  await layout('monitor-quick-targets');
  await quick.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  const field = page.locator('#page [data-field=device_id]');
  assert.equal(await field.inputValue(), '34020000001320000002');
  await page.keyboard.press('Control+k');
  await quick.fill('channel-3');
  if (width <= 700) await entries.tap();
  else await entries.click();
  assert.equal(await field.inputValue(), '34020000001320000003');
  await page.evaluate(async () => {
    window.sample = {running:true, health_score:100, uptime_seconds:3852,
      resources:{cpu_percent:0.7, rss_mib:31.4, live_heap_mib:4.5},
      sources:[{id:'lobby', state:'streaming', video_codec:'H265', width:3840, height:2160, bit_depth:8,
        gop_frames:50, max_input_gap_ms:83, fps:25, kbps:4140, connected_seconds:200, sessions:2,
        retries:0, lost_packets:0, overflows:0, last_frame_seconds:0, targets:structuredClone(config.sources[0].targets)}]};
    clearResourceHistory();
    window.openSample('status');
    await refreshStatus();
  });
  const inputRates = live.locator('.source-status .stats .metric').filter({hasText:/输入帧率|输入码率/}).locator('strong');
  assert.deepEqual(await inputRates.allTextContents(), ['25 fps', '4140 kbps']);
  await page.evaluate(() => {
    window.sample.sources[0].kbps = 5280;
    sampleInputs(window.sample.sources, performance.now() + 5000);
    window.drawSample();
  });
  assert.deepEqual(await inputRates.allTextContents(), ['25 fps', '5280 kbps']);
  assert.equal(await live.locator('canvas.input-trace').count(), 2);
  assert.ok(await inputRates.evaluateAll(items => items.every(node => node.getBoundingClientRect().bottom <= innerHeight)));
  if (width <= 700) assert.ok(await live.locator('.summary').evaluate(el => el.offsetHeight < 110));
  await layout('monitor-first-screen');
  await page.locator('#theme').click();
  await page.evaluate(() => window.openSample('topology'));
  assert.ok(await live.locator('.flow-node .monitor-id').evaluateAll(nodes => nodes.length === 2 &&
    nodes.every(node => node.offsetHeight < 30 && node.title === node.textContent)));
  await layout('monitor-dark-targets');
  await page.evaluate(() => navigate('live-console'));
  const consolePage = page.locator('.live-console');
  const hud = consolePage.locator('.live-hud');
  await hud.getByText('25.0 fps · 5280 kbps').waitFor();
  assert.equal(await consolePage.getByText('预览已停止', {exact:true}).count(), 1);
  assert.ok(await hud.evaluate(el => el.offsetHeight < 40 && el.scrollWidth <= el.clientWidth));
  await layout('monitor-console-idle');
  await page.locator('#theme').click();
  await page.evaluate(() => navigate('source', 0));
  assert.deepEqual(errors, []);
};

async function checkVirtualRoutes(page, {live, cards, filter, search, focused, layout, inspect, dialog, picker}) {
  await page.evaluate(() => {
    const targets = [{id:'same', device_id:'left', playback_revision:23}, {id:'same', device_id:'right', playback_revision:24}];
    config.sources = [newSource({id:'cam', targets:structuredClone(targets), virtual_channels:[
      {id:'wide'}, {id:'door', targets: structuredClone(targets).reverse(), rtsp_outputs:[{path:'/door'}, {publish_url:''}]}
    ]})];
    window.sample.sources = [{id:'cam#door', state:'streaming', targets}];
    window.drawSample();
  });
  await cards.first().locator('.target-link').first().click();
  assert.equal(await page.locator('.virtual-channel[open] [data-field=id]').first().inputValue(), 'door');
  assert.ok(await focused(page.locator('.virtual-channel[open] .virtual-target').nth(1).locator('[data-field=id]')));
  await page.evaluate(() => window.openSample('topology'));
  await page.locator('button.flow-node').filter({hasText: 'RTSP · /door'}).click();
  assert.ok(await focused(page.locator('.virtual-channel[open] [data-field=path]')));
  await page.evaluate(() => window.openSample('topology'));
  await page.locator('button.flow-node').filter({hasText: 'RTSP · 发布 2'}).click();
  assert.ok(await focused(page.locator('.virtual-channel[open] [data-field=publish_url]')));
  await page.evaluate(() => {
    config.sources = [newSource({id:'cam', rtsp_outputs:[{path:'/first'}, {publish_url:''}],
      srt_outputs:[{url:''}, {url:''}], whip_outputs:[{url:''}, {url:''}]})];
    window.sample.sources = [{id:'cam', state:'streaming'}];
  });
  for (const protocol of ['RTSP', 'SRT', 'WHIP']) {
    await page.evaluate(() => window.openSample('topology'));
    await page.locator('button.flow-node').filter({hasText: protocol + ' · 发布 2'}).click();
    const selected = page.getByLabel('选择 ' + protocol + ' 输出', {exact: true});
    assert.equal(await selected.inputValue(), '1');
    assert.ok(await focused(selected));
  }
  // One parent feeds the same virtual encoder via both a shared Catalog
  // entry and an independent registration with the same target name.
  await page.evaluate(() => {
    const targets = [{id: 'main', device_id: 'parent-id', state: 'registered', sessions: 1, virtual_channels: ['door'],
      rate_sampled: true, fps: 8, kbps: 800, first_video_ms: 45, max_video_gap_ms: 130}];
    const child = [{id: 'main', device_id: 'door-id', state: 'registered', sessions: 1}];
    const channels = [{id: 'door', name: '入口', channel_id: 'door-channel'}];
    config.sources = [newSource({id: 'cam', targets: structuredClone(targets), virtual_channels:
      [{...channels[0], targets: structuredClone(child), rtsp_outputs: [{path:'/door'}]}]})];
    const call = {target: 'main', transport: 'tcp', stage: 'streaming', video_frames: 10,
      max_video_gap_ms: 125, queue_peak_frames: 3, recoveries: 1, queue: {dropped_frames: 3}};
    window.sample = {running: true, resources: {live_heap_mib: 11.5}, sources: [
      {id:'cam#door', state:'streaming', targets:child, sessions:1, last_frame_seconds:-1, pts_90k:9000},
      {id:'cam', state:'streaming', targets, sessions:1, virtual_channels:channels, ps_queue:{queued_frames: 2}},
      {id:'other', state:'idle'}, {id:'video', state:'idle'}],
      alerts:[{source:'cam#door', target:'main', device:'door-id', reason:'output_stalled'}],
      processing:[{source:'cam#door', state:'encoding', starts:1, pid:257, input_queue:{peak_frames:3}}],
      media_window:{start:'2027-01-01T00:00:00Z', end:'2027-01-01T00:00:01Z', elapsed_ms:1000,
        inputs:[{source:'cam', frames:25}], encoding:[{source:'cam', channel:'door', state:'encoding', input_frames:25, output_frames:8}],
        playbacks:[{id:7, target_number:1, channel:'door', written_frames:8}, {id:6, target_number:1, written_frames:0, queue:{discarded_video:8}}]},
      playbacks:[{...call, id:7, started_unix_ms:200, source:'cam'},
        {...call, id:6, started_unix_ms:100, source:'cam#door', stage:'first_video', video_frames:1}]};
    window.openSample('status');
  });
  const child = live.locator('.source-status[data-source="cam#door"]');
  assert.match(await child.innerText(), /通道编码产出\s*8\.0 fps/);
  assert.doesNotMatch(await child.innerText(), /未收到|输入帧率|累计丢包/);
  assert.match(await live.locator('.summary').innerText(), /活跃视频源\s*1 \/ 3/);
  await page.evaluate(() => window.openSample('topology'));
  assert.equal(await cards.count(), 3);
  assert.equal(await filter('alerts').textContent(), '有告警 1');
  assert.equal(await filter('sessions').textContent(), 'GB 点播 1');
  for (const value of ['入口','DOOR-ID','door-channel']) {
    await search.fill(value);
    assert.equal(await cards.count(), 1);
    assert.equal(await cards.first().getAttribute('data-source'), 'cam');
  }
  const virtual = cards.first().locator('[data-branch="#door"]');
  assert.equal(await virtual.locator('.destinations .flow-node').count(), 3);
  assert.match(await virtual.locator('.flow-node.fault').innerText(), /door-id/);
  assert.match(await virtual.locator('.flow-node.fault').innerText(), /首帧后视频停止写出/);
  assert.equal(await cards.first().locator('.flow-origin .fault').count(), 0, 'a GB alert marked the camera as faulty');
  await page.evaluate(() => {
    window.sample.alerts = [{source:'cam#door', reason:'queue_overflow'}, {source:'cam', reason:'packet_loss'}];
    window.drawSample();
  });
  assert.match(await cards.first().locator('.flow-origin .fault').innerText(), /输入丢包/);
  assert.match(await virtual.locator(':scope > .flow-node.fault').innerText(), /输出队列溢出/);
  assert.equal(await virtual.locator('.destinations .fault').count(), 0);
  await page.evaluate(() => {
    window.sample.alerts = [{source:'cam#door', target:'main', device:'door-id', reason:'output_stalled'}];
    window.drawSample();
  });
  assert.equal(await cards.first().locator('.destinations .fault').count(), 1);
  const parentGB = cards.first().locator('[data-branch=""] [data-node="GB · main"]');
  const doorGB = virtual.locator('[data-node="GB 目录 · main"]');
  assert.match(await parentGB.innerText(), /主通道 · 等待平台点播/);
  assert.doesNotMatch(await parentGB.innerText(), /fps|kbps|首帧|最长间隔/);
  assert.match(await doorGB.innerText(), /点播 7 · 写出 8.0 fps/);
  assert.match(await virtual.locator('[data-node="GB · main"]').innerText(), /点播 6 · 写出 0.0 fps/);
  await page.evaluate(() => {
    window.sample.sources[1].targets[0].sessions = 2;
    window.drawSample();
  });
  assert.match(await parentGB.innerText(), /点播归属待采样/);
  assert.match(await doorGB.innerText(), /点播归属待采样/);
  await page.evaluate(() => {
    window.sample.playbacks.push({...window.sample.playbacks[0], id:8});
    window.sample.media_window.playbacks.push({id:8, channel:'door', target_number:1, written_frames:4});
    window.drawSample();
  });
  assert.match(await doorGB.innerText(), /2 路点播 · 写出合计 12.0 fps/);
  await page.evaluate(() => {
    window.sample.media_window.playbacks.at(-1).channel = '';
    window.drawSample();
  });
  assert.match(await parentGB.innerText(), /主通道 · 点播 8 · 写出 4.0 fps/);
  assert.match(await doorGB.innerText(), /点播 7 · 写出 8.0 fps/);
  await page.evaluate(() => {
    window.sample.media_window.playbacks.at(-1).filter = 'previous';
    window.drawSample();
  });
  assert.match(await parentGB.innerText(), /点播归属待采样/);
  assert.doesNotMatch(await parentGB.innerText(), /4.0 fps/);
  await page.evaluate(() => {
    window.sample.sources[1].targets[0].sessions = 1;
    window.sample.playbacks.pop();
    window.sample.media_window.playbacks.pop();
    window.drawSample();
  });
  await inspect.click();
  const rates = dialog.locator('.media-window-rate');
  assert.match(await picker.locator('option:checked').innerText(), /共享目录 door/);
  assert.deepEqual(await rates.allTextContents(), ['25.0 fps', '8.0 fps', '8.0 fps']);
  await picker.selectOption('call:6:100');
  assert.match(await picker.locator('option:checked').innerText(), /独立注册 door/);
  assert.equal(await dialog.locator('.flow-call > h3').innerText(), '点播 6 · 当前分支首帧');
  assert.deepEqual(await rates.allTextContents(), ['25.0 fps', '8.0 fps', '0.0 fps']);
  assert.match(await dialog.locator('.flow-call').innerText(), /最长写出间隔\s*—/);
  assert.match(await dialog.locator('.flow-encoder').innerText(), /257/);
  assert.doesNotMatch(await dialog.innerText(), /undefined|NaN/);
  assert.ok(await dialog.evaluate(node => [node, node.querySelector('.flow-report')].every(e => e.scrollWidth <= e.clientWidth + 1)));
  const shortcuts = dialog.locator('.flow-actions button');
  assert.equal(await shortcuts.count(), 3);
  assert.ok(await shortcuts.evaluateAll(items => items.every(item => {
    const box = item.getBoundingClientRect();
    return box.top >= 0 && box.bottom <= innerHeight && box.right <= innerWidth && (innerWidth > 700 || box.height >= 44);
  })));
  await layout('monitor-branch');
  const disclosure = dialog.locator('.flow-call summary');
  await disclosure.click();
  assert.ok(await shortcuts.first().evaluate(button => button.getBoundingClientRect().bottom <= innerHeight));
  await page.evaluate(() => { window.sample.playbacks.reverse(); window.drawSample(); });
  assert.equal(await picker.inputValue(), 'call:6:100');
  assert.ok(await focused(disclosure));
  assert.equal(await dialog.locator('.flow-call details[open]').count(), 1);
  await page.evaluate(() => { delete window.sample.media_window.playbacks[1].written_frames; window.drawSample(); });
  assert.equal(await rates.last().innerText(), '暂无采样');
  await page.evaluate(() => { window.sample.playbacks[0].started_unix_ms++; window.drawSample(); });
  assert.equal(await picker.inputValue(), 'input');
  assert.ok(await focused(picker));
  assert.match(await dialog.locator('.flow-notice').innerText(), /已切至来源/);
  await picker.selectOption({label:'虚拟通道 · door'});
  assert.deepEqual(await rates.allTextContents(), ['25.0 fps', '8.0 fps']);
  await page.keyboard.press('Escape');
  await dialog.waitFor({state:'detached'});
  assert.ok(await focused(inspect));
}
