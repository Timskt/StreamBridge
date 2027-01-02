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
const assetReferenceStates = {used: '已有引用', active: '正在播放', retained: '版本保护', unused: '无引用', unknown: '引用未确认'};
const copyProtectionNames = {saved: '已保存配置', running: '运行配置', active: '正在播放', version: '素材版本', history: '配置回滚历史', unknown: '配置引用未确认'};
const copyStateNames = {candidate: '待校验', protected: '受保护', unregistered: '未登记', changed: '大小已变化'};
const optimizedMediaName = /^(live-v1-(eco|balanced)-[a-f0-9]{32}[.]mp4|live-v2-((eco|balanced)-g711[au]|low_bandwidth-(mute|g711[au]))-[a-f0-9]{32}[.]mkv)$/i;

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
  for (const source of config.sources || []) {
    const channel = source.virtual_source;
    if (!channel) continue;
    const ref = {kind: 'virtual_source', source: source.id};
    add(channel.file, {...ref, field: 'file'});
    add(channel.end_file, {...ref, field: 'end_file'});
    add(channel.backup_file, {...ref, field: 'backup_file'});
    channel.playlist?.forEach((item, item_index) => add(item.file, {...ref, field: 'playlist', item_index}));
  }
  for (const template of config.filters || []) {
    const filter = template.id;
    add(template.enhancement?.reference_file, {kind: 'enhancement', field: 'reference_file', filter});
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
  if (reference.kind === 'virtual_source') {
    const position = reference.field === 'end_file' ? ' / 片尾图' : reference.field === 'backup_file' ? ' / 备用图' :
      reference.field === 'playlist' ? ' / 节目 ' + ((reference.item_index ?? 0) + 1) : '';
    return '直播频道 / ' + (reference.source || '未命名') + position;
  }
  if (reference.kind === 'branding') return reference.field === 'logo_file' ? '工作台 Logo' : '登录页 Logo';
  const template = reference.filter || '滤镜模板';
  if (reference.kind === 'enhancement') return template + ' / 画质参考图';
  const location = {filter: '常驻图层', schedule: '定时场景 ' + (reference.scene_index + 1),
    director: '编排场景 ' + (reference.scene || reference.scene_index + 1)}[reference.kind];
  return template + ' / ' + location + ' / 第 ' + (reference.layer_index + 1) + ' 层' + (reference.field === 'font' ? '字体' : '');
}

