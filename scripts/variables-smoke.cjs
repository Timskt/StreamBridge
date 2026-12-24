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
let lastPost = '';
const changes = [];
const server = http.createServer(async (request, response) => {
  const url = new URL(request.url, 'http://127.0.0.1');
  if (url.pathname === '/style.css' || url.pathname === '/variables.js') {
    response.setHeader('Content-Type', url.pathname.endsWith('.css') ? 'text/css' : 'text/javascript');
    response.end(fs.readFileSync(path.join(editor, url.pathname.slice(1))));
    return;
  }
  if (url.pathname === '/harness.js') {
    response.setHeader('Content-Type', 'text/javascript');
    response.end("let editCode='synthetic-smoke-code';function lock(reason){closeVariables();document.getElementById('page').replaceChildren();document.getElementById('locked').textContent=reason;editCode='';}renderVariables();document.getElementById('lock-test').onclick=()=>lock('已锁定');");
    return;
  }
  if (url.pathname !== '/api/variables') {
    response.setHeader('Content-Type', 'text/html; charset=utf-8');
    response.end('<!doctype html><html lang="zh-CN"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="/style.css"><script defer src="/variables.js"></script><script defer src="/harness.js"></script><body><div class="toolbar"><div class="brand">StreamBridge</div><button id="lock-test">锁定</button><span id="locked"></span></div><main class="content"><div id="page"></div></main></body></html>');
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
    if (url.searchParams.get('key') === 'slow') {
      response.on('close', () => { pendingClosed++; });
      return;
    }
    if (url.searchParams.has('key')) {
      const value = values.get(url.searchParams.get('key'));
      return send(value ? 200 : 404, value ? {variable: value} : {error: '变量不存在或已过期'});
    }
    return send(200, {changes: changes.filter(change => change.revision > Number(url.searchParams.get('after') || 0))});
  }
  let text = '';
  for await (const chunk of request) text += chunk;
  lastPost = text;
  const body = JSON.parse(text);
  if (body.operation === 'delete') {
    const deleted = values.delete(body.key);
    return send(200, {deleted});
  }
  if (body.operation === 'compare_and_swap' && values.get(body.key)?.revision !== body.expected_revision) return send(409, {swapped: false});
  const value = body.operation === 'increment' ? Number(values.get(body.key)?.value || 0) + body.delta : body.value;
  const valueJSON = body.operation === 'increment' ? String(value) : text.match(/"value":(.*),"ttl_seconds":/)[1];
  const variable = {type: body.operation === 'increment' ? 'number' : body.type, value, value_json: valueJSON, revision: ++revision, expires_at: new Date(Date.now() + body.ttl_seconds * 1000).toISOString()};
  values.set(body.key, variable);
  changes.push({revision, namespace: 'web', key: body.key, operation: body.operation, at: new Date().toISOString(), value: {type: variable.type, value, value_json: valueJSON}, expires_at: variable.expires_at});
  if (changes.length > 128) changes.shift();
  send(200, {variable, swapped: true});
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
    await page.goto(base);
    await page.getByText('点击「刷新历史」读取最近变更。').waitFor();
    const initialCalls = apiCalls;
    await page.waitForTimeout(250);
    assert.equal(apiCalls, initialCalls, 'history loaded without an explicit user request');
    await page.getByRole('button', {name: '刷新历史', exact: true}).click();
    await page.getByText('没有更新的历史记录。').waitFor();
    await page.getByLabel('写入变量名', {exact: true}).fill('sensor.temperature');
    await page.getByLabel('JSON 类型', {exact: true}).selectOption('number');
    await page.getByLabel('变量 JSON 值', {exact: true}).fill('9007199254740993');
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    assert(lastPost.includes('"value":9007199254740993,'), 'large integer changed before API write');
    assert.equal(await page.getByLabel('变量 JSON 值', {exact: true}).inputValue(), '9007199254740993');
    await page.getByLabel('变量操作', {exact: true}).selectOption('compare_and_swap');
    await page.getByLabel('CAS 期望 revision', {exact: true}).fill('0');
    await page.getByRole('button', {name: '按 revision 更新', exact: true}).click();
    await page.getByText('revision 已变化，操作未写入。请检查读取到的当前值后再提交。').waitFor();
    await page.getByLabel('CAS 期望 revision', {exact: true}).fill('1');
    await page.getByRole('button', {name: '按 revision 更新', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    await page.getByLabel('变量操作', {exact: true}).selectOption('increment');
    await page.getByLabel('写入变量名', {exact: true}).fill('counter');
    await page.getByLabel('计数器增量', {exact: true}).fill('7');
    await page.getByRole('button', {name: '原子计数', exact: true}).click();
    await page.getByText('计数已原子更新。').waitFor();
    await page.getByLabel('变量操作', {exact: true}).selectOption('set');
    await page.getByLabel('写入变量名', {exact: true}).fill('<img src=x onerror="window.variableXSS=1">');
    await page.getByLabel('JSON 类型', {exact: true}).selectOption('string');
    await page.getByLabel('变量 JSON 值', {exact: true}).fill(JSON.stringify('<svg onload="window.variableXSS=2"></svg>'));
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    assert.equal(await page.locator('#page img, #page svg').count(), 0, 'history interpreted HTML');
    assert.equal(await page.evaluate(() => window.variableXSS), undefined);
    await page.getByLabel('写入变量名', {exact: true}).fill('k'.repeat(100));
    await page.getByLabel('变量 JSON 值', {exact: true}).fill(JSON.stringify('L'.repeat(600)));
    await page.getByRole('button', {name: '设置值', exact: true}).click();
    await page.getByText('变量已写入。').waitFor();
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path: path.join(output, 'variables-desktop.png'), fullPage: true});
    const baselineCalls = apiCalls;
    await page.waitForTimeout(1200);
    assert.equal(apiCalls, baselineCalls, 'variables module polled without user action');
    await page.setViewportSize({width: 390, height: 844});
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path: path.join(output, 'variables-mobile.png'), fullPage: true});
    const overflow = await page.evaluate(() => ({page: document.documentElement.scrollWidth, viewport: innerWidth,
      elements: [...document.querySelectorAll('*')].map(node => ({tag: node.tagName, id: node.id, cls: String(node.className || ''), right: Math.round(node.getBoundingClientRect().right), width: Math.round(node.getBoundingClientRect().width), scroll: node.scrollWidth, client: node.clientWidth})).filter(item => item.right > innerWidth + 1 || item.scroll > item.client + 1).slice(0, 20)}));
    assert(overflow.page <= overflow.viewport + 1, 'mobile page overflow: ' + JSON.stringify(overflow));
    await page.getByLabel('要读取的变量名', {exact: true}).fill('slow');
    await page.getByRole('button', {name: '读取变量', exact: true}).click();
    await page.waitForTimeout(50);
    await page.getByRole('button', {name: '锁定', exact: true}).click();
    await page.getByText('已锁定', {exact: true}).waitFor();
    await page.waitForTimeout(150);
    assert.equal(await page.locator('#page').textContent(), '');
    assert.equal(pendingClosed, 1, 'lock did not cancel pending fetch');
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({ok: true, browser: await browser.version(), apiCalls, pendingClosed, desktop: '1440x1100', mobile: '390x844', xss: 'text-only', polling: 'none'}));
  } finally {
    await browser.close();
    await new Promise(resolve => server.close(resolve));
  }
}

run().catch(error => { console.error(error.stack); server.close(); process.exitCode = 1; });
