'use strict';

const assert = require('node:assert/strict');
const {spawn} = require('node:child_process');
const {randomBytes} = require('node:crypto');
const fs = require('node:fs/promises');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const {createInterface} = require('node:readline');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');
const {acceptAction} = require('./browser-controls.cjs');

let phase = '启动本机网关';

async function launch(root) {
  const port = await new Promise((resolve,reject) => {
    const server = net.createServer().once('error',reject);
    server.listen(0,'127.0.0.1',() => {
      const port = server.address().port;
      server.close(() => resolve(port));
    });
  });
  const config = path.join(root,'gateway.yaml');
  const codeFile = path.join(root,'code');
  await fs.writeFile(config, [
    'schema_version: 1',
    'rtsp_listen: 127.0.0.1:' + port,
    'sources:',
    '  - id: studio-local',
    '    url: rtsp://127.0.0.1:1/idle',
    '    on_demand: true',
    '    rtsp_outputs:',
    '      - path: /local',
    '        username: ${STUDIO_TEST_USER}',
    '        password: ${STUDIO_TEST_PASS}',
    ''
  ].join('\n'));
  const child = spawn(path.resolve(process.argv[2] || './bin/streambridge'),
    ['run','--web','--config',config,'--web-port','0','--web-code-file',codeFile], {
      stdio:['ignore','pipe','ignore'],
      env:{...process.env, STUDIO_TEST_USER:randomBytes(10).toString('hex'), STUDIO_TEST_PASS:randomBytes(15).toString('hex')}
    });
  try {
    const url = await new Promise((resolve,reject) => {
      const lines = createInterface({input: child.stdout});
      const timer = setTimeout(() => finish(new Error('网关启动超时')), 15000);
      function finish(error, value) {
        clearTimeout(timer);
        lines.close();
        if (error) reject(error);
        else resolve(value);
      }
      child.once('error',error => finish(error));
      child.once('exit', () => finish(new Error('网关提前退出')));
      lines.on('line', line => { if (/^http:\/\/127\.0\.0\.1:\d+$/.test(line)) finish(null,line); });
    });
    return {child,url,code:(await fs.readFile(codeFile,'utf8')).trim()};
  } catch (error) {
    await stop(child);
    throw error;
  }
}

async function stop(child) {
  if (!child?.pid || child.exitCode !== null || child.signalCode !== null) return;
  const done = new Promise(resolve => child.once('close', resolve));
  child.kill();
  const kill = setTimeout(() => child.kill('SIGKILL'),3000);
  await done;
  clearTimeout(kill);
}

