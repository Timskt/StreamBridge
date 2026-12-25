"use strict";

let preview;
let player;
let downloadShot;

function previewPanel(stream) {
  if (preview && stream !== undefined && stream !== preview.identity) stopPreview();
  if (!player) {
    player = element('section', 'panel');
    player.id = 'video-preview';
    player.hidden = true;
  }
  return player;
}

function openPreview(identity, live, source = identity, draft = null) {
  stopPreview();
  const controller = new AbortController();
  preview = {stream: identity, identity, source, sourceID: source.split('/')[0], screen, live, controller, draft};
  player.hidden = false;
  return controller;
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
  if (screen !== 'filters' || typeof draftFilterPreview !== 'function') return null;
  const filter = comparisonTemplate(source, stream);
  if (!filter) return null;
  const scene = filter.scenes?.[sceneIndex];
  return draftFilterPreview(filter, scene?.layers || []);
}

function hasPrivacyMask(filter) {
  if (!filter) return false;
  const layers = [...(filter.layers || []), ...(filter.scenes || []).flatMap(scene => scene.layers || []),
    ...(filter.director_scenes || []).flatMap(scene => scene.layers || [])];
  return layers.some(layer => layer.type === 'mask' && !layer.disabled);
}

function linkedPreviewController(parentSignal) {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (parentSignal.aborted) abort();
  else parentSignal.addEventListener('abort', abort, {once: true});
  return {controller, unlink: () => parentSignal.removeEventListener('abort', abort)};
}

function comparisonSide(title) {
  const section = element('section', 'panel');
  section.setAttribute('aria-label', title);
  section.style.flex = '1 1 300px';
  section.style.minWidth = '0';
  const heading = element('h3', '', title);
  const canvas = element('canvas');
  canvas.width = 640;
  canvas.height = 360;
  canvas.hidden = true;
  const status = element('p', 'description', '正在连接…');
  status.setAttribute('aria-live', 'polite');
  section.append(heading, canvas, status);
  return {section, canvas, status};
}

function updateComparisonStatus(state, alignment) {
  if (!state.original || !state.draft) {
    alignment.textContent = '等待两路预览帧。';
    return;
  }
  const wrap = 0x100000000;
  let delta = state.draft.pts90k - state.original.pts90k;
  delta = ((delta + wrap / 2) % wrap + wrap) % wrap - wrap / 2;
  const milliseconds = delta / 90;
  const relation = Math.abs(delta) <= 4500 ? 'PTS 接近' : 'PTS 存在偏差';
  const sign = milliseconds > 0 ? '+' : '';
  alignment.textContent = '并行实时流 · 原画 PTS ' + state.original.pts90k + ' · 草稿 PTS ' + state.draft.pts90k +
    ' · 估计偏差 ' + sign + milliseconds.toFixed(1) + ' ms · ' + relation + '。时间戳接近不代表像素内容完全相同。';
}

