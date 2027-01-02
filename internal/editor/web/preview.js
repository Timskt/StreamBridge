"use strict";

let preview;
let compactPreview = window.matchMedia('(max-width: 600px)').matches;
let manualPreviewQuality = false;

// Compare inter-arrival times, never clocks on different hosts. A short
// burst can drain the accumulated lag before a quality change is justified.
function previewCongestion() {
  let lag = 0;
  let samples = 0;
  let slow = 0;
  return (elapsed, gatewayGap, writeTime) => {
    if (!Number.isFinite(gatewayGap) || gatewayGap < 0 || elapsed < 0) return false;
    lag = Math.max(0, lag + elapsed - gatewayGap);
    samples++;
    if (elapsed >= 400 && (elapsed - gatewayGap >= 200 || writeTime >= 350)) slow++;
    if (samples < 5) return false;
    const congested = slow >= 3 && (lag >= 1200 || slow >= 4);
    samples = slow = lag = 0;
    return congested;
  };
}
let player;
let downloadShot;
let draftRefresh;
let protectedTemplates = new Set();

function previewPanel(stream) {
  if (preview && stream !== undefined && stream !== preview.identity) {
    const source = stream.split('/')[0];
    if (preview.comparison && source === preview.source && screen === preview.screen && stream.includes('/')) {
      preview.identity = preview.stream = stream;
    } else stopPreview();
  }
  if (!player) {
    player = element('section', 'panel');
    player.id = 'video-preview';
    player.hidden = true;
  }
  return player;
}

function openPreview(identity, live, source = identity, draft = null, privateComparison = false) {
  stopPreview();
  const controller = new AbortController();
  preview = {stream: identity, identity, source, sourceID: source.split('/')[0], screen, live, controller, draft, privateComparison};
  player.hidden = false;
  const notify = () => player.dispatchEvent(new Event('previewchange'));
  controller.signal.addEventListener('abort', notify, {once: true});
  notify();
  return controller;
}

// A protected comparison can open only the processed view. Follow the
// actual player, including refreshes and disconnects, instead of the click.
function previewMode() {
  if (!preview || preview.controller.signal.aborted || player.hidden) return '';
  if (!preview.live) return 'compare';
  if (preview.draft) return 'draft';
  return preview.privateComparison ? 'compare' : 'live';
}

function bindPreviewModes(controls, signal, mode = previewMode) {
  let last;
  function refresh() {
    const active = mode();
    for (const [name, control] of Object.entries(controls)) {
      control.setAttribute('aria-pressed', String(active === name));
      if (active === name) last = control;
    }
  }
  player.addEventListener('previewchange', refresh, {signal});
  player.addEventListener('previewdismiss', () => last?.focus(), {signal});
  refresh();
  return refresh;
}

function dismissPreview() {
  stopPreview();
  player.dispatchEvent(new Event('previewdismiss'));
}

function comparisonTemplate(source, stream) {
  if (typeof config === 'undefined' || !Array.isArray(config.filters)) return null;
  const prefix = source + '/';
  if (!stream.startsWith(prefix)) return null;
  const id = stream.slice(prefix.length);
  return config.filters.find(item => item.id === id) || null;
}

function comparisonDraft(source, stream, requested) {
  if (requested) return structuredClone(requested);
  if (!['filters', 'enhancement'].includes(screen) || typeof draftFilterPreview !== 'function') return null;
  const filter = comparisonTemplate(source, stream);
  if (!filter) return null;
  const scene = filter.scenes?.[sceneIndex];
  return draftFilterPreview(filter, scene?.layers || []);
}

function hasPrivacyMask(filter) {
  if (!filter) return false;
  const layers = [...(filter.layers || []), ...(filter.scenes || []).flatMap(scene => scene.layers || []),
    ...(filter.director_scenes || []).flatMap(scene => scene.layers || [])];
  return layers.some(layer => ['mask', 'blur', 'mosaic'].includes(layer.type) && !layer.disabled);
}

function rememberProtectedTemplates(filters, replace) {
  if (replace) protectedTemplates.clear();
  for (const filter of filters) if (hasPrivacyMask(filter)) protectedTemplates.add(filter.id);
}

// Draft edits and a decoder fallback share one pending replacement.
function cancelPreviewRefresh() {
  clearTimeout(draftRefresh);
  draftRefresh = undefined;
}

function refreshDraftPreview() {
  const current = preview;
  if (!current?.draft || current.screen !== screen || !['director', 'filters', 'enhancement'].includes(screen)) return;
  const template = comparisonTemplate(current.source, current.identity);
  if (!template) return stopPreview();
  const draft = screen === 'director' ? directorPreviewFilter(template, template.director_scenes?.find(s => s.id === directorSceneID)) :
    draftFilterPreview(template, template.scenes?.[sceneIndex]?.layers || []);
  const protect = current.privateComparison || hasPrivacyMask(template) || protectedTemplates.has(template.id);
  const key = JSON.stringify(draft);
  cancelPreviewRefresh();
  if (current.comparison && protect || protect && !hasPrivacyMask(draft)) {
    stopPreview();
    message('隐私保护已启用。请确认遮挡范围后打开处理画面。');
    return;
  }
  if (current.draftKey === key && !current.controller.signal.aborted) return;
  if (protect) {
    current.controller.abort();
    player.querySelectorAll('canvas').forEach(canvas => { canvas.hidden = true; canvas.width = 0; });
  }
  draftRefresh = setTimeout(() => {
    draftRefresh = undefined;
    if (current !== preview || document.hidden || current.screen !== screen) return;
    if (current.comparison) current.comparison(draft);
    else startPreview(current.source, draft, current.identity, {
      quiet: true, privateComparison: current.privateComparison, compatibility: current.compatibility
    });
  }, 550);
}

// A small network burst can fill the browser's decode queue before the next
// event loop turn. Give it a bounded chance to drain before dropping a GOP.
async function decoderReady(decoder, signal) {
  if (decoder.decodeQueueSize < 6) return true;
  await new Promise(resolve => {
    const timer = setTimeout(finish, 100);
    function finish() {
      clearTimeout(timer);
      signal.removeEventListener('abort', finish);
      decoder.removeEventListener('dequeue', drain);
      resolve();
    }
    function drain() { if (decoder.decodeQueueSize < 4) finish(); }
    decoder.addEventListener('dequeue', drain);
    signal.addEventListener('abort', finish, {once: true});
  });
  return !signal.aborted && decoder.state === 'configured' && decoder.decodeQueueSize < 6;
}

