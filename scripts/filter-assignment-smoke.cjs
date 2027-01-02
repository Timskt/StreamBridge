'use strict';

// Exercise the embedded workbench against Standard edit on loopback. It never
// starts the gateway or opens a camera, registrar or publication connection.
const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const readline = require('node:readline');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const executable = path.resolve(process.argv[2] || path.join(__dirname, '../bin/streambridge'));
const artifacts = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
const button = (root, name) => root.getByRole('button', {name, exact: true});
let phase = '启动';

function fixture(marker) {
  const pull = (path, filter = '') => ({path, filter, username: 'reader', password: '$' + '{SB_VIEWER_PASSWORD}'});
  return {
    schema_version: 1, filter_max_workers: 2, rtsp_listen: '127.0.0.1:8554',
    sip: {listen_address: '127.0.0.1:15060', advertised_ip: '127.0.0.1'},
    filters: [
      {id: 'main', layers: [{type: 'sharpen'}]}, {id: 'old', layers: [{type: 'hflip'}]},
      {id: 'masked', layers: [{type: 'mask', full_frame: true}]},
      {id: 'private', layers: [{type: 'eq'}], director_scenes: [
        {id: 'entrance', audio: 'camera', layers: [{type: 'mosaic', width: 96, height: 64}]}]},
      {id: 'pan', director_scenes: [640, 320].map(size => ({id: 'crop-' + size, audio: 'camera',
        layers: [{type: 'crop', width: size, height: size / 2}]}))}
    ],
    digital_cruises: [{source: 'north', filter: 'pan', presets: ['crop-640','crop-320'], interval_seconds: 15, enabled: true}],
    sources: [
      {id: 'north', url: '$' + '{SB_INPUT_URL}', targets: [{id: 'gate', server: '127.0.0.1:15061',
        server_id: 'server', domain: 'local', device_id: 'device', channel_id: 'channel', username: 'operator', password: marker}],
        rtsp_outputs: [pull('/north/live'), pull('/north/lobby', 'old'), pull('/north/mask', 'masked'), pull('/north/tiles', 'private'),
          {...pull('/north/off'), disabled: true}, pull('/north/pan', 'pan'),
          {id: 'uplink', publish_url: 'rtsp://127.0.0.1:8558/' + marker}],
        srt_outputs: [{id: 'backhaul', url: '$' + '{SB_SRT_URL}', filter: 'old'}],
        whip_outputs: [{id: 'north-web', url: 'http://127.0.0.1:8081/whip?key=' + marker}]},
      {id: 'south', url: 'rtsp://127.0.0.1:8555/south', rtsp_outputs: [pull('/south/live', 'main')],
        whip_outputs: [{id: 'south-web', url: '$' + '{SB_WHIP_URL}'}]},
      {id: 'idle', url: 'rtsp://127.0.0.1:8555/idle', disabled: true, rtsp_outputs: [pull('/idle')]},
      {id: 'wall', composite: {sources: ['north', 'south'], columns: 2, width: 1280, height: 720, fps: 12, bitrate_kbps: 900},
        rtsp_outputs: [pull('/wall')]},
      {id: 'viewer', virtual_source: {clock: 'viewer', file: 'sample.mp4'}, rtsp_outputs: [pull('/viewer')]},
      {id: 'relay', virtual_source: {playlist: [{source: 'south', filter: 'main', duration_ms: 3000}]},
        rtsp_outputs: [pull('/relay')]},
      {id: 'east', url: 'rtsp://127.0.0.1:8555/east',
        rtsp_outputs: Array.from({length: 12}, (_, index) => pull('/east/gate-' + (index + 1)))}
    ]
  };
}

function addressOf(child) {
  return new Promise((resolve, reject) => {
    const lines = readline.createInterface({input: child.stdout});
    const timer = setTimeout(reject, 10000);
    child.once('error', reject);
    child.once('close', () => { clearTimeout(timer); reject(); });
    lines.on('line', value => {
      if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(value)) return;
      clearTimeout(timer);
      lines.close();
      resolve(value);
    });
  });
}

async function login(page, address, code) {
  await page.goto(address);
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
}

