'use strict';

delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');
const {spawn} = require('node:child_process');
const {randomBytes} = require('node:crypto');
const fs = require('node:fs/promises');
const assert = require('node:assert/strict');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const repo = path.resolve(__dirname,'..');
const executable = path.resolve(process.argv[2] || path.join(repo,'bin',process.platform === 'win32' ? 'streambridge.exe' : 'streambridge'));
const browserPath = process.env.STREAMBRIDGE_TEST_BROWSER;
const artifacts = process.env.STREAMBRIDGE_TEST_ARTIFACTS;

async function unusedPort() {
  return new Promise((resolve,reject) => {
    const listener = net.createServer();
    listener.once('error',reject);
    listener.listen(0,'127.0.0.1',() => {
      const port = listener.address().port;
      listener.close(() => resolve(port));
    });
  });
}

async function launch(root) {
  const port = await unusedPort();
  const file = path.join(root,'gateway.yaml');
  // Use only a loopback path and an on-demand input. No camera, GB or broker.
  await fs.writeFile(file,[
    'schema_version: 1',
    'rtsp_listen: 127.0.0.1:' + port,
    'sources:',
    '  - id: workflow-local',
    '    url: rtsp://127.0.0.1:1/idle',
    '    on_demand: true',
    '    rtsp_outputs:',
    '      - path: /workflow',
    '        username: ${WORKFLOW_LOCAL_USER}',
    '        password: ${WORKFLOW_LOCAL_PASS}',
    '        filter: director',
    'filters:',
    '  - id: director',
    '    director_scenes:',
    '      - id: guard',
    '        audio: mute',
    '        layers:',
    '          - {type: text, text: 守望, x: 20, y: 20}',
    '        hotspots:',
    '          - {id: fire-flow, label: 执行流程, x_percent: 4, y_percent: 4, width_percent: 20, height_percent: 12, action: workflow, workflow_node_id: graph.hotspot-flow}',
    '          - {id: choose-wide, label: 切换广角, x_percent: 27, y_percent: 4, width_percent: 20, height_percent: 12, action: scene, target_scene: wide}',
    '      - id: wide',
    '        audio: mute',
    '        layers:',
    '          - {type: text, text: 广角视图, x: 20, y: 20}',
    ''
  ].join('\n'));
  const codePath = path.join(root,'code');
  const child = spawn(executable,['run','--web','--config',file,'--web-port','0','--web-code-file',codePath],{
    stdio:['ignore','pipe','ignore'],
    env:{...process.env, WORKFLOW_LOCAL_USER:randomBytes(12).toString('hex'), WORKFLOW_LOCAL_PASS:randomBytes(16).toString('hex')}
  });
  try {
    const url = await new Promise((resolve,reject) => {
      let chunks = '';
      const timer = setTimeout(() => reject(Error('gateway port timeout')),8000);
      child.once('error',() => { clearTimeout(timer); reject(Error('gateway launch failed')); });
      child.once('exit',() => { clearTimeout(timer); reject(Error('gateway exited before startup')); });
      child.stdout.on('data',data => {
        chunks = (chunks+data).slice(-4096);
        const match = chunks.match(/http:\/\/127\.0\.0\.1:[0-9]+/);
        if (match) { clearTimeout(timer); resolve(match[0]); }
      });
    });
    return {child,url,code:(await fs.readFile(codePath,'utf8')).trim()};
  } catch (error) {
    await stop(child);
    throw error;
  }
}

async function stop(child) {
  if (!child?.pid || child.exitCode !== null || child.signalCode !== null) return;
  const done = new Promise(resolve => child.once('close', resolve));
  child.kill();
  const timer = setTimeout(() => child.kill('SIGKILL'),3000);
  await done;
  clearTimeout(timer);
}

