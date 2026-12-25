"use strict";

// Digital views reuse configured DirectorScene crop layers. They submit the
// existing authenticated director API and never call the physical ONVIF path.
let digitalViewCruise = undefined;
let digitalViewController = undefined;
let digitalViewActive = undefined;

function clearDigitalViewCruise() {
  if (digitalViewCruise?.timer) clearTimeout(digitalViewCruise.timer);
  digitalViewCruise = undefined;
}

function stopDigitalViewCruise() {
  clearDigitalViewCruise();
  digitalViewController?.abort();
  digitalViewController = undefined;
}

function cancelDigitalViewOnLock() {
  const active = digitalViewActive;
  digitalViewActive = undefined;
  if (!active || !editCode) return;
  const id = digitalViewActionID(active.source, active.filter, active.scene);
  void request('director', undefined, {source: active.source, filter: active.filter, action: 'cancel', id}).catch(() => {});
}

function digitalViewPresets(filter) {
  return (filter?.director_scenes || []).filter(scene =>
    (scene.layers || []).some(layer => layer.type === 'crop' ||
      (layer.width > 0 && layer.height > 0 && (layer.x != null || layer.x_percent != null) &&
        (layer.y != null || layer.y_percent != null))));
}

function digitalViewOutputCount(source, filterID) {
  return [...(source?.targets || []), ...(source?.rtsp_outputs || []),
    ...(source?.srt_outputs || []), ...(source?.whip_outputs || [])]
    .filter(output => output.filter === filterID).length;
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
  const crops = (scene.layers || []).filter(layer => layer.type === 'crop' ||
    (layer.width > 0 && layer.height > 0 && (layer.x != null || layer.x_percent != null) &&
      (layer.y != null || layer.y_percent != null)));
  if (!crops.length) return '未配置裁剪';
  return crops.map(layer => {
    const x = layer.x_percent != null ? `${layer.x_percent}%` : layer.x ?? 0;
    const y = layer.y_percent != null ? `${layer.y_percent}%` : layer.y ?? 0;
    const width = layer.width_percent != null ? `${layer.width_percent}%` : layer.width ?? 0;
    const height = layer.height_percent != null ? `${layer.height_percent}%` : layer.height ?? 0;
    return `${x}, ${y} · ${width}×${height}`;
  }).join(' | ');
}

