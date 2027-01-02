'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const {STREAMBRIDGE_LIVE_URL:address, STREAMBRIDGE_LIVE_CODE:operatorCode,
  STREAMBRIDGE_TEST_BROWSER:browserPath, STREAMBRIDGE_TEST_ARTIFACTS:artifacts} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(operatorCode);
const button = (parent, name) => parent.getByRole('button', {name, exact:true});
const afterLayout = page => page.evaluate(async () => {
  await document.fonts.ready;
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
});

async function checkLayout(page, label, target = page.locator('body')) {
  await afterLayout(page);
  assert.ok(await target.evaluate(el => el.scrollWidth <= el.clientWidth + 1), label + ' overflows');
  const overflowing = await target.locator('.schedule-simulation-form, .schedule-comparison-history-list, .schedule-comparison-list').evaluateAll(nodes =>
    nodes.filter(node => node.scrollWidth > node.clientWidth + 1).map(node => node.className));
  assert.deepEqual(overflowing, [], label + ' overflowed a nested pane');
  if (!artifacts) return;
  await fs.mkdir(artifacts, {recursive:true});
  await page.screenshot({path:path.join(artifacts, label + '.png')});
}

async function checkMonitor(page) {
  const entry = id => page.locator('.schedule-rows [data-rule=' + id + ']');
  const list = page.getByRole('region', {name:'规则列表'});
  const detail = page.getByRole('complementary', {name:'规则详情'});
  const search = page.getByLabel('搜索规则');
  const state = page.locator('.schedule-toolbar').getByLabel('状态');
  const back = button(detail, '返回规则列表');
  await page.locator('#schedule-monitor').click();
  await entry('insert').locator('.schedule-badge').filter({hasText:'等待手动执行'}).waitFor();
  await entry('insert').click();
  const [left, right] = await Promise.all([list.boundingBox(), detail.boundingBox()]);
  assert.ok(left && right && left.x + left.width <= right.x, 'desktop lists and details must be side by side');
  await checkLayout(page, 'schedule-monitor-desktop');
  await page.setViewportSize({width:390,height:844});
  await search.waitFor();
  await state.selectOption('waiting');
  await search.fill('notice');
  await entry('notice-08').scrollIntoViewIfNeeded();
  const y = await page.evaluate(() => window.scrollY);
  assert.ok(y > 0, 'test must scroll down before opening the detail');
  await entry('notice-08').press('Enter');
  assert.ok(await detail.locator('h2').evaluate(el => el === document.activeElement));
  assert.equal(await list.isVisible(), false);
  assert.equal(await page.locator('.schedule-toolbar').isVisible(), false);
  await page.keyboard.press('Escape');
  await search.waitFor();
  assert.equal(await search.inputValue(), 'notice');
  assert.equal(await state.inputValue(), 'waiting');
  assert.ok(await entry('notice-08').evaluate(el => el === document.activeElement));
  assert.ok(Math.abs(await page.evaluate(() => window.scrollY) - y) <= 2, 'return should restore the original scroll');
  await entry('notice-09').click();
  return {
    detail, async checkRefresh() {
      await button(page, '立即刷新').click();
      await detail.getByText(/已暂停/).waitFor();
      assert.equal(await search.isVisible(), false, 'poll should preserve an open detail outside its filter');
      await back.click();
      assert.ok(await search.evaluate(el => el === document.activeElement));
      assert.equal(await entry('notice-09').count(), 0);
      await search.fill('insert');
      await entry('insert').click();
      await checkLayout(page, 'schedule-detail-mobile');
      await page.locator('#theme').click();
      await page.setViewportSize({width:320,height:740});
      await checkLayout(page, 'schedule-detail-narrow-alternate');
    }
  };
}

async function openComparison(page, detail) {
  const open = button(detail, '比较同模板规则');
  await open.click();
  const dialog = page.getByRole('dialog', {name:'比较同模板规则'});
  const time = dialog.getByLabel('模拟时间（含时区）');
  const kind = dialog.getByLabel('样本类型');
  const subject = dialog.getByLabel('规则或告警');
  const when = dialog.getByLabel('样本时间（含时区）');
  const displayed = dialog.locator('.schedule-simulation-result');
  async function add(kindID, target, at) {
    await kind.selectOption(kindID);
    await subject.selectOption(target);
    await when.fill(at);
    await button(dialog, '添加样本').click();
  }
  async function calculate(action) {
    const [response] = await Promise.all([page.waitForResponse(response => new URL(response.url()).pathname === '/api/appearance/compare'),
      button(dialog, action).click()]);
    assert.equal(response.status(), 200, action + ' comparison failed');
    return response.json();
  }
  return {open, dialog, time, when, displayed, add, calculate};
}

