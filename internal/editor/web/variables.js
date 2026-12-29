'use strict';

let variablesSession;

const variableScopeLabels = {web: '通用', camera: '摄像机', business: '业务'};
const variableTypeLabels = {string: '字符串', number: '数值', bool: '布尔值', object: '对象', array: '数组', null: '空值'};
const variableOperationLabels = {set: '设置值', compare_and_swap: '按修订号更新', increment: '原子计数', delete: '删除', expire: '到期'};
const variableDate = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'short', timeStyle: 'medium', hour12: false});
const variableNumber = new Intl.NumberFormat('zh-CN', {maximumSignificantDigits: 4});
const automationCompact = matchMedia('(max-width: 850px)');

function automationViews(root, label, views, onView) {
  const navigation = element('nav', 'automation-views');
  navigation.setAttribute('aria-label', label);
  let active = views[0][0];
  const handles = new Map();
  const show = (id, focus = false) => {
    if (!handles.has(id)) return;
    active = id;
    root.dataset.automationView = id;
    for (const [key, handle] of handles) handle.setAttribute('aria-current', key === id ? 'step' : 'false');
    if (focus && automationCompact.matches) onView(id, handles.get(id));
  };
  for (const [id, title] of views) {
    const handle = button(title, () => show(id, true), 'quiet');
    handle.setAttribute('aria-controls', 'automation-' + id);
    handles.set(id, handle);
    navigation.append(handle);
  }
  show(active);
  return {navigation, show, current: () => active};
}

function closeVariables() {
  variablesSession?.abort();
  variablesSession = undefined;
}

function variableDateLabel(value) {
  const date = new Date(value);
  return value && Number.isFinite(date.getTime()) ? variableDate.format(date) : '—';
}

function variableTTLLabel(expires) {
  const seconds = Math.max(0, Math.ceil((Date.parse(expires) - Date.now()) / 1000));
  if (!Number.isFinite(seconds)) return '—';
  if (seconds === 0) return '已到期';
  if (seconds < 60) return seconds + ' 秒';
  if (seconds < 3600) return Math.ceil(seconds / 60) + ' 分';
  return Math.ceil(seconds / 3600) + ' 小时';
}

// Match the API's 96-byte limit without splitting the last UTF-8 character.
function variablePreview(value) {
  const bytes = new TextEncoder().encode(value);
  if (bytes.length <= 96) return value;
  return new TextDecoder().decode(bytes.subarray(0, 93), {stream:true}) + '…';
}

