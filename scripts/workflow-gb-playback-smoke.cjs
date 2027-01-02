'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const {acceptAction} = require('./browser-controls.cjs');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright-core');
const {STREAMBRIDGE_LIVE_URL: address, STREAMBRIDGE_LIVE_CODE: code,
  STREAMBRIDGE_TEST_BROWSER: browserPath, STREAMBRIDGE_SCREENSHOT_DIR: screenshotDir} = process.env;
assert.match(address || '', /^http:\/\/127\.0\.0\.1:\d+$/);
assert.ok(code);

const deviceID = '34020000001320000001';

async function exercise(browser, width, mobile, action, before, after) {
  const page = await browser.newPage({viewport:{width,height:850}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(8000);
  try {
    await page.goto(address);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    const open = async name => {
      const link = page.locator('#' + name);
      if (!await link.isVisible()) await page.locator('#nav-toggle').click();
      await link.click();
    };
    const status = async label => {
      await open('status');
      const policy = device => page.locator('.target-state').filter({hasText:device}).locator('.playback-policy');
      await policy(deviceID).getByText(label,{exact:true}).waitFor();
      await policy('device-two').getByText('点播已暂停 · 默认',{exact:true}).waitFor();
    };
    await status(before);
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
    const id = 'gb-ui-' + width;
    const record = panel.locator('.workflow-history > div').filter({hasText:'graph.' + id + ' ·'});
    await click('新建工作流');
    await view('调试');
    await input('工作流 ID').fill(id);
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    await input('step-1 类型').selectOption('gb_playback');
    assert.equal(await input('参数来源').count(),0);
    const source = input('视频源');
    const optionValues = select => select.locator('option:not(:disabled)').evaluateAll(options => options.map(option => option.value));
    const virtual = 'limits#' + 'v'.repeat(128);
    const sourceOptions = await optionValues(source);
    assert(sourceOptions.includes(virtual), 'check each virtual source ID segment independently');
    assert(!sourceOptions.includes('s'.repeat(129)), 'omit unrepresentable source ID');
    await source.selectOption(virtual);
    assert((await optionValues(input('GB 目标'))).includes(JSON.stringify(['primary','device-virtual'])));
    const target = JSON.stringify(['primary',deviceID]);
    const selector = input('GB 目标');
    await source.selectOption('limits');
    const targetOptions = await optionValues(selector);
    assert(targetOptions.includes(JSON.stringify(['t'.repeat(128),'device-limit'])), 'include 128-byte target ID');
    assert(!targetOptions.includes(JSON.stringify(['t'.repeat(129),'device-long'])), 'omit 129-byte target ID');
    await panel.getByText('GB 点播工作流的来源 ID', {exact:false}).waitFor();
    await source.selectOption('cam');
    await selector.selectOption(target);
    const labelFits = await selector.evaluate(select => {
      const {font, paddingLeft, paddingRight} = getComputedStyle(select);
      const measure = document.createElement('canvas').getContext('2d');
      measure.font = font;
      const optionWidth = measure.measureText(select.selectedOptions[0].textContent).width;
      return optionWidth <= select.clientWidth - parseFloat(paddingLeft) - parseFloat(paddingRight) - 16;
    });
    assert(labelFits, 'selected GB target label fits without clipping');
    await input('点播动作').selectOption(action);
    await click('专家 JSON');
    const json = input('固定来源、目标 ID、设备 ID 和动作（必填）');
    const expected = {source:'cam',id:'primary',device_id:deviceID,action};
    assert.deepEqual(JSON.parse(await json.inputValue()),expected);
    const invalidDevice = '摄'.repeat(43);
    await json.fill(JSON.stringify({...expected,device_id:invalidDevice}));
    await click('使用表单');
    assert.equal(await selector.inputValue(),'');
    assert.equal(await selector.locator('option:checked').textContent(),'GB 目标标识无效，请重新选择');
    await click('专家 JSON');
    assert.equal(JSON.parse(await json.inputValue()).device_id,invalidDevice);
    await click('使用表单');
    await selector.selectOption(target);
    await click('step-1 单步调试');
    await panel.getByText('调试通过',{exact:true}).waitFor();
    await view('属性');
    if (screenshotDir) {
      await fs.mkdir(screenshotDir,{recursive:true});
      await input('GB 目标').scrollIntoViewIfNeeded();
      await page.screenshot({path:path.join(screenshotDir,'workflow-gb-' + width + '.png'),animations:'disabled'});
    }
    await view('调试');
    await click('模拟执行');
    await feedback.getByText('样本事件通过。').waitFor();
    assert.equal(await record.count(),0);
    await click('保存工作流');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await status(before);
    await open('workflow');
    await panel.getByLabel('已保存的工作流',{exact:true}).selectOption(id);
    await view('调试');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await click('执行已保存版本');
    await acceptAction(page,'执行工作流');
    await feedback.getByText('执行完成。').waitFor();
    await record.waitFor({state:'attached'});
    await status(after);
    await open('workflow');
    await panel.getByLabel('已保存的工作流',{exact:true}).selectOption(id);
    await view('画布');
    await click('定位或连接 step-1');
    await view('属性');
    assert.equal(await input('GB 目标').inputValue(),target);
    assert.equal(await input('点播动作').inputValue(),action);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    assert.deepEqual(errors,[]);
  } finally {
    await page.close();
  }
}

async function main() {
  const browser = await chromium.launch({executablePath:browserPath || undefined,args:['--disable-dev-shm-usage']});
  try {
    await exercise(browser,1366,false,'pause','允许点播 · 默认','点播已暂停 · 临时设置');
    await exercise(browser,390,true,'reset','点播已暂停 · 临时设置','允许点播 · 默认');
    console.log('GB 点播工作流通过 Chrome 1366 / 390 px：配置与专家 JSON、单步与模拟、保存、运行、状态和目标隔离。');
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(String(error.stack || error).replaceAll(code,'[redacted]'));
  process.exitCode = 1;
});
