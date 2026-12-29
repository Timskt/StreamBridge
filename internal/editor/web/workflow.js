'use strict';

let workflowSession;
let nextWorkflowReference;

function openWorkflowReference(graphID, nodeID) {
  nextWorkflowReference = {graphID, nodeID};
  navigate('workflow', sourceIndex);
  nextWorkflowReference = undefined;
}

const workflowActionLabels = {
  set_variable: '更新变量',
  recording_trigger: '触发事件录像',
  director_scene: '应用场景命令',
  appearance: '控制出现规则',
  webhook: '发送 Webhook 通知'
};

const workflowOrigins = {
  manual:'手动', http:'HTTP', mqtt:'MQTT', interval:'固定周期', calendar:'日历时段', alert:'网关告警'
};

const workflowAlertReasons = {
  input_retry:'输入重连', input_stalled:'输入停帧', keyframe_wait:'等待关键帧', packet_loss:'丢包', queue_overflow:'队列溢出',
  registration_retry:'目标注册重试', first_frame_wait:'目标等待首帧', output_stalled:'目标停帧'
};

const scriptTemplates = {
  temperature: {
    title:'温度提示',
    source:'temperature = round(read("/temperature"), 1)\nhot = temperature >= 30\nlabel = choose(hot, "高温 ", "正常 ") + text(temperature) + " °C"',
    example:() => ({temperature:31.26})
  },
  quality: {
    title:'读数时效',
    source:'valid = fresh("/at", 60) && exists("/reading")\nlabel = choose(valid, text(read("/reading")), "数据已过期")',
    example:() => ({at:Math.floor(Date.now()/1000), reading:42})
  },
  detection: {
    title:'识别事件筛选',
    source:'alert = exists("/objects/0/score") && read("/objects/0/score") >= 0.85\nlabel = choose(alert, read("/objects/0/name"), "无告警")',
    example:() => ({objects:[{name:'人员', score:0.93}]})
  },
  conversion: {
    title:'能耗单位换算',
    source:'kilowatts = round(read("/watts") / 1000, 2)\nlabel = text(kilowatts) + " kW"',
    example:() => ({watts:2680})
  }
};

function closeWorkflow() {
  workflowSession?.abort();
  workflowSession = undefined;
}

async function workflowRequest(method, payload, signal, path = "/api/workflow") {
  const options = {method, headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal};
  if (payload !== undefined) {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(payload);
  }
  const response = await fetch(path, options);
  const exactJSON = path === "/api/workflow/graphs" && (method === "GET" || ['debug', 'import_yaml', 'save'].includes(payload?.operation));
  const result = await (exactJSON ? response.text().then(parseWorkflowJSON) : response.json()).catch(error => {
    if (response.ok) throw error;
    return {};
  });
  if (!response.ok) {
    const error = new Error(result.error || (result.execution ? '执行失败，请查看记录中的步骤结果。' : '工作流请求失败。'));
    error.status = response.status;
    throw error;
  }
  return result;
}

async function workflowSetRequest(path, signal, mode, file, revision, digest) {
  const headers = {Authorization:'Bearer ' + editCode};
  if (file) {
    headers['Content-Type'] = 'application/yaml';
    headers['X-Workflow-Revision'] = revision;
    if (digest) headers['X-Workflow-File'] = digest;
  }
  const response = await fetch(path + '?set=' + mode, {
    method:file ? 'POST' : 'GET', headers, body:file, signal, cache:'no-store', redirect:'error'
  });
  if (response.ok) return mode === 'export' ? response.blob() : response.json();
  const failure = await response.json().catch(() => ({}));
  const error = new Error(failure.error || '工作流集合请求失败。');
  error.status = response.status;
  throw error;
}

function workflowRevisionText(revision) {
  return String(revision?.rawJSON ?? revision);
}

function workflowEventID() {
  if (globalThis.crypto?.randomUUID) return globalThis.crypto.randomUUID();
  return 'web-' + Date.now().toString(36) + '-' + Math.random().toString(36).slice(2);
}

function workflowInput(labelText, type = 'text') {
  const label = element('label');
  label.append(element('span', '', labelText));
  const input = element('input');
  input.type = type;
  input.required = true;
  input.autocomplete = 'off';
  label.append(input);
  return {label, input};
}

function workflowCommandForm(node, signal, refresh) {
  const form = element('form', 'workflow-command');
  form.dataset.node = node.id;
  let readPayload = () => ({});
  const description = {
    set_variable: '写入所选命名空间。JSON 值与已有变量的类型须一致。',
    recording_trigger: '触发指定来源的事件录像，受录像配置和容量限制。',
    director_scene: '提交场景命令。复杂动作请先在场景编排页面配置。'
  }[node.action] || '受控工作流动作。';
  form.append(element('p', 'description', description));

  if (node.action === 'set_variable') {
    const namespace = element('select');
    namespace.add(new Option('通用 · web', 'web'));
    namespace.add(new Option('摄像机 · camera', 'camera'));
    namespace.add(new Option('业务 · business', 'business'));
    const scope = element('label');
    scope.append(element('span', '', '命名空间'), namespace);
    const key = workflowInput('变量名');
    key.input.maxLength = 128;
    key.input.placeholder = '例如 sensor.temperature';
    const value = workflowInput('JSON 值');
    value.input.value = '""';
    const ttl = workflowInput('有效期（秒）', 'number');
    ttl.input.min = '1';
    ttl.input.max = '86400';
    ttl.input.value = '3600';
    form.append(scope, key.label, value.label, ttl.label);
    readPayload = () => {
      let parsed;
      try { parsed = parseWorkflowJSON(value.input.value); } catch { message('变量 JSON 无效或超出浏览器的数值精度。', 'error'); return null; }
      const type = JSON.isRawJSON?.(parsed) ? 'number' : Array.isArray(parsed) ? 'array' : parsed === null ? 'null' : typeof parsed === 'object' ? 'object' : typeof parsed === 'number' ? 'number' : typeof parsed === 'boolean' ? 'bool' : 'string';
      return {namespace: namespace.value, key: key.input.value, type, value: parsed, ttl_seconds: Number(ttl.input.value)};
    };
    form.onsubmit = async event => {
      event.preventDefault();
      const payload = readPayload();
      if (payload) await runWorkflow(form, node, payload, signal, refresh);
    };
  } else if (node.action === 'recording_trigger') {
    const source = element('select');
    source.required = true;
    for (const item of config.sources || []) source.add(new Option(item.id, item.id));
    const label = element('label');
    label.append(element('span', '', '摄像机'), source);
    form.append(label);
    readPayload = () => ({source: source.value});
    form.onsubmit = async event => {
      event.preventDefault();
      await runWorkflow(form, node, readPayload(), signal, refresh);
    };
  } else {
    const payload = workflowInput('场景命令 JSON');
    payload.input.value = '{"source":"","filter":"","action":"status"}';
    form.append(payload.label);
    readPayload = () => {
      try { return JSON.parse(payload.input.value); } catch { message('场景命令 JSON 无效。', 'error'); return null; }
    };
    form.onsubmit = async event => {
      event.preventDefault();
      const parsed = readPayload();
      if (parsed) await runWorkflow(form, node, parsed, signal, refresh);
    };
  }
  const submit = element('button', 'primary', '触发动作');
  submit.type = 'submit';
  const debug = button('检查载荷', async () => {
    const payload = readPayload();
    if (payload) await runWorkflow(form, node, payload, signal, refresh, 'debug');
  }, 'quiet');
  form.append(row(submit, debug));
  return form;
}

async function runWorkflow(form, node, payload, signal, refresh, operation = 'trigger') {
  const buttons = form.querySelectorAll('button');
  buttons.forEach(item => { item.disabled = true; });
  try {
    const command = {operation, node_id: node.id, payload};
    if (operation === 'trigger') command.event_id = workflowEventID();
    const result = await workflowRequest('POST', command, signal);
    if (operation === 'debug') message('载荷通过校验，未执行动作。', 'success');
    else {
      message(result.execution?.pending ? '工作流已排队，等待防抖窗口结束。' : '工作流动作已应用。', 'success');
      await refresh();
    }
  } catch (error) {
    if (error.name === 'AbortError') return;
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    message(error.message || '工作流动作失败。', 'error');
  } finally {
    buttons.forEach(item => { item.disabled = false; });
  }
}

