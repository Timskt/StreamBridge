'use strict';

let liveConsole;
const liveConsoleSettings = {speed: 60, deadZone: 12, reverseX: false, reverseY: false, guides: 'none', hud: true};
const liveHome = () => ({x: .5, y: .5, zoom: 1});

function closeLiveConsole() {
  liveConsole?.abort();
  liveConsole = undefined;
  if (preview?.screen === 'live-console') stopPreview();
}

function liveConsoleChoices(sources) {
  return sources.filter(source => source.id && !source.disabled).map(source => {
    const streams = [new Option(source.id + ' · 输入画面', source.id)];
    const enabled = digitalViewOutputs(source).filter(output => !output.target.disabled);
    const filters = new Set(enabled.filter(output => !output.virtual).map(output => output.filterID).filter(Boolean));
    for (const id of filters) streams.push(new Option('滤镜 · ' + id, source.id + '/' + id));
    for (const channel of source.virtual_channels || []) {
      if (channel.id && !channel.disabled) streams.push(new Option('虚拟通道 · ' + (channel.name || channel.id), source.id + '#' + channel.id));
    }
    return {id: source.id, label: source.id, streams};
  });
}

function renderLiveConsole() {
  const controller = new AbortController();
  liveConsole = controller;
  const {signal} = controller;
  const root = element('section', 'live-console');
  root.setAttribute('aria-label', '实时画面与操作');
  const title = element('div', 'live-console-title');
  const controlMode = element('small', '', '数字视角 · 仅作用于当前浏览器');
  title.append(element('h1', '', '实时控制台'), controlMode);
  page.append(title, root);

  const top = element('div', 'live-console-top');
  const selection = element('div', 'live-console-select');
  const actions = element('div', 'live-console-actions');
  function selector(id, name) {
    const box = element('div');
    const label = element('label', '', name);
    const node = element('select');
    label.htmlFor = node.id = id;
    box.append(label, node);
    selection.append(box);
    return node;
  }
  const sourceSelect = selector('live-source', '视频源');
  const viewSelect = selector('live-view', '预览画面');
  const stateLabel = element('span', 'live-console-state', '预览已停止');
  stateLabel.setAttribute('role', 'status');
  const play = button('开始预览', () => previewing ? stopVideo() : playVideo(), 'primary');
  const full = button('全屏', fullScreen);
  actions.append(stateLabel, play, full);
  top.append(selection, actions);

  const stage = element('div', 'live-console-stage');
  const viewport = element('div', 'live-viewport');
  viewport.id = 'live-viewport';
  viewport.tabIndex = 0;
  viewport.setAttribute('role', 'region');
  viewport.setAttribute('aria-label', '实时画面，使用方向键或 WASD 平移');
  const playerPicture = element('div', 'live-picture');
  const lockup = element('div', 'live-empty');
  lockup.append(element('span', 'cam-icon'), element('strong', '', '预览已停止'), element('small', '', '选择画面后开始预览'));
  const guidelines = element('div', 'live-guides');
  guidelines.setAttribute('aria-hidden', 'true');
  guidelines.hidden = true;
  const regionBox = element('div', 'live-region');
  regionBox.hidden = true;
  const hud = element('div', 'live-hud');
  const videoSpec = element('span');
  const videoSpeed = element('span');
  const cameraDetail = element('span');
  const zoomLabel = element('span', '', '1.00×');
  hud.append(videoSpec, videoSpeed, cameraDetail, zoomLabel);
  viewport.append(playerPicture, lockup, guidelines, regionBox);
  stage.append(viewport, hud);

  const deck = element('div', 'live-control-deck');
  const stickGroup = element('div', 'live-stick-group');
  const stick = element('div', 'live-stick');
  stick.tabIndex = 0;
  stick.setAttribute('role', 'group');
  stick.setAttribute('aria-label', '方向摇杆，拖动或按方向键');
  const hat = element('span', 'live-stick-hat');
  stick.append(hat);
  const speed = slider('移动速度', 10, 100, 1, liveConsoleSettings.speed, '%');
  speed.input.oninput = () => { liveConsoleSettings.speed = speed.read(); speed.update(); };
  stickGroup.append(stick, speed.node);
  const zoom = slider('数字变焦', 1, 8, .01, 1, '×');
  zoom.node.classList.add('live-digital-zoom');
  zoom.input.oninput = () => camera.zoom(zoom.read());
  const navigatorPanel = element('figure', 'live-nav-view');
  const mapView = element('div', 'live-map-view');
  const map = element('canvas', 'live-map');
  const mapOutline = element('span', 'live-map-outline');
  map.width = 160;
  map.height = 90;
  map.tabIndex = 0;
  map.setAttribute('aria-label', '当前画面全景导航，拖动定位，按住 Shift 拖动缩放');
  mapOutline.setAttribute('aria-hidden', 'true');
  mapView.append(map, mapOutline);
  navigatorPanel.append(mapView, element('figcaption', '', '全景导航'));
  deck.append(stickGroup, zoom.node, navigatorPanel);

  const foot = element('div', 'live-console-foot');
  const tools = element('div', 'live-console-tools');
  const status = element('p', 'live-console-note');
  status.setAttribute('role', 'status');
  const reset = button('复位', () => camera.reset());
  const selectBox = button('框选区域', () => {
    if (viewport.dataset.mode === 'region') clearRegion();
    else {
      tracking.end('已切回手动控制。', false);
      localMotion.stopPlayback('已切回手动控制。');
      viewport.dataset.mode = 'region';
      selectBox.setAttribute('aria-pressed', 'true');
      viewport.focus({preventScroll: true});
      say('在画面内拖动以框选区域。');
    }
  });
  selectBox.setAttribute('aria-pressed', 'false');
  const snapshot = button('截图', () => capture());
  const recordingID = () => viewSelect.value.includes('#') ? viewSelect.value : sourceSelect.value;
  const record = button('事件录像', () => triggerEventRecording(recordingID()));
  const output = button('输出预置与巡航', () => {
    const selected = config.sources.findIndex(source => source.id === sourceSelect.value);
    if (selected < 0) return;
    const virtualID = viewSelect.value.split('#')[1];
    const filterID = viewSelect.value.split('/')[1];
    const target = digitalViewOutputs(config.sources[selected]).find(item => !item.target.disabled &&
      (virtualID ? item.key === 'virtual:' + virtualID : filterID ? item.filterID === filterID : !item.virtual));
    digitalViewSelection = {source: sourceSelect.value, key: target?.key};
    navigate('digital-view', selected);
  });
  output.hidden = readOnlyMode || !filterEnabled;
  const localPresets = element('div', 'live-console-presets');
  localPresets.setAttribute('aria-label', '当前预览的本地预置位');
  const createPreset = button('保存预览预置位', () => addPreset());
  const zoomRegion = button('放大所选区域', () => applyRegion());
  const mapOptions = buildOptions();
  tools.append(reset, selectBox, snapshot, record, createPreset, output);
  const previewDetails = element('details');
  previewDetails.append(element('summary', '', '预览质量与诊断'));
  const qualitySlot = element('div', 'live-preview-quality');
  const infoSlot = element('div');
  previewDetails.append(qualitySlot, infoSlot);
  const previewHost = element('div', 'live-preview-host');
  previewHost.append(previewPanel());
  foot.append(tools, localPresets, mapOptions, previewDetails, status, previewHost);
  root.append(top, stage, deck, foot);

  let streams = [];
  let runningStatus, timer, statusPending;
  let previewing = false, canvas, capturePending = false;
  let view = liveHome(), pictureWidth = 0, pictureHeight = 0;
  let lastFrame = 0, lastMapDraw = 0;
  let region;
  let presets = [];
  let thumbnailPending = false, previewToken = 0;
  const camera = {
    ready: () => Boolean(previewing && lastFrame && canvas && !canvas.hidden),
    fresh: () => camera.ready() && performance.now() - lastFrame < 2000,
    local: () => camera.ready() && !physical.active(),
    value: () => view,
    centerAt: point => setView({...view, ...point}),
    center: point => setView({...view, x: view.x + (point.x - .5) / view.zoom, y: view.y + (point.y - .5) / view.zoom}),
    pan: (dx, dy) => setView({...view, x: view.x + dx / view.zoom, y: view.y + dy / view.zoom}),
    zoom: (value, anchor = {x: .5, y: .5}) => {
      const next = liveClamp(value, 1, 8);
      const delta = 1 / view.zoom - 1 / next;
      setView({zoom: next, x: view.x + (anchor.x - .5) * delta, y: view.y + (anchor.y - .5) * delta});
    },
    reset: () => { clearRegion(); setView(liveHome()); }
  };
  const localMotion = liveMotionControls({signal, available: () => camera.local(), fresh: () => camera.fresh(),
    getView: () => view, setView: next => setView(next, true), presets: () => presets});
  foot.insertBefore(localMotion.node, mapOptions);
  const tracking = liveTrackingControls({signal, stream: () => viewSelect.value,
    fresh: () => camera.local() && camera.fresh(), setView: next => setView(next, true), getView: () => view, cruise: localMotion.track});
  viewport.append(tracking.overlay);
  foot.insertBefore(tracking.node, mapOptions);

  const physical = livePhysicalControl({signal, source: () => sourceSelect.value,
    allowed: () => !readOnlyMode && onvifEnabled && viewSelect.value === sourceSelect.value && !dirty && !savedPendingApply &&
      !savedNeedsRestart && config?.sources.some(source => source.id === sourceSelect.value && source.onvif?.web_control),
    fresh: () => camera.fresh(),
    halt: () => gestures.gamepad(false), changed() {
      setGamepad(false);
      tracking.reset();
      localMotion.finishRecord();
      localMotion.stopPlayback('物理控制已接管，数字运镜已停止。');
      camera.reset();
      enableControls();
    }, say});
  deck.insertBefore(physical.controls, navigatorPanel);
  foot.prepend(physical.node);
  const gestures = liveGestureControls({signal, root, viewport, stick, hat, map, camera, full: fullScreen,
    shot: () => capture(), applyPreset, stop: physical.stopContinuous, brake: () => {
      tracking.end('已手动停止跟踪。', false);
      localMotion.stopPlayback('已停止。');
      physical.stop();
    }, motion: (x, y, amount, elapsed) => {
      if (physical.active()) return physical.move(x, y, amount);
      if (!camera.local()) return;
      if (x || y) camera.pan(x * elapsed / 1250, y * elapsed / 1250);
      if (amount) camera.zoom(view.zoom * Math.exp(amount * elapsed / 600));
    }, settings: {speed: () => liveConsoleSettings.speed / 100, reverseX: () => liveConsoleSettings.reverseX,
      reverseY: () => liveConsoleSettings.reverseY, deadZone: () => liveConsoleSettings.deadZone / 100,
      onGamepadEnd: () => setGamepad(false)}, position, selectRegion});

  const regionTools = objectMenu(viewport, '框选区域', () => {
    const selected = camera.local() && camera.fresh() && region;
    const items = [
      {label: '放大所选区域', disabled: !selected, run: applyRegion},
      {label: '保存为预览预置位', disabled: !selected || presets.length >= 9, run: () => addPreset(regionView())},
      {label: '截取所选区域', disabled: !selected, run: () => capture(region)}
    ];
    if (!readOnlyMode && filterEnabled) {
      const geo = rawGeometry();
      items.push({label: '创建虚拟通道草稿', disabled: !canCreateChannel(geo), run: draftChannel},
        {label: '创建画中画草稿', disabled: !geo, run: draftComposite},
        {label: '创建遮罩模板草稿', disabled: !geo, run: draftMask});
    }
    return items;
  }, {localOnly: true});
  regionTools.setAttribute('aria-label', '框选区域，更多操作');
  regionTools.title = '框选后打开区域操作菜单 (Shift+F10)';
  tools.insertBefore(zoomRegion, snapshot);
  tools.insertBefore(regionTools, snapshot);

  function slider(name, low, high, step, initial, suffix) {
    const node = element('label', 'live-slider');
    const line = element('span');
    const value = element('span', 'live-range-value');
    const input = element('input');
    input.type = 'range';
    input.min = low;
    input.max = high;
    input.step = step;
    input.value = initial;
    input.setAttribute('aria-label', name);
    function update() { value.textContent = (step < 1 ? Number(input.value).toFixed(2) : input.value) + suffix; }
    update();
    line.append(document.createTextNode(name), value);
    node.append(line, input);
    return {node, input, update, read: () => input.valueAsNumber};
  }

  function buildOptions() {
    const detail = element('details');
    detail.append(element('summary', '', '操作设置与快捷键'));
    const settingsRow = element('div', 'live-console-tools');
    const dead = slider('摇杆死区', 0, 40, 1, liveConsoleSettings.deadZone, '%');
    dead.input.oninput = () => { liveConsoleSettings.deadZone = dead.read(); dead.update(); };
    const guides = element('select');
    guides.setAttribute('aria-label', '画面辅助线');
    guides.append(new Option('无辅助线', 'none'), new Option('准星', 'cross'), new Option('准星与网格', 'grid'));
    guides.value = liveConsoleSettings.guides;
    guides.onchange = () => { liveConsoleSettings.guides = guides.value; fitPicture(); };
    const game = button('启用手柄', () => {
      const enabled = game.getAttribute('aria-pressed') !== 'true';
      if (enabled && !camera.local()) return say('开始预览后可启用数字手柄。');
      const active = gestures.gamepad(enabled);
      setGamepad(active);
      if (enabled && !active) say('未检测到手柄。连接后按任意手柄按键，再启用。');
      else if (active) { viewport.focus({preventScroll: true}); say('手柄已启用。左摇杆平移，右摇杆纵向变焦。'); }
    });
    game.id = 'live-gamepad';
    game.setAttribute('aria-pressed', 'false');
    settingsRow.append(dead.node, guides,
      toggle('反转水平', liveConsoleSettings.reverseX, enabled => { liveConsoleSettings.reverseX = enabled; }, false),
      toggle('反转垂直', liveConsoleSettings.reverseY, enabled => { liveConsoleSettings.reverseY = enabled; }, false),
      toggle('显示画面信息', liveConsoleSettings.hud, enabled => { liveConsoleSettings.hud = enabled; hud.hidden = !enabled; }, false), game);
    hud.hidden = !liveConsoleSettings.hud;
    detail.append(settingsRow, element('p', 'live-console-note', '聚焦画面后可用 WASD 或方向键、Q／E 变焦、Shift 精调、空格停止、Home 复位、1–9 预置、F 全屏、P 截图。'));
    return detail;
  }

  function setGamepad(enabled) {
    const node = root.querySelector('#live-gamepad');
    node.setAttribute('aria-pressed', String(enabled));
    node.textContent = enabled ? '停用手柄' : '启用手柄';
  }

  function say(text) { status.textContent = text; }

  function state(value, label) {
    if (stateLabel.dataset.state !== value) {
      stateLabel.dataset.state = value;
      stateLabel.textContent = label;
    }
  }

  function fullScreen() {
    if (document.fullscreenElement === root) return document.exitFullscreen?.().catch(() => say('无法退出全屏。'));
    if (!root.requestFullscreen) return say('当前浏览器未提供全屏模式。');
    return root.requestFullscreen().catch(() => say('浏览器未允许全屏，请重试。'));
  }

  document.addEventListener('fullscreenchange', () => {
    full.textContent = document.fullscreenElement === root ? '退出全屏' : '全屏';
    viewport.focus({preventScroll: true});
  }, {signal});

  function fitPicture() {
    if (!canvas || !pictureWidth || !pictureHeight) return;
    const ratio = Math.min(viewport.clientWidth / pictureWidth, viewport.clientHeight / pictureHeight);
    playerPicture.style.width = Math.floor(pictureWidth * ratio) + 'px';
    playerPicture.style.height = Math.floor(pictureHeight * ratio) + 'px';
    playerPicture.style.left = (viewport.clientWidth - Math.floor(pictureWidth * ratio)) / 2 + 'px';
    playerPicture.style.top = (viewport.clientHeight - Math.floor(pictureHeight * ratio)) / 2 + 'px';
    Object.assign(tracking.overlay.style, {width: playerPicture.style.width, height: playerPicture.style.height,
      left: playerPicture.style.left, top: playerPicture.style.top});
    guidelines.hidden = !lastFrame || liveConsoleSettings.guides === 'none';
    guidelines.dataset.grid = String(liveConsoleSettings.guides === 'grid');
    drawRegion();
  }
  const resize = new ResizeObserver(fitPicture);
  resize.observe(viewport);

  function position(event, clamp = false) {
    const r = playerPicture.getBoundingClientRect();
    if (!r.width || !r.height) return null;
    const x = (event.clientX - r.left) / r.width, y = (event.clientY - r.top) / r.height;
    if (!clamp && (x < 0 || y < 0 || x > 1 || y > 1)) return null;
    return {x: liveClamp(x), y: liveClamp(y)};
  }

  function setView(next, automatic = false) {
    const zoom = liveClamp(next.zoom, 1, 8);
    const half = .5 / zoom;
    const previous = view;
    view = {zoom, x: liveClamp(next.x, half, 1 - half), y: liveClamp(next.y, half, 1 - half)};
    if (!automatic) {
      tracking.end('已切回手动控制。', false);
      localMotion.stopPlayback('已切回手动控制。');
    }
    if (view.x === previous.x && view.y === previous.y && view.zoom === previous.zoom) return;
    if (!automatic) localMotion.capture(previous, view);
    renderView();
  }

  function renderView() {
    const {x, y, zoom: amount} = view;
    if (canvas) canvas.style.transform = 'translate(' + ((.5 - x * amount) * 100) + '%,' + ((.5 - y * amount) * 100) + '%) scale(' + amount + ')';
    zoom.input.value = amount;
    zoom.update();
    zoomLabel.textContent = amount.toFixed(2) + '×';
    updateMapOutline();
    drawRegion();
    tracking.layout();
  }

  function drawMap() {
    const context = map.getContext('2d', {alpha: false});
    if (camera.ready()) context.drawImage(canvas, 0, 0, map.width, map.height);
    else {
      context.fillStyle = '#0b151a';
      context.fillRect(0, 0, map.width, map.height);
    }
    updateMapOutline();
  }

  function updateMapOutline() {
    mapOutline.hidden = !camera.local();
    const size = 100 / view.zoom;
    mapOutline.style.width = mapOutline.style.height = size + '%';
    mapOutline.style.left = (view.x * 100 - size / 2) + '%';
    mapOutline.style.top = (view.y * 100 - size / 2) + '%';
  }

  function clearRegion() {
    region = undefined;
    regionBox.hidden = true;
    viewport.dataset.mode = 'pan';
    selectBox.setAttribute('aria-pressed', 'false');
    zoomRegion.hidden = regionTools.hidden = true;
  }

  function selectRegion(points, finish) {
    if (!points) { clearRegion(); return; }
    const convert = point => ({x: view.x + (point.x - .5) / view.zoom, y: view.y + (point.y - .5) / view.zoom});
    const a = convert(points.start), b = convert(points.end);
    region = {x: Math.min(a.x, b.x), y: Math.min(a.y, b.y), width: Math.abs(a.x - b.x), height: Math.abs(a.y - b.y)};
    if (finish && Math.min(region.width, region.height) * view.zoom < .025) return clearRegion();
    drawRegion();
    if (finish) {
      viewport.dataset.mode = 'pan';
      selectBox.setAttribute('aria-pressed', 'false');
      zoomRegion.hidden = regionTools.hidden = false;
      say(rawGeometry() ? '已框选区域。更多操作可创建虚拟通道、画中画或遮罩草稿。' : '已框选区域，可放大、截图或保存本地预置位。');
    }
  }

  function drawRegion() {
    if (!region || !lastFrame) { regionBox.hidden = true; return; }
    const parent = viewport.getBoundingClientRect(), rect = playerPicture.getBoundingClientRect();
    const x = (region.x - view.x) * view.zoom + .5, y = (region.y - view.y) * view.zoom + .5;
    const x1 = liveClamp(x), y1 = liveClamp(y);
    const width = liveClamp(x + region.width * view.zoom) - x1;
    const height = liveClamp(y + region.height * view.zoom) - y1;
    regionBox.hidden = width <= 0 || height <= 0;
    regionBox.style.left = rect.left - parent.left + x1 * rect.width + 'px';
    regionBox.style.top = rect.top - parent.top + y1 * rect.height + 'px';
    regionBox.style.width = width * rect.width + 'px';
    regionBox.style.height = height * rect.height + 'px';
  }

  function regionView() {
    if (!region) return view;
    return {x: region.x + region.width / 2, y: region.y + region.height / 2, zoom: liveClamp(1 / Math.max(region.width, region.height), 1, 8)};
  }

  function applyRegion() {
    if (!region) return;
    const next = regionView();
    clearRegion();
    setView(next);
  }

  // Screenshot data always comes from the same authorized, already rendered
  // stream. Avoid requesting the source or retaining screenshots in storage.
  function encodeCrop(rect, maxEdge, callback) {
    if (!camera.ready()) return callback(null);
    const crop = element('canvas');
    const width = rect.width * canvas.width;
    const height = rect.height * canvas.height;
    const scale = Math.min(1, maxEdge / Math.max(width, height));
    crop.width = Math.max(1, Math.round(width * scale));
    crop.height = Math.max(1, Math.round(height * scale));
    crop.getContext('2d', {alpha: false}).drawImage(canvas, rect.x * canvas.width, rect.y * canvas.height,
      width, height, 0, 0, crop.width, crop.height);
    const token = previewToken;
    crop.toBlob(blob => {
      crop.width = 0;
      if (!signal.aborted && token === previewToken) callback(blob);
    }, 'image/jpeg', maxEdge > 200 ? .92 : .76);
  }

  function cropFor(position) {
    const extent = 1 / position.zoom;
    return {x: liveClamp(position.x - extent / 2, 0, 1 - extent), y: liveClamp(position.y - extent / 2, 0, 1 - extent), width: extent, height: extent};
  }

  function capture(rect = cropFor(view)) {
    if (!camera.fresh() || capturePending) return;
    capturePending = snapshot.disabled = true;
    encodeCrop(rect, 1920, blob => {
      capturePending = false;
      if (blob) download(blob, 'streambridge-preview.jpg');
      say(blob ? '已生成当前画面截图。' : '无法生成当前画面截图。');
      enableControls();
    });
  }

  async function addPreset(target = view) {
    if (presets.length >= 9 || thumbnailPending || !camera.local()) return;
    const token = previewToken;
    target = {...target};
    const name = await requestText('保存本地预置位', '预置位仅保留在本次预览中。', '名称', '视角 ' + (presets.length + 1), value =>
      value.trim().length >= 1 && value.trim().length <= 36 ? '' : '请输入 1–36 个字符。');
    if (!name || token !== previewToken || signal.aborted || !camera.local()) return;
    thumbnailPending = true;
    createPreset.disabled = true;
    encodeCrop(cropFor(target), 160, blob => {
      thumbnailPending = false;
      if (blob) {
        presets.push({name: name.trim(), view: target, thumbnail: URL.createObjectURL(blob)});
        renderPresets();
      } else say('无法生成预置位缩略图。');
      enableControls();
    });
  }

  function renderPresets() {
    localPresets.replaceChildren();
    presets.forEach((preset, i) => {
      const node = button('', () => applyPreset(i));
      const thumbnail = element('img');
      thumbnail.alt = '';
      thumbnail.src = preset.thumbnail;
      node.append(thumbnail, element('span', '', preset.name), element('small', '', (i + 1) + ' · ' + Math.min(8, preset.view.zoom).toFixed(2) + '×'));
      localPresets.append(node);
    });
    localMotion.refreshPresets();
  }

  function releasePresets() {
    for (const preset of presets) URL.revokeObjectURL(preset.thumbnail);
    presets = [];
    thumbnailPending = false;
    localPresets.replaceChildren();
    localMotion.reset();
  }

  function applyPreset(index) {
    if (!presets[index] || !camera.local()) return false;
    clearRegion();
    setView(presets[index].view);
    say('已调用「' + presets[index].name + '」。');
    return true;
  }

  function rawGeometry() {
    if (!region || !camera.local() || !camera.fresh() || viewSelect.value !== sourceSelect.value || readOnlyMode || !filterEnabled || !digitalViewConfigApplied()) return null;
    const input = runningStatus?.sources?.find(source => source.id === sourceSelect.value);
    const source = config.sources.find(source => source.id === sourceSelect.value);
    if (!input?.width || !input?.height || input.width > 8192 || input.height > 8192 || !source || source.disabled || source.composite) return null;
    // MJPEG is downscaled with an even height. A mismatched aspect ratio can
    // indicate that status still describes the previous camera geometry.
    if (Math.abs(pictureHeight - pictureWidth * input.height / input.width) > 1.01) return null;
    if (digitalViewOutputs(source).some(out => hasPrivacyMask(config.filters.find(filter => filter.id === out.target.filter)) || protectedTemplates.has(out.target.filter))) return null;
    // Enclose the entire selection, including its right and bottom edges.
    const x = 2 * Math.floor(liveClamp(region.x) * input.width / 2);
    const y = 2 * Math.floor(liveClamp(region.y) * input.height / 2);
    const endX = Math.min(input.width, 2 * Math.ceil(liveClamp(region.x + region.width) * input.width / 2));
    const endY = Math.min(input.height, 2 * Math.ceil(liveClamp(region.y + region.height) * input.height / 2));
    if (endX < x + 2 || endY < y + 2) return null;
    return {source, x, y, width: endX - x, height: endY - y};
  }

  function canCreateChannel(geo) {
    return geo && geo.width >= 16 && geo.height >= 16 && !(geo.width % 2 || geo.height % 2) && (geo.source.virtual_channels?.length || 0) < 16;
  }

  function draftChannel() {
    const geo = rawGeometry();
    if (!canCreateChannel(geo)) return;
    const {source, x, y, width, height} = geo;
    const channels = source.virtual_channels ||= [];
    let number = channels.length + 1;
    while (channels.some(channel => channel.id === 'channel-' + number)) number++;
    channels.push({id: 'channel-' + number, x, y, width, height, disabled: true});
    changed();
    navigate('source', config.sources.indexOf(source), 'virtual');
    const card = page.querySelector('.virtual-channel:last-child');
    if (card) { card.open = true; card.querySelector('[data-field=id]').focus(); }
    message('已创建停用的虚拟通道草稿，请核对裁剪范围并配置输出。');
  }

  function draftMask() {
    const geo = rawGeometry();
    if (!geo) return;
    const {source, ...bounds} = geo;
    const id = newFilterID('privacy');
    filterIndex = config.filters.push({id, layers: [{type: 'mask', ...bounds}]}) - 1;
    selectedLayer = 0;
    sceneIndex = -1;
    protectedTemplates.add(id);
    changed();
    navigate('filters', config.sources.indexOf(source));
    message('已创建遮罩草稿。请预览并核对像素范围，分配给需要保护的输出并应用后生效。');
  }

  function draftComposite() {
    const geo = rawGeometry();
    if (!geo) return;
    // A composite tile must retain at least one quarter of each axis.
    const axis = (start, size) => {
      const lo = Math.floor(liveClamp(start) * 100);
      const span = Math.max(25, Math.ceil(liveClamp(start + size) * 100) - lo);
      return {start: liveClamp(Math.round((start + size / 2) * 100 - span / 2), 0, 100 - span), size: span};
    };
    const x = axis(region.x, region.width), y = axis(region.y, region.height);
    const detail = {crop_x_percent: x.start, crop_y_percent: y.start, crop_width_percent: x.size, crop_height_percent: y.size,
      x_percent: 65, y_percent: 65, width_percent: 32, height_percent: 32};
    const expanded = Math.min(region.width, region.height) < .25;
    createCompositeDraft([geo.source.id, geo.source.id], [{}, detail], {layout: 'free', disabled: true});
    message('已创建停用的同源画中画。' + (expanded ? '裁剪宽高已扩至至少 25%。' : '') + '请核对两个画格并配置输出后保存。');
  }

  function enableControls() {
    const ready = camera.ready();
    const local = camera.local();
    reset.disabled = selectBox.disabled = zoom.input.disabled = !local;
    snapshot.disabled = !camera.fresh() || capturePending;
    createPreset.disabled = !local || presets.length >= 9 || thumbnailPending;
    zoom.node.hidden = physical.active();
    localPresets.hidden = physical.active();
    controlMode.textContent = physical.active() ? '物理云台 · 影响使用此摄像机的所有画面' : '数字视角 · 仅作用于当前浏览器';
    stick.setAttribute('aria-disabled', String(!ready || physical.active() && !physical.canPan()));
    const recording = runningStatus?.recordings?.[recordingID()];
    record.hidden = readOnlyMode || !recording?.event_enabled;
    record.disabled = !sourceSelect.value;
    output.disabled = !sourceSelect.value || !config.sources.some(source => source.id === sourceSelect.value && digitalViewOutputs(source).some(target => !target.target.disabled));
    play.disabled = !viewSelect.value;
    localMotion.node.hidden = physical.active();
    localMotion.render();
    tracking.render();
    physical.render();
  }

  function renderInputMetrics() {
    const id = viewSelect.value;
    const input = runningStatus?.sources?.find(source => source.id === sourceSelect.value);
    const channel = id.includes('#') && input?.virtual_channels?.find(channel => channel.id === id.split('#')[1]);
    const item = monitorRole === 'viewer' ? runningStatus?.streams?.find(stream => stream.id === id) : channel || input;
    const width = item?.output_width || item?.width, height = item?.output_height || item?.height;
    videoSpec.textContent = width && height ? width + '×' + height + (item.video_codec ? ' · ' + item.video_codec : '') : '';
    if (!monitorRole && id.includes('/') && item) videoSpec.textContent = videoSpec.textContent ? '输入 ' + videoSpec.textContent : '滤镜预览';
    videoSpeed.textContent = [item?.fps > 0 && item.fps.toFixed(1) + ' fps', item?.kbps > 0 && Math.round(item.kbps) + ' kbps'].filter(Boolean).join(' · ');
    cameraDetail.textContent = item?.lost_packets > 0 ? '输入累计丢包 ' + item.lost_packets : '';
    if (!lastFrame) return;
    if (performance.now() - lastFrame >= 3000) {
      if (physical.active()) physical.disarm('等待画面恢复，物理控制已退出。');
      tracking.pause();
      localMotion.finishRecord();
      localMotion.stopPlayback('等待画面恢复，已停止运镜。');
      state('stalled', '等待画面恢复');
    }
  }

  function playVideo() {
    if (!viewSelect.value || previewing) return;
    const stream = viewSelect.value;
    previewing = true;
    play.textContent = '停止预览';
    state('loading', '正在打开');
    viewport.setAttribute('aria-busy', 'true');
    lockup.hidden = false;
    lockup.querySelector('strong').textContent = '等待首帧';
    lockup.querySelector('small').textContent = '';
    const token = ++previewToken;
    void startPreview(stream, null, stream, {quiet: true, onClose: stopVideo,
      present(parts) {
        if (token !== previewToken || signal.aborted) return;
        physical.disarm();
        tracking.pause();
        localMotion.finishRecord();
        localMotion.stopPlayback('预览正在连接，已停止运镜。');
        canvas = parts.canvas;
        lastFrame = 0;
        drawMap();
        viewport.setAttribute('aria-busy', 'true');
        lockup.hidden = false;
        state('loading', '等待画面');
        canvas.id = 'live-preview-picture';
        parts.heading.hidden = true;
        parts.shot.hidden = true;
        parts.actions.lastElementChild.hidden = true;
        playerPicture.replaceChildren(canvas);
        qualitySlot.replaceChildren(parts.actions);
        parts.info.classList.add('live-preview-detail');
        infoSlot.replaceChildren(parts.info);
        renderView();
        enableControls();
      }, presentDetails(details) {
        if (token === previewToken && !signal.aborted) infoSlot.append(details);
      }, onFrame(frame, now) {
        if (token !== previewToken || signal.aborted || frame !== canvas) return;
        const first = !lastFrame || pictureWidth !== frame.width || pictureHeight !== frame.height;
        const resumed = stateLabel.dataset.state !== 'live';
        lastFrame = now;
        if (first) {
          pictureWidth = frame.width;
          pictureHeight = frame.height;
          fitPicture();
          lockup.hidden = true;
          viewport.removeAttribute('aria-busy');
        }
        if (first || resumed) {
          enableControls();
          if (!monitorRole && viewSelect.value === sourceSelect.value && !videoSpec.textContent) void loadStatus();
        }
        state('live', '实时');
        if (now - lastMapDraw >= 240) { lastMapDraw = now; drawMap(); tracking.refresh(); }
      }, onEnd(frame) {
        if (token !== previewToken || signal.aborted || frame !== canvas) return;
        physical.disarm();
        tracking.reset();
        previewing = false;
        play.textContent = '重新打开';
        state('stalled', '预览已结束');
        canvas.remove();
        canvas = undefined;
        lastFrame = 0;
        capturePending = false;
        releasePresets();
        clearRegion();
        guidelines.hidden = true;
        viewport.removeAttribute('aria-busy');
        drawMap();
        enableControls();
        lockup.hidden = false;
        lockup.querySelector('strong').textContent = '预览已结束';
        say('可查看预览诊断或重新打开画面。');
      }});
  }

  function stopVideo() {
    previewToken++;
    previewing = false;
    physical.disarm();
    tracking.reset();
    gestures.gamepad(false);
    setGamepad(false);
    if (preview?.screen === 'live-console') stopPreview();
    playerPicture.replaceChildren();
    qualitySlot.replaceChildren();
    infoSlot.replaceChildren();
    canvas = undefined;
    capturePending = false;
    pictureWidth = pictureHeight = lastFrame = lastMapDraw = 0;
    play.textContent = '开始预览';
    state('off', '预览已停止');
    viewport.removeAttribute('aria-busy');
    guidelines.hidden = true;
    lockup.hidden = false;
    lockup.querySelector('strong').textContent = '预览已停止';
    lockup.querySelector('small').textContent = '选择画面后开始预览';
    releasePresets();
    camera.reset();
    drawMap();
    enableControls();
  }

  function selectStreams(keep) {
    const group = streams.find(item => item.id === sourceSelect.value);
    viewSelect.replaceChildren(...(group?.streams || []));
    if ([...viewSelect.options].some(option => option.value === keep)) viewSelect.value = keep;
    viewSelect.disabled = !viewSelect.options.length;
    renderInputMetrics();
    enableControls();
  }

  sourceSelect.onchange = () => {
    const wasPlaying = previewing;
    stopVideo();
    say('');
    selectStreams();
    if (wasPlaying) playVideo();
  };
  viewSelect.onchange = () => {
    const wasPlaying = previewing;
    stopVideo();
    say('');
    renderInputMetrics();
    if (wasPlaying) playVideo();
  };

  async function loadStatus() {
    if (statusPending || signal.aborted) return;
    clearTimeout(timer);
    statusPending = true;
    try {
      runningStatus = await request('status', signal);
      if (signal.aborted) return;
      if (!runningStatus.running) {
        stopVideo();
        say('网关当前未运行。');
        return;
      }
      if (monitorRole === 'viewer') {
        const groups = new Map();
        for (const stream of runningStatus.streams || []) {
          const id = stream.id.split(/[/#]/)[0];
          if (!groups.has(id)) groups.set(id, {id, label: id, streams: []});
          if (stream.state !== 'unavailable' && stream.state !== 'disabled') groups.get(id).streams.push(new Option(stream.id, stream.id));
        }
        const next = [...groups.values()].filter(group => group.streams.length);
        const key = choices => choices.flatMap(choice => choice.streams.map(option => option.value)).join('\n');
        if (key(next) !== key(streams)) {
          const active = viewSelect.value;
          if (active && !next.some(group => group.streams.some(option => option.value === active))) stopVideo();
          setChoices(next, sourceSelect.value, active);
        }
      }
      renderInputMetrics();
      enableControls();
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      status.textContent = error.message;
    } finally {
      statusPending = false;
      const unknownSize = previewing && lastFrame && !monitorRole && viewSelect.value === sourceSelect.value && !videoSpec.textContent;
      if (!signal.aborted) timer = setTimeout(loadStatus, unknownSize ? 1000 : 5000);
    }
  }

  function setChoices(items, selected, selectedStream) {
    streams = items;
    sourceSelect.replaceChildren(...items.map(item => new Option(item.label, item.id)));
    if (items.some(item => item.id === selected)) sourceSelect.value = selected;
    sourceSelect.disabled = !items.length;
    selectStreams(selectedStream);
    if (!items.length) lockup.querySelector('small').textContent = '没有可预览的视频源';
  }

  signal.addEventListener('abort', () => {
    clearTimeout(timer);
    resize.disconnect();
    releasePresets();
    if (document.fullscreenElement === root) void document.exitFullscreen?.().catch(() => {});
  }, {once: true});
  clearRegion();
  drawMap();
  setChoices(liveConsoleChoices(config.sources), config.sources[sourceIndex]?.id);
  void loadStatus();
}
