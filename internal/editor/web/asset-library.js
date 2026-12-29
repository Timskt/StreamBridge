'use strict';

let assetLibraryStop;
let refreshAssetLibrary;
let assetLibraryFile = '';

function closeAssetLibrary() { assetLibraryStop?.(); }
function resetAssetLibrary() { assetLibraryFile = ''; }

function openAssetLibrary(file = '') {
  assetLibraryFile = file;
  navigate('asset-library', sourceIndex);
}

const assetKindNames = {image: '图片', video: '视频', text: '文本', json: 'JSON 数据', font: '字体'};
const assetStageNames = {draft: '当前草稿', saved: '已保存', running: '运行中'};

function draftAssetReferences(items) {
  const references = new Map(items.map(item => [item.file.toLowerCase(), {count: 0, items: []}]));
  if (readOnlyMode) return references;
  function add(file, reference) {
    const entry = references.get(file?.toLowerCase());
    if (!entry) return;
    entry.count++;
    if (entry.items.length < 24) entry.items.push({...reference, stage: 'draft'});
  }
  for (const field of ['logo_file', 'login_logo_file']) {
    add(config.branding?.[field], {kind: 'branding', field});
  }
  for (const template of config.filters || []) {
    const filter = template.id;
    function addLayers(layers, identity) {
      (layers || []).forEach((layer, layer_index) => {
        for (const field of ['file', 'font']) add(layer[field], {...identity, filter, layer_index, field});
      });
    }
    addLayers(template.layers, {kind: 'filter'});
    template.scenes?.forEach((scene, scene_index) => addLayers(scene.layers, {kind: 'schedule', scene_index}));
    template.director_scenes?.forEach((scene, scene_index) => addLayers(scene.layers, {kind: 'director', scene_index, scene: scene.id}));
  }
  return references;
}

function assetReferenceLabel(reference) {
  if (reference.kind === 'branding') return reference.field === 'logo_file' ? '工作台 Logo' : '登录页 Logo';
  const template = reference.filter || '滤镜模板';
  const location = {filter: '常驻图层', schedule: '定时场景 ' + (reference.scene_index + 1),
    director: '编排场景 ' + (reference.scene || reference.scene_index + 1)}[reference.kind];
  return template + ' / ' + location + ' / 第 ' + (reference.layer_index + 1) + ' 层' + (reference.field === 'font' ? '字体' : '');
}

function locateAssetReference(file, reference) {
  const matches = value => value?.toLowerCase() === file.toLowerCase();
  if (reference.kind === 'branding') {
    if (!matches(config.branding?.[reference.field])) return;
    return () => {
      navigate('branding');
      // The select is disabled while the catalog loads. Focus its label so
      // the correct picker is already in view on a narrow screen.
      const picker = page.querySelector(reference.field === 'logo_file' ? '[aria-label="选择 Logo"]' : '[aria-label="选择登录页 Logo"]');
      const label = picker?.closest('label');
      if (label) {
        label.tabIndex = -1;
        label.focus();
      }
    };
  }
  const index = config.filters.findIndex(filter => filter.id === reference.filter);
  const filter = config.filters[index];
  if (!filter) return;
  const scenes = filter.director_scenes || [];
  const scene = reference.scene ? scenes.find(item => item.id === reference.scene) : scenes[reference.scene_index];
  const layers = {filter: filter.layers, schedule: filter.scenes?.[reference.scene_index]?.layers, director: scene?.layers}[reference.kind];
  if (!matches(layers?.[reference.layer_index]?.[reference.field])) return;
  return () => {
    if (reference.kind === 'director') {
      directorFilterID = filter.id;
      directorSceneID = scene.id;
      directorInspector = 'layer';
      navigate('director', sourceIndex);
      const selected = () => page.querySelector('.director-layer-strip')?.children[reference.layer_index]?.querySelector('button');
      selected()?.click();
      selected()?.focus();
    } else {
      filterIndex = index;
      sceneIndex = reference.kind === 'schedule' ? reference.scene_index : -1;
      selectedLayer = reference.layer_index;
      navigate('filters', sourceIndex);
      page.querySelector('.filter-layer-dock .layer-list')?.children[reference.layer_index]?.querySelector('button')?.focus();
    }
  };
}

