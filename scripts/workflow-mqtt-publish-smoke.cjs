'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {acceptAction} = require('./browser-controls.cjs');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

async function exercise(browser, url, code, out, width, mobile) {
  const page = await browser.newPage({viewport:{width,height:850}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(8000);
  try {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    const open = async name => {
      const link = page.locator('#' + name);
      if (!await link.isVisible()) await page.locator('#nav-toggle').click();
      await link.click();
    };
    await open('network');
    const destinations = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流出站主题',exact:true})}).first();
    const saved = destinations.getByRole('group',{name:'出站主题 1'});
    assert.equal(await saved.getByLabel('主题别名').inputValue(),'ops');
    assert.equal(await saved.getByLabel('固定主题').inputValue(),'outgoing/ops');
    assert.equal(await page.getByRole('switch',{name:'允许 MQTT 输入触发出站节点'}).isChecked(),true);
    if (!mobile) {
      const add = destinations.getByRole('button',{name:'新增主题'});
      await add.click();
      const draft = destinations.getByRole('group',{name:'出站主题 3'});
      const alias = draft.getByLabel('主题别名');
      assert.equal(await alias.evaluate(el => el === document.activeElement),true);
      await alias.fill('extra');
      await draft.getByLabel('固定主题').fill('outgoing/extra');
      await page.locator('#save').click();
      await page.getByText(/此修改需要重启网关后生效/).waitFor();
      await destinations.scrollIntoViewIfNeeded();
      await page.screenshot({path:path.join(out,'mqtt-settings-' + width + '.png'),animations:'disabled'});
      await destinations.getByRole('group',{name:'出站主题 3'}).getByRole('button',{name:'移除主题'}).click();
      assert.equal(await add.evaluate(el => el === document.activeElement),true);
      await page.locator('#save').click();
      await page.getByText(/^已保存[。，]/).waitFor();
    }
    const publishOnly = page.getByRole('switch',{name:'此客户端仅发布通知'}).first();
    await publishOnly.click();
    await page.getByRole('dialog',{name:'改为仅发布'}).waitFor();
    await page.keyboard.press('Escape');
    assert.equal(await publishOnly.isChecked(),false);
    assert.equal(await publishOnly.evaluate(node => node === document.activeElement),true);
    await open('workflow');
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    const input = name => panel.getByLabel(name,{exact:true});
    const feedback = panel.locator('.workflow-feedback');
    const view = async name => {
      if (!mobile) return;
      const tab = page.locator('.automation-views').getByRole('button',{name,exact:true});
      if (await tab.getAttribute('aria-current') !== 'step') await tab.tap();
      assert.equal(await tab.getAttribute('aria-current'),'step');
    };
    const id = 'mqtt-ui-' + width;
    const record = panel.locator('.workflow-history > div').filter({hasText:'graph.' + id + ' ·'});
    await click('新建工作流');
    await view('调试');
    await input('工作流 ID').fill(id);
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    await input('step-1 类型').selectOption('mqtt_publish');
    assert.equal(await input('参数来源').count(),0);
    await input('发布客户端').selectOption('edge');
    await input('主题别名').selectOption('ops');
    await input('通知级别').selectOption('warning');
    await click('专家 JSON');
    assert.deepEqual(JSON.parse(await input('固定客户端、主题别名和级别（必填）').inputValue()),{client:'edge',destination:'ops',level:'warning'});
    await click('使用表单');
    await click('step-1 单步调试');
    await panel.getByText('调试通过',{exact:true}).waitFor();
    await view('调试');
    await click('模拟执行');
    await feedback.getByText('样本事件通过。').waitFor();
    assert.equal(await record.count(),0);
    await click('保存工作流');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await click('执行已保存版本');
    await acceptAction(page,'执行工作流');
    await feedback.getByText('执行完成。').waitFor();
    const receipt = record.locator('[data-mqtt-receipt]');
    await receipt.waitFor({state:'attached'});
    const history = panel.locator('details').filter({has:page.locator('summary').filter({hasText:'调试与执行记录'})});
    if (!await receipt.isVisible()) await history.locator(':scope > summary').click();
    for (let i = 0; i < 4 && !(await receipt.textContent()).includes('本机已写出'); i++) {
      await page.getByRole('button',{name:'刷新记录',exact:true}).click();
    }
    await record.getByText('· 本机已写出 · 无 PUBACK',{exact:true}).waitFor();
    await receipt.scrollIntoViewIfNeeded();
    await page.screenshot({path:path.join(out,'mqtt-receipt-' + width + '.png'),animations:'disabled'});
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    assert.equal(await input('发布客户端').inputValue(),'edge');
    assert.equal(await input('主题别名').inputValue(),'ops');
    assert.equal(await input('通知级别').inputValue(),'warning');
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.screenshot({path:path.join(out,'mqtt-workflow-' + width + '.png'),animations:'disabled'});
    assert.deepEqual(errors,[]);
  } finally {
    await page.close();
  }
}

async function main() {
  const url = process.env.STREAMBRIDGE_TEST_MQTT_PUBLISH_URL;
  const code = process.env.STREAMBRIDGE_TEST_MQTT_PUBLISH_CODE;
  const out = process.env.STREAMBRIDGE_TEST_MQTT_PUBLISH_OUT;
  assert(url && code && out && new URL(url).hostname === '127.0.0.1','loopback test fixture required');
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER || undefined,args:['--disable-dev-shm-usage']});
  try {
    await exercise(browser,url,code,out,1366,false);
    await exercise(browser,url,code,out,390,true);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  const code = process.env.STREAMBRIDGE_TEST_MQTT_PUBLISH_CODE;
  console.error(code ? error.stack?.replaceAll(code,'[redacted]') : error.stack);
  process.exitCode = 1;
});
