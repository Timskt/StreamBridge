'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const {acceptAction, checkControlGeometry} = require('./browser-controls.cjs');
delete process.env.DEBUG;
delete process.env.PWDEBUG;
const {chromium} = require('playwright');

const edition = process.env.STREAMBRIDGE_TEST_EDITION;
const standard = edition === 'standard';
const code = process.env.STREAMBRIDGE_TEST_CODE;
const viewer = process.env.STREAMBRIDGE_TEST_READONLY;
const url = process.env.STREAMBRIDGE_TEST_URL;
const out = process.env.STREAMBRIDGE_TEST_ARTIFACTS;
const reference = name => '$' + '{SB_MATRIX_' + name + '}';

async function exercise(browser, width) {
  const mobile = width < 640;
  const page = await browser.newPage({viewport:{width, height:850}, isMobile:mobile, hasTouch:mobile, serviceWorkers:'block'});
  page.setDefaultTimeout(7000);
  const errors = [];
  page.on('pageerror', error => errors.push(error.name));
  const workspace = page.locator('#page');
  const field = (key, scope = workspace) => scope.locator('[data-field=' + key + ']');
  const button = (name, scope = workspace) => scope.getByRole('button', {name, exact:true});
  const toggle = name => workspace.getByRole('switch', {name, exact:true});
  const tab = name => workspace.locator('.tabs').getByRole('button', {name:new RegExp('^' + name)}).click();
  const check = async (values, scope = workspace) => {
    for (const [key, value] of Object.entries(values)) {
      assert.equal(await field(key, scope).inputValue(), String(value), key + ' value');
    }
  };
  const masked = async (keys, scope = workspace) => {
    for (const key of keys) {
      const node = field(key, scope);
      assert(await node.evaluate(input => input.type === 'password' && input.placeholder.includes('留空保留') && input.value === ''), key + ' masking');
    }
  };
  async function login(token) {
    await page.goto(url);
    await page.locator('#code').fill(token);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
  }
  async function open(name) {
    if (!await page.locator('#' + name).isVisible()) await page.locator('#nav-toggle').click();
    await page.locator('#' + name).click();
  }
  async function screenshot(name, node) {
    await node.evaluate(el => el.scrollIntoView({block:'center'}));
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), name + ' overflow');
    assert.deepEqual(errors,[]);
    await page.screenshot({path:path.join(out,[edition, name, width].join('-') + '.png'), animations:'disabled'});
  }
  async function action(name) {
    if (!await page.locator('#' + name).isVisible()) await page.locator('#more-toggle').click();
    const result = page.waitForResponse(r => new URL(r.url()).pathname === '/api/' + name);
    await page.locator('#' + name).click();
    const response = await result;
    assert.equal(response.status(), 200, name);
    const json = await response.json();
    assert(!/hidden-|resolved-/.test(JSON.stringify(json)), name + ' disclosed fixture values');
    await page.locator('#workspace:not([inert])').waitFor();
    return json;
  }
  try {
    await login(code);
    await check({id:'gate', url:reference('SOURCE'), rtsp_transport:'tcp', rtsp_listen_ip:'127.0.0.1', keyframe_request:'pli',
      min_seconds:5, max_seconds:47, read_timeout_seconds:14, primary_probe_seconds:23, idle_timeout_seconds:17,
      queue_size:123, queue_max_kib:8192, max_sessions:9, ps_mux_rate_kbps:72000, seconds:43, max_mib:13, max_frames:410});
    await masked(['backup_url']);
    assert(await toggle('按需拉流').isChecked());
    assert(await toggle('启用内存历史索引').isChecked());
    assert(await toggle('启用此视频源').isChecked());
    await checkControlGeometry(page);
    const initial = await action('preview');
    assert.deepEqual(initial.changes,[]);
    assert(!initial.restart && !initial.requires_standard);
    await field('queue_max_ms').fill(String(width));
    await tab('GB28181');
    await check({id:'east', server:'127.0.0.1:5062', server_id:'platform', domain:'local', device_id:'cam', channel_id:'video',
      media_ips:'127.0.0.2\n127.0.0.3', name:'东门', username:reference('USER'), registration_id:'edge', register_expires_seconds:7200,
      keepalive_seconds:33, stream_mode:'main', time_zone:'Asia/Shanghai', start:'23:15', end:'02:45'});
    assert.deepEqual(await workspace.locator('.weekday-option input:checked').evaluateAll(list => list.map(item => item.value)),['wed','fri']);
    assert.equal(await page.getByLabel('额外生效日期 1').inputValue(),'2028-02-29');
    assert.equal(await page.getByLabel('停用日期 1').inputValue(),'2028-03-01');
    await masked(['password']);
    assert(!await toggle('默认允许点播').isChecked());
    assert(await toggle('启用此平台').isChecked());
    assert(await toggle('按时段注册').isChecked());
    assert.equal(await field('filter').count(),Number(standard));
    if (standard) assert(await toggle('细节').isChecked());
    await field('username').fill(''); // leave an existing reference in place
    await tab('RTSP');
    await check({path:'/gate'});
    await masked(['username','password']);
    assert.equal(await field('id').count(),0);
    await page.getByLabel('选择 RTSP 输出').selectOption({index:1});
    await masked(['publish_url','username','password']);
    assert(!await toggle('启用此 RTSP 输出').isChecked());
    assert.equal(await field('filter').count(),Number(standard));
    await field('id').fill('..');
    assert(!await field('id').evaluate(input => input.checkValidity()));
    await field('id').fill('publish-' + width);
    await screenshot('rtsp',field('id'));
    if (standard) {
      for (const protocol of ['SRT','WHIP']) {
        await tab(protocol);
        await check({id:'relay', filter:'mask'});
        await masked(['url']);
        assert(!await toggle('启用此 ' + protocol + ' 输出').isChecked());
        assert.equal(await button('移除 URL').count(),0);
        await button('删除输出').click();
        await page.getByRole('dialog',{name:'删除 ' + protocol + ' 输出'}).waitFor();
        await page.keyboard.press('Escape');
        await check({id:'relay'});
      }
      await tab('虚拟通道');
      const target = page.locator('.virtual-target');
      await check({username:reference('USER'), id:'close'},target);
      await field('name',target).fill('细节 ' + width);
      await field('media_ips',target).fill('127.0.0.5，127.0.0.6');
      await field('stream_mode',target).selectOption('auto');
      await field('username',target).fill('');
      assert(await field('username',target).evaluate(el => el.checkValidity()));
      if (mobile) assert((await field('media_ips',target).boundingBox()).width >= width - 80);
      await screenshot('virtual-gb',field('media_ips',target));
    } else {
      assert.equal(await workspace.locator('.tabs').getByText(/SRT|WHIP|虚拟通道|ONVIF/).count(),0);
    }
    await open('branding');
    await check({name:'巡检室', accent:'#116960', density:'compact', theme:'light', login_title:'设备登录', login_name:'现场值班',login_description:'请输入登录码'});
    assert.equal(await page.locator('.branding-logo-picker').count(),standard ? 2 : 0);
    await open('network');
    await check({listen_address:'127.0.0.1:5068', advertised_ip:'127.0.0.2', rtp_listen_ip:'127.0.0.3', rtp_port_min:41000,
      rtp_port_max:41009, rtsp_listen:'127.0.0.1:8556', memory_limit_mib:128, max_procs:2, log_level:'warn'});
    const extras = page.locator('.webhook-extra');
    await check({id:'standby',timeout_seconds:6,queue_size:31,max_retries:1}, extras);
    await masked(['endpoint','secret'],extras);
    const primary = page.locator('.settings-messages > .settings-panels > .panel').filter({has:page.getByRole('heading',{name:'Webhook 告警'})});
    const hookID = field('id',primary).first();
    assert(await hookID.evaluate(el => el.required));
    assert.equal(await toggle('接收工作流通知').count(),standard ? 2 : 0);
    assert(await toggle('暂停 Webhook 接收方').first().isChecked());
    await hookID.fill('_bad');
    assert(!await hookID.evaluate(el => el.checkValidity()));
    await hookID.fill('ops-' + width);
    await screenshot('webhook',hookID);
    if (standard) {
      await check({filter_max_workers:3, filter_cpu_limit_percent:73});
      const client = page.locator('.mqtt-client');
      await masked(['broker'],client);
      if (width === 390) {
        await button('移除账号和密码',client).click();
        assert.equal(await field('password',client).getAttribute('placeholder'),'保存时移除');
      }
    } else {
      for (const key of ['broker','filter_max_workers','filter_cpu_limit_percent']) assert.equal(await field(key).count(),0);
    }
    await action('validate');
    const preview = await action('preview');
    assert(preview.restart);
    const allowed = ['sources[0].queue_max_ms','sources[0].rtsp_outputs[1].id','webhook.id'];
    if (standard) {
      allowed.push('sources[0].virtual_channels[0].targets[0].name');
      if (!mobile) for (const key of ['media_ips[0]','media_ips[1]','stream_mode']) allowed.push('sources[0].virtual_channels[0].targets[0].' + key);
      if (width === 390) allowed.push('mqtt_clients[0].username','mqtt_clients[0].password');
    }
    assert.deepEqual(preview.changes.map(change => change.path).sort(),allowed.sort());
    await action('save');
    await page.locator('#edit-state').filter({hasText:'已保存'}).waitFor();
    await login(code);
    await check({queue_max_ms:width});
    await tab('RTSP');
    await page.getByLabel('选择 RTSP 输出').selectOption({index:1});
    await check({id:'publish-' + width});
    await masked(['publish_url','username','password']);
    if (standard) {
      await tab('虚拟通道');
      await check({name:'细节 ' + width,media_ips:'127.0.0.5\n127.0.0.6',stream_mode:'auto',username:reference('USER')},page.locator('.virtual-target'));
      await tab('SRT');
      await button('删除输出').click();
      await acceptAction(page,'删除 SRT 输出');
      await button('新增 SRT 发布').waitFor();
      if (width === 320) {
        const saved = await action('save');
        assert(!saved.config.sources[0].srt_outputs?.length);
        assert.equal(saved.config.sources[0].whip_outputs[0].filter,'mask');
      }
    }
    await open('network');
    assert.equal(await hookID.inputValue(),'ops-' + width);
    if (standard) {
      const add = button('新增 MQTT 客户端');
      for (let i=1; i<8; i++) await add.click();
      assert(await add.isDisabled());
    }
    const addHook = button('新增 Webhook 接收方');
    for (let i=1; i<7; i++) await addHook.click();
    assert(await addHook.isDisabled());
    await button('删除接收地址').click();
    assert(await addHook.isEnabled());
    const endpoint = field('endpoint',primary).first();
    await endpoint.fill(reference('ENDPOINT'));
    assert(await addHook.isDisabled());
    assert.deepEqual(errors,[]);
  } finally {
    await page.close();
  }
}

