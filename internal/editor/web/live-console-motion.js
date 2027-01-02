'use strict';

// The console stores positions only. Replay reuses the authorized preview
// canvas and holds no additional media frame or camera connection.
const liveMotionDuration = 60_000;
const liveMotionInterval = 150;
const liveMotionFrames = 1 + Math.ceil(liveMotionDuration / liveMotionInterval);

function liveMotionPath(source) {
  if (!source || source.version !== 1 || !Array.isArray(source.frames) || source.frames.length < 2 || source.frames.length > liveMotionFrames) return null;
  let previous = -1;
  const frames = [];
  for (const item of source.frames) {
    if (!item || !Number.isInteger(item.at_ms) || item.at_ms <= previous || item.at_ms > liveMotionDuration ||
        !Number.isFinite(item.x) || !Number.isFinite(item.y) || !Number.isFinite(item.zoom) ||
        item.x < 0 || item.x > 1 || item.y < 0 || item.y > 1 || item.zoom < 1 || item.zoom > 8) return null;
    previous = item.at_ms;
    frames.push({at_ms: previous, x: item.x, y: item.y, zoom: item.zoom});
  }
  return frames[0].at_ms === 0 ? frames : null;
}

function liveMotionAt(from, to, ratio) {
  return {x: from.x + (to.x - from.x) * ratio, y: from.y + (to.y - from.y) * ratio,
    zoom: from.zoom * (to.zoom / from.zoom) ** ratio};
}