async function renderWorkflow() {
  closeWorkflow();
  const controller = new AbortController();
  workflowSession = controller;
  const signal = controller.signal;
  const root = page;
  root.replaceChildren();
  root.append(row(element('h1', '', '工作流'), button('刷新记录', () => refresh(), 'quiet')));
  const workflowPanel = (title, description, content) => {
    const section = element('section', 'panel');
    section.append(element('h2', '', title));
    if (description) section.append(element('p', 'description', description));
    if (content) section.append(content);
    return section;
  };
  const statusPanel = workflowPanel('运行状态');
  const commands = element('div', 'workflow-commands');
  const history = element('div', 'workflow-history');
  const actionsPanel = workflowPanel('受控动作', '单独执行变量、录像或场景命令。', commands);
  const historyPanel = workflowPanel('执行记录', '隔离回放使用原始版本和事件时间，仅校验动作参数。', history);
  const graphPanel = workflowPanel('工作流编排');
  if (variablesEnabled) {
    root.append(graphPanel);
    renderWorkflowGraphPanel(graphPanel, signal, refresh, statusPanel, historyPanel, nextWorkflowReference);
  } else root.append(statusPanel, historyPanel);
  root.append(actionsPanel);

  async function refresh() {
    try {
      const data = await workflowRequest('GET', undefined, signal);
      if (!root.isConnected || signal.aborted) return;
      const current = data.history || [];
      const durations = current.map(item => Date.parse(item.finished) - Date.parse(item.started)).filter(ms => ms >= 0).sort((a,b) => a-b);
      const p95 = durations.length ? ' · P95 耗时 ' + durations[Math.ceil(durations.length*0.95)-1] + ' ms' : '';
      statusPanel.replaceChildren(element('h2', '', '运行状态'), element('p', 'description', '待处理 ' + (data.pending || 0) + ' · 历史 ' + current.length + ' 条' + p95 + ' · 事件去重 10 分钟 · 载荷上限 16 KiB'));
      const results = {completed:'已执行',failed:'执行失败',cooldown:'冷却中',skipped:'已跳过'};
      for (const schedule of data.schedules || []) {
        const last = schedule.last && '最近 ' + new Date(schedule.last).toLocaleString('zh-CN',{hour12:false});
        const next = schedule.next && (schedule.kind === 'interval' ? '下次执行 ' : '下次检查 ') + new Date(schedule.next).toLocaleTimeString('zh-CN',{hour12:false});
        const details = [schedule.id, workflowOrigins[schedule.kind], results[schedule.result] || '等待触发', last, next, '跳过 ' + schedule.skipped + ' 次'];
        statusPanel.append(element('p','workflow-schedule-status',details.filter(Boolean).join(' · ')));
      }
      // Refreshing evidence must not erase a partially typed action.
      for (const node of commands.childElementCount ? [] : data.nodes || []) {
        const card = element('section', 'workflow-card');
        card.append(element('h3', '', workflowActionLabels[node.action] || node.id), element('p', 'description', node.enabled ? '动作标识：' + node.id : '当前版本不可用'));
        if (node.enabled) card.append(workflowCommandForm(node, signal, refresh));
        else card.append(element('p', 'hint', '该动作需要 Standard 版。'));
        commands.append(card);
      }
      history.replaceChildren();
      if (!data.history?.length) history.append(element('p', 'description', '尚无执行记录。'));
      for (const item of [...(data.history || [])].reverse()) {
        const state = item.success ? '成功' : '失败';
        const itemBlock = element('div');
        const duration = new Date(item.finished) - new Date(item.started);
        const delay = item.received && '排队 ' + (Date.parse(item.started)-Date.parse(item.received)) + ' ms';
        const details = [item.node_id, workflowOrigins[item.origin], state, delay,
          item.revision && '版本 ' + item.revision, duration >= 0 && duration + ' ms',
          new Date(item.finished).toLocaleString('zh-CN', {hour12: false})];
        itemBlock.append(element('p', item.success ? 'workflow-history-item' : 'workflow-history-item danger', details.filter(Boolean).join(' · ')));
        if (item.trace?.length) itemBlock.append(renderWorkflowTrace(item.trace));
        const sample = data.replays?.find(ref => 'graph.'+ref.id === item.node_id && ref.revision === item.revision && ref.event_id === item.event_id && ref.at === (item.received || item.started));
        if (sample) itemBlock.append(workflowReplayControls(sample, signal));
        history.append(itemBlock);
      }
    } catch (error) {
      if (error.name === 'AbortError') return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      message(error.message || '工作流状态读取失败。', 'error');
    }
  }
  await refresh();
}

function workflowReplayControls(sample, signal) {
  const box = element('div', 'workflow-replay');
  const output = element('div');
  output.setAttribute('aria-live', 'polite');
  const expires = new Date(sample.expires_at);
  const replay = button('隔离回放', async () => {
    replay.disabled = true;
    try {
      const result = await workflowRequest('POST', {operation:'replay', id:sample.id, revision:sample.revision, event_id:sample.event_id}, signal, '/api/workflow/graphs');
      if (signal.aborted) return;
      const title = result.valid ? '回放校验通过' : '回放校验失败';
      output.replaceChildren(element('strong', result.valid ? '' : 'danger', title + ' · 版本 ' + result.replay.revision), renderWorkflowTrace(result.trace));
    } catch (error) {
      if (error.name === 'AbortError') return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      output.replaceChildren(element('p','danger',error.message));
    } finally {
      replay.disabled = expires.getTime() <= Date.now();
    }
  });
  box.append(row(replay, element('small', '', '样本到期 ' + expires.toLocaleTimeString('zh-CN',{hour12:false}))), output);
  return box;
}

function renderWorkflowTrace(steps) {
  const trace = element('ol');
  const labels = {matched: '条件成立', unmatched: '条件不成立', completed: '已通过', queued: '已入队', failed: '动作失败', missing_value: '缺少事件字段'};
  for (const {id, action, outcome, line, issue, attempts, receipt} of steps || []) {
    const label = action === 'hysteresis' ? '阈值滞回' : action === 'script' ? '脚本' : workflowActionLabels[action];
    const number = line?.rawJSON ?? line;
    const tries = attempts?.rawJSON ?? attempts;
    trace.append(element('li', outcome === 'failed' ? 'danger' : '', [id, label, labels[outcome] || outcome, receipt && '回执 ' + receipt, tries > 1 && '尝试 ' + tries + ' 次', number && '第 ' + number + ' 行', issue].filter(Boolean).join(' · ')));
  }
  return trace;
}

const workflowOperators = {
  exists: '存在', missing: '缺失', eq: '等于', ne: '同类型且不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于'
};

function graphSelect(values, current, label) {
  const input = element('select');
  input.setAttribute('aria-label', label);
  for (const [id, title] of values) input.add(new Option(title, id));
  input.value = current || '';
  return input;
}

function graphField(title, input) {
  const field = element('label');
  field.append(element('span', '', title), input);
  return field;
}

function graphText(title, value, onChange, options = {}) {
  const {label, input} = workflowInput(title, options.type);
  input.required = false;
  input.value = value ?? '';
  if (options.maxLength) input.maxLength = options.maxLength;
  if (options.min !== undefined) input.min = options.min;
  if (options.max !== undefined) input.max = options.max;
  if (options.placeholder) input.placeholder = options.placeholder;
  if (options.readOnly) input.readOnly = true;
  input.oninput = () => onChange(input.value);
  return label;
}

function graphJSON(label, value, onChange) {
  const input = element('textarea');
  input.rows = 4;
  input.value = value;
  input.spellcheck = false;
  input.oninput = () => onChange(input.value);
  return graphField(label, input);
}

function workflowScriptEditor(node, onChange, loadTemplate) {
  const box = element('div', 'workflow-script');
  const selected = Object.keys(scriptTemplates).find(id => scriptTemplates[id].source === node.script) || 'temperature';
  const templates = graphSelect(Object.entries(scriptTemplates).map(([id, item]) => [id, item.title]), selected, node.id+' 脚本模板');
  const input = element('textarea');
  input.rows = 6;
  input.spellcheck = false;
  input.autocomplete = 'off';
  input.maxLength = 2048;
  input.wrap = 'soft';
  input.value = node.script;
  input.setAttribute('aria-label', node.id + ' 脚本');
  const syntax = element('pre', 'workflow-code-preview');
  syntax.setAttribute('aria-hidden', 'true');
  const stats = element('small');
  const refresh = () => {
    const bytes = new TextEncoder().encode(input.value).length;
    stats.textContent = bytes + ' / 2048 B';
    stats.classList.toggle('danger',bytes > 2048);
    syntax.replaceChildren();
    const tokens = /("(?:[^"\\\n]|\\.)*"|#[^\n]*|\b(?:read|text|round|choose|exists|fresh)\b|\b(?:true|false|null|\d+(?:\.\d+)?)\b)/g;
    const parts = input.value.split(tokens);
    for (const [index, token] of parts.entries()) {
      if (!token) continue;
      if (index % 2 === 0) syntax.append(document.createTextNode(token));
      else {
        const kind = token[0] === '#' ? 'comment' : token[0] === '"' ? 'string' : 'keyword';
        syntax.append(element('span','workflow-code-' + kind,token));
      }
    }
    syntax.append(document.createTextNode('\n'));
    syncScroll();
  };
  function syncScroll() {
    syntax.scrollLeft = input.scrollLeft;
    syntax.scrollTop = input.scrollTop;
  }
  input.oninput = () => { node.script = input.value; onChange(); refresh(); };
  input.onscroll = syncScroll;
  const apply = button('载入模板和样本', async () => {
    const preset = scriptTemplates[templates.value];
    if (!await confirmAction('载入模板', '用模板替换此步骤脚本和当前事件样本？', '替换')) return;
    input.value = preset.source;
    input.setSelectionRange(0,0);
    input.scrollTop = 0;
    input.scrollLeft = 0;
    loadTemplate(preset);
    input.oninput();
    input.focus();
  });
  const editor = element('div','workflow-code');
  editor.append(syntax,input);
  const help = element('details', 'workflow-language');
  help.append(element('summary', '', '函数与示例'),element('p','','每行生成一个字段。输出替换当前事件，后续步骤可用 /label 等路径取值。'));
  const examples = [
    ['读取标量','read("/temperature")'], ['字段存在','exists("/value")'],
    ['检查时效（Unix 秒）','fresh("/at", 60)'], ['转换为文字','text(42)'],
    ['四舍五入','round(3.14, 1)'], ['按条件选择','choose(true, "是", "否")']
  ];
  for (const [label, expression] of examples) {
    const insert = button(label, () => {
      if (input.value.length - (input.selectionEnd - input.selectionStart) + expression.length > input.maxLength) return;
      input.setRangeText(expression,input.selectionStart,input.selectionEnd,'end');
      input.oninput();
      input.focus();
    },'quiet');
    insert.title = '在光标处插入 ' + expression;
    help.append(row(insert,element('code','',expression)));
  }
  box.append(row(templates,apply),row(element('strong','','表达式'),stats),editor,help);
  refresh();
  return box;
}

function parseWorkflowJSON(text) {
  return JSON.parse(text, (_key, value, context) => {
    if (typeof value !== 'number') return value;
    if (context?.source && typeof JSON.rawJSON === 'function') return JSON.rawJSON(context.source);
    if (!Number.isFinite(value) || Number.isInteger(value) && !Number.isSafeInteger(value)) {
      throw new Error('此浏览器无法保留该数值的精度。可通过工作流 API 提交原始 JSON。');
    }
    return value;
  });
}

