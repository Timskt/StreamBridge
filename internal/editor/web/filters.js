"use strict";

const layerTypes = {
  text: '文字水印', clock: '本地时间', image: '图片水印', video: '全屏视频插播', mask: '隐私遮罩',
  box: '矩形标注', mosaic: '马赛克', blur: '区域模糊', eq: '色彩调整',
  rotate: '旋转', hflip: '水平镜像', vflip: '垂直镜像', crop: '裁剪', resize: '缩小画面',
  sharpen: '锐化', denoise: '降噪', dehaze: '去雾', widget: '数据组件'
};
const regions = ['mask', 'box', 'crop', 'mosaic', 'blur'];
const placedPanels = [...regions, 'image', 'widget'];
const positioned = [...placedPanels, 'text', 'clock'];
const aligned = ['crop', 'mosaic', 'blur', 'widget'];
const widgetKinds = {table: '表格', line: '折线图', gauge: '仪表盘', progress: '进度条', alerts: '告警列表', qr: '二维码'};
const widgetExample = {table: '{"温度":26,"风机":"运行"}', line: '[18, 20, 24, 19, 26]', gauge: '26', progress: '65', alerts: '["室外温度过高", "入口信号离线"]'};
const sceneAudioChoices = {camera: '摄像机音频', mute: '静音', asset: '素材音轨', mix: '摄像机与素材混音'};
const filterPresets = [
  {
    id: 'clarity', category: '清晰增强', title: '轻量细节增强',
    description: '用轻量锐化提高边缘辨识度。噪点明显的画面可能也会显得更突出。',
    processing: '图像处理负载：中',
    filter: {layers: [{type: 'sharpen'}]}
  },
  {
    id: 'natural-color', category: '色彩风格', title: '自然色彩微调',
    description: '小幅提高对比度和饱和度，适合先微调再预览。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'eq', contrast: 0.08, saturation: 0.08}]}
  },
  {
    id: 'monochrome', category: '色彩风格', title: '黑白画面',
    description: '降低饱和度为黑白画面，输出清晰度和帧率不变。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'eq', saturation: -1}]}
  },
  {
    id: 'mirror-horizontal', category: '画面方向', title: '水平镜像',
    description: '适用于需要左右翻转的安装视角。只改变画面方向，不裁剪画面。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'hflip'}]}
  },
  {
    id: 'night-denoise', category: '清晰增强', title: '暗光降噪',
    description: '压低暗部噪点。降噪需要逐帧读取像素，先用草稿预览确认细节和流畅度。',
    processing: '图像处理负载：高 · 与输入像素率相关',
    filter: {layers: [{type: 'denoise'}]}
  },
  {
    id: 'outdoor-dehaze', category: '清晰增强', title: '去雾增强',
    description: '提升雾霾场景的局部对比度。复杂画面可能增加处理负载，可在去雾前添加“缩小画面”降低处理量。',
    processing: '图像处理负载：高 · 与输入像素率相关',
    filter: {layers: [{type: 'dehaze'}]}
  },
  {
    id: 'compact-720p', category: '清晰增强', title: '720p 降噪去雾',
    description: '适合 16:9 高清输入。先缩小到 1280 × 720，再降噪、去雾。请检查小字与远处细节。',
    processing: '图像处理负载：中 · 输入至少 1280 × 720',
    filter: {layers: [{type: 'resize', width: 1280, height: 720}, {type: 'denoise'}, {type: 'dehaze'}]}
  },
  {
    id: 'text-mark', category: '水印', title: '中文文字水印',
    description: '预置可编辑文字、位置、字号与颜色。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'text', text: '请编辑水印内容', x: 24, y: 24, size: 24, color: '#ffffff'}]}
  },
  {
    id: 'time-mark', category: '水印', title: '本地时间水印',
    description: '在画面左上方叠加网关本地时间，时区由主机配置决定。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'clock', x: 24, y: 24, size: 24, color: '#ffffff'}]}
  },
  {
    id: 'logo-mark', category: '水印', title: 'Logo 图片水印',
    description: '使用受控素材目录中的 logo.png，在右下角添加半透明 Logo。先上传图片再预览。',
    processing: '图像处理负载：低 · 图片按模板复用',
    filter: {layers: [{type: 'image', file: 'logo.png', width: 160, height: 90, anchor: 'bottom-right', x: 24, y: 24, opacity: 0.85}]}
  },
  {
    id: 'sensor-data', category: '动态数据叠加', title: 'JSON 温度字段',
    description: '按 sensor.temperature 读取本地 JSON 更新值；需部署 sensor.json 并通过动态数据接口更新。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'text', data: {field: 'sensor.temperature', prefix: '温度 ', suffix: ' °C'}, file: 'sensor.json', x: 24, y: 24, size: 24, color: '#ffffff'}]}
  },
  {
    id: 'privacy-full', category: '隐私遮挡', title: '整帧黑遮罩（安全起步）',
    description: '整帧遮挡并输出黑画面。创建后选择需要保护的输出，可批量分配。改为局部遮挡时，请逐路检查实际画面。',
    processing: '图像处理负载：低',
    filter: {layers: [{type: 'mask', full_frame: true}]}
  },
  {
    id: 'low-bitrate', category: '低码率', title: '低带宽 360p',
    description: '限制为 640×360、10 fps、450 kbit/s。适合先验证窄带场景，输出仍需编码。',
    processing: '图像处理负载：低 · 解码负载取决于输入尺寸',
    filter: {width: 640, height: 360, fps: 10, bitrate_kbps: 450, gop: 20, layers: []}
  }
];
let filterIndex = 0;
let sceneIndex = -1;
let selectedPresetID = filterPresets[0].id;
let filterEditor;
let layerClipboard;
let selectedLayer = 0;
let editStacks = new WeakMap();
let lastFilterAssignment;

function resetFilterSession(keepLayer = false) {
  layerClipboard = undefined;
  lastFilterAssignment = undefined;
  if (!keepLayer) selectedLayer = 0;
  editStacks = new WeakMap();
}

function openLayerReference(index, kind, scene, layerIndex) {
  if (kind === 'director') {
    directorSourceID = config.sources[sourceIndex]?.id || '';
    directorFilterID = config.filters[index].id;
    directorSceneID = scene.id;
    directorInspector = layerIndex == null ? 'scene' : 'layer';
    navigate('director', sourceIndex);
    if (layerIndex == null) page.querySelector('.director-inspector-tabs button[aria-pressed=true]')?.focus();
    else {
      const selected = () => page.querySelector('#director-layer-strip')?.children[layerIndex]?.querySelector('button');
      selected()?.click();
      selected()?.focus();
    }
    return;
  }
  filterIndex = index;
  sceneIndex = kind === 'schedule' ? scene : -1;
  selectedLayer = layerIndex;
  navigate('filters', sourceIndex);
  page.querySelector('.filter-layer-dock .layer-list')?.children[layerIndex]?.querySelector('button')?.focus();
}

function importTemplate() {
  const file = element('input');
  file.type = 'file';
  file.accept = '.json,application/json';
  file.onchange = async () => {
    const selected = file.files[0];
    if (!selected) return;
    if (selected.size > 256 * 1024) return message('模板超过 256 KiB。', 'error');
    const current = config;
    try {
      const template = JSON.parse(await selected.text());
      if (config !== current) return;
      const {filter} = await request('filter/import', undefined, template);
      if (config !== current) return;
      if (!filter || !filter.id) throw new Error();
      let name = filter.id;
      for (let i = 2; config.filters.some(item => item.id === name); i++) name = filter.id + '-' + i;
      filter.id = name;
      filterIndex = config.filters.push(filter) - 1;
      selectedLayer = 0;
      sceneIndex = -1;
      changed();
      render();
      message('已导入模板「' + name + '」。请核对网关上的素材和编码器后再分配输出。');
    } catch (error) {
      if (error.status === 401) return lock('请重新登录。');
      message('模板导入失败。请使用有效的 StreamBridge 滤镜 JSON。', 'error');
    }
  };
  file.click();
}

function exportTemplate(filter) {
  const blob = new Blob([JSON.stringify(filter, null, 2)], {type: 'application/json'});
  download(blob, filter.id + '.json');
}

function closeFilterEditor() {
  page.querySelector('.preset-panel[open]')?.close();
  filterEditor?.abort();
  filterEditor = undefined;
  clearAssetCache();
}

function filterField(output, label = '滤镜模板', {notify, source = config.sources[sourceIndex]} = {}) {
  const choices = Object.create(null);
  choices[''] = '原画直通';
  for (const filter of config.filters) choices[filter.id] = filter.id;
  if (output.filter && !Object.hasOwn(choices, output.filter)) {
    choices[output.filter] = '模板缺失 · ' + output.filter;
  }
  const limited = source?.composite && config.filter_max_workers > 0;
  const hint = limited ? '启用编码并发限制时，拼接源仅支持直接输出。' : config.filters.length ? '' : '可在「滤镜模板」中创建。';
  const selector = field(output, 'filter', label, {choices, hint, notify});
  if (limited) {
    for (const option of selector.querySelectorAll('option')) option.disabled = Boolean(option.value);
  }
  return selector;
}

function directFilterOutputs(source) {
  return [...source?.targets || [], ...source?.rtsp_outputs || [], ...source?.srt_outputs || [], ...source?.whip_outputs || []];
}

function enabledFilterOutputs(source, filter) {
  if (!source || source.disabled || !filter?.id) return 0;
  return directFilterOutputs(source).filter(output => !output.disabled && output.filter === filter.id).length;
}

// Use the same direct output identities as the digital-view editor. Never
// put an endpoint URL, username or the original configuration into the DOM.
function assignmentRows(filter) {
  const templates = new Map(config.filters.map(entry => [entry.id, entry]));
  const protectedIDs = new Set(protectedTemplates);
  for (const entry of config.filters) if (hasPrivacyMask(entry)) protectedIDs.add(entry.id);
  const cruises = new Set((config.digital_cruises || []).map(route => route.source + '/' + route.filter));
  const composites = new Set(config.sources.filter(entry => entry.composite).map(entry => entry.id));
  function requiresWorker(channel) {
    if (!channel) return false;
    if (channel.end_source && (channel.end_filter || composites.has(channel.end_source))) return true;
    return channel.playlist?.some(item => item.source && (item.filter || composites.has(item.source)));
  }
  const rows = [];
  for (const [index, source] of config.sources.entries()) {
    const sourceID = channelValidPart(source.id) ? source.id : '待命名来源 ' + (index + 1);
    const owner = source.id + '/';
    let blocked = '';
    if (!channelValidPart(source.id)) blocked = '先设置来源 ID';
    else if (source.disabled) blocked = '来源已停用';
    else if (source.virtual_source?.clock === 'viewer') blocked = '独立点播仅支持原画';
    else if (source.composite && config.filter_max_workers > 0) blocked = '并发受限，拼接仅支持原画';
    else if (config.filter_max_workers > 0 && requiresWorker(source.virtual_source)) blocked = '并发受限，节目已有处理分支';
    else if (cruises.has(owner + filter.id)) blocked = '新模板已被数字巡航独占';
    for (const {key, kind, target, virtual} of digitalViewOutputs(source)) {
      if (virtual) continue;
      const ordinal = Number(key.split(':')[1]) + 1;
      const pull = kind === 'RTSP' && Object.hasOwn(target, 'path');
      const name = pull && channelValidPath(target.path) ? target.path :
        publishedOutputName(target, (kind === 'RTSP' ? '发布 ' : '输出 ') + ordinal);
      const previous = target.filter;
      let reason = blocked;
      if (previous === filter.id) reason = '已分配';
      else if (protectedIDs.has(previous)) reason = '隐私保护 · 单项复核';
      else if (previous && !templates.has(previous)) reason = '旧模板缺失';
      else if (cruises.has(owner + previous)) reason = '已绑定数字巡航';
      else if (target.disabled) reason = '输出已停用';
      rows.push({source, sourceID, key, target, targetKey:target._key, kind, name, previous, reason, template:templates.get(previous)});
    }
  }
  return rows;
}

// Never resolve a selection by a page index. A validation response can
// outlive a dialog, and a later edit can move, replace or rebind a route.
function sameAssignmentRows(filter, rows, undo = false) {
  if (!config.filters.includes(filter)) return false;
  const current = new Map(assignmentRows(filter).map(row => [row.target, row]));
  return rows.every(row => {
    const now = current.get(row.target);
    if (!now || now.source !== row.source || now.sourceID !== row.sourceID || now.key !== row.key ||
        now.name !== row.name || now.targetKey !== row.targetKey) return false;
    if (!undo) return !now.reason && now.previous === row.previous && now.template === row.template;
    return now.template === filter && (!row.previous || row.template.id === row.previous && config.filters.includes(row.template));
  });
}

function refreshAssignments(text) {
  changed();
  render();
  const trigger = page.querySelector('.filter-assignment-tools button');
  const details = trigger?.closest('details');
  if (details) details.open = true;
  trigger?.focus({preventScroll:true});
  message(text);
}

