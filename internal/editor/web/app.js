"use strict";

const $ = id => document.getElementById(id);
const page = $('page');
const notice = $('notice');
let editCode = '';
let config, revision;
let screen = 'source';
let sourceIndex = 0;
let targetIndex = 0;
let tab = 'input';
let dirty = false;
let polling;
let statusRequest;

function element(tag, className = '', text = '') {
  const node = document.createElement(tag);
  node.className = className;
  node.textContent = text;
  return node;
}

function button(text, onClick, className = '') {
  const node = element('button', className, text);
  node.type = 'button';
  node.onclick = onClick;
  return node;
}

function row(...items) {
  const node = element('div', 'row');
  node.append(...items);
  return node;
}

function message(text, kind = 'success') {
  notice.className = kind;
  notice.textContent = text;
  notice.hidden = !text;
}

function changed() {
  dirty = true;
  $('reload').disabled = true;
  $('edit-state').textContent = '有未保存的更改';
  $('edit-state').classList.add('pending');
  message('');
}

function lock(reason = '') {
  stopPreview();
  stopPolling();
  editCode = '';
  config = revision = undefined;
  dirty = false;
  $('workspace').hidden = true;
  $('sources').replaceChildren();
  page.replaceChildren();
  message('');
  $('login').hidden = false;
  $('login-error').hidden = !reason;
  $('login-error').textContent = reason;
  $('code').value = '';
  $('code').focus();
}

async function request(path, signal) {
  const headers = {Authorization: `Bearer ${editCode}`};
  const options = {headers, cache: 'no-store', redirect: 'error', signal};
  if (!['config', 'status', 'diagnostics'].includes(path)) {
    headers['Content-Type'] = 'application/json';
    options.method = 'POST';
    options.body = JSON.stringify(path === 'reload' ? {revision} : {config, revision});
  }
  let response;
  try {
    response = await fetch('/api/' + path, options);
  } catch {
    throw new Error('无法连接本地编辑器，请检查 StreamBridge 是否仍在运行。');
  }
  if (!response.ok) {
    const result = await response.json().catch(() => ({}));
    const error = new Error(result.error || '请求失败，请重试。');
    error.status = response.status;
    throw error;
  }
  if (path === 'export' || path === 'diagnostics') return response.blob();
  return response.json().catch(() => { throw new Error('服务返回了无效数据，请重试。'); });
}

function newTarget(data = {}) {
  return {
    ...data,
    media_ips: data.media_ips || [],
    register_expires_seconds: data.register_expires_seconds || 3600,
    keepalive_seconds: data.keepalive_seconds || 60,
    stream_mode: data.stream_mode || 'auto'
  };
}

function onvifSettings(data = {}) {
  return {
    ...data,
    endpoint: data.endpoint || '',
    request_timeout_seconds: data.request_timeout_seconds || 5,
    move_watchdog_seconds: data.move_watchdog_seconds || 2,
    speed_scale: data.speed_scale || 0.5
  };
}

function newSource(data = {}) {
  return {
    ...data,
    rtsp_transport: data.rtsp_transport || 'auto',
    keyframe_request: data.keyframe_request || 'off',
    on_demand: data.on_demand || false,
    idle_timeout_seconds: data.idle_timeout_seconds || 10,
    read_timeout_seconds: data.read_timeout_seconds || 10,
    queue_size: data.queue_size || 64,
    queue_max_kib: data.queue_max_kib || 0,
    queue_max_ms: data.queue_max_ms || 0,
    max_sessions: data.max_sessions || 0,
    ps_mux_rate_kbps: data.ps_mux_rate_kbps || 0,
    reconnect: {min_seconds: data.reconnect?.min_seconds || 2, max_seconds: data.reconnect?.max_seconds || 30},
    onvif: data.onvif?.endpoint ? onvifSettings(data.onvif) : {},
    targets: (data.targets || []).map(newTarget)
  };
}

