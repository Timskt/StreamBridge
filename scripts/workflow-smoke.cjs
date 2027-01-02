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
const {createInterface} = require('node:readline');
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

function calendarIntervalWindow(now = Date.now()) {
  const localTime = at => new Date(at).toISOString().slice(11,16);
  return {time_zone:'UTC',start:localTime(now - 1800000),end:localTime(now + 1800000),
    days:['mon','tue','wed','thu','fri','sat','sun']};
}

// Hotspots are available only for the lifetime of a live preview. Use the
// same on-demand RTSP, filter and MJPEG path as the workbench.
async function launchCamera() {
  const child = spawn(executable,['test-source','--listen','127.0.0.1:0','--rtsp-listen','127.0.0.1:0'],
    {stdio:['ignore','pipe','ignore']});
  const lines = createInterface({input:child.stdout});
  try {
    const address = await new Promise((resolve,reject) => {
      const timer = setTimeout(() => reject(Error('local camera startup timed out')),8000);
      let token;
      child.once('error',() => { clearTimeout(timer); reject(Error('local camera launch failed')); });
      child.once('close',() => { clearTimeout(timer); reject(Error('local camera exited during startup')); });
      lines.on('line',line => {
        if (line.startsWith('test source token ')) token = line.slice('test source token '.length);
        const endpoint = /^test RTSP source (127\.0\.0\.1:\d+) (\/test\/live) /.exec(line);
        if (!endpoint || !token) return;
        clearTimeout(timer);
        resolve('rtsp://streambridge-test:'+encodeURIComponent(token)+'@'+endpoint[1]+endpoint[2]);
      });
    });
    return {child,address};
  } catch (error) {
    await stop(child);
    throw error;
  } finally {
    lines.close();
  }
}