function filterAssignmentTools(filter, signal) {
  const edit = button('批量分配', () => openFilterAssignments(filter, signal, edit));
  edit.setAttribute('aria-haspopup', 'dialog');
  const undo = button('撤销批量分配', () => {
    const last = lastFilterAssignment;
    if (readOnlyMode || signal.aborted || last?.filter !== filter) return;
    if (filter.id !== last.id || (!last.protected && hasPrivacyMask(filter)) || !sameAssignmentRows(filter, last.rows, true)) {
      return message('上次分配的目标或模板已更改。请逐路复核，已保留当前草稿。', 'error');
    }
    for (const {target, previous} of last.rows) {
      if (previous === undefined) delete target.filter;
      else target.filter = previous;
    }
    lastFilterAssignment = undefined;
    refreshAssignments('已撤销本次分配，共还原 ' + last.rows.length + ' 路输出。');
  }, 'quiet');
  undo.hidden = lastFilterAssignment?.filter !== filter;
  const tools = row(edit, undo);
  tools.classList.add('filter-assignment-tools');
  tools.hidden = readOnlyMode || !filterEnabled;
  return tools;
}

function openFilterAssignments(filter, signal, trigger) {
  if (signal.aborted || readOnlyMode || !filterEnabled || dismissActionDialog || $('workspace').inert || !trigger.isConnected) return;
  const controller = new AbortController();
  const rows = assignmentRows(filter);
  const selected = new Set();
  const initialDraft = JSON.stringify({config, revision});
  const pageSize = 10;
  let pageNumber = 0, reviewing = false, busy = false;
  const dialog = element('dialog', 'assignment-picker');
  dialog.setAttribute('aria-labelledby', 'assignment-heading');
  const heading = element('h2', '', '批量分配');
  heading.id = 'assignment-heading';
  const cancel = button('关闭', close, 'quiet');
  const title = row(heading, cancel);
  const target = element('p', 'assignment-template');
  target.append(element('strong', '', channelValidPart(filter.id) ? filter.id : '待命名模板'),
    element('span', '', hasPrivacyMask(filter) ? '含隐私图层 · 逐路核对遮挡' : 'H.264 · 同源共享编码'));
  const body = element('div', 'assignment-body');
  const fields = element('div', 'assignment-fields');
  const source = element('select');
  source.setAttribute('aria-label', '按来源筛选');
  source.add(new Option('全部来源', ''));
  for (const id of new Set(rows.map(row => row.sourceID))) source.add(new Option(id, id));
  const protocol = element('select');
  protocol.setAttribute('aria-label', '按协议筛选');
  protocol.add(new Option('全部协议', ''));
  for (const kind of new Set(rows.map(row => row.kind))) protocol.add(new Option(kind, kind));
  const search = element('input');
  search.type = 'search';
  search.placeholder = '搜索来源、目标或原模板';
  search.setAttribute('aria-label', search.placeholder);
  fields.append(source, protocol, search);
  const batch = button('全选筛选结果', selectMatches);
  const clear = button('清空选择', () => { selected.clear(); draw(); }, 'quiet');
  const tools = row(batch, clear);
  const summary = element('p', 'assignment-summary');
  const list = element('div', 'assignment-list');
  list.tabIndex = 0;
  list.setAttribute('aria-label', '直接输出');
  const previous = button('上一页', () => { pageNumber--; draw(); list.focus(); });
  const next = button('下一页', () => { pageNumber++; draw(); list.focus(); });
  const number = element('small');
  const pages = row(previous, number, next);
  pages.classList.add('assignment-pages');
  body.append(fields, tools, summary, list, pages);
  const feedback = element('p', 'assignment-feedback');
  feedback.setAttribute('role','status');
  const back = button('返回修改', () => show(false));
  const submit = button('核对分配', () => reviewing ? commit() : show(true), 'primary');
  const footer = row(feedback, back, submit);
  footer.classList.add('assignment-footer');
  dialog.append(title, target, body, footer);

  function close() {
    if (dismissActionDialog !== close) return;
    dismissActionDialog = undefined;
    controller.abort();
    dialog.close();
    dialog.remove();
    if (trigger.isConnected && !signal.aborted) trigger.focus({preventScroll:true});
  }

  function matches() {
    if (reviewing) return [...selected];
    const query = search.value.trim().toLowerCase();
    return rows.filter(row => (!source.value || row.sourceID === source.value) &&
      (!protocol.value || row.kind === protocol.value) && (!query ||
        [row.sourceID, row.name, row.previous || '原画直通'].some(value => value.toLowerCase().includes(query))));
  }

  function selectMatches() {
    for (const entry of matches()) if (!entry.reason) selected.add(entry);
    draw();
  }

  function counts(filtered) {
    const outside = selected.size - filtered.filter(entry => selected.has(entry)).length;
    feedback.textContent = '已选 ' + selected.size + ' 路' + (outside ? ' · 筛选外 ' + outside + ' 路' : '');
    clear.disabled = submit.disabled = !selected.size;
    batch.disabled = !filtered.some(entry => !entry.reason && !selected.has(entry));
  }

  function draw() {
    const filtered = matches();
    const total = Math.max(1, Math.ceil(filtered.length / pageSize));
    const start = pageNumber * pageSize;
    previous.disabled = pageNumber === 0;
    next.disabled = pageNumber >= total - 1;
    pages.hidden = total === 1;
    number.textContent = (pageNumber + 1) + ' / ' + total + ' 页 · ' + filtered.length + ' 路';
    list.replaceChildren();
    if (!filtered.length) list.append(element('p', 'description', rows.length ? '未找到匹配的输出。请调整筛选条件。' : '请先为视频源添加直接输出。'));
    for (const entry of filtered.slice(start, start + pageSize)) {
      const label = element(reviewing ? 'div' : 'label', 'assignment-output');
      if (reviewing) {
        label.setAttribute('role', 'listitem');
      } else {
        const box = element('input');
        box.type = 'checkbox';
        box.checked = selected.has(entry);
        box.disabled = Boolean(entry.reason);
        box.onchange = () => {
          if (box.checked) selected.add(entry);
          else selected.delete(entry);
          counts(filtered);
        };
        label.append(box);
      }
      const old = entry.previous ? '原模板 · ' + (channelValidPart(entry.previous) ? entry.previous : '待核对') : '原画直通';
      label.append(element('strong', '', entry.sourceID), element('span', '', entry.kind + ' · ' + entry.name),
        element('small', '', entry.reason ? old + ' · ' + entry.reason : old));
      list.append(label);
    }
    list.scrollTop = 0;
    counts(filtered);
  }

  function show(review) {
    reviewing = review;
    heading.textContent = review ? '核对分配' : '批量分配';
    list.setAttribute('role', review ? 'list' : 'group');
    fields.hidden = tools.hidden = review;
    back.hidden = !review;
    feedback.classList.remove('danger');
    submit.textContent = review ? '校验并写入草稿' : '核对分配';
    if (review) {
      const owners = new Set([...selected].map(entry => entry.source));
      const extra = [...owners].filter(owner => !enabledFilterOutputs(owner, filter)).length;
      const replaced = [...selected].filter(entry => entry.previous).length;
      summary.textContent = owners.size + ' 个来源 · 最多新增 ' + extra + ' 个按需编码分支 · 替换 ' + replaced + ' 路旧模板。保存并应用后生效。';
    } else {
      summary.textContent = '受保护的直接输出请回到原分配区逐项复核。';
    }
    pageNumber = 0;
    draw();
    if (dialog.open) (review ? back : source).focus();
  }

  async function commit() {
    if (busy || readOnlyMode || controller.signal.aborted || !selected.size) return;
    const entries = [...selected];
    const targets = new Set(entries.map(entry => entry.target));
    const valid = () => !readOnlyMode && JSON.stringify({config, revision}) === initialDraft && sameAssignmentRows(filter, entries);
    const stale = '草稿已更改，请关闭后重新选择。';
    busy = body.inert = back.disabled = submit.disabled = true;
    try {
      if (!valid()) throw new Error(stale);
      const candidate = JSON.stringify({config, revision}, (_, item) =>
        targets.has(item) ? {...item, filter:filter.id} : item);
      feedback.textContent = '正在校验…';
      await request('validate', controller.signal, undefined, candidate);
      if (controller.signal.aborted) return;
      if (!valid()) throw new Error(stale);
      for (const entry of entries) entry.target.filter = filter.id;
      lastFilterAssignment = {filter, id:filter.id, protected:hasPrivacyMask(filter), rows:entries};
      close();
      refreshAssignments('已在草稿中为 ' + entries.length + ' 路输出分配模板「' + filter.id + '」。可在分配区撤销。');
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.classList.add('danger');
      if (error.status === 409) feedback.textContent = '配置版本已变化，请重新加载后再分配。';
      else if (error.status) feedback.textContent = '配置校验失败。请核对所选目标和「配置工具」中的校验结果。';
      else feedback.textContent = error.message;
    } finally {
      busy = body.inert = back.disabled = submit.disabled = false;
    }
  }

  search.oninput = source.onchange = protocol.onchange = () => { pageNumber = 0; draw(); };
  search.onkeydown = event => {
    if (event.key !== 'Escape' || event.isComposing) return;
    event.preventDefault();
    close();
  };
  dismissActionDialog = close;
  dialog.oncancel = event => { event.preventDefault(); close(); };
  dialog.onclose = close;
  signal.addEventListener('abort', close, {once:true, signal:controller.signal});
  show(false);
  document.body.append(dialog);
  dialog.showModal();
  source.focus();
}

function bindings(id) {
  if (!id) return [];
  const slots = [];
  for (const source of config.sources) {
    const outputs = [...directFilterOutputs(source), ...(source.virtual_channels || [])];
    const channel = source.virtual_source;
    for (const target of [...outputs, ...(channel?.playlist || [])]) {
      if (target.filter === id) slots.push({target, key:'filter'});
    }
    if (channel?.end_filter === id) slots.push({target:channel, key:'end_filter'});
  }
  return slots;
}

async function renameFilter(filter) {
  const id = await requestText('重命名模板', '使用字母、数字、点、下划线或连字符。关联输出、节目和片尾会同步更新。', '模板 ID', filter.id, value => {
    if (!/^[a-zA-Z0-9._-]+$/.test(value)) return '请输入有效的模板 ID。';
    if (config.filters.some(other => other !== filter && other.id === value)) return '此模板 ID 已被使用。';
  });
  if (id === null || id === filter.id) return;
  if (protectedTemplates.has(filter.id)) protectedTemplates.add(id);
  for (const {target, key} of bindings(filter.id)) target[key] = id;
  filter.id = id;
  changed();
  render();
}

function addFilter() {
  let n = config.filters.length + 1;
  while (config.filters.some(item => item.id === 'filter-' + n)) n++;
  sceneIndex = -1;
  filterIndex = config.filters.push({id: 'filter-' + n, layers: []}) - 1;
  changed();
  render();
}

function newFilterID(base) {
  let id = base;
  for (let suffix = 2; config.filters.some(item => item.id === id); suffix++) id = base + '-' + suffix;
  return id;
}

function createFilterCopy(template, baseID, privacy = false) {
  const filter = structuredClone(template);
  filter.id = newFilterID(baseID);
  sceneIndex = -1;
  selectedLayer = 0;
  filterIndex = config.filters.push(filter) - 1;
  changed();
  render();
  if (privacy) {
    message('已创建整帧黑遮罩模板「' + filter.id + '」。它尚未分配到任何输出。请在「分配输出」中选择目标，应用后逐路检查。', 'error');
  } else {
    message('已创建可编辑副本「' + filter.id + '」。预设输出 H.264，需解码和编码。请分配输出后检查实际预览。');
  }
}

function duplicateFilter(filter) {
  createFilterCopy(filter, filter.id + '-copy');
}

