'use strict';

// Exercise the embedded digital-view page against local stateful fake APIs.
const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const http = require('node:http');
const path = require('node:path');
const {randomUUID} = require('node:crypto');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');

const web = path.resolve(__dirname, '../internal/editor/web');
const code = randomUUID();
const sourceID = 'camera-1';
const filterID = 'camera-view';
const config = {sources: [{id: sourceID, url: '', backup_url: '', targets: [],
  rtsp_outputs: [{path: '/live', filter: filterID}], srt_outputs: [], whip_outputs: [],
  reconnect: {min_seconds: 2, max_seconds: 30}}], filters: [{id: filterID, layers: [], director_scenes: [
  {id: 'wide', name: '数字广角', layers: [{type: 'crop', x: 0, y: 0, width: 1280, height: 720}],
    audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0},
  {id: 'tele', name: '数字细节', layers: [{type: 'crop', x: 320, y: 180, width: 640, height: 360}],
    audio: 'camera', priority: 10, cooldown_ms: 0, debounce_ms: 0}
]}, {id: 'plain', layers: []}]};
const commands = [];
let current = {scene: '', activation: '', mode: '', state: 'running', restore_scene: '',
  overlays: [], active: [], pending: [], events: []};

function send(response, status, value) {
  response.writeHead(status, {'Content-Type': 'application/json', 'Cache-Control': 'no-store'});
  response.end(JSON.stringify(value));
}