function linkedPreviewController(parentSignal) {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (parentSignal.aborted) abort();
  else parentSignal.addEventListener('abort', abort, {once: true});
  return {controller, unlink: () => parentSignal.removeEventListener('abort', abort)};
}

function comparisonSide(title) {
  const section = element('section', 'comparison-side');
  section.setAttribute('aria-label', title);
  const heading = element('h3', '', title);
  const canvas = element('canvas');
  canvas.width = 640;
  canvas.height = 360;
  canvas.hidden = true;
  const status = element('p', 'description', '正在连接…');
  section.append(heading, canvas, status);
  return {section, canvas, status};
}

function updateComparisonStatus(state, alignment) {
  if (state.original === undefined || state.draft === undefined) {
    alignment.textContent = '等待两路预览帧。';
    return;
  }
  const wrap = 0x100000000;
  let delta = state.draft - state.original;
  delta = ((delta + wrap / 2) % wrap + wrap) % wrap - wrap / 2;
  const milliseconds = delta / 90;
  const relation = Math.abs(delta) <= 4500 ? 'PTS 接近' : 'PTS 存在偏差';
  const sign = milliseconds > 0 ? '+' : '';
  alignment.textContent = '原画 PTS ' + state.original + ' · 效果 PTS ' + state.draft +
    ' · 估计偏差 ' + sign + milliseconds.toFixed(1) + ' ms · ' + relation;
}

async function compareWebCodecsStream(source, draft, side, signal, controller, onFrame, compareID) {
  let reader;
  let decoder;
  let codec;
  let lastPTS;
  let ticks = 0;
  let displayed = 0;
  let lastStatus = -Infinity;
  const context = side.canvas.getContext('2d', {alpha: false});
  function output(frame) {
    try {
      if (signal.aborted || side.frozen) return;
      if (frame.displayWidth * frame.displayHeight > 8388608 || frame.displayWidth > 4096) {
        side.status.textContent = '画面超过双路预览的 4K 像素预算，请改用单路预览。';
        controller.abort();
        return;
      }
      if (side.canvas.width !== frame.displayWidth || side.canvas.height !== frame.displayHeight) {
        side.canvas.width = frame.displayWidth;
        side.canvas.height = frame.displayHeight;
      }
      context.drawImage(frame, 0, 0);
      const reveal = side.canvas.hidden;
      side.canvas.hidden = false;
      displayed++;
      const pts90k = Math.round(frame.timestamp * 9 / 100);
      onFrame(pts90k);
      if (reveal) side.freezeControl?.removeAttribute('aria-disabled');
      if (!reveal && performance.now() - lastStatus < 300) return;
      lastStatus = performance.now();
      side.status.textContent = frame.displayWidth + ' × ' + frame.displayHeight + ' · ' +
        (codec.startsWith('avc1') ? 'H.264' : 'H.265') + ' · 扩展 PTS ' + pts90k + '（90 kHz） · ' + displayed + ' 帧';
    } finally {
      frame.close();
    }
  }
  try {
    const response = await fetchPreview(source, draft, '', signal, null, compareID, side.retryBusy, side.trial);
    if (signal.aborted) return;
    if (!response.ok) {
      if (response.status === 401) {
        lock('编辑码已失效，请重新登录。');
        controller.abort();
        return;
      }
      const details = await response.json().catch(() => ({}));
      throw new Error(details.error || '对比预览启动失败。');
    }
    reader = response.body.getReader();
    let chunk = new Uint8Array(0);
    async function fill(buffer) {
      let offset = 0;
      while (offset < buffer.length) {
        if (!chunk.length) {
          const result = await reader.read();
          if (result.done) throw new Error('一侧预览连接已结束。');
          chunk = result.value;
        }
        const length = Math.min(chunk.length, buffer.length - offset);
        buffer.set(chunk.subarray(0, length), offset);
        chunk = chunk.subarray(length);
        offset += length;
      }
    }
    const bytes = new Uint8Array(10);
    const header = new DataView(bytes.buffer);
    while (!signal.aborted) {
      await fill(bytes);
      const size = header.getUint32(0);
      if (!size || size > 10 * 1024 * 1024) throw new Error('对比预览帧大小异常。');
      const data = new Uint8Array(size);
      await fill(data);
      if (decoder && !await decoderReady(decoder, signal)) {
        if (signal.aborted) return;
        if (decoder.state !== 'closed') decoder.close();
        decoder = undefined;
        side.status.textContent = '双路预览解码跟不上，正在等待下一关键帧…';
      }
      const key = header.getUint8(5) === 1;
      if (!key && !decoder) continue;
      const next = key ? videoCodec(header.getUint8(4), data) : codec;
      if (!decoder || next !== codec) {
        decoder?.close();
        codec = next;
        const support = await VideoDecoder.isConfigSupported({codec});
        if (signal.aborted) return;
        if (!support.supported) throw new Error('浏览器不支持此侧的 ' + (codec.startsWith('avc1') ? 'H.264' : 'H.265') + ' 解码。');
        decoder = new VideoDecoder({output, error() {
          if (!signal.aborted) {
            side.status.textContent = '视频解码失败。';
            controller.abort();
          }
        }});
        decoder.configure({...support.config, optimizeForLatency: true});
      }
      const pts = header.getUint32(6);
      if (lastPTS === undefined) ticks = pts;
      else ticks += (pts - lastPTS) | 0;
      lastPTS = pts;
      decoder.decode(new EncodedVideoChunk({type: key ? 'key' : 'delta', timestamp: Math.round(ticks * 100 / 9), data}));
    }
  } catch (error) {
    if (!signal.aborted) {
      side.status.textContent = error.message || '此侧预览中断。';
      controller.abort();
    }
  } finally {
    if (decoder && decoder.state !== 'closed') decoder.close();
    if (reader) await reader.cancel().catch(() => {});
  }
}

