'use strict';

const {acceptAction} = require('./browser-controls.cjs');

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

async function launch(root, persist = false) {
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
    env:{...process.env, STREAMBRIDGE_PERSIST_VARIABLES:persist ? '1' : '0',
      WORKFLOW_LOCAL_USER:randomBytes(12).toString('hex'), WORKFLOW_LOCAL_PASS:randomBytes(16).toString('hex')}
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
  const manual = page.locator('form[data-node="set_variable"]');
  await manual.locator('select').selectOption('business');
  const manualKey = 'business-' + viewport.width;
  await manual.locator('input').nth(0).fill(manualKey);
  await manual.locator('input').nth(1).fill('9007199254740993');
  await manual.locator('input').nth(2).fill('120');
  const written = page.waitForResponse(response => new URL(response.url()).pathname === '/api/workflow' && response.request().method() === 'POST');
  await manual.getByRole('button',{name:'触发动作'}).click();
  assert.equal((await written).status(), 200);
  const openTool = async id => {
    if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator(id).click();
  };
  await openTool('#variables');
  const scope = page.getByLabel('命名空间', {exact:true});
  await scope.selectOption('business');
  await page.getByRole('button',{name:manualKey,exact:true}).click();
  await page.locator('.variables-result pre').filter({hasText:/^9007199254740993$/}).waitFor();
  await page.getByRole('button',{name:'观察变更',exact:true}).click();
  await page.getByText(/正在观察/).waitFor();
  const postIncrement = await page.request.post(url+'/api/variables',{
    headers:{Authorization:'Bearer '+code,Origin:url},
    data:{operation:'increment',namespace:'business',key:manualKey,delta:1,ttl_seconds:2}
  });
  assert.equal(postIncrement.status(), 200);
  await page.locator('.variables-result pre').filter({hasText:/^9007199254740994$/}).waitFor();
  assert.equal(await page.getByLabel('变量 JSON 值').inputValue(), '9007199254740993', 'observation replaced an unsaved draft');
  if (artifacts) {
    await fs.mkdir(artifacts,{recursive:true});
    await page.evaluate(() => scrollTo(0, 0));
    await page.screenshot({path:path.join(artifacts,'variables-live-'+viewport.width+'.png'),animations:'disabled'});
  }
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,'variables overflow');
  await page.locator('.variables-history strong').filter({hasText:manualKey+' · 到期'}).waitFor();
  await page.locator('.variables-result').filter({hasText:'变量不存在或已过期'}).waitFor();
  await page.getByRole('button',{name:'停止观察'}).click();
  await openTool('#workflow');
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
  await click('定位或连接 step-1');
  await input('step-1 类型').selectOption('condition');
  await input('step-1 条件成立').selectOption('step-2');
  await click('定位或连接 step-2');
  await input('参数来源').selectOption('fixed');
  await input('固定值（JSON）').fill('{');
  await input('写入变量名').fill(key);
  await click('定位或连接 step-1');
  await click('定位或连接 step-2');
  assert.equal(await input('固定值（JSON）').inputValue(),'{');
  await click('模拟执行');
  await feedback.getByText('步骤 step-2 的固定值需要有效的 JSON。',{exact:true}).waitFor();
  await input('固定值（JSON）').fill('42');
  await input('参数来源').selectOption('mapping');
  await input('写入变量名').fill(key);
  await input('变量类型').selectOption('number');
  assert.equal(await input('值取自事件 JSON 指针').inputValue(),'/value');
  await click('专家 JSON');
  assert.deepEqual(JSON.parse(await input('固定动作参数（留空使用整个事件）').inputValue()), {key,namespace:'web',type:'number',ttl_seconds:60});
  await click('使用表单');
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
  await acceptAction(page);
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
  await acceptAction(page);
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
  const openStepMenu = async id => {
    const title = panel.getByRole('button',{name:'定位或连接 '+id});
    if (mobile) await panel.getByRole('button',{name:id+'，更多操作'}).tap();
    else await title.click({button:'right'});
  };
  const menuItem = name => page.getByRole('menuitem',{name,exact:true}).click();
  await openStepMenu('step-2');
  await menuItem('复制步骤');
  assert.equal(await input('写入变量名').inputValue(),'display.temperature');
  await input('step-3 类型').selectOption('recording_trigger');
  await input('参数来源').selectOption('fixed');
  await input('视频源').selectOption('workflow-local');
  await click('step-3 单步调试');
  await panel.getByText('调试通过').waitFor();
  await input('step-3 类型').selectOption('director_scene');
  await input('参数来源').selectOption('fixed');
  await input('视频源').selectOption('workflow-local');
  await input('滤镜模板').selectOption('director');
  await input('场景命令').selectOption('trigger');
  await input('触发标识').fill('test');
  await input('场景').selectOption('guard');
  await input('调度方式').selectOption('overlay');
  await openStepMenu('step-3');
  await menuItem('单步调试');
  await panel.getByText('调试通过').waitFor();
  await openStepMenu('step-3');
  await menuItem('删除步骤');
  await acceptAction(page);
  assert.equal(await panel.locator('.workflow-map li').count(),2);
  await click('定位或连接 step-1');
  const output = panel.locator('.workflow-script-output');
  for (const [preset,expected] of [['quality','42'], ['detection','人员'], ['conversion','2.68 kW'], ['temperature','高温 31.3 °C']]) {
    await input('step-1 脚本模板').selectOption(preset);
    await click('载入模板和样本');
    await acceptAction(page);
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
  await acceptAction(page);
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
  const download = page.waitForEvent('download');
  await click('导出 YAML');
  const saved = await download;
  assert.equal(saved.suggestedFilename(),temperature+'.yaml');
  const data = await fs.readFile(await saved.path());
  assert.match(data.toString(),/paused.*true/);
  const upload = input('工作流 YAML 文件');
  const file = buffer => ({name:'workflow.yaml',mimeType:'application/yaml',buffer});
  await upload.setInputFiles(file(Buffer.from('id: a\nid: b')));
  await feedback.getByText(/请检查 YAML/).waitFor();
  assert.equal(await input('工作流 ID').inputValue(),temperature);
  await upload.setInputFiles(file(data));
  await feedback.getByText(/已有同名工作流/).waitFor();
  assert.equal(await input('工作流 ID').inputValue(),'');
  const imported = 'copy-'+viewport.width;
  await input('工作流 ID').fill(imported);
  await click('载入自动触发样本');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。').waitFor();
  await click('保存工作流');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+imported,{exact:true}).waitFor();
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
  console.log('Workflow browser passed',viewport.width,'px, script templates, links, simulation, revision recovery, HTTP debounce, replay, schedule, real gateway namespace, TTL observer and hotspot action');
  await page.close();
}