function temperatureThreshold() {
  return {namespace:'business', key:'temperature.high', path:'/temperature', high:'30', low:'27', ttl_seconds:60};
}

function graphDraft(graph) {
  const draft = {...graph, nodes:graph.nodes.map(node => ({...node, when:node.when ? {...node.when} : undefined}))};
  if (graph.positions) draft.positions = Object.fromEntries(Object.entries(graph.positions).map(([id, point]) => [id, {
    x:Number(point.x?.rawJSON ?? point.x), y:Number(point.y?.rawJSON ?? point.y)
  }]));
  if (graph.schedule) draft.schedule = {...graph.schedule};
  if (graph.alert) draft.alert = {...graph.alert};
  for (const key of ['cooldown_seconds','replay_ttl_seconds','debounce_ms','interval_seconds']) {
    draft[key] = Number(graph[key]?.rawJSON ?? graph[key] ?? 0);
  }
  for (const node of draft.nodes) {
    if (node.hysteresis) {
      const {high, low, ttl_seconds} = node.hysteresis;
      node.hysteresis = {...node.hysteresis, high:JSON.stringify(high), low:JSON.stringify(low), ttl_seconds:Number(ttl_seconds?.rawJSON ?? ttl_seconds)};
    }
    if (node.retries) node.retries = Number(node.retries.rawJSON ?? node.retries);
    node.payloadText = node.payload === undefined ? '' : JSON.stringify(node.payload, null, 2);
    delete node.payload;
    if (node.when) {
      node.operandText = node.when.value === undefined ? '' : JSON.stringify(node.when.value);
      delete node.when.value;
    }
  }
  return draft;
}

function graphBody(draft) {
  if (draft.schedule && invalidSchedule(draft.schedule)) throw new Error('请检查时区、起止时间、星期和日期。');
  const body = {...draft, nodes: []};
  for (const node of draft.nodes) {
    const {operandText, payloadText, invalidValue, ...copy} = node;
    if (invalidValue !== undefined) throw new Error('步骤 ' + node.id + ' 的固定值需要有效的 JSON。');
    if (node.script !== undefined && !node.script.trim()) throw new Error('步骤 ' + node.id + ' 的脚本为空。');
    try {
      if (node.when && !['exists', 'missing'].includes(node.when.operator)) {
        copy.when = {...node.when, value: parseWorkflowJSON(operandText)};
      }
      if (node.hysteresis) {
        const {high, low} = node.hysteresis;
        copy.hysteresis = {...node.hysteresis, high:parseWorkflowJSON(high), low:parseWorkflowJSON(low)};
      } else if (!node.when && !node.script && payloadText.trim()) copy.payload = parseWorkflowJSON(payloadText);
    } catch {
      throw new Error('步骤 ' + node.id + ' 的 JSON 参数无效。');
    }
    body.nodes.push(copy);
  }
  return body;
}

function workflowTriggerFields(draft, automatic, changed, redraw) {
  const box = element('section', 'workflow-trigger');
  const mode = draft.alert ? 'alert' : draft.interval_seconds ? 'interval' : draft.schedule ? 'calendar' : 'http';
  const types = [['http','关闭'],['interval','固定周期'],['calendar','日历时段'],['alert','网关告警']];
  const selector = graphSelect(types, mode, '自动触发');
  const fields = element('div','workflow-setup row');
  fields.append(graphField('自动触发', selector));
  selector.onchange = () => {
    delete draft.alert;
    delete draft.schedule;
    delete draft.interval_seconds;
    if (selector.value === 'calendar') draft.schedule = newSchedule();
    if (selector.value === 'interval') draft.interval_seconds = 60;
    if (selector.value === 'alert') draft.alert = {source:config.sources[0]?.id || '', reason:'input_retry', edge:'raised'};
    changed();
    redraw();
  };
  box.append(fields);
  if (mode === 'interval') {
    fields.append(graphText('周期（秒）', draft.interval_seconds, value => {
      draft.interval_seconds = Number(value);
      changed();
    }, {type:'number', min:5, max:86400}));
    box.append(element('small','','启用后经过一个完整周期首次触发，范围 5–86400 秒。'));
  }
  if (mode === 'calendar') {
    const schedule = draft.schedule;
    for (const [key, title] of [['time_zone','时区（IANA）'], ['start','开始时间'], ['end','结束时间']]) {
      fields.append(graphText(title, schedule[key], value => { schedule[key] = value; changed(); }, {type:key === 'time_zone' ? 'text' : 'time'}));
    }
    const days = element('fieldset','workflow-days');
    days.append(element('legend','','生效星期'));
    for (const [id,title] of Object.entries({mon:'周一',tue:'周二',wed:'周三',thu:'周四',fri:'周五',sat:'周六',sun:'周日'})) {
      const check = element('input');
      check.type = 'checkbox';
      check.checked = schedule.days?.includes(id) || false;
      check.onchange = () => {
        const selected = new Set(schedule.days || []);
        if (check.checked) selected.add(id);
        else selected.delete(id);
        schedule.days = [...selected];
        changed();
      };
      days.append(graphField(title,check));
    }
    const dates = element('div','workflow-setup row');
    for (const [key, title] of [['include_dates','额外生效日期'], ['exclude_dates','停用日期']]) {
      dates.append(graphText(title, (schedule[key] || []).join(', '), value => {
        schedule[key] = value.split(/[,，\s]+/).filter(Boolean);
        changed();
      }, {placeholder:'YYYY-MM-DD，多个日期用逗号分隔'}));
    }
    box.append(days, dates, element('small','','每个时段触发一次，跨午夜按开始日计算。时段内重新启用或重启网关会再次触发。'));
  }
  if (mode === 'alert') {
    const alert = draft.alert;
    const reasons = graphSelect(Object.entries(workflowAlertReasons), alert.reason, '告警类型');
    reasons.onchange = () => {
      alert.reason = reasons.value;
      delete alert.target;
      changed();
      redraw();
    };
    const edge = graphSelect([['raised','出现时'], ['cleared','解除时'], ['both','出现与解除时']],alert.edge,'告警时机');
    edge.onchange = () => { alert.edge = edge.value; changed(); };
    fields.append(graphField('告警类型',reasons),graphField('告警时机',edge));
    const sourceIDs = (config.sources || []).flatMap(source => [source.id, ...(source.virtual_channels || []).map(channel => source.id + '#' + channel.id)]);
    const source = graphSelect([...new Set([alert.source,...sourceIDs])].map(id => [id,id]),alert.source,'告警来源');
    source.onchange = () => { alert.source = source.value; delete alert.target; changed(); redraw(); };
    fields.append(graphField('告警来源',source));
    if (['registration_retry', 'first_frame_wait', 'output_stalled'].includes(alert.reason)) {
      const camera = config.sources.find(item => item.id === alert.source.split('#')[0]);
      const ids = new Set([alert.target, ...(camera?.targets || []).map(target => target.id)]);
      const target = graphSelect([['','选择目标'], ...[...ids].filter(Boolean).map(id => [id,id])], alert.target, '告警目标');
      target.onchange = () => { alert.target = target.value; changed(); };
      fields.append(graphField('告警目标',target));
    }
    box.append(element('small','','每秒检查一次网关状态。持续告警只在状态变化时触发。'));
  }
  if (!automatic && mode !== 'http') box.append(element('small','danger','独立编辑模式仅保存自动触发设置，随网关运行工作台后生效。'));
  return box;
}

function workflowAppearanceRules(template) {
  const rules = [];
  const add = (owner, label) => {
    const rule = owner?.appearance;
    if (rule?.id && !owner.disabled && rule.mode !== 'always') rules.push({...rule,label});
  };
  const layers = (owner, label) => owner?.layers?.forEach((layer, index) => add(layer, label + ' · 图层 ' + (index + 1)));
  add(template, '模板');
  layers(template, '模板');
  template?.scenes?.forEach((scene, index) => layers(scene, '时段 ' + (index + 1)));
  template?.director_scenes?.forEach(scene => {
    add(scene, scene.id);
    layers(scene, scene.id);
  });
  return rules;
}

// Virtual channels inherit layers from their template but have an independent
// runtime ID. Use the same branch mapping as the digital view controls.
function workflowMediaTemplates(sourceID) {
  if (typeof sourceID !== 'string' || !sourceID) return [];
  const source = config.sources?.find(item => item.id === sourceID.split('#')[0]);
  const choices = [];
  const seen = new Set();
  for (const output of digitalViewOutputs(source)) {
    if (!output.filterID || output.sourceID !== sourceID || seen.has(output.filterID)) continue;
    const template = config.filters?.find(filter => filter.id === output.target.filter);
    if (!template) continue;
    seen.add(output.filterID);
    choices.push({id:output.filterID,template});
  }
  return choices;
}

