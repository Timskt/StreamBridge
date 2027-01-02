"use strict";

const $ = id => document.getElementById(id);
const page = $('page');
const notice = $('notice');
let editCode = '';
let readOnlyMode = false;
let monitorRole = '';
let monitorHasLive = false;
let config, revision;
let filterEnabled = true;
let onvifEnabled = true;
let recordingEnabled = true;
let variablesEnabled = true;
let variablePersistenceState = 'standalone';
let variablePersistenceDefault = false;
let gatewayRunning = false;
let screen = 'source';
let sourceIndex = 0;
let targetIndex = 0;
let outputIndex = 0;
let srtOutputIndex = 0;
let whipOutputIndex = 0;
let tab = 'input';
let dirty = false;
let configRevisionStale = false;
let savedPendingApply = false;
let savedNeedsRestart = false;
let polling;
let statusRequest;
let playbackRefresh;
const monitorScreens = ['status', 'playbacks', 'topology', 'resources'];
const filterScreens = ['filters', 'enhancement'];
const processingScreens = [...filterScreens, 'director', 'asset-library', 'digital-view', 'schedule-monitor'];
const readOnlyScreens = [...monitorScreens, 'asset-library', 'live-console', 'schedule-monitor'];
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
const mobileToolbar = matchMedia('(max-width: 700px)');
const toolbar = document.querySelector('.toolbar');
const mainContent = page.closest('.content');
const navToggle = $('nav-toggle');
const navCollapse = $('nav-collapse');
const sidebar = $('sidebar');
const navScrim = $('nav-scrim');
const alignDrawer = () => sidebar.style.setProperty('--drawer-top', toolbar.getBoundingClientRect().bottom + 'px');
const drawerObserver = new ResizeObserver(alignDrawer);

function placeBrandSettings() {
  const button = $('brand-settings');
  const wasFocused = button === document.activeElement;
  button.querySelector('.brand-settings-label').textContent = mobileToolbar.matches ? '品牌与外观' : '品牌';
  if (mobileToolbar.matches) $('config-tools').prepend(button);
  else toolbar.querySelector('.workspace-identity').append(button);
  if (wasFocused) (mobileToolbar.matches ? $('more-toggle') : button).focus({preventScroll:true});
}
mobileToolbar.addEventListener('change', placeBrandSettings);
placeBrandSettings();

function setRailCollapsed(collapsed) {
  $('workspace').classList.toggle('rail-collapsed', collapsed);
  navCollapse.setAttribute('aria-expanded', String(!collapsed));
  navCollapse.title = collapsed ? '展开导航' : '收起导航';
  navCollapse.setAttribute('aria-label', navCollapse.title);
}

navCollapse.onclick = () => setRailCollapsed(navCollapse.getAttribute('aria-expanded') === 'true');

function closeMenus() {
  clearQuickFind();
  $('more-toggle').setAttribute('aria-expanded', 'false');
  if (navScrim.hidden) return;
  if (sidebar.contains(document.activeElement)) navToggle.focus({preventScroll: true});
  navToggle.setAttribute('aria-expanded', 'false');
  navToggle.setAttribute('aria-label', '打开导航');
  drawerObserver.disconnect();
  sidebar.classList.remove('expanded');
  navScrim.hidden = true;
  mainContent.inert = false;
  document.body.classList.remove('drawer-open');
}

navToggle.onclick = () => {
  const open = navScrim.hidden;
  closeMenus();
  if (!open) return;
  navToggle.setAttribute('aria-expanded', 'true');
  navToggle.setAttribute('aria-label', '关闭导航');
  sidebar.classList.add('expanded');
  navScrim.hidden = false;
  mainContent.inert = true;
  document.body.classList.add('drawer-open');
  alignDrawer();
  drawerObserver.observe(toolbar);
  const current = sidebar.querySelector('[aria-current="page"]:not([hidden])') || sidebar.querySelector('button:not([hidden])');
  current?.focus({preventScroll: true});
  current?.scrollIntoView({block: 'nearest'});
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
  if (event.key !== 'Escape' || document.querySelector('dialog[open]')) return;
  if ($('more-toggle').getAttribute('aria-expanded') === 'true') $('more-toggle').focus();
  if ($('quick-results').contains(document.activeElement)) $('quick-find').focus();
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
  const match = (title, aliases, action, detail = '') => {
    if (results.childElementCount < 12 && (title + ' ' + aliases).toLowerCase().includes(query)) {
      const result = button(title, action);
      if (detail) result.append(element('small', '', detail));
      results.append(result);
    }
  };
  for (const node of $('sidebar').querySelectorAll('.nav-group button:not([hidden])')) {
    match(node.textContent, node.id + (node.id === 'branding' ? ' logo 登录页' : ''), () => node.click());
  }
  config.sources.forEach((source, index) => {
    match(source.id || '新摄像机', '', () => navigate('source', index));
    if (source.virtual_source && filterEnabled) {
      match(source.id + ' / 节目单', '节目编排 播放列表', () => navigate('source', index, 'program'));
      if (gatewayRunning) match(source.id + ' / 导播台', '预备与直播', () => navigate('source', index, 'monitor'));
    }
    source.targets.forEach((target, j) => {
      const title = target.name || target.id || '新目标';
      const detail = ['GB ' + (j + 1), target.id !== title && target.id, target.device_id].filter(Boolean).join(' · ');
      match(source.id + ' / ' + title, ['GB28181 平台', target.channel_id, detail].join(' '),
        () => navigate('source', index, 'targets', j), detail);
    });
  });
  if (!results.childElementCount) results.append(element('small', '', '没有匹配项'));
};
$('quick-find').onkeydown = event => {
  if (event.isComposing) return;
  const first = $('quick-results').querySelector('button');
  if (event.key === 'Enter') first?.click();
  if (event.key === 'ArrowDown' && first) {
    event.preventDefault();
    first.focus();
  }
};
$('quick-results').onkeydown = event => {
  if (!['ArrowUp', 'ArrowDown', 'Home', 'End'].includes(event.key)) return;
  event.preventDefault();
  const results = event.currentTarget;
  if (event.key === 'Home') results.firstElementChild.focus();
  if (event.key === 'End') results.lastElementChild.focus();
  if (event.key === 'ArrowUp') (event.target.previousElementSibling || $('quick-find')).focus();
  if (event.key === 'ArrowDown') event.target.nextElementSibling?.focus();
};
document.addEventListener('keydown', event => {
  if (readOnlyMode || $('workspace').hidden || $('workspace').inert || document.querySelector('dialog[open]')) return;
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault();
    if (compact.matches && $('nav-scrim').hidden) $('nav-toggle').click();
    if (!compact.matches) setRailCollapsed(false);
    $('quick-find').focus();
    $('quick-find').select();
  }
});

function message(text, kind = 'success', offerReload = false) {
  if (configRevisionStale && !text) {
    text = dirty ? '重新加载会丢弃草稿。' : '配置版本已变化。';
    kind = 'error';
  }
  notice.className = kind;
  notice.textContent = text;
  notice.hidden = !text;
  if (offerReload || configRevisionStale) {
    notice.append(button('重新加载', async () => {
      if (!dirty || await confirmAction('重新加载配置', '丢弃未保存的更改并重新加载磁盘配置？', '重新加载')) action('config');
    }));
  }
}

function markConfigRevisionStale() {
  configRevisionStale = true;
  setEditState('版本冲突', 'restart');
  message('');
}

function setEditState(label, kind = 'synced') {
  const node = $('edit-state');
  if (configRevisionStale) {
    label = dirty ? '版本冲突 · 草稿未保存' : '版本冲突';
    kind = 'restart';
    $('reload').disabled = true;
  }
  node.textContent = label;
  node.className = kind;
  digitalViewRefresh?.();
  refreshChannelState?.();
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
  refreshAppearanceConfigState();
}

function setLoginError(reason = '', invalidCode = false) {
  const error = $('login-error');
  const code = $('code');
  error.textContent = reason;
  error.hidden = !reason;
  if (invalidCode) {
    code.setAttribute('aria-invalid', 'true');
    code.setAttribute('aria-describedby', error.id);
  } else {
    code.removeAttribute('aria-invalid');
    code.removeAttribute('aria-describedby');
  }
}

function lock(reason = '', invalidCode = false) {
  resetScheduleMonitor();
  $('gb-playback')?.close();
  closeSolutionPackage();
  closeRecordingFiles?.();
  closeScriptStudio(true);
  dismissActionDialog?.();
  dismissObjectMenu?.(false);
  closeMenus();
  cancelDigitalViewOnLock();
  closeFilterEditor();
  closeDirectorEditor();
  closeWorkflow();
  closeVariables();
  closeAssetLibrary();
  closeChannelEditor?.('signout');
  closeLiveConsole();
  resetAssetLibrary();
  resetDirectorSession();
  stopPreview();
  stopPolling();
  resetFilterSession();
  protectedTemplates.clear();
  clearResourceHistory();
  editCode = '';
  readOnlyMode = false;
  gatewayRunning = false;
  monitorRole = '';
  monitorHasLive = false;
  resetBranding();
  configImport?.controller.abort();
  configImport = undefined;
  $('workspace').inert = false;
  if (bundleDialog.open) bundleDialog.close();
  config = revision = undefined;
  configRevisionStale = false;
  activeVariableNamespaces = [];
  dirty = false;
  savedPendingApply = false;
  savedNeedsRestart = false;
  $('workspace').hidden = true;
  setRailCollapsed(false);
  $('workspace-location').textContent = $('workspace-location').title = '';
  for (const id of ['channel-schedule', 'channel-console']) {
    $(id).title = '';
    $(id).onclick = null;
  }
  $('sources').replaceChildren();
  page.replaceChildren();
  message('');
  $('login').hidden = false;
  setLoginError(reason, invalidCode);
  $('code').value = '';
  $('code').focus();
}