// Match the order in filter/graph.go. A frame-rate cap or an early crop
// changes the encoder input but the decoder still reads the entire source.
function presetBudget(filter, input, extraLayers = []) {
  let {width, height, fps} = input;
  const rate = (w, h, frames) => (w * h * frames / 1e6).toFixed(1);
  const decode = rate(width, height, fps);
  const even = n => Number.isInteger(n) && n >= 2 && n <= 8192 && n % 2 === 0;
  for (const layer of [...filter.layers || [], ...extraLayers]) {
    if (layer.disabled) continue;
    if (layer.type === 'rotate' && (layer.angle === 90 || layer.angle === 270)) [width, height] = [height, width];
    if (layer.type !== 'resize' && layer.type !== 'crop') continue;
    if (!even(layer.width) || !even(layer.height)) return '请检查图层宽高，需使用正偶数。';
    if (layer.type === 'resize') {
      if (layer.width < 16 || layer.height < 16) return '缩小画面需要至少 16 × 16。';
      if (width < layer.width || height < layer.height) return '输入尺寸不足，缩小画面需要至少 ' + layer.width + ' × ' + layer.height;
    } else {
      // positionLayer rejects overflow before rounding to the chroma grid.
      const {x, y} = layerOrigin(layer, width, height, layer.width, layer.height, false);
      if (x < 0 || y < 0 || x + layer.width > width || y + layer.height > height) return '裁剪超出当前画面 ' + width + ' × ' + height;
    }
    width = layer.width;
    height = layer.height;
  }
  if (filter.width || filter.height) {
    if ([filter.width, filter.height].some(size => size && (size < 16 || !even(size)))) {
      return '输出宽高请填 0 或 16 到 8192 的偶数。';
    }
    const w = filter.width || 2 * Math.round(filter.height * width / (2 * height));
    const h = filter.height || 2 * Math.round(filter.width * height / (2 * width));
    width = w;
    height = h;
  }
  if (!even(width) || !even(height)) return '请检查输出尺寸，宽高须为不超过 8192 的正偶数。';
  if (filter.fps && (!Number.isInteger(filter.fps) || filter.fps < 0 || filter.fps > 120)) return '帧率上限须为 0 到 120 的整数。';
  fps = Math.min(fps, filter.fps || fps);
  return width + ' × ' + height + ' · ' + fps + ' fps\n解码 ' + decode + ' → 编码 ' + rate(width, height, fps) + ' 百万像素/秒';
}

function inputEstimate(sourceID, signal, estimateFor, onSample) {
  const estimate = element('div', 'preset-estimate');
  const input = element('select');
  input.setAttribute('aria-label', '估算输入规格');
  const profiles = [[1280, 720, 15], [1920, 1080, 25], [3840, 2160, 30], [640, 360, 10]];
  for (const [width, height, fps] of profiles) input.add(new Option(width + ' × ' + height + ' · ' + fps + ' fps'));
  input.selectedIndex = 1;
  const budget = element('output');
  budget.setAttribute('aria-label', '单分支像素率估算');
  budget.title = '按所选输入规格估算单个分支的解码和编码量。实际 CPU 和内存请查看资源监控。';
  input.onchange = () => {
    const [width, height, fps] = profiles[input.selectedIndex];
    const text = estimateFor({width, height, fps});
    if (budget.textContent !== text) budget.textContent = text;
  };
  const label = element('label');
  label.append(element('span', '', '估算输入'));
  label.append(input);
  const sample = button(onSample ? '读取运行数据' : '读取当前源', async () => {
    if (input.disabled) return;
    sample.setAttribute('aria-disabled', 'true');
    input.disabled = true;
    sampleNote.textContent = '正在读取 ' + sourceID;
    try {
      const result = await request('status', signal);
      if (signal.aborted) return;
      onSample?.(result);
      const source = result.sources?.find(item => item.id === sourceID);
      if (source?.state !== 'streaming' || ![source.width, source.height, source.fps].every(n => Number.isFinite(n) && n > 0)) {
        sampleNote.textContent = '当前源暂无有效分辨率或帧率，沿用所选规格。';
        return;
      }
      const {width, height, fps} = source;
      const name = width + ' × ' + height + ' · ' + fps + ' fps';
      profiles[manualCount] = [width, height, fps];
      input.options[manualCount] = new Option(name, 'measured');
      input.selectedIndex = manualCount;
      input.onchange();
      sampleNote.textContent = '采样来源 · ' + sourceID;
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('请重新登录。');
      onSample?.();
      sampleNote.textContent = '读取失败，沿用所选规格。';
    } finally {
      sample.removeAttribute('aria-disabled');
      input.disabled = false;
    }
  }, 'quiet');
  const manualCount = profiles.length;
  const sampleNote = element('small', 'preset-source');
  sampleNote.setAttribute('role', 'status');
  sample.title = '读取当前运行规格 · ' + sourceID;
  input.addEventListener('change', () => {
    sampleNote.textContent = input.value === 'measured' ? '采样来源 · ' + sourceID : '';
  });
  estimate.append(label);
  if (sourceID && !$('reload').hidden) estimate.append(sample);
  estimate.append(budget, sampleNote);
  return {estimate, refresh: input.onchange};
}

function templateCost(parent, source, filter, scene, signal) {
  const details = element('details', 'template-cost');
  const summary = element('summary', '', '处理开销');
  const note = element('p', 'description');
  const measured = element('p', 'description template-sample');
  measured.setAttribute('role', 'status');
  details.append(summary);
  parent.append(details);

  function showSample(result) {
    if (!result) {
      measured.textContent = '';
      return;
    }
    const branch = result.processing?.find(item => item.source === source.id && item.filter === filter.id);
    const fields = ['正式分支快照 ' + new Date().toLocaleTimeString(), branch ? branchSummary(branch) : '暂无分支数据'];
    if (Number.isFinite(branch?.cpu_percent)) fields.push('进程 CPU ' + branch.cpu_percent.toFixed(1) + '%');
    if (Number.isFinite(branch?.rss_mib)) fields.push('RSS ' + branch.rss_mib.toFixed(1) + ' MiB');
    const limit = result.filter_limit;
    if (limit?.max) fields.push('全局编码名额已用 ' + limit.active + ' / ' + limit.max);
    if (limit?.waiting) fields.push('排队 ' + limit.waiting);
    if (limit?.cpu_busy) fields.push('CPU 已达准入阈值');
    measured.textContent = fields.join(' · ');
  }

  let pending, calculator;
  function refresh() {
    if (!details.open || !calculator) return;
    const count = enabledFilterOutputs(source, filter);
    const sharing = count ? count + ' 路已启用输出共享一次编码' : '尚未分配到已启用输出';
    const text = '草稿按常驻层' + (scene ? '和所选场景' : '') + '估算，' + sharing + '。临时预览另占编码名额。像素率未计入素材解码与特效运算。';
    if (note.textContent !== text) note.textContent = text;
    calculator.refresh();
  }
  details.addEventListener('toggle', () => {
    pending?.abort();
    if (!details.open) {
      details.replaceChildren(summary);
      measured.textContent = '';
      calculator = undefined;
      return;
    }
    pending = new AbortController();
    calculator = inputEstimate(source?.id, pending.signal, input => presetBudget(filter, input, scene?.layers), showSample);
    details.append(calculator.estimate, note, measured);
    page.addEventListener('input', refresh, {signal: pending.signal});
    refresh();
  }, {signal});
  signal.addEventListener('abort', () => pending?.abort(), {once: true});
  return refresh;
}

function openPresetCatalog() {
  const dialog = element('dialog', 'preset-panel');
  dialog.setAttribute('aria-labelledby', 'preset-title');
  const title = element('h2', '', '滤镜预设');
  title.id = 'preset-title';
  const close = button('关闭', () => dialog.close(), 'quiet');
  close.autofocus = true;
  const controls = element('div', 'preset-controls');
  const category = element('select');
  category.setAttribute('aria-label', '按用途筛选预设');
  category.add(new Option('全部用途', ''));
  for (const name of new Set(filterPresets.map(item => item.category))) category.add(new Option(name, name));
  const search = element('input');
  search.type = 'search';
  search.placeholder = '搜索预设';
  search.setAttribute('aria-label', search.placeholder);
  const count = element('small');
  count.setAttribute('role', 'status');
  controls.append(category, search, count);
  const cards = element('div', 'preset-grid');
  const details = element('div', 'preset-detail');
  const description = element('p');
  const create = button('创建可编辑副本', () => {
    const preset = filterPresets.find(item => item.id === selectedPresetID);
    dialog.close();
    createFilterCopy(preset.filter, 'preset-' + preset.id, preset.id === 'privacy-full');
    page.querySelector('.filter-template-select')?.focus();
  }, 'primary');
  const pending = new AbortController();
  const {estimate, refresh} = inputEstimate(config.sources[sourceIndex]?.id, pending.signal, input =>
    presetBudget(filterPresets.find(item => item.id === selectedPresetID).filter, input));
  details.append(description, estimate, element('small', '', 'H.264 / H.265 输入 · H.264 转码'), create);
  function select(preset) {
    selectedPresetID = preset.id;
    for (const card of cards.children) card.setAttribute('aria-pressed', String(card.value === preset.id));
    description.textContent = preset.description;
    refresh();
  }
  for (const preset of filterPresets) {
    const card = button('', () => select(preset), 'preset-card');
    card.value = preset.id;
    card.append(element('small', 'preset-category', preset.category),
      element('strong', '', preset.title), element('small', '', preset.processing));
    cards.append(card);
  }
  function filterCards() {
    const query = search.value.trim().toLowerCase();
    const visible = filterPresets.filter((item, index) => {
      const matches = (!category.value || category.value === item.category) &&
        [item.title, item.category, item.description].some(value => value.toLowerCase().includes(query));
      cards.children[index].hidden = !matches;
      return matches;
    });
    count.textContent = visible.length + ' 项';
    create.disabled = !visible.length;
    estimate.hidden = !visible.length;
    if (visible.length) select(visible.find(item => item.id === selectedPresetID) || visible[0]);
    else description.textContent = '没有匹配的预设，请更换用途或搜索词。';
    cards.scrollTop = 0;
  }
  category.onchange = search.oninput = filterCards;
  filterCards();
  dialog.append(row(title, close), controls, cards, details);
  dialog.addEventListener('close', () => {
    pending.abort();
    dialog.remove();
  }, {once: true});
  page.append(dialog);
  dialog.showModal();
}

async function removeFilter(filter) {
  if (bindings(filter.id).length) {
    message('请先更换使用此模板的输出、直播节目或片尾。', 'error');
    return;
  }
  if (!await confirmAction('删除模板', '删除模板「' + filter.id + '」和全部图层？保存后生效。', '删除模板')) return;
  sceneIndex = -1;
  config.filters.splice(filterIndex, 1);
  filterIndex = Math.max(0, filterIndex - 1);
  changed();
  render();
}

