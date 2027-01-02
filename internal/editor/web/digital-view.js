"use strict";

// Digital views reuse validated crop scenes and the existing Director API.
// Scene controls always target one configured output and never call ONVIF.
let digitalViewCruise;
let digitalViewController;
let digitalViewSelection;
let digitalViewRefresh;
let digitalViewOwner;
let pendingOutputMotion;
const digitalViewActive = new Map();

function clearDigitalViewCruise() {
  clearTimeout(digitalViewCruise?.timer);
  digitalViewCruise = undefined;
}

function stopDigitalViewCruise() {
  clearDigitalViewCruise();
  digitalViewController?.abort();
  digitalViewController = undefined;
  digitalViewRefresh = undefined;
}

function cancelDigitalViewOnLock() {
  stopDigitalViewCruise();
  digitalViewSelection = undefined;
  digitalViewOwner = undefined;
  pendingOutputMotion = undefined;
  if (editCode) {
    for (const {source, filter, id} of digitalViewActive.values()) {
      void request('director', undefined, {source, filter, action: 'cancel', id}).catch(() => {});
    }
  }
  digitalViewActive.clear();
}

function digitalViewPresets(filter) {
  return (filter?.director_scenes || []).filter(scene =>
    scene.layers?.some(layer => layer.type === 'crop' && !layer.disabled));
}

function digitalViewOutputs(source) {
  if (!source) return [];
  const outputs = [];
  const sourceID = source.id || '';
  for (const [index, target] of (source.targets || []).entries()) {
    const identity = target.name || target.id || target.device_id || `平台 ${index + 1}`;
    outputs.push({key: `gb:${index}`, motionKey: `gb:${target.id}`, sourceID, filterID: target.filter, kind: 'GB28181', label: `GB28181 · ${identity}`, target});
  }
  for (const [index, target] of (source.rtsp_outputs || []).entries()) {
    const identity = target.path ? `路径 ${target.path}` : `主动发布 ${index + 1}`;
    outputs.push({key: `rtsp:${index}`, motionKey: target.path ? `rtsp:${target.path}` : `publish:${index}`,
      sourceID, filterID: target.filter, kind: 'RTSP', label: `RTSP · ${identity}`, target});
  }
  for (const [index, target] of (source.srt_outputs || []).entries()) {
    outputs.push({key: `srt:${index}`, motionKey: `srt:${index}`, sourceID, filterID: target.filter, kind: 'SRT', label: `SRT · 输出 ${index + 1}`, target});
  }
  for (const [index, target] of (source.whip_outputs || []).entries()) {
    outputs.push({key: `whip:${index}`, motionKey: `whip:${index}`, sourceID, filterID: target.filter, kind: 'WHIP', label: `WHIP · 输出 ${index + 1}`, target});
  }
  for (const channel of source.virtual_channels || []) {
    const channelID = channel.id || '';
    outputs.push({
      key: `virtual:${channelID}`, sourceID: `${sourceID}#${channelID}`,
      filterID: `virtual-${sourceID}-${channelID}`, kind: '虚拟通道',
      label: `虚拟通道 · ${channel.name || channelID}`, target: channel, virtual: true
    });
  }
  return outputs;
}

function digitalViewActionID(sceneID) {
  // The director already scopes IDs to a source and rendition. Reuse an ID
  // within one login, while a later caller in another tab owns its own set.
  digitalViewOwner ||= Array.from(crypto.getRandomValues(new Uint8Array(12)),
    value => value.toString(16).padStart(2, '0')).join('');
  return 'digital-' + digitalViewOwner + '-' + sceneID;
}

function digitalViewCropSummary(scene) {
  return scene.layers.filter(layer => layer.type === 'crop' && !layer.disabled)
    .map(layer => (layer.x || 0) + ', ' + (layer.y || 0) + ' · ' + layer.width + '×' + layer.height).join(' / ');
}

function digitalViewConfigApplied() {
  return !configRevisionStale && !dirty && !savedPendingApply && !savedNeedsRestart;
}

// A rendition may be exclusive on this source while the editable template
// is still used on another camera, a virtual channel or a program slot.
function digitalTemplateShared(output, filter) {
  if (!output || !filter?.id) return false;
  return config.sources.some(source => {
    const program = source.virtual_source;
    const other = target => target !== output.target && target.filter === filter.id;
    return directFilterOutputs(source).some(other) || source.virtual_channels?.some(other) ||
      program?.end_filter === filter.id || program?.playlist?.some(other);
  });
}

function digitalViewUnavailable({source, output, filter}) {
  if (!output) return '请先添加一个输出目标。';
  if (source.disabled || output.target.disabled) return '所选来源或输出已停用。';
  if (source.virtual_source?.clock === 'viewer') return '此来源按观众独立播放，没有共享的实时画面。';
  if (output.target.filter && !filter) return '找不到输出绑定的模板，请重新加载并核对配置。';
  return '';
}