function locateAssetReference(file, reference) {
  const matches = value => value?.toLowerCase() === file.toLowerCase();
  if (reference.kind === 'virtual_source') {
    const item = reference.item_index ?? 0;
    const index = config.sources.findIndex(source => {
      if (source.id !== reference.source || !source.virtual_source) return false;
      const channel = source.virtual_source;
      return matches(reference.field === 'playlist' ? channel.playlist?.[item]?.file : channel[reference.field]);
    });
    if (index < 0) return;
    const slot = ['end_file', 'backup_file'].includes(reference.field) ? reference.field : '';
    return () => openChannelItem(index, item, slot);
  }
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
  if (reference.kind === 'enhancement') {
    if (!matches(filter.enhancement?.reference_file)) return;
    return () => {
      filterIndex = index;
      navigate('enhancement', sourceIndex);
      const picker = page.querySelector('.enhancement-reference-file');
      if (picker) {
        picker.open = true;
        picker.querySelector('summary')?.focus();
      }
    };
  }
  const scenes = filter.director_scenes || [];
  const scene = reference.scene ? scenes.find(item => item.id === reference.scene) : scenes[reference.scene_index];
  const layers = {filter: filter.layers, schedule: filter.scenes?.[reference.scene_index]?.layers, director: scene?.layers}[reference.kind];
  if (!matches(layers?.[reference.layer_index]?.[reference.field])) return;
  return () => openLayerReference(index, reference.kind, reference.kind === 'director' ? scene : reference.scene_index, reference.layer_index);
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
  for (const [value, label] of Object.entries({'': '全部引用状态', ...assetReferenceStates})) {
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
  const filePicker = assetFilePicker(upload);
  const send = button('上传素材', () => run(async () => {
    const file = upload.files[0];
    if (!file) return;
    const extension = file.name.split('.').pop().toLowerCase();
    const type = Object.entries(assetExtensions).find(([, extensions]) => extensions.includes(extension))?.[0];
    const uploadType = type === 'json' || type === 'font' ? 'text' : type;
    if (!uploadType) throw new Error('请选择图片、视频、文本、JSON 或字体文件。');
    const item = await transfer.send(file, uploadType);
    if (!item) return;
    upload.value = '';
    filePicker.sync();
    search.value = kind.value = referenceFilter.value = '';
    assetLibraryFile = item.file;
    await load('已上传 ' + item.file + '。');
  }), 'primary');
  upload.onchange = syncActions;
  const refresh = button('刷新目录', () => run(() => load()), 'quiet');
  function openCleanup() {
    if (!cleanupPanel.hidden) return closeCleanup();
    if (busy || !catalog?.available) return;
    cleanupPanel.hidden = false;
    cleanup.setAttribute('aria-expanded', 'true');
    cleanupStop = new AbortController();
    cleanupTitle.focus();
    run(() => loadCleanup(cleanupStop.signal));
  }
  const cleanup = button('副本清理', openCleanup, 'quiet');
  cleanup.setAttribute('aria-controls', 'asset-library-cleanup');
  cleanup.setAttribute('aria-expanded', 'false');
  const actions = element('div', 'asset-library-actions');
  if (!readOnlyMode) actions.append(filePicker.label, send);
  actions.append(refresh);
  const heading = row(element('h1', '', '素材库'), actions);
  heading.classList.add('page-heading');
  const transfer = assetUploadControl(signal, status, send);
  const cleanupPanel = element('section', 'asset-library-cleanup');
  cleanupPanel.id = 'asset-library-cleanup';
  cleanupPanel.hidden = true;
  cleanupPanel.setAttribute('aria-label', '优化副本容量账单');
  const cleanupTitle = element('h2', '', '优化副本容量账单');
  cleanupTitle.tabIndex = -1;
  const updateCleanup = button('刷新账单', () => {
    if (cleanupStop) run(() => loadCleanup(cleanupStop.signal));
  }, 'quiet');
  const closeCleanupButton = button('关闭账单', closeCleanup, 'quiet');
  const cleanupBill = element('dl', 'asset-cleanup-bill');
  const cleanupList = element('ul', 'asset-cleanup-list');
  cleanupList.setAttribute('aria-label', '优化副本');
  const cleanupStatus = element('p', 'description');
  cleanupStatus.setAttribute('role', 'status');
  cleanupPanel.append(row(cleanupTitle, row(updateCleanup, closeCleanupButton)), cleanupBill, cleanupStatus, cleanupList);
  const storage = row(capacity);
  storage.classList.add('asset-library-storage');
  if (!readOnlyMode) storage.append(cleanup);
  page.append(heading, storage, transfer.controls, status, cleanupPanel, grid);

  let cleanupStop;
  function closeCleanup() {
    cleanupStop?.abort();
    cleanupStop = undefined;
    cleanupPanel.hidden = true;
    cleanup.setAttribute('aria-expanded', 'false');
    cleanupBill.replaceChildren();
    cleanupList.replaceChildren();
    cleanupStatus.textContent = '';
    cleanup.focus();
  }

  async function loadCleanup(local, success = '') {
    if (local.aborted) return;
    cleanupStatus.textContent = '正在统计目录并核对引用…';
    let bill;
    try {
      bill = await request('assets/optimize/cleanup', local, {action: 'inspect'});
    } catch (error) {
      if (!local.aborted) {
        cleanupBill.replaceChildren();
        cleanupList.replaceChildren();
        cleanupStatus.textContent = error.message;
      }
      return;
    }
    if (local.aborted) return;
    // A large catalog can exceed the visible page. Index the full bill once,
    // then check the live draft again before confirming a particular file.
    const references = draftAssetReferences(bill.items);
    const inDraft = item => references.get(item.file.toLowerCase()).count > 0;
    const draftItems = bill.items.filter(item => item.status === 'candidate' && inDraft(item));
    const draftBytes = draftItems.reduce((bytes, item) => bytes + item.bytes, 0);
    const totals = [
      ['目录用量', bill.usage], ['其他文件', bill.other],
      ['预计可清理', {entries: bill.candidates.entries - draftItems.length, bytes: bill.candidates.bytes - draftBytes}],
      ['受保护副本', {entries: bill.protected.entries + draftItems.length, bytes: bill.protected.bytes + draftBytes}],
      ['未登记或已变化', bill.unverified],
    ];
    cleanupBill.replaceChildren(...totals.map(([label, total]) => {
      const cell = element('div');
      cell.append(element('dt', '', label), element('dd', '', assetSize(total.bytes)), element('dd', 'description', total.entries + ' 个文件'));
      return cell;
    }));
    cleanupStatus.textContent = [success, bill.usage.complete ? '' : '目录扫描达到上限或有条目无法读取，当前用量为部分统计。',
      bill.items.length ? '每次清理前会核对副本完整内容。草稿保护仅覆盖当前工作台。' : '当前目录没有优化副本。'].filter(Boolean).join(' ');
    cleanupList.replaceChildren(...bill.items.map(item => {
      const entry = element('li');
      const draft = inDraft(item);
      const information = element('div');
      information.append(element('strong', '', item.file));
      const labels = (item.protection || []).map(reason => copyProtectionNames[reason]).filter(Boolean);
      if (draft) labels.unshift('当前草稿');
      if (!labels.length || ['unregistered', 'changed'].includes(item.status)) labels.unshift(copyStateNames[item.status]);
      if (item.status === 'unregistered') labels.push('可从原素材重新验证登记');
      information.append(element('p', 'description', [assetSize(item.bytes), ...labels].join(' · ')));
      entry.append(information);
      if (item.status === 'candidate' && !draft) {
        const verify = button('预检清理', async () => {
          await run(async () => {
            if (draftUsesAsset(item.file)) return loadCleanup(local);
            cleanupStatus.textContent = '正在校验「' + item.file + '」的完整内容…';
            try {
              const check = await request('assets/optimize/cleanup', local, {action: 'preview', file: item.file});
              if (local.aborted) return;
              if (check.status !== 'verified' || draftUsesAsset(item.file)) return loadCleanup(local);
              cleanupStatus.textContent = '副本内容已核对，等待确认。';
              if (!await confirmAction('清理优化副本', '删除「' + item.file + '」，释放 ' + assetSize(check.bytes) + ' 目录用量。原素材与其他副本保留。', '清理副本')) {
                if (!local.aborted) cleanupStatus.textContent = '已取消，文件未改动。';
                return;
              }
              if (local.aborted) return;
              if (draftUsesAsset(item.file)) return loadCleanup(local, '当前草稿已引用该副本。');
              const result = await request('assets/optimize/cleanup', local, {
                action: 'delete', file: item.file, revision: check.revision, proof: check.proof,
              });
              if (local.aborted) return;
              if (assetLibraryFile === item.file) assetLibraryFile = '';
              await load('', '已清理 ' + item.file + '，释放 ' + assetSize(result.bytes) + ' 目录用量。');
            } catch (error) {
              if (!local.aborted) cleanupStatus.textContent = error.message;
            }
          });
          if (!local.aborted && verify.isConnected) verify.focus({preventScroll: true});
          else if (!local.aborted) cleanupTitle.focus({preventScroll: true});
        }, 'quiet');
        verify.setAttribute('aria-label', '预检清理 ' + item.file);
        entry.append(verify);
      }
      return entry;
    }));
  }

  function stopDetails() {
    active?.stop();
    active = undefined;
  }
  assetLibraryStop = () => {
    controller.abort();
    cleanupStop?.abort();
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
    cleanup.disabled = !catalog?.available || busy && cleanupPanel.hidden;
    updateCleanup.disabled = busy;
    cleanupList.querySelectorAll('button').forEach(button => button.disabled = busy);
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
    return {items: [...local?.items || [], ...remote?.items || []], count: (local?.count || 0) + (remote?.count || 0),
      active: Boolean(remote?.active), protected: Boolean(remote?.protected), version: Boolean(remote?.version)};
  }

  function assetReferenceState(item) {
    const summary = referenceSummary(item);
    if (summary.active) return 'active';
    if (summary.count) return 'used';
    if (summary.protected) return 'retained';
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
      choose.append(icon, label, element('small', 'asset-library-reference-state', assetReferenceStates[state]));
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
    details.scrollTop = 0;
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
    if (summary.active) references.append(element('p', 'description', '正在播放，结束后可刷新状态。'));
    if (summary.protected) references.append(element('p', 'description', '受版本保护，可在版本面板检查或解除。'));

    const copyName = button('复制文件名', async () => {
      const copied = await copyReference(item.file);
      if (!local.aborted) previewStatus.textContent = copied ? '已复制，可用于 YAML 或图层配置。' : '复制失败，可选择标题中的文件名。';
    }, 'quiet');
    const heading = row(title, copyName);
    heading.classList.add('asset-library-title');
    const tools = element('div', 'asset-library-detail-tools');
    const channels = element('div', 'asset-library-channels');
    const management = element('div', 'asset-library-management');
    let strip;
    if (video || item.kind === 'image' && item.validated) {
      tools.append(button('预览素材', showMedia));
      if (!readOnlyMode) {
        strip = assetStoryboardControl(local);
        strip.setFile(item.file);
        tools.append(strip.trigger);
      }
    }
    if (!readOnlyMode && (item.kind === 'image' && item.validated || video && catalog.video_probe_available)) {
      const create = button('创建直播频道', async () => {
        create.disabled = true;
        try {
          if (video) metadata = await probeDirectorAsset(item.file, local);
          if (local.aborted) return;
          if (!metadata.validated || metadata.file !== item.file) throw new Error('素材未通过校验。');
          createChannel(item.kind, item.file);
        } catch (error) {
          if (!local.aborted) previewStatus.textContent = error.message || '无法检查素材。';
        } finally { create.disabled = false; }
      });
      channels.append(create);
    }
    if (video && !readOnlyMode && catalog.video_probe_available) {
      const direct = button('创建直传频道', async () => {
        if (direct.disabled) return;
        direct.disabled = true;
        try {
          const checked = await probeDirectorAsset(item.file, local);
          if (local.aborted) return;
          checkCopyAsset({}, checked);
          createChannel('video', item.file, checked);
        } catch (error) {
          if (!local.aborted) previewStatus.textContent = error.message || '无法检查素材。';
        } finally { direct.disabled = false; }
      });
      channels.append(direct);
    }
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
      }, 'quiet');
      inspect.disabled = !catalog.video_probe_available;
      tools.append(inspect);
      const optimize = assetOptimizationControl(details, item.file, local, info => {
        metadata = info;
        renderProperties();
      }, result => run(async () => {
        search.value = kind.value = referenceFilter.value = '';
        assetLibraryFile = result.asset.file;
        const verb = result.reused ? '已验证并复用 ' : '已生成直播副本 ';
        await load(verb + result.asset.file + '。可预览或创建直传频道。');
        details.querySelector('h2')?.focus();
      }));
      optimize.disabled = !catalog.video_probe_available;
      tools.append(optimize);
    }
    let remove;
    if (!readOnlyMode && optimizedMediaName.test(item.file)) {
      management.append(button('查看副本清理', () => {
        if (cleanupPanel.hidden) openCleanup();
        else cleanupTitle.focus();
      }, 'quiet'));
    } else if (!readOnlyMode) {
      remove = button('删除素材', async () => {
        if (!await confirmAction('删除素材', '从素材库中删除「' + item.file + '」？', '删除素材') || local.aborted) return;
        await run(async () => {
          await removeAsset(item.file, signal);
          assetLibraryFile = '';
          await load('已删除 ' + item.file + '。');
          search.focus();
        });
      }, 'quiet danger');
      management.append(remove);
      if (summary.count || summary.active || summary.protected || unresolved) {
        remove.disabled = true;
        if (summary.count) references.append(element('p', 'description', '有配置引用时请先解除引用，再保存、应用。'));
        if (unresolved) references.append(element('p', 'description', '引用确认完成后才能删除。'));
        remove = undefined;
      }
    }