async function checkSingleRuleWithAlert(page, detail) {
  const search = page.getByLabel('搜索规则');
  const entry = page.locator('.schedule-rows [data-rule="interrupt"]');
  const back = button(detail, '返回规则列表');
  for (const [width, height] of [[320, 740], [390, 844], [1366, 900]]) {
    await page.setViewportSize({width, height});
    await search.fill('interrupt');
    await entry.locator('.schedule-badge').filter({hasText:'等待手动执行'}).waitFor();
    await entry.click();
    await detail.getByText('interrupt · 场景 · single').waitFor();
    assert.equal(await search.isVisible(), width === 1366);
    await checkLayout(page, 'schedule-single-detail-' + width);
    const {open, dialog, time, displayed, add, calculate} = await openComparison(page, detail);
    await dialog.getByText('1 条规则', {exact:true}).waitFor();
    await time.fill('2027-01-01T09:00:02Z');
    await dialog.getByText('历史与模拟故障', {exact:true}).click();
    await dialog.getByText('当前没有可用于计算的近期记录。').waitFor();
    await add('activated', 'interrupt', '2027-01-01T09:00:00Z');
    await add('fault_on', 'output_stalled', '2027-01-01T09:00:01Z');
    await add('fault_off', 'output_stalled', '2027-01-01T09:00:03Z');
    const blocked = await calculate('计算');
    assert.equal(blocked.winner, 'warning');
    assert.equal(blocked.restore_scene, 'programme');
    assert.deepEqual(blocked.rules.map(rule => [rule.id, rule.state, rule.blocked_by]), [['interrupt', 'scene_suppressed', 'warning']]);
    await displayed.getByText(/主场景候选 故障提示.*下层候选 播报.*采用 2 \/ 3 个样本/).waitFor();
    await dialog.getByText('模拟故障 · 输出停帧').waitFor();
    await dialog.locator('[data-compared-rule="interrupt"]').scrollIntoViewIfNeeded();
    await checkLayout(page, 'schedule-single-comparison-' + width, dialog);
    const restored = await calculate('下一样本');
    assert.equal(restored.winner, 'programme');
    assert.equal(restored.rules[0].state, 'candidate');
    await displayed.getByText(/主场景候选 播报.*下层候选 基础画面.*采用 3 \/ 3 个样本/).waitFor();
    await button(dialog, '关闭').click();
    await dialog.waitFor({state:'detached'});
    assert.ok(await open.evaluate(el => el === document.activeElement));
    if (width < 1366) {
      await back.click();
      assert.ok(await entry.evaluate(el => el === document.activeElement));
    }
  }
}

async function checkComparison(page, detail, attempt, pauseResult) {
  const {open, dialog, time, when, displayed, add, calculate} = await openComparison(page, detail);
  const zero = '2027-01-01T09:00:00.123456600Z';
  const activation = '2027-01-01T09:00:00.123456800Z';
  const fault = '2027-01-01T09:00:01.123456800Z';
  const clear = '2027-01-01T09:00:03.123456800Z';
  const cutoff = '2027-01-01T09:00:11.123456800Z';
  await time.fill(zero);
  await dialog.getByText('历史与模拟故障', {exact:true}).click();
  assert.match(await dialog.getByLabel('最近可用记录').textContent(), /触发尝试/);
  assert.ok((await dialog.locator('.schedule-comparison-record').textContent()).includes(attempt));
  await button(dialog, '加入选中记录').click();
  await button(dialog, '加入选中记录').click();
  await dialog.getByText('这条记录已添加。').waitFor();
  await add('fault_off', 'input_stalled', clear);
  await add('fault_on', 'input_stalled', fault);
  await add('activated', 'insert', activation);
  const invalid = ['2027-02-30T09:00:00Z', '2027-01-01T09:00:00.1234567899Z', '2027-01-01T09:00:00+00:60',
    '2027-01-01T09:00:00-24:00', '1969-12-31T23:00:00-02:00', '1970-01-01T00:00:00+08:00'];
  for (const value of invalid) {
    await when.fill(value);
    await button(dialog, '添加样本').click();
    await dialog.getByText(/请输入有效的样本时间/).waitFor();
  }
  await when.fill('');
  assert.equal(await dialog.locator('.schedule-comparison-history-note.danger').count(), 0);
  await dialog.locator('.schedule-comparison-import').evaluate(node => node.scrollIntoView({block:'center'}));
  await checkLayout(page, 'schedule-history-mobile', dialog);
  const sampleTimes = dialog.locator('.schedule-comparison-history-list time');
  assert.deepEqual(await sampleTimes.allTextContents(), [attempt, activation, fault, clear]);
  assert.equal((await calculate('计算')).winner || '', '');
  const signalled = await calculate('下一样本');
  assert.equal(signalled.winner, 'programme');
  assert.equal(signalled.rules.find(rule => rule.id === 'insert').active_at || '', '');
  const started = await calculate('下一样本');
  assert.equal(started.rules.find(rule => rule.id === 'insert').active_at, '2027-01-01T09:00:00.1234568Z');
  const debouncing = await calculate('下一样本');
  assert.equal(debouncing.scenes.find(scene => scene.id === 'warning').state, 'fault_debounce');
  const faultActive = await calculate('下一步');
  assert.equal(faultActive.evaluated_at, '2027-01-01T09:00:02.1234568Z');
  assert.equal(faultActive.winner, 'warning');
  assert.equal(faultActive.restore_scene, 'programme');
  await displayed.getByText(/主场景候选 故障提示.*下层候选 播报/).waitFor();
  await displayed.evaluate(node => node.scrollIntoView({block:'center'}));
  await checkLayout(page, 'schedule-comparison-mobile', dialog);
  await page.setViewportSize({width:1366,height:900});
  await displayed.evaluate(node => node.scrollIntoView({block:'center'}));
  await checkLayout(page, 'schedule-comparison-desktop', dialog);
  await page.setViewportSize({width:320,height:740});
  assert.equal((await calculate('下一样本')).winner, 'programme');
  assert.equal((await calculate('上一样本')).winner, 'programme');
  await time.fill(cutoff);
  assert.equal((await calculate('计算')).winner || '', '');
  await dialog.locator('.schedule-comparison-history-list li').last().getByRole('button', {name:'移除'}).click();
  assert.equal((await calculate('计算')).winner, 'warning');
  await dialog.locator('.schedule-comparison-history-list li').first().getByRole('button', {name:'查看此时点'}).click();
  await displayed.getByText(/主场景候选 播报/).waitFor();
  assert.ok(await displayed.evaluate(el => el === document.activeElement));
  for (const value of invalid) {
    await time.fill(value);
    await button(dialog, '计算').click();
    await displayed.getByText(/请输入有效的模拟时间/).waitFor();
  }
  await time.fill(cutoff);
  const delayed = pauseResult();
  await button(dialog, '计算').click();
  await delayed.entered;
  await time.fill(zero);
  await displayed.getByText('样本已更改，等待计算。').waitFor();
  delayed.release();
  await delayed.finished;
  await displayed.getByText('样本已更改，等待计算。').waitFor();
  assert.equal(await dialog.locator('.schedule-comparison-result li').count(), 0);
  await page.keyboard.press('Escape');
  await dialog.waitFor({state:'detached'});
  assert.ok(await open.evaluate(el => el === document.activeElement));
}