async function compareFrames(source, stream, requestedDraft) {
  const draft = comparisonDraft(source, stream, requestedDraft);
  const active = comparisonTemplate(source, stream);
  const protectedOutput = hasPrivacyMask(active) || protectedTemplates.has(active?.id);
  if (hasPrivacyMask(draft) || protectedOutput) {
    const safe = hasPrivacyMask(draft) ? draft : null;
    return startPreview(safe ? source : stream, safe, stream, {privateComparison: true});
  }
  const compareID = 'cmp-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  const controller = openPreview(stream, false, source, draft);
  const {signal} = controller;
  const current = preview;
  const panel = previewPanel();
  const original = comparisonSide('原画');
  original.trial = !!draft;
  const filtered = comparisonSide(draft ? '草稿效果' : '已应用效果');
  filtered.retryBusy = true;
  const alignment = element('p', 'description');
  alignment.setAttribute('aria-live', 'polite');
  const modes = element('div', 'director-segment');
  const sides = element('div', 'comparison');
  const slider = element('input');
  slider.type = 'range';
  slider.setAttribute('aria-label', '原画显示比例');
  slider.value = '50';
  slider.oninput = () => {
    sides.style.setProperty('--split', slider.value + '%');
    slider.setAttribute('aria-valuetext', '原画 ' + slider.value + '%');
  };
  slider.oninput();
  const parallel = button('并排', () => layout(false));
  const wipe = button('滑动', () => layout(true));
  function layout(split) {
    sides.classList.toggle('split', split);
    slider.hidden = !split;
    parallel.setAttribute('aria-pressed', String(!split));
    wipe.setAttribute('aria-pressed', String(split));
  }
  layout(false);
  const state = {};
  const compat = !window.isSecureContext || !window.VideoDecoder;
  function showTiming() {
    if (compat) {
      alignment.textContent = original.frozen ? '原画已固定为静态参考。MJPEG 不携带视频 PTS。' :
        '两路 MJPEG 预览。该格式不携带视频 PTS，无法测量时间戳对齐。';
    } else if (original.frozen) {
      alignment.textContent = '静态参考 · 原画 PTS ' + state.original +
        (state.draft !== undefined ? ' · 效果 PTS ' + state.draft : ' · 等待效果画面…');
    } else updateComparisonStatus(state, alignment);
  }
  const still = button('固定原画', () => {
    if (original.canvas.hidden) return;
    original.frozen = !original.frozen;
    original.freezeRevision = (original.freezeRevision || 0) + 1;
    original.resetMJPEGTiming?.();
    still.textContent = original.frozen ? '恢复原画' : '固定原画';
    still.setAttribute('aria-pressed', String(original.frozen));
    original.section.querySelector('h3').textContent = original.frozen ? '原画 · 静态参考' : '原画';
    if (original.frozen) {
      // The rate-limited side caption may describe a frame before the click.
      if (!compat) original.status.textContent = '参考帧 · 扩展 PTS ' + state.original + '（90 kHz）';
    } else {
      // Keep keyboard focus on the toggle while the next original arrives.
      still.setAttribute('aria-disabled', 'true');
      original.canvas.hidden = true;
      original.status.textContent = '等待原画恢复…';
      delete state.original;
      delete state.draft;
    }
    showTiming();
  });
  original.freezeControl = still;
  still.setAttribute('aria-disabled', 'true');
  still.setAttribute('aria-pressed', 'false');
  modes.append(parallel, wipe, still);
  sides.append(original.section, filtered.section);
  panel.append(row(element('h2', '', source + (draft ? ' · 草稿对照' : ' · 已应用效果对照')), modes, button('关闭对照', dismissPreview)), alignment, sides, slider);
  panel.scrollIntoView({block: 'nearest'});
  showTiming();
  let lastUpdate;
  let timingFrame;
  signal.addEventListener('abort', () => {
    if (timingFrame !== undefined) cancelAnimationFrame(timingFrame);
  }, {once: true});
  function monitor(name, pts90k) {
    const first = state[name] === undefined;
    state[name] = pts90k;
    if (state.original === undefined || state.draft === undefined) return;
    // Report the initial pair immediately. For later samples, combine both
    // decoders' updates in one paint instead of reporting the previous peer frame.
    const now = performance.now();
    if (lastUpdate === undefined) {
      lastUpdate = now;
      return showTiming();
    }
    if (!first && now - lastUpdate < 300) return;
    if (timingFrame !== undefined) return;
    lastUpdate = now;
    timingFrame = requestAnimationFrame(() => {
      timingFrame = undefined;
      showTiming();
    });
  }
  async function consume(input, spec, side, name, link) {
    try {
      if (compat) await startMJPEGPreview(input, side.canvas, side.status, link.controller, spec, null, compareID, side);
      else await compareWebCodecsStream(input, spec, side, link.controller.signal, link.controller, pts => monitor(name, pts), compareID);
    } finally {
      link.unlink();
      if (!signal.aborted && name === 'original') {
        // A source ending closes both readers. Leave the reason and the close
        // button, never a pair of stale frames or an editable frozen reference.
        cancelPreviewRefresh();
        current.draft = null;
        current.comparison = undefined;
        controller.abort();
        modes.remove();
        sides.remove();
        slider.remove();
        alignment.textContent = '对照已停止。' + original.status.textContent;
      } else if (!signal.aborted && right === link) {
        filtered.canvas.hidden = true;
        delete state.draft;
        if (!compat) showTiming();
      }
    }
  }
  let right;
  // Keep the camera subscription and left decoder while only replacing the draft.
  async function replaceDraft(next) {
    const prior = right;
    const link = linkedPreviewController(signal);
    right = link;
    current.draft = next;
    current.draftKey = JSON.stringify(next);
    if (prior) {
      prior.controller.abort();
      filtered.canvas.hidden = true;
      filtered.status.textContent = '正在应用草稿，等待关键帧…';
      delete state.draft;
      if (!compat) showTiming();
      await waitForPreviewRelease(link.controller.signal, 180);
    }
    if (link.controller.signal.aborted || current !== preview) return link.unlink();
    await consume(next ? source : current.stream, next, filtered, 'draft', link);
  }
  current.comparison = replaceDraft;
  await Promise.all([consume(source, null, original, 'original', linkedPreviewController(signal)), replaceDraft(draft)]);
}