function renderFilters() {
  const running = !$('reload').hidden;
  const enhancementOpen = screen === 'enhancement';
  const heading = element('h1', '', enhancementOpen ? '画质增强' : '滤镜模板');
  const actions = row(button('浏览预设', openPresetCatalog), button('新增模板', addFilter, 'primary'));
  const title = row(heading, actions);
  title.classList.add('page-heading');
  page.append(title);
  const filter = config.filters[filterIndex];
  const source = config.sources[sourceIndex];
  const previewIdentity = source?.id && filter?.id ? source.id + '/' + filter.id : '';
  if (!filter) {
    panel('暂无模板', '从预设创建副本，或添加空白模板。处理结果可分配给一个或多个输出。', button('导入模板', importTemplate));
    return;
  }
  filter.layers ||= [];
  const selector = element('select', 'filter-template-select');
  selector.setAttribute('aria-label', '选择滤镜模板');
  config.filters.forEach((item, i) => selector.add(new Option(item.id, i)));
  selector.selectedIndex = filterIndex;
  selector.onchange = () => {
    sceneIndex = -1;
    filterIndex = selector.selectedIndex;
    render();
    page.querySelector('.filter-template-select').focus({preventScroll: true});
  };
  filterEditor = new AbortController();
  const menu = element('details', 'filter-template-menu');
  const summary = element('summary', '', '模板操作');
  function closeOutside(event) {
    if (menu.open && !menu.contains(event.target)) menu.open = false;
  }
  document.addEventListener('pointerdown', closeOutside, {signal: filterEditor.signal});
  document.addEventListener('focusin', closeOutside, {signal: filterEditor.signal});
  menu.addEventListener('keydown', event => {
    if (!menu.open || event.key !== 'Escape') return;
    event.preventDefault();
    event.stopPropagation();
    menu.open = false;
    summary.focus({preventScroll: true});
  });
  const commands = element('div', 'filter-template-commands');
  for (const [label, run, style] of [
    ['复制模板', () => duplicateFilter(filter)], ['修改 ID', () => renameFilter(filter)],
    ['导入模板', importTemplate], ['导出模板', () => exportTemplate(filter)],
    ['删除模板', () => removeFilter(filter), 'danger']
  ]) {
    commands.append(button(label, () => {
      menu.open = false;
      summary.focus({preventScroll: true});
      run();
    }, style));
  }
  menu.append(summary, commands);
  const tools = row(selector, menu);
  tools.classList.add('filter-template-bar');
  const otherView = button(enhancementOpen ? '编辑图层' : '调整画质', () => {
    navigate(enhancementOpen ? 'filters' : 'enhancement', sourceIndex);
    page.querySelector('.filter-template-bar > button')?.focus({preventScroll: true});
  });
  tools.append(otherView);
  page.append(tools);

  const workspace = element('div', 'filter-workspace');
  let scene = filter.scenes?.[sceneIndex];
  const visual = element('section', 'filter-visual');
  const media = element('div', 'filter-preview-host');
  const controls = row(element('h2', '', '画面预览'));
  controls.classList.add('filter-preview-heading');
  const previewToolbar = element('div', 'filter-preview-toolbar');
  previewToolbar.append(controls);
  visual.append(previewToolbar);
  const previewable = running && source?.id && !source.disabled && !(source.composite && config.filter_max_workers > 0);
  const empty = element('div', 'filter-preview-empty', previewable ? '选择预览方式' : running ? '请选择已启用且可预览的视频源' : '启动网关后可预览处理画面');
  media.append(empty, previewPanel(previewIdentity || ''));
  if (source) {
    const camera = element('select');
    camera.setAttribute('aria-label', '预览与分配的摄像机');
    config.sources.forEach((item, i) => camera.add(new Option(item.id || '新摄像机', i)));
    camera.selectedIndex = sourceIndex;
    camera.onchange = () => {
      sourceIndex = camera.selectedIndex;
      render();
      page.querySelector('.filter-preview-heading select').focus({preventScroll: true});
    };
    controls.append(camera);
    if (previewable) {
      const compare = button('原画对比', () => compareFrames(source.id, previewIdentity));
      const draft = button('预览草稿', () => startPreview(source.id, draftFilterPreview(filter, scene?.layers || []), previewIdentity));
      const live = button('预览已应用效果', () => startPreview(previewIdentity), 'quiet');
      bindPreviewModes({compare, draft, live}, filterEditor.signal);
      const previewActions = row(compare, draft, live);
      previewActions.classList.add('filter-preview-actions');
      if (enhancementOpen && media.requestFullscreen) previewActions.append(button('全屏', () => {
        media.requestFullscreen().catch(() => message('当前浏览器无法进入全屏。', 'error'));
      }, 'quiet'));
      previewToolbar.append(previewActions);
      if (source.virtual_source) visual.append(element('p', 'description',
        '草稿与原画对比从片头独立试播。查看已应用效果会启动正式频道，推进播放进度。'));
    }
  }
  visual.append(media);
  const canvasColumn = element('div', 'filter-canvas-column');
  const controlsColumn = element('div', 'filter-controls-column');
  canvasColumn.append(visual);
  workspace.append(canvasColumn, controlsColumn);
  page.append(workspace);

  const assignmentOptions = element('div', 'filter-assignments');
  const refreshCost = templateCost(visual, source, filter, scene, filterEditor.signal);
  if (enhancementOpen) {
    enhancementOptions(filter, source, running, workspace, filterEditor.signal);
  } else {
    const appearance = filterAppearanceRuntime(source, filter, running, filterEditor.signal, assignmentOptions);
    const scheduleOptions = element('div', 'filter-schedule');
    controlsColumn.append(scheduleOptions);
    scene = renderScenes(filter, scheduleOptions);
    controlsColumn.append(appearance({owner: filter, scope: 'template',
      caption: '控制模板内的可调度效果。隐私遮罩与基础几何仍然生效。',
      video: appearanceVideo([...(filter.layers || []), ...(filter.scenes || []).flatMap(item => item.layers || [])])}));
    renderLayers(filter, scene, running && source?.id, filterEditor.signal, workspace, appearance, refreshCost);
  }
  canvasColumn.append(assignmentOptions);
  if (running) renderOverlay(filter, filterEditor.signal, assignmentOptions);
  const mute = toggle('静音', filter.mute, value => { filter.mute = value; });
  const encoding = panel('H.264 编码', '图层处理后再缩放。宽高都填 0 保留尺寸，单边填 0 等比缩放。', mute, controlsColumn);
  const backend = field(filter, 'encoder', '编码器', {choices: {'': '默认 · libx264', libx264: 'CPU · libx264',
    h264_nvenc: 'NVIDIA · NVENC', h264_vaapi: 'Linux · VAAPI', h264_v4l2m2m: 'Linux · V4L2 M2M',
    h264_videotoolbox: 'macOS · VideoToolbox', h264_qsv: 'Intel · QSV', h264_rkmpp: 'Rockchip · MPP'}});
  const qp = numberField(filter, 'vaapi_qp', '恒定量化参数 QP', 0, 51, '1 至 51，启用时码率须填 0，输出码率随画面变化。');
  qp.hidden = filter.encoder !== 'h264_vaapi';
  backend.onchange = () => {
    qp.hidden = filter.encoder !== 'h264_vaapi';
    if (qp.hidden) {
      delete filter.vaapi_qp;
      qp.querySelector('input').value = 0;
    }
  };
  encoding.append(backend, qp,
    numberField(filter, 'bitrate_kbps', '码率（kbit/s）', 0, 200000, '32 至 200000，填 0 使用 2500'),
    numberField(filter, 'width', '输出宽度（像素）', 0, 8192, '填 0 或 16 至 8192 的偶数', 2),
    numberField(filter, 'height', '输出高度（像素）', 0, 8192, '填 0 或 16 至 8192 的偶数', 2),
    numberField(filter, 'fps', '帧率上限（fps）', 0, 120, '填 0 跟随输入'),
    numberField(filter, 'gop', '关键帧间隔（帧）', 0, 1200, '填 0 约为 2 秒'),
    numberField(filter, 'placeholder_seconds', '断流占位等待（秒）', 0, 3600, '填 0 关闭。超过等待时间后发送低帧率黑屏，输入恢复后等待可解码的关键帧。')
  );
  if (source) {
    const grid = panel('分配输出 · ' + (source.id || '新摄像机'), outputCount(source) ?
      '同一视频源的多个输出可共用模板。' : '此视频源还未配置输出。', filterAssignmentTools(filter, filterEditor.signal), assignmentOptions);
    source.targets.forEach((target, i) => grid.append(filterField(target, 'GB28181 · ' + (target.id || i + 1))));
    source.rtsp_outputs.forEach((output, i) => {
      const name = Object.hasOwn(output, 'path') ? output.path || '新拉流路径' : publishedOutputName(output, '主动发布');
      grid.append(filterField(output, 'RTSP ' + (i + 1) + ' · ' + name));
    });
    source.srt_outputs.forEach((output, i) => {
      grid.append(filterField(output, publishedOutputName(output, 'SRT ' + (i + 1))));
    });
    source.whip_outputs.forEach((output, i) => {
      grid.append(filterField(output, publishedOutputName(output, 'WHIP ' + (i + 1))));
    });
  }
  if (running && !enhancementOpen) page.append(button('保存并应用全部配置', () => action('save', true), 'primary apply-all'));
}

function draftFilterPreview(filter, extraLayers = []) {
  const draft = structuredClone(filter);
  draft.layers = [...(draft.layers || []), ...structuredClone(extraLayers)];
  delete draft.appearance;
  for (const layer of draft.layers) delete layer.appearance;
  draft.scenes = [];
  draft.director_scenes = [];
  return draft;
}

function allLayers(filter) {
  return (filter.layers || []).concat((filter.scenes || []).flatMap(scene => scene.layers || []),
    (filter.director_scenes || []).flatMap(scene => scene.layers || []));
}

function renderScenes(filter, parent) {
  const scenes = filter.scenes || [];
  if (!scenes[sceneIndex]) sceneIndex = -1;
  const select = element('select');
  select.setAttribute('aria-label', '图层生效时段');
  select.add(new Option('常驻图层', -1));
  scenes.forEach((scene, i) => {
    const time = scene.schedule;
    select.add(new Option('场景 ' + (i + 1) + ' · ' + time.start + ' – ' + time.end, i));
  });
  select.value = sceneIndex;
  select.onchange = () => {
    selectedLayer = 0;
    sceneIndex = Number(select.value);
    render();
  };
  const add = button('新增定时场景', () => {
    filter.scenes = scenes;
    sceneIndex = scenes.push({schedule: newSchedule(), layers: []}) - 1;
    changed();
    render();
  });
  add.disabled = allLayers(filter).length >= 32;
  const actions = row(select, add);
  actions.classList.add('scene-tools');
  const current = scenes[sceneIndex];
  if (current) {
    actions.append(button('移除场景', async () => {
      if (!await confirmAction('移除时段', '移除这个时段及其图层？', '移除时段')) return;
      scenes.splice(sceneIndex, 1);
      sceneIndex = -1;
      changed();
      render();
    }, 'quiet danger'));
  }
  const grid = panel('图层生效时段', '常驻图层先处理，生效场景按顺序叠加。', actions, parent);
  if (current) scheduleFields(grid, current.schedule);
  return current;
}

function renderOverlay(filter, signal, parent) {
  const bindings = new Map();
  for (const template of config.filters) {
    for (const layer of allLayers(template)) {
      if (!layer.disabled && layer.file && layer.data?.variable) bindings.set(layer.file.toLowerCase(), layer.data.variable);
    }
  }
  const filenames = new Set(allLayers(filter).filter(layer => layer.type === 'text' && !layer.disabled && layer.file).map(layer => layer.file));
  if (!filenames.size) return;
  const select = element('select');
  select.setAttribute('aria-label', '更新动态文字文件');
  for (const file of filenames) select.add(new Option(file, file));
  const content = element('textarea', 'wide');
  content.setAttribute('aria-label', '新动态文字');
  content.placeholder = '输入新文字，最多 1024 字节';
  const feedback = element('small', 'wide');
  feedback.setAttribute('role', 'status');
  const open = button('查看绑定变量', () => openVariable(bindings.get(select.value.toLowerCase())));
  function syncWriter() {
    const binding = bindings.get(select.value.toLowerCase());
    open.hidden = !variablesEnabled || !variableBindingAvailable(binding || '');
    send.hidden = content.hidden = Boolean(binding);
    feedback.textContent = binding ? '由变量 ' + binding + ' 更新，到期后文字自动隐藏。' : '';
  }
  select.onchange = () => {
    syncWriter();
    content.placeholder = select.value.toLowerCase().endsWith('.json') ? '输入 JSON 对象，最多 1024 字节' : '输入新文字，最多 1024 字节';
    content.value = '';
  };
  const send = button('更新文字', async () => {
    if (new TextEncoder().encode(content.value).length > 1024) {
      feedback.textContent = '文字超过 1024 字节。';
      return;
    }
    if (!content.value && !await confirmAction('清空文字', '清空当前文件的文字内容？', '清空')) return;
    select.disabled = send.disabled = true;
    try {
      if (select.value.toLowerCase().endsWith('.json')) {
        const data = JSON.parse(content.value);
        await request('overlay/data', signal, {filter_id: filter.id, filename: select.value, data});
      } else {
        await request('overlay', signal, {filter_id: filter.id, filename: select.value, text: content.value});
      }
      feedback.textContent = '已更新 ' + select.value;
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.textContent = error instanceof SyntaxError ? '请输入有效的 JSON 对象。' : error.message;
    } finally {
      select.disabled = send.disabled = false;
    }
  });
  select.onchange();
  panel('更新动态文字', '引用同一文字素材的输出会同步更新。', undefined, parent).append(select, send, open, content, feedback);
}

function newLayer(type) {
  const layer = {type};
  if (regions.includes(type)) Object.assign(layer, {width: 160, height: 96});
  if (type === 'resize') Object.assign(layer, {width: 1280, height: 720});
  if (type === 'video') layer.full_frame = true;
  if (type === 'rotate') layer.angle = 90;
  if (type === 'widget') Object.assign(layer, {width: 240, height: 120, widget: {kind: 'table', variable: '', title: '数据组件'}});
  return layer;
}

// Limit horizontal scrolling to the strip. scrollIntoView here would also move
// the page and the independently scrolling director workspace.
function revealLayerCard(list, index) {
  const card = list.children[index];
  if (!card) return;
  const strip = list.getBoundingClientRect();
  const item = card.getBoundingClientRect();
  if (item.left < strip.left - 1 || item.right > strip.right + 1) {
    list.scrollBy({left: item.left - strip.left, behavior: 'instant'});
  }
}

function focusLayerControl(control) {
  control.focus({preventScroll: true});
  // Leave room below for the field label, keyboard and asynchronously loaded image.
  const block = control.getBoundingClientRect().bottom > innerHeight - 48 ? 'center' : 'nearest';
  control.scrollIntoView({block, inline: 'nearest', behavior: 'instant'});
  const overlap = toolbar.getBoundingClientRect().bottom + 8 - control.getBoundingClientRect().top;
  if (overlap > 0) window.scrollBy({top: -overlap, behavior: 'instant'});
}

function focusAddedLayer(inspector, layer, list, index) {
  const fields = inspector.querySelector('.editor-properties, .director-property-fields');
  // Video inserts put the schedule above the file picker. Read the picker
  // heading on arrival, while images keep the library button as the action.
  const picker = layer.type === 'image' && inspector.querySelector('.director-asset-picker button:enabled');
  const videoTitle = layer.type === 'video' && inspector.querySelector('.director-asset-picker h4');
  if (videoTitle) videoTitle.tabIndex = -1;
  const content = fields.querySelector('label:not([hidden]) [data-field="text"]');
  const position = fields.querySelector('[data-field="x"], [data-field="x_percent"]');
  focusLayerControl(picker || videoTitle || content || position || fields.querySelector('input, select, textarea') || list.children[index].querySelector('button'));
}

