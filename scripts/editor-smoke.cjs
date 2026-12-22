'use strict';

// Run with Node.js, playwright and its Chromium installed:
// node scripts/editor-smoke.cjs [path/to/streambridge]
const {spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const fs = require('node:fs/promises');
const os = require('node:os');
const path = require('node:path');

// Playwright debug traces can include the temporary login code.
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

const root = path.resolve(__dirname, '..');
const binary = process.platform === 'win32' ? 'streambridge.exe' : 'streambridge';
const executable = path.resolve(process.argv[2] || path.join(root, 'bin', binary));
const layers = ['text', 'clock', 'image', 'mask', 'box', 'mosaic', 'blur', 'eq',
  'rotate', 'hflip', 'vflip', 'crop', 'sharpen', 'denoise', 'dehaze'];
let phase = '启动 Chromium';

function check(ok) {
  if (!ok) throw new Error();
}

function editorAddress(child) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(reject, 10000);
    let output = '';
    child.once('error', reject);
    child.once('close', () => {
      clearTimeout(timer);
      reject();
    });
    child.stdout.setEncoding('utf8').on('data', chunk => {
      output += chunk;
      const match = output.match(/^配置与状态页面\r?\n(http:\/\/127\.0\.0\.1:\d+)\r?\n/m);
      if (match) {
        clearTimeout(timer);
        resolve(match[1]);
      }
    });
  });
}

const button = (scope, name) => scope.getByRole('button', {name, exact: true});

async function clickMenu(page, toggle, action) {
  if (await page.locator(toggle).isVisible()) await page.locator(toggle).click();
  await page.locator(action).click();
}

async function success(page, text) {
  await page.locator('#notice.success').filter({hasText: text}).waitFor();
}

async function login(page, code, marker) {
  check(await page.locator('#code').inputValue() === '');
  await page.locator('#code').fill(code);
  const [response] = await Promise.all([
    page.waitForResponse('**/api/config'),
    page.locator('#signin button[type=submit]').click()
  ]);
  const body = await response.text();
  check(!body.includes(marker) && !body.includes(code));
  await page.locator('#workspace').waitFor();
  check(await page.locator('#reload').isHidden());
  check(await page.locator('#sources button').count() === 2);
}

async function settings(page) {
  phase = '摄像机重连、GB 目标和凭据脱敏';
  await page.locator('[data-field=min_seconds]').fill('3');
  await button(page, 'GB28181 目标 (2)').click();
  await page.getByLabel('选择 GB28181 目标').selectOption({index: 1});
  const password = page.locator('[data-field=password]');
  check(await password.inputValue() === '');
  check(await password.getAttribute('placeholder') === '已设置 · 留空保留');
  await page.locator('[data-field=name]').fill('Camera B');
  phase = 'SIP、RTP 和低配参数';
  await clickMenu(page, '#nav-toggle', '#network');
  await page.locator('[data-field=listen_address]').fill('127.0.0.1:5061');
  await page.locator('[data-field=rtp_port_min]').fill('30010');
  await page.getByLabel('资源模式').selectOption('极简');
  await button(page, '填入建议值').click();
  await success(page, '资源参数已填入');
  check(await page.locator('[data-field=memory_limit_mib]').inputValue() === '64');
  check(await page.locator('[data-field=max_procs]').inputValue() === '1');
  check(await page.locator('[data-field=filter_max_workers]').inputValue() === '1');
}

async function download(page, name, click) {
  const [file] = await Promise.all([page.waitForEvent('download'), click()]);
  check(file.suggestedFilename() === name);
  return fs.readFile(await file.path());
}