async function request(path, signal, payload, jsonBody, programLease) {
  const headers = {Authorization: `Bearer ${editCode}`};
  if (path === 'virtual-program') headers['X-Config-Revision'] = revision;
  const options = {headers, cache: 'no-store', redirect: 'error', signal};
  if (path === 'director' && !signal && payload?.action === 'cancel' && payload.id?.startsWith('digital-')) {
    options.keepalive = true;
  }
  if (programLease && (path === 'virtual-program' || path.startsWith('virtual-program/status?source='))) {
    headers['X-Program-Lease'] = programLease;
    if (payload?.action === 'unlock') options.keepalive = true;
  }
  const snapshot = path.startsWith('snapshot?source=');
  if (!snapshot && !path.startsWith('gb/tcp?') && !path.startsWith('appearance?') && !path.startsWith('detections/status?source=') &&
      !path.startsWith('virtual-program/status?source=') && !['config', 'status', 'diagnostics', 'history', 'bundle/export'].includes(path)) {
    headers['Content-Type'] = 'application/json';
    options.method = 'POST';
    options.body = jsonBody ?? JSON.stringify(payload ?? (path === 'reload' ? {revision} : {config, revision}));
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
    if (path === 'director' && response.status === 409) error.staleRevision = result.code === 'scene_config_conflict';
    if (path === 'virtual-program' && response.status === 409) {
      const serverRevision = response.headers.get('X-Config-Revision');
      error.code = result.code;
      error.staleRevision = result.code === 'program_config_conflict' || Boolean(serverRevision && serverRevision !== headers['X-Config-Revision']);
    }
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
  if (data.virtual_source) setChannelDefaults(data.virtual_source);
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
  for (const channel of data.virtual_channels || []) {
    channel.targets = (channel.targets || []).map(newTarget);
  }
  for (const output of [...outputs, ...(data.virtual_channels || []).flatMap(channel => channel.rtsp_outputs || [])]) {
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

const standardTemplateHint = '这份配置包含 Standard 专属功能。Lite-Web 可离线编辑通用字段，运行时请使用 Standard 版。';

function loadConfig(data, keepSelection = false) {
  const previousFilters = config?.filters;
  activeVariableNamespaces = data.active_variable_namespaces || [];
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
  if (filterScreens.includes(screen) && preview?.screen === screen) {
    const [source, filter] = preview.stream.split('/');
    const selectedSource = config.sources.findIndex(item => item.id === source);
    const selectedFilter = config.filters.findIndex(item => item.id === filter);
    if (selectedSource >= 0 && selectedFilter >= 0) {
      sourceIndex = selectedSource;
      filterIndex = selectedFilter;
    }
  }
  revision = data.revision;
  configRevisionStale = false;
  if (keepSelection) preserveDirectorSelection(previousFilters, config.filters);
  applyBranding(config.branding || {});
  rememberProtectedTemplates(config.filters, $('reload').hidden || data.application === 'applied');
  resetFilterSession(keepSelection && filterScreens.includes(screen) && previousFilters?.[filterIndex]?.id === config.filters[filterIndex]?.id);
  dirty = false;
  savedPendingApply = ['pending', 'invalid'].includes(data.application);
  savedNeedsRestart = data.application === 'restart' || Boolean(data.restart_required);
  $('reload').disabled = false;
  if (savedNeedsRestart) setEditState('已保存 · 需重启', 'restart');
  else if (savedPendingApply) setEditState(data.application === 'invalid' ? '运行配置校验失败' : '已保存 · 待应用', 'saved');
  else setEditState('已同步', 'synced');
  if (data.requires_standard) {
    setEditState('运行需 Standard', 'restart');
    $('reload').disabled = true;
  }
  if (readOnlyMode) setEditState('只读访问', 'read-only');
  if (monitorRole) setEditState(monitorRole === 'viewer' ? (monitorHasLive ? '指定画面' : '授权访问') : '仅状态', 'read-only');
  $('login').hidden = true;
  $('workspace').hidden = false;
  render();
  if (data.requires_standard && !readOnlyMode) message(standardTemplateHint, 'error');
}

$('code').addEventListener('input', () => setLoginError());
$('signin').onsubmit = async event => {
  event.preventDefault();
  editCode = $('code').value.trim();
  $('code').value = '';
  setLoginError();
  const submit = $('signin').querySelector('button[type="submit"]');
  $('signin').setAttribute('aria-busy', 'true');
  $('code').disabled = submit.disabled = true;
  submit.firstChild.textContent = '正在登录';
  try {
    const [data, status] = await Promise.all([request('config'), request('status')]);
    monitorHasLive = Boolean(status.streams?.length);
    filterEnabled = status.filter_enabled !== false;
    onvifEnabled = status.onvif_enabled !== false;
    recordingEnabled = status.recording_enabled !== false;
    variablesEnabled = status.variables_enabled !== false;
    variablePersistenceState = status.variable_persistence || 'standalone';
    variablePersistenceDefault = Boolean(data.variable_persistence_default);
    gatewayRunning = Boolean(status.running);
    $('variables').hidden = !variablesEnabled;
    $('reload').hidden = readOnlyMode || !status.running;
    sourceIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = filterIndex = 0;
    sceneIndex = -1;
    screen = readOnlyMode || status.running ? 'status' : 'source';
    tab = 'input';
    loadConfig(data);
  } catch (error) {
    const invalidCode = error.status === 401;
    lock(invalidCode ? '登录码无效，请核对后重新输入。' : error.message, invalidCode);
  } finally {
    submit.firstChild.textContent = '登录';
    $('code').disabled = submit.disabled = false;
    $('signin').removeAttribute('aria-busy');
    if (!config) $('code').focus();
    else {
      const heading = page.querySelector('h1');
      if (heading) {
        heading.tabIndex = -1;
        heading.focus({preventScroll: true});
      }
    }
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

async function action(path, apply = false, candidate) {
  if (!candidate && (path === 'validate' || path === 'trial' || path === 'preview' || path === 'save')) {
    if (!validateChannelDrafts() || !validateGBTargetDrafts()) return;
    const outputConflict = duplicatePublishedOutput() || validateLiveOutputDraft();
    if (outputConflict) {
      message(outputConflict, 'error');
      notice.scrollIntoView({block:'nearest'});
      return;
    }
    const invalidDirector = validateDirectorConfig();
    if (invalidDirector) {
      message(invalidDirector, 'error');
      return;
    }
    const invalid = page.querySelector('input:invalid, textarea:invalid, select:invalid');
    if (invalid) {
      const channel = invalid.closest('.virtual-channel');
      if (channel) channel.open = true;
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
      const invalidChannel = (source.virtual_channels || []).find(channel => channel.targets?.some(t => t.schedule && missingTime(t.schedule)));
      if (invalidTarget < 0 && !invalidChannel) continue;
      screen = 'source';
      sourceIndex = index;
      targetIndex = Math.max(0, invalidTarget);
      tab = invalidTarget >= 0 ? 'targets' : 'virtual';
      render();
      if (tab === 'virtual') {
        const channel = Array.from(page.querySelectorAll('.virtual-channel')).find(node => node.querySelector('[data-field=id]').value === invalidChannel.id);
        if (channel) channel.open = true;
      }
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
    const payload = candidate ? {config:candidate.config, revision:candidate.revision} : undefined;
    // Classify a save before writing it so the toolbar can distinguish a
    // hot-reloadable edit from a change that needs a process restart. A
    // preview failure must not prevent the requested save.
    if (path === 'save') {
      try { savePreview = await request('preview', undefined, payload); } catch { /* Save remains authoritative. */ }
    }
    const result = await request(path, undefined, apply ? {...(payload || {config, revision}), check_runtime:true} : payload);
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
      refreshAssetLibrary?.();
      message('配置已应用。滤镜和目标切换会在下一个可解码关键帧后生效，可在运行状态中查看连接情况。');
    } else if (path === 'trial') {
      message('环境变量、配置、版本能力和所需素材检查通过。设备连接与硬件编码需运行后验证。');
    } else if (path === 'validate') {
      message(result.requires_standard ? '配置结构校验通过。' + standardTemplateHint : '配置结构校验通过。启动网关时再解析环境变量并连接设备。');
    } else if (path === 'preview') {
      const changed = result.changes || [];
      if (!changed.length) return message(result.requires_standard ? standardTemplateHint : '没有配置变化。');
      const kinds = {added: '新增', removed: '移除', changed: '修改'};
      const restart = result.requires_standard ? standardTemplateHint : result.restart ? '需要重启网关。' : '可以热更新。';
      message('检测到 ' + changed.length + ' 项变更，' + restart);
      notice.append(element('p', 'description', changed.slice(0, 20).map(item => (kinds[item.kind] || item.kind) + ' · ' + item.path).join('；')));
    } else {
      if (path === 'config') {
        sourceIndex = targetIndex = outputIndex = srtOutputIndex = whipOutputIndex = filterIndex = 0;
        tab = 'input';
      }
      candidate?.saved();
      loadConfig(result, path === 'save');
      if (result.requires_standard) {
        message((path === 'save' ? '已保存。' : '') + standardTemplateHint);
        return;
      }
      if (path === 'save' && gatewayRunning && (result.restart_required || result.application === 'restart')) {
        message('已保存。此修改需要重启网关后生效，当前实例继续使用原配置。');
        return;
      }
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
        message(savedNeedsRestart ? '已重新加载磁盘配置，重启网关后生效。' : '已重新加载磁盘配置。');
      }
    }
  } catch (error) {
    if (error.status === 401) {
      lock('编辑码已失效，请重新登录。');
    } else if (candidate && !savedForApply) {
      candidate.failed(error);
    } else if (error.status === 409 && ['save', 'export', 'validate', 'trial', 'preview', 'reload'].includes(path)) {
      if (screen === 'digital-view') markConfigRevisionStale();
      else message('磁盘配置已更改。重新加载会丢弃当前编辑。', 'error', true);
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
const bundleSave = $('bundle-save');
const bundleCancel = $('bundle-cancel');
let configImport;

async function submitConfigImport(pending, save = false) {
  const response = await fetch('/api/' + pending.route + '/import' + (save ? '?mode=save' : ''), {
    method: 'POST', cache: 'no-store', redirect: 'error', signal: pending.controller.signal,
    headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': pending.mediaType, 'X-Config-Revision': pending.revision},
    body: pending.file
  });
  const body = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(body.error || '无法读取' + pending.label + '。');
    error.status = response.status;
    throw error;
  }
  return body;
}

for (const type of [
  {tool: 'bundle', route: 'bundle', label: '方案包', mediaType: 'application/zip', limitMiB: 8},
  {tool: 'template', route: 'config', label: '脱敏 YAML 模板', mediaType: 'application/yaml', limitMiB: 2}
]) {
  const input = $(type.tool + '-file');
  $('import-' + type.tool).onclick = async () => {
    closeMenus();
    $('more-toggle').focus();
    if (!dirty || await confirmAction('导入' + type.label, '保存导入的配置会替换未保存的编辑。继续选择文件？', '选择文件', false)) input.click();
  };
  input.onchange = async () => {
    const file = input.files[0];
    input.value = '';
    if (!file || !config || readOnlyMode) return;
    if (file.size > type.limitMiB * 1024 * 1024) return message(type.label + '超过 ' + type.limitMiB + ' MiB 上限。', 'error');
    const pending = {...type, file, revision, controller: new AbortController()};
    configImport?.controller.abort();
    configImport = pending;
    $('workspace').inert = true;
    stopPolling();
    message('正在校验' + type.label + '…');
    try {
      const result = await submitConfigImport(pending);
      if (!config || configImport !== pending) return;
      const changes = result.changes || [];
      const kinds = {added: '新增', removed: '移除', changed: '修改'};
      const details = changes.slice(0, 60).map(change => element('li', '', kinds[change.kind] + ' · ' + change.path));
      if (changes.length > 60) details.push(element('li', '', '还有 ' + (changes.length - 60) + ' 项变更'));
      const applyHint = result.requires_standard ? standardTemplateHint :
        result.application === 'invalid' ? '运行环境校验未通过，应用前请检查服务环境变量及配置。' :
        result.application === 'applied' ? '运行中的网关已使用同等配置。' :
        result.application === 'restart' ? '此变更需要重启网关。' :
        $('reload').hidden ? '启动网关后会读取这份配置。' : '保存后可单独应用。';
      $('bundle-title').textContent = '导入' + type.label;
      $('bundle-changes').replaceChildren(...details);
      $('bundle-changes').hidden = !details.length;
      $('bundle-summary').textContent = changes.length + ' 项变更。保存会替换磁盘配置及其中现有的凭据设置。请在网关服务环境中配置文件引用的变量。' + applyHint;
      $('bundle-error').hidden = true;
      bundleSave.disabled = false;
      bundleCancel.disabled = false;
      message('');
      bundleDialog.showModal();
    } catch (error) {
      if (pending.controller.signal.aborted) return;
      configImport = undefined;
      if (error.status === 401) lock('编辑码已失效，请重新登录。');
      else if (error.status === 409) showConfigImportConflict();
      else message(error.message, 'error');
    } finally {
      if (!bundleDialog.open && !configImport) finishConfigImport();
    }
  };
}

function finishConfigImport() {
  $('workspace').inert = false;
  if (!config) return;
  $('more-toggle').focus({preventScroll: true});
  if (monitoring() && !polling) startPolling();
}

function showConfigImportConflict() {
  message('磁盘配置已更改。重新加载后，再选择文件预检。', 'error', true);
}

bundleDialog.addEventListener('cancel', event => {
  if (configImport?.saving) event.preventDefault();
});
bundleDialog.addEventListener('close', () => {
  if (bundleDialog.open) return;
  const conflict = configImport?.conflict;
  configImport?.controller.abort();
  configImport = undefined;
  if (conflict && config) showConfigImportConflict();
  finishConfigImport();
});
bundleSave.onclick = async () => {
  const pending = configImport;
  if (!pending) return;
  pending.saving = true;
  bundleSave.disabled = true;
  bundleCancel.disabled = true;
  $('bundle-error').hidden = true;
  try {
    const result = await submitConfigImport(pending, true);
    if (!config || configImport !== pending) return;
    bundleDialog.close();
    loadConfig(result, true);
    const label = pending.label + '已保存。';
    if (result.requires_standard) return message(label + standardTemplateHint);
    switch (result.application) {
      case 'restart': message(label + '重启网关后生效。'); break;
      case 'invalid': message(label + '请检查服务环境变量及配置，再应用。'); break;
      case 'pending': message(label + '请点击「应用配置」。'); break;
      case 'applied': setEditState('已应用', 'applied'); message(label + '运行中的网关已使用同等配置。'); break;
      default: setEditState('已保存', 'saved'); message(label + '启动网关后生效。');
    }
  } catch (error) {
    if (pending.controller.signal.aborted) return;
    if (error.status === 401) { bundleDialog.close(); lock('编辑码已失效，请重新登录。'); return; }
    $('bundle-error').textContent = error.message;
    $('bundle-error').hidden = false;
    bundleSave.disabled = error.status === 409;
    pending.conflict = error.status === 409;
    bundleCancel.disabled = false;
    pending.saving = false;
  }
};

$('logout').onclick = async () => {
  if (!(dirty || scriptStudioDirty()) || await confirmAction('锁定工作台', '锁定会丢弃未保存的更改，继续吗？', '锁定')) lock();
};
window.addEventListener('beforeunload', event => {
  if (dirty || scriptStudioDirty()) {
    event.preventDefault();
    event.returnValue = true;
  }
});
window.addEventListener('pagehide', () => lock());

function panel(title, description = '', control, parent = page) {
  const section = element('section', 'panel');
  const heading = element(parent.classList.contains('settings-panels') ? 'h3' : 'h2', '', title);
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
  const keepStored = options.secret && data._stored?.includes(key) && !data._clear?.includes(key);
  node.required = options.required === true && !keepStored || node.type === 'number' && !options.optional;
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
    (options.notify || changed)();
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
  input.onchange = async () => {
    const next = input.checked;
    const result = onChange(next);
    if (result?.then) {
      input.checked = checked;
      if (await result === false) return;
    } else if (result === false) {
      input.checked = checked;
      return;
    }
    input.checked = checked = next;
    if (editsConfig) changed();
  };
  control.append(label, input);
  return control;
}

function setEnabled(item, enabled) {
  if (enabled) delete item.disabled;
  else item.disabled = true;
}

function outputEnabledToggle(item, label, update = () => {}) {
  return toggle(label, !item.disabled, enabled => {
    setEnabled(item, enabled);
    update();
  });
}

function credentials(grid, data, prefix, options = {}) {
  grid.append(
    field(data, 'username', '用户名', {...options, secret: true, placeholder: '${' + prefix + '_USERNAME}'}),
    field(data, 'password', '密码', {...options, secret: true, placeholder: '${' + prefix + '_PASSWORD}'})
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
      data.variable_inputs = [];
      delete data.workflow_rate;
      delete data.workflow_publish;
      delete data.publish_triggers;
      delete data.gb_playback_triggers;
      delete data.publish_only;
    }
    if (data === config.webhook && keys.includes('endpoint')) {
      delete data.id;
      delete data.workflow_events;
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
  if (!client.publish_only) grid.append(
    field(client, 'workflow_ids', '允许触发的工作流 ID', {
      list: true, initial: [], placeholder: '每行一个，留空关闭',
      hint: '最多 8 个。仅接收 <前缀>/workflow/<ID>/trigger，修改后需重启。'
    }),
    field(client, 'workflow_account', '服务账号 ID', {
      placeholder: '例如 sensor-relay',
      hint: '变量直写必填。绑定后仅订阅指定工作流和变量主题。'
    }),
    numberField(client, 'workflow_rate', '事件上限（条/秒）', 0, 32, '工作流和变量直写共享。填 0 使用默认值 2。')
  );
  const setPublishOnly = toggle('此客户端仅发布通知', client.publish_only, async value => {
    if (value && (client.workflow_ids?.length || client.variable_inputs?.length || client.recording_triggers || client.scene_triggers) &&
        !await confirmAction('改为仅发布', '将清除该客户端的变量直写、工作流、录像和场景输入权限。', '仅发布')) return false;
    client.publish_only = value;
    if (value) {
      client.variable_inputs = [];
      for (const key of ['workflow_ids', 'workflow_rate', 'workflow_account', 'recording_triggers', 'scene_triggers', 'publish_triggers', 'gb_playback_triggers']) delete client[key];
    }
    const position = [...page.querySelectorAll('.mqtt-publish-only')].indexOf(setPublishOnly);
    render();
    page.querySelectorAll('.mqtt-publish-only')[position]?.querySelector('input').focus();
  });
  setPublishOnly.classList.add('mqtt-publish-only');
  grid.parentNode.append(setPublishOnly);
  if (!client.publish_only) grid.parentNode.append(
    toggle('允许 MQTT 触发事件录像', client.recording_triggers, value => { client.recording_triggers = value; }),
    toggle('允许 MQTT 触发场景', client.scene_triggers, value => { client.scene_triggers = value; }),
    toggle('允许 MQTT 输入触发出站节点', client.publish_triggers, value => { client.publish_triggers = value; }),
    toggle('允许 MQTT 触发 GB 点播控制', client.gb_playback_triggers, value => { client.gb_playback_triggers = value; }),
    element('p', 'description', '出站通知需要授权固定客户端和主题别名。GB 点播控制需要授权准确的来源、目标、设备和动作。')
  );
  const host = subpanelHost(grid);
  if (!client.publish_only) mqttVariableInputs(host, grid, client);
  const add = button('新增主题', () => {
    (client.workflow_publish ||= []).push({id:'', topic:''});
    changed();
    showTopics();
    topics.querySelector('fieldset:last-child [data-field=id]')?.focus();
  });
  const topics = panel('工作流出站主题', '工作流通过别名选择固定主题。主题须位于所有 MQTT 输入前缀之外。修改后重启生效。', add, host);
  topics.classList.add('mqtt-publish-topics');
  function showTopics() {
    topics.replaceChildren();
    const destinations = client.workflow_publish || [];
    add.disabled = destinations.length >= 8;
    for (const [index, destination] of destinations.entries()) {
      const item = element('fieldset', 'wide grid');
      item.setAttribute('aria-label', '出站主题 ' + (index + 1));
      item.append(field(destination, 'id', '主题别名', {placeholder:'ops', required:true}),
        field(destination, 'topic', '固定主题', {placeholder:'outbound/ops', required:true}),
        button('移除主题', () => {
          destinations.splice(index, 1);
          if (!destinations.length) delete client.workflow_publish;
          changed();
          showTopics();
          add.focus();
        }, 'quiet danger'));
      topics.append(item);
    }
  }
  showTopics();
}

function renderVariablePersistence(parent) {
  const enabled = config.variable_persistence ?? variablePersistenceDefault;
  const current = {
    active: '运行中 · 已启用快照', memory: '运行中 · 仅内存',
    unavailable: '快照不可用 · 请检查文件内容和目录权限', standalone: '独立编辑模式 · 变量仅存于内存'
  }[variablePersistenceState];
  const note = element('p', 'description wide');
  note.setAttribute('role', 'status');
  function update() {
    const inherited = config.variable_persistence == null && variablePersistenceDefault;
    const selected = config.variable_persistence ?? variablePersistenceDefault;
    const change = selected ? '下次启动后，变量写入私有快照，按原到期时间恢复。' : '下次启动后，仅用内存并清除原有快照。';
    note.textContent = current + (inherited ? ' · 沿用启动环境设置' : '') + '。' + change;
  }
  const control = toggle('重启后保留变量', enabled, async checked => {
    if (!checked && ['active', 'unavailable'].includes(variablePersistenceState) &&
        !await confirmAction('关闭变量持久化', '保存后，下次随网关启动工作台会清除旧快照。当前实例仍按原设置运行。', '确认关闭')) return false;
    config.variable_persistence = checked;
    update();
  });
  const input = control.querySelector('input');
  input.dataset.field = 'variable_persistence';
  input.setAttribute('aria-describedby', 'variable-persistence-state');
  note.id = 'variable-persistence-state';
  update();
  panel('变量持久化', '修改后需重启网关。磁盘写入失败时保留上一次成功写入的值。', control, parent).append(note);
}

function renderNetwork() {
  const sections = element('nav', 'settings-links');
  const content = element('div', 'settings-content');
  sections.setAttribute('aria-label', '设置分区');
  const intro = gatewayRunning ? '保存后可应用支持热更新的项。其余变更在重启网关后生效。' : '保存配置后，网关将在下次启动时读取。';
  page.append(element('h1', '', '网络与日志'), element('p', 'description settings-intro', intro), sections, content);
  function updateScrollInset() {
    const headerHeight = toolbar.offsetHeight;
    sections.style.setProperty('--settings-header', headerHeight + 'px');
    content.style.setProperty('--settings-inset', headerHeight + sections.offsetHeight + 10 + 'px');
  }
  updateScrollInset();
  const resize = new ResizeObserver(() => {
    if (sections.isConnected) updateScrollInset();
    else resize.disconnect();
  });
  resize.observe(toolbar);
  resize.observe(sections);
  function jumpTo(heading) {
    const sectionID = heading.closest('.settings-group').getAttribute('aria-labelledby');
    for (const link of sections.children) {
      if (link.getAttribute('aria-controls') === sectionID) link.setAttribute('aria-current', 'location');
      else link.removeAttribute('aria-current');
    }
    heading.focus({preventScroll: true});
    window.scrollTo(0, window.scrollY + heading.getBoundingClientRect().top - toolbar.offsetHeight - sections.offsetHeight - 10);
  }
  function group(id, title, description = '') {
    const section = element('section', 'settings-group settings-' + id);
    const heading = element('h2', '', title);
    heading.id = 'settings-' + id;
    heading.tabIndex = -1;
    section.setAttribute('aria-labelledby', heading.id);
    const header = row(heading);
    header.classList.add('settings-group-heading');
    if (description) header.append(element('p', 'description', description));
    const body = element('div', 'settings-panels');
    section.append(header, body);
    content.append(section);
    const link = button(title, () => jumpTo(heading), 'quiet');
    link.setAttribute('aria-controls', heading.id);
    sections.append(link);
    return body;
  }
  const connection = group('connection', '连接与端口', gatewayRunning ? '保存并重启后生效' : '下次启动时生效');
  panel('RTSP 服务', '各摄像机共用一个监听地址。拉流客户端使用对应路径的账号和密码。', null, connection).append(
    field(config, 'rtsp_listen', '监听地址', {placeholder: '127.0.0.1:8554', wide: true, hint: '留空时仅本机可访问。'})
  );
  const sip = config.sip;
  const signalling = panel('SIP 信令', '配置 GB28181 输出后启用。通配监听时应填写平台可达的通告地址。', null, connection);
  signalling.parentElement.classList.add('settings-sip');
  signalling.append(
    field(sip, 'listen_address', '监听地址', {placeholder: '127.0.0.1:5060'}),
    field(sip, 'advertised_ip', '通告 IPv4', {placeholder: '默认随监听地址'})
  );
  const rtp = panel('RTP 媒体', 'UDP 端口须在 1024 至 65535 之间，起始端口不能超过结束端口。', null, connection);
  rtp.parentElement.classList.add('settings-rtp');
  rtp.append(
    field(sip, 'rtp_listen_ip', '媒体监听 IPv4', {placeholder: '可选'}),
    numberField(sip, 'rtp_port_min', '起始端口', 1024, 65535),
    numberField(sip, 'rtp_port_max', '结束端口', 1024, 65535)
  );
  const runtime = group('runtime', '资源与日志');
  renderProfiles(runtime);
  panel('Go 运行时资源', '修改后需重启。填 0 沿用启动环境和 Go 自动调度策略。', null, runtime).append(
    numberField(config, 'memory_limit_mib', '内存软预算（MiB）', 0, 1048576, '最小 32 MiB。仅作用于 Go 运行时，进程常驻内存可超过预算。'),
    numberField(config, 'max_procs', '最大 Go 并行度', 0, 256, '限制同时执行 Go 代码的线程数。')
  );
  if (filterEnabled) {
    panel('滤镜并发限制', '每个活动模板和拼接源占一个名额。修改后需重启。', null, runtime).append(
      numberField(config, 'filter_max_workers', '最大并行编码任务数', 0, 256, '填 0 不限制。设限后拼接源只支持直接输出。'),
    numberField(config, 'filter_cpu_limit_percent', '新编码 CPU 限制（%）', 0, 100, '整机占用率超过此值时暂停新编码。Linux 和 Windows 可用，填 0 关闭。')
    );
  }
  const logs = panel('运行日志', gatewayRunning ? '日志级别可热更新。保存后按工作台提示应用。' : '网关下次启动使用所选日志级别。', null, runtime);
  logs.parentElement.classList.add('settings-logs');
  logs.append(field(config, 'log_level', '日志级别', {
    choices: {debug: '调试 · debug', info: '信息 · info', warn: '警告 · warn', error: '错误 · error'}
  }));
  if (variablesEnabled) {
    const automation = group('automation', '自动化与数据');
    renderVariablePersistence(automation);
    renderVariableNamespaces(automation);
    if (config.workflow_set_inline) {
      panel('工作流部署', '由网关主 YAML 的 workflow_set 声明。图定义和发布版本可在「工作流编排」查看。', null, automation);
    } else panel('工作流部署文件', '新增、更改或移除文件名后需重启网关。', null, automation).append(
      field(config, 'workflow_set_file', '工作流 YAML 文件名', {placeholder: 'production.yaml', wide: true, hint: '放在 <配置文件>.workflows/ 目录。使用 --watch 时，原子替换同名文件可热发布。'})
    );
  }
  const integrations = group('messages', '消息与告警');
  if (filterEnabled) {
    const mqtt = config.mqtt;
    const controls = row();
    if (hasSecret(mqtt, 'broker')) controls.append(clearSecrets(mqtt, ['broker'], '移除地址'));
    if (hasSecret(mqtt, 'username') || hasSecret(mqtt, 'password')) {
      controls.append(clearSecrets(mqtt, ['username', 'password'], '移除账号和密码'));
    }
    const mqttPanel = panel('MQTT 接入', '动态文字订阅 <前缀>/<滤镜 ID>/<文件名>，正文最多 1024 字节 UTF-8。暂停保留连接配置，重启后生效。' + secretHint, controls, integrations);
    mqttPanel.append(
      toggle('暂停 MQTT 客户端', !!mqtt.disabled, checked => { mqtt.disabled = checked; }),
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
      page.querySelector('.mqtt-client:last-child [data-field=broker]')?.focus();
    });
    addClient.disabled = config.mqtt_clients.length >= 8;
    const clientsPanel = panel('多个 MQTT 客户端', '最多添加 8 个附加客户端。每个客户端独立连接和主题前缀，账号和密码留空保留已有值。', addClient, integrations);
    for (const [index, client] of config.mqtt_clients.entries()) {
      const removeClient = button('删除', () => { config.mqtt_clients.splice(index, 1); changed(); render(); }, 'quiet danger');
      const host = subpanelHost(clientsPanel);
      host.classList.add('mqtt-client');
      const actions = row(removeClient);
      if (hasSecret(client, 'username') || hasSecret(client, 'password')) {
        actions.prepend(clearSecrets(client, ['username', 'password'], '移除账号和密码'));
      }
      const grid = panel('客户端 ' + (index + 1), '', actions, host);
      grid.append(
        toggle('暂停 MQTT 客户端', !!client.disabled, checked => { client.disabled = checked; }),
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
  const hooks = panel('Webhook 告警', '最多配置 8 个接收方，各自独立排队和重试。暂停保留接收方配置，重启后生效。留空保留已有地址和密钥。', addHook, integrations);
  if (filterEnabled) {
    const heading = hooks.parentElement.querySelector('h3');
    heading.id = 'settings-webhooks';
    heading.tabIndex = -1;
    const jump = button('跳到 Webhook', () => jumpTo(heading), 'quiet');
    jump.setAttribute('aria-controls', heading.id);
    integrations.previousElementSibling.append(jump);
  }
  webhookFields(hooks, config.webhook, '');
  const endpoint = hooks.querySelector('[data-field=endpoint]');
  const refreshLimit = () => {
    const count = config.webhooks.length + Number(Boolean(hasSecret(config.webhook, 'endpoint')));
    addHook.disabled = count >= 8;
    endpoint.setCustomValidity(count > 8 ? '已配置 8 个附加接收方，请先移除一个。' : '');
  };
  endpoint.addEventListener('input', refreshLimit);
  refreshLimit();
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
    toggle('暂停 Webhook 接收方', !!webhook.disabled, checked => { webhook.disabled = checked; }),
    field(webhook, 'endpoint', '接收地址', {secret: true, placeholder: '${WEBHOOK_' + prefix + 'ENDPOINT}', wide: true}),
    field(webhook, 'secret', 'HMAC-SHA256 密钥', {secret: true, placeholder: '$'+'{WEBHOOK_' + prefix + 'SECRET}'}),
    numberField(webhook, 'timeout_seconds', '请求超时（秒）', 0, 30, '填 0 使用默认值 5'),
    numberField(webhook, 'max_retries', '失败重试次数', 0, 3, '默认 0。开启前请确保接收方按事件 ID 去重'),
    numberField(webhook, 'queue_size', '待发送队列上限', 0, 4096, '填 0 使用默认值 64，队列满时拒绝新投递')
  );
  const receiverID = field(webhook, 'id', '接收方 ID', {placeholder: '如 operations', required: !!webhook.workflow_events,
    hint: '同一网关内唯一。最多 48 位，以英文字母或数字开头，可包含点、下划线和短横线。'});
  const input = receiverID.querySelector('input');
  input.maxLength = 48;
  input.pattern = '[A-Za-z0-9][A-Za-z0-9_.\\-]{0,47}';
  grid.append(receiverID);
  if (variablesEnabled) {
    grid.append(toggle('接收工作流通知', !!webhook.workflow_events, checked => {
      webhook.workflow_events = checked;
      input.required = checked;
    }));
  } else if (webhook.workflow_events) {
    grid.append(element('p', 'description', '已保留工作流通知配置和必填接收方 ID。工作流仅在 Standard 版运行。'));
  }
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
  const channelSlots = filterEnabled ? channelSourceSlots(source.id) : [];
  const label = source.composite ? '拼接源 ID' : source.virtual_source ? '频道 ID' : '摄像机 ID';
  return field(source, 'id', label, {required: true, placeholder: source.virtual_source ? '如 channel-01' : '如 camera-01', rename: () => {
    for (const [ids, index] of slots) ids[index] = source.id;
    for (const {target, key} of channelSlots) target[key] = source.id;
    $('source-name').textContent = source.id || label;
    updateWorkspaceLocation();
    renderSidebar();
  }});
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
  const viewer = source.virtual_source?.clock === 'viewer';
  panel('队列与会话').append(
    numberField(source, 'queue_size', '每个会话的队列长度（帧）', 1, 1024, '范围 1 至 1024'),
    numberField(source, 'queue_max_kib', '每个队列的容量上限（KiB）', 0, 1048576, '填 0 使用 2048 KiB 默认值。单个大关键帧可额外占用最多 8 MiB'),
    numberField(source, 'queue_max_ms', '队列时长上限（毫秒）', 0, 60000, '填 0 使用 500 ms 默认值。只计算网关应用层排队时间'),
    numberField(source, 'max_sessions', '最大并发会话数', 0, 65535, viewer ? '每个会话独占一份播放资源。填 0 仍受全局播放实例数限制。' : '每个分支分别计数。原画订阅、共享编码输入和等待 ACK 的点播都占名额。填 0 不限。'),
    numberField(source, 'ps_mux_rate_kbps', 'PS 声明复用速率（kbit/s）', 0, 1677721, '填 0 使用兼容值。只写入 PS 头，实际码率由视频源决定。')
  );
  if (!source.composite && (!viewer || source.history?.enabled)) {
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
  if (!viewer || source.recording?.loop_segment_seconds || source.recording?.post_event_seconds) renderRecording(source);
}

function renderRecording(source, parent = page) {
  if (recordingEnabled) {
    const recording = source.recording ||= {};
    const configured = recording.loop_segment_seconds > 0 || recording.post_event_seconds > 0;
    const refresh = () => {
      changed();
      render();
      page.querySelectorAll('[data-recording-control]')[index]?.focus();
    };
    const recordingToggle = configured ? toggle('启用本地录像', !recording.disabled, async enabled => {
      if (!enabled && !await confirmAction('暂停本地录像', '应用后暂停循环和事件录像，保留目录、保留策略及已有文件。', '暂停录像')) return false;
      setEnabled(recording, enabled);
      refresh();
    }, false) : button('配置本地录像', () => {
      Object.assign(recording, {directory: recording.directory || '', loop_segment_seconds: 60, pre_event_seconds: 30,
        post_event_seconds: 30, ring_max_mib: 64, max_mib: 1024, max_files: 64, retention_hours: 168});
      setEnabled(recording, true);
      refresh();
    });
    const index = page.querySelectorAll('[data-recording-control]').length;
    (recordingToggle.querySelector('input') || recordingToggle).dataset.recordingControl = '';
    const recordingPanel = panel('本地循环与事件录像', '复用编码数据写入 PS。启用后占用一个媒体会话。', recordingToggle, parent);
    if (configured) {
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
  function editChannel(index, field) {
    changed();
    render();
    const card = page.querySelectorAll('.virtual-channel')[index];
    card.open = true;
    card.querySelector(field).focus();
  }
  const add = button('新增虚拟通道', () => {
    let n = source.virtual_channels.length + 1;
    while (source.virtual_channels.some(channel => channel.id === 'channel-' + n)) n++;
    source.virtual_channels.push({id: 'channel-' + n, x: 0, y: 0, width: 640, height: 360, output_width: 640, output_height: 360});
    editChannel(source.virtual_channels.length - 1, '[data-field=id]');
  });
  const section = panel('虚拟通道', '将同一视频源裁剪为多个视角。可为每个视角设置处理模板和独立的 RTSP、GB28181 输出。', add);
  for (const [index, channel] of source.virtual_channels.entries()) {
    let previousID = channel.id;
    const remove = button('删除', async () => {
      if (!await confirmAction('删除虚拟通道', '保存后将移除该通道的输出、目录关联和录像配置。已有录像文件会保留。', '删除通道')) return;
      source.virtual_channels.splice(index, 1);
      for (const target of source.targets) if (target.virtual_channels) target.virtual_channels = target.virtual_channels.filter(id => id !== channel.id);
      changed();
      render();
    }, 'quiet danger');
    const filterChoices = {'': '原画裁剪'};
    for (const filter of config.filters) filterChoices[filter.id] = filter.id;
    channel.rtsp_outputs ||= [];
    function addRTSP(publish) {
      channel.rtsp_outputs.push(publish ? {publish_url: ''} : {path: '/virtual/' + (channel.id || 'channel')});
      const endpoint = publish ? '[data-field=publish_url]' : '[data-field=path]';
      editChannel(index, '.virtual-rtsp > .grid > .virtual-output:last-child ' + endpoint);
    }
    const details = element('details', 'virtual-channel wide');
    details.open = source.virtual_channels.length === 1;
    const channelName = channel.name || channel.id || '通道 ' + (index + 1);
    const channelHeading = element('summary', '', channelName + (channel.disabled ? ' · 已停用' : ''));
    details.append(channelHeading);
    const card = element('div', 'grid');
    details.append(card);
    const enableChannel = outputEnabledToggle(channel, '启用此虚拟通道', () => {
      channelHeading.textContent = channelName + (channel.disabled ? ' · 已停用' : '');
    });
    enableChannel.title = '停用后关闭该通道的预览、目录发布、独立输出和录像。';
    const controls = row(enableChannel, remove);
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
      field(channel, 'filter', '处理模板', {choices: filterChoices, hint: '先裁剪，再应用模板。同一摄像机共用输入。'}));
    channel.targets ||= [];
    const addTarget = button('新增 GB 目标', () => {
      channel.targets.push(newTarget());
      editChannel(index, '.virtual-target:last-child [data-field=id]');
    });
    const virtualBatch = channel.targets.length > 1 ? targetBatchControls(channel.targets, '当前虚拟通道', () => {
      const targets = page.querySelectorAll('.virtual-channel')[index];
      for (const [targetIndex, entry] of channel.targets.entries()) {
        const item = targets.querySelectorAll('.virtual-target')[targetIndex];
        item.querySelector('.virtual-target-enabled input').checked = !entry.disabled;
        item.querySelector('h2').textContent = targetConfigLabel(entry, targetIndex);
      }
      targets.querySelector('.virtual-gb .gb-batch button:enabled')?.focus({preventScroll: true});
    }) : null;
    const targetPanel = panel('GB28181 目标', '为此通道配置独立的平台注册。', addTarget, subpanelHost(card));
    if (virtualBatch) targetPanel.append(virtualBatch);
    for (const [targetIndex, target] of channel.targets.entries()) {
      const removeTarget = button('删除目标', async () => {
        if (!await confirmAction('删除 GB28181 目标', '保存后将移除此虚拟通道的独立注册和凭据。', '删除目标')) return;
        channel.targets.splice(targetIndex, 1);
        editChannel(index, '.virtual-gb button');
      }, 'quiet danger');
      const host = subpanelHost(targetPanel);
      host.classList.add('virtual-target');
      const label = () => targetConfigLabel(target, targetIndex);
      const targetFields = panel(label(), '', removeTarget, host);
      const heading = targetFields.parentElement.querySelector('h2');
      const enable = targetEnabledToggle(target, () => {
        heading.textContent = label();
        if (virtualBatch) updateTargetBatch(virtualBatch, channel.targets);
      });
      const status = element('div', 'wide virtual-target-enabled');
      status.classList.add('row');
      status.append(enable, targetPlaybackToggle(target));
      targetFields.append(status,
        field(target, 'id', '目标 ID', {required: true, rename: () => { heading.textContent = label(); }}),
        field(target, 'server', 'SIP 服务器', {required: true}),
        field(target, 'server_id', '平台 ID', {required: true}), field(target, 'domain', 'SIP 域', {required: true}),
        targetMediaIPs(target),
        field(target, 'device_id', '设备 ID', {required: true}), field(target, 'channel_id', '通道 ID', {placeholder: '默认使用 Catalog 通道 ID'}),
        field(target, 'name', '通道名称', {placeholder: '默认使用虚拟通道名称或通道 ID'}), targetStreamMode(target),
        field(target, 'username', '用户名', {secret: true, required: !target._key}), field(target, 'password', '密码', {secret: true, required: !target._key}),
        field(target, 'registration_id', '注册身份（可选）'), numberField(target, 'register_expires_seconds', '注册有效期（秒）', 60, 86400),
        numberField(target, 'keepalive_seconds', 'Keepalive（秒）', 5, 3600));
      renderTargetSchedule(target, subpanelHost(targetFields), () => page.querySelectorAll('.virtual-channel')[index]?.querySelectorAll('.virtual-target')[targetIndex]);
    }
    targetPanel.parentElement.classList.add('virtual-gb');
    const rtsp = panel('RTSP 输出', '拉流和主动发布共用此通道的处理结果。', row(
      button('新增 RTSP 输出', () => addRTSP(false)), button('新增主动发布', () => addRTSP(true))
    ), subpanelHost(card));
    rtsp.parentElement.classList.add('virtual-rtsp');
    for (const [outputIndex, output] of channel.rtsp_outputs.entries()) {
      const removeOutput = button('删除输出', async () => {
        if (!await confirmAction('删除 RTSP 输出', '删除本条 RTSP 输出和关联的凭据？保存后生效。', '删除输出')) return;
        channel.rtsp_outputs.splice(outputIndex, 1);
        editChannel(index, '.virtual-rtsp button');
      }, 'quiet danger');
      const host = subpanelHost(rtsp);
      host.classList.add('virtual-output');
      const pull = Object.hasOwn(output, 'path');
      const controls = row(removeOutput);
      if (!pull && (hasSecret(output, 'username') || hasSecret(output, 'password'))) {
        controls.prepend(clearSecrets(output, ['username', 'password'], '移除独立账号'));
      }
      const enable = outputEnabledToggle(output, '启用此 RTSP 输出');
      const outputGrid = panel('RTSP 输出 ' + (outputIndex + 1), secretHint, controls, host);
      outputGrid.append(enable,
        pull ? field(output, 'path', '本地拉流路径', {required: true, placeholder: '/virtual/detail'}) :
          field(output, 'publish_url', '发布地址', {required: true, secret: true, wide: true}));
      if (!pull) outputGrid.append(publishedOutputIDField(output));
      outputGrid.append(field(output, 'username', '用户名', {secret: true}), field(output, 'password', '密码', {secret: true}));
    }
    if (recordingEnabled) renderRecording(channel, subpanelHost(card));
    section.append(details);
  }
  if (!source.virtual_channels.length) section.append(element('p', 'description', '尚未创建虚拟通道。'));
}

function renderOnvif(source) {
  const data = source.onvif;
  const enabled = Object.hasOwn(data, 'endpoint');
  const control = toggle('启用云台控制', enabled, async (checked) => {
    if (!checked && !await confirmAction('关闭云台控制', '保存后将移除此摄像机的 ONVIF 配置和凭据，确认关闭？', '关闭控制')) return false;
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
  const webControl = toggle('允许工作台控制物理云台', Boolean(data.web_control), enabled => {
    if (enabled) data.web_control = true;
    else delete data.web_control;
  });
  panel('工作台操作权限', '默认关闭。启用后，编辑账号可从实时控制台申请短租约。设备需要支持具备安全超时的连续移动。').append(webControl);
}

// Only one target form is mounted. Remember the forms visited in this draft
// without retaining deleted targets or data from a prior login.
const gbTargetForms = new WeakSet();

function validateGBTargetDrafts() {
  const identifiers = ['id', 'server', 'server_id', 'domain', 'device_id', 'channel_id'];
  for (const [index, source] of config.sources.entries()) {
    for (const [position, target] of source.targets.entries()) {
      if (!gbTargetForms.has(target)) continue;
      // restoreOutputs keeps both stored literals and environment references
      // when the corresponding field of an existing target is left blank.
      const missing = identifiers.find(key => !target[key]?.trim()) ||
        (!target._key && ['username', 'password'].find(key => !hasSecret(target, key)));
      if (!missing) continue;
      navigate('source', index, 'targets', position);
      const input = page.querySelector('[data-field=' + missing + ']');
      const label = input.closest('label');
      const title = label.querySelector('span');
      const error = element('small', 'danger', '第 ' + (position + 1) + ' 个 GB28181 目标，请填写' + title.textContent + '。');
      title.id = 'gb-field-label';
      error.id = 'gb-field-error';
      label.append(error);
      input.setAttribute('aria-labelledby', title.id);
      input.setAttribute('aria-invalid', 'true');
      input.setAttribute('aria-describedby', error.id);
      input.addEventListener('input', () => {
        input.removeAttribute('aria-labelledby');
        input.removeAttribute('aria-invalid');
        input.removeAttribute('aria-describedby');
        title.removeAttribute('id');
        error.remove();
      }, {once: true});
      input.focus({preventScroll: true});
      label.scrollIntoView({block: 'center'});
      return false;
    }
  }
  return true;
}

function targetMediaIPs(target) {
  return field(target, 'media_ips', '独立媒体服务器 IPv4', {list: true, wide: true, placeholder: '多个地址以逗号或换行分隔', hint: '平台将 RTP 发往其他主机时，请填写已确认的媒体地址。留空仅允许信令服务器地址。'});
}

function targetStreamMode(target) {
  return field(target, 'stream_mode', '点播起始方式', {choices: {auto: '自动 · 等待下一关键帧', main: '主码流 · 就绪后立即发送'}});
}

function renderTargets(source) {
  const targets = source.targets;
  const viewer = source.virtual_source?.clock === 'viewer';
  const add = button('新增目标', () => {
    targetIndex = targets.push(newTarget()) - 1;
    changed();
    render();
    const id = page.querySelector('[data-field=id]');
    id.focus({preventScroll: true});
    // Native focus scrolling can leave the field clipped at fractional pixels.
    const bounds = id.closest('label').getBoundingClientRect();
    if (bounds.top < toolbar.getBoundingClientRect().bottom || bounds.bottom > innerHeight) {
      id.scrollIntoView({block: 'center'});
    }
  });
  const target = targets[targetIndex];
  if (!target) {
    panel('暂无 GB28181 目标', filterEnabled && !viewer ? '使用 RTSP、SRT 或 WHIP 输出时可留空。' : '使用 RTSP 输出时可留空。', add);
    return;
  }
  gbTargetForms.add(target);
  const remove = button('删除目标', async () => {
    if (!await confirmAction('删除 GB28181 目标', `删除目标「${target.id || '新目标'}」？保存后生效。`, '删除目标')) return;
    targets.splice(targetIndex, 1);
    targetIndex = Math.max(0, targetIndex - 1);
    changed();
    renderOutputSelection();
  }, 'quiet danger');
  const updateNames = outputSelection('选择 GB28181 目标', targets, targetIndex,
    targetConfigLabel, index => { targetIndex = index; }, [add], remove);
  const enabledControl = targetEnabledToggle(target, () => updateTargetList());
  const batch = targets.length > 1 ? targetBatchControls(targets, '当前视频源', () => {
    updateTargetList();
    page.querySelector('.outputs > select').focus({preventScroll: true});
  }) : null;
  function updateTargetList() {
    updateNames();
    enabledControl.querySelector('input').checked = !target.disabled;
    if (batch) updateTargetBatch(batch, targets);
  }
  if (batch) page.append(batch);
  updateTargetList();
  panel('平台连接', '停用平台会注销并结束点播。仅关闭默认点播时保留注册和目录。', row(enabledControl, targetPlaybackToggle(target))).append(
    field(target, 'id', '目标 ID', {required: true, placeholder: '如 platform-01', rename: updateNames}),
    field(target, 'server', 'SIP 服务器', {required: true, placeholder: '主机地址:端口'}),
    field(target, 'server_id', '服务器 ID', {required: true}),
    field(target, 'domain', 'SIP 域', {required: true}),
    targetMediaIPs(target)
  );
  const device = panel('设备与通道', '同一注册服务器下，各目标的设备、通道和注册标识需要彼此区分。');
  device.append(
    field(target, 'device_id', '设备 ID', {required: true}),
    field(target, 'channel_id', '通道 ID', {required: true}),
    field(target, 'registration_id', '注册 ID', {placeholder: '默认使用设备 ID'}),
    field(target, 'name', '通道名称', {placeholder: '默认使用通道 ID'}),
    targetStreamMode(target)
  );
  if (filterEnabled) {
    if (!viewer || target.filter) device.append(filterField(target));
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
  credentials(registration, target, 'GB28181', {required: !target._key});
  registration.append(
    numberField(target, 'register_expires_seconds', '注册有效期（秒）', 60, 86400),
    numberField(target, 'keepalive_seconds', '心跳间隔（秒）', 5, 3600)
  );
}

function setTargetEnabled(target, enabled) {
  if (enabled) delete target.disabled;
  else target.disabled = true;
}

function targetConfigLabel(target, index) {
  return (target.id || '新目标 ' + (index + 1)) + (target.disabled ? ' · 已停用' : '');
}

function targetEnabledToggle(target, refresh) {
  return toggle('启用此平台', !target.disabled, enabled => {
    setTargetEnabled(target, enabled);
    refresh();
  });
}

function targetPlaybackToggle(target) {
  const control = toggle('默认允许点播', !target.playback_paused, allowed => {
    if (allowed) delete target.playback_paused;
    else target.playback_paused = true;
  });
  control.title = '修改默认值并应用后，清除临时点播设置。关闭会结束该平台主通道及共享通道的点播。';
  return control;
}

function targetBatchControls(targets, scope, refresh) {
  function action(enabled, label) {
    const control = button(label, async () => {
      const count = targets.filter(entry => Boolean(entry.disabled) === enabled).length;
      if (!count || !await confirmAction(label, '将更改' + scope + '的 ' + count + ' 个 GB28181 目标。各目标的时段与账号设置会保留。保存并应用后生效。', label, false)) return;
      for (const entry of targets) setTargetEnabled(entry, enabled);
      changed();
      updateTargetBatch(controls, targets);
      refresh();
    }, 'quiet');
    control.dataset.gbBatch = enabled ? 'enable' : 'disable';
    return control;
  }
  const controls = row(action(true, '全部启用'), action(false, '全部停用'));
  controls.classList.add('gb-batch', 'wide');
  controls.setAttribute('role', 'group');
  controls.setAttribute('aria-label', scope + '的 GB28181 目标');
  updateTargetBatch(controls, targets);
  return controls;
}

function updateTargetBatch(controls, targets) {
  for (const item of controls.querySelectorAll('[data-gb-batch]')) {
    item.disabled = !targets.some(entry => Boolean(entry.disabled) === (item.dataset.gbBatch === 'enable'));
  }
}

function renderTargetSchedule(target, parent = page, lookup = () => page) {
  const schedule = target.schedule;
  const enabled = Boolean(schedule);
  const control = toggle('按时段注册', enabled, checked => {
    if (checked) {
      target.schedule = newSchedule();
    } else {
      delete target.schedule;
    }
    render();
    lookup()?.querySelector('.target-schedule [role=switch]')?.focus({preventScroll: true});
  });
  const grid = panel('注册时段', '开启后仅在设定时段注册，关闭后全天注册。停用平台会保留此时段。', control, parent);
  grid.parentElement.classList.add('target-schedule');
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

function scheduleDateList(schedule, key, title, hint, remember, notify) {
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
        remember?.();
        dates[index] = input.value;
        notify();
      };
      const remove = button('移除日期', () => {
        remember?.();
        dates.splice(index, 1);
        notify();
        refresh();
      }, 'quiet danger');
      content.append(row(input, remove));
    });
    const add = button('添加日期', () => {
      remember?.();
      dates.push('');
      notify();
      refresh();
      content.querySelectorAll('input[type=date]').item(dates.length - 1)?.focus();
    }, 'quiet');
    add.disabled = dates.length >= 64;
    content.append(add);
  }

  refresh();
  return group;
}

function scheduleFields(grid, schedule, remember, notify = changed) {
  grid.append(
    field(schedule, 'time_zone', '时区（IANA）', {notify, required: true, placeholder: 'Asia/Shanghai', hint: '例如 Asia/Shanghai 或 America/Los_Angeles。'}),
    field(schedule, 'start', '开始时间', {notify, type: 'time', required: true}),
    field(schedule, 'end', '结束时间', {notify, type: 'time', required: true})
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
      remember?.();
      const selected = weekdays.filter(([value]) =>
        value === day ? input.checked : schedule.days?.includes(value)
      ).map(([value]) => value);
      schedule.days = selected;
      notify();
    };
    item.append(input, document.createTextNode(label));
    choices.append(item);
  }
  group.append(choices, element('small', '', '至少选择一个星期或额外日期。结束时间早于开始时间时跨午夜，以开始日期为准。'));
  grid.append(group,
    scheduleDateList(schedule, 'include_dates', '额外生效日期', 'ISO 日期按上方 IANA 时区的当地日历解释，可让未选星期的单日也运行。最多 64 天。', remember, notify),
    scheduleDateList(schedule, 'exclude_dates', '停用日期', '停用日期优先于星期和额外生效日期。跨午夜窗口按开始日期决定是否排除。最多 64 天。', remember, notify));
  if (remember) grid.addEventListener('input', event => {
    if (['time_zone', 'start', 'end'].includes(event.target.dataset.field)) remember();
  }, true);
}

function renderOutputs(source) {
  const outputs = source.rtsp_outputs;
  const viewer = source.virtual_source?.clock === 'viewer';
  const add = output => {
    outputIndex = outputs.push(output) - 1;
    changed();
    render();
    page.querySelector(Object.hasOwn(output, 'path') ? '[data-field=path]' : '[data-field=publish_url]').focus();
  };
  const additions = [button('新增拉流路径', () => add({path: ''}))];
  if (!viewer) additions.push(button('新增主动发布', () => add({publish_url: ''})));
  const output = outputs[outputIndex];
  if (!output) {
    panel('暂无 RTSP 输出', viewer ? '独立点播通过本地拉流路径为每个客户端从头播放。' :
      '提供本地路径供客户端拉流，或主动发布到远端 RTSP 服务器。两种方式可同时使用。', row(...additions));
    return;
  }
  const remove = button('删除输出', async () => {
    if (!await confirmAction('删除 RTSP 输出', '删除本条 RTSP 输出和关联的凭据？保存后生效。', '删除输出')) return;
    outputs.splice(outputIndex, 1);
    outputIndex = Math.max(0, outputIndex - 1);
    changed();
    renderOutputSelection();
  }, 'quiet danger');
  const outputName = (entry, i) => {
    const name = Object.hasOwn(entry, 'path') ? entry.path || '新拉流路径' : publishedOutputName(entry, '主动发布');
    return (i + 1) + ' · ' + name + (entry.disabled ? ' · 已停用' : '');
  };
  const updateNames = outputSelection('选择 RTSP 输出', outputs, outputIndex, outputName,
    index => { outputIndex = index; }, additions, remove);
  const pull = Object.hasOwn(output, 'path');
  const enable = outputEnabledToggle(output, '启用此 RTSP 输出', updateNames);
  const grid = panel(pull ? '拉流路径' : '主动发布', secretHint, enable);
  if (pull) {
    grid.append(rtspPathField(output, {rename:updateNames}));
  } else {
    grid.append(field(output, 'publish_url', '发布地址', {secret: true, placeholder: '${RTSP_PUBLISH_URL}'}));
    grid.append(publishedOutputIDField(output, {rename:updateNames}));
  }
  if (filterEnabled && (!viewer || output.filter)) grid.append(filterField(output));
  const removeLogin = !pull && (hasSecret(output, 'username') || hasSecret(output, 'password')) &&
    clearSecrets(output, ['username', 'password'], '移除独立账号');
  const auth = panel(pull ? '拉流认证' : '发布认证', pull ? '用户名和密码均必填。' : '发布地址已包含凭据时，请留空或移除原有独立账号。', removeLogin);
  credentials(auth, output, 'RTSP');
}

function rtspPathField(output, options = {}) {
  return field(output, 'path', '路径', {placeholder:'/live/cam',
    hint:'监听地址 ' + (config.rtsp_listen || '127.0.0.1:8554') + '，可在「网络与日志」中修改。', ...options});
}

const outputIDPattern = /^(?!\.{1,2}$)[A-Za-z0-9._\-]{1,128}$/;

function validOutputID(id) {
  return typeof id === 'string' && outputIDPattern.test(id);
}

function publishedOutputName(output, title) {
  return validOutputID(output.id) ? title + ' · ' + output.id : title;
}

function duplicatePublishedOutput() {
  const protocols = [['RTSP 发布','rtsp_outputs'], ['SRT','srt_outputs'], ['WHIP','whip_outputs']];
  const sources = config.sources.flatMap(source => [{name:source.id, source},
    ...(source.virtual_channels || []).map(channel => ({name:source.id + '#' + channel.id, source:channel}))]);
  for (const [protocol, field] of protocols) {
    const ids = new Map();
    for (const {name, source} of sources) {
      for (const {id, path} of source[field] || []) {
        if (path || !validOutputID(id)) continue;
        if (ids.has(id)) return protocol + '输出 ID「' + id + '」重复。请检查「' + ids.get(id) + '」与「' + name + '」的发布设置。';
        ids.set(id, name);
      }
    }
  }
  return '';
}

function publishedOutputIDField(output, {notify = changed, rename} = {}) {
  const label = field(output, 'id', '输出 ID（可选）', {
    placeholder:'live-main', rename,
    hint:(filterEnabled ? '可用于直播计时。' : '') + '同协议内唯一，限 128 位字母、数字或 . _ -，排除单独的 . 和 ..',
    notify:() => {
      if (!output.id) delete output.id;
      notify();
    }
  });
  const input = label.querySelector('input');
  input.maxLength = 128;
  input.pattern = outputIDPattern.source;
  return label;
}

function outputCount(source) {
  return source.targets.length + source.rtsp_outputs.length + source.srt_outputs.length + source.whip_outputs.length;
}

function sourceOutputCount(source) {
  let count = outputCount(source);
  for (const channel of source.virtual_channels || []) {
    count += (channel.targets?.length || 0) + (channel.rtsp_outputs?.length || 0);
  }
  return count;
}

function renderOutputSelection() {
  render();
  page.querySelector('.outputs > select, .panel button')?.focus();
}

function outputSelection(label, outputs, selectedIndex, outputName, choose, additions, remove) {
  const selector = element('select');
  selector.setAttribute('aria-label', label);
  function updateNames() {
    selector.replaceChildren();
    outputs.forEach((entry, i) => selector.add(new Option(outputName(entry, i), i)));
    selector.selectedIndex = selectedIndex;
  }
  updateNames();
  selector.onchange = () => {
    choose(selector.selectedIndex);
    renderOutputSelection();
  };
  const tools = row(selector, ...additions, remove);
  tools.classList.add('outputs');
  page.append(tools);
  return updateNames;
}

function renderPublishing(source, protocol) {
  const whip = protocol === 'WHIP';
  const outputs = whip ? source.whip_outputs : source.srt_outputs;
  const index = whip ? whipOutputIndex : srtOutputIndex;
  function choose(selected) {
    if (whip) whipOutputIndex = selected;
    else srtOutputIndex = selected;
  }
  const add = button('新增 ' + protocol + ' 发布', () => {
    choose(outputs.push({url: ''}) - 1);
    changed();
    render();
    page.querySelector('[data-field=url]').focus();
  });
  const description = whip ?
    '支持 H.264/H.265 视频和可选的 8 kHz 单声道 G.711 A-law/μ-law 音频。接收端 SDP 需接受对应编码。使用完整 ICE 候选收集，未启用 STUN、TURN 或 trickle ICE。' :
    '通过 MPEG-TS 发布 H.264/H.265 视频和可选的 8 kHz 单声道 G.711 A-law/μ-law 音频。G.711 使用私有映射，接收端需识别 G711 注册描述符和扩展字段。';
  const output = outputs[index];
  if (!output) {
    panel('暂无 ' + protocol + ' 输出', description, add);
    return;
  }
  const remove = button('删除输出', async () => {
    if (!await confirmAction('删除 ' + protocol + ' 输出', '删除本条 ' + protocol + ' 输出和关联地址？保存后生效。', '删除输出')) return;
    outputs.splice(index, 1);
    choose(Math.max(0, index - 1));
    changed();
    renderOutputSelection();
  }, 'quiet danger');
  const updateNames = outputSelection('选择 ' + protocol + ' 输出', outputs, index,
    (item, i) => (i + 1) + ' · ' + publishedOutputName(item, protocol + ' 发布') + (item.disabled ? ' · 已停用' : ''), choose, [add], remove);
  const enable = outputEnabledToggle(output, '启用此 ' + protocol + ' 输出', updateNames);
  const format = whip ? '填写完整的 HTTP(S) WHIP 地址。' : '格式为 srt://主机:端口，可在查询参数中设置 passphrase。';
  panel(protocol + ' 发布', description, enable).append(
    field(output, 'url', whip ? 'WHIP 地址' : 'SRT 发布 URL', {
      secret: true, placeholder: '$' + '{' + protocol + '_OUTPUT_URL}', wide: true,
      hint: format + '建议使用环境变量。留空保留已保存的地址。移除地址请使用「删除输出」。'
    }),
    publishedOutputIDField(output, {rename:updateNames}),
    filterField(output)
  );
}

function renderSource() {
  const source = config.sources[sourceIndex];
  if (!source) {
    if (filterEnabled) {
      page.append(element('h1', '', '新增视频源'), sourceTypeChoices());
      return;
    }
    const empty = element('section', 'panel empty');
    empty.append(element('h1', '', '添加第一台摄像机'),
      element('p', 'description', '填写 RTSP 输入，再添加 GB28181 目标或 RTSP 输出。'),
      button('新增摄像机', addSource, 'primary'));
    page.append(empty);
    return;
  }
  const channel = source.virtual_source;
  const heading = element('h1', '', source.id || (channel ? '新频道' : '新摄像机'));
  heading.id = 'source-name';
  const dependentComposites = config.sources.filter(entry => entry.composite?.sources.includes(source.id));
  const channelReferences = filterEnabled ? channelSourceSlots(source.id) : [];
  const dependentChannels = filterEnabled ? [...new Set([...channelReferences, ...dependentComposites.flatMap(entry => channelSourceSlots(entry.id))]
    .map(ref => ref.entry.id))] : [];
  const enable = toggle(source.composite ? '启用拼接源' : '启用此视频源', !source.disabled, async active => {
    if (!active) {
      if (dependentChannels.length) {
        message('请先更换频道「' + dependentChannels.join('、') + '」使用的直播节目来源或片尾来源。', 'error');
        return false;
      }
      const dependencies = dependentComposites.map(entry => entry.id).join('、');
      const affected = [outputCount(source) + ' 个直接输出', (source.virtual_channels?.length || 0) + ' 个虚拟通道'];
      const impact = '应用后将暂停预览、录像和' + affected.join('、') + (dependencies ? '，并暂停依赖拼接：' + dependencies : '') + '。配置会保留。';
      if (!await confirmAction('暂停视频源', impact, '暂停来源')) return false;
    }
    setEnabled(source, active);
    changed();
    render();
    page.querySelector('[data-source-enabled]')?.focus();
  }, false);
  enable.querySelector('input').dataset.sourceEnabled = '';
  const remove = button(source.composite ? '删除拼接源' : channel ? '删除频道' : '删除摄像机', async () => {
    if (channelReferences.length) {
      message('请先更换频道「' + dependentChannels.join('、') + '」使用的直播节目来源或片尾来源。', 'error');
      return;
    }
    const dependency = config.sources.find(entry => entry.composite?.sources.includes(source.id));
    if (dependency) {
      message('请先从拼接源「' + dependency.id + '」中移除此视频源。', 'error');
      return;
    }
    if (!await confirmAction('删除视频源', `删除来源「${heading.textContent}」和关联的 ${sourceOutputCount(source)} 个输出？保存后生效。`, '删除来源')) return;
    config.sources.splice(sourceIndex, 1);
    changed();
    navigate('source', Math.max(0, sourceIndex - 1));
  }, 'quiet danger');
  const titleRow = row(heading, row(enable, remove));
  titleRow.classList.add('source-heading');
  page.append(titleRow);
  const pausedBy = source.composite?.sources.filter(id => config.sources.some(input => input.id === id && input.disabled)) || [];
  if (pausedBy.length && !source.disabled) page.append(element('p', 'description', '以下输入暂停时，本拼接也会暂停：' + [...new Set(pausedBy)].join('、')));
  const tabs = element('nav', 'tabs');
  tabs.setAttribute('aria-label', channel ? '频道配置' : '摄像机配置');
  const sections = {
    input: channel ? '频道内容' : source.composite ? '拼接设置' : '输入与重连',
    ...(channel && {program: '节目编排'}),
    ...(channel && gatewayRunning && {monitor: '预备与直播'}),
    targets: `GB28181 目标 (${source.targets.length})`,
    outputs: `RTSP 输出 (${source.rtsp_outputs.length})`,
    srt: `SRT 输出 (${source.srt_outputs.length})`,
    whip: `WHIP 输出 (${source.whip_outputs.length})`
  };
  if (!filterEnabled) {
    delete sections.srt;
    delete sections.whip;
  }
  if (filterEnabled && !source.composite) sections.virtual = '虚拟通道 (' + (source.virtual_channels?.length || 0) + ')';
  if (onvifEnabled && !source.composite && !channel) sections.onvif = 'ONVIF';
  if (channel) {
    if (channel.clock === 'viewer') {
      if (!source.srt_outputs.length) delete sections.srt;
      if (!source.whip_outputs.length) delete sections.whip;
      if (!source.virtual_channels?.length) delete sections.virtual;
    }
    sections.advanced = '运行参数';
    sections.check = '检查与应用';
    tabs.classList.add('channel-tabs');
  }
  if (!Object.hasOwn(sections, tab)) tab = 'input';
  for (const [id, name] of Object.entries(sections)) {
    const control = button(name, () => {
      tab = id;
      render();
      page.querySelector('.tabs [aria-current=page]').focus({preventScroll: true});
    });
    if (tab === id) control.setAttribute('aria-current', 'page');
    tabs.append(control);
  }
  if (channel) mountChannelTabs(tabs);
  else page.append(tabs);
  if (tab === 'targets') renderTargets(source);
  else if (tab === 'outputs') renderOutputs(source);
  else if (tab === 'srt' || tab === 'whip') renderPublishing(source, tab.toUpperCase());
  else if (tab === 'onvif') renderOnvif(source);
  else if (tab === 'virtual') renderVirtualChannels(source);
  else if (channel) renderChannel(source);
  else {
    if (source.composite) renderComposite(source);
    else renderInput(source);
    renderQueue(source);
  }
}

function updateWorkspaceLocation() {
  const location = [page.querySelector('h1')?.textContent, page.querySelector('.tabs [aria-current="page"]')?.textContent]
    .filter(Boolean).join(' / ');
  $('workspace-location').textContent = $('workspace-location').title = location;
}

function renderSidebar() {
  if (readOnlyMode && !readOnlyScreens.includes(screen)) screen = 'status';
  const monitorAvailable = !monitorRole && (readOnlyMode || !$('reload').hidden);
  for (const name of ['network', 'branding', 'live-console', ...monitorScreens, ...processingScreens, 'history', 'workflow', 'variables', 'script-studio']) {
    const monitoringScreen = monitorScreens.includes(name);
    $(name).hidden = readOnlyMode && !readOnlyScreens.includes(name) || monitoringScreen && name !== 'status' && !monitorAvailable ||
      name === 'live-console' && (!gatewayRunning || monitorRole === 'observer' || monitorRole === 'viewer' && !monitorHasLive) ||
      name === 'asset-library' && Boolean(monitorRole) ||
      name === 'schedule-monitor' && (!gatewayRunning || Boolean(monitorRole)) ||
      processingScreens.includes(name) && !filterEnabled || ['workflow', 'variables', 'script-studio'].includes(name) && !variablesEnabled;
    $(name).setAttribute('aria-current', screen === name ? 'page' : 'false');
  }
  const channel = config.sources[sourceIndex]?.virtual_source ? sourceIndex : config.sources.findIndex(source => source.virtual_source);
  for (const [id, section] of [['channel-schedule', 'program'], ['channel-console', 'monitor']]) {
    const shortcut = $(id);
    shortcut.hidden = readOnlyMode || !filterEnabled || channel < 0 || section === 'monitor' && !gatewayRunning;
    shortcut.title = shortcut.hidden ? '' : shortcut.textContent + ' · ' + config.sources[channel].id;
    shortcut.onclick = shortcut.hidden ? null : () => {
      if (screen !== 'source' || sourceIndex !== channel || tab !== section) return navigate('source', channel, section);
      closeMenus();
      page.querySelector('.tabs [aria-current=page]')?.focus();
    };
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
  $('solution-package').hidden = readOnlyMode || !variablesEnabled;
  $('save').hidden = readOnlyMode;
  $('brand-settings').hidden = readOnlyMode;
  $('edit-state').title = monitorRole === 'observer' ? '仅查看授权范围内的运行指标' : readOnlyMode ? '只读账号可查看监控数据、预览和素材库' : '';
  $('workspace').classList.toggle('viewer', readOnlyMode);
  if (!filterEnabled && processingScreens.includes(screen)) screen = 'status';
  $('source-title').textContent = `视频源 (${config.sources.length})`;
  $('sources').replaceChildren();
  config.sources.forEach((source, index) => {
    const node = button('', () => navigate('source', index));
    const title = element('span', 'ellipsis', source.id || (source.virtual_source ? '新频道 ' : '新摄像机 ') + (index + 1));
    title.title = title.textContent;
    node.append(element('span', source.composite ? 'stack' : source.virtual_source ? 'channel-source-icon' : 'cam-icon'), title, element('small', '', `${sourceOutputCount(source)} 输出`));
    if (screen === 'source' && index === sourceIndex) node.setAttribute('aria-current', 'page');
    $('sources').append(node);
  });
}

function render() {
  const openChannels = screen === 'source' && tab === 'virtual' && $('source-name')?.textContent === config.sources[sourceIndex]?.id &&
    new Set(Array.from(page.querySelectorAll('.virtual-channel[open]'), node => node.querySelector('[data-field=id]').value));
  const enhancement = screen === 'enhancement' && page.querySelector('.enhancement-card');
  const openSections = enhancement && enhancement.dataset.filter === config.filters[filterIndex]?.id &&
    new Set(Array.from(enhancement.querySelectorAll('details[open]'), node => node.dataset.enhancement));
  dismissActionDialog?.();
  dismissObjectMenu?.(false);
  closeBrandingEditor();
  closeWorkflow();
  closeScriptStudio();
  closeFilterEditor();
  closeDirectorEditor();
  closeScheduleMonitor();
  closeVariables();
  closeAssetLibrary();
  closeChannelEditor?.();
  closeLiveConsole();
  stopDigitalViewCruise();
  stopPolling();
  renderSidebar();
  page.closest('.content').classList.toggle('director-content', screen === 'director');
  page.dataset.screen = screen;
  if (preview && preview.screen !== screen) {
    if (filterScreens.includes(preview.screen) && filterScreens.includes(screen)) preview.screen = screen;
    else stopPreview();
  }
  page.replaceChildren();
  if (monitoring()) renderStatus();
  else if (screen === 'live-console') renderLiveConsole();
  else if (screen === 'history') renderHistory();
  else if (filterScreens.includes(screen)) renderFilters();
  else if (screen === 'director') renderSceneDirector();
  else if (screen === 'schedule-monitor') renderScheduleMonitor();
  else if (screen === 'asset-library') renderAssetLibrary();
  else if (screen === 'digital-view') renderDigitalView();
  else if (screen === 'variables') renderVariables();
  else if (screen === 'workflow') renderWorkflow();
  else if (screen === 'script-studio') renderScriptStudio();
  else if (screen === 'network') renderNetwork();
  else if (screen === 'branding') renderBranding();
  else renderSource();
  updateWorkspaceLocation();
  if (openChannels) {
    for (const node of page.querySelectorAll('.virtual-channel')) {
      if (openChannels.has(node.querySelector('[data-field=id]').value)) node.open = true;
    }
  }
  if (openSections?.size) {
    for (const section of page.querySelectorAll('.enhancement-details')) {
      section.open = openSections.has(section.dataset.enhancement);
    }
  }
  refreshDraftPreview();
}

function navigate(next, index = sourceIndex, section = 'input', position = 0) {
  if (monitorRole && next !== 'status' && !(monitorRole === 'viewer' && monitorHasLive && next === 'live-console')) return;
  if (readOnlyMode && !readOnlyScreens.includes(next)) return;
  closeRecordingFiles?.();
  const active = document.activeElement;
  const focusPage = active === $('brand-settings') || active?.closest('.nav-search') || !navScrim.hidden && sidebar.contains(active);
  closeMenus();
  message('');
  screen = next;
  sourceIndex = index;
  targetIndex = section === 'targets' ? position : 0;
  outputIndex = section === 'outputs' ? position : 0;
  srtOutputIndex = section === 'srt' ? position : 0;
  whipOutputIndex = section === 'whip' ? position : 0;
  tab = section;
  render();
  window.scrollTo(0, 0);
  if (focusPage) {
    const heading = page.querySelector('h1');
    if (heading) {
      heading.tabIndex = -1;
      heading.focus({preventScroll: true});
    }
  }
}

function addSource() {
  if (filterEnabled) return openSourceTypeDialog();
  addCameraSource();
}

function addCameraSource() {
  const index = config.sources.push(newSource()) - 1;
  changed();
  navigate('source', index);
  page.querySelector('[data-field=id]').focus();
}

$('add-source').onclick = addSource;
$('add-composite').onclick = addComposite;
$('branding').onclick = () => navigate('branding');
$('brand-settings').onclick = $('branding').onclick;
$('network').onclick = () => navigate('network');
$('filters').onclick = () => navigate('filters', sourceIndex);
$('enhancement').onclick = () => navigate('enhancement', sourceIndex);
$('director').onclick = () => navigate('director', sourceIndex);
$('schedule-monitor').onclick = () => navigate('schedule-monitor', sourceIndex);
$('asset-library').onclick = () => openAssetLibrary();
$('digital-view').onclick = () => navigate('digital-view', sourceIndex);
$('live-console').onclick = () => navigate('live-console', sourceIndex);
$('variables').onclick = () => navigate('variables');
$('workflow').onclick = () => navigate('workflow');
$('script-studio').onclick = () => navigate('script-studio');
for (const name of [...monitorScreens, 'history']) $(name).onclick = () => navigate(name);

function stopPolling() {
  stopPlaybackSamples();
  clearTimeout(playbackRefresh);
  playbackRefresh = undefined;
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
    suspendChannelMedia?.();
  }
  else if (config && monitoring() && !$('workspace').inert) startPolling();
});

function renderStatus() {
  const tools = row(button('立即刷新', refreshStatus));
  if (!$('reload').hidden) tools.prepend(button('下载诊断', () => action('diagnostics')));
  const heading = element('div', 'status-title');
  const info = element('p', 'description', '正在读取网关状态…');
  info.id = 'updated';
  heading.append(element('h1', '', $(screen).textContent), info);
  const header = row(heading, tools);
  header.classList.add('status-heading');
  page.append(header);
  const container = element('div');
  container.id = 'live';
  if (screen === 'status') page.append(previewPanel());
  page.append(container);
  startPolling();
}

async function refreshStatus() {
  if (statusRequest || $('gb-playback') || playbackRefresh) return;
  const requestController = new AbortController();
  statusRequest = requestController;
  const {signal} = requestController;
  try {
    const result = await request('status', signal);
    if (signal.aborted || $('gb-playback')) return;
    const uptime = result.running && result.uptime_seconds != null ? '运行 ' + duration(result.uptime_seconds).replaceAll(' ', '') + ' · ' : '';
    const updated = new Date().toLocaleTimeString('zh-CN', {hour12: false});
    $('updated').textContent = uptime + '每 5 秒刷新 · ' + updated + ' 更新';
    sampleResources(result);
    if (screen === 'resources') showResources(result);
    else if (screen === 'playbacks') showPlaybacks(result);
    else if (screen === 'topology') showTopology(result);
    else showStatus(result);
  } catch (error) {
    if (signal.aborted) return;
    if (error.status === 401) lock('编辑码已失效，请重新登录。');
    else {
      $('updated').textContent = `状态更新失败，5 秒后重试。${error.message}`;
      if (error.status === 403) $('flow-details')?.close();
      const notice = $('flow-details')?.querySelector('.flow-notice');
      if (notice) {
        notice.dataset.failed = 'true';
        notice.textContent = '状态更新失败，当前仍显示上次采样。';
      }
    }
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

function stateBadge(state, isTarget = false, program) {
  const labels = {
    idle: '按需待机', connecting: '正在连接', streaming: '拉流中', retrying: isTarget ? '注册重试中' : '输入重连中',
    disabled: '已停用', scheduled: '时段外', waiting_keyframe: '等待关键帧', registering: '注册中', registered: '已注册',
    unavailable: '当前不可用', encoding: '编码中', queued: '等待编码', standby: '占位画面', ended: '本轮已结束'
  };
  if (program) {
    labels.connecting = '正在准备素材';
    labels.retrying = '素材读取重试中';
    labels.scheduled = '等待开播时间';
    labels.streaming = program.pending ? '节目切换中' : program.backup ? '备用画面' : program.paused ? '节目已暂停' : '节目播出中';
  }
  const kind = ['registered', 'streaming'].includes(state) ? 'ok' : state === 'retrying' ? 'failed' : 'waiting';
  return element('span', `badge ${kind}`, labels[state] || '状态未知');
}

function diagnostics(source) {
  const issues = [];
  const program = source.virtual_program;
  const hints = source.id?.includes('#') ? {
    idle: '有订阅时启用此通道。',
    waiting_keyframe: '正在等待通道编码输出，可在流拓扑查看来源和处理分支。'
  } : program ? {
    idle: program.clock === 'viewer' ? '通过 GB 或 RTSP 点播。每个点播会话从片头开始。' : '播放按需启动。可在预备与直播中查看节目和运行状态。',
    connecting: '正在校验和准备本地素材。',
    queued: '正在等待编码资源。请在资源页查看活跃和排队中的处理分支。',
    waiting_keyframe: '正在等待素材分支输出可解码画面。',
    retrying: '请检查素材是否在受控目录中并通过校验，以及 FFmpeg 或暂存空间是否可用。',
    ended: '节目已按片尾策略结束。重新开播前可在预备与直播中检查当前节目。'
  } : {
    idle: '有接收端订阅或开启预览时开始拉流。',
    connecting: '若连接时间较长，请检查摄像机地址、端口和网络。',
    waiting_keyframe: '正在等待可解码画面。若持续等待，请检查摄像机关键帧间隔。',
    retrying: '请核对 RTSP 地址、账号和权限。若网络限制 UDP，可尝试 TCP。'
  };
  if (hints[source.state]) issues.push(hints[source.state]);
  if (!program && source.lost_packets > 0) issues.push('若丢包持续增加，请检查摄像机网络或切换到 TCP。');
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

function virtualStatusDetails(program) {
  const mode = program.clock === 'viewer' ? '独立点播' : '共享节目';
  const codec = program.video_mode === 'copy' ? '原码直传' : channelCodecName(program) + ' 编码';
  const seconds = value => ((value || 0) / 1000).toFixed(1);
  const progress = program.item_duration_ms > 0 ? seconds(program.item_position_ms) + ' / ' + seconds(program.item_duration_ms) + ' 秒' : '';
  return [mode, codec,
    program.clock === 'viewer' ? '观看中 ' + (program.viewers || 0) + ' 人' : program.item_index > 0 && '节目 ' + program.item_index,
    program.clock === 'viewer' && program.reserved_viewers > 0 && '准备中 ' + program.reserved_viewers + ' 人',
    program.clock !== 'viewer' && progress, '编码启动 ' + (program.encoder_starts || 0) + ' 次', '转封装 ' + (program.copy_starts || 0) + ' 次',
    program.skipped_items > 0 && '已跳过 ' + program.skipped_items + ' 条'];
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
  const sip = target.signaling;
  if (sip) {
    if (sip.registrations) row.append(element('span', '', '注册确认 ' + sip.registrations));
    if (sip.keepalives) {
      const heartbeat = element('span', '', '心跳确认 ' + sip.keepalives);
      if (sip.last_keepalive_unix) {
        heartbeat.title = '最近确认 ' + new Date(sip.last_keepalive_unix * 1000).toLocaleString('zh-CN', {hour12:false});
      }
      row.append(heartbeat);
    }
    if (sip.catalog_queries) {
      row.append(element('span', '', '目录确认 ' + (sip.catalog_responses || 0) + ' / ' + sip.catalog_queries));
    }
    if (sip.registration_failures) row.append(element('span', 'danger', '注册失败 ' + sip.registration_failures));
    if (sip.keepalive_failures) row.append(element('span', 'danger', '心跳失败 ' + sip.keepalive_failures));
    if (sip.catalog_failures) row.append(element('span', 'danger', '目录失败 ' + sip.catalog_failures));
  }
  if (target.invites || target.accepted_invites || target.rejected_invites || target.confirmed_calls) {
    row.append(element('span', '', '累计 INVITE ' + (target.invites || 0)),
      element('span', '', '接受 ' + (target.accepted_invites || 0)),
      element('span', '', '拒绝 ' + (target.rejected_invites || 0)),
      element('span', '', '收到 ACK ' + (target.confirmed_calls || 0)));
  } else if (target.state === 'registered' && !target.sessions && !target.video_frames) {
    row.append(element('span', '', '尚未收到 INVITE'));
  }
  if (target.pending_acks) row.append(element('span', '', '等待 ACK ' + target.pending_acks));
  if (target.ack_timeouts) row.append(element('span', 'danger', 'ACK 超时 ' + target.ack_timeouts));
  if (target.media_errors) row.append(element('span', 'danger', '媒体发送失败 ' + target.media_errors));
  if (target.last_rejection) {
    const reasons = {identity: '身份无效', unknown_dialog: '对话不存在', pending: '重复邀请', cancelled: '平台取消',
      sdp: 'SDP 格式不支持', media_ip: '媒体 IP 不在允许列表，请核对独立媒体地址',
      rtp_unavailable: '无法创建 RTP 会话', response_failed: '响应发送失败', playback_paused: '已暂停点播'};
    const when = new Date(target.last_reject_unix * 1000).toLocaleString('zh-CN', {hour12: false});
    const reason = reasons[target.last_rejection] || callReasons[target.last_rejection] || target.last_rejection;
    row.append(element('span', 'danger', '上次拒绝 ' + when + ' · ' + reason));
  }
  return row;
}

function playbackTargetKey(target) {
  return JSON.stringify([target.id, target.device_id, target.playback_revision]);
}

function playbackPolicyLabel(target) {
  return (target.playback_paused ? '点播已暂停' : '允许点播') + (target.playback_override ? ' · 临时设置' : ' · 默认');
}

// Status comes from the active gateway. The editor can already contain a
// different draft, including duplicate names while a source is being copied.
function monitorBinding(source) {
  function uniqueIndex(entries, id) {
    if (!id || !entries) return -1;
    const index = entries.findIndex(entry => entry.id === id);
    return index >= 0 && entries.findLastIndex(entry => entry.id === id) === index ? index : -1;
  }
  const [parentID, channelID, extra] = source.id.split('#');
  const index = extra === undefined ? uniqueIndex(config.sources, parentID) : -1;
  const parent = config.sources[index];
  const nested = channelID !== undefined;
  const channelIndex = uniqueIndex(parent?.virtual_channels, channelID);
  const settings = nested ? parent?.virtual_channels?.[channelIndex] : parent;

  function open(section = 'input', position = 0) {
    if (!settings || readOnlyMode) return;
    if (nested) {
      navigate('source', index, 'virtual');
      const card = page.querySelectorAll('.virtual-channel')[channelIndex];
      if (!card) return;
      card.open = true;
      let field = card.querySelector('[data-field=id]');
      if (section === 'targets') field = card.querySelectorAll('.virtual-target [data-field=id]')[position];
      if (section === 'outputs') field = card.querySelectorAll('.virtual-output :is([data-field=path],[data-field=publish_url])')[position];
      field?.focus({preventScroll: true});
      field?.scrollIntoView({block: 'center'});
      return;
    }
    navigate('source', index, section, position);
    if (['targets', 'outputs', 'srt', 'whip'].includes(section)) {
      page.querySelector('.outputs > select')?.focus({preventScroll: true});
    }
  }

  function identities(entries) {
    const positions = new Map();
    for (const [i, target] of (entries || []).entries()) {
      if (!target.id || !target.device_id) continue;
      const key = JSON.stringify([target.id, target.device_id]);
      positions.set(key, positions.has(key) ? -1 : i);
    }
    return positions;
  }
  const runtime = identities(source.targets);
  const draft = identities(settings?.targets);
  const targets = (source.targets || []).map(target => {
    const key = JSON.stringify([target.id, target.device_id]);
    const conflict = runtime.get(key) === -1 || draft.get(key) === -1;
    const position = draft.get(key);
    const matched = !conflict && position >= 0;
    const valid = Number.isSafeInteger(target.playback_revision) && target.playback_revision > 0;
    let reason = '';
    if (conflict) reason = '目标 ID 冲突';
    else if (!matched) reason = '与编辑配置不匹配';
    else if (!valid) reason = '缺少有效点播修订';
    return {target, key: conflict ? playbackTargetKey(target) : key, reason,
      configure: matched ? () => open('targets', position) : null};
  });
  return {index, settings, nested, targets, open};
}

function openGBPlayback(source, targets, preselected = null) {
  if (readOnlyMode || screen !== 'status' || $('gb-playback')) return;
  const trigger = document.activeElement;
  const dialog = element('dialog', 'action-dialog gb-playback-dialog');
  dialog.id = 'gb-playback';
  dialog.setAttribute('aria-labelledby', 'gb-playback-title');
  dialog.setAttribute('aria-describedby', 'gb-playback-description');
  const title = Object.assign(element('h2', '', '管理点播'), {id: 'gb-playback-title'});
  const description = element('p', '', '暂停会结束所选平台的现有点播，注册、心跳及目录继续工作。恢复后请在平台重新点播。');
  description.id = 'gb-playback-description';
  const actionLabel = element('label', '', '操作');
  const action = element('select');
  action.add(new Option('暂停点播', 'pause'));
  action.add(new Option('恢复点播', 'resume'));
  action.add(new Option('使用保存的默认设置', 'reset'));
  if (preselected?.playback_paused) action.value = 'resume';
  actionLabel.append(action);
  const choices = element('fieldset', 'gb-playback-targets');
  choices.append(element('legend', '', '来源 ' + source.id));
  const form = element('form');
  const fields = [];
  for (const {target, reason} of targets) {
    const checkbox = element('input');
    checkbox.type = 'checkbox';
    checkbox.checked = target === preselected;
    checkbox.disabled = Boolean(reason);
    const label = element('label', 'gb-playback-choice');
    const details = element('span');
    details.append(element('strong', '', target.id), element('small', '', [target.device_id, reason || playbackPolicyLabel(target)].filter(Boolean).join(' · ')));
    label.append(checkbox, details);
    choices.append(label);
    fields.push({target, checkbox});
  }
  const info = element('p', 'description');
  const error = element('small', 'danger');
  error.setAttribute('role', 'alert');
  const apply = element('button', 'primary', '应用操作');
  apply.type = 'submit';
  let busy = false;
  let stale = false;
  const close = button('×', () => dialog.close(), 'quiet');
  close.setAttribute('aria-label', '关闭对话框');
  const cancel = button('取消', () => dialog.close());
  function selected() {
    return fields.filter(({checkbox}) => checkbox.checked && !checkbox.disabled).map(({target}) => target);
  }
  function update() {
    const count = selected().length;
    info.textContent = count ? '已选 ' + count + ' 个目标' : '请选择要操作的目标';
    if (count > 64) info.textContent += '，每次最多 64 个';
    apply.disabled = busy || stale || count === 0 || count > 64;
    close.disabled = cancel.disabled = action.disabled = choices.disabled = busy;
  }
  function refreshWhenSampled() {
    clearTimeout(playbackRefresh);
    playbackRefresh = setTimeout(() => {
      playbackRefresh = undefined;
      if (config && screen === 'status' && !document.hidden) refreshStatus();
    }, 1100);
  }
  choices.onchange = update;
  dialog.oncancel = event => { if (busy) event.preventDefault(); };
  dialog.onclose = () => {
    dialog.remove();
    if (trigger?.isConnected) trigger.focus({preventScroll: true});
    if (config && screen === 'status' && !document.hidden) refreshStatus();
  };
  form.onsubmit = async event => {
    event.preventDefault();
    if (apply.disabled) return;
    const selection = selected();
    const mode = action.value;
    const code = editCode;
    busy = true;
    error.textContent = '';
    update();
    try {
      const result = await request('gb/playback', undefined, {
        source: source.id, action: mode,
        targets: selection.map(t => ({id: t.id, device_id: t.device_id, revision: t.playback_revision}))
      });
      if (!dialog.isConnected || editCode !== code) return;
      const block = trigger?.closest('[data-source]');
      if (block) {
        const rows = new Map([...block.querySelectorAll('[data-playback-target]')].map(node => [node.dataset.playbackTarget, node]));
        for (const [index, target] of result.targets.entries()) {
          const item = rows.get(playbackTargetKey(selection[index]));
          if (item) {
            const label = item.querySelector('.playback-policy');
            label.textContent = playbackPolicyLabel(target);
            label.classList.toggle('waiting', target.playback_paused);
            Object.assign(selection[index], {playback_override: ''}, target);
            item.dataset.playbackTarget = playbackTargetKey(target);
          }
        }
      }
      message('已更新 ' + result.targets.length + ' 个目标的点播策略。', 'success');
      refreshWhenSampled();
      dialog.close();
    } catch (failure) {
      if (!dialog.isConnected || editCode !== code) return;
      if (failure.status === 401) return lock('编辑码已失效，请重新登录。');
      error.textContent = failure.message;
      if (failure.status === 409) stale = true;
    } finally {
      busy = false;
      update();
    }
  };
  form.append(row(title, close), description, actionLabel, choices, info, error, row(cancel, apply));
  dialog.append(form);
  document.body.append(dialog);
  update();
  dialog.showModal();
  action.focus();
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

function liveSource(source, findings = [], recording = {}, media) {
  const block = element('section', 'panel source-status');
  block.dataset.source = source.id;
  block.tabIndex = -1;
  block.setAttribute('aria-label', source.id);
  const {settings, targets, open, nested} = monitorBinding(source);
  const program = source.virtual_program;
  const independent = program?.clock === 'viewer';
  const identity = element('h2', '', source.id);
  const stats = element('div', 'stats');
  const ptsHelpID = 'source-pts-help-' + source.id;
  const ptsLabel = metric('扩展视频 PTS（90 kHz）', source.pts_90k || 0, sourcePTSHelp);
  ptsLabel.querySelector('small').setAttribute('aria-describedby', ptsHelpID);
  // An independent virtual registration has its own PTS and targets, but
  // the physical input and packet counters belong to its parent source.
  const [parent, channel] = source.id.split('#');
  const encoding = nested && media?.encoders.get(media.key(parent, '', channel));
  const statItems = nested ? [
    metric('共享来源', parent),
    metric('通道编码产出', mediaWindowRate(encoding?.output_frames, media?.window)),
    source.state === 'streaming' && ptsLabel,
    metric('GB 点播会话', source.sessions || 0)
  ] : [
    inputMetric(source, 'fps', '输入帧率', 'fps'), inputMetric(source, 'kbps', '输入码率', 'kbps'),
    !independent && metric('连接时长', duration(source.connected_seconds)), !independent && ptsLabel,
    !program && metric('关键帧请求', source.keyframe_requests || 0, 'RTCP 写入成功次数，含重试。相机是否返回关键帧需结合实际视频判断。'),
    metric('最近一帧', source.last_frame_seconds < 0 ? '未收到' : `${source.last_frame_seconds} 秒前`),
    (targets.length > 0 || source.sessions > 0) && metric('GB 点播会话', source.sessions || 0),
    metric('累计重试', source.retries),
    !program && metric('累计丢包', source.lost_packets), metric('队列累计溢出', source.overflows)
  ];
  stats.append(...statItems.filter(Boolean));
  if (ptsLabel.parentNode) stats.append(Object.assign(element('span', 'visually-hidden', sourcePTSHelp), {id: ptsHelpID}));
  const details = [source.using_backup && '正在使用备用地址', source.video_codec,
    source.primary_probe_attempts && '主路探测 ' + source.primary_probe_attempts + ' 次 · 失败 ' + (source.primary_probe_failures || 0) + ' 次',
    source.primary_probe_last_success_unix_ms && '上次主路探测成功 ' + new Date(source.primary_probe_last_success_unix_ms).toLocaleTimeString(),
    source.history_frames && '历史索引 ' + source.history_frames + ' 帧 · ' + Math.ceil((source.history_bytes || 0) / 1048576) + ' MiB',
    source.width && source.height && `${source.width} × ${source.height}`,
    source.bit_depth && source.bit_depth + ' bit', source.gop_frames && 'GOP ' + source.gop_frames + ' 帧',
    source.max_input_gap_ms && '最长输入间隔 ' + source.max_input_gap_ms + ' ms'];
  const controls = row();
  if (!independent) controls.append(button('预览', () => startPreview(source.id)));
  controls.classList.add('live-source-controls');
  if (!readOnlyMode && targets.length > 1 && targets.some(entry => !entry.reason)) {
    const batch = button('批量管理点播', () => openGBPlayback(source, targets), 'quiet');
    batch.dataset.node = 'gb-source-playback';
    controls.append(batch);
  }
  if (settings && !readOnlyMode) controls.append(button('配置', () => open(), 'quiet'));
  if (program && !readOnlyMode && settings?.virtual_source) {
    controls.append(button('预备与直播', () => open('monitor'), 'quiet'));
  }
  const badge = stateBadge(source.state, false, program);
  if (nested && source.state === 'streaming') badge.textContent = '通道输出中';
  const heading = row(row(identity, badge), controls);
  heading.classList.add('live-heading');
  block.append(heading);
  if (program) block.append(element('p', 'description virtual-program-summary', virtualStatusDetails(program).filter(Boolean).join(' · ')));
  if (details.some(Boolean)) block.append(element('p', 'description', details.filter(Boolean).join(' · ')));
  block.append(stats);
  if (source.history_frames) {
    const history = row();
    history.classList.add('source-actions');
    appendHistoryActions(history, source.id);
    block.append(history);
  }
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
  for (const finding of findings) block.append(qualityMessage(finding));
  if (recording.enabled) {
    const line = element('p', 'description', `录像占用 ${Math.ceil(recording.bytes_on_disk / 1048576)} MiB · 循环分段 ${recording.loop_segments} · 事件文件 ${recording.event_files} · 队列异常 ${recording.queue_overflows} · 失败 ${recording.error_count}`);
    const controls = [line];
    if (!readOnlyMode) controls.push(button('查看录像', () => openRecordingFiles(source.id), 'quiet'));
    if (recording.event_enabled && !readOnlyMode) controls.push(button('触发事件录像', () => triggerEventRecording(source.id), 'quiet'));
    block.append(row(...controls));
  }
  for (const entry of targets) {
    const {target, key, configure, reason} = entry;
    const item = element('div', 'target-state');
    item.dataset.target = key;
    item.tabIndex = -1;
    item.setAttribute('role', 'group');
    item.setAttribute('aria-label', ['GB 目标', target.id, target.device_id].filter(Boolean).join(' '));
    const label = element('div', 'target-identity');
    const title = configure && !readOnlyMode ? button(target.id, configure, 'target-link') : element('h3', '', target.id || '未命名目标');
    compactTargetID(title);
    const details = '设备 ' + (target.device_id || '未提供') + (target.filter ? ' · 滤镜 ' + target.filter : '');
    label.append(title, element('small', '', details));
    const progress = element('div', 'output-progress');
    const phase = gbMediaPhase(target);
    if (phase) progress.append(element('span', 'gb-media-phase', phase));
    if (target.sessions) {
      if (sampledFlowValue(target, 'kbps') != null) progress.append(element('span', '', flowRate(target, 'kbps', 'kbps')));
      progress.append(element('span', '', '已点播 ' + duration(target.connected_seconds)));
      if (target.tcp_write_ms >= 100) progress.append(element('span', 'danger', 'TCP 正在写入 · ' + target.tcp_write_ms + ' ms'));
      if (target.tcp_slow_writes) progress.append(element('span', '', 'TCP 慢写 ' + target.tcp_slow_writes + ' 次 · 最长 ' + target.max_tcp_write_ms + ' ms'));
      if (target.first_video_ms) progress.append(element('span', '', 'ACK 至首帧写出 ' + target.first_video_ms + ' ms'));
      if (target.max_video_gap_ms) progress.append(element('span', '', '最长写出间隔 ' + target.max_video_gap_ms + ' ms'));
    }
    if (target.video_frames) {
      const outputClock = element('span', '', 'RTP 时间戳（90 kHz） ' + (target.pts_90k || 0));
      outputClock.title = rtpTimestampHelp;
      progress.append(element('span', '', '累计写出 ' + target.video_frames + ' 帧'), outputClock);
    }
    if (target.queued_frames) progress.append(element('span', '', '排队 ' + target.queued_frames + ' 帧'));
    item.append(label, stateBadge(target.state, true),
      element('span', '', target.state === 'registered' ? `注册剩余 ${target.expires_in} 秒` :
        target.state === 'scheduled' ? '等待下次启用' : target.state === 'disabled' ? '平台停用中' : '等待注册'),
      element('span', '', `${target.sessions} 个会话`), progress, signalSummary(target));
    if (target.playback_revision) {
      item.dataset.playbackTarget = playbackTargetKey(target);
      const policy = row(element('span', target.playback_paused ? 'playback-policy badge waiting' : 'playback-policy badge', playbackPolicyLabel(target)));
      policy.classList.add('gb-playback-policy');
      if (!readOnlyMode && !reason) {
        const control = button('管理点播', () => openGBPlayback(source, [entry], target), 'quiet');
        control.dataset.node = 'gb-target-playback';
        policy.append(control);
      } else if (!readOnlyMode && reason) policy.append(element('small', 'danger', reason));
      item.append(policy);
    }
    block.append(item);
  }
  const hint = diagnostics(source);
  if (hint) block.append(element('p', 'hint', hint));
  return block;
}

function qualityMessage(finding) {
  return element('p', finding.severity === 'warning' ? 'hint danger' : 'hint', finding.message);
}

function remainingAlerts(previous, alerts, renderAlert) {
  const pageSize = 8;
  const lastPage = Math.ceil((alerts.length - 2) / pageSize) - 1;
  let current = Math.min(Number(previous?.dataset.page || 0), lastPage);
  const more = element('details', 'monitor-more-alerts');
  const summary = element('summary', '', '其余 ' + (alerts.length - 2) + ' 条告警');
  summary.dataset.node = 'alerts-summary';
  const content = element('div');
  more.append(summary, content);
  function draw() {
    const start = 2 + current * pageSize;
    const end = Math.min(start + pageSize, alerts.length);
    more.dataset.page = current;
    const rows = alerts.slice(start, end).map(renderAlert);
    if (lastPage) {
      const pager = element('div', 'monitor-pager');
      const count = element('span', 'monitor-count', (start + 1) + '–' + end + ' / ' + alerts.length + ' 条');
      count.setAttribute('role', 'status');
      const prev = button('上一页', () => turn(-1), 'quiet');
      const next = button('下一页', () => turn(1), 'quiet');
      prev.setAttribute('aria-label', '上一页告警');
      next.setAttribute('aria-label', '下一页告警');
      prev.disabled = current === 0;
      next.disabled = current === lastPage;
      pager.append(count, prev, next);
      rows.push(pager);
    }
    content.replaceChildren(...rows);
  }
  function turn(direction) {
    current += direction;
    draw();
    const buttons = more.querySelectorAll('.monitor-pager button');
    const target = direction > 0 ? buttons[1] : buttons[0];
    (target.disabled ? more.querySelector('.monitor-pager button:enabled') : target).focus({preventScroll: true});
  }
  more.ontoggle = () => {
    if (more.open && more.isConnected && !more.dataset.page) draw();
  };
  // Build the open page before updateMonitor restores keyboard focus.
  if (previous?.open) draw();
  return more;
}

const monitorAlertNames = {
  packet_loss: '输入丢包', queue_overflow: '输出队列溢出', input_retry: '拉流重试', input_stalled: '输入停帧',
  keyframe_wait: '持续等待关键帧', registration_retry: '注册重试', first_frame_wait: '点播后仍在等待首帧',
  output_stalled: '首帧后视频停止写出'
};

function monitorAlertReason(alert) {
  return alert && Object.hasOwn(monitorAlertNames, alert.reason) ? monitorAlertNames[alert.reason] : alert?.reason;
}

function monitorAlertLabel(alert) {
  return [alert.registration || alert.source, alert.target, alert.device, monitorAlertReason(alert)].filter(Boolean).join(' · ');
}

function showStatus(result) {
  if (monitorRole) return showAuthorizedStreams(result);
  const container = $('live');
  const sources = result.sources || [];
  if (preview && (!result.running || !sources.some(source => source.id === preview.sourceID))) stopPreview();
  if (!result.running) {
    monitorLists.delete(container);
    const section = element('section', 'panel');
    section.append(element('h2', '', '当前为独立编辑模式'),
      element('p', 'description', '退出独立编辑器，使用以下命令随网关启动工作台，即可查看实时状态。'),
      element('code', '', './streambridge run --config configs/gateway.local.yaml --web'));
    container.replaceChildren(section);
    return;
  }
  const targets = sources.flatMap(source => source.targets || []);
  const sessions = sources.reduce((sum, source) => sum + (source.sessions || 0), 0);
  const summary = element('section', 'summary');
  summary.setAttribute('aria-label', '运行概况');
  const inputs = sources.filter(source => !source.id.includes('#'));
  const media = sources.length === inputs.length ? null : mediaWindowIndex(result.media_window);
  summary.append(metric('活跃视频源', inputs.filter(s => s.state === 'streaming').length + ' / ' + inputs.length));
  if (targets.length) {
    const enabled = targets.filter(t => t.state !== 'scheduled' && t.state !== 'disabled');
    summary.append(metric('GB 已注册 / 启用目标', `${targets.filter(t => t.state === 'registered').length} / ${enabled.length}`));
  }
  if (targets.length || sessions) summary.append(metric('GB 点播会话', sessions));
  summary.append(metric('健康评分', `${result.health_score ?? 0} / 100`));
  if (result.webhook?.disabled) summary.append(metric('Webhook 主接收方', '已暂停'));
  else if (result.webhook_enabled && result.webhook?.capacity) {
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
  const scheduled = targets.filter(t => t.state === 'scheduled').length;
  const disabled = targets.filter(t => t.state === 'disabled').length;
  if (scheduled) resources.append(element('span', '', '时段外 GB 目标 ' + scheduled));
  if (disabled) resources.append(element('span', '', '已停用 GB 目标 ' + disabled));
  const resourceLinks = element('div', 'resource-links');
  const r = result.resources;
  if (r) {
    if (r.cpu_percent != null) resources.append(element('span', '', '进程 CPU ' + r.cpu_percent.toFixed(1) + '%'));
    if (r.rss_mib) resources.append(element('span', '', '常驻内存 ' + r.rss_mib.toFixed(1) + ' MiB'));
    resources.append(element('span', '', 'Go 堆 ' + r.live_heap_mib.toFixed(1) + ' MiB'));
    resourceLinks.append(button('资源详情', () => navigate('resources'), 'quiet'));
  }
  if (sources.length) resourceLinks.append(button('查看流拓扑', () => navigate('topology'), 'quiet'));
  if (resourceLinks.childElementCount) resources.append(resourceLinks);
  const sourceIDs = new Set(sources.map(source => source.id));
  const alerts = [...(result.alerts || [])];
  if (result.unmatched_invites) alerts.push({reason: '累计 ' + result.unmatched_invites + ' 次邀请未匹配目标。请核对平台来源、设备和通道 ID。'});
  if (result.oversized_invites) alerts.push({reason: '累计 ' + result.oversized_invites + ' 次邀请超过报文限制。'});
  function alertRow(alert) {
    const line = element('p', 'alert');
    line.append(element('span', '', monitorAlertLabel(alert)));
    if (sourceIDs.has(alert.source)) {
      const locate = button('定位', () => monitorList('status').locate(alert), 'quiet');
      locate.dataset.node = JSON.stringify([alert.source, alert.target, alert.device, alert.reason]);
      const destination = alert.target && alert.device ? ' · GB 目标 ' + alert.target + ' ' + alert.device : '';
      locate.setAttribute('aria-label', '定位视频源 ' + alert.source + destination);
      line.append(locate);
    }
    return line;
  }
  const groups = [summary];
  if (resources.childElementCount) groups.push(resources);
  if (alerts.length) {
    const diagnosticsGroup = element('section', 'diagnostic-group');
    diagnosticsGroup.append(element('h2', '', '告警'), ...alerts.slice(0, 2).map(alertRow));
    if (alerts.length > 2) {
      diagnosticsGroup.append(remainingAlerts(container.querySelector('.monitor-more-alerts'), alerts, alertRow));
    }
    groups.push(diagnosticsGroup);
  }
  if (result.webhook_enabled && result.webhook?.recent?.length) {
    const title = result.webhook.id ? 'Webhook 投递记录 · ' + result.webhook.id : undefined;
    groups.push(webhookResults(result.webhook.recent, title));
  }
  for (const [index, receiver] of (result.webhooks || []).entries()) {
    const title = '附加接收方 ' + (index + 1) + (receiver.id ? ' · ' + receiver.id : '');
    if (receiver.disabled) {
      summary.append(metric('Webhook ' + title, '已暂停'));
      continue;
    }
    const counters = '成功 ' + receiver.sent + ' · 重试 ' + receiver.retried + ' · 等待 ' + receiver.pending + '/' + receiver.capacity +
      ' · 失败 ' + receiver.failed + ' · 丢弃 ' + receiver.dropped;
    const key = receiver.id ? 'secondary-id:' + receiver.id : 'secondary-slot:' + index;
    groups.push(webhookResults(receiver.recent || [], title, counters + (receiver.spooling || receiver.spool_errors ? ' · ' + replaySummary(receiver) : ''), key));
  }
  if (!sources.length) {
    const empty = element('section', 'panel');
    empty.append(element('h2', '', '暂无视频源'));
    if (!readOnlyMode) empty.append(element('p', 'description', '在导航中添加视频源。保存并应用后，返回此处查看输入和输出状态。'));
    groups.push(empty);
  }
  const footer = [];
  if (!readOnlyMode) {
    const virtual = Object.entries(result.recordings || {}).filter(([id, item]) =>
      id.includes('#') && item.enabled && !sourceIDs.has(id));
    if (virtual.length) footer.push(scopedMediaSection('虚拟通道录像', virtual.map(([id]) => id), false, result.running));
  }
  if (!sources.length) {
    monitorLists.delete(container);
    return updateMonitor([...groups, ...footer]);
  }
  monitorList('status').update(result, groups, source => {
    const findings = result.quality && Object.hasOwn(result.quality, source.id) ? result.quality[source.id] : [];
    const recording = result.recordings && Object.hasOwn(result.recordings, source.id) ? result.recordings[source.id] : {};
    return liveSource(source, findings, recording, media);
  }, footer);
}
