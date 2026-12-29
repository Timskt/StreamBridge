"use strict";

const $ = id => document.getElementById(id);
const page = $('page');
const notice = $('notice');
let editCode = '';
let readOnlyMode = false;
let monitorRole = '';
let config, revision;
let filterEnabled = true;
let onvifEnabled = true;
let recordingEnabled = true;
let variablesEnabled = true;
let screen = 'source';
let sourceIndex = 0;
let targetIndex = 0;
let outputIndex = 0;
let srtOutputIndex = 0;
let whipOutputIndex = 0;
let tab = 'input';
let dirty = false;
let savedPendingApply = false;
let savedNeedsRestart = false;
let polling;
let statusRequest;
const monitorScreens = ['status', 'playbacks', 'topology', 'resources'];
const monitoring = () => monitorScreens.includes(screen);
function setTheme(dark) {
  document.documentElement.classList.toggle('dark', dark);
  $('theme').setAttribute('aria-pressed', String(dark));
  if (config?.branding) applyAccent(config.branding.accent);
}
loadLoginBrand();
setTheme(matchMedia('(prefers-color-scheme: dark)').matches);
try {
  const choice = localStorage.getItem('theme');
  if (choice) setTheme(choice === 'dark');
} catch { /* Private sessions can disable storage. */ }
$('theme').onclick = () => {
  const enabled = !document.documentElement.classList.contains('dark');
  setTheme(enabled);
  try { localStorage.setItem('theme', enabled ? 'dark' : 'light'); } catch { /* Session only. */ }
};
const compact = matchMedia('(max-width: 900px)');

function closeMenus() {
  clearQuickFind();
  $('more-toggle').setAttribute('aria-expanded', 'false');
  $('nav-toggle').setAttribute('aria-expanded', 'false');
  $('sidebar').classList.remove('expanded');
  $('nav-scrim').hidden = true;
  document.body.classList.remove('drawer-open');
}

$('nav-toggle').onclick = () => {
  const open = $('nav-scrim').hidden;
  closeMenus();
  if (!open) return;
  $('nav-toggle').setAttribute('aria-expanded', 'true');
  $('sidebar').classList.add('expanded');
  $('nav-scrim').hidden = false;
  document.body.classList.add('drawer-open');
  $('sidebar').querySelector('[aria-current="page"], button').focus();
};
$('more-toggle').onclick = () => {
  const open = $('more-toggle').getAttribute('aria-expanded') !== 'true';
  closeMenus();
  $('more-toggle').setAttribute('aria-expanded', String(open));
};
document.addEventListener('click', event => {
  if (!event.target.closest('#sidebar, #nav-toggle, .more-actions')) closeMenus();
});
document.addEventListener('keydown', event => {
  if (event.key !== 'Escape') return;
  if (!$('nav-scrim').hidden) $('nav-toggle').focus();
  if ($('more-toggle').getAttribute('aria-expanded') === 'true') $('more-toggle').focus();
  closeMenus();
});
compact.addEventListener('change', closeMenus);

function clearQuickFind() {
  $('quick-find').value = '';
  $('quick-results').hidden = true;
  $('quick-results').replaceChildren();
}

$('quick-find').oninput = event => {
  const query = event.target.value.trim().toLowerCase();
  if (!query) return clearQuickFind();
  const results = $('quick-results');
  results.replaceChildren();
  results.hidden = false;
  const match = (title, aliases, action) => {
    if (results.childElementCount < 12 && (title + ' ' + aliases).toLowerCase().includes(query)) {
      results.append(button(title, action));
    }
  };
  for (const node of $('sidebar').querySelectorAll('.nav-group button:not([hidden])')) {
    match(node.textContent, node.id + (node.id === 'branding' ? ' logo 登录页' : ''), () => node.click());
  }
  config.sources.forEach((source, index) => {
    match(source.id || '新摄像机', '', () => navigate('source', index));
    source.targets.forEach((target, j) => {
      match(source.id + ' / ' + (target.name || target.id || 'GB28181'), [target.id, target.device_id, target.channel_id].join(' '),
        () => navigate('source', index, 'targets', j));
    });
  });
  if (!results.childElementCount) results.append(element('small', '', '没有匹配项'));
};
$('quick-find').onkeydown = event => {
  const first = $('quick-results').querySelector('button');
  if (event.key === 'Enter') first?.click();
  if (event.key === 'ArrowDown' && first) {
    event.preventDefault();
    first.focus();
  }
};
document.addEventListener('keydown', event => {
  if (readOnlyMode || $('workspace').hidden || $('workspace').inert || document.querySelector('dialog[open]')) return;
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault();
    if (compact.matches && $('nav-scrim').hidden) $('nav-toggle').click();
    $('quick-find').select();
  }
});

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

function setEditState(label, kind = 'synced') {
  const node = $('edit-state');
  node.textContent = label;
  node.className = kind;
  digitalViewRefresh?.();
}

function changed() {
  refreshDraftPreview();
  dirty = true;
  savedPendingApply = false;
  savedNeedsRestart = false;
  $('reload').disabled = true;
  setEditState('有未保存的更改', 'pending');
  message('');
  refreshDirectorConfigState();
}