function renderDigitalView() {
  stopDigitalViewCruise();
  const controller = new AbortController();
  digitalViewController = controller;
  const {signal} = controller;
  const source = config.sources[sourceIndex];
  const heading = element('div', 'row');
  heading.append(element('div', '', ''));
  const title = element('h1', '', '数字视角');
  heading.replaceChildren(title);
  page.append(heading);
  page.append(element('p', 'description', '数字视角只复用滤镜模板中的裁剪场景，改变烧录画面的取景，不会调用 ONVIF 或驱动物理云台。不同目标只有在绑定独立滤镜模板时才能保持独立视角。'));

  const context = element('section', 'panel');
  context.append(element('h2', '', '选择来源与处理模板'));
  const grid = element('div', 'grid');
  const sourceSelect = element('select');
  sourceSelect.setAttribute('aria-label', '数字视角视频源');
  config.sources.forEach((item, index) => sourceSelect.add(new Option(item.id || `视频源 ${index + 1}`, index)));
  sourceSelect.value = String(sourceIndex);
  const filterSelect = element('select');
  filterSelect.setAttribute('aria-label', '数字视角处理模板');
  config.filters.forEach((item, index) => filterSelect.add(new Option(item.id, index)));
  const selectedFilterIndex = Math.max(0, config.filters.findIndex(item => item.id === directorFilterID));
  filterSelect.value = String(selectedFilterIndex);
  grid.append(field({value: sourceSelect.value}, 'value', '视频源', {choices: Object.fromEntries(config.sources.map((item, index) => [String(index), item.id || `视频源 ${index + 1}`]))}));
  grid.lastElementChild.querySelector('select').replaceWith(sourceSelect);
  grid.append(field({value: filterSelect.value}, 'value', '处理模板', {choices: Object.fromEntries(config.filters.map((item, index) => [String(index), item.id]))}));
  grid.lastElementChild.querySelector('select').replaceWith(filterSelect);
  context.append(grid);
  page.append(context);

  const status = element('p', 'description', '请选择含裁剪图层的编排场景。');
  status.id = 'digital-view-status';
  const presetPanel = element('section', 'panel');
  presetPanel.append(element('h2', '', '数字预置位'), status);
  const list = element('div', 'digital-view-presets grid');
  const controls = row();
  const cancel = button('返回基础视角', async () => {
    clearDigitalViewCruise();
    const selectedSourceID = sourceSelect.selectedOptions[0]?.textContent || '';
    const selectedFilterID = filterSelect.selectedOptions[0]?.textContent || '';
    const activeView = digitalViewActive;
    const scene = activeView?.scene ? {id: activeView.scene} : selected?.();
    if (!scene) return;
    const sourceID = activeView?.source || selectedSourceID;
    const filterID = activeView?.filter || selectedFilterID;
    try {
      await request('director', signal, {source: sourceID, filter: filterID, action: 'cancel', id: digitalViewActionID(sourceID, filterID, scene.id)});
      digitalViewActive = undefined;
      status.textContent = '已请求返回基础视角，输出将在关键帧边界恢复。';
    } catch (error) { status.textContent = error.message; }
  }, 'quiet');
  const cruiseStart = button('开始巡航', () => startCruise());
  const cruiseStop = button('停止巡航', () => { clearDigitalViewCruise(); cruiseStart.disabled = false; cruiseStop.disabled = true; status.textContent = '巡航已停止。'; }, 'quiet danger');
  cruiseStop.disabled = true;
  controls.append(cancel, cruiseStart, cruiseStop);
  presetPanel.append(list, controls);
  page.append(presetPanel);

  const cruisePanel = element('section', 'panel');
  cruisePanel.append(element('h2', '', '巡航间隔'));
  const cruiseGrid = element('div', 'grid');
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
  const intervalHint = element('small', '', '巡航只在当前工作台打开期间运行，离开页面或锁定后自动停止。');
  intervalLabel.append(interval, intervalHint);
  cruiseGrid.append(intervalLabel);
  cruisePanel.append(cruiseGrid);
  page.append(cruisePanel);

  let selected;
  function refresh() {
    const currentSource = config.sources[Number(sourceSelect.value)];
    const currentFilter = config.filters[Number(filterSelect.value)];
    directorSourceID = currentSource?.id || '';
    directorFilterID = currentFilter?.id || '';
    list.replaceChildren();
    const presets = digitalViewPresets(currentFilter);
    if (!presets.length) {
      status.textContent = '当前模板没有包含裁剪图层的编排场景。';
      cruiseStart.disabled = true;
  cancel.disabled = true;
      selected = undefined;
      return;
    }
    const ready = !$('reload').hidden && digitalViewOutputCount(currentSource, currentFilter?.id) > 0;
    status.textContent = ready ? '已检测到绑定输出，可切换数字视角。' : '当前模板尚未绑定运行中的输出，保存配置并分配目标后才会有实际画面。';
    cancel.disabled = !ready;
    const boxes = [];
    for (const scene of presets) {
      const label = element('div', 'digital-view-preset');
      const check = element('input');
      check.type = 'checkbox';
      check.value = scene.id;
      check.setAttribute('aria-label', `巡航预置位 ${scene.name || scene.id}`);
      const title = element('strong', '', scene.name || scene.id);
      title.className = 'digital-view-title';
      const crop = element('small', '', digitalViewCropSummary(scene));
      crop.className = 'digital-view-crop';
      label.append(check, title, crop);
      const recall = button('调用', () => recallScene(scene));
      recall.disabled = !ready;
      label.append(recall);
      list.append(label);
      boxes.push({scene, check});
    }
    selected = () => presets.find(scene => scene.id === boxes.find(item => item.check.checked)?.scene.id) || presets[0];
    cruiseStart.disabled = !ready;
    cruiseStop.disabled = !digitalViewCruise;
  }
  sourceSelect.onchange = () => { clearDigitalViewCruise(); refresh(); };
  filterSelect.onchange = () => { clearDigitalViewCruise(); refresh(); };

  async function recallScene(scene, cruising = false) {
    if (!cruising) clearDigitalViewCruise();
    const sourceID = sourceSelect.selectedOptions[0]?.textContent || '';
    const filterID = filterSelect.selectedOptions[0]?.textContent || '';
    try {
      await request('director', signal, {source: sourceID, filter: filterID, action: 'trigger', id: digitalViewActionID(sourceID, filterID, scene.id), scene: scene.id, mode: 'set', ttl_seconds: 0});
      digitalViewActive = {source: sourceID, filter: filterID, scene: scene.id};
      status.textContent = `已调用「${scene.name || scene.id}」，等待关键帧应用数字裁剪。`;
    } catch (error) { status.textContent = error.message; }
  }

  function startCruise() {
    const presets = digitalViewPresets(config.filters[Number(filterSelect.value)]);
    const selectedPresets = Array.from(list.querySelectorAll('input[type=checkbox]:checked')).map(input => presets.find(scene => scene.id === input.value)).filter(Boolean);
    if (!selectedPresets.length) { status.textContent = '请至少选择一个巡航预置位。'; return; }
    clearDigitalViewCruise();
    const seconds = Math.max(5, Math.min(3600, Number(interval.value) || 10));
    let index = 0;
    const run = async () => {
      if (!digitalViewCruise || signal.aborted) return;
      await recallScene(selectedPresets[index], true);
      index = (index + 1) % selectedPresets.length;
      if (!digitalViewCruise || signal.aborted) return;
      digitalViewCruise.timer = setTimeout(run, seconds * 1000);
    };
    digitalViewCruise = {timer: undefined};
    cruiseStop.disabled = false;
    cruiseStart.disabled = true;
    status.textContent = `巡航已开始，共 ${selectedPresets.length} 个预置位，每 ${seconds} 秒切换。`;
    run();
  }
  refresh();
  signal.addEventListener('abort', stopDigitalViewCruise, {once: true});
}