function assetSize(bytes) {
  if (bytes < 1024) return bytes + ' B';
  if (bytes < 1048576) return (bytes / 1024).toLocaleString('zh-CN', {maximumFractionDigits:1}) + ' KiB';
  return (bytes / 1048576).toLocaleString('zh-CN', {maximumFractionDigits:1}) + ' MiB';
}

function renderAssetLibrary() {
  const controller = new AbortController();
  const {signal} = controller;
  let catalog, busy = false, active, refreshPending = false;
  const thumbnails = new Map();
  let draft = new Map();
  const filters = element('div', 'asset-library-filters');
  const search = element('input');
  search.type = 'search';
  search.placeholder = '按文件名搜索';
  search.setAttribute('aria-label', '按文件名搜索');
  const kind = element('select');
  kind.setAttribute('aria-label', '素材类型');
  for (const [value, label] of Object.entries({'': '全部类型', ...assetKindNames})) kind.add(new Option(label, value));
  const referenceFilter = element('select');
  referenceFilter.setAttribute('aria-label', '引用状态');
  for (const [value, label] of Object.entries({'': '全部引用状态', used: '已有引用', unused: '无引用', unknown: '引用未确认'})) {
    referenceFilter.add(new Option(label, value));
  }
  filters.append(search, kind, referenceFilter);

  const count = element('p', 'asset-library-count');
  count.setAttribute('aria-live', 'polite');
  const list = element('ul', 'asset-library-list');
  list.setAttribute('aria-label', '素材文件');
  const listPane = element('section', 'asset-library-list-pane');
  listPane.append(filters, count, list);
  const details = element('section', 'asset-library-details');
  details.setAttribute('aria-label', '素材详情');
  const grid = element('div', 'asset-library-grid');
  grid.append(listPane, details);

  const capacity = element('p', 'asset-library-capacity');
  const status = element('p', 'asset-library-status');
  status.setAttribute('role', 'status');
  const upload = element('input');
  upload.type = 'file';
  upload.accept = Object.values(assetExtensions).flat().map(extension => '.' + extension).join(',');
  upload.setAttribute('aria-label', '选择素材文件');
  const fileLabel = element('label', 'choose-logo');
  const name = element('span', '', '选择本机文件');
  fileLabel.append(upload, name);
  const send = button('上传素材', () => run(async () => {
    const file = upload.files[0];
    if (!file) return;
    const extension = file.name.split('.').pop().toLowerCase();
    const type = Object.entries(assetExtensions).find(([, extensions]) => extensions.includes(extension))?.[0];
    const uploadType = type === 'json' || type === 'font' ? 'text' : type;
    if (!uploadType) throw new Error('请选择图片、视频、文本、JSON 或字体文件。');
    status.textContent = '正在上传和校验素材…';
    const item = await uploadAsset(file, uploadType, signal);
    upload.value = '';
    name.textContent = '选择本机文件';
    search.value = kind.value = referenceFilter.value = '';
    assetLibraryFile = item.file;
    await load('已上传 ' + item.file + '。');
  }), 'primary');
  upload.onchange = () => {
    name.textContent = upload.files[0]?.name || '选择本机文件';
    syncActions();
  };
  const refresh = button('刷新目录', () => run(() => load()), 'quiet');
  const actions = element('div', 'asset-library-actions');
  if (!readOnlyMode) actions.append(fileLabel, send);
  actions.append(refresh);
  const heading = row(element('h1', '', '素材库'), actions);
  heading.classList.add('page-heading');
  page.append(heading, capacity, status, grid);

  function stopDetails() {
    active?.stop();
    active = undefined;
  }
  assetLibraryStop = () => {
    controller.abort();
    stopDetails();
    thumbnails.clear();
    refreshAssetLibrary = undefined;
    assetLibraryStop = undefined;
  };
  refreshAssetLibrary = () => {
    if (busy) refreshPending = true;
    else run(load);
  };
  document.addEventListener('visibilitychange', () => { if (document.hidden) active?.releaseMedia(); }, {signal});

  function syncActions() {
    refresh.disabled = busy;
    upload.disabled = busy || !catalog?.available || !catalog?.import_enabled;
    send.disabled = upload.disabled || !upload.files.length;
    if (active?.remove) active.remove.disabled = busy;
  }

  async function run(action) {
    if (busy || signal.aborted) return;
    status.classList.remove('danger');
    busy = true;
    syncActions();
    try { await action(); }
    catch (error) {
      if (signal.aborted) return;
      status.classList.add('danger');
      status.textContent = error.message || '素材操作失败。';
    } finally {
      busy = false;
      if (!signal.aborted && refreshPending) {
        refreshPending = false;
        run(load);
      } else if (!signal.aborted) syncActions();
    }
  }

  function referenceSummary(item) {
    const key = item.file.toLowerCase();
    const local = draft.get(key);
    const remote = catalog.references?.files?.[key];
    return {items: [...local?.items || [], ...remote?.items || []], count: (local?.count || 0) + (remote?.count || 0)};
  }

  function assetReferenceState(item) {
    if (referenceSummary(item).count) return 'used';
    return catalog.references?.complete ? 'unused' : 'unknown';
  }

  function renderList() {
    const query = search.value.trim().toLowerCase();
    const items = (catalog?.items || []).filter(item => item.file.toLowerCase().includes(query) &&
      (!kind.value || item.kind === kind.value) && (!referenceFilter.value || assetReferenceState(item) === referenceFilter.value));
    list.replaceChildren();
    const buttons = new Map();
    for (const item of items) {
      const entry = element('li');
      const choose = button('', () => {
        assetLibraryFile = item.file;
        for (const [name, control] of buttons) control.setAttribute('aria-pressed', String(name === item.file));
        showDetails(item, choose);
      }, 'asset-library-item');
      choose.setAttribute('aria-pressed', String(assetLibraryFile === item.file));
      const icon = element('span', 'asset-library-file-icon', assetKindNames[item.kind]);
      icon.setAttribute('aria-hidden', 'true');
      if (thumbnails.has(item.file)) icon.replaceChildren(thumbnails.get(item.file));
      const label = element('span', 'asset-library-item-label');
      label.append(element('strong', '', item.file), element('small', '', assetKindNames[item.kind] + ' · ' + assetSize(item.size_bytes)));
      const state = assetReferenceState(item);
      choose.append(icon, label, element('small', 'asset-library-reference-state',
        {used: '已有引用', unused: '无引用', unknown: '引用未确认'}[state]));
      entry.append(choose);
      list.append(entry);
      buttons.set(item.file, choose);
    }
    count.textContent = '显示 ' + items.length + ' / ' + (catalog?.items?.length || 0) + ' 个文件';
    const selected = items.find(item => item.file === assetLibraryFile);
    if (!selected) assetLibraryFile = '';
    const selectedButton = selected && buttons.get(selected.file);
    if (selected?.file !== active?.file || !active) showDetails(selected, selectedButton, false);
    else active.setSelectionButton(selectedButton);
    if (!items.length) {
      const empty = !catalog?.available ? '素材目录尚未就绪。' : query || kind.value || referenceFilter.value ?
        '没有符合筛选的素材。' : '目录中还没有可管理的素材。';
      list.append(element('li', 'asset-library-empty', empty));
    }
  }

  function showDetails(item, selectedButton, focus = true) {
    stopDetails();
    details.replaceChildren();
    grid.classList.toggle('has-asset-selection', Boolean(item));
    if (!item) {
      details.append(element('p', 'asset-library-empty', '选择文件查看属性、预览和引用位置。'));
      return;
    }
    const detail = new AbortController();
    const local = detail.signal;
    const title = element('h2', 'asset-library-filename', item.file);
    title.tabIndex = -1;
    const back = button('返回素材列表', () => {
      assetLibraryFile = '';
      selectedButton.setAttribute('aria-pressed', 'false');
      showDetails();
      selectedButton.focus();
    }, 'quiet asset-library-back');
    back.setAttribute('aria-label', '返回素材列表');
    const media = element(item.kind === 'video' ? 'video' : 'img', 'asset-library-preview');
    const video = item.kind === 'video';
    media.hidden = true;
    // Sample only an explicitly viewed image or video. The list never starts
    // a second download or decoder and keeps at most one tiny frame per item.
    function rememberThumbnail() {
      if (local.aborted || media.hidden || thumbnails.has(item.file)) return;
      const width = video ? media.videoWidth : media.naturalWidth;
      const height = video ? media.videoHeight : media.naturalHeight;
      if (!width || !height) return;
      const thumbnail = element('canvas', 'asset-library-thumbnail');
      thumbnail.width = 48;
      thumbnail.height = 36;
      const context = thumbnail.getContext('2d');
      if (!context) return;
      const ratio = Math.min(thumbnail.width / width, thumbnail.height / height);
      context.drawImage(media, (thumbnail.width - width * ratio) / 2, (thumbnail.height - height * ratio) / 2,
        width * ratio, height * ratio);
      thumbnails.set(item.file, thumbnail);
      selectedButton.querySelector('.asset-library-file-icon')?.replaceChildren(thumbnail);
    }
    media.addEventListener(video ? 'loadeddata' : 'load', rememberThumbnail, {signal: local});
    if (video) {
      media.controls = true;
      media.playsInline = true;
      media.setAttribute('aria-label', '视频素材预览');
    } else media.alt = '素材预览';
    let metadata = item, previewRequest, previewURL;
    const previewStatus = element('p', 'description');
    previewStatus.setAttribute('role', 'status');
    const properties = element('dl', 'asset-library-properties');
    function renderProperties() {
      const rows = [['类型', assetKindNames[metadata.kind]], ['文件大小', assetSize(metadata.size_bytes)]];
      if (metadata.width) rows.push(['画面尺寸', metadata.width + '×' + metadata.height]);
      if (metadata.duration_seconds) rows.push(['时长', metadata.duration_seconds + ' 秒']);
      if (metadata.video_codec) rows.push(['编码', metadata.video_codec + ' · ' + metadata.fps + ' fps']);
      if (metadata.audio?.length) rows.push(['音轨', metadata.audio.map(track => track.codec + ' · ' + track.sample_rate + ' Hz · ' + track.channels + ' 声道').join('、')]);
      rows.push(['检查状态', metadata.validated ? '已校验' : metadata.probe_required ? '待检查' : '未通过校验']);
      properties.replaceChildren(...rows.flatMap(([label, value]) => [element('dt', '', label), element('dd', '', value)]));
    }
    renderProperties();

    function releaseMedia() {
      previewRequest?.abort();
      previewRequest = undefined;
      if (video) media.pause();
      media.hidden = true;
      media.removeAttribute('src');
      if (video) media.load();
      if (previewURL) URL.revokeObjectURL(previewURL);
      previewURL = undefined;
    }
    async function showMedia() {
      releaseMedia();
      const request = new AbortController();
      previewRequest = request;
      previewStatus.textContent = '正在读取预览…';
      try {
        const url = await assetPreviewURL(item.file, video, request.signal);
        if (request.signal.aborted) return URL.revokeObjectURL(url);
        previewURL = url;
        media.src = url;
        media.hidden = false;
        previewStatus.textContent = '';
      } catch (error) {
        if (!request.signal.aborted) previewStatus.textContent = error.message || '无法读取预览。';
      }
    }
    media.onerror = () => {
      if (local.aborted || media.hidden) return;
      releaseMedia();
      previewStatus.textContent = '此浏览器无法解码此素材，可检查编码和封装。';
    };

    const summary = referenceSummary(item);
    const sources = element('ul', 'asset-library-references');
    for (const reference of summary.items) {
      const entry = element('li');
      const label = assetReferenceLabel(reference);
      const locate = !readOnlyMode && locateAssetReference(item.file, reference);
      const target = locate ? button(label, locate, 'quiet asset-library-jump') : element('span', '', label);
      if (locate) target.setAttribute('aria-label', label);
      entry.append(element('span', 'asset-library-stage', assetStageNames[reference.stage]), target);
      sources.append(entry);
    }
    const unresolved = !catalog.references?.complete;
    const references = element('div', 'asset-library-use');
    references.append(element('h3', '', '引用位置'), sources);
    if (!summary.count) references.append(element('p', 'description', unresolved ? '配置引用未能确认。' : '没有发现配置引用。'));
    if (summary.count > summary.items.length) references.append(element('p', 'description', '其余 ' + (summary.count - summary.items.length) + ' 条引用已省略。'));

    const tools = row(button('复制文件名', async () => {
      const copied = await copyReference(item.file);
      if (!local.aborted) previewStatus.textContent = copied ? '已复制，可用于 YAML 或图层配置。' : '复制失败，可选择标题中的文件名。';
    }));
    if (video || item.kind === 'image' && item.validated) tools.prepend(button('预览素材', showMedia));
    if (video && !readOnlyMode) {
      const inspect = button('检查视频属性', async () => {
        if (inspect.disabled) return;
        inspect.disabled = true;
        previewStatus.textContent = '正在检查视频属性…';
        try {
          metadata = await probeDirectorAsset(item.file, local);
          if (local.aborted) return;
          renderProperties();
          previewStatus.textContent = '视频属性已校验。';
        } catch (error) {
          if (!local.aborted) previewStatus.textContent = error.message || '视频检查失败。';
        } finally { inspect.disabled = false; }
      });
      inspect.disabled = !catalog.video_probe_available;
      tools.append(inspect);
    }
    let remove;
    if (!readOnlyMode) {
      remove = button('删除素材', async () => {
        if (!await confirmAction('删除素材', '从素材库中删除「' + item.file + '」？', '删除素材') || local.aborted) return;
        await run(async () => {
          await removeAsset(item.file, signal);
          assetLibraryFile = '';
          await load('已删除 ' + item.file + '。');
          search.focus();
        });
      }, 'quiet danger');
      tools.append(remove);
      if (summary.count || unresolved) {
        remove.disabled = true;
        references.append(element('p', 'description', summary.count ? '解除引用并保存、应用后即可删除。' : '引用确认完成后才能删除。'));
        remove = undefined;
      }
    }
    tools.classList.add('asset-library-detail-tools');
    details.append(back, title, properties, tools, previewStatus, media, references);
    active = {
      file: item.file, remove, releaseMedia,
      setSelectionButton(control) { selectedButton = control; },
      stop() { detail.abort(); releaseMedia(); }
    };
    syncActions();
    if (focus && getComputedStyle(back).display !== 'none') title.focus();
    if (item.kind === 'image' && item.validated) showMedia();
  }

  async function load(success = '') {
    status.textContent = '正在读取素材目录…';
    const response = await fetch('/api/assets?references=1', {
      headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal
    });
    const result = await response.json().catch(() => ({}));
    if (signal.aborted) return;
    if (!response.ok) throw new Error(result.error || '读取素材目录失败。');
    catalog = result;
    clearAssetCache();
    thumbnails.clear();
    draft = draftAssetReferences(catalog.items || []);
    const usage = catalog.usage;
    capacity.textContent = usage?.complete ? '目录用量 ' + assetSize(usage.bytes) + ' / ' + assetSize(catalog.limits.directory_bytes) +
      ' · ' + usage.entries + ' / ' + catalog.limits.entries + ' 个文件' : '目录用量暂无法完整统计。';
    status.textContent = [success, !catalog.available ? '请设置 STREAMBRIDGE_ASSETS 指向受控素材目录。' : '',
      catalog.truncated ? '已达目录展示上限，仅显示扫描到的部分文件。' : '',
      catalog.references?.complete === false ? '无法读取磁盘配置，已禁用删除。' : ''].filter(Boolean).join(' ');
    stopDetails();
    renderList();
  }

  for (const control of [search, kind, referenceFilter]) control.addEventListener('input', renderList);
  run(load);
}
