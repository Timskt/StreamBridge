'use strict';

let variablesSession;
let activeVariableNamespaces = [];

const variableScopeLabels = {web: '通用', camera: '摄像机', business: '业务'};
const variableTypeLabels = {string: '字符串', number: '数值', bool: '布尔值', object: '对象', array: '数组', null: '空值'};
const collectionLabels = {
  set_add:'加入集合', set_remove:'移出集合', queue_push:'加入队尾', queue_pop:'取出队首',
  ring_push:'环形追加', window_add:'窗口采样'
};
const collectionHints = {
  set_add:'可添加字符串、数值、布尔值或 null。重复值会跳过，满员后拒绝新增。',
  set_remove:'按值移除一个成员。未找到时，修订和有效期保持原值。',
  queue_push:'按先入先出的顺序保存 JSON。队列满时拒绝新增。',
  queue_pop:'移除并返回最早的条目。取出后，剩余队列按本次有效期保留。',
  ring_push:'保存最近的 JSON 记录。超过条数时，先移除最早的记录。',
  window_add:'按网关时间采样。仅保留窗口内最近的数值，容量和时长在首次写入时确定。'
};
const variableOperationLabels = {set:'设置值', compare_and_swap:'按修订号更新', increment:'原子计数', ...collectionLabels, delete:'删除', expire:'到期'};
const variableDate = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'short', timeStyle: 'medium', hour12: false});
const variableNumber = new Intl.NumberFormat('zh-CN', {maximumSignificantDigits: 4});
const automationCompact = matchMedia('(max-width: 850px)');

function variableScopeOptions() {
  return [...Object.entries(variableScopeLabels), ...activeVariableNamespaces.map(name => [name, name])];
}

function variableScopeLabel(name) {
  return variableScopeLabels[name] ? variableScopeLabels[name] + ' · ' + name : name;
}

function variableBindingAvailable(binding, draft = false) {
  const match = /^([^:]+):([^\p{Cc}]+)$/u.exec(binding);
  if (!match || new TextEncoder().encode(match[2]).length > 128) return false;
  const custom = draft ? config.variable_namespaces || [] : activeVariableNamespaces;
  return Object.hasOwn(variableScopeLabels, match[1]) || custom.includes(match[1]);
}

function renderVariableNamespaces(parent) {
  const add = button('新增命名空间', async () => {
    const name = await requestText('新增命名空间', '使用 user. 前缀和 1 至 32 位标识，以小写字母开头，后续允许小写字母、数字、短横线和下划线。',
      '命名空间名称', 'user.', value => {
        if (!/^user\.[a-z][a-z0-9_-]{0,31}$/.test(value)) return '请输入完整名称，例如 user.line1。';
        if (config.variable_namespaces?.includes(value)) return '此名称已经存在。';
      });
    if (name === null || !add.isConnected) return;
    (config.variable_namespaces ??= []).push(name);
    changed();
    refresh();
    if (add.disabled) list.lastElementChild.querySelector('button').focus();
  }, 'quiet');
  add.id = 'add-variable-namespace';
  const grid = panel('变量命名空间', '内置 web、camera、business，最多新增 16 个。所有命名空间共享容量。新增后需重启，移除并保存后立即停用。', add, parent);
  const list = element('ul', 'wide variable-namespace-list');
  list.setAttribute('aria-label', '自定义命名空间');
  const status = element('small', 'wide');
  status.setAttribute('role', 'status');
  grid.append(list, status);
  function refresh() {
    const names = config.variable_namespaces || [];
    list.replaceChildren();
    list.hidden = !names.length;
    add.disabled = names.length >= 16;
    for (const name of names) {
      const remove = button('移除', async () => {
        if (!await confirmAction('移除命名空间', '保存前请清理 ' + name + ' 的变量、历史留存、账号授权和工作流等引用。保存后立即停用，重新添加需重启。', '确认移除') || !remove.isConnected) return;
        config.variable_namespaces = (config.variable_namespaces || []).filter(item => item !== name);
        changed();
        refresh();
        add.focus();
      }, 'quiet');
      remove.setAttribute('aria-label', '移除 ' + name);
      const item = element('li');
      item.append(element('code', '', name), element('small', '', activeVariableNamespaces.includes(name) ? '已启用' : '需重启'), remove);
      list.append(item);
    }
    const removed = activeVariableNamespaces.filter(name => !names.includes(name));
    status.textContent = removed.length ? '保存时停用 ' + removed.join('、') : '已配置 ' + names.length + ' / 16 个自定义命名空间';
    for (const select of page.querySelectorAll('.mqtt-variable-inputs [data-field=namespace]')) {
      updateMQTTNamespace(select, select.value);
    }
  }
  refresh();
}

function updateMQTTNamespace(select, value) {
  const names = [...Object.keys(variableScopeLabels), ...(config.variable_namespaces || [])];
  select.replaceChildren(...names.map(name => new Option(variableScopeLabel(name), name)));
  if (!names.includes(value)) select.add(new Option(value + ' · 待移除', value));
  select.value = value;
  select.setCustomValidity(names.includes(value) ? '' : '请改用已声明的命名空间，或移除此输入。');
}