// Keep a single payload string on the draft. The form edits only fields it
// understands. Switching editors never silently replaces invalid JSON.
function workflowActionFields(node, expert, changed) {
  const panel = element('div', 'workflow-parameters');
  const fields = element('div', 'workflow-setup row');
  const mode = button('', () => {
    if (node.invalidValue !== undefined) {
      fields.querySelector(':invalid')?.reportValidity();
      return;
    }
    if (expert.has(node)) expert.delete(node);
    else expert.add(node);
    render();
  }, 'quiet');
  panel.append(row(element('strong', '', '动作参数'), mode), fields);
  const pointer = () => graphText('值取自事件 JSON 指针', node.value_path, value => {
    node.value_path = value;
    changed();
  }, {maxLength:128, placeholder:'/sensor/temperature'});
  function render() {
    fields.replaceChildren();
    let payload = {};
    if (node.payloadText.trim()) {
      try {
        payload = parseWorkflowJSON(node.payloadText);
        if (!payload || typeof payload !== 'object' || Array.isArray(payload) || JSON.isRawJSON?.(payload)) throw new Error();
      } catch { expert.add(node); }
    }
    if (expert.has(node)) {
      mode.textContent = '使用表单';
      const fixed = {appearance:'固定出现规则参数（必填）', webhook:'固定接收方与级别（必填）'};
      const label = fixed[node.action] || '固定动作参数（留空使用整个事件）';
      fields.append(graphJSON(label, node.payloadText, text => {
        node.payloadText = text;
        changed();
      }));
      if (node.action === 'set_variable') fields.append(pointer());
      return;
    }
    mode.textContent = '专家 JSON';
    const save = () => {
      node.payloadText = JSON.stringify(payload);
      changed();
    };
    const choice = (label, options, selected, onChange) => {
      const control = graphSelect(options, selected, label);
      control.onchange = () => {
        const focused = document.activeElement === control;
        onChange(control.value);
        if (focused && !control.isConnected) {
          fields.querySelector('select[aria-label="' + label + '"]')?.focus({preventScroll:true});
        }
      };
      fields.append(graphField(label, control));
    };
    const select = (label, key, options, redraw = false, defaultValue = '') => {
      if (payload[key] && !options.some(([id]) => id === payload[key])) options.push([payload[key], payload[key] + '（配置中未找到）']);
      choice(label, options, payload[key] || defaultValue, value => {
        payload[key] = value;
        if (key === 'source' || key === 'filter') {
          if (key === 'source') delete payload.filter;
          delete payload.scene;
          delete payload.rule;
          delete payload.event;
        }
        if (key === 'action' && node.action === 'director_scene') {
          delete payload.scene;
          delete payload.mode;
          delete payload.ttl_seconds;
          if (value === 'status') delete payload.id;
          if (value === 'trigger') payload.mode = 'set';
          if (value === 'renew') payload.ttl_seconds = 30;
        }
        if (key === 'mode') {
          if (value === 'set') delete payload.ttl_seconds;
          else payload.ttl_seconds ||= 30;
        }
        save();
        if (redraw) render();
      });
    };
    const textField = (label,key,maxLength) => fields.append(graphText(label, payload[key], value => {
      payload[key] = value;
      save();
    }, {maxLength}));
    const ttlField = max => fields.append(graphText('有效期（秒）', payload.ttl_seconds?.rawJSON ?? payload.ttl_seconds, value => {
      payload.ttl_seconds = Number(value);
      save();
    }, {type:'number', min:1, max}));
    const options = (items, label) => [['',label], ...(items || []).map(item => [item.id,item.id])];
    const videoSources = () => (config.sources || []).flatMap(source => [source, ...(source.virtual_channels || []).map(channel => ({id:source.id + '#' + channel.id}))]);
    const mediaFields = () => {
      select('视频源','source',options(videoSources(),'选择视频源'),true);
      const templates = workflowMediaTemplates(payload.source || '');
      const pairs = templates.map(({id,template}) => [id,template.id]);
      select('滤镜模板','filter',[['','选择模板'],...pairs],true);
      if (payload.source && !pairs.length) fields.append(element('small','danger','请先为当前来源的输出绑定滤镜模板。'));
      return templates.find(item => item.id === payload.filter)?.template;
    };
    if (node.action === 'appearance') {
      payload.action ||= 'trigger';
      const template = mediaFields();
      const rules = workflowAppearanceRules(template);
      function fixEvent() {
        const rule = rules.find(item => item.id === payload.rule);
        if (payload.action === 'trigger' && rule?.mode === 'event') payload.event = rule.event;
        else delete payload.event;
        save();
        render();
      }
      choice('规则命令',[['trigger','触发'],['cancel','取消']],payload.action, action => {
        payload.action = action;
        fixEvent();
      });
      const candidates = rules.filter(rule => payload.action === 'cancel' || ['manual','event'].includes(rule.mode));
      const choices = [['','选择出现规则'], ...candidates.map(rule => [rule.id,rule.id + ' · ' + rule.label])];
      const selected = candidates.find(rule => rule.id === payload.rule);
      if (payload.rule && !selected) choices.push([payload.rule,payload.rule + '（当前命令不可用）']);
      choice('出现规则',choices,payload.rule, id => {
        payload.rule = id;
        fixEvent();
      });
      if (payload.filter && !candidates.length) fields.append(element('small','danger','请先在模板、场景或图层上配置相应的出现规则。'));
      if (payload.event) fields.append(element('small','','固定事件 · ' + payload.event));
      if (selected && payload.action === 'trigger' && (selected.event || '') !== (payload.event || '')) {
        fields.append(element('small','danger','事件标识已变化，请重新选择规则。'));
      }
      return;
    }
    if (node.action === 'webhook') {
      const receivers = [config.webhook, ...(config.webhooks || [])].filter(receiver => receiver?.id && receiver.workflow_events && !receiver.disabled);
      select('Webhook 接收方', 'receiver', options(receivers, '选择接收方'));
      select('通知级别', 'level', [['','选择级别'],['info','信息'],['warning','警告'],['critical','严重']]);
      fields.append(element('small', '', '接收方在「网络与日志」配置并重启生效。动作入队后，可在运行状态查看 HTTP 投递结果。'));
      if (!receivers.length) fields.append(element('small', 'danger', '请先启用至少一个带 ID 的工作流接收方。'));
      return;
    }
    const variable = node.action === 'set_variable';
    const inputs = [['event','整个事件'],['fixed','固定参数']];
    if (variable) inputs.push(['mapping','从事件取值']);
    const source = node.value_path ? 'mapping' : node.payloadText.trim() ? 'fixed' : 'event';
    choice('参数来源', inputs, source, async next => {
      if (next === 'event' && !await confirmAction('使用整个事件', '将清除已填写的固定参数和映射。', '切换')) return render();
      delete node.invalidValue;
      if (next === 'event') {
        node.payloadText = '';
        delete node.value_path;
        changed();
      } else {
        if (variable) {
          payload.namespace ||= 'web';
          payload.type ||= 'string';
          payload.ttl_seconds ||= 60;
          if (next === 'mapping') {
            node.value_path = '/value';
            delete payload.value;
          } else {
            delete node.value_path;
            payload.value = '';
          }
        } else if (node.action === 'director_scene') payload.action ||= 'status';
        save();
      }
      render();
    });
    if (source === 'event') {
      fields.append(element('small','','事件须包含此动作所需的全部参数。'));
      return;
    }
    if (variable) {
      select('写入命名空间','namespace',Object.entries(variableScopeLabels),false,'web');
      textField('写入变量名','key',128);
      select('变量类型','type',Object.entries(variableTypeLabels));
      ttlField(86400);
      if (source === 'mapping') fields.append(pointer());
      else {
        const input = graphText('固定值（JSON）', node.invalidValue ?? JSON.stringify(payload.value), value => {
          try {
            payload.value = parseWorkflowJSON(value);
            delete node.invalidValue;
            input.querySelector('input').setCustomValidity('');
            save();
          } catch {
            input.querySelector('input').setCustomValidity('请填写有效的 JSON 值');
            node.invalidValue = value;
            changed();
          }
        }, {maxLength:4096});
        if (node.invalidValue !== undefined) input.querySelector('input').setCustomValidity('请填写有效的 JSON 值');
        fields.append(input);
      }
      return;
    }
    if (node.action === 'recording_trigger') {
      select('视频源','source',options(videoSources(),'选择视频源'));
      return;
    }
    const template = mediaFields();
    select('场景命令','action',[['status','查询状态'],['trigger','触发场景'],['renew','续期'],['cancel','取消']],true);
    if (payload.action !== 'status') textField('触发标识','id',64);
    if (payload.action === 'trigger') {
      select('场景','scene',options(template?.director_scenes,'选择场景'));
      select('调度方式','mode',Object.entries(directorModes).map(([mode,info]) => [mode,info.title]),true);
    }
    if (payload.action === 'renew' || payload.action === 'trigger' && payload.mode !== 'set') ttlField(3600);
  }
  render();
  return panel;
}

function workflowNodeTitle(node) {
  if (node.hysteresis) return '阈值滞回';
  return node.when ? '条件' : node.script !== undefined ? '脚本' : workflowActionLabels[node.action];
}

// Use the longest path to place shared destinations below both incoming branches.
// A disconnected or cyclic draft must remain editable until the user repairs it.
function workflowLayout(draft) {
  const byID = new Map(draft.nodes.map(node => [node.id,node]));
  const visited = new Set();
  const stack = new Set();
  const order = [];
  const cycles = new Set();
  const finished = [];
  function visit(id) {
    if (stack.has(id)) cycles.add(id);
    const node = byID.get(id);
    if (!node || visited.has(id)) return;
    visited.add(id);
    stack.add(id);
    order.push(node);
    visit(node.next);
    visit(node.else);
    stack.delete(id);
    finished.push(node);
  }
  visit(draft.entry);
  const disconnected = new Set(draft.nodes.filter(node => !visited.has(node.id)));
  for (const node of disconnected) visit(node.id);
  const depth = new Map();
  for (const node of finished.reverse()) {
    for (const id of [node.next, node.else]) {
      if (byID.has(id) && !cycles.has(id)) depth.set(id, Math.max(depth.get(id) || 0, (depth.get(node.id) || 0) + 1));
    }
  }
  const rows = new Map();
  for (const node of order) {
    const level = depth.get(node.id) || 0;
    if (!rows.has(level)) rows.set(level, []);
    rows.get(level).push(node);
  }
  const positions = new Map();
  for (const [level, nodes] of rows) {
    nodes.forEach((node, index) => {
      const x = (nodes.length === 1 ? 112 : 12) + (index % 20) * 200;
      const y = 20 + (level + Math.floor(index / 20)) * 152;
      positions.set(node.id, {x, y});
    });
  }
  return {order, disconnected, cycles, positions};
}

