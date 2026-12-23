"use strict";

const directorModes = {
  set: {title: '常驻切换', detail: '保持到下一次常驻切换'},
  insert: {title: '临时场景', detail: '复用摄像机画面图层，到期恢复原常驻场景'},
  overlay: {title: '限时叠加', detail: '与当前场景同时生效'},
  fault: {title: '告警场景', detail: '按优先级临时接管'}
};
const directorAlertReasons = {
  input_retry: 'RTSP 重连', input_stalled: '输入停帧', keyframe_wait: '等待关键帧',
  packet_loss: '输入丢包', queue_overflow: '队列溢出', registration_retry: 'GB 注册重试',
  first_frame_wait: '输出等待首帧', output_stalled: '输出停帧'
};
let directorSourceID = '';
let directorFilterID = '';
let directorSceneID = '';
let directorMode = 'set';
let directorTTL = 30;
let directorEditor;
let directorClipboard;
let directorHistory = new WeakMap();
let directorInspector = 'scene';
let directorView = 'position';
let directorRuntime;
let directorRuntimeKey = '';
let directorSending = false;
let directorRefreshControls;
let directorActivationCounter = 0;
let directorRetryFingerprint = '';
let directorRetryID = '';

function closeDirectorEditor() {
  directorEditor?.abort();
  directorEditor = undefined;
  directorRefreshControls = undefined;
  directorSending = false;
}

function resetDirectorSession() {
  directorSourceID = directorFilterID = directorSceneID = '';
  directorRuntimeKey = '';
  directorRuntime = undefined;
  directorClipboard = undefined;
  directorRetryFingerprint = '';
  directorRetryID = '';
  directorActivationCounter = 0;
  directorHistory = new WeakMap();
  directorMode = 'set';
  directorTTL = 30;
  directorInspector = 'scene';
  directorView = 'position';
}

function refreshDirectorConfigState() {
  directorRefreshControls?.();
}

function directorLayerCount(filter) {
  return (filter.layers || []).length +
    (filter.scenes || []).reduce((count, scene) => count + (scene.layers || []).length, 0) +
    (filter.director_scenes || []).reduce((count, scene) => count + (scene.layers || []).length, 0);
}

function validateDirectorConfig() {
  for (const filter of config.filters) {
    const scenes = filter.director_scenes || [];
    if (scenes.length > 16) return '滤镜模板「' + filter.id + '」超过 16 个导演场景。';
    if (directorLayerCount(filter) > 32) return '滤镜模板「' + filter.id + '」超过 32 个常驻、定时和导演图层。';
    const ids = new Set();
    for (const scene of scenes) {
      if (!/^[A-Za-z0-9._-]{1,64}$/.test(scene.id || '')) {
        return '场景 ID 只能使用 1 至 64 个字母、数字、点、下划线或连字符。';
      }
      if (ids.has(scene.id)) return '滤镜模板「' + filter.id + '」包含重复场景 ID「' + scene.id + '」。';
      ids.add(scene.id);
      if (scene.name && (new TextEncoder().encode(scene.name).length > 128 ||
        /[\u0000-\u001f\u007f-\u009f]/.test(scene.name))) {
        return '场景「' + scene.id + '」的显示名称必须是最多 128 字节且不含控制字符的文字。';
      }
      if (!Array.isArray(scene.layers) || !scene.layers.length) return '场景「' + scene.id + '」至少需要一个图层。';
      if (!['camera', 'mute'].includes(scene.audio)) return '场景「' + scene.id + '」的音频设置必须选择摄像机音频或静音。';
      if (!Array.isArray(scene.trigger_alerts || []) || (scene.trigger_alerts || []).some(reason => !Object.hasOwn(directorAlertReasons, reason))) {
        return '场景「' + scene.id + '」包含未知运行告警触发条件。';
      }
      if (scene.id === '.' || scene.id === '..') return '场景 ID 不能是「.」或「..」。';
    }
  }
  return '';
}

function directorSceneName(filter, id) {
  if (!id) return '常驻模板';
  const scene = filter.director_scenes?.find(item => item.id === id);
  return scene?.name || id;
}

function directorDuration(value) {
  const seconds = Math.max(0, Math.ceil(value / 1000));
  if (seconds < 60) return seconds + ' 秒';
  return Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒';
}

function directorActivationID(command) {
  const fingerprint = JSON.stringify([command.scene, command.mode, command.ttl_seconds]);
  if (fingerprint !== directorRetryFingerprint) {
    let suffix;
    try {
      const bytes = new Uint8Array(8);
      crypto.getRandomValues(bytes);
      suffix = Array.from(bytes, value => value.toString(16).padStart(2, '0')).join('');
    } catch {
      suffix = Math.random().toString(36).slice(2, 18);
    }
    directorActivationCounter++;
    directorRetryFingerprint = fingerprint;
    directorRetryID = 'web-' + Date.now().toString(36) + '-' + directorActivationCounter.toString(36) + '-' + suffix;
  }
  return directorRetryID;
}