function lock(reason = '') {
  closeMenus();
  cancelDigitalViewOnLock();
  closeFilterEditor();
  closeDirectorEditor();
  closeWorkflow();
  closeVariables();
  resetDirectorSession();
  stopPreview();
  stopPolling();
  resetFilterSession();
  protectedTemplates.clear();
  clearResourceHistory();
  editCode = '';
  readOnlyMode = false;
  monitorRole = '';
  resetBranding();
  bundleImport?.controller.abort();
  if (bundleDialog.open) bundleDialog.close();
  config = revision = undefined;
  dirty = false;
  savedPendingApply = false;
  savedNeedsRestart = false;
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

async function request(path, signal, payload) {
  const headers = {Authorization: `Bearer ${editCode}`};
  const options = {headers, cache: 'no-store', redirect: 'error', signal};
  const snapshot = path.startsWith('snapshot?source=');
  if (!snapshot && !['config', 'status', 'diagnostics', 'history', 'bundle/export'].includes(path)) {
    headers['Content-Type'] = 'application/json';
    options.method = 'POST';
    options.body = JSON.stringify(payload ?? (path === 'reload' ? {revision} : {config, revision}));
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
  if (path === 'config' && headers.Authorization === 'Bearer ' + editCode) {
    const role = response.headers.get('X-StreamBridge-Role');
    monitorRole = ['viewer', 'observer'].includes(role) ? role : '';
    readOnlyMode = role === 'read_only' || Boolean(monitorRole);
  }
  if (snapshot || path === 'export' || path === 'diagnostics' || path === 'bundle/export') return response.blob();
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
  const onvif = {...data.onvif};
  if (!onvif.endpoint) delete onvif.endpoint;
  const recording = {...data.recording};
  if (recording.loop_segment_seconds || recording.post_event_seconds) {
    recording.max_mib ||= 1024;
    recording.max_files ||= 64;
    if (recording.post_event_seconds) recording.ring_max_mib ||= 64;
  }
  const outputs = data.rtsp_outputs || [];
  const srtOutputs = data.srt_outputs || [];
  const whipOutputs = data.whip_outputs || [];
  for (const output of outputs) {
    // Keep the editor mode stable while editing an empty publish URL.
    if (!output.path && (output.publish_url || output._stored?.includes('publish_url'))) delete output.path;
  }
  return {
    ...data,
    rtsp_transport: data.rtsp_transport || 'auto',
    keyframe_request: data.keyframe_request || 'off',
    on_demand: data.on_demand || false,
    idle_timeout_seconds: data.idle_timeout_seconds || 10,
    read_timeout_seconds: data.read_timeout_seconds || 10,
    queue_size: data.queue_size || 64,
    queue_max_kib: data.queue_max_kib || 2048,
    queue_max_ms: data.queue_max_ms || 500,
    max_sessions: data.max_sessions || 0,
    ps_mux_rate_kbps: data.ps_mux_rate_kbps || 0,
    reconnect: {...data.reconnect, min_seconds: data.reconnect?.min_seconds || 2, max_seconds: data.reconnect?.max_seconds || 30},
    onvif: onvif.endpoint ? onvifSettings(onvif) : onvif,
    recording,
    rtsp_outputs: outputs,
    srt_outputs: srtOutputs,
    whip_outputs: whipOutputs,
    targets: (data.targets || []).map(newTarget)
  };
}

function loadConfig(data) {
  const sip = data.config.sip || {};
  config = {
    ...data.config,
    mqtt: {...data.config.mqtt},
    webhook: {...data.config.webhook},
    webhooks: data.config.webhooks || [],
    filters: data.config.filters || [],
    log_level: data.config.log_level || 'info',
    sip: {
      ...sip,
      listen_address: sip.listen_address || '0.0.0.0:5060',
      rtp_port_min: sip.rtp_port_min || 30000,
      rtp_port_max: sip.rtp_port_max || 30100
    },
    sources: (data.config.sources || []).map(newSource)
  };
  if (preview?.screen === 'filters' && screen === 'filters') {
    const [source, filter] = preview.stream.split('/');
    const selectedSource = config.sources.findIndex(item => item.id === source);
    const selectedFilter = config.filters.findIndex(item => item.id === filter);
    if (selectedSource >= 0 && selectedFilter >= 0) {
      sourceIndex = selectedSource;
      filterIndex = selectedFilter;
    }
  }
  revision = data.revision;
  applyBranding(config.branding || {});
  rememberProtectedTemplates(config.filters, $('reload').hidden || data.application === 'applied');
  resetFilterSession();
  dirty = false;
  savedPendingApply = ['pending', 'invalid'].includes(data.application);
  savedNeedsRestart = data.application === 'restart' || Boolean(data.restart_required);
  $('reload').disabled = false;
  if (savedNeedsRestart) setEditState('已保存 · 需重启', 'restart');
  else if (savedPendingApply) setEditState(data.application === 'invalid' ? '运行配置校验失败' : '已保存 · 待应用', 'saved');
  else setEditState('已同步', 'synced');
  if (readOnlyMode) setEditState('只读访问', 'read-only');
  if (monitorRole) setEditState(monitorRole === 'viewer' ? '指定画面' : '仅状态', 'read-only');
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
    filterEnabled = status.filter_enabled !== false;
    onvifEnabled = status.onvif_enabled !== false;
    recordingEnabled = status.recording_enabled !== false;
    variablesEnabled = status.variables_enabled !== false;
    $('variables').hidden = !variablesEnabled;
    $('reload').hidden = readOnlyMode || !status.running;
    sourceIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = filterIndex = 0;
    sceneIndex = -1;
    screen = readOnlyMode || status.running ? 'status' : 'source';
    tab = 'input';
    loadConfig(data);
  } catch (error) {
    lock(error.status === 401 ? '登录码无效，请核对后重新输入。' : error.message);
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

async function action(path, apply = false) {
  if (path === 'validate' || path === 'trial' || path === 'preview' || path === 'save') {
    const invalidDirector = validateDirectorConfig();
    if (invalidDirector) {
      message(invalidDirector, 'error');
      return;
    }
    const invalid = page.querySelector('input:invalid, textarea:invalid, select:invalid');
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
    const missingTime = invalidSchedule;
    for (const [index, source] of config.sources.entries()) {
      const invalidTarget = source.targets.findIndex(t => t.schedule && missingTime(t.schedule));
      if (invalidTarget < 0) continue;
      screen = 'source';
      sourceIndex = index;
      targetIndex = invalidTarget;
      tab = 'targets';
      render();
      message('请填写时区、不同的起止时间，并至少选择一天。', 'error');
      notice.scrollIntoView({block: 'nearest'});
      return;
    }
    for (const [index, filter] of config.filters.entries()) {
      const incomplete = filter.scenes?.findIndex(scene => !scene.layers?.length || missingTime(scene.schedule));
      if (!(incomplete >= 0)) continue;
      filterIndex = index;
      sceneIndex = incomplete;
      navigate('filters', sourceIndex);
      message('定时场景需要完整的时段、至少一个星期选项和一个图层。', 'error');
      return;
    }
  }
  $('workspace').inert = true;
  stopPolling();
  message('正在处理…');
  let savedForApply = false;
  let savePreview;
  try {
    // Classify a save before writing it so the toolbar can distinguish a
    // hot-reloadable edit from a change that needs a process restart. A
    // preview failure must not prevent the requested save.
    if (path === 'save') {
      try { savePreview = await request('preview'); } catch { /* Save remains authoritative. */ }
    }
    const result = await request(path, undefined, apply ? {config, revision, check_runtime: true} : undefined);
    if (path === 'export') {
      download(result);
      message('已导出脱敏 YAML 模板。');
    } else if (path === 'diagnostics') {
      download(result, 'streambridge-diagnostics.json');
      message('已下载最近的输入与输出采样记录。');
    } else if (path === 'reload') {
      rememberProtectedTemplates(config.filters, true);
      savedPendingApply = false;
      savedNeedsRestart = false;
      setEditState('已应用', 'applied');
      message('配置已应用。滤镜和目标切换会在下一个可解码关键帧后生效，可在运行状态中查看连接情况。');
    } else if (path === 'trial') {
      message('环境变量、配置、版本能力和所需素材检查通过。设备连接与硬件编码需运行后验证。');
    } else if (path === 'validate') {
      message('配置结构校验通过。启动网关时再解析环境变量并连接设备。');
    } else if (path === 'preview') {
      const changed = result.changes || [];
      if (!changed.length) return message('没有配置变化。');
      const kinds = {added: '新增', removed: '移除', changed: '修改'};
      const restart = result.restart ? '需要重启网关。' : '可以热更新。';
      message('检测到 ' + changed.length + ' 项变更，' + restart);
      notice.append(element('p', 'description', changed.slice(0, 20).map(item => (kinds[item.kind] || item.kind) + ' · ' + item.path).join('；')));
    } else {
      if (path === 'config') {
        sourceIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = filterIndex = 0;
        tab = 'input';
      }
      loadConfig(result);
      if (apply) {
        savedForApply = true;
        savedPendingApply = true;
        savedNeedsRestart = Boolean(savePreview?.restart);
        setEditState(savedNeedsRestart ? '已保存 · 需重启' : '已保存 · 待应用', savedNeedsRestart ? 'restart' : 'saved');
        message('已保存，正在应用配置…');
        await request('reload');
        rememberProtectedTemplates(config.filters, true);
        savedPendingApply = false;
        savedNeedsRestart = false;
        setEditState('已应用', 'applied');
        message('已保存并应用配置。滤镜和目标切换会在下一个可解码关键帧后生效。');
        return;
      }
      if (path === 'save') {
        if ($('reload').hidden) {
          setEditState('已保存', 'saved');
          message('已保存。启动网关后会读取这份配置。');
        } else if (savePreview?.restart) {
          savedPendingApply = false;
          savedNeedsRestart = true;
          setEditState('已保存 · 需重启', 'restart');
          message('已保存。此修改需要重启网关后生效，应用配置不会切换运行实例。');
        } else if (savePreview) {
          savedPendingApply = true;
          savedNeedsRestart = false;
          setEditState('已保存 · 待应用', 'saved');
          message('已保存，运行中的网关尚未加载这份配置。点击「应用配置」后，滤镜和目标切换会在下一个可解码关键帧后生效。');
        } else {
          savedPendingApply = true;
          savedNeedsRestart = false;
          setEditState('已保存 · 待应用', 'saved');
          message('已保存，运行中的网关尚未加载这份配置。预览变更失败，请点击「应用配置」确认是否需要重启。');
        }
      } else {
        setEditState('已同步', 'synced');
        message('已重新加载磁盘配置。');
      }
    }
  } catch (error) {
    if (error.status === 401) {
      lock('编辑码已失效，请重新登录。');
    } else if (error.status === 409) {
      message('磁盘配置已更改。重新加载会丢弃当前编辑。', 'error');
      notice.append(button('重新加载', () => {
        if (!dirty || confirm('丢弃未保存的更改并重新加载磁盘配置？')) action('config');
      }));
    } else if (path === 'reload' && error.status === 422 &&
      (savedNeedsRestart || /重启|监听|资源预算|录像|全局服务/.test(error.message))) {
      savedPendingApply = false;
      savedNeedsRestart = true;
      setEditState('已保存 · 需重启', 'restart');
      message('配置已保存，但此修改需要重启网关后生效。', 'error');
    } else {
      message((savedForApply ? '配置文件已保存。' : '') + error.message, 'error');
    }
  } finally {
    $('workspace').inert = false;
    refreshDirectorConfigState();
    if (config && monitoring() && !polling) startPolling();
    if (config) notice.scrollIntoView({block: 'nearest'});
  }
}

for (const path of ['save', 'export', 'validate', 'trial', 'preview', 'reload']) $(path).onclick = () => {
  closeMenus();
  return action(path);
};
$('export-bundle').onclick = () => {
  closeMenus();
  return exportSolutionBundle();
};
async function exportSolutionBundle() {
  try {
    const blob = await request('bundle/export');
    download(blob, 'streambridge-solution.zip');
    message('已导出脱敏方案包。');
  } catch (error) {
    if (error.status === 401) lock('编辑码已失效，请重新登录。');
    else message(error.message, 'error');
  }
}

const bundleDialog = $('bundle-dialog');
const bundleFile = $('bundle-file');
const bundleSave = $('bundle-save');
let bundleImport;

async function submitBundle(file, expectedRevision, signal, save = false) {
  const response = await fetch('/api/bundle/import' + (save ? '?mode=save' : ''), {
    method: 'POST', cache: 'no-store', redirect: 'error', signal,
    headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/zip', 'X-Config-Revision': expectedRevision},
    body: file
  });
  const body = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(body.error || '无法读取方案包。');
    error.status = response.status;
    throw error;
  }
  return body;
}

$('import-bundle').onclick = () => {
  if (!dirty || confirm('导入会覆盖未保存的编辑，继续选择方案包？')) bundleFile.click();
};
bundleFile.onchange = async () => {
  const file = bundleFile.files[0];
  bundleFile.value = '';
  closeMenus();
  if (!file) return;
  if (file.size > 8 * 1024 * 1024) return message('方案包超过 8 MiB 上限。', 'error');
  const pending = {file, revision, controller: new AbortController()};
  bundleImport?.controller.abort();
  bundleImport = pending;
  try {
    const result = await submitBundle(file, pending.revision, pending.controller.signal);
    if (!config || bundleImport !== pending) return;
    const changes = result.changes || [];
    const kinds = {added: '新增', removed: '移除', changed: '修改'};
    $('bundle-changes').replaceChildren(...changes.slice(0, 60).map(change => element('li', '', kinds[change.kind] + ' · ' + change.path)));
    $('bundle-summary').textContent = changes.length + ' 项变更。保存会替换磁盘配置。请先在目标机配置包内引用的环境变量。' + (result.restart ? '此变更需要重启网关。' : '保存后可单独应用。');
    $('bundle-error').hidden = true;
    bundleSave.disabled = false;
    bundleDialog.showModal();
  } catch (error) {
    if (pending.controller.signal.aborted) return;
    if (error.status === 401) lock('编辑码已失效，请重新登录。');
    else message(error.message, 'error');
  }
};
bundleDialog.addEventListener('close', () => {
  bundleImport?.controller.abort();
  bundleImport = undefined;
});
bundleSave.onclick = async () => {
  const pending = bundleImport;
  if (!pending) return;
  bundleSave.disabled = true;
  try {
    const result = await submitBundle(pending.file, pending.revision, pending.controller.signal, true);
    bundleDialog.close();
    loadConfig(result);
    savedNeedsRestart = Boolean(!$('reload').hidden && result.preview?.restart);
    savedPendingApply = !$('reload').hidden && !savedNeedsRestart;
    setEditState(savedNeedsRestart ? '已保存 · 需重启' : savedPendingApply ? '已保存 · 待应用' : '已保存', savedNeedsRestart ? 'restart' : 'saved');
    message(savedNeedsRestart ? '方案包已保存。重启网关后生效。' : savedPendingApply ? '方案包已保存。校验环境变量后可应用配置。' : '方案包已保存。');
  } catch (error) {
    if (pending.controller.signal.aborted) return;
    if (error.status === 401) { bundleDialog.close(); lock('编辑码已失效，请重新登录。'); return; }
    $('bundle-error').textContent = error.message;
    $('bundle-error').hidden = false;
    bundleSave.disabled = error.status === 409;
  }
};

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

function panel(title, description = '', control, parent = page) {
  const section = element('section', 'panel');
  const heading = element('h2', '', title);
  section.append(control ? row(heading, control) : heading);
  if (description) section.append(element('p', 'description', description));
  const grid = element('div', 'grid');
  section.append(grid);
  parent.append(section);
  return grid;
}

function field(data, key, label, options = {}) {
  const item = element('label', options.wide ? 'wide' : '');
  item.append(element('span', '', label));
  const multiline = options.list || options.multiline;
  const node = element(options.choices ? 'select' : multiline ? 'textarea' : 'input');
  const hint = element('small');
  const value = data[key] ?? options.initial ?? '';
  node.dataset.field = key;
  if (options.choices) {
    for (const [code, title] of Object.entries(options.choices)) node.add(new Option(title, code));
  } else if (options.secret) {
    node.type = 'password';
    if (data._clear?.includes(key)) node.placeholder = '保存时移除';
    else if (data._stored?.includes(key)) node.placeholder = '已设置 · 留空保留';
  } else if (options.min !== undefined) {
    node.type = 'number';
    node.min = options.min;
    node.max = options.max;
    node.step = options.step || 1;
    node.onblur = () => {
      if (node.value === '' && !options.optional) node.value = data[key] ?? value;
    };
  } else if (multiline) {
    node.rows = 2;
  } else {
    node.type = options.type || 'text';
  }
  node.spellcheck = false;
  node.autocomplete = options.secret ? 'new-password' : 'off';
  node.required = options.required === true || node.type === 'number' && !options.optional;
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
      else if (options.optional) delete data[key];
    }
    else data[key] = options.integer ? Number(node.value) : node.value;
    if (options.secret && node.value && data._clear?.includes(key)) {
      data._clear = data._clear.filter(name => name !== key);
      node.placeholder = data._stored?.includes(key) ? '已设置 · 留空保留' : options.placeholder || '';
    }
    changed();
    updateHint();
    if (options.rename) options.rename();
  };
  item.append(node, hint);
  return item;
}

function numberField(data, key, label, min, max, hint = '', step = 1) {
  return field(data, key, label, {min, max, hint, step, initial: 0});
}