function revealCanvasControl(viewport, control) {
  if (!control) return;
  const box = viewport.getBoundingClientRect();
  const item = control.getBoundingClientRect();
  const offset = (min, max, start, end) => {
    if (start < min) return start - min;
    return Math.max(0, end - max);
  };
  viewport.scrollBy(offset(box.left, box.left + viewport.clientWidth, item.left, item.right),
    offset(box.top, box.top + viewport.clientHeight, item.top, item.bottom));
}

function workflowCanvas(draft, view, changed, connect, focusStep, menuActions) {
  const outer = element('div', 'workflow-overview');
  const viewport = element('div', 'workflow-viewport');
  viewport.tabIndex = 0;
  viewport.setAttribute('aria-label', '工作流画布');
  const extent = element('div', 'workflow-extent');
  const board = element('div', 'workflow-board');
  const outline = element('ol', 'workflow-map');
  outline.setAttribute('aria-label', '工作流连线');
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('aria-hidden','true');
  board.append(svg, outline);
  extent.append(board);
  viewport.append(extent);
  const scale = element('output');
  scale.setAttribute('aria-label', '画布缩放');
  const zoom = amount => {
    const previous = view.zoom;
    view.zoom = Math.min(1.6, Math.max(.5, Math.round((previous + amount) * 10) / 10));
    const ratio = view.zoom / previous;
    const left = (viewport.scrollLeft + viewport.clientWidth / 2) * ratio;
    const top = (viewport.scrollTop + viewport.clientHeight / 2) * ratio;
    paint();
    viewport.scrollLeft = left - viewport.clientWidth / 2;
    viewport.scrollTop = top - viewport.clientHeight / 2;
  };
  const minus = button('−', () => zoom(-.1));
  const plus = button('+', () => zoom(.1));
  minus.setAttribute('aria-label','缩小画布');
  plus.setAttribute('aria-label','放大画布');
  const auto = button('自动排列', () => {
    if (draft.positions) {
      delete draft.positions;
      changed();
    }
    layout = workflowLayout(draft);
    paint();
    viewport.scrollTo(0, 0);
  });
  const controls = row(minus,scale,plus,auto);
  controls.classList.add('workflow-zoom');
  outer.append(controls, viewport, element('small','','拖动标题移位，方向键微调。点选出口和目标或拖动连线。'));
  let layout;
  let routes;
  function paint() {
    const points = layout.positions;
    let width = 0, height = 0;
    for (const step of outline.children) {
      const point = points.get(step.dataset.node);
      step.style.left = point.x + 'px';
      step.style.top = point.y + 'px';
      width = Math.max(width, point.x + 196);
      height = Math.max(height, point.y + 132);
    }
    for (const {source, key, edge} of routes) {
      const from = points.get(source.id);
      const to = points.get(source[key]);
      const x = from.x + (source.when ? (key === 'next' ? 46 : 138) : 92);
      const y = from.y + 104;
      const end = to.x + 92;
      const turn = Math.max(20, (to.y - y) / 2);
      edge.setAttribute('d', 'M'+x+' '+y+' C'+x+' '+(y+turn)+' '+end+' '+(to.y-turn)+' '+end+' '+to.y);
    }
    board.style.width = width + 'px';
    board.style.height = height + 'px';
    board.style.transform = 'scale(' + view.zoom + ')';
    extent.style.width = Math.ceil(width * view.zoom) + 'px';
    extent.style.height = Math.ceil(height * view.zoom) + 'px';
    scale.value = Math.round(view.zoom * 100) + '%';
    minus.disabled = view.zoom <= .5;
    plus.disabled = view.zoom >= 1.6;
  }
  function movable(handle, id) {
    let drag, moved = false;
    const move = (x, y) => {
      const bound = n => Math.max(0, Math.min(4096, Math.round(n)));
      layout.positions.set(id, {x:bound(x), y:bound(y)});
      draft.positions = Object.fromEntries(layout.positions);
      if (!moved) changed();
      paint();
    };
    handle.onkeydown = event => {
      const delta = {ArrowLeft:[-1,0], ArrowRight:[1,0], ArrowUp:[0,-1], ArrowDown:[0,1]}[event.key];
      if (!delta) return;
      event.preventDefault();
      const {x,y} = layout.positions.get(id);
      const unit = event.shiftKey ? 16 : 4;
      move(x + delta[0] * unit, y + delta[1] * unit);
      revealCanvasControl(viewport, handle);
    };
    handle.onpointerdown = event => {
      if (!event.isPrimary || event.button !== 0) return;
      moved = false;
      drag = {id:event.pointerId, x:event.clientX, y:event.clientY, start:layout.positions.get(id)};
      handle.setPointerCapture(event.pointerId);
    };
    handle.onpointermove = event => {
      if (!drag || event.pointerId !== drag.id) return;
      const dx = event.clientX - drag.x, dy = event.clientY - drag.y;
      if (!moved && Math.hypot(dx, dy) < 5) return;
      move(drag.start.x + dx / view.zoom, drag.start.y + dy / view.zoom);
      moved = true;
    };
    handle.onlostpointercapture = () => { drag = null; };
    handle.addEventListener('click', event => {
      if (moved && event.detail) event.stopImmediatePropagation();
      moved = false;
    }, true);
  }
  function update() {
    layout = workflowLayout(draft);
    for (const [id, point] of Object.entries(draft.positions || {})) layout.positions.set(id,point);
    routes = [];
    svg.replaceChildren();
    renderMap(outline, layout, draft, connect, focusStep, menuActions, movable);
    for (const source of layout.order) {
      for (const key of ['next','else']) {
        if (!layout.positions.has(source[key])) continue;
        const edge = document.createElementNS(svg.namespaceURI, 'path');
        edge.dataset.branch = key;
        edge.setAttribute('fill','none');
        routes.push({source, key, edge});
        svg.append(edge);
      }
    }
    paint();
  }
  return {outer, outline, viewport, update};
}

function renderMap(outline, {order, cycles, disconnected}, draft, connect, focusStep, menuActions, movable) {
  outline.replaceChildren();
  outline.classList.remove('is-linking');
  let linking;
  function selectPort(control, node, key) {
    linking?.control.setAttribute('aria-pressed','false');
    const clear = linking?.control === control;
    linking = clear ? null : {control, node, key};
    control.setAttribute('aria-pressed',String(!clear));
    outline.classList.toggle('is-linking',Boolean(linking));
  }
  function completeLink(node) {
    if (!linking) return focusStep(node.id);
    if (linking.node === node) return;
    const {control, node:source, key} = linking;
    selectPort(control,source,key);
    connect(source,key,node.id);
  }
  outline.onkeydown = event => {
    if (event.key === 'Escape' && linking) selectPort(linking.control, linking.node, linking.key);
  };
  for (const node of order) {
    const step = element('li');
    step.dataset.node = node.id;
    const tag = cycles.has(node.id) ? '循环' : disconnected.has(node) ? '未连通' : node.id === draft.entry ? '入口' : '';
    step.classList.toggle('invalid',tag === '循环' || tag === '未连通');
    const heading = button('',() => completeLink(node),'workflow-step-link');
    heading.setAttribute('aria-label','定位或连接 ' + node.id);
    heading.title = node.id + ' · 拖动标题移动步骤，方向键微调';
    heading.append(element('strong','ellipsis',node.id),element('span','ellipsis',[workflowNodeTitle(node),tag].filter(Boolean).join(' · ')));
    movable(heading, node.id);
    step.append(heading, objectMenu(step, node.id, () => menuActions(node)));
    const ports = element('div','workflow-ports');
    step.ondragover = event => {
      if (linking && linking.node !== node) event.preventDefault();
    };
    step.ondrop = event => {
      if (!linking) return;
      event.preventDefault();
      completeLink(node);
    };
    for (const [key,label] of node.when ? [['next','成立'],['else','不成立']] : [['next','下一步']]) {
      const port = button(label + ' → ' + (node[key] || '结束'),() => selectPort(port,node,key),'workflow-port');
      port.setAttribute('aria-label',node.id + ' 从' + label + '连线');
      port.setAttribute('aria-pressed','false');
      port.draggable = true;
      port.ondragstart = event => {
        if (linking?.control !== port) selectPort(port,node,key);
        event.dataTransfer.setData('text/plain',node.id);
        event.dataTransfer.effectAllowed = 'link';
      };
      port.ondragend = () => { if (linking?.control === port) selectPort(port,node,key); };
      port.title = port.textContent;
      ports.append(port);
    }
    step.append(ports);
    outline.append(step);
  }
}

