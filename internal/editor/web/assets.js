"use strict";

let directorAssetsCache;
let directorImagePreview;
let directorAssetPickerStop;

function clearAssetCache() {
  directorAssetsCache = undefined;
  if (directorImagePreview) URL.revokeObjectURL(directorImagePreview.url);
  directorImagePreview = undefined;
}

async function loadDirectorAssets(signal) {
  if (directorAssetsCache) return directorAssetsCache;
  const response = await fetch('/api/assets', {
    headers: {Authorization: `Bearer ${editCode}`}, cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (signal.aborted) throw new DOMException('读取取消', 'AbortError');
  if (!response.ok) throw new Error(result.error || '素材目录读取失败。');
  directorAssetsCache = result;
  return result;
}

async function probeDirectorAsset(file, signal) {
  return (await probeAsset(file, signal)).asset;
}

async function probeAsset(file, signal, optimize = false) {
  const response = await fetch('/api/assets/probe', {
    method: 'POST', headers: {Authorization: `Bearer ${editCode}`, 'Content-Type': 'application/json'},
    body: JSON.stringify(optimize ? {file, optimize} : {file}), cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (signal.aborted) throw new DOMException('读取取消', 'AbortError');
  if (!response.ok) throw new Error(result.error || '素材检查失败。');
  return result;
}

function videoAssetDescription(asset) {
  return asset.video_codec + ' · ' + asset.width + '×' + asset.height + ' · ' + asset.fps + ' fps · ' + asset.duration_seconds + ' 秒';
}

const assetExtensions = {
  image: ['png', 'jpg', 'jpeg'], video: ['mp4', 'mkv', 'ts'],
  text: ['txt'], json: ['json'], font: ['ttf', 'ttc', 'otf']
};
const assetKinds = {
  image: assetExtensions.image, video: assetExtensions.video,
  text: [...assetExtensions.text, ...assetExtensions.json, ...assetExtensions.font],
  clock: assetExtensions.font, widget: assetExtensions.font
};

function assetFilePicker(input) {
  const defaultText = '选择本机文件';
  const label = element('label', 'choose-logo');
  const name = element('span');
  const sync = () => { name.textContent = label.title = input.files[0]?.name || defaultText; };
  input.addEventListener('change', sync);
  label.append(input, name);
  sync();
  return {label, sync};
}

async function assetPreviewURL(file, video, signal) {
  const response = await fetch('/api/assets/content?file=' + encodeURIComponent(file), {
    headers: {Authorization:'Bearer ' + editCode}, redirect:'error', cache:'no-store', signal
  });
  const size = Number(response.headers.get('Content-Length'));
  const limit = (video ? 64 : 8) * 1048576;
  if (!response.ok || !response.headers.get('Content-Type')?.startsWith(video ? 'video/' : 'image/') || !size || size > limit) {
    await response.body?.cancel();
    throw new Error(size > limit ? '浏览器预览限 ' + limit / 1048576 + ' MiB。' : '无法读取预览。');
  }
  const blob = await response.blob();
  if (signal.aborted) throw new DOMException('预览取消', 'AbortError');
  if (blob.size !== size) throw new Error('素材预览读取不完整。');
  return URL.createObjectURL(blob);
}

let assetStoryboardSequence = 0;

function assetStoryboardControl(signal, selection) {
  const panel = element('section', 'asset-storyboard');
  panel.hidden = true;
  panel.id = 'asset-storyboard-' + ++assetStoryboardSequence;
  panel.setAttribute('aria-labelledby', panel.id + '-title');
  const trigger = button(selection ? '用图带选段' : '缩略图与关键帧', () => {
    if (controller) close(true);
    else open();
  }, 'quiet asset-storyboard-trigger');
  trigger.setAttribute('aria-controls', panel.id);
  trigger.setAttribute('aria-expanded', 'false');
  trigger.hidden = true;
  let controller, file = '', refresh;
  function reveal(node) {
    node.style.scrollMarginBlockStart = toolbar.offsetHeight + 12 + 'px';
    node.scrollIntoView({block:node === panel ? 'center' : 'nearest', inline:'nearest'});
  }
  function close(focus = false) {
    controller?.abort();
    controller = refresh = undefined;
    panel.hidden = true;
    panel.replaceChildren();
    trigger.setAttribute('aria-expanded', 'false');
    if (focus && !signal.aborted) {
      trigger.focus({preventScroll:true});
      reveal(trigger);
    }
  }
  function setFile(name) {
    if (name === file) return;
    close();
    file = name;
    const ext = name.split('.').pop().toLowerCase();
    trigger.hidden = readOnlyMode || !(assetExtensions.video.includes(ext) || !selection && assetExtensions.image.includes(ext));
  }
  async function open() {
    if (signal.aborted || trigger.hidden || document.hidden) return;
    close();
    controller = new AbortController();
    const local = controller.signal;
    const title = element('h3', '', selection ? '按画面选段' : '素材图带');
    title.id = panel.id + '-title';
    title.tabIndex = -1;
    const status = element('p', 'description', '正在读取素材并生成缩略图…');
    status.setAttribute('role', 'status');
    const closeButton = button('关闭', () => close(true), 'quiet');
    closeButton.setAttribute('aria-label', '关闭图带');
    const heading = row(title, closeButton);
    heading.classList.add('asset-storyboard-heading');
    const body = element('div', 'asset-storyboard-body');
    const selected = selection ? element('p', 'description asset-storyboard-file', '当前节目素材 · ' + file) : null;
    panel.replaceChildren(...[heading, selected, status, body].filter(Boolean));
    panel.hidden = false;
    trigger.setAttribute('aria-expanded', 'true');
    title.focus({preventScroll:true});
    reveal(title);
    function retry(text, error) {
      status.textContent = text;
      status.classList.toggle('danger', error);
      refresh = undefined;
      body.replaceChildren(button('重新生成', open, 'quiet'));
      if (document.activeElement === title) reveal(panel);
    }
    try {
      const {storyboard, reused} = await request('assets/storyboard', local, {file});
      if (local.aborted) return;
      const items = new AbortController();
      local.addEventListener('abort', () => items.abort(), {once:true});
      refresh = renderAssetStoryboard(body, storyboard, items.signal, selection);
      status.textContent = (reused ? '已复用图带 · ' : '') + (storyboard.kind === 'video'
        ? channelTimecode(storyboard.duration_ms) + ' · ' + (storyboard.keyframes_ms?.length || 0) + ' 个关键帧标记'
        : '静态图片 · ' + storyboard.frames.length + ' 张缩略图');
      const clear = button('清空缓存', async () => {
        clear.disabled = true;
        try {
          await request('assets/storyboard', local, {action:'clear'});
          if (local.aborted) return;
          items.abort();
          clear.remove();
          retry('已清空服务端图带缓存。', false);
          body.querySelector('button').focus({preventScroll:true});
          reveal(panel);
        } catch (error) {
          if (!local.aborted) { status.textContent = error.message; status.classList.add('danger'); }
        } finally { clear.disabled = false; }
      }, 'quiet');
      clear.setAttribute('aria-label', '清空图带缓存');
      clear.title = '清空本网关的临时缩略图和关键帧索引';
      closeButton.before(clear);
      // Loading can expand a panel that was initially just above the fold.
      // Respect a user who has since moved on to another control.
      if (document.activeElement === title) reveal(panel);
    } catch (error) {
      if (!local.aborted) retry(error.message || '无法读取素材图带。', true);
    }
  }
  panel.addEventListener('keydown', event => {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    event.preventDefault();
    event.stopPropagation();
    close(true);
  }, {signal});
  document.addEventListener('visibilitychange', () => { if (document.hidden) close(); }, {signal});
  signal.addEventListener('abort', () => close(), {once:true});
  return {panel, trigger, setFile, refresh:() => refresh?.()};
}

function renderAssetStoryboard(host, {kind, duration_ms: duration, keyframes_ms: keys = [], frames}, signal, selection) {
  const video = kind === 'video';
  const strip = element('div', 'asset-storyboard-strip');
  const positionLabel = element('output', 'asset-storyboard-position');
  let position = 0;
  const thumbnails = frames.map(({at_ms, jpeg}) => {
    const label = channelTimecode(at_ms);
    const picture = element('img');
    const raw = Uint8Array.from(atob(jpeg), byte => byte.charCodeAt(0));
    const url = URL.createObjectURL(new Blob([raw], {type:'image/jpeg'}));
    picture.src = url;
    picture.width = 160;
    picture.height = 90;
    picture.alt = video ? '' : '素材缩略图';
    signal.addEventListener('abort', () => URL.revokeObjectURL(url), {once:true});
    const tile = video ? button('', () => move(at_ms), 'asset-storyboard-tile') : element('div', 'asset-storyboard-tile');
    tile.append(picture);
    if (video) tile.append(element('span', '', label));
    strip.append(tile);
    return {tile, at:at_ms};
  });
  host.append(strip);
  if (!video) return;
  const range = element('input');
  range.type = 'range'; range.min = '0'; range.max = String(duration); range.step = '1';
  range.setAttribute('aria-label', '图带位置');
  const preceding = button('上一关键帧', () => move(adjacent(-1)), 'quiet');
  const following = button('下一关键帧', () => move(adjacent(1)), 'quiet');
  const controls = row(preceding, following);
  controls.classList.add('asset-storyboard-actions');
  const bounds = element('span', 'asset-storyboard-bounds');
  let inPoint, outPoint, toEnd;
  if (selection) {
    inPoint = button('设为入点', () => {
      const {start, length} = selection.read();
      selection.write(position, length ? start + length - position : 0);
    });
    outPoint = button('设为出点', () => {
      const {start} = selection.read();
      selection.write(start, position - start);
    });
    toEnd = button('播至片尾', () => selection.write(selection.read().start, 0), 'quiet');
    const trim = row(inPoint, outPoint, toEnd);
    trim.classList.add('asset-storyboard-trim');
    controls.append(trim);
  }
  function adjacent(direction) {
    // Seek adjacent container marks without walking all packets on each key.
    const target = position + (direction > 0 ? 1 : 0);
    let low = 0, high = keys.length;
    while (low < high) {
      const middle = (low + high) >>> 1;
      if (keys[middle] < target) low = middle + 1;
      else high = middle;
    }
    return keys[low + (direction < 0 ? -1 : 0)];
  }
  function move(next) {
    if (!Number.isInteger(next)) return;
    position = Math.max(0, Math.min(duration, next));
    refresh();
    selection?.seek(position);
  }
  function refresh() {
    range.value = String(position);
    range.setAttribute('aria-valuetext', channelTimecode(position));
    positionLabel.textContent = channelTimecode(position) + ' / ' + channelTimecode(duration);
    preceding.disabled = adjacent(-1) === undefined;
    following.disabled = adjacent(1) === undefined;
    for (const {tile, at} of thumbnails) tile.setAttribute('aria-pressed', String(at === position));
    if (!selection) return;
    const {start, length} = selection.read();
    const end = length ? start + length : duration;
    bounds.textContent = '选段 ' + channelTimecode(start) + '–' + channelTimecode(end) + (length ? '' : '（片尾）');
    inPoint.disabled = !Number.isInteger(end) || end > duration || position >= end;
    outPoint.disabled = !Number.isInteger(start) || start < 0 || position <= start;
    toEnd.disabled = !length || start < 0 || start >= duration;
  }
  range.oninput = () => move(range.valueAsNumber);
  const caption = element('div', 'asset-storyboard-timing');
  caption.append(positionLabel);
  if (selection) caption.append(bounds);
  host.append(range, caption, controls);
  if (selection) position = Math.max(0, Math.min(duration, selection.read().start));
  refresh();
  return refresh;
}

function sendAssetFile(file, name, signal, progress) {
  const url = new URL('/api/assets/import', location.origin);
  url.searchParams.set('file', name);
  return new Promise((resolve, reject) => {
    const transfer = new XMLHttpRequest();
    const abort = () => transfer.abort();
    if (signal.aborted) { reject(signal.reason); return; }
    transfer.open('POST', url);
    transfer.setRequestHeader('Authorization', 'Bearer ' + editCode);
    transfer.setRequestHeader('Content-Type', 'application/octet-stream');
    transfer.responseType = 'json';
    transfer.timeout = 130_000;
    transfer.upload.onprogress = event => { if (event.lengthComputable) progress(event.loaded); };
    transfer.upload.onload = () => progress(undefined);
    transfer.onload = () => {
      if (transfer.responseURL !== url.href) { reject(new Error('素材上传地址发生变化，请刷新工作台。')); return; }
      resolve({ok: transfer.status === 201, result: transfer.response || {}});
    };
    transfer.onerror = () => reject(new Error('连接中断。请刷新素材目录确认结果后重试。'));
    transfer.ontimeout = () => reject(new Error('上传或校验超时。请刷新素材目录确认结果后重试。'));
    transfer.onabort = () => reject(signal.reason);
    transfer.onloadend = () => signal.removeEventListener('abort', abort);
    signal.addEventListener('abort', abort, {once:true});
    try { transfer.send(file); }
    catch (error) {
      signal.removeEventListener('abort', abort);
      reject(error);
    }
  });
}

function assetUploadControl(parentSignal, status, trigger) {
  const meter = element('progress');
  meter.max = 100;
  meter.setAttribute('aria-label', '素材上传进度');
  const percent = element('span', 'asset-upload-percent');
  percent.setAttribute('aria-hidden', 'true');
  let current;
  const cancel = button('取消上传', () => current?.abort(), 'quiet');
  const controls = element('div', 'asset-upload-progress');
  controls.hidden = true;
  controls.append(meter, percent, cancel);
  async function send(file, type) {
    if (current || parentSignal.aborted) return;
    current = new AbortController();
    const signal = current.signal;
    const abort = () => current.abort();
    parentSignal.addEventListener('abort', abort, {once:true});
    controls.hidden = false;
    function update(loaded) {
      if (loaded === undefined) {
        meter.removeAttribute('value');
        percent.textContent = '';
        status.textContent = '上传完成，正在校验素材…';
        return;
      }
      meter.value = Math.min(100, Math.floor(loaded * 100 / file.size));
      percent.textContent = meter.value + '%';
      if (!loaded) status.textContent = '正在上传素材…';
    }
    try {
      return await uploadAsset(file, type, signal, update);
    } catch (error) {
      if (!signal.aborted) throw error;
      if (!parentSignal.aborted) status.textContent = meter.hasAttribute('value') ?
        '已取消上传。文件仍保留在选择框，可重试。' : '已取消等待校验。请刷新素材目录确认结果后重试。';
    } finally {
      const returnFocus = !parentSignal.aborted && controls.contains(document.activeElement);
      parentSignal.removeEventListener('abort', abort);
      current = undefined;
      controls.hidden = true;
      if (returnFocus) requestAnimationFrame(() => {
        if (document.activeElement === document.body || controls.contains(document.activeElement)) trigger.focus();
      });
    }
  }
  return {controls, send};
}

async function uploadAsset(file, type, signal, progress) {
  const extension = file.name.split('.').pop().toLowerCase();
  if (!assetKinds[type]?.includes(extension)) throw new Error('文件格式与当前图层不匹配。');
  const limit = assetExtensions.video.includes(extension) ? 256 * 1048576 : ['txt', 'json'].includes(extension) ? 1024 : 8 * 1048576;
  if (!file.size || file.size > limit) throw new Error('文件为空或超过大小限制。');
  const stem = file.name.replace(/\.[^.]+$/, '').replace(/[^a-z0-9_-]+/gi, '-').replace(/^-+|-+$/g, '').slice(0,80) || 'asset';
  const uniqueName = () => {
    const random = crypto.getRandomValues(new Uint8Array(8));
    const suffix = Array.from(random, value => value.toString(16).padStart(2, '0')).join('');
    return stem + '-' + suffix + '.' + extension;
  };
  const safe = /^[a-z0-9_-][a-z0-9._-]{0,127}$/i.test(file.name) && !/^(con|prn|aux|nul|com\d|lpt\d)\./i.test(file.name);
  const existing = directorAssetsCache?.items?.some(item => item.file.toLowerCase() === file.name.toLowerCase());
  let name = safe && !existing ? file.name : uniqueName();
  for (let attempt = 0; attempt < 2; attempt++) {
    progress(0);
    const {ok, result} = await sendAssetFile(file, name, signal, progress);
    if (signal.aborted) throw signal.reason;
    if (result.code === 'filename_exists' && !attempt) {
      name = uniqueName();
      continue;
    }
    if (!ok || result.asset?.file !== name || !result.asset.validated) throw new Error(result.error || '素材未通过校验。');
    directorAssetsCache = undefined;
    return result.asset;
  }
}

function draftUsesAsset(file) {
  const matches = value => value && value.toLowerCase() === file.toLowerCase();
  return matches(config.branding?.logo_file) || matches(config.branding?.login_logo_file) ||
    config.sources?.some(({virtual_source: channel}) => channel &&
      (matches(channel.file) || matches(channel.end_file) || matches(channel.backup_file) || channel.playlist?.some(item => matches(item.file)))) ||
    config.filters?.some(filter => matches(filter.enhancement?.reference_file) || allLayers(filter).some(layer => matches(layer.file) || matches(layer.font)));
}

async function removeAsset(file, signal) {
  if (draftUsesAsset(file)) throw new Error('当前草稿仍引用该素材，请先移除引用。');
  const response = await fetch('/api/assets/delete?file=' + encodeURIComponent(file), {
    method: 'POST', headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
  });
  if (!response.ok) throw new Error((await response.json()).error || '删除素材失败。');
  clearAssetCache();
}

function renderAssetPicker(container, layer, refresh, signal, remember, validate = () => {}) {
  if (!assetKinds[layer.type] || layer.widget?.kind === 'qr' || signal.aborted || readOnlyMode) return;
  directorAssetPickerStop?.();
  const controller = new AbortController();
  const local = controller.signal;
  const video = layer.type === 'video';
  const image = layer.type === 'image';
  const panel = element('section', 'director-asset-picker');
  const status = element('p', 'description');
  status.setAttribute('role', 'status');
  const select = element('select');
  select.setAttribute('aria-label', video ? '全屏插播视频素材' : '受控素材');
  const preview = element(video ? 'video' : 'img', video ? 'director-asset-video-preview' : 'director-asset-preview');
  preview.hidden = true;
  if (video) {
    preview.playsInline = true;
    preview.controls = true;
    preview.setAttribute('aria-label', '本地视频素材预览');
  } else preview.alt = '图片素材预览';
  let previewURL;
  function releasePreview() {
    if (video) preview.pause();
    preview.removeAttribute('src');
    if (video) preview.load();
    if (previewURL) URL.revokeObjectURL(previewURL);
    previewURL = undefined;
    preview.hidden = true;
  }
  function stop() {
    signal.removeEventListener('abort', stop);
    controller.abort();
    releasePreview();
    if (directorAssetPickerStop === stop) directorAssetPickerStop = undefined;
  }
  directorAssetPickerStop = stop;
  signal.addEventListener('abort', stop, {once:true});
  let items = [];
  let canImport = false;
  let busy = false;
  const upload = element('input');
  upload.type = 'file';
  upload.accept = assetKinds[layer.type].map(extension => '.' + extension).join(',');
  upload.setAttribute('aria-label', '导入本地素材');
  const fileLabel = element('label', 'choose-logo');
  const name = element('span', '', '选择本机文件');
  fileLabel.append(upload, name);
  upload.onchange = () => {
    name.textContent = upload.files[0]?.name || '选择本机文件';
    sync();
  };
  const send = button('上传并选用', () => run(async () => {
    const original = layer.file;
    const font = layer.font;
    const file = upload.files[0];
    if (!file) return;
    const item = await transfer.send(file, layer.type);
    if (!item) return;
    if (original !== layer.file || font !== layer.font) {
      status.textContent = '文件已上传。当前选择有变化，请刷新目录后选用。';
      return;
    }
    apply(item);
  }));
  const transfer = assetUploadControl(local, status, send);
  const reload = button('刷新目录', () => {
    clearAssetCache();
    run(load);
  }, 'quiet');
  const remove = button('删除所选素材', async () => {
    const file = select.value;
    if (!file || local.aborted || !await confirmAction('删除素材', '从素材库中删除「' + file + '」？', '删除素材')) return;
    run(async () => {
      await removeAsset(file, local);
      releasePreview();
      await load();
    });
  }, 'quiet danger');
  const choose = button(video ? '检查并选择' : '选用素材', () => run(async () => {
    const item = video ? await probeDirectorAsset(select.value, local) : items.find(entry => entry.file === select.value);
    if (!item?.validated || item.file !== select.value) throw new Error('素材未通过校验。');
    apply(item);
  }), 'primary');
  const play = button('浏览器预览视频', () => run(() => showPreview(select.value)), 'quiet');
  play.hidden = !video;
  const clearText = button('改用固定文字', () => {
    remember();
    delete layer.file;
    delete layer.data;
    changed();
    refresh();
  }, 'quiet');
  clearText.hidden = layer.type !== 'text' || !layer.file;
  const title = {image:'图片素材', video:'视频素材', text:'动态文字与字体', clock:'时钟字体', widget:'数据组件字体'}[layer.type];
  const imports = row(fileLabel, send);
  imports.classList.add('director-asset-import');
  const browse = button('打开素材库', () => openAssetLibrary(select.value), 'quiet');
  panel.append(row(element('h4', '', title), row(browse, reload)), imports, transfer.controls, select, row(choose, play, clearText, remove), status, preview);
  if (video) panel.append(element('small', '', '可选择摄像机、素材音轨、混音或静音。插播结束后恢复基础画面。'));
  container.append(panel);

  function sync() {
    select.disabled = busy || !items.length;
    reload.disabled = busy;
    upload.disabled = busy || !canImport;
    send.disabled = upload.disabled || !upload.files.length;
    choose.disabled = play.disabled = busy || !select.value;
    remove.disabled = choose.disabled || !canImport || draftUsesAsset(select.value);
    remove.title = select.value && draftUsesAsset(select.value) ? '草稿仍在使用此文件' : '';
  }
  async function run(action) {
    if (busy || local.aborted) return;
    busy = true;
    sync();
    status.classList.remove('danger');
    try { await action(); }
    catch (error) {
      if (!local.aborted) {
        status.classList.add('danger');
        status.textContent = error.message || '读取素材失败。';
      }
    } finally {
      busy = false;
      if (!local.aborted) sync();
    }
  }
  function apply(item) {
    if (local.aborted || !panel.isConnected) return;
    validate(item);
    remember();
    if (item.kind === 'font') layer.font = item.file;
    else {
      layer.file = item.file;
      if (layer.type === 'text') {
        layer.text = '';
        if (item.kind === 'json') layer.data ||= {field:'sensor.temperature'};
        else delete layer.data;
      }
    }
    changed();
    refresh();
  }
  async function showPreview(file) {
    releasePreview();
    if (!file || (!image && !video)) return;
    if (image && directorImagePreview?.file === file) {
      preview.src = directorImagePreview.url;
      preview.hidden = false;
      return;
    }
    const url = await assetPreviewURL(file, video, local);
    if (local.aborted) return URL.revokeObjectURL(url);
    if (video) previewURL = url;
    else {
      if (directorImagePreview) URL.revokeObjectURL(directorImagePreview.url);
      directorImagePreview = {file, url};
    }
    preview.src = url;
    preview.hidden = false;
  }
  preview.onloadeddata = () => {
    if (video && !local.aborted && preview.videoWidth) status.textContent = '浏览器已解码首帧，可播放检查后续画面。';
  };
  preview.onerror = () => {
    if (!local.aborted && !preview.hidden) status.textContent = '浏览器无法解码此素材。';
  };
  select.onchange = () => {
    sync();
    releasePreview();
    if (image) run(() => showPreview(select.value));
  };
  async function load() {
    status.textContent = '正在读取素材…';
    const result = await loadDirectorAssets(local);
    if (local.aborted) return;
    canImport = result.available && result.import_enabled;
    items = (result.items || []).filter(item => assetKinds[layer.type].includes(item.file.split('.').pop().toLowerCase()) && (item.validated || video && item.probe_required));
    select.replaceChildren(new Option(items.length ? '从素材库选择…' : '暂无可用文件', ''));
    for (const item of items) select.add(new Option(item.file + (item.width ? ' · ' + item.width + '×' + item.height : ''), item.file));
    const current = layer.file || layer.font;
    if (current) select.value = current;
    status.textContent = !result.available ? '素材目录不可用，请检查目录权限。' :
      current ? '已选用 ' + current : '支持 ' + upload.accept.replaceAll(',', '、') + '。';
    if (result.truncated) status.textContent += '目录已达扫描上限。';
    if (image && select.value) await showPreview(select.value);
  }
  run(load);
}