async function exercise(browser, {url,code}, viewport) {
  const mobile = viewport.width < 600;
  const page = await browser.newPage({viewport,hasTouch:mobile,isMobile:mobile});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(8000);
  const headers = {Authorization:'Bearer ' + code, Origin:url};
  const graphs = '/api/workflow/graphs';
  const response = async (route, data) => data ? page.request.post(url+route,{data,headers}) : page.request.get(url+route,{headers});
  const studio = page.locator('.script-studio');
  const button = name => studio.getByRole('button',{name,exact:true});
  const notice = studio.locator('.studio-notice');
  const input = studio.getByLabel('calculate 脚本',{exact:true});
  const variableKey = 'studio.temperature';
  const send = (eventID,payload) => response('/api/workflow/input',{event_id:eventID,node_id:'graph.temp-studio',payload});
  const variable = () => response('/api/variables?namespace=business&key='+variableKey);
  const open = async id => {
    if (await page.locator('#nav-toggle').isVisible() && !await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator(id).click();
  };
  const capture = async label => {
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth === innerWidth));
    if (!process.env.STREAMBRIDGE_TEST_ARTIFACTS) return;
    const root = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
    await fs.mkdir(root,{recursive:true});
    await page.screenshot({path:path.join(root,label+'-'+viewport.width+'.png'),animations:'disabled',fullPage:true});
  };

  try {
    phase = '登录并建立温度脚本';
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    await open('#script-studio');
    await studio.getByLabel('工作流 ID').fill('temp-studio');
    await studio.getByLabel('输出方式').selectOption('business');
    await studio.getByLabel('变量名').fill(variableKey);
    await studio.getByLabel('有效期（秒）').fill('3');
    await studio.getByLabel('回放保留（秒）').fill('30');
    const original = await input.inputValue();
    await capture('studio-draft');

    phase = '补全、四个模板和隔离调试';
    await input.fill('label = ex');
    await input.press('Control+Space');
    await input.press('ArrowDown');
    assert.match(await page.evaluate(() => document.activeElement.textContent),/exists/);
    await page.keyboard.press('Enter');
    assert.equal(await input.inputValue(),'label = exists("/value")');
    for (const [template, expected] of [['quality','42'],['detection','人员'],['conversion','2.68 kW'],['temperature','高温 31.3 °C']]) {
      await studio.getByLabel('calculate 脚本模板').selectOption(template);
      await button('载入模板和样本').click();
      await acceptAction(page,'载入模板');
      await button('单步调试').click();
      await studio.locator('.workflow-script-output').getByText(expected,{exact:false}).waitFor();
    }
    assert.equal(await input.inputValue(),original);
    await button('全图模拟').click();
    await notice.getByText('全图模拟通过',{exact:false}).waitFor();
    assert.equal((await variable()).status(),404);
    await capture('studio-simulated');

    phase = '脚本错误定位、导航草稿与发布';
    await input.fill('temperature = read("/temperature")\nlabel = forbidden(1)');
    await button('单步调试').click();
    await button('定位第 2 行').click();
    assert.equal(await input.evaluate(el => el.value.slice(el.selectionStart,el.selectionEnd)),'label = forbidden(1)');
    await open('#status');
    await open('#script-studio');
    assert.match(await input.inputValue(),/forbidden/);
    await input.fill(original);
    await button('保存为暂停版本').click();
    await notice.getByText('已保存，工作流暂停中。').waitFor();
    const saved = (await (await response(graphs)).json()).current;
    assert.equal(saved.graphs[0].paused,true);
    assert.equal((await send('before-enable',{temperature:31})).status(),409);
    await button('启用工作流').click();
    await acceptAction(page,'启用工作流');
    await notice.getByText('工作流已启用。').waitFor();
    const enabled = (await (await response(graphs)).json()).current;
    assert.equal(enabled.graphs[0].paused,false);
    assert.equal((await send('hot-1',{temperature:31.26})).status(),200);
    const observed = (await (await variable()).json()).variable;
    assert.equal(observed.value,'高温 31.3 °C');
    assert.equal((await send('hot-1',{temperature:27})).headers()['x-workflow-reason'],'duplicate');
    assert.equal((await (await variable()).json()).variable.revision,observed.revision);
    assert.equal((await send('missing-temperature',{})).status(),422);
    assert.equal((await (await variable()).json()).variable.revision,observed.revision);
    await capture('studio-enabled');

    phase = '热发布、版本恢复及 TTL';
    await input.fill(original.replace('>= 30','>= 35'));
    await button('发布修改').click();
    await acceptAction(page,'发布运行中的工作流');
    await notice.getByText('已发布，新事件使用新版本。').waitFor();
    assert.equal((await send('warm-new',{temperature:31.26})).status(),200);
    const warm = (await (await variable()).json()).variable;
    assert.equal(warm.value,'正常 31.3 °C');
    await studio.locator('.studio-evidence > summary').click();
    const history = studio.locator('.studio-evidence-body details').filter({hasText:'hot-1'});
    await history.locator('summary').click();
    await history.getByRole('button',{name:'隔离回放'}).click();
    await history.getByText('回放校验通过 · 版本 '+enabled.revision,{exact:true}).waitFor();
    assert.equal((await (await variable()).json()).variable.revision,warm.revision);
    await capture('studio-replay');
    await studio.locator('summary').filter({hasText:'工作流版本历史'}).click();
    await button('恢复版本 '+enabled.revision).click();
    await acceptAction(page,'恢复全部工作流');
    await notice.getByText('全部工作流已恢复。').waitFor();
    assert.equal(await input.inputValue(),original);
    assert.equal((await send('warm-restored',{temperature:31.26})).status(),200);
    const restoredVariable = (await (await variable()).json()).variable;
    assert.equal(restoredVariable.value,'高温 31.3 °C');
    await button('暂停工作流').click();
    await acceptAction(page,'暂停工作流');
    await notice.getByText('工作流已暂停。').waitFor();
    assert.equal((await send('after-pause',{temperature:32})).headers()['x-workflow-reason'],'paused');
    const deadline = Date.now() + 6000;
    while ((await variable()).status() === 200 && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve,100));
    assert.equal((await variable()).status(),404);

    phase = '并发编辑、保护其他节点和锁定';
    const paused = (await (await response(graphs)).json()).current;
    const graph = paused.graphs[0];
    graph.nodes[1].payload.ttl_seconds = 9;
    graph.positions = {calculate:{x:8,y:12},write:{x:320,y:12}};
    assert.equal((await response(graphs,{operation:'save',revision:paused.revision,graph})).status(),200);
    await input.fill('label = "conflict draft"');
    await button('发布修改').click();
    await notice.getByText(/草稿已保留/).waitFor();
    assert.equal(await input.inputValue(),'label = "conflict draft"');
    await button('重新读取').click();
    await acceptAction(page,'放弃草稿');
    await page.waitForFunction(() => document.querySelector('.studio-code textarea').value.startsWith('temperature'));
    await input.fill('label = "reloaded"');
    await button('发布修改').click();
    await notice.getByText('已保存，工作流暂停中。').waitFor();
    const updated = (await (await response(graphs)).json()).current.graphs[0];
    assert.deepEqual(updated.positions,graph.positions);
    assert.deepEqual(updated.nodes[1],graph.nodes[1]);

    phase = '工作流阈值节点、初始状态模拟和温度回差';
    await open('#workflow');
    const map = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const act = name => map.getByRole('button',{name,exact:true}).click();
    const view = async name => {
      if (mobile) await map.locator('.automation-views').getByRole('button',{name,exact:true}).click();
    };
    const record = map.locator('.workflow-feedback');
    await act('温度滞回示例');
    await map.getByLabel('工作流 ID',{exact:true}).fill('temp-hysteresis');
    await view('属性');
    const state = map.getByLabel('step-1 模拟初始状态',{exact:true});
    const upper = map.getByLabel('上限（达到即触发）',{exact:true});
    const lower = map.getByLabel('下限（达到即解除）',{exact:true});
    await upper.fill('3e1');
    assert.equal(await lower.inputValue(),'27');
    await state.selectOption('hot');
    await view('调试');
    await map.getByLabel('事件样本 JSON',{exact:true}).fill('{"temperature":29}');
    await view('属性');
    await map.getByRole('button',{name:'step-1 单步调试',exact:true}).click();
    const projection = JSON.parse(await map.locator('.workflow-script-output').textContent());
    assert.deepEqual(projection,{event:{temperature:29},hot:true,edge:'steady'});
    await act('模拟执行');
    await record.getByText('样本事件通过。').waitFor();
    const reading = key => response('/api/variables?namespace=business&key='+key);
    assert.equal((await reading('temperature.high')).status(),404);
    await act('保存工作流');
    await record.getByText(/工作流已保存/).waitFor();
    await act('启用');
    await map.getByRole('button',{name:'暂停',exact:true}).waitFor();
    const graphsState = (await (await response(graphs)).json()).current;
    const savedThreshold = graphsState.graphs.find(item => item.id === 'temp-hysteresis');
    assert.equal(savedThreshold.paused,false);
    assert.equal(savedThreshold.nodes[0].hysteresis.high,30);
    for (const [i, temperature, hot] of [[1,30,true],[2,29,true],[3,27,false],[4,29,false],[5,31,true]]) {
      const input = await response('/api/workflow/input',{event_id:'threshold-'+i,node_id:'graph.temp-hysteresis',payload:{temperature}});
      assert.equal(input.status(),200);
      assert.equal((await (await reading('temperature.high')).json()).variable.value,hot);
      assert.equal((await (await reading('display.temperature')).json()).variable.value,(hot?'高温 ':'正常 ')+temperature+' °C');
    }
    const duplicate = await response('/api/workflow/input',{event_id:'threshold-5',node_id:'graph.temp-hysteresis',payload:{temperature:25}});
    assert.equal(duplicate.headers()['x-workflow-reason'],'duplicate');
    assert.equal((await (await reading('temperature.high')).json()).variable.value,true);
    await view('属性');
    assert.equal(await upper.inputValue(),'3e1');
    assert.equal(await state.inputValue(),'cold');
    await capture('studio-hysteresis');

    phase = '锁定后清除脚本草稿';
    await open('#script-studio');
    await studio.getByLabel('选择脚本').selectOption({label:'温度看板 / calculate'});
    await input.fill('label = "discard on lock"');
    await page.locator('#logout').click();
    await acceptAction(page,'锁定工作台');
    await page.locator('#login').waitFor();
    assert.ok(await page.evaluate(() => !scriptStudioDirty()));
    assert.equal(errors.length,0);
  } finally {
    await page.close();
  }
}

async function main() {
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER,headless:true,args:['--no-sandbox']});
  try {
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      const root = await fs.mkdtemp(path.join(os.tmpdir(),'streambridge-studio-'));
      let instance;
      try {
        instance = await launch(root);
        await exercise(browser,instance,viewport);
        console.log('脚本工作室 Chrome ' + viewport.width + ' px 通过');
      } finally {
        await stop(instance?.child);
        await fs.rm(root,{recursive:true,force:true});
      }
    }
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  // Keep request headers and generated authentication values out of output.
  const site = error.stack?.split('\n').find(line => line.includes('script-studio-smoke.cjs:'))?.trim() || '';
  console.error('脚本工作室回归失败 · ' + phase + ' · ' + error.name + ' · ' + site);
  process.exitCode = 1;
});