async function main() {
  const browser = await chromium.launch({executablePath:browserPath, args:['--no-sandbox']});
  const page = await browser.newPage({viewport:{width:1366,height:900}, locale:'zh-CN'});
  page.setDefaultTimeout(5500);
  const posts = [], errors = [];
  const attempt = '2027-01-01T09:00:00.123456700Z';
  let paused = false, slowComparison;
  function delayNextResponse() {
    const entered = Promise.withResolvers();
    const release = Promise.withResolvers();
    const finished = Promise.withResolvers();
    slowComparison = async route => {
      const response = await route.fetch();
      entered.resolve();
      await release.promise;
      try {
        await route.fulfill({response});
      } finally {
        finished.resolve();
      }
    };
    return {entered:entered.promise, release:release.resolve, finished:finished.promise};
  }
  page.on('pageerror', error => errors.push(error.message));
  try {
    await page.goto(address, {waitUntil:'domcontentloaded'});
    await page.locator('#code').fill(operatorCode);
    await button(page, '登录').click();
    await page.locator('#schedule-monitor').waitFor();
    page.on('request', req => { if (req.method() === 'POST') posts.push(new URL(req.url()).pathname); });
    // Supply an observed attempt and an operator pause to the browser only.
    // Every comparison goes through the real authenticated gateway endpoint.
    await page.route('**/api/appearance**', async route => {
      const req = route.request();
      const url = new URL(req.url());
      if (url.pathname === '/api/appearance/compare' && slowComparison) {
        const delayed = slowComparison;
        slowComparison = undefined;
        return delayed(route);
      }
      if (url.pathname !== '/api/appearance' || req.method() !== 'GET' || url.searchParams.get('filter') !== 'graphics') return route.continue();
      const response = await route.fetch();
      const fixture = await response.json();
      (fixture.current.events ||= []).push({id:'insert', time:attempt, action:'appearance_trigger', result:'manual'});
      if (paused) fixture.current.appearances.find(rule => rule.id === 'notice-09').state = 'paused';
      await route.fulfill({response, json:fixture});
    });
    const monitor = await checkMonitor(page);
    paused = true;
    await monitor.checkRefresh();
    await checkComparison(page, monitor.detail, attempt, delayNextResponse);
    await button(monitor.detail, '返回规则列表').click();
    const prior = posts.length;
    await checkSingleRuleWithAlert(page, monitor.detail);
    assert.deepEqual(errors, []);
    assert.ok(prior > 8 && posts.every(path => path === '/api/appearance/compare'), 'simulation must only call comparison');
    assert.equal(posts.length - prior, 6, 'expected preemption and recovery for a single rule at each width');
    console.log('Compared history and fault samples at 1366, 390 and 320 px. Multi-rule POSTs:', prior, 'Single-rule POSTs:', posts.length - prior);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(String(error.stack || error).replaceAll(operatorCode, '[redacted]'));
  process.exitCode = 1;
});
