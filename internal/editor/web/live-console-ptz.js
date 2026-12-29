'use strict';

// The browser acquires one short lease per held gesture. Ending the gesture
// revokes it even when a move is still waiting on the camera. Only a fresh
// press can start the next gesture. Keep the lease out of URLs and storage.
function livePhysicalControl({signal, source, allowed, fresh, halt, changed, say}) {
  const node = element('div', 'live-physical');
  const arm = button('物理云台', toggleMode);
  const position = button('查询位置', readPosition);
  const coordinate = element('span', 'live-device-coordinate');
  const brake = button('停止运动', () => stop());
  const emergency = button('停止并退出', () => disarm('已退出物理控制。'), 'live-emergency');
  const controls = element('div', 'live-optical');
  const instructions = element('span');
  const head = element('span');
  const optical = element('details', 'live-optical-panel');
  const adjustments = element('div', 'live-optical-fields');
  optical.append(element('summary', '', '光学预置位、聚焦与光圈'), adjustments);
  controls.append(head);
  node.append(arm, position, coordinate, brake, emergency, instructions, optical);
  node.hidden = true;
  let capabilities, modeSource = '', current, busy = false;
  let releasing, revision = 0, positionBusy = false, presetsBusy = false;
  let zoomHold, zoomTick;
  let readPresets, preset, usePreset, focus, iris;
  let nextCommandAt = 0;

  function active() { return Boolean(modeSource); }

  function render() {
    node.hidden = !allowed();
    arm.disabled = busy || !fresh();
    arm.textContent = busy ? '查询能力…' : active() ? '切回数字视角' : '物理云台';
    arm.setAttribute('aria-pressed', String(active()));
    brake.hidden = emergency.hidden = position.hidden = !active();
    brake.disabled = !current;
    controls.hidden = !active() || !capabilities?.zoom;
    optical.hidden = !active() || !(capabilities?.presets || capabilities?.focus_absolute || capabilities?.iris);
    position.disabled = positionBusy || presetsBusy || Boolean(current);
    head.textContent = '光学变焦';
    instructions.textContent = active() ? '光学操作会影响使用该摄像机的所有画面。' : '';
    const oneShot = current?.kind === 'optical';
    for (const button of controls.querySelectorAll('button')) button.disabled = !capabilities?.zoom || oneShot;
    if (readPresets) {
      readPresets.disabled = Boolean(current) || positionBusy || presetsBusy;
      usePreset.disabled = Boolean(current) || presetsBusy || !preset.value;
      preset.disabled = Boolean(current) || presetsBusy || !preset.options.length;
    }
    for (const field of [focus, iris]) {
      if (!field) continue;
      field.input.disabled = Boolean(current);
      field.apply.disabled = Boolean(current) || !field.input.value || !field.input.validity.valid;
    }
  }

  async function toggleMode() {
    if (active()) return disarm('已切回当前浏览器的数字视角。');
    if (busy || !allowed() || !fresh()) return;
    const requested = source();
    const version = ++revision;
    const approved = await confirmAction('使用物理云台', '摇杆和方向键将移动摄像机，其他正在观看或录像的画面也会改变。', '进入物理控制', false);
    if (!approved || !allowed() || signal.aborted || version !== revision || !fresh() || requested !== source()) return;
    busy = true;
    render();
    try {
      const result = await request('ptz', signal, {action: 'capabilities', source: requested});
      if (signal.aborted || version !== revision || !fresh() || !allowed() || requested !== source()) return;
      if (!(result.pan_tilt || result.zoom || result.presets || result.focus_absolute || result.iris)) {
        return say('设备没有报告可用的光学控制能力。');
      }
      halt();
      modeSource = requested;
      capabilities = result;
      buildOptical();
      changed();
      say(result.pan_tilt ? '按住摇杆或方向键移动，松开停止。' : result.zoom ? '按住变焦按钮，松开停止。' : '请选择设备支持的光学操作。');
    } catch (error) {
      if (!signal.aborted && version === revision) warn(error);
    } finally {
      if (!signal.aborted && version === revision) { busy = false; render(); }
    }
  }

  function warn(error) {
    if (error.status === 401) lock('登录已失效，请重新登录。');
    else say(error.message || '无法确认物理云台状态。');
  }

  async function readPosition() {
    if (!active() || current || positionBusy) return;
    const version = revision;
    positionBusy = true;
    render();
    try {
      const result = await request('ptz', signal, {source: modeSource, action: 'position'});
      if (signal.aborted || version !== revision || current) return;
      const parts = [];
      for (const [field, title] of [['pan','水平'], ['tilt','垂直'], ['zoom','变焦']]) {
        if (Number.isFinite(result[field])) parts.push(title + ' ' + result[field].toFixed(3));
      }
      coordinate.textContent = parts.length ? '设备坐标 · ' + parts.join(' / ') : '设备未提供位置';
    } catch (error) {
      if (!signal.aborted && version === revision) warn(error);
    } finally {
      if (!signal.aborted && version === revision) { positionBusy = false; render(); }
    }
  }

  async function release(gesture) {
    if (!gesture.lease) return;
    const lease = gesture.lease;
    gesture.lease = '';
    // Independent of the page's AbortSignal. Release also sends Stop if a
    // command was accepted. The gateway watchdog is the last line of defence.
    try {
      const response = await fetch('/api/ptz', {method: 'POST', cache: 'no-store', redirect: 'error', keepalive: true,
        headers: {'Content-Type': 'application/json', Authorization: gesture.authorization},
        body: JSON.stringify({source: gesture.source, action: 'release', lease})});
      if (!response.ok) throw new Error('摄像机未确认停止，请检查云台状态。');
    } catch {
      if (!signal.aborted && gesture.source === source()) {
        disarm('停止请求未获确认，请检查云台状态。');
      }
    }
  }

  function stop() {
    cancelAnimationFrame(zoomTick);
    zoomHold = undefined;
    if (!current) return;
    const gesture = current;
    current = undefined;
    clearTimeout(gesture.watchdog);
    releasing = release(gesture);
    render();
  }

  function stopContinuous() {
    if (current?.kind !== 'optical') stop();
  }

  function disarm(note) {
    revision++;
    busy = positionBusy = presetsBusy = false;
    stop();
    const wasActive = active();
    modeSource = '';
    coordinate.textContent = '';
    capabilities = undefined;
    optical.open = false;
    adjustments.replaceChildren();
    readPresets = preset = usePreset = focus = iris = undefined;
    if (!signal.aborted) {
      if (wasActive) { halt(); changed(); }
      render();
      if (note) say(note);
    }
  }

  function makeGesture(kind) {
    return {source: modeSource, authorization: 'Bearer ' + editCode, kind};
  }

  async function acquire(gesture) {
    await releasing;
    if (current !== gesture || signal.aborted) return false;
    const grant = await request('ptz', signal, {action: 'acquire', source: gesture.source});
    gesture.lease = grant.lease;
    gesture.interval = Math.max(250, grant.min_interval_ms || 0) + 30;
    if (current === gesture && !signal.aborted) return true;
    await release(gesture);
    return false;
  }

  async function sendMovement(gesture, action, args) {
    nextCommandAt = performance.now() + gesture.interval;
    try {
      return await request('ptz', signal, {action, source: gesture.source, lease: gesture.lease, ...args});
    } finally {
      nextCommandAt = Math.max(nextCommandAt, performance.now() + gesture.interval);
    }
  }

  function opticalField(label, action, range) {
    const wrapper = element('label');
    const input = element('input');
    input.type = 'number';
    input.min = range.min;
    input.max = range.max;
    input.step = 'any';
    input.setAttribute('aria-label', label);
    input.placeholder = range.min + ' 至 ' + range.max;
    input.oninput = render;
    const apply = button('设置' + label, () => {
      if (input.value && input.checkValidity()) void runOptical(action, {value: input.valueAsNumber});
    });
    wrapper.append(element('span', '', label + ' · 设备范围'), input);
    adjustments.append(wrapper, apply);
    return {input, apply};
  }

  function buildOptical() {
    if (capabilities.presets) {
      readPresets = button('读取光学预置位', loadPresets);
      preset = element('select');
      preset.setAttribute('aria-label', '光学预置位');
      preset.onchange = render;
      usePreset = button('转到光学预置位', () => {
        if (preset.value) void runOptical('goto_preset', {preset: preset.value});
      });
      adjustments.append(readPresets, preset, usePreset);
    }
    if (capabilities.focus_absolute) focus = opticalField('聚焦位置', 'focus', capabilities.focus_absolute);
    if (capabilities.iris) iris = opticalField('光圈', 'iris', capabilities.iris);
  }

  async function loadPresets() {
    if (!active() || current || presetsBusy) return;
    const version = revision;
    presetsBusy = true;
    render();
    try {
      const result = await request('ptz', signal, {action: 'presets', source: modeSource});
      if (signal.aborted || version !== revision) return;
      const token = preset.value;
      const items = result.presets || [];
      preset.replaceChildren(...items.map(item => new Option(item.name || item.token, item.token)));
      if (items.some(item => item.token === token)) preset.value = token;
      if (!items.length) say('摄像机没有保存光学预置位。');
    } catch (error) {
      if (!signal.aborted && version === revision) warn(error);
    } finally {
      if (!signal.aborted && version === revision) { presetsBusy = false; render(); }
    }
  }

  async function runOptical(action, args) {
    if (!active() || current || positionBusy || presetsBusy || document.hidden || !fresh() || !allowed()) return;
    const gesture = makeGesture('optical');
    current = gesture;
    coordinate.textContent = '';
    render();
    try {
      if (!await acquire(gesture)) return;
      const wait = nextCommandAt - performance.now();
      if (wait > 0) await new Promise(resolve => setTimeout(resolve, wait));
      if (current !== gesture || signal.aborted) return;
      if (!fresh() || !allowed() || document.hidden) return disarm('画面或操作已中断，物理控制已退出。');
      const result = await sendMovement(gesture, action, args);
      if (current !== gesture || signal.aborted) return;
      if (action === 'iris') {
        stop();
        say('摄像机已确认光圈设置。');
        return;
      }
      say('摄像机已接单。可随时停止运动。');
      // The gateway expires this lease and stops the optical movement. Keep
      // the token available for an explicit Stop while the camera is moving.
      gesture.watchdog = setTimeout(() => {
        if (current !== gesture) return;
        gesture.lease = '';
        current = undefined;
        render();
        say('控制时限已到，可查询设备位置。');
      }, Math.max(0, Number(result.expires_in_ms) || 2000) + 100);
    } catch (error) {
      if (current !== gesture || signal.aborted) return;
      disarm();
      warn(error);
    }
  }

  async function send(gesture) {
    gesture.pending = true;
    try {
      if (!gesture.lease && !await acquire(gesture)) return;
      if (performance.now() < nextCommandAt) return;
      if (!fresh() || !allowed() || document.hidden || performance.now() - gesture.updated > 180) {
        return disarm('画面或操作已中断，物理控制已退出。');
      }
      await sendMovement(gesture, 'move', gesture.axes);
    } catch (error) {
      if (current !== gesture || signal.aborted) return;
      disarm();
      warn(error);
    } finally {
      gesture.pending = false;
    }
  }

  function move(x, y, amount) {
    if (!active()) return;
    if (!allowed() || !fresh() || document.hidden) return disarm('当前没有实时画面，物理控制已退出。');
    if (current?.kind === 'optical' || positionBusy || presetsBusy) return;
    const pan = capabilities.pan_tilt ? x : 0;
    const tilt = capabilities.pan_tilt ? -y : 0;
    const zoom = capabilities.zoom ? amount : 0;
    if (!pan && !tilt && !zoom) return stop();
    if (!current) {
      current = makeGesture('continuous');
      coordinate.textContent = '';
      render();
    }
    current.axes = {pan, tilt, zoom};
    current.updated = performance.now();
    if (!current.pending && current.updated >= nextCommandAt) void send(current);
  }

  function zoomButton(label, direction) {
    const control = button(label, () => {});
    function begin(pointer) {
      if (!active() || !capabilities.zoom || zoomHold || current) return;
      zoomHold = {control, pointer};
      function continueZoom() {
        move(0, 0, direction * liveConsoleSettings.speed / 100);
        if (zoomHold?.control === control) zoomTick = requestAnimationFrame(continueZoom);
      }
      continueZoom();
    }
    control.onpointerdown = event => {
      if (event.button !== 0) return;
      control.setPointerCapture(event.pointerId);
      begin(event.pointerId);
    };
    control.onpointerup = control.onpointercancel = control.onlostpointercapture = event => {
      if (zoomHold?.pointer === event.pointerId) stop();
    };
    control.onkeydown = event => {
      if (event.key !== 'Enter' && event.key !== ' ') return;
      event.preventDefault();
      if (!event.repeat) begin('key');
    };
    control.onkeyup = event => {
      if (zoomHold?.control === control && zoomHold.pointer === 'key' && (event.key === 'Enter' || event.key === ' ')) stop();
    };
    control.onblur = () => { if (zoomHold?.control === control) stop(); };
    controls.append(control);
  }
  zoomButton('按住缩小', -1);
  zoomButton('按住放大', 1);
  const leave = () => { if (active() || busy) disarm('物理控制已退出。'); };
  window.addEventListener('blur', leave, {signal});
  window.addEventListener('pagehide', leave, {signal});
  document.addEventListener('visibilitychange', () => { if (document.hidden) leave(); }, {signal});
  signal.addEventListener('abort', () => disarm(), {once: true});
  return {node, controls, active, move, stop, stopContinuous, disarm, render, canPan: () => Boolean(capabilities?.pan_tilt)};
}