function mqttVariableInputs(host, grid, client) {
  const account = grid.querySelector('[data-field=workflow_account]');
  const rate = grid.querySelector('[data-field=workflow_rate]');
  const add = button('新增变量输入', () => {
    (client.variable_inputs ??= []).push({id:'', namespace:'business', key:'', type:'number', ttl_seconds:60});
    changed();
    draw();
    inputs.querySelector('fieldset:last-child [data-field=id]').focus();
  }, 'quiet');
  const inputs = panel('变量直写', '每个主题写一个固定变量，需为服务账号授予对应的写权限。最多 8 项，重启后生效。', add, host);
  inputs.classList.add('mqtt-variable-inputs');
  function validateBinding() {
    const direct = Boolean(client.variable_inputs?.length);
    const routed = direct || client.workflow_ids?.length;
    account.required = direct;
    account.setCustomValidity(!routed && client.workflow_account ? '请配置变量输入或工作流。清空服务账号后，该客户端会恢复订阅直接叠字主题。' : '');
    rate.setCustomValidity(!routed && client.workflow_rate ? '事件上限适用于工作流和变量输入。移除全部输入后请填 0。' : '');
  }
  function updateRoutes() {
    const routes = client.variable_inputs || [];
    for (const [index, item] of Array.from(inputs.children).entries()) {
      const route = routes[index];
      const id = item.querySelector('[data-field=id]');
      const validID = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,47}$/.test(route.id);
      const duplicate = routes.some(other => other !== route && other.id === route.id);
      id.setCustomValidity(!validID ? '以字母或数字开头，可用字母、数字、点、短横线或下划线，最多 48 位。' : duplicate ? '本客户端已有同名输入。' : '');
      const key = item.querySelector('[data-field=key]');
      const invalidKey = route.key === '*' || /\p{Cc}/u.test(route.key) || new TextEncoder().encode(route.key).length > 128;
      key.setCustomValidity(invalidKey ? '请填入具体变量名，最多 128 字节，避免控制字符。' : '');
      item.querySelector('.mqtt-input-topic').textContent = (client.topic_prefix || 'streambridge') + '/variable/' + (route.id || '<别名>') + '/set';
      item.querySelector('.mqtt-input-grant').textContent = '写入 ' + route.namespace + ':' + (route.key || '<变量名>');
    }
  }
  function draw() {
    const routes = client.variable_inputs || [];
    inputs.replaceChildren();
    add.disabled = routes.length >= 8;
    validateBinding();
    for (const [index, route] of routes.entries()) {
      const item = element('fieldset', 'wide grid');
      item.setAttribute('aria-label', '变量输入 ' + (index + 1));
      const scope = field(route, 'namespace', '命名空间', {choices:{}, required:true});
      const select = scope.querySelector('select');
      updateMQTTNamespace(select, route.namespace);
      select.addEventListener('change', () => updateMQTTNamespace(select, route.namespace));
      const preview = element('div', 'wide mqtt-input-preview');
      preview.append(element('code', 'mqtt-input-topic'), element('span', 'mqtt-input-grant'));
      item.append(field(route,'id','输入别名',{placeholder:'room', required:true}), scope,
        field(route,'key','变量名',{placeholder:'temperature', required:true}),
        field(route,'type','值类型',{choices:variableTypeLabels}),
        numberField(route,'ttl_seconds','有效期（秒）',1,86400),
        button('移除输入', () => {
          routes.splice(index,1);
          changed();
          draw();
          add.focus();
        }, 'quiet danger'), preview);
      inputs.append(item);
    }
    updateRoutes();
  }
  grid.querySelector('[data-field=topic_prefix]').addEventListener('input', updateRoutes);
  for (const control of [account, rate, grid.querySelector('[data-field=workflow_ids]')]) control.addEventListener('input', validateBinding);
  inputs.addEventListener('input', updateRoutes);
  draw();
}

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

function automationScrollRegion(region, label) {
  region.tabIndex = 0;
  region.setAttribute('role', 'region');
  region.setAttribute('aria-label', label);
  // Keep viewport scrolling from changing the value of a number field under the pointer.
  region.addEventListener('wheel', event => {
    if (!event.target.matches('input[type=number]') || !event.deltaY || region.scrollHeight <= region.clientHeight) return;
    const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? region.clientHeight : 1;
    event.preventDefault();
    region.scrollTop += event.deltaY * unit;
  }, {passive:false});
}