async function compareWebCodecsStream(source, draft, side, signal, controller, onFrame, compareID) {
  let reader;
  let decoder;
  let codec;
  let lastPTS;
  let ticks = 0;
  let displayed = 0;
  const context = side.canvas.getContext('2d', {alpha: false});
  function output(frame) {
    try {
      if (signal.aborted) return;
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
      side.canvas.hidden = false;
      displayed++;
      const pts90k = Math.round(frame.timestamp * 9 / 100);
      side.status.textContent = frame.displayWidth + ' × ' + frame.displayHeight + ' · ' +
        (codec.startsWith('avc1') ? 'H.264' : 'H.265') + ' · 扩展 PTS ' + pts90k + '（90 kHz） · ' + displayed + ' 帧';
      onFrame({width: frame.displayWidth, height: frame.displayHeight, codec, pts90k});
    } finally {
      frame.close();
    }
  }
  try {
    const response = await fetchPreview(source, draft, '', signal, null, compareID);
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
      if (decoder && decoder.decodeQueueSize > 2) {
        decoder.close();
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
    decoder?.close();
    if (reader) await reader.cancel().catch(() => {});
  }
}

async function compareFrames(source, stream, requestedDraft) {
  const draft = comparisonDraft(source, stream, requestedDraft);
  const active = comparisonTemplate(source, stream);
  const identity = 'compare:' + source + ':' + stream;
  const compareID = 'cmp-' + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  const controller = openPreview(identity, false, source, draft);
  const {signal} = controller;
  const panel = previewPanel();
  panel.append(row(element('h2', '', draft ? '原画与草稿效果对照' : '原画与已应用效果对照'), button('关闭对照', stopPreview)));
  const alignment = element('p', 'description', '正在并行启动两路实时预览…');
  alignment.setAttribute('aria-live', 'polite');
  panel.append(alignment);
  const sides = element('div', 'row');
  sides.style.alignItems = 'stretch';
  const original = comparisonSide('原画');
  const filtered = comparisonSide(draft ? '草稿效果' : '已应用效果');
  sides.append(original.section, filtered.section);
  panel.append(sides);
  panel.scrollIntoView({block: 'nearest'});

  if (hasPrivacyMask(active) && draft && !hasPrivacyMask(draft)) {
    const safePreview = startPreview(source, active, stream);
    player.prepend(element('p', 'alert', '草稿尝试移除当前隐私遮罩。为避免显示未遮挡画面，已阻止原画与草稿对照，仅预览当前受遮罩保护的输出。'));
    return safePreview;
  }
  if (hasPrivacyMask(draft) || hasPrivacyMask(active)) {
    const safePreview = startPreview(source, draft || active, stream);
    player.prepend(element('p', 'alert', '当前模板包含隐私遮罩。为避免浏览器显示未遮挡原画，已隐藏原画侧，仅运行遮罩后的预览。'));
    return safePreview;
  }

  if (!window.isSecureContext || !window.VideoDecoder) {
    alignment.textContent = 'HTTP 局域网兼容模式使用两路实时 MJPEG。该格式不携带视频 PTS，无法测量时间戳对齐或确认同帧。';
    const originalController = linkedPreviewController(signal);
    const filteredController = linkedPreviewController(signal);
    await Promise.all([
      startMJPEGPreview(source, original.canvas, original.status, originalController.controller, null, null, compareID),
      startMJPEGPreview(source, filtered.canvas, filtered.status, filteredController.controller, draft, null, compareID)
    ]);
    originalController.unlink();
    filteredController.unlink();
    return;
  }

  const state = {};
  const update = (name, frame) => {
    state[name] = frame;
    updateComparisonStatus(state, alignment);
  };
  alignment.textContent = '两路并行解码中。对齐偏差按各自解码帧的 90 kHz PTS 估算，不代表像素内容完全相同。';
  await Promise.all([
    compareWebCodecsStream(source, null, original, signal, controller, frame => update('original', frame), compareID),
    compareWebCodecsStream(source, draft, filtered, signal, controller, frame => update('draft', frame), compareID)
  ]);
}

function stopPreview() {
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
  if (preview?.identity === identity && preview.live && preview.draftKey === draftKey && preview.historyKey === historyKey && !preview.controller.signal.aborted) {
    panel.scrollIntoView({block: 'nearest'});
    return;
  }
  const controller = openPreview(identity, true, source, draft);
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
    panel.append(row(element('h2', '', source + (history ? ' · 历史预览' : draft ? ' · 草稿效果预览' : ' · 实时预览')), row(shot, button('停止预览', stopPreview))), canvas, info);
  canvas.hidden = true;
  panel.scrollIntoView({block: 'nearest'});
  if (!window.isSecureContext || !window.VideoDecoder) {
    info.textContent = '正在启动兼容预览…';
    await startMJPEGPreview(source, canvas, info, controller, draft, history);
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
  panel.append(row(freeze, motion));
  let decoder, codec, lastPTS, ticks = 0, displayed = 0, lastPicture = performance.now(), lastUpdate = 0;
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
      if (displayed > 1 && lastPicture - lastUpdate < 250) return;
      lastUpdate = lastPicture;
      info.textContent = `${canvas.width} × ${canvas.height} · ${codec.startsWith('avc1') ? 'H.264' : 'H.265'} · 已显示 ${displayed} 帧`;
    } finally {
      frame.close();
    }
  }
  async function decode(header, data) {
    const key = header.getUint8(5) === 1;
    if (decoder && decoder.decodeQueueSize > 6) {
      decoder.close();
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
      if (!support.supported) {
        throw new Error('当前浏览器不支持此视频编码。可为目标选择 H.264 滤镜输出。');
      }
      decoder = new VideoDecoder({output, error() {
        if (!signal.aborted) info.textContent = '解码失败，请检查浏览器对该视频编码的支持。';
        controller.abort();
      }});
      decoder.configure({...support.config, optimizeForLatency: true});
    }
    const pts = header.getUint32(6);
    // Signed 32-bit delta extends the RTP clock through wrap and allows B frames.
    if (lastPTS !== undefined) ticks += (pts - lastPTS) | 0;
    lastPTS = pts;
    decoder.decode(new EncodedVideoChunk({type: key ? 'key' : 'delta', timestamp: Math.round(ticks * 100 / 9), data}));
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
  }
}

async function fetchPreview(source, draft, format, signal, history = null, compareID = '') {
  if (history) {
    const requestedFormat = format === 'mjpeg' ? 'mjpeg' : 'preview';
    const query = '?source=' + encodeURIComponent(source) + '&seconds=' + encodeURIComponent(history.seconds) +
      '&offset_seconds=' + encodeURIComponent(history.offsetSeconds || 0) + '&format=' + requestedFormat;
    return fetch('/api/source-history/replay' + query, {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
    });
  }
  const query = format ? '&format=' + encodeURIComponent(format) : '';
  const comparison = compareID ? '&compare_id=' + encodeURIComponent(compareID) : '';
  const options = {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal};
  if (draft) {
    options.method = 'POST';
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify({source, filter: draft});
  }
  return fetch('/api/preview?source=' + encodeURIComponent(source) + query + comparison, options);
}

