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
  const studioView = async name => {
    if (!mobile) return;
    const target = studio.locator('.automation-views').getByRole('button',{name,exact:true});
    await target.click();
    assert.equal(await target.getAttribute('aria-current'),'step');
    const region = '#' + await target.getAttribute('aria-controls');
    assert.equal(await page.locator(region).isVisible(),true);
  };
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
    await page.screenshot({path:path.join(root,label+'-'+viewport.width+'.png'),animations:'disabled',fullPage: !await page.locator('dialog[open]').count()});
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
    phase = '编辑和调试滚动';
    const editPane = studio.locator('.studio-code');
    const debugPane = studio.locator('.studio-debug');
    const library = studio.locator('.studio-library');
    const codeHelp = editPane.locator('.workflow-language summary');
    await codeHelp.click();
    if (mobile) {
      assert(await editPane.evaluate(el => el.scrollHeight <= el.clientHeight + 1));
      assert.ok(!await debugPane.isVisible());
      await studioView('调试');
      assert(await debugPane.evaluate(el => el.scrollHeight <= el.clientHeight + 1));
      await studioView('编辑');
    } else {
      const [left,center,right] = await Promise.all([library,editPane,debugPane].map(el => el.boundingBox()));
      assert.ok(left.x + left.width < center.x && center.x + center.width < right.x);
      assert.ok(left.y === center.y && center.y === right.y);
      await editPane.evaluate(el => { el.scrollTop = 0; el.scrollIntoView({block:'center'}); });
      const previous = await page.evaluate(() => window.scrollY);
      await editPane.press('End');
      await page.waitForFunction(() => {
        const el = document.querySelector('.studio-code');
        return el.scrollTop > 0 && Math.abs(el.scrollTop + el.clientHeight - el.scrollHeight) <= 1;
      });
      const box = await editPane.boundingBox();
      await page.mouse.move(box.x+box.width-12, Math.min(box.y+box.height-22,viewport.height-24));
      await page.mouse.wheel(0,320);
      assert.equal(await debugPane.evaluate(el => el.scrollTop),0);
      assert.equal(await page.evaluate(() => window.scrollY),previous);
      await capture('studio-editor-scroll');
      await page.setViewportSize({...viewport,height:620});
      assert(await editPane.evaluate(el => el.scrollHeight <= el.clientHeight + 1));
      await page.setViewportSize(viewport);
    }
    await codeHelp.click();

    phase = '脚本行号、换行、滚动和手机跨视图选区';
    const long = '# '+ '测量值'.repeat(24) + '\n\n' + '# wrapped output\n'.repeat(17) + original;
    await input.fill(long);
    const selected = long.indexOf('temperature =');
    await input.evaluate((el,start) => {
      el.setSelectionRange(start,start+11);
      el.scrollTop = el.scrollHeight;
    },selected);
    await editPane.getByText('行 20 · 列 1',{exact:true}).waitFor();
    assert.equal(await editPane.locator('.workflow-code-line').count(),22);
    await page.waitForFunction(() => {
      const input = document.querySelector('.studio-code textarea');
      const syntax = input.previousElementSibling;
      return input.scrollTop > 0 && Math.abs(input.scrollTop - syntax.scrollTop) <= 1;
    });
    await capture('studio-lines');
    await studioView('调试');
    await studioView('编辑');
    assert.equal(await input.evaluate(el => el.value.slice(el.selectionStart,el.selectionEnd)),'temperature');
    await studioView('脚本库');
    const download = page.waitForEvent('download');
    await button('导出正文').click();
    assert.equal(await fs.readFile(await (await download).path(),'utf8'),long);
    const textFile = studio.getByLabel('脚本文本文件');
    const choose = buffer => textFile.setInputFiles({name:'fixture.txt',mimeType:'text/plain',buffer});
    await choose(Buffer.alloc(2049));
    await notice.getByText(/最多 2048/).waitFor();
    await choose(Buffer.from([255,254,255]));
    await notice.getByText(/UTF-8/).waitFor();
    assert.equal(await input.inputValue(),long);
    await choose(Buffer.from('label = "导入稿"'));
    await acceptAction(page,'导入脚本');
    await input.waitFor();
    assert.equal(await input.inputValue(),'label = "导入稿"');
    assert.equal((await (await response(graphs)).json()).current.revision,0);

    phase = '补全、四个模板和隔离调试';
    await input.fill('label = ex');
    await input.press('Control+Space');
    await input.press('ArrowDown');
    assert.match(await page.evaluate(() => document.activeElement.textContent),/exists/);
    await page.keyboard.press('Enter');
    assert.equal(await input.inputValue(),'label = exists("/value")');
    for (const [template, expected] of [['quality','42'],['detection','人员'],['conversion','2.68 kW'],['temperature','高温 31.3 °C']]) {
      await studioView('编辑');
      await studio.getByLabel('calculate 脚本模板').selectOption(template);
      await button('载入模板和样本').click();
      await acceptAction(page,'载入模板');
      await studioView('调试');
      await button('单步调试').click();
      await studio.locator('.workflow-script-output').getByText(expected,{exact:false}).waitFor();
      if (template === 'quality') {
        const at = studio.getByLabel('模拟时间（UTC）');
        await studio.getByLabel('样本事件 JSON').fill('{"at":1704067200,"reading":42}');
        for (const [instant, value] of [['00:00:59','42'],['00:01','数据已过期']]) {
          await at.fill('2024-01-01T' + instant);
          await button('单步调试').click();
          await studio.locator('.workflow-script-output').getByText(value,{exact:false}).waitFor();
        }
        await studio.getByText('模拟时间 · 2024-01-01 00:01:00 UTC',{exact:true}).waitFor();
        await capture('studio-simulation-clock');
        await button('使用当前时间').click();
      }
    }
    assert.equal(await input.inputValue(),original);
    await button('全图模拟').click();
    await notice.getByText('全图模拟通过',{exact:false}).waitFor();
    assert.equal((await variable()).status(),404);
    await capture('studio-simulated');

    phase = '脚本错误定位、导航草稿与发布';
    await studioView('编辑');
    await input.fill('temperature = read("/temperature")\nlabel = forbidden(1)');
    await studioView('调试');
    await button('单步调试').click();
    await button('定位第 2 行').click();
    assert.equal(await input.evaluate(el => el.value.slice(el.selectionStart,el.selectionEnd)),'label = forbidden(1)');
    await open('#status');
    await open('#script-studio');
    assert.match(await input.inputValue(),/forbidden/);
    assert.equal(await input.evaluate(el => el.value.slice(el.selectionStart,el.selectionEnd)),'label = forbidden(1)');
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
    await studioView('历史');
    await studio.locator('.studio-evidence > summary').click();
    const history = studio.locator('.studio-evidence-body details').filter({hasText:'hot-1'});
    await history.locator('summary').click();
    await history.getByRole('button',{name:'隔离回放'}).click();
    await history.getByText('回放校验通过 · 版本 '+enabled.revision,{exact:true}).waitFor();
    assert.equal((await (await variable()).json()).variable.revision,warm.revision);
    await button('刷新执行记录').click();
    assert.equal(await history.evaluate(el => el.open),true);
    await history.getByText('回放校验通过 · 版本 '+enabled.revision,{exact:true}).waitFor();
    await capture('studio-replay');
    await studio.locator('summary').filter({hasText:'工作流版本历史'}).click();
    phase = '只读版本对比、只载入单脚本及整组恢复';
    const beforeDiff = (await (await response(graphs)).json()).current;
    await button('对比版本 '+enabled.revision).click();
    const diff = studio.locator('.studio-comparison');
    await diff.waitFor();
    assert.equal(await diff.locator('.studio-old pre').textContent(),'hot = temperature >= 30');
    assert.equal(await diff.locator('.studio-new pre').textContent(),'hot = temperature >= 35');
    assert.match(await diff.locator('.studio-old strong').textContent(),/第 2 行/);
    await capture('studio-diff');
    await button('只载入此脚本到草稿').click();
    await page.locator('dialog.action-dialog[open]').waitFor();
    await page.keyboard.press('Escape');
    assert.match(await input.inputValue(),/>= 35/);
    await button('只载入此脚本到草稿').click();
    await acceptAction(page,'载入版本 '+enabled.revision+' 的脚本');
    await input.waitFor();
    assert.equal(await input.inputValue(),original);
    assert.deepEqual((await (await response(graphs)).json()).current,beforeDiff);
    await studioView('历史');
    await button('对比版本 '+enabled.revision).click();
    await diff.getByText('脚本内容一致。').waitFor();
    await studioView('编辑');
    await input.fill(original + '\n# 恢复前的草稿');
    await studioView('历史');
    await button('恢复版本 '+enabled.revision).click();
    const plan = page.locator('dialog.action-dialog[open]');
    await plan.locator('[data-change=updated] dd').filter({hasText:'temp-studio'}).waitFor();
    await plan.locator('[data-effect=paused] dd').filter({hasText:/^无$/}).waitFor();
    await capture('studio-restore-preview');
    await page.keyboard.press('Escape');
    await plan.waitFor({state:'detached'});
    assert.equal(await input.inputValue(),original + '\n# 恢复前的草稿');
    assert.deepEqual((await (await response(graphs)).json()).current,beforeDiff);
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

    phase = '变量静态读写引用与节点定位';
    await open('#variables');
    await page.getByLabel('命名空间',{exact:true}).selectOption('business');
    const variableViews = page.getByRole('navigation',{name:'变量中心视图'});
    const references = page.locator('.variables-reference-links');
    await page.getByRole('button',{name:'display.temperature',exact:true}).click();
    if (mobile) await variableViews.getByRole('button',{name:'历史',exact:true}).tap();
    await references.getByRole('button',{name:/^写入 工作流 · .*\/ step-3$/}).waitFor();
    if (mobile) await variableViews.getByRole('button',{name:'列表',exact:true}).tap();
    await page.getByRole('button',{name:'temperature.high',exact:true}).click();
    if (mobile) await variableViews.getByRole('button',{name:'历史',exact:true}).tap();
    const referenceLink = references.getByRole('button',{name:/^读写 工作流 · .*\/ step-1$/});
    await referenceLink.waitFor();
    await references.evaluate(el => el.scrollIntoView({block:'center'}));
    await capture('studio-variable-reference');
    await referenceLink.click();
    await upper.waitFor();
    assert.equal(await map.getByLabel('已保存的工作流',{exact:true}).inputValue(),'temp-hysteresis');
    assert.equal(await upper.inputValue(),'3e1');

    phase = '引用已保存脚本、模拟、发布和定位来源';
    await act('新建工作流');
    await map.getByLabel('工作流 ID',{exact:true}).fill('calculate-display');
    await view('属性');
    await map.getByLabel('step-1 类型',{exact:true}).selectOption('script_ref');
    const provider = map.getByLabel('step-1 脚本来源工作流',{exact:true});
    const script = map.getByLabel('step-1 来源脚本步骤',{exact:true});
    await provider.selectOption('temp-studio');
    assert.equal(await script.inputValue(),'calculate');
    await capture('workflow-reference');
    await map.getByRole('button',{name:'step-1 单步调试',exact:true}).click();
    assert.deepEqual(JSON.parse(await map.locator('.workflow-script-output').textContent()),{label:'reloaded'});
    await act('模拟执行');
    await record.getByText('样本事件通过。').waitFor();
    const output = record.locator('.workflow-sample-step summary').getByText('投影后的事件',{exact:true});
    await output.click();
    assert.deepEqual(JSON.parse(await record.locator('.workflow-script-output').textContent()),{label:'reloaded'});
    await act('保存工作流');
    await record.getByText(/工作流已保存/).waitFor();
    const published = (await (await response(graphs)).json()).current;
    const consumer = published.graphs.find(graph => graph.id === 'calculate-display');
    assert.deepEqual(consumer.nodes[0].script_ref,{workflow:'temp-studio',node:'calculate'});
    assert.equal(consumer.nodes[0].script,undefined);
    await act('启用');
    await map.getByRole('button',{name:'暂停',exact:true}).waitFor();
    const called = await response('/api/workflow/input',{event_id:'reference-live',node_id:'graph.calculate-display'});
    assert.equal(called.status(),200);
    assert.deepEqual((await called.json()).execution.trace.map(({id,action,outcome}) => ({id,action,outcome})),[
      {id:'step-1',action:'script',outcome:'completed'}
    ]);
    assert.equal((await variable()).status(),404,'the referenced workflow’s writer must stay idle');
    const downloaded = page.waitForEvent('download');
    await act('导出 YAML');
    const file = await fs.readFile(await (await downloaded).path(),'utf8');
    assert.match(file,/^[ \t]*"?script_ref"?:/m);
    assert.doesNotMatch(file,/reloaded/);
    await view('属性');
    assert.equal(await provider.inputValue(),'temp-studio');
    await act('查看来源脚本');
    await map.getByLabel('calculate 脚本',{exact:true}).waitFor();
    assert.equal(await map.getByLabel('calculate 脚本',{exact:true}).inputValue(),'label = "reloaded"');
    await map.getByLabel('工作流 YAML 文件',{exact:true}).setInputFiles({name:'caller.yaml',mimeType:'application/yaml',buffer:Buffer.from(file.replace('temp-studio','missing-library'))});
    await record.getByText(/未找到引用的已保存内联脚本/).waitFor();
    await map.getByLabel('工作流 YAML 文件',{exact:true}).setInputFiles({name:'caller.yaml',mimeType:'application/yaml',buffer:Buffer.from(file.replace('calculate-display','imported-display'))});
    await record.getByText(/已导入暂停的草稿/).waitFor();
    await view('属性');
    assert.equal(await provider.inputValue(),'temp-studio');
    await act('保存工作流');
    await record.getByText(/工作流已保存/).waitFor();

    phase = '跨工作流复制禁止脚本自引用';
    const picker = map.getByLabel('已保存的工作流',{exact:true});
    await picker.selectOption('temp-studio');
    await view('画布');
    await act('复用已保存步骤');
    const reuse = page.getByRole('dialog',{name:'复用已保存步骤'});
    const sources = reuse.getByLabel('来源工作流');
    const eligible = await sources.locator('option').evaluateAll(options => options.map(option => option.value));
    assert(eligible.includes('temp-hysteresis'));
    for (const blocked of ['temp-studio','calculate-display','imported-display']) assert(!eligible.includes(blocked), blocked);
    await page.keyboard.press('Escape');
    await reuse.waitFor({state:'detached'});
    assert.equal(await picker.inputValue(),'temp-studio');

    phase = '锁定后清除脚本草稿';
    await open('#script-studio');
    await studio.getByLabel('选择脚本').selectOption({label:'温度看板 / calculate'});
    await input.fill('label = "已引用"');
    await button('发布修改').click();
    const warning = page.locator('dialog.action-dialog[open]');
    await warning.getByText(/calculate-display/).waitFor();
    await page.keyboard.press('Escape');
    const savedGraph = (await (await response(graphs)).json()).current.graphs.find(item => item.id === 'temp-studio');
    assert.equal(savedGraph.nodes[0].script,'label = "reloaded"');
    await studioView('脚本库');
    await capture('studio-library');
    await button('复制为新脚本').click();
    await acceptAction(page,'复制为新脚本');
    await studio.getByLabel('工作流 ID').waitFor();
    assert.equal(await studio.getByLabel('工作流 ID').inputValue(),'');
    assert.equal(await studio.getByLabel('输出方式').inputValue(),'');
    assert.equal(await input.inputValue(),'label = "已引用"');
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
