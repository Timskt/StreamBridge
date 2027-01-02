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

async function fileDetails(page, file = clipName) {
  const title = page.getByRole('heading', {name:file, exact: true});
  if (await title.isVisible()) return;
  const back = button(page, '返回素材列表');
  if (await back.isVisible()) await back.tap();
  const item = page.locator('.asset-library-item').filter({has:page.getByText(file, {exact:true})});
  if (page.viewportSize().width <= 760) await item.tap();
  else await item.click();
  await title.waitFor();
}

async function replaceFromUpload(page, options) {
  const {mode, name, bytes, selected, pixels} = options;
  const activate = control => page.viewportSize().width <= 760 ? control.tap() : control.click();
  await activate(button(page, '替换版本'));
  const panel = page.locator('.asset-library-replace');
  await panel.waitFor();
  const range = panel.getByLabel('替换范围');
  await range.selectOption(mode);
  const refs = panel.locator('.asset-library-replace-refs input[type=checkbox]');
  if (mode === 'selected') {
    await refs.nth(selected).check();
  }
  if (bytes) {
    const input = panel.getByLabel('上传替换素材');
    const fileName = panel.locator('.asset-file-tools .choose-logo span');
    assert.equal(await fileName.textContent(), '选择本机文件');
    await input.setInputFiles({name, mimeType:'video/mp4', buffer:bytes});
    assert.equal(await fileName.textContent(), name);
    await button(panel, '上传新版本').click();
    await panel.getByText('已导入并校验 ' + name + '。', {exact:true}).waitFor();
    assert.equal(await range.inputValue(), mode);
    assert.equal(await panel.getByLabel('新版本素材').inputValue(), name);
    assert.equal(await fileName.textContent(), '选择本机文件');
  } else {
    await panel.getByLabel('新版本素材').selectOption(name);
  }
  if (pixels) {
    const preview = panel.getByLabel('新版本预览');
    await preview.waitFor();
    assert.deepEqual(await videoColors(preview, pixels), pixels);
    await screenshot(page, 'mobile-version-preview');
  }
  await button(panel, '检查替换').click();
  await panel.getByText(/检查通过/).waitFor();
  if (mode === 'selected') {
    assert.ok(await refs.nth(selected).isChecked());
    await refs.nth(selected).uncheck();
    assert.ok(await button(panel, '确认替换').isDisabled());
    await refs.nth(selected).check();
    await button(panel, '检查替换').click();
    await panel.getByText(/检查通过 · 1 处引用/).waitFor();
  }
  await activate(button(panel, '确认替换'));
  const action = mode === 'release' ? '解除保护' : '替换并应用';
  await acceptAction(page, action);
  await page.locator('.asset-library-replace').waitFor({state:'detached'});
  await page.locator('#notice').getByText('素材版本已保存并应用。', {exact:true}).waitFor();
}

async function screenshot(page, name, fullPage = true) {
  const directory = process.env.STREAMBRIDGE_SCREENSHOT_DIR;
  if (!directory) return;
  await fs.mkdir(directory, {recursive: true});
  await page.screenshot({path: path.join(directory, 'asset-library-' + name + '.png'), animations: 'disabled', fullPage});
}