function focusMovedLayer(list, index, inspector, action) {
  const control = action && inspector.querySelector('[data-layer-move="' + action + '"]:enabled');
  // At either boundary focus the card instead of reversing the next Enter press.
  focusLayerControl(control || list.children[index].querySelector('button'));
}

function selectLayerIndices(current, anchor, index, event, multiple) {
  if (event.shiftKey) {
    if (event.type === 'keydown' && current.length > 1) {
      // Keep the opposite end anchored when extending or shrinking a range.
      anchor = anchor === current[0] ? current.at(-1) : current[0];
    }
    const start = Math.min(anchor, index);
    return Array.from({length: Math.abs(index - anchor) + 1}, (_, offset) => start + offset);
  }
  if (event.type === 'keydown') return [index];
  if (!event.ctrlKey && !event.metaKey && !multiple) return [index];
  if (!current.includes(index)) return [...current, index].sort((a, b) => a - b);
  return current.length > 1 ? current.filter(item => item !== index) : [index];
}

function navigateLayerStrip(list, select) {
  list.addEventListener('keydown', event => {
    if (!event.target.matches('button:not(.object-more)') || event.ctrlKey || event.metaKey || event.altKey) return;
    const index = Array.from(list.children).indexOf(event.target.parentElement);
    const last = list.children.length - 1;
    const next = {Home: 0, End: last, ArrowLeft: Math.max(0, index - 1), ArrowRight: Math.min(last, index + 1)}[event.key];
    if (!Number.isInteger(next)) return;
    event.preventDefault();
    select(next, event);
  });
}

function restoreLayerFocus(previous, list) {
  if (!previous.isConnected || previous.disabled || previous.closest('[hidden], [inert]')) {
    const current = list.querySelector('[aria-current="true"]');
    if (current) focusLayerControl(current);
  } else if (previous.matches('canvas')) {
    previous.focus({preventScroll: true});
  }
}

function renderLayers(filter, scene, source, signal, workspace, appearance, refreshCost) {
  const layers = scene ? (scene.layers ||= []) : filter.layers;
  let selected = Math.max(0, Math.min(selectedLayer, layers.length - 1));
  let selection = [selected];
  if (!editStacks.has(layers)) editStacks.set(layers, {past: [], future: [], locks: [], groups: []});
  const session = editStacks.get(layers);
  function snapshot() {
    return structuredClone({layers, selected, selection, locks: session.locks, groups: session.groups});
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
    if (allLayers(filter).length - layers.length + saved.layers.length > 32) {
      return message('恢复后将超过 32 层，请先减少其他场景的图层。', 'error');
    }
    const active = document.activeElement;
    from.pop();
    to.push(snapshot());
    layers.splice(0, layers.length, ...saved.layers);
    selected = saved.selected;
    selection = saved.selection;
    session.locks = saved.locks;
    session.groups = saved.groups;
    changed();
    refresh();
    restoreLayerFocus(active, list);
  }
  const undo = button('撤销', () => restore(session.past, session.future));
  const redo = button('重做', () => restore(session.future, session.past));
  const copy = button('复制', () => {
    layerClipboard = structuredClone(layers[selected]);
    paste.disabled = allLayers(filter).length >= 32;
  });
  const paste = button('粘贴', () => {
    remember();
    selected = layers.push(copyAppearanceRules(filter, structuredClone(layerClipboard))) - 1;
    selection = [selected];
    changed();
    refresh();
    focusAddedLayer(editor, layers[selected], list, selected);
  });
  const picker = element('select');
  picker.setAttribute('aria-label', '新图层类型');
  for (const [type, label] of Object.entries(layerTypes)) picker.add(new Option(label, type));
  const add = button('添加图层', () => {
    remember();
    selected = layers.push(newLayer(picker.value)) - 1;
    selection = [selected];
    changed();
    refresh();
    focusAddedLayer(editor, layers[selected], list, selected);
  });
  const tools = row(picker, add);
  tools.classList.add('layer-tools');
  const dock = element('section', 'filter-layer-dock');
  dock.append(row(element('h2', '', scene ? '场景图层' : '常驻图层'), tools));
  const list = element('div', 'layer-list');
  list.setAttribute('role', 'list');
  list.setAttribute('aria-label', scene ? '场景图层顺序' : '常驻图层顺序');
  const inspector = element('section', 'filter-inspector');
  const editor = element('div', 'layer-editor filter-layer-editor');
  const jump = element('select', 'layer-jump');
  jump.setAttribute('aria-label', '定位图层');
  jump.onchange = () => {
    selected = jump.selectedIndex;
    selection = [selected];
    refresh();
  };
  inspector.append(row(element('h2', '', '图层属性'), jump), editor);
  const multiple = button('多选', () => {
    multiple.setAttribute('aria-pressed', String(multiple.getAttribute('aria-pressed') !== 'true'));
  }, 'quiet');
  multiple.setAttribute('aria-pressed', 'false');
  multiple.setAttribute('aria-label', '多选图层');
  multiple.title = '逐个点选图层，也可用 Shift 连选或 Ctrl / ⌘ 多选';
  const sameGroup = button('选择同组', () => {
    selection = layers.flatMap((_, i) => session.groups[i] === session.groups[selected] ? [i] : []);
    refresh();
  }, 'quiet');
  function chooseLayer(index, event) {
    selection = event ? selectLayerIndices(selection, selected, index, event, multiple.getAttribute('aria-pressed') === 'true') : [index];
    selected = selection.includes(index) ? index : selection.at(-1);
    refresh();
    list.querySelector('[aria-current="true"]')?.focus({preventScroll: true});
  }
  navigateLayerStrip(list, chooseLayer);
  const bar = row(undo, redo, copy, paste, multiple, sameGroup);
  bar.classList.add('layer-bar');
  dock.append(list, bar);
  workspace.querySelector('.filter-canvas-column').append(dock);
  workspace.querySelector('.filter-controls-column').prepend(inspector);
  const positioning = element('details', 'filter-positioning');
  const positionHost = element('div');
  positioning.append(element('summary', '', '图层定位'), positionHost);
  workspace.querySelector('.filter-visual').append(positioning);
  const allowOriginal = () => !hasPrivacyMask(filter) && !protectedTemplates.has(filter.id);
  const stage = positionStage(layers, source, signal, scene ? filter.layers : [], remember, {
    allowOriginal, selection: () => selection, locked: index => session.locks[index]
  });
  dock.append(stage.alignment);
  workspace.addEventListener('keydown', event => {
    if (event.defaultPrevented || event.target.closest('input, textarea, select, [contenteditable]')) return;
    if (event.key === 'Escape' && (selection.length > 1 || multiple.getAttribute('aria-pressed') === 'true')) {
      event.preventDefault();
      multiple.setAttribute('aria-pressed', 'false');
      chooseLayer(selected);
    }
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === 'z') {
      event.preventDefault();
      (event.shiftKey ? redo : undo).click();
    }
  }, {signal});

  function reorder(from, dest, action) {
    if (from < 0 || dest < 0 || from >= layers.length || dest >= layers.length || from === dest || session.locks[from] || session.locks[dest]) return;
    remember();
    for (const items of [layers, session.locks, session.groups]) {
      if (items !== layers) items.length = layers.length;
      const [item] = items.splice(from, 1);
      items.splice(dest, 0, item);
    }
    selected = dest;
    selection = [selected];
    changed();
    refresh();
    focusMovedLayer(list, dest, editor, action);
  }
  async function removeLayer(index) {
    if (session.locks[index] || !await confirmAction('删除图层', '删除第 ' + (index + 1) + ' 个图层？保存后生效。', '删除图层')) return;
    remember();
    for (const items of [layers, session.locks, session.groups]) items.splice(index, 1);
    selected = Math.max(0, Math.min(index, layers.length - 1));
    selection = [selected];
    changed();
    refresh();
  }
  function refresh() {
    directorAssetPickerStop?.();
    refreshCost();
    selectedLayer = selected;
    multiple.hidden = layers.length < 2;
    sameGroup.hidden = !session.groups[selected] || session.groups.filter(name => name === session.groups[selected]).length < 2;
    undo.disabled = !session.past.length;
    redo.disabled = !session.future.length;
    copy.disabled = !layers[selected];
    add.disabled = allLayers(filter).length >= 32;
    paste.disabled = add.disabled || !layerClipboard;
    page.querySelector('.scene-tools button').disabled = add.disabled;
    const items = document.createDocumentFragment();
    editor.replaceChildren();
    jump.replaceChildren();
    jump.hidden = !layers.length;
    layers.forEach((layer, i) => {
      const name = layerTypes[layer.type] || layer.type;
      const group = session.groups[i];
      const label = (group ? group + ' · ' : '') + name;
      const state = (layer.disabled ? ' · 已停用' : '') + (session.locks[i] ? ' · 已锁定' : '');
      jump.add(new Option((i + 1) + ' · ' + label + state, i, false, i === selected));
      const choose = button(label, event => chooseLayer(i, event));
      choose.setAttribute('aria-label', '第 ' + (i + 1) + ' 层 ' + label + state);
      choose.setAttribute('aria-pressed', String(selection.includes(i)));
      if (i === selected) choose.setAttribute('aria-current', 'true');
      const enabled = toggle('', !layer.disabled, value => {
        remember();
        layer.disabled = !value;
        refresh();
        list.children[i].querySelector('input').focus({preventScroll: true});
      });
      enabled.querySelector('input').disabled = Boolean(session.locks[i]);
      enabled.querySelector('input').setAttribute('aria-label', '启用第 ' + (i + 1) + ' 层' + name);
      choose.classList.toggle('inactive', Boolean(layer.disabled));
      const item = row(choose, enabled);
      item.setAttribute('role', 'listitem');
      item.append(objectMenu(item, '滤镜图层 ' + (i + 1), () => {
        const locked = session.locks[i];
        return [
          {label: '编辑属性', run: () => chooseLayer(i)},
          {label: '复制图层', run: () => { layerClipboard = structuredClone(layer); paste.disabled = add.disabled; }},
          {label: '粘贴图层', run: () => paste.click(), disabled: paste.disabled},
          {label: locked ? '解锁' : '锁定', run: () => { session.locks[i] = !locked; refresh(); }},
          {label: layer.disabled ? '显示' : '隐藏', run: () => enabled.querySelector('input').click(), disabled: locked},
          {label: '前移', run: () => reorder(i, i - 1), disabled: locked || !i || session.locks[i - 1]},
          {label: '后移', run: () => reorder(i, i + 1), disabled: locked || i === layers.length - 1 || session.locks[i + 1]},
          {label: '删除图层', run: () => removeLayer(i), disabled: locked, danger: true}
        ];
      }));
      if (!session.locks[i] && layers.length > 1) {
        choose.draggable = true;
        choose.title = '拖动调整图层顺序，也可使用键盘排序按钮。';
        choose.addEventListener('dragstart', event => {
          event.dataTransfer.effectAllowed = 'move';
          event.dataTransfer.setData('text/plain', String(i));
        });
        item.addEventListener('dragover', event => event.preventDefault());
        item.addEventListener('drop', event => {
          event.preventDefault();
          const from = Number(event.dataTransfer.getData('text/plain'));
          if (Number.isInteger(from)) reorder(from, i);
        });
      }
      items.append(item);
    });
    list.replaceChildren(items);
    const layer = layers[selected];
    stage.alignment.hidden = selection.length < 2;
    positioning.hidden = !layer || selection.length < 2 && (!positioned.includes(layer.type) || layer.full_frame);
    if (!layer) {
      list.append(element('p', 'description', '暂无图层'));
      editor.append(element('p', 'description', '添加或选择一个图层后可编辑属性。'));
      return;
    }
    const up = button('上移', () => reorder(selected, selected - 1, 'up'));
    const down = button('下移', () => reorder(selected, selected + 1, 'down'));
    up.dataset.layerMove = 'up';
    down.dataset.layerMove = 'down';
    const locked = Boolean(session.locks[selected]);
    up.disabled = locked || selected === 0 || Boolean(session.locks[selected - 1]);
    down.disabled = locked || selected === layers.length - 1 || Boolean(session.locks[selected + 1]);
    const guard = button(locked ? '解锁' : '锁定', () => {
      session.locks[selected] = !locked;
      refresh();
    });
    guard.title = '锁定本次编辑中的位置和属性';
    const group = button('分组', async () => {
      const value = await requestText('图层分组', '留空取消分组。分组仅在本次编辑中有效。', '分组名称', session.groups[selected] || '',
        text => text.trim().length > 16 ? '分组名称不能超过 16 个字符。' : '');
      if (value === null) return;
      session.groups[selected] = value.trim();
      refresh();
    });
    const remove = button('删除', () => removeLayer(selected), 'quiet danger');
    remove.disabled = locked;
    editor.append(row(element('h3', '', layerTypes[layer.type] || layer.type), row(group, guard, up, down, remove)));
    const name = session.groups[selected];
    if (name) {
      const members = layers.filter((_, i) => session.groups[i] === name && !session.locks[i]);
      const enable = members.some(item => item.disabled);
      const batch = button((enable ? '显示分组 · ' : '隐藏分组 · ') + name, () => {
        remember();
        for (const item of members) item.disabled = !enable;
        changed();
        refresh();
      }, 'quiet');
      batch.disabled = !members.length;
      editor.append(batch);
    }
    const fields = element('div', 'grid editor-properties');
    fields.inert = locked;
    fields.addEventListener('input', event => {
      if (!event.target.closest('.json-toggle')) remember();
    }, true);
    layerFields(fields, layer, refresh, signal, remember);
    if (!positioning.hidden) {
      if (layer.type === 'mask' || selection.length > 1) positioning.open = true;
      const overlay = stage.select(selected, fields);
      overlay.inert = locked;
      positionHost.replaceChildren(overlay);
    } else {
      positionHost.replaceChildren();
    }
    if (!locked) renderAssetPicker(editor, layer, refresh, signal, remember);
    editor.append(fields);
    if (!locked && appearanceTypes.has(layer.type)) editor.append(appearance({owner: layer, scope: 'filter-layer',
      caption: '控制选中图层的显示时间。', video: layer.type === 'video', remember}));
    // Measure once, after the inspector and the dock have their final widths.
    revealLayerCard(list, selected);
  }
  refresh();
}

