'use strict';

const liveDetectionPoll = 1000;
const liveDetectionReasons = {not_supported: '此画面未启用检测。', waiting_video: '等待可以校验的实时画面。',
  geometry: '当前画面的裁剪或遮罩无法安全对齐。', standby: '当前显示断流占位画面。'};

function liveDetectionBoxes(result, stream) {
  if (result?.stream !== stream || result.state !== 'ready' || typeof result.generation !== 'string' ||
      !result.generation || !Number.isInteger(result.expires_in_ms) || result.expires_in_ms < 1 || result.expires_in_ms > 60_000 ||
      !Array.isArray(result.boxes) || result.boxes.length > 8) return [];
  return result.boxes.filter(box => box && [box.x, box.y, box.width, box.height].every(Number.isFinite) &&
    box.x >= 0 && box.y >= 0 && box.width > 0 && box.height > 0 && box.x + box.width <= 1.000001 && box.y + box.height <= 1.000001);
}

function liveDetectionMatch(previous, boxes) {
  if (previous.track_id) return boxes.findIndex(box => box.track_id === previous.track_id);
  const px = previous.x + previous.width / 2, py = previous.y + previous.height / 2;
  const limit = Math.min(.12, Math.max(.04, Math.hypot(previous.width, previous.height) * .6));
  const candidates = [];
  boxes.forEach((box, index) => {
    if (box.track_id || Math.abs(Math.log2(box.width / previous.width)) > 1 || Math.abs(Math.log2(box.height / previous.height)) > 1) return;
    const distance = Math.hypot(box.x + box.width / 2 - px, box.y + box.height / 2 - py);
    if (distance <= limit) candidates.push({index, distance});
  });
  candidates.sort((a, b) => a.distance - b.distance);
  if (!candidates.length || candidates.length > 1 && candidates[1].distance - candidates[0].distance < .035) return -1;
  return candidates[0].index;
}

