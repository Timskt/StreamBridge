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
const http = require('node:http');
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

async function launch(root, persist = false, writeFixture = true, webhookURL = 'http://127.0.0.1:1/events') {
  const port = await unusedPort();
  const file = path.join(root,'gateway.yaml');
  // Use only a loopback path and an on-demand input. No camera, GB or broker.
  const fixture = [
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
    '    virtual_channels:',
    '      - id: wide',
    '        width: 320',
    '        height: 180',
    '        filter: director',
    '        rtsp_outputs:',
    '          - path: /wide',
    '            username: ${WORKFLOW_LOCAL_USER}',
    '            password: ${WORKFLOW_LOCAL_PASS}',
    'filters:',
    '  - id: director',
    '    layers:',
    '      - type: text',
    '        text: 事件插播',
    '        appearance: {id: smoke-insert, mode: event, event: smoke-alarm, duration_seconds: 60}',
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
  ].join('\n');
  if (writeFixture) await fs.writeFile(file, fixture);
  const codePath = path.join(root,'code');
  const child = spawn(executable,['run','--web','--config',file,'--web-port','0','--web-code-file',codePath],{
    stdio:['ignore','pipe','ignore'],
    env:{...process.env, STREAMBRIDGE_PERSIST_VARIABLES:persist ? '1' : '0',
      SMOKE_WEBHOOK_URL:webhookURL,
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
  const view = async name => {
    if (!mobile) return;
    const item = page.locator('.automation-views').getByRole('button',{name,exact:true});
    if (await item.getAttribute('aria-current') !== 'step') await item.tap();
    assert.equal(await item.getAttribute('aria-current'),'step');
  };
  const capture = async label => {
    const width = await page.evaluate(() => [innerWidth,document.documentElement.scrollWidth]);
    assert.equal(width[0],width[1],label+' layout overflow');
    if (artifacts) {
      await fs.mkdir(artifacts,{recursive:true});
      await page.screenshot({path:path.join(artifacts,label+'-'+viewport.width+'.png'),animations:'disabled'});
    }
  };
  await openTool('#variables');
  const scope = page.getByLabel('命名空间', {exact:true});
  await scope.selectOption('business');
  await page.getByRole('button',{name:manualKey,exact:true}).click();
  await page.locator('.variables-result pre').filter({hasText:/^9007199254740993$/}).waitFor();
  if (mobile) {
    const back = page.getByRole('button',{name:'返回变量列表'});
    await back.waitFor();
    await page.waitForFunction(() => document.activeElement.classList.contains('variables-heading'));
    assert(await back.evaluate(el => el.getBoundingClientRect().top >= 98 && el.getBoundingClientRect().bottom < innerHeight));
    await back.tap();
    assert.equal(await page.evaluate(() => document.activeElement.dataset.key),manualKey);
    await capture('variables-list');
  }
  await page.getByRole('button',{name:'观察变更',exact:true}).click();
  await view('历史');
  await page.getByText(/正在观察/).waitFor();
  const postIncrement = await page.request.post(url+'/api/variables',{
    headers:{Authorization:'Bearer '+code,Origin:url},
    data:{operation:'increment',namespace:'business',key:manualKey,delta:1,ttl_seconds:5}
  });
  assert.equal(postIncrement.status(), 200);
  await view('详情');
  await page.locator('.variables-result pre').filter({hasText:/^9007199254740994$/}).waitFor();
  assert.equal(await page.getByLabel('变量 JSON 值').inputValue(), '9007199254740993', 'observation replaced an unsaved draft');
  const observedRow = page.getByRole('button',{name:manualKey,exact:true,includeHidden:true});
  assert.equal(await observedRow.locator('.variable-preview').textContent(),'9007199254740994');
  assert.equal(await observedRow.locator('.variable-ttl').getAttribute('datetime'),(await postIncrement.json()).variable.expires_at);
  await page.evaluate(() => scrollTo(0, 0));
  await capture('variables-live');
  await view('历史');
  await page.locator('.variables-plot').filter({hasText:'9007199254740993 至 9007199254740994'}).waitFor();
  await capture('variables-history');
  await page.locator('.variables-history strong').filter({hasText:manualKey+' · 到期'}).waitFor();
  await view('详情');
  await page.locator('.variables-result').filter({hasText:'变量不存在或已过期'}).waitFor();
  assert.equal(await observedRow.count(),0);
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
  const selectStep = async id => {
    await view('画布');
    await click('定位或连接 '+id);
    await view('属性');
  };
  await click('新建工作流');
  assert(await panel.locator('.workflow-library button').evaluateAll(actions => actions.every(action => {
    const label = document.createRange();
    label.selectNodeContents(action);
    const bounds = action.getBoundingClientRect();
    return Array.from(label.getClientRects()).every(rect => rect.left >= bounds.left - 1 && rect.right <= bounds.right + 1);
  })), 'node palette label crosses its control');
  await input('工作流 ID').fill(id);
  await click('添加更新变量');
  await selectStep('step-1');
  await input('step-1 类型').selectOption('condition');
  assert(await input('step-1 类型').evaluate(el => document.activeElement === el));
  const operator = input('step-1 比较方式');
  await operator.selectOption('gt');
  assert(await operator.evaluate(el => document.activeElement === el));
  await input('比较值（JSON）').waitFor();
  await operator.selectOption('exists');
  assert.equal(await input('比较值（JSON）').count(), 0);
  await input('step-1 条件成立').selectOption('step-2');
  await view('画布');
  await click('添加脚本');
  await input('step-3 脚本').fill('label = "fallback"');
  await view('画布');
  await click('step-1 从不成立连线');
  await click('定位或连接 step-3');
  const paths = panel.locator('.workflow-board svg path');
  assert.deepEqual(await paths.evaluateAll(items => items.map(item => item.dataset.branch)),['next','else']);
  assert(await paths.evaluateAll(items => items.every(path => path.getTotalLength()>0)));
  await click('缩小画布');
  assert.equal(await input('画布缩放').innerText(),'90%');
  await click('放大画布');
  const first = panel.locator('li[data-node="step-1"]');
  const handle = first.locator('.workflow-step-link');
  const position = () => first.evaluate(el => ({x:el.offsetLeft,y:el.offsetTop}));
  const original = await position();
  await handle.scrollIntoViewIfNeeded();
  const box = await handle.boundingBox();
  const x = Math.round(box.x+box.width/2), y = Math.round(box.y+box.height/2);
  if (mobile) {
    const client = await page.context().newCDPSession(page);
    for (const [type,touchPoints] of [['touchStart',[{x,y}]],['touchMove',[{x:x+18,y:y+12}]],['touchEnd',[]]]) {
      await client.send('Input.dispatchTouchEvent',{type,touchPoints});
    }
    await client.detach();
  } else {
    await page.mouse.move(x,y);
    await page.mouse.down();
    await page.mouse.move(x+18,y+12,{steps:5});
    await page.mouse.up();
  }
  assert.deepEqual(await position(),{x:original.x+18,y:original.y+12});
  await click('自动排列');
  assert.deepEqual(await position(),original);
  await handle.press('Shift+ArrowRight');
  assert.deepEqual(await position(),{...original,x:original.x+16});
  await panel.locator(mobile ? '.automation-views' : '.workflow-workbench').evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-canvas');
  await selectStep('step-2');
  await input('参数来源').selectOption('fixed');
  await input('固定值（JSON）').fill('{');
  await input('写入变量名').fill(key);
  await selectStep('step-1');
  await selectStep('step-2');
  assert.equal(await input('固定值（JSON）').inputValue(),'{');
  await click('模拟执行');
  await feedback.getByText('步骤 step-2 的固定值需要有效的 JSON。',{exact:true}).waitFor();
  await view('属性');
  await input('固定值（JSON）').fill('42');
  await input('参数来源').selectOption('mapping');
  await input('写入变量名').fill(key);
  await input('变量类型').selectOption('number');
  assert.equal(await input('值取自事件 JSON 指针').inputValue(),'/value');
  await click('专家 JSON');
  assert.deepEqual(JSON.parse(await input('固定动作参数（留空使用整个事件）').inputValue()), {key,namespace:'web',type:'number',ttl_seconds:60});
  await click('使用表单');
  await input('step-2 临时失败重试').selectOption('2');
  await input('回放保留（秒）').fill('60');
  await view('调试');
  await input('事件样本 JSON').fill('{}');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。',{exact:true}).waitFor();
  assert.notEqual(await panel.locator('li[data-node="step-3"]').getAttribute('data-result'),'skipped');
  await input('事件样本 JSON').fill('{"value":9007199254740993}');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。',{exact:true}).waitFor();
  assert.equal(await panel.locator('li[data-node="step-3"]').getAttribute('data-result'),'skipped');
  assert.match(await panel.locator('.workflow-map').textContent(),/成立 → step-2/);
  assert.equal(await readVariable(),null);
  await click('保存工作流');
  const state = text => panel.getByText(text+' · HTTP 输入节点 graph.'+id,{exact:true});
  await state('已暂停').waitFor();
  await view('画布');
  assert.deepEqual(await position(),{...original,x:original.x+16});
  await view('调试');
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
  await view('属性');
  await input('step-1 下一步').selectOption('');
  await view('画布');
  await panel.locator('.workflow-map .invalid').waitFor();
  const from = panel.getByRole('button',{name:'step-1 从下一步连线'});
  const destination = panel.getByRole('button',{name:'定位或连接 step-2'});
  if (mobile) {
    await from.tap();
    await destination.tap();
  } else {
    await from.dragTo(destination);
  }
  await view('属性');
  assert.equal(await input('step-1 下一步').inputValue(),'step-2');
  await view('画布');
  await destination.press('Enter');
  assert.equal(await input('step-2 类型').evaluate(el=>document.activeElement===el),true);
  if (mobile) {
    const back = panel.getByRole('button',{name:'返回执行路径'});
    const bounds = await back.evaluate(el => {
      const rect = el.getBoundingClientRect();
      return [rect.top,rect.bottom,innerHeight,document.querySelector('.toolbar').getBoundingClientRect().bottom];
    });
    assert(bounds[0] >= bounds[3] && bounds[1] < bounds[2], 'workflow back button hidden behind toolbar '+bounds.join(','));
    await capture('workflow-properties');
    await back.tap();
    assert(await destination.evaluate(el => document.activeElement === el));
    assert(await destination.evaluate(el => {
      const rect = el.getBoundingClientRect();
      return rect.top >= document.querySelector('.toolbar').getBoundingClientRect().bottom && rect.bottom <= innerHeight;
    }));
  }
  const openStepMenu = async id => {
    await view('画布');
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
  await view('属性');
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
  await view('画布');
  const remove = panel.getByRole('button',{name:'定位或连接 step-3'});
  await remove.scrollIntoViewIfNeeded();
  await remove.press('Shift+F10');
  await page.getByRole('menuitem',{name:'删除步骤',exact:true}).press('Enter');
  await acceptAction(page);
  assert.equal(await panel.locator('.workflow-map li').count(),2);
  await handle.press('ArrowDown');
  const movedPosition = await position();
  await click('定位或连接 step-1');
  const output = panel.locator('.workflow-script-output');
  for (const [preset,expected] of [['quality','42'], ['detection','人员'], ['conversion','2.68 kW'], ['temperature','高温 31.3 °C']]) {
    await input('step-1 脚本模板').selectOption(preset);
    await click('载入模板和样本');
    await acceptAction(page);
    await click('step-1 单步调试');
    await output.waitFor();
    assert.equal(JSON.parse(await output.innerText()).label,expected);
    if (mobile) await page.waitForFunction(() => document.activeElement.matches('.workflow-debug-area summary'));
    await view('属性');
  }
  await input('step-1 脚本').evaluate(el => el.scrollIntoView({block:'center'}));
  assert.equal(await input('step-1 脚本').evaluate(el => el.scrollWidth <= el.clientWidth && el.scrollLeft === 0), true);
  await capture('workflow-script');
  await input('step-1 脚本').fill('value = 4\nlabel = value / 0');
  await click('step-1 单步调试');
  await panel.getByText(/第 2 行.*除数不能为零/).waitFor();
  await view('属性');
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
  await capture('workflow-links');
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
  await capture('workflow-replay');
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  await input('自动触发').selectOption('interval');
  await input('周期（秒）').fill('5');
  await view('属性');
  await input('step-1 脚本').fill('label = text(read("/trigger"))');
  await view('调试');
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
  assert.match(data.toString(),/positions"?:/);
  const upload = input('工作流 YAML 文件');
  const file = buffer => ({name:'workflow.yaml',mimeType:'application/yaml',buffer});
  await upload.setInputFiles(file(Buffer.from('id: a\nid: b')));
  await feedback.getByText(/请检查 YAML/).waitFor();
  assert.equal(await input('工作流 ID').inputValue(),temperature);
  await upload.setInputFiles(file(data));
  await feedback.getByText(/已有同名工作流/).waitFor();
  await view('画布');
  assert.deepEqual(await position(),movedPosition);
  await view('调试');
  assert.equal(await input('工作流 ID').inputValue(),'');
  const imported = 'copy-'+viewport.width;
  await input('工作流 ID').fill(imported);
  await click('载入自动触发样本');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。').waitFor();
  await click('保存工作流');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+imported,{exact:true}).waitFor();
  await openTool('#variables');
  await page.getByRole('button',{name:key,exact:true}).click();
  await view('历史');
  await page.getByRole('button',{name:'工作流 · '+id+' / step-2',exact:true}).click();
  await input('step-2 类型').waitFor();
  assert.equal(await input('写入变量名').inputValue(),key);
  assert.equal(await input('已保存的工作流').inputValue(),id);
  assert(!page.url().includes(key));
  await input('已保存的工作流').selectOption('hotspot-flow');
  await selectStep('write');
  assert.equal(await input('写入命名空间').inputValue(),'web');
  const appearanceID = 'appearance-' + viewport.width;
  const appearanceSource = mobile ? 'workflow-local#wide' : 'workflow-local';
  const appearanceFilter = mobile ? 'virtual-workflow-local-wide' : 'director';
  const appearanceHeaders = {Authorization:'Bearer '+code, Origin:url};
  const readAppearance = async () => {
    const response = await page.request.post(url+'/api/director', {
      headers:appearanceHeaders, data:{source:appearanceSource,filter:appearanceFilter,action:'status'}
    });
    assert.equal(response.status(),200,'could not read appearance status');
    return (await response.json()).current.appearances.find(rule => rule.id === 'smoke-insert');
  };
  await click('新建工作流');
  await view('调试');
  await input('工作流 ID').fill(appearanceID);
  await selectStep('step-1');
  await input('step-1 类型').selectOption('appearance');
  assert.equal(await input('参数来源').count(),0,'appearance must use fixed parameters');
  await input('视频源').selectOption(appearanceSource);
  await input('滤镜模板').selectOption(appearanceFilter);
  await input('出现规则').focus();
  await input('出现规则').selectOption('smoke-insert');
  assert(await input('出现规则').evaluate(el => document.activeElement === el));
  await panel.getByText('固定事件 · smoke-alarm',{exact:true}).waitFor();
  await click('step-1 单步调试');
  await panel.getByText('调试通过').waitFor();
  assert.notEqual((await readAppearance()).state,'active','debug applied an appearance to the running gateway');
  await view('属性');
  await capture('workflow-appearance');
  await view('调试');
  await click('保存工作流');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+appearanceID,{exact:true}).waitFor();
  await click('启用');
  await panel.getByText('运行中 · HTTP 输入节点 graph.'+appearanceID,{exact:true}).waitFor();
  const triggerAppearance = (command, payload) => page.request.post(url+'/api/workflow/input', {
    headers:appearanceHeaders, data:{event_id:appearanceID+'-'+command,node_id:'graph.'+appearanceID,payload}
  });
  const trigger = await triggerAppearance('trigger',{source:'ignored-source',filter:'ignored-filter',rule:'ignored-rule',event:'ignored-event'});
  assert.equal(trigger.status(),200,'fixed appearance trigger was not executed');
  const active = await readAppearance();
  assert.equal(active.state,'active');
  assert.equal(active.reason,'event');
  assert(Date.parse(active.expires_at) > Date.now());
  await selectStep('step-1');
  assert.equal(await input('视频源').inputValue(),appearanceSource);
  assert.equal(await input('滤镜模板').inputValue(),appearanceFilter);
  assert.equal(await input('出现规则').inputValue(),'smoke-insert');
  await input('规则命令').selectOption('cancel');
  assert.equal(await panel.getByText('固定事件 · smoke-alarm',{exact:true}).count(),0);
  await view('调试');
  await click('保存工作流');
  await feedback.getByText(/工作流已保存/).waitFor();
  assert.equal((await triggerAppearance('cancel',{})).status(),200,'appearance cancellation was not executed');
  const stopped = await readAppearance();
  assert.equal(stopped.state,'suppressed');
  assert.equal(stopped.reason,'cancelled');
  await click('删除');
  await acceptAction(page);
  await page.getByRole('option',{name:appearanceID,exact:true}).waitFor({state:'detached'});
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
  console.log('Workflow browser passed',viewport.width,'px, script templates, links, simulation, revision recovery, HTTP debounce, replay, schedule, real gateway namespace, TTL observer, appearance rule and hotspot action');
  await page.close();
}

async function exerciseSet(browser, url, code, viewport) {
  const mobile = viewport.width < 640;
  const page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,acceptDownloads:true,serviceWorkers:'block'});
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const endpoint = '/api/workflow/graphs';
  const headers = {Authorization:'Bearer '+code,Origin:url};
  async function state() {
    const response = await page.request.get(url+endpoint,{headers});
    assert.equal(response.status(),200);
    return (await response.json()).current;
  }
  async function change(command) {
    const response = await page.request.post(url+endpoint,{headers,data:command});
    assert.equal(response.status(),200);
  }
  try {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#workflow').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#workflow').click();
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    const current = await state();
    const selected = panel.getByLabel('已保存的工作流',{exact:true});
    await selected.selectOption('hotspot-flow');
    const saveFile = page.waitForEvent('download');
    await click('下载整组');
    const downloaded = await saveFile;
    assert.equal(downloaded.suggestedFilename(),'streambridge-workflows.yaml');
    const content = await fs.readFile(await downloaded.path(),'utf8');
    assert.match(content,/streambridge-workflows\/v1/);
    assert.match(content,/hotspot-flow/);
    assert(!/paused["']?: false/.test(content));

    const region = panel.getByRole('region',{name:'工作流集合预检'});
    const upload = panel.getByLabel('整组工作流 YAML 文件',{exact:true});
    const uploadYAML = value => upload.setInputFiles({name:'switched-set.yaml',mimeType:'application/yaml',buffer:Buffer.from(value)});
    const id = 'replacement-' + viewport.width;
    const yaml = [
      'schema: streambridge-workflows/v1','graphs:', '- id: ' + id, '  name: 整组测试','  entry: work','  paused: false',
      '  nodes:','  - id: work','    action: set_variable','    payload: {namespace: business, key: test, type: number, value: 9007199254740993, ttl_seconds: 30}', ''
    ].join('\n');
    const draft = panel.getByLabel('名称',{exact:true});
    if (mobile && !await draft.isVisible()) await panel.getByRole('button',{name:'调试',exact:true}).tap();
    await draft.fill('保留取消前的草稿');
    await uploadYAML(yaml);
    await region.locator('[data-change=added] dd').filter({hasText:id}).waitFor();
    assert.match(await region.locator('[data-change=removed] dd').innerText(), /hotspot-flow/);
    assert.match(await region.innerText(),/全部暂停/);
    assert.equal((await state()).revision,current.revision);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,'collection preview overflow');
    assert.equal(await region.evaluate(node => node.scrollWidth),await region.evaluate(node => node.clientWidth),'collection content overflow');
    if (artifacts) {
      await fs.mkdir(artifacts,{recursive:true});
      await region.screenshot({path:path.join(artifacts,'workflow-collection-'+viewport.width+'.png'),animations:'disabled'});
    }
    await click('应用整组工作流');
    const dialog = page.locator('dialog.action-dialog[open]');
    await dialog.getByText(/清除当前未保存的草稿/).waitFor();
    await page.keyboard.press('Escape');
    await dialog.waitFor({state:'detached'});
    assert.equal(await draft.inputValue(),'保留取消前的草稿');
    await click('取消预检');
    await region.waitFor({state:'hidden'});
    assert.equal(await page.evaluate(() => document.activeElement.textContent),'导入整组');

    await uploadYAML(yaml);
    await region.locator('[data-change=added] dd').filter({hasText:id}).waitFor();
    const hotspot = current.graphs.find(graph => graph.id === 'hotspot-flow');
    await change({operation:'save',revision:current.revision,graph:{...hotspot,name:'并行更新'}});
    await click('应用整组工作流');
    await acceptAction(page,'替换工作流集合');
    await region.getByText(/工作流版本已更新/).waitFor();
    assert.equal(await draft.inputValue(),'保留取消前的草稿');
    assert.equal(await region.getByRole('button',{name:'应用整组工作流'}).count(),0);
    await click('重新读取并预检');
    await region.locator('[data-change=added] dd').filter({hasText:id}).waitFor();
    await click('应用整组工作流');
    await acceptAction(page,'替换工作流集合');
    await region.waitFor({state:'hidden'});
    assert.equal(await selected.inputValue(),id);
    const applied = await state();
    assert.equal(applied.revision,current.revision+2);
    assert.deepEqual(applied.graphs.map(item => [item.id,item.paused]),[[id,true]]);
    await panel.getByText('版本历史与恢复',{exact:true}).click();
    await click('恢复所选版本');
    await acceptAction(page,'恢复工作流');
    await panel.getByText('已恢复工作流版本。',{exact:true}).waitFor();
    assert.deepEqual((await state()).graphs.map(item => item.id),current.graphs.map(item => item.id));
    assert.deepEqual(errors,[]);
    console.log('Workflow collection passed',viewport.width,'px, downloaded, preflight, cancelled draft, stale revision, reapplied paused, restored');
  } finally {
    await page.close();
  }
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

async function verifyIntegrationSettings(browser, instance, viewport, mode) {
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
    const pausedClients = page.getByRole('switch', {name:'暂停 MQTT 客户端'});
    const pausedHooks = page.getByRole('switch', {name:'暂停 Webhook 接收方'});
    const workflowHooks = page.getByRole('switch', {name:'接收工作流通知'});
    const receiverID = page.getByLabel('接收方 ID', {exact:true}).first();
    if (mode === 'edit') {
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
      await pausedClients.first().check();
      await field('endpoint').first().fill('$' + '{SMOKE_WEBHOOK_URL}');
      await receiverID.fill('operations');
      await workflowHooks.first().check();
      await page.getByRole('button', {name:'新增 Webhook 接收方'}).click();
      await field('endpoint').nth(1).fill('$' + '{SMOKE_WEBHOOK_PAUSED}');
      await pausedHooks.nth(1).check();
    }
    assert.deepEqual(await field('workflow_ids').evaluateAll(nodes => nodes.map(node => node.value)), ['sensor\nalarm', 'business']);
    assert.deepEqual(await field('workflow_account').evaluateAll(nodes => nodes.map(node => node.value)), ['sensor-relay','']);
    assert.deepEqual(await field('workflow_rate').evaluateAll(nodes => nodes.map(node => node.value)), ['3','1']);
    const switches = page.getByRole('switch',{name:'允许 MQTT 触发场景'});
    assert(!await switches.first().isChecked());
    assert(await switches.nth(1).isChecked());
    assert(await pausedClients.first().isChecked());
    assert.equal(await pausedClients.nth(1).isChecked(), mode === 'restart');
    assert(!await pausedHooks.first().isChecked());
    assert(await pausedHooks.nth(1).isChecked());
    assert.equal(await receiverID.inputValue(),'operations');
    assert(await workflowHooks.first().isChecked());
    assert(!await workflowHooks.nth(1).isChecked());
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width, 'MQTT panel overflow');
    if (mode !== 'edit') {
      assert.deepEqual(await field('broker').evaluateAll(nodes => nodes.map(node => node.value)), ['$'+'{SMOKE_MQTT_BROKER}', '$'+'{SMOKE_MQTT_OTHER}']);
      assert.deepEqual(await field('endpoint').evaluateAll(nodes => nodes.map(node => node.value)), ['$'+'{SMOKE_WEBHOOK_URL}', '$'+'{SMOKE_WEBHOOK_PAUSED}']);
    }
    if (mode === 'saved') await pausedClients.nth(1).check();
    if (mode !== 'restart') {
      const completed = page.waitForResponse(r => new URL(r.url()).pathname === '/api/save');
      await page.locator('#save').click();
      assert.equal((await completed).status(), 200, 'integration settings were not saved');
      await page.locator('#edit-state').filter({hasText:'已保存 · 需重启'}).waitFor();
    }
    if (artifacts) {
      const mqtt = page.locator('.panel').filter({has:page.getByRole('heading', {name:'MQTT 接入',exact:true})});
      await mqtt.screenshot({path:path.join(artifacts,'mqtt-'+viewport.width+'.png'),animations:'disabled'});
      await page.locator('.webhook-extra').screenshot({path:path.join(artifacts,'webhook-'+viewport.width+'.png'),animations:'disabled'});
    }
    if (mode === 'restart') {
      if (!await page.locator('#status').isVisible()) await page.locator('#nav-toggle').click();
      await page.locator('#status').click();
      await page.getByText('Webhook 附加接收方 1', {exact:true}).waitFor();
      await page.getByText('已暂停', {exact:true}).waitFor();
      const response = await page.request.get(instance.url+'/api/status', {headers:{Authorization:'Bearer '+instance.code}});
      assert.equal(response.status(), 200);
      const status = await response.json();
      assert.equal(status.webhook_enabled, true);
      assert.equal(status.webhook.capacity, 64);
      assert.equal(status.webhook.id, 'operations');
      assert.equal(status.webhook.workflow_events, true);
      assert.equal(status.webhooks.length, 1);
      assert.equal(status.webhooks[0].disabled, true);
      assert.equal(status.webhooks[0].capacity, 0);
    }
    assert.deepEqual(errors, []);
    console.log('MQTT and Webhook settings passed',viewport.width,'px,',mode);
  } finally {
    await page.close();
  }
}

async function verifyWebhookWorkflow(browser, instance, viewport, deliveries) {
  const mobile = viewport.width < 640;
  const page = await browser.newPage({viewport, isMobile:mobile, hasTouch:mobile});
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  page.setDefaultTimeout(8000);
  const open = async id => {
    if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator(id).click();
  };
  const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
  const click = name => panel.getByRole('button',{name,exact:true}).click();
  const input = name => panel.getByLabel(name,{exact:true});
  const view = async name => {
    if (mobile) await panel.locator('.automation-views').getByRole('button',{name,exact:true}).tap();
  };
  const id = 'webhook-' + viewport.width;
  const initial = deliveries.length;
  try {
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    await open('#workflow');
    await click('新建工作流');
    await view('调试');
    await input('工作流 ID').fill(id);
    await view('属性');
    await input('step-1 类型').selectOption('webhook');
    assert.equal(await input('参数来源').count(),0);
    await input('Webhook 接收方').selectOption('operations');
    await input('通知级别').selectOption('warning');
    await click('专家 JSON');
    assert.deepEqual(JSON.parse(await input('固定接收方与级别（必填）').inputValue()), {receiver:'operations',level:'warning'});
    await click('使用表单');
    if (artifacts) await panel.locator('.workflow-inspector').screenshot({path:path.join(artifacts,'workflow-webhook-'+viewport.width+'.png'),animations:'disabled'});
    await click('step-1 单步调试');
    await panel.getByText('调试通过').waitFor();
    await view('调试');
    await input('事件样本 JSON').fill('{"private":"discarded-test-data","receiver":"other"}');
    await click('模拟执行');
    await panel.getByText('样本事件通过。',{exact:true}).waitFor();
    await click('保存工作流');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    assert.equal(deliveries.length,initial,'draft or simulation sent an HTTP request');
    await click('执行已保存版本');
    await acceptAction(page);
    const feedback = panel.locator('.workflow-feedback');
    await feedback.getByText(/已入队/).waitFor();
    const receipt = (await feedback.innerText()).match(/回执 ([A-Z2-7]+)/)?.[1];
    assert(receipt,'missing queue receipt');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,'queue receipt overflow');
    await click('删除');
    await acceptAction(page);
    await panel.getByRole('option',{name:id,exact:true}).waitFor({state:'detached'});
    await open('#status');
    const results = page.locator('.webhook-results').filter({hasText:receipt});
    await results.locator('summary').click();
    await results.getByText('已送达 · HTTP 204',{exact:true}).first().waitFor();
    assert.equal(deliveries.length, initial+1);
    const item = deliveries.at(-1);
    assert.equal(item.id,receipt);
    assert.equal(item.body.type,'streambridge.workflow');
    assert.equal(item.body.workflow.graph,id);
    assert.equal(item.body.workflow.receiver,'operations');
    assert.equal(item.body.workflow.level,'warning');
    assert(!JSON.stringify(item).includes('discarded-test-data'));
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,'HTTP receipt overflow');
    if (artifacts) await results.screenshot({path:path.join(artifacts,'webhook-delivery-'+viewport.width+'.png'),animations:'disabled'});
    assert.deepEqual(errors,[]);
    console.log('Workflow Webhook passed', viewport.width, 'px, opt-in, simulation, queue receipt and HTTP 204');
  } finally {
    await page.close();
  }
}