function resizeFields(grid, layer) {
  grid.append(numberField(layer, 'width', '画面宽度（像素）', 16, 8192, '偶数', 2),
    numberField(layer, 'height', '画面高度（像素）', 16, 8192, '偶数', 2),
    element('p', 'description wide', '宽高不能超过当前画面。请保持原比例，按新尺寸核对后续遮罩和文字位置。'));
}

function configureWidgetQR(layer) {
  const widget = layer.widget;
  delete widget.title;
  delete layer.color;
  delete layer.font;
  layer.width = Math.max(layer.width || 0, 160);
  layer.height = Math.max(layer.height || 0, 160);
  if (!widget.variable) {
    widget.text ??= '';
    delete widget.variable;
    delete widget.refresh_ms;
  }
}

function layerPlacementFields(grid, layer, refresh, wizard = false) {
  const type = layer.type;
  const qr = type === 'widget' && layer.widget?.kind === 'qr';
  const step = aligned.includes(type) ? 2 : 1;
  function placementToggle(key, label, checked, apply) {
    const control = toggle(label, checked, enabled => {
      const inspector = grid.parentElement;
      const focused = control.contains(document.activeElement);
      apply(enabled);
      refresh();
      if (focused) focusLayerControl(inspector.querySelector('[data-placement="' + key + '"]'));
    });
    control.querySelector('input').dataset.placement = key;
    return control;
  }
  if (type === 'mask' || type === 'image') {
    const maskLabel = wizard ? '全画幅遮罩（整幅输出为黑色）' : '遮挡整帧（黑屏）';
    const label = type === 'mask' ? maskLabel : '全画幅背景（等比 contain）';
    grid.append(placementToggle('full_frame', label, Boolean(layer.full_frame), enabled => {
      if (enabled) {
        layer.full_frame = true;
        for (const key of ['x', 'y', 'width', 'height', 'x_percent', 'y_percent', 'anchor', 'opacity', 'keyframes']) delete layer[key];
      } else {
        delete layer.full_frame;
        if (type === 'mask') Object.assign(layer, {width: 160, height: 96});
      }
    }));
    if (layer.full_frame && type === 'image') grid.append(element('p', 'description wide', '图片按原比例居中填入当前画面，空余区域为黑色。背景替换摄像机像素，之后的隐私遮罩仍按图层顺序处理。'));
    if (layer.full_frame && type === 'mask' && !wizard) grid.append(element('p', 'description wide', '整帧黑遮罩会隐藏全部摄像机画面。分辨率变化时仍覆盖有效画面。此模板只保护被明确分配的处理输出，原画直通不应用遮罩。'));
  }
  if (layer.full_frame || !positioned.includes(type)) return;
  const relative = layer.x_percent != null || layer.y_percent != null;
  const anchor = field(layer, 'anchor', '锚点', {choices: {'': '默认 · 左上', 'top-left': '左上', top: '顶部居中', 'top-right': '右上', left: '左中', center: '中心', right: '右中', 'bottom-left': '左下', bottom: '底部居中', 'bottom-right': '右下'}});
  const units = placementToggle('relative', '百分比定位', relative, value => {
    for (const axis of ['x', 'y']) {
      const dimension = Number(grid.dataset[axis]) || (axis === 'x' ? 1920 : 1080);
      const key = axis + '_percent';
      if (value) {
        layer[key] = Math.min(100, Math.round(10000 * (layer[axis] || 0) / dimension) / 100);
        layer[axis] = 0;
      } else {
        if (layer[key] != null) layer[axis] = Math.round(layer[key] * dimension / 100 / step) * step;
        delete layer[key];
      }
    }
  });
  grid.append(anchor, units);
  for (const [axis, title] of [['x', '水平位置 X'], ['y', '垂直位置 Y']]) {
    const name = axis + '_percent';
    grid.append(layer[name] != null ? numberField(layer, name, title + ' (%)', 0, 100, '', 'any') :
      numberField(layer, axis, title, 0, 8192, '', step));
  }
  if (placedPanels.includes(type)) {
    const min = type === 'image' ? 0 : 2;
    const hint = type === 'image' ? '填 0 自动计算' : '';
    const panel = type === 'widget';
    grid.append(numberField(layer, 'width', '宽度（像素）', qr ? 160 : panel ? 96 : min, panel ? 640 : 8192, hint, step),
      numberField(layer, 'height', '高度（像素）', qr ? 160 : panel ? 64 : min, panel ? 360 : 8192, hint, step));
  }
}

function layerFields(grid, layer, refresh, signal, remember) {
  const type = layer.type;
  const qr = type === 'widget' && layer.widget?.kind === 'qr';
  layerPlacementFields(grid, layer, refresh);
  if (type === 'video') {
    grid.append(element('p', 'description wide', '在素材库导入、检查并选择视频。播放结束后恢复摄像机画面。'));
    if (screen !== 'director') grid.append(field(layer, 'audio', '插播音频', {wide: true,
      choices: {'': '沿用模板', ...sceneAudioChoices}, hint: '模板静音优先。素材音轨与混音需要视频文件包含音频。'}));
    grid.append(element('p', 'description wide', '全屏播放需要解码素材并重新编码。请将隐私遮罩置于视频之后。'));
  }
  if (type === 'text') {
    const json = Boolean(layer.data);
    const jsonToggle = toggle('按 JSON 字段显示', json, async (enabled) => {
      if (enabled && (layer.text || layer.file) && !await confirmAction('改用 JSON 数据', '切换到 JSON 会清空此层的文字和文件名，继续？', '切换')) return false;
      remember();
      if (enabled) {
        layer.data = {field: 'sensor.temperature'};
        layer.file = 'sensor.json';
        layer.text = '';
      } else {
        delete layer.data;
        layer.file = '';
      }
      refresh();
    });
    jsonToggle.classList.add('wide', 'json-toggle');
    grid.append(jsonToggle);
    if (json) {
      const settings = layer.data;
      const threshold = {min: -1e15, max: 1e15, step: 'any', optional: true, placeholder: '不限'};
      const path = field(settings, 'field', '字段路径', {placeholder: 'sensor.temperature'});
      const input = path.querySelector('input');
      const open = button('查看绑定变量', () => openVariable(settings.variable), 'quiet wide');
      const binding = field(settings, 'variable', '变量绑定', {wide: true, placeholder: '可选，例如 business:temperature',
        hint: '支持 web、camera、business 和已声明的自定义命名空间。绑定后自动读取 value。'});
      let previousPath = settings.variable ? '' : settings.field;
      function syncBinding() {
        const bound = Boolean(settings.variable);
        if (bound && !input.readOnly) previousPath = settings.field;
        if (bound) settings.field = input.value = 'value';
        else if (input.readOnly && previousPath) settings.field = input.value = previousPath;
        input.readOnly = bound;
        open.hidden = !variablesEnabled || !variableBindingAvailable(settings.variable);
      }
      binding.addEventListener('input', syncBinding);
      syncBinding();
      grid.append(field(layer, 'file', 'JSON 文件', {placeholder: 'sensor.json'}), path, binding, open,
        field(settings, 'prefix', '前缀'), field(settings, 'suffix', '后缀'),
        field(settings, 'min', '下限（含）', threshold), field(settings, 'max', '上限（不含）', threshold));
    } else {
      grid.append(field(layer, 'text', '文字内容', {wide: true, multiline: true, hint: '最多 1024 字节。与动态文本文件二选一。文件节目可用 {{program.KEY}} 引用该节目的变量。'}),
        field(layer, 'file', '动态文本文件', {wide: true, placeholder: 'status.txt', hint: '填写 STREAMBRIDGE_ASSETS 目录内的 .txt 文件名。'}));
    }
  } else if (type === 'image') {
    grid.append(field(layer, 'file', '图片文件', {wide: true, placeholder: 'logo.png', hint: '填写 STREAMBRIDGE_ASSETS 目录内的 PNG 或 JPEG 文件名。'}));
  } else if (type === 'widget') {
    const widget = layer.widget ||= {kind: 'table', variable: ''};
    const kind = field(widget, 'kind', '图表类型', {choices: widgetKinds});
    const numeric = ['line', 'gauge', 'progress'].includes(widget.kind);
    kind.querySelector('select').onchange = () => {
      if (!['line', 'gauge', 'progress'].includes(widget.kind)) {
        delete widget.min;
        delete widget.max;
        delete widget.unit;
      }
      if (widget.kind === 'qr') configureWidgetQR(layer);
      else delete widget.text;
      refresh();
    };
    grid.append(kind);
    if (qr) {
      const source = {qr_source: Object.hasOwn(widget, 'variable') && !Object.hasOwn(widget, 'text') ? 'variable' : 'fixed'};
      const mode = field(source, 'qr_source', '二维码来源', {choices: {fixed: '固定内容', variable: '字符串变量'}, notify: () => {}});
      mode.querySelector('select').onchange = () => {
        remember();
        if (source.qr_source === 'variable') {
          widget.variable = '';
          delete widget.text;
        } else {
          widget.text = '';
          delete widget.variable;
          delete widget.refresh_ms;
        }
        changed();
        refresh();
      };
      grid.append(mode);
      if (source.qr_source === 'fixed') {
        const text = field(widget, 'text', '二维码内容', {wide: true, required: true, placeholder: '例如：北门值守',
          hint: '最多 96 UTF-8 字节。内容可随视频被扫描或录像。'});
        const input = text.querySelector('input');
        input.maxLength = 96;
        const validate = () => input.setCustomValidity(new TextEncoder().encode(input.value).length > 96 ? '二维码内容不能超过 96 UTF-8 字节。' : '');
        input.addEventListener('input', validate);
        validate();
        grid.append(text);
      }
      grid.append(element('p', 'description wide', '黑白与白边由组件生成。请用已应用预览核对最终画面尺寸、遮挡、透明度和扫码结果。'));
    } else {
      grid.append(field(widget, 'title', '画面标题'));
    }
    if (!qr || !Object.hasOwn(widget, 'text')) {
      const variable = field(widget, 'variable', '数据变量', {wide: true, required: true, placeholder: qr ? 'business:public_code' : 'business:room_status',
        hint: '支持 web、camera、business 和已声明的自定义命名空间。变量需要允许烧录进对外视频。'});
      const inspect = button('在变量中心查看', () => openVariable(widget.variable), 'quiet');
      const updateInspect = () => {inspect.disabled = !variablesEnabled || !variableBindingAvailable(widget.variable);};
      variable.querySelector('input').addEventListener('input', updateInspect);
      updateInspect();
      const example = qr ? '字符串，例如 "北门值守"（最多 96 UTF-8 字节）' : (widgetExample[widget.kind] || '');
      grid.append(variable, inspect, field(widget, 'refresh_ms', '读取间隔（毫秒）', {min: 500, max: 10000, optional: true, placeholder: '1000'}),
        element('p', 'description wide', '输入格式 ' + example + '。过期或类型不符时显示空值。'));
    }
    if (numeric) {
      grid.append(field(widget, 'min', '刻度下限', {min: -1e12, max: 1e12, step: 'any', optional: true, placeholder: '0'}),
        field(widget, 'max', '刻度上限', {min: -1e12, max: 1e12, step: 'any', optional: true, placeholder: '100'}), field(widget, 'unit', '单位'));
    }
  } else if (type === 'resize') {
    resizeFields(grid, layer);
  } else if (type === 'rotate') {
    grid.append(field(layer, 'angle', '顺时针角度', {wide: true, choices: {90: '90°', 180: '180°', 270: '270°'}, integer: true}));
  } else if (type === 'eq') {
    for (const [key, label] of Object.entries({brightness: '亮度', contrast: '对比度', saturation: '饱和度'})) {
      grid.append(numberField(layer, key, label, -1, 1, '−1 到 1，填 0 保留原值', 'any'));
    }
  } else {
    const effect = {
      hflip: '左右翻转整个画面。若要让文字保持可读，请把文字层放在镜像之后。',
      vflip: '上下翻转整个画面。若要让文字保持正向，请把文字层放在镜像之后。',
      sharpen: '增强边缘细节。低照度画面可能同时放大噪点，可在锐化前添加降噪。',
      denoise: '结合相邻像素和前后帧抑制噪点。快速运动时请检查细节和拖影。',
      dehaze: '增强局部细节，增加 12% 对比度和 5% 饱和度。可用原画对比检查亮部细节。'
    }[type];
    if (effect) grid.append(element('p', 'description wide', effect));
  }
  if (type === 'text' || type === 'clock' || type === 'widget' && !qr) {
    grid.append(field(layer, 'font', '素材字体文件', {wide: true, placeholder: '可选，使用默认字体', hint: '素材目录下的 .ttf、.ttc 或 .otf 字体。'}));
  }
  if (!layer.full_frame && ['text', 'clock', 'image', 'box', 'widget'].includes(type)) {
    grid.append(field(layer, 'opacity', '不透明度', {min: 0, max: 1, step: 'any', initial: 1, hint: '0 全透明，1 不透明'}));
  }
  const size = {text: ['字号', 256, 24], clock: ['字号', 256, 24], box: ['线宽', 64, 3],
    mosaic: ['方格边长', 128, 16], blur: ['模糊半径', 64, 8]}[type];
  if (size) grid.append(numberField(layer, 'size', size[0] + '（像素）', 0, size[1], '填 0 使用 ' + size[2]));
  const color = {text: '#ffffff', clock: '#ffffff', box: '#ff0000', mask: '#000000', widget: '#52ddb5'}[type];
  if (color && !qr) {
    const picker = field(layer, 'color', '颜色');
    const input = picker.querySelector('input');
    input.type = 'color';
    input.value = layer.color || color;
    grid.append(picker);
  }
}

