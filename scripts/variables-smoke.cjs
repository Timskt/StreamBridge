'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');

// Standalone fake-peer browser smoke. It serves only the variables module and
// synthetic in-memory API data. PLAYWRIGHT_MODULE can select an installed module.
const project = path.resolve(__dirname, '..');
const editor = path.join(project, 'internal/editor/web');
const output = path.join(project, 'output/playwright');
fs.mkdirSync(output, {recursive: true});

function playwright() {
  if (process.env.PLAYWRIGHT_MODULE) return require(process.env.PLAYWRIGHT_MODULE);
  try { return require('playwright'); } catch {}
  const cache = path.join(process.env.HOME || '', '.npm/_npx');
  for (const entry of fs.existsSync(cache) ? fs.readdirSync(cache) : []) {
    const candidate = path.join(cache, entry, 'node_modules/playwright');
    if (fs.existsSync(path.join(candidate, 'package.json'))) return require(candidate);
  }
  throw new Error('Install Playwright or set PLAYWRIGHT_MODULE to its module path.');
}

const values = new Map();
let revision = 0;
let apiCalls = 0;
let pendingClosed = 0;
let watchClosed = 0;
let watchReset = 0;
let historyClosed = 0;
let stallNextHistory = false;
let historyPending = false;
let activeWatch;
let rejectObservations = false;
let failedObservations = 0;
let epoch = 'memory';
const observations = [];
const cursorBase = 9007199254740993n;
let pruned = 0;
let lastPost = '';
const changes = [];
const lastSequence = namespace => BigInt(changes.findLast(change => change.namespace === namespace)?.sequence ?? cursorBase);
const server = http.createServer(async (request, response) => {
  const url = new URL(request.url, 'http://127.0.0.1');
  if (['/style.css','/workflow-extra.css','/controls.js','/variables.js'].includes(url.pathname)) {
    response.setHeader('Content-Type', url.pathname.endsWith('.css') ? 'text/css' : 'text/javascript');
    response.end(fs.readFileSync(path.join(editor, url.pathname.slice(1))));
    return;
  }
  if (url.pathname === '/harness.js') {
    response.setHeader('Content-Type', 'text/javascript');
    response.end("const $=id=>document.getElementById(id);let readOnlyMode=false,editCode='synthetic-smoke-code';function lock(reason){closeVariables();document.getElementById('page').replaceChildren();document.getElementById('locked').textContent=reason;editCode='';}renderVariables();document.getElementById('lock-test').onclick=()=>lock('已锁定');");
    return;
  }
  if (url.pathname !== '/api/variables') {
    response.setHeader('Content-Type', 'text/html; charset=utf-8');
    response.end('<!doctype html><html lang="zh-CN"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/workflow-extra.css"><script defer src="/controls.js"></script><script defer src="/variables.js"></script><script defer src="/harness.js"></script><body><div class="toolbar"><div class="brand">StreamBridge</div><button id="lock-test">锁定</button><span id="locked"></span></div><main id="workspace" class="content"><div id="page"></div></main></body></html>');
    return;
  }
  apiCalls++;
  response.setHeader('Content-Type', 'application/json');
  response.setHeader('Cache-Control', 'no-store');
  function send(status, value) {
    response.writeHead(status);
    response.end(JSON.stringify(value));
  }
  if (request.headers.authorization !== 'Bearer synthetic-smoke-code') return send(401, {error: '登录失效'});
  if (request.method === 'GET') {
    const namespace = url.searchParams.get('namespace') || 'web';
    const view = url.searchParams.get('view');
    if (view === 'namespaces') return send(200, {
      namespaces: ['web', 'camera', 'business'].map(namespace => ({namespace, access: 3, entries: values.size, bytes: 64})),
      limits: {max_ttl_seconds: 86400, max_entries: 2048, max_bytes: 1048576, history_entries: 128}, persistent: false
    });
    if (view === 'keys') return send(200, {keys: [...values].filter(([id]) => id.startsWith(namespace + ':')).map(([id, entry]) => ({
      key: id.slice(namespace.length + 1), type: entry.type, expires_at: entry.expires_at,
      preview: url.searchParams.get('preview') === '1' ? entry.value_json.slice(0, 96) : undefined
    }))});
    if (view === 'references') return send(200, {workflows: []});
    if (view === 'changes') {
      const after = url.searchParams.get('after');
      const previousEpoch = url.searchParams.get('epoch');
      const wait = url.searchParams.get('wait') === '1';
      if (!wait && stallNextHistory) {
        stallNextHistory = false;
        historyPending = true;
        response.on('close', () => { historyClosed++; });
        return;
      }
      if (rejectObservations) {
        failedObservations++;
        return send(503, {error: '变量服务暂不可用。'});
      }
      const reset = Boolean(previousEpoch && previousEpoch !== epoch);
      const seen = after && !reset ? BigInt(after) : cursorBase;
      const watermark = () => cursorBase + BigInt(namespace === 'web' ? pruned : 0);
      const gap = reset || seen < watermark();
      if (wait || after) observations.push({namespace, epoch: previousEpoch, after});
      const reply = () => send(200, {changes: changes.filter(change => change.namespace === namespace && BigInt(change.sequence) > seen && BigInt(change.sequence) > watermark()),
        epoch, cursor: String(lastSequence(namespace)), pruned: String(watermark()), gap, reset});
      if (wait && seen === lastSequence(namespace) && !gap) {
        const watcher = {reply, prune: before => {
          activeWatch = undefined;
          pruned = before;
          reply();
        }, interrupt: status => {
          activeWatch = undefined;
          watchReset++;
          if (status) send(status, {error: '变量服务暂不可用。'});
          else {
            response.writeHead(200);
            response.write('{');
            setTimeout(() => response.destroy(), 50);
          }
        }};
        activeWatch = watcher;
        response.on('close', () => { if (activeWatch === watcher) { activeWatch = undefined; watchClosed++; } });
        return;
      }
      return reply();
    }
    if (url.searchParams.get('key') === 'slow') {
      response.on('close', () => { pendingClosed++; });
      return;
    }
    if (url.searchParams.has('key')) {
      const value = values.get(namespace + ':' + url.searchParams.get('key'));
      return send(value ? 200 : 404, value ? {variable: value} : {error: '变量不存在或已过期'});
    }
    return send(200, {changes: changes.filter(change => change.revision > Number(url.searchParams.get('after') || 0))});
  }
  let text = '';
  for await (const chunk of request) text += chunk;
  lastPost = text;
  const body = JSON.parse(text);
  const id = body.namespace + ':' + body.key;
  if (body.operation === 'delete') {
    const deleted = values.delete(id);
    return send(200, {deleted});
  }
  if (body.operation === 'compare_and_swap' && values.get(id)?.revision !== body.expected_revision) return send(409, {swapped: false});
  const value = body.operation === 'increment' ? Number(values.get(id)?.value || 0) + body.delta : body.value;
  const valueJSON = body.operation === 'increment' ? String(value) : text.match(/"value":(.*?)(?:,"expected_revision":\d+)?}$/s)[1];
  const variable = {type: body.operation === 'increment' ? 'number' : body.type, value, value_json: valueJSON, revision: ++revision, expires_at: new Date(Date.now() + body.ttl_seconds * 1000).toISOString()};
  values.set(id, variable);
  changes.push({revision, sequence:String(lastSequence(body.namespace) + 1n), namespace: body.namespace, key: body.key,
    operation: body.operation, at: new Date().toISOString(), value: {type: variable.type, value, value_json: valueJSON}, expires_at: variable.expires_at});
  if (changes.length > 128) changes.shift();
  send(200, {variable, swapped: true});
  const watcher = activeWatch;
  activeWatch = undefined;
  watcher?.reply();
});