function liveMotionControls({signal, available, fresh, getView, setView, presets, changeCruise, sendToOutput}) {
  const node = element('details', 'live-motion');
  const title = element('summary', '', '本地运镜与巡航');
  const panel = element('div', 'live-motion-panel');
  const pathRow = element('div', 'live-console-tools');
  const record = button('录制运镜', toggleRecord);
  const replay = button('回放运镜', startReplay);
  const exportPath = button('导出轨迹', () => {
    const file = new Blob([JSON.stringify({version: 1, frames})], {type: 'application/json'});
    download(file, 'streambridge-motion.json');
  });
  const importPath = button('导入轨迹', () => file.click());
  const publish = button('配置到指定输出', () => sendToOutput(frames));
  publish.hidden = !sendToOutput;
  const file = element('input');
  file.type = 'file';
  file.accept = 'application/json,.json';
  file.hidden = true;
  file.onchange = loadPath;
  pathRow.append(record, replay, importPath, exportPath, publish, file);
  const routePanel = element('div', 'live-motion-route');
  const routeList = element('ol');
  routeList.setAttribute('aria-label', '本地巡航顺序');
  const dwellLabel = element('label', '', '每站停留（秒）');
  const dwell = element('input');
  Object.assign(dwell, {type: 'number', min: '3', max: '60', step: '1', value: '5', required: true});
  dwell.oninput = () => {
    render();
    if (dwell.validity.valid) changeCruise(cruisePlan());
  };
  dwellLabel.append(dwell);
  const cruise = button('开始本地巡航', startCruise);
  const stop = button('停止回放或巡航', () => stopPlayback('已停止。'));
  const routeControls = element('div', 'live-console-tools');
  routeControls.append(dwellLabel, cruise, stop);
  const info = element('p', 'live-console-note');
  info.setAttribute('role', 'status');
  routePanel.append(routeList, routeControls);
  panel.append(pathRow, routePanel, info);
  node.append(title, panel);

  let frames, recording, route = [], active, tracking = false;
  let tick, wait, fileReaderVersion = 0;
  const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');

  function notice(value) {
    info.textContent = value;
  }

  function render() {
    record.textContent = recording ? '结束录制' : '录制运镜';
    record.setAttribute('aria-pressed', String(Boolean(recording)));
    record.disabled = !available() || Boolean(active) || tracking;
    replay.disabled = !available() || !frames || Boolean(recording || active || tracking);
    exportPath.disabled = !frames || Boolean(recording);
    importPath.disabled = Boolean(active || recording);
    publish.disabled = !frames || Boolean(active || recording);
    cruise.disabled = !available() || route.length < 2 || !dwell.validity.valid || Boolean(recording || active || tracking);
    dwell.disabled = Boolean(active) || presets().length < 2;
    stop.disabled = !active;
    for (const field of routeList.querySelectorAll('[data-route-control]')) field.disabled = Boolean(active) || field.dataset.bound === 'true';
  }

  function renderRoute() {
    const selected = presets();
    const focus = document.activeElement?.dataset?.routeControl;
    routeList.replaceChildren();
    const indices = new Set([...route, ...selected.keys()]);
    for (const id of indices) {
      const preset = selected[id];
      const item = element('li');
      const checkbox = element('input');
      checkbox.type = 'checkbox';
      checkbox.checked = route.includes(id);
      checkbox.dataset.routeControl = id + '-choose';
      checkbox.onchange = () => {
        route = checkbox.checked ? [...route, id] : route.filter(value => value !== id);
        renderRoute();
        changeCruise(cruisePlan());
      };
      const label = element('label');
      label.append(checkbox, element('span', '', preset.name));
      item.append(label);
      const position = route.indexOf(id);
      if (position >= 0) {
        for (const [text, offset] of [['上移', -1], ['下移', 1]]) {
          const move = button(text, () => {
            const next = position + offset;
            [route[position], route[next]] = [route[next], route[position]];
            renderRoute();
            changeCruise(cruisePlan());
          });
          move.dataset.routeControl = id + '-' + offset;
          move.dataset.bound = String(position + offset < 0 || position + offset >= route.length);
          move.setAttribute('aria-label', text + ' ' + preset.name);
          item.append(move);
        }
      }
      routeList.append(item);
    }
    routeList.hidden = !indices.size;
    render();
    if (focus) {
      const restored = [...routeList.querySelectorAll('[data-route-control]')].find(item => item.dataset.routeControl === focus && !item.disabled);
      (restored || routeList.querySelector('input:not(:disabled)'))?.focus({preventScroll: true});
    }
  }

  function cruisePlan() {
    return {route: [...route], seconds: dwell.validity.valid ? dwell.valueAsNumber : 5};
  }

  function setCruise(plan) {
    stopPlayback();
    route = [...plan.route];
    dwell.value = String(plan.seconds);
    renderRoute();
  }

  function toggleRecord() {
    if (recording) return finishRecord();
    if (!available() || !fresh() || active || tracking) return;
    recording = {start: performance.now(), frames: [{at_ms: 0, ...getView()}], changed: false};
    // One timer bounds recording even when no control is moving.
    recording.timer = setTimeout(finishRecord, liveMotionDuration);
    notice('正在记录位置与变焦，最长 60 秒。');
    render();
  }

  function capture(previous, value) {
    if (!recording) return;
    const list = recording.frames;
    const at = Math.min(liveMotionDuration, Math.round(performance.now() - recording.start));
    const last = list.at(-1).at_ms;
    recording.changed = true;
    if (list.length + 1 >= liveMotionFrames || at - last < liveMotionInterval) return;
    if (at - last > liveMotionInterval * 2 && list.length + 2 < liveMotionFrames) list.push({at_ms: at - liveMotionInterval, ...previous});
    list.push({at_ms: at, ...value});
  }

  function finishRecord() {
    if (!recording) return;
    clearTimeout(recording.timer);
    if (recording.changed) {
      const last = recording.frames.at(-1);
      const at = Math.min(liveMotionDuration, Math.max(last.at_ms + 1, Math.round(performance.now() - recording.start)));
      if (at > last.at_ms) recording.frames.push({at_ms: at, ...getView()});
      frames = recording.frames;
      describePath('已录制');
    } else notice('没有记录到位置变化。');
    recording = undefined;
    render();
  }

  function describePath(prefix) {
    notice(prefix + ' ' + (frames.at(-1).at_ms / 1000).toFixed(1) + ' 秒 · ' + frames.length + ' 个位置。');
  }

  async function loadPath() {
    const selected = file.files[0];
    const version = ++fileReaderVersion;
    file.value = '';
    if (!selected) return;
    let path;
    try {
      if (selected.size <= 65536) path = liveMotionPath(JSON.parse(await selected.text()));
    } catch { /* The status below covers format and read errors. */ }
    if (signal.aborted || version !== fileReaderVersion || active || recording) return;
    if (!path) return notice('轨迹文件无效。请使用不超过 64 KiB 的运镜 JSON。');
    frames = path;
    describePath('已导入');
    render();
  }

  function cancelSchedule() {
    cancelAnimationFrame(tick);
    clearTimeout(wait);
    tick = wait = undefined;
  }

  function stopPlayback(message) {
    if (!active) return;
    active = undefined;
    cancelSchedule();
    if (message) notice(message);
    render();
  }

  function isPlayable() {
    if (document.hidden || !available() || !fresh()) {
      stopPlayback('预览画面不可用，已停止运镜。');
      return false;
    }
    return true;
  }

  function startReplay() {
    if (!frames || active || tracking || recording || !available() || !fresh()) return;
    active = {kind: 'path', start: performance.now(), index: 0};
    render();
    notice('正在回放 · 仅当前预览');
    stepReplay(active.start);
  }

  function stepReplay(now) {
    if (active?.kind !== 'path' || !isPlayable()) return;
    const elapsed = now - active.start;
    while (active.index + 1 < frames.length && frames[active.index + 1].at_ms <= elapsed) active.index++;
    const from = frames[active.index], to = frames[active.index + 1];
    if (!to) {
      setView(from);
      return stopPlayback('运镜回放完成。');
    }
    setView(reducedMotion.matches ? from : liveMotionAt(from, to, liveClamp((elapsed - from.at_ms) / (to.at_ms - from.at_ms))));
    if (reducedMotion.matches) wait = setTimeout(() => stepReplay(performance.now()), Math.max(0, to.at_ms - elapsed));
    else tick = requestAnimationFrame(stepReplay);
  }

  function startCruise() {
    if (cruise.disabled || !fresh()) return;
    active = {kind: 'cruise', index: 0};
    render();
    visit();
  }

  function visit() {
    if (active?.kind !== 'cruise' || tracking || !isPlayable()) return;
    const preset = presets()[route[active.index]];
    if (!preset) return stopPlayback('预置位已失效。');
    const start = performance.now(), from = getView();
    notice('巡航 ' + (active.index + 1) + '／' + route.length + ' · ' + preset.name);
    const seconds = dwell.valueAsNumber;
    function animate(now) {
      if (active?.kind !== 'cruise' || tracking || !isPlayable()) return;
      const ratio = reducedMotion.matches ? 1 : liveClamp((now - start) / 360);
      setView(liveMotionAt(from, preset.view, ratio * ratio * (3 - 2 * ratio)));
      if (ratio < 1) tick = requestAnimationFrame(animate);
      else wait = setTimeout(() => {
        if (active?.kind !== 'cruise' || tracking) return;
        active.index = (active.index + 1) % route.length;
        visit();
      }, seconds * 1000);
    }
    animate(start);
  }

  function track(enabled, resume = true) {
    if (enabled === tracking) return;
    tracking = enabled;
    if (enabled) {
      finishRecord();
      if (active?.kind === 'cruise') {
        cancelSchedule();
        notice('巡航已让位于目标跟踪。');
      } else stopPlayback('回放已让位于目标跟踪。');
    } else if (active?.kind === 'cruise') {
      if (resume) visit();
      else stopPlayback('已结束本地巡航。');
    }
    render();
  }

  function reset() {
    fileReaderVersion++;
    if (recording) clearTimeout(recording.timer);
    recording = frames = active = undefined;
    tracking = false;
    cancelSchedule();
    render();
    notice('录制和巡航仅使用当前预览。保存两个本地预置位后可巡航。');
  }

  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) return;
    finishRecord();
    stopPlayback('页面不可见，已停止运镜。');
  }, {signal});
  signal.addEventListener('abort', reset, {once: true});
  notice('录制和巡航仅使用当前预览。保存两个本地预置位后可巡航。');
  return {node, capture, reset, render, setCruise, cruisePlan, track, stopPlayback, finishRecord};
}