// Layers use pixels before the final encoder scale. Only geometry preceding
// the selected layer affects its coordinate system.
function layerGeometry(layers, selected, width, height) {
  let transform = new DOMMatrix();
  for (let i = 0; i < selected; i++) {
    const layer = layers[i];
    if (layer.disabled) continue;
    const next = new DOMMatrix();
    if (layer.type === 'crop') {
      if (!(layer.width > 0 && layer.height > 0)) continue;
      const {x, y} = layerOrigin(layer, width, height, layer.width, layer.height);
      next.translateSelf(-x, -y);
      width = layer.width;
      height = layer.height;
    } else if (layer.type === 'resize') {
      if (!(layer.width > 0 && layer.height > 0)) continue;
      next.scaleSelf(layer.width / width, layer.height / height);
      width = layer.width;
      height = layer.height;
    } else if (layer.type === 'rotate') {
      if (layer.angle === 90) next.translateSelf(height, 0);
      if (layer.angle === 180) next.translateSelf(width, height);
      if (layer.angle === 270) next.translateSelf(0, width);
      next.rotateSelf(layer.angle);
      if (layer.angle !== 180) [width, height] = [height, width];
    } else if (layer.type === 'hflip') {
      next.translateSelf(width, 0).scaleSelf(-1, 1);
    } else if (layer.type === 'vflip') {
      next.translateSelf(0, height).scaleSelf(1, -1);
    }
    transform = next.multiply(transform);
  }
  return {width, height, transform};
}

// Match the encoder's rounding and chroma alignment for every crop, even
// when the selected layer follows a percentage-based anchored crop.
function layerOrigin(layer, width, height, w, h, align = true) {
  const anchor = layer.anchor || 'top-left';
  const ax = anchor.includes('left') ? 0 : anchor.includes('right') ? 1 : 0.5;
  const ay = anchor.includes('top') ? 0 : anchor.includes('bottom') ? 1 : 0.5;
  const px = layer.x_percent == null ? layer.x || 0 : Math.round(width * layer.x_percent / 100);
  const py = layer.y_percent == null ? layer.y || 0 : Math.round(height * layer.y_percent / 100);
  const step = align && aligned.includes(layer.type) ? 2 : 1;
  return {ax, ay, w, h, x: Math.floor((px - Math.floor(w * ax)) / step) * step,
    y: Math.floor((py - Math.floor(h * ay)) / step) * step};
}

// Prepare the whole move before touching a draft. Keyframe coordinates are
// normalized anchors. Missing components still inherit from the previous frame.
function layerShift(layer, box, geometry, dx, dy) {
  const patch = {};
  const step = aligned.includes(layer.type) ? 2 : 1;
  for (const [axis, delta, total, length] of [['x', dx, geometry.width, box.w], ['y', dy, geometry.height, box.h]]) {
    const shift = Math.round(delta / step) * step;
    if (!shift) continue;
    const origin = box[axis] + shift;
    if (origin < 0 || origin + length > total) return null;
    const point = origin + Math.floor(length * box['a' + axis]);
    const percent = axis + '_percent';
    if (layer[percent] != null) patch[percent] = Number((100 * point / total).toFixed(4));
    else {
      const pixel = Math.ceil(point / step) * step;
      if (pixel > 8192 || pixel > total) return null;
      patch[axis] = pixel;
    }
    if (!layer.keyframes) continue;
    patch.keyframes ||= structuredClone(layer.keyframes);
    for (const frame of patch.keyframes.frames) {
      if (frame[axis] == null) continue;
      const value = frame[axis] + shift / total;
      if (value < -1e-12 || value > 1 + 1e-12) return null;
      frame[axis] = Math.min(1, Math.max(0, value));
    }
  }
  return patch;
}