function renderAssetReplacement(host, item, catalog, signal, label) {
  let controller;
  const open = button(label, async () => {
    if (controller || signal.aborted) return;
    if (dirty) {
      message('请先保存当前草稿，再替换已保存配置中的素材。', 'error');
      return;
    }
    if (savedPendingApply || savedNeedsRestart) {
      message('请先应用已有配置或完成重启，再管理素材版本。', 'error');
      return;
    }
    controller = new AbortController();
    const panelSignal = controller.signal;
    const panel = element('section', 'asset-library-replace');
    const title = element('h3', '', '素材版本');
    title.tabIndex = -1;
    const status = element('p', 'asset-library-replace-status', '正在读取引用位置…');
    status.setAttribute('role', 'status');
    const close = button('收起版本面板', () => {
      controller.abort();
      controller = undefined;
      panel.remove();
      open.focus();
    }, 'quiet');
    panel.append(title, status, close);
    host.append(panel);
    title.focus();
    const currentController = controller;
    signal.addEventListener('abort', () => { currentController.abort(); panel.remove(); }, {once:true, signal:panelSignal});
    try {
      const family = await request('assets/replace', panelSignal, {action:'inspect', revision, file:item.file});
      if (signal.aborted || panelSignal.aborted) return;
      status.textContent = '';
      if (family.retained_by?.length) {
        const owners = element('div', 'asset-library-retaining');
        owners.append(element('p', 'description', '以下版本保留了此文件。打开当前版本可回滚或解除保护。'));
        for (const file of family.retained_by) owners.append(button(file, () => openAssetLibrary(file), 'quiet'));
        panel.insertBefore(owners, close);
      }
      if (!family.references.length && !family.tracked) {
        if (!family.retained_by?.length) status.textContent = '当前磁盘配置没有可管理的引用或版本。';
        return;
      }
      const mode = element('select'); mode.setAttribute('aria-label', '替换范围');
      if (family.references.length) mode.add(new Option('替换全部已保存引用', 'all'));
      if (family.references.length > 1) mode.add(new Option('只替换勾选位置', 'selected'));
      if (family.references.length && family.previous.length) mode.add(new Option('回滚到保留版本', 'rollback'));
      if (family.tracked) mode.add(new Option('解除回滚保护', 'release'));
      const candidate = element('select'); candidate.setAttribute('aria-label', '新版本素材');
      const sourceItems = catalog.items.filter(asset => {
        const key = asset.file.toLowerCase();
        const uses = catalog.references?.files?.[key];
        return asset.kind === item.kind && key !== item.file.toLowerCase() && !(uses?.count || uses?.protected || uses?.active);
      });
      function fill() {
        let files = sourceItems.map(asset => asset.file);
        if (mode.value === 'rollback') files = family.previous.map(version => version.file);
        if (mode.value === 'release') files = [...family.previous.map(version => version.file), item.file];
        candidate.replaceChildren(new Option(mode.value === 'release' ? '选择要解除保护的版本' : '选择素材', ''));
        for (const file of files) {
          const active = file === item.file ? family.active : family.previous.find(version => version.file === file)?.active;
          const locked = mode.value === 'release' && (active || file === item.file && (family.references.length || family.previous.length));
          const option = new Option(file + (active ? '（正在播放）' : locked ? '（仍有引用或历史版本）' : ''), file);
          option.disabled = Boolean(locked);
          candidate.add(option);
        }
        candidate.value = '';
      }
      fill();
      const references = element('div', 'asset-library-replace-refs');
      const checks = family.references.map((ref, index) => {
        const checkbox = element('input'); checkbox.type = 'checkbox'; checkbox.value = String(index);
        const label = element('label'); label.append(checkbox, element('span', '', assetReferenceLabel(ref))); references.append(label); return checkbox;
      });
      const preview = element(item.kind === 'video' ? 'video' : 'img', 'asset-library-replace-preview'); preview.hidden = true;
      if (item.kind === 'video') { preview.controls = true; preview.playsInline = true; preview.setAttribute('aria-label', '新版本预览'); } else preview.alt = '新版本预览';
      let candidateURL = '', candidateRequest;
      const releaseCandidate = () => {
        candidateRequest?.abort();
        candidateRequest = undefined;
        if (candidateURL) URL.revokeObjectURL(candidateURL);
        candidateURL = '';
        preview.removeAttribute('src');
        if (item.kind === 'video') preview.load();
      };
      panelSignal.addEventListener('abort', releaseCandidate, {once:true});
      let currentPlan, selectionRevision = 0;
      const invalidatePlan = () => {
        selectionRevision++;
        if (currentPlan) status.textContent = '选择已更改，请重新检查。';
        currentPlan = undefined;
        confirm.disabled = true;
      };
      candidate.addEventListener('change', async () => {
        invalidatePlan();
        releaseCandidate(); preview.hidden = true;
        if (!candidate.value || mode.value === 'release') return;
        candidateRequest = new AbortController();
        const previewSignal = candidateRequest.signal;
        try {
          const url = await assetPreviewURL(candidate.value, item.kind === 'video', previewSignal);
          if (previewSignal.aborted) URL.revokeObjectURL(url);
          else { candidateURL = url; preview.src = url; preview.hidden = false; }
        } catch (error) {
          if (!previewSignal.aborted && !currentPlan) status.textContent = error.message || '无法读取候选预览。';
        }
      }, {signal:panelSignal});
      references.hidden = mode.value !== 'selected';
      references.addEventListener('change', invalidatePlan, {signal:panelSignal});
      const localFile = element('input'); localFile.type = 'file'; localFile.accept = item.kind === 'video' ? '.mp4,.mkv,.ts' : '.png,.jpg,.jpeg'; localFile.setAttribute('aria-label', '上传替换素材');
      const filePicker = assetFilePicker(localFile);
      const canUpload = () => mode.value === 'all' || mode.value === 'selected';
      const upload = button('上传新版本', async () => {
        if (!localFile.files.length) { status.textContent = '请选择本机文件。'; return; }
        invalidatePlan();
        localFile.disabled = upload.disabled = mode.disabled = candidate.disabled = check.disabled = true;
        try {
          const asset = await replacementTransfer.send(localFile.files[0], item.kind);
          if (!asset || panelSignal.aborted) return;
          localFile.value = '';
          filePicker.sync();
          sourceItems.push(asset);
          if (canUpload()) {
            fill(); candidate.value = asset.file;
            candidate.dispatchEvent(new Event('change'));
          }
          status.textContent = '已导入并校验 ' + asset.file + '。';
        }
        catch (error) { if (!panelSignal.aborted) status.textContent = error.message || '素材上传失败。'; }
        finally { localFile.disabled = upload.disabled = mode.disabled = candidate.disabled = check.disabled = false; }
      }, 'quiet');
      const fileTools = row(filePicker.label, upload);
      fileTools.classList.add('asset-file-tools');
      const replacementTransfer = assetUploadControl(panelSignal, status, upload);
      mode.addEventListener('change', () => {
        fill(); references.hidden = mode.value !== 'selected';
        fileTools.hidden = !canUpload();
        candidate.dispatchEvent(new Event('change'));
      }, {signal:panelSignal});
      const check = button('检查替换', async () => {
        const selected = mode.value === 'selected' ? checks.filter(box => box.checked).map(box => Number(box.value)) : [];
        if (mode.value === 'selected' && (!selected.length || selected.length === checks.length)) { status.textContent = '请勾选部分引用位置。'; return; }
        if (!candidate.value) { status.textContent = '请选择候选素材。'; return; }
        invalidatePlan();
        check.disabled = upload.disabled = true;
        const checkedRevision = selectionRevision;
        const payload = {action:'preview', revision, file:item.file, replacement:candidate.value, mode:mode.value, selected};
        try {
          const result = await request('assets/replace', panelSignal, payload);
          if (panelSignal.aborted || checkedRevision !== selectionRevision) return;
          currentPlan = {...payload, plan:result.plan};
          status.textContent = payload.mode === 'release' ? '版本解除保护检查通过。' : '替换检查通过 · ' + result.count + ' 处引用' + (result.asset?.duration_seconds ? ' · ' + result.asset.duration_seconds + ' 秒' : '') + (result.asset?.audio?.length ? ' · 含音轨' : '');
          confirm.disabled = false;
        }
        catch (error) { if (!panelSignal.aborted && checkedRevision === selectionRevision) status.textContent = error.message || '替换检查失败。'; }
        finally { check.disabled = upload.disabled = false; }
      });
      const confirm = button('确认替换', async () => {
        const plan = currentPlan;
        if (!plan) return;
        const action = plan.mode === 'release' ? '解除保护' : '替换并应用';
        if (!await confirmAction(action, status.textContent + '。旧文件保留到显式解除保护。', action, false)) return;
        if (panelSignal.aborted || currentPlan !== plan) return;
        const newFile = plan.mode === 'release' ? item.file : plan.replacement; confirm.disabled = true;
        try {
          const saved = await request('assets/replace', panelSignal, {...plan, action:'save'});
          if (panelSignal.aborted) return;
          assetLibraryFile = newFile;
          loadConfig(saved, true);
          message(saved.application === 'applied' ? '素材版本已保存并应用。' : '素材版本已保存。');
        }
        catch (error) { if (!panelSignal.aborted && currentPlan === plan) { status.textContent = error.message || '替换保存失败，原配置仍在使用。'; confirm.disabled = false; } }
      }, 'primary');
      confirm.disabled = true;
      fileTools.hidden = !canUpload();
      panel.append(element('p', 'description', '全部替换保持素材 ID。部分替换建立独立 ID。正在播放的有限插播会继续使用本次素材。'), mode, references, candidate, fileTools, replacementTransfer.controls, preview, check, row(confirm, close));
      candidate.dispatchEvent(new Event('change'));
    } catch (error) {
      if (panelSignal.aborted) return;
      currentController.abort();
      controller = undefined;
      panel.remove();
      message(error.message || '无法读取引用位置。', 'error');
    }
  }, 'quiet');
  return open;
}
    if (!readOnlyMode && (item.kind === 'image' || item.kind === 'video') && (summary.count || summary.protected)) {
      management.prepend(renderAssetReplacement(details, item, catalog, local, summary.count || summary.version ? '替换版本' : '管理版本'));
    }
    details.append(back, heading, properties, tools);
    if (strip) details.append(strip.panel);
    details.append(previewStatus, media, channels, references, management);
    active = {
      file: item.file, remove, releaseMedia,
      setSelectionButton(control) { selectedButton = control; },
      stop() { detail.abort(); releaseMedia(); }
    };
    syncActions();
    if (focus && getComputedStyle(back).display !== 'none') {
      title.focus({preventScroll:true});
      details.style.scrollMarginBlockStart = toolbar.offsetHeight + 12 + 'px';
      details.scrollIntoView({block:'start'});
    }
    if (item.kind === 'image' && item.validated) showMedia();
  }

  async function load(success = '', cleanupSuccess = '') {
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
    if (cleanupStop) await loadCleanup(cleanupStop.signal, cleanupSuccess);
  }

  for (const control of [search, kind, referenceFilter]) control.addEventListener('input', renderList);
  run(load);
}