async function checkOptimizedCleanup(browser, page, address, code, viewerCode, assets) {
  const billCell = (bill, label) => bill.locator('.asset-cleanup-bill > div').filter({hasText:label}).locator('dd');
  async function checkBill(scope, panel, files) {
    assert.equal(await button(scope, '副本清理').getAttribute('aria-expanded'), 'true');
    assert.equal(await button(scope, '副本清理').getAttribute('aria-controls'), await panel.getAttribute('id'));
    assert.equal(await panel.locator('dt').count(), 5);
    assert.equal(await billCell(panel, '目录用量').last().innerText(), files + ' 个文件');
    assert.ok((await scope.locator('.asset-library-capacity').innerText()).includes(files + ' / 128 个文件'));
    assert.ok(await panel.evaluate(node => node.scrollWidth <= node.clientWidth));
  }
  await visit(page, 'asset-library');
  const source = 'cleanup-source.mp4';
  await fileDetails(page, source);
  await button(page, '播放优化').click();
  await button(page, '生成副本').click();
  await page.getByRole('status').filter({hasText:'已生成直播副本'}).waitFor();
  const copy = await page.locator('.asset-library-filename').innerText();
  assert.match(copy, /^live-v1-eco-[a-f0-9]{32}[.]mp4$/);
  const before = await fs.stat(path.join(assets, copy));
  await button(page, '查看副本清理').click();
  const cleanup = page.getByRole('region', {name:'优化副本容量账单'});
  await cleanup.getByText('预计可清理', {exact:true}).waitFor();
  await checkBill(page, cleanup, 3);
  assert.ok(await cleanup.getByRole('heading').evaluate(node => node === document.activeElement));
  const estimate = await billCell(cleanup, '预计可清理').allTextContents();
  assert.equal(estimate[1], '1 个文件');
  assert.notEqual(estimate[0], '0 B');
  const verify = cleanup.getByRole('button', {name:'预检清理 ' + copy, exact:true});
  await verify.press('Enter');
  const dialog = page.getByRole('dialog', {name:'清理优化副本'});
  await dialog.waitFor();
  await page.keyboard.press('Escape');
  await cleanup.getByText('已取消，文件未改动。', {exact:true}).waitFor();
  await page.waitForFunction(() => document.activeElement?.textContent === '预检清理');
  assert.equal((await fs.stat(path.join(assets, copy))).size, before.size);
  await screenshot(page, 'cleanup-desktop');
  await button(cleanup, '关闭账单').click();
  assert.ok(await button(page, '副本清理').evaluate(node => node === document.activeElement));
  assert.equal(await button(page, '副本清理').getAttribute('aria-expanded'), 'false');
  await button(page, '副本清理').press('Enter');
  await verify.waitFor();

  // Select the generated copy in an unsaved scene. In this editor only the
  // draft can protect it, since the running and saved YAML still lack it.
  const draft = await browser.newPage({viewport:{width:1366, height:900}});
  draft.setDefaultTimeout(7000);
  try {
    await login(draft, address, code);
    await visit(draft, 'director');
    await draft.locator('[data-wizard-layer=video]').click();
    await draft.getByLabel('全屏插播视频素材').selectOption(copy);
    await button(draft, '检查并选择').click();
    await draft.getByText('已选用 ' + copy, {exact:true}).waitFor();
    await button(draft, '打开素材库').click();
    await button(draft, '副本清理').click();
    const protectedBill = draft.getByRole('region', {name:'优化副本容量账单'});
    await protectedBill.getByText(/当前草稿/).waitFor();
    assert.deepEqual(await billCell(protectedBill, '受保护副本').allTextContents(), estimate);
    assert.deepEqual(await billCell(protectedBill, '预计可清理').allTextContents(), ['0 B', '0 个文件']);
    assert.equal(await protectedBill.getByRole('button', {name:/预检清理/}).count(), 0);
    await screenshot(draft, 'cleanup-draft-protected');
  } finally { await draft.close(); }

  for (const width of [320, 390]) {
    const phone = await browser.newPage({viewport:{width,height:844}, isMobile:true, hasTouch:true, deviceScaleFactor:1});
    phone.setDefaultTimeout(10000);
    try {
      await login(phone, address, code);
      await visit(phone, 'asset-library');
      await button(phone, '副本清理').tap();
      const bill = phone.getByRole('region', {name:'优化副本容量账单'});
      await bill.getByText(copy, {exact:true}).waitFor();
      await checkBill(phone, bill, 3);
      assert.deepEqual(await billCell(bill, '预计可清理').allTextContents(), estimate);
      assert.ok((await button(phone, '副本清理').boundingBox()).height >= 44);
      assert.ok((await bill.getByRole('button', {name:'预检清理 ' + copy, exact:true}).boundingBox()).height >= 44);
      assert.ok(await phone.evaluate(() => document.scrollingElement.scrollWidth <= innerWidth));
      await screenshot(phone, 'cleanup-mobile-' + width);
      if (width === 320) {
        await bill.getByRole('button', {name:'预检清理 ' + copy, exact:true}).tap();
        const confirmation = phone.getByRole('dialog', {name:'清理优化副本'});
        await confirmation.waitFor();
        assert.ok(await confirmation.evaluate(node => node.scrollWidth <= node.clientWidth));
        await screenshot(phone, 'cleanup-confirm-mobile');
        await button(confirmation, '取消').tap();
        await bill.getByText('已取消，文件未改动。', {exact:true}).waitFor();
        await phone.waitForFunction(() => document.activeElement?.textContent === '预检清理');
      } else {
        await bill.getByRole('button', {name:'预检清理 ' + copy, exact:true}).tap();
        await acceptAction(phone, '清理优化副本');
        await bill.getByText(/已清理 .*释放/).waitFor();
        assert.equal(await bill.getByText(copy, {exact:true}).count(), 0);
        await checkBill(phone, bill, 2);
        assert.deepEqual(await billCell(bill, '预计可清理').allTextContents(), ['0 B', '0 个文件']);
        await phone.waitForFunction(() => document.activeElement?.textContent === '优化副本容量账单');
      }
    } finally { await phone.close(); }
  }
  // A directory refresh also refreshes the open bill after a second editor
  // has removed a copy. It must not leave an obsolete confirmation button.
  await button(page, '刷新目录').click();
  await cleanup.getByText(/当前目录没有优化副本/).waitFor();
  await checkBill(page, cleanup, 2);
  assert.equal(await verify.count(), 0);
  assert.deepEqual(await billCell(cleanup, '预计可清理').allTextContents(), ['0 B', '0 个文件']);
  await assert.rejects(fs.stat(path.join(assets, copy)), {code:'ENOENT'});
  assert.ok((await fs.stat(path.join(assets, source))).size > 0);
  const viewer = await browser.newPage({viewport:{width:390,height:844}, isMobile:true, hasTouch:true, deviceScaleFactor:1});
  try {
    await login(viewer, address, viewerCode);
    await visit(viewer, 'asset-library');
    assert.equal(await button(viewer, '副本清理').count(), 0);
  } finally { await viewer.close(); }
  await fs.unlink(path.join(assets, source));
}