function positionStage(layers, source, signal, baseline, remember, options = {}) {
  let selected, geometry, fields, image, grabOffset;
  const stage = element('div', 'stage');
  const canvas = element('canvas');
  const context = canvas.getContext('2d', {alpha: false});
  const dimensions = element('small');
  const help = element('p', 'description');
  const tools = row(dimensions);
  stage.append(tools, canvas, help);
  canvas.setAttribute('aria-label', '拖动当前图层，也可在下方输入像素坐标。聚焦后可用方向键微调，按住 Alt 调整区域大小。');
  canvas.setAttribute('aria-describedby', 'layer-stage-help');
  canvas.setAttribute('role', 'group');
  canvas.tabIndex = 0;
  help.id = 'layer-stage-help';

  const alignment = element('section', 'layer-alignment');
  alignment.setAttribute('aria-label', '多层定位');
  alignment.hidden = true;
  const reference = element('select');
  reference.setAttribute('aria-label', '对齐基准');
  reference.add(new Option('所选范围', 'selection'));
  reference.add(new Option('当前图层', 'current'));
  reference.add(new Option('画布', 'canvas'));
  const caption = element('label');
  const count = element('span');
  caption.append(count, reference);
  const directions = element('div', 'layer-directions');
  const note = element('small');
  note.setAttribute('role', 'status');
  alignment.append(row(caption, directions), note);
  for (const [axis, labels] of [['x', ['左对齐', '水平居中', '右对齐']], ['y', ['顶端对齐', '垂直居中', '底端对齐']]]) {
    labels.forEach((label, index) => directions.append(button(label, () => alignTo(axis, index / 2))));
  }
  reference.onchange = () => { updateSelection(); draw(); };
  let selection, guide;

  function updateSelection() {
    guide = selection = undefined;
    const indices = options.selection();
    alignment.hidden = indices.length < 2;
    if (alignment.hidden) return;
    count.textContent = indices.length + ' 层对齐到';
    const acrossTransform = layers.slice(indices[0], indices.at(-1)).some(layer =>
      !layer.disabled && ['crop', 'resize', 'rotate', 'hflip', 'vflip'].includes(layer.type));
    const items = [];
    for (const index of indices) {
      const layer = layers[index];
      if (!positioned.includes(layer.type) || layer.disabled || layer.full_frame || layer.type === 'crop') continue;
      const fixed = options.locked(index) || ['mask', 'blur', 'mosaic'].includes(layer.type);
      items.push({index, layer, box: bounds(layer), fixed});
    }
    const current = items.find(item => item.index === selected);
    reference.options[1].disabled = !current;
    if (!current && reference.value === 'current') reference.value = 'selection';
    const movable = items.filter(item => !item.fixed);
    let problem = '';
    if (acrossTransform) problem = '选区跨越画面变换，请分段选择。';
    else if (items.some(item => !item.box.w || !item.box.h)) problem = '请先填写各图层的宽度和高度。';
    else if (!movable.length) problem = '选区内没有可移动的图层。';
    else if (items.length < 2) problem = '请至少选中两个可定位的图层。';
    reference.disabled = Boolean(problem);
    for (const action of directions.children) action.disabled = Boolean(problem);
    note.classList.remove('danger');
    note.textContent = problem || (movable.length < indices.length ? '可移动 ' + movable.length + ' 层，锁定层与隐私区域固定。' : '');
    selection = {items, current, movable, problem};
  }

  function alignTo(axis, weight) {
    if (!selection || selection.problem || grabOffset) return;
    const size = axis === 'x' ? 'w' : 'h';
    const boxes = reference.value === 'current' ? [selection.current.box] : selection.items.map(item => item.box);
    const start = reference.value === 'canvas' ? 0 : Math.min(...boxes.map(box => box[axis]));
    const end = reference.value === 'canvas' ? geometry[axis === 'x' ? 'width' : 'height'] :
      Math.max(...boxes.map(box => box[axis] + box[size]));
    const target = start + weight * (end - start);
    moveSelection(({box}) => {
      const delta = target - (box[axis] + weight * box[size]);
      return axis === 'x' ? [delta, 0] : [0, delta];
    }, {axis, target});
  }

  function moveSelection(displacement, nextGuide) {
    const changes = [];
    for (const item of selection.movable) {
      const patch = layerShift(item.layer, item.box, geometry, ...displacement(item));
      if (!patch) {
        help.textContent = note.textContent = '图层或关键帧将超出画布，已保留原位置。';
        note.classList.add('danger');
        help.classList.add('danger');
        return;
      }
      if (Object.keys(patch).length) changes.push({layer: item.layer, patch});
    }
    if (changes.length) {
      remember();
      for (const {layer, patch} of changes) {
        Object.assign(layer, patch);
        if (layer !== layers[selected]) continue;
        for (const key of Object.keys(patch)) {
          if (key === 'keyframes') continue;
          const input = fields.querySelector('[data-field="' + key + '"]');
          if (input) input.value = patch[key];
        }
      }
      changed();
    }
    // Only the timeline editor holds references to replaced keyframes.
    // Static moves leave the asset picker and its in-flight upload intact.
    if (options.onMoveEnd && changes.some(({patch}) => patch.keyframes)) refreshLinkedLayers();
    else updateSelection();
    guide = nextGuide;
    draw();
  }

  function shiftSelection(after) {
    const before = selection.current.box;
    moveSelection(({layer}) => {
      const step = aligned.includes(layer.type) ? 2 : 1;
      return ['x', 'y'].map(axis => (Math.floor(after[axis] / step) - Math.floor(before[axis] / step)) * step);
    });
  }

  function clearImage() {
    image?.close();
    image = undefined;
  }
  let capture, captureRequest;
  function clearCapture() {
    captureRequest?.abort();
    captureRequest = undefined;
    clearImage();
    if (capture) {
      capture.disabled = false;
      capture.textContent = '抓取原画定位';
    }
  }
  signal.addEventListener('abort', clearCapture, {once: true});
  if (source) {
    capture = button('抓取原画定位', async () => {
      if (options.allowOriginal?.() === false) return;
      if (image) {
        clearCapture();
        update();
        return;
      }
      const pending = new AbortController();
      captureRequest = pending;
      capture.disabled = true;
      capture.textContent = '等待原画…';
      try {
        const blob = await request('snapshot?source=' + encodeURIComponent(source), pending.signal);
        const bitmap = await createImageBitmap(blob);
        if (pending.signal.aborted || options.allowOriginal?.() === false) return bitmap.close();
        image = bitmap;
        update();
      } catch (error) {
        if (pending.signal.aborted) return;
        if (error.status === 401) lock('编辑码已失效，请重新登录。');
        else help.textContent = error.message || '读取截图失败，请检查 FFmpeg 和摄像机连接。';
      } finally {
        if (captureRequest === pending) {
          captureRequest = undefined;
          capture.disabled = false;
          capture.textContent = image ? '清除原画' : '抓取原画定位';
        }
      }
    });
    tools.append(capture);
  }

  function update() {
    if (!layers[selected]) return;
    const protectedView = options.allowOriginal?.() === false;
    if (protectedView && (image || captureRequest)) clearCapture();
    if (capture) capture.hidden = protectedView;
    const virtual = config.sources.find(item => item.id === source)?.virtual_source;
    geometry = layerGeometry(baseline.concat(layers), baseline.length + selected, image?.width || virtual?.width || 1920, image?.height || virtual?.height || 1080);
    const {width, height} = geometry;
    const scale = Math.min(960 / width, 540 / height);
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    fields.dataset.x = canvas.dataset.x = width;
    fields.dataset.y = canvas.dataset.y = height;
    dimensions.textContent = (image ? '原画定位' : '参考网格') + ' · ' + width + ' × ' + height;
    updateSelection();
    draw();
  }

  function bounds(layer) {
    const {width, height} = geometry;
    if (layer.full_frame) return {x: 0, y: 0, w: width, h: height};
    const size = layer.size || 24;
    const text = layer.type === 'clock' ? '0000-00-00 00:00:00' : layer.text || layer.file || '文字';
    context.font = size + 'px sans-serif';
    const lines = text.split('\n');
    const textLayer = layer.type === 'text' || layer.type === 'clock';
    const w = textLayer ? Math.ceil(Math.max(...lines.map(line => context.measureText(line).width))) : layer.width || 0;
    const h = textLayer ? size * lines.length : layer.height || 0;
    return layerOrigin(layer, width, height, w, h);
  }

  function draw() {
    const layer = grabOffset?.draft || layers[selected];
    const {width, height, transform} = geometry;
    context.resetTransform();
    context.fillStyle = '#102431';
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.scale(canvas.width / width, canvas.height / height);
    context.save();
    if (image) {
      context.transform(transform.a, transform.b, transform.c, transform.d, transform.e, transform.f);
      context.drawImage(image, 0, 0);
    } else {
      context.beginPath();
      for (let i = 1; i < 8; i++) {
        context.moveTo(width * i / 8, 0);
        context.lineTo(width * i / 8, height);
        context.moveTo(0, height * i / 8);
        context.lineTo(width, height * i / 8);
      }
      context.strokeStyle = '#2c4655';
      context.lineWidth = width / canvas.width;
      context.stroke();
    }
    context.restore();
    const unit = width / canvas.width;
    if (selection && !selection.problem) {
      const draft = grabOffset && bounds(grabOffset.draft);
      context.save();
      context.setLineDash([5 * unit, 4 * unit]);
      context.lineWidth = 2 * unit;
      for (const {index, box, fixed} of selection.items) {
        if (index === selected) continue;
        const moving = draft && !grabOffset.resize && !fixed;
        const dx = moving ? draft.x - grabOffset.box.x : 0;
        const dy = moving ? draft.y - grabOffset.box.y : 0;
        context.strokeStyle = fixed ? '#c7cdd1' : '#5cf2db';
        context.strokeRect(box.x + dx, box.y + dy, box.w, box.h);
      }
      if (guide) {
        context.strokeStyle = '#ffc76b';
        context.lineWidth = unit;
        context.beginPath();
        if (guide.axis === 'x') {
          context.moveTo(guide.target, 0);
          context.lineTo(guide.target, height);
        } else {
          context.moveTo(0, guide.target);
          context.lineTo(width, guide.target);
        }
        context.stroke();
      }
      context.restore();
      if (!selection.current) {
        help.textContent = '当前层无法定位，可用下方按钮对齐其他已选图层。';
        help.classList.remove('danger');
        return;
      }
    }
    const {type} = layer;
    const {x, y, w, h} = bounds(layer);
    context.save();
    context.translate(x, y);
    context.globalAlpha = layer.disabled ? 0 : layer.opacity ?? 1;
    if (type === 'text' || type === 'clock') {
      const size = layer.size || 24;
      const text = type === 'clock' ? new Date().toLocaleString('zh-CN') : layer.text || layer.file || '文字';
      context.font = size + 'px sans-serif';
      context.fillStyle = layer.color || 'white';
      context.textBaseline = 'top';
      text.split('\n').forEach((line, i) => context.fillText(line, 0, size * i));
    } else if (type === 'widget') {
      context.fillStyle = '#0d1926';
      context.fillRect(0, 0, w, h);
      context.fillStyle = layer.color || '#52ddb5';
      context.fillRect(8, 30, Math.max(0, w - 16), 1);
      context.fillStyle = '#eef6fb';
      context.font = '13px sans-serif';
      context.fillText(layer.widget?.title || widgetKinds[layer.widget?.kind] || '数据组件', 8, 21, Math.max(1, w - 16));
      context.fillText('—', 8, 48);
    } else if (type === 'mask') {
      context.fillStyle = layer.color || 'black';
      context.fillRect(0, 0, w, h);
    }
    context.globalAlpha = 1;
    context.strokeStyle = '#5cf2db';
    context.lineWidth = 3 * unit;
    context.shadowColor = '#000';
    context.shadowBlur = 4;
    if (w && h) context.strokeRect(0, 0, w, h);
    if (placedPanels.includes(type) && !layer.full_frame) {
      context.fillStyle = '#5cf2db';
      context.fillRect(w - 6 * unit, h - 6 * unit, 12 * unit, 12 * unit);
    }
    context.beginPath();
    context.arc(0, 0, 8 * unit, 0, Math.PI * 2);
    context.stroke();
    context.restore();
    const overflow = regions.includes(type) && (x < 0 || y < 0 || x + w > width || y + h > height);
    help.textContent = overflow ? '区域超出底图，请调整位置或尺寸。' : selection ?
      selection.problem || (selection.current?.fixed ? '当前层只作对齐参考。' : '拖动或用方向键平移选中图层。') : '当前图层定位预览。';
    help.classList.toggle('danger', overflow);
  }

  function point(event) {
    const rect = canvas.getBoundingClientRect();
    return {x: (event.clientX - rect.left) * geometry.width / rect.width,
      y: (event.clientY - rect.top) * geometry.height / rect.height};
  }
  function commitPosition(layer, before) {
    const related = before && options.onMove && (layer.group || layer.keyframes);
    if (related) {
      options.onMove({layer, index: selected, before, after: bounds(layer), width: geometry.width, height: geometry.height});
    }
    changed();
    if (related) refreshLinkedLayers();
    else if (selection) {
      updateSelection();
      draw();
    }
  }
  function refreshLinkedLayers() {
    const focused = document.activeElement === canvas;
    options.onMoveEnd();
    if (focused) canvas.focus({preventScroll: true});
  }
  canvas.addEventListener('keydown', event => {
    if (event.key === 'Escape' && grabOffset) {
      event.preventDefault();
      const {pointerId} = grabOffset;
      finishDrag({pointerId, type: 'pointercancel'});
      if (canvas.hasPointerCapture(pointerId)) canvas.releasePointerCapture(pointerId);
      return;
    }
    const axes = {ArrowLeft: ['x', -1], ArrowRight: ['x', 1], ArrowUp: ['y', -1], ArrowDown: ['y', 1]};
    const movement = axes[event.key];
    if (!movement || grabOffset || !positioned.includes(layers[selected]?.type) || layers[selected].full_frame) return;
    const [axis, direction] = movement;
    const layer = layers[selected];
    const pixelStep = aligned.includes(layer.type) ? 2 : 1;
    event.preventDefault();
    if (selection && (selection.problem || !selection.current || selection.current.fixed)) return;
    const resize = event.altKey && placedPanels.includes(layer.type);
    if (selection && !resize) {
      const box = selection.current.box;
      const delta = direction * pixelStep * (event.shiftKey ? 10 : 1);
      return shiftSelection({...box, [axis]: box[axis] + delta});
    }
    const key = resize ? (axis === 'x' ? 'width' : 'height') : (layer[axis + '_percent'] == null ? axis : axis + '_percent');
    const input = fields.querySelector('[data-field="' + key + '"]');
    if (!input) return;
    const step = key.endsWith('_percent') ? (event.shiftKey ? 1 : 0.1) : pixelStep * (event.shiftKey ? 10 : 1);
    const lower = resize ? Number(input.min) || 2 : Number(input.min) || 0;
    const upper = Number(input.max) || (key.endsWith('_percent') ? 100 : 8192);
    const value = Math.max(lower, Math.min(upper, Number(input.value || 0) + direction * step));
    if (value === Number(input.value)) return;
    const before = resize ? null : bounds(layer);
    remember();
    layer[key] = value;
    input.value = String(value);
    draw();
    commitPosition(layer, before);
  });
  function drag(event) {
    if (event.pointerId !== grabOffset?.pointerId || !canvas.hasPointerCapture(event.pointerId)) return;
    const layer = grabOffset.draft;
    const step = aligned.includes(layer.type) ? 2 : 1;
    const pos = point(event);
    const initial = grabOffset.box;
    const tolerance = event.altKey ? 0 : 6 * geometry.width / canvas.getBoundingClientRect().width;
    function snap(value, maximum, targets) {
      const near = targets.find(target => Math.abs(target - value) <= tolerance);
      return Math.max(0, Math.min(Math.floor(maximum / step), Math.round((near ?? value) / step))) * step;
    }
    function assign(key, value) {
      if (!grabOffset.inputs.has(key)) {
        const input = fields.querySelector('[data-field="' + key + '"]');
        grabOffset.inputs.set(key, {input, original: input?.value});
      }
      const {input} = grabOffset.inputs.get(key);
      layer[key] = value;
      if (input) input.value = value;
    }
    for (const axis of ['x', 'y']) {
      const length = axis === 'x' ? 'width' : 'height';
      const total = geometry[length];
      const anchor = initial['a' + axis];
      let dim = initial[length[0]];
      let origin = initial[axis];
      if (grabOffset.resize) {
        const min = layer.type === 'widget' ? (axis === 'x' ? 96 : 64) : 2;
        const max = layer.type === 'widget' ? Math.min(total - origin, axis === 'x' ? 640 : 360) : total - origin;
        dim = Math.max(min, snap(pos[axis] - origin, max, [max]));
        assign(length, dim);
      } else {
        const max = total - dim;
        origin = snap(pos[axis] - grabOffset[axis], max, [0, max / 2, max]);
      }
      const coordinate = origin + Math.floor(anchor * dim);
      const relative = axis + '_percent';
      if (layer[relative] != null) assign(relative, Math.min(100, Math.round(10000 * coordinate / total) / 100));
      else assign(axis, Math.round(coordinate / step) * step);
    }
    draw();
  }
  canvas.onpointerdown = event => {
    if (grabOffset || !event.isPrimary || event.button !== 0) return;
    canvas.focus({preventScroll: true});
    if (selection && (selection.problem || !selection.current || selection.current.fixed)) return;
    guide = undefined;
    if (!positioned.includes(layers[selected]?.type)) {
      help.textContent = '当前图层没有可拖动的位置。';
      return;
    }
    if (layers[selected].full_frame) {
      help.textContent = '全画幅图层固定覆盖整个画面，不能拖动。';
      return;
    }
    canvas.setPointerCapture(event.pointerId);
    const layer = layers[selected];
    const pos = point(event);
    const box = bounds(layer);
    const x = pos.x - box.x, y = pos.y - box.y;
    const inside = x >= 0 && x < box.w && y >= 0 && y < box.h;
    const tolerance = (event.pointerType === 'touch' ? 18 : 10) * geometry.width / canvas.getBoundingClientRect().width;
    // Keep the center draggable even when a small mask is narrower than a finger.
    const nearEdge = (value, limit) => value >= limit - Math.min(limit / 3, tolerance) && value <= limit + tolerance;
    const resize = placedPanels.includes(layer.type) && nearEdge(x, box.w) && nearEdge(y, box.h);
    grabOffset = {pointerId: event.pointerId, x: inside ? x : 0, y: inside ? y : 0,
      box, resize, layer, draft: {...layer}, inputs: new Map()};
    if (!inside && !resize) drag(event);
  };
  canvas.onpointermove = drag;
  function finishDrag(event) {
    if (!grabOffset || event.pointerId !== grabOffset.pointerId) return;
    const {layer, draft, inputs, resize, box} = grabOffset;
    grabOffset = undefined;
    // Only a completed gesture changes the model, undo stack, group and keyframes.
    const modified = Array.from(inputs.keys()).filter(key => draft[key] !== (layer[key] ?? 0));
    const commit = event.type === 'pointerup' && layer === layers[selected] && modified.length;
    if (!commit || selection && !resize) {
      for (const {input, original} of inputs.values()) {
        if (input) input.value = original;
      }
      if (layer === layers[selected]) draw();
      if (commit) shiftSelection(bounds(draft));
      return;
    }
    remember();
    for (const key of modified) layer[key] = draft[key];
    commitPosition(layer, resize ? null : box);
  }
  canvas.addEventListener('pointerup', finishDrag);
  canvas.addEventListener('pointercancel', finishDrag);
  canvas.addEventListener('lostpointercapture', finishDrag);
  return {
    alignment,
    select(index, grid) {
      grabOffset = undefined;
      selected = index;
      fields = grid;
      fields.oninput = () => { updateSelection(); draw(); };
      update();
      return stage;
    }
  };
}
