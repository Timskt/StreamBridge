'use strict';

const assert = require('node:assert/strict');
const {execFileSync, spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const fs = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const readline = require('node:readline');
const {chromium} = require('playwright');
const {acceptAction} = require('./browser-controls.cjs');

const executable = process.argv[2];
const menu = page => page.locator('#more-toggle');
const button = (scope, name) => scope.getByRole('button', {name, exact: true});
const archiveName = 'streambridge-solution-v2.zip';
const reference = name => '$' + '{' + name + '}';

function choosePort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer().once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const port = server.address().port;
      server.close(error => error ? reject(error) : resolve(port));
    });
  });
}

async function launch(root, media, logo = false) {
  await fs.mkdir(root, {recursive: true});
  const assets = path.join(root, 'assets');
  await fs.mkdir(assets);
  const config = path.join(root, 'gateway.yaml');
  const codeFile = path.join(root, 'web-code');
  const port = await choosePort();
  const logoFile = 'badge.png';
  const graph = {id: 'portable-example', paused: false, entry: 'set', nodes: [
    {id:'set',action:'set_variable',payload:{key:'test.portable', type:'string', value:'业务演示', ttl_seconds:10}}
  ]};
  const resolvedCamera = 'rtsp://127.0.0.1:1/portable-synthetic';
  function yaml(branding) {
    return [
      'schema_version: 1', 'rtsp_listen: 127.0.0.1:' + port, ...branding,
      'sources:', '  - id: portable', '    url: ' + reference('PORTABLE_TEST_CAMERA'),
      '    on_demand: true', '    rtsp_outputs:', '      - path: /portable',
      '        username: ' + reference('PORTABLE_TEST_READER'), '        password: ' + reference('PORTABLE_TEST_PASSWORD'), ''
    ].join('\n');
  }
  if (logo) {
    await fs.writeFile(path.join(assets, logoFile), media.image);
    await fs.writeFile(path.join(assets, 'insert.mp4'), media.video);
  }
  await fs.writeFile(config, yaml(logo ? ['branding: {name: 源网关, logo_file: badge.png}'] : ['branding: {name: 目标网关}']), {mode:0o600});
  const child = spawn(executable, ['run', '--web', '--config', config, '--web-port', '0', '--web-code-file', codeFile], {
    stdio:['ignore','pipe',process.env.STREAMBRIDGE_TEST_LOG === '1' ? 'inherit' : 'ignore'],
    env:{...process.env, STREAMBRIDGE_ASSETS:assets, PORTABLE_TEST_CAMERA:resolvedCamera, PORTABLE_TEST_READER:'local-reader', PORTABLE_TEST_PASSWORD:randomUUID()}
  });
  const exit = new Promise(resolve => child.once('close', resolve));
  const close = async () => { child.kill('SIGTERM'); await exit; };
  try {
    const address = await new Promise((resolve, reject) => {
      const lines = readline.createInterface({input:child.stdout});
      const timer = setTimeout(() => done('Timed out starting local instance'), 15000);
      function done(error, url) {
        clearTimeout(timer);
        lines.close();
        if (error) reject(new Error(error));
        else resolve(url);
      }
      child.once('error', () => done('Failed to start local instance'));
      child.once('exit', () => done('Local instance exited'));
      lines.on('line', line => {
        if (/^http:\/\/127\.0\.0\.1:\d+$/.test(line)) done(null, line);
      });
    });
    const code = (await fs.readFile(codeFile, 'utf8')).trim();
    async function api(route, options = {}) {
      const headers = {Authorization: 'Bearer ' + code, Origin: address, ...options.headers};
      return fetch(address + '/api/' + route, {...options, headers});
    }
    if (logo) {
      const result = await api('workflow/graphs', {method:'POST',headers:{'Content-Type':'application/json'}, body:JSON.stringify({operation:'save',revision:0,graph})});
      assert.equal(result.status, 200, 'fixture workflow save failed');
    }
    return {address, config, assets, code, close, api, yaml, graph};
  } catch (error) {
    await close();
    throw error;
  }
}

async function login(page, instance) {
  await page.goto(instance.address);
  await page.locator('#code').fill(instance.code);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
}

async function showPackage(page) {
  await menu(page).click();
  await button(page, '可移植方案包').click();
  const dialog = page.getByRole('dialog', {name:'可移植方案包',exact:true});
  await dialog.waitFor();
  return dialog;
}

async function screenshot(page, name) {
  const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
  if (!directory) return;
  await fs.mkdir(directory, {recursive:true});
  await page.screenshot({path:path.join(directory, name + '.png'), animations:'disabled'});
}