async function launch(root, persist = false, writeFixture = true, webhookURL = 'http://127.0.0.1:1/events', watch = false, options = {}) {
  const port = await unusedPort();
  const file = path.join(root,'gateway.yaml');
  // Use only a loopback path and an on-demand input. No camera, GB or broker.
  const fixture = [
    'schema_version: 1',
    'rtsp_listen: 127.0.0.1:' + port,
    'sources:',
    '  - id: workflow-local',
    '    url: ${WORKFLOW_LOCAL_CAMERA}',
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
  const args = ['run','--web','--config',file,'--web-port','0','--web-code-file',codePath];
  if (watch) args.push('--watch');
  if (options.accountsFile) args.push('--web-accounts-file',options.accountsFile);
  const child = spawn(executable,args,{
    stdio:['ignore','pipe','pipe'],
    env:{...process.env, STREAMBRIDGE_PERSIST_VARIABLES:persist ? '1' : '0',
      STREAMBRIDGE_TELEMETRY_STATUS:options.directory || '', STREAMBRIDGE_TELEMETRY_ALIASES:options.aliases || '',
      WORKFLOW_LOCAL_CAMERA:options.camera || 'rtsp://127.0.0.1:1/idle',
      SMOKE_WEBHOOK_URL:webhookURL,
      WORKFLOW_LOCAL_USER:randomBytes(12).toString('hex'), WORKFLOW_LOCAL_PASS:randomBytes(16).toString('hex')}
  });
  try {
    const url = await new Promise((resolve,reject) => {
      let chunks = '';
      // Only a finite failure category and process status can reach test output.
      // The gateway's diagnostic text, environment and temporary code stay private.
      const started = Date.now();
      let category = 'startup';
      const categories = ['address already in use', 'configuration', 'editor code', 'private file', 'assets',
        'workflow', 'permission denied', 'runtime:', 'panic:', 'cannot list FFmpeg video encoders',
        'missing FFmpeg encoder', 'FFmpeg unavailable', 'FFmpeg executable unavailable', 'variable snapshot', 'deadline exceeded'];
      child.stderr.on('data',data => {
        for (const token of categories) {
          if (data.includes(token)) category = token;
        }
      });
      const timer = setTimeout(() => reject(Error('gateway port timeout')),8000);
      child.once('error',() => { clearTimeout(timer); reject(Error('gateway launch failed')); });
      child.once('close',(code,signal) => {
        clearTimeout(timer);
        reject(Error('gateway exited before startup (' + category + ', ' + (signal || code) + ', ' + (Date.now()-started) + ' ms)'));
      });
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
  const graph = {id:'hotspot-flow',name:'热点工作流',paused:false,entry:'write',nodes:[
    {id:'write',action:'set_variable',payload:{key:'hotspot-fired',type:'string',value:'clicked',ttl_seconds:60},next:'amount'},
    {id:'amount',action:'set_variable',payload:{key:'hotspot-amount',type:'number',value:42,ttl_seconds:60},next:'project'},
    {id:'project',script:'finished = true'}
  ]};
  const graphStateResponse = await page.request.get(url+'/api/workflow/graphs',{
    headers:{Authorization:'Bearer '+code,Origin:url}
  });
  assert.equal(graphStateResponse.status(),200);
  const graphRevision = (await graphStateResponse.json()).current.revision;
  const graphSaved = await page.request.post(url+'/api/workflow/graphs',{
    headers:{Authorization:'Bearer '+code,Origin:url,'Content-Type':'application/json'},
    data:JSON.stringify({operation:'save',revision:graphRevision,graph}).replace('"value":42','"value":9007199254740995')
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
  const observationRequests = [];
  const observePattern = '**/api/variables?*';
  await page.route(observePattern, async route => {
    const query = new URL(route.request().url()).searchParams;
    if (query.get('view') !== 'changes' || query.get('wait') !== '1') return route.continue();
    observationRequests.push([query.get('namespace'), query.get('epoch'), query.get('after')]);
    if (observationRequests.length === 1) {
      return route.fulfill({status:503, json:{error:'变量服务暂不可用。'}});
    }
    return route.continue();
  });
  await page.getByRole('button',{name:'观察变更',exact:true}).click();
  await view('历史');
  await page.getByText(/暂不可用.*1 秒后重连/).waitFor();
  const postIncrement = await page.request.post(url+'/api/variables',{
    headers:{Authorization:'Bearer '+code,Origin:url},
    data:{operation:'increment',namespace:'business',key:manualKey,delta:1,ttl_seconds:5}
  });
  assert.equal(postIncrement.status(), 200);
  await page.getByText(/正在观察/).waitFor();
  assert.deepEqual(observationRequests[1], observationRequests[0], 'browser failed to resume the exact Standard gateway cursor');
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
  await page.unroute(observePattern);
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
  await view('画布');
  const searchNodes = input('搜索节点');
  const library = panel.locator('.workflow-library');
  const presets = library.getByRole('button',{name:/^添加/});
  const reuse = library.getByRole('button',{name:'复用已保存步骤',exact:true});
  await searchNodes.fill('变量');
  await library.getByRole('button',{name:'添加更新变量',exact:true}).waitFor();
  assert.equal(await library.getByRole('button',{name:'添加条件',exact:true}).count(),0);
  await searchNodes.fill('nonexistent_action');
  await library.getByRole('status').getByText('没有匹配的节点。',{exact:true}).waitFor();
  assert.equal(await presets.count(),0);
  await searchNodes.press('Control+a');
  await searchNodes.press('Backspace');
  await library.getByRole('button',{name:'添加条件',exact:true}).waitFor();
  await searchNodes.fill('set_variable');
  assert.equal(await presets.count(),1);
  await searchNodes.evaluate(input => input.scrollIntoView({block:'center'}));
  await capture('workflow-node-search');
  await reuse.click();
  const reuseDialog = page.getByRole('dialog',{name:'复用已保存步骤'});
  await reuseDialog.getByLabel('来源工作流').selectOption(graph.id);
  await reuseDialog.getByLabel('来源步骤').selectOption('amount');
  await reuseDialog.getByRole('status').getByText('复制步骤类型和参数。').waitFor();
  await capture('workflow-reuse-step');
  await page.keyboard.press('Escape');
  assert(await reuse.evaluate(el => document.activeElement === el));
  await input('工作流 ID').fill(graph.id);
  if (await reuse.isEnabled()) {
    await reuse.click();
    assert.equal(await reuseDialog.getByLabel('来源工作流').locator('option').filter({hasText:graph.id}).count(),0);
    await page.keyboard.press('Escape');
  }
  await input('工作流 ID').fill(id);
  await reuse.click();
  await reuseDialog.getByLabel('来源工作流').selectOption(graph.id);
  await reuseDialog.getByLabel('来源步骤').selectOption('amount');
  await reuseDialog.getByRole('button',{name:'复制到草稿',exact:true}).click();
  await input('step-2 类型').waitFor();
  assert.equal(await input('step-2 下一步').inputValue(),'');
  assert.equal(await input('写入变量名').inputValue(),'hotspot-amount');
  assert.equal(await input('固定值（JSON）').inputValue(),'9007199254740995');
  const copiedVariable = () => page.request.get(url+'/api/variables?key=hotspot-amount',{
    headers:{Authorization:'Bearer '+code}
  });
  const beforeDebug = await copiedVariable();
  await click('step-2 单步调试');
  await panel.getByText('调试通过',{exact:true}).waitFor();
  const afterDebug = await copiedVariable();
  assert.equal(afterDebug.status(),beforeDebug.status(), 'copied step debug changed live variable availability');
  assert.equal(await afterDebug.text(),await beforeDebug.text(), 'copied step debug changed a live variable');
  await click('撤销');
  assert.equal(await panel.locator('li[data-node=step-2]').count(),0);
  await click('重做');
  await view('属性');
  assert.equal(await input('固定值（JSON）').inputValue(),'9007199254740995');
  await view('画布');
  assert.equal(await searchNodes.inputValue(),'set_variable');
  await searchNodes.fill('');
  for (let index = 0; index < 4; index++) {
    await click('添加脚本');
    await view('画布');
  }
  await reuse.click();
  await reuseDialog.getByLabel('来源工作流').selectOption(graph.id);
  assert(await reuseDialog.getByLabel('来源步骤').locator('option[value=project]').isDisabled());
  assert.match(await reuseDialog.getByLabel('来源步骤').locator('option[value=project]').textContent(),/已有四个脚本步骤/);
  assert(await reuseDialog.getByLabel('来源步骤').locator('option[value=amount]').isEnabled());
  await page.keyboard.press('Escape');
  for (let index = 0; index < 4; index++) await click('撤销');
  await view('画布');
  await reuse.click();
  await reuseDialog.getByLabel('来源工作流').selectOption(graph.id);
  assert(await reuseDialog.getByLabel('来源步骤').locator('option[value=project]').isEnabled());
  await reuseDialog.getByLabel('来源步骤').selectOption('project');
  await reuseDialog.getByRole('status').getByText('复制此版本的脚本正文。').waitFor();
  await page.keyboard.press('Escape');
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
  await click('撤销');
  assert.deepEqual(await paths.evaluateAll(items => items.map(item => item.dataset.branch)),['next']);
  await page.keyboard.press('Control+Shift+z');
  assert.deepEqual(await paths.evaluateAll(items => items.map(item => item.dataset.branch)),['next','else']);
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
  await click('撤销');
  assert.deepEqual(await position(),original);
  await click('重做');
  assert.deepEqual(await position(),{x:original.x+18,y:original.y+12});
  await click('自动排列');
  assert.deepEqual(await position(),original);
  await handle.press('Control+z');
  assert.deepEqual(await position(),{x:original.x+18,y:original.y+12});
  await click('重做');
  assert.deepEqual(await position(),original);
  await handle.press('Shift+ArrowRight');
  assert.deepEqual(await position(),{...original,x:original.x+16});
  await panel.locator(mobile ? '.automation-views' : '.workflow-workbench').evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-canvas');
  await selectStep('step-2');
  assert.equal(await input('固定值（JSON）').inputValue(),'9007199254740995');
  await input('参数来源').selectOption('fixed');
  await input('固定值（JSON）').fill('{');
  await input('写入变量名').fill(key);
  await click('撤销');
  assert.notEqual(await input('写入变量名').inputValue(),key);
  assert.equal(await input('固定值（JSON）').inputValue(),'{');
  await click('重做');
  assert.equal(await input('写入变量名').inputValue(),key);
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
  assert.equal(await feedback.locator('pre').count(),0,'sample values must start collapsed');
  const condition = feedback.getByLabel('step-1 · 读取的条件值',{exact:true});
  await condition.focus();
  await condition.press('Enter');
  const checkResult = condition.locator('..');
  await checkResult.getByText('下一步 · step-2',{exact:true}).waitFor();
  assert.equal(await checkResult.locator('pre').textContent(),'9007199254740993');
  const argumentsSummary = feedback.getByLabel('step-2 · 校验参数',{exact:true});
  await argumentsSummary.click();
  await argumentsSummary.locator('../pre').waitFor({state:'visible'});
  assert((await argumentsSummary.locator('../pre').textContent()).includes('"value": 9007199254740993'));
  await feedback.evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-sample-steps');
  await feedback.getByRole('button',{name:'step-2 · 查看步骤属性',exact:true}).click();
  await input('step-2 类型').waitFor({state:'visible'});
  assert(await input('step-2 类型').evaluate(el => document.activeElement === el));
  assert.match(await panel.locator('.workflow-map').textContent(),/成立 → step-2/);
  assert.equal(await readVariable(),null);
  await view('调试');
  await input('模拟时间（UTC）').fill('1969-12-31T23:59:59');
  await click('模拟执行');
  await feedback.getByText('请选择有效的 UTC 模拟时间。',{exact:true}).waitFor();
  await click('保存工作流');
  const state = text => panel.getByText(text+' · HTTP 输入节点 graph.'+id,{exact:true});
  await state('已暂停').waitFor();
  const afterReuse = await page.request.get(url+'/api/workflow/graphs', {headers:{Authorization:'Bearer '+code,Origin:url}});
  const savedSource = await page.evaluate(body => {
    const source = parseWorkflowJSON(body).current.graphs.find(item => item.id === 'hotspot-flow');
    const write = source.nodes.find(node => node.id === 'amount');
    return [write.payload.key,JSON.stringify(write.payload.value),write.next];
  },await afterReuse.text());
  assert.deepEqual(savedSource,['hotspot-amount','9007199254740995','project']);
  assert(await panel.getByRole('button',{name:'撤销',exact:true}).isDisabled());
  assert(await panel.getByRole('button',{name:'重做',exact:true}).isDisabled());
  await view('画布');
  assert.deepEqual(await position(),{...original,x:original.x+16});
  await view('调试');
  await click('使用当前时间');
  await click('启用');
  await state('运行中').waitFor();
  await click('执行已保存版本');
  await acceptAction(page);
  await feedback.getByText('执行完成。',{exact:true}).waitFor();
  await page.locator('.workflow-history-item').filter({hasText:'graph.'+id}).waitFor();
  const initial = await readVariable();
  assert.equal(initial.value_json,'9007199254740993');
  const replay = page.locator('.workflow-history > div:not([hidden]) .workflow-replay').first();
  await replay.getByRole('button',{name:'隔离回放'}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  assert.equal((await readVariable()).revision,initial.revision);
  await page.getByRole('button',{name:'刷新记录',exact:true}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  assert.equal((await readVariable()).revision,initial.revision);
  const resultFilter = page.getByLabel('筛选执行结果',{exact:true});
  const originFilter = page.getByLabel('筛选执行来源',{exact:true});
  await resultFilter.selectOption('failure');
  await panel.getByText('没有符合筛选条件的执行记录。',{exact:true}).waitFor();
  await resultFilter.selectOption('success');
  await originFilter.selectOption('manual');
  await replay.getByText(/回放校验通过/).waitFor();
  await originFilter.selectOption('mqtt');
  await panel.getByText('没有符合筛选条件的执行记录。',{exact:true}).waitFor();
  await originFilter.selectOption('');
  await resultFilter.selectOption('');
  await replay.getByText(/回放校验通过/).waitFor();
  await click('暂停');
  await state('已暂停').waitFor();
  await panel.locator('.workflow-versions summary').click();
  await click('恢复所选版本');
  const restore = page.locator('dialog.action-dialog[open]');
  await restore.locator('[data-effect=activated] dd').filter({hasText:id}).waitFor();
  await state('已暂停').waitFor();
  await capture('workflow-restore-preview');
  await page.keyboard.press('Escape');
  await restore.waitFor({state:'detached'});
  await state('已暂停').waitFor();
  await click('恢复所选版本');
  await acceptAction(page,'恢复工作流');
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
  if (!mobile) {
    // Chromium can deliver the scroll that revealed a node after opening its
    // context menu. A subsequent movement of the node must still dismiss it.
    const title = panel.getByRole('button',{name:'定位或连接 step-3'});
    const menu = page.getByRole('menu',{name:'step-3',exact:true});
    const moved = await title.evaluate(el => {
      document.dispatchEvent(new Event('scroll'));
      const entry = document.activeElement;
      if (entry.getAttribute('role') !== 'menuitem') return false;
      const y = el.getBoundingClientRect().top;
      window.scrollBy({top:window.scrollY > 0 ? -20 : 20,behavior:'instant'});
      return y !== el.getBoundingClientRect().top;
    });
    assert(moved, 'a pending scroll dismissed the menu or the workflow node did not move');
    await menu.waitFor({state:'detached'});
    await openStepMenu('step-3');
  }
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
  const propertyPane = panel.locator('.workflow-inspector');
  const help = propertyPane.locator('.workflow-language summary');
  await help.click();
  await propertyPane.evaluate(el => el.scrollIntoView({block:'center'}));
  if (mobile) {
    assert(await propertyPane.evaluate(el => el.scrollHeight <= el.clientHeight + 1));
    const point = await propertyPane.evaluate(el => {
      const rect = el.getBoundingClientRect();
      return {x:Math.floor(rect.right)-20,y:Math.min(innerHeight-48,Math.floor(rect.bottom)-25)};
    });
    const previous = await page.evaluate(() => scrollY);
    const client = await page.context().newCDPSession(page);
    for (const [type,touchPoints] of [['touchStart',[point]],['touchMove',[{x:point.x,y:point.y-160}]],['touchEnd',[]]]) {
      await client.send('Input.dispatchTouchEvent',{type,touchPoints});
    }
    await client.detach();
    await page.waitForFunction(previous => scrollY > previous+50, previous);
  } else {
    const canvas = panel.locator('.workflow-viewport');
    await propertyPane.evaluate(el => { el.scrollTop = 0; });
    const previous = await page.evaluate(() => [scrollY, document.querySelector('.workflow-viewport').scrollTop]);
    const box = await propertyPane.boundingBox();
    await page.mouse.move(box.x+box.width-14,Math.min(box.y+box.height-18,viewport.height-24));
    await page.mouse.wheel(0,320);
    await page.waitForFunction(() => document.querySelector('.workflow-inspector').scrollTop > 80);
    assert.deepEqual(await page.evaluate(() => [scrollY, document.querySelector('.workflow-viewport').scrollTop]),previous);
    await propertyPane.press('End');
    await page.waitForFunction(() => {
      const el = document.querySelector('.workflow-inspector');
      return Math.abs(el.scrollTop + el.clientHeight - el.scrollHeight) <= 1;
    });
    assert.equal(await canvas.evaluate(el => el.scrollTop),previous[1]);
    await capture('workflow-property-scroll');
    await page.setViewportSize({...viewport,height:620});
    assert(await propertyPane.evaluate(el => el.scrollHeight <= el.clientHeight + 1));
    await page.setViewportSize(viewport);
  }
  await help.click();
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
  const projection = feedback.getByLabel('step-1 · 投影后的事件',{exact:true});
  await projection.click();
  assert.match(await projection.locator('../pre').textContent(), /高温 31.3 °C/);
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
  const searchHistory = page.getByRole('searchbox',{name:'搜索工作流或事件 ID'});
  const visibleExecutions = page.locator('.workflow-history > div:not([hidden])');
  await searchHistory.fill('  '+temperature.toUpperCase()+'  ');
  assert.equal(await visibleExecutions.count(),1,'workflow ID search must exclude earlier workflows');
  await searchHistory.fill(temperature.toUpperCase()+'-2');
  assert.equal(await visibleExecutions.count(),1,'event ID search must match the published event');
  await visibleExecutions.getByText('事件 '+temperature+'-2',{exact:true}).waitFor();
  await originFilter.selectOption('manual');
  await panel.getByText('没有符合筛选条件的执行记录。',{exact:true}).waitFor();
  await originFilter.selectOption('http');
  await resultFilter.selectOption('success');
  await replay.getByRole('button',{name:'隔离回放'}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  await page.getByRole('button',{name:'刷新记录'}).click();
  await replay.getByText(/回放校验通过/).waitFor();
  assert.equal(await searchHistory.inputValue(),temperature.toUpperCase()+'-2');
  assert.equal(await originFilter.inputValue(),'http');
  assert.equal(await resultFilter.inputValue(),'success');
  assert.equal(await replay.locator('.workflow-sample-step').count(),0);
  assert.equal((await reading()).revision,latest.revision);
  await searchHistory.evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-history-search');
  await searchHistory.fill('unknown-execution-id');
  await panel.getByText('没有符合筛选条件的执行记录。',{exact:true}).waitFor();
  await searchHistory.fill('');
  await resultFilter.selectOption('');
  await originFilter.selectOption('');
  await capture('workflow-replay');
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  await input('自动触发').selectOption('interval');
  await input('周期（秒）').fill('5');
  await input('停机补偿窗口（秒）').fill('60');
  await view('属性');
  await input('step-1 脚本').fill('label = text(read("/trigger"))');
  await view('调试');
  await click('载入自动触发样本');
  const scheduleSample = JSON.parse(await input('事件样本 JSON').inputValue());
  assert.equal(scheduleSample.trigger,'interval');
  assert.equal(scheduleSample.catch_up,false);
  assert.equal(scheduleSample.at,scheduleSample.scheduled_at);
  await click('保存工作流');
  await feedback.getByText(/工作流已保存/).waitFor();
  await click('启用');
  await panel.getByText('运行中 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const waitForTick = Date.now()+8000;
  while ((await reading())?.value !== 'interval' && Date.now()<waitForTick) await new Promise(resolve => setTimeout(resolve,150));
  assert.equal((await reading()).value,'interval');
  await page.getByRole('button',{name:'刷新记录'}).click();
  const scheduleStatus = page.locator('.workflow-schedule-status').filter({hasText:temperature});
  await scheduleStatus.filter({hasText:'已执行'}).waitFor();
  const scheduleSearch = page.getByLabel('搜索自动触发',{exact:true});
  const scheduleFilter = page.getByLabel('筛选调度状态',{exact:true});
  await scheduleSearch.fill('unknown-schedule');
  await scheduleStatus.waitFor({state:'hidden'});
  await panel.getByText('没有符合筛选条件的自动触发。',{exact:true}).waitFor();
  await scheduleSearch.fill(temperature);
  await scheduleFilter.selectOption('problem');
  await scheduleStatus.waitFor({state:'hidden'});
  await scheduleFilter.selectOption('completed');
  await scheduleStatus.locator('summary').focus();
  await scheduleStatus.locator('summary').press('Enter');
  assert.match(await scheduleStatus.innerText(),/补偿尝试 0 次/);
  await page.getByRole('button',{name:'刷新记录'}).click();
  await scheduleStatus.locator('.workflow-schedule-statistics').waitFor({state:'visible'});
  assert.equal(await scheduleFilter.inputValue(),'completed');
  await scheduleStatus.evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-schedule');
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  await input('自动触发').selectOption('calendar_interval');
  assert.equal(await input('周期（秒）').inputValue(),'5');
  assert.equal(await input('停机补偿窗口（秒）').inputValue(),'60');
  const window = calendarIntervalWindow();
  await input('时区（IANA）').fill(window.time_zone);
  await input('开始时间').fill(window.start);
  await input('结束时间').fill(window.end);
  await click('载入自动触发样本');
  const calendarSample = JSON.parse(await input('事件样本 JSON').inputValue());
  assert.equal(calendarSample.trigger,'calendar_interval');
  assert.match(calendarSample.date,/^\d{4}-\d{2}-\d{2}$/);
  assert.equal(calendarSample.catch_up,false);
  assert.equal(calendarSample.at,calendarSample.scheduled_at);
  const clock = input('模拟时间（UTC）');
  const beforePreviewVariable = await reading();
  const beforeSchedulePreview = (await (await page.request.get(url+'/api/workflow',{
    headers:{Authorization:'Bearer '+code,Origin:url}
  })).json()).history;
  await input('开始时间').fill('23:00');
  await input('结束时间').fill('01:00');
  await input('周期（秒）').fill('1800');
  await clock.fill('2024-01-02T00:05');
  await click('预览触发时间');
  const preview = page.locator('.workflow-clock-preview');
  await preview.getByText('预览起点 2024-01-02 00:05:00 UTC',{exact:true}).waitFor();
  await preview.getByText(/当前时段 2024-01-01 23:00:00 UTC/).waitFor();
  await preview.getByRole('button',{name:'载入样本 · 2024-01-02 00:30:00 UTC'}).click();
  assert.equal(await clock.inputValue(),'2024-01-02T00:30');
  assert.deepEqual(JSON.parse(await input('事件样本 JSON').inputValue()),{
    at:1704155400,catch_up:false,date:'2024-01-01',scheduled_at:1704155400,trigger:'calendar_interval'
  });
  await click('模拟执行');
  await feedback.getByText('模拟时间 · 2024-01-02 00:30:00 UTC',{exact:true}).waitFor();
  assert.deepEqual((await (await page.request.get(url+'/api/workflow',{
    headers:{Authorization:'Bearer '+code,Origin:url}
  })).json()).history,beforeSchedulePreview);
  assert.equal((await reading()).revision,beforePreviewVariable.revision);
  await capture('workflow-simulation-clock');
  await input('时区（IANA）').fill('America/New_York');
  await input('开始时间').fill('01:30');
  await input('结束时间').fill('01:45');
  await input('周期（秒）').fill('600');
  await clock.fill('2026-11-01T05:00');
  await click('预览触发时间');
  await preview.getByText('预览起点 2026-11-01 05:00:00 UTC',{exact:true}).waitFor();
  assert.deepEqual(await preview.locator('time').allTextContents(),[
    '2026-11-01 05:30:00 UTC','2026-11-01 05:40:00 UTC',
    '2026-11-01 06:30:00 UTC','2026-11-01 06:40:00 UTC','2026-11-02 06:30:00 UTC'
  ]);
  await input('自动触发').selectOption('calendar');
  await click('预览触发时间');
  await preview.getByText('预览起点 2026-11-01 05:00:00 UTC',{exact:true}).waitFor();
  assert.deepEqual((await preview.locator('time').allTextContents()).slice(0,2),[
    '2026-11-01 05:30:00 UTC','2026-11-02 06:30:00 UTC'
  ]);
  await click('使用当前时间');
  // Keep the acceptance clock clear of a real opening, even on a DST day.
  await input('时区（IANA）').fill('Asia/Shanghai');
  const nextDay = new Date(Date.now() + 48*3600000).toISOString().slice(0,10);
  for (const day of ['周一','周二','周三','周四','周五','周六','周日']) await input(day).uncheck();
  await input('额外生效日期').fill(nextDay);
  await input('开始时间').fill('09:00');
  await input('结束时间').fill('10:00');
  await click('预览触发时间');
  const expectedSlot = nextDay + ' 01:00:00 UTC';
  await preview.getByText(expectedSlot,{exact:true}).waitFor();
  await scheduleFilter.selectOption('');
  for (const finished of [false,true]) {
    if (finished) {
      await input('额外生效日期').fill('2024-01-01');
      await click('预览触发时间');
      await preview.getByText('没有后续计划。',{exact:true}).waitFor();
    }
    await click('保存工作流');
    await feedback.getByText(/工作流已保存/).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
    await page.getByRole('button',{name:'刷新记录'}).click();
    await scheduleFilter.selectOption(finished ? 'finished' : 'waiting');
    await scheduleStatus.getByText(finished ? '无后续计划' : '下次执行 ' + expectedSlot,{exact:true}).waitFor();
    await scheduleStatus.locator('summary').click();
    await scheduleStatus.getByText('规则时区 Asia/Shanghai',{exact:true}).waitFor();
    const evidence = await (await page.request.get(url+'/api/workflow',{
      headers:{Authorization:'Bearer '+code,Origin:url}
    })).json();
    const schedule = evidence.schedules.find(item => item.id === temperature);
    assert.equal(schedule.time_zone,'Asia/Shanghai');
    assert.equal(schedule.next,finished ? undefined : nextDay+'T01:00:00Z');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,'calendar evidence overflow');
    await scheduleStatus.evaluate(el => el.scrollIntoView({block:'center'}));
    await capture(finished ? 'workflow-calendar-finished' : 'workflow-calendar-next');
    await click('暂停');
    await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  }
  await scheduleFilter.selectOption('');
  await input('自动触发').selectOption('calendar_interval');
  await input('时区（IANA）').fill(window.time_zone);
  for (const day of ['周一','周二','周三','周四','周五','周六','周日']) await input(day).check();
  await input('额外生效日期').fill('');
  await input('开始时间').fill(window.start);
  await input('结束时间').fill(window.end);
  await input('周期（秒）').fill('5');
  await click('载入自动触发样本');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。').waitFor();
  await click('保存工作流');
  await feedback.getByText(/工作流已保存/).waitFor();
  await click('启用');
  await panel.getByText('运行中 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const calendarDeadline = Date.now()+8000;
  while ((await reading())?.value !== 'calendar_interval' && Date.now()<calendarDeadline) await new Promise(resolve => setTimeout(resolve,150));
  assert.equal((await reading()).value,'calendar_interval');
  await page.getByRole('button',{name:'刷新记录'}).click();
  const calendarStatus = scheduleStatus.filter({hasText:'日历内周期'}).filter({hasText:'已执行'});
  await calendarStatus.waitFor();
  await calendarStatus.locator('summary').click();
  assert.match(await calendarStatus.innerText(),/下次执行 [\s\S]*最近计划 [\s\S]*补偿尝试 0 次/);
  await calendarStatus.evaluate(el => el.scrollIntoView({block:'center'}));
  await capture('workflow-calendar-interval');
  await click('暂停');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+temperature,{exact:true}).waitFor();
  const download = page.waitForEvent('download');
  await click('导出 YAML');
  const saved = await download;
  assert.equal(saved.suggestedFilename(),temperature+'.yaml');
  const data = await fs.readFile(await saved.path());
  assert.match(data.toString(),/paused.*true/);
  assert.match(data.toString(),/catch_up_seconds["']?: 60/);
  assert.match(data.toString(),/interval_seconds["']?: 5/);
  assert.match(data.toString(),/schedule["']?:/);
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
  assert.equal(await input('停机补偿窗口（秒）').inputValue(),'60');
  assert.equal(await input('自动触发').inputValue(),'calendar_interval');
  assert.equal(await input('周期（秒）').inputValue(),'5');
  assert.equal(await input('时区（IANA）').inputValue(),'UTC');
  await click('载入自动触发样本');
  await click('模拟执行');
  await feedback.getByText('样本事件通过。').waitFor();
  await click('保存工作流');
  await panel.getByText('已暂停 · HTTP 输入节点 graph.'+imported,{exact:true}).waitFor();
  await openTool('#variables');
  await page.getByRole('button',{name:key,exact:true}).click();
  await view('历史');
  await page.getByRole('button',{name:'写入 工作流 · '+id+' / step-2',exact:true}).click();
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
  const media = [];
  page.on('request',request => {
    if (new URL(request.url()).pathname === '/api/preview') media.push(request);
  });
  await openTool('#director');
  await page.getByRole('button',{name:'实时输出',exact:true}).click();
  const hotspots = page.locator('.director-hotspot-button');
  await hotspots.first().waitFor({state:'visible'});
  assert.equal(await hotspots.count(),2);
  await page.waitForFunction(() => {
    const image = document.querySelector('#video-preview canvas:not([hidden])');
    if (!image) return false;
    const probe = window.hotspotProbe ||= document.createElement('canvas');
    if (probe.width !== 32) { probe.width = 32; probe.height = 18; }
    const ctx = probe.getContext('2d',{willReadFrequently:true});
    ctx.drawImage(image,0,0,32,18);
    const signatures = window.hotspotFrames ||= new Set();
    signatures.add(ctx.getImageData(0,0,32,18).data.join(','));
    return signatures.size >= 4;
  },null,{polling:80});
  const flowCommand = page.waitForResponse(response => new URL(response.url()).pathname === '/api/workflow/input' &&
    response.request().method() === 'POST');
  await page.getByRole('button',{name:'执行流程',exact:true}).click();
  assert.equal((await flowCommand).status(),200,'live hotspot did not execute the workflow');
  const hotspotDeadline = Date.now()+3000;
  let hotspotValue = null;
  while (!hotspotValue && Date.now()<hotspotDeadline) {
    const response = await page.request.get(url+'/api/variables?key=hotspot-fired',{headers:{Authorization:'Bearer '+code}});
    if (response.ok()) hotspotValue = (await response.json()).variable.value;
    else await new Promise(resolve=>setTimeout(resolve,60));
  }
  assert.equal(hotspotValue,'clicked','browser hotspot did not execute its real gateway workflow node');
  const sceneCommand = page.waitForResponse(response => {
    const request = response.request();
    return new URL(response.url()).pathname === '/api/director' && request.method() === 'POST';
  });
  await page.getByRole('button',{name:'切换广角',exact:true}).click();
  assert.equal((await sceneCommand).status(),200,'browser hotspot could not switch to its configured scene');
  assert.equal(media.length,1,'hotspot actions should keep the same preview');
  await page.getByRole('button',{name:'停止预览',exact:true}).click();
  await hotspots.first().waitFor({state:'hidden'});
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
    await draft.fill('并发前未保存草稿');
    await panel.getByText('版本历史与恢复',{exact:true}).click();
    const restoreRevision = await panel.getByLabel('工作流历史版本',{exact:true}).inputValue();
    await click('恢复所选版本');
    await dialog.locator('[data-change=removed] dd').filter({hasText:id}).waitFor();
    const concurrent = {...hotspot,id:'concurrent-'+viewport.width,paused:true};
    await change({operation:'save',revision:applied.revision,graph:concurrent});
    const beforeAttempt = await state();
    await acceptAction(page,'恢复工作流');
    await panel.getByText('当前版本已变更，草稿已保留。请核对当前版本。',{exact:true}).waitFor();
    assert.equal(await draft.inputValue(),'并发前未保存草稿');
    assert.deepEqual(await state(),beforeAttempt);
    await click('核对当前版本');
    await panel.getByText(/已核对版本 \d+，草稿已保留/).waitFor();
    assert.equal(await draft.inputValue(),'并发前未保存草稿');
    await panel.getByText('版本历史与恢复',{exact:true}).click();
    await panel.getByLabel('工作流历史版本',{exact:true}).selectOption(restoreRevision);
    await click('恢复所选版本');
    await dialog.locator('[data-change=removed] dd').filter({hasText:concurrent.id}).waitFor();
    await acceptAction(page,'恢复工作流');
    await panel.getByText('已恢复工作流版本。',{exact:true}).waitFor();
    assert.deepEqual((await state()).graphs.map(item => [item.id,item.paused]),current.graphs.map(item => [item.id,item.paused]));
    assert.deepEqual(errors,[]);
    console.log('Workflow collection passed',viewport.width,'px, downloaded, import and restore preflight, cancelled draft, stale revision, reapplied paused, restored');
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

async function verifyScheduleRestart(root, expectedKind) {
  const folder = await fs.mkdtemp(path.join(root,'schedule-'));
  const checkpoint = path.join(folder,'.streambridge-schedule-gateway.yaml.json');
  const graph = {id:'schedule-restart',entry:'write',interval_seconds:5,catch_up_seconds:60,
    nodes:[{id:'write',action:'set_variable',value_path:'/catch_up',payload:{key:'restored-slot',type:'bool',ttl_seconds:60}}]};
  if (expectedKind !== 'interval') graph.schedule = calendarIntervalWindow();
  if (expectedKind === 'calendar') delete graph.interval_seconds;
  let instance;
  async function request(route, data) {
    const response = await fetch(instance.url + '/api/' + route, {
      method:data ? 'POST' : 'GET', body:data && JSON.stringify(data),
      headers:{Authorization:'Bearer '+instance.code,Origin:instance.url,'Content-Type':'application/json'}
    });
    assert.equal(response.status,200,'unexpected schedule restart response for '+route);
    return response.json();
  }
  async function waitSchedule(test) {
    for (const deadline = Date.now()+8000; Date.now()<deadline;) {
      const schedule = (await request('workflow')).schedules?.find(s => s.id === graph.id);
      if (schedule && test(schedule)) return schedule;
      await new Promise(resolve => setTimeout(resolve,80));
    }
    throw Error('timed out waiting for workflow recovery');
  }
  try {
    instance = await launch(folder);
    const {current} = await request('workflow/graphs');
    await request('workflow/graphs',{operation:'save',revision:current.revision,graph});
    const first = await waitSchedule(s => s.checkpoint === 'ready' && Date.parse(s.next) - Date.now() >= 1500 &&
      (expectedKind !== 'calendar' || s.result === 'completed'));
    assert.equal(first.kind,expectedKind);
    assert((await fs.stat(checkpoint)).size > 0);
    let dispatched = first;
    if (expectedKind !== 'calendar') {
      await stop(instance.child);
      const due = Date.parse(first.next);
      await new Promise(resolve => setTimeout(resolve,Math.max(0,due-Date.now()+100)));
      instance = await launch(folder,false,false);
      dispatched = await waitSchedule(s => s.catch_ups === 1 && s.result === 'completed');
      assert(Date.parse(dispatched.last_scheduled) >= due && Date.parse(dispatched.last_scheduled) < Date.now());
    }
    assert.equal((await request('variables?key=restored-slot')).variable.value,expectedKind !== 'calendar');
    await stop(instance.child);
    instance = await launch(folder,false,false);
    const resumed = await waitSchedule(s => Date.parse(s.next) > Date.now());
    assert.equal(resumed.catch_ups || 0,0);
    assert(Date.parse(resumed.next) > Date.parse(dispatched.last_scheduled));
    if (expectedKind === 'calendar') {
      assert.equal(resumed.next,first.next);
      assert.equal(resumed.last,undefined);
      assert.deepEqual((await request('workflow')).history ?? [],[],'restarted the current calendar window twice');
    }
    const {revision} = (await request('workflow/graphs')).current;
    await request('workflow/graphs',{operation:'pause',revision,id:graph.id});
    await assert.rejects(fs.stat(checkpoint),{code:'ENOENT'});
    console.log('Workflow schedule restart passed for '+expectedKind+', one dispatch and checkpoint removal on pause');
  } finally {
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function verifyWorkflowHistoryRestart(browser, root, viewport) {
  const folder = await fs.mkdtemp(path.join(root,'history-'));
  const id = 'archive-smoke';
  const eventID = 'synthetic-archive-caller-id';
  const value = 'synthetic-archive-caller-value';
  const key = 'archive-smoke-value';
  const mobile = viewport.width < 640;
  const graph = {id, entry:'derive', paused:true, nodes:[
    {id:'derive',script:'label = read("/trigger")',next:'write'},
    {id:'write',action:'set_variable',value_path:'/label',payload:{key,type:'string',ttl_seconds:60}}
  ]};
  let instance, page;
  const errors = [];
  async function request(route, data, status = 200) {
    const response = await fetch(instance.url+'/api/'+route,{
      method:data ? 'POST' : 'GET', body:data && JSON.stringify(data),
      headers:{Authorization:'Bearer '+instance.code,Origin:instance.url,'Content-Type':'application/json'}
    });
    assert.equal(response.status,status,'unexpected workflow archive response for '+route);
    return response.json();
  }
  async function signIn() {
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'});
    page.setDefaultTimeout(8000);
    page.on('pageerror',error => errors.push(error.message));
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
  }
  async function tool(selector) {
    if (!await page.locator(selector).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator(selector).click();
  }
  async function capture(label) {
    assert(await page.evaluate(() => innerWidth === document.documentElement.scrollWidth),label+' layout overflow');
    if (!artifacts) return;
    await fs.mkdir(artifacts,{recursive:true});
    await page.screenshot({path:path.join(artifacts,label+'-'+viewport.width+'.png'),animations:'disabled'});
  }
  try {
    instance = await launch(folder);
    const {current} = await request('workflow/graphs');
    await request('workflow/graphs',{operation:'save',revision:current.revision,graph});
    await signIn();
    await tool('#workflow');
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const field = name => panel.getByLabel(name,{exact:true});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    await field('已保存的工作流').selectOption(id);
    const allowSample = field('保留内置定时的回放样本');
    assert(await allowSample.isDisabled());
    await field('跨重启记录（秒）').fill('120');
    await field('回放保留（秒）').fill('60');
    assert(await allowSample.isDisabled());
    await field('自动触发').selectOption('interval');
    await field('周期（秒）').fill('5');
    await allowSample.check();
    const keepDelivery = field('跨重启保留入站去重回执');
    assert(!await keepDelivery.isChecked());
    await keepDelivery.check();
    await panel.getByText(/每次受理前同步写盘/).waitFor();
    await capture('workflow-archive-policy');
    await click('保存工作流');
    await panel.getByText(/工作流已保存/).waitFor();
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    const active = (await request('workflow/graphs')).current;
    assert.equal(active.graphs[0].history_ttl_seconds,120);
    assert.equal(active.graphs[0].replay_ttl_seconds,60);
    assert.equal(active.graphs[0].persist_schedule_samples,true);
    assert.equal(active.graphs[0].persist_delivery_receipts,true);
    const exported = await request('workflow/graphs',{operation:'export_yaml',graph:active.graphs[0]});
    const imported = await request('workflow/graphs',{operation:'import_yaml',yaml:exported.yaml});
    assert.equal(imported.graph.persist_delivery_receipts,true);
    let scheduled;
    for (const deadline = Date.now()+8000; Date.now()<deadline;) {
      const activity = await request('workflow');
      assert.equal(activity.history_persistence,'ready');
      scheduled = activity.retained_history?.find(record => record.graph === id && record.origin === 'interval' && record.replay);
      if (scheduled) break;
      await new Promise(resolve => setTimeout(resolve,100));
    }
    assert(scheduled?.success,'the live scheduler did not produce a replayable record');
    assert.equal((await request('variables?key='+key)).variable.value,'interval');
    const successful = {node_id:'graph.'+id,event_id:eventID+'-accepted',payload:{trigger:value}};
    const rejected = {node_id:'graph.'+id,event_id:eventID,payload:{value}};
    await request('workflow/input',successful);
    await request('workflow/input',rejected,422);
    const before = await request('workflow');
    assert.deepEqual(before.delivery_receipts,{state:'ready',retained:2,uncertain:0,limit:256});
    const failed = before.retained_history.find(record => record.origin === 'http');
    assert.equal(failed.success,false);
    assert.equal(failed.replay,undefined);
    await request('workflow/graphs',{operation:'save',revision:active.revision,
      graph:{...active.graphs[0],paused:true,nodes:[{...graph.nodes[0],script:'label = read("/not-on-the-original-event")'},graph.nodes[1]]}});
    await page.close();
    await stop(instance.child);
    assert.equal(instance.child.exitCode,0,'workflow archive fixture must exit normally');

    const disk = await fs.readFile(path.join(folder,'.streambridge-workflow-runs-gateway.yaml.json'),'utf8');
    assert(!disk.includes(eventID) && !disk.includes(value),'archive stored external event details');
    const receipts = await fs.readFile(path.join(folder,'.streambridge-workflow-delivery-gateway.yaml.bin'));
    assert(![eventID,value,id,instance.code].some(text => receipts.includes(text)),'delivery file exposed input details');
    instance = await launch(folder,false,false);
    const after = await request('workflow');
    assert.deepEqual(after.delivery_receipts,before.delivery_receipts);
    const restored = after.retained_history.find(record => record.id === scheduled.id);
    assert.equal(restored.expires_at,scheduled.expires_at);
    assert.equal(restored.replay.expires_at,scheduled.replay.expires_at);
    assert.equal(after.history?.length || 0,0);
    await signIn();
    await tool('#workflow');
    const workbench = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    await workbench.getByLabel('已保存的工作流',{exact:true}).selectOption(id);
    assert(await workbench.getByLabel('跨重启保留入站去重回执',{exact:true}).isChecked());
    if (mobile) await workbench.getByRole('button',{name:'调试',exact:true}).tap();
    await workbench.locator('[data-workflow-delivery]').filter({hasText:'全局 2 / 256 条'}).waitFor();
    const scope = page.getByLabel('记录范围',{exact:true});
    assert.equal(await scope.inputValue(),'live');
    await scope.selectOption('archive');
    const search = page.getByRole('searchbox',{name:'搜索工作流或记录 ID'});
    await search.fill(failed.id);
    const rows = page.locator('.workflow-history > div:not([hidden])');
    assert.equal(await rows.count(),1);
    assert.match(await rows.innerText(),/HTTP.*失败/);
    assert(!(await rows.innerText()).includes(eventID));
    assert.equal(await rows.getByRole('button',{name:'隔离回放',exact:true}).count(),0);
    await search.fill(scheduled.id);
    const button = rows.getByRole('button',{name:'隔离回放',exact:true});
    await button.click();
    await rows.getByText('回放校验通过 · 版本 '+scheduled.revision,{exact:true}).waitFor();
    await capture('workflow-archive-replay');
    await tool('#script-studio');
    if (mobile) await page.locator('.automation-views').getByRole('button',{name:'历史',exact:true}).tap();
    const studio = page.locator('.studio-evidence');
    await studio.getByText('最近执行与隔离回放',{exact:true}).click();
    await studio.getByLabel('记录范围',{exact:true}).selectOption('archive');
    const item = studio.locator('.studio-evidence-body > details').filter({hasText:scheduled.id});
    await item.locator('summary').click();
    await item.getByRole('button',{name:'隔离回放',exact:true}).click();
    await item.getByText('回放校验通过 · 版本 '+scheduled.revision,{exact:true}).waitFor();
    await capture('workflow-archive-studio');
    const currentGraph = (await request('workflow/graphs')).current;
    await request('workflow/graphs',{operation:'resume',id,revision:currentGraph.revision});
    for (const [event,status] of [[successful,'succeeded'],[rejected,'failed']]) {
      const retry = await fetch(instance.url+'/api/workflow/input',{
        method:'POST',body:JSON.stringify(event),
        headers:{Authorization:'Bearer '+instance.code,'Content-Type':'application/json'}
      });
      assert.equal(retry.status,409);
      assert.equal(retry.headers.get('X-Workflow-Delivery'),status);
      await retry.text();
    }
    await request('variables?key='+key,undefined,404);
    assert.equal((await request('workflow')).history?.length || 0,0,'replay started a live execution');
    const {current:live} = await request('workflow/graphs');
    await request('workflow/graphs',{operation:'save',revision:live.revision,
      graph:{...graph,paused:false,debounce_ms:60000,persist_delivery_receipts:true}});
    const pending = {...successful,event_id:'interrupted-debounce'};
    await request('workflow/input',pending,202);
    await page.close();
    const stopped = new Promise(resolve => instance.child.once('close',resolve));
    assert(instance.child.kill('SIGKILL'));
    await stopped;
    instance = await launch(folder,false,false);
    const recovered = await request('workflow');
    assert.equal(recovered.pending,0);
    assert.deepEqual(recovered.delivery_receipts,{state:'ready',retained:3,uncertain:1,limit:256});
    const retry = await fetch(instance.url+'/api/workflow/input',{
      method:'POST',body:JSON.stringify(pending),headers:{Authorization:'Bearer '+instance.code,'Content-Type':'application/json'}
    });
    assert.equal(retry.status,409);
    assert.equal(retry.headers.get('X-Workflow-Delivery'),'uncertain');
    await retry.text();
    await request('variables?key='+key,undefined,404);
    assert.equal((await request('workflow')).pending,0,'uncertain delivery requeued the event');
    await signIn();
    await tool('#workflow');
    if (mobile) await page.locator('.automation-views').getByRole('button',{name:'调试',exact:true}).tap();
    const warning = page.locator('[data-workflow-delivery].danger').filter({hasText:'1 条结果待人工核对'});
    await warning.waitFor();
    await warning.scrollIntoViewIfNeeded();
    await capture('workflow-delivery-uncertain');
    assert.deepEqual(errors,[]);
    console.log('Workflow archive passed',viewport.width,'px, live scheduling, restart, crash recovery, scoped delivery receipts, YAML, filtered summaries and isolated original-revision replay');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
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

async function verifyWorkflowDeployment(browser, root, viewport) {
  const folder = await fs.mkdtemp(path.join(root,'deployment-'));
  const config = path.join(folder,'gateway.yaml');
  const directory = config + '.workflows';
  const graphYAML = id => [
    '  - id: ' + id,
    '    paused: false', '    entry: write', '    nodes:', '      - id: write',
    '        action: set_variable', '        payload: {key: deployment-state, type: number, value: 42, ttl_seconds: 60}', ''
  ].join('\n');
  const schema = 'schema: streambridge-workflows/v1\ngraphs:\n';
  const collection = (...ids) => schema + ids.map(graphYAML).join('');
  const publish = async (name, content) => {
    const temporary = path.join(directory,'next.tmp');
    await fs.writeFile(temporary,content,{mode:0o600});
    await fs.rename(temporary,path.join(directory,name));
  };
  let instance, page;
  try {
    await fs.mkdir(directory,{mode:0o700});
    await publish('stage.yaml',collection('stage'));
    await publish('alternate.yaml',collection('alternate'));
    await fs.writeFile(config,[
      'workflow_set_file: stage.yaml', 'rtsp_listen: 127.0.0.1:' + await unusedPort(),
      'sources:', '  - id: deployment', '    url: rtsp://127.0.0.1:1/idle', '    on_demand: true',
      '    rtsp_outputs:', '      - path: /deployment', '        username: $'+'{WORKFLOW_LOCAL_USER}',
      '        password: $'+'{WORKFLOW_LOCAL_PASS}', ''
    ].join('\n'),{mode:0o600});
    instance = await launch(folder,false,false,undefined,true);
    const mobile = viewport.width < 640;
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile});
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror',error => errors.push(error.message));
    const open = async id => {
      if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
      await page.locator(id).click();
    };
    const headers = () => ({Authorization:'Bearer '+instance.code,Origin:instance.url});
    const state = async () => {
      const result = await page.request.get(instance.url+'/api/workflow/graphs',{headers:headers()});
      assert.equal(result.status(),200);
      return result.json();
    };
    const waitForState = async predicate => {
      const deadline = Date.now() + 7000;
      do {
        const current = await state();
        if (predicate(current)) return;
        await new Promise(resolve => setTimeout(resolve,100));
      } while (Date.now() < deadline);
      throw new Error('workflow deployment did not reach the expected revision');
    };
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    await open('#workflow');
    await page.getByText(/部署文件 stage.yaml.*版本 1.*正在监视/).waitFor();
    const action = await page.request.post(instance.url+'/api/workflow/input',{
      headers:headers(),data:{node_id:'graph.stage',event_id:'deployment-start',payload:{}}
    });
    assert.equal(action.status(),200);
    await publish('stage.yaml','schema: streambridge-workflows/v1\ngraphs: invalid\n');
    await waitForState(value => value.current.revision === 1 && value.deployment.rejected);
    await open('#network');
    const setting = page.locator('input[data-field=workflow_set_file]');
    assert.equal(await setting.inputValue(),'stage.yaml');
    await open('#workflow');
    await page.getByText(/文件更新未通过校验，沿用当前版本/).waitFor();
    await publish('stage.yaml',collection('second'));
    await waitForState(value => value.current.revision === 2 && !value.deployment.rejected);
    await open('#network');
    await setting.fill('alternate.yaml');
    await page.locator('#save').click();
    await page.getByText(/此修改需要重启网关后生效/).waitFor();
    assert.equal((await state()).current.graphs[0].id,'second');

    const savedConfig = await fs.readFile(config,'utf8');
    await publish('stage.yaml','schema: streambridge-workflows/v1\ngraphs: invalid\n');
    await waitForState(value => value.current.revision === 2 && value.deployment.rejected);
    await open('#history');
    const archived = page.locator('details.history-entry').first();
    await archived.locator('summary').click();
    const restore = archived.getByRole('button',{name:'恢复此版本'});
    const rollback = archived.getByRole('button',{name:'回滚并应用'});
    await archived.getByText(/工作流部署文件未通过校验/).waitFor();
    assert.equal(await restore.isDisabled(),true);
    assert.equal(await rollback.isDisabled(),true);
    assert.equal(await fs.readFile(config,'utf8'),savedConfig);
    const retained = await page.request.post(instance.url+'/api/workflow/input',{
      headers:headers(),data:{node_id:'graph.second',event_id:'deployment-retained',payload:{}}
    });
    assert.equal(retained.status(),200);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);

    // The original bytes repair the source without replacing the running graph.
    await publish('stage.yaml',collection('second'));
    await waitForState(value => value.current.revision === 2 && !value.deployment.rejected);
    await open('#workflow');
    await open('#history');
    await archived.locator('summary').click();
    const historyAction = mobile ? rollback : restore;
    assert.equal(await historyAction.isEnabled(),true);
    await historyAction.click();
    await acceptAction(page,mobile ? '回滚运行配置' : '恢复历史配置');
    await page.getByText(mobile ? '配置已原子回滚并应用。' : '已恢复磁盘配置。',{exact:true}).waitFor();
    await open('#network');
    assert.equal(await setting.inputValue(),'stage.yaml');
    assert.equal((await state()).current.graphs[0].id,'second');

    await setting.fill('alternate.yaml');
    await page.locator('#save').click();
    await page.getByText(/此修改需要重启网关后生效/).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
    await stop(instance.child);
    instance = await launch(folder,false,false,undefined,true);
    await waitForState(value => value.current.revision === 3 && value.current.graphs[0].id === 'alternate');
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    await open('#workflow');
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    const input = name => panel.getByLabel(name,{exact:true});
    const notice = panel.locator('.workflow-revision-notice');
    const checkFocus = () => page.waitForFunction(() => document.activeElement?.textContent === '核对当前版本');
    const view = async name => {
      if (mobile) await panel.locator('.automation-views').getByRole('button',{name,exact:true}).tap();
    };
    const trigger = event => page.request.post(instance.url+'/api/workflow/input',{
      headers:headers(), data:{node_id:'graph.alternate',event_id:event,payload:{reading:78}}
    });
    const readValue = async () => {
      const response = await page.request.get(instance.url+'/api/variables?key=deployment-state',{headers:headers()});
      assert.equal(response.status(),200);
      return (await response.json()).variable.value;
    };
    assert.equal((await trigger('before-revision-conflict')).status(),200);
    assert.equal(await readValue(),42);
    await input('名称').fill('未提交的流程名称');
    await view('调试');
    const sample = '{"reading":78,"source":"test-sample"}';
    await input('事件样本 JSON').fill(sample);
    await publish('alternate.yaml',collection('alternate','companion'));
    await waitForState(value => value.current.revision === 4 && value.current.graphs.length === 2);
    await click('保存工作流');
    await notice.getByText('当前版本已变更，草稿已保留。请核对当前版本。',{exact:true}).waitFor();
    await checkFocus();
    await click('核对当前版本');
    await notice.getByText('已核对版本 4，草稿已保留，可以继续保存。',{exact:true}).waitFor();
    assert.equal(await input('名称').inputValue(),'未提交的流程名称');
    assert.equal(await input('事件样本 JSON').inputValue(),sample);
    await click('保存工作流');
    await panel.getByText('工作流已保存，版本 5。',{exact:true}).waitFor();
    assert.deepEqual((await state()).current.graphs.map(graph => [graph.id,graph.name]),[['alternate','未提交的流程名称'],['companion',undefined]]);

    const updated = schema + [
      '  - id: alternate', '    name: 文件发布的新定义', '    paused: false', '    entry: adjust',
      '    nodes:', '      - id: adjust', '        script: result = read("/reading") + 9',
      '        next: write', '      - id: write', '        action: set_variable', '        value_path: /result',
      '        payload: {key: deployment-state, type: number, ttl_seconds: 60}', ''
    ].join('\n');
    await input('名称').fill('保留冲突草稿');
    await publish('alternate.yaml',updated);
    await waitForState(value => value.current.revision === 6 && value.current.graphs[0].name === '文件发布的新定义');
    assert.equal((await trigger('after-revision-conflict')).status(),200);
    assert.equal(await readValue(),87);
    await click('核对当前版本');
    const conflict = notice.getByText('版本 6 已变更此工作流。草稿已保留，可先导出 YAML，再载入当前版本。',{exact:true});
    await conflict.waitFor();
    await click('保存工作流');
    await checkFocus();
    assert.equal(await conflict.isVisible(),true,'retry hid the conflict recovery action');
    assert.equal(await input('名称').inputValue(),'保留冲突草稿');
    assert.equal((await state()).current.revision,6);
    const exported = page.waitForEvent('download');
    await click('导出 YAML');
    assert.match(await fs.readFile(await (await exported).path(),'utf8'),/保留冲突草稿/);
    await click('载入当前版本');
    await page.locator('dialog.action-dialog[open]').waitFor();
    await page.keyboard.press('Escape');
    assert.equal(await input('名称').inputValue(),'保留冲突草稿');
    await click('载入当前版本');
    await acceptAction(page,'放弃工作流草稿');
    await notice.getByText('已载入版本 6。',{exact:true}).waitFor();
    assert.equal(await input('名称').inputValue(),'文件发布的新定义');
    assert.equal(await input('事件样本 JSON').inputValue(),sample);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
    assert.deepEqual(errors,[]);
    console.log('Workflow YAML deployment passed', viewport.width, 'px with hot publish, configuration history, restart and draft conflict recovery');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function verifyInlineWorkflowDeployment(browser, root, viewport) {
  const folder = await fs.mkdtemp(path.join(root,'inline-deployment-'));
  const config = path.join(folder,'gateway.yaml');
  const base = [
    'rtsp_listen: 127.0.0.1:' + await unusedPort(),
    'sources:', '  - id: inline', '    url: rtsp://127.0.0.1:1/idle', '    on_demand: true',
    '    rtsp_outputs:', '      - path: /inline', '        username: $'+'{WORKFLOW_LOCAL_USER}',
    '        password: $'+'{WORKFLOW_LOCAL_PASS}', ''
  ].join('\n');
  const declaration = (value, valid = true) => [
    'workflow_set:', '  schema: streambridge-workflows/v1', '  graphs:',
    '    - id: inline', '      name: 内联工作流', '      paused: false', '      entry: ' + (valid ? 'write' : 'missing'),
    '      nodes:', '        - id: write', '          action: set_variable',
    '          payload: {key: inline-state, type: number, value: ' + value + ', ttl_seconds: 60}', ''
  ].join('\n');
  const publish = async text => {
    const temporary = config + '.tmp';
    await fs.writeFile(temporary,text,{mode:0o600});
    await fs.rename(temporary,config);
  };
  const mobile = viewport.width < 640;
  let instance, page;
  try {
    await publish(base + declaration(42));
    instance = await launch(folder,false,false,undefined,true);
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile});
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror',error => errors.push(error.message));
    const login = async () => {
      await page.goto(instance.url);
      await page.locator('#code').fill(instance.code);
      await page.locator('#signin button[type=submit]').click();
      await page.locator('#workspace').waitFor();
    };
    const open = async id => {
      if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
      await page.locator(id).click();
    };
    const headers = () => ({Authorization:'Bearer '+instance.code,Origin:instance.url});
    const get = async endpoint => {
      const response = await page.request.get(instance.url+'/api/'+endpoint,{headers:headers()});
      assert.equal(response.status(),200);
      return response.json();
    };
    const post = (endpoint,data) => page.request.post(instance.url+'/api/'+endpoint,{headers:headers(),data});
    const waitForState = async (revision, rejected) => {
      const deadline = Date.now()+7000;
      do {
        const found = await get('workflow/graphs');
        if (found.current.revision === revision && Boolean(found.deployment?.rejected) === rejected) return found;
        await new Promise(resolve => setTimeout(resolve,100));
      } while (Date.now() < deadline);
      throw new Error('unexpected inline workflow revision or rejection state');
    };
    const execute = async (event,value) => {
      assert.equal((await post('workflow/input',{node_id:'graph.inline',event_id:event,payload:{}})).status(),200);
      assert.equal((await get('variables?key=inline-state')).variable.value,value);
    };
    await login();
    await open('#workflow');
    await page.getByText(/主 YAML · workflow_set.*版本 1.*正在监视/).waitFor();
    await execute('inline-start',42);
    await publish(base + declaration(99,false));
    await waitForState(1,true);
    await open('#network');
    await page.getByText(/由网关主 YAML 的 workflow_set 声明/).waitFor();
    assert.equal(await page.locator('[data-field=workflow_set_file]').count(),0);
    await open('#workflow');
    await page.getByText(/更新未发布，沿用当前版本/).waitFor();
    await execute('inline-retained',42);
    await publish(base + declaration(42));
    await waitForState(1,false);
    await publish(base + declaration(43));
    await waitForState(2,false);
    await execute('inline-updated',43);
    await login();
    await open('#network');
    const savedResponse = page.waitForResponse(response => new URL(response.url()).pathname === '/api/save');
    await page.locator('#save').click();
    assert.equal((await savedResponse).status(),200);
    await page.getByText(/已保存，运行中的网关尚未加载这份配置/).waitFor();
    const saved = await fs.readFile(config,'utf8');
    assert(saved.includes('$'+'{WORKFLOW_LOCAL_PASS}'));
    assert(saved.includes('workflow_set:'));
    assert.equal((await get('config')).config.workflow_set_inline,true);
    const conflict = await post('workflow/graphs',{operation:'pause',revision:1,id:'inline'});
    assert.equal(conflict.status(),409);
    await stop(instance.child);
    instance = await launch(folder,false,false);
    await login();
    await open('#workflow');
    await page.getByText(/主 YAML · workflow_set.*版本 2.*保存文件后可手动应用/).waitFor();
    await execute('inline-restart',43);
    await publish(base + declaration(44,false));
    assert.equal((await post('reload',{revision:(await get('config')).revision})).status(),422);
    await waitForState(2,true);
    await publish(base + declaration(43));
    assert.equal((await post('reload',{revision:(await get('config')).revision})).status(),200);
    await waitForState(2,false);
    await publish(base + declaration(44));
    assert.equal((await post('reload',{revision:(await get('config')).revision})).status(),200);
    await waitForState(3,false);
    await execute('inline-manual',44);
    await publish(base);
    assert.equal((await post('reload',{revision:(await get('config')).revision})).status(),200);
    assert.equal((await waitForState(3,false)).deployment,undefined);
    await execute('inline-removed',44);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
    assert.deepEqual(errors,[]);
    console.log('Inline workflow YAML passed',viewport.width,'px with watch and manual rejection, recovery, save and restart');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function idleWorkflowFixture(id) {
  return [
    'rtsp_listen: 127.0.0.1:'+await unusedPort(),
    'sources:', '  - id: '+id, '    url: rtsp://127.0.0.1:1/idle', '    on_demand: true',
    '    rtsp_outputs:', '      - path: /'+id, '        username: $'+'{WORKFLOW_LOCAL_USER}',
    '        password: $'+'{WORKFLOW_LOCAL_PASS}', ''
  ].join('\n');
}

async function verifyAdapterPanel(browser,root,viewport) {
  const folder = await fs.mkdtemp(path.join(root,'adapters-'));
  const directory = path.join(await fs.realpath(folder),'status');
  const mobile = viewport.width < 640;
  const now = Date.now();
  const base = {schema:1,adapter:'relay',protocol:'amqp',direction:'input',state:'ready',stage:'receive',
    started_ms:now-90000,updated_ms:now,last_success_ms:now-8000,last_error_ms:0,last_error_stage:'',last_error:'',
    last_result:'accepted',last_duration_ms:24,retry_at_ms:0,inflight:0,peak:1,counts:{ack_sent:14,retries:1,accepted:14}};
  async function write(name,values) {
    const file = path.join(directory,'.streambridge-adapter-'+name+'.json');
    const raw = JSON.stringify({...base,...values}).replace('"received":33','"received":9007199254740993');
    await fs.writeFile(file+'.pending',raw,{mode:0o600});
    await fs.rename(file+'.pending',file);
  }
  let instance, page;
  try {
    await fs.mkdir(directory,{mode:0o700});
    await write('events-in',{protocol:'wss'});
    await write('alarms-out',{adapter:'notify',direction:'output',state:'backoff',stage:'',last_result:'failed',last_error_stage:'publish',
      last_error:'timeout',last_error_ms:now-300,retry_at_ms:now+8000,counts:{confirmed:18,unconfirmed:2,disconnects:2,reconnects:1,negative_acks:1}});
    await write('factory-meter',{adapter:'collect',protocol:'modbus',direction:'gateway',stage:'sample',counts:{connections:1,received:33}});
    await write('camera-model',{adapter:'detect',protocol:'https',direction:'inference',stage:'model',updated_ms:now-50000});
    await write('bad-snapshot',{last_error:'private-marker'});
    await write('unlisted-marker',{});
    const aliases = 'events-in,alarms-out,factory-meter,camera-model,bad-snapshot';
    await fs.writeFile(path.join(folder,'gateway.yaml'),await idleWorkflowFixture('adapters'),{mode:0o600});
    instance = await launch(folder,false,false,undefined,false,{directory,aliases});
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block',colorScheme:mobile?'dark':'light'});
    page.setDefaultTimeout(7000);
    await page.clock.install();
    const errors = [];
    let reads = 0;
    page.on('pageerror',error => errors.push(error.message));
    const endpoint = instance.url+'/api/workflow/adapters';
    await page.route('**/*',route => {
      const url = route.request().url();
      if (new URL(url).origin !== instance.url) return route.abort();
      if (url === endpoint) reads++;
      return route.continue();
    });
    await page.goto(instance.url);
    await page.locator('#code').fill(instance.code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#workflow').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#workflow').click();
    const panel = page.locator('.workflow-adapters');
    await panel.waitFor();
    assert.equal(reads,0,'closed adapter panel must not read snapshots');
    const summary = panel.locator(':scope > summary');
    const reading = page.waitForResponse(endpoint);
    if (mobile) await summary.tap(); else await summary.press('Enter');
    const response = await reading;
    assert.equal(response.status(),200);
    const body = await response.text();
    assert(!body.includes('marker') && !body.includes(directory) && !body.includes(instance.code),'unsafe adapter response');
    const lines = panel.locator('.adapter-line');
    const row = alias => lines.filter({hasText:alias});
    await row('bad-snapshot').getByText('不可用').waitFor();
    assert.equal(await lines.count(),5);
    assert.equal(await panel.locator('[data-health=running]').count(),2);
    assert.equal(await row('camera-model').getByText('已过期').count(),1);
    assert.match(await row('alarms-out').innerText(),/异常断开\s*2/);
    assert.equal(await row('factory-meter').getByText('9007199254740993').count(),1);
    const details = row('alarms-out').locator('summary');
    if (mobile) await details.tap(); else await details.press('Enter');
    await row('alarms-out').getByText(/最近错误.*timeout/).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
    assert(await panel.evaluate(el => [el,...el.querySelectorAll('summary,.adapter-list,.adapter-stats')].every(node => node.scrollWidth <= node.clientWidth+1)));
    if (artifacts) {
      await fs.mkdir(artifacts,{recursive:true});
      await page.screenshot({path:path.join(artifacts,'workflow-adapters-'+viewport.width+'.png')});
    }
    const filter = panel.getByLabel('筛选适配器状态');
    await filter.selectOption('problem');
    assert.equal(await panel.locator('.adapter-line:visible').count(),3);
    const search = panel.getByRole('searchbox');
    await search.fill('amqp');
    assert.equal(await panel.locator('.adapter-line:visible').count(),1);
    await search.fill('none');
    await panel.getByText('没有匹配的适配器。').waitFor();
    await search.clear();
    await filter.selectOption('');
    await row('events-in').locator('summary').click();
    await row('events-in').getByText('未上报').waitFor();
    await write('camera-model',{adapter:'detect',protocol:'https',direction:'inference',stage:'model',updated_ms:Date.now()});
    await write('bad-snapshot',{});
    // The gateway permits one physical scan per second, independent of the browser clock.
    await page.waitForTimeout(1050);
    await panel.getByRole('button',{name:'刷新状态'}).click();
    await row('camera-model').getByText('运行中').waitFor();
    assert.equal(await panel.locator('[data-health=running]').count(),4);
    assert.equal(await panel.locator('.adapter-line[open]').count(),2);
    await page.waitForTimeout(1050);
    await write('alarms-out',{state:'stopped',updated_ms:0});
    await page.clock.fastForward(16000);
    await row('alarms-out').getByText('已停止').waitFor();
    await summary.click();
    await page.waitForFunction(() => !document.querySelector('.adapter-line'));
    const closed = reads;
    await page.clock.fastForward(46000);
    assert.equal(reads,closed,'closed panel kept polling');
    assert.deepEqual(errors,[]);
    console.log('Adapter status passed',viewport.width,'px with',reads,'reads and zero closed-panel polls');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function verifyWorkflowConnections(browser,root,viewport) {
  const folder = await fs.mkdtemp(path.join(root,'connections-'));
  const directory = path.join(await fs.realpath(folder),'status');
  const mobile = viewport.width < 640;
  let instance, page, deliveries = 0;
  const receiver = http.createServer((request,response) => {
    request.resume();
    deliveries++;
    response.writeHead(deliveries === 1 ? 403 : deliveries === 2 ? 503 : 204).end();
  });
  const broker = net.createServer(socket => socket.destroy());
  try {
    for (const server of [receiver,broker]) {
      await new Promise((resolve,reject) => server.once('error',reject).listen(0,'127.0.0.1',resolve));
    }
    await fs.mkdir(directory,{mode:0o700});
    const now = Date.now();
    const status = {schema:1,adapter:'notify',protocol:'amqp',direction:'output',state:'backoff',stage:'',
      started_ms:now-80000,updated_ms:now,last_success_ms:now-12000,last_error_ms:now-1000,last_error_stage:'publish',
      last_error:'timeout',last_result:'failed',last_duration_ms:800,retry_at_ms:now+30000,inflight:0,peak:1,
      counts:{connections:3,reconnects:2,confirmed:14,unconfirmed:1}};
    const aliases = 'private-output,private-stale';
    for (const [i,name] of aliases.split(',').entries()) {
      await fs.writeFile(path.join(directory,'.streambridge-adapter-'+name+'.json'),
        JSON.stringify({...status,updated_ms:now-i*50000}),{mode:0o600});
    }
    const fixture = await idleWorkflowFixture('connections') + [
      'mqtt:', '  disabled: true', '  broker: $'+'{SMOKE_MQTT_PAUSED}', '  client_id: private-off',
      'mqtt_clients:', '  - broker: tcp://127.0.0.1:'+broker.address().port, '    client_id: private-client',
      '    topic_prefix: private-topic', 'webhook:', '  id: private-hook', '  workflow_events: true',
      '  endpoint: $'+'{SMOKE_WEBHOOK_URL}', '  max_retries: 1', 'webhooks:', '  - disabled: true',
      '    endpoint: $'+'{SMOKE_WEBHOOK_PAUSED}', ''
    ].join('\n');
    await fs.writeFile(path.join(folder,'gateway.yaml'),fixture,{mode:0o600});
    instance = await launch(folder,false,false,'http://127.0.0.1:'+receiver.address().port+'/private-path',false,{directory,aliases});
    const {url,code} = instance;
    const headers = {Authorization:'Bearer '+code,Origin:url,'Content-Type':'application/json'};
    const post = async (name,body) => {
      const result = await fetch(url+'/api/workflow/'+name,{method:'POST',headers,body:JSON.stringify(body)});
      await result.text();
      assert.equal(result.status,200,'connection workflow '+name);
    };
    const graph = {id:'private-alert',entry:'read',paused:false,nodes:[
      {id:'read',script:'reading = read("/temperature")',next:'store'},
      {id:'store',action:'set_variable',payload:{key:'reading',type:'number',ttl_seconds:60},value_path:'/reading',next:'emit'},
      {id:'emit',action:'webhook',payload:{receiver:'private-hook',level:'warning'}}
    ]};
    await post('graphs',{operation:'save',revision:0,graph});
    const emit = async (temperature,expected) => {
      await post('input',{event_id:'private-event-'+temperature,node_id:'graph.'+graph.id,payload:{temperature}});
      const reading = await fetch(url+'/api/variables?key=reading',{headers});
      assert.equal((await reading.json()).variable?.value,temperature,'script variable readback');
      const deadline = Date.now()+5000;
      while (deliveries < expected && Date.now()<deadline) await new Promise(resolve => setTimeout(resolve,25));
      assert.equal(deliveries,expected);
    };
    await emit(14,1);
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block',colorScheme:mobile?'dark':'light'});
    page.setDefaultTimeout(8000);
    await page.clock.install();
    const errors = [];
    page.on('pageerror',error => errors.push(error.message));
    // Only cancellation probes hold requests. Every snapshot under test comes from the real gateway.
    await page.addInitScript(() => {
      const realFetch = window.fetch;
      window.connectionReads = window.connectionAborts = 0;
      window.fetch = (path,options) => {
        if (path === '/api/workflow?view=connections') {
          window.connectionReads++;
          if (window.holdConnections) return new Promise((resolve,reject) => {
            options.signal.addEventListener('abort',() => {
              window.connectionAborts++;
              reject(new DOMException('Canceled','AbortError'));
            },{once:true});
          });
        }
        return realFetch(path,options);
      };
    });
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    const open = async id => {
      if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
      await page.locator(id).click();
    };
    await open('#workflow');
    const panel = page.locator('.workflow-connections');
    const summary = panel.locator(':scope > summary');
    const reveal = item => mobile ? item.tap() : item.press('Enter');
    const rows = panel.locator('.adapter-line:visible');
    const kind = panel.getByLabel('筛选连接类型');
    const filter = panel.getByLabel('筛选连接状态');
    const refresh = panel.getByRole('button',{name:'刷新连接'});
    const hook = panel.locator('[data-type=webhook][data-slot="0"]');
    const mqtt = panel.locator('[data-type=mqtt][data-slot="1"]');
    const adapter = panel.locator('[data-type=adapter][data-slot="1"]');
    const safe = raw => {
      for (const marker of ['private-','127.0.0.1','://','SMOKE_',code,directory,'"alias"','"receipt"']) {
        assert(!raw.includes(marker),'external connection projection exposed a private field');
      }
    };
    await summary.waitFor();
    assert.equal(await page.evaluate(() => window.connectionReads),0);
    const initial = page.waitForResponse(url+'/api/workflow?view=connections');
    await reveal(summary);
    safe(await (await initial).text());
    await hook.getByText('最近失败').waitFor();
    assert.equal(await rows.count(),6);
    assert.equal(await rows.getByText('已暂停',{exact:true}).count(),2);
    await reveal(mqtt.locator('summary'));
    await mqtt.getByText(/下次重试.*UTC/).waitFor();
    await mqtt.getByText(/多个 MQTT 客户端 → 客户端 1/).waitFor();
    await reveal(mqtt.locator('summary'));
    await reveal(adapter.locator('summary'));
    await adapter.getByText(/最近错误.*timeout/).waitFor();
    await reveal(adapter.locator('summary'));
    await reveal(hook.locator('summary'));
    await hook.getByText(/接收方拒绝授权/).waitFor();
    await page.waitForFunction(() => {
      const list = document.querySelector('.workflow-connections .adapter-list');
      const row = list.querySelector('[data-type=webhook][data-slot="0"]');
      const details = row.querySelector('.adapter-evidence > small');
      return details && details.getBoundingClientRect().bottom <= list.getBoundingClientRect().bottom+1 &&
        row.getBoundingClientRect().top >= list.getBoundingClientRect().top-1;
    });
    safe(await panel.textContent());
    await filter.selectOption('problem');
    assert.equal(await rows.count(),4);
    await kind.selectOption('webhook');
    assert.equal(await rows.count(),1);
    await page.clock.fastForward(60000);
    assert.equal(await page.evaluate(() => window.connectionReads),1,'unexpected connection polling');
    assert.equal(deliveries,1,'snapshot produced outbound traffic');
    await emit(27,3);
    await page.waitForTimeout(1050);
    await refresh.click();
    await panel.getByText('没有符合筛选条件的连接。').waitFor();
    await filter.selectOption('prior');
    await hook.getByText('最近送达').waitFor();
    assert.equal(await rows.count(),1);
    await hook.getByText('HTTP 204').waitFor();
    await hook.getByText('HTTP 403').waitFor();
    assert.match(await hook.locator('summary').innerText(),/重试\s*1/);
    await kind.selectOption('');
    await filter.selectOption('');
    assert.equal(await rows.count(),6);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
    assert(await panel.evaluate(el => [el,...el.querySelectorAll('summary,.adapter-list,.adapter-tools,.adapter-stats')]
      .every(node => node.scrollWidth<=node.clientWidth+1)));
    if (artifacts) {
      await fs.mkdir(artifacts,{recursive:true});
      await panel.evaluate(el => el.scrollIntoView({block:'center'}));
      await hook.evaluate(el => el.scrollIntoView({block:'nearest'}));
      await page.screenshot({path:path.join(artifacts,'workflow-connections-'+viewport.width+'.png'),animations:'disabled'});
    }
    await fs.rename(directory,directory+'.offline');
    await page.waitForTimeout(1050);
    await refresh.click();
    await panel.getByText(/本机状态目录的权限/).waitFor();
    assert.equal(await rows.count(),4);
    await hook.getByText('HTTP 204').waitFor();
    await fs.rename(directory+'.offline',directory);
    await page.waitForTimeout(1050);
    await refresh.click();
    await adapter.getByText('异常',{exact:true}).waitFor();
    assert.equal(await rows.count(),6);
    await page.evaluate(() => {window.holdConnections = true;});
    const busy = page.locator('.workflow-connections[aria-busy=true]');
    await refresh.click();
    await busy.waitFor();
    await page.clock.fastForward(5100);
    await panel.getByText(/快照读取失败/).waitFor();
    assert.equal(await rows.count(),0);
    await refresh.click();
    await busy.waitFor();
    await summary.click();
    await page.waitForFunction(() => window.connectionAborts===2);
    await page.clock.fastForward(60000);
    assert.equal(await page.evaluate(() => window.connectionReads),6);
    await reveal(summary);
    await busy.waitFor();
    await page.evaluate(() => {
      Object.defineProperty(document,'hidden',{value:true,configurable:true});
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await page.waitForFunction(() => window.connectionAborts===3);
    await page.evaluate(() => {
      delete document.hidden;
      document.dispatchEvent(new Event('visibilitychange'));
    });
    assert.equal(await panel.evaluate(el => el.open),false);
    await reveal(summary);
    await busy.waitFor();
    await open('#variables');
    await page.waitForFunction(() => window.connectionAborts===4);
    assert.equal(deliveries,3);
    assert.deepEqual(errors,[]);
    console.log('External connections passed',viewport.width,'px, script + variable + Webhook 403/503/204, MQTT retry, adapter failure and recovery, no polling, timeout and cancellation');
  } finally {
    await page?.close();
    await stop(instance?.child);
    broker.close();
    receiver.close();
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function verifySharedActions(browser, root, viewport) {
  const folder = await fs.mkdtemp(path.join(root,'shared-action-'));
  const mobile = viewport.width < 640;
  let instance, page;
  try {
    instance = await launch(folder);
    const {url,code} = instance;
    const headers = {Authorization:'Bearer '+code,Origin:url};
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'});
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror',error => errors.push(error.message));
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    if (!await page.locator('#workflow').isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#workflow').click();
    const panel = page.locator('.panel').filter({has:page.getByRole('heading',{name:'工作流编排',exact:true})});
    const input = name => panel.getByLabel(name,{exact:true});
    const click = name => panel.getByRole('button',{name,exact:true}).click();
    const view = async name => {
      if (mobile) await panel.locator('.automation-views').getByRole('button',{name,exact:true}).tap();
    };
    const feedback = panel.locator('.workflow-feedback');
    const verifyLayout = async label => {
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width,label+' page overflow');
      const area = panel.locator('.workflow-inspector');
      assert(await area.evaluate(el => el.clientWidth >= el.scrollWidth-1),label+' inspector overflow');
      if (artifacts) {
        await fs.mkdir(artifacts,{recursive:true});
        await area.evaluate(el => el.scrollIntoView({block:'center'}));
        // Let the mobile browser's transient tap highlight fade before the screenshot.
        if (mobile) await page.waitForTimeout(250);
        await page.screenshot({path:path.join(artifacts,label+'-'+viewport.width+'.png'),animations:'disabled'});
      }
    };
    const key = 'shared.temperature';
    const current = async () => {
      const result = await page.request.get(url+'/api/workflow/graphs',{headers});
      assert.equal(result.status(),200);
      return (await result.json()).current;
    };
    const variable = async () => page.request.get(url+'/api/variables?key='+key,{headers});
    const saved = async id => {
      await click('保存工作流');
      await feedback.getByText(/工作流已保存/).waitFor();
      await panel.getByText('已暂停 · HTTP 输入节点 graph.'+id,{exact:true}).waitFor();
    };
    await click('新建工作流');
    await input('工作流 ID').fill('library');
    await input('名称').fill('温度看板动作库');
    await view('属性');
    const share = input('允许其他工作流复用此动作');
    assert(await share.isDisabled(),'whole-event actions cannot be shared');
    await input('参数来源').selectOption('mapping');
    await input('写入变量名').fill(key);
    await input('变量类型').selectOption('number');
    await input('值取自事件 JSON 指针').fill('/temperature');
    if (mobile) await share.tap();
    else await share.press('Space');
    assert(await share.isChecked());
    await verifyLayout('workflow-action-provider');
    await saved('library');
    assert.equal((await current()).graphs[0].nodes[0].share_action,true);
    await click('新建工作流');
    await input('工作流 ID').fill('display');
    await view('画布');
    await input('搜索节点').fill('action_ref');
    await click('添加复用已共享动作');
    await input('step-2 动作来源工作流').selectOption('library');
    assert.equal(await input('step-2 已共享动作').inputValue(),'step-1');
    await panel.locator('.workflow-action-summary').getByText('web:'+key).waitFor();
    await view('画布');
    await input('搜索节点').clear();
    await click('定位或连接 step-1');
    await view('属性');
    await input('step-1 类型').selectOption('condition');
    await input('事件 JSON 指针').fill('/temperature');
    await input('step-1 条件成立').selectOption('step-2');
    await view('调试');
    await input('回放保留（秒）').fill('60');
    await input('事件样本 JSON').fill('{"temperature":9007199254740993}');
    await view('画布');
    await click('定位或连接 step-2');
    await view('属性');
    await verifyLayout('workflow-action-reference');
    await click('step-2 单步调试');
    await panel.locator('.workflow-debug-result').getByText(/复用 library\/step-1/).waitFor();
    // A second editor republishes the provider while the calling graph is still a draft.
    const external = await current();
    external.graphs[0].nodes[0].retries = 1;
    const published = await page.request.post(url+'/api/workflow/graphs',{
      headers,data:{operation:'save',revision:external.revision,graph:external.graphs[0]}
    });
    assert.equal(published.status(),200);
    await click('模拟执行');
    await panel.locator('.workflow-revision-notice').getByText(/当前版本已变更/).waitFor();
    await click('核对当前版本');
    await panel.locator('.workflow-revision-notice').getByText(/已更新步骤 step-2 复用的动作/).waitFor();
    await view('属性');
    await panel.locator('.workflow-action-summary').getByText(/重试 1 次/).waitFor();
    await view('调试');
    assert.equal(await input('事件样本 JSON').inputValue(),'{"temperature":9007199254740993}');
    await click('模拟执行');
    await feedback.getByText('样本事件通过。').waitFor();
    await feedback.getByLabel('step-2 · 校验参数').click();
    await feedback.getByText('共享参数请在来源步骤中查看。').waitFor();
    assert.equal((await variable()).status(),404,'isolated test performed a write');
    await saved('display');
    const [source,caller] = (await current()).graphs;
    assert.equal(source.paused,true);
    assert.deepEqual(caller.nodes[1],{id:'step-2',action_ref:{workflow:'library',node:'step-1',action:'set_variable'}});
    const pendingDownload = page.waitForEvent('download');
    await click('导出 YAML');
    const yaml = await fs.readFile(await (await pendingDownload).path(),'utf8');
    assert.match(yaml,/action_ref/);
    assert(!yaml.includes(key),'export copied fixed provider payload');
    await click('启用');
    await panel.getByText('运行中 · HTTP 输入节点 graph.display',{exact:true}).waitFor();
    await click('执行已保存版本');
    await acceptAction(page);
    await feedback.getByText('执行完成。',{exact:true}).waitFor();
    await feedback.getByText(/复用 library\/step-1/).waitFor();
    const live = (await (await variable()).json()).variable;
    assert.equal(live.value_json,'9007199254740993');
    const refs = await page.request.get(url+'/api/variables?view=references&key='+key,{headers});
    assert.deepEqual((await refs.json()).workflows.map(r => [r.id,r.node_id]),[['library','step-1'],['display','step-2']]);
    const replay = panel.locator('.workflow-replay').first();
    await replay.getByRole('button',{name:'隔离回放'}).click();
    await replay.getByText(/回放校验通过/).waitFor();
    assert.equal((await (await variable()).json()).variable.revision,live.revision);
    await view('画布');
    await click('定位或连接 step-2');
    await view('属性');
    await click('查看来源动作');
    await panel.locator('.workflow-sharing').getByText(/已复用 · display/).waitFor();
    assert(await share.isChecked());
    await share.uncheck();
    await click('保存工作流');
    await feedback.getByText(/先解除引用/).waitFor();
    assert.equal((await current()).graphs[0].nodes[0].share_action,true,'failed source edit changed current graph');
    assert.deepEqual(errors,[]);
    console.log('Shared actions passed',viewport.width,'px, paused source, isolated debug, YAML, live value, references, replay and removal guard');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function verifyWorkflowMetrics(browser, root, viewport) {
  const folder = await fs.mkdtemp(path.join(root,'metrics-'));
  const mobile = viewport.width < 640;
  const started = Date.now();
  let instance, page;
  try {
    await fs.writeFile(path.join(folder,'gateway.yaml'),await idleWorkflowFixture('metrics'),{mode:0o600});
    const accountsFile = path.join(folder,'operators.json');
    const relay = {id:'edge-relay',role:'integration',code:randomBytes(16).toString('hex'),
      workflows:['metrics-panel'],write:['web:reading']};
    await fs.writeFile(accountsFile,JSON.stringify([relay]),{mode:0o600});
    instance = await launch(folder,false,false,undefined,false,{accountsFile});
    const {url,code} = instance;
    const headers = {Authorization:'Bearer '+code,Origin:url,'Content-Type':'application/json'};
    const post = async (method,body,status = 200,actor = code) => {
      const result = await fetch(url+'/api/workflow/'+method,{method:'POST',headers:{...headers,Authorization:'Bearer '+actor},body:JSON.stringify(body)});
      await result.text();
      assert.equal(result.status,status,'workflow metrics '+method);
    };
    const source = {id:'metrics-source',entry:'write',paused:true,nodes:[{id:'write',action:'set_variable',share_action:true,
      payload:{key:'reading',type:'number',ttl_seconds:60},value_path:'/reading'}]};
    const caller = {id:'metrics-panel',entry:'extract',paused:false,nodes:[
      {id:'extract',script:'reading = read("/temperature")',next:'store'},
      {id:'store',action_ref:{workflow:source.id,node:'write',action:'set_variable'}}
    ]};
    // Pre-admission refusals fill the second page without modifying scheduler statistics.
    const denied = {event_id:'private-refusal',node_id:'graph.private-target'};
    for (let i = 0; i < 10; i++) await post('input',denied,403,relay.code);
    await post('graphs',{operation:'save',revision:0,graph:source});
    await post('graphs',{operation:'save',revision:1,graph:caller});
    const event = {event_id:'metrics-reading',node_id:'graph.'+caller.id,payload:{temperature:20}};
    await post('input',event);
    await post('input',event,409);
    await post('input',{...event,event_id:'missing',payload:{}},422);
    await post('graphs',{operation:'trigger',id:caller.id,revision:2,event_id:'direct',payload:event.payload});
    source.nodes[0].retries = 1;
    await post('graphs',{operation:'save',revision:2,graph:source});
    await post('input',{...event,event_id:'after'},200,relay.code);
    await post('input',denied,403,relay.code);
    await post('input',{event_id:'standalone',node_id:'set_variable',payload:{key:'standalone',type:'number',value:1,ttl_seconds:60}});
    page = await browser.newPage({viewport,isMobile:mobile,hasTouch:mobile,serviceWorkers:'block'});
    page.setDefaultTimeout(8000);
    const errors = [];
    page.on('pageerror',error => errors.push(error.message));
    await page.addInitScript(() => {
      const realFetch = window.fetch;
      window.metricReads = 0;
      window.metricAborts = 0;
      window.auditReads = 0;
      window.auditAborts = 0;
      window.fetch = (path,options) => {
        if (typeof path === 'string' && path.startsWith('/api/workflow?view=audit')) {
          window.auditReads++;
          if (window.failAudit) return Promise.resolve(new Response('{}',{status:503}));
          if (window.holdAudit) return new Promise((resolve,reject) => {
            options.signal.addEventListener('abort',() => {
              window.auditAborts++;
              reject(new DOMException('Canceled','AbortError'));
            },{once:true});
          });
        }
        if (path === '/api/workflow?view=metrics') {
          window.metricReads++;
          // Hold just the explicit cancellation probes until AbortSignal fires.
          if (window.holdMetric) return new Promise((resolve,reject) => {
            options.signal.addEventListener('abort',() => {
              window.metricAborts++;
              reject(new DOMException('Canceled','AbortError'));
            },{once:true});
          });
        }
        return realFetch(path,options);
      };
    });
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    const open = async id => {
      if (!await page.locator(id).isVisible()) await page.locator('#nav-toggle').click();
      await page.locator(id).click();
    };
    const view = async name => {
      if (mobile) await page.locator('.automation-views').getByRole('button',{name,exact:true}).tap();
    };
    const metrics = page.locator('.workflow-metrics');
    const audit = page.locator('.workflow-audit');
    const auditToggle = audit.locator('summary');
    const auditRows = audit.locator('.workflow-audit-row');
    const auditAccount = audit.getByLabel('筛选审计身份');
    const auditResult = audit.getByLabel('筛选审计结果');
    const auditRefresh = audit.getByRole('button',{name:'刷新审计'});
    const showAudit = async scoped => {
      const reads = await page.evaluate(() => window.auditReads);
      if (mobile) await auditToggle.tap();
      else await auditToggle.press('Enter');
      await auditRows.first().waitFor();
      assert.equal(await auditRows.count(),scoped ? 5 : 16);
      const text = await audit.textContent();
      for (const marker of [code,relay.code,caller.id,source.id,event.event_id,'private-','temperature']) {
        assert(!text.includes(marker),'audit exposed credentials or client names');
      }
      await auditAccount.selectOption({label:'集成 · edge-relay'});
      assert.equal(await auditRows.count(),scoped ? 1 : 12);
      await auditResult.selectOption('refused');
      assert.equal(await auditRows.count(),scoped ? 0 : 11);
      if (scoped) await audit.getByRole('status').filter({hasText:'没有匹配记录'}).waitFor();
      else assert.equal(await auditRows.filter({hasText:'未授权'}).count(),11);
      await auditResult.selectOption('succeeded');
      assert.equal(await auditRows.count(),1);
      assert.match(await auditRows.first().textContent(),/版本 3.*脚本 1 步.*更新变量/);
      await auditAccount.selectOption('');
      await auditResult.selectOption('failed');
      assert.equal(await auditRows.count(),1);
      assert.match(await auditRows.first().textContent(),/执行失败 · 脚本.*HTTP 422/);
      await auditResult.selectOption('not_run');
      assert.equal(await auditRows.count(),1);
      assert.match(await auditRows.first().textContent(),/未运行 · 重复.*HTTP 409/);
      await auditResult.selectOption('');
      if (!scoped) {
        await audit.getByRole('button',{name:'显示更多'}).click();
        assert.equal(await auditRows.count(),20);
        assert(await audit.locator('.workflow-audit-list').evaluate(el => el.scrollTop > 0 && el === document.activeElement));
        await auditAccount.selectOption({label:'编辑员'});
        await auditAccount.selectOption('');
        assert.equal(await auditRows.count(),16);
      }
      assert.equal(await page.evaluate(() => window.auditReads),reads+1,'filtering caused additional requests');
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth),viewport.width);
      assert(await audit.evaluate(el => [el,...el.querySelectorAll('section,select,button,.workflow-audit-list')].every(box => box.scrollWidth<=box.clientWidth+1)));
      if (!scoped && !mobile) {
        const positions = await page.locator('.workflow-debug-content').evaluate(box => {
          const rect = selector => box.querySelector(selector).getBoundingClientRect();
          return {history:rect('.workflow-history').top,audit:rect('.workflow-audit').bottom,empty:rect('.workflow-results').height};
        });
        assert(positions.history < positions.audit && positions.empty < 80,'audit stretched an empty debug result');
      }
      if (scoped) {
        await page.locator('#theme').click();
        assert.equal(await page.evaluate(() => window.auditReads),reads+1,'theme change reloaded audit data');
        assert.equal(await auditRows.count(),5);
      }
      await audit.evaluate(el => el.scrollIntoView({block:'center'}));
      if (mobile) await page.waitForTimeout(250);
      assert(await auditToggle.evaluate(el => el.getBoundingClientRect().top >= document.querySelector('.toolbar').getBoundingClientRect().bottom),'sticky toolbar covered audit header');
      if (artifacts) {
        await fs.mkdir(artifacts,{recursive:true});
        await page.screenshot({path:path.join(artifacts,(scoped ? 'studio' : 'workflow')+'-audit-'+viewport.width+'.png'),animations:'disabled'});
      }
      await page.evaluate(() => {window.failAudit = true;});
      await auditRefresh.click();
      await audit.getByText('读取失败，请刷新审计。',{exact:true}).waitFor();
      assert.equal(await auditRows.count(),0);
      await page.evaluate(() => {window.failAudit = false;});
      await auditRefresh.click();
      await auditRows.first().waitFor();
      await page.evaluate(() => {window.holdAudit = true;});
      await auditRefresh.click();
      await page.locator('.workflow-audit[aria-busy=true]').waitFor();
    };
    const toggle = metrics.locator('summary');
    const versions = metrics.getByLabel('统计版本');
    const stats = metrics.locator('.workflow-metric-row');
    const hold = async () => {
      await page.evaluate(() => {window.holdMetric = true;});
      await metrics.getByRole('button',{name:'刷新统计'}).click();
      await page.locator('.workflow-metrics[aria-busy=true]').waitFor();
    };
    const show = async label => {
      if (mobile) await toggle.tap();
      else await toggle.press('Enter');
      await stats.getByText('HTTP',{exact:true}).waitFor();
      assert.equal(await versions.inputValue(),'3');
      assert.equal(await stats.count(),1);
      const subject = metrics.getByLabel('统计对象');
      assert.equal(await subject.inputValue(),'graph.' + caller.id);
      if (await subject.isEnabled()) {
        await subject.selectOption('set_variable');
        assert.equal(await versions.inputValue(),'0');
        assert.equal(await stats.count(),1);
        await subject.selectOption('graph.' + caller.id);
      } else assert.equal(await subject.locator('option').count(),1);
      await versions.selectOption('2');
      assert.equal(await stats.count(),2);
      const http = stats.filter({hasText:'HTTP'});
      for (const value of ['执行 2','失败 1','失败原因 · 脚本 1','未运行 · 重复 1','P50','P95','P99','排队 P95']) {
        assert.equal(await http.getByText(value,{exact:true}).count(),1,'missing '+value);
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), viewport.width);
      assert(await metrics.evaluate(el => el.scrollWidth<=el.clientWidth+1));
      if (artifacts) {
        await fs.mkdir(artifacts,{recursive:true});
        await metrics.evaluate(el => el.scrollIntoView({block:'center'}));
        if (mobile) await page.waitForTimeout(250);
        await page.screenshot({path:path.join(artifacts,label+'-'+viewport.width+'.png'),animations:'disabled'});
      }
      await metrics.getByRole('button',{name:'刷新统计'}).click();
      await page.locator('.workflow-metrics[aria-busy=true]').waitFor({state:'hidden'});
      assert.equal(await versions.inputValue(),'2','refresh changed selected revision');
    };
    await open('#workflow');
    const connections = page.locator('.workflow-connections');
    const connectionToggle = connections.locator(':scope > summary');
    await connectionToggle.click();
    await connections.getByText(/网关当前未配置外部连接/).waitFor();
    assert(await connections.getByLabel('筛选连接类型').isDisabled());
    await connectionToggle.click();
    await view('调试');
    await toggle.waitFor();
    assert.equal(await page.evaluate(() => window.auditReads),0);
    await showAudit(false);
    await auditToggle.click();
    await page.waitForFunction(() => window.auditAborts===1);
    await page.evaluate(() => {window.holdAudit = false;});
    assert.equal(await auditRows.count(),0);
    assert.equal(await page.evaluate(() => window.metricReads),0);
    await show('workflow-metrics');
    await hold();
    await toggle.click();
    await page.waitForFunction(() => window.metricAborts===1);
    await page.evaluate(() => {window.holdMetric = false;});
    await open('#script-studio');
    await view('调试');
    await page.locator('.studio-scope').getByText('工作流动作 · 更新变量',{exact:true}).waitFor();
    await view('历史');
    await page.locator('.studio-evidence > summary').click();
    await toggle.waitFor();
    assert.equal(await page.evaluate(() => window.auditReads),4);
    await showAudit(true);
    assert.equal(await page.evaluate(() => window.metricReads),3);
    await show('studio-metrics');
    assert(await metrics.getByLabel('统计对象').isDisabled());
    await hold();
    await page.locator('.script-studio').getByRole('button',{name:'重新读取',exact:true}).click();
    await page.waitForFunction(() => window.metricAborts===2 && window.auditAborts===2);
    await view('历史');
    const openPending = async () => {
      await page.locator('.studio-evidence > summary').click();
      await auditToggle.click();
      await toggle.click();
      await page.locator('.workflow-audit[aria-busy=true]').waitFor();
      await page.locator('.workflow-metrics[aria-busy=true]').waitFor();
    };
    await openPending();
    await page.locator('.studio-evidence > summary').click();
    await page.waitForFunction(() => window.metricAborts===3 && window.auditAborts===3);
    await openPending();
    await open('#workflow');
    await page.waitForFunction(() => window.metricAborts===4 && window.auditAborts===4);
    assert.equal(await page.evaluate(() => window.metricReads),8);
    assert.equal(await page.evaluate(() => window.auditReads),10);
    assert.deepEqual(errors,[]);
    console.log('Workflow metrics and operator audit passed',viewport.width,'px, role and result filters, redaction, pagination, two revisions and origins, retry and cancellation,',Date.now()-started,'ms');
  } finally {
    await page?.close();
    await stop(instance?.child);
    await fs.rm(folder,{recursive:true,force:true});
  }
}

async function main() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(),'sb-workflow-ui-'));
  let gateway, browser, camera;
  const deliveries = [];
  const receiver = http.createServer(async (request,response) => {
    const chunks = [];
    for await (const part of request) chunks.push(part);
    deliveries.push({id:request.headers['x-streambridge-event-id'],body:JSON.parse(Buffer.concat(chunks))});
    response.writeHead(204).end();
  });
  try {
    if (process.env.STREAMBRIDGE_TEST_WORKFLOW_CONNECTIONS_ONLY === '1') {
      browser = await chromium.launch({headless:true,...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844},{width:320,height:740}]) {
        await verifyWorkflowConnections(browser,root,viewport);
      }
      return;
    }
    if (process.env.STREAMBRIDGE_TEST_WORKFLOW_METRICS_ONLY === '1') {
      browser = await chromium.launch({headless:true,...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844},{width:320,height:740}]) {
        await verifyWorkflowMetrics(browser,root,viewport);
      }
      return;
    }
    if (process.env.STREAMBRIDGE_TEST_SHARED_ACTIONS_ONLY === '1') {
      browser = await chromium.launch({headless:true,...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844},{width:320,height:740}]) {
        await verifySharedActions(browser,root,viewport);
      }
      return;
    }
    if (process.env.STREAMBRIDGE_TEST_ADAPTERS_ONLY === '1') {
      browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844},{width:320,height:740}]) {
        await verifyAdapterPanel(browser,root,viewport);
      }
      return;
    }
    if (process.env.STREAMBRIDGE_TEST_WORKFLOW_HISTORY_ONLY === '1') {
      browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
        await verifyWorkflowHistoryRestart(browser,root,viewport);
      }
      return;
    }
    if (process.env.STREAMBRIDGE_TEST_INLINE_WORKFLOW_ONLY === '1') {
      browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
      for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
        await verifyInlineWorkflowDeployment(browser,root,viewport);
      }
      return;
    }
    await verifyRestart(root);
    for (const kind of ['interval','calendar_interval','calendar']) await verifyScheduleRestart(root,kind);
    camera = await launchCamera();
    gateway = await launch(root,false,true,undefined,false,{camera:camera.address});
    browser = await chromium.launch({headless:true, ...(browserPath ? {executablePath:browserPath} : {})});
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await verifyAdapterPanel(browser,root,viewport);
      await verifyWorkflowConnections(browser,root,viewport);
      await verifySharedActions(browser,root,viewport);
      await verifyWorkflowMetrics(browser,root,viewport);
      await verifyWorkflowHistoryRestart(browser,root,viewport);
      await exercise(browser,gateway.url,gateway.code,viewport);
      await exerciseSet(browser,gateway.url,gateway.code,viewport);
      await verifyWorkflowDeployment(browser,root,viewport);
      await verifyInlineWorkflowDeployment(browser,root,viewport);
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
    gateway = await launch(root, false, false, 'http://127.0.0.1:'+receiver.address().port+'/events',false,{camera:camera.address});
    await verifyIntegrationSettings(browser, gateway, {width:390,height:844}, 'restart');
    for (const viewport of [{width:1366,height:900},{width:390,height:844}]) {
      await verifyWebhookWorkflow(browser, gateway, viewport, deliveries);
    }
  } finally {
    receiver.close();
    await browser?.close();
    await stop(gateway?.child);
    await stop(camera?.child);
    await fs.rm(root,{recursive:true,force:true});
  }
}
main().catch(error => { console.error(error.message); process.exitCode = 1; });