async function main() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(),'sb-workflow-ui-'));
  let gateway, browser;
  const deliveries = [];
  const receiver = http.createServer(async (request,response) => {
    const chunks = [];
    for await (const part of request) chunks.push(part);
    deliveries.push({id:request.headers['x-streambridge-event-id'],body:JSON.parse(Buffer.concat(chunks))});
    response.writeHead(204).end();
  });
  try {
    await verifyRestart(root);
    gateway = await launch(root);
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await exercise(browser,gateway.url,gateway.code,viewport);
      await exerciseSet(browser,gateway.url,gateway.code,viewport);
    }
    // Restart from the saved file. Paused entries reference unset variables.
    await verifyIntegrationSettings(browser, gateway, {width:1366,height:900}, 'edit');
    await verifyIntegrationSettings(browser, gateway, {width:390,height:844}, 'saved');
    const disk = await fs.readFile(path.join(root,'gateway.yaml'), 'utf8');
    assert.equal((disk.match(/disabled: true/g) || []).length, 3);
    for (const key of ['SMOKE_MQTT_BROKER', 'SMOKE_MQTT_OTHER', 'SMOKE_WEBHOOK_URL', 'SMOKE_WEBHOOK_PAUSED']) {
      assert(disk.includes('$'+'{'+key+'}'), 'saved environment reference was changed');
    }
    await stop(gateway.child);
    await new Promise((resolve,reject) => receiver.once('error',reject).listen(0,'127.0.0.1',resolve));
    gateway = await launch(root, false, false, 'http://127.0.0.1:'+receiver.address().port+'/events');
    await verifyIntegrationSettings(browser, gateway, {width:390,height:844}, 'restart');
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await verifyWebhookWorkflow(browser, gateway, viewport, deliveries);
    }
  } finally {
    receiver.close();
    await browser?.close();
    await stop(gateway?.child);
    await fs.rm(root,{recursive:true,force:true});
  }
}
main().catch(error => { console.error(error.message); process.exitCode = 1; });