function loadConfig(data) {
  const sip = data.config.sip || {};
  config = {
    log_level: data.config.log_level || 'info',
    sip: {
      ...sip,
      listen_address: sip.listen_address || '0.0.0.0:5060',
      rtp_port_min: sip.rtp_port_min || 30000,
      rtp_port_max: sip.rtp_port_max || 30100
    },
    sources: (data.config.sources || []).map(newSource)
  };
  revision = data.revision;
  dirty = false;
  $('reload').disabled = false;
  $('edit-state').textContent = '已同步';
  $('edit-state').classList.remove('pending');
  $('login').hidden = true;
  $('workspace').hidden = false;
  render();
}

$('signin').onsubmit = async event => {
  event.preventDefault();
  editCode = $('code').value.trim();
  $('code').value = '';
  $('login-error').hidden = true;
  $('signin').inert = true;
  try {
    const [data, status] = await Promise.all([request('config'), request('status')]);
    $('reload').hidden = !status.running;
    sourceIndex = targetIndex = 0;
    screen = 'source';
    tab = 'input';
    loadConfig(data);
  } catch (error) {
    lock(error.status === 401 ? '编辑码无效，请重新粘贴终端中的编辑码。' : error.message);
  } finally {
    $('signin').inert = false;
    if (!config) $('code').focus();
  }
};