async function verifyRestart(root) {
  const snapshots = path.join(root, 'gateway.yaml.streambridge-variables.json');
  let instance;
  const variables = async (query, body, expected = 200) => {
    const response = await fetch(instance.url + '/api/variables' + query, {
      method:body ? 'POST' : 'GET', body,
      headers:{Authorization:'Bearer ' + instance.code, Origin:instance.url, 'Content-Type':'application/json'}
    });
    assert.equal(response.status, expected, 'unexpected variable response in restart test');
    return response.json();
  };
  const put = async (namespace, value, ttl) => {
    const fields = {operation:'set',namespace,key:'same.key',type:'number',ttl_seconds:ttl};
    const body = JSON.stringify(fields).slice(0,-1) + ',"value":' + value + '}';
    const {variable} = await variables('', body);
    assert.equal(variable.value_json, value);
    return variable;
  };
  try {
    instance = await launch(root, true);
    assert.equal((await variables('?view=namespaces')).persistent, true);
    const camera = await put('camera', '9007199254740993', 60);
    const business = await put('business', '9007199254740995', 60);
    const before = await variables('?view=changes&namespace=business');
    const short = await put('web', '5', 1);
    await stop(instance.child);
    if (process.platform !== 'win32') assert.equal((await fs.stat(snapshots)).mode & 0o777, 0o600);
    await new Promise(resolve => setTimeout(resolve, Math.max(0, Date.parse(short.expires_at)-Date.now()+100)));
    instance = await launch(root, true);
    for (const [name, expected] of [['camera',camera], ['business',business]]) {
      const {variable} = await variables('?namespace='+name+'&key=same.key');
      assert.deepEqual(variable, expected, 'snapshot should preserve value, expiry and revision');
    }
    await variables('?namespace=web&key=same.key', undefined, 404);
    const after = await variables('?view=changes&namespace=business&epoch='+before.epoch+'&after='+before.cursor);
    assert.notEqual(after.epoch, before.epoch);
    assert.equal(after.gap, true);
    assert.deepEqual(after.changes, []);
    const next = await put('web', '6', 60);
    assert(BigInt(next.revision_text) > BigInt(short.revision_text));
    console.log('Gateway restart passed, exact values in separate namespaces, absolute expiry, revision and history reset');
  } finally {
    await stop(instance?.child);
  }
}