async function exercise(browser, url, code, viewport) {
  const mobile = viewport.width < 640;
  const page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'});
  await page.addInitScript(() => Object.defineProperty(window, 'VideoDecoder', {value: undefined, configurable: true}));
  const errors = [];
  page.setDefaultTimeout(8000);
  page.on('pageerror',error => errors.push(error.message));
  page.on('dialog',dialog => dialog.accept());
  await page.goto(url);
  await page.locator('#code').fill(code);
  await page.locator('#signin button[type=submit]').click();
  await page.locator('#workspace').waitFor();
  const graph = {id:'hotspot-flow',name:'热点工作流',paused:false,entry:'write',nodes:[{
    id:'write',action:'set_variable',payload:{key:'hotspot-fired',type:'string',value:'clicked',ttl_seconds:60}
  }]};
  const graphStateResponse = await page.request.get(url+'/api/workflow/graphs',{
    headers:{Authorization:'Bearer '+code,Origin:url}
  });
  assert.equal(graphStateResponse.status(),200);
  const graphRevision = (await graphStateResponse.json()).current.revision;
  const graphSaved = await page.request.post(url+'/api/workflow/graphs',{
    headers:{Authorization:'Bearer '+code,Origin:url},data:{operation:'save',revision:graphRevision,graph}
  });
  assert.equal(graphSaved.status(),200,'could not seed the local hotspot workflow');
  if (!await page.locator('#director').isVisible()) {
    await page.locator('#nav-toggle').click();
    await page.locator('#director').waitFor({state:'visible'});
  }
  await page.locator('#workflow').click();
  const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
  const click = name => panel.getByRole('button',{name,exact:true}).click();
  const input = name => panel.getByLabel(name,{exact:true});
  const feedback = panel.locator('.workflow-feedback');
  const id = 'sample-' + viewport.width;
  const key = 'browser-' + viewport.width;
  const readVariable = async () => {
    const response = await page.request.get(url+'/api/variables?key='+key, {headers:{Authorization:'Bearer '+code}});
    if (response.status() === 404) return null;
    assert.equal(response.status(),200);
    return (await response.json()).variable;
  };
  const capture = async label => {
    const width = await page.evaluate(() => [innerWidth,document.documentElement.scrollWidth]);
    assert.equal(width[0],width[1],label+' layout overflow');
    if (artifacts) {
      await fs.mkdir(artifacts,{recursive:true});
      await page.screenshot({path:path.join(artifacts,'workflow-'+label+'-'+viewport.width+'.png'),animations:'disabled'});
    }
  };
  await click('新建工作流');
  await input('工作流 ID').fill(id);
  await click('添加步骤');
  await input('step-1 类型').selectOption('condition');
  await input('step-1 条件成立').selectOption('step-2');
  await input('固定动作参数（留空使用整个事件）').fill('{"key":"'+key+'","type":"number","ttl_seconds":60}');
  await input('值取自事件 JSON 指针').fill('/value');
  await input('事件样本 JSON').fill('{"value":9007199254740993}');
  await input('step-2 临时失败重试').selectOption('2');
  await input('回放保留（秒）').fill('60');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。',{exact:true}).waitFor();
  assert.match(await panel.locator('.workflow-map').innerText(),/成立 → step-2/);
  assert.equal(await readVariable(),null);
  await click('保存工作流');
  const state = text => panel.getByText(text+' · HTTP 输入节点 graph.'+id,{exact:true});
  await state('已暂停').waitFor();
  await click('启用');
  await state('运行中').waitFor();
  await click('执行已保存版本');
  await feedback.getByText('执行完成。',{exact:true}).waitFor();
  await page.locator('.workflow-history-item').filter({hasText:'graph.'+id}).waitFor();
  const initial = await readVariable();
  assert.equal(initial.value_json,'9007199254740993');
  const replay = page.locator('.workflow-replay').first();
  await replay.getByRole('button',{name:'隔离回放'}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  assert.equal((await readVariable()).revision,initial.revision);
  await click('暂停');
  await state('已暂停').waitFor();
  await panel.locator('.workflow-versions summary').click();
  await click('恢复所选版本');
  await feedback.getByText('已恢复工作流版本。').waitFor();
  await state('运行中').waitFor();
  await click('暂停');
  await state('已暂停').waitFor();
  await click('温度看板示例');
  const temperature = 'meter-' + viewport.width;
  await input('工作流 ID').fill(temperature);
  await input('step-1 下一步').selectOption('');
  await panel.locator('.workflow-map .invalid').waitFor();
  const from = panel.getByRole('button',{name:'step-1 从下一步连线'});
  const destination = panel.getByRole('button',{name:'定位或连接 step-2'});
  if (mobile) {
    await from.tap();
    await destination.tap();
  } else {
    await from.dragTo(destination);
  }
  assert.equal(await input('step-1 下一步').inputValue(),'step-2');
  await destination.press('Enter');
  assert.equal(await input('step-2 类型').evaluate(el=>document.activeElement===el),true);
  const output = panel.locator('.workflow-script-output');
  for (const [preset,expected] of [['quality','42'], ['detection','人员'], ['conversion','2.68 kW'], ['temperature','高温 31.3 °C']]) {
    await input('step-1 脚本模板').selectOption(preset);
    await click('载入模板和样本');
    await click('step-1 单步调试');
    await output.waitFor();
    assert.equal(JSON.parse(await output.innerText()).label,expected);
  }
  await input('step-1 脚本').evaluate(el => el.scrollIntoView({block:'center'}));
  assert.equal(await input('step-1 脚本').evaluate(el => el.scrollWidth <= el.clientWidth && el.scrollLeft === 0), true);
  await capture('script');
  await input('step-1 脚本').fill('value = 4\nlabel = value / 0');
  await click('step-1 单步调试');
  await panel.getByText(/第 2 行.*除数不能为零/).waitFor();
  await click('载入模板和样本');
  await input('自动触发').selectOption('calendar');
  await input('停用日期').fill('2027-01-01');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。',{exact:true}).waitFor();
  await input('自动触发').selectOption('alert');
  await input('告警时机').selectOption('both');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。',{exact:true}).waitFor();
  await panel.locator('.workflow-trigger').evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('links');
  await input('自动触发').selectOption('http');
  await input('输入防抖（毫秒）').fill('350');
  await input('回放保留（秒）').fill('60');
  await click('保存工作流');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  await click('启用');
  await panel.getByText('运行中 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const post = (seq,value) => page.request.post(url+'/api/workflow/input',{
    headers:{Authorization:'Bearer '+code,'X-Idempotency-Key':temperature+'-'+seq},
    data:{node_id:'graph.'+temperature,payload:{temperature:value}}
  });
  const reading = async () => {
    const response = await page.request.get(url+'/api/variables?key=display.temperature',{headers:{Authorization:'Bearer '+code}});
    return response.ok() ? (await response.json()).variable : null;
  };
  const prior = await reading();
  assert.equal((await post(1,20)).status(),202);
  assert.equal((await post(2,32)).status(),202);
  const duplicate = await post(2,33);
  assert.equal(duplicate.status(),409);
  assert.equal(duplicate.headers()['x-workflow-reason'],'duplicate');
  const deadline = Date.now()+4000;
  let latest = prior;
  while (latest?.revision === prior?.revision && Date.now()<deadline) {
    await new Promise(resolve => setTimeout(resolve,80));
    latest = await reading();
  }
  assert.equal(latest.value,'高温 32 °C');
  await page.getByRole('button',{name:'刷新记录'}).click();
  await page.locator('.workflow-history-item').filter({hasText:'graph.'+temperature}).waitFor();
  await replay.getByRole('button',{name:'隔离回放'}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  assert.equal((await reading()).revision,latest.revision);
  await capture('replay');
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  await input('自动触发').selectOption('interval');
  await input('周期（秒）').fill('5');
  await input('step-1 脚本').fill('label = text(read("/trigger"))');
  await click('载入自动触发样本');
  assert.equal(JSON.parse(await input('事件样本 JSON').inputValue()).trigger,'interval');
  await click('保存工作流');
  await feedback.getByText(/工作流已保存/).waitFor();
  await click('启用');
  await panel.getByText('运行中 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const waitForTick = Date.now()+8000;
  while ((await reading())?.value !== 'interval' && Date.now()<waitForTick) await new Promise(resolve => setTimeout(resolve,150));
  assert.equal((await reading()).value,'interval');
  await page.getByRole('button',{name:'刷新记录'}).click();
  await page.locator('.workflow-schedule-status').filter({hasText:'已执行'}).waitFor();
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const jpeg = Buffer.from((await page.evaluate(() => {
    const canvas = document.createElement('canvas'); canvas.width = 320; canvas.height = 180;
    const context = canvas.getContext('2d'); context.fillStyle = '#287e71'; context.fillRect(0,0,320,180);
    return canvas.toDataURL('image/jpeg',0.8).split(',')[1];
  })), 'base64');
  const multipart = Buffer.concat([
    Buffer.from('--hotspot\r\nContent-Type: image/jpeg\r\nContent-Length: '+jpeg.length+'\r\n\r\n'),
    jpeg,
    Buffer.from('\r\n--hotspot--\r\n')
  ]);
  await page.route('**/api/preview*', route => route.fulfill({status:200,
    headers:{'Content-Type':'multipart/x-mixed-replace; boundary=hotspot','Cache-Control':'no-store'},body:multipart}));
  await page.locator('#director').evaluate(node => node.click());
  await page.getByRole('button',{name:'实时输出',exact:true}).click();
  await page.locator('.director-hotspot-button').first().waitFor({state:'visible'});
  assert.equal(await page.locator('.director-hotspot-button').count(),2);
  await page.evaluate(() => {
    document.querySelector('#sidebar').classList.remove('expanded');
    document.querySelector('#nav-toggle').setAttribute('aria-expanded','false');
    document.querySelector('#nav-scrim').hidden = true;
    document.body.classList.remove('drawer-open');
  });
  await page.waitForFunction(() => !document.querySelector('#sidebar')?.classList.contains('expanded'));
  await page.getByRole('button',{name:'执行流程',exact:true}).click();
  const hotspotDeadline = Date.now()+3000;
  let hotspotValue = null;
  while (!hotspotValue && Date.now()<hotspotDeadline) {
    const response = await page.request.get(url+'/api/variables?key=hotspot-fired',{headers:{Authorization:'Bearer '+code}});
    if (response.ok()) hotspotValue = (await response.json()).variable.value;
    else await new Promise(resolve=>setTimeout(resolve,60));
  }
  assert.equal(hotspotValue,'clicked','browser hotspot did not execute its real gateway workflow node');
  await page.evaluate(() => {
    document.querySelector('#sidebar').classList.remove('expanded');
    document.querySelector('#nav-toggle').setAttribute('aria-expanded','false');
    document.querySelector('#nav-scrim').hidden = true;
    document.body.classList.remove('drawer-open');
  });
  const sceneCommand = page.waitForResponse(response => {
    const request = response.request();
    return new URL(response.url()).pathname === '/api/director' && request.method() === 'POST';
  });
  await page.getByRole('button',{name:'切换广角',exact:true}).evaluate(node => node.click());
  assert.equal((await sceneCommand).status(),200,'browser hotspot could not switch to its configured scene');
  assert.deepEqual(errors,[]);
  console.log('Workflow browser passed',viewport.width,'px, script templates, links, simulation, revision recovery, HTTP debounce, replay, schedule and real gateway hotspot action');
  await page.close();
}

async function main() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(),'sb-workflow-ui-'));
  let gateway, browser;
  try {
    gateway = await launch(root);
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await exercise(browser,gateway.url,gateway.code,viewport);
    }
  } finally {
    await browser?.close();
    await stop(gateway?.child);
    await fs.rm(root,{recursive:true,force:true});
  }
}
main().catch(error => { console.error(error.message); process.exitCode = 1; });