function download(blob, name = 'gateway.template.yaml') {
  const link = element('a');
  const url = URL.createObjectURL(blob);
  link.href = url;
  link.download = name;
  link.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

async function action(path) {
  if (path === 'validate' || path === 'save') {
    const invalid = page.querySelector('input:invalid');
    if (invalid) {
      invalid.reportValidity();
      return;
    }
    // The server treats a missing endpoint as a request to disable ONVIF.
    const incomplete = config.sources.findIndex(s => Object.hasOwn(s.onvif, 'endpoint') && !s.onvif.endpoint.trim());
    if (incomplete >= 0) {
      navigate('source', incomplete, 'onvif');
      message('请填写 ONVIF 设备服务地址，或关闭云台控制。', 'error');
      page.querySelector('input[type="text"]').focus();
      return;
    }
  }
  $('workspace').inert = true;
  stopPolling();
  message('正在处理…');
  try {
    const result = await request(path);
    if (path === 'export') {
      download(result);
      message('已导出脱敏 YAML 模板。');
    } else if (path === 'diagnostics') {
      download(result, 'streambridge-diagnostics.json');
      message('已下载最近的输入与输出采样记录。');
    } else if (path === 'reload') {
      message('已应用磁盘配置。可在运行状态中查看连接情况。');
    } else if (path === 'validate') {
      message('配置结构校验通过。启动网关时再解析环境变量并连接设备。');
    } else {
      if (path === 'config') {
        sourceIndex = targetIndex = 0;
        tab = 'input';
      }
      loadConfig(result);
      const saved = $('reload').hidden ? '已保存。可启动网关或由运行中的网关重新加载。' : '已保存。点击「应用配置」加载磁盘版本，修改全局网络设置需重启。';
      message(path === 'save' ? saved : '已重新加载磁盘配置。');
    }
  } catch (error) {
    if (error.status === 401) {
      lock('编辑码已失效，请重新登录。');
    } else if (error.status === 409) {
      message('磁盘配置已更改。重新加载会丢弃当前编辑。', 'error');
      notice.append(button('重新加载', () => {
        if (!dirty || confirm('丢弃未保存的更改并重新加载磁盘配置？')) action('config');
      }));
    } else {
      message(error.message, 'error');
    }
  } finally {
    $('workspace').inert = false;
    if (config && screen === 'status' && !polling) startPolling();
    if (config) notice.scrollIntoView({block: 'nearest'});
  }
}

for (const path of ['save', 'export', 'validate', 'reload']) $(path).onclick = () => action(path);
$('logout').onclick = () => {
  if (!dirty || confirm('锁定会丢弃未保存的更改，继续吗？')) lock();
};
window.addEventListener('beforeunload', event => {
  if (dirty) {
    event.preventDefault();
    event.returnValue = true;
  }
});
window.addEventListener('pagehide', () => lock());

function panel(title, description = '', control) {
  const section = element('section', 'panel');
  const heading = element('h2', '', title);
  section.append(control ? row(heading, control) : heading);
  if (description) section.append(element('p', 'description', description));
  const grid = element('div', 'grid');
  section.append(grid);
  page.append(section);
  return grid;
}

function field(data, key, label, options = {}) {
  const item = element('label', options.wide ? 'wide' : '');
  item.append(element('span', '', label));
  const node = element(options.choices ? 'select' : options.list ? 'textarea' : 'input');
  const hint = element('small');
  const value = data[key] ?? '';
  if (options.choices) {
    for (const [code, title] of Object.entries(options.choices)) node.add(new Option(title, code));
  } else if (options.secret) {
    node.type = 'password';
    if (data._stored?.includes(key)) node.placeholder = '已设置 · 留空保留';
  } else if (options.min !== undefined) {
    node.type = 'number';
    node.min = options.min;
    node.max = options.max;
    node.step = options.step || 1;
    node.required = true;
    node.onblur = () => {
      if (node.value === '') node.value = data[key];
    };
  } else if (options.list) {
    node.rows = 2;
  } else {
    node.type = 'text';
  }
  node.spellcheck = false;
  node.autocomplete = options.secret ? 'new-password' : 'off';
  if (!node.placeholder) node.placeholder = options.placeholder || '';
  node.value = options.list ? value.join('\n') : value;
  function updateHint() {
    const isVariable = options.secret && /^\$\{[a-zA-Z_][a-zA-Z0-9_]*\}$/.test(node.value);
    hint.textContent = isVariable ? `引用变量 ${node.value}` : (options.hint || '');
    hint.hidden = !hint.textContent;
  }
  updateHint();
  node.oninput = () => {
    if (options.list) data[key] = node.value.split(/[\s,，]+/).filter(Boolean);
    else if (node.type === 'number') {
      if (node.value !== '') data[key] = node.valueAsNumber;
    }
    else data[key] = node.value;
    changed();
    updateHint();
    if (options.rename) options.rename();
  };
  item.append(node, hint);
  return item;
}

function numberField(data, key, label, min, max, hint = '', step = 1) {
  return field(data, key, label, {min, max, hint, step});
}

function toggle(label, checked, onChange) {
  const control = element('label', 'switch');
  const input = element('input');
  input.type = 'checkbox';
  input.checked = checked;
  input.setAttribute('role', 'switch');
  input.onchange = () => {
    if (onChange(input.checked) === false) {
      input.checked = checked;
      return;
    }
    changed();
  };
  control.append(label, input);
  return control;
}

function credentials(grid, data, prefix) {
  grid.append(
    field(data, 'username', '用户名', {secret: true, placeholder: '${' + prefix + '_USERNAME}'}),
    field(data, 'password', '密码', {secret: true, placeholder: '${' + prefix + '_PASSWORD}'})
  );
}

const secretHint = '建议填写环境变量引用，例如 ${VAR}。已保存的敏感项留空保留原值，输入新值可替换。';

function renderNetwork() {
  page.append(element('h1', '', '网络与日志'));
  const sip = config.sip;
  panel('SIP 信令', '平台通过 UDP 连接本机。通配监听时需填写平台能访问的通告地址。').append(
    field(sip, 'listen_address', '监听地址', {placeholder: '127.0.0.1:5060'}),
    field(sip, 'advertised_ip', '通告 IPv4', {placeholder: '默认使用监听地址'})
  );
  panel('RTP 媒体', 'UDP 端口范围为 1024 至 65535，起始端口应小于或等于结束端口。').append(
    field(sip, 'rtp_listen_ip', '媒体监听 IPv4', {placeholder: '可选', wide: true}),
    numberField(sip, 'rtp_port_min', '起始端口', 1024, 65535),
    numberField(sip, 'rtp_port_max', '结束端口', 1024, 65535)
  );
  panel('运行日志').append(field(config, 'log_level', '日志级别', {
    choices: {debug: '调试 · debug', info: '信息 · info', warn: '警告 · warn', error: '错误 · error'}
  }));
}

function renderInput(source) {
  panel('视频输入', secretHint).append(
    field(source, 'id', '摄像机 ID', {placeholder: '如 camera-01', rename: () => {
      $('source-name').textContent = source.id || '新摄像机';
      renderSidebar();
    }}),
    field(source, 'rtsp_transport', 'RTSP 传输方式', {choices: {auto: '自动', tcp: 'TCP', udp: 'UDP'}}),
    field(source, 'url', 'RTSP / RTSPS 地址', {secret: true, placeholder: '${CAMERA_RTSP_URL}', wide: true}),
    field(source, 'keyframe_request', '主动请求关键帧', {wide: true, choices: {
      off: '关闭', auto: '自动 · 按摄像机声明选择', pli: 'RTCP PLI', fir: 'RTCP FIR'
    }, hint: '用于缩短首帧等待和丢包恢复时间。每路每秒最多一次，需摄像机支持。'})
  );
  const demand = toggle('按需拉流', source.on_demand, enabled => {
    source.on_demand = enabled;
    render();
  });
  const timing = panel('拉流与重连', source.on_demand ? '收到点播请求后开始拉流，最后一个会话结束后延时停止。' : '启动网关时拉流，断线后自动重连。', demand);
  timing.append(
    numberField(source.reconnect, 'min_seconds', '最短重连间隔（秒）', 1, 3600),
    numberField(source.reconnect, 'max_seconds', '最长重连间隔（秒）', 1, 3600),
    numberField(source, 'read_timeout_seconds', 'RTSP 读超时（秒）', 1, 3600)
  );
  if (source.on_demand) timing.append(numberField(source, 'idle_timeout_seconds', '空闲等待（秒）', 1, 3600));
  panel('队列与会话').append(
    numberField(source, 'queue_size', '每个会话的队列长度（帧）', 1, 1024, '范围 1 至 1024'),
    numberField(source, 'queue_max_kib', '每个队列的容量上限（KiB）', 0, 1048576, '填 0 不限制队列容量'),
    numberField(source, 'queue_max_ms', '队列时长上限（毫秒）', 0, 60000, '填 0 不限制队列时长'),
    numberField(source, 'max_sessions', '最大并发会话数', 0, 65535, '填 0 不限制会话数'),
    numberField(source, 'ps_mux_rate_kbps', 'PS 声明复用速率（kbit/s）', 0, 1677721, '填 0 使用兼容值。只写入 PS 头，实际码率由摄像机决定。')
  );
}

function renderOnvif(source) {
  const data = source.onvif;
  const enabled = Object.hasOwn(data, 'endpoint');
  const control = toggle('启用云台控制', enabled, checked => {
    if (!checked && !confirm('保存后将移除此摄像机的 ONVIF 配置和凭据，确认关闭？')) return false;
    source.onvif = checked ? onvifSettings() : {};
    render();
  });
  const grid = panel('ONVIF 云台', enabled ? secretHint : '启用后，平台可以控制此摄像机的水平、垂直移动和变焦。', control);
  if (!enabled) return;
  grid.append(
    field(data, 'endpoint', '设备服务地址', {wide: true, placeholder: 'http://主机地址/onvif/device_service', hint: '填写 HTTP(S) 地址，账号和密码请在下方单独输入。'})
  );
  credentials(grid, data, 'CAMERA_ONVIF');
  panel('控制参数').append(
    field(data, 'profile_token', '媒体配置标识（Profile Token）', {placeholder: '可选'}),
    numberField(data, 'speed_scale', '速度比例', 0, 1, '大于 0 且不超过 1', 'any'),
    numberField(data, 'request_timeout_seconds', '请求超时（秒）', 1, 60),
    numberField(data, 'move_watchdog_seconds', '移动自动停止（秒）', 1, 10)
  );
}

function renderTargets(source) {
  const targets = source.targets;
  const add = button('新增目标', () => {
    targetIndex = targets.push(newTarget()) - 1;
    changed();
    render();
    page.querySelector('input').focus();
  });
  const selector = element('select');
  selector.setAttribute('aria-label', '选择 GB28181 目标');
  function updateNames() {
    selector.replaceChildren();
    targets.forEach((target, i) => {
      selector.add(new Option(target.id || `新目标 ${i + 1}`, i));
    });
    selector.selectedIndex = targetIndex;
  }
  updateNames();
  selector.onchange = () => {
    targetIndex = selector.selectedIndex;
    render();
  };
  const target = targets[targetIndex];
  if (!target) {
    page.append(row(element('p', 'description', '每台摄像机至少需要一个目标。'), add));
    return;
  }
  const remove = button('删除目标', () => {
    if (!confirm(`删除目标「${target.id || '新目标'}」？保存后生效。`)) return;
    targets.splice(targetIndex, 1);
    targetIndex = Math.max(0, targetIndex - 1);
    changed();
    render();
  }, 'quiet danger');
  page.append(row(selector, add, remove));
  panel('平台连接').append(
    field(target, 'id', '目标 ID', {placeholder: '如 platform-01', rename: updateNames}),
    field(target, 'server', 'SIP 服务器', {placeholder: '主机地址:端口'}),
    field(target, 'server_id', '服务器 ID'),
    field(target, 'domain', 'SIP 域'),
    field(target, 'media_ips', '独立媒体服务器 IPv4', {list: true, wide: true, placeholder: '可选，多个地址以逗号或换行分隔'})
  );
  panel('设备与通道', '同一注册服务器下，各目标的设备、通道和注册标识需要彼此区分。').append(
    field(target, 'device_id', '设备 ID'),
    field(target, 'channel_id', '通道 ID'),
    field(target, 'registration_id', '注册 ID', {placeholder: '默认使用设备 ID'}),
    field(target, 'name', '通道名称', {placeholder: '默认使用通道 ID'}),
    field(target, 'stream_mode', '点播起始方式', {wide: true, choices: {auto: '自动 · 等待下一关键帧', main: '主码流 · 就绪后立即发送'}})
  );
  const registration = panel('注册与认证', secretHint);
  credentials(registration, target, 'GB28181');
  registration.append(
    numberField(target, 'register_expires_seconds', '注册有效期（秒）', 60, 86400),
    numberField(target, 'keepalive_seconds', '心跳间隔（秒）', 5, 3600)
  );
}

function renderSource() {
  const source = config.sources[sourceIndex];
  if (!source) {
    const empty = element('section', 'panel empty');
    empty.append(element('h1', '', '添加第一台摄像机'),
      element('p', 'description', '填写 RTSP 输入和至少一个 GB28181 目标，即可校验并保存配置。'),
      button('新增摄像机', addSource, 'primary'));
    page.append(empty);
    return;
  }
  const heading = element('h1', '', source.id || '新摄像机');
  heading.id = 'source-name';
  const remove = button('删除摄像机', () => {
    if (!confirm(`删除摄像机「${heading.textContent}」和关联的 ${source.targets.length} 个目标？保存后生效。`)) return;
    config.sources.splice(sourceIndex, 1);
    changed();
    navigate('source', Math.max(0, sourceIndex - 1));
  }, 'quiet danger');
  page.append(row(heading, remove));
  const tabs = element('nav', 'tabs');
  tabs.setAttribute('aria-label', '摄像机配置');
  const sections = {input: '输入与重连', targets: `GB28181 目标 (${source.targets.length})`, onvif: 'ONVIF'};
  for (const [id, name] of Object.entries(sections)) {
    const control = button(name, () => {
      tab = id;
      render();
    });
    if (tab === id) control.setAttribute('aria-current', 'page');
    tabs.append(control);
  }
  page.append(tabs);
  if (tab === 'targets') renderTargets(source);
  else if (tab === 'onvif') renderOnvif(source);
  else renderInput(source);
}

function renderSidebar() {
  $('network').setAttribute('aria-current', screen === 'network' ? 'page' : 'false');
  $('status').setAttribute('aria-current', screen === 'status' ? 'page' : 'false');
  $('source-title').textContent = `摄像机 (${config.sources.length})`;
  $('sources').replaceChildren();
  config.sources.forEach((source, index) => {
    const node = button('', () => navigate('source', index));
    const title = element('span', 'ellipsis', source.id || `新摄像机 ${index + 1}`);
    title.title = title.textContent;
    node.append(element('span', 'cam-icon'), title, element('small', '', `${source.targets.length} 目标`));
    if (screen === 'source' && index === sourceIndex) node.setAttribute('aria-current', 'page');
    $('sources').append(node);
  });
}

function render() {
  stopPreview();
  stopPolling();
  renderSidebar();
  page.replaceChildren();
  if (screen === 'status') renderStatus();
  else if (screen === 'network') renderNetwork();
  else renderSource();
}

function navigate(next, index = 0, section = 'input') {
  screen = next;
  sourceIndex = index;
  targetIndex = 0;
  tab = section;
  render();
  window.scrollTo(0, 0);
}

function addSource() {
  const index = config.sources.push(newSource({targets: [{}]})) - 1;
  changed();
  navigate('source', index);
  page.querySelector('input').focus();
}

$('add-source').onclick = addSource;
$('network').onclick = () => navigate('network');
$('status').onclick = () => navigate('status');

function stopPolling() {
  clearInterval(polling);
  polling = undefined;
  statusRequest?.abort();
  statusRequest = undefined;
}

function startPolling() {
  if (document.hidden || polling) return;
  refreshStatus();
  polling = setInterval(refreshStatus, 5000);
}

document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    stopPreview();
    stopPolling();
  }
  else if (config && screen === 'status' && !$('workspace').inert) startPolling();
});