async function renderWorkflowGraphPanel(panel, signal, refreshHistory, statusPanel, historyPanel, reference) {
  const path = '/api/workflow/graphs';
  const body = element('div', 'workflow-command');
  const feedback = element('div');
  feedback.className = 'workflow-feedback';
  feedback.setAttribute('aria-live', 'polite');
  panel.append(body);
  const debugArea = element('details', 'workflow-debug-area');
  debugArea.id = 'automation-workflow-debug';
  debugArea.open = true;
  const summary = element('summary', '', '调试与执行记录');
  const debugContent = element('div', 'workflow-debug-content');
  const resultArea = element('div', 'workflow-results');
  debugArea.append(summary, debugContent);
  const debugResult = element('div','workflow-debug-result');
  debugResult.setAttribute('aria-live','polite');
  resultArea.append(debugResult,feedback);
  const view = {zoom:1, active:'workflow-map'};
  let showView;
  let pendingFocus;
  let viewport;
  let pan;
  let state, draft, savedID = '', sample = '{}';
  let changed = false, busy = false, selectedID = '';
  let setFile, setPlan;
  let setError = '';
  const expert = new WeakSet();
  const sampleHot = new WeakSet();
  function sampleState(nodes) {
    const hot = nodes.filter(node => node.hysteresis && sampleHot.has(node));
    return hot.length ? Object.fromEntries(hot.map(node => [node.id, true])) : undefined;
  }
  const draftStatus = element('small', 'workflow-draft-status');
  draftStatus.setAttribute('role','status');
  const markChanged = () => {
    changed = true;
    draftStatus.textContent = '有未保存的更改';
    feedback.replaceChildren();
    debugResult.replaceChildren();
    for (const item of body.querySelectorAll('.workflow-map [data-result]')) delete item.dataset.result;
  };
  const saved = () => state.current.graphs.find(graph => graph.id === savedID);
  const showError = error => {
    if (error.name === 'AbortError') return;
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    feedback.replaceChildren(element('p', 'danger', error.message));
    revealDebug();
  };
  function revealCompactWorkspace(navigation) {
    const toolbar = document.querySelector('.toolbar');
    window.scrollBy(0, navigation.getBoundingClientRect().top - toolbar.getBoundingClientRect().bottom - 8);
  }
  function revealDebug() {
    debugArea.open = true;
    if (automationCompact.matches) {
      showView?.('workflow-debug');
      pendingFocus = summary;
      const navigation = body.querySelector('.automation-views');
      if (navigation) revealCompactWorkspace(navigation);
      else debugArea.scrollIntoView({block:'start'});
      return;
    }
    resultArea.scrollIntoView({block:'nearest'});
  }
  const run = async action => {
    if (busy) return;
    busy = true;
    const previous = document.activeElement;
    body.setAttribute('aria-busy','true');
    body.inert = true;
    try { await action(); } catch (error) { showError(error); }
    finally {
      busy = false;
      body.removeAttribute('aria-busy');
      body.inert = false;
      const target = pendingFocus || previous;
      pendingFocus = undefined;
      if (document.activeElement === document.body && target?.isConnected) target.focus({preventScroll:true});
    }
  };
  async function load(id) {
    state = await workflowRequest('GET', undefined, signal, path);
    state.current.graphs ||= [];
    if (savedID !== id) {
      selectedID = '';
      pan = undefined;
      viewport = undefined;
    }
    savedID = state.current.graphs.some(graph => graph.id === id) ? id : state.current.graphs[0]?.id || '';
    draft = savedID ? graphDraft(saved()) : null;
    if (reference && savedID === reference.graphID) {
      selectedID = reference.nodeID;
      view.active = 'workflow-properties';
    }
    reference = undefined;
    changed = false;
    feedback.replaceChildren();
    draw();
  }
  function update(operation, command) {
    return workflowRequest('POST', {operation, revision: state.current.revision, ...command}, signal, path);
  }
  function workflowSetControls(region, input, browse) {
    region.replaceChildren();
    input.onchange = () => run(async () => {
      const chosen = input.files[0];
      input.value = '';
      if (!chosen) return;
      setFile = chosen;
      await preflight();
    });
    region.hidden = !setFile;
    if (!setFile) return;
    const heading = element('h3', '', '工作流集合预检');
    heading.tabIndex = -1;
    region.append(heading, element('p', 'workflow-set-file', setFile.name));
    if (setError) {
      const error = element('p', 'danger', setError);
      error.setAttribute('role', 'status');
      region.append(error);
    }
    if (setPlan) {
      region.append(element('p', 'description', '版本 ' + setPlan.revision + ' · 应用后保留 ' + setPlan.total + ' 个工作流，全部暂停。'));
      const changes = element('dl', 'workflow-set-changes');
      for (const [key, label] of [['added','新增'],['updated','变更'],['removed','移除'],['unchanged','未变']]) {
        const group = element('div');
        const ids = setPlan[key];
        group.dataset.change = key;
        group.append(element('dt', '', label + ' · ' + ids.length), element('dd', '', ids.join('、') || '无'));
        changes.append(group);
      }
      region.append(changes);
    }
    async function preflight(refresh = false) {
      setPlan = undefined;
      setError = '';
      try {
        if (setFile.size > 2 * 1024 * 1024) throw new Error('工作流集合 YAML 最大为 2 MiB。');
        const current = refresh ? (await workflowRequest('GET', undefined, signal, path)).current : state.current;
        setPlan = await workflowSetRequest(path, signal, 'preview', setFile, workflowRevisionText(current.revision));
      } catch (error) {
        if (error.status === 401 || error.name === 'AbortError') throw error;
        setError = error.message;
      }
      workflowSetControls(region, input, browse);
      pendingFocus = region.querySelector('h3');
    }
    const cancel = button('取消预检', () => {
      setFile = setPlan = undefined;
      setError = '';
      workflowSetControls(region, input, browse);
      browse.focus();
    }, 'quiet');
    const actions = row(cancel, button('重新读取并预检', () => run(() => preflight(true)), 'quiet'));
    if (setPlan) actions.append(button('应用整组工作流', () => run(async () => {
      const warning = changed ? '也会清除当前未保存的草稿。' : '';
      if (!await confirmAction('替换工作流集合', '应用将替换已保存的全部工作流，导入项均暂停。' + warning, '替换并暂停')) return;
      try {
        await workflowSetRequest(path, signal, 'apply', setFile, setPlan.revision, setPlan.file);
      } catch (error) {
        if (error.status !== 409) throw error;
        setPlan = undefined;
        setError = error.message;
        workflowSetControls(region, input, browse);
        pendingFocus = region.querySelector('h3');
        return;
      }
      setFile = setPlan = undefined;
      setError = '';
      await load(savedID);
      await refreshHistory();
      feedback.replaceChildren(element('p', '', '工作流集合已替换。请逐个检查后启用。'));
      revealDebug();
    })));
    region.append(actions);
  }
  function draw() {
    rememberPan();
    viewport = showView = undefined;
    delete body.dataset.automationView;
    body.replaceChildren();
    debugResult.replaceChildren();
    debugContent.replaceChildren(resultArea, statusPanel, historyPanel);
    body.append(debugArea);
    const revision = workflowRevisionText(state.current.revision);
    draftStatus.textContent = changed ? '有未保存的更改' : revision === '0' ? '' : '版本 ' + revision;
    const picker = graphSelect([['', '选择已保存的工作流'], ...state.current.graphs.map(graph => [graph.id, graph.name || graph.id])], savedID, '已保存的工作流');
    picker.onchange = async () => {
      if (changed && !await confirmAction('切换工作流', '放弃尚未保存的工作流修改？', '放弃更改')) { picker.value = savedID; return; }
      selectedID = '';
      pan = undefined;
      viewport = undefined;
      view.active = 'workflow-map';
      savedID = picker.value;
      draft = savedID ? graphDraft(saved()) : null;
      changed = false;
      feedback.replaceChildren();
      draw();
    };
    async function createDraft(preset) {
      if (changed && !await confirmAction('新建工作流', '放弃尚未保存的工作流修改？', '放弃更改')) return;
      selectedID = '';
      pan = undefined;
      viewport = undefined;
      view.active = 'workflow-map';
      savedID = '';
      draft = {id:'', name:'', entry:'step-1', paused:true, cooldown_seconds:0, nodes:[{id:'step-1', action:'set_variable', payloadText:''}]};
      sample = '{}';
      if (preset === 'threshold') {
        draft.name = '温度滞回看板';
        draft.nodes = [
          {id:'step-1', hysteresis:temperatureThreshold(), next:'step-2'},
          {id:'step-2', script:'temperature = round(read("/event/temperature"), 1)\nhot = read("/hot")\nedge = read("/edge")\nlabel = choose(hot, "高温 ", "正常 ") + text(temperature) + " °C"', next:'step-3'},
          {id:'step-3', action:'set_variable', payloadText:'{"namespace":"business","key":"display.temperature","type":"string","ttl_seconds":60}', value_path:'/label'}
        ];
        sample = JSON.stringify(scriptTemplates.temperature.example(), null, 2);
      } else if (preset) {
        draft.name = '温度看板';
        draft.nodes = [
          {id:'step-1',script:preset.source,next:'step-2'},
          {id:'step-2',action:'set_variable',payloadText:'{"key":"display.temperature","type":"string","ttl_seconds":60}',value_path:'/label'}
        ];
        sample = JSON.stringify(preset.example(), null, 2);
      }
      markChanged();
      draw();
      body.querySelector('.workflow-setup input')?.focus();
    }
    const create = button('新建工作流', () => createDraft());
    create.disabled = state.current.graphs.length >= 8;
    const template = button('温度看板示例', () => createDraft(scriptTemplates.temperature), 'quiet');
    template.disabled = create.disabled;
    const threshold = button('温度滞回示例', () => createDraft('threshold'), 'quiet');
    threshold.disabled = create.disabled;
    const upload = element('input');
    upload.type = 'file';
    upload.accept = '.yaml,.yml';
    upload.hidden = true;
    upload.setAttribute('aria-label', '工作流 YAML 文件');
    upload.onchange = () => run(async () => {
      const file = upload.files[0];
      upload.value = '';
      if (!file) return;
      if (file.size > 65536) throw new Error('工作流 YAML 最大为 64 KiB。');
      const yaml = new TextDecoder('utf-8', {fatal:true}).decode(await file.arrayBuffer());
      const result = await workflowRequest('POST', {operation:'import_yaml', yaml}, signal, path);
      if (changed && !await confirmAction('导入工作流', '导入会替换当前草稿，已保存的版本仍可使用。', '导入草稿', false)) return;
      const imported = graphDraft(result.graph);
      const duplicate = state.current.graphs.some(graph => graph.id === imported.id);
      if (duplicate) imported.id = '';
      draft = imported;
      pan = undefined;
      viewport = undefined;
      view.active = 'workflow-map';
      selectedID = savedID = '';
      sample = '{}';
      markChanged();
      draw();
      feedback.replaceChildren(element('p', '', duplicate ? '已有同名工作流，请填写新 ID。' : '已导入暂停的草稿，请模拟后保存。'));
      revealDebug();
    });
    const importFile = button('导入 YAML', () => upload.click(), 'quiet');
    importFile.disabled = create.disabled;
    const exportFile = button('导出 YAML', () => run(async () => {
      const result = await workflowRequest('POST', {operation:'export_yaml', graph:graphBody(draft)}, signal, path);
      download(new Blob([result.yaml], {type:'application/yaml'}), draft.id + '.yaml');
    }), 'quiet');
    exportFile.disabled = !draft;
    const setUpload = element('input');
    setUpload.type = 'file';
    setUpload.accept = '.yaml,.yml';
    setUpload.hidden = true;
    setUpload.setAttribute('aria-label', '整组工作流 YAML 文件');
    const importSet = button('导入整组', () => setUpload.click(), 'quiet');
    const exportSet = button('下载整组', () => run(async () => {
      const blob = await workflowSetRequest(path, signal, 'export');
      download(blob, 'streambridge-workflows.yaml');
    }), 'quiet');
    const setRegion = element('section', 'workflow-set-preview');
    setRegion.setAttribute('aria-label', '工作流集合预检');
    body.prepend(row(picker, draftStatus, template, threshold, create), upload, setUpload);
    const fileTools = row(importFile, exportFile, importSet, exportSet);
    fileTools.classList.add('workflow-files');
    debugArea.before(fileTools, setRegion);
    workflowSetControls(setRegion, setUpload, importSet);
    if (state.versions?.length) {
      const version = graphSelect(state.versions.map(item => [workflowRevisionText(item.revision), '版本 ' + workflowRevisionText(item.revision) + ' · ' + new Date(item.saved).toLocaleString()]), workflowRevisionText(state.versions[0].revision), '工作流历史版本');
      const versions = element('details','workflow-versions');
      versions.append(element('summary','','版本历史与恢复'), row(version, button('恢复所选版本', () => run(async () => {
        if (!await confirmAction('恢复工作流', '恢复此版本的全部工作流和暂停状态？', '恢复版本')) return;
        const archived = state.versions.find(item => workflowRevisionText(item.revision) === version.value);
        await update('restore', {restore_revision:archived.revision});
        await load(savedID);
        await refreshHistory();
        feedback.replaceChildren(element('p', '', '已恢复工作流版本。'));
        revealDebug();
      }), 'quiet')));
      fileTools.prepend(versions);
    }
    if (!draft) {
      debugArea.before(element('p','description','从空白流程开始，或载入温度看板示例，模拟传感器事件到动态文字变量的完整路径。'));
      return;
    }
    const inspector = element('div', 'workflow-inspector');
    inspector.id = 'automation-workflow-properties';
    const back = button('返回执行路径', () => views.show('workflow-map', true), 'quiet workflow-back');
    const selectNode = (id, focus = false) => {
      const node = draft.nodes.find(item => item.id === id);
      if (!node) return;
      selectedID = id;
      const refreshProperty = control => {
        const label = control.getAttribute('aria-label');
        selectNode(id);
        const replacement = [...inspector.querySelectorAll('select')].find(input => input.getAttribute('aria-label') === label);
        replacement?.focus({preventScroll:true});
      };
      inspector.replaceChildren(back, drawNode(node, updateOutline, removeNode, refreshProperty));
      for (const step of outline.children) step.querySelector('.workflow-step-link').setAttribute('aria-current', String(step.dataset.node === id));
      if (focus) focusNode();
    };
    const focusNode = () => {
      if (automationCompact.matches) showView('workflow-properties', true);
      else inspector.querySelector('select')?.focus();
    };
    const connect = (source,key,id) => {
      source[key] = id;
      markChanged();
      updateOutline();
      selectNode(source.id);
      const item = [...outline.children].find(item => item.dataset.node === source.id);
      item.querySelector('button').focus();
    };
    async function removeNode(node) {
      if (draft.nodes.length <= 1 || !await confirmAction('删除步骤', '删除 ' + node.id + ' 并断开相关连线？', '删除步骤')) return;
      draft.nodes = draft.nodes.filter(item => item !== node);
      if (draft.positions) delete draft.positions[node.id];
      if (draft.entry === node.id) draft.entry = draft.nodes[0].id;
      for (const item of draft.nodes) {
        if (item.next === node.id) delete item.next;
        if (item.else === node.id) delete item.else;
      }
      if (selectedID === node.id) selectedID = draft.entry;
      markChanged();
      draw();
    }
    function addStep(original) {
      if (draft.nodes.length >= 24) return;
      let i = draft.nodes.length + 1;
      while (draft.nodes.some(node => node.id === 'step-' + i)) i++;
      const id = 'step-' + i;
      const node = original ? structuredClone(original) : {action:'set_variable', payloadText:''};
      delete node.next;
      delete node.else;
      node.id = id;
      draft.nodes.push(node);
      selectedID = id;
      view.active = 'workflow-properties';
      markChanged();
      draw();
      if (automationCompact.matches) showView('workflow-properties', true);
      else body.querySelector('.workflow-inspector select')?.focus();
    }
    const menuActions = node => [
      {label:'编辑步骤', run:() => selectNode(node.id, true)},
      {label:'单步调试', run:() => {
        selectNode(node.id);
        inspector.querySelector('.workflow-debug').click();
      }},
      {label:'复制步骤', disabled:draft.nodes.length >= 24, run:() => addStep(node)},
      {label:'设为入口', disabled:draft.entry === node.id, run:() => {
        draft.entry = selectedID = node.id;
        markChanged();
        draw();
      }},
      {label:'断开出口', disabled:!node.next && !node.else, run:() => {
        delete node.next;
        delete node.else;
        markChanged();
        updateOutline();
        selectNode(node.id);
      }},
      {label:'删除步骤', danger:true, disabled:draft.nodes.length <= 1, run:() => removeNode(node)}
    ];
    const canvas = workflowCanvas(draft, view, markChanged, connect, id => selectNode(id, true), menuActions);
    viewport = canvas.viewport;
    viewport.addEventListener('scroll', rememberPan, {passive:true});
    const outline = canvas.outline;
    const views = automationViews(body, '工作流编辑视图', [
      ['workflow-map', '画布'], ['workflow-properties', '属性'], ['workflow-debug', '调试']
    ], id => {
      view.active = id;
      const target = id === 'workflow-map' ? outline.querySelector('[aria-current=true]') :
        id === 'workflow-properties' ? inspector.querySelector('select') : summary;
      if (id === 'workflow-debug') debugArea.open = true;
      target?.focus({preventScroll:true});
      revealCompactWorkspace(views.navigation);
      if (id === 'workflow-map') {
        if (pan) viewport.scrollTo(pan);
        revealCanvasControl(viewport, target);
      }
    });
    showView = (id, focus = false) => {
      rememberPan();
      view.active = id;
      views.show(id, focus);
      if (id === 'workflow-map' && !focus && pan) viewport.scrollTo(pan);
    };
    showView(view.active);
    const updateOutline = () => {
      canvas.update();
      for (const step of outline.children) step.querySelector('.workflow-step-link').setAttribute('aria-current', String(step.dataset.node === selectedID));
    };
    const showTrace = (title, trace, valid) => {
      for (const item of outline.children) {
        item.dataset.result = trace?.find(step => step.id === item.dataset.node)?.outcome || 'skipped';
      }
      feedback.replaceChildren(element('p',valid ? '' : 'danger',title),renderWorkflowTrace(trace));
      revealDebug();
    };
    updateOutline();
    const entry = graphSelect(draft.nodes.map(node => [node.id, node.id]), draft.entry, '入口步骤');
    entry.onchange = () => { draft.entry = entry.value; markChanged(); updateOutline(); };
    const setup = row(
      graphText('工作流 ID', draft.id, value => { draft.id = value; markChanged(); }, {readOnly: Boolean(savedID), maxLength:48}),
      graphText('名称', draft.name, value => { draft.name = value; markChanged(); }, {maxLength:40}),
      graphText('冷却时间（秒）', draft.cooldown_seconds || 0, value => { draft.cooldown_seconds = Number(value); markChanged(); }, {type:'number', min:0, max:3600}),
      graphText('输入防抖（毫秒）', draft.debounce_ms || 0, value => { draft.debounce_ms = Number(value); markChanged(); }, {type:'number', min:0, max:60000}),
      graphField('入口步骤', entry),
      graphText('回放保留（秒）', draft.replay_ttl_seconds || 0, value => { draft.replay_ttl_seconds = Number(value); markChanged(); }, {type:'number', min:0, max:600}));
    setup.classList.add('workflow-setup');
    debugArea.before(setup, workflowTriggerFields(draft,state.automatic,markChanged,draw));
    if (savedID) fileTools.prepend(element('p', 'description', (saved().paused ? '已暂停' : '运行中') + ' · HTTP 输入节点 graph.' + savedID));
    const library = element('div','workflow-library');
    library.append(element('h3','','节点库'));
    const presets = [
      ['条件', {when:{operator:'exists',path:'/value'}, operandText:'0',payloadText:''}],
      ['阈值滞回', {hysteresis:temperatureThreshold()}],
      ['脚本', {script:scriptTemplates.temperature.source,payloadText:''}],
      ...Object.entries(workflowActionLabels).map(([action,title]) => [title,{action,payloadText:''}])
    ];
    for (const [title,preset] of presets) {
      const create = button(title, () => addStep(preset),'quiet');
      create.setAttribute('aria-label','添加' + title);
      create.disabled = draft.nodes.length >= 24;
      library.append(create);
    }
    library.append(element('small','',draft.nodes.length + ' / 24 步'));
    const map = element('div','workflow-map-panel');
    map.id = 'automation-workflow-map';
    map.append(library,canvas.outer);
    const workbench = element('div','workflow-workbench');
    workbench.append(map,inspector);
    debugArea.before(views.navigation,workbench);
    if (pan) viewport.scrollTo(pan);
    selectNode(draft.nodes.some(item => item.id === selectedID) ? selectedID : draft.entry);
    const testArea = element('section','workflow-test');
    debugContent.prepend(testArea);
    const save = button('保存工作流', () => run(async () => {
      const invalid = body.querySelector('input:invalid');
      if (invalid) return invalid.reportValidity();
      if (!savedID && state.current.graphs.some(graph => graph.id === draft.id)) throw new Error('已有相同 ID 的工作流。');
      const result = await update('save', {graph:graphBody(draft)});
      await load(draft.id);
      await refreshHistory();
      feedback.replaceChildren(element('p', '', '工作流已保存，版本 ' + workflowRevisionText(result.current.revision) + '。'));
      revealDebug();
    }), 'primary');
    const changeSample = value => {
      sample = value;
      feedback.replaceChildren();
      debugResult.replaceChildren();
      for (const item of outline.children) delete item.dataset.result;
    };
    const sampleBox = graphJSON('事件样本 JSON', sample, changeSample);
    sampleBox.classList.add('workflow-sample');
    if (draft.interval_seconds || draft.schedule || draft.alert) {
      const example = button('载入自动触发样本', () => {
        const event = {at: Math.floor(Date.now() / 1000), trigger:'interval'};
        if (draft.schedule) {
          event.trigger = 'calendar';
          event.date = new Date().toISOString().slice(0,10);
        }
        if (draft.alert) Object.assign(event, draft.alert, {trigger:'alert', edge:draft.alert.edge === 'both' ? 'raised' : draft.alert.edge});
        changeSample(JSON.stringify(event,null,2));
        sampleBox.querySelector('textarea').value = sample;
      },'quiet');
      testArea.append(row(example));
    }
    testArea.append(sampleBox);
    const actions = row(button('模拟执行', () => run(async () => {
      const result = await workflowRequest('POST', {operation:'simulate', graph:graphBody(draft), payload:readSample(), initial_hot:sampleState(draft.nodes)}, signal, path);
      showTrace(result.valid ? '样本事件通过。' : '样本事件在以下路径校验失败。',result.trace,result.valid);
    })), save);
    if (savedID) {
      const active = !saved().paused;
      const trigger = button('执行已保存版本', () => run(async () => {
        if (changed) throw new Error('请先保存当前修改，或使用模拟执行。');
        if (!await confirmAction('执行工作流', '使用当前样本执行已保存的工作流？', '执行', false)) return;
        const id = workflowEventID();
        try {
          const result = await workflowRequest('POST', {operation:'trigger', id:savedID, revision:state.current.revision, event_id:id, payload:readSample()}, signal, path);
          if (result.execution?.pending) {
            feedback.replaceChildren(element('p','','已接收，防抖结束后可刷新记录查看结果。'));
            revealDebug();
          }
          else showTrace('执行完成。',result.execution?.trace,true);
        } finally { await refreshHistory(); }
      }));
      trigger.disabled = !active;
      actions.append(trigger, button(active ? '暂停' : '启用', () => run(async () => {
        if (changed) throw new Error('请先保存当前修改。');
        await update(active ? 'pause' : 'resume', {id:savedID});
        await load(savedID);
        await refreshHistory();
      })), button('删除', () => run(async () => {
        if (!await confirmAction('删除工作流', '删除工作流 ' + savedID + '？', '删除工作流')) return;
        await update('delete', {id:savedID});
        await load('');
        await refreshHistory();
      }), 'quiet'));
    }
    actions.classList.add('workflow-actions');
    debugArea.before(actions);
  }
  function rememberPan() {
    if (viewport?.clientWidth) pan = {top:viewport.scrollTop, left:viewport.scrollLeft};
  }
  function drawNode(node, updateOutline, removeNode, refreshProperty) {
    const card = element('section', 'workflow-card workflow-command');
    card.dataset.node = node.id;
    const remove = button('删除步骤', () => removeNode(node), 'quiet');
    remove.disabled = draft.nodes.length <= 1;
    const debug = button('单步调试', () => run(async () => {
      try {
        const step = graphBody({nodes:[node]}).nodes[0];
        const result = await workflowRequest('POST', {operation:'debug', step, payload:readSample(), initial_hot:sampleState([node])}, signal, path);
        const title = result.valid ? '调试通过' : '调试失败';
        debugResult.replaceChildren(element('strong',result.valid ? '' : 'danger',title), renderWorkflowTrace(result.trace));
        if (result.debug.output !== undefined) debugResult.append(element('pre','workflow-script-output',JSON.stringify(result.debug.output,null,2)));
        if (result.valid) debugResult.append(element('small','', '下一步 · ' + (result.debug.next || '结束')));
      } catch (error) {
        if (error.name === 'AbortError' || error.status === 401) throw error;
        debugResult.replaceChildren(element('p','danger',error.message));
      }
      revealDebug();
    }));
    debug.classList.add('workflow-debug');
    debug.setAttribute('aria-label',node.id + ' 单步调试');
    card.append(row(element('h3', '', '步骤属性 · ' + node.id), debug, remove));
    const current = node.hysteresis ? 'hysteresis' : node.when ? 'condition' : node.script !== undefined ? 'script' : node.action;
    const type = graphSelect([['condition', '条件'], ['hysteresis','阈值滞回'], ['script', '脚本'], ...Object.entries(workflowActionLabels)], current, node.id + ' 类型');
    type.onchange = () => {
      delete node.invalidValue;
      expert.delete(node);
      sampleHot.delete(node);
      delete node.script;
      delete node.retries;
      delete node.hysteresis;
      delete node.action;
      delete node.when;
      delete node.else;
      delete node.value_path;
      delete node.operandText;
      node.payloadText = '';
      if (type.value === 'hysteresis') {
        node.hysteresis = temperatureThreshold();
      } else if (type.value === 'script') {
        node.script = scriptTemplates.temperature.source;
      } else if (type.value === 'condition') {
        node.when = {operator:'exists', path:'/value'};
        node.operandText = '0';
      } else {
        node.action = type.value;
      }
      markChanged();
      updateOutline();
      refreshProperty(type);
    };
    card.append(graphField('类型', type));
    const branches = [['', '结束'], ...draft.nodes.filter(item => item !== node).map(item => [item.id, item.id])];
    const link = (key, title) => {
      const control = graphSelect(branches, node[key], node.id + ' ' + title);
      control.dataset.edge = key;
      control.onchange = () => { node[key] = control.value; markChanged(); updateOutline(); };
      return graphField(title, control);
    };
    if (node.hysteresis) {
      card.classList.add('workflow-hysteresis-card');
      const spec = node.hysteresis;
      const namespace = graphSelect(['business','camera','web'].map(value => [value,value]), spec.namespace, node.id + ' 状态命名空间');
      namespace.onchange = () => { spec.namespace = namespace.value; markChanged(); };
      const input = (label,key,options) => graphText(label, spec[key], value => {
        spec[key] = key === 'ttl_seconds' ? Number(value) : value;
        markChanged();
      }, options);
      const initial = graphSelect([['cold','正常'],['hot','已触发']], sampleHot.has(node) ? 'hot' : 'cold', node.id + ' 模拟初始状态');
      initial.onchange = () => {
        if (initial.value === 'hot') sampleHot.add(node);
        else sampleHot.delete(node);
        debugResult.replaceChildren();
        feedback.replaceChildren();
        for (const item of body.querySelectorAll('.workflow-map [data-result]')) delete item.dataset.result;
      };
      card.append(graphField('状态命名空间', namespace), input('状态变量名','key',{maxLength:128}),
        input('事件 JSON 指针','path',{maxLength:128}), input('上限（达到即触发）','high',{maxLength:64}),
        input('下限（达到即解除）','low',{maxLength:64}), input('状态有效期（秒）','ttl_seconds',{type:'number', min:1, max:86400}),
        link('next','下一步'), graphField('模拟初始状态（仅调试）', initial),
        element('p','description','上下限之间延用上次状态，有效读数刷新 TTL。后续可读 /hot、/edge 或 /event 下的读数。'));
    } else if (node.script !== undefined) {
      card.classList.add('workflow-script-card');
      const loadTemplate = preset => {
        sample = JSON.stringify(preset.example(), null, 2);
        body.querySelector('.workflow-sample textarea').value = sample;
      };
      card.append(workflowScriptEditor(node, () => { markChanged(); debugResult.replaceChildren(); }, loadTemplate), link('next', '下一步'));
    } else if (node.when) {
      const operator = graphSelect(Object.entries(workflowOperators), node.when.operator, node.id + ' 比较方式');
      operator.onchange = () => {
        node.when.operator = operator.value;
        markChanged();
        refreshProperty(operator);
      };
      card.append(graphText('事件 JSON 指针', node.when.path, value => { node.when.path = value; markChanged(); }, {maxLength:128}), graphField('比较方式', operator));
      if (!['exists', 'missing'].includes(node.when.operator)) {
        card.append(graphText('比较值（JSON）', node.operandText, value => { node.operandText = value; markChanged(); }, {maxLength:1024}));
      }
      card.append(link('next', '条件成立'), link('else', '条件不成立'));
    } else {
      card.append(workflowActionFields(node, expert, markChanged));
      const retries = graphSelect([['0','不重试'], ['1','重试 1 次'], ['2','重试 2 次']],String(node.retries || 0), node.id + ' 临时失败重试');
      retries.onchange = () => { node.retries = Number(retries.value); markChanged(); };
      card.append(graphField('临时失败重试',retries));
      card.append(link('next', '下一步'));
    }
    return card;
  }
  function readSample() {
    try { return parseWorkflowJSON(sample); }
    catch { throw new Error('事件样本必须是有效 JSON。'); }
  }
  try { await load(reference?.graphID || ''); } catch (error) { panel.append(feedback); showError(error); }
}