function stopPreview() {
  cancelPreviewRefresh();
  downloadShot?.abort();
  downloadShot = undefined;
  preview?.controller.abort();
  preview = undefined;
  if (player) {
    player.hidden = true;
    player.replaceChildren();
  }
}

// Recover profile_tier_level from the HEVC SPS. ISO 14496-15 writes the
// compatibility flags in reverse bit order in the codecs parameter.
function hevcCodec(data, start) {
  const rbsp = [];
  let zeros = 0;
  for (let i = start; i < data.length && rbsp.length < 13; i++) {
    if (zeros >= 2 && data[i] === 3) {
      zeros = 0;
      continue;
    }
    rbsp.push(data[i]);
    zeros = data[i] === 0 ? zeros + 1 : 0;
  }
  if (rbsp.length < 13) throw new Error('H.265 SPS 参数不完整。');
  const profile = rbsp[1];
  const space = ['', 'A', 'B', 'C'][profile >> 6];
  let compatibility = 0;
  for (let i = 0; i < 32; i++) {
    if (rbsp[2 + (i >> 3)] & (128 >> (i % 8))) compatibility += 2 ** i;
  }
  const hex = value => value.toString(16).toUpperCase();
  const constraints = rbsp.slice(6, 12);
  while (constraints.at(-1) === 0) constraints.pop();
  return ['hev1', space + (profile & 31), hex(compatibility), (profile & 32 ? 'H' : 'L') + rbsp[12],
    ...constraints.map(v => hex(v).padStart(2, '0'))].join('.');
}

// Both codecs arrive as Annex B, with updated parameter sets on keyframes.
function videoCodec(type, data) {
  if (type !== 1 && type !== 2) throw new Error('未知视频编码。');
  for (let i = 3; i + 3 < data.length; i++) {
    if (data[i - 3] || data[i - 2] || data[i - 1] !== 1) continue;
    if (type === 2) {
      if ((data[i] >> 1 & 63) === 33) return hevcCodec(data, i + 2);
      continue;
    }
    if ((data[i] & 31) !== 7) continue;
    const bytes = Array.from(data.subarray(i + 1, i + 4));
    return 'avc1.' + bytes.map(b => b.toString(16).padStart(2, '0')).join('');
  }
  throw new Error('关键帧缺少 SPS 参数。');
}

