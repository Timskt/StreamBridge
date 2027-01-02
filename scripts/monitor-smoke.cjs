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
  return result;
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
  assert.deepEqual(errors, []);
};
