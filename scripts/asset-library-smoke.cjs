'use strict';

// Run against a Standard executable with Node.js, FFmpeg and Playwright Chromium.
const assert = require('node:assert/strict');
const {execFileSync, spawn} = require('node:child_process');
const {randomUUID} = require('node:crypto');
const fs = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const readline = require('node:readline');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');
const {acceptAction} = require('./browser-controls.cjs');
const button = (scope, name) => scope.getByRole('button', {name, exact: true});
const clipName = 'insert.mp4';
let phase = '准备本机测试';

function selectRTSPPort() {
  return new Promise((resolve, reject) => {
    const server = net.createServer().once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const port = server.address().port;
      server.close(error => error ? reject(error) : resolve(port));
    });
  });
}

function editorAddress(child) {
  return new Promise((resolve, reject) => {
    const lines = readline.createInterface({input: child.stdout});
    const timer = setTimeout(() => finish(new Error('本机网关启动超时')), 15000);
    function finish(error, address) {
      clearTimeout(timer);
      lines.close();
      if (error) reject(error);
      else resolve(address);
    }
    child.once('error', () => finish(new Error('本机网关进程未能启动')));
    child.once('exit', () => finish(new Error('本机网关进程退出')));
    lines.on('line', line => {
      if (/^http:\/\/127\.0\.0\.1:\d+$/.test(line)) finish(null, line);
    });
  });
}

async function visit(page, id) {
  if (await page.locator('#nav-toggle').isVisible()) await page.locator('#nav-toggle').click();
  await page.locator('#' + id).click();
}

async function login(page, address, code) {
  await page.goto(address);
  await page.locator('#code').fill(code);
  await button(page, '登录').click();
  await page.locator('#workspace').waitFor();
}

async function fileDetails(page) {
  await page.locator('.asset-library-item').filter({hasText: clipName}).click();
  await page.getByRole('heading', {name: clipName, exact: true}).waitFor();
}

async function screenshot(page, name) {
  const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
  if (!directory) return;
  await fs.mkdir(directory, {recursive: true});
  await page.screenshot({path: path.join(directory, 'asset-library-' + name + '.png'), animations: 'disabled', fullPage: true});
}

async function verifyPreview(page) {
  await button(page, '预览素材').click();
  const video = page.getByLabel('视频素材预览', {exact: true});
  await video.waitFor();
  return video.evaluate(async media => {
    const surface = document.createElement('canvas');
    surface.width = surface.height = 1;
    const context = surface.getContext('2d', {willReadFrequently: true});
    media.muted = true;
    await media.play();
    const colors = await new Promise(resolve => {
      const seen = new Set();
      const timeout = setTimeout(() => resolve([...seen]), 3500);
      function frame(_now, timing) {
        context.drawImage(media, 0, 0, 1, 1);
        const [red, green, blue] = context.getImageData(0, 0, 1, 1).data;
        if (red > 150 && green < 80 && blue < 80) seen.add('red');
        if (blue > 150 && green < 80 && red < 80) seen.add('blue');
        if (seen.size === 2 || timing.mediaTime > 1.8) {
          clearTimeout(timeout);
          resolve([...seen]);
        } else media.requestVideoFrameCallback(frame);
      }
      media.requestVideoFrameCallback(frame);
    });
    media.pause();
    return colors;
  });
}

async function refStage(page, label) {
  await page.locator('.asset-library-references').getByText(label, {exact: true}).first().waitFor();
  assert.ok(await button(page, '删除素材').isDisabled());
}

async function editState(page, label) {
  try {
    await page.waitForFunction(prefix => document.getElementById('edit-state').textContent.startsWith(prefix), label, {timeout:7000});
  } catch (error) {
    const notice = await page.locator('#notice').textContent();
    const current = await page.locator('#edit-state').textContent();
    throw new Error('等待「' + label + '」时工作台显示「' + current + '」，提示「' + notice + '」', {cause:error});
  }
}

async function removeSceneClip(page, scene) {
  await page.locator('#director-scene-list .director-scene').filter({hasText: scene}).click();
  await page.locator('#director-layer-strip button[aria-selected]').filter({hasText: clipName}).click();
  await button(page, '删除图层').click();
  await acceptAction(page, '删除场景图层');
}

