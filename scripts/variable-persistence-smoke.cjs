'use strict';

const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {randomBytes} = require('node:crypto');
const fs = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const {once} = require('node:events');
const {chromium} = require('playwright');
const {acceptAction, checkControlGeometry} = require('./browser-controls.cjs');

async function unusedPort() {
  const srv = net.createServer();
  await new Promise((resolve, reject) => srv.listen(0, '127.0.0.1', resolve).once('error', reject));
  const port = srv.address().port;
  await new Promise((resolve, reject) => srv.close(err => err ? reject(err) : resolve()));
  return port;
}

async function start(binary, root, configFile, opts = {}) {
  const codePath = path.join(root, opts.codeFile || 'code');
  const flags = ['--config', configFile, '--web-port', String(opts.port || 0), opts.port ? '--web-login-file' : '--web-code-file', codePath];
  const child = spawn(binary, opts.standalone ? ['edit', ...flags] : ['run', '--web', ...flags], {
    stdio: ['ignore', 'pipe', 'ignore'],
    env: {...process.env, STREAMBRIDGE_PERSIST_VARIABLES:'1', STREAMBRIDGE_ASSETS:'',
      VARIABLE_FIXTURE_USER:randomBytes(8).toString('hex'), VARIABLE_FIXTURE_PASSWORD:randomBytes(16).toString('hex')}
  });
  try {
    const url = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error('Web workbench startup timeout')), 8000);
      child.once('exit', () => { clearTimeout(timer); reject(new Error('Gateway exited while starting')); });
      child.once('error', () => { clearTimeout(timer); reject(new Error('Gateway launch failed')); });
      let output = '';
      child.stdout.on('data', chunk => {
        output = (output + chunk).slice(-4096);
        const match = output.match(new RegExp('http://127[.]0[.]0[.]1:[0-9]+'));
        if (match) { clearTimeout(timer); resolve(match[0]); }
      });
    });
    const code = (await fs.readFile(codePath, 'utf8')).trim();
    for (let retry = 0; retry < 60; retry++) {
      try {
        const response = await fetch(url + '/api/status', {headers:{Authorization:'Bearer ' + code}});
        if (response.ok) return {child, url, code};
      } catch { /* The listener can precede HTTP service startup. */ }
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw new Error('Gateway did not serve authenticated status');
  } catch (err) {
    await stop({child});
    throw err;
  }
}

async function stop(instance) {
  const child = instance?.child;
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const ended = once(child, 'exit');
  const timer = setTimeout(() => child.kill('SIGKILL'), 5000);
  child.kill('SIGTERM');
  try { await ended; } finally { clearTimeout(timer); }
}

async function api(instance, endpoint, method = 'GET', body, want = 200) {
  const response = await fetch(instance.url + '/api/' + endpoint, {
    method, body, headers:{Authorization:'Bearer ' + instance.code, Origin:instance.url, 'Content-Type':'application/json'}
  });
  assert.equal(response.status, want, endpoint);
  return response.json();
}