async function checkAssetScrolling(page) {
  const list = page.locator('.asset-library-list');
  const details = page.locator('.asset-library-details');
  const scrollTop = control => control.evaluate(element => element.scrollTop);
  const documentTop = () => page.evaluate(() => document.scrollingElement.scrollTop);
  async function wheelToEdge(control, other, down) {
    const bounds = await control.boundingBox();
    assert.ok(bounds && bounds.y >= 0 && bounds.y + bounds.height < page.viewportSize().height - 8, 'asset scroll pane must fit the desktop viewport');
    const siblingTop = await scrollTop(other);
    const pageTop = await documentTop();
    // Aim at the pane gutter, outside the video controls and the file rows.
    await page.mouse.move(bounds.x + 4, bounds.y + Math.min(bounds.height / 2, 115));
    await page.mouse.wheel(0, down ? 20000 : -20000);
    await page.waitForFunction(({selector, down}) => {
      const el = document.querySelector(selector);
      return el.scrollHeight > el.clientHeight && (down ? el.scrollHeight - el.clientHeight - el.scrollTop <= 1 : el.scrollTop === 0);
    }, {selector: control === list ? '.asset-library-list' : '.asset-library-details', down});
    // Scroll again beyond the edge. Two animation frames allow the browser to
    // apply the wheel delta before checking for scroll chaining.
    await page.mouse.wheel(0, down ? 20000 : -20000);
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert.equal(await scrollTop(other), siblingTop);
    assert.equal(await documentTop(), pageTop);
  }

  await page.evaluate(() => { document.scrollingElement.scrollTop = 0; });
  await wheelToEdge(list, details, true);
  await wheelToEdge(details, list, true);
  await wheelToEdge(list, details, false);
  await wheelToEdge(details, list, false);
  await screenshot(page, 'desktop-scroll');

  for (const viewport of [{width:1366, height:650}, {width:900, height:900}]) {
    await page.setViewportSize(viewport);
    await page.evaluate(() => { document.scrollingElement.scrollTop = 0; });
    for (const control of [list, details]) {
      assert.equal(await control.evaluate(el => getComputedStyle(el).overflowY), 'visible');
      assert.equal(await scrollTop(control), 0);
    }
    const bounds = await list.boundingBox();
    await page.mouse.move(bounds.x + 4, bounds.y + 40);
    await page.mouse.wheel(0, 20000);
    await page.waitForFunction(() => {
      const root = document.scrollingElement;
      return root.scrollTop > 0 && root.scrollHeight - root.clientHeight - root.scrollTop <= 1;
    });
    assert.equal(await scrollTop(list), 0);
    assert.equal(await scrollTop(details), 0);
    assert.ok(await page.evaluate(() => document.scrollingElement.scrollWidth <= window.innerWidth));
    await screenshot(page, `fallback-${viewport.width}x${viewport.height}`);
  }
  await page.setViewportSize({width:1366, height:900});
  await page.evaluate(() => { document.scrollingElement.scrollTop = 0; });
}

async function verifyPreview(page) {
  await button(page, '预览素材').click();
  const video = page.getByLabel('视频素材预览', {exact: true});
  await video.waitFor();
  return videoColors(video, ['red', 'blue']);
}