async function addLayers(page) {
  await button(page, '新增模板').click();
  const picker = page.getByLabel('新图层类型');
  const list = page.locator('.layer-list button');
  const editor = page.locator('.layer-editor');
  check(await picker.locator('option').count() === layers.length);
  for (const [index, type] of layers.entries()) {
    phase = '添加图层 ' + type;
    await picker.selectOption(type);
    await button(page, '添加图层').click();
    check(await list.count() === index + 1);
    check(await list.last().getAttribute('aria-current') === 'true');
    check(await editor.locator('h3').innerText() === await picker.locator('option:checked').innerText());
    if (type === 'text') await editor.locator('textarea').fill('StreamBridge 本地测试');
    if (type === 'image') await editor.getByPlaceholder('logo.png').fill('logo.png');
    if (type === 'mask') {
      await editor.locator('canvas').click({position: {x: 100, y: 70}});
      check(Number(await editor.locator('[data-field=x]').inputValue()) > 0);
      check(Number(await editor.locator('[data-field=y]').inputValue()) > 0);
    }
    check(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  phase = '撤销、重做、排序、锁定、复制和粘贴';
  await button(page, '撤销').click();
  check(await list.count() === layers.length - 1);
  await button(page, '重做').click();
  check(await list.count() === layers.length);
  await button(editor, '上移').click();
  check(await list.nth(layers.length - 2).getAttribute('aria-current') === 'true');
  await button(editor, '下移').click();
  await button(editor, '锁定').click();
  check(await button(editor, '删除').isDisabled());
  await button(editor, '解锁').click();
  check(await button(editor, '删除').isEnabled());
  const enabled = page.locator('.layer-list [role=switch]').last();
  await enabled.click();
  check(!await enabled.isChecked());
  await enabled.click();
  check(await enabled.isChecked());
  await button(page, '复制').click();
  await button(page, '粘贴').click();
  check(await list.count() === layers.length + 1);
  await button(page, '撤销').click();
  check(await list.count() === layers.length);
}

async function exercise(page, address, config, code, marker) {
  phase = '登录和主题切换';
  await page.goto(address);
  await login(page, code, marker);
  check(await page.locator('html.dark').count() === 0);
  await page.locator('#theme').click();
  check(await page.locator('html.dark').count() === 1);
  await settings(page);
  phase = '打开滤镜模板';
  await clickMenu(page, '#nav-toggle', '#filters');
  await addLayers(page);

  phase = '分配输出、校验和预览变更';
  const target = page.locator('select[data-field=filter]').first();
  await target.selectOption('filter-1');
  await clickMenu(page, '#more-toggle', '#validate');
  await success(page, '配置结构校验通过');
  await clickMenu(page, '#more-toggle', '#preview');
  await success(page, '项变更');
  phase = '保存配置和环境变量引用';
  await page.locator('#save').click();
  await success(page, '已保存');
  check(await page.locator('#edit-state').innerText() === '已保存');
  const saved = await fs.readFile(config, 'utf8');
  check(saved.includes(marker) && !saved.includes(code));
  check(saved.includes('listen_address: 127.0.0.1:5061') && saved.includes('rtp_port_min: 30010'));
  check(saved.includes('name: Camera B') && saved.includes('min_seconds: 3'));
  check(saved.includes('${CAMERA_RTSP_URL}') && saved.includes('${GB28181_PASSWORD}'));

  phase = '刷新、重新登录和检查图层';
  await page.reload();
  await login(page, code, marker);
  check(await page.locator('[data-field=min_seconds]').inputValue() === '3');
  check(await page.locator('html.dark').count() === 1);
  await page.locator('#theme').click();
  check(await page.locator('html.dark').count() === 0);
  await clickMenu(page, '#nav-toggle', '#filters');
  check(await target.inputValue() === 'filter-1');
  check(await page.locator('.layer-list button').count() === layers.length);

  phase = '导出脱敏 YAML';
  const yaml = await download(page, 'gateway.template.yaml', () => clickMenu(page, '#more-toggle', '#export'));
  check(!yaml.includes(marker) && !yaml.includes(code));
  check(yaml.includes('${CAMERA_1_GB_2_PASSWORD}') && yaml.includes('${CAMERA_RTSP_URL}'));
  phase = '导出和导入滤镜模板';
  const name = 'filter-1.json';
  const buffer = await download(page, name, () => button(page, '导出模板').click());
  check(!buffer.includes(marker) && !buffer.includes(code));
  const template = JSON.parse(buffer);
  check(template.layers.map(layer => layer.type).join() === layers.join());
  check(template.layers[0].text === 'StreamBridge 本地测试' && template.layers[2].file === 'logo.png');
  check(template.layers[3].x > 0 && template.layers[3].y > 0);
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), button(page, '导入模板').click()]);
  await chooser.setFiles({name, mimeType: 'application/json', buffer});
  await success(page, '已导入模板「filter-1-2」');
  const templates = page.getByLabel('选择滤镜模板').locator('option');
  check(await templates.count() === 2);
  check(await page.locator('.layer-list button').count() === layers.length);
  await page.locator('#save').click();
  await success(page, '已保存');
  check((await fs.readFile(config, 'utf8')).includes('filter-1-2'));

  phase = '恢复历史版本并比对文件';
  await clickMenu(page, '#nav-toggle', '#history');
  const history = page.locator('details.history-entry');
  await history.first().locator('summary').click();
  check(await history.count() === 2);
  page.once('dialog', dialog => dialog.accept());
  await button(history.first(), '恢复此版本').click();
  await success(page, '已恢复磁盘配置');
  check(await fs.readFile(config, 'utf8') === saved);
  await clickMenu(page, '#nav-toggle', '#filters');
  check(await templates.count() === 1);
  check(await target.inputValue() === 'filter-1');
  phase = '锁定工作台';
  await page.locator('#logout').click();
  await page.locator('#login').waitFor();
  check(await page.locator('#code').inputValue() === '');
  check(await page.locator('#page').innerHTML() === '');
}