const server = http.createServer(async (request, response) => {
  const url = new URL(request.url, 'http://localhost');
  if (!url.pathname.startsWith('/api/')) {
    if (url.pathname === '/favicon.ico') return response.writeHead(204).end();
    const name = url.pathname === '/' ? 'index.html' : url.pathname.slice(1);
    if (!/^[a-z-]+\.(?:html|css|js)$/.test(name)) return response.writeHead(404).end();
    try {
      const body = await fs.readFile(path.join(web, name));
      response.writeHead(200, {'Content-Type': name.endsWith('.html') ? 'text/html; charset=utf-8' :
        name.endsWith('.css') ? 'text/css; charset=utf-8' : 'text/javascript; charset=utf-8',
        'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src blob:; media-src blob:; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"});
      return response.end(body);
    } catch { return response.writeHead(404).end(); }
  }
  if (request.headers.authorization !== 'Bearer ' + code) return send(response, 401, {error: 'authentication failed'});
  if (url.pathname === '/api/config') return send(response, 200, {config, revision: 'r1'});
  if (url.pathname === '/api/status') return send(response, 200, {running: true, uptime_seconds: 5, filter_enabled: true,
    onvif_enabled: true, recording_enabled: true, variables_enabled: true, sources: [], targets: []});
  if (url.pathname !== '/api/director' || request.method !== 'POST') return send(response, 404, {error: 'unknown endpoint'});
  let command;
  try {
    command = JSON.parse(await new Promise((resolve, reject) => {
      let body = '';
      request.on('data', chunk => { body += chunk; if (body.length > 4096) reject(new Error('body too large')); });
      request.on('end', () => resolve(body));
      request.on('error', reject);
    }));
  } catch { return send(response, 400, {error: 'invalid command'}); }
  assert.equal(command.source, sourceID);
  assert.equal(command.filter, filterID);
  commands.push(command);
  if (command.action === 'trigger') {
    assert.equal(command.mode, 'set');
    assert.ok(['wide', 'tele'].includes(command.scene));
    current = {...current, scene: command.scene, activation: command.id, mode: 'set',
      active: [{id: command.id, scene: command.scene, mode: 'set', priority: 10, activated_at: new Date().toISOString()}]};
    current.events.push({action: 'trigger', id: command.id, scene: command.scene, result: 'running', time: new Date().toISOString()});
  } else if (command.action === 'cancel') {
    current = {...current, scene: '', activation: '', mode: '', active: []};
    current.events.push({action: 'cancel', id: command.id, scene: '', result: 'running', time: new Date().toISOString()});
  } else {
    return send(response, 422, {error: 'unsupported action'});
  }
  return send(response, 200, {source: sourceID, filter: filterID, configured: true, current});
});

async function main() {
  let browser;
  const errors = [];
  try {
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    browser = await chromium.launch({headless: true, ...(process.env.STREAMBRIDGE_TEST_BROWSER ?
      {executablePath: process.env.STREAMBRIDGE_TEST_BROWSER} : {})});
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    page.on('pageerror', error => errors.push(error.message));
    await page.goto('http://127.0.0.1:' + server.address().port);
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '进入工作台'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('combobox', {name: '数字视角处理模板'}).selectOption(filterID);
    await page.getByRole('combobox', {name: '数字视角处理模板'}).selectOption('plain');
    assert.match(await page.locator('#digital-view-status').innerText(), /没有包含裁剪图层/);
    assert.equal(await page.getByRole('button', {name: '开始巡航'}).isDisabled(), true);
    const beforeInvalid = commands.length;
    await page.getByRole('combobox', {name: '数字视角处理模板'}).selectOption(filterID);
    assert.equal(commands.length, beforeInvalid, 'invalid filter selection triggered a runtime action');
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    const editorStateBeforeInterval = await page.locator('#edit-state').innerText();
    await page.locator('input[type=number]').fill('5');
    assert.equal(await page.locator('#edit-state').innerText(), editorStateBeforeInterval,
      'ephemeral cruise interval marked configuration as unsaved');
    await page.setViewportSize({width: 390, height: 844});
    await page.waitForTimeout(120);
    const dimensions = await page.evaluate(() => ({viewport: innerWidth, document: document.documentElement.scrollWidth}));
    assert.ok(dimensions.document <= dimensions.viewport + 1, JSON.stringify(dimensions));
    if (process.env.STREAMBRIDGE_TEST_ARTIFACTS) {
      await fs.mkdir(process.env.STREAMBRIDGE_TEST_ARTIFACTS, {recursive: true});
      await page.screenshot({path: path.join(process.env.STREAMBRIDGE_TEST_ARTIFACTS, 'digital-view-mobile.png'), fullPage: true});
    }
    await page.setViewportSize({width: 1280, height: 900});

    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    await page.getByRole('button', {name: '开始巡航', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('巡航已开始'));
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字细节'), undefined, {timeout: 7500});
    assert.ok(commands.some(command => command.action === 'trigger' && command.scene === 'wide'));
    assert.ok(commands.some(command => command.action === 'trigger' && command.scene === 'tele'),
      'cruise did not advance to the next crop preset');

    await page.getByRole('button', {name: '停止巡航', exact: true}).click();
    const count = commands.length;
    await page.waitForTimeout(5300);
    assert.equal(commands.length, count, 'stopped cruise scheduled another scene');
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));
    const activeTrigger = commands.findLast(command => command.action === 'trigger' && command.scene === 'tele');
    assert.ok(activeTrigger, 'expected the last cruise preset to be active');
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activeTrigger.id);
    assert.equal(current.scene, '');
    assert.ok(commands.some(command => command.action === 'cancel'));
    assert.deepEqual(errors, []);

    await page.getByRole('button', {name: '调用', exact: true}).first().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字广角'));
    const activationBeforeNavigation = commands.findLast(command => command.action === 'trigger').id;
    await page.getByRole('button', {name: '网络与日志'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('combobox', {name: '数字视角处理模板'}).selectOption(filterID);
    await page.getByRole('button', {name: '返回基础视角', exact: true}).click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('关键帧边界恢复'));
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activationBeforeNavigation,
      'reopening Digital View canceled a different activation');

    await page.getByRole('button', {name: '调用', exact: true}).last().click();
    await page.waitForFunction(() => document.querySelector('#digital-view-status')?.textContent.includes('数字细节'));
    const activationBeforeLock = commands.findLast(command => command.action === 'trigger').id;
    page.once('dialog', dialog => dialog.accept());
    await page.locator('#logout').click();
    await page.waitForFunction(() => document.querySelector('#workspace').hidden);
    assert.equal(commands.findLast(command => command.action === 'cancel').id, activationBeforeLock,
      'locking the workbench did not best-effort cancel its Digital View preset');
    await page.locator('#code').fill(code);
    await page.getByRole('button', {name: '进入工作台'}).click();
    await page.getByRole('button', {name: '数字视角'}).click();
    await page.getByRole('combobox', {name: '数字视角处理模板'}).selectOption(filterID);
    await page.getByRole('checkbox', {name: '巡航预置位 数字广角'}).check();
    await page.getByRole('checkbox', {name: '巡航预置位 数字细节'}).check();
    await page.getByRole('button', {name: '开始巡航', exact: true}).click();
    await page.waitForTimeout(100);
    await page.getByRole('button', {name: '网络与日志'}).click();
    const afterNavigation = commands.length;
    await page.waitForTimeout(5300);
    assert.equal(commands.length, afterNavigation, 'page navigation left a cruise timer active');
    console.log(JSON.stringify({passed: true, triggers: commands.filter(command => command.action === 'trigger').map(command => command.scene),
      cancels: commands.filter(command => command.action === 'cancel').length, cruiseStopped: true,
      navigationStopped: true, pageErrors: errors.length}));
  } finally {
    await browser?.close();
    server.closeAllConnections();
    await new Promise(resolve => server.close(resolve));
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