function renderStatus() {
  const tools = row(button('立即刷新', refreshStatus));
  if (!$('reload').hidden) tools.prepend(button('下载诊断', () => action('diagnostics')));
  page.append(row(element('h1', '', '运行状态'), tools));
  const info = element('p', 'description', '正在读取网关状态…');
  info.id = 'updated';
  const container = element('div');
  container.id = 'live';
  const player = element('section', 'panel');
  player.id = 'preview';
  player.hidden = true;
  page.append(info, player, container);
  startPolling();
}

async function refreshStatus() {
  if (statusRequest) return;
  const requestController = new AbortController();
  statusRequest = requestController;
  const {signal} = requestController;
  try {
    const result = await request('status', signal);
    if (signal.aborted) return;
    const uptime = result.running ? `运行 ${duration(result.uptime_seconds)} · ` : '';
    $('updated').textContent = uptime + `每 5 秒自动刷新 · 上次更新 ${new Date().toLocaleTimeString('zh-CN', {hour12: false})}`;
    showStatus(result);
  } catch (error) {
    if (signal.aborted) return;
    if (error.status === 401) lock('编辑码已失效，请重新登录。');
    else $('updated').textContent = `状态更新失败，5 秒后重试。${error.message}`;
  } finally {
    if (statusRequest === requestController) statusRequest = undefined;
  }
}

