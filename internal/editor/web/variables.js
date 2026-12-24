'use strict';

let variablesSession;

function closeVariables() {
  variablesSession?.abort();
  variablesSession = undefined;
}

function renderVariables() {
  closeVariables();
  const controller = new AbortController();
  variablesSession = controller;
  const signal = controller.signal;
  const root = document.getElementById('page');
  root.replaceChildren();

  const heading = document.createElement('div');
  heading.className = 'row';
  const title = document.createElement('div');
  title.append(variablesElement('h1', '', '变量中心'));
  title.append(variablesElement('p', 'description', '为工作流、动态文字和外部联动保存有类型的短期数据。'));
  heading.append(title);
  root.append(heading);

  const limits = variablesElement('p', 'description',
    '当前工作台使用 editor 权限访问 web 命名空间。数据仅驻留内存，网关重启后清空。单项最多 4 KiB、有效期最长 24 小时，容量上限 2048 项和 1 MiB。历史最多保留 128 条、24 小时。');
  root.append(limits);

  const access = variablesElement('section', 'panel');
  access.append(variablesElement('h2', '', '读取与历史'));
  access.append(variablesElement('p', 'description', '按键读取当前值。刷新历史为手动操作，不会在后台轮询。过期值会被回收，容量满时新写入会返回拒绝状态。'));
  const readForm = document.createElement('form');
  readForm.className = 'row';
  const keyLabel = variablesLabel('变量名');
  const keyInput = document.createElement('input');
  keyInput.name = 'key';
  keyInput.autocomplete = 'off';
  keyInput.maxLength = 128;
  keyInput.placeholder = '例如 sensor.temperature';
  keyInput.setAttribute('aria-label', '要读取的变量名');
  keyLabel.append(keyInput);
  const getButton = document.createElement('button');
  getButton.type = 'submit';
  getButton.className = 'primary';
  getButton.textContent = '读取变量';
  readForm.append(keyLabel, getButton);
  access.append(readForm);

  const valueState = variablesElement('div', 'variables-result');
  valueState.setAttribute('aria-live', 'polite');
  access.append(valueState);

  const historyTools = document.createElement('div');
  historyTools.className = 'row';
  const afterLabel = variablesLabel('从 revision 开始');
  const afterInput = document.createElement('input');
  afterInput.type = 'number';
  afterInput.min = '0';
  afterInput.step = '1';
  afterInput.value = '0';
  afterInput.inputMode = 'numeric';
  afterInput.setAttribute('aria-label', '历史起始 revision');
  afterLabel.append(afterInput);
  const refreshHistory = document.createElement('button');
  refreshHistory.type = 'button';
  refreshHistory.textContent = '刷新历史';
  historyTools.append(afterLabel, refreshHistory);
  access.append(historyTools);

  const historyState = variablesElement('div', 'variables-history');
  historyState.setAttribute('aria-live', 'polite');
  access.append(historyState);
  root.append(access);

  const editor = variablesElement('section', 'panel');
  editor.append(variablesElement('h2', '', '写入变量'));
  editor.append(variablesElement('p', 'description', 'JSON 值会先按所选类型校验。CAS 仅在 revision 匹配时写入。计数器增量为有符号 64 位整数。'));
  const form = document.createElement('form');
  form.className = 'grid';
  const operationLabel = variablesLabel('操作');
  const operationInput = document.createElement('select');
  operationInput.setAttribute('aria-label', '变量操作');
  for (const [value, label] of [
    ['set', '设置值'], ['compare_and_swap', '按 revision 更新'], ['increment', '原子计数'], ['delete', '删除']
  ]) operationInput.add(new Option(label, value));
  operationLabel.append(operationInput);

  const writeKeyLabel = variablesLabel('变量名');
  const writeKey = document.createElement('input');
  writeKey.autocomplete = 'off';
  writeKey.maxLength = 128;
  writeKey.required = true;
  writeKey.setAttribute('aria-label', '写入变量名');
  writeKeyLabel.append(writeKey);

  const typeLabel = variablesLabel('JSON 类型');
  const typeInput = document.createElement('select');
  typeInput.setAttribute('aria-label', 'JSON 类型');
  for (const type of ['string', 'number', 'bool', 'object', 'array', 'null']) typeInput.add(new Option(type, type));
  typeLabel.append(typeInput);

  const jsonLabel = variablesLabel('JSON 值');
  const jsonInput = document.createElement('textarea');
  jsonInput.rows = 5;
  jsonInput.spellcheck = false;
  jsonInput.autocomplete = 'off';
  jsonInput.value = '""';
  jsonInput.setAttribute('aria-label', '变量 JSON 值');
  jsonLabel.append(jsonInput);

  const ttlLabel = variablesLabel('有效期 · 秒');
  const ttlInput = document.createElement('input');
  ttlInput.type = 'number';
  ttlInput.min = '1';
  ttlInput.max = '86400';
  ttlInput.step = '1';
  ttlInput.value = '3600';
  ttlInput.required = true;
  ttlInput.setAttribute('aria-label', '有效期秒数');
  ttlLabel.append(ttlInput);

  const revisionLabel = variablesLabel('期望 revision');
  const revisionInput = document.createElement('input');
  revisionInput.type = 'number';
  revisionInput.min = '0';
  revisionInput.step = '1';
  revisionInput.inputMode = 'numeric';
  revisionInput.setAttribute('aria-label', 'CAS 期望 revision');
  revisionLabel.append(revisionInput);

  const deltaLabel = variablesLabel('增量');
  const deltaInput = document.createElement('input');
  deltaInput.type = 'number';
  deltaInput.step = '1';
  deltaInput.value = '1';
  deltaInput.setAttribute('aria-label', '计数器增量');
  deltaLabel.append(deltaInput);

  const save = document.createElement('button');
  save.type = 'submit';
  save.className = 'primary';
  save.textContent = '提交操作';
  form.append(operationLabel, writeKeyLabel, typeLabel, jsonLabel, ttlLabel, revisionLabel, deltaLabel, save);
  editor.append(form);
  const feedback = variablesElement('p', 'description');
  feedback.setAttribute('role', 'status');
  feedback.setAttribute('aria-live', 'polite');
  editor.append(feedback);
  root.append(editor);

  function showFeedback(text, isError = false) {
    feedback.textContent = text;
    feedback.className = isError ? 'description danger' : 'description';
  }

  function setBusy(busy) {
    for (const control of [getButton, refreshHistory, operationInput, writeKey, typeInput, jsonInput, ttlInput, revisionInput, deltaInput, save]) {
      control.disabled = busy;
    }
  }

  function updateFields() {
    const operation = operationInput.value;
    const usesValue = operation === 'set' || operation === 'compare_and_swap';
    typeLabel.hidden = !usesValue;
    jsonLabel.hidden = !usesValue;
    ttlLabel.hidden = operation === 'delete';
    revisionLabel.hidden = operation !== 'compare_and_swap';
    deltaLabel.hidden = operation !== 'increment';
    jsonInput.required = usesValue;
    ttlInput.required = operation !== 'delete';
    revisionInput.required = operation === 'compare_and_swap';
    deltaInput.required = operation === 'increment';
    save.textContent = ({set: '设置值', compare_and_swap: '按 revision 更新', increment: '原子计数', delete: '删除变量'})[operation];
  }

  function rawValueMatchesType(raw, type) {
    const first = raw.trimStart()[0];
    if (type === 'string') return first === '"';
    if (type === 'object') return first === '{';
    if (type === 'array') return first === '[';
    if (type === 'bool') return first === 't' || first === 'f';
    if (type === 'null') return first === 'n';
    return type === 'number' && first !== undefined && '-0123456789'.includes(first);
  }

  function requestJSON(path, body) {
    const options = {
      headers: {Authorization: 'Bearer ' + editCode},
      cache: 'no-store',
      redirect: 'error',
      signal
    };
    if (body !== undefined) {
      options.method = 'POST';
      options.headers['Content-Type'] = 'application/json';
      options.body = body;
    }
    return fetch('/api/variables' + path, options).then(async response => {
      const data = await response.json().catch(() => ({}));
      if (!response.ok) {
        const error = new Error(data.error || '变量服务请求失败。');
        error.status = response.status;
        throw error;
      }
      return data;
    }).catch(error => {
      if (error.name === 'AbortError') throw error;
      if (error instanceof TypeError) throw new Error('无法连接变量服务，请检查工作台连接。');
      throw error;
    });
  }

  function failIfLocked(error) {
    if (signal.aborted || error.name === 'AbortError') return true;
    if (error.status === 401) {
      lock('工作台登录已失效，请重新登录。');
      return true;
    }
    return false;
  }

  function renderValue(variable, key) {
    valueState.replaceChildren();
    const card = variablesElement('div', 'history-entry');
    const expires = variable.expires_at ? new Date(variable.expires_at).toLocaleString('zh-CN', {hour12: false}) : '未返回';
    card.append(variablesElement('strong', '', variable.type + ' · revision ' + variable.revision));
    card.append(variablesElement('p', 'description', '有效至 ' + expires));
    const pre = variablesElement('pre', '');
    pre.style.whiteSpace = 'pre-wrap';
    pre.style.overflowWrap = 'anywhere';
    pre.style.maxWidth = '100%';
    pre.textContent = variable.value_json || JSON.stringify(variable.value, null, 2);
    card.append(pre);
    valueState.append(card);
    revisionInput.value = String(variable.revision);
    writeKey.value = key;
    keyInput.value = key;
    typeInput.value = variable.type;
    jsonInput.value = variable.value_json || JSON.stringify(variable.value);
  }

  async function readCurrent() {
    const key = keyInput.value;
    if (!key) {
      valueState.replaceChildren(variablesElement('p', 'description', '输入变量名后手动读取。'));
      return;
    }
    getButton.disabled = true;
    valueState.replaceChildren(variablesElement('p', 'description', '读取中…'));
    try {
      const query = new URLSearchParams({namespace: 'web', key});
      const result = await requestJSON('?' + query.toString());
      if (!signal.aborted) renderValue(result.variable, key);
    } catch (error) {
      if (failIfLocked(error)) return;
      valueState.replaceChildren(variablesElement('p', 'description danger', error.message));
    } finally {
      if (!signal.aborted) getButton.disabled = false;
    }
  }

  async function readHistory() {
    const cursor = afterInput.value.trim();
    if (cursor && !/^\d+$/.test(cursor)) {
      historyState.replaceChildren(variablesElement('p', 'description danger', 'revision 游标必须是非负整数。'));
      return;
    }
    refreshHistory.disabled = true;
    historyState.replaceChildren(variablesElement('p', 'description', '正在读取有界历史…'));
    try {
      const query = new URLSearchParams({namespace: 'web'});
      if (cursor) query.set('after', cursor);
      const result = await requestJSON('?' + query.toString());
      if (signal.aborted) return;
      historyState.replaceChildren();
      if (!result.changes?.length) {
        historyState.append(variablesElement('p', 'description', cursor ? '没有更新的历史记录。' : '当前没有保留的历史记录。'));
        return;
      }
      const list = document.createElement('ol');
      for (const change of result.changes) {
        const item = document.createElement('li');
        const date = change.at ? new Date(change.at).toLocaleString('zh-CN', {hour12: false}) : '时间未知';
        item.append(variablesElement('strong', '', 'r' + change.revision + ' · ' + change.operation));
        item.append(variablesElement('small', '', ' · ' + change.key + ' · ' + date));
        item.lastChild.style.overflowWrap = 'anywhere';
        if (change.expires_at) item.append(variablesElement('small', '', ' · 到期 ' + new Date(change.expires_at).toLocaleString('zh-CN', {hour12: false})));
        if (change.value) {
          const pre = document.createElement('pre');
          pre.style.whiteSpace = 'pre-wrap';
          pre.style.overflowWrap = 'anywhere';
          pre.style.maxWidth = '100%';
          pre.textContent = change.value_omitted ? change.value.type + ' · 历史预算已省略值内容' :
            change.value.value_json || JSON.stringify(change.value.value, null, 2);
          item.append(pre);
        }
        list.append(item);
      }
      historyState.append(list);
    } catch (error) {
      if (failIfLocked(error)) return;
      historyState.replaceChildren(variablesElement('p', 'description danger', error.message));
    } finally {
      if (!signal.aborted) refreshHistory.disabled = false;
    }
  }

  function commandBody(operation) {
    const key = writeKey.value;
    if (!key) throw new Error('请输入变量名。');
    const parts = [
      '"operation":' + JSON.stringify(operation),
      '"namespace":"web"',
      '"key":' + JSON.stringify(key)
    ];
    if (operation === 'set' || operation === 'compare_and_swap') {
      const raw = jsonInput.value.trim();
      try { JSON.parse(raw); } catch { throw new Error('JSON 值无法解析。'); }
      if (!rawValueMatchesType(raw, typeInput.value)) throw new Error('JSON 值与所选类型不匹配。');
      if (operation === 'compare_and_swap') {
        if (!/^\d+$/.test(revisionInput.value)) throw new Error('期望 revision 必须是非负整数。');
        parts.push('"expected_revision":' + revisionInput.value);
      }
      parts.push('"type":' + JSON.stringify(typeInput.value));
      parts.push('"value":' + raw);
      const ttl = Number(ttlInput.value);
      if (!Number.isSafeInteger(ttl) || ttl < 1 || ttl > 86400) throw new Error('有效期须为 1 至 86400 秒。');
      parts.push('"ttl_seconds":' + String(ttl));
    } else if (operation === 'increment') {
      if (!/^-?\d+$/.test(deltaInput.value)) throw new Error('增量必须是有符号整数。');
      const delta = BigInt(deltaInput.value);
      if (delta < -9223372036854775808n || delta > 9223372036854775807n) throw new Error('增量超出 int64 范围。');
      const ttl = Number(ttlInput.value);
      if (!Number.isSafeInteger(ttl) || ttl < 1 || ttl > 86400) throw new Error('有效期须为 1 至 86400 秒。');
      parts.push('"delta":' + String(delta));
      parts.push('"ttl_seconds":' + String(ttl));
    }
    return '{' + parts.join(',') + '}';
  }

  async function submit(event) {
    event.preventDefault();
    const operation = operationInput.value;
    if (operation === 'delete' && !confirm('删除变量「' + writeKey.value + '」？')) return;
    let body;
    try {
      body = commandBody(operation);
    } catch (error) {
      showFeedback(error.message, true);
      return;
    }
    const submittedKey = writeKey.value;
    setBusy(true);
    showFeedback('正在提交…');
    try {
      const result = await requestJSON('', body);
      if (signal.aborted) return;
      if (operation === 'compare_and_swap' && !result.swapped) {
        showFeedback('revision 已变化，操作未写入。请读取当前值后再决定是否重试。', true);
        await readCurrent();
        return;
      }
      if (operation === 'delete') {
        showFeedback(result.deleted ? '变量已删除。' : '变量不存在或已过期。');
        valueState.replaceChildren(variablesElement('p', 'description', result.deleted ? '已删除。' : '变量不存在或已过期。'));
      } else {
        showFeedback(operation === 'increment' ? '计数已原子更新。' : '变量已写入。');
        renderValue(result.variable, submittedKey);
      }
      await readHistory();
    } catch (error) {
      if (failIfLocked(error)) return;
      if (operation === 'compare_and_swap' && error.status === 409) {
        showFeedback('revision 已变化，操作未写入。请检查读取到的当前值后再提交。', true);
        await readCurrent();
        return;
      }
      showFeedback(error.message, true);
    } finally {
      if (!signal.aborted) setBusy(false);
    }
  }

  operationInput.onchange = updateFields;
  readForm.onsubmit = event => { event.preventDefault(); readCurrent(); };
  refreshHistory.onclick = readHistory;
  form.onsubmit = submit;
  updateFields();
  valueState.append(variablesElement('p', 'description', '输入变量名后手动读取。'));
  historyState.append(variablesElement('p', 'description', '点击「刷新历史」读取最近变更。'));
}

function variablesElement(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}

function variablesLabel(text) {
  const label = document.createElement('label');
  label.append(variablesElement('span', '', text));
  return label;
}