async function verifyMQTTSettings(browser, instance, viewport, saved) {
  const page = await browser.newPage({viewport, isMobile:viewport.width < 640, hasTouch:viewport.width < 640});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(8000);
  try {
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#network').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#network').click();
    const field = key => page.locator('[data-field="' + key + '"]');
    if (!saved) {
      await field('broker').first().fill('$' + '{SMOKE_MQTT_BROKER}');
      await field('client_id').first().fill('local-sensors');
      await field('workflow_ids').first().fill('sensor, alarm');
      await field('workflow_rate').first().fill('3');
      await field('workflow_account').first().fill('sensor-relay');
      await page.getByRole('button', {name:'新增 MQTT 客户端'}).click();
      await field('broker').nth(1).fill('$' + '{SMOKE_MQTT_OTHER}');
      await field('workflow_ids').nth(1).fill('business');
      await field('workflow_rate').nth(1).fill('1');
      await page.getByRole('switch', {name:'允许 MQTT 触发场景'}).nth(1).check();
    }
    assert.deepEqual(await field('workflow_ids').evaluateAll(nodes => nodes.map(node => node.value)), ['sensor\nalarm', 'business']);
    assert.deepEqual(await field('workflow_account').evaluateAll(nodes => nodes.map(node => node.value)), ['sensor-relay','']);
    assert.deepEqual(await field('workflow_rate').evaluateAll(nodes => nodes.map(node => node.value)), ['3','1']);
    const switches = page.getByRole('switch',{name:'允许 MQTT 触发场景'});
    assert(!await switches.first().isChecked());
    assert(await switches.nth(1).isChecked());
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, 'MQTT panel overflow');
    if (!saved) {
      const completed = page.waitForResponse(r => new URL(r.url()).pathname === '/api/save');
      await page.locator('#save').click();
      assert.equal((await completed).status(), 200, 'MQTT settings were not saved');
    }
    if (artifacts) {
      const mqtt = page.locator('.panel').filter({has:page.getByRole('heading', {name:'MQTT 接入',exact:true})});
      await mqtt.screenshot({path:path.join(artifacts,'mqtt-'+viewport.width+'.png'),animations:'disabled'});
    }
    assert.deepEqual(errors, []);
    console.log('Gateway MQTT configuration passed',viewport.width,'px, independent allowlists, rate and scene grants');
  } finally {
    await page.close();
  }
}

async function main() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(),'sb-workflow-ui-'));
  let gateway, browser;
  try {
    await verifyRestart(root);
    gateway = await launch(root);
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await exercise(browser,gateway.url,gateway.code,viewport);
    }
    // Save without applying, so the placeholders never create broker traffic.
    await verifyMQTTSettings(browser, gateway, {width:1366,height:900}, false);
    await verifyMQTTSettings(browser, gateway, {width:390,height:844}, true);
  } finally {
    await browser?.close();
    await stop(gateway?.child);
    await fs.rm(root,{recursive:true,force:true});
  }
}
main().catch(error => { console.error(error.message); process.exitCode = 1; });