function directorTime(value) {
  const time = new Date(value);
  return Number.isNaN(time.getTime()) ? '时间待同步' : time.toLocaleTimeString('zh-CN', {hour12: false});
}

function directorCountdown(value, ready = false) {
  const node = element('span', 'director-countdown');
  node.dataset[ready ? 'directorReady' : 'directorExpires'] = value;
  node.title = new Date(value).toLocaleString('zh-CN');
  return node;
}

function updateDirectorCountdowns() {
  page.querySelectorAll('[data-director-expires], [data-director-ready]').forEach(node => {
    const ready = Boolean(node.dataset.directorReady);
    const remaining = Date.parse(node.dataset.directorReady || node.dataset.directorExpires) - Date.now();
    node.textContent = Number.isNaN(remaining) ? '时间待同步' : remaining > 0 ?
      (ready ? '等待 ' : '剩余 ') + directorDuration(remaining) : ready ? '等待调度确认' : '等待恢复确认';
  });
}

function newDirectorScene(filter, copy) {
  const scenes = filter.director_scenes ||= [];
  const layerCount = copy ? copy.layers.length : 1;
  if (scenes.length >= 16 || directorLayerCount(filter) + layerCount > 32) {
    return message('每个模板最多 16 个导演场景，常驻、定时和导演场景合计最多 32 层。', 'error');
  }
  const base = copy ? copy.id.slice(0, 52) + '-copy' : 'scene';
  let id = base;
  for (let suffix = 2; scenes.some(scene => scene.id === id); suffix++) id = base + '-' + suffix;
  const scene = copy ? structuredClone(copy) : {
    layers: [{type: 'text', text: '值守画面', x: 32, y: 32, size: 28, color: '#ffffff'}],
    audio: 'camera', priority: 0, cooldown_ms: 0, debounce_ms: 0
  };
  scene.id = id;
  scene.name = copy ? '' : '值守画面';
  scenes.push(scene);
  directorSceneID = id;
  directorInspector = 'scene';
  changed();
  render();
  $('director-scene-name')?.focus();
}

function directorDraftState() {
  if (dirty) return '草稿有未保存的更改';
  if (savedNeedsRestart) return '已保存 · 需要重启';
  if (savedPendingApply) return '已保存 · 等待应用';
  return $('edit-state').textContent === '已应用' ? '配置已应用' : '配置已同步';
}

function directorRuntimeBlocked() {
  return dirty || savedPendingApply || savedNeedsRestart || $('reload').hidden || directorSending;
}