async function videoColors(video, expected) {
  return video.evaluate(async (media, expected) => {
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
        const color = red > 150 && green < 80 && blue < 80 ? 'red' :
          blue > 150 && green < 80 && red < 80 ? 'blue' :
          green > 95 && red < 80 && blue < 80 ? 'green' :
          red > 150 && green > 150 && blue < 80 ? 'yellow' : '';
        if (expected.includes(color)) seen.add(color);
        if (seen.size === expected.length || timing.mediaTime > 1.8) {
          clearTimeout(timeout);
          resolve([...seen]);
        } else media.requestVideoFrameCallback(frame);
      }
      media.requestVideoFrameCallback(frame);
    });
    media.pause();
    return colors;
  }, expected);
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

async function removeSceneClip(page, scene, file = clipName) {
  await page.locator('#director-scene-list .director-scene').filter({hasText: scene}).click();
  await page.locator('#director-layer-strip button[aria-selected]').filter({hasText: file}).click();
  await button(page, '删除图层').click();
  await acceptAction(page, '删除场景图层');
}

async function releaseAssetVersion(page, current, version) {
  await fileDetails(page, current);
  const panel = page.locator('.asset-library-replace');
  if (!(await panel.count())) await button(page, '替换版本').click();
  await panel.waitFor();
  await panel.getByLabel('替换范围').selectOption('release');
  await panel.getByLabel('新版本素材').selectOption(version);
  await button(panel, '检查替换').click();
  await panel.getByText('版本解除保护检查通过。', {exact:true}).waitFor();
  await button(panel, '确认替换').click();
  await acceptAction(page, '解除保护');
  await panel.waitFor({state:'detached'});
  await page.locator('#notice').getByText('素材版本已保存并应用。', {exact:true}).waitFor();
}