function metric(label, value) {
  const block = element('div', 'metric');
  block.append(element('small', '', label), element('strong', '', String(value)));
  return block;
}

function stateBadge(state, isTarget = false) {
  const labels = {
    idle: '按需待机', connecting: '正在连接', streaming: '拉流中', retrying: isTarget ? '注册重试中' : '重连中',
    waiting_keyframe: '等待关键帧', registering: '注册中', registered: '已注册'
  };
  const kind = ['registered', 'streaming'].includes(state) ? 'ok' : state === 'retrying' ? 'failed' : 'waiting';
  return element('span', `badge ${kind}`, labels[state] || '状态未知');
}

function diagnostics(source) {
  const issues = [];
  const hints = {
    idle: '平台发起点播后开始拉流。',
    connecting: '若连接时间较长，请检查摄像机地址、端口和网络。',
    waiting_keyframe: '正在等待可解码画面。若持续等待，请检查摄像机关键帧间隔。',
    retrying: '请核对 RTSP 地址、账号和权限。若网络限制 UDP，可尝试 TCP。'
  };
  if (hints[source.state]) issues.push(hints[source.state]);
  if (source.lost_packets > 0) issues.push('若丢包持续增加，请检查摄像机网络或切换到 TCP。');
  if (source.overflows > 0) issues.push('若队列持续溢出，请检查上行带宽和接收平台的处理能力。');
  if (source.oversized_frames > 0) issues.push(`已有 ${source.oversized_frames} 帧超过队列字节预算，已单独放行。请为大关键帧留出内存。`);
  if (source.targets?.some(target => target.state === 'retrying')) {
    issues.push('注册重试时请检查服务器地址、SIP 域、注册 ID 和认证信息。');
  }
  if (source.targets?.some(target => target.state === 'registering')) {
    issues.push('若长时间处于注册中，请检查 SIP 监听地址和 UDP 端口的可达性。');
  }
  return issues.join(' ');
}

