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
  const response = await fetch('/api/assets/probe', {
    method: 'POST', headers: {Authorization: `Bearer ${editCode}`, 'Content-Type': 'application/json'},
    body: JSON.stringify({file}), cache: 'no-store', redirect: 'error', signal
  });
  const result = await response.json().catch(() => ({}));
  if (signal.aborted) throw new DOMException('读取取消', 'AbortError');
  if (!response.ok) throw new Error(result.error || '素材检查失败。');
  return result.asset;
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
  text: [...assetExtensions.text, ...assetExtensions.json, ...assetExtensions.font], clock: assetExtensions.font
};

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

async function uploadAsset(file, type, signal) {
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
    const response = await fetch('/api/assets/import?file=' + encodeURIComponent(name), {
      method: 'POST', headers: {Authorization: 'Bearer ' + editCode, 'Content-Type': 'application/octet-stream'},
      body: file, cache: 'no-store', redirect: 'error', signal
    });
    const result = await response.json().catch(() => ({}));
    if (signal.aborted) throw new DOMException('读取取消', 'AbortError');
    if (result.code === 'filename_exists' && !attempt) {
      name = uniqueName();
      continue;
    }
    if (!response.ok || result.asset?.file !== name || !result.asset.validated) throw new Error(result.error || '素材未通过校验。');
    directorAssetsCache = undefined;
    return result.asset;
  }
}

function draftUsesAsset(file) {
  const matches = value => value && value.toLowerCase() === file.toLowerCase();
  return matches(config.branding?.logo_file) || matches(config.branding?.login_logo_file) ||
    config.filters?.some(filter => allLayers(filter).some(layer => matches(layer.file) || matches(layer.font)));
}

async function removeAsset(file, signal) {
  if (draftUsesAsset(file)) throw new Error('当前草稿仍引用该素材，请先移除引用。');
  const response = await fetch('/api/assets/delete?file=' + encodeURIComponent(file), {
    method: 'POST', headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
  });
  if (!response.ok) throw new Error((await response.json()).error || '删除素材失败。');
  clearAssetCache();
}

function renderAssetPicker(container, layer, refresh, signal, remember) {
  if (!assetKinds[layer.type] || signal.aborted || readOnlyMode) return;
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
    status.textContent = '正在上传并校验素材…';
    const item = await uploadAsset(file, layer.type, local);
    if (original !== layer.file || font !== layer.font) {
      status.textContent = '文件已上传。当前选择有变化，请刷新目录后选用。';
      return;
    }
    apply(item);
  }));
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
  const title = {image:'图片素材', video:'视频素材', text:'动态文字与字体', clock:'时钟字体'}[layer.type];
  const imports = row(fileLabel, send);
  imports.classList.add('director-asset-import');
  const browse = button('打开素材库', () => openAssetLibrary(select.value), 'quiet');
  panel.append(row(element('h4', '', title), row(browse, reload)), imports, select, row(choose, play, clearText, remove), status, preview);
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