async function checkStoryboards(browser, page, address, viewerCode, config) {
  const requests = [];
  page.on('request', request => requests.push(new URL(request.url()).pathname));
  const panel = page.getByRole('region', {name:'素材图带', exact:true});
  const trigger = button(page, '缩略图与关键帧');
  const clip = page.getByRole('region', {name:'按画面选段', exact:true});
  const trim = field => page.locator('.channel-trim [data-field=' + field + ']');
  const openClip = button(page, '用图带选段');
  const slider = clip.getByRole('slider', {name:'图带位置'});
  const channel = async () => {
    if (await page.locator('#nav-toggle').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#sources button').filter({hasText:'broadcast'}).click();
    await button(page.locator('.channel-tabs'), '节目编排').click();
  };
  const frameURLs = scope => scope.locator('img').evaluateAll(nodes => nodes.map(node => node.src));
  const revoked = urls => page.waitForFunction(values => values.every(value => window.revokedFixtureURLs.includes(value)), urls);
  const paneFitsViewport = scope => scope.evaluate(node => {
    const bounds = node.getBoundingClientRect();
    const toolbarBottom = document.querySelector('.toolbar').getBoundingClientRect().bottom;
    return bounds.top >= toolbarBottom - 1 && bounds.bottom <= innerHeight + 1;
  });
  const checkLayout = async (scope, width, name) => {
    await page.setViewportSize({width, height:width === 1366 ? 900 : 780});
    await scope.scrollIntoViewIfNeeded();
    const overflow = await scope.evaluate(node => {
      const small = innerWidth <= 760;
      return Array.from(node.querySelectorAll('button,input,img')).filter(control => {
        const rect = control.getBoundingClientRect();
        return rect.left < -1 || rect.right > innerWidth + 1 || control.scrollWidth > control.clientWidth + 1 ||
          small && !control.matches('img') && (rect.width < 44 || rect.height < 44);
      }).map(control => control.textContent || control.tagName);
    });
    await screenshot(page, 'storyboard-' + name + '-' + width);
    assert.deepEqual(overflow, [], '图带布局异常 ' + width + 'px ' + overflow.join(' '));
  };
  phase = '桌面素材图带、像素核对与按需生成';
  await visit(page, 'asset-library');
  await fileDetails(page, 'timeline.mp4');
  assert.ok(!requests.includes('/api/assets/storyboard'));
  await trigger.press('Enter');
  await panel.getByRole('status').filter({hasText:'4 个关键帧标记'}).waitFor();
  const colors = await panel.locator('img').evaluateAll(async nodes => {
    const canvas = document.createElement('canvas');
    const context = canvas.getContext('2d', {willReadFrequently:true});
    return Promise.all(nodes.map(async node => {
      await node.decode();
      if (node.naturalWidth !== 160 || node.naturalHeight !== 90) return 'size';
      context.drawImage(node, 0, 0);
      const [red, green, blue] = context.getImageData(80, 45, 1, 1).data;
      return red > 180 && blue < 40 && green < 40 ? 'red' : blue > 180 && red < 40 && green < 40 ? 'blue' : 'other';
    }));
  });
  assert.deepEqual(colors, ['red','red','blue','blue','blue']);
  await checkLayout(panel, 1366, 'catalog');
  const firstURLs = await frameURLs(panel);
  await button(panel, '下一关键帧').press('Enter');
  assert.equal(await panel.getByRole('slider').inputValue(), '1000');
  await page.keyboard.press('Escape');
  await revoked(firstURLs);
  assert.ok(await trigger.evaluate(node => node === document.activeElement));
  await trigger.click();
  await panel.getByRole('status').filter({hasText:'已复用图带'}).waitFor();
  await checkLayout(panel, 390, 'catalog');
  await page.locator('#theme').click();
  await checkLayout(panel, 320, 'catalog-dark');
  await button(panel, '关闭图带').tap();
  assert.ok(await trigger.evaluate(node => node === document.activeElement));
  assert.ok(await paneFitsViewport(trigger));
  await trigger.tap();
  await panel.locator('.asset-storyboard-tile').last().waitFor();
  assert.ok(await paneFitsViewport(panel));
  const mobileRows = await panel.locator('.asset-storyboard-tile').evaluateAll(tiles => [...new Set(tiles.map(tile => tile.offsetTop))].length);
  assert.equal(mobileRows, 2);
  const management = page.locator('.asset-library-management');
  const uses = page.locator('.asset-library-use');
  assert.ok(await uses.evaluate(node => node.nextElementSibling.classList.contains('asset-library-management')));
  assert.ok((await button(management, '替换版本').boundingBox()).height >= 44);
  const reopened = await frameURLs(panel);
  await page.setViewportSize({width:1366,height:900});
  await channel();
  await revoked(reopened);

  phase = '频道跨页面复用、原片未下载、关键帧与撤销';
  await openClip.click();
  await clip.getByRole('status').filter({hasText:'已复用图带'}).waitFor();
  assert.ok(!requests.includes('/api/assets/content'));
  assert.equal(await slider.inputValue(), '200');
  await button(clip, '上一关键帧').press('Enter');
  assert.equal(await slider.inputValue(), '0');
  assert.ok(await button(clip, '上一关键帧').isDisabled());
  assert.ok(await button(clip, '设为出点').isDisabled());
  await button(clip, '下一关键帧').press('Enter');
  await button(clip, '设为入点').press('Enter');
  assert.equal(await trim('start_ms').inputValue(), '1000');
  assert.equal(await trim('duration_ms').inputValue(), '1800');
  await clip.locator('.asset-storyboard-tile').nth(2).click();
  assert.equal(await slider.inputValue(), '1950');
  await slider.press('ArrowRight');
  assert.equal(await slider.inputValue(), '1951');
  await button(clip, '下一关键帧').click();
  await button(clip, '设为出点').click();
  assert.equal(await trim('duration_ms').inputValue(), '1000');
  await button(clip, '播至片尾').click();
  assert.equal(await trim('duration_ms').inputValue(), '0');
  const beforeUndo = await frameURLs(clip);
  await button(page, '撤销编排').click();
  await revoked(beforeUndo);
  assert.equal(await trim('duration_ms').inputValue(), '1000');
  await openClip.click();
  await slider.waitFor();
  await checkLayout(clip, 1366, 'program-dark');
  await page.locator('#theme').click();
  await checkLayout(clip, 390, 'program');
  await checkLayout(clip, 320, 'program');
  const filePicker = page.locator('.channel-upload .choose-logo');
  assert.equal(await filePicker.textContent(), '选择本机文件');
  assert.ok((await filePicker.boundingBox()).height >= 44);
  await button(clip, '关闭图带').tap();
  assert.ok(await openClip.evaluate(node => node === document.activeElement));
  assert.ok(await paneFitsViewport(openClip));
  await openClip.tap();
  await slider.waitFor();
  assert.ok(await paneFitsViewport(clip));
  const trimRow = clip.locator('.asset-storyboard-trim');
  assert.equal(await trimRow.locator('button').evaluateAll(controls => new Set(controls.map(control => control.offsetTop)).size), 1);
  await button(clip, '下一关键帧').tap();
  assert.equal(await slider.inputValue(), '2000');
  await button(clip, '下一关键帧').tap();
  assert.ok(await button(clip, '下一关键帧').isDisabled());
  assert.ok(await button(clip, '设为入点').isDisabled());
  await page.setViewportSize({width:1366,height:900});

  phase = '原片联动、候选文件切换、缓存释放、保存回读';
  await button(page, '预览所选').click();
  await page.waitForFunction(() => document.querySelector('.channel-media video')?.readyState >= 1);
  await button(clip, '上一关键帧').click();
  await page.waitForFunction(() => {
    const video = document.querySelector('.channel-media video');
    return !video.seeking && Math.abs(video.currentTime - 2) < 0.002;
  });
  const URLs = await frameURLs(clip);
  const picker = page.getByLabel('频道素材', {exact:true});
  await picker.selectOption('second.mp4');
  await revoked(URLs);
  await openClip.waitFor({state:'hidden'});
  await picker.selectOption('timeline.mp4');
  await openClip.click();
  await slider.waitFor();
  const clearURLs = await frameURLs(clip);
  await button(clip, '清空图带缓存').click();
  await revoked(clearURLs);
  await button(clip, '重新生成').click();
  await slider.waitFor();
  assert.doesNotMatch(await clip.getByRole('status').filter({hasText:'个关键帧标记'}).innerText(), /复用/);
  await button(page, '保存配置').click();
  await editState(page, '已保存');
  const yaml = await fs.readFile(config, 'utf8');
  assert.ok(/start_ms:\s+1000\b/.test(yaml) && /duration_ms:\s+1000\b/.test(yaml));
  await channel();
  assert.equal(await trim('start_ms').inputValue(), '1000');
  assert.equal(await trim('duration_ms').inputValue(), '1000');

  phase = '频道全部页面菜单、键盘焦点和横竖屏';
  const tabs = page.locator('.channel-tabs');
  const jump = button(page, '全部频道页面');
  const menu = page.getByRole('menu', {name:'全部频道页面'});
  await jump.waitFor({state:'hidden'});
  await page.setViewportSize({width:390,height:844});
  await jump.waitFor();
  const jumpBox = await jump.boundingBox();
  assert.ok(jumpBox.width >= 44 && jumpBox.height >= 44);
  await jump.press('Enter');
  await menu.waitFor();
  assert.equal(await menu.getByText('节目编排 · 当前', {exact:true}).count(), 1);
  assert.ok(await menu.getByRole('menuitem', {name:'节目编排 · 当前', exact:true}).isDisabled());
  assert.equal(await menu.getByRole('menuitem').count(), await tabs.locator('button').count());
  await page.keyboard.press('Escape');
  assert.ok(await jump.evaluate(node => node === document.activeElement));
  await page.setViewportSize({width:320,height:740});
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await jump.tap();
  await menu.waitFor();
  await screenshot(page, 'channel-menu-320', false);
  await menu.getByRole('menuitem', {name:'WHIP 输出 (0)', exact:true}).tap();
  const active = tabs.locator('[aria-current=page]');
  assert.equal(await active.textContent(), 'WHIP 输出 (0)');
  assert.ok(await active.evaluate(node => node === document.activeElement));
  const withinStrip = () => page.waitForFunction(() => {
    const node = document.querySelector('.channel-tabs [aria-current=page]');
    if (!node) return false;
    const strip = node.parentElement.getBoundingClientRect();
    const current = node.getBoundingClientRect();
    return current.left >= strip.left - 1 && current.right <= strip.right + 1;
  });
  await withinStrip();
  await page.setViewportSize({width:1366,height:900});
  await jump.waitFor({state:'hidden'});
  await withinStrip();
  await button(tabs, '节目编排').click();

  phase = '图片图带、只读和请求取消';
  await visit(page, 'asset-library');
  await fileDetails(page, 'poster.png');
  await trigger.click();
  await panel.getByRole('status').filter({hasText:'静态图片'}).waitFor();
  assert.equal(await panel.locator('img').count(), 1);
  assert.equal(await panel.getByRole('slider').count(), 0);
  const images = await frameURLs(panel);
  await fileDetails(page, 'timeline.mp4');
  await revoked(images);
  // Verify that closing the pane aborts the original fetch even while the
  // server is still working. The route is released only after that check.
  await page.evaluate(() => {
    const original = window.fetch;
    window.fetch = (url, init) => {
      if (url === '/api/assets/storyboard') {
        window.storyboardSignal = init.signal;
        window.fetch = original;
      }
      return original(url, init);
    };
  });
  const match = '**/api/assets/storyboard';
  let release;
  const held = new Promise(resolve => { release = resolve; });
  await page.route(match, async route => {
    await held;
    await route.abort('aborted').catch(() => {});
  }, {times:1});
  const pending = page.waitForRequest(match);
  await trigger.click();
  const request = await pending;
  const canceled = page.waitForEvent('requestfailed', incoming => incoming === request);
  try {
    await button(panel, '关闭图带').click();
    assert.ok(await page.evaluate(() => window.storyboardSignal.aborted));
  } finally { release(); }
  await canceled;
  await panel.waitFor({state:'hidden'});
  const viewer = await browser.newPage({viewport:{width:1366,height:900}});
  try {
    await login(viewer, address, viewerCode);
    await visit(viewer, 'asset-library');
    await fileDetails(viewer, 'timeline.mp4');
    assert.equal(await button(viewer, '缩略图与关键帧').count(), 0);
  } finally { await viewer.close(); }
}

async function run(storyboard) {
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
    const extra = [];
    if (storyboard) {
      execFileSync('ffmpeg', ['-v','error','-filter_threads','1','-f','lavfi','-i',
        'color=red:s=320x180:r=10:d=4,drawbox=color=blue:t=fill:enable=gte(t\\,2)',
        '-g','10','-sc_threshold','0','-threads','1','-an','-c:v','libx264','-pix_fmt','yuv420p',path.join(assets,'timeline.mp4')]);
      await fs.copyFile(path.join(assets,'timeline.mp4'), path.join(assets,'second.mp4'));
      execFileSync('ffmpeg', ['-v','error','-f','lavfi','-i','color=lime:s=48x48','-frames:v','1','-threads','1',path.join(assets,'poster.png')]);
      extra.push('  - id: broadcast', '    on_demand: true', '    virtual_source:',
        '      width: 320', '      height: 180', '      fps: 10', '      bitrate_kbps: 200',
        '      playlist: [{file: timeline.mp4, start_ms: 200, duration_ms: 2600}]',
        '    rtsp_outputs: [{path: broadcast, username: reader, password: ' + randomUUID() + '}]');
    }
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
      '    rtsp_outputs: [{path: test, filter: main, username: reader, password: ' + randomUUID() + '}]', ...extra, ''
    ].join('\n'), {mode:0o600});
    const clip = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',
      'color=red:s=320x180:r=12:d=2,drawbox=color=blue:t=fill:enable=gte(t\\,1)',
      '-threads','1','-an','-c:v','libx264','-pix_fmt','yuv420p','-movflags','frag_keyframe+empty_moov','-f','mp4','pipe:1']);
    const nextClip = execFileSync('ffmpeg', ['-loglevel','error','-f','lavfi','-i',
      'color=green:s=320x180:r=12:d=2,drawbox=color=yellow:t=fill:enable=gte(t\\,1)',
      '-threads','1','-an','-c:v','libx264','-pix_fmt','yuv420p','-movflags','frag_keyframe+empty_moov','-f','mp4','pipe:1']);
    child = spawn(executable, ['run', '--web', '--config', config, '--web-port', '0', '--web-code-file', codeFile,
      '--web-readonly-login-file', viewerFile], {stdio:['ignore','pipe','ignore'], env:{...process.env, STREAMBRIDGE_ASSETS:assets}});
    closed = new Promise(resolve => child.once('close', resolve));
    const address = await editorAddress(child);
    const code = (await fs.readFile(codeFile, 'utf8')).trim();
    const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    const page = await browser.newPage({viewport:{width:1366, height:900}, hasTouch:storyboard});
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
    if (storyboard) {
      await checkStoryboards(browser, page, address, viewerCode, config);
      assert.deepEqual(errors, []);
      console.log('素材图带 Chromium：桌面与 320/390 px、真实像素、缓存复用、选段撤销、原片联动、回读、取消、释放与只读通过');
      return;
    }
    const remove = file => page.request.post(address + '/api/assets/delete?file=' + file, {
      headers:{Authorization:'Bearer ' + code, Origin:address}
    });

    phase = '优化副本账单、键盘取消和手机清理';
    await fs.writeFile(path.join(assets, 'cleanup-source.mp4'), clip, {mode:0o600});
    await checkOptimizedCleanup(browser, page, address, code, viewerCode, assets);
    assert.deepEqual(errors, []);
    console.log('副本清理 Chromium：生成与容量、草稿保护、桌面键盘、320/390 px 触屏取消和删除、跨页面刷新、只读入口与原件保留通过');
    if (process.env.STREAMBRIDGE_ASSET_CLEANUP_ONLY === '1') return;
    await login(page, address, code);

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
    await visit(page, 'asset-library');
    await fileDetails(page);
    await button(page, '替换版本').click();
    await page.getByText('请先保存当前草稿，再替换已保存配置中的素材。', {exact:true}).waitFor();
    await editState(page, '有未保存的更改');
    assert.equal(await page.locator('.asset-library-replace').count(), 0);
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

    phase = '桌面双栏滚动和窄屏、矮窗回退';
    for (let i = 0; i < 24; i++) {
      await fs.writeFile(path.join(assets, `sample-${String(i + 1).padStart(2, '0')}.txt`), 'asset scroll fixture ' + i);
    }
    await button(page, '刷新目录').click();
    await page.getByText('sample-24.txt', {exact:true}).waitFor();
    await fileDetails(page, clipName);
    assert.deepEqual(await verifyPreview(page), ['red', 'blue']);
    await button(page, '替换版本').click();
    await page.locator('.asset-library-replace').waitFor();
    await checkAssetScrolling(page);

    phase = '版本替换预检、保存应用与回滚';
    await visit(page, 'asset-library');
    await fileDetails(page, clipName);
    await replaceFromUpload(page, {mode:'all', name:'insert-next.mp4', bytes:nextClip});
    await fileDetails(page, 'insert-next.mp4');
    await refStage(page, '运行中');
    assert.equal(await page.locator('.asset-library-references').getByText('运行中', {exact:true}).count(), 2);
    await fileDetails(page, clipName);
    assert.ok(await button(page, '删除素材').isDisabled());
    await button(page, '管理版本').click();
    const history = page.locator('.asset-library-replace');
    await button(history, 'insert-next.mp4').click();
    await page.getByRole('heading', {name:'insert-next.mp4', exact:true}).waitFor();
    await replaceFromUpload(page, {mode:'rollback', name:clipName});
    await fileDetails(page, clipName);

    phase = '手机选择性上传换版、预检失效、回滚和分叉清理';
    const phone = await browser.newPage({viewport:{width:390,height:844}, isMobile:true, hasTouch:true, deviceScaleFactor:1});
    phone.setDefaultTimeout(7000);
    phone.on('pageerror', error => errors.push(error.name));
    await login(phone, address, code);
    await visit(phone, 'asset-library');
    await fileDetails(phone, clipName);
    const forkName = 'insert-fork.mp4';
    await replaceFromUpload(phone, {mode:'selected', name:forkName, bytes:nextClip, selected:0, pixels:['green', 'yellow']});
    await fileDetails(phone, forkName);
    const savedRefs = phone.locator('.asset-library-references').getByText('已保存', {exact:true});
    assert.equal(await savedRefs.count(), 1);
    assert.equal(await phone.locator('.asset-library-references').getByText('运行中', {exact:true}).count(), 1);
    await fileDetails(phone, clipName);
    assert.equal(await savedRefs.count(), 1);
    await fileDetails(phone, forkName);
    await replaceFromUpload(phone, {mode:'rollback', name:clipName});
    await fileDetails(phone, clipName);
    assert.equal(await savedRefs.count(), 2);
    await fileDetails(phone, forkName);
    assert.ok(await button(phone, '删除素材').isDisabled());
    assert.equal((await remove(forkName)).status(), 409);
    await releaseAssetVersion(phone, forkName, clipName);
    assert.ok(await button(phone, '删除素材').isDisabled());
    await releaseAssetVersion(phone, forkName, forkName);
    await button(phone, '删除素材').tap();
    await acceptAction(phone, '删除素材');
    await phone.getByRole('status').filter({hasText:'已删除 ' + forkName}).waitFor();
    await assert.rejects(fs.stat(path.join(assets, forkName)), {code:'ENOENT'});
    assert.ok(await phone.evaluate(() => document.scrollingElement.scrollWidth <= innerWidth));
    await page.reload();
    await login(page, address, code);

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
    assert.equal(await button(viewer, '替换版本').count(), 0);
    assert.equal(await button(viewer, '管理版本').count(), 0);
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
    await releaseAssetVersion(page, clipName, 'insert-next.mp4');
    await releaseAssetVersion(page, clipName, clipName);
    await fileDetails(page);
    await button(page, '删除素材').click();
    await acceptAction(page, '删除素材');
    await page.getByRole('status').filter({hasText:'已删除 ' + clipName}).waitFor();
    await assert.rejects(fs.stat(path.join(assets, clipName)), {code:'ENOENT'});
    assert.deepEqual(errors, []);
    console.log('素材库 Chromium：真实上传、变化像素、跨场景复用、三阶段引用保护、换版和回滚、Logo 与滤镜跳转、只读、双栏独立滚动、窄屏和矮窗回退、预览释放和删除通过');
  } finally {
    if (browser) await browser.close();
    if (child) { child.kill(); await closed; }
    await fs.rm(directory, {recursive:true, force:true});
  }
}

async function main() {
  if (process.env.STREAMBRIDGE_ASSET_CLEANUP_ONLY !== '1') await run(true);
  if (process.env.STREAMBRIDGE_ASSET_STORYBOARD_ONLY !== '1') await run(false);
}

main().catch(error => { console.error(phase, error.message); process.exitCode = 1; });