async function offlineEditionNotice(browser) {
  const page = await browser.newPage({viewport:{width:390,height:850}, isMobile:true, hasTouch:true});
  page.setDefaultTimeout(6000);
  try {
    await page.goto(url);
    await page.locator('#code').fill(code);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace').waitFor();
    const template = ['sources:', '  - id: cross-edition', '    url: ' + reference('SOURCE'),
      '    srt_outputs:', '      - id: relay', '        url: ' + reference('RELAY'), ''].join('\n');
    await page.locator('#template-file').setInputFiles({name:'cross.yaml', mimeType:'application/yaml',buffer:Buffer.from(template)});
    await page.locator('#bundle-summary').filter({hasText:'Standard 专属功能'}).waitFor();
    await page.locator('#bundle-save').click();
    await page.locator('#edit-state').filter({hasText:'运行需 Standard'}).waitFor();
    await page.locator('#notice').filter({hasText:'Standard 专属功能'}).waitFor();
    assert.equal(await page.locator('.tabs').getByText(/SRT/).count(),0);
    await page.screenshot({path:path.join(out,'lite-web-offline-390.png'),animations:'disabled'});
    await page.locator('[data-field=queue_size]').fill('32');
    await page.locator('#save').click();
    await page.locator('#notice').filter({hasText:'已保存。'}).waitFor();
    await page.locator('#more-toggle').click();
    await page.locator('#trial').click();
    await page.locator('#notice.error').filter({hasText:'Standard 专属功能'}).waitFor();
    await page.locator('#nav-toggle').click();
    await page.locator('#history').click();
    await page.locator('.history-entry summary').first().filter({hasText:'运行需 Standard'}).waitFor();
  } finally {
    await page.close();
  }
}

async function main() {
  assert(url && new URL(url).hostname === '127.0.0.1' && code && viewer && out, 'local fixture required');
  const browser = await chromium.launch({executablePath:process.env.STREAMBRIDGE_TEST_BROWSER || undefined});
  try {
    for (const width of [1366,390,320]) await exercise(browser,width);
    const page = await browser.newPage({serviceWorkers:'block'});
    await page.goto(url);
    await page.locator('#code').fill(viewer);
    await page.locator('#signin button[type=submit]').click();
    await page.locator('#workspace.viewer').waitFor({timeout:6000});
    for (const key of ['network','branding','sources','save','more-toggle']) assert(await page.locator('#'+key).isHidden());
    await page.close();
    if (!standard) await offlineEditionNotice(browser);
  } finally {
    await browser.close();
  }
}

main().catch(error => {
  console.error(error.stack.replaceAll(code,'[redacted]').replaceAll(viewer,'[redacted]'));
  process.exitCode=1;
});