function toggle(label, checked, onChange, editsConfig = true) {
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
    if (editsConfig) changed();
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

function clearSecrets(data, keys, label) {
  return button(label, () => {
    for (const key of keys) data[key] = '';
    if (data === config.mqtt && keys.includes('broker')) {
      data.recording_triggers = false;
      data.scene_triggers = false;
      delete data.workflow_account;
      delete data.workflow_ids;
      delete data.workflow_rate;
    }
    data._clear = [...new Set([...(data._clear || []), ...keys])];
    changed();
    render();
  }, 'quiet danger');
}

function hasSecret(data, key) {
  return data[key] || (data._stored?.includes(key) && !data._clear?.includes(key));
}

function mqttPermissions(grid, client) {
  grid.append(
    field(client, 'workflow_ids', '允许触发的工作流 ID', {
      list: true, initial: [], placeholder: '每行一个，留空关闭',
      hint: '最多 8 个。仅接收 <前缀>/workflow/<ID>/trigger，修改后需重启。'
    }),
    field(client, 'workflow_account', '工作流服务账号 ID', {
      placeholder: '可选，例如 sensor-relay',
      hint: '绑定后仅订阅指定工作流。变量、录像和场景按服务账号授权，直接叠字、录像及场景主题关闭。'
    }),
    numberField(client, 'workflow_rate', '工作流事件上限（条/秒）', 0, 32, '所有流程共享。填 0 使用默认值 2。')
  );
  grid.parentNode.append(
    toggle('允许 MQTT 触发事件录像', client.recording_triggers, value => { client.recording_triggers = value; }),
    toggle('允许 MQTT 触发场景', client.scene_triggers, value => { client.scene_triggers = value; })
  );
}

function renderNetwork() {
  page.append(element('h1', '', '网络与日志'));
  panel('RTSP 服务', '各摄像机共用一个监听地址。拉流客户端使用对应路径的账号和密码。').append(
    field(config, 'rtsp_listen', '监听地址', {placeholder: '127.0.0.1:8554', wide: true, hint: '留空时仅本机可访问。'})
  );
  const sip = config.sip;
  panel('SIP 信令', '使用 GB28181 目标时启用。通配监听时需填写平台能访问的通告地址。').append(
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
  renderProfiles();
  panel('Go 运行时资源', '修改后需重启。填 0 沿用启动环境和 Go 自动调度策略。').append(
    numberField(config, 'memory_limit_mib', '内存软预算（MiB）', 0, 1048576, '最小 32 MiB。仅作用于 Go 运行时，进程常驻内存可超过预算。'),
    numberField(config, 'max_procs', '最大 Go 并行度', 0, 256, '限制同时执行 Go 代码的线程数。')
  );
  if (filterEnabled) {
    panel('滤镜并发限制', '每个活动模板和拼接源占一个名额。修改后需重启。').append(
      numberField(config, 'filter_max_workers', '最大并行编码任务数', 0, 256, '填 0 不限制。设限后拼接源只支持直接输出。'),
      numberField(config, 'filter_cpu_limit_percent', '暂停新编码的整机 CPU 占用率（%）', 0, 100, 'Linux 和 Windows 可用。填 0 关闭。已有转码继续运行。')
    );
    const mqtt = config.mqtt;
    const controls = row();
    if (hasSecret(mqtt, 'broker')) controls.append(clearSecrets(mqtt, ['broker'], '移除地址'));
    if (hasSecret(mqtt, 'username') || hasSecret(mqtt, 'password')) {
      controls.append(clearSecrets(mqtt, ['username', 'password'], '移除账号和密码'));
    }
    const mqttPanel = panel('MQTT 接入', '动态文字订阅 <前缀>/<滤镜 ID>/<文件名>，正文最多 1024 字节 UTF-8。' + secretHint, controls);
    mqttPanel.append(
      field(mqtt, 'broker', 'Broker 地址', {secret: true, placeholder: '$'+'{MQTT_BROKER}', wide: true}),
      field(mqtt, 'client_id', '客户端 ID'),
      field(mqtt, 'topic_prefix', '主题前缀', {placeholder: 'streambridge'}),
      field(mqtt, 'username', '账号', {secret: true, placeholder: '$'+'{MQTT_USERNAME}'}),
      field(mqtt, 'password', '密码', {secret: true, placeholder: '$'+'{MQTT_PASSWORD}'}),
      numberField(mqtt, 'keepalive_seconds', 'Keepalive（秒）', 0, 3600, '5 至 3600，填 0 使用默认值 30')
    );
    mqttPermissions(mqttPanel, mqtt);
    config.mqtt_clients ||= [];
    const addClient = button('新增 MQTT 客户端', () => {
      config.mqtt_clients.push({broker: '', client_id: 'streambridge-' + (config.mqtt_clients.length + 1), topic_prefix: 'streambridge'});
      changed();
      render();
    });
    const clientsPanel = panel('多个 MQTT 客户端', '每个客户端独立连接和主题前缀，最多 8 个。凭据沿用当前配置保存规则，留空保留已有值。', addClient);
    for (const [index, client] of config.mqtt_clients.entries()) {
      const removeClient = button('删除', () => { config.mqtt_clients.splice(index, 1); changed(); render(); }, 'quiet danger');
      const grid = panel('客户端 ' + (index + 1), '', removeClient, subpanelHost(clientsPanel));
      grid.append(
        field(client, 'broker', 'Broker 地址', {secret: true, placeholder: '${MQTT_BROKER_' + (index + 1) + '}', wide: true}),
        field(client, 'client_id', '客户端 ID'), field(client, 'topic_prefix', '主题前缀'),
        field(client, 'username', '账号', {secret: true}), field(client, 'password', '密码', {secret: true}),
        numberField(client, 'keepalive_seconds', 'Keepalive（秒）', 0, 3600));
      mqttPermissions(grid, client);
    }
  }
  const addHook = button('新增 Webhook 接收方', () => {
    config.webhooks.push({endpoint: '', secret: '', timeout_seconds: 5, queue_size: 64, max_retries: 0});
    changed();
    render();
    document.querySelector('.webhook-extra:last-child [data-field=endpoint]')?.focus();
  });
  addHook.disabled = config.webhooks.length >= 8;
  const hooks = panel('Webhook 告警', '新告警可同时发送至最多 8 个地址。各接收方独立排队和重试，重启后生效。留空保留已有地址和密钥。', addHook);
  webhookFields(hooks, config.webhook, '');
  for (const [index, receiver] of config.webhooks.entries()) {
    const remove = button('移除接收方', () => {
      config.webhooks.splice(index, 1);
      changed();
      render();
    }, 'quiet danger');
    const host = subpanelHost(hooks);
    host.classList.add('webhook-extra');
    const grid = panel('附加接收方 ' + (index + 1), '', remove, host);
    webhookFields(grid, receiver, (index + 1) + '_');
  }
}

function webhookFields(grid, webhook, prefix) {
  const actions = row();
  if (!prefix && hasSecret(webhook, 'endpoint')) actions.append(clearSecrets(webhook, ['endpoint'], '删除接收地址'));
  if (hasSecret(webhook, 'secret')) actions.append(clearSecrets(webhook, ['secret'], '删除签名密钥'));
  if (actions.hasChildNodes()) grid.append(actions);
  grid.append(
    field(webhook, 'endpoint', '接收地址', {secret: true, placeholder: '${WEBHOOK_' + prefix + 'ENDPOINT}', wide: true}),
    field(webhook, 'secret', 'HMAC-SHA256 密钥', {secret: true, placeholder: '$'+'{WEBHOOK_' + prefix + 'SECRET}'}),
    numberField(webhook, 'timeout_seconds', '请求超时（秒）', 0, 30, '填 0 使用默认值 5'),
    numberField(webhook, 'max_retries', '失败重试次数', 0, 3, '默认 0。开启前请确保接收方按事件 ID 去重'),
    numberField(webhook, 'queue_size', '待发送队列上限', 0, 4096, '填 0 使用默认值 64，队列满时丢弃新告警')
  );
}

function subpanelHost(grid) {
  const host = element('div', 'wide nested-panels');
  grid.append(host);
  return host;
}

function sourceIdField(source) {
  // Capture the exact slots, so even temporarily blank/duplicate edits do
  // not redirect another camera's references as the user types.
  const slots = [];
  if (!source.composite && source.id) {
    for (const entry of config.sources) {
      entry.composite?.sources.forEach((id, i) => {
        if (id === source.id) slots.push([entry.composite.sources, i]);
      });
    }
  }
  const label = source.composite ? '拼接源 ID' : '摄像机 ID';
  return field(source, 'id', label, {required: true, placeholder: '如 camera-01', rename: () => {
    for (const [ids, index] of slots) ids[index] = source.id;
    $('source-name').textContent = source.id || label;
    renderSidebar();
  }});
}

function directIDs() {
  return config.sources.filter(item => item.id && !item.composite).map(item => item.id);
}

function addComposite() {
  closeMenus();
  const ids = [...new Set(directIDs())];
  if (ids.length < 2) {
    message('请先添加两台摄像机，分别填写不同的摄像机 ID。', 'error');
    notice.scrollIntoView({block: 'nearest'});
    return;
  }
  let number = 1;
  while (config.sources.some(source => source.id === 'grid-' + number)) number++;
  const composite = {sources: ids.slice(0, 2), tile_transforms: [{}, {}], columns: 2, width: 1280, height: 720, fps: 10, bitrate_kbps: 1500};
  const index = config.sources.push(newSource({id: 'grid-' + number, composite, on_demand: true})) - 1;
  changed();
  navigate('source', index);
}

function renderComposite(source) {
  const tile = source.composite;
  if (!Array.isArray(tile.tile_transforms)) tile.tile_transforms = tile.sources.map(() => ({}));
  while (tile.tile_transforms.length < tile.sources.length) tile.tile_transforms.push({});
  tile.tile_transforms.length = tile.sources.length;
  const ids = directIDs();
  const extra = ids.find(id => !tile.sources.includes(id));
  const masksFor = id => tile.tile_transforms[tile.sources.indexOf(id)]?.privacy_masks || [];
  const add = button('添加机位', () => {
    const id = extra || ids[0];
    const masks = masksFor(id);
    tile.sources.push(id);
    tile.tile_transforms.push({privacy_masks: masks});
    changed();
    render();
  });
  add.disabled = tile.sources.length >= 4 || ids.length === 0;
  const grid = panel('画面排列', '选取 2 至 4 个画面格，按行从左到右排列。可重复引用同一摄像机，共用一路拉流和一份压缩帧，再由单个合成编码器生成输出。各画格可独立裁剪、缩小、旋转、镜像和微调色彩。', add);
  grid.append(sourceIdField(source), field(tile, 'layout', '布局', {choices: {grid: '网格', free: '自由布局'}, initial: 'grid'}));
  grid.querySelector('[data-field="layout"]').addEventListener('change', render);
  if (tile.layout !== 'free') grid.append(numberField(tile, 'columns', '每行列数', 0, tile.sources.length, '填 0 使用 2 列'));
  const audioChoices = {'': '静音（默认）'};
  for (const id of new Set(tile.sources)) audioChoices[id] = id;
  grid.append(field(tile, 'audio_source', 'G.711 音频来源', {
    choices: audioChoices, hint: '只透传所选来源的 G.711 A/μ-law 和原始 PTS。其他画面格静音，不进行混音。重新连接后随该来源恢复。'
  }));
  tile.sources.forEach((id, index) => {
    const transform = tile.tile_transforms[index];
    const select = element('select');
    select.setAttribute('aria-label', '机位 ' + (index + 1));
    if (!ids.includes(id)) select.add(new Option('来源缺失 · ' + id, id));
    for (const name of ids) select.add(new Option(name, name));
    select.value = id;
    select.onchange = () => {
      const previous = tile.sources[index];
      transform.privacy_masks = masksFor(select.value);
      tile.sources[index] = select.value;
      if (tile.audio_source === previous && !tile.sources.includes(previous)) delete tile.audio_source;
      changed();
      render();
    };
    const remove = button('移除', () => {
      const previous = tile.sources[index];
      tile.sources.splice(index, 1);
      tile.tile_transforms.splice(index, 1);
      if (tile.audio_source === previous && !tile.sources.includes(previous)) delete tile.audio_source;
      if (tile.columns > tile.sources.length) tile.columns = tile.sources.length;
      changed();
      render();
    }, 'quiet danger');
    remove.disabled = tile.sources.length <= 2;
    grid.append(row(element('small', '', '机位 ' + (index + 1)), select, remove));
    const view = panel('画格 ' + (index + 1) + ' · ' + id, '裁剪为输入画面的百分比，坐标从左上角起算，坐标加尺寸不可超过 100%。先裁剪，再顺时针旋转和镜像，最后缩放到画格。');
    if (tile.layout === 'free') view.append(
      field(transform, 'x_percent', '画布左侧（%）', {min: 0, max: 95, initial: 0}),
      field(transform, 'y_percent', '画布顶部（%）', {min: 0, max: 95, initial: 0}),
      field(transform, 'width_percent', '画格宽度（%）', {min: 5, max: 100, initial: 100}),
      field(transform, 'height_percent', '画格高度（%）', {min: 5, max: 100, initial: 100})
    );
    view.append(numberField(transform, 'delay_seconds', '视频历史偏移（秒）', 0, 60, '填 0 使用实时画面。音频仍为实时。'));
    view.append(
      field(transform, 'crop_x_percent', '裁剪左边界（%）', {min: 0, max: 100, initial: 0, hint: '坐标加裁剪宽度不超过 100%'}),
      field(transform, 'crop_y_percent', '裁剪上边界（%）', {min: 0, max: 100, initial: 0, hint: '坐标加裁剪高度不超过 100%'}),
      field(transform, 'crop_width_percent', '裁剪宽度（%）', {min: 25, max: 100, initial: 100}),
      field(transform, 'crop_height_percent', '裁剪高度（%）', {min: 25, max: 100, initial: 100}),
      field(transform, 'scale_percent', '画格缩放（%）', {min: 25, max: 100, initial: 100, hint: '缩小后在画格内居中留边，放大细节请配合裁剪'}),
      field(transform, 'rotation', '顺时针旋转（°）', {min: 0, max: 270, step: 90, initial: 0}),
      field(transform, 'brightness', '亮度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      field(transform, 'contrast', '对比度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      field(transform, 'saturation', '饱和度调整', {min: -1, max: 1, step: 0.01, initial: 0}),
      toggle('水平镜像', Boolean(transform.mirror_horizontal), enabled => { transform.mirror_horizontal = enabled; }),
      toggle('垂直镜像', Boolean(transform.mirror_vertical), enabled => { transform.mirror_vertical = enabled; })
    );
  });
  for (const id of new Set(tile.sources)) {
    const masks = masksFor(id);
    const update = () => {
      tile.sources.forEach((sourceID, index) => {
        if (sourceID === id) tile.tile_transforms[index].privacy_masks = masks;
      });
      changed();
      render();
    };
    const addMask = button('添加遮罩', () => {
      masks.push({x_percent: 0, y_percent: 0, width_percent: 20, height_percent: 20});
      update();
    });
    addMask.disabled = masks.length >= 8;
    const privacy = panel('隐私遮罩 · ' + id, '遮罩坐标以原始输入画面为基准，在裁剪之前应用。同一摄像机的所有画格共用这些遮罩。', addMask);
    for (const [index, mask] of masks.entries()) {
      const remove = button('移除遮罩', () => {
        if (!confirm('确认移除此区域的遮罩？应用后该区域将恢复可见。')) return;
        masks.splice(index, 1);
        update();
      }, 'quiet danger');
      const fields = panel('区域 ' + (index + 1), '', remove, subpanelHost(privacy));
      for (const [key, label, minimum] of [
        ['x_percent', '左侧（%）', 0], ['y_percent', '顶部（%）', 0],
        ['width_percent', '宽度（%）', 1], ['height_percent', '高度（%）', 1]
      ]) {
        const control = numberField(mask, key, label, minimum, 100);
        control.addEventListener('input', () => {
          tile.sources.forEach((sourceID, i) => {
            if (sourceID === id) tile.tile_transforms[i].privacy_masks = masks;
          });
        });
        fields.append(control);
      }
    }
  }
  panel('拼接输出', '按需启动一个 FFmpeg 进程，共享一路 H.264 视频。画面宽高取偶数且最多 1920 × 1080，帧率最高 30 fps，组合上限 62.2 百万像素/秒。默认 1280 × 720、10 fps 约 9.2 百万像素/秒。').append(
    numberField(tile, 'width', '画面宽度', 0, 1920, '最小 64，填 0 使用 1280', 2),
    numberField(tile, 'height', '画面高度', 0, 1920, '最小 64，填 0 使用 720', 2),
    numberField(tile, 'fps', '帧率（fps）', 0, 30, '填 0 使用 10'),
    numberField(tile, 'bitrate_kbps', '码率（kbit/s）', 0, 20000, '最小 64，填 0 使用 1500')
  );
}

function renderInput(source) {
  const backupConfigured = hasSecret(source, 'backup_url');
  if (backupConfigured && !source.primary_probe_seconds) source.primary_probe_seconds = 30;
  const removeBackup = backupConfigured && clearSecrets(source, ['backup_url'], '移除备用地址');
  panel('视频输入', secretHint, removeBackup).append(
    sourceIdField(source),
    field(source, 'rtsp_transport', 'RTSP 传输方式', {choices: {auto: '自动', tcp: 'TCP', udp: 'UDP'}}),
    field(source, 'url', 'RTSP / RTSPS 地址', {secret: true, placeholder: '${CAMERA_RTSP_URL}', wide: true}),
    field(source, 'backup_url', '备用 RTSP / RTSPS 地址（可选）', {secret: true, placeholder: '${CAMERA_BACKUP_URL}', wide: true}),
    field(source, 'rtsp_listen_ip', 'RTSP 出口地址', {hint: '填写本机网卡 IP，留空由系统选择。'}),
    field(source, 'keyframe_request', '主动请求关键帧', {choices: {
      off: '关闭', auto: '自动 · 按摄像机声明选择', pli: 'RTCP PLI', fir: 'RTCP FIR'
    }, hint: '需摄像机支持。同一路共享请求，每秒最多一次，每轮最多三次，收到关键帧后停止。'})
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
  if (backupConfigured) timing.append(numberField(source, 'primary_probe_seconds', '主路恢复探测间隔（秒）', 5, 3600, '备用流工作期间只发送 RTSP DESCRIBE，不播放第二路媒体。默认 30 秒。'));
  const backupInput = $('page').querySelector('[data-field=backup_url]');
  backupInput?.addEventListener('input', () => {
    const probe = timing.querySelector('[data-field=primary_probe_seconds]');
    if (hasSecret(source, 'backup_url') && !probe) {
      if (!source.primary_probe_seconds) source.primary_probe_seconds = 30;
      timing.append(numberField(source, 'primary_probe_seconds', '主路恢复探测间隔（秒）', 5, 3600,
        '备用流工作期间只发送 RTSP DESCRIBE，不播放第二路媒体。默认 30 秒。'));
    } else if (!hasSecret(source, 'backup_url')) {
      probe?.closest('label')?.remove();
    }
  });
  if (source.on_demand) timing.append(numberField(source, 'idle_timeout_seconds', '空闲等待（秒）', 1, 3600));
}

function renderQueue(source) {
  panel('队列与会话').append(
    numberField(source, 'queue_size', '每个会话的队列长度（帧）', 1, 1024, '范围 1 至 1024'),
    numberField(source, 'queue_max_kib', '每个队列的容量上限（KiB）', 0, 1048576, '填 0 使用 2048 KiB 默认值。单个大关键帧可额外占用最多 8 MiB'),
    numberField(source, 'queue_max_ms', '队列时长上限（毫秒）', 0, 60000, '填 0 使用 500 ms 默认值。只计算网关应用层排队时间'),
    numberField(source, 'max_sessions', '最大并发会话数', 0, 65535, '填 0 不限制会话数'),
    numberField(source, 'ps_mux_rate_kbps', 'PS 声明复用速率（kbit/s）', 0, 1677721, '填 0 使用兼容值。只写入 PS 头，实际码率由摄像机决定。')
  );
  if (!source.composite) {
    const history = source.history || {};
    const enabled = history.enabled === true;
    const toggleHistory = toggle('启用内存历史索引', enabled, checked => {
      if (checked) source.history = {enabled: true, seconds: 30, max_mib: 64, max_frames: 5000};
      else delete source.history;
      changed();
      render();
    });
    const historyPanel = panel('事故上下文历史', '只保留编码访问单元的有界内存索引，默认关闭。API 只返回脱敏的关键帧、时间戳和字节元数据，不回显视频负载。', toggleHistory);
    if (enabled) {
      historyPanel.append(
        numberField(history, 'seconds', '保留时长（秒）', 1, 3600),
        numberField(history, 'max_mib', '内存上限（MiB）', 1, 1024),
        numberField(history, 'max_frames', '帧数上限', 1, 100000)
      );
    }
  }
  renderRecording(source);
}

function renderRecording(source, parent = page) {
  if (recordingEnabled) {
    const recording = source.recording || {};
    const recordingOn = recording.loop_segment_seconds > 0 || recording.post_event_seconds > 0;
    const recordingToggle = toggle('启用本地录像', recordingOn, enabled => {
      if (!enabled && !confirm('保存后会停止循环录像与事件录像。已有录像文件会按保留策略留在磁盘。确认关闭？')) return false;
      source.recording = enabled ? {directory: '', loop_segment_seconds: 60, pre_event_seconds: 30, post_event_seconds: 30, ring_max_mib: 64, max_mib: 1024, max_files: 64, retention_hours: 168} : {};
      changed();
      render();
    });
    const recordingPanel = panel('本地循环与事件录像', '程序流复用 PS 写入，不转码。目录需为当前系统的绝对路径；启用后占用一个媒体会话。', recordingToggle, parent);
    if (recordingOn) {
      recordingPanel.append(
        field(recording, 'directory', '录像目录', {wide: true, required: true, placeholder: '${CAMERA_1_RECORDING_DIR}', hint: '填写网关所在操作系统的绝对路径。'}),
        numberField(recording, 'loop_segment_seconds', '循环分段时长（秒）', 0, 86400, '填 0 关闭循环录像'),
        numberField(recording, 'pre_event_seconds', '事件前缓存时长（秒）', 0, 86400),
        numberField(recording, 'post_event_seconds', '事件后录制时长（秒）', 0, 86400, '填 0 关闭事件录像'),
        numberField(recording, 'ring_max_mib', '预录缓存上限（MiB）', 0, 1024),
        numberField(recording, 'max_mib', '磁盘空间上限（MiB）', 1, 1048576),
        numberField(recording, 'max_files', '文件数上限', 1, 100000),
        numberField(recording, 'retention_hours', '最大保留时间（小时）', 0, 87600, '填 0 只按空间和文件数清理')
      );
    }
  }
}

function renderVirtualChannels(source) {
  source.virtual_channels ||= [];
  const add = button('新增虚拟通道', () => {
    let n = source.virtual_channels.length + 1;
    while (source.virtual_channels.some(channel => channel.id === 'channel-' + n)) n++;
    source.virtual_channels.push({id: 'channel-' + n, x: 0, y: 0, width: 640, height: 360, output_width: 640, output_height: 360});
    changed();
    render();
  });
  const section = panel('虚拟通道', '将同一视频源裁剪为多个视角。可为每个视角设置处理模板和独立的 RTSP、GB28181 输出。', add);
  for (const [index, channel] of source.virtual_channels.entries()) {
    let previousID = channel.id;
    const remove = button('删除', () => {
      source.virtual_channels.splice(index, 1);
      for (const target of source.targets) if (target.virtual_channels) target.virtual_channels = target.virtual_channels.filter(id => id !== channel.id);
      changed();
      render();
    }, 'quiet danger');
    const filterChoices = {'': '原画裁剪'};
    for (const filter of config.filters) filterChoices[filter.id] = filter.id;
    channel.rtsp_outputs ||= [];
    const addRTSP = button('新增 RTSP 输出', () => {
      channel.rtsp_outputs.push({path: '/virtual/' + (channel.id || 'channel')});
      changed();
      render();
    });
    const details = element('details', 'virtual-channel wide');
    details.open = source.virtual_channels.length === 1;
    details.append(element('summary', '', channel.name || channel.id || '通道 ' + (index + 1)));
    const card = element('div', 'grid');
    details.append(card);
    const controls = row(remove);
    controls.classList.add('wide');
    card.append(controls,
      field(channel, 'id', '通道 ID', {required: true, placeholder: 'detail-01', rename: () => {
        for (const target of source.targets) if (target.virtual_channels) target.virtual_channels = target.virtual_channels.map(id => id === previousID ? channel.id : id);
        previousID = channel.id;
      }}),
      field(channel, 'name', '显示名称', {placeholder: '细节视角'}),
      field(channel, 'channel_id', 'Catalog 通道 ID（可选）', {placeholder: '设备通道-细节'}),
      numberField(channel, 'x', '裁剪左侧 X（像素）', 0, 8192, '必须为偶数'),
      numberField(channel, 'y', '裁剪顶部 Y（像素）', 0, 8192, '必须为偶数'),
      numberField(channel, 'width', '裁剪宽度（像素）', 16, 8192, '必须为偶数'),
      numberField(channel, 'height', '裁剪高度（像素）', 16, 8192, '必须为偶数'),
      numberField(channel, 'output_width', '输出宽度（像素）', 0, 8192, '填 0 保留裁剪尺寸，必须为偶数'),
      numberField(channel, 'output_height', '输出高度（像素）', 0, 8192, '填 0 保留裁剪尺寸，必须为偶数'),
      field(channel, 'filter', '处理模板', {choices: filterChoices, hint: '可选。模板会在 crop 后处理，仍复用同一输入。'}), addRTSP);
    channel.targets ||= [];
    const addTarget = button('新增 GB 目标', () => {
      channel.targets.push(newTarget());
      changed();
      render();
    });
    const targetPanel = panel('GB28181 目标', '为此通道配置独立的平台注册。', addTarget, subpanelHost(card));
    for (const [targetIndex, target] of channel.targets.entries()) {
      const removeTarget = button('删除目标', () => { channel.targets.splice(targetIndex, 1); changed(); render(); }, 'quiet danger');
      panel(target.id || '目标 ' + (targetIndex + 1), '', removeTarget, subpanelHost(targetPanel)).append(
        field(target, 'id', '目标 ID', {required: true}), field(target, 'server', 'SIP 服务器', {required: true}),
        field(target, 'server_id', '平台 ID', {required: true}), field(target, 'domain', 'SIP 域', {required: true}),
        field(target, 'device_id', '设备 ID', {required: true}), field(target, 'channel_id', '通道 ID', {required: true}),
        field(target, 'username', '用户名', {secret: true, required: true}), field(target, 'password', '密码', {secret: true, required: true}),
        field(target, 'registration_id', '注册身份（可选）'), numberField(target, 'register_expires_seconds', '注册有效期（秒）', 60, 86400),
        numberField(target, 'keepalive_seconds', 'Keepalive（秒）', 5, 3600));
    }
    for (const [outputIndex, output] of channel.rtsp_outputs.entries()) {
      const removeOutput = button('删除输出', () => {
        channel.rtsp_outputs.splice(outputIndex, 1);
        changed();
        render();
      }, 'quiet danger');
      panel('RTSP 输出 ' + (outputIndex + 1), '', removeOutput, subpanelHost(card)).append(
        field(output, 'path', '本地拉流路径', {required: true, placeholder: '/virtual/detail'}),
        field(output, 'username', '用户名', {secret: true}),
        field(output, 'password', '密码', {secret: true}));
    }
    if (recordingEnabled) renderRecording(channel, subpanelHost(card));
    section.append(details);
  }
  if (!source.virtual_channels.length) section.append(element('p', 'description', '尚未创建虚拟通道。'));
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
    page.append(row(element('p', 'description', '仅使用 RTSP 输出时可以留空。'), add));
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
    field(target, 'media_ips', '独立媒体服务器 IPv4', {list: true, wide: true, placeholder: '多个地址以逗号或换行分隔', hint: '平台将 RTP 发往其他主机时，请填写已确认的媒体地址。留空仅允许信令服务器地址。'})
  );
  const device = panel('设备与通道', '同一注册服务器下，各目标的设备、通道和注册标识需要彼此区分。');
  device.append(
    field(target, 'device_id', '设备 ID'),
    field(target, 'channel_id', '通道 ID'),
    field(target, 'registration_id', '注册 ID', {placeholder: '默认使用设备 ID'}),
    field(target, 'name', '通道名称', {placeholder: '默认使用通道 ID'}),
    field(target, 'stream_mode', '点播起始方式', {choices: {auto: '自动 · 等待下一关键帧', main: '主码流 · 就绪后立即发送'}})
  );
  if (filterEnabled) {
    device.append(filterField(target));
    const channels = (source.virtual_channels || []).filter(channel => channel.channel_id);
    if (channels.length) {
      const catalog = panel('附加目录通道', '平台共用当前注册身份。选中的虚拟通道可通过各自的通道 ID 点播。');
      for (const channel of channels) {
        catalog.append(toggle(channel.name || channel.id, target.virtual_channels?.includes(channel.id), enabled => {
          const items = target.virtual_channels || [];
          target.virtual_channels = enabled ? [...items, channel.id] : items.filter(id => id !== channel.id);
        }));
      }
    }
  }
  renderTargetSchedule(target);
  const registration = panel('注册与认证', secretHint);
  credentials(registration, target, 'GB28181');
  registration.append(
    numberField(target, 'register_expires_seconds', '注册有效期（秒）', 60, 86400),
    numberField(target, 'keepalive_seconds', '心跳间隔（秒）', 5, 3600)
  );
}

function renderTargetSchedule(target) {
  const schedule = target.schedule;
  const enabled = Boolean(schedule);
  const control = toggle('按时段启用推流', enabled, checked => {
    if (checked) {
      target.schedule = newSchedule();
    } else {
      delete target.schedule;
    }
    render();
  });
  const grid = panel('定时推流', '启用后仅在时段内注册和接受点播，结束时关闭会话。', control);
  if (enabled) scheduleFields(grid, schedule);
}

function newSchedule() {
  return {time_zone: 'Asia/Shanghai', start: '08:00', end: '20:00',
    days: ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'], include_dates: [], exclude_dates: []};
}

function validLocalDate(value) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value || '')) return false;
  const date = new Date(value + 'T00:00:00Z');
  return !Number.isNaN(date.getTime()) && date.toISOString().slice(0, 10) === value;
}

function invalidSchedule(schedule) {
  if (!schedule?.time_zone?.trim() || !schedule.start || !schedule.end || schedule.start === schedule.end) return true;
  const days = schedule.days || [];
  const include = schedule.include_dates || [];
  const exclude = schedule.exclude_dates || [];
  if (!days.length && !include.length) return true;
  if (!Array.isArray(days) || !Array.isArray(include) || !Array.isArray(exclude) || include.length > 64 || exclude.length > 64) return true;
  const validList = values => values.every(validLocalDate) && new Set(values).size === values.length;
  if (!validList(include) || !validList(exclude)) return true;
  const excluded = new Set(exclude);
  return include.some(date => excluded.has(date));
}

function scheduleDateList(schedule, key, title, hint) {
  const group = element('fieldset', 'weekday-field wide');
  const legend = element('legend', '', title);
  const content = element('div', 'grid');
  const description = element('small', '', hint);
  group.append(legend, description, content);

  function refresh() {
    content.replaceChildren();
    const dates = schedule[key] || (schedule[key] = []);
    dates.forEach((value, index) => {
      const input = element('input');
      input.type = 'date';
      input.value = value;
      input.required = true;
      input.setAttribute('aria-label', title + ' ' + (index + 1));
      input.onchange = () => {
        dates[index] = input.value;
        changed();
      };
      const remove = button('移除日期', () => {
        dates.splice(index, 1);
        changed();
        refresh();
      }, 'quiet danger');
      content.append(row(input, remove));
    });
    const add = button('添加日期', () => {
      dates.push('');
      changed();
      refresh();
      content.querySelectorAll('input[type=date]').item(dates.length - 1)?.focus();
    }, 'quiet');
    add.disabled = dates.length >= 64;
    content.append(add);
  }

  refresh();
  return group;
}

function scheduleFields(grid, schedule) {
  grid.append(
    field(schedule, 'time_zone', '时区（IANA）', {required: true, placeholder: 'Asia/Shanghai', hint: '例如 Asia/Shanghai 或 America/Los_Angeles。'}),
    field(schedule, 'start', '开始时间', {type: 'time', required: true}),
    field(schedule, 'end', '结束时间', {type: 'time', required: true})
  );
  const weekdays = [
    ['mon', '周一'], ['tue', '周二'], ['wed', '周三'], ['thu', '周四'],
    ['fri', '周五'], ['sat', '周六'], ['sun', '周日']
  ];
  const group = element('fieldset', 'weekday-field wide');
  group.append(element('legend', '', '生效星期'));
  const choices = element('div', 'weekday-options');
  for (const [day, label] of weekdays) {
    const item = element('label', 'weekday-option');
    const input = element('input');
    input.type = 'checkbox';
    input.value = day;
    input.checked = schedule.days?.includes(day) || false;
    input.onchange = () => {
      const selected = weekdays.filter(([value]) =>
        value === day ? input.checked : schedule.days?.includes(value)
      ).map(([value]) => value);
      schedule.days = selected;
      changed();
    };
    item.append(input, document.createTextNode(label));
    choices.append(item);
  }
  group.append(choices, element('small', '', '至少选择一个星期或额外日期。结束时间早于开始时间时跨午夜，以开始日期为准。'));
  grid.append(group,
    scheduleDateList(schedule, 'include_dates', '额外生效日期', 'ISO 日期按上方 IANA 时区的当地日历解释，可让未选星期的单日也运行。最多 64 天。'),
    scheduleDateList(schedule, 'exclude_dates', '停用日期', '停用日期优先于星期和额外生效日期。跨午夜窗口按开始日期决定是否排除。最多 64 天。'));
}

function renderOutputs(source) {
  const outputs = source.rtsp_outputs;
  const add = output => {
    outputIndex = outputs.push(output) - 1;
    changed();
    render();
    page.querySelector('input').focus();
  };
  const tools = row(button('新增拉流路径', () => add({path: ''})), button('新增主动发布', () => add({publish_url: ''})));
  tools.classList.add('outputs');
  page.append(tools);
  const output = outputs[outputIndex];
  if (!output) {
    page.append(element('p', 'description', '提供本地路径供客户端拉流，或主动发布到远端 RTSP 服务器。两种输出可同时使用。'));
    return;
  }
  const selector = element('select');
  selector.setAttribute('aria-label', '选择 RTSP 输出');
  function updateNames() {
    selector.replaceChildren();
    outputs.forEach((entry, i) => {
      const name = Object.hasOwn(entry, 'path') ? entry.path || '新拉流路径' : '主动发布';
      selector.add(new Option((i + 1) + ' · ' + name, i));
    });
    selector.selectedIndex = outputIndex;
  }
  updateNames();
  selector.onchange = () => {
    outputIndex = selector.selectedIndex;
    render();
  };
  tools.prepend(selector);
  const remove = button('删除输出', () => {
    if (!confirm('删除本条 RTSP 输出和关联的凭据？保存后生效。')) return;
    outputs.splice(outputIndex, 1);
    outputIndex = Math.max(0, outputIndex - 1);
    changed();
    render();
  }, 'quiet danger');
  const pull = Object.hasOwn(output, 'path');
  const grid = panel(pull ? '拉流路径' : '主动发布', secretHint, remove);
  if (pull) {
    grid.append(field(output, 'path', '路径', {placeholder: '/live/cam', rename: updateNames,
      hint: '监听地址 ' + (config.rtsp_listen || '127.0.0.1:8554') + '，可在「网络与日志」中修改。'}));
  } else {
    grid.append(field(output, 'publish_url', '发布地址', {secret: true, placeholder: '${RTSP_PUBLISH_URL}'}));
  }
  if (filterEnabled) grid.append(filterField(output));
  const removeLogin = !pull && (hasSecret(output, 'username') || hasSecret(output, 'password')) &&
    clearSecrets(output, ['username', 'password'], '移除独立账号');
  const auth = panel(pull ? '拉流认证' : '发布认证', pull ? '用户名和密码均必填。' : '发布地址已包含凭据时，请留空或移除原有独立账号。', removeLogin);
  credentials(auth, output, 'RTSP');
}

function outputCount(source) {
  return source.targets.length + source.rtsp_outputs.length + source.srt_outputs.length + source.whip_outputs.length;
}

function renderWHIPOutputs(source) {
  const outputs = source.whip_outputs;
  const add = () => {
    whipOutputIndex = outputs.push({url: ''}) - 1;
    changed();
    render();
    page.querySelector('input').focus();
  };
  page.append(row(button('新增 WHIP 发布', add)));
  const output = outputs[whipOutputIndex];
  if (!output) {
    page.append(element('p', 'description', '以 WHIP/WebRTC 发布源 H.264 或 H.265 视频，并可选发布 8 kHz 单声道 G.711 A-law 或 μ-law 音频。其他音频采样率或声道数不支持。'));
    return;
  }
  const selector = element('select');
  selector.setAttribute('aria-label', '选择 WHIP 输出');
  outputs.forEach((entry, index) => selector.add(new Option(`${index + 1} · WHIP 发布`, index)));
  selector.selectedIndex = whipOutputIndex;
  selector.onchange = () => {
    whipOutputIndex = selector.selectedIndex;
    render();
  };
  const remove = button('删除输出', () => {
    if (!confirm('删除本条 WHIP 输出和关联地址？保存后生效。')) return;
    outputs.splice(whipOutputIndex, 1);
    whipOutputIndex = Math.max(0, whipOutputIndex - 1);
    changed();
    render();
  }, 'quiet danger');
  const clearURL = hasSecret(output, 'url') && clearSecrets(output, ['url'], '移除 URL');
  const tools = row(selector, remove);
  if (clearURL) tools.insertBefore(clearURL, remove);
  panel('WHIP 发布', '输入完整 HTTP(S) WHIP 地址，可将带 token 的 URL 放入环境变量。支持源 H.264/H.265 视频和可选 8 kHz 单声道 G.711 A-law/μ-law 音频，接收端 SDP 必须接受对应编码。当前使用完整 ICE gathering，不配置 STUN/TURN 或 trickle ICE。', tools).append(
    field(output, 'url', 'WHIP 地址', {secret: true, placeholder: '${WHIP_OUTPUT_URL}', wide: true}),
    filterField(output)
  );
}

function renderSRTOutputs(source) {
  const outputs = source.srt_outputs;
  const add = () => {
    srtOutputIndex = outputs.push({url: ''}) - 1;
    changed();
    render();
    page.querySelector('input').focus();
  };
  page.append(row(button('新增 SRT 发布', add)));
  const output = outputs[srtOutputIndex];
  if (!output) {
    page.append(element('p', 'description', '把同一摄像机的视频以 MPEG-TS 通过 SRT 主动发布到接收端，支持 H.264/H.265 和可选 8 kHz 单声道 G.711 A-law/μ-law。G.711 使用 StreamBridge 私有 MPEG-TS 映射，接收端需识别 G711 注册描述符及其扩展字段，否则可能忽略音频。SRT URL 按敏感信息隐藏。'));
    return;
  }
  const selector = element('select');
  selector.setAttribute('aria-label', '选择 SRT 输出');
  outputs.forEach((entry, i) => selector.add(new Option((i + 1) + ' · SRT 发布', i)));
  selector.selectedIndex = srtOutputIndex;
  selector.onchange = () => {
    srtOutputIndex = selector.selectedIndex;
    render();
  };
  const remove = button('删除输出', () => {
    if (!confirm('删除本条 SRT 输出和关联地址？保存后生效。')) return;
    outputs.splice(srtOutputIndex, 1);
    srtOutputIndex = Math.max(0, srtOutputIndex - 1);
    changed();
    render();
  }, 'quiet danger');
  const clearURL = hasSecret(output, 'url') && clearSecrets(output, ['url'], '移除 URL');
  const tools = row(selector, remove);
  if (clearURL) tools.insertBefore(clearURL, remove);
  panel('SRT 发布', '格式为 srt://主机:端口，可在查询参数中设置 SRT passphrase。URL 可能包含密钥，保存后留空会保留原值。', tools).append(
    field(output, 'url', 'SRT 发布 URL', {secret: true, placeholder: '${SRT_OUTPUT_URL}', wide: true}),
    filterField(output)
  );
}

function renderSource() {
  const source = config.sources[sourceIndex];
  if (!source) {
    const empty = element('section', 'panel empty');
    empty.append(element('h1', '', '添加第一台摄像机'),
      element('p', 'description', '填写 RTSP 输入，添加 GB28181 目标或 RTSP 输出。'),
      button('新增摄像机', addSource, 'primary'));
    page.append(empty);
    return;
  }
  const heading = element('h1', '', source.id || '新摄像机');
  heading.id = 'source-name';
  const remove = button(source.composite ? '删除拼接源' : '删除摄像机', () => {
    const dependency = config.sources.find(entry => entry.composite?.sources.includes(source.id));
    if (dependency) {
      message('请先从拼接源「' + dependency.id + '」中移除这台摄像机。', 'error');
      return;
    }
    if (!confirm(`删除来源「${heading.textContent}」和关联的 ${outputCount(source)} 个输出？保存后生效。`)) return;
    config.sources.splice(sourceIndex, 1);
    changed();
    navigate('source', Math.max(0, sourceIndex - 1));
  }, 'quiet danger');
  const titleRow = row(heading, remove);
  titleRow.classList.add('source-heading');
  page.append(titleRow);
  const tabs = element('nav', 'tabs');
  tabs.setAttribute('aria-label', '摄像机配置');
  const sections = {
    input: source.composite ? '拼接设置' : '输入与重连', targets: `GB28181 目标 (${source.targets.length})`,
    outputs: `RTSP 输出 (${source.rtsp_outputs.length})`,
    srt: `SRT 输出 (${source.srt_outputs.length})`,
    whip: `WHIP 输出 (${source.whip_outputs.length})`
  };
  if (!filterEnabled) {
    delete sections.srt;
    delete sections.whip;
  }
  if (filterEnabled && !source.composite) sections.virtual = '虚拟通道 (' + (source.virtual_channels?.length || 0) + ')';
  if (onvifEnabled && !source.composite) sections.onvif = 'ONVIF';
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
  else if (tab === 'outputs') renderOutputs(source);
  else if (tab === 'srt') renderSRTOutputs(source);
  else if (tab === 'whip') renderWHIPOutputs(source);
  else if (tab === 'onvif') renderOnvif(source);
  else if (tab === 'virtual') renderVirtualChannels(source);
  else {
    if (source.composite) renderComposite(source);
    else renderInput(source);
    renderQueue(source);
  }
}

function renderSidebar() {
  if (readOnlyMode && !monitorScreens.includes(screen)) screen = 'status';
  const monitorAvailable = !monitorRole && (readOnlyMode || !$('reload').hidden);
  for (const name of ['network', 'branding', ...monitorScreens, 'filters', 'director', 'digital-view', 'history', 'workflow', 'variables']) {
    const monitoringScreen = monitorScreens.includes(name);
    $(name).hidden = readOnlyMode && !monitoringScreen || monitoringScreen && name !== 'status' && !monitorAvailable ||
      ['filters', 'director', 'digital-view'].includes(name) && !filterEnabled || ['workflow', 'variables'].includes(name) && !variablesEnabled;
    $(name).setAttribute('aria-current', screen === name ? 'page' : 'false');
  }
  for (const group of $('sidebar').querySelectorAll('.nav-group')) {
    group.hidden = !group.querySelector('button:not([hidden])');
  }
  $('sidebar').querySelector('.list-title').hidden = readOnlyMode;
  $('sidebar').querySelector('.nav-search').hidden = readOnlyMode;
  $('sources').hidden = readOnlyMode;
  $('add-source').hidden = readOnlyMode;
  $('add-composite').hidden = readOnlyMode || !filterEnabled;
  $('more-toggle').hidden = readOnlyMode;
  $('config-tools').hidden = readOnlyMode;
  $('save').hidden = readOnlyMode;
  $('edit-state').title = monitorRole === 'observer' ? '仅查看授权范围内的运行指标' : readOnlyMode ? '只读账号可查看监控数据和预览' : '';
  $('workspace').classList.toggle('viewer', readOnlyMode);
  if (!filterEnabled && ['filters', 'director', 'digital-view'].includes(screen)) screen = 'status';
  $('source-title').textContent = `视频源 (${config.sources.length})`;
  $('sources').replaceChildren();
  config.sources.forEach((source, index) => {
    const node = button('', () => navigate('source', index));
    const title = element('span', 'ellipsis', source.id || `新摄像机 ${index + 1}`);
    title.title = title.textContent;
    node.append(element('span', source.composite ? 'stack' : 'cam-icon'), title, element('small', '', `${outputCount(source)} 输出`));
    if (screen === 'source' && index === sourceIndex) node.setAttribute('aria-current', 'page');
    $('sources').append(node);
  });
}

function render() {
  closeBrandingEditor();
  closeWorkflow();
  closeFilterEditor();
  closeDirectorEditor();
  closeVariables();
  stopDigitalViewCruise();
  stopPolling();
  renderSidebar();
  page.closest('.content').classList.toggle('director-content', screen === 'director');
  page.dataset.screen = screen;
  if (preview && preview.screen !== screen) stopPreview();
  page.replaceChildren();
  if (monitoring()) renderStatus();
  else if (screen === 'history') renderHistory();
  else if (screen === 'filters') renderFilters();
  else if (screen === 'director') renderSceneDirector();
  else if (screen === 'digital-view') renderDigitalView();
  else if (screen === 'variables') renderVariables();
  else if (screen === 'workflow') renderWorkflow();
  else if (screen === 'network') renderNetwork();
  else if (screen === 'branding') renderBranding();
  else renderSource();
  refreshDraftPreview();
}

function navigate(next, index = 0, section = 'input', target = 0) {
  if (monitorRole && next !== 'status') return;
  if (readOnlyMode && !monitorScreens.includes(next)) return;
  closeMenus();
  message('');
  screen = next;
  sourceIndex = index;
  targetIndex = target;
  outputIndex = srtOutputIndex = whipOutputIndex = 0;
  tab = section;
  render();
  window.scrollTo(0, 0);
}

function addSource() {
  const index = config.sources.push(newSource()) - 1;
  changed();
  navigate('source', index);
  page.querySelector('input').focus();
}

$('add-source').onclick = addSource;
$('add-composite').onclick = addComposite;
$('branding').onclick = () => navigate('branding');
$('network').onclick = () => navigate('network');
$('filters').onclick = () => navigate('filters', sourceIndex);
$('director').onclick = () => navigate('director', sourceIndex);
$('digital-view').onclick = () => navigate('digital-view', sourceIndex);
$('variables').onclick = () => navigate('variables');
$('workflow').onclick = () => navigate('workflow');
for (const name of [...monitorScreens, 'history']) $(name).onclick = () => navigate(name);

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
  else if (config && monitoring() && !$('workspace').inert) startPolling();
});

