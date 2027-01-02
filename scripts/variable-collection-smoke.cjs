'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {acceptAction} = require('./browser-controls.cjs');

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

async function exercise(browser, url, code, out, width) {
  const mobile = width < 640;
  const page = await browser.newPage({viewport:{width,height:850},isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'});
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  const open = async tool => {
    if (!await page.locator('#'+tool).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#'+tool).click();
  };
  const button = (parent,name) => parent.getByRole('button',{name,exact:true});
  const switchView = async name => {
    if (!mobile) return;
    const tab = button(page.locator('.automation-views'),name);
    if (await tab.getAttribute('aria-current') !== 'step') await tab.tap();
  };
  const capture = async name => {
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),name+' document width');
    for (const selector of ['.variables-editor','.variables-window','.workflow-inspector','.workflow-parameters']) {
      assert(await page.locator(selector).evaluateAll(nodes => nodes.every(el => el.scrollWidth <= el.clientWidth + 1)),selector+' overflow');
    }
    await page.screenshot({path:path.join(out,name+'-'+width+'.png'),animations:'disabled'});
  };
  const form = page.locator('.variables-form');
  const field = name => form.getByLabel(name,{exact:true});
  const method = field('变量操作');
  const item = field('单项 JSON 值');
  const current = page.locator('.variables-current');
  const submit = async (status = 200) => {
    const done = page.waitForResponse(r => new URL(r.url()).pathname === '/api/variables' && r.request().method() === 'POST');
    const submit = form.locator('button[type=submit]');
    if (mobile) await submit.tap();
    else await submit.press('Enter');
    const response = await done;
    assert.equal(response.status(),status);
    await form.locator('button[type=submit]:enabled').waitFor();
    return response.json();
  };
  const start = async (key, op) => {
    await button(page,'新建变量').click();
    await field('变量名').fill(key);
    await method.selectOption(op);
  };
  const key = 'temperature-'+width;
  const graphID = 'room-'+width;
  try {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    await open('variables');
    await start('devices-'+width,'set_add');
    await item.fill('"南门"');
    assert.equal((await submit()).variable.value_json,'["南门"]');
    assert.equal((await submit()).applied,false);
    await form.getByText('集合中已有该值。',{exact:true}).waitFor();
    await method.selectOption('set_remove');
    assert(await field('最大条数').isDisabled());
    assert.equal((await submit()).variable.value_json,'[]');
    await start('queue-'+width,'queue_push');
    await field('最大条数').fill('1');
    await item.fill('{"id":9007199254740993}');
    const first = await submit();
    await submit(409);
    await form.getByText(/队列已满/).waitFor();
    await method.selectOption('queue_pop');
    assert(await item.isDisabled());
    await field('期望修订号').fill('0');
    await submit(409);
    await form.getByText(/修订号已变化/).waitFor();
    await field('期望修订号').fill(first.variable.revision_text);
    assert.equal((await submit()).popped_json,'{"id":9007199254740993}');
    assert.equal(await form.locator('.variables-popped').innerText(),'{"id":9007199254740993}');
    assert.equal((await submit()).applied,false);
    await form.getByText('队列为空。',{exact:true}).waitFor();
    assert(await form.locator('.variables-popped').isHidden());
    await method.selectOption('ring_push');
    await item.fill('1');
    await submit();
    await item.fill('2');
    assert.equal((await submit()).variable.value_json,'[2]');
    await field('最大条数').fill('3');
    await item.fill('"'+'x'.repeat(2050)+'"');
    await submit();
    await submit(413);
    await form.getByText(/4 KiB，含命名空间/).waitFor();
    await start(key,'window_add');
    assert.equal(await field('最大条数').inputValue(),'300');
    await item.fill('23.125');
    await submit();
    await item.fill('24.375');
    const temp = (await submit()).variable;
    assert.equal(temp.window.average,'23.75');
    await current.getByText('23.75',{exact:true}).waitFor();
    assert(await field('窗口时长（秒）').isDisabled());
    assert(await form.locator('meter').evaluate(node => node.max === 4096 && node.value > 100));
    assert.equal(await item.inputValue(),'24.375');
    await current.locator('summary').press('Enter');
    assert.equal(await current.locator('pre').innerText(),temp.value_json);
    await current.locator('summary').press('Enter');
    await current.evaluate(node => node.scrollIntoView({block:'center'}));
    await capture('collection-window');
    await open('workflow');
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const input = name => panel.getByLabel(name,{exact:true});
    const click = name => button(panel,name).click();
    await click('新建工作流');
    await input('工作流 ID').fill(graphID);
    await switchView('属性');
    await input('step-1 类型').selectOption('collect_variable');
    await input('写入变量名').fill(key);
    await input('集合操作').selectOption('window_add');
    await input('参数来源').selectOption('mapping');
    await input('值取自事件 JSON 指针').fill('/temperature');
    assert.equal(await input('最大条数').inputValue(),'300');
    await click('专家 JSON');
    assert.deepEqual(JSON.parse(await input('集合参数（固定操作和目标）').inputValue()),{
      namespace:'web',key,type:'number',ttl_seconds:3600,capacity:300,operation:'window_add',window_seconds:300
    });
    await click('使用表单');
    await input('集合操作').evaluate(node => node.scrollIntoView({block:'center'}));
    await capture('collection-workflow');
    await switchView('调试');
    await input('事件样本 JSON').fill('{"temperature":25.25}');
    await click('模拟执行');
    await panel.getByText('样本事件通过。',{exact:true}).waitFor();
    await click('保存工作流');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+graphID,{exact:true}).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+graphID,{exact:true}).waitFor();
    await switchView('调试');
    await click('执行已保存版本');
    await acceptAction(page,'执行工作流');
    await panel.getByText('执行完成。',{exact:true}).waitFor();
    await open('variables');
    await button(page,key).click();
    await current.getByText('最近 300 秒 · 3 / 300 个样本',{exact:true}).waitFor();
    await current.getByText('24.25',{exact:true}).waitFor();
    assert.equal(await method.inputValue(),'window_add');
    assert.equal(await item.inputValue(),'');
    await switchView('历史');
    await button(page,'刷新历史').click();
    await page.locator('.variables-trend-value').filter({hasText:'最近值 25.25'}).waitFor();
    const reference = page.locator('.variable-workflow-reference').filter({hasText:graphID});
    await reference.getByText('读写',{exact:true}).waitFor();
    await reference.click();
    await input('集合操作').waitFor();
    assert.equal(await input('集合操作').inputValue(),'window_add');
    assert.equal(await input('值取自事件 JSON 指针').inputValue(),'/temperature');
    assert.deepEqual(errors,[]);
  } finally {
    await page.close();
  }
}

async function main() {
  const url = process.env.STREAMBRIDGE_TEST_COLLECTION_URL;
  const code = process.env.STREAMBRIDGE_TEST_COLLECTION_CODE;
  const out = process.env.STREAMBRIDGE_TEST_COLLECTION_OUT;
  assert(url && code && out && new URL(url).hostname === '127.0.0.1','loopback test fixture required');
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER || undefined});
  try {
    for (const width of [1366,390,320]) await exercise(browser,url,code,out,width);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  const code = process.env.STREAMBRIDGE_TEST_COLLECTION_CODE;
  console.error(code ? error.stack?.replaceAll(code,'[redacted]') : error.name);
  process.exitCode = 1;
});