function duration(seconds = 0) {
  const minutes = Math.floor(seconds / 60);
  return `${Math.floor(minutes / 60)} 时 ${minutes % 60} 分 ${seconds % 60} 秒`;
}

function liveSource(source) {
  const block = element('section', 'panel');
  const identity = element('h2', '', source.id);
  const stats = element('div', 'stats');
  stats.append(
    metric('输入帧率', `${source.fps || 0} fps`), metric('输入码率', `${source.kbps || 0} kbps`),
    metric('连接时长', duration(source.connected_seconds)), metric('视频 PTS · 90 kHz', source.pts_90k || 0),
    metric('关键帧请求', source.keyframe_requests || 0),
    metric('最近一帧', source.last_frame_seconds < 0 ? '未收到' : `${source.last_frame_seconds} 秒前`),
    metric('当前会话', source.sessions), metric('累计重试', source.retries),
    metric('累计丢包', source.lost_packets), metric('队列累计溢出', source.overflows)
  );
  block.append(row(identity, row(stateBadge(source.state), button('预览', () => startPreview(source.id)))), stats);
  for (const target of source.targets || []) {
    const item = element('div', 'target-state');
    const label = element('div');
    const last = target.first_frame_wait_seconds ? `首帧等待 ${target.first_frame_wait_seconds} 秒` :
      target.video_frames ? `最近写出于 ${target.last_sent_seconds || 0} 秒前` : '尚未写出视频';
    label.append(element('h3', '', target.id), element('small', '', `设备 ${target.device_id}`));
    const progress = element('div', 'output-progress');
    progress.append(element('span', '', `输出 ${target.fps || 0} fps · ${target.kbps || 0} kbps · PTS ${target.pts_90k || 0}`));
    if (target.sessions) {
      progress.append(element('span', '', '已点播 ' + duration(target.connected_seconds)));
      if (target.first_video_ms) progress.append(element('span', '', 'ACK 至首帧写出 ' + target.first_video_ms + ' ms'));
      if (target.max_video_gap_ms) progress.append(element('span', '', '最长写出间隔 ' + target.max_video_gap_ms + ' ms'));
      if (target.video_gap_seconds) progress.append(element('span', '', '当前写出间隔 ' + target.video_gap_seconds + ' 秒'));
    }
    progress.append(element('span', '', `累计写出 ${target.video_frames || 0} 帧 · 排队 ${target.queued_frames || 0} 帧`),
      element('small', '', last));
    item.append(label, stateBadge(target.state, true),
      element('span', '', target.state === 'registered' ? `注册剩余 ${target.expires_in} 秒` : '等待注册'),
      element('span', '', `${target.sessions} 个会话`), progress);
    block.append(item);
  }
  const hint = diagnostics(source);
  if (hint) block.append(element('p', 'hint', hint));
  return block;
}