async function exercise(browser, width, height) {
  const directory = await fs.mkdtemp(path.join(os.tmpdir(), 'sb-assignment-'));
  const file = path.join(directory, 'gateway.yaml');
  const codeFile = path.join(directory, 'editor.code');
  const viewerFile = path.join(directory, 'viewer.code');
  const marker = randomUUID(), viewer = randomUUID();
  const original = JSON.stringify(fixture(marker));
  const mobile = width < 600;
  const page = await browser.newPage({viewport: {width, height}, isMobile: mobile, hasTouch: mobile, serviceWorkers: 'block'});
  const errors = [];
  const activate = node => mobile ? node.tap() : node.click();
  const dialog = page.locator('dialog.assignment-picker');
  const source = dialog.getByLabel('按来源筛选');
  const protocol = dialog.getByLabel('按协议筛选');
  const search = dialog.getByRole('searchbox');
  const review = button(dialog, '核对分配');
  const commit = button(dialog, '校验并写入草稿');
  const all = button(dialog, '全选筛选结果');
  const open = button(page, '批量分配');
  const undo = button(page, '撤销批量分配');
  const template = 'preset-clarity';
  async function visit(id) {
    if (mobile) await activate(page.locator('#nav-toggle'));
    await activate(page.locator('#' + id));
    if (id === 'director') await activate(page.locator('#director-assignments > summary'));
  }
  async function inspect(name) {
    const issues = await dialog.evaluate((root, mobile) => {
      const problems = [];
      for (const node of [root, ...root.querySelectorAll('.assignment-output, button, select, input[type=search], .assignment-body, .assignment-list')]) {
        const rect = node.getBoundingClientRect();
        if (!rect.width) continue;
        if (node.scrollWidth > node.clientWidth + 1 || rect.left < 0 || rect.right > innerWidth ||
            mobile && node.matches('label, button, select, input') && (rect.width < 44 || rect.height < 44)) {
          problems.push(node.tagName + ' ' + node.className);
        }
      }
      return problems;
    }, mobile);
    assert.deepEqual(issues, []);
    const dom = await dialog.evaluate(node => node.outerHTML);
    assert.ok(!dom.includes(marker) && !dom.includes('SB_SRT_URL') && !dom.includes('127.0.0.1') && !dom.includes('operator'));
    if (artifacts) {
      if (mobile) await page.waitForTimeout(250); // Allow the touch indicator to fade.
      await page.screenshot({animations:'disabled', path: path.join(artifacts, 'assignment-' + name + '-' + width + '.png')});
    }
  }
  async function bindings() {
    return page.evaluate(() => config.sources.map(entry => directFilterOutputs(entry).map(output => output.filter || '')));
  }
  async function selectSeven() {
    await activate(open);
    assert.equal(await dialog.locator('.assignment-feedback').textContent(), '已选 0 路');
    assert.ok(await source.evaluate(node => document.activeElement === node));
    await source.selectOption('north');
    await activate(all);
    await protocol.selectOption('WHIP');
    await source.selectOption('south');
    await activate(all);
    assert.match(await dialog.locator('.assignment-feedback').textContent(), /已选 7 路.*筛选外 6 路/);
    await activate(review);
    assert.ok(await commit.isEnabled());
    assert.match(await dialog.locator('.assignment-summary').textContent(), /2 个来源.*新增 2 个.*替换 2 路/);
    assert.equal(await dialog.getByRole('listitem').count(), 7);
    assert.equal(await dialog.getByRole('listitem').filter({hasText:'原模板 · old'}).count(), 2);
  }
  async function finish() {
    await activate(commit);
    await dialog.waitFor({state:'hidden'});
    await undo.waitFor();
    assert.ok(await open.evaluate(node => document.activeElement === node));
  }
  async function rejectChanges(reason) {
    await activate(commit);
    await dialog.locator('.assignment-feedback.danger').filter({hasText:reason}).waitFor();
    await activate(button(dialog, '关闭'));
    assert.ok(await open.evaluate(node => document.activeElement === node));
  }
  let child, closed, leaked = false;
  page.setDefaultTimeout(5500);
  page.on('pageerror', error => errors.push(error.name));
  page.on('request', request => {
    if (request.postData()?.includes(marker)) leaked = true;
  });
  try {
    phase = width + ' · 登录';
    await fs.writeFile(file, original, {mode:0o600});
    await fs.writeFile(viewerFile, viewer, {mode:0o600});
    child = spawn(executable, ['edit', '--config', file, '--web-port', '0', '--web-code-file', codeFile,
      '--web-readonly-login-file', viewerFile], {cwd: directory, stdio:['ignore','pipe','ignore'],
      env: {SystemRoot: process.env.SystemRoot, PATH: process.env.PATH}});
    closed = new Promise(resolve => child.once('close', resolve));
    const address = await addressOf(child);
    const code = (await fs.readFile(codeFile, 'utf8')).trim();
    await login(page, address, code);
    await visit('filters');
    const before = await bindings();
    phase = width + ' · 预设、分页、搜索与保护';
    await activate(button(page, '浏览预设'));
    await activate(page.locator('.preset-card').filter({hasText:'轻量细节增强'}));
    await activate(button(page, '创建可编辑副本'));
    if (!mobile) {
      // An unapplied edit to the mask layer must not erase the loaded protection.
      await page.evaluate(() => { config.filters.find(item => item.id === 'masked').layers[0].disabled = true; });
    }
    await activate(open);
    await inspect('picker');
    for (const reason of ['隐私保护', '输出已停用', '已绑定数字巡航']) {
      const rows = dialog.locator('label').filter({hasText: reason});
      assert.equal(await rows.count(), reason === '隐私保护' ? 2 : 1);
      assert.equal(await rows.locator('input:enabled').count(), 0);
    }
    await button(dialog,'下一页').press('Enter');
    assert.ok(await dialog.locator('.assignment-list').evaluate(node => document.activeElement === node));
    for (const reason of ['来源已停用', '拼接仅支持原画', '独立点播仅支持原画', '节目已有处理分支']) {
      assert.ok(await dialog.locator('label').filter({hasText:reason}).locator('input').isDisabled());
    }
    await search.fill('east');
    await activate(all);
    assert.match(await dialog.locator('.assignment-feedback').textContent(), /已选 12 路/);
    await activate(review);
    assert.equal(await dialog.getByRole('listitem').count(), 10);
    await activate(button(dialog,'下一页'));
    assert.equal(await dialog.getByRole('listitem').count(), 2);
    await activate(button(dialog, '返回修改'));
    await activate(button(dialog,'下一页'));
    assert.equal(await dialog.locator('input:checked').count(), 2);
    await activate(dialog.locator('label').last());
    assert.match(await dialog.locator('.assignment-feedback').textContent(), /已选 11 路/);
    await activate(button(dialog, '清空选择'));
    assert.ok(await review.isDisabled());
    await dialog.getByRole('checkbox').last().press('Space');
    assert.match(await dialog.locator('.assignment-feedback').textContent(), /已选 1 路/);
    await search.fill('unknown');
    assert.equal(await dialog.getByRole('checkbox').count(), 0);
    await page.keyboard.press('Escape');
    await dialog.waitFor({state: 'hidden'});
    if (!mobile) {
      await page.evaluate(() => { delete config.filters.find(item => item.id === 'masked').layers[0].disabled; });
    }
    assert.ok(await open.evaluate(node => document.activeElement === node));
    assert.deepEqual(await bindings(), before);
    phase = width + ' · 跨来源选择、复核与撤销';
    await selectSeven();
    await inspect('review');
    await activate(button(dialog, '返回修改'));
    await search.fill('south-web');
    assert.ok(await dialog.getByRole('checkbox').isChecked());
    await activate(review);
    await finish();
    const assigned = await bindings();
    assert.deepEqual(assigned[0], [template,template,template,'masked','private','','pan',template,template,template]);
    assert.deepEqual(assigned[1], ['main',template]);
    assert.deepEqual(assigned.slice(2), before.slice(2));
    assert.ok(await fs.readFile(file,'utf8') === original);
    await page.getByLabel('帧率上限（fps）').fill('16');
    if (!mobile) {
      phase = '改绑冲突时保留整份草稿';
      const first = page.locator('[data-field=filter]').first();
      await first.selectOption('main');
      await activate(undo);
      await page.locator('#notice.error').filter({hasText:'已保留当前草稿'}).waitFor();
      const conflict = await bindings();
      assert.equal(conflict[0][0], 'main');
      assert.deepEqual(conflict[0].slice(1), assigned[0].slice(1));
      await first.selectOption(template);
    }
    await activate(undo);
    assert.deepEqual(await bindings(), before);
    assert.equal(await page.getByLabel('帧率上限（fps）').inputValue(), '16');
    if (!mobile) {
      phase = '无效配置和磁盘版本冲突';
      await page.getByLabel('帧率上限（fps）').fill('121');
      await selectSeven();
      await rejectChanges('配置校验失败');
      assert.deepEqual(await bindings(), before);
      await page.getByLabel('帧率上限（fps）').fill('16');
      await selectSeven();
      await fs.writeFile(file, original + '\n');
      await rejectChanges('配置版本已变化');
      await fs.writeFile(file, original);
      assert.deepEqual(await bindings(), before);
      phase = '选择后替换同名同值的目标对象';
      await selectSeven();
      await page.evaluate(() => {
        const routes = config.sources[0].rtsp_outputs;
        routes[0] = structuredClone(routes[0]);
      });
      await rejectChanges('草稿已更改');
      assert.deepEqual(await bindings(), before);
      phase = '校验过程中的目标重排';
      const swap = () => page.evaluate(() => {
        const routes = config.sources[0].rtsp_outputs;
        [routes[0], routes[1]] = [routes[1], routes[0]];
      });
      await selectSeven();
      await page.route('**/api/validate', async route => {
        const response = await route.fetch();
        await swap();
        await route.fulfill({response});
      }, {times:1});
      await rejectChanges('草稿已更改');
      await swap();
      assert.deepEqual(await bindings(), before);
      assert.ok(await undo.isHidden());
    }
    phase = width + ' · 场景、写盘、重登回读';
    await activate(page.locator('#theme'));
    await visit('director');
    await selectSeven();
    await inspect('director');
    await finish();
    assert.match(await page.locator('#director-assignments summary').innerText(), /当前模板 6 \/ 10 路/);
    await activate(button(page, '保存草稿'));
    await page.locator('#notice').filter({hasText:'已保存'}).waitFor();
    const yaml = await fs.readFile(file, 'utf8');
    assert.equal(yaml.split('filter: ' + template).length - 1, 7);
    assert.equal(yaml.split(marker).length - 1, 3);
    for (const name of ['SB_INPUT_URL','SB_VIEWER_PASSWORD','SB_SRT_URL','SB_WHIP_URL']) assert.ok(yaml.includes('$' + '{' + name + '}'));
    await activate(page.locator('#logout'));
    await login(page, address, code);
    await visit('filters');
    assert.deepEqual(await bindings(), assigned);
    assert.equal(await undo.count(), 0);
    phase = width + ' · 画质增强入口与已分配项';
    await activate(button(page, '调整画质'));
    await activate(open);
    await search.fill('south/live');
    assert.ok(await dialog.getByRole('checkbox').isDisabled());
    assert.match(await dialog.locator('label').innerText(), /已分配/);
    await activate(button(dialog, '关闭'));
    if (!mobile) {
      phase = '校验过程中锁屏';
      await activate(open);
      await source.selectOption('east');
      await activate(all);
      await activate(review);
      await page.route('**/api/validate', async route => {
        const response = await route.fetch();
        await page.evaluate(() => lock());
        await route.fulfill({response}).catch(() => {}); // lock aborts this request.
      }, {times:1});
      await activate(commit);
      await page.locator('#login').waitFor();
      assert.equal(await dialog.count(), 0);
      assert.ok(await page.evaluate(() => !config && !lastFilterAssignment && !dismissActionDialog));
      await page.locator('#code').fill(code);
      await activate(button(page, '登录'));
      await page.locator('#workspace').waitFor();
      await visit('filters');
      assert.deepEqual(await bindings(), assigned);
      assert.ok(await fs.readFile(file,'utf8') === yaml);
    }
    phase = width + ' · 只读权限与脱敏';
    await activate(page.locator('#logout'));
    await login(page, address, viewer);
    assert.ok(await page.locator('#filters').isHidden() && await page.locator('#director').isHidden());
    assert.equal(await open.count(),0);
    assert.deepEqual(errors,[]);
    assert.equal(leaked,false);
    console.log(JSON.stringify({width, saved:7, protected:2, errors:errors.length}));
  } finally {
    await page.close();
    if (child) {
      child.kill();
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      await closed;
      clearTimeout(timer);
    }
    await fs.rm(directory, {recursive:true,force:true});
  }
}

async function main() {
  if (artifacts) await fs.mkdir(artifacts, {recursive:true});
  const browser = await chromium.launch({executablePath: process.env.STREAMBRIDGE_TEST_BROWSER});
  try {
    for (const [width,height] of [[1366,768],[390,844],[320,568]]) await exercise(browser,width,height);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  const location = error?.stack?.match(/filter-assignment-smoke[.]cjs:[0-9]+/);
  console.error('批量分配验收失败 · ' + phase + (location ? ' · ' + location[0] : ''));
  process.exitCode = 1;
});