async function startPreview(source, draftFilter = null, identity = source, options = null) {
  const panel = previewPanel();
  const draft = draftFilter ? structuredClone(draftFilter) : null;
  const draftKey = draft ? JSON.stringify(draft) : '';
  const history = options?.history ? {seconds: options.history.seconds, offsetSeconds: options.history.offsetSeconds || 0} : null;
  const historyKey = history ? JSON.stringify(history) : '';
  const privateComparison = Boolean(options?.privateComparison);
  if (preview?.identity === identity && preview.live && preview.draftKey === draftKey && preview.historyKey === historyKey && !preview.controller.signal.aborted) {
    if (preview.privateComparison !== privateComparison) {
      preview.privateComparison = privateComparison;
      updatePrivacyNotice();
      panel.dispatchEvent(new Event('previewchange'));
    }
    panel.scrollIntoView({block: 'nearest'});
    return;
  }
  function updatePrivacyNotice() {
    if (privateComparison) panel.prepend(element('p', 'alert preview-privacy', '此模板含隐私处理，已隐藏原画侧。仅显示受保护的画面。'));
    else panel.querySelector('.preview-privacy')?.remove();
  }
  const controller = openPreview(identity, true, source, draft, privateComparison);
  // One media request can alternate between protected comparison and live.
  // Reopening a decoder must follow the current mode, not the initial click.
  const session = preview;
  session.compatibility = options?.compatibility;
  if (privateComparison) updatePrivacyNotice();
  preview.draftKey = draftKey;
  preview.history = history;
  preview.historyKey = historyKey;
  const canvas = element('canvas');
  const historyLabel = history ? '历史回放 · 回看 ' + history.offsetSeconds + ' 秒' : '';
  const info = element('p', 'description', history ? historyLabel + ' · 等待历史关键帧…' : draft ? '临时草稿预览，不保存配置也不改变正式输出 · 等待可解码的关键帧…' : '等待可解码的关键帧…');
  info.setAttribute('aria-live', 'polite');
  info.setAttribute('aria-atomic', 'true');
  const shot = button('截图', async () => {
    if (draft || history) {
      canvas.toBlob(blob => {
        if (blob) download(blob, 'streambridge-' + source.replace('/', '-') + '-preview.jpg');
        else message('当前画面无法生成截图。', 'error');
      }, 'image/jpeg', 0.92);
      return;
    }
    const controller = new AbortController();
    downloadShot = controller;
    shot.disabled = true;
    shot.textContent = '正在截图…';
    try {
      const image = await request('snapshot?source=' + encodeURIComponent(source), controller.signal);
      if (shot.isConnected) download(image, 'streambridge-' + source.replace('/', '-') + '.jpg');
    } catch (error) {
      if (!shot.isConnected) return;
      if (error.status === 401) lock('编辑码已失效，请重新登录。');
      else message(error.message, 'error');
    } finally {
      if (downloadShot === controller) downloadShot = undefined;
      shot.disabled = false;
      shot.textContent = '截图';
    }
  });
  const actions = row(shot, button('停止预览', options?.onClose || dismissPreview));
  const heading = row(element('h2', '', source + (history ? ' · 历史预览' : draft ? ' · 草稿效果预览' : ' · 实时预览')), actions);
  panel.append(heading, canvas, info);
  canvas.hidden = true;
  options?.present?.({canvas, info, actions, heading, shot});
  const ended = () => {
    if (preview?.controller === controller) options?.onEnd?.(canvas);
  };
  if (!options?.quiet) panel.scrollIntoView({block: 'nearest'});
  if (options?.compatibility || !window.isSecureContext || !window.VideoDecoder) {
    let quality;
    if (!history) {
      quality = toggle('节省流量', compactPreview, enabled => {
        // Do not cancel a pending edit or reopen an invalidated protected draft.
        if (preview !== session || (draft && (draftRefresh !== undefined || canvas.width === 0))) return false;
        manualPreviewQuality = true;
        compactPreview = enabled;
        controller.abort();
        startPreview(source, draft, identity, {...options, privateComparison: session.privateComparison, quiet: true, switchingQuality: true});
      }, false);
      quality.title = '开启后预览最高 480 像素宽、4 帧/秒。切换会重新打开预览。';
      shot.before(quality);
      if (options?.switchingQuality) quality.querySelector('input').focus({preventScroll: true});
    }
    info.textContent = '正在启动兼容预览…';
    if (history) await startMJPEGPreview(source, canvas, info, controller, draft, history);
    else await liveMJPEGPreview(source, canvas, info, controller, draft, options?.switchingQuality, quality, options?.onFrame);
    ended();
    return;
  }
  const {signal} = controller;
  const context = canvas.getContext('2d', {alpha: false});
  const probe = element('canvas');
  probe.width = 32;
  probe.height = 18;
  const sample = probe.getContext('2d', {willReadFrequently: true});
  const motion = element('small');
  let previous, lastChange, checkedFrame = 0;
  const freeze = toggle('静止画面检测', false, enabled => {
    previous = undefined;
    motion.textContent = enabled ? '每秒比对一次预览画面' : '';
  }, false);
  const motionDetails = row(freeze, motion);
  if (options?.presentDetails) options.presentDetails(motionDetails);
  else panel.append(motionDetails);
  let decoder, codec, lastPTS, ticks = 0, displayed = 0, lastPicture = performance.now(), lastUpdate = 0;
  let switchingDecoder = false;
  const timer = setInterval(() => {
    if (freeze.querySelector('input').checked && displayed > checkedFrame) {
      checkedFrame = displayed;
      sample.drawImage(canvas, 0, 0, probe.width, probe.height);
      const pixels = sample.getImageData(0, 0, probe.width, probe.height).data;
      const moving = !previous || pixels.some((value, i) => Math.abs(value - previous[i]) > 10);
      if (moving) lastChange = performance.now();
      const quiet = Math.floor((performance.now() - lastChange) / 1000);
      motion.textContent = quiet >= 5 ? '持续出帧，采样画面已静止约 ' + quiet + ' 秒，可能是静景。' : '正在比对画面变化';
      previous = pixels;
    }
    if (!displayed && performance.now() - lastPicture > 5000) {
      info.textContent = '仍在等待首帧。请检查关键帧、滤镜素材、编码器和并发名额。';
    } else if (displayed && performance.now() - lastPicture > 3000) {
      if (freeze.querySelector('input').checked) motion.textContent = '暂停比对，等待新帧';
      info.textContent = '最近 ' + Math.floor((performance.now() - lastPicture) / 1000) + ' 秒未显示新帧，正在等待视频恢复…';
    }
  }, 1000);
  function output(frame) {
    try {
      if (signal.aborted) return;
      if (canvas.width !== frame.displayWidth || canvas.height !== frame.displayHeight) {
        canvas.width = frame.displayWidth;
        canvas.height = frame.displayHeight;
      }
      context.drawImage(frame, 0, 0);
      canvas.hidden = false;
      displayed++;
      lastPicture = performance.now();
      options?.onFrame?.(canvas, lastPicture);
      if (displayed > 1 && lastPicture - lastUpdate < 250) return;
      lastUpdate = lastPicture;
      info.textContent = `${canvas.width} × ${canvas.height} · ${codec.startsWith('avc1') ? 'H.264' : 'H.265'} · 已显示 ${displayed} 帧`;
    } finally {
      frame.close();
    }
  }
  async function decode(header, data) {
    const key = header.getUint8(5) === 1;
    if (decoder && !await decoderReady(decoder, signal)) {
      if (signal.aborted) return;
      if (decoder.state !== 'closed') decoder.close();
      decoder = undefined;
      info.textContent = '浏览器解码较慢，等待下一关键帧…';
    }
    if (!key && !decoder) return;
    const next = key ? videoCodec(header.getUint8(4), data) : codec;
    if (!decoder || next !== codec) {
      decoder?.close();
      codec = next;
      const support = await VideoDecoder.isConfigSupported({codec});
      if (signal.aborted) return;
      if (!support.supported) return useCompatibility();
      decoder = new VideoDecoder({output, error() {
        if (!signal.aborted) useCompatibility();
      }});
      decoder.configure({...support.config, optimizeForLatency: true});
    }
    const pts = header.getUint32(6);
    // Signed 32-bit delta extends the RTP clock through wrap and allows B frames.
    if (lastPTS !== undefined) ticks += (pts - lastPTS) | 0;
    lastPTS = pts;
    decoder.decode(new EncodedVideoChunk({type: key ? 'key' : 'delta', timestamp: Math.round(ticks * 100 / 9), data}));
  }
  function useCompatibility() {
    switchingDecoder = true;
    // A pending edit owns the next request. Keep the fallback for that draft
    // instead of reopening the old one and cancelling its replacement.
    session.compatibility = true;
    controller.abort();
    info.textContent = '浏览器解码不可用，正在切换到兼容预览…';
    if (preview !== session || draftRefresh !== undefined) return;
    draftRefresh = setTimeout(() => {
      draftRefresh = undefined;
      if (preview === session && !document.hidden) {
        startPreview(source, draft, identity, {...options, history, privateComparison: session.privateComparison, compatibility: true, quiet: true});
      }
    }, 350);
  }
  try {
    const response = await fetchPreview(source, draft, '', signal, history);
    if (signal.aborted) return;
    if (response.status === 204) {
      info.textContent = historyLabel + ' · 此时间范围没有可解码的历史关键帧。';
      return;
    }
    if (!response.ok) {
      if (response.status === 401) return lock('编辑码已失效，请重新登录。');
      const details = await response.json().catch(() => ({}));
      throw new Error(details.error || '预览启动失败。');
    }
    const reader = response.body.getReader();
    let chunk = new Uint8Array(0);
    async function fill(buffer) {
      let offset = 0;
      while (offset < buffer.length) {
        if (!chunk.length) {
          const result = await reader.read();
          if (result.done) {
            if (history && offset === 0) return false;
            throw new Error(history ? '历史片段不完整。' : '预览已结束，可重新打开。');
          }
          chunk = result.value;
        }
        const length = Math.min(chunk.length, buffer.length - offset);
        buffer.set(chunk.subarray(0, length), offset);
        chunk = chunk.subarray(length);
        offset += length;
      }
      return true;
    }
    const bytes = new Uint8Array(10);
    const header = new DataView(bytes.buffer);
    while (!signal.aborted) {
      if (!await fill(bytes)) {
        if (decoder?.state === 'configured') await decoder.flush();
        info.textContent = historyLabel + ' · 历史片段结束 · 已显示 ' + displayed + ' 帧';
        return;
      }
      const size = header.getUint32(0);
      if (!size || size > 10 * 1024 * 1024) throw new Error('预览帧大小异常。');
      const data = new Uint8Array(size);
      await fill(data);
      if (!signal.aborted) await decode(header, data);
    }
  } catch (error) {
    if (!signal.aborted) info.textContent = error.message || '预览连接中断。';
  } finally {
    clearInterval(timer);
    controller.abort();
    if (decoder && decoder.state !== 'closed') decoder.close();
    if (!switchingDecoder) ended();
  }
}