async function run() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const {chromium} = playwright();
  const browser = await chromium.launch({headless: true, channel: 'chrome', args: ['--no-sandbox']});
  const base = 'http://127.0.0.1:' + server.address().port;
  const page = await browser.newPage({viewport: {width: 1440, height: 1100}});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    page.setDefaultTimeout(5000);
    await page.goto(base);
    await page.getByText('当前命名空间没有变量。').waitFor();
    await page.getByText('点击「刷新历史」读取最近变更。').waitFor();
    const initialCalls = apiCalls;
    await page.waitForTimeout(250);
    assert.equal(apiCalls, initialCalls, 'history loaded without an explicit user request');
    await page.getByRole('button', {name: '刷新历史', exact: true}).click();
    await page.getByText('当前没有保留的历史记录。').waitFor();
    stallNextHistory = true;
    await page.getByRole('button', {name: '刷新历史', exact: true}).click();
    for (let attempt = 0; attempt < 40 && !historyPending; attempt++) await new Promise(resolve => setTimeout(resolve, 10));
    assert(historyPending, 'manual history request did not start');
    await page.getByLabel('命名空间', {exact:true}).selectOption('business');
    await page.getByText('点击「刷新历史」读取最近变更。').waitFor();
    for (let attempt = 0; attempt < 40 && historyClosed === 0; attempt++) await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(historyClosed, 1, 'scope switch did not cancel the manual history reader');
    await page.getByLabel('命名空间', {exact:true}).selectOption('web');
    await page.getByLabel('变量名', {exact: true}).fill('sensor.temperature');
    await page.getByLabel('JSON 类型', {exact: true}).selectOption('number');
    await page.getByLabel('变量 JSON 值', {exact: true}).fill('9007199254740993');
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    assert(lastPost.includes('"value":9007199254740993'), 'large integer changed before API write');
    assert.equal(await page.getByLabel('变量 JSON 值', {exact: true}).inputValue(), '9007199254740993');
    await page.getByText('没有已保存的工作流节点固定引用此变量。',{exact:true}).waitFor();
    await page.getByLabel('变量操作', {exact: true}).selectOption('compare_and_swap');
    await page.getByLabel('变量 JSON 值', {exact:true}).fill('9007199254740994');
    await page.getByLabel('期望修订号', {exact: true}).fill('0');
    await page.getByRole('button', {name: '按修订号更新', exact: true}).click();
    await page.getByText('修订号已变化，操作未写入。请检查当前值后再提交。').waitFor();
    await page.locator('.variables-result pre').filter({hasText:'9007199254740993'}).waitFor();
    assert.equal(await page.getByLabel('变量 JSON 值', {exact:true}).inputValue(), '9007199254740994');
    assert.equal(await page.getByLabel('期望修订号', {exact:true}).inputValue(), '0');
    await page.getByRole('button', {name:'新建变量'}).click();
    await page.getByRole('dialog').getByText('取消', {exact:true}).click();
    assert.equal(await page.getByLabel('变量 JSON 值', {exact:true}).inputValue(), '9007199254740994');
    await page.getByLabel('期望修订号', {exact: true}).fill('1');
    await page.getByRole('button', {name: '按修订号更新', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    await page.getByText(/范围 9007199254740993 至 9007199254740994/).waitFor();
    await page.locator('.variable-preview').filter({hasText:/^9007199254740994$/}).waitFor();
    await page.getByRole('button', {name:'新建变量'}).click();
    await page.getByLabel('变量操作', {exact: true}).selectOption('increment');
    await page.getByLabel('变量名', {exact: true}).fill('counter');
    await page.getByLabel('计数器增量', {exact: true}).fill('7');
    await page.getByRole('button', {name: '原子计数', exact: true}).click();
    await page.getByText('计数已原子更新。').waitFor();
    await page.getByRole('button', {name:'新建变量'}).click();
    await page.getByLabel('变量操作', {exact: true}).selectOption('set');
    await page.getByLabel('变量名', {exact: true}).fill('<img src=x onerror="window.variableXSS=1">');
    await page.getByLabel('JSON 类型', {exact: true}).selectOption('string');
    await page.getByLabel('变量 JSON 值', {exact: true}).fill(JSON.stringify('<svg onload="window.variableXSS=2"></svg>'));
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    assert.equal(await page.locator('#page img, #page svg').count(), 0, 'history interpreted HTML');
    assert.equal(await page.evaluate(() => window.variableXSS), undefined);
    await page.getByRole('button', {name:'新建变量'}).click();
    await page.getByLabel('变量名', {exact: true}).fill('k'.repeat(100));
    await page.getByLabel('变量 JSON 值', {exact: true}).fill(JSON.stringify('L'.repeat(600)));
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    await page.getByText('4 个变量', {exact: true}).waitFor();
    const currentCalls = apiCalls;
    const search = page.getByRole('searchbox');
    await search.fill('TEMP');
    assert.equal(await page.locator('.variables-keys li').count(), 1);
    const key = page.getByRole('button', {name: 'sensor.temperature', exact:true});
    await key.click({button:'right'});
    await page.getByRole('menuitem', {name:'复制绑定引用'}).click();
    await page.getByText(/复制.*web:sensor.temperature/).waitFor();
    await key.focus();
    await page.keyboard.press('Shift+F10');
    await page.keyboard.press('End');
    assert.equal(await page.evaluate(() => document.activeElement.textContent), '查看变更记录');
    await page.keyboard.press('Escape');
    assert(await key.evaluate(el => document.activeElement === el));
    await search.click({button:'right'});
    assert.equal(await page.getByRole('menu').count(), 0);
    await search.fill('');
    assert.equal(apiCalls, currentCalls, 'search or copying used a variable fetch');
    await page.getByRole('button', {name:'counter，更多操作'}).click();
    await page.getByRole('menuitem',{name:'查看变更记录'}).click();
    await page.locator('.variables-log button[aria-pressed=true]').filter({hasText:'仅看选中变量'}).waitFor();
    await page.locator('.variables-history strong').filter({hasText:'counter'}).waitFor();
    assert.equal(await page.locator('.variables-history strong').count(),1);
    await page.getByRole('button', {name:'仅看选中变量'}).click();
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path: path.join(output, 'variables-desktop.png'), fullPage: true});
    const baselineCalls = apiCalls;
    await page.waitForTimeout(1200);
    assert.equal(apiCalls, baselineCalls, 'variables module polled without user action');

    const expiry = new Date(Date.now() + 60000).toISOString();
    for (let index = 0; index < 36; index++) {
      const key = 'scroll.' + index.toString().padStart(2, '0');
      const entry = {type: 'number', value: index, value_json: String(index), revision: ++revision, expires_at: expiry};
      values.set('web:' + key, entry);
      changes.push({sequence: String(cursorBase + BigInt(revision)), revision, namespace: 'web', key, operation: 'set', at: new Date().toISOString(), value: entry});
    }
    await page.getByRole('button', {name:'刷新列表', exact:true}).click();
    await page.getByText('40 个变量', {exact:true}).waitFor();
    await page.getByRole('button', {name:'刷新历史', exact:true}).click();
    const rows = page.locator('.variables-keys');
    const log = page.locator('.variables-history ol');
    await log.getByText('scroll.35 · 设置值', {exact:true}).waitFor();
    await rows.hover();
    await page.mouse.wheel(0, 360);
    await page.waitForFunction(() => document.querySelector('.variables-keys').scrollTop > 0);
    assert.equal(await log.evaluate(el => el.scrollTop), 0);
    await log.evaluate(el => el.scrollIntoView({block:'center'}));
    const scrollY = await page.evaluate(() => window.scrollY);
    await log.hover();
    await page.mouse.wheel(0, 310);
    await page.waitForFunction(() => document.querySelector('.variables-history ol').scrollTop > 200);
    assert.equal(await page.evaluate(() => window.scrollY), scrollY);
    await log.press('End');
    await page.waitForFunction(() => {
      const log = document.querySelector('.variables-history ol');
      return Math.abs(log.scrollTop + log.clientHeight - log.scrollHeight) <= 1;
    });
    await log.press('Home');
    await page.waitForFunction(() => document.querySelector('.variables-history ol').scrollTop === 0);
    await page.getByRole('button', {name:'观察变更'}).click();
    await page.getByText(/正在观察/).waitFor();
    await log.hover();
    await page.mouse.wheel(0, 400);
    await page.waitForFunction(() => document.querySelector('.variables-history ol').scrollTop > 300);
    await log.focus();
    await log.evaluate(el => {
      const top = el.getBoundingClientRect().top;
      window.historyAnchor = [...el.children].find(item => item.getBoundingClientRect().bottom > top);
      window.historyOffset = window.historyAnchor.getBoundingClientRect().top - top;
    });
    const event = await page.request.post(base + '/api/variables', {headers:{Authorization:'Bearer synthetic-smoke-code'},
      data:{operation:'set', namespace:'web', key:'incoming', type:'number', ttl_seconds:60, value:77}});
    assert.equal(event.status(), 200);
    await page.waitForFunction(() => document.querySelector('.variables-history ol').firstElementChild.textContent.includes('incoming'));
    assert(await log.evaluate(el => document.activeElement === el && window.historyAnchor.isConnected &&
      Math.abs(window.historyAnchor.getBoundingClientRect().top - el.getBoundingClientRect().top - window.historyOffset) <= 1));
    await page.getByRole('button', {name:'counter',exact:true}).click();
    await page.locator('.variables-result pre').filter({hasText:/^7$/}).waitFor();
    const draft = page.getByLabel('变量 JSON 值');
    await draft.fill('117');
    await search.fill('counter');
    const waitForWatch = async () => {
      for (let count = 0; !activeWatch && count < 100; count++) await new Promise(resolve => setTimeout(resolve, 25));
      assert(activeWatch, 'no active observation request');
      return observations.at(-1);
    };
    const cursor = await waitForWatch();
    assert.deepEqual(cursor, {namespace:'web', epoch:'memory',after:String(cursorBase + BigInt(revision))});
    activeWatch.interrupt();
    await page.getByText(/1 秒后重连/).waitFor();
    await log.evaluate(el => {
      const top = el.getBoundingClientRect().top;
      el.scrollTop = 400;
      window.historyAnchor = [...el.children].find(item => item.getBoundingClientRect().bottom > top);
      window.historyOffset = window.historyAnchor.getBoundingClientRect().top - top;
    });
    const duringDisconnect = await page.request.post(base+'/api/variables', {headers:{Authorization:'Bearer synthetic-smoke-code'},
      data:{operation:'set', namespace:'web', key:'counter', type:'number', ttl_seconds:60, value:119}});
    assert.equal(duringDisconnect.status(), 200);
    await page.locator('.variables-result pre').filter({hasText:/^119$/}).waitFor();
    assert.equal(await page.getByRole('searchbox').inputValue(), 'counter');
    assert.equal(await draft.inputValue(), '117');
    assert.equal(await log.locator('pre').filter({hasText:/^119$/}).count(), 1);
    assert(await log.evaluate(el => window.historyAnchor.isConnected &&
      Math.abs(window.historyAnchor.getBoundingClientRect().top - el.getBoundingClientRect().top - window.historyOffset) <= 1));
    assert.deepEqual(observations.at(-2), cursor, 'reconnect changed the exact per-namespace cursor');
    await waitForWatch();
    activeWatch.interrupt(503);
    await page.getByText(/暂不可用.*1 秒后重连/).waitFor();
    epoch = 'replacement';
    await page.getByText(/部分记录已过期.*正在观察/).waitFor();
    assert.equal(await log.locator('pre').filter({hasText:/^119$/}).count(), 1);
    assert.equal((await waitForWatch()).epoch, 'replacement');
    assert.equal(await draft.inputValue(), '117');
    activeWatch.prune(revision - 1);
    await page.waitForFunction(() => document.querySelector('.variables-history ol').children.length === 1);
    assert.equal(await log.locator('pre').filter({hasText:/^119$/}).count(), 1);
    await page.getByRole('button', {name:'新建变量'}).click();
    await page.getByRole('dialog').getByRole('button', {name:'放弃草稿',exact:true}).click();
    await search.fill('');
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path: path.join(output, 'variables-scroll-desktop.png'), fullPage: true});
    const beforeManualResume = await waitForWatch();
    activeWatch.interrupt(503);
    await page.getByText(/1 秒后重连/).waitFor();
    await page.getByRole('button', {name:'停止观察'}).click();
    const stoppedCalls = observations.length;
    await page.waitForTimeout(1200);
    assert.equal(observations.length, stoppedCalls, 'stopped observation retried during backoff');

    rejectObservations = true;
    await page.getByRole('button', {name:'观察变更'}).click();
    await page.getByText(/观察已中断/).waitFor({timeout: 25000});
    assert.equal(failedObservations, 5, 'expected initial request and four bounded retries');
    rejectObservations = false;
    const resumedAt = observations.length;
    const afterRetries = await page.request.post(base+'/api/variables', {headers:{Authorization:'Bearer synthetic-smoke-code'},
      data:{operation:'set', namespace:'web', key:'after-retries', type:'number', ttl_seconds:60, value:13}});
    assert.equal(afterRetries.status(), 200);
    await page.getByRole('button', {name:'观察变更'}).click();
    await waitForWatch();
    assert.deepEqual(observations[resumedAt], beforeManualResume, 'manual resume discarded the last confirmed cursor');
    assert.equal(await log.locator('pre').filter({hasText:/^13$/}).count(), 1);
    await page.getByRole('button', {name:'停止观察'}).click();
    await page.setViewportSize({width: 1440, height: 620});
    assert(await log.evaluate(el => el.scrollHeight <= el.clientHeight + 1), 'short desktop should use page scrolling');
    await page.setViewportSize({width: 390, height: 844});
    const switchView = name => page.getByRole('navigation',{name:'变量中心视图'}).getByRole('button',{name}).click();
    await switchView('列表');
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path: path.join(output, 'variables-mobile.png'), fullPage: true});
    const overflow = await page.evaluate(() => ({page: document.documentElement.scrollWidth, viewport: innerWidth,
      elements: [...document.querySelectorAll('*')].map(node => ({tag: node.tagName, id: node.id, cls: String(node.className || ''), right: Math.round(node.getBoundingClientRect().right), width: Math.round(node.getBoundingClientRect().width), scroll: node.scrollWidth, client: node.clientWidth})).filter(item => item.right > innerWidth + 1 || item.scroll > item.client + 1).slice(0, 20)}));
    assert(overflow.page <= overflow.viewport + 1, 'mobile page overflow: ' + JSON.stringify(overflow));
    await page.getByLabel('命名空间', {exact: true}).selectOption('business');
    await page.getByText('当前命名空间没有变量。').waitFor();
    await page.getByRole('button',{name:'新建变量'}).click();
    assert.equal(await page.getByLabel('变量名', {exact:true}).inputValue(), '');
    await page.getByRole('button', {name: '观察变更'}).click();
    await switchView('历史');
    await page.getByText(/正在观察/).waitFor();
    await switchView('详情');
    await page.getByLabel('变量名', {exact:true}).fill('counter');
    await page.getByLabel('JSON 类型').selectOption('number');
    await page.getByLabel('变量 JSON 值').fill('125');
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await switchView('历史');
    await page.locator('.variables-history pre').getByText('125', {exact: true}).or(page.locator('.variables-history pre').filter({hasText: /^125$/})).first().waitFor();
    assert.equal(JSON.parse(lastPost).namespace, 'business');
    await page.getByLabel('命名空间', {exact: true}).selectOption('web');
    await page.getByRole('button', {name: 'counter', exact: true}).click();
    await page.locator('.variables-result pre').filter({hasText: /^119$/}).waitFor();
    assert(await page.locator('.variables-editor').evaluate(el => el.scrollHeight <= el.clientHeight + 1));
    const counter = page.getByRole('button', {name:'counter', exact:true});
    await page.getByRole('button', {name:'返回变量列表'}).press('Enter');
    assert(await counter.evaluate(el => document.activeElement === el));
    await page.getByRole('button', {name: '观察变更'}).click();
    await switchView('历史');
    await page.getByText(/正在观察/).waitFor();
    assert(await log.evaluate(el => el.scrollHeight <= el.clientHeight + 1), 'narrow history should use page scrolling');
    await page.getByLabel('搜索变量名', {exact: true}).fill('slow');
    await page.getByRole('button', {name: '读取变量', exact: true}).click();
    await page.waitForTimeout(50);
    await page.getByRole('button', {name: '锁定', exact: true}).click();
    await page.getByText('已锁定', {exact: true}).waitFor();
    await page.waitForTimeout(150);
    assert.equal(await page.locator('#page').textContent(), '');
    assert.equal(pendingClosed, 1, 'lock did not cancel pending fetch');
    assert.equal(watchClosed, 3, 'stop, scope switch or lock retained an observation request');
    assert.equal(watchReset, 3);
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({ok: true, browser: await browser.version(), apiCalls, pendingClosed, desktop: '1440x1100', mobile: '390x844', xss: 'text-only', polling: 'opt-in', watchClosed, watchReset, historyClosed}));
  } finally {
    await browser.close();
    await new Promise(resolve => server.close(resolve));
  }
}

run().catch(error => { console.error(error.stack); server.close(); process.exitCode = 1; });
