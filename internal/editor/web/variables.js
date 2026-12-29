'use strict';

let variablesSession;

const variableScopeLabels = {web: '通用', camera: '摄像机', business: '业务'};
const variableTypeLabels = {string: '字符串', number: '数值', bool: '布尔值', object: '对象', array: '数组', null: '空值'};
const variableOperationLabels = {set: '设置值', compare_and_swap: '按修订号更新', increment: '原子计数', delete: '删除', expire: '到期'};
const variableDate = new Intl.DateTimeFormat('zh-CN', {dateStyle: 'short', timeStyle: 'medium', hour12: false});

function closeVariables() {
  variablesSession?.abort();
  variablesSession = undefined;
}

function variableDateLabel(value) {
  const date = new Date(value);
  return value && Number.isFinite(date.getTime()) ? variableDate.format(date) : '—';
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
  const node = variablesElement;
  const control = variablesControl;
  const scope = control('select', '命名空间');
  scope.input.add(new Option('通用 · web', 'web'));
  const reload = variablesButton('刷新列表');
  const quota = node('p', 'description', '正在读取容量…');
  quota.setAttribute('role', 'status');

  const key = control('input', '要读取的变量名', {placeholder: '例如 sensor.temperature', maxLength: 128, required: true});
  const read = variablesButton('读取变量', 'secondary', 'submit');
  const lookup = node('form', 'variables-inline');
  lookup.append(key.label, read);
  const keyList = node('ul', 'variables-keys');
  const nextKeys = variablesButton('显示更多');
  nextKeys.hidden = true;
  keyList.setAttribute('aria-label', '当前变量');
  const keyStatus = node('p', 'description', '正在读取变量列表…');
  keyStatus.setAttribute('role', 'status');
  const current = node('div', 'variables-result');
  current.setAttribute('aria-live', 'polite');
  const browse = node('section', 'panel variables-browser');
  browse.append(node('h2', '', '当前变量'), lookup, current, keyStatus, keyList, nextKeys);

  const operation = control('select', '变量操作');
  for (const [id, label] of Object.entries(variableOperationLabels)) {
    if (id !== 'expire') operation.input.add(new Option(label, id));
  }
  const writeKey = control('input', '写入变量名', {maxLength: 128, required: true, placeholder: 'sensor.temperature'});
  const type = control('select', 'JSON 类型');
  for (const [id, label] of Object.entries(variableTypeLabels)) type.input.add(new Option(label, id));
  const value = control('textarea', '变量 JSON 值', {rows: 5, maxLength: 4096, spellcheck: false, value: '""'});
  const ttl = control('input', '有效期（秒）', {type: 'number', min: '1', max: '86400', step: '1', value: '3600'});
  const revision = control('input', '期望修订号', {inputMode: 'numeric', maxLength: 20});
  const delta = control('input', '计数器增量', {inputMode: 'numeric', maxLength: 20, value: '1'});
  value.label.classList.add('variables-wide');
  const submit = variablesButton('设置值', 'primary', 'submit');
  const feedback = node('p', 'description variables-feedback');
  feedback.setAttribute('role', 'status');
  const form = node('form', 'grid variables-form');
  form.append(operation.label, writeKey.label, type.label, ttl.label, value.label, revision.label, delta.label, node('div', 'variables-wide variables-actions'));
  form.lastChild.append(submit, feedback);
  const writer = node('section', 'panel');
  writer.append(node('h2', '', '写入变量'), form);
  const workspace = node('div', 'variables-workspace');
  workspace.append(browse, writer);

  const history = node('section', 'panel');
  const historyBar = node('div', 'row');
  const historyActions = node('div', 'variables-inline');
  const refresh = variablesButton('刷新历史');
  const watch = variablesButton('观察变更');
  watch.setAttribute('aria-pressed', 'false');
  historyActions.append(refresh, watch);
  historyBar.append(node('h2', '', '变更记录'), historyActions);
  const historyStatus = node('p', 'description', '点击「刷新历史」读取最近变更。');
  historyStatus.setAttribute('role', 'status');
  const events = node('div', 'variables-history');
  history.append(historyBar, historyStatus, events);

  const intro = node('section', 'panel variables-scope');
  const scopeActions = node('div', 'variables-inline');
  scopeActions.append(scope.label, reload);
  intro.append(scopeActions, quota);
  root.replaceChildren(node('h1', '', '变量中心'), intro, workspace, history);

  let active = nextVariable?.namespace || scope.input.value;
  let scopeVersion = 0;
  let browseVersion = 0;
  let readVersion = 0;
  let settings;
  let selected;
  let changes = [];
  let observation;
  let historyRead;
  let busy = false;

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

  function setControls() {
    const grant = settings?.namespaces.find(item => item.namespace === active);
    for (const field of form.elements) field.disabled = busy || Boolean(grant && !(grant.access & 2));
    scope.input.disabled = busy;
    refresh.disabled = Boolean(historyRead) || Boolean(observation);
    watch.textContent = observation ? '停止观察' : '观察变更';
    watch.setAttribute('aria-pressed', String(Boolean(observation)));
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
  }

  function showCurrent(variable, name, updateDraft) {
    selected = name;
    const card = node('div', 'history-entry');
    const raw = variable.value_json ?? JSON.stringify(variable.value);
    const exact = variable.revision_text ?? String(variable.revision);
    card.append(node('strong', '', name), node('p', 'description', (variableTypeLabels[variable.type] || variable.type) + ' · 修订 ' + exact + ' · 到期 ' + variableDateLabel(variable.expires_at)), node('pre', 'variables-json', raw));
    current.replaceChildren(card);
    if (updateDraft && !busy) {
      writeKey.input.value = name;
      type.input.value = variable.type;
      revision.input.value = exact;
      value.input.value = raw;
    }
  }

  async function readCurrent(name, updateDraft = true) {
    const expected = ++readVersion;
    const namespace = active;
    key.input.value = name;
    selected = name;
    read.disabled = true;
    current.replaceChildren(node('p', 'description', '读取中…'));
    try {
      const result = await request({namespace, key: name});
      if (!signal.aborted && expected === readVersion) showCurrent(result.variable, name, updateDraft);
    } catch (error) {
      if (!ignored(error) && expected === readVersion) current.replaceChildren(node('p', 'description danger', error.message));
    } finally {
      if (!signal.aborted && expected === readVersion) read.disabled = false;
    }
  }

  async function browseKeys(showLoading = true) {
    const generation = ++browseVersion;
    const namespace = active;
    if (showLoading) keyStatus.textContent = '正在读取变量列表…';
    try {
      const [info, listing] = await Promise.all([request({view: 'namespaces'}), request({view: 'keys', namespace})]);
      if (signal.aborted || generation !== browseVersion) return;
      settings = info;
      scope.input.replaceChildren(...info.namespaces.map(item => new Option((variableScopeLabels[item.namespace] || item.namespace) + ' · ' + item.namespace, item.namespace)));
      scope.input.value = namespace;
      const grant = settings.namespaces.find(item => item.namespace === namespace);
      const max = settings.limits.max_ttl_seconds;
      ttl.input.max = String(max);
      quota.textContent = (grant?.entries || 0) + ' 项 · ' + ((grant?.bytes || 0) / 1024).toFixed(1) + ' KiB · 全局上限 ' + settings.limits.max_entries + ' 项 / ' + (settings.limits.max_bytes / 1024) + ' KiB · ' + (settings.persistent ? '快照持久化已开启' : '当前仅存于内存');
      keyStatus.textContent = listing.keys.length ? listing.keys.length + ' 个变量' : '当前命名空间没有变量。';
      let shown = 0;
      const appendKeys = () => {
        const batch = listing.keys.slice(shown, shown + 32);
        for (const entry of batch) {
          const button = variablesButton(entry.key, 'quiet');
          button.onclick = () => readCurrent(entry.key);
          const item = node('li');
          item.append(button, node('small', '', (variableTypeLabels[entry.type] || entry.type) + ' · 到期 ' + variableDateLabel(entry.expires_at)));
          keyList.append(item);
        }
        shown += batch.length;
        nextKeys.hidden = shown >= listing.keys.length;
      };
      nextKeys.onclick = appendKeys;
      keyList.replaceChildren();
      appendKeys();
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
    const status = result.gap ? '部分记录已过期、超出容量或来自重启前。下方显示当前保留的记录。' :
      changes.length ? '最近 ' + changes.length + ' 条' : '当前没有保留的历史记录。';
    historyStatus.classList.toggle('danger', Boolean(result.gap));
    historyStatus.textContent = status + (observation ? ' · 正在观察' : '');
    const list = node('ol');
    for (const change of changes.slice().reverse()) {
      const item = node('li');
      item.append(node('strong', '', change.key + ' · ' + (variableOperationLabels[change.operation] || change.operation)),
        node('small', '', ' · 修订 ' + (change.revision_text ?? change.revision) + ' · ' + variableDateLabel(change.at)));
      if (change.value) item.append(node('pre', 'variables-json', change.value_omitted ? '此值超过历史记录预算。' :
        (change.value.value_json ?? JSON.stringify(change.value.value))));
      list.append(item);
    }
    events.replaceChildren(list);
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
      let lastRefresh = 0;
      while (!watcher.signal.aborted) {
        result = await request({view: 'changes', namespace, epoch: result.epoch, after: result.cursor, wait: '1'}, undefined, watcher.signal);
        if (watcher.signal.aborted) return;
        if (result.changes.length || result.gap) {
          renderHistory(result, false);
          if (Date.now() - lastRefresh > 1000) {
            lastRefresh = Date.now();
            await browseKeys(false);
          }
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
    if (method === 'delete' && !confirm('删除变量「' + name + '」？')) return;
    let body;
    try { body = writeBody(method, name, active); }
    catch (error) { return writeFeedback(error.message, true); }
    busy = true;
    setControls();
    writeFeedback('正在提交…');
    try {
      const result = await request(null, body);
      if (signal.aborted) return;
      ++readVersion;
      read.disabled = false;
      if (method === 'delete') {
        writeFeedback(result.deleted ? '变量已删除。' : '变量不存在或已过期。');
        if (selected === name) current.replaceChildren(node('p', 'description', '变量不存在或已过期。'));
      } else {
        writeFeedback(method === 'increment' ? '计数已原子更新。' : '变量已写入。');
        busy = false;
        key.input.value = name;
        showCurrent(result.variable, name, true);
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
        await readCurrent(name);
      } else writeFeedback(error.message, true);
    } finally {
      busy = false;
      if (!signal.aborted) setControls();
    }
  };

  scope.input.onchange = () => {
    stopWatching();
    active = scope.input.value;
    ++scopeVersion;
    ++readVersion;
    historyRead = undefined;
    selected = undefined;
    changes = [];
    key.input.value = '';
    read.disabled = false;
    form.reset();
    ttl.input.value = '3600';
    delta.input.value = '1';
    value.input.value = '""';
    updateFields();
    current.replaceChildren();
    keyList.replaceChildren();
    nextKeys.hidden = true;
    nextKeys.onclick = null;
    events.replaceChildren();
    historyStatus.classList.remove('danger');
    historyStatus.textContent = '点击「刷新历史」读取最近变更。';
    writeFeedback('');
    void browseKeys();
  };
  reload.onclick = () => browseKeys();
  lookup.onsubmit = event => { event.preventDefault(); void readCurrent(key.input.value); };
  operation.input.onchange = updateFields;
  refresh.onclick = refreshHistory;
  watch.onclick = observe;
  updateFields();
  void browseKeys();
  if (nextVariable) {
    writeKey.input.value = nextVariable.key;
    void readCurrent(nextVariable.key);
    key.input.focus();
  }
}

function variablesElement(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function variablesControl(tag, text, options = {}) {
  const label = variablesElement('label');
  const input = variablesElement(tag);
  Object.assign(input, options);
  input.autocomplete = 'off';
  input.setAttribute('aria-label', text);
  label.append(variablesElement('span', '', text), input);
  return {label, input};
}

function variablesButton(text, className = 'quiet', type = 'button') {
  const button = variablesElement('button', className, text);
  button.type = type;
  return button;
}