function automationRecords(list, keyOf, render) {
  const rows = new Map();
  return updates => {
    // Reuse focused rows and keep the first visible record anchored when new events arrive.
    const previousScroll = list.scrollTop;
    const top = previousScroll > 0 ? list.getBoundingClientRect().top : 0;
    const anchor = previousScroll > 0 ? [...list.children].find(item => item.getBoundingClientRect().bottom > top) : null;
    const offset = anchor?.getBoundingClientRect().top;
    const wanted = new Map(updates.map(record => [keyOf(record), record]));
    for (const [key, item] of rows) {
      if (wanted.has(key)) continue;
      item.remove();
      rows.delete(key);
    }
    let cursor = list.firstElementChild;
    for (const [key, record] of wanted) {
      const existing = rows.get(key);
      const item = render(record, existing);
      rows.set(key, item);
      if (item === cursor) cursor = item.nextElementSibling;
      else list.insertBefore(item, cursor);
    }
    list.scrollTop = anchor?.isConnected && previousScroll > 0 ?
      list.scrollTop + anchor.getBoundingClientRect().top - offset : previousScroll;
  };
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

function variableWindowSummary(stats, raw, expanded) {
  const summary = element('section', 'variables-window');
  if (stats.clock_skew) {
    summary.append(element('p', 'danger', '采样时间晚于网关时间，请检查系统时钟。'));
  } else {
    const labels = [['均值',stats.average], ['最小',stats.min], ['最大',stats.max], ['总和',stats.sum]];
    const metrics = element('dl');
    for (const [label, value] of labels) {
      const cell = element('div');
      cell.append(element('dt', '', label), element('dd', '', value ?? '—'));
      metrics.append(cell);
    }
    summary.append(element('strong', '', '最近 ' + stats.window_seconds + ' 秒 · ' + stats.count + ' / ' + stats.capacity + ' 个样本'), metrics);
    if (stats.average_fraction) summary.append(element('small', '', '均值精确分数 ' + stats.average_fraction));
  }
  const detail = element('details');
  detail.open = expanded;
  detail.append(element('summary', '', '存储快照 · 写入时清理过期样本'), raw);
  summary.append(detail);
  return summary;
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
  let active = nextVariable?.namespace || 'web';
  scope.input.add(new Option(variableScopeLabel(active), active));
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
  const capacity = variableField('input', '最大条数', {type:'number', min:'1', max:'300', value:'100', required:true});
  const duration = variableField('input', '窗口时长（秒）', {type:'number', min:'1', max:'86400', value:'300', required:true});
  const item = variableField('textarea', '单项 JSON 值', {rows:2, maxLength:4096, spellcheck:false, required:true});
  const hint = element('small', 'wide variables-collection-hint');
  const usage = element('div','variables-entry-budget');
  const used = element('meter');
  used.setAttribute('aria-label','当前变量占用字节');
  const bytes = element('small');
  usage.append(bytes,used);
  const popped = element('pre', 'wide variables-json variables-popped');
  popped.setAttribute('aria-live', 'polite');
  popped.hidden = true;
  item.label.classList.add('wide');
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
  form.append(draftBar, writeKey.label, operation.label, type.label, ttl.label, capacity.label, duration.label,
    revision.label, delta.label, usage, hint, item.label, value.label, actions, popped);
  const writer = element('section', 'variables-editor');
  writer.id = 'automation-variable-detail';
  automationScrollRegion(writer, '变量详情和草稿');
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
  const watchNotice = element('p', 'variables-watch-notice danger');
  watchNotice.setAttribute('role', 'status');
  watchNotice.hidden = true;
  const filterHistory = button('仅看选中变量', () => {
    selectedOnly = !selectedOnly;
    if (!changes.length && !observation) void refreshHistory();
    drawHistory(true);
  }, 'quiet');
  const historyBar = row(element('h2', '', '最近变更'), row(filterHistory, refresh));
  const policy = variableField('input', '重启后保留此命名空间历史', {type: 'checkbox'});
  policy.label.classList.add('switch');
  policy.input.setAttribute('role', 'switch');
  policy.input.setAttribute('aria-describedby', 'variables-history-policy-info');
  const policyInfo = element('p', 'description');
  policyInfo.id = 'variables-history-policy-info';
  const policyFeedback = element('p', 'description');
  policyFeedback.setAttribute('role', 'status');
  const policyPanel = element('div', 'variables-history-policy');
  policyPanel.append(policy.label, policyInfo, policyFeedback);
  const historyStatus = element('p', 'description', '点击「刷新历史」读取最近变更。');
  historyStatus.setAttribute('role', 'status');
  const events = element('div', 'variables-history');
  const eventList = element('ol');
  eventList.tabIndex = 0;
  eventList.setAttribute('aria-label', '变量变更记录');
  eventList.hidden = true;
  events.append(eventList);
  const updateHistoryRows = automationRecords(eventList, change => change.sequence ?? JSON.stringify([
    change.revision_text ?? change.revision, change.key, change.operation, change.at
  ]), (change, existing) => {
    if (existing) return existing;
    const item = element('li');
    item.append(element('strong', '', change.key + ' · ' + (variableOperationLabels[change.operation] || change.operation)),
      element('small', '', '修订 ' + (change.revision_text ?? change.revision) + ' · ' + variableDateLabel(change.at)));
    if (change.value) item.append(element('pre', 'variables-json', change.value_omitted ? '此值超过历史记录预算。' :
      (change.value.value_json ?? JSON.stringify(change.value.value))));
    return item;
  });
  log.append(historyBar, policyPanel, historyStatus, events);
  history.append(trend, log, references);
  const shell = element('div', 'variables-shell');
  const views = automationViews(shell, '变量中心视图', [
    ['variable-list', '列表'], ['variable-detail', '详情'], ['variable-history', '历史']
  ], (id, handle) => {
    const target = id === 'variable-list' ? keyList.querySelector('[aria-current=true]') || (keyList.children.length ? keyList.firstElementChild.firstElementChild : handle) :
      id === 'variable-detail' ? selection : handle;
    target.focus({preventScroll:true});
    (id === 'variable-detail' ? writer : id === 'variable-history' ? history : browse).scrollIntoView({block:'start'});
    if (id === 'variable-list' && target !== handle) target.scrollIntoView({block:'nearest'});
  });
  const scopeActions = row(scope.label, lookup, watch, reload, create);
  scopeActions.classList.add('variables-scope');
  shell.append(views.navigation, workspace, history);
  const heading = element('h1', '', '变量中心');
  const settingsLink = button('持久化设置', () => {
    navigate('network');
    document.querySelector('[data-field="variable_persistence"]')?.focus();
  }, 'quiet');
  const scopeSettings = button('命名空间设置', () => {
    navigate('network');
    document.getElementById('add-variable-namespace')?.focus();
  }, 'quiet');
  root.replaceChildren(typeof navigate === 'function' && !readOnlyMode ? row(heading, row(scopeSettings, settingsLink)) : heading, scopeActions, watchNotice, shell);

  let browseVersion = 0;
  let settings;
  let keys = [];
  let shown = 0;
  let selected;
  let latest;
  let editing = false;
  let draftRevision;
  let reading;
  let initializing = false;
  let changes = [];
  let selectedOnly = false;
  let historyGap = false;
  let historyEpoch;
  let historyCursor;
  let historyPruned;
  let historyPersistent;
  let policyVersion = 0;
  let policyWriting = false;
  let policyNeedsReadback = false;
  let observation;
  let historyRead;
  let referenceRead;
  let readback;
  let busy = false;
  signal.addEventListener('abort', () => {
    reading?.abort();
    historyRead?.abort();
    referenceRead?.abort();
    cancelReadback();
  }, {once: true});

  async function request(query, body, requestSignal = signal) {
    if (requestSignal.aborted) throw requestSignal.reason;
    const pending = new AbortController();
    const options = {headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal: pending.signal};
    if (body !== undefined) {
      options.method = 'POST';
      options.headers['Content-Type'] = 'application/json';
      options.body = body;
    }
    const path = query ? '/api/variables?' + new URLSearchParams(query) : '/api/variables';
    const abort = () => pending.abort();
    requestSignal.addEventListener('abort', abort, {once: true});
    // Change streams can long-poll for eight seconds. Writes wait for disk sync.
    const timer = setTimeout(abort, body !== undefined || query?.view === 'changes' ? 15000 : 5000);
    let response, data;
    try {
      response = await fetch(path, options);
      data = await response.json().catch(() => null);
    } catch {
      if (requestSignal.aborted) throw requestSignal.reason;
      if (pending.signal.aborted) throw new Error('变量服务请求超时。');
      throw new Error('无法连接变量服务，请检查工作台连接。');
    } finally {
      clearTimeout(timer);
      requestSignal.removeEventListener('abort', abort);
    }
    if (requestSignal.aborted) throw requestSignal.reason;
    if (!response.ok) {
      const error = new Error(data?.error || '变量服务请求失败。');
      error.status = response.status;
      error.rejected = Boolean(data?.error);
      throw error;
    }
    if (!data || typeof data !== 'object' || Array.isArray(data)) throw new Error('未收到完整的变量服务响应。');
    return data;
  }

  function transient(error) {
    return !error.status || [408, 429, 500, 502, 503, 504].includes(error.status);
  }

  function uncertainWrite(error) {
    return !error.status || !error.rejected && (error.status === 408 || error.status >= 500);
  }

  function validVariable(variable) {
    return variable && Object.hasOwn(variableTypeLabels, variable.type) &&
      /^[0-9]{1,20}$/.test(revisionOf(variable)) && typeof variable.value_json === 'string' && typeof variable.expires_at === 'string';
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

  function showHistoryPolicy() {
    policy.input.checked = historyPersistent === true;
    policy.input.disabled = !canWrite() || !settings?.persistent || historyPersistent === undefined;
    policy.input.setAttribute('aria-disabled', String(policyWriting || policy.input.disabled));
    scope.input.disabled = busy || policyWriting || !settings;
    let note = '正在读取留存设置…';
    if (settings && !settings.persistent) note = '请先开启变量持久化并重启网关。';
    else if (historyPersistent === true) note = '新增记录会写入私有快照，并可能包含已经删除的值。';
    else if (historyPersistent === false) note = '最近变更目前仅存于内存。';
    if (policyInfo.textContent !== note) policyInfo.textContent = note;
  }

  // A read started before a confirmed write or a newer readback cannot
  // overwrite the known setting. Process policy-only observation pages too.
  function readHistoryPolicy(enabled, version) {
    if (version !== policyVersion || policyWriting || typeof enabled !== 'boolean' || historyPersistent === enabled && !policyNeedsReadback) return;
    historyPersistent = enabled;
    policyVersion++;
    policyFeedback.textContent = policyNeedsReadback ? '未收到保存确认，已读回当前留存设置。' : '';
    policyNeedsReadback = false;
    showHistoryPolicy();
  }

  policy.input.onchange = async () => {
    const enabled = policy.input.checked;
    const namespace = active;
    showHistoryPolicy();
    if (policyWriting || policy.input.disabled) return;
    const title = enabled ? '保留变量变更历史' : '关闭变量历史留存';
    const description = enabled ? '以后写入的历史可能包含业务值，删除变量后仍会暂时保留在私有快照中。' :
      '立即从快照移除此命名空间的历史。当前内存中未过期的记录仍可查看。';
    if (!await confirmAction(title, '命名空间「' + namespace + '」。' + description, enabled ? '开启留存' : '关闭留存', !enabled) || signal.aborted || namespace !== active) return;
    policyWriting = true;
    policyVersion++;
    showHistoryPolicy();
    policyFeedback.classList.remove('danger');
    policyFeedback.textContent = '正在保存留存设置…';
    try {
      const result = await request(null, JSON.stringify({operation: 'history_persistence', namespace, enabled}));
      if (signal.aborted) return;
      if (result.namespace !== namespace || result.history_persistent !== enabled) throw new Error('未收到留存设置确认。');
      historyPersistent = enabled;
      policyFeedback.textContent = enabled ? '已开启历史留存。' : '已从快照移除此命名空间的历史。';
    } catch (error) {
      if (!ignored(error) && namespace === active) {
        policyFeedback.classList.add('danger');
        policyNeedsReadback = uncertainWrite(error);
        if (policyNeedsReadback) historyPersistent = undefined;
        policyFeedback.textContent = policyNeedsReadback ? '未收到保存确认，正在读取当前留存设置。' : error.message;
      }
    } finally {
      policyWriting = false;
      policyVersion++;
      if (!signal.aborted) {
        showHistoryPolicy();
        void scheduleReadback({immediate:true});
      }
    }
  };

  function setControls() {
    const writable = canWrite();
    form.hidden = !writable;
    for (const field of form.elements) field.disabled = busy || !writable || Boolean(field.closest('[hidden]'));
    create.hidden = !writable;
    create.disabled = busy;
    read.disabled = busy || !search.value.trim();
    reloadValue.hidden = !selected;
    reloadValue.disabled = busy || Boolean(reading);
    refresh.disabled = Boolean(historyRead) || Boolean(observation);
    watch.textContent = observation ? '停止观察' : '观察变更';
    watch.setAttribute('aria-pressed', String(Boolean(observation)));
    if (observation) watch.title = '变量变更将实时更新';
    else watch.removeAttribute('title');
    showHistoryPolicy();
  }

  function updateFields() {
    const method = operation.input.value;
    const collection = Object.hasOwn(collectionLabels, method);
    const sampling = method === 'window_add';
    const acceptsValue = method === 'set' || method === 'compare_and_swap';
    type.label.hidden = value.label.hidden = !acceptsValue;
    item.label.hidden = !collection || method === 'queue_pop';
    item.input.placeholder = sampling ? '23.65' : '例如 "设备 01"';
    const fixedWindow = sampling && Boolean(latest?.window);
    capacity.label.hidden = item.label.hidden || method === 'set_remove' || fixedWindow;
    duration.label.hidden = !sampling || fixedWindow;
    if (fixedWindow) {
      capacity.input.value = String(latest.window.capacity);
      duration.input.value = String(latest.window.window_seconds);
    }
    usage.hidden = !collection || !latest;
    hint.hidden = !collection;
    hint.textContent = collection ? collectionHints[method] + (latest ? ' 留空修订号可跳过比对。' : ' 单键上限 4 KiB。') : '';
    item.label.classList.toggle('variable-sample', sampling);
    ttl.label.hidden = method === 'delete';
    revision.label.hidden = !collection && method !== 'compare_and_swap';
    revision.input.placeholder = collection ? '可留空，跳过比对' : '';
    delta.label.hidden = method !== 'increment';
    value.input.required = acceptsValue;
    ttl.input.required = method !== 'delete';
    revision.input.required = method === 'compare_and_swap';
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
    if (variable.window && operation.input.value === 'compare_and_swap') operation.input.value = 'window_add';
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
    initializing = Boolean(name);
    writer.scrollTop = 0;
    latest = draftRevision = undefined;
    editing = false;
    writeKey.input.value = name || '';
    operation.input.value = name ? 'compare_and_swap' : 'set';
    ttl.input.value = String(Math.min(3600, Number(ttl.input.max)));
    delta.input.value = '1';
    item.input.value = '';
    popped.hidden = true;
    popped.textContent = '';
    duration.input.value = '300';
    capacity.input.value = '100';
    type.input.value = 'string';
    value.input.value = '""';
    revision.input.value = '';
    current.replaceChildren();
    writeFeedback('');
    updateFields();
    highlightSelected();
    if (!selected) selectedOnly = false;
    drawHistory(selectedOnly);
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
    initializing = false;
    latest = variable;
    updateSelectedRow();
    const card = element('div', 'variables-current');
    const info = (variableTypeLabels[variable.type] || variable.type) + ' · 修订 ' + revisionOf(variable) + ' · 到期 ' + variableDateLabel(variable.expires_at);
    const raw = element('pre', 'variables-json', variable.value_json ?? JSON.stringify(variable.value));
    used.max = settings?.limits.max_entry_bytes || 4096;
    used.value = new TextEncoder().encode(active + selected + raw.textContent).length + 8;
    bytes.textContent = used.value + ' / ' + used.max + ' 字节';
    const expanded = Boolean(current.querySelector('details[open]'));
    card.append(row(element('strong', '', '当前值'), element('span', '', info)),
      variable.window ? variableWindowSummary(variable.window, raw, expanded) : raw);
    current.replaceChildren(card);
    if (updateDraft) loadValue(variable);
    else updateFields();
  }

  async function readCurrent(name, updateDraft = true, reveal = false, watchSignal) {
    if (!name || busy || signal.aborted) return;
    if (updateDraft) {
      if (!await discardDraft()) return;
      resetDraft(name);
    } else if (name !== selected) return;
    if (reveal) views.show('variable-detail', true);
    reading?.abort();
    const pending = new AbortController();
    const abort = () => pending.abort();
    watchSignal?.addEventListener('abort', abort, {once: true});
    reading = pending;
    setControls();
    if (updateDraft) current.replaceChildren(element('p', 'description', '读取中…'));
    try {
      const result = await request({namespace: active, key: name}, undefined, pending.signal);
      if (!validVariable(result.variable)) throw new Error('未收到完整的变量值。');
      if (!pending.signal.aborted) showCurrent(result.variable, initializing && !editing);
    } catch (error) {
      if (!ignored(error) && !pending.signal.aborted) {
        if (error.status === 404) {
          const index = keys.findIndex(entry => entry.key === name);
          if (index !== -1) {
            keys.splice(index, 1);
            showKeys(false, true);
          }
          if (initializing && !editing) revision.input.value = '0';
          initializing = false;
        }
        if (latest && transient(error)) {
          current.querySelector('.danger')?.remove();
          current.append(element('p', 'description danger', '显示上次读取的值。' + error.message));
        } else {
          latest = undefined;
          current.replaceChildren(element('p', 'description danger', error.message));
        }
        updateFields();
        return transient(error);
      }
    } finally {
      watchSignal?.removeEventListener('abort', abort);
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
    const stats = entry.key === selected && latest?.window;
    select.querySelector('.variable-type').textContent = stats ? '窗口' : variableTypeLabels[entry.type] || entry.type;
    const summary = select.querySelector('.variable-preview');
    summary.textContent = entry.preview || '—';
    if (stats) summary.textContent = stats.clock_skew ? '时钟异常' : stats.count + ' 个样本';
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
          drawHistory(true);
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

  async function browseKeys(showLoading = true, requestSignal = signal) {
    const generation = ++browseVersion;
    const namespace = active;
    const policyAtRead = policyVersion;
    const before = latest;
    if (showLoading) keyStatus.textContent = '正在读取变量列表…';
    try {
      const [info, listing] = await Promise.all([
        request({view: 'namespaces'}, undefined, requestSignal),
        request({view: 'keys', namespace, preview: '1'}, undefined, requestSignal)
      ]);
      if (requestSignal.aborted || generation !== browseVersion) return;
      if (!Array.isArray(info.namespaces) || !info.limits || !Array.isArray(listing.keys)) throw new Error('未收到完整的变量列表。');
      settings = info;
      scope.input.replaceChildren(...info.namespaces.map(item => new Option(variableScopeLabel(item.namespace), item.namespace)));
      scope.input.value = namespace;
      const grant = settings.namespaces.find(item => item.namespace === namespace);
      readHistoryPolicy(grant?.history_persistent, policyAtRead);
      const max = settings.limits.max_ttl_seconds;
      ttl.input.max = String(max);
      quota.textContent = (grant?.entries || 0) + ' 项 · ' + ((grant?.bytes || 0) / 1024).toFixed(1) + ' KiB · 全局上限 ' + settings.limits.max_entries + ' 项 / ' + (settings.limits.max_bytes / 1024) + ' KiB · ' + (settings.persistent ? '快照持久化已开启' : '当前仅存于内存');
      keys = listing.keys;
      showKeys(false, true);
      if (latest !== before) updateSelectedRow();
      updateFields();
    } catch (error) {
      if (!requestSignal.aborted && !ignored(error) && generation === browseVersion) {
        keyStatus.textContent = error.message;
        return transient(error);
      }
    } finally {
      if (!signal.aborted) setControls();
    }
  }

  function renderHistory(result, replace) {
    const bound = settings?.limits.history_entries ?? 128;
    const reset = Boolean(result.reset || historyEpoch !== undefined && historyEpoch !== result.epoch);
    if (reset) updateHistoryRows([]);
    historyEpoch = result.epoch;
    historyCursor = result.cursor;
    historyPruned = result.pruned;
    const retained = replace || result.gap || reset ? result.changes : [...changes, ...result.changes];
    const pruned = result.pruned === undefined ? undefined : BigInt(result.pruned);
    changes = bound > 0 ? retained.filter(change => pruned === undefined || BigInt(change.sequence) > pruned).slice(-bound) : [];
    historyGap = Boolean(result.gap || reset || (!replace && historyGap));
    drawHistory();
  }

  function drawHistory(resetScroll = false) {
    filterHistory.disabled = !selected;
    filterHistory.setAttribute('aria-pressed', String(selectedOnly));
    const records = selectedOnly ? changes.filter(change => change.key === selected) : changes;
    drawTrend();
    const status = historyGap ? '部分记录已过期、超出容量或来自重启前。下方显示当前保留的记录。' :
      records.length ? '最近 ' + records.length + ' 条' : '当前没有保留的历史记录。';
    historyStatus.classList.toggle('danger', Boolean(historyGap));
    historyStatus.textContent = status + (observation && watchNotice.hidden ? ' · 正在观察' : '');
    if (resetScroll) eventList.scrollTop = 0;
    updateHistoryRows(records.slice().reverse());
    eventList.hidden = records.length === 0;
  }

  function drawTrend() {
    const points = [];
    for (const item of changes) {
      if (!selected || item.key !== selected || item.value_omitted || !item.value) continue;
      const raw = item.value.value_json;
      if (item.value.type === 'number') points.push({at: Date.parse(item.at), value: raw ?? String(item.value.value)});
      // Draw the last exact sample of each committed, canonical window.
      // The chart covers retained writes, independently of the live interval.
      if (item.operation === 'window_add' && raw) {
        const sample = raw.slice(Math.max(raw.lastIndexOf(','), raw.lastIndexOf('[')) + 1, -2);
        if (sample) points.push({at: Date.parse(item.at), value: sample});
      }
    }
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
      for (const [i, client] of [config?.mqtt, ...(config?.mqtt_clients || [])].entries()) {
        for (const [j, input] of (client?.variable_inputs || []).entries()) {
          if (input.namespace !== active || input.key !== name) continue;
          const label = 'MQTT · ' + client.client_id + ' / ' + input.id + (client.disabled ? ' · 配置已暂停' : ' · 变量直写');
          groups.push(button(label, () => {
            navigate('network');
            const container = i ? page.querySelectorAll('.mqtt-client')[i - 1] : page;
            container.querySelectorAll('.mqtt-variable-inputs [data-field=key]')[j]?.focus();
          }, 'quiet'));
        }
      }
      for (const [index, source] of (config?.sources || []).entries()) {
        for (const [itemIndex, item] of (source.virtual_source?.playlist || []).entries()) {
          if (!item.condition || !appearanceConditionShape(item.condition).keys.has(binding)) continue;
          groups.push(button(source.id + ' · 节目 ' + (itemIndex + 1) + ' · 播放条件', () => {
            openChannelItem(index, itemIndex);
            const details = page.querySelector('.channel-condition');
            if (!details) return;
            details.open = true;
            [...details.querySelectorAll('[data-field=key]')].find(input => input.value === binding)?.focus();
          }, 'quiet'));
        }
      }
      for (const [index, filter] of (config?.filters || []).entries()) {
        const enhancement = filter.enhancement;
        const environmentBinding = enhancement?.environments?.find(item => item.variable === binding);
        if (environmentBinding || enhancement?.environment?.variable === binding) {
          groups.push(button(filter.id + ' · 画质增强 · 环境辅助', () => {
            filterIndex = index;
            navigate('enhancement', sourceIndex);
            const fields = page.querySelector('.enhancement-card [data-enhancement=environment]');
            const fieldName = environmentBinding?.kind || 'variable';
            const field = Array.from(fields?.querySelectorAll('input[data-field]') || []).find(input => input.dataset.field === fieldName);
            const details = field?.closest('details');
            if (details) details.open = true;
            field?.focus();
          }, 'quiet'));
        }
        function addRule(rule, label, kind, scene, layerIndex) {
          if (!rule?.variable || !appearanceConditionShape(rule.variable).keys.has(binding)) return;
          groups.push(button(label + ' · 出现规则 ' + rule.id,
            () => openAppearanceReference(index, kind, scene, layerIndex, rule.id, binding), 'quiet'));
        }
        function addLayers(layers, label, kind, scene) {
          for (const [layerIndex, layer] of (layers || []).entries()) {
            const name = filter.id + ' · ' + label + ' · 第 ' + (layerIndex + 1) + ' 层';
            addRule(layer.appearance, name, kind, scene, layerIndex);
            if (layer.data?.variable !== binding && layer.widget?.variable !== binding) continue;
            groups.push(button(name, () => openLayerReference(index, kind, scene, layerIndex), 'quiet'));
          }
        }
        addRule(filter.appearance, filter.id + ' · 模板', 'filter');
        addLayers(filter.layers, '滤镜图层', 'filter');
        (filter.scenes || []).forEach((scene, i) => addLayers(scene.layers, '定时场景 ' + (i + 1), 'schedule', i));
        (filter.director_scenes || []).forEach(scene => {
          addRule(scene.appearance, filter.id + ' · ' + (scene.name || scene.id), 'director', scene);
          addLayers(scene.layers, scene.name || scene.id, 'director', scene);
        });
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
      const items = (result.workflows || []).map(ref => {
        const link = button('', () => openWorkflowReference(ref.id, ref.node_id), 'quiet variable-workflow-reference');
        const access = {read_write: '读写', write: '写入'}[ref.access];
        if (access) link.append(element('span', 'variable-reference-access', access));
        link.append(element('span', '', '工作流 · ' + (ref.name || ref.id) + ' / ' + ref.node_id));
        return link;
      });
      workflowLinks.replaceChildren(...(items.length ? items : [element('p', 'description', '没有已保存的工作流节点固定引用此变量。')]));
    } catch (error) {
      if (!ignored(error)) workflowLinks.replaceChildren(element('p', 'description danger', error.message));
    } finally {
      if (referenceRead === pending) referenceRead = undefined;
    }
  }

  async function refreshHistory() {
    if (observation || historyRead) return;
    const pending = new AbortController();
    const namespace = active;
    const policyAtRead = policyVersion;
    historyRead = pending;
    setControls();
    historyStatus.textContent = '正在读取历史…';
    try {
      const result = await observationPage({view: 'changes', namespace}, pending.signal);
      if (!pending.signal.aborted) {
        readHistoryPolicy(result.history_persistent, policyAtRead);
        renderHistory(result, true);
      }
    } catch (error) {
      if (!pending.signal.aborted && !ignored(error)) {
        historyStatus.textContent = error.message;
        return transient(error);
      }
    } finally {
      if (historyRead === pending) historyRead = undefined;
      if (!signal.aborted) setControls();
    }
  }

  function stopWatching() {
    watchNotice.hidden = true;
    watchNotice.textContent = '';
    if (!observation) return;
    observation.abort();
    observation = undefined;
    cancelReadback();
    historyStatus.textContent = '观察已停止。';
    setControls();
  }

  function cancelReadback() {
    readback?.controller.abort();
    readback = undefined;
  }

  // Acknowledging a changes cursor cannot guarantee that the list and detail
  // requests succeeded. Keep one coalesced readback, retry only GETs and keep
  // edits independent from the current value returned by the gateway.
  async function scheduleReadback({detail = false, history = false, immediate = false}) {
    if (signal.aborted || busy) return;
    if (readback) {
      readback.detail ||= detail;
      readback.history ||= history;
      readback.list = true;
      return;
    }
    const job = {controller: new AbortController(), list:true, detail, history};
    readback = job;
    const readSignal = job.controller.signal;
    let retries = 0;
    let delay = immediate ? 0 : 0.35;
    try {
      do {
        if (delay) await waitForRetry(readSignal, delay);
        if (readSignal.aborted) return;
        const list = job.list;
        const refreshValue = job.detail && selected;
        const refreshLog = job.history;
        job.list = job.history = false;
        job.detail = Boolean(refreshValue && reading);
        const [listFailed, detailFailed, historyFailed] = await Promise.all([
          list ? browseKeys(false, readSignal) : undefined,
          refreshValue && !reading ? readCurrent(selected, false, false, readSignal) : undefined,
          refreshLog ? refreshHistory() : undefined
        ]);
        if (readSignal.aborted) return;
        if (listFailed || detailFailed || historyFailed) {
          if (retries >= 4) break;
          delay = 2 ** retries++;
          job.list ||= listFailed;
          job.detail ||= detailFailed;
          job.history ||= historyFailed;
        } else {
          retries = 0;
          delay = 0.35;
        }
      } while (job.list || job.detail || job.history);
    } finally {
      if (readback === job) {
        readback = undefined;
        if (policyNeedsReadback) policyFeedback.textContent = '无法确认留存设置，请刷新列表。';
      }
    }
  }

  function waitForRetry(watchSignal, seconds) {
    return new Promise(resolve => {
      const timer = setTimeout(finish, seconds * 1000);
      function finish() {
        clearTimeout(timer);
        watchSignal.removeEventListener('abort', finish);
        resolve();
      }
      watchSignal.addEventListener('abort', finish, {once: true});
    });
  }

  async function observationPage(query, watchSignal) {
    const page = await request(query, undefined, watchSignal);
    const validCursor = value => typeof value === 'string' && /^[0-9]{1,20}$/.test(value) && BigInt(value) < (1n << 64n);
    if (typeof page?.epoch !== 'string' || !page.epoch || !validCursor(page.cursor) ||
        !Array.isArray(page.changes) || page.changes.some(change => change?.namespace !== query.namespace)) {
      throw new Error('未收到完整的变量变更记录。');
    }
    // The retained suffix is contiguous within its own namespace. A valid
    // JSON response with missing rows must not advance the resume cursor.
    if (page.pruned !== undefined) {
      if (!validCursor(page.pruned)) throw new Error('未收到完整的变量变更记录。');
      const reset = page.reset || page.gap || query.epoch !== page.epoch || query.after === undefined;
      const start = BigInt(reset ? page.pruned : query.after);
      if (start < BigInt(page.pruned) || start + BigInt(page.changes.length) !== BigInt(page.cursor) ||
          page.changes.some((change, index) => change.sequence !== String(start + BigInt(index + 1)))) {
        throw new Error('变量变更序号不连续。');
      }
    }
    return page;
  }

  async function observe() {
    if (observation) return stopWatching();
    historyRead?.abort();
    historyRead = undefined;
    const watcher = new AbortController();
    observation = watcher;
    const close = () => watcher.abort();
    signal.addEventListener('abort', close, {once: true});
    const namespace = active;
    let query = {view: 'changes', namespace};
    if (historyEpoch && historyCursor !== undefined) Object.assign(query, {epoch: historyEpoch, after: historyCursor});
    let retries = 0;
    let firstPage = true;
    watchNotice.hidden = true;
    setControls();
    historyStatus.textContent = '正在连接变更观察…';
    try {
      while (!watcher.signal.aborted) {
        const policyAtRead = policyVersion;
        // A policy-only change between polls leaves the cursor unchanged.
        // Don't keep sending a stale comparison while a save is in flight.
        if (query.wait && !policyWriting && typeof historyPersistent === 'boolean') {
          query.history_persistent = String(historyPersistent);
        } else {
          delete query.history_persistent;
        }
        let result;
        try {
          result = await observationPage(query, watcher.signal);
        } catch (error) {
          if (watcher.signal.aborted) return;
          if (!transient(error) || retries >= 4) throw error;
          const seconds = 2 ** retries++;
          watchNotice.hidden = false;
          watchNotice.textContent = error.message + ' ' + seconds + ' 秒后重连（' + retries + '/4）。';
          historyStatus.textContent = '观察暂停，等待重连。';
          await waitForRetry(watcher.signal, seconds);
          continue;
        }
        if (watcher.signal.aborted) return;
        readHistoryPolicy(result.history_persistent, policyAtRead);
        const initial = firstPage;
        const replace = query.after === undefined;
        firstPage = false;
        // Resume with the last acknowledged cursor, scoped to this namespace.
        query = {view: 'changes', namespace, epoch: result.epoch, after: result.cursor, wait: '1'};
        const changed = result.changes.length > 0 || result.gap;
        if (initial || retries || changed || result.pruned !== historyPruned) {
          const refreshAll = initial || retries > 0 || result.gap;
          retries = 0;
          watchNotice.hidden = true;
          watchNotice.textContent = '';
          renderHistory(result, replace);
          if (refreshAll || changed) {
            const detail = refreshAll || result.changes.some(change => change.key === selected);
            void scheduleReadback({detail, immediate:initial});
          }
        }
      }
    } catch (error) {
      if (!watcher.signal.aborted && !ignored(error)) {
        watchNotice.hidden = false;
        watchNotice.textContent = '观察已中断。' + error.message + ' 可点击「观察变更」重新连接。';
        historyStatus.textContent = '观察已停止。';
      }
    } finally {
      signal.removeEventListener('abort', close);
      if (observation === watcher) {
        watcher.abort();
        observation = undefined;
        cancelReadback();
      }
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
    const collection = Object.hasOwn(collectionLabels, method);
    const checkRevision = method === 'compare_and_swap' || (collection && revision.input.value.trim());
    const expected = checkRevision ? ',"expected_revision":' + integer(revision.input, false, 0n, (1n << 64n) - 1n, '期望修订号') : '';
    if (method === 'queue_pop') return prefix + expected + '}';
    const raw = (collection ? item : value).input.value.trim();
    let parsed;
    try { parsed = JSON.parse(raw); } catch { throw new Error('JSON 值无法解析。'); }
    const actualType = parsed === null ? 'null' : Array.isArray(parsed) ? 'array' : typeof parsed === 'boolean' ? 'bool' : typeof parsed;
    if (!collection && actualType !== type.input.value) throw new Error('JSON 值与所选类型不匹配。');
    if (method === 'window_add' && actualType !== 'number') throw new Error('时间窗口只接受数值。');
    if (['set_add','set_remove'].includes(method) && ['array','object'].includes(actualType)) throw new Error('集合成员须为单个标量。');
    let limits = '';
    if (collection && method !== 'set_remove') limits += ',"capacity":' + integer(capacity.input, false, 1n, 300n, '最大条数');
    if (method === 'window_add') limits += ',"window_seconds":' + integer(duration.input, false, 1n, 86400n, '窗口时长');
    return prefix + ',"type":' + JSON.stringify(actualType) + ',"value":' + raw + expected + limits + '}';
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
    cancelReadback();
    reading?.abort();
    initializing = false;
    busy = true;
    popped.hidden = true;
    popped.textContent = '';
    setControls();
    writeFeedback('正在提交…');
    try {
      const result = await request(null, body);
      if (signal.aborted) return;
      const collection = Object.hasOwn(collectionLabels, method);
      if (collection && typeof result.applied !== 'boolean') throw new Error('未收到操作结果。');
      if (collection && !result.applied && !result.variable) {
        writeFeedback('变量不存在或已过期。');
        return;
      }
      if (method === 'delete' ? typeof result.deleted !== 'boolean' : !validVariable(result.variable)) {
        throw new Error('未收到完整的提交结果。');
      }
      if (method === 'delete') {
        resetDraft();
        writeFeedback(result.deleted ? '变量已删除。' : '变量不存在或已过期。');
      } else {
        const newSelection = selected !== name;
        selected = name;
        showCurrent(result.variable, true);
        highlightSelected();
        if (newSelection) void drawReferences(name);
        if (method === 'queue_pop' && result.applied) {
          if (typeof result.popped_json !== 'string') throw new Error('未收到队首内容。');
          popped.textContent = result.popped_json;
          popped.hidden = false;
          writeFeedback('已取出队首。');
        } else if (collection && !result.applied) {
          writeFeedback({queue_pop:'队列为空。',set_add:'集合中已有该值。',set_remove:'集合中没有该值。'}[method] || '内容未变化。');
        } else writeFeedback(method === 'increment' ? '计数已原子更新。' : '变量已写入。');
      }
      if (result.overlay?.error) writeFeedback('变量操作已完成。' + result.overlay.error, true);
    } catch (error) {
      if (ignored(error)) return;
      const conflict = method === 'compare_and_swap' && error.status === 409;
      if (conflict || uncertainWrite(error)) {
        writeFeedback(conflict ? '修订号已变化，操作未写入。请检查当前值后再提交。' :
          error.message + ' 未收到提交确认，请核对当前值后再操作。', true);
        if (selected !== name) {
          selected = name;
          updateFields();
          highlightSelected();
          void drawReferences(name);
        }
      } else writeFeedback(error.message, true);
    } finally {
      busy = false;
      if (!signal.aborted) {
        setControls();
        // Changes may have arrived while the POST response was in flight.
        if (!observation) {
          historyRead?.abort();
          historyRead = undefined;
        }
        void scheduleReadback({detail:true, history:!observation, immediate:true});
      }
    }
  };

  scope.input.onchange = async () => {
    const next = scope.input.value;
    scope.input.value = active;
    if (!await discardDraft()) return;
    stopWatching();
    cancelReadback();
    active = scope.input.value = next;
    historyRead?.abort();
    historyRead = undefined;
    changes = keys = [];
    historyGap = false;
    historyEpoch = undefined;
    historyCursor = undefined;
    historyPruned = undefined;
    historyPersistent = undefined;
    policyNeedsReadback = false;
    policyVersion++;
    policyFeedback.textContent = '';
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
    popped.hidden = true;
    writeFeedback('');
    updateFields();
  };
  operation.input.onchange = () => {
    if (operation.input.value === 'window_add') {
      capacity.input.value = String(latest?.window?.capacity ?? 300);
      duration.input.value = String(latest?.window?.window_seconds ?? 300);
    }
    updateFields();
  };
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