async function testResolution(browser, size, root, media) {
  const fixture = await launch(path.join(root, 'producer'), media, true);
  const receiver = await launch(path.join(root, 'consumer'), media);
  const context = await browser.newContext({viewport:size, isMobile:size.width < 500, hasTouch:size.width < 500, acceptDownloads:true});
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  try {
    await login(page, fixture);
    const producer = await showPackage(page);
    await producer.getByRole('checkbox',{name:/badge\.png/}).check();
    await producer.getByRole('checkbox',{name:/insert\.mp4/}).check();
    await screenshot(page, 'bundle-export-' + size.width);
    const [download] = await Promise.all([page.waitForEvent('download'), button(producer, '下载 ZIP 方案包').click()]);
    assert.equal(download.suggestedFilename(), archiveName);
    const artifact = path.join(root, archiveName);
    await download.saveAs(artifact);
    await page.keyboard.press('Escape');
    await producer.waitFor({state:'hidden'});
    await page.waitForFunction(() => document.activeElement?.id === 'more-toggle');
    await login(page, receiver);
    const consumer = await showPackage(page);
    await button(consumer, '导入方案包').click();
    const uploaded = consumer.locator('#solution-file');
    await uploaded.setInputFiles(artifact);
    // Listener addresses are deployment settings. Patch the test destination
    // fixture via the imported config afterwards and exercise the live route.
    const before = await fs.readFile(receiver.config, 'utf8');
    const existing = path.join(receiver.assets, 'badge.png');
    await fs.writeFile(existing, Buffer.from('local content'));
    await button(consumer, '预检').click();
    await consumer.getByText('文件名冲突或文件无效 · badge.png', {exact:true}).waitFor();
    assert.ok(await button(consumer, '确认替换并保存').isHidden());
    assert.equal(await fs.readFile(receiver.config, 'utf8'), before);
    assert.equal(await fs.readFile(existing, 'utf8'), 'local content');
    await fs.unlink(existing);
    await button(consumer, '预检').click();
    await consumer.getByText('预检通过。请核对以下变更。',{exact:true}).waitFor();
    await consumer.getByText('新增 · insert.mp4',{exact:true}).waitFor();
    await consumer.getByText('portable-example',{exact:true}).waitFor();
    assert.ok(await page.evaluate(() => {
      const panel = document.getElementById('solution-dialog');
      const bounds = panel.getBoundingClientRect();
      return document.documentElement.scrollWidth <= innerWidth && panel.scrollWidth <= panel.clientWidth && bounds.x >= 0 && bounds.right <= innerWidth;
    }));
    await screenshot(page, 'bundle-preview-' + size.width);
    await page.keyboard.press('Escape');
    await consumer.waitFor({state:'hidden'});
    assert.equal(await fs.readFile(receiver.config, 'utf8'), before);
    assert.deepEqual(await fs.readdir(receiver.assets), []);
    const reopened = await showPackage(page);
    await button(reopened, '导入方案包').click();
    await reopened.locator('#solution-file').setInputFiles(artifact);
    await button(reopened, '预检').click();
    await button(reopened, '确认替换并保存').click();
    await acceptAction(page, '保存方案包');
    await page.locator('#notice').getByText(/方案包已保存/).waitFor();
    assert.deepEqual(await fs.readFile(path.join(receiver.assets, 'insert.mp4')), media.video);
    assert.deepEqual(await fs.readFile(existing), media.image);
    assert.deepEqual((await fs.readdir(receiver.assets)).sort(), ['badge.png','insert.mp4']);
    let saved = await fs.readFile(receiver.config, 'utf8');
    assert.ok(saved.includes(reference('PORTABLE_TEST_CAMERA')) && !saved.includes('127.0.0.1:1/portable-synthetic'));
    const oldListen = before.match(/^rtsp_listen: (.+)$/m)[1];
    saved = saved.replace(/^rtsp_listen: .+$/m, 'rtsp_listen: ' + oldListen);
    await fs.writeFile(receiver.config, saved);
    await page.reload();
    await page.locator('#code').fill(receiver.code);
    await button(page, '登录').click();
    await page.locator('#workspace').waitFor();
    await page.locator('#reload').click();
    await page.waitForFunction(() => document.getElementById('edit-state').textContent.includes('已应用'));
    assert.ok(await page.locator('.workspace-identity .brand').getByText('源网关', {exact:true}).isVisible());
    const graphs = await (await receiver.api('workflow/graphs')).json();
    assert.equal(graphs.current.graphs[0].id, fixture.graph.id);
    assert.equal(graphs.current.graphs[0].paused, true);
    assert.deepEqual(errors, []);
    console.log('Portable package smoke passed ' + size.width + ' px, image/video export, conflicting asset, cancelled preflight, paused import and applied YAML');
  } finally {
    await context.close();
    await Promise.all([fixture.close(), receiver.close()]);
  }
}

async function main() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'streambridge-package-browser-'));
  const makeMedia = (input, params) => execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',input,'-threads','1',...params,'pipe:1']);
  const media = {
    image:makeMedia('color=c=green:s=64x64',['-frames:v','1','-c:v','png','-f','image2']),
    video:makeMedia('testsrc2=s=160x96:r=10:d=1',['-c:v','libx264','-movflags','frag_keyframe+empty_moov','-f','mp4'])
  };
  const executablePath = process.env.STREAMBRIDGE_TEST_BROWSER;
  const browser = await chromium.launch({headless:true, ...(executablePath ? {executablePath} : {})});
  try {
    for (const size of [{width:1366,height:900},{width:390,height:844}]) await testResolution(browser,size,path.join(root,String(size.width)),media);
  } finally {
    await browser.close();
    await fs.rm(root,{recursive:true,force:true});
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