async function openPage(context, address, config, code, marker) {
  let failed = false;
  await context.route('**/*', route => {
    if (new URL(route.request().url()).origin === address) return route.continue();
    failed = true;
    return route.abort();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  page.on('pageerror', () => { failed = true; });
  page.on('response', response => { if (response.status() >= 400) failed = true; });
  await exercise(page, address, config, code, marker);
  phase = '检查浏览器异常和非预期请求';
  check(!failed);
}

async function run(context) {
  phase = '准备示例文件';
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-editor-'));
  try {
    const config = path.join(dir, 'gateway.yaml');
    const codeFile = path.join(dir, 'editor.code');
    const example = await fs.readFile(path.join(root, 'configs', 'gateway.example.yaml'), 'utf8');
    const marker = randomUUID();
    await fs.writeFile(config, example.replace('${GB28181_B_PASSWORD}', marker), {mode: 0o600});
    phase = '启动标准版 edit';
    const child = spawn(executable, ['edit', '--config', config, '--web-port', '0', '--web-code-file', codeFile], {
      cwd: dir, stdio: ['ignore', 'pipe', 'ignore'], env: {SystemRoot: process.env.SystemRoot}
    });
    const closed = new Promise(resolve => child.once('close', resolve));
    try {
      const address = await editorAddress(child);
      const code = (await fs.readFile(codeFile, 'utf8')).trim();
      await openPage(context, address, config, code, marker);
    } finally {
      child.kill();
      const timer = setTimeout(() => child.kill('SIGKILL'), 3000);
      await closed;
      clearTimeout(timer);
    }
  } finally {
    await fs.rm(dir, {recursive: true, force: true});
  }
}

async function main() {
  const browser = await chromium.launch();
  try {
    for (const mobile of [false, true]) {
      const viewport = mobile ? '移动端' : '桌面端';
      console.log('测试 ' + viewport);
      phase = '打开 Chromium 测试窗口';
      const context = await browser.newContext({
        viewport: mobile ? {width: 390, height: 844} : {width: 1366, height: 900},
        isMobile: mobile, hasTouch: mobile, colorScheme: 'light', serviceWorkers: 'block'
      });
      try {
        await run(context);
      } finally {
        await context.close();
      }
      console.log(viewport + '通过');
    }
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  // Browser errors may contain form values. Print only the test location.
  const frame = error?.stack?.split('\n').find(line => line.includes('editor-smoke.cjs:') && !line.includes('at check '));
  const line = frame?.match(/editor-smoke\.cjs:(\d+)/)?.[1];
  console.error('工作台冒烟测试失败 · ' + phase + (line ? ' · 行 ' + line : ''));
  process.exitCode = 1;
});