function waitForPreviewRelease(signal, milliseconds) {
  if (signal.aborted) return Promise.resolve();
  return new Promise(resolve => {
    const timer = setTimeout(finish, milliseconds);
    function finish() {
      clearTimeout(timer);
      signal.removeEventListener('abort', finish);
      resolve();
    }
    signal.addEventListener('abort', finish, {once: true});
  });
}

async function fetchPreview(source, draft, format, signal, history = null, compareID = '', retryBusy = false, trial = false) {
  if (history) {
    const requestedFormat = format === 'mjpeg' ? 'mjpeg' : 'preview';
    const query = '?source=' + encodeURIComponent(source) + '&seconds=' + encodeURIComponent(history.seconds) +
      '&offset_seconds=' + encodeURIComponent(history.offsetSeconds || 0) + '&format=' + requestedFormat;
    return fetch('/api/source-history/replay' + query, {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
    });
  }
  const quality = format === 'mjpeg' && !compareID && compactPreview ? '&quality=compact' : '';
  const query = format ? '&format=' + encodeURIComponent(format) + quality : '';
  const comparison = compareID ? '&compare_id=' + encodeURIComponent(compareID) : '';
  const options = {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal};
  if (draft) {
    options.method = 'POST';
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify({source, filter: draft});
  }
  const url = '/api/preview?source=' + encodeURIComponent(source) + query + comparison + (trial ? '&trial=1' : '');
  const response = await fetch(url, options);
  if (!retryBusy || response.status !== 429 || response.headers.get('Retry-After') !== '1') return response;
  // Browser abort can precede the gateway reaping the old decoder.
  await response.body?.cancel().catch(() => {});
  await waitForPreviewRelease(signal, 1000);
  return fetch(url, options);
}

class PreviewTransportError extends Error {}

function mjpegReader(reader) {
  let buffer = new Uint8Array(0);
  let offset = 0;
  const scratch = new Uint8Array(8192);
  const decoder = new TextDecoder();
  async function refill(message) {
    while (offset === buffer.length) {
      let result;
      try {
        result = await reader.read();
      } catch (error) {
        if (error instanceof TypeError) throw new PreviewTransportError(message);
        throw error;
      }
      if (result.done) throw new PreviewTransportError(message);
      buffer = result.value;
      offset = 0;
    }
  }
  async function line() {
    let size = 0;
    for (;;) {
      if (offset === buffer.length) await refill('兼容预览连接中断，请重新打开。');
      const newline = buffer.indexOf(10, offset);
      const end = newline < 0 ? buffer.length : newline;
      const length = end - offset;
      if (size + length > scratch.length) throw new Error('兼容预览头部过长。');
      scratch.set(buffer.subarray(offset, end), size);
      size += length;
      offset = end;
      if (newline < 0) continue;
      offset++;
      if (!size || scratch[size - 1] !== 13) throw new Error('兼容预览行分隔符无效。');
      return decoder.decode(scratch.subarray(0, size - 1));
    }
  }
  async function exact(length) {
    if (offset === buffer.length) await refill('兼容预览帧不完整。');
    if (buffer.length - offset >= length) {
      offset += length;
      return buffer.subarray(offset - length, offset);
    }
    const value = new Uint8Array(length);
    let copied = 0;
    while (copied < length) {
      if (offset === buffer.length) await refill('兼容预览帧不完整。');
      const amount = Math.min(length - copied, buffer.length - offset);
      value.set(buffer.subarray(offset, offset + amount), copied);
      offset += amount;
      copied += amount;
    }
    return value;
  }
  return {line, exact};
}

// Keep one logical preview while retiring each stalled HTTP reader before
// acquiring the next one. Draft requests always carry the same filter.
async function liveMJPEGPreview(source, canvas, info, controller, draft, switchingQuality = false, quality = null, onFrame) {
  const {signal} = controller;
  try {
    let attempt = 0;
    while (!signal.aborted) {
      const connection = new AbortController();
      const stop = () => connection.abort();
      signal.addEventListener('abort', stop, {once: true});
      let retry;
      try {
        const adaptive = quality && !manualPreviewQuality;
        retry = await startMJPEGPreview(source, canvas, info, connection, draft, null, '', null, true, switchingQuality, adaptive, onFrame);
      } finally {
        signal.removeEventListener('abort', stop);
      }
      if (!retry || signal.aborted || document.hidden) return;
      // The old reader is closed. Keep the canvas and any remaining retry budget.
      if (retry === 'compact') {
        if (draftRefresh !== undefined || (draft && canvas.width === 0)) return;
        compactPreview = true;
        quality.querySelector('input').checked = true;
        quality.after(element('small', 'description', '收帧较慢，已自动节省流量'));
        info.textContent = '正在切换预览清晰度…';
        switchingQuality = true;
        continue;
      }
      switchingQuality = false;
      if (attempt === 3) {
        info.textContent += ' · 重连已达上限，请重新打开预览。';
        return;
      }
      info.textContent += ' · 正在重连（' + (attempt + 1) + '/3）';
      await new Promise(resolve => {
        // A clean live boundary after decoded video means the server has
        // ended the segment. Give it a short release window on the first
        // switch only. Network failures and empty streams use full backoff.
        const delay = retry === 'segment' && attempt === 0 ? 250 : 1000 * 2 ** attempt;
        const timer = setTimeout(finish, delay);
        function finish() {
          clearTimeout(timer);
          signal.removeEventListener('abort', finish);
          resolve();
        }
        signal.addEventListener('abort', finish, {once: true});
      });
      attempt++;
    }
  } finally {
    controller.abort();
  }
}