function assetOptimizationControl(host, file, signal, updateProperties, selectResult) {
  let panel, probe, job;
  const open = button('播放优化', async () => {
    if (panel) { close(); return; }
    if (signal.aborted) return;
    panel = element('section', 'asset-library-optimize');
    const title = element('h3', '', '生成直播副本');
    title.tabIndex = -1;
    const heading = row(title, button('关闭', () => close(), 'quiet'));
    const status = element('p', 'description', '正在读取视频规格…');
    status.setAttribute('role', 'status');
    panel.append(heading, status);
    host.querySelector('.asset-library-detail-tools').after(panel);
    title.focus();
    open.setAttribute('aria-expanded', 'true');
    const controller = new AbortController();
    probe = controller;
    try {
      const {asset, optimization} = await probeAsset(file, controller.signal, true);
      if (controller.signal.aborted) return;
      updateProperties(asset);
      status.textContent = optimization.copy_candidate ? '规格符合直传候选。实际播放前仍会校验逐帧时序与随机访问帧。' : optimization.reason;
      if (!optimization.presets?.length) return;
      const source = element('p', 'description', videoAssetDescription(asset) + ' · ' + (asset.audio?.length ? asset.audio.length + ' 条源音轨' : '无源音轨'));
      const group = element('fieldset', 'asset-optimization-presets');
      group.append(element('legend', '', '优化预设'));
      const names = {eco:'节能', balanced:'均衡', low_bandwidth:'低带宽'};
      const audio = document.createElement('select');
      audio.add(new Option('静音', 'mute'));
      if (asset.audio?.length) {
        audio.add(new Option('首音轨 · G.711 A 律', 'g711a'));
        audio.add(new Option('首音轨 · G.711 μ 律', 'g711u'));
      }
      const audioLabel = element('label', 'asset-optimization-audio');
      audioLabel.append(element('span', '', '副本音轨'), audio);
      const detail = element('p', 'description');
      let selected = optimization.presets[0].id;
      function updateEstimate() {
        const preset = optimization.presets.find(entry => entry.id === selected);
        const hevc = preset.video_codec === 'h265';
        const withAudio = audio.value !== 'mute';
        const bytes = preset.estimated_bytes + (withAudio ? Math.ceil(asset.video_duration_seconds * 8000) : 0);
        detail.textContent = (hevc ? 'H.265 Main' : 'H.264') + (hevc || withAudio ? ' MKV' : ' MP4') + ' · 预计 ' + assetSize(bytes) + '。保留原件。' +
          (withAudio ? ' 音轨为 8 kHz 单声道，约增加 64 kbps。' : '') +
          (hevc || withAudio ? ' 请确认接收端支持所选编码。浏览器可能无法直接预览 MKV。' : '');
      }
      audio.onchange = updateEstimate;
      for (const preset of optimization.presets) {
        const label = element('label');
        const choice = element('input');
        choice.type = 'radio';
        choice.name = 'asset-optimization-preset';
        choice.checked = selected === preset.id;
        choice.value = preset.id;
        choice.onchange = () => { selected = preset.id; updateEstimate(); };
        const caption = element('span');
        caption.append(element('strong', '', names[preset.id]),
          element('span', '', `${preset.width}×${preset.height} · ${preset.fps} 帧/秒 · 上限 ${preset.bitrate_kbps} kbps`),
          element('small', '', (preset.pixels_per_second / 1000000).toFixed(2) + ' Mpx/s · 预计 ' + assetSize(preset.estimated_bytes)));
        label.append(choice, caption);
        group.append(label);
      }
      const progress = element('p', 'description asset-optimization-progress');
      progress.setAttribute('role', 'status');
      const cancel = button('取消优化', () => {
        job?.abort();
        progress.textContent = '已取消优化，可以重新生成。';
      }, 'quiet');
      cancel.hidden = true;
      const start = button('生成副本', async () => {
        if (job || signal.aborted) return;
        job = new AbortController();
        const jobSignal = job.signal;
        start.disabled = group.disabled = audio.disabled = true;
        cancel.hidden = false;
        progress.classList.remove('danger');
        progress.textContent = '正在生成并逐帧检查。切走素材或直播需要编码资源时将取消此任务。';
        try {
          const result = await request('assets/optimize', jobSignal, {file, preset:selected, audio:audio.value});
          if (!jobSignal.aborted && !signal.aborted) {
            progress.textContent = result.reused ? '已校验现有副本。' : '成品已通过直传检查。';
            await selectResult(result);
          }
        } catch (error) {
          if (!jobSignal.aborted) {
            progress.classList.add('danger');
            progress.textContent = error.message || '素材优化失败，请重试。';
          }
        } finally {
          job = null;
          start.disabled = group.disabled = audio.disabled = false;
          cancel.hidden = true;
        }
      }, 'primary');
      updateEstimate();
      panel.append(source, group, audioLabel, detail, row(start, cancel), progress);
      panel.scrollIntoView({block:'nearest'});
    } catch (error) {
      if (!controller.signal.aborted) {
        status.classList.add('danger');
        status.textContent = error.message || '无法检查视频规格。';
        panel.append(button('重试', () => { close(); open.click(); }, 'quiet'));
      }
    }
  }, 'quiet');
  open.setAttribute('aria-expanded', 'false');
  function close(focus = true) {
    probe?.abort();
    job?.abort();
    panel?.remove();
    panel = null;
    open.setAttribute('aria-expanded', 'false');
    if (focus === true) open.focus();
  }
  signal.addEventListener('abort', () => close(false), {once:true});
  return open;
}