async function run() {
  const directory = await fs.mkdtemp(path.join(os.tmpdir(), 'sb-asset-smoke-'));
  const assets = path.join(directory, 'assets');
  const config = path.join(directory, 'gateway.yaml');
  const codeFile = path.join(directory, 'editor.code');
  const viewerFile = path.join(directory, 'viewer.code');
  const viewerCode = randomUUID();
  const executable = path.resolve(process.argv[2] || path.join(__dirname, '..', 'bin', process.platform === 'win32' ? 'streambridge.exe' : 'streambridge'));
  let browser, child, closed;
  try {
    await fs.mkdir(assets);
    await fs.writeFile(path.join(assets, 'directory.txt'), 'fixture', {mode:0o600});
    await fs.writeFile(viewerFile, viewerCode, {mode:0o600});
    const port = await selectRTSPPort();
    await fs.writeFile(config, [
      'rtsp_listen: 127.0.0.1:' + port,
      'filters:', '  - id: main', '    width: 320', '    height: 180', '    fps: 10',
      '    director_scenes:',
      '      - id: first', '        name: 第一场景', '        audio: camera',
      '        layers: [{type: box, x: 8, y: 8, width: 40, height: 40, size: 4}]',
      '  - id: alternate', '    width: 320', '    height: 180', '    fps: 10',
      '    director_scenes:',
      '      - id: second', '        name: 第二场景', '        audio: camera',
      '        layers: [{type: box, x: 8, y: 8, width: 40, height: 40, size: 4}]',
      'sources:', '  - id: fixture', '    url: rtsp://127.0.0.1:9/test', '    on_demand: true',
      '    rtsp_outputs: [{path: test, filter: main, username: reader, password: ' + randomUUID() + '}]', ''
    ].join('\n'), {mode:0o600});
    const clip = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',
      'color=red:s=320x180:r=12:d=2,drawbox=color=blue:t=fill:enable=gte(t\\,1)',
      '-threads','1','-an','-c:v','libx264','-pix_fmt','yuv420p','-movflags','frag_keyframe+empty_moov','-f','mp4','pipe:1']);
    child = spawn(executable, ['run', '--web', '--config', config, '--web-port', '0', '--web-code-file', codeFile,
      '--web-readonly-login-file', viewerFile], {stdio:['ignore','pipe','ignore'], env:{...process.env, STREAMBRIDGE_ASSETS:assets}});
    closed = new Promise(resolve => child.once('close', resolve));
    const address = await editorAddress(child);
    const code = (await fs.readFile(codeFile, 'utf8')).trim();
    const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    const page = await browser.newPage({viewport:{width:1366, height:900}});
    page.setDefaultTimeout(7000);
    const errors = [];
    page.on('pageerror', error => errors.push(error.name));
    await page.addInitScript(() => {
      const revoke = URL.revokeObjectURL.bind(URL);
      window.revokedFixtureURLs = [];
      URL.revokeObjectURL = url => {
        window.revokedFixtureURLs.push(url);
        revoke(url);
      };
    });
    await login(page, address, code);
    assert.equal((await page.request.get(address + '/api/assets?references=1')).status(), 401);
    const remove = file => page.request.post(address + '/api/assets/delete?file=' + file, {
      headers:{Authorization:'Bearer ' + code, Origin:address}
    });

    phase = '场景上传、目录筛选、草稿保护和视频预览';
    await visit(page, 'director');
    await page.locator('[data-wizard-layer=video]').click();
    await page.getByLabel('导入本地素材').setInputFiles({name:clipName, mimeType:'video/mp4', buffer:clip});
    await button(page, '上传并选用').click();
    await page.getByText('已选用 ' + clipName, {exact:true}).waitFor();
    await button(page, '打开素材库').click();
    await page.getByRole('heading', {name:clipName, exact:true}).waitFor();
    await page.getByText('directory.txt', {exact:true}).waitFor();
    await refStage(page, '当前草稿');
    await page.getByLabel('按文件名搜索').fill('insert');
    await page.getByLabel('素材类型').selectOption('video');
    await page.getByLabel('引用状态').selectOption('used');
    assert.equal(await page.locator('.asset-library-item').count(), 1);
    assert.match(await page.locator('.asset-library-capacity').innerText(), /2 \/ 128 个文件/);
    await button(page, '检查视频属性').click();
    await page.getByText('320×180', {exact:true}).waitFor();
    assert.deepEqual(await verifyPreview(page), ['red', 'blue']);
    assert.equal(await page.locator('.asset-library-item .asset-library-thumbnail').count(), 1);
    await screenshot(page, 'desktop');
    const previewURL = await page.getByLabel('视频素材预览', {exact:true}).getAttribute('src');
    const jump = page.locator('.asset-library-jump').first();
    assert.match(await jump.innerText(), /first/);
    await jump.click();
    await page.getByText('已选用 ' + clipName, {exact:true}).waitFor();
    assert.ok(await page.evaluate(url => window.revokedFixtureURLs.includes(url), previewURL));

    phase = '第二场景复用与磁盘、运行引用独立保护';
    await page.locator('#director-filter').selectOption({label:'alternate'});
    await page.locator('#director-scene-list .director-scene').filter({hasText:'第二场景'}).click();
    await page.locator('[data-wizard-layer=video]').click();
    await page.getByLabel('全屏插播视频素材').selectOption(clipName);
    await button(page, '检查并选择').click();
    await page.getByText('已选用 ' + clipName, {exact:true}).waitFor();
    await button(page, '保存配置').click();
    await editState(page, '已保存');
    assert.equal((await remove(clipName)).status(), 409);
    await visit(page, 'asset-library');
    await fileDetails(page);
    await refStage(page, '已保存');
    assert.equal(await page.locator('.asset-library-references').getByText('已保存', {exact:true}).count(), 2);
    await button(page, '应用配置').click();
    await editState(page, '已应用');
    await refStage(page, '运行中');
    await visit(page, 'director');
    await page.locator('#director-filter').selectOption({label:'main'});
    await removeSceneClip(page, '第一场景');
    await page.locator('#director-filter').selectOption({label:'alternate'});
    await removeSceneClip(page, '第二场景');
    await button(page, '保存配置').click();
    await editState(page, '已保存');
    assert.equal((await remove(clipName)).status(), 409);

    phase = '手机只读、预览布局和安全清理';
    const viewer = await browser.newPage({viewport:{width:390,height:844}, isMobile:true, hasTouch:true, deviceScaleFactor:1});
    viewer.on('pageerror', error => errors.push(error.name));
    await login(viewer, address, viewerCode);
    await visit(viewer, 'asset-library');
    assert.equal(await button(viewer, '上传素材').count(), 0);
    await fileDetails(viewer);
    assert.equal(await button(viewer, '删除素材').count(), 0);
    assert.equal((await viewer.request.post(address + '/api/assets/delete?file=' + clipName, {
      headers:{Authorization:'Bearer ' + viewerCode, Origin:address}
    })).status(), 403);
    await viewer.locator('.asset-library-references').getByText('运行中', {exact:true}).first().waitFor();
    assert.ok(await viewer.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await screenshot(viewer, 'mobile-details');
    await button(viewer, '返回素材列表').click();
    assert.ok(await viewer.locator('.asset-library-item').filter({hasText:clipName}).evaluate(control => control === document.activeElement));
    await screenshot(viewer, 'mobile-list');
    await viewer.close();

    phase = '手机管理员上传图片、品牌和滤镜引用跳转';
    const phone = await browser.newPage({viewport:{width:390,height:844}, isMobile:true, hasTouch:true, deviceScaleFactor:1});
    phone.setDefaultTimeout(7000);
    phone.on('pageerror', error => errors.push(error.name));
    await login(phone, address, code);
    await visit(phone, 'asset-library');
    const photo = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i', 'color=green:s=32x24',
      '-frames:v','1','-threads','1','-c:v','png','-f','image2pipe','pipe:1']);
    const photoName = 'green.png';
    const photoItem = phone.locator('.asset-library-item').filter({hasText:photoName});
    await phone.getByLabel('选择素材文件').setInputFiles({name:photoName, mimeType:'image/png', buffer:photo});
    await button(phone, '上传素材').click();
    await phone.getByRole('heading', {name:photoName, exact:true}).waitFor();
    await phone.locator('.asset-library-preview').waitFor();
    assert.ok(await phone.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await visit(phone, 'branding');
    const logo = phone.getByLabel('选择登录页 Logo', {exact:true});
    await logo.selectOption(photoName);
    await visit(phone, 'asset-library');
    await photoItem.click();
    await refStage(phone, '当前草稿');
    await button(phone, '登录页 Logo').click();
    await phone.waitForFunction(() => !document.querySelector('select[aria-label="选择登录页 Logo"]')?.disabled);
    assert.equal(await logo.inputValue(), photoName);
    assert.ok(await logo.evaluate(node => node.closest('label') === document.activeElement));
    await logo.selectOption('');

    await visit(phone, 'filters');
    await phone.getByLabel('新图层类型', {exact:true}).selectOption('image');
    await button(phone, '添加图层').click();
    await phone.getByLabel('受控素材', {exact:true}).selectOption(photoName);
    await button(phone, '选用素材').click();
    await phone.getByText('已选用 ' + photoName, {exact:true}).waitFor();
    await visit(phone, 'asset-library');
    await photoItem.click();
    await refStage(phone, '当前草稿');
    await phone.locator('.asset-library-jump').filter({hasText:'常驻图层'}).click();
    await phone.getByText('已选用 ' + photoName, {exact:true}).waitFor();
    const filterLayer = phone.locator('.filter-layer-dock [aria-current=true]');
    assert.ok(await filterLayer.evaluate(node => node === document.activeElement));
    await screenshot(phone, 'mobile-admin');
    await phone.close();

    phase = '应用解除引用并安全清理';
    await button(page, '应用配置').click();
    await editState(page, '已应用');
    await visit(page, 'asset-library');
    await fileDetails(page);
    await button(page, '删除素材').click();
    await acceptAction(page, '删除素材');
    await page.getByRole('status').filter({hasText:'已删除 ' + clipName}).waitFor();
    await assert.rejects(fs.stat(path.join(assets, clipName)), {code:'ENOENT'});
    assert.deepEqual(errors, []);
    console.log('素材库 Chromium 1366×900 / 390×844：真实上传、变化像素、跨场景复用、三阶段引用保护、Logo 与滤镜跳转、只读、预览释放和删除通过');
  } finally {
    if (browser) await browser.close();
    if (child) { child.kill(); await closed; }
    await fs.rm(directory, {recursive:true, force:true});
  }
}

run().catch(error => { console.error(phase, error.message); process.exitCode = 1; });