async function startMJPEGPreview(source, canvas, info, controller, draft = null, history = null, compareID = '') {
  const {signal} = controller;
  let reader;
  let frames = 0;
  let changed = 0;
  let completed = false;
  try {
    const response = await fetchPreview(source, draft, 'mjpeg', signal, history, compareID);
    if (signal.aborted) return;
    if (response.status === 204) {
      info.textContent = '此时间范围没有可解码的历史关键帧。';
      return;
    }
    if (!response.ok) {
      if (response.status === 401) return lock('编辑码已失效，请重新登录。');
      const details = await response.json().catch(() => ({}));
      throw new Error(details.error || '兼容预览启动失败。');
    }
    const contentType = response.headers.get('content-type') || '';
    const match = contentType.match(/^multipart\/x-mixed-replace;\s*boundary=(?:"([^"]+)"|([^;\s]+))/i);
    if (!match) throw new Error('服务器没有返回 MJPEG 预览流。');
    const boundary = '--' + (match[1] || match[2]);
    reader = response.body.getReader();
    let buffer = new Uint8Array(0);
    let offset = 0;
    async function byte() {
      while (offset >= buffer.length) {
        const result = await reader.read();
        if (result.done) throw new Error('兼容预览已结束，可重新打开。');
        buffer = result.value;
        offset = 0;
      }
      return buffer[offset++];
    }
    async function line(maxLength = 8192) {
      const bytes = [];
      while (bytes.length < maxLength) {
        const value = await byte();
        if (value === 10 && bytes.at(-1) === 13) {
          bytes.pop();
          return String.fromCharCode(...bytes);
        }
        bytes.push(value);
      }
      throw new Error('兼容预览头部过长。');
    }
    async function exact(length) {
      const value = new Uint8Array(length);
      let copied = 0;
      while (copied < length) {
        while (offset >= buffer.length) {
          const result = await reader.read();
          if (result.done) throw new Error('兼容预览帧不完整。');
          buffer = result.value;
          offset = 0;
        }
        const amount = Math.min(length - copied, buffer.length - offset);
        value.set(buffer.subarray(offset, offset + amount), copied);
        offset += amount;
        copied += amount;
      }
      return value;
    }
    let current = await line();
    if (current !== boundary) throw new Error('兼容预览边界无效。');
    const context = canvas.getContext('2d', {alpha: false});
    const probe = element('canvas');
    probe.width = 32;
    probe.height = 18;
    const sample = probe.getContext('2d', {willReadFrequently: true});
    let previous;
    let lastUpdate = 0;
    while (!signal.aborted && current === boundary) {
      const headers = new Map();
      let headerBytes = 0;
      for (;;) {
        const header = await line();
        headerBytes += header.length;
        if (headerBytes > 8192) throw new Error('兼容预览头部过长。');
        if (!header) break;
        const colon = header.indexOf(':');
        if (colon < 1) throw new Error('兼容预览头部无效。');
        headers.set(header.slice(0, colon).trim().toLowerCase(), header.slice(colon + 1).trim());
      }
      const length = Number(headers.get('content-length'));
      if (headers.get('content-type')?.toLowerCase() !== 'image/jpeg' || !Number.isSafeInteger(length) || length < 1 || length > 8 * 1024 * 1024) {
        throw new Error('兼容预览帧大小或类型无效。');
      }
      const jpeg = await exact(length);
      if (await line() !== '') throw new Error('兼容预览帧分隔符无效。');
      const bitmap = await createImageBitmap(new Blob([jpeg], {type: 'image/jpeg'}));
      if (signal.aborted) {
        bitmap.close();
        return;
      }
      if (canvas.width !== bitmap.width || canvas.height !== bitmap.height) {
        canvas.width = bitmap.width;
        canvas.height = bitmap.height;
      }
      context.drawImage(bitmap, 0, 0);
      bitmap.close();
      canvas.hidden = false;
      frames++;
      sample.drawImage(canvas, 0, 0, probe.width, probe.height);
      const pixels = sample.getImageData(0, 0, probe.width, probe.height).data;
      if (previous && pixels.some((value, index) => Math.abs(value - previous[index]) > 10)) changed++;
      previous = pixels;
      const now = performance.now();
      if (now - lastUpdate >= 250) {
        info.textContent = canvas.width + ' × ' + canvas.height + ' · MJPEG 兼容预览 · 已显示 ' + frames + ' 帧 · 画面变化 ' + changed + ' 次';
        lastUpdate = now;
      }
      current = await line();
      if (current === boundary + '--') {
        completed = true;
        return;
      }
    }
  } catch (error) {
    if (!signal.aborted) {
      if (error.status === 401) lock('编辑码已失效，请重新登录。');
      else info.textContent = error.message || '兼容预览连接中断。';
    }
  } finally {
    if (completed && !signal.aborted && frames > 0) {
      info.textContent = canvas.width + ' × ' + canvas.height + ' · MJPEG 兼容预览 · 已显示 ' + frames + ' 帧 · 画面变化 ' + changed + ' 次 · ' +
        (history ? '历史片段结束' : '连接结束');
    }
    controller.abort();
    if (reader) await reader.cancel().catch(() => {});
  }
}