// A virtual channel has its own media ID. Its synthetic director filter ID
// is never a preview route, even when the channel has no template.
function digitalOutputPreview(signal) {
  const panel = previewPanel();
  const live = button('查看输出', () => open('live'), 'primary');
  live.title = '查看网关送往所选输出的画面，可能启动按需拉流和编码。';
  const replay = button('历史预览', () => open('history'));
  replay.title = '回放截至所选时刻的最近 10 秒原画。';
  const snapshot = button('历史截图与裁剪', () => open('snapshot'));
  const offset = element('input');
  // A temporary playback offset must not invalidate a configuration save.
  Object.assign(offset, {inputMode: 'numeric', value: '0', placeholder: '0–3600'});
  const label = element('label', '', '距今秒数');
  label.append(offset);
  const history = row(label, replay, snapshot);
  history.classList.add('digital-view-history');
  const scope = element('small', '', '历史仅保留来源原画，此分支可查看实时画面。');
  const actions = row(live, history, scope);
  actions.classList.add('digital-view-watch');
  const feedback = element('p', 'description digital-view-feedback');
  feedback.id = 'digital-view-feedback';
  feedback.setAttribute('role', 'status');
  offset.setAttribute('aria-describedby', feedback.id);
  offset.oninput = () => {
    offset.removeAttribute('aria-invalid');
    feedback.textContent = '';
  };
  live.setAttribute('aria-controls', panel.id);
  replay.setAttribute('aria-controls', panel.id);
  snapshot.setAttribute('aria-haspopup', 'dialog');
  bindPreviewModes({live, history: replay}, signal, () => {
    if (!previewMode()) return '';
    return preview.identity.includes('/history/') ? 'history' : 'live';
  });

  let selected, pending;
  function reset() {
    pending?.abort();
    pending = undefined;
    offset.readOnly = false;
    offset.removeAttribute('aria-invalid');
    feedback.textContent = '';
    if (preview?.screen === 'digital-view') stopPreview();
    if (document.querySelector('.history-snapshot-dialog[open]')) closeRecordingFiles?.();
  }
  signal.addEventListener('abort', reset, {once: true});
  panel.addEventListener('previewdismiss', reset, {signal});

  function refresh(view, available) {
    if (!available || selected !== view) reset();
    if (selected !== view) offset.value = '0';
    selected = view;
    const indexed = view.source?.history?.enabled && !view.source.composite && Boolean(view.output);
    const raw = indexed && !view.output.virtual && !view.output.target.filter;
    history.hidden = !raw;
    scope.hidden = !available || !indexed || raw;
    live.disabled = !available || configRevisionStale;
    offset.disabled = replay.disabled = snapshot.disabled = !raw || live.disabled;
  }

  async function open(mode) {
    if (signal.aborted || pending || live.disabled || $('workspace').inert) return;
    if (mode !== 'live' && history.hidden) return;
    const offsetSeconds = Number(offset.value);
    if (mode !== 'live' && (!/^\d{1,4}$/.test(offset.value) || offsetSeconds > 3600)) {
      feedback.textContent = '距今秒数应为 0 至 3600 的整数。';
      offset.setAttribute('aria-invalid', 'true');
      offset.focus();
      return;
    }
    offset.removeAttribute('aria-invalid');
    const {source, output} = selected;
    const expected = revision;
    const check = pending = new AbortController();
    offset.readOnly = true;
    feedback.textContent = '正在核对运行配置…';
    try {
      // Another operator or --watch can have changed the binding since login.
      const saved = await request('config', check.signal);
      if (check.signal.aborted) return;
      if (readOnlyMode || monitorRole) return lock('访问权限已变更，请重新登录。');
      const camera = saved.config?.sources?.find(item => item.id === source.id);
      const branch = digitalViewOutputs(camera).find(item => item.key === output.key);
      if (!expected || saved.revision !== expected || revision !== expected || saved.application !== 'applied' ||
          saved.restart_required || !digitalViewConfigApplied() || !branch || camera.disabled || branch.target.disabled ||
          branch.target._key !== output.target._key || branch.target.filter !== output.target.filter ||
          (mode !== 'live' && !camera.history?.enabled)) {
        if (saved.revision && saved.revision !== expected && revision === expected) markConfigRevisionStale();
        else stopPreview();
        feedback.textContent = '当前输出与运行配置不一致，请重新加载并确认配置已应用。';
        return;
      }
      feedback.textContent = '';
      if ($('workspace').inert) return;
      if (mode === 'snapshot') {
        stopPreview();
        openHistorySnapshot(source.id, String(offsetSeconds));
        return;
      }
      const stream = branch.virtual || !branch.filterID ? branch.sourceID : branch.sourceID + '/' + branch.filterID;
      const historical = mode === 'history';
      startPreview(stream, null, historical ? stream + '/history/' + offsetSeconds : stream, {
        history: historical ? {seconds: 10, offsetSeconds} : null,
        present({canvas, shot, heading}) {
          const title = heading.querySelector('h2');
          if (historical) title.textContent += offsetSeconds ? ' · 截至 ' + offsetSeconds + ' 秒前' : ' · 最近 10 秒';
          canvas.setAttribute('aria-label', title.textContent);
          shot.classList.add('digital-view-shot');
        }
      });
      // The canvas is initially hidden. Reserve its place in the viewport
      // before a late first frame would otherwise appear below the fold.
      if (compact.matches) panel.scrollIntoView({block: 'start'});
    } catch (error) {
      if (check.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      stopPreview();
      feedback.textContent = error.message;
    } finally {
      if (pending === check) {
        pending = undefined;
        offset.readOnly = false;
      }
    }
  }
  return {actions, feedback, panel, refresh};
}

function renderDigitalView() {
  stopDigitalViewCruise();
  const controller = new AbortController();
  digitalViewController = controller;
  const {signal} = controller;
  page.append(element('h1', '', '数字视角'));
  page.append(element('p', 'description', '切换指定输出的画面裁剪范围，不会调用 ONVIF 或移动摄像机。'));

  const context = element('section', 'panel digital-view-context');
  context.append(element('h2', '', '输出与模板'));
  const grid = element('div', 'grid');
  function selector(title, accessibleName) {
    const label = element('label');
    const input = element('select');
    input.setAttribute('aria-label', accessibleName);
    label.append(element('span', '', title), input);
    grid.append(label);
    return input;
  }
  const sourceSelect = selector('视频源', '数字视角视频源');
  config.sources.forEach((item, index) => sourceSelect.add(new Option(item.id || '视频源 ' + (index + 1), index)));
  sourceSelect.value = String(sourceIndex);
  const outputSelect = selector('输出', '数字视角输出');
  const templateSelect = selector('复制来源模板', '复制来源模板');
  context.append(grid);

  const status = element('p', 'description digital-view-status', '请选择输出。');
  status.id = 'digital-view-status';
  status.setAttribute('role', 'status');
  const outputInfo = element('p', 'digital-view-output-info');
  outputInfo.id = 'digital-view-output-info';
  const copyTemplate = button('复制模板并绑定到此输出', cloneAndBind, 'quiet');
  const watch = digitalOutputPreview(signal);
  const bindingRow = row(outputInfo, copyTemplate);
  bindingRow.classList.add('digital-view-binding');
  context.append(bindingRow, status, watch.actions, watch.feedback);
  page.append(context);

  const presetPanel = element('section', 'panel');
  const openLibrary = button('管理视角库', () => library.focus(), 'quiet');
  openLibrary.setAttribute('aria-controls', 'digital-library');
  presetPanel.append(row(element('h2', '', '数字预置位'), openLibrary));
  const list = element('div', 'digital-view-presets grid');
  const controls = row();
  const cancel = button('返回基础视角', returnToBase, 'quiet');
  const cruiseStart = button('开始巡航', () => startCruise());
  const cruiseStop = button('停止巡航', stopCruise, 'quiet danger');
  cruiseStop.disabled = true;
  controls.append(cancel, cruiseStart, cruiseStop);
  presetPanel.append(list, controls);
  const stage = element('div', 'digital-view-stage');
  stage.append(watch.panel, presetPanel);
  page.append(stage);

  const cruisePanel = element('section', 'panel digital-cruise-panel');
  cruisePanel.append(element('h2', '', '网关巡航'));
  const intervalLabel = element('label', 'digital-view-interval');
  intervalLabel.append(element('span', '', '每个预置位停留（秒）'));
  const interval = element('input');
  interval.type = 'number';
  interval.min = '5';
  interval.max = '3600';
  interval.step = '1';
  interval.value = '10';
  interval.inputMode = 'numeric';
  interval.setAttribute('aria-label', '每个预置位停留（秒）');
  interval.required = true;
  intervalLabel.append(interval);
  const persist = button('保存并启用巡航', () => saveCruise('enable'));
  const disable = button('停用并保存', () => saveCruise('disable'), 'quiet');
  const remove = button('删除巡航', () => saveCruise('delete'), 'quiet danger');
  const runtime = element('p', 'digital-cruise-runtime');
  runtime.id = 'digital-cruise-runtime';
  runtime.setAttribute('role', 'status');
  const itinerary = element('p', 'description digital-cruise-itinerary');
  const serverControls = row(persist, disable, remove);
  cruisePanel.append(element('p', 'description', '选择至少两个预置位。网关按勾选顺序巡航，关闭浏览器后继续，重启后从第一站开始。'),
    itinerary, intervalLabel, serverControls, runtime);
  const temporaryHelp = element('p', 'description', '临时巡航在离开页面时停止。');
  presetPanel.insertBefore(temporaryHelp, controls);
  stage.append(cruisePanel);

  let outputs = [];
  let current;
  let busy = false;
  let canControl = false;
  let selectedPresets = [];
  const library = digitalPresetLibrary(signal, () => current, () => busy);
  const motion = outputMotionPanel(signal, () => ({current, running: !$('reload').hidden && !digitalViewUnavailable(current)}));
  page.append(library.node, motion.node);
  let statusRequest, statusTimer;
  signal.addEventListener('abort', stopStatus, {once: true});

  function selectOutput(key) {
    const source = config.sources[Number(sourceSelect.value)];
    outputs = digitalViewOutputs(source);
    outputSelect.replaceChildren(...outputs.map(output => new Option(output.label, output.key)));
    if (outputs.some(output => output.key === key)) outputSelect.value = key;
    outputSelect.disabled = outputs.length === 0;
    const output = outputs.find(item => item.key === outputSelect.value);
    const filter = config.filters.find(item => item.id === output?.target.filter);
    digitalViewSelection = {source: source?.id, key: output?.key};
    directorSourceID = output?.sourceID || source?.id || '';
    directorFilterID = output?.filterID || filter?.id || '';
    const uses = output?.virtual ? (filter ? 1 : 0) : filter ? outputs.filter(item => !item.virtual && item.target.filter === filter.id).length : 0;
    // Never replace a bound branch's baseline masks when isolating a view.
    const templates = filter ? [filter] : config.filters;
    templateSelect.replaceChildren(...templates.map(item => new Option(item.id, item.id)));
    templateSelect.disabled = Boolean(filter) || !templates.length || !output;
    const route = config.digital_cruises?.find(item => item.source === directorSourceID && item.filter === filter?.id);
    const shared = digitalTemplateShared(output, filter);
    current = {source, sourceID: directorSourceID, output, filter, shared, uses, key: directorSourceID + '/' + directorFilterID, route};
    selectedPresets = [...(route?.presets || [])];
    interval.value = String(route?.interval_seconds || 10);
    const usage = uses > 1 ? uses + ' 个输出共享此模板' : shared ? '独立分支 · 模板另有引用' : '独立绑定';
    const binding = output?.target.filter && !filter ? '绑定模板不可用' :
      filter ? '模板 ' + filter.id + ' · ' + usage : output?.virtual ? '待配置虚拟通道滤镜' : '原画直通';
    outputInfo.textContent = output ? output.kind + ' · ' + binding : '当前视频源没有配置输出。';
    refresh();
  }

  function refresh() {
    const {source, output, filter, uses} = current;
    const presets = digitalViewPresets(filter || config.filters.find(item => item.id === templateSelect.value));
    const applied = digitalViewConfigApplied();
    const limited = source?.composite && config.filter_max_workers > 0;
    const unavailable = digitalViewUnavailable(current);
    // A revision conflict blocks new commands. Keep a viewer already on the
    // selected branch until the operator stops it or reloads the document.
    const available = !dirty && !savedPendingApply && !savedNeedsRestart && !unavailable && gatewayRunning &&
      filterEnabled && !readOnlyMode && !$('reload').hidden;
    watch.refresh(current, available && !(limited && filter));
    canControl = Boolean(available && applied && !limited && filter && uses === 1 && presets.length);
    if (!canControl) clearDigitalViewCruise();
    copyTemplate.disabled = Boolean(busy || unavailable || !templateSelect.value || !applied || limited ||
      readOnlyMode || current.route || (filter && !current.shared));
    templateSelect.parentElement.hidden = uses === 1 && (applied || configRevisionStale);
    copyTemplate.hidden = templateSelect.parentElement.hidden && !current.shared;
    if (unavailable) status.textContent = unavailable;
    else if (configRevisionStale) status.textContent = '配置版本冲突，请在页首重新加载并核对视角与输出。';
    else if (!applied) status.textContent = dirty ? '请保存并应用配置后再切换视角。' : savedNeedsRestart ? '需重启网关。' : '配置已保存，等待应用。';
    else if (limited) status.textContent = '启用编码并发限制时，拼接源仅支持原画直通。';
    else if (output?.virtual && !filter) status.textContent = '此虚拟通道没有画面模板。复制模板并应用后即可为该通道配置预置位。';
    else if (!filter) status.textContent = '此输出未绑定滤镜模板。复制模板会增加一条按需编码的分支。';
    else if (uses > 1) status.textContent = '请先复制模板，为此输出单独编码。共享控制可在场景编排中操作。';
    else if (!presets.length) status.textContent = '此模板没有裁剪预置位。可从视角资源库复制，或在场景编排中添加含裁剪的场景。';
    else if ($('reload').hidden) status.textContent = '请在运行中的标准版网关上调用预置位。';
    else if (current.route?.enabled) status.textContent = '单独调用预置位会暂停网关巡航。返回基础视角后恢复。';
    else if (presets.length === 1) status.textContent = '可调用当前预置位。再添加一个含裁剪的场景即可保存网关巡航。';
    else status.textContent = '此输出可独立控制。勾选多个预置位可开始巡航。';
    list.replaceChildren();
    for (const scene of presets) {
      const label = element('div', 'digital-view-preset');
      const check = element('input');
      check.type = 'checkbox';
      check.value = scene.id;
      check.checked = selectedPresets.includes(scene.id);
      check.addEventListener('change', () => {
        selectedPresets = selectedPresets.filter(id => id !== scene.id);
        if (check.checked) selectedPresets.push(scene.id);
        updateControls();
      });
      check.setAttribute('aria-label', '巡航预置位 ' + (scene.name || scene.id));
      label.append(check, element('strong', 'digital-view-title', scene.name || scene.id),
        element('small', 'digital-view-crop', digitalViewCropSummary(scene)), button('调用', () => recallScene(scene)));
      list.append(label);
    }
    updateControls();
    refreshCruiseStatus();
    motion.refresh();
  }

  function updateControls() {
    sourceSelect.disabled = busy || !config.sources.length;
    outputSelect.disabled = busy || !outputs.length;
    for (const node of list.querySelectorAll('button, input')) node.disabled = !canControl || busy;
    cancel.disabled = busy || !canControl || !digitalViewActive.has(current.key);
    temporaryHelp.hidden = cruiseStart.hidden = cruiseStop.hidden = Boolean(current.route?.enabled);
    cruiseStart.disabled = busy || !canControl || Boolean(digitalViewCruise) || Boolean(current.route?.enabled);
    cruiseStop.disabled = !digitalViewCruise;
    interval.disabled = Boolean(digitalViewCruise) || busy || !canControl;
    persist.disabled = interval.disabled || selectedPresets.length < 2;
    persist.textContent = current.route?.enabled ? '保存并更新巡航' : '保存并启用巡航';
    disable.hidden = !current.route?.enabled;
    remove.hidden = !current.route;
    disable.disabled = remove.disabled = busy || !digitalViewConfigApplied() || Boolean(digitalViewCruise);
    const presets = digitalViewPresets(current.filter);
    itinerary.textContent = selectedPresets.map(id => presets.find(item => item.id === id)?.name || id).join(' → ');
    itinerary.hidden = selectedPresets.length === 0;
    library.refresh();
  }

  function stopStatus() {
    clearTimeout(statusTimer);
    statusRequest?.abort();
    statusRequest = undefined;
  }

  async function refreshCruiseStatus() {
    stopStatus();
    if (signal.aborted) return;
    if (!current.route || !digitalViewConfigApplied() || !current.route.enabled || !canControl) {
      runtime.textContent = configRevisionStale ? '等待重新加载配置' :
        !digitalViewConfigApplied() ? '等待配置应用' : !current.route ? '未配置网关巡航' :
        !current.route.enabled ? '巡航已停用' : '等待网关连接';
      return;
    }
    const pending = new AbortController();
    statusRequest = pending;
    let delay = 5000;
    try {
      const result = await request('director', pending.signal, {action: 'status', source: current.sourceID, filter: directorFilterID});
      if (pending.signal.aborted) return;
      const live = result.current;
      const cruise = live?.cruise;
      if (!cruise) {
        runtime.textContent = '网关尚未运行此巡航，请检查配置是否已应用。';
        return;
      }
      const name = current.filter.director_scenes.find(scene => scene.id === cruise.preset)?.name || cruise.preset;
      const state = cruise.paused ? '已让位，场景结束后恢复' : live.state === 'idle' ? '等待点播' :
        live.state === 'waiting_keyframe' ? '等待关键帧' : '运行中';
      runtime.textContent = state + ' · ' + cruise.position + '/' + cruise.total + ' · ' + name;
      if (cruise.next_change) {
        const next = new Date(cruise.next_change);
        runtime.textContent += ' · 下次切换 ' + next.toLocaleTimeString('zh-CN', {hour12: false});
        delay = Math.max(2500, Math.min(15000, next.getTime() - Date.now() + 150));
      }
    } catch (error) {
      if (!pending.signal.aborted) runtime.textContent = error.message;
    } finally {
      if (!pending.signal.aborted && !signal.aborted) statusTimer = setTimeout(refreshCruiseStatus, delay);
    }
  }

  async function saveCruise(operation) {
    const view = current;
    if (busy || digitalViewCruise || !digitalViewConfigApplied() || !current.filter) return;
    if (operation === 'enable' && (!canControl || selectedPresets.length < 2 || !interval.reportValidity())) return;
    if (operation === 'delete' && !await confirmAction('删除巡航', '删除此输出的网关巡航配置？', '删除巡航')) return;
    if (operation === 'enable' && digitalViewActive.has(current.key)) {
      await returnToBase();
      if (digitalViewActive.has(current.key)) return;
    }
    if (signal.aborted || current !== view || !digitalViewConfigApplied()) return;
    const routes = config.digital_cruises ||= [];
    const index = routes.indexOf(current.route);
    if (operation === 'delete') {
      if (index < 0) return;
      routes.splice(index, 1);
    } else if (operation === 'disable') {
      if (index < 0) return;
      current.route.enabled = false;
    } else {
      const route = {source: current.sourceID, filter: current.filter.id, interval_seconds: Number(interval.value),
        presets: [...selectedPresets], enabled: true};
      if (index < 0) routes.push(route);
      else routes[index] = route;
    }
    changed();
    await action('save', true);
  }

  function cloneAndBind() {
    const {output, filter} = current;
    const template = filter || config.filters.find(item => item.id === templateSelect.value);
    if (copyTemplate.disabled || busy || !output || !template || !digitalViewConfigApplied()) return;
    clearDigitalViewCruise();
    const copy = structuredClone(template);
    copy.id = newFilterID(template.id.slice(0, 42) + '-view-' + output.key.replace(':', '-'));
    config.filters.push(copy);
    output.target.filter = copy.id;
    changed();
    selectOutput(output.key);
    status.textContent = '已为当前输出创建「' + copy.id + '」。保存并应用后生效。';
  }

  async function returnToBase() {
    const active = digitalViewActive.get(current.key);
    if (busy || !canControl || !active) return;
    clearDigitalViewCruise();
    busy = true;
    updateControls();
    try {
      const {current: result} = await request('director', signal, {...active, action: 'cancel'});
      if (signal.aborted) return;
      digitalViewActive.delete(current.key);
      status.textContent = result?.activation && result.activation !== active.id ?
        '已取消本窗口的调用，当前画面由其他活动控制。' : '已请求返回基础视角，输出将在关键帧边界恢复。';
      if (current.route?.enabled) refreshCruiseStatus();
    } catch (error) {
      if (!signal.aborted) status.textContent = error.message;
    } finally {
      busy = false;
      if (!signal.aborted) updateControls();
    }
  }

  async function recallScene(scene, cruise) {
    if (busy || !canControl || !digitalViewConfigApplied() || signal.aborted) return false;
    if (!cruise) clearDigitalViewCruise();
    const {sourceID, key} = current;
    const selectedRevision = revision;
    const activation = {source: sourceID, filter: directorFilterID, id: digitalViewActionID(scene.id)};
    busy = true;
    updateControls();
    try {
      const {current: result} = await request('director', signal, {...activation, action: 'trigger', revision: selectedRevision,
        scene: scene.id, mode: 'set', ttl_seconds: 0});
      if (signal.aborted) return false;
      digitalViewActive.set(key, activation);
      if (cruise && digitalViewCruise !== cruise) return false;
      const state = result?.state === 'idle' ? '等待点播' : result?.activation !== activation.id ? '等待仲裁' : '将在关键帧边界切换';
      status.textContent = (cruise ? '巡航已开始 · ' : '') + '已调用「' + (scene.name || scene.id) + '」 · ' + state;
      if (current.route?.enabled) refreshCruiseStatus();
      return true;
    } catch (error) {
      if (!signal.aborted && revision === selectedRevision) {
        if (error.staleRevision) markConfigRevisionStale();
        else status.textContent = error.message;
      }
      return false;
    } finally {
      busy = false;
      if (!signal.aborted) updateControls();
    }
  }

  function startCruise() {
    if (!canControl || busy || !interval.reportValidity()) return;
    const selected = new Set(Array.from(list.querySelectorAll('input:checked'), input => input.value));
    const presets = digitalViewPresets(current.filter).filter(item => selected.has(item.id));
    if (!presets.length) { status.textContent = '请至少选择一个巡航预置位。'; return; }
    const seconds = Number(interval.value) || 10;
    let index = 0;
    const cruise = {};
    digitalViewCruise = cruise;
    const run = async () => {
      if (digitalViewCruise !== cruise || signal.aborted) return;
      const accepted = await recallScene(presets[index], cruise);
      if (digitalViewCruise !== cruise || signal.aborted) return;
      if (!accepted) {
        clearDigitalViewCruise();
        updateControls();
        return;
      }
      index = (index + 1) % presets.length;
      cruise.timer = setTimeout(run, seconds * 1000);
    };
    void run();
  }

  function stopCruise() {
    clearDigitalViewCruise();
    updateControls();
    status.textContent = '巡航已停止。';
  }

  sourceSelect.onchange = () => {
    sourceIndex = Number(sourceSelect.value);
    clearDigitalViewCruise();
    selectOutput();
  };
  outputSelect.onchange = () => { clearDigitalViewCruise(); selectOutput(outputSelect.value); };
  templateSelect.onchange = refresh;
  digitalViewRefresh = refresh;
  selectOutput(digitalViewSelection?.source === config.sources[sourceIndex]?.id ? digitalViewSelection?.key : undefined);
}

// Import only standalone static pixel crops. Dropping another layer, a mask,
// an anchor or a pan track would silently give the copy a different meaning.
function digitalStaticCrop(scene) {
  const active = scene.layers.filter(layer => !layer.disabled);
  const layer = active[0];
  if (active.length !== 1 || layer.type !== 'crop' || scene.appearance || layer.appearance ||
      layer.keyframes || layer.x_percent != null || layer.y_percent != null ||
      (layer.anchor && layer.anchor !== 'top-left')) return;
  return {x: layer.x || 0, y: layer.y || 0, width: layer.width, height: layer.height};
}

function digitalPresetProblem(view, entry) {
  const {source, output, filter, shared, route} = view;
  const unavailable = digitalViewUnavailable(view);
  if (unavailable) return unavailable;
  if (!filter) return '请先为此输出绑定独立模板。';
  if (shared) return route ? '此模板有其他用途。先移除巡航，再复制模板并单独绑定。' : '此模板有其他用途。请先在上方复制模板并单独绑定。';
  if (source.composite && config.filter_max_workers > 0) return '启用编码并发限制时，拼接源仅支持原画直通。';
  const usedLayers = directorLayerCount(filter) + (output.virtual ? 1 : 0);
  if ((filter.director_scenes?.length || 0) >= 16 || usedLayers >= 32) {
    return '模板的场景或图层已满。虚拟通道的起始裁剪也占一层。';
  }
  // The director runs after base layers, before scheduled and overlay layers.
  // A new crop must never move a mask or replace a protected active scene.
  if (hasPrivacyMask({scenes: filter.scenes, director_scenes: filter.director_scenes}) ||
      (protectedTemplates.has(filter.id) && !hasPrivacyMask(filter)) ||
      filter.layers?.some(layer => !layer.disabled && ['mask', 'blur', 'mosaic'].includes(layer.type) &&
        (layer.appearance || filter.appearance || layer.full_frame))) {
    return '模板含场景、条件或全画面隐私保护。为防止裁剪改变保护范围，已停用直接复制。';
  }
  const input = output.virtual ? output.target : source.composite || source.virtual_source;
  let width = input?.width, height = input?.height;
  for (const layer of filter.layers || []) {
    if (layer.disabled || !['resize', 'crop', 'rotate'].includes(layer.type)) continue;
    if (layer.appearance || filter.appearance) return '常驻层会动态改变画幅，请先核对场景编排。';
    if (layer.type !== 'rotate') [width, height] = [layer.width, layer.height];
    else if (layer.angle !== 180) [width, height] = [height, width];
  }
  if (width && height && channelCropProblem(entry, width, height)) {
    return '此视角超出当前画幅 ' + width + ' × ' + height + '。请调整裁剪坐标或尺寸。';
  }
  return '';
}

function digitalPresetLibrary(signal, selectedView, busy) {
  const node = element('section', 'panel digital-library');
  node.id = 'digital-library';
  node.setAttribute('aria-label', '视角资源库');
  const count = element('small');
  const add = button('新建视角', () => edit());
  const heading = row(element('h2', '', '视角资源库'), count, add);
  const search = element('input');
  Object.assign(search, {type: 'search', placeholder: '搜索名称或 ID', maxLength: 128});
  search.setAttribute('aria-label', '搜索视角');
  const choices = element('select');
  choices.setAttribute('aria-label', '库内视角');
  const fields = [['x', '左边距'], ['y', '上边距'], ['width', '宽度'], ['height', '高度']];
  const dimensions = element('dl', 'digital-library-dimensions');
  const pickers = element('div', 'digital-library-pickers');
  pickers.append(search, choices, dimensions);
  const copy = button('复制到当前输出', copyToOutput, 'primary');
  const modify = button('编辑视角', () => edit(selected()), 'quiet');
  const remove = button('删除视角', forget, 'quiet danger');
  const actions = row(copy, modify, remove);
  actions.classList.add('digital-library-actions');
  const hint = element('p', 'description');
  const status = element('p', 'digital-library-status');
  status.setAttribute('role', 'status');
  node.append(heading, pickers, hint, actions, status);

  const entries = () => config.digital_presets || [];
  const selected = () => entries().find(entry => entry.id === choices.value);
  const editable = () => !signal.aborted && !busy() && !readOnlyMode && !monitorRole && filterEnabled &&
    revision && !savedPendingApply && !savedNeedsRestart && !digitalViewCruise;
  let context, previousEntries, previousQuery;
  function refresh(prefer = choices.value) {
    if (context !== selectedView()) {
      context = selectedView();
      status.textContent = '';
    }
    const all = entries();
    count.textContent = all.length + ' / 128';
    pickers.hidden = !all.length;
    add.disabled = !editable() || all.length >= 128;
    const query = search.value.trim().toLowerCase();
    if (all === previousEntries && query === previousQuery) return showSelection();
    previousEntries = all;
    previousQuery = query;
    const matches = all.filter(entry => ((entry.name || '') + ' ' + entry.id).toLowerCase().includes(query));
    choices.replaceChildren(...matches.map(entry => new Option(entry.name ? entry.name + ' · ' + entry.id : entry.id, entry.id)));
    if (matches.some(entry => entry.id === prefer)) choices.value = prefer;
    choices.disabled = !matches.length;
    if (!matches.length) choices.add(new Option('没有匹配的视角', ''));
    showSelection();
  }
  function showSelection() {
    const entry = selected();
    actions.hidden = dimensions.hidden = !entry;
    dimensions.replaceChildren();
    const problem = entry && digitalPresetProblem(context, entry);
    copy.disabled = !editable() || !entry || Boolean(problem);
    modify.disabled = remove.disabled = !editable() || !entry;
    if (entry) {
      for (const [key, label] of fields) {
        const pair = element('div');
        pair.append(element('dt', '', label), element('dd', '', (entry[key] || 0) + ' px'));
        dimensions.append(pair);
      }
    }
    if (savedPendingApply || savedNeedsRestart) hint.textContent = savedNeedsRestart ? '重启网关后可继续编辑。' : '应用配置后可继续编辑。';
    else if (digitalViewCruise) hint.textContent = '停止临时巡航后可编辑视角。';
    else if (!entries().length) hint.textContent = '保存常用裁剪范围，可在不同输出间复用。新建时可从当前预置位取值。';
    else if (!entry) hint.textContent = '请更换搜索词。';
    else if (problem) hint.textContent = problem;
    else hint.textContent = '目标 · ' + context.sourceID + ' / ' + context.output.label + ' · 模板 ' + context.filter.id;
  }
  search.oninput = () => { status.textContent = ''; refresh(); };
  choices.onchange = () => { status.textContent = ''; showSelection(); };

  async function edit(entry) {
    if (!editable() || (!entry && entries().length >= 128)) return;
    const view = selectedView(), version = revision;
    const details = element('div', 'digital-library-form');
    const inputs = {};
    function field(label, control) {
      const holder = element('label', '', label);
      holder.append(control);
      details.append(holder);
      return control;
    }
    const defaults = {x: 0, y: 0, width: 640, height: 360};
    const candidates = entry ? [] : digitalViewPresets(view.filter).filter(digitalStaticCrop);
    const source = candidates.length ? field('取自当前预置位', element('select')) : null;
    const name = field('视角名称', element('input'));
    name.value = entry?.name || '';
    name.placeholder = '可选，留空显示 ID';
    name.oninput = () => name.setCustomValidity(new TextEncoder().encode(name.value.trim()).length > 128 || /\p{Cc}/u.test(name.value)
      ? '名称最多 128 个 UTF-8 字节，且不能含控制字符。' : '');
    for (const [key, label] of fields) {
      const input = field(label + '（px）', element('input'));
      Object.assign(input, {type: 'number', inputMode: 'numeric', required: true, step: '2',
        min: key === 'x' || key === 'y' ? '0' : '2', max: '8192', value: entry?.[key] ?? defaults[key]});
      inputs[key] = input;
    }
    if (source) {
      source.add(new Option('手动填写', ''));
      for (const scene of candidates) source.add(new Option(scene.name || scene.id, scene.id));
      source.onchange = () => {
        const scene = candidates.find(item => item.id === source.value);
        const geometry = scene ? digitalStaticCrop(scene) : defaults;
        name.value = scene?.name || scene?.id || '';
        name.oninput();
        for (const [key] of fields) inputs[key].value = geometry[key];
      };
    }
    let suggested = entry?.id || 'view';
    for (let n = 2; entries().some(preset => preset !== entry && preset.id === suggested); n++) suggested = 'view-' + n;
    const id = await actionDialog({title: entry ? '编辑视角' : '新建视角', details,
      description: '裁剪坐标以左上角为原点，均填偶数。仅保存几何范围，已复制的预置位独立保留。',
      label: '视角 ID', value: suggested, accept: entry ? '更新草稿' : '加入资源库',
      validate(value) {
        if (!/^[A-Za-z0-9._-]{1,64}$/.test(value) || value === '.' || value === '..') return '请用 1–64 个字母、数字、点、下划线或连字符。';
        if (entries().some(preset => preset !== entry && preset.id === value)) return '视角 ID 已存在。';
      }});
    if (!id || !editable() || selectedView() !== view || version !== revision) return;
    const next = {id, name: name.value.trim()};
    for (const [key] of fields) next[key] = inputs[key].valueAsNumber;
    if (entry) {
      if (selected() !== entry) return;
      config.digital_presets = entries().map(item => item === entry ? next : item);
    } else {
      if (entries().length >= 128) return;
      config.digital_presets = [...entries(), next];
    }
    search.value = '';
    refresh(id);
    changed();
    status.textContent = '视角已写入草稿。保存配置后可从其他浏览器访问。';
  }

  async function forget() {
    const entry = selected(), version = revision;
    if (!entry || !editable() || !await confirmAction('删除视角', '从资源库删除「' + (entry.name || entry.id) + '」？已复制的预置位和巡航会保留。', '删除视角')) return;
    if (!editable() || version !== revision || selected() !== entry) return;
    config.digital_presets = entries().filter(item => item !== entry);
    search.value = '';
    changed();
    status.textContent = '已从草稿移除视角。保存配置后生效。';
    (entries().length ? choices : add).focus();
  }

  async function copyToOutput() {
    const view = selectedView(), version = revision, entry = selected();
    if (!editable() || !entry || digitalPresetProblem(view, entry)) return;
    const {sourceID, output, filter} = view;
    const name = await requestText('复制到当前输出', sourceID + ' / ' + output.label + ' · ' + filter.id +
      '。请确认裁剪范围适合目标画幅。将新增独立场景，保存并应用后点「调用」切换。', '预置位名称', entry.name || entry.id, value => {
      if (!value.trim() || new TextEncoder().encode(value.trim()).length > 128 || /\p{Cc}/u.test(value)) return '请输入不超过 128 个 UTF-8 字节的名称。';
      if (filter.director_scenes?.some(scene => (scene.name || scene.id) === value.trim())) return '模板已有同名场景，请换一个名称。';
    });
    if (!name || !editable() || version !== revision || selectedView() !== view || selected() !== entry ||
        output.target.filter !== filter.id || digitalTemplateShared(output, filter) || digitalPresetProblem(view, entry)) return;
    const scenes = filter.director_scenes ||= [];
    let id = entry.id;
    for (let n = 2; scenes.some(scene => scene.id === id); n++) id = entry.id.slice(0, 60) + '-' + n;
    const {x, y, width, height} = entry;
    scenes.push({id, name: name.trim(), audio: filter.mute ? 'mute' : 'camera', priority: 0,
      layers: [{type: 'crop', x, y, width, height}]});
    changed();
    status.textContent = '已添加预置位「' + name.trim() + '」。保存并应用配置后可调用。';
  }
  function focus() {
    node.scrollIntoView({block: 'center'});
    (entries().length ? search : add).focus({preventScroll: true});
  }
  return {node, refresh, focus};
}

function outputMotionPanel(signal, selection) {
  const node = element('section', 'panel digital-motion-panel');
  const explanation = element('p', 'description');
  const info = element('p');
  info.setAttribute('role', 'status');
  const trackLabel = element('label');
  trackLabel.append(element('span', '', '输出轨迹'));
  const paths = element('select');
  paths.setAttribute('aria-label', '输出轨迹');
  trackLabel.append(paths);
  const readFile = element('input');
  readFile.type = 'file';
  readFile.accept = 'application/json,.json';
  readFile.hidden = true;
  readFile.setAttribute('aria-label', '选择运镜 JSON');
  const load = button('选择轨迹文件', () => readFile.click(), 'quiet');
  const save = button('添加到模板草稿', addTrack);
  const forget = button('从模板删除', removeTrack, 'quiet danger');
  const start = button('在此输出播放', () => control(true), 'primary');
  const cancel = button('停止输出运镜', () => control(false));
  const staged = element('span', 'description');
  const library = row(load, save, forget);
  library.classList.add('digital-motion-library');
  const transport = row(start, cancel);
  transport.classList.add('digital-motion-transport');
  node.append(element('h2', '', '输出运镜'), explanation, trackLabel,
    library, staged, transport, readFile, info);

  let busy = false, timer, poll, active, scope, pendingStart;
  let loadVersion = 0;
  function binding() {
    const {current} = selection();
    return current?.output?.motionKey ? {source: current.sourceID, filter: current.filter?.id, output: current.output.motionKey} : null;
  }
  function eligible() {
    const {current} = selection();
    return Boolean(current?.output?.motionKey && current.filter && current.uses === 1 && !current.source.disabled && !current.output.target.disabled);
  }
  function canEditMotion() {
    return Boolean(eligible() && !busy && !savedPendingApply && !savedNeedsRestart);
  }
  function stagedTrack(current) {
    return pendingOutputMotion?.source === current?.source?.id ? pendingOutputMotion : undefined;
  }
  function showControls() {
    const {current, running} = selection();
    const available = eligible();
    const tracks = current?.filter?.output_motions || [];
    const frames = stagedTrack(current)?.frames;
    const picked = tracks.find(item => item.id === paths.value);
    paths.disabled = busy || !tracks.length;
    load.disabled = !current?.source || busy;
    save.disabled = !canEditMotion() || !frames || tracks.length >= 16 || Boolean(active);
    forget.disabled = !canEditMotion() || !picked || Boolean(active);
    start.disabled = !available || !running || !digitalViewConfigApplied() || !picked || busy || Boolean(active);
    cancel.disabled = !active || busy || !running;
    staged.textContent = frames ? '待添加 · ' + frames.length + ' 个位置 · ' + (frames.at(-1).at_ms / 1000).toFixed(1) + ' 秒' :
      pendingOutputMotion ? '返回来源「' + pendingOutputMotion.source + '」以添加待保存的轨迹。' : '';
    if (!current?.output) explanation.textContent = '选择要播放轨迹的输出。';
    else if (current.output.virtual) explanation.textContent = '当前选择为虚拟通道，其多个接收端共享同一分支。请选择独立的 GB、RTSP、SRT 或 WHIP 输出。';
    else if (current.source.disabled || current.output.target.disabled) explanation.textContent = '所选来源或输出已停用。';
    else if (!current.filter) explanation.textContent = '先绑定滤镜模板。此功能需要一个按需编码的分支。';
    else if (current.uses !== 1) explanation.textContent = '此模板由多个输出共享。请先复制模板并应用，将运镜限定到选定输出。';
    else if (configRevisionStale) explanation.textContent = '请重新加载并核对输出后再播放。';
    else if (!digitalViewConfigApplied()) explanation.textContent = '保存并应用模板后可以播放。';
    else explanation.textContent = '当前输出使用独立模板。轨迹在滤镜与遮罩之后改变画面视角，播放结束或停止后恢复原视角。';
  }
  function refresh() {
    const request = binding();
    const key = request && JSON.stringify(request);
    if (key !== scope) {
      stopStatus();
      scope = key;
      active = pendingStart = undefined;
      info.textContent = '';
    }
    const previous = paths.value;
    const tracks = selection().current?.filter?.output_motions || [];
    paths.replaceChildren(...tracks.map(path => new Option(path.name || path.id, path.id)));
    if (tracks.some(path => path.id === previous)) paths.value = previous;
    showControls();
    if (!poll && !timer && digitalViewConfigApplied() && selection().running && key && request?.filter && (tracks.length || active)) void refreshStatus();
  }
  async function addTrack() {
    const {current} = selection();
    const stagedPath = stagedTrack(current);
    if (!canEditMotion() || !stagedPath?.frames || active || (current.filter.output_motions || []).length >= 16) return;
    const name = await requestText('保存到所选输出的模板', '轨迹将添加到「' + current.output.label + '」。保存并应用后可单独播放。',
      '轨迹名称', '运镜 ' + ((current.filter.output_motions || []).length + 1), value => {
        const name = value.trim();
        return name && !/\p{Cc}/u.test(name) && new TextEncoder().encode(name).length <= 128 ? '' : '请输入不超过 128 个 UTF-8 字节的名称。';
      });
    if (!name || signal.aborted || pendingOutputMotion !== stagedPath || selection().current !== current || !canEditMotion() || active) return;
    const tracks = current.filter.output_motions ||= [];
    if (tracks.length >= 16) return;
    let id = 'motion';
    for (let suffix = 2; tracks.some(path => path.id === id); suffix++) id = 'motion-' + suffix;
    tracks.push({id, name: name.trim(), track: {version: 1, frames: stagedPath.frames}});
    pendingOutputMotion = undefined;
    changed();
    refresh();
    paths.value = id;
    showControls();
    info.textContent = '已添加轨迹。保存并应用后可以播放。';
  }
  async function removeTrack() {
    const {current} = selection();
    const path = paths.value;
    if (!canEditMotion() || active || !path || !await confirmAction('从模板删除轨迹', '删除所选模板中的轨迹？', '删除轨迹')) return;
    if (signal.aborted || selection().current !== current || !canEditMotion() || active) return;
    current.filter.output_motions = current.filter.output_motions.filter(item => item.id !== path);
    changed();
    refresh();
  }
  readFile.onchange = async () => {
    const file = readFile.files[0];
    const source = selection().current?.source?.id;
    const version = ++loadVersion;
    readFile.value = '';
    if (!file || !source) return;
    let frames;
    try { if (file.size <= 65536) frames = liveMotionPath(JSON.parse(await file.text())); }
    catch { /* The status below covers parse and read errors. */ }
    if (signal.aborted || version !== loadVersion || source !== selection().current?.source?.id) return;
    if (!frames) { info.textContent = '轨迹文件无效。请选择不超过 64 KiB 的运镜 JSON。'; return; }
    pendingOutputMotion = {source, frames};
    info.textContent = '';
    showControls();
  };
  paths.onchange = showControls;

  function stopStatus() {
    clearTimeout(timer);
    timer = undefined;
    poll?.abort();
    poll = undefined;
  }
  function present(result, previous) {
    const next = result?.motion;
    active = next?.output === binding()?.output ? next : undefined;
    if (active) {
      const labels = {idle: '等待点播', queued: '等待编码名额', waiting_keyframe: '等待关键帧', playing: '播放中', retrying: '正在重试', standby: '等待输入恢复'};
      const path = selection().current.filter.output_motions?.find(item => item.id === active.path);
      const state = labels[active.state] || '已请求播放';
      info.textContent = state + ' · ' + (path?.name || active.path) + ' · ' + selection().current.output.label;
    } else if (previous) {
      const event = result?.events?.findLast(item => item.action === 'motion_stop' && item.id === previous.id);
      info.textContent = event?.result === 'timeout' ? '超过运镜时限，已恢复原视角。' :
        event?.result === 'config_changed' ? '配置已变更，运镜已停止。' : '运镜已结束，输出将在关键帧边界恢复原视角。';
    }
  }
  async function refreshStatus() {
    timer = undefined;
    if (signal.aborted || busy || !binding()?.filter) return;
    const {source, filter} = binding();
    const pending = poll = new AbortController();
    try {
      const {current: result} = await request('director', pending.signal, {action: 'status', source, filter});
      if (pending.signal.aborted || signal.aborted) return;
      const finished = result?.events?.some(event => event.action === 'motion_stop' && event.id === pendingStart?.id);
      present(result, active || (finished ? pendingStart : undefined));
      if (active || finished) pendingStart = undefined;
    } catch (error) {
      if (!pending.signal.aborted && !signal.aborted) info.textContent = error.message;
    } finally {
      if (!pending.signal.aborted && !signal.aborted) {
        poll = undefined;
        if (active) timer = setTimeout(refreshStatus, 1000);
        showControls();
      }
    }
  }
  async function control(play) {
    const {current} = selection();
    const output = binding();
    const path = paths.value;
    const selectedRevision = revision;
    if (busy || !output || play && (start.disabled || !path) || !play && !active) return;
    if (play && !await confirmAction('在此输出播放运镜', '将改变「' + current.output.label + '」的实际出流视角。', '播放运镜', false)) return;
    if (signal.aborted || selection().current !== current || busy ||
        play && (start.disabled || path !== paths.value || revision !== selectedRevision) || !play && !active) return;
    busy = true;
    stopStatus();
    showControls();
    const previous = active;
    const id = play ? (pendingStart?.path === path ? pendingStart.id : 'motion-' + Array.from(crypto.getRandomValues(new Uint8Array(8)),
      value => value.toString(16).padStart(2, '0')).join('')) : active.id;
    if (play) pendingStart = {path, id};
    try {
      const command = {...output, id, action: play ? 'motion_start' : 'motion_cancel'};
      if (play) Object.assign(command, {scene: path, revision: selectedRevision});
      const {current: result} = await request('director', signal, command);
      if (signal.aborted) return;
      pendingStart = undefined;
      present(result, previous || (play ? {id} : undefined));
    } catch (error) {
      if (!signal.aborted) {
        if (error.staleRevision && revision === selectedRevision) markConfigRevisionStale();
        if (error.status && error.status < 500) pendingStart = undefined;
        info.textContent = error.message;
      }
    } finally {
      busy = false;
      if (!signal.aborted) {
        showControls();
        if (active || pendingStart) timer = setTimeout(refreshStatus, 1000);
      }
    }
  }
  signal.addEventListener('abort', stopStatus, {once: true});
  return {node, refresh};
}
