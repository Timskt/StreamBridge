"use strict";

let preview;
let downloadShot;

function stopPreview() {
  downloadShot?.abort();
  downloadShot = undefined;
  preview?.abort();
  preview = undefined;
  const panel = document.getElementById('preview');
  if (panel) {
    panel.hidden = true;
    panel.replaceChildren();
  }
}

// Both codecs arrive as Annex B. Read H.264 profile, compatibility and level
// from the in-band SPS, including after resolution/profile changes.
function videoCodec(type, data) {
  if (type === 2) return 'hev1.1.6.L153.B0';
  if (type !== 1) throw new Error('未知视频编码。');
  for (let i = 3; i + 3 < data.length; i++) {
    if (data[i - 3] || data[i - 2] || data[i - 1] !== 1 || (data[i] & 31) !== 7) continue;
    const bytes = Array.from(data.subarray(i + 1, i + 4));
    return 'avc1.' + bytes.map(b => b.toString(16).padStart(2, '0')).join('');
  }
  throw new Error('关键帧缺少 H.264 SPS 参数。');
}

async function startPreview(source) {
  stopPreview();
  const panel = $('preview');
  const canvas = element('canvas');
  const info = element('p', 'description', '等待可解码的关键帧…');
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
  panel.hidden = false;
  canvas.hidden = true;
  panel.scrollIntoView({block: 'nearest'});
  if (!window.VideoDecoder) {
    info.textContent = '此浏览器缺少 WebCodecs，请通过本机地址使用新版 Chrome 或 Edge。';
    return;
  }
  const controller = new AbortController();
  preview = controller;
  const {signal} = controller;
  const context = canvas.getContext('2d', {alpha: false});
  let decoder, codec, lastPTS, ticks = 0, displayed = 0, lastPicture = performance.now();
  const timer = setInterval(() => {
    if (displayed && performance.now() - lastPicture > 3000) {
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
    if (preview === controller) preview = undefined;
  }
}
