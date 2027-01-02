'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {acceptAction} = require('./browser-controls.cjs');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

async function checkTopicContrast(fieldset) {
  const ratio = await fieldset.locator('.mqtt-input-topic').evaluate(node => {
    const luminance = color => {
      const [red, green, blue] = color.match(/[\d.]+/g).slice(0,3).map(channel => {
        const c = Number(channel) / 255;
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
    };
    const ink = luminance(getComputedStyle(node).color);
    const background = luminance(getComputedStyle(node.parentElement).backgroundColor);
    return (Math.max(ink, background) + 0.05) / (Math.min(ink, background) + 0.05);
  });
  assert(ratio >= 4.5, 'MQTT input topic contrast below 4.5:1');
}

async function exercise(browser, url, code, out, width) {
  const mobile = width < 640;
  const page = await browser.newPage({viewport:{width, height:850}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  page.setDefaultTimeout(8000);
  const field = (item, key) => item.locator('[data-field=' + key + ']');
  const signIn = async () => {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
  };
  const open = async name => {
    if (!await page.locator('#' + name).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#' + name).click();
  };
  const groups = page.locator('.mqtt-variable-inputs');
  const inputs = i => groups.nth(i).locator('fieldset');
  const add = i => page.getByRole('button', {name:'新增变量输入'}).nth(i);
  const save = async (checkRestart = true) => {
    const result = page.waitForResponse(r => new URL(r.url()).pathname === '/api/save');
    await page.locator('#save').click();
    assert.equal((await result).status(), 200);
    await page.locator('#edit-state').filter({hasText:checkRestart ? '已保存 · 需重启' : '已保存'}).waitFor();
  };
  try {
    await signIn();
    await open('workflow');
    // This installation has only direct inputs. With no flow draft the
    // execution panel is visible directly, including on narrow screens.
    const metrics = page.locator('.workflow-metrics');
    await metrics.locator(':scope > summary').click();
    await metrics.getByText(/去重窗口 10 分钟 · 共享 1 \/ 4096 条，其中 MQTT 直写 1 \/ 3072 条/).waitFor();
    await metrics.locator('.workflow-metric-row').getByText('MQTT', {exact:true}).waitFor();
    await metrics.getByText('未运行 · 重复 1', {exact:true}).waitFor();
    await metrics.getByText('MQTT 入站丢弃 · 启动以来累计 · 格式错误 1', {exact:true}).waitFor();
    const primary = metrics.locator('.workflow-mqtt-status[data-slot="0"]');
    const paused = metrics.locator('.workflow-mqtt-status[data-slot="1"]');
    await primary.getByText('已订阅', {exact:true}).waitFor();
    await paused.getByText('已暂停', {exact:true}).waitFor();
    if (mobile) await primary.locator('summary').tap();
    else await primary.locator('summary').press('Enter');
    await primary.getByText('断线 1', {exact:true}).waitFor();
    await primary.getByText('重连成功 1', {exact:true}).waitFor();
    await primary.getByText(/^恢复耗时 \d+ ms$/).waitFor();
    await primary.getByText('最近事件 · UTC',{exact:true}).waitFor();
    assert.equal(await primary.locator('time').count(),4);
    await metrics.getByRole('button',{name:'刷新统计'}).click();
    await primary.getByText('连接尝试 2', {exact:true}).waitFor();
    assert(await primary.evaluate(el => el.open && el.scrollWidth <= el.clientWidth + 1));
    assert(await primary.locator('time').evaluateAll(times => times.every(t => t.getClientRects().length === 1)));
    if (!mobile) assert(await metrics.evaluate(el => {
      const history = el.closest('.workflow-debug-content').querySelector('.workflow-history');
      return history.getBoundingClientRect().top < el.getBoundingClientRect().bottom;
    }));
    assert(!/meter|standby|127\.0\.0\.1|relay|edge\//.test(await metrics.locator('.workflow-mqtt-connections').innerText()));
    assert(await metrics.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await metrics.evaluate(el => el.scrollIntoView({block:'center'}));
    await page.screenshot({path:path.join(out,'mqtt-variable-window-' + width + '.png'),animations:'disabled'});
    await open('variables');
    await page.getByLabel('命名空间', {exact:true}).selectOption('user.line1');
    await page.getByRole('button', {name:'reading', exact:true}).click();
    await page.locator('.variables-result pre').filter({hasText:/^9007199254740993$/}).waitFor();
    if (mobile) await page.getByRole('navigation',{name:'变量中心视图'}).getByRole('button',{name:'历史'}).tap();
    await page.getByRole('button', {name:'MQTT · meter / room · 变量直写'}).click();
    const first = inputs(0).first();
    assert(await field(first,'key').evaluate(el => el === document.activeElement));
    assert.equal(await field(first,'namespace').inputValue(),'user.line1');
    assert.equal(await first.locator('.mqtt-input-grant').innerText(),'写入 user.line1:reading');
    assert.equal(await inputs(1).first().locator('.mqtt-input-topic').innerText(),'backup/variable/room/set');
    assert.equal(await page.getByRole('switch',{name:'暂停 MQTT 客户端'}).nth(1).isChecked(),true);
    const publish = page.getByRole('switch',{name:'此客户端仅发布通知'}).first();
    await publish.click();
    await page.getByRole('dialog',{name:'改为仅发布'}).waitFor();
    await page.keyboard.press('Escape');
    assert.equal(await publish.isChecked(),false);
    assert.equal(await inputs(0).count(),3);
    const service = field(page,'workflow_account').first();
    await service.fill('');
    assert.equal(await service.evaluate(el => el.checkValidity()),false);
    await service.fill('relay');
    await add(0).click();
    const draft = inputs(0).last();
    assert(await field(draft,'id').evaluate(el => el === document.activeElement));
    await field(draft,'id').fill('room');
    assert.equal(await field(first,'id').evaluate(el => el.checkValidity()),false);
    await field(draft,'id').fill('daily');
    assert(await field(first,'id').evaluate(el => el.checkValidity()));
    await field(draft,'key').fill('今日读数');
    await field(draft,'type').selectOption('array');
    await field(draft,'ttl_seconds').fill('86401');
    assert.equal(await field(draft,'ttl_seconds').evaluate(el => el.checkValidity()),false);
    await field(draft,'ttl_seconds').fill('180');
    await add(1).click();
    const secondary = inputs(1).last();
    await field(secondary,'id').fill('power');
    await field(secondary,'namespace').selectOption('camera');
    await field(secondary,'key').fill('state');
    await field(secondary,'type').selectOption('bool');
    await field(page,'topic_prefix').nth(1).fill('plant/b');
    assert.equal(await secondary.locator('.mqtt-input-topic').innerText(),'plant/b/variable/power/set');
    await save();
    await signIn();
    await open('network');
    assert.equal(await inputs(0).count(),4);
    assert.equal(await field(draft,'key').inputValue(),'今日读数');
    assert.equal(await field(draft,'type').inputValue(),'array');
    assert.equal(await field(draft,'ttl_seconds').inputValue(),'180');
    assert.equal(await inputs(1).count(),2);
    assert.equal(await field(secondary,'namespace').inputValue(),'camera');
    assert.equal(await secondary.locator('.mqtt-input-grant').innerText(),'写入 camera:state');
    assert.equal(await secondary.locator('.mqtt-input-topic').innerText(),'plant/b/variable/power/set');
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await first.evaluate(el => el.scrollIntoView({block:'center'}));
    await checkTopicContrast(first);
    await page.screenshot({path:path.join(out,'mqtt-variable-' + width + '.png'),animations:'disabled'});
    await page.locator('#theme').click();
    await checkTopicContrast(first);
    await page.screenshot({path:path.join(out,'mqtt-variable-dark-' + width + '.png'),animations:'disabled'});
    await page.locator('#theme').click();
    for (const i of [0,1]) {
      await inputs(i).last().getByRole('button',{name:'移除输入'}).click();
      assert(await add(i).evaluate(el => el === document.activeElement));
    }
    await field(page,'topic_prefix').nth(1).fill('backup');
    await save(false);
    await publish.click();
    await acceptAction(page,'改为仅发布');
    assert.equal(await groups.count(),1);
    assert.equal(await groups.first().locator('.mqtt-input-topic').innerText(),'backup/variable/room/set');
    await groups.first().getByRole('button',{name:'移除输入'}).click();
    assert.equal(await field(page,'workflow_account').evaluate(el => el.checkValidity()),false);
    await field(page,'workflow_ids').fill('retained');
    assert(await field(page,'workflow_account').evaluate(el => el.checkValidity()));
    assert.deepEqual(errors,[]);
  } finally {
    await page.close();
  }
}

async function main() {
  const url = process.env.STREAMBRIDGE_TEST_MQTT_URL;
  const code = process.env.STREAMBRIDGE_TEST_MQTT_CODE;
  const out = process.env.STREAMBRIDGE_TEST_MQTT_OUT;
  assert(url && code && out && new URL(url).hostname === '127.0.0.1','loopback test fixture required');
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER || undefined});
  try {
    for (const width of [1366,390,320]) await exercise(browser,url,code,out,width);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  const code = process.env.STREAMBRIDGE_TEST_MQTT_CODE;
  console.error(code ? error.stack?.replaceAll(code,'[redacted]') : error.name);
  process.exitCode = 1;
});
