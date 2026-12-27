"use strict";

// Digital views reuse validated crop scenes and the existing Director API.
// Scene controls always target one configured output and never call ONVIF.
let digitalViewCruise;
let digitalViewController;
let digitalViewSelection;
let digitalViewRefresh;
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
    outputs.push({key: `gb:${index}`, sourceID, filterID: target.filter, kind: 'GB28181', label: `GB28181 · ${identity}`, target});
  }
  for (const [index, target] of (source.rtsp_outputs || []).entries()) {
    const identity = target.path ? `路径 ${target.path}` : '主动发布';
    outputs.push({key: `rtsp:${index}`, sourceID, filterID: target.filter, kind: 'RTSP', label: `RTSP · ${identity}`, target});
  }
  for (const [index, target] of (source.srt_outputs || []).entries()) {
    outputs.push({key: `srt:${index}`, sourceID, filterID: target.filter, kind: 'SRT', label: `SRT · 输出 ${index + 1}`, target});
  }
  for (const [index, target] of (source.whip_outputs || []).entries()) {
    outputs.push({key: `whip:${index}`, sourceID, filterID: target.filter, kind: 'WHIP', label: `WHIP · 输出 ${index + 1}`, target});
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

function digitalViewActionID(sourceID, filterID, sceneID) {
  const raw = `${sourceID}/${filterID}/${sceneID}`;
  let hash = 2166136261;
  for (const byte of new TextEncoder().encode(raw)) {
    hash ^= byte;
    hash = Math.imul(hash, 16777619);
  }
  const suffix = sceneID.replace(/[^A-Za-z0-9_.-]/g, '-').slice(0, 43);
  return `digital-${(hash >>> 0).toString(36)}-${suffix}`.slice(0, 64);
}

function digitalViewCropSummary(scene) {
  return scene.layers.filter(layer => layer.type === 'crop' && !layer.disabled)
    .map(layer => (layer.x || 0) + ', ' + (layer.y || 0) + ' · ' + layer.width + '×' + layer.height).join(' / ');
}

function digitalViewConfigApplied() {
  return !dirty && !savedPendingApply && !savedNeedsRestart;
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
  context.append(outputInfo, row(copyTemplate), status);
  page.append(context);

  const presetPanel = element('section', 'panel');
  presetPanel.append(element('h2', '', '数字预置位'));
  const list = element('div', 'digital-view-presets grid');
  const controls = row();
  const cancel = button('返回基础视角', returnToBase, 'quiet');
  const cruiseStart = button('开始巡航', () => startCruise());
  const cruiseStop = button('停止巡航', stopCruise, 'quiet danger');
  cruiseStop.disabled = true;
  controls.append(cancel, cruiseStart, cruiseStop);
  presetPanel.append(list, controls);
  page.append(presetPanel);

  const cruisePanel = element('section', 'panel');
  cruisePanel.append(element('h2', '', '巡航间隔'));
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
  intervalLabel.append(interval, element('small', '', '巡航只在当前工作台打开期间运行，离开页面或锁定后自动停止。'));
  cruisePanel.append(intervalLabel);
  page.append(cruisePanel);

  let outputs = [];
  let current;
  let busy = false;
  let canControl = false;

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
    current = {source, sourceID: directorSourceID, output, filter, uses, key: directorSourceID + '/' + directorFilterID};
    const binding = output?.virtual ? filter ? '独立虚拟通道滤镜 ' + filter.id : '待配置虚拟通道滤镜' :
      filter ? '模板 ' + filter.id + ' · ' + (uses > 1 ? uses + ' 个输出共享此模板' : '独立绑定') : '原画直通';
    outputInfo.textContent = output ? output.kind + ' · ' + binding : '当前视频源没有配置输出。';
    refresh();
  }

  function refresh() {
    const {source, output, filter, uses} = current;
    const presets = digitalViewPresets(filter || config.filters.find(item => item.id === templateSelect.value));
    const applied = digitalViewConfigApplied();
    const limited = source?.composite && config.filter_max_workers > 0;
    canControl = Boolean(applied && !$('reload').hidden && output && filter && uses === 1 && presets.length);
    if (!canControl) clearDigitalViewCruise();
    copyTemplate.disabled = Boolean(busy || !output || !templateSelect.value || !applied || limited || uses === 1);
    if (!output) status.textContent = '请先添加一个输出目标。';
    else if (!applied) status.textContent = dirty ? '请保存并应用配置后再切换视角。' : savedNeedsRestart ? '需重启网关。' : '配置已保存，等待应用。';
    else if (limited) status.textContent = '启用编码并发限制时，拼接源仅支持原画直通。';
    else if (output?.virtual && !filter) status.textContent = '此虚拟通道没有画面模板。复制模板并应用后即可为该通道配置预置位。';
    else if (!filter) status.textContent = '此输出未绑定滤镜模板。复制模板会增加一条按需编码的分支。';
    else if (uses > 1) status.textContent = '请先复制模板，为此输出单独编码。共享控制可在场景编排中操作。';
    else if (!presets.length) status.textContent = '此模板没有裁剪预置位。请在场景编排中添加含裁剪的场景。';
    else if ($('reload').hidden) status.textContent = '请在运行中的标准版网关上调用预置位。';
    else status.textContent = '已绑定独立模板。勾选多个预置位可开始巡航。';
    const checked = new Set(Array.from(list.querySelectorAll('input:checked'), input => input.value));
    list.replaceChildren();
    for (const scene of presets) {
      const label = element('div', 'digital-view-preset');
      const check = element('input');
      check.type = 'checkbox';
      check.value = scene.id;
      check.checked = checked.has(scene.id);
      check.setAttribute('aria-label', '巡航预置位 ' + (scene.name || scene.id));
      label.append(check, element('strong', 'digital-view-title', scene.name || scene.id),
        element('small', 'digital-view-crop', digitalViewCropSummary(scene)), button('调用', () => recallScene(scene)));
      list.append(label);
    }
    updateControls();
  }

  function updateControls() {
    sourceSelect.disabled = busy || !config.sources.length;
    outputSelect.disabled = busy || !outputs.length;
    for (const node of list.querySelectorAll('button, input')) node.disabled = !canControl || busy;
    cancel.disabled = busy || !canControl || !digitalViewActive.has(current.key);
    cruiseStart.disabled = busy || !canControl || Boolean(digitalViewCruise);
    cruiseStop.disabled = !digitalViewCruise;
    interval.disabled = Boolean(digitalViewCruise);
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
      await request('director', signal, {...active, action: 'cancel'});
      if (signal.aborted) return;
      digitalViewActive.delete(current.key);
      status.textContent = '已请求返回基础视角，输出将在关键帧边界恢复。';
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
    const {sourceID, filter, key} = current;
    const activation = {source: sourceID, filter: directorFilterID, id: digitalViewActionID(sourceID, directorFilterID, scene.id)};
    busy = true;
    updateControls();
    try {
      const {current: result} = await request('director', signal, {...activation, action: 'trigger',
        scene: scene.id, mode: 'set', ttl_seconds: 0});
      if (signal.aborted) return false;
      digitalViewActive.set(key, activation);
      if (cruise && digitalViewCruise !== cruise) return false;
      const state = result?.state === 'idle' ? '等待点播' : result?.activation !== activation.id ? '等待仲裁' : '等待关键帧';
      status.textContent = (cruise ? '巡航已开始 · ' : '') + '已调用「' + (scene.name || scene.id) + '」 · ' + state;
      return true;
    } catch (error) {
      if (!signal.aborted) status.textContent = error.message;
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