async function startMJPEGPreview(source, canvas, info, controller, draft = null, history = null, compareID = '', side = null, recover = false, switchingQuality = false, adaptive = false, onFrame, open) {
  const {signal} = controller;
  let reader;
  let frames = 0;
  let changed = 0;
  let completed = false;
  let stalled = false;
  let connecting = true;
  let congested = adaptive && previewCongestion();
  const slowTransferMs = 3500;
  let readingJPEG;
  const canSwitch = adaptive && !compactPreview;
  let previewID;
  let feedbackAt;
  let reducedRate = false;
  let feedbackFailed = false;
  let previewMode = 'MJPEG 兼容预览';
  // Compact views have no smaller image to switch to. Request a lower
  // sending rate once, even if a partial JPEG is still arriving.
  function reduceRate() {
    if (!previewID || reducedRate || feedbackAt !== undefined || signal.aborted) return;
    feedbackAt = performance.now();
    fetch('/api/preview/rate', {
      method: 'POST', signal, cache: 'no-store', redirect: 'error',
      headers: {Authorization: 'Bearer ' + editCode, 'X-Preview-ID': previewID}
    }).then(reply => { feedbackFailed = !reply.ok; }).catch(() => { feedbackFailed = true; });
  }
  let lastPicture = performance.now();
  let longestGap = 0;
  let timing = '';
  let lastReceive;
  function summary() {
    return canvas.width + ' × ' + canvas.height + ' · ' + previewMode + ' · 已显示 ' + frames +
      ' 帧 · 画面变化 ' + changed + ' 次 · 最长间隔 ' + longestGap + ' ms' + (reducedRate ? ' · 已降低预览帧率' : '') + timing;
  }
  function tailSummary() {
    if (!frames || side?.frozen || lastReceive === undefined) return '';
    const tail = Math.floor(performance.now() - lastPicture);
    return tail >= 3000 ? ' · 末帧后等待 ' + tail + ' ms' : '';
  }
  // A pause can begin and end while the reader is waiting for a frame.
  // Reset at the UI transition even when no JPEG arrived during the pause.
  function resetTiming() {
    lastReceive = undefined;
    lastPicture = performance.now();
  }
  if (side) side.resetMJPEGTiming = resetTiming;
  const timer = setInterval(() => {
    if (signal.aborted || side?.frozen) return;
    const elapsed = Math.floor((performance.now() - lastPicture) / 1000);
    if (!frames && elapsed >= 5) info.textContent = previewMode + ' · 仍在等待首帧，请检查输入、关键帧和预览解码器。';
    if (frames && elapsed >= 3) info.textContent = summary() + ' · 最近 ' + elapsed + ' 秒未显示新帧，正在等待视频恢复…';
    // A partial JPEG proves the decoder has already produced a picture.
    // Waiting for an IDR or a slow source alone must not cause a switch.
    if (adaptive && readingJPEG !== undefined && performance.now() - readingJPEG >= slowTransferMs &&
        !document.hidden && draftRefresh === undefined) {
      if (canSwitch) {
        stalled = 'compact';
        controller.abort();
        return;
      }
      reduceRate();
    }
    if (recover && elapsed >= (frames ? 10 : 30)) {
      stalled = true;
      info.textContent = frames ? summary() + tailSummary() : previewMode + ' · 等待首帧超时';
      controller.abort();
    }
  }, 1000);
  try {
    const response = open ? await open(signal) : await fetchPreview(source, draft, 'mjpeg', signal, history, compareID, side?.retryBusy, side?.trial);
    connecting = false;
    if (signal.aborted) return stalled;
    if (response.status === 204) {
      info.textContent = '此时间范围没有可解码的历史关键帧。';
      return;
    }
    if (!response.ok) {
      if (response.status === 401) return lock('编辑码已失效，请重新登录。');
      const details = await response.json().catch(() => ({}));
      // The old HTTP request can be gone before its decoder has exited.
      // Only retry an explicit one-second slot release once on a switch.
      if (switchingQuality && response.status === 429 && response.headers.get('Retry-After') === '1') {
        info.textContent = '正在释放上一条预览';
        return true;
      }
      throw new Error(details.error || '兼容预览启动失败。');
    }
    const contentType = response.headers.get('content-type') || '';
    const match = contentType.match(/^multipart\/x-mixed-replace;\s*boundary=(?:"([^"]+)"|([^;\s]+))/i);
    if (!match) throw new Error('服务器没有返回 MJPEG 预览流。');
    const boundary = '--' + (match[1] || match[2]);
    // A stream may carry fewer pictures than its sampling profile allows.
    // Older gateways omit the cap, so do not infer it from the request.
    const maxFPS = response.headers.get('X-Preview-Max-Fps');
    if (/^[1-9][0-9]?$/.test(maxFPS)) {
      previewMode += ' · 预览上限 ' + maxFPS + ' 帧/秒';
      info.textContent = previewMode + ' · 等待首帧…';
    }
    previewID = response.headers.get('X-Preview-ID');
    reader = response.body.getReader();
    const {line, exact} = mjpegReader(reader);
    const context = canvas.getContext('2d', {alpha: false});
    const probe = element('canvas');
    probe.width = 32;
    probe.height = 18;
    const sample = probe.getContext('2d', {willReadFrequently: true});
    let previous;
    let lastUpdate = 0;
    let firstPart = true;
    while (!signal.aborted) {
      // multipart.Writer emits the separator only when the next part starts.
      if (!firstPart && await line() !== '') throw new Error('兼容预览帧分隔符无效。');
      firstPart = false;
      const current = await line();
      if (current === boundary + '--') {
        completed = true;
        if (recover && response.headers.get('X-StreamBridge-Preview') === 'live') {
          if (!frames) info.textContent = '预览在首帧前结束';
          return frames ? 'segment' : true;
        }
        return;
      }
      if (current !== boundary) throw new Error('兼容预览边界无效。');
      const headers = new Map();
      let headerBytes = 0;
      for (;;) {
        const header = await line();
        headerBytes += header.length + 2;
        if (headerBytes > 8192) throw new Error('兼容预览头部过长。');
        if (!header) break;
        const colon = header.indexOf(':');
        if (colon < 1) throw new Error('兼容预览头部无效。');
        const name = header.slice(0, colon).trim().toLowerCase();
        if (headers.has(name)) throw new Error('兼容预览头部重复。');
        headers.set(name, header.slice(colon + 1).trim());
      }
      const length = Number(headers.get('content-length'));
      if (headers.get('content-type')?.toLowerCase() !== 'image/jpeg' || !Number.isSafeInteger(length) || length < 1 || length > 8 * 1024 * 1024) {
        throw new Error('兼容预览帧大小或类型无效。');
      }
      readingJPEG = performance.now();
      const jpeg = await exact(length);
      const received = performance.now();
      const transfer = received - readingJPEG;
      const headerWait = readingJPEG - lastPicture;
      readingJPEG = undefined;
      if (signal.aborted) return stalled;
      if (side?.frozen) {
        lastReceive = undefined;
        lastPicture = received;
        continue;
      }
      // A complete late frame can still be displayed while the lower-rate
      // decoder starts. Never discard the only picture received so far.
      const slowTransfer = transfer >= slowTransferMs || Number(headers.get('x-previous-write-ms')) >= slowTransferMs;
      // Wait for the server's first reduced-rate JPEG before judging the new
      // cadence. Frames already buffered by HTTP still have the old rate.
      if (!reducedRate && headers.get('x-preview-rate') === 'reduced') {
        reducedRate = true;
        congested = adaptive && previewCongestion();
      } else if (!slowTransfer && congested && lastReceive !== undefined && !document.hidden && draftRefresh === undefined &&
                 congested(received - lastReceive, Number(headers.get('x-frame-gap-ms')), Number(headers.get('x-previous-write-ms')))) {
        if (canSwitch && (!previewID || reducedRate || feedbackFailed || received - feedbackAt >= 5000)) return 'compact';
        reduceRate();
      }
      const revision = side?.freezeRevision;
      const bitmap = await createImageBitmap(new Blob([jpeg], {type: 'image/jpeg'}));
      try {
        if (signal.aborted) return stalled;
        if (side?.frozen || revision !== side?.freezeRevision) {
          lastReceive = undefined;
          lastPicture = performance.now();
          continue;
        }
        if (canvas.width !== bitmap.width || canvas.height !== bitmap.height) {
          canvas.width = bitmap.width;
          canvas.height = bitmap.height;
        }
        context.drawImage(bitmap, 0, 0);
      } finally {
        bitmap.close();
      }
      const reveal = canvas.hidden;
      canvas.hidden = false;
      if (reveal) side?.freezeControl?.removeAttribute('aria-disabled');
      frames++;
      sample.drawImage(canvas, 0, 0, probe.width, probe.height);
      const pixels = sample.getImageData(0, 0, probe.width, probe.height).data;
      if (previous && pixels.some((value, index) => Math.abs(value - previous[index]) > 10)) changed++;
      previous = pixels;
      const now = performance.now();
      onFrame?.(canvas, now);
      const gap = Math.round(now - lastPicture);
      if (lastReceive !== undefined && gap > longestGap) {
        longestGap = gap;
        const sourceGap = headers.get('x-frame-gap-ms');
        const previousWrite = headers.get('x-previous-write-ms');
        const previousRead = headers.get('x-previous-read-ms');
        const processing = headers.get('x-decoder-processing-ms');
        const queue = headers.get('x-decoder-queue-ms');
        const stage = /^\d{1,12}$/.test(processing) && /^\d{1,12}$/.test(queue)
          ? '接收至 PS ' + processing + ' ms，预览排队 ' + queue + ' ms，' : '';
        const reading = /^\d{1,12}$/.test(previousRead) ? '前帧读取 ' + previousRead + ' ms，' : '';
        const gateway = /^\d{1,12}$/.test(sourceGap) && /^\d{1,12}$/.test(previousWrite)
          ? '网关间隔 ' + sourceGap + ' ms，前帧写出 ' + previousWrite + ' ms，' : '';
        const pipe = ['frames', 'gap-ms', 'write-ms', 'key-bytes'].map(key => headers.get('x-decoder-' + key));
        const [count, inputGap, write, keyBytes] = pipe;
        const decoder = pipe.every(value => /^\d{1,12}$/.test(value))
          ? '送解码器 ' + count + ' 帧，最大送帧间隔 ' + inputGap + ' ms，管道写入 ' + write + ' ms，' +
            (Number(keyBytes) ? '关键帧 ' + Math.ceil(Number(keyBytes) / 1024) + ' KiB，' : '') : '';
        timing = '（' + stage + decoder + reading + gateway + '收帧间隔 ' + Math.round(received - lastReceive) +
          ' ms，等待帧头 ' + Math.round(headerWait) + ' ms，读取图像 ' + Math.round(transfer) +
          ' ms，解码绘制 ' + Math.round(now - received) + ' ms）';
      }
      lastReceive = received;
      lastPicture = now;
      if (frames === 1 || reveal || now - lastUpdate >= 250) {
        info.textContent = summary();
        lastUpdate = now;
      }
      if (adaptive && slowTransfer && !document.hidden && draftRefresh === undefined) {
        if (canSwitch) return 'compact';
        reduceRate();
      }
    }
  } catch (error) {
    if (!signal.aborted) {
      if (error.status === 401) lock('编辑码已失效，请重新登录。');
      else info.textContent = (frames ? summary() + tailSummary() + ' · ' : '') + (error.message || '兼容预览连接中断。');
    }
    // Fetch and ReadableStream report transport failures as TypeError.
    // HTTP rejections, decoder errors and malformed frames are terminal.
    const transportFailure = error instanceof PreviewTransportError || connecting && error instanceof TypeError;
    return stalled || recover && !signal.aborted && transportFailure;
  } finally {
    clearInterval(timer);
    if (side?.resetMJPEGTiming === resetTiming) delete side.resetMJPEGTiming;
    if (completed && !signal.aborted && frames > 0) {
      info.textContent = summary() + tailSummary() + ' · ' +
        (history ? '历史片段结束' : '连接结束');
    }
    controller.abort();
    if (reader) await reader.cancel().catch(() => {});
  }
}