function variableTrendPlot(samples) {
  const points = samples.filter(point => Number.isFinite(point.at) && Number.isFinite(Number(point.value)));
  if (!points.length) return;
  // Reduce exact integer differences first so adjacent int64 counter values remain distinct.
  const exact = points.every(point => /^-?\d{1,64}$/.test(point.value));
  const values = points.map(point => exact ? BigInt(point.value) : Number(point.value));
  const min = values.reduce((a, b) => a < b ? a : b);
  const max = values.reduce((a, b) => a > b ? a : b);
  const y = value => {
    if (min === max) return 42;
    const ratio = exact ? Number((value - min) * 10000n / (max - min)) / 10000 : (value / 2 - min / 2) / (max / 2 - min / 2);
    return 70 - 56 * (Number.isFinite(ratio) ? ratio : .5);
  };
  const time = points.at(-1).at - points[0].at;
  const coordinates = points.map((point, i) => [
    time > 0 ? 12 + 276 * ((point.at - points[0].at) / time) : 12 + 276 * i / Math.max(1, points.length - 1), y(values[i])
  ]);
  const canvas = element('canvas');
  canvas.width = 600;
  canvas.height = 168;
  canvas.setAttribute('aria-hidden', 'true');
  const ctx = canvas.getContext('2d');
  if (ctx) {
    ctx.scale(2, 2);
    const style = getComputedStyle(document.documentElement);
    ctx.strokeStyle = style.getPropertyValue('--line').trim();
    for (const line of [14, 42, 70]) {
      ctx.beginPath(); ctx.moveTo(12, line); ctx.lineTo(288, line); ctx.stroke();
    }
    ctx.strokeStyle = ctx.fillStyle = style.getPropertyValue('--teal').trim();
    ctx.lineWidth = 2;
    ctx.beginPath();
    for (const [index, [x, y]] of coordinates.entries()) {
      if (index === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    }
    ctx.stroke();
    const [lastX, lastY] = coordinates.at(-1);
    ctx.beginPath(); ctx.arc(lastX, lastY, 3, 0, Math.PI * 2); ctx.fill();
  }
  const range = row(element('time', '', variableDateLabel(points[0].at)), element('time', '', variableDateLabel(points.at(-1).at)));
  const label = number => exact ? String(number) : variableNumber.format(number);
  return [canvas, range, element('p', 'description', points.length + ' 个样本 · 范围 ' + label(min) + ' 至 ' + label(max)),
    element('p', 'variables-trend-value', '最近值 ' + points.at(-1).value)];
}

// Keep the binding out of URLs, history and persistent browser storage.
let nextVariable;
function openVariable(binding) {
  const split = binding.indexOf(':');
  nextVariable = {namespace: binding.slice(0, split), key: binding.slice(split + 1)};
  navigate('variables', sourceIndex);
  nextVariable = undefined;
}

function renderVariables() {
  closeVariables();
  const controller = new AbortController();
  variablesSession = controller;
  const signal = controller.signal;
  const root = document.getElementById('page');
  const scope = variableField('select', '命名空间');
  scope.input.add(new Option('通用 · web', 'web'));
  const reload = button('刷新列表', () => browseKeys(), 'quiet');
  const create = button('新建变量', newVariable, 'primary');
  const quota = element('p', 'description variables-quota', '正在读取容量…');
  quota.setAttribute('role', 'status');

  const search = element('input');
  search.type = 'search';
  search.placeholder = '搜索变量名';
  search.autocomplete = 'off';
  search.maxLength = 128;
  search.setAttribute('aria-label', '搜索变量名');
  const lookup = element('form', 'variables-lookup');
  const read = element('button', '', '读取');
  read.type = 'submit';
  read.setAttribute('aria-label', '读取变量');
  lookup.append(search, read);
  const keyList = element('ul', 'variables-keys');
  const nextKeys = button('显示更多', () => showKeys(true), 'quiet');
  nextKeys.hidden = true;
  keyList.setAttribute('aria-label', '当前变量');
  const keyStatus = element('p', 'description', '正在读取变量列表…');
  keyStatus.setAttribute('role', 'status');
  const browse = element('section', 'variables-browser');
  browse.id = 'automation-variable-list';
  const copyFeedback = element('small');
  copyFeedback.setAttribute('role', 'status');
  const listHeader = row(element('h2', '', '变量列表'), keyStatus);
  const tableHeader = element('div', 'variables-table-head');
  tableHeader.setAttribute('aria-hidden', 'true');
  for (const label of ['变量名', '类型', '当前值', 'TTL']) tableHeader.append(element('span', '', label));
  browse.append(listHeader, copyFeedback, tableHeader, keyList, nextKeys, quota);

  const selection = element('h2', 'variables-heading');
  const current = element('div', 'variables-result');
  current.setAttribute('aria-live', 'polite');
  const reloadValue = button('刷新当前值', () => readCurrent(selected, false), 'quiet');
  const editStatus = element('small');
  const useLatest = button('载入当前值', async () => {
    if (await discardDraft() && latest) loadValue(latest);
  }, 'quiet');
  const operation = variableField('select', '变量操作');
  for (const [id, label] of Object.entries(variableOperationLabels)) {
    if (id !== 'expire') operation.input.add(new Option(label, id));
  }
  const writeKey = variableField('input', '变量名', {maxLength: 128, required: true, placeholder: 'sensor.temperature'});
  const type = variableField('select', 'JSON 类型');
  for (const [id, label] of Object.entries(variableTypeLabels)) type.input.add(new Option(label, id));
  const value = variableField('textarea', '变量 JSON 值', {rows: 3, maxLength: 4096, spellcheck: false, value: '""'});
  const ttl = variableField('input', '有效期（秒）', {type: 'number', min: '1', max: '86400', step: '1', value: '3600'});
  const revision = variableField('input', '期望修订号', {inputMode: 'numeric', maxLength: 20});
  const delta = variableField('input', '计数器增量', {inputMode: 'numeric', maxLength: 20, value: '1'});
  value.label.classList.add('wide');
  revision.label.classList.add('variables-revision');
  const submit = element('button', 'primary', '设置值');
  submit.type = 'submit';
  const feedback = element('p', 'description variables-feedback');
  feedback.setAttribute('role', 'status');
  const form = element('form', 'grid variables-form');
  const draftBar = row(element('h3', '', '编辑草稿'), editStatus, useLatest);
  draftBar.classList.add('variables-draft', 'wide');
  const actions = row(submit, feedback);
  actions.classList.add('variables-actions', 'wide');
  form.append(draftBar, writeKey.label, operation.label, type.label, ttl.label, revision.label, delta.label, value.label, actions);
  const writer = element('section', 'variables-editor');
  writer.id = 'automation-variable-detail';
  const back = button('返回变量列表', () => views.show('variable-list', true), 'quiet variables-back');
  selection.tabIndex = -1;
  writer.append(back, row(selection, reloadValue), current, form);
  const workspace = element('div', 'panel variables-workspace');
  workspace.append(browse, writer);

  const history = element('section', 'panel variables-evidence');
  history.id = 'automation-variable-history';
  const log = element('section', 'variables-log');
  const trendHeading = element('h2', '', '数值变化趋势');
  const trend = element('div', 'variables-trend');
  trend.append(trendHeading);
  const trendPlot = element('div', 'variables-plot');
  trend.append(trendPlot);
  const references = element('section', 'variables-references');
  const referenceItems = element('div');
  references.append(element('h2', '', '关联工作流与绑定'), referenceItems);
  const refresh = button('刷新历史', refreshHistory, 'quiet');
  const watch = button('观察变更', observe);
  watch.setAttribute('aria-pressed', 'false');
  const filterHistory = button('仅看选中变量', () => {
    selectedOnly = !selectedOnly;
    if (!changes.length && !observation) void refreshHistory();
    drawHistory();
  }, 'quiet');
  const historyBar = row(element('h2', '', '最近变更'), row(filterHistory, refresh));
  const historyStatus = element('p', 'description', '点击「刷新历史」读取最近变更。');
  historyStatus.setAttribute('role', 'status');
  const events = element('div', 'variables-history');
  log.append(historyBar, historyStatus, events);
  history.append(trend, log, references);
  const shell = element('div', 'variables-shell');
  const views = automationViews(shell, '变量中心视图', [
    ['variable-list', '列表'], ['variable-detail', '详情'], ['variable-history', '历史']
  ], (id, handle) => {
    const target = id === 'variable-list' ? keyList.querySelector('[aria-current=true]') || search :
      id === 'variable-detail' ? selection : handle;
    target.focus({preventScroll:true});
    (id === 'variable-detail' ? writer : id === 'variable-history' ? history : browse).scrollIntoView({block:'start'});
  });
  const scopeActions = row(scope.label, lookup, watch, reload, create);
  scopeActions.classList.add('variables-scope');
  shell.append(views.navigation, workspace, history);
  root.replaceChildren(element('h1', '', '变量中心'), scopeActions, shell);

  let active = nextVariable?.namespace || scope.input.value;
  let scopeVersion = 0;
  let browseVersion = 0;
  let settings;
  let keys = [];
  let shown = 0;
  let selected;
  let latest;
  let editing = false;
  let draftRevision;
  let reading;
  let changes = [];
  let selectedOnly = false;
  let historyGap = false;
  let observation;
  let historyRead;
  let referenceRead;
  let listRefresh;
  let busy = false;
  signal.addEventListener('abort', () => {
    reading?.abort();
    referenceRead?.abort();
    clearTimeout(listRefresh);
  }, {once: true});

  async function request(query, body, requestSignal = signal) {
    const options = {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: requestSignal};
    if (body !== undefined) {
      options.method = 'POST';
      options.headers['Content-Type'] = 'application/json';
      options.body = body;
    }
    const path = query ? '/api/variables?' + new URLSearchParams(query) : '/api/variables';
    let response;
    try { response = await fetch(path, options); }
    catch (error) {
      if (error.name === 'AbortError') throw error;
      throw new Error('无法连接变量服务，请检查工作台连接。');
    }
    const data = await response.json().catch(() => ({}));
    if (!response.ok) {
      const error = new Error(data.error || '变量服务请求失败。');
      error.status = response.status;
      throw error;
    }
    return data;
  }

  function ignored(error) {
    if (signal.aborted || error.name === 'AbortError') return true;
    if (error.status === 401) {
      lock('工作台登录已失效，请重新登录。');
      return true;
    }
    return false;
  }

  function writeFeedback(text, problem = false) {
    feedback.classList.toggle('danger', problem);
    feedback.textContent = text;
  }

  function canWrite() {
    const grant = settings?.namespaces.find(item => item.namespace === active);
    return !readOnlyMode && Boolean(grant?.access & 2);
  }

  function setControls() {
    const writable = canWrite();
    form.hidden = !writable;
    for (const field of form.elements) field.disabled = busy || !writable || Boolean(field.closest('[hidden]'));
    create.hidden = !writable;
    create.disabled = busy;
    scope.input.disabled = busy || !settings;
    read.disabled = busy || !search.value.trim();
    reloadValue.hidden = !selected;
    reloadValue.disabled = busy || Boolean(reading);
    refresh.disabled = Boolean(historyRead) || Boolean(observation);
    watch.textContent = observation ? '停止观察' : '观察变更';
    watch.setAttribute('aria-pressed', String(Boolean(observation)));
    if (observation) watch.title = '变量变更将实时更新';
    else watch.removeAttribute('title');
  }

  function updateFields() {
    const method = operation.input.value;
    const acceptsValue = method === 'set' || method === 'compare_and_swap';
    type.label.hidden = value.label.hidden = !acceptsValue;
    ttl.label.hidden = method === 'delete';
    revision.label.hidden = method !== 'compare_and_swap';
    delta.label.hidden = method !== 'increment';
    value.input.required = acceptsValue;
    ttl.input.required = method !== 'delete';
    revision.input.required = !revision.label.hidden;
    delta.input.required = !delta.label.hidden;
    submit.textContent = method === 'delete' ? '删除变量' : variableOperationLabels[method];
    submit.classList.toggle('destructive', method === 'delete');
    submit.classList.toggle('primary', method !== 'delete');
    writeKey.label.hidden = Boolean(selected);
    selection.textContent = selected || (canWrite() ? '新建变量' : '选择变量');
    useLatest.hidden = !latest;
    const changed = latest && draftRevision !== revisionOf(latest);
    editStatus.textContent = changed ? '当前值有更新，已保留草稿' : editing ? '未提交' : draftRevision ? '基于修订 ' + draftRevision : '';
    editStatus.classList.toggle('variable-stale', Boolean(changed));
    setControls();
  }

  function revisionOf(variable) {
    return variable.revision_text ?? String(variable.revision);
  }

  function loadValue(variable) {
    writeKey.input.value = selected;
    type.input.value = variable.type;
    revision.input.value = draftRevision = revisionOf(variable);
    value.input.value = variable.value_json ?? JSON.stringify(variable.value);
    editing = false;
    writeFeedback('');
    updateFields();
  }

  async function discardDraft() {
    if (busy || signal.aborted) return false;
    return !editing || await confirmAction('放弃变量草稿', '尚未提交的修改将被替换。', '放弃草稿');
  }

  function resetDraft(name) {
    reading?.abort();
    referenceRead?.abort();
    reading = undefined;
    selected = name;
    latest = draftRevision = undefined;
    editing = false;
    writeKey.input.value = name || '';
    operation.input.value = name ? 'compare_and_swap' : 'set';
    ttl.input.value = String(Math.min(3600, Number(ttl.input.max)));
    delta.input.value = '1';
    type.input.value = 'string';
    value.input.value = '""';
    revision.input.value = '';
    current.replaceChildren();
    writeFeedback('');
    updateFields();
    highlightSelected();
    if (!selected) selectedOnly = false;
    drawHistory();
    void drawReferences(name);
  }

  async function newVariable() {
    if (!canWrite() || !await discardDraft()) return;
    resetDraft();
    if (!keys.some(entry => entry.key === search.value)) writeKey.input.value = search.value;
    views.show('variable-detail', true);
    writeKey.input.focus();
  }

  function showCurrent(variable, updateDraft) {
    latest = variable;
    updateSelectedRow();
    const card = element('div', 'variables-current');
    const info = (variableTypeLabels[variable.type] || variable.type) + ' · 修订 ' + revisionOf(variable) + ' · 到期 ' + variableDateLabel(variable.expires_at);
    card.append(row(element('strong', '', '当前值'), element('span', '', info)),
      element('pre', 'variables-json', variable.value_json ?? JSON.stringify(variable.value)));
    current.replaceChildren(card);
    if (updateDraft) loadValue(variable);
    else updateFields();
  }

  async function readCurrent(name, updateDraft = true, reveal = false) {
    if (!name || busy || signal.aborted) return;
    if (updateDraft) {
      if (!await discardDraft()) return;
      resetDraft(name);
    } else if (name !== selected) return;
    if (reveal) views.show('variable-detail', true);
    reading?.abort();
    const pending = new AbortController();
    reading = pending;
    setControls();
    if (updateDraft) current.replaceChildren(element('p', 'description', '读取中…'));
    try {
      const result = await request({namespace: active, key: name}, undefined, pending.signal);
      if (!pending.signal.aborted) showCurrent(result.variable, updateDraft && !editing);
    } catch (error) {
      if (!ignored(error) && !pending.signal.aborted) {
        latest = undefined;
        if (error.status === 404) {
          const index = keys.findIndex(entry => entry.key === name);
          if (index !== -1) {
            keys.splice(index, 1);
            showKeys(false, true);
          }
        }
        if (error.status === 404 && updateDraft && !editing) revision.input.value = '0';
        current.replaceChildren(element('p', 'description danger', error.message));
        updateFields();
      }
    } finally {
      if (reading === pending) reading = undefined;
      if (!signal.aborted) setControls();
    }
  }

  function openVariable(name) {
    // A second tap on the selected variable refreshes only the live value.
    return readCurrent(name, selected !== name, true);
  }

  function highlightSelected() {
    for (const entry of keyList.children) entry.firstChild.setAttribute('aria-current', String(entry.firstChild.dataset.key === selected));
  }

  async function copyKey(reference) {
    const ok = await copyReference(reference);
    if (!signal.aborted) copyFeedback.textContent = ok ? '已复制 ' + reference : '请手动复制 ' + reference;
  }

  // The full list refresh is coalesced. Keep the selected row consistent with
  // the detail response immediately, without replacing focused controls.
  function updateSelectedRow() {
    const entry = keys.find(item => item.key === selected);
    if (!entry || !latest) return;
    entry.preview = variablePreview(latest.value_json ?? JSON.stringify(latest.value));
    entry.type = latest.type;
    entry.expires_at = latest.expires_at;
    const row = keyList.querySelector('[aria-current=true]');
    if (row?.dataset.key === selected) updateKeyFields(row, entry);
  }

  function updateKeyFields(select, entry) {
    select.querySelector('.variable-type').textContent = variableTypeLabels[entry.type] || entry.type;
    const summary = select.querySelector('.variable-preview');
    summary.textContent = entry.preview || '—';
    summary.title = entry.preview || '';
    const expires = select.querySelector('.variable-ttl');
    expires.textContent = variableTTLLabel(entry.expires_at);
    expires.dateTime = entry.expires_at;
    expires.title = '到期 ' + variableDateLabel(entry.expires_at);
  }

  function showKeys(append = false, retainPage = false) {
    const query = search.value.trim().toLowerCase();
    const filtered = query ? keys.filter(entry => entry.key.toLowerCase().includes(query)) : keys;
    keyStatus.textContent = !keys.length ? '当前命名空间没有变量。' : !filtered.length ? '没有匹配的变量。' : filtered.length + ' 个变量';
    const previousButton = keyList.contains(document.activeElement) ? document.activeElement : null;
    const previousKey = previousButton?.closest('li')?.dataset.key;
    const lastShown = shown;
    const previousScroll = keyList.scrollTop;
    if (!append) {
      shown = 0;
      keyList.replaceChildren();
    }
    const end = Math.min(retainPage ? Math.max(lastShown, 32) : shown + 32, filtered.length);
    for (; shown < end; shown++) {
      const entry = filtered[shown];
      const item = element('li');
      item.dataset.key = entry.key;
      const select = button('', () => openVariable(entry.key), 'variable-select');
      select.dataset.key = entry.key;
      select.setAttribute('aria-label', entry.key);
      select.setAttribute('aria-current', String(selected === entry.key));
      const label = element('strong', 'ellipsis', entry.key);
      label.title = entry.key;
      select.append(label, element('small', 'variable-type'), element('span', 'variable-preview ellipsis'), element('time', 'variable-ttl'));
      updateKeyFields(select, entry);
      const more = objectMenu(item, entry.key, () => [
        {label: '查看当前值', disabled: busy, run: () => openVariable(entry.key)},
        {label: '编辑草稿', disabled: busy || !canWrite(), run: async () => {
          if (selected !== entry.key) await readCurrent(entry.key);
          if (selected === entry.key) {
            views.show('variable-detail', true);
            operation.input.focus();
          }
        }},
        {label: '复制变量名', run: () => copyKey(entry.key)},
        {label: '复制绑定引用', run: () => copyKey(active + ':' + entry.key)},
        {label: '查看变更记录', disabled: busy, run: async () => {
          if (selected !== entry.key) await readCurrent(entry.key);
          if (selected !== entry.key || signal.aborted) return;
          selectedOnly = true;
          drawHistory();
          void refreshHistory();
          views.show('variable-history', true);
          history.scrollIntoView({block: 'nearest'});
        }}
      ]);
      item.append(select, more);
      keyList.append(item);
    }
    nextKeys.hidden = shown >= filtered.length;
    read.disabled = busy || !query;
    if (retainPage) keyList.scrollTop = previousScroll;
    if (!append && previousKey) {
      const restored = [...keyList.children].find(item => item.dataset.key === previousKey);
      const target = (previousButton.classList.contains('object-more') ? restored?.lastChild : restored?.firstChild) || search;
      target.focus({preventScroll:true});
    }
  }

  async function browseKeys(showLoading = true) {
    const generation = ++browseVersion;
    const namespace = active;
    const before = latest;
    if (showLoading) keyStatus.textContent = '正在读取变量列表…';
    try {
      const [info, listing] = await Promise.all([request({view: 'namespaces'}), request({view: 'keys', namespace, preview: '1'})]);
      if (signal.aborted || generation !== browseVersion) return;
      settings = info;
      scope.input.replaceChildren(...info.namespaces.map(item => new Option((variableScopeLabels[item.namespace] || item.namespace) + ' · ' + item.namespace, item.namespace)));
      scope.input.value = namespace;
      const grant = settings.namespaces.find(item => item.namespace === namespace);
      const max = settings.limits.max_ttl_seconds;
      ttl.input.max = String(max);
      quota.textContent = (grant?.entries || 0) + ' 项 · ' + ((grant?.bytes || 0) / 1024).toFixed(1) + ' KiB · 全局上限 ' + settings.limits.max_entries + ' 项 / ' + (settings.limits.max_bytes / 1024) + ' KiB · ' + (settings.persistent ? '快照持久化已开启' : '当前仅存于内存');
      keys = listing.keys || [];
      showKeys(false, true);
      if (latest !== before) updateSelectedRow();
      updateFields();
    } catch (error) {
      if (!ignored(error) && generation === browseVersion) keyStatus.textContent = error.message;
    } finally {
      if (!signal.aborted) setControls();
    }
  }

  function renderHistory(result, replace) {
    const bound = settings?.limits.history_entries ?? 128;
    changes = (replace || result.gap ? result.changes : [...changes, ...result.changes]).slice(-bound);
    changes = bound > 0 ? changes : [];
    historyGap = result.gap;
    drawHistory();
  }

  function drawHistory() {
    filterHistory.disabled = !selected;
    filterHistory.setAttribute('aria-pressed', String(selectedOnly));
    const records = selectedOnly ? changes.filter(change => change.key === selected) : changes;
    drawTrend();
    const status = historyGap ? '部分记录已过期、超出容量或来自重启前。下方显示当前保留的记录。' :
      records.length ? '最近 ' + records.length + ' 条' : '当前没有保留的历史记录。';
    historyStatus.classList.toggle('danger', Boolean(historyGap));
    historyStatus.textContent = status + (observation ? ' · 正在观察' : '');
    const list = element('ol');
    for (const change of records.slice().reverse()) {
      const item = element('li');
      item.append(element('strong', '', change.key + ' · ' + (variableOperationLabels[change.operation] || change.operation)),
        element('small', '', '修订 ' + (change.revision_text ?? change.revision) + ' · ' + variableDateLabel(change.at)));
      if (change.value) item.append(element('pre', 'variables-json', change.value_omitted ? '此值超过历史记录预算。' :
        (change.value.value_json ?? JSON.stringify(change.value.value))));
      list.append(item);
    }
    events.replaceChildren(list);
  }

  function drawTrend() {
    const points = selected ? changes.filter(item => item.key === selected && item.value?.type === 'number' && !item.value_omitted)
      .map(item => ({at: Date.parse(item.at), value: item.value.value_json ?? String(item.value.value)})) : [];
    const chart = variableTrendPlot(points);
    trendPlot.replaceChildren(...(chart || [element('p', 'description', selected ? '读取变更记录后显示此变量的数值样本。' : '选择一个数值变量以查看趋势。')]));
  }

  async function drawReferences(name) {
    referenceRead?.abort();
    if (!name) {
      referenceItems.replaceChildren(element('p', 'description', '选择变量后查看引用。'));
      return;
    }
    const pending = new AbortController();
    referenceRead = pending;
    const binding = active + ':' + name;
    const groups = [];
    if (typeof config !== 'undefined') {
      for (const [index, filter] of (config?.filters || []).entries()) {
        const locations = [[filter.layers, '滤镜图层'],
          ...(filter.scenes || []).map(scene => [scene.layers, '定时场景']),
          ...(filter.director_scenes || []).map(scene => [scene.layers, scene.name || scene.id])];
        for (const [layers, label] of locations) {
          if (!(layers || []).some(layer => layer.data?.variable === binding)) continue;
          groups.push(button(filter.id + ' · ' + label, () => {
            filterIndex = index;
            navigate('filters', sourceIndex);
          }, 'quiet'));
        }
      }
    }
    const copied = element('small');
    copied.setAttribute('role', 'status');
    const copy = button('复制绑定引用', async () => {
      const ok = await copyReference(binding);
      copied.textContent = ok ? '已复制 ' + binding : '请手动复制 ' + binding;
    }, 'quiet');
    const workflowLinks = element('div', 'variables-reference-links');
    workflowLinks.append(element('p', 'description', '正在读取工作流引用…'));
    referenceItems.replaceChildren(copy, copied, ...groups, workflowLinks);
    try {
      const result = await request({view: 'references', namespace: active, key: name}, undefined, pending.signal);
      if (pending.signal.aborted) return;
      const items = (result.workflows || []).map(ref => button('工作流 · ' + (ref.name || ref.id) + ' / ' + ref.node_id,
        () => openWorkflowReference(ref.id, ref.node_id), 'quiet'));
      workflowLinks.replaceChildren(...(items.length ? items : [element('p', 'description', '没有固定写入此变量的工作流。')]));
    } catch (error) {
      if (!ignored(error)) workflowLinks.replaceChildren(element('p', 'description danger', error.message));
    } finally {
      if (referenceRead === pending) referenceRead = undefined;
    }
  }

  async function refreshHistory() {
    if (observation || historyRead) return;
    const requestID = {};
    const version = scopeVersion;
    historyRead = requestID;
    setControls();
    historyStatus.textContent = '正在读取历史…';
    try {
      const result = await request({view: 'changes', namespace: active});
      if (!signal.aborted && scopeVersion === version && !observation) renderHistory(result, true);
    } catch (error) {
      if (!ignored(error) && version === scopeVersion) historyStatus.textContent = error.message;
    } finally {
      if (historyRead === requestID) historyRead = undefined;
      if (!signal.aborted) setControls();
    }
  }

  function stopWatching() {
    if (!observation) return;
    observation.abort();
    observation = undefined;
    clearTimeout(listRefresh);
    listRefresh = undefined;
    historyStatus.textContent = '观察已停止。';
    setControls();
  }

  async function observe() {
    if (observation) return stopWatching();
    const watcher = new AbortController();
    observation = watcher;
    const close = () => watcher.abort();
    signal.addEventListener('abort', close, {once: true});
    const namespace = active;
    setControls();
    historyStatus.textContent = '正在连接变更观察…';
    try {
      let result = await request({view: 'changes', namespace}, undefined, watcher.signal);
      if (watcher.signal.aborted) return;
      renderHistory(result, true);
      void browseKeys(false);
      if (selected) await readCurrent(selected, false);
      while (!watcher.signal.aborted) {
        result = await request({view: 'changes', namespace, epoch: result.epoch, after: result.cursor, wait: '1'}, undefined, watcher.signal);
        if (watcher.signal.aborted) return;
        if (result.changes.length || result.gap) {
          renderHistory(result, false);
          listRefresh ??= setTimeout(() => {
            listRefresh = undefined;
            void browseKeys(false);
          }, 350);
          if (watcher.signal.aborted) return;
          if (selected && (result.gap || result.changes.some(change => change.key === selected))) await readCurrent(selected, false);
        }
      }
    } catch (error) {
      if (!ignored(error)) historyStatus.textContent = '观察已中断。' + error.message;
    } finally {
      signal.removeEventListener('abort', close);
      if (observation === watcher) observation = undefined;
      if (!signal.aborted) setControls();
    }
  }

  function integer(field, signed, min, max, label) {
    const text = field.value.trim();
    if (!(signed ? /^-?\d+$/ : /^\d+$/).test(text)) throw new Error(label + '格式不正确。');
    const number = BigInt(text);
    if (number < min || number > max) throw new Error(label + '超出范围。');
    return String(number);
  }

  function writeBody(method, name, namespace) {
    const base = JSON.stringify({operation: method, namespace, key: name});
    if (method === 'delete') return base;
    const seconds = Number(ttl.input.value);
    if (!Number.isSafeInteger(seconds) || seconds < 1 || seconds > Number(ttl.input.max)) throw new Error('请检查有效期。');
    const prefix = base.slice(0, -1) + ',"ttl_seconds":' + seconds;
    if (method === 'increment') return prefix + ',"delta":' + integer(delta.input, true, -(1n << 63n), (1n << 63n) - 1n, '增量') + '}';
    const raw = value.input.value.trim();
    let parsed;
    try { parsed = JSON.parse(raw); } catch { throw new Error('JSON 值无法解析。'); }
    const actualType = parsed === null ? 'null' : Array.isArray(parsed) ? 'array' : typeof parsed === 'boolean' ? 'bool' : typeof parsed;
    if (actualType !== type.input.value) throw new Error('JSON 值与所选类型不匹配。');
    const expected = method === 'compare_and_swap' ? ',"expected_revision":' + integer(revision.input, false, 0n, (1n << 64n) - 1n, '期望修订号') : '';
    return prefix + ',"type":' + JSON.stringify(type.input.value) + ',"value":' + raw + expected + '}';
  }

  form.onsubmit = async event => {
    event.preventDefault();
    const method = operation.input.value;
    const name = writeKey.input.value;
    if (busy || !canWrite()) return;
    if (method === 'delete' && !await confirmAction('删除变量', '删除变量「' + name + '」？', '删除变量')) return;
    let body;
    try { body = writeBody(method, name, active); }
    catch (error) { return writeFeedback(error.message, true); }
    reading?.abort();
    busy = true;
    setControls();
    writeFeedback('正在提交…');
    try {
      const result = await request(null, body);
      if (signal.aborted) return;
      busy = false;
      if (method === 'delete') {
        resetDraft();
        writeFeedback(result.deleted ? '变量已删除。' : '变量不存在或已过期。');
      } else {
        const newSelection = selected !== name;
        selected = name;
        showCurrent(result.variable, true);
        highlightSelected();
        if (newSelection) void drawReferences(name);
        writeFeedback(method === 'increment' ? '计数已原子更新。' : '变量已写入。');
      }
      if (result.overlay?.error) writeFeedback('变量操作已完成。' + result.overlay.error, true);
      if (!observation) {
        void browseKeys(false);
        void refreshHistory();
      }
    } catch (error) {
      if (ignored(error)) return;
      if (method === 'compare_and_swap' && error.status === 409) {
        writeFeedback('修订号已变化，操作未写入。请检查当前值后再提交。', true);
        busy = false;
        selected = name;
        highlightSelected();
        await readCurrent(name, false);
      } else writeFeedback(error.message, true);
    } finally {
      busy = false;
      if (!signal.aborted) setControls();
    }
  };

  scope.input.onchange = async () => {
    const next = scope.input.value;
    scope.input.value = active;
    if (!await discardDraft()) return;
    stopWatching();
    active = scope.input.value = next;
    ++scopeVersion;
    historyRead = undefined;
    changes = keys = [];
    historyGap = false;
    search.value = copyFeedback.textContent = '';
    resetDraft();
    views.show('variable-list');
    keyList.replaceChildren();
    nextKeys.hidden = true;
    historyStatus.textContent = '点击「刷新历史」读取最近变更。';
    void browseKeys();
  };
  lookup.onsubmit = event => {
    event.preventDefault();
    void openVariable(search.value.trim());
  };
  search.oninput = () => showKeys();
  form.oninput = () => {
    editing = true;
    writeFeedback('');
    updateFields();
  };
  operation.input.onchange = updateFields;
  filterHistory.disabled = true;
  updateFields();
  drawTrend();
  void drawReferences();
  void browseKeys();
  if (nextVariable) void openVariable(nextVariable.key);
}

function variableField(tag, text, options = {}) {
  const label = element('label');
  const input = element(tag);
  Object.assign(input, options);
  input.autocomplete = 'off';
  input.setAttribute('aria-label', text);
  label.append(element('span', '', text), input);
  return {label, input};
}