function renderStatus() {
  const tools = row(button('立即刷新', refreshStatus));
  if (!$('reload').hidden) tools.prepend(button('下载诊断', () => action('diagnostics')));
  const header = row(element('h1', '', $(screen).textContent), tools);
  header.classList.add('status-heading');
  page.append(header);
  const info = element('p', 'description', '正在读取网关状态…');
  info.id = 'updated';
  const container = element('div');
  container.id = 'live';
  page.append(info);
  if (screen === 'status') page.append(previewPanel());
  page.append(container);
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
    const uptime = result.running && result.uptime_seconds != null ? `运行 ${duration(result.uptime_seconds)} · ` : '';
    $('updated').textContent = uptime + `每 5 秒自动刷新 · 上次更新 ${new Date().toLocaleTimeString('zh-CN', {hour12: false})}`;
    sampleResources(result);
    if (screen === 'resources') showResources(result);
    else if (screen === 'playbacks') showPlaybacks(result);
    else if (screen === 'topology') showTopology(result);
    else showStatus(result);
  } catch (error) {
    if (signal.aborted) return;
    if (error.status === 401) lock('编辑码已失效，请重新登录。');
    else $('updated').textContent = `状态更新失败，5 秒后重试。${error.message}`;
  } finally {
    if (statusRequest === requestController) statusRequest = undefined;
  }
}

