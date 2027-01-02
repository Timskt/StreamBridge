'use strict';

// Standard or Lite-Web run --web. All listeners use loopback. Sources are on
// demand, targets disabled, and no playback or preview is requested.
const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const dgram = require('node:dgram');
const {once} = require('node:events');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');
const readline = require('node:readline');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const executable = path.resolve(process.argv[2] || path.join(__dirname, '../bin/streambridge'));
const artifacts = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
const button = (root, name) => root.getByRole('button', {name, exact:true});
let phase = '启动';

async function fixture() {
  const socket = dgram.createSocket('udp4');
  socket.bind(0, '127.0.0.1');
  await once(socket, 'listening');
  const port = socket.address().port;
  socket.close();
  await once(socket, 'close');
  return {schema_version:1, sip:{listen_address:'127.0.0.1:' + port, advertised_ip:'127.0.0.1'},
    sources:[{id:'lobby', url:'rtsp://127.0.0.1:1/lobby', on_demand:true, targets:[{
      disabled:true, id:'lobby-gb', server:'127.0.0.1:1', server_id:'local', domain:'local',
      device_id:'lobby-device', channel_id:'lobby-channel', username:randomUUID(), password:randomUUID()
    }]}]};
}

function addressOf(child) {
  return new Promise((resolve, reject) => {
    const lines = readline.createInterface({input:child.stdout});
    const timer = setTimeout(reject, 12000);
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

async function exercise(browser, width, height) {
  const mobile = width < 700;
  const page = await browser.newPage({viewport:{width, height}, hasTouch:mobile, isMobile:mobile, serviceWorkers:'block'});
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  const activate = node => mobile ? node.tap() : node.press('Enter');
  const id = name => page.locator('#' + name);
  const field = name => page.locator('#page [data-field=' + name + ']');
  const toggle = name => page.getByRole('switch', {name, exact:true});
  const undo = button(page, '撤销恢复默认');
  const reset = button(page, '恢复默认品牌');
  const directory = await fs.mkdtemp(path.join(os.tmpdir(), 'sb-first-run-'));
  const file = path.join(directory, 'gateway.yaml');
  const codeFile = path.join(directory, 'editor.code');
  const assets = path.join(directory, 'assets');
  const marker = randomUUID();
  const reference = '$' + '{SB_TEST_LOGIN}';
  const logos = ['control.png', 'public.png'];
  let child, closed;
  async function inspect(name) {
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    if (!artifacts) return;
    if (mobile) await page.waitForTimeout(240); // Let Chrome's tap marker fade.
    await page.screenshot({animations:'disabled', path:path.join(artifacts, 'first-run-' + width + '-' + name + '.png')});
  }
  async function nav(name) {
    if (mobile) await activate(id('nav-toggle'));
    await activate(id(name));
  }
  async function brand() {
    if (mobile) await activate(id('more-toggle'));
    await activate(id('brand-settings'));
    await page.locator('.brand-header button:enabled').filter({hasText:'恢复默认品牌'}).waitFor();
  }
  async function focused(key) {
    const result = await field(key).evaluate(input => {
      const rect = input.getBoundingClientRect();
      const toolbar = document.querySelector('.toolbar').getBoundingClientRect();
      return {
        focused: document.activeElement === input,
        top: rect.top, bottom: rect.bottom, toolbar: toolbar.bottom, height: innerHeight,
        hit: document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2) === input
      };
    });
    if (!result.focused || result.top < result.toolbar || result.bottom > result.height || !result.hit) {
      console.error('输入框检查', key, result);
    }
    assert.ok(result.focused);
    assert.ok(result.top >= result.toolbar && result.bottom <= result.height);
    assert.ok(result.hit);
  }
  async function login() {
    await id('code').fill((await fs.readFile(codeFile, 'utf8')).trim());
    await activate(button(page, '登录'));
    await page.locator('.source-status[data-source=lobby]').waitFor();
  }
  async function save() {
    await activate(id('save'));
    await id('notice').filter({hasText:'已保存'}).waitFor();
    assert.equal(await id('edit-state').innerText(), '已保存 · 待应用');
  }
  async function apply() {
    await activate(id('reload'));
    await id('notice').filter({hasText:'配置已应用'}).waitFor();
    assert.equal(await id('edit-state').textContent(), '已应用');
  }
  try {
    phase = width + ' · 只在本机启动';
    await fs.mkdir(assets);
    for (const [index, file] of logos.entries()) {
      const png = await page.evaluate(index => {
        const canvas = document.createElement('canvas');
        canvas.width = canvas.height = 24;
        const ctx = canvas.getContext('2d');
        ctx.fillStyle = index ? 'blue' : 'teal';
        ctx.fillRect(0, 0, 24, 24);
        return canvas.toDataURL().split(',')[1];
      }, index);
      await fs.writeFile(path.join(assets, file), Buffer.from(png, 'base64'));
    }
    const original = JSON.stringify(await fixture());
    await fs.writeFile(file, original, {mode:0o600});
    child = spawn(executable, ['run', '--web', '--config', file, '--web-port', '0', '--web-code-file', codeFile], {
      stdio:['ignore', 'pipe', 'ignore'], cwd:directory,
      env:{SystemRoot:process.env.SystemRoot, PATH:process.env.PATH, STREAMBRIDGE_ASSETS:assets, SB_TEST_LOGIN:marker}
    });
    closed = new Promise(resolve => child.once('close', resolve));
    await page.goto(await addressOf(child));
    await inspect('login');
    await login();
    await inspect('status');
    const standard = await id('filters').evaluate(node => !node.hidden);
    phase = width + ' · 新增按需摄像机';
    await nav('add-source');
    if (standard) await activate(page.locator('dialog.source-types [data-kind=camera]'));
    await focused('id');
    await field('id').fill('entrance');
    await field('url').fill('rtsp://127.0.0.1:1/entrance');
    await toggle('按需拉流').check();
    await activate(button(page, 'GB28181 目标 (0)'));
    for (const n of [1, 2]) {
      phase = width + ' · 新增第 ' + n + ' 个 GB 目标';
      await activate(button(page, '新增目标'));
      await focused('id');
      assert.ok(await toggle('启用此视频源').isChecked());
      await inspect('target-' + n);
      await toggle('启用此平台').uncheck();
      const values = {id:'gate-' + n, server:'127.0.0.1:1', server_id:'server-' + n, domain:'local', device_id:'device-' + n,
        username:'user-' + n, password:n === 1 ? reference : randomUUID()};
      if (n === 2) values.channel_id = 'channel-2';
      for (const [key, value] of Object.entries(values)) await field(key).fill(value);
    }
    phase = width + ' · 从第二个目标保存时定位首个缺项';
    await activate(id('save'));
    await focused('channel_id');
    assert.equal(await field('id').inputValue(), 'gate-1');
    assert.equal(await page.getByRole('textbox', {name:'通道 ID', exact:true}).count(), 1);
    assert.equal(await field('channel_id').getAttribute('aria-invalid'), 'true');
    const error = id(await field('channel_id').getAttribute('aria-describedby'));
    assert.match(await error.innerText(), /第 1 个.*通道 ID/);
    await inspect('error');
    assert.ok(await fs.readFile(file, 'utf8') === original);
    await field('channel_id').fill('channel-1');
    assert.equal(await error.count(), 0);
    assert.equal(await field('channel_id').getAttribute('aria-invalid'), null);
    assert.equal(await field('password').inputValue(), reference);
    if (!mobile) {
      phase = width + ' · 跨目标定位其余必填项';
      for (const key of ['id', 'server', 'server_id', 'domain', 'device_id', 'username', 'password']) {
        const originalValue = await field(key).inputValue();
        await field(key).fill('');
        await page.getByLabel('选择 GB28181 目标').selectOption({index:1});
        await activate(id('save'));
        await focused(key);
        assert.ok(await id('gb-field-error').isVisible());
        await field(key).fill(originalValue);
      }
      assert.ok(await fs.readFile(file, 'utf8') === original);
    }
    phase = width + ' · 保存、应用并查看运行状态';
    await save();
    await inspect('saved');
    await apply();
    // Existing GB credentials retain their saved value when left blank,
    // including a visible environment reference cleared in the draft.
    assert.equal(await field('username').inputValue(), '');
    assert.equal(await field('password').inputValue(), reference);
    await field('password').fill('');
    await nav('status');
    const source = page.locator('.source-status[data-source=entrance]');
    await source.waitFor();
    for (const id of ['gate-1', 'gate-2']) assert.ok((await source.innerText()).includes(id));
    await inspect('applied');
    phase = width + ' · 编辑、重置、撤销、恢复双 Logo';
    await brand();
    const values = {name:'入口值守台', accent:'#275474', login_name:'访客中心', login_title:'值班登录', login_description:'请输入登录码'};
    for (const [key, value] of Object.entries(values)) await field(key).fill(value);
    await field('theme').selectOption('dark');
    await field('density').selectOption('compact');
    const picks = page.locator('.branding-logo-picker select');
    if (standard) {
      for (const [i, file] of logos.entries()) await picks.nth(i).selectOption(file);
    }
    await activate(reset);
    assert.equal(await field('name').inputValue(), '');
    await inspect('reset');
    await activate(undo);
    assert.ok(await id('reload').isDisabled());
    for (const [key, value] of Object.entries({...values, theme:'dark', density:'compact'})) assert.equal(await field(key).inputValue(), value);
    if (standard) {
      for (const [i, file] of logos.entries()) assert.equal(await picks.nth(i).inputValue(), file);
      await page.locator('.login-sample img.brand-logo').waitFor();
      await page.locator('.workspace-sample img.brand-logo').waitFor();
    }
    assert.ok(await page.locator('html.dark[data-density=compact]').count());
    await inspect('undo');
    phase = width + ' · 已保存待应用时撤销，避免丢失应用状态';
    await save();
    await page.locator('.brand-header button:enabled').filter({hasText:'恢复默认品牌'}).waitFor();
    await activate(reset);
    await activate(undo);
    assert.ok(await id('reload').isEnabled());
    assert.equal(await id('edit-state').textContent(), '已保存 · 待应用');
    await apply();
    const yaml = await fs.readFile(file, 'utf8');
    assert.ok(yaml.includes(reference) && !yaml.includes(marker));
    phase = width + ' · 锁定、重新登录和草稿失效';
    await activate(id('logout'));
    await login();
    await brand();
    assert.equal(await field('name').inputValue(), values.name);
    assert.equal(await undo.count(), 0);
    await activate(reset);
    await field('name').fill('监'.repeat(33));
    assert.equal(await undo.count(), 0);
    assert.ok(await reset.isEnabled());
    await activate(reset);
    await activate(undo);
    assert.ok(await field('name').evaluate(input => input.validity.customError));
    assert.deepEqual(errors, []);
    console.log((standard ? 'Standard' : 'Lite-Web') + ' ' + width + '×' + height + ' 通过');
  } finally {
    await page.close();
    if (child) {
      child.kill();
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      await closed;
      clearTimeout(timer);
    }
    await fs.rm(directory, {recursive:true, force:true});
  }
}

async function main() {
  if (artifacts) await fs.mkdir(artifacts, {recursive:true});
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER});
  try {
    for (const [width, height] of [[1366, 768], [390, 844], [320, 568]]) await exercise(browser, width, height);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  // Browser errors may include field values. Only report the test location.
  const line = error?.stack?.match(/first-run-smoke\.cjs:(\d+)/)?.[1];
  console.error('首次配置回归失败 · ' + phase + (line ? ' · 行 ' + line : ''));
  process.exitCode = 1;
});