async function openTool(page, id, mobile) {
  if (mobile && !await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
  await page.locator(id).click();
}

async function openVariables(page, instance, mobile) {
  await page.goto(instance.url);
  await page.locator('#code').fill(instance.code);
  await page.locator('#signin button[type=submit]').click();
  await page.locator('#workspace').waitFor();
  await openTool(page, '#variables', mobile);
}

async function exercise(browser, instance, width, checked, enable) {
  const mobile = width < 600;
  const page = await browser.newPage({viewport:{width,height:850}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(8000);
  try {
    await openVariables(page, instance, mobile);
    if (!checked) {
      const info = page.locator('#variables-history-policy-info');
      await info.getByText('请先开启变量持久化并重启网关。').waitFor();
      assert.equal(await page.getByRole('switch', {name:'重启后保留此命名空间历史'}).isDisabled(), true);
    }
    await page.getByRole('button', {name:'持久化设置',exact:true}).click();
    const input = page.getByRole('switch', {name:'重启后保留变量',exact:true});
    const state = page.locator('#variable-persistence-state');
    await state.waitFor();
    assert.equal(await input.isChecked(), checked);
    assert.equal(await input.evaluate(node => document.activeElement === node), true);
    await checkControlGeometry(page, true);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
    await input.press('Space');
    if (!enable) {
      const dialog = page.locator('dialog.action-dialog[open]');
      await dialog.waitFor();
      await page.keyboard.press('Escape');
      await dialog.waitFor({state:'detached'});
      assert.equal(await input.isChecked(), true, 'cancelling preserves enabled state');
      assert.equal(await input.evaluate(node => document.activeElement === node), true);
      await input.press('Space');
      await acceptAction(page, '关闭变量持久化');
    }
    assert.equal(await input.isChecked(), enable);
    await checkControlGeometry(page, true);
    await page.locator('#save').click();
    await page.locator('#edit-state').getByText('已保存 · 需重启', {exact:true}).waitFor();
    assert.equal(await input.isChecked(), enable, 'save and render should retain explicit setting');
    const stateText = await state.innerText();
    assert.match(stateText, enable ? /仅内存.*写入私有快照/ : /已启用快照.*清除原有快照/);
    await page.reload();
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#edit-state').getByText('已保存 · 需重启', {exact:true}).waitFor();
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function exerciseReadback(page, instance, mobile, pendingFile) {
  await openVariables(page, instance, mobile);
  await page.getByLabel('命名空间', {exact:true}).selectOption('business');
  await page.getByRole('button', {name:'resumed', exact:true}).click();
  const current = page.locator('.variables-result pre');
  const draft = page.getByLabel('变量 JSON 值');
  const increment = page.getByRole('button', {name:'原子计数', exact:true});
  const operation = page.getByLabel('变量操作');
  const view = async name => {
    if (mobile) await page.getByRole('navigation', {name:'变量中心视图'}).getByRole('button', {name}).tap();
  };
  const setCounter = value => api(instance, 'variables', 'POST', JSON.stringify({
    operation:'set', namespace:'business', key:'resumed', type:'number', value, ttl_seconds:120
  }));
  const counter = async () => (await api(instance, 'variables?namespace=business&key=resumed')).variable.value;
  const startWatch = async () => {
    const ready = page.waitForResponse(response => response.url().endsWith('namespace=business&key=resumed'));
    await page.getByRole('button', {name:'观察变更',exact:true}).click();
    await ready;
  };
  const queryHistory = () => api(instance, 'variables?view=changes&namespace=business');
  const history = page.locator('.variables-history pre');
  await current.filter({hasText:/^35$/}).waitFor();
  await draft.fill('909');
  await startWatch();

  // A live history response can reach the browser independently from the two
  // follow-up reads. Recovery must work without another variable event.
  let lists = 0, details = 0;
  const reads = '**/api/variables?namespace=business&key=resumed';
  const keys = '**/api/variables?view=keys&namespace=business&preview=1';
  await page.route(reads, route => ++details === 1 ? route.fulfill({status:200, body:'{'}) : route.continue());
  await page.route(keys, route => ++lists === 1 ? route.fulfill({status:503, json:{error:'变量列表暂不可用'}}) : route.continue());
  await setCounter(36);
  await page.getByText(/显示上次读取的值/).waitFor();
  assert.equal(await current.textContent(), '35');
  await current.filter({hasText:/^36$/}).waitFor();
  await page.getByText(/^[0-9]+ 个变量$/).waitFor({state:'attached'});
  assert.ok(lists >= 2 && details >= 2, 'missing list or value retry');
  assert.equal(await draft.inputValue(), '909');
  await page.unroute(reads);
  await page.unroute(keys);
  await page.getByRole('button', {name:'停止观察',exact:true}).click();

  // Submit to the real gateway, then lose its response. Never replay a POST.
  let writes = 0;
  const endpoint = '**/api/variables';
  await page.route(endpoint, async route => {
    writes++;
    const result = await route.fetch();
    await result.dispose();
    if (mobile) await route.abort('connectionreset');
    else await route.fulfill({status:200, body:'{'});
  });
  await operation.selectOption('increment');
  await page.getByLabel('计数器增量').fill('5');
  await increment.click();
  await page.getByText(/未收到提交确认/).waitFor();
  await current.filter({hasText:/^41$/}).waitFor();
  assert.equal(await counter(), 41);
  assert.equal(await draft.inputValue(), '909');
  assert.equal(await page.getByLabel('计数器增量').inputValue(), '5');
  await view('历史');
  const policy = page.getByRole('switch', {name:'重启后保留此命名空间历史', exact:true});
  for (const enabled of [true, false]) {
    await policy.click();
    await acceptAction(page, enabled ? '保留变量变更历史' : '关闭变量历史留存');
    await page.getByRole('switch', {name:'重启后保留此命名空间历史', checked:enabled, disabled:false}).waitFor();
    await page.getByText('未收到保存确认，已读回当前留存设置。', {exact:true}).waitFor();
  }
  assert.equal(writes, 3);
  await page.unroute(endpoint);

  // Delay a valid acknowledgement until the observer has consumed an even
  // newer external revision. The old response cannot pin the UI to 46.
  await view('详情');
  await startWatch();
  let release;
  const delayed = new Promise(resolve => { release = resolve; });
  await page.route(endpoint, async route => {
    writes++;
    const response = await route.fetch();
    await delayed;
    await route.fulfill({response});
    await response.dispose();
  });
  try {
    await increment.click();
    await history.filter({hasText:/^46$/}).waitFor({state:'attached'});
    await setCounter(77);
    await history.filter({hasText:/^77$/}).waitFor({state:'attached'});
  } finally {
    release();
  }
  await current.filter({hasText:/^77$/}).waitFor();
  assert.equal(await draft.inputValue(), '46');
  await page.getByText('当前值有更新，已保留草稿', {exact:true}).waitFor();
  assert.equal(await counter(), 77);
  assert.equal(writes, 4);
  await page.unroute(endpoint);

  // Block the instance's real atomic rename path before writing. A rejected
  // write must not advance the history or displace the latest confirmed value.
  const beforeFailure = await queryHistory();
  await fs.writeFile(pendingFile, '', {flag:'wx', mode:0o600});
  try {
    await increment.click();
    await page.getByText('无法保存变量快照，请检查配置目录权限', {exact:true}).waitFor();
    assert.equal(await current.textContent(), '77');
    assert.equal(await draft.inputValue(), '46');
    assert.deepEqual(await queryHistory(), beforeFailure);
    assert.equal(await history.filter({hasText:/^82$/}).count(), 0);
  } finally {
    await fs.unlink(pendingFile);
  }
  await increment.click();
  await current.filter({hasText:/^82$/}).waitFor();
  await history.filter({hasText:/^82$/}).waitFor({state:'attached'});
  const afterRecovery = await queryHistory();
  assert.equal(afterRecovery.epoch, beforeFailure.epoch);
  assert.equal(BigInt(afterRecovery.cursor), BigInt(beforeFailure.cursor) + 1n);
  assert.equal(BigInt(afterRecovery.changes.at(-1).revision_text), BigInt(beforeFailure.changes.at(-1).revision_text) + 1n);
  assert.equal(await counter(), 82);
  await page.getByRole('button', {name:'停止观察',exact:true}).click();

  // Discard the first long-poll reply in the middle of a real concurrent
  // burst. A partial response can still contain valid JSON and a newer cursor.
  const waits = [];
  const poll = '**/api/variables?view=changes&namespace=business&*wait=1*';
  await page.route(poll, async route => {
    const query = new URL(route.request().url()).searchParams;
    waits.push([query.get('epoch'), query.get('after')]);
    if (waits.length > 1) return route.continue();
    const response = await route.fetch();
    const data = await response.json();
    await response.dispose();
    if (mobile) return route.abort('connectionreset');
    data.changes.pop();
    return route.fulfill({status:200, json:data});
  });
  await operation.selectOption('compare_and_swap');
  await draft.fill('810');
  const pending = page.waitForRequest(poll);
  await startWatch();
  await pending;
  const interrupted = page.getByText(mobile ? /无法连接变量服务.*1 秒后重连/ : /变更序号不连续.*1 秒后重连/).waitFor();
  const burst = Array.from({length:8}, () => api(instance, 'variables', 'POST', JSON.stringify({
    operation:'increment', namespace:'business', key:'resumed', delta:1, ttl_seconds:120
  })));
  const [, replies] = await Promise.all([interrupted, Promise.all(burst)]);
  const expected = Array.from({length:8}, (_, index) => 83 + index);
  assert.deepEqual(replies.map(result => result.variable.value).sort((a, b) => a - b), expected);
  await current.filter({hasText:/^90$/}).waitFor();
  await history.filter({hasText:/^90$/}).waitFor({state:'attached'});
  assert.deepEqual(waits.slice(0, 2), Array(2).fill([afterRecovery.epoch, afterRecovery.cursor]));
  assert.deepEqual((await history.allTextContents()).slice(0, 8), expected.map(String).reverse());
  assert.equal(await draft.inputValue(), '810');
  assert.equal(await counter(), 90);
  const resumed = await queryHistory();
  assert.equal(resumed.epoch, afterRecovery.epoch);
  assert.equal(BigInt(resumed.cursor), BigInt(afterRecovery.cursor) + 8n);
  assert.deepEqual(resumed.changes.slice(-8).map(change => change.value.value), expected);
  await page.getByRole('button', {name:'停止观察',exact:true}).click();
  await page.unroute(poll);
}

async function exerciseNamespaces(browser, binary, root, configFile, width) {
  const mobile = width < 600;
  const page = await browser.newPage({viewport:{width,height:mobile ? 844 : 900}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(10000);
  let instance;
  const namespace = mobile ? 'user.' + 'x'.repeat(32) : 'user.line1';
  const settings = page.getByRole('button', {name:'命名空间设置', exact:true});
  const add = page.locator('#add-variable-namespace');
  const name = page.getByLabel('命名空间名称');
  const list = page.getByRole('list', {name:'自定义命名空间'});
  const remove = page.getByRole('button', {name:'移除 ' + namespace, exact:true});
  const query = 'variables?namespace=' + namespace + '&key=sample';
  async function save(status) {
    const response = page.waitForResponse(r => r.url().endsWith('/api/save'));
    await page.locator('#save').click();
    assert.equal((await response).status(), status);
    if (status === 200) await page.locator('#edit-state').getByText('已保存 · 需重启', {exact:true}).waitFor();
  }
  async function restart() {
    await stop(instance);
    instance = await start(binary, root, configFile);
    await openVariables(page, instance, mobile);
  }
  try {
    await restart();
    await settings.click();
    assert.equal(await add.evaluate(node => document.activeElement === node), true);
    await add.press('Enter');
    await name.fill('user.1bad');
    await name.press('Enter');
    await page.locator('#action-error').getByText(/请输入完整名称/).waitFor();
    await page.keyboard.press('Escape');
    assert.equal(await add.evaluate(node => document.activeElement === node), true);
    await add.click();
    await name.fill(namespace);
    await acceptAction(page, '新增命名空间');
    await list.getByText('需重启', {exact:true}).waitFor();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await save(200);
    const saved = await api(instance, 'config');
    assert.deepEqual(saved.config.variable_namespaces, [namespace]);
    assert.deepEqual(saved.active_variable_namespaces || [], []);
    await api(instance, query, 'GET', undefined, 403);
    const yaml = await fs.readFile(configFile, 'utf8');
    assert.ok(yaml.includes('${VARIABLE_FIXTURE_PASSWORD}') && yaml.includes('${VARIABLE_FIXTURE_USER}'));
    await restart();
    assert.deepEqual((await api(instance, 'config')).active_variable_namespaces, [namespace]);
    await openTool(page, '#workflow', mobile);
    await page.locator('form[data-node="set_variable"] select').selectOption(namespace);
    await openTool(page, '#script-studio', mobile);
    await page.locator('.script-studio').getByLabel('输出方式').selectOption(namespace);
    await page.locator('.script-studio').getByLabel('输出方式').selectOption('');
    await openTool(page, '#variables', mobile);
    const scope = page.getByLabel('命名空间', {exact:true});
    const ready = page.waitForResponse(response => response.url().includes('view=keys&namespace=' + namespace + '&preview=1'));
    await scope.selectOption(namespace);
    await ready;
    await page.getByText('当前命名空间没有变量。', {exact:true}).waitFor({state:'attached'});
    await page.getByRole('button', {name:'新建变量', exact:true}).click();
    await page.getByLabel('变量名', {exact:true}).fill('sample');
    await page.getByLabel('JSON 类型').selectOption('number');
    await page.getByLabel('变量 JSON 值').fill('9007199254740993');
    await page.getByRole('button', {name:'设置值', exact:true}).click();
    await page.getByText('变量已写入。', {exact:true}).waitFor();
    assert.equal((await api(instance, query)).variable.value_json, '9007199254740993');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await restart();
    assert.equal((await api(instance, query)).variable.value_json, '9007199254740993');
    await settings.click();
    await list.getByText('已启用', {exact:true}).waitFor();
    if (process.argv[3]) {
      await add.scrollIntoViewIfNeeded();
      await page.screenshot({path:path.join(process.argv[3], 'variable-namespace-' + width + '.png'), animations:'disabled'});
    }
    await remove.click();
    await page.keyboard.press('Escape');
    assert.equal(await remove.evaluate(node => document.activeElement === node), true);
    if (mobile) await remove.tap();
    else await remove.press('Enter');
    await acceptAction(page, '移除命名空间');
    await save(422);
    await page.getByText(/请先删除该域中的变量/).waitFor();
    await api(instance, 'variables', 'POST', JSON.stringify({operation:'delete', namespace, key:'sample'}));
    await save(200);
    await api(instance, query, 'GET', undefined, 403);
    const removed = await api(instance, 'config');
    const readded = await api(instance, 'save', 'POST', JSON.stringify({revision:removed.revision,
      config:{...removed.config,variable_namespaces:[namespace]}}));
    assert.equal(readded.application, 'restart');
    assert.equal(readded.restart_required, true);
    assert.equal((await api(instance, 'config')).application, 'restart');
    await api(instance, 'reload', 'POST', JSON.stringify({revision:readded.revision}), 422);
    await api(instance, query, 'GET', undefined, 403);
    await api(instance, 'save', 'POST', JSON.stringify({revision:readded.revision,
      config:{...readded.config,variable_namespaces:[]}}));
    await restart();
    await api(instance, query, 'GET', undefined, 403);
    assert.equal((await api(instance, 'variables?view=namespaces')).namespaces.length, 3);
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
    await stop(instance);
  }
}

async function exerciseHistory(browser, binary, root, configFile, width) {
  const mobile = width < 600;
  const opts = {port:await unusedPort(), codeFile:'history-login'};
  await fs.writeFile(path.join(root, opts.codeFile), randomBytes(16).toString('hex'), {mode:0o600});
  const page = await browser.newPage({viewport:{width,height:mobile ? 844 : 900}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(12000);
  const policy = page.getByRole('switch', {name:'重启后保留此命名空间历史',exact:true});
  const rows = page.locator('.variables-history li');
  const changes = 'variables?view=changes&namespace=business';
  let instance;
  const post = command => api(instance, 'variables', 'POST', typeof command === 'string' ? command : JSON.stringify(command));
  async function toggle(enabled) {
    assert.equal(await policy.isChecked(), !enabled);
    await policy.press('Space');
    const dialog = page.locator('dialog.action-dialog[open]');
    await dialog.waitFor();
    await page.keyboard.press('Escape');
    await dialog.waitFor({state:'detached'});
    assert.equal(await policy.isChecked(), !enabled);
    assert.ok(await policy.evaluate(node => document.activeElement === node));
    if (mobile) await policy.tap();
    else await policy.press('Space');
    await acceptAction(page, enabled ? '保留变量变更历史' : '关闭变量历史留存');
    await page.getByText(enabled ? '已开启历史留存。' : '已从快照移除此命名空间的历史。', {exact:true}).waitFor();
    assert.equal(await policy.isChecked(), enabled);
    await checkControlGeometry(page, true);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  try {
    instance = await start(binary, root, configFile, opts);
    await openVariables(page, instance, mobile);
    await page.getByLabel('命名空间', {exact:true}).selectOption('business');
    if (mobile) await page.getByRole('navigation', {name:'变量中心视图'}).getByRole('button', {name:'历史'}).tap();
    await page.getByText('最近变更目前仅存于内存。', {exact:true}).waitFor();
    await page.getByRole('button', {name:'观察变更',exact:true}).click();
    await page.getByText(/正在观察/).waitFor();
    for (const enabled of [true, false]) {
      await post({operation:'history_persistence', namespace:'business', enabled});
      await page.getByRole('switch', {name:'重启后保留此命名空间历史',checked:enabled}).waitFor();
    }
    await post({operation:'set',namespace:'business',key:'unarchived',type:'bool',value:true,ttl_seconds:120});
    await rows.filter({hasText:'unarchived'}).waitFor();
    await toggle(true);
    await post('{"operation":"set","namespace":"business","key":"counter","type":"number","value":9007199254740993,"ttl_seconds":120}');
    await post({operation:'delete',namespace:'business',key:'counter'});
    await post({operation:'set',namespace:'camera',key:'unrelated',type:'string',value:'&'.repeat(3000),ttl_seconds:120});
    await rows.filter({hasText:'counter · 删除'}).waitFor();
    const before = await api(instance, changes);
    assert.equal(before.history_persistent, true);
    assert.deepEqual(before.changes.map(change => change.operation), ['set','set','delete']);
    await stop(instance);
    instance = await start(binary, root, configFile, opts);
    const after = await api(instance, changes);
    assert.notEqual(after.epoch, before.epoch);
    assert.equal(after.history_persistent, true);
    assert.deepEqual(after.changes.map(change => change.operation), ['set','delete']);
    assert.equal(after.changes[0].value.value_json, '9007199254740993');
    await api(instance, 'variables?namespace=business&key=counter', 'GET', undefined, 404);
    const camera = await api(instance, 'variables?view=changes&namespace=camera');
    assert.equal(camera.history_persistent, false);
    assert.deepEqual(camera.changes, []);
    assert.equal((await api(instance, 'variables?namespace=camera&key=unrelated')).variable.value, '&'.repeat(3000));
    await page.getByText(/部分记录.*正在观察/).waitFor();
    assert.equal(await rows.count(), 2);
    assert.equal(await rows.locator('pre').innerText(), '9007199254740993');
    await post({operation:'set',namespace:'business',key:'resumed',type:'number',value:35,ttl_seconds:120});
    await rows.filter({hasText:'resumed'}).waitFor();
    assert.equal(await rows.count(), 3);
    if (process.argv[3]) {
      await page.screenshot({path:path.join(process.argv[3], 'variable-history-' + width + '.png'), animations:'disabled', fullPage:true});
    }
    await toggle(false);
    assert.equal(await rows.count(), 3, 'disabling disk retention preserves transient rows');
    await page.getByRole('button', {name:'停止观察',exact:true}).click();
    await stop(instance);
    instance = await start(binary, root, configFile, opts);
    const cleared = await api(instance, changes);
    assert.equal(cleared.history_persistent, false);
    assert.deepEqual(cleared.changes, []);
    assert.equal((await api(instance, 'variables?namespace=business&key=resumed')).variable.value, 35);
    await exerciseReadback(page, instance, mobile, configFile + '.streambridge-variables.json.pending');
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
    await stop(instance);
  }
}

async function main() {
  const binary = path.resolve(process.argv[2] || 'bin/streambridge');
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-variables-policy-'));
  const configFile = path.join(root, 'gateway.yaml');
  const data = configFile + '.streambridge-variables.json';
  let instance;
  let browser;
  try {
    await fs.writeFile(configFile, [
      'schema_version: 1', 'log_level: error', 'variable_persistence: false',
      'rtsp_listen: 127.0.0.1:' + await unusedPort(), 'sources:', '  - id: local',
      '    url: rtsp://127.0.0.1:1/source', '    on_demand: true', '    rtsp_outputs:',
      '      - path: /local', '        username: ${VARIABLE_FIXTURE_USER}', '        password: ${VARIABLE_FIXTURE_PASSWORD}', ''
    ].join('\n'), {mode:0o600});
    browser = await chromium.launch({headless:true, executablePath:process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH, args:['--no-sandbox']});
    instance = await start(binary, root, configFile);
    assert.equal((await api(instance, 'status')).variable_persistence, 'memory');
    await exercise(browser, instance, 1366, false, true);
    assert.equal((await api(instance, 'config')).config.variable_persistence, true);
    assert.equal((await api(instance, 'status')).variable_persistence, 'memory');
    await stop(instance);
    instance = await start(binary, root, configFile);
    assert.equal((await api(instance, 'status')).variable_persistence, 'active');
    const {variable} = await api(instance, 'variables', 'POST', '{"operation":"set","key":"fixture","type":"number","value":9007199254740993,"ttl_seconds":120}');
    if (process.platform !== 'win32') assert.equal((await fs.stat(data)).mode & 0o777, 0o600);
    const edit = await start(binary, root, configFile, {standalone:true,codeFile:'edit-code'});
    try {
      assert.equal((await api(edit, 'status')).variable_persistence, 'standalone');
      await api(edit, 'variables?key=fixture', 'GET', undefined, 404);
    } finally { await stop(edit); }
    await stop(instance);
    instance = await start(binary, root, configFile);
    assert.deepEqual((await api(instance, 'variables?key=fixture')).variable, variable);
    await exercise(browser, instance, 390, true, false);
    assert.equal((await api(instance, 'config')).config.variable_persistence, false);
    assert.equal((await api(instance, 'status')).variable_persistence, 'active');
    await stop(instance);
    instance = await start(binary, root, configFile);
    assert.equal((await api(instance, 'status')).variable_persistence, 'memory');
    await assert.rejects(fs.stat(data), {code:'ENOENT'});
    await stop(instance);
    const yaml = await fs.readFile(configFile, 'utf8');
    await fs.writeFile(configFile, yaml.replace(/^variable_persistence: false$/m, 'variable_persistence: true'));
    instance = await start(binary, root, configFile);
    assert.equal((await api(instance, 'status')).variable_persistence, 'active');
    await api(instance, 'variables?key=fixture', 'GET', undefined, 404);
    await stop(instance);
    for (const width of [1366, 390]) {
      await exerciseNamespaces(browser, binary, root, configFile, width);
      await exerciseHistory(browser, binary, root, configFile, width);
    }
    console.log('Variable persistence: desktop and mobile configuration, private snapshots, restart, namespace declaration and revocation, namespace history, reconnection, readback, lost and delayed acknowledgements, failed snapshot, exact history recovery after concurrent writes, standalone isolation and disabling passed');
  } finally {
    await stop(instance);
    await browser?.close();
    await fs.rm(root, {recursive:true,force:true});
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