function metric(label, value, hint) {
  const block = element('div', 'metric');
  const caption = element('small', '', label);
  if (hint) block.title = hint;
  block.append(caption, element('strong', '', String(value)));
  return block;
}

const sourcePTSHelp = '扩展视频媒体时间戳，不是运行时长。90 kHz 表示每秒 90,000 个时钟刻度；连接时长单独显示。对外 RTP 时间戳使用低 32 位，约每 13 小时 15 分 22 秒回绕。';
const rtpTimestampHelp = '目标 RTP 视频时间戳（90 kHz）为低 32 位，约每 13 小时 15 分 22 秒回绕。';

function stateBadge(state, isTarget = false) {
  const labels = {
    idle: '按需待机', connecting: '正在连接', streaming: '拉流中', retrying: isTarget ? '注册重试中' : '输入重连中',
    scheduled: '时段外', waiting_keyframe: '等待关键帧', registering: '注册中', registered: '已注册',
    unavailable: '当前不可用', encoding: '编码中', queued: '等待编码', standby: '占位画面'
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
  if (source.oversized_frames > 0) issues.push(`已有 ${source.oversized_frames} 帧达到或超过队列字节预算。随机访问关键帧可单独保留，普通帧仍遵守队列限制。`);
  if (source.oversized_access_units > 0) issues.push(`已丢弃 ${source.oversized_access_units} 个超过 8 MiB 上限的访问单元，并等待可解码随机访问帧恢复。`);
  if (source.targets?.some(target => target.state === 'retrying')) {
    issues.push('注册重试时请检查服务器地址、SIP 域、注册 ID 和认证信息。');
  }
  if (source.targets?.some(target => target.state === 'registering')) {
    issues.push('若长时间处于注册中，请检查 SIP 监听地址和 UDP 端口的可达性。');
  }
  return issues.join(' ');
}

async function triggerEventRecording(source) {
  try {
    const response = await fetch('/api/recording/trigger', {
      method: 'POST', headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/json'},
      body: JSON.stringify({source}), cache: 'no-store', redirect: 'error'
    });
    if (!response.ok) {
      if (response.status === 401) return lock('编辑码已失效，请重新登录。');
      const result = await response.json().catch(() => ({}));
      throw new Error(result.error || '事件录像触发失败。');
    }
    message('已接受事件录像触发。', 'success');
  } catch (error) {
    message(error.message || '无法触发事件录像。', 'error');
  }
}

function duration(seconds = 0) {
  const minutes = Math.floor(seconds / 60);
  return `${Math.floor(minutes / 60)} 时 ${minutes % 60} 分 ${seconds % 60} 秒`;
}

function signalSummary(target) {
  const row = element('div', 'output-progress signaling');
  row.append(element('span', '', '累计 INVITE ' + (target.invites || 0) + ' · 接受 ' + (target.accepted_invites || 0) +
    ' · 拒绝 ' + (target.rejected_invites || 0) + ' · 收到 ACK ' + (target.confirmed_calls || 0)));
  if (target.pending_acks) row.append(element('span', '', '等待 ACK ' + target.pending_acks));
  if (target.ack_timeouts) row.append(element('span', 'danger', 'ACK 超时 ' + target.ack_timeouts));
  if (target.media_errors) row.append(element('span', 'danger', '媒体发送失败 ' + target.media_errors));
  if (target.last_rejection) {
    const reasons = {identity: '身份无效', unknown_dialog: '对话不存在', pending: '重复邀请', cancelled: '平台取消',
      sdp: 'SDP 格式不支持', media_ip: '媒体 IP 不在允许列表，请核对独立媒体地址',
      rtp_unavailable: '无法创建 RTP 会话', response_failed: '响应发送失败'};
    const when = new Date(target.last_reject_unix * 1000).toLocaleString('zh-CN', {hour12: false});
    row.append(element('span', 'danger', '上次拒绝 ' + when + ' · ' + (reasons[target.last_rejection] || target.last_rejection)));
  }
  return row;
}

async function showSourceHistory(sourceID, offsetSeconds = 0) {
  try {
    const response = await fetch('/api/source-history?source=' + encodeURIComponent(sourceID) + '&seconds=10&offset_seconds=' + offsetSeconds, {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error'
    });
    const result = await response.json().catch(() => ({}));
    if (!response.ok) {
      const error = new Error(result.error || '历史索引不可用。');
      error.status = response.status;
      throw error;
    }
    const frames = result.frames || [];
    const keyframes = frames.filter(frame => frame.random).length;
    const period = offsetSeconds === 0 ? '最近 10 秒' : '距今 ' + (offsetSeconds + 10) + ' 至 ' + offsetSeconds + ' 秒';
    message(sourceID + ' ' + period + ' 索引 ' + frames.length + ' 帧，关键帧 ' + keyframes + '，仅返回元数据。', 'success');
  } catch (error) {
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    message(error.message || '历史索引读取失败。', 'error');
  }
}

async function downloadSourceHistory(sourceID, offsetSeconds = 0) {
  try {
    const response = await fetch('/api/source-history/replay?source=' + encodeURIComponent(sourceID) + '&seconds=10&offset_seconds=' + offsetSeconds, {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error'
    });
    if (response.status === 204) {
      message(sourceID + ' 暂无可回放的历史帧。', 'error');
      return;
    }
    if (!response.ok) {
      const result = await response.json().catch(() => ({}));
      const error = new Error(result.error || '历史回放导出失败。');
      error.status = response.status;
      throw error;
    }
    const blob = await response.blob();
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement('a');
    anchor.href = url;
    anchor.download = 'streambridge-history-' + (offsetSeconds ? offsetSeconds + 's-ago' : 'recent') + '.ps';
    document.body.append(anchor);
    anchor.click();
    anchor.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
    message(sourceID + (offsetSeconds ? ' 距今 ' + (offsetSeconds + 10) + ' 至 ' + offsetSeconds + ' 秒' : ' 最近 10 秒') + '历史已导出。', 'success');
  } catch (error) {
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    message(error.message || '历史回放导出失败。', 'error');
  }
}

function liveSource(source, findings = [], recording = {}) {
  const block = element('section', 'panel source-status');
  block.dataset.source = source.id;
  const identity = element('h2', '', source.id);
  const stats = element('div', 'stats');
  const ptsHelpID = 'source-pts-help-' + source.id;
  const ptsLabel = metric('扩展视频 PTS（90 kHz）', source.pts_90k || 0, sourcePTSHelp);
  ptsLabel.querySelector('small').setAttribute('aria-describedby', ptsHelpID);
  const statItems = [
    inputMetric(source, 'fps', '输入帧率', 'fps'), inputMetric(source, 'kbps', '输入码率', 'kbps'),
    metric('连接时长', duration(source.connected_seconds)), ptsLabel,
    metric('关键帧请求', source.keyframe_requests || 0, 'RTCP 写入成功次数，含重试。相机是否返回关键帧需结合实际视频判断。'),
    metric('最近一帧', source.last_frame_seconds < 0 ? '未收到' : `${source.last_frame_seconds} 秒前`),
    metric('当前会话', source.sessions), metric('累计重试', source.retries),
    metric('累计丢包', source.lost_packets), metric('队列累计溢出', source.overflows),
    Object.assign(element('span', 'visually-hidden', sourcePTSHelp), {id: ptsHelpID})
  ].filter(Boolean);
  stats.append(...statItems);
  const details = [source.using_backup && '正在使用备用地址', source.video_codec,
    source.primary_probe_attempts && '主路探测 ' + source.primary_probe_attempts + ' 次 · 失败 ' + (source.primary_probe_failures || 0) + ' 次',
    source.primary_probe_last_success_unix_ms && '上次主路探测成功 ' + new Date(source.primary_probe_last_success_unix_ms).toLocaleTimeString(),
    source.history_frames && '历史索引 ' + source.history_frames + ' 帧 · ' + Math.ceil((source.history_bytes || 0) / 1048576) + ' MiB',
    source.width && source.height && `${source.width} × ${source.height}`,
    source.bit_depth && source.bit_depth + ' bit', source.gop_frames && 'GOP ' + source.gop_frames + ' 帧',
    source.max_input_gap_ms && '最长输入间隔 ' + source.max_input_gap_ms + ' ms'];
  const index = config.sources.findIndex(item => item.id === source.id);
  const controls = row(button('预览', () => startPreview(source.id)));
  controls.classList.add('source-actions');
  if (source.history_frames) {
    controls.classList.add('history-controls');
    const offset = element('select');
    offset.setAttribute('aria-label', source.id + ' 历史偏移');
    for (const [seconds, label] of [[0, '最近'], [5, '5 秒前'], [10, '10 秒前'], [30, '30 秒前'], [60, '1 分钟前']]) {
      offset.add(new Option(label, seconds));
    }
    controls.append(offset,
      button('历史索引', () => showSourceHistory(source.id, Number(offset.value)), 'quiet'),
      button('历史预览', () => {
        const offsetSeconds = Number(offset.value);
        startPreview(source.id, null, source.id + '/history/' + offsetSeconds, {
          history: {seconds: 10, offsetSeconds}
        });
      }, 'quiet'),
      button('导出历史', () => downloadSourceHistory(source.id, Number(offset.value)), 'quiet'));
  }
  if (index >= 0 && !readOnlyMode) controls.append(button('配置', () => navigate('source', index), 'quiet'));
  const heading = row(row(identity, stateBadge(source.state)), controls);
  heading.classList.add('live-heading');
  block.append(heading);
  if (details.some(Boolean)) block.append(element('p', 'description', details.filter(Boolean).join(' · ')));
  block.append(stats);
  if (source.keyframe_retries || source.keyframe_write_errors) {
    const feedback = element('div', 'feedback-summary');
    feedback.append(element('strong', '', '关键帧反馈'),
      element('span', '', '重试 ' + (source.keyframe_retries || 0) + ' 次'),
      element('span', source.keyframe_write_errors ? 'danger' : '', '写入失败 ' + (source.keyframe_write_errors || 0) + ' 次'),
      element('span', '', '用满 3 次请求 ' + (source.keyframe_full_rounds || 0) + ' 轮'));
    block.append(feedback);
  }
  const queues = queueDetails([['PS 封装', source.ps_queue], ['访问单元 AU', source.au_queue]]);
  if (queues) block.append(queues);
  if (source.codec_parameter && source.state === 'streaming') block.append(browserPlaybackCheck(source));
  for (const finding of findings) {
    block.append(element('p', finding.severity === 'warning' ? 'hint danger' : 'hint', finding.message));
  }
  if (recording.enabled) {
    const line = element('p', 'description', `录像占用 ${Math.ceil(recording.bytes_on_disk / 1048576)} MiB · 循环分段 ${recording.loop_segments} · 事件文件 ${recording.event_files} · 队列异常 ${recording.queue_overflows} · 失败 ${recording.error_count}`);
    const controls = [line];
    if (recording.event_enabled && !readOnlyMode) controls.push(button('触发事件录像', () => triggerEventRecording(source.id), 'quiet'));
    block.append(row(...controls));
  }
  for (const target of source.targets || []) {
    const item = element('div', 'target-state');
    item.dataset.target = JSON.stringify([target.id, target.device_id]);
    const label = element('div');
    let last;
    if (target.state === 'waiting_keyframe' && !target.video_frames) {
      last = target.first_frame_wait_seconds ? `等待关键帧 · 已等 ${target.first_frame_wait_seconds} 秒` : '等待关键帧';
    } else if (target.video_gap_seconds > 0) {
      last = `首帧后停帧 · 当前写出间隔 ${target.video_gap_seconds} 秒`;
    } else if (target.video_frames) {
      last = `最近写出于 ${target.last_sent_seconds || 0} 秒前`;
    } else {
      last = '尚未写出视频';
    }
    const targetIndex = config.sources[index]?.targets.findIndex(item => item.id === target.id && item.device_id === target.device_id);
    const title = !readOnlyMode && targetIndex >= 0 ? button(target.id, () => navigate('source', index, 'targets', targetIndex), 'target-link') : element('h3', '', target.id);
    label.append(title, element('small', '', '设备 ' + target.device_id));
    if (target.filter) label.append(element('small', '', ' · 滤镜 ' + target.filter));
    const progress = element('div', 'output-progress');
    const outputClock = element('span', '', `输出 ${target.fps || 0} fps · ${target.kbps || 0} kbps · RTP 时间戳（90 kHz） ${target.pts_90k || 0}`);
    outputClock.title = rtpTimestampHelp;
    progress.append(outputClock);
    if (target.sessions) {
      progress.append(element('span', '', '已点播 ' + duration(target.connected_seconds)));
      if (target.tcp_write_ms >= 100) progress.append(element('span', 'danger', 'TCP 正在写入 · ' + target.tcp_write_ms + ' ms'));
      if (target.tcp_slow_writes) progress.append(element('span', '', 'TCP 慢写 ' + target.tcp_slow_writes + ' 次 · 最长 ' + target.max_tcp_write_ms + ' ms'));
      if (target.first_video_ms) progress.append(element('span', '', 'ACK 至首帧写出 ' + target.first_video_ms + ' ms'));
      if (target.max_video_gap_ms) progress.append(element('span', '', '最长写出间隔 ' + target.max_video_gap_ms + ' ms'));
      if (target.video_gap_seconds) progress.append(element('span', '', '当前写出间隔 ' + target.video_gap_seconds + ' 秒'));
    }
    progress.append(element('span', '', `累计写出 ${target.video_frames || 0} 帧 · 排队 ${target.queued_frames || 0} 帧`),
      element('small', '', last));
    item.append(label, stateBadge(target.state, true),
      element('span', '', target.state === 'registered' ? `注册剩余 ${target.expires_in} 秒` : target.state === 'scheduled' ? '等待下次启用' : '等待注册'),
      element('span', '', `${target.sessions} 个会话`), progress, signalSummary(target));
    block.append(item);
  }
  const hint = diagnostics(source);
  if (hint) block.append(element('p', 'hint', hint));
  return block;
}

function showStatus(result) {
  if (monitorRole) return showAuthorizedStreams(result);
  const container = $('live');
  const sources = result.sources || [];
  if (preview && (!result.running || !sources.some(source => source.id === preview.sourceID))) stopPreview();
  if (!result.running) {
    const section = element('section', 'panel');
    section.append(element('h2', '', '当前为独立编辑模式'),
      element('p', 'description', '退出独立编辑器，使用以下命令随网关启动工作台，即可查看实时状态。'),
      element('code', '', './streambridge run --config configs/gateway.local.yaml --web'));
    container.replaceChildren(section);
    return;
  }
  const targets = sources.flatMap(source => source.targets || []);
  const summary = element('section', 'summary');
  summary.setAttribute('aria-label', '运行概况');
  const enabled = targets.filter(t => t.state !== 'scheduled');
  summary.append(
    metric('活跃视频源', `${sources.filter(s => s.state === 'streaming').length} / ${sources.length}`),
    metric('已注册 / 启用目标', `${targets.filter(t => t.state === 'registered').length} / ${enabled.length}`),
    metric('GB 点播会话', sources.reduce((sum, s) => sum + s.sessions, 0)),
    metric('健康评分', `${result.health_score ?? 0} / 100`)
  );
  if (result.webhook_enabled && (result.webhook?.capacity || !result.webhooks?.length)) {
    const webhook = result.webhook || {};
    if (webhook.spooling || webhook.spool_errors) summary.append(metric('Webhook 补发', replaySummary(webhook)));
    summary.append(metric('Webhook 成功 / 重试', (webhook.sent || 0) + ' / ' + (webhook.retried || 0)));
    summary.append(metric('Webhook 队列 / 失败 / 丢弃', `${webhook.pending || 0}/${webhook.capacity || 0} · ${webhook.failed || 0} · ${webhook.dropped || 0}`));
  }
  if (result.filter_limit?.max > 0 || result.filter_limit?.active > 0 || result.filter_limit?.waiting > 0) {
    const limiter = result.filter_limit;
    summary.append(metric('FFmpeg 活跃 / 排队 / 上限', `${limiter.active} · ${limiter.waiting} · ${limiter.max || '不限'}`));
  }
  const resources = element('div', 'resource-line');
  if (result.filter_limit?.cpu_percent || result.filter_limit?.cpu_busy) {
    const state = result.filter_limit.cpu_busy ? ' · 新编码排队中' : '';
    resources.append(element('span', '', '整机 CPU ' + result.filter_limit.cpu_percent + '%' + state));
  }
  if (targets.length > enabled.length) resources.append(element('span', '', '时段外目标 ' + (targets.length - enabled.length)));
  const r = result.resources;
  if (r) {
    if (r.cpu_percent != null) resources.append(element('span', '', '进程 CPU ' + r.cpu_percent.toFixed(1) + '%'));
    if (r.rss_mib) resources.append(element('span', '', '常驻内存 ' + r.rss_mib.toFixed(1) + ' MiB'));
    resources.append(element('span', '', 'Go 堆 ' + r.live_heap_mib.toFixed(1) + ' MiB'));
    resources.append(button('资源详情', () => navigate('resources'), 'quiet'));
  }
  const reasons = {
    packet_loss: '输入丢包', queue_overflow: '输出队列溢出', input_retry: '拉流重试', input_stalled: '输入停帧',
    keyframe_wait: '持续等待关键帧', registration_retry: '注册重试', first_frame_wait: '点播后仍在等待首帧',
    output_stalled: '首帧后视频停止写出'
  };
  const alerts = (result.alerts || []).map(a => element('p', 'alert',
    [a.source, a.target, a.device, reasons[a.reason] || a.reason].filter(Boolean).join(' · ')));
  const groups = [summary, resources];
  if (result.webhook_enabled && result.webhook?.recent?.length) groups.push(webhookResults(result.webhook.recent));
  for (const [index, receiver] of (result.webhooks || []).entries()) {
    const title = '附加接收方 ' + (index + 1);
    const counters = '成功 ' + receiver.sent + ' · 重试 ' + receiver.retried + ' · 等待 ' + receiver.pending + '/' + receiver.capacity +
      ' · 失败 ' + receiver.failed + ' · 丢弃 ' + receiver.dropped;
    groups.push(webhookResults(receiver.recent || [], title, counters + (receiver.spooling || receiver.spool_errors ? ' · ' + replaySummary(receiver) : '')));
  }
  if (result.unmatched_invites) alerts.push(element('p', 'alert', '累计 ' + result.unmatched_invites + ' 次邀请未匹配目标。请核对平台来源、设备和通道 ID。'));
  if (result.oversized_invites) alerts.push(element('p', 'alert', '累计 ' + result.oversized_invites + ' 次邀请超过报文限制。'));
  if (alerts.length) {
    const diagnosticsGroup = element('section', 'diagnostic-group');
    diagnosticsGroup.append(element('h2', '', '告警'));
    diagnosticsGroup.append(...alerts);
    groups.push(diagnosticsGroup);
  }
  groups.push(...sources.map(source => liveSource(source, result.quality?.[source.id] || [], result.recordings?.[source.id] || {})));
  updateMonitor(groups);
}