function renderSceneDirector() {
  const controller = new AbortController();
  directorEditor = controller;
  const {signal} = controller;
  const running = !$('reload').hidden;
  const source = config.sources.find(item => item.id === directorSourceID) || config.sources[sourceIndex];
  const filter = config.filters.find(item => item.id === directorFilterID) || config.filters[filterIndex];
  directorSourceID = source?.id || '';
  directorFilterID = filter?.id || '';
  if (source) sourceIndex = config.sources.indexOf(source);
  if (filter) filterIndex = config.filters.indexOf(filter);
  const outputs = [...source?.targets || [], ...source?.rtsp_outputs || [], ...source?.srt_outputs || [], ...source?.whip_outputs || []];
  const assignedOutputCount = outputs.filter(output => output.filter === filter?.id).length;
  const stream = running && source?.id && filter?.id && assignedOutputCount ? source.id + '/' + filter.id : '';
  const key = directorSourceID + '/' + directorFilterID;
  if (directorRuntimeKey !== key || !stream) {
    directorRuntime = undefined;
    directorRuntimeKey = key;
  }
  const scenes = filter?.director_scenes || [];
  const scene = scenes.find(item => item.id === directorSceneID) || scenes[0];
  directorSceneID = scene?.id || '';
  if (scene) scene.layers ||= [];

  const heading = element('div', 'row director-heading');
  const title = element('div');
  title.append(element('h1', '', '场景导演'), element('p', 'description', '为同一路处理输出编排常驻场景、临时场景与限时图层。'));
  const draft = element('span', 'director-draft');
  draft.id = 'director-draft';
  draft.setAttribute('aria-live', 'polite');
  const save = button('保存草稿', () => action('save'));
  const apply = button('保存并应用', () => action('save', true), 'primary');
  apply.hidden = !running;
  const headingActions = row(draft, save, apply);
  heading.append(title, headingActions);
  page.append(heading);

  const context = element('section', 'director-context');
  context.setAttribute('aria-label', '场景工作区');
  const selections = element('div', 'grid');
  const camera = element('select');
  camera.id = 'director-source';
  config.sources.forEach((item, index) => camera.add(new Option(item.id || '新视频源 ' + (index + 1), index)));
  camera.value = source ? sourceIndex : '';
  camera.onchange = () => {
    directorSourceID = config.sources[Number(camera.value)]?.id || '';
    sourceIndex = Number(camera.value);
    render();
  };
  const template = element('select');
  template.id = 'director-filter';
  config.filters.forEach((item, index) => template.add(new Option(item.id, index)));
  template.value = filter ? filterIndex : '';
  template.onchange = () => {
    directorFilterID = config.filters[Number(template.value)]?.id || '';
    filterIndex = Number(template.value);
    directorSceneID = '';
    render();
  };
  for (const [label, control] of [['视频源', camera], ['处理模板', template]]) {
    const item = element('label');
    item.append(element('span', '', label), control);
    selections.append(item);
  }
  context.append(selections, element('p', 'description', '同一来源与模板共享编码。常驻模板图层先处理，导演场景随后叠加。'));
  page.append(context);

  if (!filter) {
    const empty = element('section', 'panel director-empty');
    empty.append(element('h2', '', '先创建处理模板'), element('p', 'description', '场景复用模板的尺寸、帧率和编码设置，并通过目标分配进入实际视频输出。'));
    empty.append(button('创建场景模板', () => {
      const id = newFilterID('director');
      config.filters.push({id, layers: [], director_scenes: []});
      directorFilterID = id;
      changed();
      render();
    }, 'primary'));
    page.append(empty);
    directorRefreshControls = () => { draft.textContent = directorDraftState(); };
    refreshDirectorConfigState();
    return;
  }

  const workspace = element('div', 'director-workspace');
  const library = element('section', 'director-library');
  library.setAttribute('aria-label', '场景库');
  const sceneCount = element('small');
  const add = button('新增场景', () => newDirectorScene(filter), 'director-add');
  library.append(row(element('h2', '', '场景库'), sceneCount));
  const libraryList = element('div', 'director-scene-list');
  libraryList.id = 'director-scene-list';
  libraryList.setAttribute('role', 'list');
  library.append(libraryList, add);
  const budget = element('p', 'description director-budget');
  library.append(budget);
  const studio = element('section', 'director-studio layer-editor');
  studio.setAttribute('aria-label', '场景编辑器');
  const visual = element('div', 'director-visual');
  const inspector = element('section', 'director-inspector');
  inspector.id = 'director-inspector';
  inspector.setAttribute('aria-label', '场景与图层属性');
  const strip = element('section', 'director-layer-dock');
  strip.setAttribute('aria-label', '场景图层');
  workspace.append(library, studio);
  studio.append(visual, inspector, strip);
  page.append(workspace);

  function renderLibrary() {
    libraryList.replaceChildren();
    sceneCount.textContent = scenes.length + ' / 16';
    budget.textContent = '图层预算 ' + directorLayerCount(filter) + ' / 32';
    add.disabled = scenes.length >= 16 || directorLayerCount(filter) >= 32;
    scenes.forEach(item => {
      const choose = button('', () => {
        directorSceneID = item.id;
        directorInspector = 'scene';
        render();
      }, 'director-scene');
      choose.setAttribute('aria-current', String(item === scene));
      choose.append(element('strong', '', item.name || item.id), element('span', '', item.id),
        element('small', '', (item.layers || []).length + ' 层 · 优先级 ' + (item.priority || 0)));
      const entry = element('div');
      entry.setAttribute('role', 'listitem');
      entry.append(choose);
      libraryList.append(entry);
    });
    if (!scenes.length) libraryList.append(element('p', 'description', '将值守、告警或数据叠加保存为可复用场景。'));
  }
  renderLibrary();

  const playerPanel = previewPanel(stream);
  const visualControls = element('div', 'row director-visual-controls');
  const views = element('div', 'director-segment');
  views.setAttribute('aria-label', '画布视图');
  const positionView = button('定位画布', () => setView('position'));
  const liveView = button('实时输出', () => {
    setView('live');
    if (stream) startPreview(stream);
  });
  liveView.disabled = !stream;
  views.append(positionView, liveView);
  const compare = button('原画对比', () => {
    setView('live');
    compareFrames(source.id, stream);
  }, 'quiet');
  compare.disabled = !stream;
  visualControls.append(views, compare);
  const position = element('div', 'director-position');
  const live = element('div', 'director-live');
  const liveEmpty = element('div', 'director-preview-empty');
  liveEmpty.append(element('span', 'director-screen-icon'), element('h3', '', '查看已应用场景'),
    element('p', 'description', running ? '手动启动预览以核对完整效果、连续画面与音视频状态。' : '运行网关后可查看实际输出。'));
  const previewStart = button('启动实时预览', () => startPreview(stream), 'primary');
  previewStart.disabled = !stream;
  liveEmpty.append(previewStart);
  live.append(liveEmpty, playerPanel);
  const canvasNote = element('p', 'description director-canvas-note');
  canvasNote.textContent = '定位画布显示所选图层与常驻模板后的坐标。完整效果请在实时输出中核对。';
  visual.append(visualControls, position, live, canvasNote);

  function setView(next) {
    directorView = next;
    position.hidden = next !== 'position';
    live.hidden = next !== 'live';
    canvasNote.hidden = next !== 'position';
    positionView.setAttribute('aria-pressed', String(next === 'position'));
    liveView.setAttribute('aria-pressed', String(next === 'live'));
  }
  setView(directorView);

  const inspectorTabs = element('div', 'director-segment director-inspector-tabs');
  inspectorTabs.setAttribute('aria-label', '属性类型');
  const sceneTab = button('场景属性', () => {
    directorInspector = 'scene';
    refreshInspector();
  });
  const layerTab = button('图层属性', () => {
    directorInspector = 'layer';
    refreshInspector();
  });
  inspectorTabs.append(sceneTab, layerTab);
  const inspectorBody = element('div', 'director-inspector-body');
  inspector.append(inspectorTabs, inspectorBody);

  let session, layerStage;
  if (scene) {
    if (!directorHistory.has(scene)) directorHistory.set(scene, {past: [], future: [], selected: 0, locks: []});
    session = directorHistory.get(scene);
    layerStage = positionStage(scene.layers, running && source?.id, signal, filter.layers || [], remember);
  }
  const stripHeading = row(element('h2', '', '图层'));
  const historyTools = element('div', 'row director-history-tools');
  const undo = button('撤销', () => restore(session.past, session.future));
  const redo = button('重做', () => restore(session.future, session.past));
  const copy = button('复制图层', () => {
    directorClipboard = structuredClone(scene.layers[session.selected]);
    refreshLayers();
  });
  const paste = button('粘贴图层', () => {
    if (!directorClipboard || directorLayerCount(filter) >= 32) return;
    remember();
    session.selected = scene.layers.push(structuredClone(directorClipboard)) - 1;
    directorInspector = 'layer';
    changed();
    refreshLayers();
  });
  historyTools.append(undo, redo, copy, paste);
  stripHeading.append(historyTools);
  const layerPicker = element('select');
  layerPicker.setAttribute('aria-label', '导演场景新图层类型');
  for (const [type, name] of Object.entries(layerTypes)) layerPicker.add(new Option(name, type));
  const addLayer = button('添加图层', () => {
    if (!scene || directorLayerCount(filter) >= 32) return;
    remember();
    const layer = newLayer(layerPicker.value);
    if (layer.type === 'text') layer.text = '场景文字';
    session.selected = scene.layers.push(layer) - 1;
    directorInspector = 'layer';
    changed();
    refreshLayers();
  });
  const layerList = element('div', 'layer-list director-layer-strip');
  layerList.id = 'director-layer-strip';
  layerList.setAttribute('role', 'list');
  layerList.setAttribute('aria-label', '导演场景图层顺序');
  strip.append(stripHeading, row(layerPicker, addLayer), layerList);

  function snapshot() {
    return structuredClone({layers: scene.layers, selected: session.selected, locks: session.locks});
  }

  function remember() {
    session.past.push(snapshot());
    if (session.past.length > 25) session.past.shift();
    session.future.length = 0;
    undo.disabled = false;
    redo.disabled = true;
  }

  function restore(from, to) {
    const saved = from.at(-1);
    if (!saved) return;
    if (directorLayerCount(filter) - scene.layers.length + saved.layers.length > 32) {
      return message('恢复后会超过图层预算，请先减少其他场景的图层。', 'error');
    }
    from.pop();
    to.push(snapshot());
    scene.layers.splice(0, scene.layers.length, ...saved.layers);
    session.selected = saved.selected;
    session.locks = saved.locks;
    changed();
    refreshLayers();
  }

  function moveLayer(from, dest) {
    if (!scene || from < 0 || dest < 0 || from >= scene.layers.length || dest >= scene.layers.length ||
      from === dest || session.locks[from] || session.locks[dest]) return;
    remember();
    session.locks.length = scene.layers.length;
    for (const items of [scene.layers, session.locks]) {
      const [item] = items.splice(from, 1);
      items.splice(dest, 0, item);
    }
    session.selected = dest;
    changed();
    refreshLayers();
  }

  function removeLayer() {
    if (!scene || session.locks[session.selected]) return;
    if (scene.layers.length === 1) return message('场景至少保留一个图层。可隐藏图层或删除整个场景。', 'error');
    if (!confirm('删除选中的场景图层？保存并应用后生效。')) return;
    remember();
    scene.layers.splice(session.selected, 1);
    session.locks.splice(session.selected, 1);
    session.selected = Math.max(0, session.selected - 1);
    changed();
    refreshLayers();
  }

  function refreshLayers() {
    renderLibrary();
    layerList.replaceChildren();
    const selected = scene?.layers[session?.selected];
    undo.disabled = !session?.past.length;
    redo.disabled = !session?.future.length;
    copy.disabled = !selected;
    paste.disabled = !scene || !directorClipboard || directorLayerCount(filter) >= 32;
    addLayer.disabled = !scene || directorLayerCount(filter) >= 32;
    layerPicker.disabled = !scene;
    if (scene) {
      session.selected = Math.max(0, Math.min(session.selected, scene.layers.length - 1));
      scene.layers.forEach((layer, index) => {
        const name = layerTypes[layer.type] || layer.type;
        const choose = button('', () => {
          session.selected = index;
          directorInspector = 'layer';
          refreshLayers();
        });
        choose.append(element('strong', '', name), element('small', '', layer.text || layer.file || '图层 ' + (index + 1)));
        choose.setAttribute('aria-current', String(index === session.selected));
        choose.classList.toggle('inactive', Boolean(layer.disabled));
        choose.title = (session.locks[index] ? '已锁定 · ' : '') + '选择' + name;
        const enabled = toggle('', !layer.disabled, value => {
          remember();
          layer.disabled = !value;
          refreshLayers();
        });
        const checkbox = enabled.querySelector('input');
        checkbox.setAttribute('aria-label', '启用场景第 ' + (index + 1) + ' 层' + name);
        checkbox.disabled = Boolean(session.locks[index]);
        const item = row(choose, enabled);
        item.setAttribute('role', 'listitem');
        if (!session.locks[index] && scene.layers.length > 1) {
          choose.draggable = true;
          choose.addEventListener('dragstart', event => {
            event.dataTransfer.effectAllowed = 'move';
            event.dataTransfer.setData('text/plain', String(index));
          });
          item.addEventListener('dragover', event => event.preventDefault());
          item.addEventListener('drop', event => {
            event.preventDefault();
            const from = event.dataTransfer.getData('text/plain');
            if (/^\d+$/.test(from)) moveLayer(Number(from), index);
          });
        }
        layerList.append(item);
      });
    }
    refreshInspector();
  }

  function refreshInspector() {
    inspectorBody.replaceChildren();
    position.replaceChildren();
    sceneTab.setAttribute('aria-pressed', String(directorInspector === 'scene'));
    layerTab.setAttribute('aria-pressed', String(directorInspector === 'layer'));
    layerTab.disabled = !scene?.layers.length;
    if (!scene) {
      position.append(element('div', 'director-canvas-empty', '从场景库创建一个场景，开始编排图层。'));
      inspectorBody.append(element('h3', '', '可复用的场景'), element('p', 'description', '场景可手动触发、临时切换或叠加。首阶段沿用摄像机画面，视频素材插播尚未接入。'));
      return;
    }
    const layer = scene.layers[session.selected];
    const fields = element('div', 'grid director-property-fields');
    fields.addEventListener('input', remember, true);
    if (layer) layerFields(fields, layer, refreshLayers);
    if (!layer) {
      position.append(element('div', 'director-canvas-empty', '这个场景没有图层。使用下方图层栏添加图层。'));
      if (directorInspector === 'layer') {
        directorInspector = 'scene';
        sceneTab.setAttribute('aria-pressed', 'true');
        layerTab.setAttribute('aria-pressed', 'false');
      }
    } else {
      const stage = layerStage.select(session.selected, fields);
      stage.inert = Boolean(session.locks[session.selected]);
      position.append(stage);
    }
    if (directorInspector === 'layer') {
      const tools = row(element('h3', '', layerTypes[layer.type] || layer.type));
      const locked = Boolean(session.locks[session.selected]);
      const guard = button(locked ? '解锁图层' : '锁定图层', () => {
        session.locks[session.selected] = !locked;
        refreshLayers();
      }, 'quiet');
      guard.title = '锁定仅影响当前编辑会话中的位置与属性';
      const up = button('前移', () => moveLayer(session.selected, session.selected - 1));
      const down = button('后移', () => moveLayer(session.selected, session.selected + 1));
      up.disabled = locked || session.selected === 0 || Boolean(session.locks[session.selected - 1]);
      down.disabled = locked || session.selected === scene.layers.length - 1 || Boolean(session.locks[session.selected + 1]);
      const remove = button('删除图层', removeLayer, 'quiet danger');
      remove.disabled = locked || scene.layers.length < 2;
      inspectorBody.append(tools, row(guard, up, down, remove));
      fields.inert = locked;
      inspectorBody.append(fields);
      return;
    }
    inspectorBody.append(element('h3', '', '场景设置'));
    const settings = element('div', 'grid director-property-fields');
    const id = field(scene, 'id', '场景 ID', {required: true, wide: true});
    const idInput = id.querySelector('input');
    idInput.id = 'director-scene-id';
    idInput.maxLength = 64;
    idInput.pattern = '[A-Za-z0-9._-]+';
    const name = field(scene, 'name', '显示名称', {wide: true, placeholder: '便于值守人员识别的名称'});
    const nameInput = name.querySelector('input');
    nameInput.id = 'director-scene-name';
    nameInput.maxLength = 128;
    idInput.addEventListener('input', () => {
      idInput.setCustomValidity(scenes.some(item => item !== scene && item.id === scene.id) ? '场景 ID 已存在。' : '');
      directorSceneID = scene.id;
      renderLibrary();
    });
    nameInput.addEventListener('input', () => {
      nameInput.setCustomValidity(new TextEncoder().encode(scene.name).length > 128 || /[\u0000-\u001f\u007f-\u009f]/.test(scene.name) ?
        '显示名称最多 128 字节，请使用有效的可见文字。' : '');
      renderLibrary();
    });
    settings.append(name, id,
      field(scene, 'audio', '音频', {initial: 'camera', wide: true, choices: {camera: '沿用摄像机音频', mute: '场景生效时静音'}}),
      numberField(scene, 'priority', '优先级', -1000, 1000),
      numberField(scene, 'cooldown_ms', '冷却（毫秒）', 0, 600000),
      field(scene, 'debounce_ms', '防抖等待（毫秒）', {min: 0, max: 60000, initial: 0, wide: true, hint: '防抖结束后开始计算临时场景或叠加的持续时间。'}));
    const alertTriggers = element('section', 'director-alert-triggers wide');
    alertTriggers.append(element('h4', '', '自动条件触发'), element('p', 'description', '网关采样到已选告警时自动启用 fault 模式，告警清除后撤销该自动激活。每个运行告警按当前状态匹配，不重复增加媒体分支。'));
    for (const [reason, label] of Object.entries(directorAlertReasons)) {
      alertTriggers.append(toggle(label, (scene.trigger_alerts || []).includes(reason), enabled => {
        const selected = new Set(scene.trigger_alerts || []);
        if (enabled) selected.add(reason);
        else selected.delete(reason);
        scene.trigger_alerts = [...selected];
        changed();
        renderLibrary();
      }));
    }
    settings.append(alertTriggers);
    settings.addEventListener('input', renderLibrary);
    const duplicate = button('复制场景', () => newDirectorScene(filter, scene));
    duplicate.disabled = scenes.length >= 16 || directorLayerCount(filter) + scene.layers.length > 32;
    const remove = button('删除场景', () => {
      if (!confirm('删除场景「' + (scene.name || scene.id) + '」？保存并应用后生效。')) return;
      scenes.splice(scenes.indexOf(scene), 1);
      directorSceneID = '';
      changed();
      render();
    }, 'quiet danger');
    inspectorBody.append(settings, element('p', 'description', '主场景按优先级选择，同优先级取最近一次激活。叠加场景按确定顺序追加。'), row(duplicate, remove));
  }

  workspace.addEventListener('keydown', event => {
    if (!scene || event.target.closest('input, textarea, select, [contenteditable=true]')) return;
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === 'z') {
      event.preventDefault();
      restore(event.shiftKey ? session.future : session.past, event.shiftKey ? session.past : session.future);
    }
  }, {signal});
  refreshLayers();

  const runtime = element('section', 'panel director-runtime');
  runtime.id = 'director-runtime';
  const runtimeHeading = row(element('h2', '', '运行调度'));
  const runtimeStatus = element('span', 'badge waiting', '正在读取');
  runtimeStatus.id = 'director-status';
  runtimeStatus.setAttribute('aria-live', 'polite');
  const refresh = button('刷新状态', refreshRuntime, 'quiet');
  runtimeHeading.append(row(runtimeStatus, refresh));
  const runtimeSummary = element('div', 'director-runtime-summary');
  const command = element('div', 'director-command');
  const modePicker = element('div', 'director-modes');
  modePicker.id = 'director-mode';
  modePicker.setAttribute('aria-label', '场景触发方式');
  const modeButtons = [];
  for (const [mode, description] of Object.entries(directorModes)) {
    const choose = button('', () => {
      directorMode = mode;
      refreshControls();
    }, 'director-mode');
    choose.append(element('strong', '', description.title), element('small', '', description.detail));
    modeButtons.push([mode, choose]);
    modePicker.append(choose);
  }
  const durationLabel = element('label', 'director-duration');
  const duration = element('input');
  duration.id = 'director-ttl';
  duration.type = 'number';
  duration.min = 1;
  duration.max = 3600;
  duration.step = 1;
  duration.required = true;
  duration.value = directorTTL;
  duration.oninput = () => {
    if (duration.validity.valid) {
      directorTTL = duration.valueAsNumber;
      renderRuntime();
    }
  };
  durationLabel.append(element('span', '', '持续 / 续期时间（秒）'), duration);
  const trigger = button('启动此场景', () => {
    if (directorMode !== 'set' && !duration.reportValidity()) return;
    const command = {action: 'trigger', scene: scene.id, mode: directorMode,
      ...(directorMode === 'set' ? {} : {ttl_seconds: directorTTL})};
    sendCommand({...command, id: directorActivationID(command)});
  }, 'primary');
  trigger.id = 'director-trigger';
  const commandHint = element('p', 'description director-command-hint');
  commandHint.id = 'director-command-hint';
  trigger.setAttribute('aria-describedby', commandHint.id);
  const feedback = element('p', 'director-feedback');
  feedback.id = 'director-feedback';
  feedback.setAttribute('role', 'status');
  feedback.hidden = true;
  const active = element('div', 'director-active-list');
  const events = element('details', 'director-events');
  const runtimeInfo = element('div', 'director-runtime-info');
  command.append(modePicker, row(durationLabel, trigger), commandHint, feedback);
  runtimeInfo.append(runtimeSummary, active, events);
  runtime.append(runtimeHeading, runtimeInfo, command);
  page.append(runtime);

  const assignments = element('details', 'panel director-assignments');
  assignments.id = 'director-assignments';
  const assignmentTitle = element('summary');
  const assignedCount = () => outputs.filter(output => output.filter === filter.id).length;
  function updateAssignmentTitle() {
    assignmentTitle.textContent = '目标分配 · 当前模板 ' + assignedCount() + ' / ' + outputs.length + ' 路';
  }
  updateAssignmentTitle();
  assignments.append(assignmentTitle, element('p', 'description', source ? '将需要使用场景的输出分配到当前模板，再保存并应用。编码按来源和模板共享。' : '添加视频源与输出后可分配处理模板。'));
  const assignmentFields = element('div', 'grid');
  source?.targets.forEach((output, index) => assignmentFields.append(filterField(output, 'GB28181 · ' + (output.id || index + 1))));
  source?.rtsp_outputs.forEach((output, index) => assignmentFields.append(filterField(output, 'RTSP · ' + (output.path || '主动发布 ' + (index + 1)))));
  source?.srt_outputs.forEach((output, index) => assignmentFields.append(filterField(output, 'SRT · ' + (index + 1))));
  source?.whip_outputs.forEach((output, index) => assignmentFields.append(filterField(output, 'WHIP · ' + (index + 1))));
  assignmentFields.addEventListener('input', updateAssignmentTitle);
  assignments.append(assignmentFields);
  page.append(assignments);

  function refreshControls() {
    draft.textContent = directorDraftState();
    draft.classList.toggle('pending', dirty || savedPendingApply || savedNeedsRestart);
    modeButtons.forEach(([mode, control]) => control.setAttribute('aria-pressed', String(mode === directorMode)));
    trigger.disabled = !scene || !stream || directorRuntimeBlocked();
    trigger.textContent = directorSending ? '正在调度…' : directorMode === 'set' ? '设为常驻场景' :
      directorMode === 'overlay' ? '限时叠加此场景' : directorMode === 'fault' ? '启动告警场景' : '临时应用此场景';
    if (dirty) commandHint.textContent = '保存并应用草稿后，可调度这一版场景。';
    else if (savedNeedsRestart) commandHint.textContent = '配置已保存，重启网关后可调度。';
    else if (savedPendingApply) commandHint.textContent = '配置已保存，应用后可调度。';
    else if (!running) commandHint.textContent = '运行网关后可触发场景。';
    else if (!source) commandHint.textContent = '先选择视频源。';
    else if (!scene) commandHint.textContent = '创建一个场景并保存应用。';
    else if (!assignedOutputCount) commandHint.textContent = '将至少一个输出分配到当前模板并保存应用后可调度。';
    else commandHint.textContent = '调度「' + (scene.name || scene.id) + '」 · 优先级 ' + (scene.priority || 0) +
      (directorMode === 'set' ? ' · 持续至下次常驻切换' : ' · 到期自动恢复') + '。';
    active.querySelectorAll('button').forEach(control => { control.disabled = directorRuntimeBlocked(); });
  }
  directorRefreshControls = refreshControls;

  function renderRuntime() {
    runtimeSummary.replaceChildren();
    active.replaceChildren();
    events.replaceChildren();
    const current = directorRuntime;
    const states = {running: '运行中', waiting_keyframe: '等待关键帧', idle: '输出空闲', pending: '等待调度'};
    runtimeStatus.textContent = current ? states[current.state] || '已读取' : !running ? '网关未运行' :
      assignedOutputCount ? '等待状态' : '未分配输出';
    runtimeStatus.className = 'badge ' + (current?.state === 'running' ? 'ok' : 'waiting');
    const currentScene = element('div');
    currentScene.append(element('small', '', '当前主场景'), element('strong', '', current ? directorSceneName(filter, current.scene) : '等待运行状态'));
    const restore = element('div');
    restore.append(element('small', '', '临时场景结束后恢复'), element('strong', '', current ? directorSceneName(filter, current.restore_scene) : '—'));
    const change = element('div');
    change.append(element('small', '', '下次状态变化'));
    change.append(current?.next_change ? directorCountdown(current.next_change, true) : element('strong', '', '等待触发'));
    runtimeSummary.append(currentScene, restore, change);
    const entries = current?.active || [];
    const pending = current?.pending || [];
    if (entries.length || pending.length) active.append(element('h3', '', '激活与等待队列'));
    for (const entry of [...entries, ...pending]) {
      const item = element('div', 'director-active');
      const info = element('div');
      const mode = directorModes[entry.mode]?.title || entry.mode || '场景';
      info.append(element('strong', '', directorSceneName(filter, entry.scene)), element('small', '', mode + ' · 优先级 ' + (entry.priority || 0)));
      const timing = element('div', 'director-active-timing');
      if (entry.ready_at) timing.append(directorCountdown(entry.ready_at, true));
      else if (entry.expires_at) timing.append(directorCountdown(entry.expires_at));
      else timing.append(element('span', '', '持续生效'));
      if (entry.activated_at) timing.append(element('small', '', '激活于 ' + directorTime(entry.activated_at)));
      const controls = row();
      if (entry.expires_at) {
        controls.append(button('续期 ' + directorTTL + ' 秒', () => {
          if (duration.reportValidity()) sendCommand({action: 'renew', id: entry.id, ttl_seconds: directorTTL});
        }));
      }
      controls.append(button('取消激活', () => sendCommand({action: 'cancel', id: entry.id}), 'quiet danger'));
      item.append(info, timing, controls);
      active.append(item);
    }
    const history = (current?.events || []).slice(-20).reverse();
    events.append(element('summary', '', '调度事件 · ' + history.length));
    const list = element('ol');
    const actions = {trigger: '触发', cancel: '取消', renew: '续期', expire: '到期恢复', advance: '状态切换', activate: '激活', clear: '清理'};
    for (const event of history) {
      const item = element('li');
      item.append(element('time', '', directorTime(event.time)), element('strong', '', actions[event.action] || event.action),
        element('span', '', directorSceneName(filter, event.scene)), element('small', '', event.result || ''));
      list.append(item);
    }
    if (!history.length) list.append(element('li', '', '调度事件将在这里显示。'));
    events.append(list);
    refreshControls();
    updateDirectorCountdowns();
  }

  let reading = false;
  let commandGeneration = 0;
  async function refreshRuntime() {
    if (reading || directorSending || signal.aborted || !stream) return;
    reading = true;
    const generation = commandGeneration;
    refresh.disabled = true;
    try {
      const result = await request('director', signal, {source: source.id, filter: filter.id, action: 'status'});
      if (signal.aborted || generation !== commandGeneration) return;
      if (JSON.stringify(directorRuntime) !== JSON.stringify(result.current)) {
        directorRuntime = result.current;
        renderRuntime();
      }
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      runtimeStatus.textContent = '状态不可用';
      runtimeStatus.className = 'badge failed';
      feedback.textContent = error.message;
      feedback.className = 'director-feedback danger';
      feedback.hidden = false;
    } finally {
      reading = false;
      refresh.disabled = false;
    }
  }

  async function sendCommand(command) {
    if (directorRuntimeBlocked() || !stream) return;
    commandGeneration++;
    directorSending = true;
    refreshControls();
    feedback.hidden = false;
    feedback.className = 'director-feedback';
    feedback.textContent = '正在提交调度…';
    try {
      const result = await request('director', signal, {source: source.id, filter: filter.id, ...command});
      if (signal.aborted) return;
      if (command.action === 'trigger' && command.id === directorRetryID) {
        directorRetryFingerprint = '';
        directorRetryID = '';
      }
      directorRuntime = result.current;
      renderRuntime();
      feedback.textContent = command.action === 'cancel' ? '已取消激活，调度状态已更新。' :
        command.action === 'renew' ? '已延长场景持续时间。' : result.current?.state === 'waiting_keyframe' ?
          '场景已提交，等待可解码的关键帧。' : '场景已提交，可在实时输出中查看画面。';
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.className = 'director-feedback danger';
      feedback.textContent = error.message;
    } finally {
      if (!signal.aborted) {
        directorSending = false;
        refreshControls();
      }
    }
  }

  renderRuntime();
  refreshRuntime();
  let ticks = 0;
  const timer = setInterval(() => {
    if (document.hidden) return;
    updateDirectorCountdowns();
    ticks++;
    if (ticks % 3 === 0) refreshRuntime();
  }, 1000);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refreshRuntime();
  }, {signal});
  signal.addEventListener('abort', () => clearInterval(timer), {once: true});
}
