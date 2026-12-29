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
let directorEditMode = readDirectorEditMode();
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
let directorAssetsCache;
let directorImagePreview;
let directorVideoPreview;
let directorAssetPickerStop;

function readDirectorEditMode() {
  try {
    return localStorage.getItem('streambridge.director.edit-mode') === 'expert' ? 'expert' : 'wizard';
  } catch {
    return 'wizard';
  }
}

async function loadDirectorAssets(signal) {
  if (directorAssetsCache) return directorAssetsCache;
  const response = await fetch('/api/assets', {
    headers: {Authorization: `Bearer ${editCode}`}, cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || '素材目录读取失败。');
  directorAssetsCache = result;
  return result;
}

async function probeDirectorAsset(file, signal) {
  const response = await fetch('/api/assets/probe', {
    method: 'POST', headers: {Authorization: `Bearer ${editCode}`, 'Content-Type': 'application/json'},
    body: JSON.stringify({file}), cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || '素材检查失败。');
  return result.asset;
}

function renderAssetPicker(container, layer, refresh, signal) {
  directorAssetPickerStop?.();
  const picker = new AbortController();
  const pickerSignal = picker.signal;
  const panel = element('section', 'director-asset-picker');
  const status = element('p', 'description', '正在读取受控本地目录…');
  const videoPreview = element('video', 'director-asset-video-preview');
  videoPreview.controls = true;
  videoPreview.playsInline = true;
  videoPreview.preload = 'metadata';
  videoPreview.hidden = true;
  videoPreview.setAttribute('aria-label', '本地视频素材预览');
  const stop = () => {
    signal.removeEventListener('abort', stop);
    picker.abort();
    videoPreview.pause();
    videoPreview.removeAttribute('src');
    videoPreview.load();
    if (directorVideoPreview) URL.revokeObjectURL(directorVideoPreview.url);
    directorVideoPreview = undefined;
    if (directorAssetPickerStop === stop) directorAssetPickerStop = undefined;
  };
  directorAssetPickerStop = stop;
  signal.addEventListener('abort', stop, {once: true});
  const controls = element('div', 'row');
  const select = element('select');
  select.setAttribute('aria-label', '受控素材');
  select.disabled = true;
  const video = element('select');
  video.setAttribute('aria-label', '待检查视频素材');
  video.disabled = true;
  const refreshButton = button('刷新目录', () => {
    directorAssetsCache = undefined;
    load();
  });
  const upload = element('input');
  upload.type = 'file';
  upload.disabled = true;
  upload.accept = '.png,.jpg,.jpeg,.mp4,.mkv,.ts,.txt,.json,.ttf,.ttc,.otf';
  upload.setAttribute('aria-label', '导入本地素材');
  upload.title = '仅导入受支持的本地素材。服务器按类型限制大小，文件名不能覆盖。';
  const importButton = button('导入素材', async () => {
    const file = upload.files?.[0];
    if (!file || upload.disabled) return;
    importButton.disabled = true;
    status.textContent = '正在验证并导入素材…';
    try {
      const response = await fetch('/api/assets/import?file=' + encodeURIComponent(file.name), {
        method: 'POST',
        headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/octet-stream'},
        body: file, cache: 'no-store', redirect: 'error', signal: pickerSignal
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || '素材导入失败。');
      directorAssetsCache = undefined;
      status.textContent = file.name + ' · 已验证并安全保存。';
      upload.value = '';
      await load();
    } catch (error) {
      if (error.name !== 'AbortError' && !pickerSignal.aborted) status.textContent = error.message;
    } finally {
      importButton.disabled = pickerSignal.aborted;
    }
  }, 'quiet');
  const deleteButton = button('删除所选素材', async () => {
    const file = select.value || video.value;
    if (!file || pickerSignal.aborted || !window.confirm('确定从受控素材目录删除「' + file + '」吗？已被图层或品牌引用的文件会被拒绝。')) return;
    deleteButton.disabled = true;
    try {
      const response = await fetch('/api/assets/delete?file=' + encodeURIComponent(file), {
        method: 'POST', headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: pickerSignal
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error || '素材删除失败。');
      directorAssetsCache = undefined;
      status.textContent = file + ' · 已从受控素材目录删除。';
      await load();
    } catch (error) {
      if (error.name !== 'AbortError' && !pickerSignal.aborted) status.textContent = error.message;
    } finally {
      deleteButton.disabled = pickerSignal.aborted || (!select.value && !video.value);
    }
  }, 'quiet danger');
  upload.addEventListener('change', () => {
    importButton.disabled = pickerSignal.aborted || upload.disabled || !upload.files?.length;
  });
  importButton.disabled = true;
  const probeButton = button('检查视频属性', async () => {
    const asset = await probeDirectorAsset(video.value, pickerSignal).catch(error => {
      if (error.name !== 'AbortError' && !pickerSignal.aborted) status.textContent = error.message;
      return undefined;
    });
    if (asset) status.textContent = asset.video_codec + ' · ' + asset.width + '×' + asset.height +
      ' · ' + asset.fps + ' fps · ' + asset.duration_seconds + ' 秒。已检查本地素材；网关插播还需添加全屏视频图层并选择此文件。';
  }, 'quiet');
  probeButton.hidden = true;
  const previewButton = button('浏览器预览视频', async () => {
    const file = video.value;
    if (!file || pickerSignal.aborted) return;
    previewButton.disabled = true;
    status.textContent = '正在读取有界视频预览…';
    try {
      const response = await fetch('/api/assets/content?file=' + encodeURIComponent(file), {
        headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: pickerSignal
      });
      const size = Number(response.headers.get('Content-Length') || 0);
      if (!response.ok || !response.headers.get('Content-Type')?.startsWith('video/')) throw new Error('视频素材不可读。');
      if (size > 64 * 1048576) {
        await response.body?.cancel();
        throw new Error('单次浏览器预览限制为 64 MiB，请先选短片。');
      }
      const blob = await response.blob();
      if (pickerSignal.aborted || blob.size > 64 * 1048576) return;
      if (directorVideoPreview) URL.revokeObjectURL(directorVideoPreview.url);
      const url = URL.createObjectURL(blob);
      directorVideoPreview = {file, url};
      videoPreview.src = url;
      videoPreview.hidden = false;
      videoPreview.load();
      const decoded = await new Promise(resolve => {
        let settled = false;
        const finish = value => {
          if (settled) return;
          settled = true;
          clearTimeout(timeout);
          videoPreview.removeEventListener('loadeddata', onFrame);
          videoPreview.removeEventListener('error', onError);
          resolve(value);
        };
        const onFrame = () => finish(videoPreview.videoWidth > 0 && videoPreview.videoHeight > 0);
        const onError = () => finish(false);
        const timeout = setTimeout(() => finish(false), 5000);
        videoPreview.addEventListener('loadeddata', onFrame, {once: true});
        videoPreview.addEventListener('error', onError, {once: true});
        if (videoPreview.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA) onFrame();
      });
      if (decoded) {
        status.textContent = file + ' · 浏览器已解码首帧，可在播放器中检查后续画面。浏览器预览不代表网关输出，插播需添加全屏视频图层。';
      } else {
        status.textContent = file + ' · 当前浏览器未能解码视频帧。请核对视频编码和浏览器能力。';
      }
    } catch (error) {
      if (error.name !== 'AbortError' && !pickerSignal.aborted) status.textContent = error.message;
    } finally {
      previewButton.disabled = pickerSignal.aborted || video.disabled || !video.value;
    }
  }, 'quiet');
  previewButton.disabled = true;
  controls.append(select, video, refreshButton, probeButton, previewButton, deleteButton);
  const importControls = element('div', 'row director-asset-import');
  importControls.append(upload, importButton);
  const imagePreview = element('img', 'director-asset-preview');
  imagePreview.alt = '已检查图片素材预览';
  imagePreview.hidden = true;
  panel.append(element('h4', '', '受控素材目录'), controls, importControls, status, imagePreview, videoPreview);
  container.append(panel);
  let items = [];
  function selectedItems() {
    if (layer.type === 'image') return items.filter(item => item.kind === 'image' && item.validated);
    if (layer.type === 'clock') return items.filter(item => item.kind === 'font' && item.validated);
    if (layer.type === 'text') return items.filter(item => ['text', 'json'].includes(item.kind) && item.validated);
    return [];
  }
  function showImage(file) {
    if (!file) {
      imagePreview.hidden = true;
      return;
    }
    if (directorImagePreview?.file === file) {
      imagePreview.src = directorImagePreview.url;
      imagePreview.hidden = false;
      return;
    }
    fetch('/api/assets/content?file=' + encodeURIComponent(file), {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: pickerSignal
    }).then(async response => {
      if (!response.ok || !['image/png', 'image/jpeg'].includes(response.headers.get('Content-Type')?.split(';')[0])) return;
      const blob = await response.blob();
      if (pickerSignal.aborted || blob.size > 8 * 1048576) return;
      if (directorImagePreview) URL.revokeObjectURL(directorImagePreview.url);
      const url = URL.createObjectURL(blob);
      directorImagePreview = {file, url};
      imagePreview.src = url;
      imagePreview.hidden = false;
    }).catch(() => { /* Invalid or unavailable images remain a server-side validation error. */ });
  }
  function load() {
    status.textContent = '正在读取受控本地目录…';
    refreshButton.disabled = true;
    loadDirectorAssets(pickerSignal).then(result => {
      items = result.items || [];
      select.replaceChildren(new Option('选择已检查素材…', ''));
      for (const item of selectedItems()) {
        select.add(new Option(item.file + (item.kind === 'image' ? ' · ' + item.width + '×' + item.height : ''), item.file));
      }
      const videos = items.filter(item => item.kind === 'video' && item.probe_required);
      video.replaceChildren(new Option('选择待检查视频…', ''));
      for (const item of videos) video.add(new Option(item.file + ' · ' + Math.ceil(item.size_bytes / 1048576) + ' MiB', item.file));
      select.disabled = selectedItems().length === 0;
      video.disabled = videos.length === 0;
      previewButton.disabled = videos.length === 0;
      probeButton.hidden = videos.length === 0;
      const currentImage = items.find(item => item.file === layer.file && item.kind === 'image' && item.validated);
      showImage(layer.type === 'image' ? currentImage?.file : '');
      status.textContent = result.available ?
        items.length + ' 个候选文件 · 支持图片、视频、文本、JSON 和字体导入 · 视频仍需检查并由独立输出能力播放。' :
        '素材目录不可用。配置 STREAMBRIDGE_ASSETS 并保证服务有目录读写权限后重试。';
      upload.disabled = pickerSignal.aborted || result.import_enabled !== true;
      importButton.disabled = upload.disabled || !upload.files?.length;
      if (result.truncated) status.textContent += '目录扫描已达到安全上限。';
    }).catch(error => {
      if (error.name !== 'AbortError' && !pickerSignal.aborted) status.textContent = error.message;
    }).finally(() => {
      refreshButton.disabled = pickerSignal.aborted;
    });
  }
  select.onchange = () => {
    if (select.value) video.value = '';
    deleteButton.disabled = !select.value && !video.value;
    const item = items.find(entry => entry.file === select.value);
    if (!item) return;
    if (item.kind === 'image' && layer.type === 'image') {
      layer.file = item.file;
      status.textContent = item.file + ' · ' + item.width + '×' + item.height + ' · 已选择，保存校验后应用。';
    } else if (item.kind === 'text' && layer.type === 'text') {
      layer.file = item.file;
      layer.text = '';
      delete layer.data;
      status.textContent = item.file + ' · 已选择动态文字文件，保存校验后应用。';
    } else if (item.kind === 'json' && layer.type === 'text') {
      layer.file = item.file;
      layer.text = '';
      layer.data ||= {field: 'sensor.temperature'};
      status.textContent = item.file + ' · 已选择动态 JSON，字段路径可在下方调整。';
    } else if (item.kind === 'font' && (layer.type === 'clock' || layer.type === 'text')) {
      layer.font = item.file;
      status.textContent = item.file + ' · 已选择字体，保存校验后应用。';
    }
    changed();
    refresh();
  };
  video.onchange = () => {
    if (video.value) select.value = '';
    previewButton.disabled = pickerSignal.aborted || !video.value;
    deleteButton.disabled = !select.value && !video.value;
  };
  deleteButton.disabled = true;
  load();
}

function bezierAxis(t, first, second) {
  const u = 1 - t;
  return 3 * u * t * (u * first + t * second) / 100 + t ** 3;
}

function keyframeProgress(frame, progress) {
  if (frame.ease === 'in') return progress ** 2;
  if (frame.ease === 'out') return 1 - (1 - progress) ** 2;
  if (frame.ease === 'in_out') return progress < 0.5 ? 2 * progress ** 2 : 1 - 2 * (1 - progress) ** 2;
  if (frame.ease === 'bezier' && frame.bezier) {
    const {x1, x2, y1, y2} = frame.bezier;
    if (progress <= 0 || progress >= 1) return progress;
    let t = progress;
    if (x1 != null && x2 != null) {
      let low = 0, high = 1;
      for (let i = 0; i < 18; i++) {
        const mid = (low + high) / 2;
        if (bezierAxis(mid, x1, x2) < progress) low = mid;
        else high = mid;
      }
      t = (low + high) / 2;
    }
    return bezierAxis(t, y1, y2);
  }
  return progress;
}

function keyframeDuration(animation) {
  return Math.max(1, animation.frames.at(-1)?.at_ms || 0);
}

function keyframeTrackEnd(animation) {
  return (animation.offset_ms || 0) + keyframeDuration(animation) * Math.max(1, animation.loops || 1);
}

function renderKeyframeEditor(container, layer, session, refresh, remember, signal, refreshTimeline) {
  const section = element('section', 'director-timeline');
  const animated = Boolean(layer.keyframes);
  const enabled = toggle('启用关键帧', animated, value => {
    remember();
    if (value) {
      const crop = layer.type === 'crop';
      const positionX = layer.x_percent != null ? layer.x_percent / 100 * 1920 : (layer.x ?? (crop ? 0 : 24));
      const positionY = layer.y_percent != null ? layer.y_percent / 100 * 1080 : (layer.y ?? (crop ? 0 : 24));
      const rangeX = crop ? Math.max(1, 1920 - layer.width) : 1920;
      const rangeY = crop ? Math.max(1, 1080 - layer.height) : 1080;
      let originX = positionX;
      let originY = positionY;
      if (crop) {
        const anchor = layer.anchor || 'top-left';
        if (anchor.includes('left')) originX = positionX;
        else if (anchor.includes('right')) originX = positionX - layer.width;
        else originX = positionX - layer.width / 2;
        if (anchor.includes('top')) originY = positionY;
        else if (anchor.includes('bottom')) originY = positionY - layer.height;
        else originY = positionY - layer.height / 2;
      }
      const x = originX / rangeX;
      const y = originY / rangeY;
      const first = {at_ms: 0, x: Math.max(0, Math.min(1, x)), y: Math.max(0, Math.min(1, y))};
      const second = {at_ms: 1500, x: Math.max(0, Math.min(1, x + 0.08)), y: Math.max(0, Math.min(1, y + 0.04))};
      if (!crop) {
        first.opacity = layer.opacity ?? 1;
        second.opacity = layer.opacity ?? 1;
      }
      layer.keyframes = {loops: 0, frames: [first, second]};
    } else {
      delete layer.keyframes;
    }
    session.selectedKeyframe = 0;
    changed();
    refresh();
  });
  section.append(row(element('h4', '', '动画时间线'), enabled));
  if (!animated) {
    section.append(element('p', 'description', '位置和透明度关键帧只运行在已分配的共享滤镜分支中。原画直通没有额外解码或编码成本。'));
    container.append(section);
    return;
  }
  const animation = layer.keyframes;
  const controls = element('div', 'grid director-property-fields');
  controls.addEventListener('input', remember, true);
  controls.addEventListener('input', () => {
    refreshTimeline();
    session.animationPreview?.render();
  });
  const offset = numberField(animation, 'offset_ms', '开始时间（毫秒）', 0, 3600000,
    '相对滤镜 worker 收到的首个输入画面。不同图层可设置不同开始时间。');
  const loops = numberField(animation, 'loops', '总播放次数', 0, 100, '0 或 1 为单次，2–100 为总播放次数。结束后保持最后一帧。');
  controls.append(offset, loops);
  const frameList = element('div', 'director-keyframes');
  frameList.setAttribute('role', 'list');
  frameList.setAttribute('aria-label', '动画关键帧');
  const selected = Math.max(0, Math.min(session.selectedKeyframe || 0, animation.frames.length - 1));
  session.selectedKeyframe = selected;
  animation.frames.forEach((frame, index) => {
    const entry = element('div');
    entry.setAttribute('role', 'listitem');
    const item = button('', () => {
      session.selectedKeyframe = index;
      session.timelineCursor = (animation.offset_ms || 0) + frame.at_ms;
      refresh();
      container.querySelectorAll('.director-keyframe')[index]?.focus({preventScroll: true});
    }, 'director-keyframe');
    item.setAttribute('aria-label', '关键帧 ' + (index + 1) + '，' + (frame.at_ms / 1000).toFixed(2) + ' 秒');
    item.setAttribute('aria-current', String(index === selected));
    item.append(element('strong', '', (index + 1).toString().padStart(2, '0')),
      element('small', '', (frame.at_ms / 1000).toFixed(2) + ' s'));
    entry.append(item);
    frameList.append(entry);
  });
  const add = button('添加关键帧', () => {
    const previous = animation.frames.at(-1);
    if (animation.frames.length >= 32 || previous.at_ms >= 3600000) return;
    remember();
    animation.frames.push({...structuredClone(previous), at_ms: Math.min(3600000, previous.at_ms + 1000)});
    session.selectedKeyframe = animation.frames.length - 1;
    changed();
    refresh();
  });
  add.disabled = animation.frames.length >= 32 || animation.frames.at(-1).at_ms >= 3600000;
  const remove = button('删除关键帧', () => {
    if (animation.frames.length <= 2 || selected === 0) return;
    remember();
    animation.frames.splice(selected, 1);
    session.selectedKeyframe = Math.max(0, selected - 1);
    changed();
    refresh();
  }, 'quiet danger');
  remove.disabled = animation.frames.length <= 2 || selected === 0;
  const frame = animation.frames[selected];
  const details = element('div', 'grid director-property-fields');
  details.addEventListener('input', remember, true);
  const at = numberField(frame, 'at_ms', '时间（毫秒）', selected === 0 ? 0 : animation.frames[selected - 1].at_ms + 1,
    animation.frames[selected + 1] ? animation.frames[selected + 1].at_ms - 1 : 3600000,
    '相对轨道起点。首帧固定为 0。');
  const atInput = at.querySelector('input');
  if (selected === 0) atInput.disabled = true;
  const crop = layer.type === 'crop';
  const fields = [at,
    field(frame, 'x', crop ? '裁剪水平位置（0–1）' : '锚点 X（0–1）', {min: 0, max: 1, step: 'any', optional: true,
      hint: crop ? '按可移动范围从左到右定位，裁剪尺寸保持固定。' : '省略时沿用上一关键帧或静态图层。'}),
    field(frame, 'y', crop ? '裁剪垂直位置（0–1）' : '锚点 Y（0–1）', {min: 0, max: 1, step: 'any', optional: true})];
  if (!crop) fields.push(field(frame, 'opacity', '透明度（0–1）', {min: 0, max: 1, step: 'any', optional: true}));
  if (layer.type === 'image') fields.push(
    field(frame, 'scale', '缩放（0.1–4 倍）', {min: 0.1, max: 4, step: 'any', optional: true,
      hint: '按帧缩放，尺寸受输出画布限制。'}),
    field(frame, 'rotation', '旋转角度（度）', {min: -360, max: 360, step: 'any', optional: true,
      hint: '图片逐帧旋转，会增加图像处理负载。'}));
  details.append(...fields);
  if (selected < animation.frames.length - 1) renderKeyframeCurve(details, frame, refresh);
  section.append(controls, frameList, row(add, remove), details,
    element('p', 'description', '动画时钟按媒体 PTS 推进。活动输出遇到编码器重启或输入恢复时延续当前相位；修改动画配置后从新时间轴开始，所有查看者离开后释放并重置。静态位置画布显示基准图层，实时预览显示运动效果。'));
  renderKeyframePreview(section, layer, animation, session, signal);
  details.addEventListener('input', () => {
    refreshTimeline();
    session.animationPreview?.render();
  });
  container.append(section);
}

function renderKeyframeCurve(details, frame, refresh) {
  const ease = field(frame, 'ease', '缓动到下一帧', {choices: {linear: '线性', in: '缓入', out: '缓出', in_out: '缓入缓出', bezier: '自定义曲线'}});
  const select = ease.querySelector('select');
  select.value = frame.ease || 'linear';
  select.addEventListener('input', () => {
    if (frame.ease === 'bezier') frame.bezier ||= {y1: 0, y2: 100};
    else delete frame.bezier;
    refresh();
    document.querySelector('#director-inspector [data-field="ease"]')?.focus({preventScroll: true});
  });
  details.append(ease);

  const card = element('div', 'director-curve wide');
  const chart = element('canvas', 'director-curve-chart');
  chart.width = 520;
  chart.height = 106;
  chart.setAttribute('role', 'img');
  chart.setAttribute('aria-label', '横轴是时间进度，纵轴是属性变化进度');
  card.append(chart, element('small', 'description', '时间进度 →　属性进度 ↑'));
  if (frame.ease === 'bezier') {
    const curve = frame.bezier;
    const fields = element('div', 'grid director-property-fields');
    const inputs = {};
    for (const index of [1, 2]) {
      for (const axis of ['x', 'y']) {
        const key = axis + index;
        const label = (axis === 'x' ? '时间' : '进度') + ' ' + index + '（%）';
        const control = field(curve, key, label, {min: 0, max: 100, placeholder: index === 1 ? '⅓' : '⅔'});
        const input = control.querySelector('input');
        inputs[key] = input;
        if (axis === 'x') {
          input.required = false;
          input.onblur = () => { input.value = curve[key] ?? ''; };
          input.addEventListener('input', () => {
            if (input.value === '') {
              delete curve.x1;
              delete curve.x2;
            } else {
              curve.x1 ??= 33;
              curve.x2 ??= 67;
            }
            inputs.x1.value = curve.x1 ?? '';
            inputs.x2.value = curve.x2 ?? '';
          });
        }
        fields.append(control);
      }
    }
    function limits() {
      for (const axis of ['x', 'y']) {
        inputs[axis + 1].max = curve[axis + 2] ?? 100;
        inputs[axis + 2].min = curve[axis + 1] ?? 0;
      }
    }
    limits();
    fields.addEventListener('input', limits);
    card.append(fields, element('small', 'description', '清空任一时间值，恢复三等分。'));
    chart.classList.add('editable');
    chart.setAttribute('aria-label', '拖动控制点调节时间和进度，也可用下方数字输入框调整');
    let drag;
    chart.addEventListener('pointerdown', event => {
      if (!event.isPrimary || event.button !== 0) return;
      const bounds = chart.getBoundingClientRect();
      const distance = index => {
        const x = (curve['x' + index] ?? index * 100 / 3) / 100;
        const y = curve['y' + index] / 100;
        return Math.hypot(event.clientX - bounds.left - (10 + x * (chart.width - 20)) * bounds.width / chart.width,
          event.clientY - bounds.top - (10 + (1 - y) * (chart.height - 20)) * bounds.height / chart.height);
      };
      chart.setPointerCapture(event.pointerId);
      drag = {pointer: event.pointerId, index: distance(1) <= distance(2) ? 1 : 2, bounds, start: event.clientX, next: {...curve}};
    });
    chart.addEventListener('pointermove', event => {
      if (drag?.pointer !== event.pointerId) return;
      const {index, bounds, next} = drag;
      const x = (event.clientX - bounds.left) / bounds.width * chart.width;
      const y = (event.clientY - bounds.top) / bounds.height * chart.height;
      const constrain = (key, value) => Math.max(Number(inputs[key].min), Math.min(Math.round(value), Number(inputs[key].max)));
      if (Math.abs(event.clientX - drag.start) > 2) {
        next.x1 ??= 33;
        next.x2 ??= 67;
        const time = Math.round((x - 10) * 100 / (chart.width - 20));
        next['x' + index] = index === 1 ? Math.max(0, Math.min(next.x2, time)) : Math.min(100, Math.max(next.x1, time));
      } else {
        for (const key of ['x1', 'x2']) {
          if (curve[key] == null) delete next[key];
          else next[key] = curve[key];
        }
      }
      next['y' + index] = constrain('y' + index, (chart.height - 10 - y) * 100 / (chart.height - 20));
      plot({...frame, bezier: next});
    });
    chart.addEventListener('pointerup', event => {
      if (drag?.pointer !== event.pointerId) return;
      const {next} = drag;
      drag = undefined;
      if (Object.keys(next).every(key => next[key] === curve[key])) return;
      // One bubbling input lets the editor capture both coordinates in one undo step.
      chart.addEventListener('input', () => {
        Object.assign(curve, next);
        for (const key of Object.keys(inputs)) inputs[key].value = curve[key] ?? '';
        limits();
        changed();
      }, {once: true});
      chart.dispatchEvent(new Event('input', {bubbles: true}));
    });
    chart.addEventListener('lostpointercapture', () => {
      drag = undefined;
      plot(frame);
    });
  }
  card.addEventListener('input', () => plot(frame));
  details.append(card);
  plot(frame);

  function plot(points) {
    const context = chart.getContext('2d');
    const {width, height} = chart;
    const pad = 10;
    context.clearRect(0, 0, width, height);
    const style = getComputedStyle(document.documentElement);
    context.strokeStyle = style.getPropertyValue('--line');
    context.strokeRect(pad, pad, width - 2 * pad, height - 2 * pad);
    context.beginPath();
    context.moveTo(pad, height - pad);
    context.lineTo(width - pad, pad);
    context.stroke();
    context.strokeStyle = style.getPropertyValue('--teal');
    if (points.bezier) {
      context.fillStyle = context.strokeStyle;
      for (const index of [1, 2]) {
        const x = (points.bezier['x' + index] ?? index * 100 / 3) / 100;
        const y = points.bezier['y' + index];
        const horizontal = pad + x * (width - 2 * pad);
        const vertical = height - pad - y * (height - 2 * pad) / 100;
        context.beginPath();
        context.moveTo(index === 1 ? pad : width - pad, index === 1 ? height - pad : pad);
        context.lineTo(horizontal, vertical);
        context.stroke();
        context.beginPath();
        context.ellipse(horizontal, vertical, 9, 6, 0, 0, 2 * Math.PI);
        context.fill();
      }
    }
    context.lineWidth = 3;
    context.beginPath();
    for (let index = 0; index <= 64; index++) {
      const progress = index / 64;
      const x = pad + progress * (width - 2 * pad);
      const y = height - pad - keyframeProgress(points, progress) * (height - 2 * pad);
      if (index === 0) context.moveTo(x, y);
      else context.lineTo(x, y);
    }
    context.stroke();
    context.lineWidth = 1;
  }
}

function renderKeyframePreview(section, layer, animation, session, signal) {
  const preview = element('section', 'director-animation-preview');
  preview.setAttribute('aria-label', '关键帧编辑预览');
  const heading = row(element('h4', '', '关键帧预览'), element('span', 'badge', '仅编辑预览'));
  const canvas = element('canvas', 'director-animation-canvas');
  canvas.width = 640;
  canvas.height = 360;
  canvas.setAttribute('role', 'img');
  canvas.setAttribute('aria-label', '浏览器中的单图层关键帧预览，不会应用到直播输出');
  const controls = element('div', 'row director-animation-controls');
  const previous = button('上一帧', () => seek(playhead.valueAsNumber - 40), 'quiet');
  const play = button('播放预览', () => setPlaying(!playing), 'quiet');
  play.setAttribute('aria-pressed', 'false');
  const next = button('下一帧', () => seek(playhead.valueAsNumber + 40), 'quiet');
  const time = element('output', 'director-animation-time');
  time.setAttribute('aria-live', 'off');
  controls.append(previous, play, next, time);
  const ruler = element('div', 'director-animation-ruler');
  ruler.setAttribute('aria-hidden', 'true');
  const playhead = element('input', 'director-animation-playhead');
  playhead.type = 'range';
  playhead.min = '0';
  playhead.step = '1';
  playhead.setAttribute('aria-label', '动画预览播放头');
  playhead.title = '拖动或使用方向键定位播放头';
  const status = element('p', 'description director-animation-status', '浏览器编辑预览 · 不保存预览时间，也不会触发后台场景');
  preview.append(heading, canvas, controls, ruler, playhead, status);
  section.append(preview);

  const context = canvas.getContext('2d', {alpha: false});
  const imageRequest = new AbortController();
  const stop = () => state.stop();
  let image, imageLoading = false, failedImage = '', frameRequest = 0, lastTick = 0, playing = false;
  let duration, totalDuration, previewTime = 0;
  const state = {
    render() {
      duration = keyframeDuration(animation);
      totalDuration = keyframeTrackEnd(animation);
      playhead.max = String(totalDuration);
      ruler.replaceChildren(...animation.frames.map(frame => {
        const marker = element('span', 'director-animation-marker');
        marker.style.left = ((animation.offset_ms || 0) + frame.at_ms) / Math.max(1, totalDuration) * 100 + '%';
        return marker;
      }));
      seek(session.timelineCursor, false);
    },
    seek,
    stop() {
      playing = false;
      if (frameRequest) cancelAnimationFrame(frameRequest);
      frameRequest = 0;
      imageRequest.abort();
      if (image) image.onload = null;
      signal.removeEventListener('abort', stop);
      if (session.animationPreview === state) session.animationPreview = undefined;
    }
  };
  session.animationPreview = state;
  signal.addEventListener('abort', stop, {once: true});
  playhead.oninput = () => seek(playhead.valueAsNumber);
  preview.addEventListener('keydown', event => {
    if (event.target !== playhead || event.altKey || event.ctrlKey || event.metaKey) return;
    if (event.key !== ' ' || event.repeat) return;
    event.preventDefault();
    setPlaying(!playing);
  });

  function requestImage() {
    const file = layer.file;
    if (imageLoading || failedImage === file || layer.type !== 'image' || !file) return;
    imageLoading = true;
    fetch('/api/assets/content?file=' + encodeURIComponent(file), {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: imageRequest.signal
    }).then(async response => {
      if (!response.ok || !['image/png', 'image/jpeg'].includes(response.headers.get('Content-Type')?.split(';')[0])) {
        throw new Error('image preview unavailable');
      }
      const blob = await response.blob();
      if (blob.size > 8 * 1048576) throw new Error('image preview exceeds the size limit');
      imageLoading = false;
      if (imageRequest.signal.aborted || layer.file !== file) return;
      if (directorImagePreview?.file !== file) {
        if (directorImagePreview) URL.revokeObjectURL(directorImagePreview.url);
        directorImagePreview = {file, url: URL.createObjectURL(blob)};
      }
      draw();
    }).catch(() => {
      imageLoading = false;
      failedImage = file;
    });
  }

  function seek(value, pause = true, sync = pause) {
    if (pause) setPlaying(false);
    previewTime = Math.max(0, Math.min(totalDuration, Number(value) || 0));
    playhead.value = String(Math.round(previewTime));
    if (sync) session.syncTimelineCursor?.(previewTime);
    draw();
  }

  function setPlaying(value) {
    playing = Boolean(value);
    if (playing && previewTime >= totalDuration) {
      seek(0, false);
      session.syncTimelineCursor?.(0);
    }
    lastTick = performance.now();
    play.textContent = playing ? '暂停预览' : '播放预览';
    play.setAttribute('aria-pressed', String(playing));
    if (playing && !frameRequest) frameRequest = requestAnimationFrame(tick);
    if (!playing && frameRequest) {
      cancelAnimationFrame(frameRequest);
      frameRequest = 0;
    }
  }

  function tick(now) {
    frameRequest = 0;
    if (!playing) return;
    if (document.hidden) {
      setPlaying(false);
      return;
    }
    const elapsed = Math.min(100, Math.max(0, now - lastTick));
    lastTick = now;
    const nextTime = previewTime + elapsed;
    session.syncTimelineCursor?.(Math.min(nextTime, totalDuration));
    if (nextTime >= totalDuration) {
      seek(totalDuration, false);
      setPlaying(false);
      return;
    }
    seek(nextTime, false);
    frameRequest = requestAnimationFrame(tick);
  }

  function draw() {
    const at = previewTime;
    time.textContent = (at / 1000).toFixed(2) + ' / ' + (totalDuration / 1000).toFixed(2) + ' 秒';
    const offset = animation.offset_ms || 0;
    const runDuration = duration * Math.max(1, animation.loops || 1);
    const localTime = at <= offset ? 0 : at >= offset + runDuration ? duration : (at - offset) % duration;
    const frameIndex = frameAt(animation.frames, localTime);
    status.textContent = '仅编辑预览 · 第 ' + (frameIndex + 1) + ' / ' + animation.frames.length + ' 个关键帧 · 运行状态以已应用输出为准';
    context.fillStyle = '#101f2a';
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.strokeStyle = '#25404f';
    context.lineWidth = 1;
    for (let i = 1; i < 8; i++) {
      context.beginPath();
      context.moveTo(canvas.width * i / 8, 0);
      context.lineTo(canvas.width * i / 8, canvas.height);
      context.moveTo(0, canvas.height * i / 6);
      context.lineTo(canvas.width, canvas.height * i / 6);
      context.stroke();
    }
    const x = trackValue(layer, animation, 'x', localTime);
    const y = trackValue(layer, animation, 'y', localTime);
    const opacity = Math.max(0, Math.min(1, trackValue(layer, animation, 'opacity', localTime)));
    const anchor = layer.anchor || 'top-left';
    const anchorX = anchor.includes('left') ? 0 : anchor.includes('right') ? 1 : 0.5;
    const anchorY = anchor.includes('top') ? 0 : anchor.includes('bottom') ? 1 : 0.5;
    context.save();
    context.globalAlpha = layer.disabled ? 0 : opacity;
    context.fillStyle = layer.color || '#f4f7f5';
    if (layer.type === 'text' || layer.type === 'clock') {
      const size = Math.max(8, Math.min(100, layer.size || 24)) * canvas.height / 1080;
      const text = layer.type === 'clock' ? new Date().toLocaleString('zh-CN', {hour12: false}) : layer.text || layer.file || '文字';
      context.font = '600 ' + Math.max(12, size) + 'px sans-serif';
      context.textBaseline = 'top';
      const lines = text.split(String.fromCharCode(10));
      const textWidth = Math.max(...lines.map(line => context.measureText(line).width));
      const textHeight = Math.max(1, lines.length) * Math.max(12, size) * 1.2;
      context.fillText(text, x * canvas.width - textWidth * anchorX, y * canvas.height - textHeight * anchorY, canvas.width * 0.9);
    } else if (layer.type === 'image') {
      const url = directorImagePreview?.file === layer.file ? directorImagePreview.url : '';
      if (url && image?.src !== url) {
        image = new Image();
        image.onload = draw;
        image.src = url;
      }
      if (image?.complete && image.naturalWidth) {
        const scale = layer.width ? layer.width / image.naturalWidth : layer.height ? layer.height / image.naturalHeight : canvas.width / 7 / image.naturalWidth;
        const animatedScale = Math.max(0.1, Math.min(4, trackValue(layer, animation, 'scale', localTime)));
        const animatedRotation = trackValue(layer, animation, 'rotation', localTime) * Math.PI / 180;
        const width = Math.max(1, layer.width || image.naturalWidth * scale) * canvas.width / 1920 * animatedScale;
        const height = Math.max(1, layer.height || image.naturalHeight * scale) * canvas.height / 1080 * animatedScale;
        context.translate(x * canvas.width, y * canvas.height);
        context.rotate(animatedRotation);
        context.drawImage(image, -width * anchorX, -height * anchorY, width, height);
      } else {
        context.strokeStyle = '#61e0cc';
        context.strokeRect(x * canvas.width - 22, y * canvas.height - 16, 44, 32);
        context.fillText('图片', x * canvas.width - 18, y * canvas.height - 8);
        if (!url) requestImage();
      }
    } else if (layer.type === 'crop') {
      const maxX = Math.max(0, 1920 - layer.width);
      const maxY = Math.max(0, 1080 - layer.height);
      const cropX = Math.max(0, Math.min(1, x)) * maxX * canvas.width / 1920;
      const cropY = Math.max(0, Math.min(1, y)) * maxY * canvas.height / 1080;
      const cropWidth = layer.width * canvas.width / 1920;
      const cropHeight = layer.height * canvas.height / 1080;
      context.fillStyle = 'rgb(97 224 204 / 12%)';
      context.fillRect(cropX, cropY, cropWidth, cropHeight);
      context.strokeStyle = '#61e0cc';
      context.lineWidth = 2;
      context.strokeRect(cropX, cropY, cropWidth, cropHeight);
    }
    context.restore();
  }

  function frameAt(frames, at) {
    let index = 0;
    for (let i = 1; i < frames.length; i++) {
      if (at < frames[i].at_ms) break;
      index = i;
    }
    return index;
  }

  function trackValue(target, value, key, at) {
    let baseline;
    if (key === 'x' || key === 'y') {
      const size = key === 'x' ? 1920 : 1080;
      if (target.type === 'crop') {
        const available = Math.max(0, size - (key === 'x' ? target.width : target.height));
        const position = target[key + '_percent'] == null ? (target[key] || 0) : target[key + '_percent'] / 100 * size;
        const anchor = target.anchor || 'top-left';
        const extent = key === 'x' ? target.width : target.height;
        let anchoredOffset = extent / 2;
        if (key === 'x') {
          if (anchor.includes('left')) anchoredOffset = 0;
          else if (anchor.includes('right')) anchoredOffset = extent;
        } else if (anchor.includes('top')) anchoredOffset = 0;
        else if (anchor.includes('bottom')) anchoredOffset = extent;
        const origin = position - anchoredOffset;
        baseline = available ? origin / available : 0;
      } else {
        baseline = target[key + '_percent'] == null ? (target[key] || 0) / size : target[key + '_percent'] / 100;
      }
    } else if (key === 'scale') baseline = 1;
    else if (key === 'rotation') baseline = 0;
    else baseline = target.opacity ?? 1;
    let previous = baseline;
    for (let index = 0; index + 1 < value.frames.length; index++) {
      const current = value.frames[index];
      const next = value.frames[index + 1];
      if (current[key] != null) previous = current[key];
      const nextValue = next[key] == null ? previous : next[key];
      if (at >= current.at_ms && at < next.at_ms) {
        const progress = (at - current.at_ms) / Math.max(1, next.at_ms - current.at_ms);
        return previous + (nextValue - previous) * keyframeProgress(current, progress);
      }
      previous = nextValue;
    }
    const last = value.frames.at(-1);
    return last[key] == null ? previous : last[key];
  }

  state.render();
}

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
  directorAssetsCache = undefined;
  if (directorImagePreview) URL.revokeObjectURL(directorImagePreview.url);
  directorImagePreview = undefined;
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
    if (scenes.length > 16) return '滤镜模板「' + filter.id + '」超过 16 个编排场景。';
    if (directorLayerCount(filter) > 32) return '滤镜模板「' + filter.id + '」超过 32 个常驻、定时和场景图层。';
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
      if (!Object.hasOwn(sceneAudioChoices, scene.audio)) return '请选择场景「' + scene.id + '」的音频来源。';
      if (['asset', 'mix'].includes(scene.audio) && !scene.layers.some(layer => layer.type === 'video' && !layer.disabled)) {
        return '场景「' + scene.id + '」需启用带音轨的视频图层。';
      }
      if (!Array.isArray(scene.trigger_alerts || []) || (scene.trigger_alerts || []).some(reason => !Object.hasOwn(directorAlertReasons, reason))) {
        return '场景「' + scene.id + '」包含未知运行告警触发条件。';
      }
      const schedule = scene.trigger_schedule;
      if (schedule && invalidSchedule(schedule)) {
        return '场景「' + scene.id + '」的定时触发需要有效的时区、日期/星期和不同的开始结束时间。';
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

function directorPreviewFilter(filter, scene) {
  const draft = structuredClone(filter);
  draft.layers = [...(draft.layers || []), ...structuredClone(scene?.layers || [])];
  draft.director_scenes = [];
  if (scene) {
    draft.mute = scene.audio === 'mute';
    for (const layer of draft.layers) {
      if (layer.type === 'video') layer.audio = scene.audio;
    }
  }
  return draft;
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
    return message('每个模板最多 16 个编排场景，常驻、定时和编排场景合计最多 32 层。', 'error');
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
  const previewIdentity = source?.id && filter?.id ? source.id + '/' + filter.id : '';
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
  title.append(element('h1', '', '场景编排'), element('p', 'description', '为同一路处理输出编排常驻场景、临时场景与限时图层。'));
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
  context.append(selections, element('p', 'description', '同一来源与模板共享编码。常驻模板图层先处理，编排场景随后叠加。'));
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

  const playerPanel = previewPanel(previewIdentity || undefined);
  const visualControls = element('div', 'row director-visual-controls');
  const views = element('div', 'director-segment');
  views.setAttribute('aria-label', '画布视图');
  const positionView = button('定位画布', () => setView('position'));
  const liveView = button('实时输出', () => {
    setView('live');
    if (stream) startPreview(stream);
  });
  liveView.disabled = !stream;
  const draftView = button('预览草稿', () => {
    setView('live');
    startPreview(source.id, directorPreviewFilter(filter, scene), previewIdentity);
  });
  draftView.disabled = !running || !source?.id || !filter || Boolean(source.composite && config.filter_max_workers > 0);
  draftView.title = '按当前常驻模板和选中场景临时运行处理分支。不会保存配置或改变正在运行的输出。';
  views.append(positionView, liveView, draftView);
  const compare = button('原画对比', () => {
    setView('live');
    compareFrames(source.id, stream, directorPreviewFilter(filter, scene));
  }, 'quiet');
  compare.disabled = !stream;
  visualControls.append(views, compare);
  const position = element('div', 'director-position');
  const live = element('div', 'director-live');
  const hotspotOverlay = element('div', 'director-hotspot-overlay');
  hotspotOverlay.setAttribute('aria-label', '当前场景的网页热点');
  const liveEmpty = element('div', 'director-preview-empty');
  liveEmpty.append(element('span', 'director-screen-icon'), element('h3', '', '查看已应用场景'),
    element('p', 'description', running ? '手动启动预览以核对完整效果、连续画面与音视频状态。' : '运行网关后可查看实际输出。'));
  const previewStart = button('启动实时预览', () => startPreview(stream), 'primary');
  previewStart.disabled = !stream;
  liveEmpty.append(previewStart);
  live.append(liveEmpty, playerPanel, hotspotOverlay);
  const canvasNote = element('p', 'description director-canvas-note');
  canvasNote.textContent = '在画布上调整位置。草稿预览会随编辑刷新，保存并应用后更新正式输出。';
  visual.append(visualControls, position, live, canvasNote);

  function setView(next) {
    directorView = next;
    position.hidden = next !== 'position';
    live.hidden = next !== 'live';
    renderHotspotOverlay();
    canvasNote.hidden = next !== 'position';
    positionView.setAttribute('aria-pressed', String(next === 'position'));
    liveView.setAttribute('aria-pressed', String(next === 'live'));
  }
  setView(directorView);

  function renderHotspotOverlay() {
    hotspotOverlay.replaceChildren();
    hotspotOverlay.hidden = true;
    for (const hotspot of scene?.hotspots || []) {
      const action = button(hotspot.label || hotspot.id, async () => {
        if (directorRuntimeBlocked() || directorSending) return;
        if (hotspot.action === 'scene') {
          const command = {action: 'trigger', scene: hotspot.target_scene, mode: 'set'};
          await sendCommand({...command, id: directorActivationID(command)});
          return;
        }
        directorSending = true;
        refreshControls();
        try {
          const eventID = 'hotspot-' + Date.now().toString(36) + '-' +
            Math.random().toString(36).slice(2, 12);
          const result = await request('workflow/input', signal, {
            event_id: eventID,
            node_id: hotspot.workflow_node_id,
            payload: {source: source.id, filter: filter.id, scene: scene.id, hotspot: hotspot.id}
          });
          feedback.hidden = false;
          feedback.textContent = result.execution?.success ? '网页热点工作流已完成。' : '网页热点工作流已受理。';
        } catch (error) {
          if (!signal.aborted) {
            feedback.hidden = false;
            feedback.className = 'director-feedback danger';
            feedback.textContent = error.status === 404 ? '找不到此工作流入口，请核对节点 ID。' : error.message;
          }
        } finally {
          directorSending = false;
          refreshControls();
        }
      }, 'director-hotspot-button');
      action.style.left = hotspot.x_percent + '%';
      action.style.top = hotspot.y_percent + '%';
      action.style.width = hotspot.width_percent + '%';
      action.style.height = hotspot.height_percent + '%';
      action.disabled = directorRuntimeBlocked();
      hotspotOverlay.append(action);
    }
    positionHotspotOverlay();
  }

  function positionHotspotOverlay() {
    if (directorView !== 'live' || !scene?.hotspots?.length) {
      hotspotOverlay.hidden = true;
      return;
    }
    const canvas = player?.querySelector('canvas:not([hidden])');
    if (!canvas) {
      hotspotOverlay.hidden = true;
      return;
    }
    const bounds = canvas.getBoundingClientRect();
    const parent = live.getBoundingClientRect();
    if (!bounds.width || !bounds.height) {
      hotspotOverlay.hidden = true;
      return;
    }
    hotspotOverlay.style.left = Math.round(bounds.left - parent.left + live.scrollLeft) + 'px';
    hotspotOverlay.style.top = Math.round(bounds.top - parent.top + live.scrollTop) + 'px';
    hotspotOverlay.style.width = Math.round(bounds.width) + 'px';
    hotspotOverlay.style.height = Math.round(bounds.height) + 'px';
    hotspotOverlay.hidden = false;
    for (const action of hotspotOverlay.querySelectorAll('button')) action.disabled = directorRuntimeBlocked();
  }

  const hotspotObserver = new MutationObserver(positionHotspotOverlay);
  if (player) hotspotObserver.observe(player, {subtree: true, childList: true, attributes: true,
    attributeFilter: ['hidden', 'width', 'height', 'style']});
  const hotspotResizeObserver = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(positionHotspotOverlay);
  hotspotResizeObserver?.observe(live);
  if (player) hotspotResizeObserver?.observe(player);
  signal.addEventListener('abort', () => {
    hotspotObserver.disconnect();
    hotspotResizeObserver?.disconnect();
  }, {once: true});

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
    if (!directorHistory.has(scene)) directorHistory.set(scene, {past: [], future: [], selected: 0, selectedLayers: [0], locks: []});
    session = directorHistory.get(scene);
    signal.addEventListener('abort', () => { session.syncTimelineCursor = undefined; }, {once: true});
    session.selectedLayers ||= [session.selected || 0];
    layerStage = positionStage(scene.layers, running && source?.id, signal, filter.layers || [], remember,
      {onMove: translateLayerGroup, onMoveEnd: refreshLayers,
        allowOriginal: () => !hasPrivacyMask(filter) && !protectedTemplates.has(filter.id)});
  }
  const stripHeading = row(element('h2', '', '图层'));
  const editModes = element('div', 'director-segment director-edit-modes');
  editModes.setAttribute('role', 'group');
  editModes.setAttribute('aria-label', '图层编辑模式');
  const wizardMode = button('向导', () => setDirectorEditMode('wizard'), 'quiet');
  const expertMode = button('专家', () => setDirectorEditMode('expert'), 'quiet');
  wizardMode.title = '用常用模板快速添加和编辑图层';
  expertMode.title = '显示完整图层属性与高级效果';
  editModes.append(wizardMode, expertMode);
  stripHeading.append(editModes);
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
    session.selectedLayers = [session.selected];
    directorInspector = 'layer';
    changed();
    refreshLayers();
  });
  historyTools.append(undo, redo, copy, paste);
  const layerPicker = element('select');
  layerPicker.setAttribute('aria-label', '编排场景新图层类型');
  for (const [type, name] of Object.entries(layerTypes)) layerPicker.add(new Option(name, type));
  const addLayer = button('添加图层', () => {
    if (!scene || directorLayerCount(filter) >= 32) return;
    remember();
    const layer = newLayer(layerPicker.value);
    if (layer.type === 'text') layer.text = '场景文字';
    session.selected = scene.layers.push(layer) - 1;
    session.selectedLayers = [session.selected];
    directorInspector = 'layer';
    changed();
    refreshLayers();
  });
  const layerTools = row(layerPicker, addLayer);
  layerTools.classList.add('director-layer-tools');
  const batchTools = element('details', 'director-batch-tools');
  const batchSummary = element('summary', '', '多图层操作');
  const selectedCount = element('p', 'description director-selection-count');
  selectedCount.id = 'director-selection-count';
  const multiSelect = button('点选多层', () => {
    const active = multiSelect.getAttribute('aria-pressed') === 'true';
    multiSelect.setAttribute('aria-pressed', String(!active));
  }, 'quiet');
  multiSelect.setAttribute('aria-pressed', 'false');
  batchTools.addEventListener('toggle', () => {
    if (!batchTools.open) multiSelect.setAttribute('aria-pressed', 'false');
  });
  const selectTracks = button('选择动画轨道', () => {
    const indices = scene.layers.flatMap((layer, index) => layer.keyframes ? [index] : []);
    if (!indices.length) return;
    session.selectedLayers = indices;
    session.selected = indices[0];
    session.selectedKeyframe = 0;
    refreshLayers();
  }, 'quiet');
  const selectionTools = row(selectedCount, multiSelect, selectTracks);
  selectionTools.classList.add('director-selection-tools');
  const groupName = element('input');
  groupName.type = 'text';
  groupName.maxLength = 64;
  groupName.setAttribute('aria-label', '图层组名称');
  groupName.placeholder = '组名';
  const group = button('组合选择', () => {
    const indices = selectedIndices().filter(index => !session.locks[index]);
    const name = groupName.value.trim();
    if (indices.length < 2) return message('选择至少两个图层再分组。', 'error');
    if (!name || name !== groupName.value || new TextEncoder().encode(name).length > 64 || /[\u0000-\u001f\u007f-\u009f]/.test(name)) {
      return message('组名须为 1–64 字节且不含首尾空格或控制字符。', 'error');
    }
    remember();
    for (const index of indices) scene.layers[index].group = name;
    changed();
    refreshLayers();
  });
  const selectGroup = button('选择同组', () => {
    const name = scene.layers[session.selected]?.group;
    if (!name) return message('当前图层尚未分组。', 'error');
    session.selectedLayers = scene.layers.flatMap((layer, index) => layer.group === name ? [index] : []);
    refreshLayers();
  }, 'quiet');
  const ungroup = button('取消分组', () => {
    const indices = selectedIndices().filter(index => scene.layers[index].group && !session.locks[index]);
    if (!indices.length) return;
    remember();
    for (const index of indices) delete scene.layers[index].group;
    changed();
    refreshLayers();
  }, 'quiet');
  const lockSelected = button('锁定选择', () => {
    const indices = selectedIndices();
    const locked = indices.every(index => session.locks[index]);
    session.locks.length = scene.layers.length;
    for (const index of indices) session.locks[index] = !locked;
    refreshLayers();
  }, 'quiet');
  const toggleSelected = button('隐藏选择', () => {
    const indices = selectedIndices().filter(index => !session.locks[index]);
    if (!indices.length) return;
    const hidden = !indices.every(index => scene.layers[index].disabled);
    remember();
    for (const index of indices) scene.layers[index].disabled = hidden;
    changed();
    refreshLayers();
  }, 'quiet');
  const deleteSelected = button('删除选择', () => {
    const indices = selectedIndices().filter(index => !session.locks[index]);
    if (scene.layers.length - indices.length < 1) return message('场景至少保留一个图层。', 'error');
    if (!indices.length || !confirm('删除选中的 ' + indices.length + ' 个未锁定图层？保存并应用后生效。')) return;
    remember();
    for (const index of [...indices].sort((a, b) => b - a)) {
      scene.layers.splice(index, 1);
      session.locks.splice(index, 1);
    }
    session.selected = Math.max(0, Math.min(session.selected, scene.layers.length - 1));
    session.selectedLayers = [session.selected];
    changed();
    refreshLayers();
  }, 'quiet danger');
  const timing = element('div', 'director-batch-timing');
  const shift = element('input');
  shift.type = 'number';
  shift.min = '-3600000';
  shift.max = '3600000';
  shift.step = '1';
  shift.value = '100';
  shift.setAttribute('aria-label', '轨道平移量（毫秒）');
  const shiftLabel = element('label', '', '平移量（毫秒）');
  shiftLabel.append(shift);
  const moveTracks = button('平移轨道', () => editTrackStarts(false), 'quiet');
  const alignTracks = button('对齐到播放头', () => editTrackStarts(true), 'quiet');
  const trackScope = element('p', 'description');
  timing.append(shiftLabel, moveTracks, alignTracks, trackScope);

  function editTrackStarts(align) {
    const tracks = selectedIndices().filter(index => !session.locks[index] && scene.layers[index].keyframes)
      .map(index => scene.layers[index].keyframes);
    if (!tracks.length) return;
    if (!align && (!shift.checkValidity() || !Number.isInteger(shift.valueAsNumber))) {
      return message('请输入 −3600000 至 3600000 之间的整数毫秒数。', 'error');
    }
    const starts = tracks.map(track => align ? session.timelineCursor : (track.offset_ms || 0) + shift.valueAsNumber);
    if (starts.some(start => !Number.isInteger(start) || start < 0 || start > 3600000)) {
      return message('轨道开始时间须在 0 至 3600000 毫秒内。请减小平移量或移动播放头。', 'error');
    }
    if (tracks.every((track, index) => (track.offset_ms || 0) === starts[index])) return;
    remember();
    tracks.forEach((track, index) => { track.offset_ms = starts[index]; });
    changed();
    refreshLayers();
  }

  const batchActions = element('div', 'row director-batch-actions');
  batchActions.append(groupName, group, selectGroup, ungroup, lockSelected, toggleSelected, deleteSelected);
  batchTools.append(batchSummary, selectionTools, timing, batchActions,
    element('p', 'description', '开启「点选多层」后逐个选择图层。键盘可用 Shift 连选或 Ctrl/⌘ 多选。'));
  const wizardPanel = element('section', 'director-wizard');
  wizardPanel.setAttribute('aria-label', '常用图层向导');
  const wizardTemplates = element('div', 'director-wizard-templates');
  const wizardDefinitions = [
    ['text', '标题文字', '输入中文说明、编号或提示'],
    ['clock', '时间水印', '显示网关本地时间'],
    ['image', '图片水印', '从受控目录选择 PNG 或 JPEG'],
    ['mask', '隐私遮罩', '默认遮住完整画面，避免隐私泄露'],
    ['resize', '缩小画面', '降低后续处理量，默认 720p'],
    ['crop', '裁剪视角', '建立小范围裁剪，再调整区域'],
    ['video', '全屏视频插播', '选择已验证 MP4、MKV 或 TS，结束后恢复摄像机']
  ];
  for (const [type, title, detail] of wizardDefinitions) {
    const add = button('', () => addWizardLayer(type), 'director-wizard-template');
    add.dataset.wizardLayer = type;
    add.append(element('strong', '', title), element('small', '', detail));
    wizardTemplates.append(add);
  }
  wizardPanel.append(element('h3', '', '从常用用途开始'), wizardTemplates,
    element('p', 'description', '模板只创建编辑草稿。完成字段校验后保存，使用“保存并应用”后才会更新运行配置。'));
  const layerList = element('div', 'layer-list director-layer-strip');
  layerList.id = 'director-layer-strip';
  layerList.setAttribute('role', 'list');
  layerList.setAttribute('aria-label', '编排场景图层顺序');
  const sceneTracks = element('section', 'director-track-overview');
  sceneTracks.setAttribute('aria-label', '场景动画轨道');
  strip.append(stripHeading, historyTools, batchTools, wizardPanel, layerTools, layerList, sceneTracks);

  function setDirectorEditMode(mode) {
    if (mode !== 'wizard' && mode !== 'expert') return;
    directorEditMode = mode;
    try {
      localStorage.setItem('streambridge.director.edit-mode', mode);
    } catch {
      // The current page still keeps the selected mode if storage is unavailable.
    }
    wizardMode.setAttribute('aria-pressed', String(mode === 'wizard'));
    expertMode.setAttribute('aria-pressed', String(mode === 'expert'));
    wizardPanel.hidden = mode !== 'wizard';
    layerTools.hidden = mode !== 'expert';
    refreshLayers();
  }

  function addWizardLayer(type) {
    if (!scene || directorLayerCount(filter) >= 32) {
      return message('图层预算已满，不能新增图层。', 'error');
    }
    const layer = newLayer(type);
    if (type === 'text') Object.assign(layer, {text: '场景文字', x: 32, y: 32, size: 28, color: '#ffffff'});
    if (type === 'clock') Object.assign(layer, {x: 32, y: 32, size: 24, color: '#ffffff'});
    if (type === 'image') Object.assign(layer, {x: 32, y: 32, width: 160, height: 90});
    if (type === 'mask') Object.assign(layer, {full_frame: true});
    if (type === 'crop') Object.assign(layer, {x: 0, y: 0, width: 16, height: 16});
    if (type === 'video') Object.assign(layer, {full_frame: true});
    remember();
    session.selected = scene.layers.push(layer) - 1;
    session.selectedLayers = [session.selected];
    directorInspector = 'layer';
    changed();
    refreshLayers();
    inspectorBody.querySelector('input, select, textarea, button')?.focus();
  }

  function snapshot() {
    return structuredClone({layers: scene.layers, selected: session.selected,
      selectedLayers: session.selectedLayers, locks: session.locks,
      selectedKeyframe: session.selectedKeyframe, timelineCursor: session.timelineCursor});
  }

  function selectedIndices() {
    return [...new Set((session.selectedLayers || [session.selected]).filter(index =>
      Number.isInteger(index) && index >= 0 && index < scene.layers.length))].sort((a, b) => a - b);
  }

  function selectLayer(index, event) {
    const current = selectedIndices();
    if (session.selected !== index) session.selectedKeyframe = 0;
    if (event.shiftKey) {
      const start = session.selected;
      session.selectedLayers = Array.from({length: Math.abs(index - start) + 1}, (_, offset) =>
        Math.min(index, start) + offset);
    } else if (event.ctrlKey || event.metaKey || multiSelect.getAttribute('aria-pressed') === 'true') {
      const next = new Set(current);
      if (next.has(index)) next.delete(index);
      else next.add(index);
      session.selectedLayers = [...next].sort((a, b) => a - b);
      if (!session.selectedLayers.length) session.selectedLayers = [index];
    } else {
      session.selectedLayers = [index];
    }
    session.selected = session.selectedLayers.includes(index) ? index : session.selectedLayers.at(-1);
    directorInspector = 'layer';
    refreshLayers();
  }

  function translateLayerGroup({layer, index, deltaX, deltaY, width, height}) {
    if (layer.keyframes) translateKeyframes(layer, deltaX, deltaY, width, height);
    if (!layer.group) return;
    for (let peerIndex = 0; peerIndex < scene.layers.length; peerIndex++) {
      const peer = scene.layers[peerIndex];
      if (peerIndex === index || peer.group !== layer.group || peer.full_frame || session.locks[peerIndex]) continue;
      for (const [axis, delta, total] of [['x', deltaX, width], ['y', deltaY, height]]) {
        if (!delta) continue;
        const percentKey = axis + '_percent';
        if (peer[percentKey] != null) peer[percentKey] = Math.max(0, Math.min(100, peer[percentKey] + 100 * delta / total));
        else peer[axis] = Math.max(0, Math.min(8192, peer[axis] + delta));
      }
      if (peer.keyframes) translateKeyframes(peer, deltaX, deltaY, width, height);
    }
  }

  function translateKeyframes(layer, deltaX, deltaY, width, height) {
    for (const frame of layer.keyframes.frames) {
      if (frame.x != null && deltaX) frame.x = Math.max(0, Math.min(1, frame.x + deltaX / width));
      if (frame.y != null && deltaY) frame.y = Math.max(0, Math.min(1, frame.y + deltaY / height));
    }
  }

  function renderTimelineOverview() {
    sceneTracks.replaceChildren();
    const tracks = scene.layers.flatMap((layer, index) => layer.keyframes ? [{layer, index}] : []);
    sceneTracks.hidden = tracks.length === 0;
    if (!tracks.length) {
      session.syncTimelineCursor = undefined;
      return;
    }
    const duration = Math.max(...tracks.map(({layer}) => keyframeTrackEnd(layer.keyframes)));
    const heading = row(element('h3', '', '场景时间轴'), element('span', 'description', tracks.length + ' 条轨道'));
    const playhead = element('input', 'director-scene-playhead');
    playhead.type = 'range';
    playhead.min = '0';
    playhead.max = String(duration);
    playhead.step = '1';
    playhead.setAttribute('aria-label', '场景共同媒体时间');
    const time = element('output', 'director-scene-time');
    session.syncTimelineCursor = value => {
      session.timelineCursor = Math.max(0, Math.min(duration, Math.round(value || 0)));
      playhead.value = String(session.timelineCursor);
      const label = (session.timelineCursor / 1000).toFixed(2) + ' 秒';
      if (time.textContent !== label) time.textContent = label;
      sceneTracks.style.setProperty('--scene-playhead', session.timelineCursor / duration * 100 + '%');
    };
    session.syncTimelineCursor(session.timelineCursor);
    playhead.oninput = () => {
      session.syncTimelineCursor(playhead.valueAsNumber);
      session.animationPreview?.seek(session.timelineCursor, true, false);
    };
    const ruler = element('div', 'director-track-ruler');
    ruler.append(element('span', 'director-track-spacer'));
    const rulerScale = element('div', 'director-track-ruler-scale');
    for (let tick = 0; tick <= 4; tick++) {
      const label = element('span', '', ((duration * tick / 4) / 1000).toFixed(1) + ' s');
      label.style.left = tick * 25 + '%';
      rulerScale.append(label);
    }
    ruler.append(rulerScale);
    const rows = element('div', 'director-track-rows');
    for (const {layer, index} of tracks) {
      const animation = layer.keyframes;
      const offset = animation.offset_ms || 0;
      const track = element('div', 'director-track-row');
      const select = button('', () => selectLayer(index, {}), 'director-track-select');
      select.setAttribute('aria-label', '编辑动画轨道 ' + (layer.text || layer.file || layerTypes[layer.type]));
      select.setAttribute('aria-current', String(index === session.selected));
      select.append(element('strong', '', layer.text || layer.file || layerTypes[layer.type] || '图层 ' + (index + 1)),
        element('small', '', '延迟 ' + (offset / 1000).toFixed(2) + ' 秒'));
      const line = element('div', 'director-track-line');
      line.setAttribute('role', 'group');
      const loopCount = Math.max(1, animation.loops || 1);
      line.setAttribute('aria-label', '开始 ' + offset + ' 毫秒，共 ' + animation.frames.length + ' 个关键帧，播放 ' + loopCount + ' 次');
      if (offset > 0) {
        const delay = element('span', 'director-track-delay');
        delay.style.width = String(offset / duration * 100) + '%';
        delay.setAttribute('aria-hidden', 'true');
        line.append(delay);
      }
      animation.frames.forEach((frame, frameIndex) => line.append(renderTrackMarker(index, animation, frameIndex, duration, line)));
      track.dataset.layer = index;
      track.append(select, line);
      rows.append(track);
    }
    const scrubber = element('div', 'director-track-playhead');
    scrubber.append(element('span', 'director-track-spacer'), playhead, time);
    sceneTracks.append(heading, rows, ruler, scrubber,
      element('p', 'description', '点选或拖动关键帧。方向键微调 10 毫秒，按住 Shift 微调 100 毫秒。使用“预览草稿”核对 FFmpeg 的完整组合输出。'));
  }

  function renderTrackMarker(index, animation, frameIndex, duration, line) {
    const frame = animation.frames[frameIndex];
    const offset = animation.offset_ms || 0;
    const fixed = frameIndex === 0 || session.locks[index];
    const marker = button('', () => {
      if (!dragged) select(frame.at_ms);
      dragged = false;
    }, 'director-track-keyframe');
    marker.setAttribute('aria-current', String(directorInspector === 'layer' && session.selected === index &&
      (session.selectedKeyframe || 0) === frameIndex));
    marker.classList.toggle('fixed', Boolean(fixed));
    marker.dataset.keyframe = frameIndex;
    let dragged = false, drag;
    update(frame.at_ms);
    if (fixed) return marker;
    marker.setAttribute('aria-keyshortcuts', 'ArrowLeft ArrowRight Shift+ArrowLeft Shift+ArrowRight');
    marker.addEventListener('keydown', event => {
      if (event.altKey || event.ctrlKey || event.metaKey || !['ArrowLeft', 'ArrowRight'].includes(event.key)) return;
      event.preventDefault();
      const step = event.shiftKey ? 100 : 10;
      select(bound(frame.at_ms + (event.key === 'ArrowLeft' ? -step : step)));
    });
    marker.addEventListener('pointerdown', event => {
      if (!event.isPrimary || event.button !== 0) return;
      dragged = false;
      drag = {pointer: event.pointerId, x: event.clientX, at: frame.at_ms, width: line.getBoundingClientRect().width};
      marker.setPointerCapture(event.pointerId);
    });
    marker.addEventListener('pointermove', event => {
      if (drag?.pointer !== event.pointerId) return;
      const distance = event.clientX - drag.x;
      if (!dragged && Math.abs(distance) < 3) return;
      dragged = true;
      drag.at = bound(frame.at_ms + Math.round(distance / Math.max(1, drag.width) * duration));
      update(drag.at);
    });
    marker.addEventListener('pointerup', event => {
      if (drag?.pointer !== event.pointerId) return;
      const {at} = drag;
      drag = undefined;
      if (dragged) select(at);
    });
    marker.addEventListener('lostpointercapture', () => {
      if (!drag) return;
      drag = undefined;
      dragged = false;
      update(frame.at_ms);
    });
    return marker;

    function bound(at) {
      return Math.max(animation.frames[frameIndex - 1].at_ms + 1,
        Math.min(at, animation.frames[frameIndex + 1] ? animation.frames[frameIndex + 1].at_ms - 1 : 3600000));
    }

    function update(at) {
      marker.style.setProperty('--keyframe-position', (offset + at) / duration * 100 + '%');
      const label = '关键帧 ' + (frameIndex + 1) + '，场景时间 ' + ((offset + at) / 1000).toFixed(3) + ' 秒';
      marker.title = label;
      marker.setAttribute('aria-label', label);
    }

    function select(at) {
      if (at !== frame.at_ms) {
        remember();
        frame.at_ms = at;
        changed();
      }
      session.selected = index;
      session.selectedLayers = [index];
      session.selectedKeyframe = frameIndex;
      session.timelineCursor = offset + at;
      directorInspector = 'layer';
      refreshLayers();
      if (inspectorBody.scrollHeight > inspectorBody.clientHeight) {
        const timeline = inspectorBody.querySelector('.director-timeline');
        if (timeline) inspectorBody.scrollTop += timeline.getBoundingClientRect().top - inspectorBody.getBoundingClientRect().top;
      }
      sceneTracks.querySelector('.director-track-row[data-layer="' + index + '"] [data-keyframe="' + frameIndex + '"]')
        ?.focus({preventScroll: true});
    }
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
    session.selectedLayers = saved.selectedLayers || [saved.selected];
    session.locks = saved.locks;
    session.selectedKeyframe = saved.selectedKeyframe;
    session.timelineCursor = saved.timelineCursor;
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
    session.selectedLayers = [dest];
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
    session.selectedLayers = [session.selected];
    changed();
    refreshLayers();
  }

  function refreshLayers() {
    renderLibrary();
    layerList.replaceChildren();
    const selected = scene?.layers[session?.selected];
    const indices = scene ? selectedIndices() : [];
    const allLocked = indices.length > 0 && indices.every(index => session.locks[index]);
    const editable = indices.filter(index => !session.locks[index]);
    const allHidden = editable.length > 0 && editable.every(index => scene.layers[index].disabled);
    selectedCount.textContent = indices.length + ' 个图层已选中';
    selectTracks.disabled = !scene?.layers.some(layer => layer.keyframes);
    multiSelect.disabled = !scene || scene.layers.length < 2;
    selectGroup.disabled = !selected?.group;
    lockSelected.textContent = allLocked ? '解锁选择' : '锁定选择';
    lockSelected.disabled = !indices.length;
    toggleSelected.textContent = allHidden ? '显示选择' : '隐藏选择';
    toggleSelected.disabled = !editable.length;
    deleteSelected.disabled = !editable.length || scene.layers.length - editable.length < 1;
    const editableTracks = editable.filter(index => scene.layers[index].keyframes);
    timing.hidden = !indices.some(index => scene.layers[index].keyframes);
    shift.disabled = moveTracks.disabled = alignTracks.disabled = !editableTracks.length;
    trackScope.textContent = '调整 ' + editableTracks.length + ' 条未锁定动画轨道的开始时间。负数向前移动。';
    group.disabled = editable.length < 2;
    ungroup.disabled = !editable.some(index => scene.layers[index].group);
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
        const choose = button('', event => selectLayer(index, event));
        const detail = [layer.group ? '组 ' + layer.group : '', layer.text || layer.file || '图层 ' + (index + 1)].filter(Boolean).join(' · ');
        choose.append(element('strong', '', name), element('small', '', detail));
        choose.setAttribute('aria-current', String(index === session.selected));
        choose.setAttribute('aria-selected', String(indices.includes(index)));
        choose.classList.toggle('inactive', Boolean(layer.disabled));
        choose.title = (session.locks[index] ? '已锁定 · ' : '') + '选择' + name + '，按住 Shift 或 Ctrl/⌘ 可多选';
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
    renderTimelineOverview();
    refreshInspector();
  }

  function refreshInspector() {
    session?.animationPreview?.stop();
    directorAssetPickerStop?.();
    inspectorBody.replaceChildren();
    position.replaceChildren();
    sceneTab.setAttribute('aria-pressed', String(directorInspector === 'scene'));
    layerTab.setAttribute('aria-pressed', String(directorInspector === 'layer'));
    layerTab.disabled = !scene?.layers.length;
    if (!scene) {
      position.append(element('div', 'director-canvas-empty', '从场景库创建一个场景，开始编排图层。'));
      inspectorBody.append(element('h3', '', '可复用的场景'), element('p', 'description', '场景可手动触发、临时切换或叠加。Standard 模板可加入受控本地全屏视频素材，播放到文件结束后回到摄像机画面。'));
      return;
    }
    const layer = scene.layers[session.selected];
    const fields = element('div', 'grid director-property-fields');
    fields.addEventListener('input', remember, true);
    if (layer && directorEditMode === 'wizard' && directorInspector === 'layer') {
      renderWizardFields(fields, layer);
    } else if (layer) {
      layerFields(fields, layer, refreshLayers, signal);
    }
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
      if (directorEditMode === 'wizard') {
        inspectorBody.append(element('p', 'hint director-wizard-hint', wizardLayerHint(layer)));
      }
      if (locked && layer.type === 'video') {
        inspectorBody.append(element('p', 'description', '该图层已锁定。解锁后可选择视频素材。'));
      } else if (directorEditMode === 'wizard' && layer.type === 'video') {
        renderWizardVideoAsset(inspectorBody, layer, refreshLayers, signal);
      } else if (!locked && directorEditMode === 'wizard' && layer.type !== 'image' && layer.type !== 'text' && layer.type !== 'clock') {
        inspectorBody.append(fields, element('p', 'description', '需要更多图层字段时切换到专家模式。'));
      } else {
        inspectorBody.append(fields);
      }
      if (!locked && ['image', 'text', 'clock', 'crop'].includes(layer.type)) {
        if (['image', 'text', 'clock'].includes(layer.type)) renderAssetPicker(inspectorBody, layer, refreshLayers, signal);
        if (layer.type !== 'image' || !layer.full_frame) {
          renderKeyframeEditor(inspectorBody, layer, session, refreshLayers, remember, signal, renderTimelineOverview);
        } else {
          inspectorBody.append(element('p', 'description', '全画幅背景图不参与位置或透明度动画，可在素材选择后按 contain 比例铺满画面。'));
        }
      }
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
      field(scene, 'audio', '音频', {initial: 'camera', wide: true, choices: sceneAudioChoices}),
      numberField(scene, 'priority', '优先级', -1000, 1000),
      numberField(scene, 'cooldown_ms', '冷却（毫秒）', 0, 600000),
      field(scene, 'debounce_ms', '防抖等待（毫秒）', {min: 0, max: 60000, initial: 0, wide: true, hint: '防抖结束后开始计算临时场景或叠加的持续时间。'}));
    const alertTriggers = element('section', 'director-alert-triggers wide');
    alertTriggers.append(element('h4', '', '告警触发'), element('p', 'description', '出现所选告警时切入场景，告警解除后恢复。'));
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
    const scheduled = element('section', 'director-alert-triggers wide');
    scheduled.append(element('h4', '', '定时触发'),
      toggle('按时段自动启用场景', Boolean(scene.trigger_schedule), enabled => {
        if (enabled) scene.trigger_schedule = newSchedule();
        else delete scene.trigger_schedule;
        changed();
        render();
      }));
    if (scene.trigger_schedule) {
      const schedule = element('div', 'grid');
      scheduleFields(schedule, scene.trigger_schedule);
      scheduled.append(schedule, element('p', 'description', '在时段内使用此场景的优先级，结束后恢复。手动取消后本次时段保持取消，下个时段重新触发。'));
    }
    settings.append(scheduled, renderHotspotEditor());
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

  function renderHotspotEditor() {
    const section = element('section', 'director-hotspots wide');
    section.setAttribute('aria-label', '仅工作台网页热点');
    section.append(element('h4', '', '网页交互热点'),
      element('p', 'description', '热点只显示在当前工作台预览中，不会烧录进视频。点击动作可切换已配置场景或触发工作流入口。'));
    const list = element('div', 'director-hotspot-list');
    scene.hotspots ||= [];
    const sceneChoices = Object.fromEntries(scenes.map(item => [item.id, item.name || item.id]));
    scene.hotspots.forEach((hotspot, index) => {
      const item = element('section', 'director-hotspot');
      const fields = element('div', 'grid director-property-fields');
      fields.append(field(hotspot, 'id', '热点 ID', {required: true}),
        field(hotspot, 'label', '按钮名称', {required: true}),
        field(hotspot, 'action', '点击动作', {choices: {scene: '切换场景', workflow: '触发工作流'}, wide: true}),
        numberField(hotspot, 'x_percent', '左侧（%）', 0, 100, '', 'any'),
        numberField(hotspot, 'y_percent', '顶部（%）', 0, 100, '', 'any'),
        numberField(hotspot, 'width_percent', '宽度（%）', 1, 100, '', 'any'),
        numberField(hotspot, 'height_percent', '高度（%）', 1, 100, '', 'any'));
      const actionSelect = fields.querySelector('[data-field="action"]');
      actionSelect.onchange = () => {
        if (hotspot.action === 'scene') {
          delete hotspot.workflow_node_id;
          hotspot.target_scene ||= scenes.find(item => item.id !== scene.id)?.id || scene.id;
        } else {
          delete hotspot.target_scene;
          hotspot.workflow_node_id ||= 'graph.' + scene.id;
        }
        changed();
        render();
      };
      if (hotspot.action === 'scene') {
        fields.append(field(hotspot, 'target_scene', '目标场景', {required: true, choices: sceneChoices, wide: true}));
      } else {
        const nodeID = field(hotspot, 'workflow_node_id', '工作流入口节点 ID', {required: true, wide: true,
          hint: '输入工作流节点 ID，最长 54 个字符。图入口通常为 graph.<工作流 ID>。'});
        nodeID.querySelector('input').maxLength = 54;
        fields.append(nodeID);
      }
      fields.addEventListener('input', () => { changed(); renderLibrary(); });
      const remove = button('删除热点', () => {
        scene.hotspots.splice(index, 1);
        changed();
        render();
      }, 'quiet danger');
      item.append(element('h5', '', hotspot.label || '网页热点 ' + (index + 1)), fields, remove);
      list.append(item);
    });
    const add = button('新增网页热点', () => {
      if (scene.hotspots.length >= 16) return message('每个场景最多 16 个网页热点。', 'error');
      let id = 'hotspot-' + (scene.hotspots.length + 1);
      for (let suffix = 2; scene.hotspots.some(item => item.id === id); suffix++) id = 'hotspot-' + suffix;
      const index = scene.hotspots.length;
      scene.hotspots.push({id, label: '切换场景', x_percent: 4 + (index % 4) * 23,
        y_percent: 4 + Math.floor(index / 4) * 15, width_percent: 20, height_percent: 10,
        action: 'scene', target_scene: scenes.find(item => item.id !== scene.id)?.id || scene.id});
      changed();
      render();
    });
    add.disabled = scene.hotspots.length >= 16;
    section.append(list, add);
    return section;
  }

  function renderWizardFields(fields, layer) {
    if (layer.type === 'resize') {
      resizeFields(fields, layer);
      return;
    }
    if (layer.type === 'text') {
      const content = field(layer, 'text', '显示内容', {required: true, wide: true, placeholder: '例如：北门值守'});
      content.querySelector('input').maxLength = 1024;
      fields.append(content,
        numberField(layer, 'x', '水平位置', 0, 8192),
        numberField(layer, 'y', '垂直位置', 0, 8192),
        numberField(layer, 'size', '字号', 8, 256),
        wizardColorField(layer));
      return;
    }
    if (layer.type === 'clock') {
      fields.append(numberField(layer, 'x', '水平位置', 0, 8192),
        numberField(layer, 'y', '垂直位置', 0, 8192),
        numberField(layer, 'size', '字号', 8, 256),
        wizardColorField(layer));
      return;
    }
    if (layer.type === 'image') {
      fields.append(numberField(layer, 'x', '水平位置', 0, 8192),
        numberField(layer, 'y', '垂直位置', 0, 8192),
        numberField(layer, 'width', '显示宽度', 0, 8192, '0 表示按原始比例显示。'),
        numberField(layer, 'height', '显示高度', 0, 8192, '0 表示按原始比例显示。'));
      return;
    }
    if (layer.type === 'mask') {
      const fullFrame = toggle('全画幅遮罩（整幅输出为黑色）', Boolean(layer.full_frame), enabled => {
        layer.full_frame = enabled;
        if (!enabled) Object.assign(layer, {x: 0, y: 0, width: 160, height: 96});
        refreshLayers();
      });
      fields.append(fullFrame);
      if (!layer.full_frame) fields.append(numberField(layer, 'x', '区域水平位置', 0, 8192),
        numberField(layer, 'y', '区域垂直位置', 0, 8192),
        numberField(layer, 'width', '区域宽度', 2, 8192),
        numberField(layer, 'height', '区域高度', 2, 8192));
      return;
    }
    if (layer.type === 'crop') {
      fields.append(numberField(layer, 'x', '区域水平位置', 0, 8192, '', 2),
        numberField(layer, 'y', '区域垂直位置', 0, 8192, '', 2),
        numberField(layer, 'width', '裁剪宽度', 2, 8192, '使用偶数尺寸，且不得超出输入画面。', 2),
        numberField(layer, 'height', '裁剪高度', 2, 8192, '使用偶数尺寸，且不得超出输入画面。', 2));
    }
  }

  function wizardColorField(layer) {
    const control = field(layer, 'color', '文字颜色', {required: true, initial: '#ffffff'});
    const input = control.querySelector('input');
    input.pattern = '#[0-9a-fA-F]{6}';
    input.title = '请使用 #RRGGBB 格式，例如 #ffffff。';
    return control;
  }

  function wizardLayerHint(layer) {
    switch (layer.type) {
    case 'text': return layer.text?.trim() ? '中文文字水印已就绪。应用前会校验内容、颜色和字号。' : '请输入文字内容后再保存。';
    case 'clock': return '时间使用网关本地时钟；如需时区或字体等高级设置，请切换专家模式。';
    case 'image': return layer.file ? '已选择图片素材。仅支持验证过的 PNG 或 JPEG。' : '先从受控素材目录选择或导入 PNG/JPEG，再保存。视频文件不能用作图片图层。';
    case 'mask': return layer.full_frame ? '当前为安全默认值，整幅输出将被黑色遮挡。局部区域可以关闭全画幅后设置。' : '隐私遮罩是不透明的；应用时区域超出画面会被拒绝，不会回退到未遮挡画面。';
    case 'resize': return '放在降噪和去雾之前，可减少这两步的计算量。';
    case 'crop': return '裁剪区域要落在输入画面范围内，宽高和坐标应为偶数像素；越界时无法应用。';
    case 'video': return layer.file ? '在场景属性中选择播放音轨。' : '请选择已校验的 MP4、MKV 或 TS 文件。';
    default: return '当前图层配置会在保存时校验。';
    }
  }

  function renderWizardVideoAsset(container, layer, refresh, signal) {
    const panel = element('section', 'director-asset-picker director-wizard-video-picker');
    panel.append(element('h4', '', '视频素材'));
    const controls = element('div', 'row');
    const select = element('select');
    select.setAttribute('aria-label', '全屏插播视频素材');
    select.add(new Option('读取受控视频目录…', ''));
    select.disabled = true;
    const choose = button('检查并选择', async () => {
      if (!select.value || signal.aborted) return;
      choose.disabled = true;
      status.textContent = '正在检查本地视频属性…';
      try {
        const asset = await probeDirectorAsset(select.value, signal);
        if (!asset || asset.kind !== 'video' || asset.validated !== true) {
          throw new Error('视频未通过目录校验。');
        }
        layer.file = asset.file;
        status.textContent = asset.file + ' · ' + asset.video_codec + ' · ' + asset.width + '×' + asset.height +
          ' · ' + asset.fps + ' fps · ' + asset.duration_seconds + ' 秒 · 已选择。';
        changed();
        refresh();
      } catch (error) {
        if (error.name !== 'AbortError' && !signal.aborted) status.textContent = error.message;
      } finally {
        choose.disabled = signal.aborted;
      }
    }, 'primary');
    choose.disabled = true;
    controls.append(select, choose);
    const status = element('p', 'description', '视频只从受控本地目录读取，不会访问任意网络地址。');
    panel.append(controls, status, element('p', 'description', '插播可使用摄像机、素材音轨、混音或静音。素材结束后恢复基础画面。'));
    container.append(panel);
    loadDirectorAssets(signal).then(result => {
      const videos = (result.items || []).filter(item => item.kind === 'video' && (item.probe_required || item.validated));
      select.replaceChildren(new Option(videos.length ? '选择一个视频素材…' : '没有可用视频素材', ''));
      for (const item of videos) {
        select.add(new Option(item.file + (item.validated ? '' : ' · 待检查'), item.file));
      }
      if (layer.file && videos.some(item => item.file === layer.file)) select.value = layer.file;
      select.disabled = signal.aborted || videos.length === 0;
      choose.disabled = signal.aborted || videos.length === 0;
      if (!videos.length) status.textContent = '受控目录中没有视频。请配置 STREAMBRIDGE_ASSETS 并导入受支持的 MP4、MKV 或 TS 文件。';
    }).catch(error => {
      if (error.name !== 'AbortError' && !signal.aborted) status.textContent = error.message;
    });
    select.addEventListener('change', () => {
      choose.disabled = signal.aborted || !select.value;
    });
  }

  workspace.addEventListener('keydown', event => {
    if (!scene || event.target.closest('input, textarea, select, [contenteditable=true]')) return;
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === 'z') {
      event.preventDefault();
      restore(event.shiftKey ? session.future : session.past, event.shiftKey ? session.past : session.future);
    }
  }, {signal});
  setDirectorEditMode(directorEditMode);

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
    positionHotspotOverlay();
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
    const actions = {trigger: '触发', cancel: '取消', renew: '续期', expire: '到期恢复', advance: '状态切换', activate: '激活', clear: '清理',
      cruise_start: '开始巡航', cruise_step: '切换预置位', cruise_pause: '暂停巡航', cruise_resume: '恢复巡航', cruise_stop: '停止巡航'};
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
  let runtimeError = false;
  let commandGeneration = 0;
  async function refreshRuntime() {
    if (reading || directorSending || signal.aborted || !stream) return;
    reading = true;
    const generation = commandGeneration;
    refresh.disabled = true;
    try {
      const result = await request('director', signal, {source: source.id, filter: filter.id, action: 'status'});
      if (signal.aborted || generation !== commandGeneration) return;
      if (runtimeError || JSON.stringify(directorRuntime) !== JSON.stringify(result.current)) {
        if (runtimeError) feedback.hidden = true;
        runtimeError = false;
        directorRuntime = result.current;
        renderRuntime();
      }
    } catch (error) {
      if (signal.aborted || generation !== commandGeneration) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      runtimeError = true;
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
    runtimeError = false;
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
    // Refresh on the first tick after a scheduled transition. A fixed
    // three-second poll can leave a short preset stale for most of its run.
    const due = directorRuntime?.next_change && Date.parse(directorRuntime.next_change) <= Date.now();
    if (due || ticks % 3 === 0) refreshRuntime();
  }, 1000);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) refreshRuntime();
  }, {signal});
  signal.addEventListener('abort', () => clearInterval(timer), {once: true});
}