function liveTrackingControls({signal, stream, fresh, setView, getView, cruise}) {
  const node = element('details', 'live-tracking');
  const heading = element('summary', '', '检测框与数字跟踪');
  const toolbar = element('div', 'live-console-tools');
  const enable = button('显示检测框', toggle);
  const choose = element('select');
  choose.setAttribute('aria-label', '选择检测目标');
  const follow = button('跟踪所选目标', () => begin(choose.selectedIndex));
  const stop = button('结束跟踪', () => end('已结束跟踪。'));
  const status = element('p', 'live-console-note');
  status.setAttribute('role', 'status');
  toolbar.append(enable, choose, follow, stop);
  node.append(heading, toolbar, status);
  // Visual markers are duplicated by the keyboard-accessible selector.
  const overlay = element('div', 'live-detections');
  overlay.setAttribute('aria-hidden', 'true');
  const markers = [];
  let enabled = false, boxes = [], selected = null, generation = '', expiry = 0;
  let requestController, timer, animation, nextPoll = 0;
  const reducedMotion = matchMedia('(prefers-reduced-motion: reduce)');

  function show(text) { if (status.textContent !== text) status.textContent = text; }

  function layout(view = getView()) {
    const toPercent = value => value * 100 + '%';
    const half = .5 / view.zoom;
    markers.forEach((marker, i) => {
      const box = boxes[i];
      const left = liveClamp((box.x - view.x + half) * view.zoom);
      const top = liveClamp((box.y - view.y + half) * view.zoom);
      const right = liveClamp((box.x + box.width - view.x + half) * view.zoom);
      const bottom = liveClamp((box.y + box.height - view.y + half) * view.zoom);
      marker.hidden = right <= left || bottom <= top;
      if (!marker.hidden) Object.assign(marker.style, {left: toPercent(left), top: toPercent(top), width: toPercent(right - left), height: toPercent(bottom - top)});
    });
  }

  function render() {
    node.hidden = !stream().includes('/');
    enable.disabled = !fresh() && !enabled;
    enable.textContent = enabled ? '隐藏检测框' : '显示检测框';
    enable.setAttribute('aria-pressed', String(enabled));
    choose.disabled = !boxes.length || Boolean(selected);
    follow.disabled = choose.disabled;
    stop.disabled = !selected;
    const count = Math.max(1, boxes.length);
    if (choose.options.length !== count || (!boxes.length && choose.options[0]?.value !== '') || (boxes.length && choose.options[0]?.value === '')) {
      const index = choose.selectedIndex;
      choose.replaceChildren(...(boxes.length ? boxes.map((_, i) => new Option('目标 ' + (i + 1), String(i))) : [new Option('暂无目标', '')]));
      choose.selectedIndex = Math.min(count - 1, Math.max(0, index));
    }
    while (markers.length > boxes.length) markers.pop().remove();
    while (markers.length < boxes.length) {
      const i = markers.length;
      const marker = element('div', 'live-detection', String(i + 1));
      marker.addEventListener('pointerdown', event => event.stopPropagation());
      marker.onclick = event => { event.stopPropagation(); begin(i); };
      markers.push(marker);
      overlay.append(marker);
    }
    markers.forEach((marker, index) => { marker.dataset.tracking = String(selected?.index === index); });
    layout();
  }

  function end(message, resume = true) {
    if (!selected) return;
    selected = null;
    cancelAnimationFrame(animation);
    cruise(false, resume);
    if (message) show(message);
    render();
  }

  function followBox() {
    cancelAnimationFrame(animation);
    const box = selected.box;
    const from = getView();
    const zoom = liveClamp(.7 / Math.max(box.width, box.height), 1, 6);
    const next = {x: box.x + box.width / 2, y: box.y + box.height / 2, zoom};
    const start = performance.now();
    const step = now => {
      if (!selected) return;
      if (!fresh() || now >= expiry) return end('检测结果已失效。', fresh());
      const amount = reducedMotion.matches ? 1 : liveClamp((now - start) / 230);
      setView(liveMotionAt(from, next, amount * (2 - amount)));
      if (amount < 1) animation = requestAnimationFrame(step);
    };
    step(start);
  }

  function begin(index) {
    if (!boxes[index] || !fresh() || performance.now() >= expiry) return;
    selected = {box: boxes[index], index};
    choose.selectedIndex = index;
    cruise(true);
    show('正在跟踪目标 ' + (index + 1) + ' · 仅当前预览');
    followBox();
    render();
  }

  function refresh() {
    if (!enabled || document.hidden) return;
    if (!fresh()) {
      pause();
      return;
    }
    const now = performance.now();
    if (expiry && now >= expiry) clearBoxes('等待有效检测结果。');
    if (!requestController && now >= nextPoll) void poll();
    if (!timer) schedule();
  }

  function schedule() {
    clearTimeout(timer);
    timer = undefined;
    if (!enabled || document.hidden) return;
    const next = Math.min(requestController ? Infinity : nextPoll, expiry || Infinity);
    if (Number.isFinite(next)) timer = setTimeout(() => { timer = undefined; refresh(); }, Math.max(1, next - performance.now()));
  }

  function clearBoxes(message, resume = true) {
    end('', resume);
    boxes = [];
    expiry = 0;
    show(message);
    render();
  }

  async function poll() {
    const id = stream();
    const pending = requestController = new AbortController();
    const start = performance.now();
    const timeout = setTimeout(() => pending.abort(), 2500);
    nextPoll = start + liveDetectionPoll;
    try {
      const result = await request('detections/status?source=' + encodeURIComponent(id), pending.signal);
      if (requestController !== pending || signal.aborted || !fresh()) return;
      const found = liveDetectionBoxes(result, id);
      if (generation && result.generation !== generation) {
        generation = result.generation || '';
        clearBoxes('画面已切换，等待新检测结果。', false);
        return;
      }
      generation = result.generation || '';
      expiry = found.length ? start + result.expires_in_ms : 0;
      if (!expiry || expiry <= performance.now()) {
        clearBoxes(liveDetectionReasons[result.reason] || '当前没有可用的检测目标。');
        return;
      }
      boxes = found;
      if (selected) {
        const index = liveDetectionMatch(selected.box, boxes);
        if (index < 0) end('目标已丢失或无法区分，跟踪结束。');
        else {
          selected = {box: boxes[index], index};
          choose.selectedIndex = index;
        }
      } else show('发现 ' + boxes.length + ' 个目标。可点击检测框或选择要跟踪的目标。');
      render();
      if (selected) followBox();
    } catch (error) {
      if (requestController !== pending || signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      clearBoxes('无法读取此画面的检测结果。');
    } finally {
      clearTimeout(timeout);
      if (requestController === pending) { requestController = undefined; schedule(); }
    }
  }

  function pause() {
    clearTimeout(timer);
    timer = undefined;
    requestController?.abort();
    requestController = undefined;
    nextPoll = 0;
    generation = '';
    clearBoxes(enabled ? '等待实时画面。' : '', false);
  }

  function toggle() {
    enabled = !enabled;
    if (enabled) { show('正在读取检测结果。'); refresh(); }
    else { end('', true); pause(); }
    render();
  }

  function reset() { enabled = false; pause(); }

  document.addEventListener('visibilitychange', () => {
    if (document.hidden) pause();
    else refresh();
  }, {signal});
  signal.addEventListener('abort', reset, {once: true});
  return {node, overlay, layout, render, refresh, pause, reset, end};
}
