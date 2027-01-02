'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {acceptAction} = require('./browser-controls.cjs');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

async function exercise(browser, url, code, artifacts, width, mobile) {
  const page = await browser.newPage({
    viewport: {width, height: 850}, isMobile: mobile, hasTouch: mobile, acceptDownloads: true,
    serviceWorkers: 'block'
  });
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(8000);
  try {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#workflow').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#workflow').click();
    const panel = page.locator('.panel').filter({has: page.getByRole('heading', {name:'工作流编排',exact:true})});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    const input = name => panel.getByLabel(name,{exact:true});
    const feedback = panel.locator('.workflow-feedback');
    const view = async name => {
      if (!mobile) return;
      const tab = page.locator('.automation-views').getByRole('button',{name,exact:true});
      if (await tab.getAttribute('aria-current') !== 'step') await tab.tap();
      assert.equal(await tab.getAttribute('aria-current'), 'step');
    };
    const id = 'screenshot-' + width;
    const record = panel.locator('.workflow-history > div').filter({hasText: 'graph.' + id + ' ·'});
    await click('新建工作流');
    await view('调试');
    await input('工作流 ID').fill(id);
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    await input('step-1 类型').selectOption('snapshot');
    assert.equal(await input('参数来源').count(), 0);
    await input('截图画面').selectOption('cam/mask');
    await click('step-1 单步调试');
    await panel.getByText('调试通过', {exact:true}).waitFor();
    await view('调试');
    await click('模拟执行');
    await feedback.getByText('样本事件通过。').waitFor();
    assert.equal(await record.count(), 0);
    await click('保存工作流');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.' + id, {exact:true}).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.' + id, {exact:true}).waitFor();
    await click('执行已保存版本');
    await acceptAction(page, '执行工作流');
    await feedback.getByText('执行完成。').waitFor();
    const save = record.getByRole('button',{name:'下载截图',exact:true});
    await save.waitFor({state:'attached'});
    const history = panel.locator('details').filter({has: page.locator('summary').filter({hasText:'调试与执行记录'})});
    if (!await save.isVisible()) await history.locator(':scope > summary').click();
    const downloading = page.waitForEvent('download');
    await save.click();
    const downloaded = await downloading;
    assert.equal(downloaded.suggestedFilename(), 'streambridge-workflow.jpg');
    await downloaded.saveAs(path.join(artifacts, 'capture-' + width + '.jpg'));
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    assert.equal(await input('step-1 类型').inputValue(), 'snapshot');
    assert.equal(await input('截图画面').inputValue(), 'cam/mask');
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.screenshot({path:path.join(artifacts, 'configuration-' + width + '.png'), animations:'disabled'});
    assert.deepEqual(errors, []);
  } finally {
    await page.close();
  }
}

async function main() {
  const url = process.env.STREAMBRIDGE_TEST_SNAPSHOT_URL;
  const code = process.env.STREAMBRIDGE_TEST_SNAPSHOT_CODE;
  const artifacts = process.env.STREAMBRIDGE_TEST_SNAPSHOT_OUT;
  assert(url && code && artifacts, 'loopback fixture and output directory are required');
  assert.equal(new URL(url).hostname, '127.0.0.1');
  const browser = await chromium.launch({
    executablePath: process.env.STREAMBRIDGE_TEST_BROWSER || undefined,
    args:['--disable-dev-shm-usage']
  });
  try {
    await exercise(browser, url, code, artifacts, 1366, false);
    await exercise(browser, url, code, artifacts, 390, true);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  // Browser automation errors may carry inputs. Discard the login code.
  const code = process.env.STREAMBRIDGE_TEST_SNAPSHOT_CODE;
  console.error(code ? error.stack?.replaceAll(code,'[redacted]') : error.stack);
  process.exitCode = 1;
});
