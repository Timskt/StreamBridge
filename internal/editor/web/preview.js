"use strict";

let preview;
let player;
let downloadShot;

function previewPanel(stream) {
  if (preview && stream !== undefined && stream !== preview.stream) stopPreview();
  if (!player) {
    player = element('section', 'panel');
    player.id = 'video-preview';
    player.hidden = true;
  }
  return player;
}

function openPreview(stream, live) {
  stopPreview();
  const controller = new AbortController();
  preview = {stream, screen, live, controller};
  player.hidden = false;
  return controller;
}

async function compareFrames(source, stream) {
  const panel = previewPanel();
  const controller = openPreview(stream, false);
  const {signal} = controller;
  const info = element('p', 'description', '正在依次抓取原画和已应用效果的关键帧…');
  info.setAttribute('aria-live', 'polite');
  panel.append(row(element('h2', '', '原画与效果对比'), button('关闭对比', stopPreview)), info);
  panel.scrollIntoView({block: 'nearest'});
  const bitmaps = [];
  signal.addEventListener('abort', () => bitmaps.forEach(image => image.close()));
  try {
    for (const id of [source, stream]) {
      const image = await createImageBitmap(await request('snapshot?source=' + encodeURIComponent(id), signal));
      if (signal.aborted) return image.close();
      bitmaps.push(image);
    }
    const canvas = element('canvas');
    const ctx = canvas.getContext('2d');
    canvas.width = Math.min(bitmaps[0].width, 1280);
    canvas.height = Math.round(canvas.width * bitmaps[0].height / bitmaps[0].width);
    const slider = element('input');
    slider.type = 'range';
    slider.setAttribute('aria-label', '原画与效果分界');
    slider.value = 50;
    slider.oninput = () => {
      const pos = Math.round(canvas.width * slider.valueAsNumber / 100);
      ctx.drawImage(bitmaps[0], 0, 0, canvas.width, canvas.height);
      ctx.save();
      ctx.beginPath();
      ctx.rect(pos, 0, canvas.width - pos, canvas.height);
      ctx.clip();
      ctx.drawImage(bitmaps[1], 0, 0, canvas.width, canvas.height);
      ctx.restore();
      ctx.fillStyle = '#ffffff';
      ctx.fillRect(pos, 0, 2, canvas.height);
    };
    slider.oninput();
    info.textContent = '左侧原画，右侧已应用效果。两张截图采样时刻不同，按原画大小对齐。';
    panel.append(canvas, slider);
  } catch (error) {
    if (signal.aborted) return;
    if (error.status === 401) return lock('请重新登录。');
    info.textContent = error.message;
    controller.abort();
  }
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

async function startPreview(source) {
  const panel = previewPanel();
  if (preview?.stream === source && preview.live && !preview.controller.signal.aborted) {
    panel.scrollIntoView({block: 'nearest'});
    return;
  }
  const controller = openPreview(source, true);
  const canvas = element('canvas');
  const info = element('p', 'description', '等待可解码的关键帧…');
  info.setAttribute('aria-live', 'polite');
  info.setAttribute('aria-atomic', 'true');
  const shot = button('截图', async () => {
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
  panel.append(row(element('h2', '', source + ' · 实时预览'), row(shot, button('停止预览', stopPreview))), canvas, info);
  canvas.hidden = true;
  panel.scrollIntoView({block: 'nearest'});
  if (!window.isSecureContext || !window.VideoDecoder) {
    info.textContent = '正在启动兼容预览…';
    await startMJPEGPreview(source, canvas, info, controller);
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
    const response = await fetch('/api/preview?source=' + encodeURIComponent(source), {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
    });
    if (signal.aborted) return;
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
          if (result.done) throw new Error('预览已结束，可重新打开。');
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

async function startMJPEGPreview(source, canvas, info, controller) {
  const {signal} = controller;
  let reader;
  let frames = 0;
  let changed = 0;
  let completed = false;
  try {
    const response = await fetch('/api/preview?format=mjpeg&source=' + encodeURIComponent(source), {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
    });
    if (signal.aborted) return;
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
      info.textContent = canvas.width + ' × ' + canvas.height + ' · MJPEG 兼容预览 · 已显示 ' + frames + ' 帧 · 画面变化 ' + changed + ' 次 · 连接结束';
    }
    controller.abort();
    if (reader) await reader.cancel().catch(() => {});
  }
}