function showStatus(result) {
  const container = $('live');
  if (!result.running) {
    const section = element('section', 'panel');
    section.append(element('h2', '', '当前为独立编辑模式'),
      element('p', 'description', '退出独立编辑器，使用以下命令随网关启动工作台，即可查看实时状态。'),
      element('code', '', './streambridge run --config configs/gateway.local.yaml --web'));
    container.replaceChildren(section);
    return;
  }
  const sources = result.sources || [];
  const targets = sources.flatMap(source => source.targets || []);
  const summary = element('div', 'summary');
  summary.append(
    metric('拉流中的摄像机', `${sources.filter(s => s.state === 'streaming').length} / ${sources.length}`),
    metric('已注册目标', `${targets.filter(t => t.state === 'registered').length} / ${targets.length}`),
    metric('当前媒体会话', sources.reduce((sum, s) => sum + s.sessions, 0))
  );
  const reasons = {
    packet_loss: '输入丢包', queue_overflow: '输出队列溢出', input_retry: '拉流重试', input_stalled: '输入停帧',
    keyframe_wait: '持续等待关键帧', registration_retry: '注册重试', first_frame_wait: '点播后仍在等待首帧',
    output_stalled: '首帧后视频停止写出'
  };
  const alerts = (result.alerts || []).map(a => element('p', 'alert',
    [a.source, a.target, a.device, reasons[a.reason] || a.reason].filter(Boolean).join(' · ')));
  container.replaceChildren(summary, ...alerts, ...sources.map(liveSource));
}
