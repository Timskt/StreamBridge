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
  collect_variable: '集合与时间窗口',
  recording_trigger: '触发事件录像',
  director_scene: '应用场景命令',
  appearance: '控制出现规则',
  snapshot: '捕获视频截图',
  webhook: '发送 Webhook 通知',
  mqtt_publish: '发送 MQTT 通知',
  gb_playback: '控制 GB 点播'
};

const workflowOrigins = {
  manual:'手动', http:'HTTP', mqtt:'MQTT', interval:'固定周期', calendar:'日历时段',
  calendar_interval:'日历内周期', alert:'网关告警'
};

const workflowScheduleResults = {
  completed:'已执行', failed:'执行失败', cooldown:'冷却中', skipped:'已跳过',
  expired:'漏跑已过补偿窗口', checkpoint_error:'检查点不可写，已跳过'
};

const workflowAlertReasons = {
  input_retry:'输入重连', input_stalled:'输入停帧', keyframe_wait:'等待关键帧', packet_loss:'丢包', queue_overflow:'队列溢出',
  registration_retry:'目标注册重试', first_frame_wait:'目标等待首帧', output_stalled:'目标停帧', quality_low:'画质连续低分'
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
  const exactJSON = path === "/api/workflow/graphs" && (method === "GET" || ['debug', 'simulate', 'import_yaml', 'save'].includes(payload?.operation));
  const result = await (exactJSON ? response.text().then(parseWorkflowJSON) : response.json()).catch(error => {
    if (response.ok) throw error;
    return {};
  });
  if (!response.ok) {
    const error = new Error(result.error || (result.execution ? '执行失败，请查看记录中的步骤结果。' : '工作流请求失败。'));
    error.status = response.status;
    error.reason = response.headers.get('X-Workflow-Reason');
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

function workflowSetChangeList(plan) {
  const changes = element('dl', 'workflow-set-changes');
  for (const [key, label] of [['added','新增'],['updated','变更'],['removed','移除'],['unchanged','未变']]) {
    const group = element('div');
    const ids = plan[key];
    group.dataset.change = key;
    group.append(element('dt', '', label + ' · ' + ids.length), element('dd', '', ids.join('、') || '无'));
    changes.append(group);
  }
  return changes;
}

async function confirmWorkflowRestore(path, signal, revision, archived, dirty, title, accept) {
  const command = {revision, restore_revision:archived};
  const plan = await workflowRequest('POST', {operation:'restore_preview', ...command}, signal, path);
  if (signal.aborted) return;
  const details = element('div', 'workflow-restore-plan');
  details.append(workflowSetChangeList(plan));
  const effects = element('dl', 'workflow-restore-effects');
  for (const [key, label] of [['activated','新增启用'], ['paused','恢复后暂停'], ['script_changed','引用脚本有变更']]) {
    const ids = plan[key];
    const group = element('div');
    group.dataset.effect = key;
    group.append(element('dt', '', label), element('dd', '', ids.join('、') || '无'));
    effects.append(group);
  }
  details.append(effects);
  if (plan.action_changed?.length) details.append(element('p','description','复用的动作将变更 · ' + plan.action_changed.join('、')));
  const warning = dirty ? '确认会清除当前未保存的草稿。' : '';
  const description = '将当前版本 ' + plan.revision + ' 的整组工作流恢复到版本 ' + plan.restore_revision + '。' + warning;
  const confirmed = await actionDialog({title, description, details, accept, destructive:true});
  if (confirmed && !signal.aborted) return command;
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
    for (const [name] of variableScopeOptions()) namespace.add(new Option(variableScopeLabel(name), name));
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
  const statusSummary = element('p','description');
  const deliverySummary = element('p','description');
  deliverySummary.dataset.workflowDelivery = '';
  deliverySummary.setAttribute('role','status');
  deliverySummary.hidden = true;
  const schedules = element('div','workflow-schedule-list');
  const scheduleSearch = element('input');
  scheduleSearch.type = 'search';
  scheduleSearch.maxLength = 128;
  scheduleSearch.autocomplete = 'off';
  const scheduleFilter = graphSelect([['','全部'], ['waiting','等待触发'], ['completed','最近已执行'],
    ['cooldown','冷却中'], ['problem','需关注'], ['finished','无后续计划']], '', '筛选调度状态');
  const scheduleControls = element('div','workflow-evidence-filters');
  scheduleControls.append(graphField('搜索自动触发', scheduleSearch), graphField('调度状态', scheduleFilter));
  const scheduleEmpty = element('p','description');
  scheduleEmpty.setAttribute('role','status');
  statusPanel.append(statusSummary,deliverySummary,scheduleControls,schedules,scheduleEmpty);
  const updateSchedules = automationRecords(schedules, schedule => schedule.id, workflowScheduleRow);

  const commands = element('div', 'workflow-commands');
  const history = element('div', 'workflow-history');
  automationScrollRegion(history, '工作流执行记录');
  const historySearch = element('input');
  historySearch.type = 'search';
  historySearch.maxLength = 128;
  historySearch.autocomplete = 'off';
  const historyOrigin = graphSelect([['','全部'], ...Object.entries(workflowOrigins)], '', '筛选执行来源');
  const historyOutcome = graphSelect([['','全部'], ['success','成功'], ['failure','失败']], '', '筛选执行结果');
  const historyScope = workflowHistoryScope(signal, statusPanel);
  const historyControls = element('div','workflow-evidence-filters workflow-history-filters');
  const historySearchField = graphField('搜索工作流或事件 ID',historySearch);
  historyControls.append(historyScope.field,historySearchField,graphField('执行来源',historyOrigin),graphField('执行结果',historyOutcome));
  const noRecords = element('p', 'description');
  noRecords.setAttribute('role','status');
  const updateHistoryRows = automationRecords(history, record => workflowExecutionKey(record.item), ({item, sample}, existing) => {
    const itemBlock = existing || element('div');
    if (!existing) {
      itemBlock.dataset.origin = item.origin || '';
      itemBlock.dataset.outcome = item.success ? 'success' : 'failure';
      itemBlock.dataset.node = item.node_id.toLowerCase();
      itemBlock.dataset.event = (item.record_id || item.event_id || '').toLowerCase();
      const state = item.success ? '成功' : '失败';
      const duration = workflowElapsedUS(item);
      const delay = item.received && '排队 ' + (Date.parse(item.started)-Date.parse(item.received)) + ' ms';
      const details = [item.node_id, workflowOrigins[item.origin], state, delay,
        item.revision && '版本 ' + item.revision, Number.isFinite(duration) && workflowTimeLabel(duration),
        new Date(item.finished).toLocaleString('zh-CN', {hour12: false})];
      const summary = element('p', item.success ? 'workflow-history-item' : 'workflow-history-item danger', details.filter(Boolean).join(' · '));
      if (item.event_id) summary.append(element('small', 'workflow-history-event', '事件 ' + item.event_id));
      if (item.record_id) summary.append(element('small', 'workflow-history-event', workflowArchiveLabel(item)));
      itemBlock.append(summary);
      if (item.trace?.length) itemBlock.append(renderWorkflowTrace(item.trace, signal));
    }
    if (item.record_id) itemBlock.querySelector('.workflow-history-event').textContent = workflowArchiveLabel(item);
    syncReplayControls(itemBlock, sample, signal);
    return itemBlock;
  });
  const actionsPanel = workflowPanel('受控动作', '单独执行变量、录像或场景命令。', commands);
  const historyPanel = workflowPanel('执行记录', '隔离回放使用原始版本和事件时间，仅校验动作参数。', historyControls);
  historyPanel.append(historyScope.status,history,noRecords);
  const graphPanel = workflowPanel('工作流编排');
  if (variablesEnabled) {
    root.append(graphPanel);
    renderWorkflowGraphPanel(graphPanel, signal, refresh, statusPanel, historyPanel, nextWorkflowReference);
  } else root.append(statusPanel, historyPanel);
  root.append(actionsPanel);

  scheduleSearch.oninput = scheduleFilter.onchange = filterSchedules;
  historySearch.oninput = historyOrigin.onchange = historyOutcome.onchange = () => filterHistory(true);
  historyScope.select.onchange = () => drawHistory();
  let evidence = {};
  function drawHistory() {
    const scope = historyScope.select.value;
    historySearchField.firstElementChild.textContent = scope === 'archive' ? '搜索工作流或记录 ID' : '搜索工作流或事件 ID';
    updateHistoryRows(workflowEvidenceRows(evidence,scope));
    filterHistory();
    const mqttDeliveries = new Map((evidence.mqtt_deliveries || []).map(entry => [entry.receipt, entry.outcome]));
    for (const label of history.querySelectorAll('[data-mqtt-receipt]')) {
      const outcome = mqttDeliveries.get(label.dataset.mqttReceipt);
      const states = {queued:'等待本机写出', written:'本机已写出 · 无 PUBACK', failed:'本机发送失败', unknown:'写出结果未知',
        expired:'发送排队已过期', disconnected:'断线已丢弃', canceled:'关停已取消'};
      label.textContent = ' · ' + (states[outcome] || '发送结果已不在保留范围');
    }
  }
  function filterSchedules() {
    const needle = scheduleSearch.value.trim().toLowerCase();
    const status = scheduleFilter.value;
    let visible = 0;
    for (const line of schedules.children) {
      line.hidden = Boolean(status && status !== line.dataset.state || needle && !line.dataset.search.includes(needle));
      visible += Number(!line.hidden);
    }
    scheduleEmpty.textContent = !schedules.childElementCount ? '当前没有已启用的自动触发。' :
      !visible ? '没有符合筛选条件的自动触发。' : '';
    scheduleEmpty.hidden = Boolean(visible);
  }
  function filterHistory(resetScroll = false) {
    const needle = historySearch.value.trim().toLowerCase();
    const origin = historyOrigin.value;
    const outcome = historyOutcome.value;
    let visible = 0;
    for (const line of history.children) {
      const matchesID = !needle || line.dataset.node.includes(needle) || line.dataset.event.includes(needle);
      line.hidden = !matchesID || Boolean(origin && origin !== line.dataset.origin || outcome && outcome !== line.dataset.outcome);
      visible += Number(!line.hidden);
    }
    if (resetScroll) history.scrollTop = 0;
    noRecords.textContent = !history.childElementCount ? '尚无执行记录。' :
      !visible ? '没有符合筛选条件的执行记录。' : '';
    noRecords.hidden = Boolean(visible);
  }

  let request = 0;
  let adapters, connections;
  async function refresh() {
    const epoch = ++request;
    try {
      const data = await workflowRequest('GET', undefined, signal);
      if (epoch !== request || signal.aborted) return;
      if (data.adapter_monitor && !adapters) {
        adapters = workflowAdapterPanel(signal);
        root.firstElementChild.after(adapters);
      }
      if (data.connections_enabled && !connections) {
        connections = workflowConnectionsPanel(signal);
        root.firstElementChild.after(connections);
      }
      const current = data.history || [];
      const durations = current.map(workflowElapsedUS).filter(Number.isFinite).sort((a,b) => a-b);
      const p95 = durations.length ? ' · 全部 P95 耗时 ' + workflowTimeLabel(durations[Math.ceil(durations.length*0.95)-1]) : '';
      statusSummary.textContent = '待处理 ' + (data.pending || 0) + ' · 历史 ' + current.length + ' 条' + p95 + ' · 事件去重 10 分钟 · 载荷上限 16 KiB';
      updateWorkflowDelivery(deliverySummary,data.delivery_receipts);
      updateSchedules(data.schedules || []);
      filterSchedules();
      // Refreshing evidence must not erase a partially typed action.
      for (const node of commands.childElementCount ? [] : data.nodes || []) {
        const card = element('section', 'workflow-card');
        card.append(element('h3', '', workflowActionLabels[node.action] || node.id), element('p', 'description', node.enabled ? '动作标识：' + node.id : '当前版本不可用'));
        if (node.enabled) card.append(workflowCommandForm(node, signal, refresh));
        else card.append(element('p', 'hint', '该动作需要 Standard 版。'));
        commands.append(card);
      }
      evidence = data;
      historyScope.refresh(data);
      drawHistory();
    } catch (error) {
      if (epoch !== request || error.name === 'AbortError') return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      message(error.message || '工作流状态读取失败。', 'error');
    }
  }
  await refresh();
}

function workflowConnectionsPanel(signal) {
  const panel = element('details','panel workflow-connections');
  const summary = element('summary');
  summary.append(element('strong','','外部连接'),element('span','','MQTT、Webhook 与适配器'));
  const kind = graphSelect([['','全部连接'],['mqtt','MQTT'],['webhook','Webhook'],['adapter','外置适配器']], '', '筛选连接类型');
  const state = graphSelect([['','全部状态'],['problem','需关注'],['prior','累计有异常'],['running','就绪或已送达'],
    ['starting','等待中'],['paused','已暂停']], '', '筛选连接状态');
  const feedback = element('span','adapter-feedback');
  feedback.setAttribute('role','status');
  const reload = button('刷新连接',load);
  const controls = element('div','adapter-tools');
  controls.append(feedback,kind,state,reload);
  const note = element('p','connection-note');
  const empty = element('p','description');
  const rows = element('div','adapter-list');
  automationScrollRegion(rows,'外部连接快照');
  rows.addEventListener('toggle',event => {
    const line = event.target;
    if (!line.open) return;
    // Reveal freshly expanded details without displacing the controls or scrolling on refresh.
    requestAnimationFrame(() => {
      if (!line.open || !line.isConnected || line.hidden) return;
      const list = rows.getBoundingClientRect();
      const rect = line.getBoundingClientRect();
      if (rect.bottom > list.bottom) rows.scrollTop += Math.min(rect.bottom-list.bottom,rect.top-list.top);
    });
  },true);
  const update = automationRecords(rows,record => record.type+'-'+record.item.slot,workflowConnectionRow);
  const hint = element('p','description','按本次启动时的配置顺序编号。计数自各进程启动起累计。展开查看原因与处理建议。');
  panel.append(summary,controls,note,rows,empty,hint);
  let request, snapshot;

  function filter() {
    if (!snapshot) return;
    let visible = 0, problems = 0;
    for (const row of rows.children) {
      const {type,condition,prior} = row.dataset;
      const match = state.value === 'prior' ? prior === 'true' : !state.value || state.value === condition;
      row.hidden = !match || Boolean(kind.value && kind.value !== type);
      if (condition === 'problem') problems++;
      if (!row.hidden) visible++;
    }
    const count = rows.childElementCount;
    const status = snapshot.adapter_status;
    const messages = {
      limited:'状态目录一秒内只读取一次。请稍后刷新连接。',
      unavailable:'请检查服务账号对本机状态目录的权限。',
      invalid_aliases:'请核对部署端的别名列表、数量与重复项。'
    };
    note.hidden = !messages[status];
    note.textContent = note.hidden ? '' : '适配器快照暂不可用' + (snapshot.adapter_count ? '（' + snapshot.adapter_count + ' 路）' : '') + '。' + messages[status];
    const time = workflowClockStamp(snapshot.sampled_at_ms);
    feedback.textContent = '显示 ' + visible + ' / ' + count + ' 路 · 共 ' + problems + ' 路需关注';
    feedback.append(element('small','','采样于 ' + time + ' · 手动刷新'));
    rows.hidden = hint.hidden = !visible;
    empty.hidden = Boolean(visible) || (!note.hidden && (!count || kind.value === 'adapter'));
    empty.textContent = count ? '没有符合筛选条件的连接。' : '网关当前未配置外部连接。可在「网络与日志 → 消息与告警」配置 MQTT 和 Webhook。';
  }
  kind.onchange = state.onchange = filter;

  function clear() {
    snapshot = undefined;
    update([]);
    kind.disabled = state.disabled = note.hidden = rows.hidden = empty.hidden = hint.hidden = true;
  }
  function stop() {
    request?.abort();
    request = undefined;
    panel.removeAttribute('aria-busy');
    feedback.textContent = '';
    reload.disabled = false;
    clear();
  }
  async function load() {
    if (request || signal.aborted || document.hidden || !panel.open) return;
    const current = new AbortController();
    request = current;
    const timeout = setTimeout(() => current.abort(),5000);
    reload.disabled = true;
    panel.setAttribute('aria-busy','true');
    feedback.classList.remove('danger');
    feedback.textContent = '正在读取运行状态…';
    try {
      const data = await workflowRequest('GET',undefined,current.signal,'/api/workflow?view=connections');
      if (request !== current || !panel.isConnected) return;
      snapshot = data;
      const entries = [];
      for (const [type,items] of [['mqtt',data.mqtt],['webhook',data.webhooks],['adapter',data.adapters]]) {
        for (const item of items || []) entries.push({type,item});
      }
      update(entries);
      kind.disabled = state.disabled = !entries.length;
      filter();
    } catch (error) {
      if (request !== current) return;
      clear();
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.classList.add('danger');
      feedback.textContent = '快照读取失败，请刷新连接。';
    } finally {
      clearTimeout(timeout);
      if (request === current) {
        request = undefined;
        panel.removeAttribute('aria-busy');
        reload.disabled = false;
      }
    }
  }
  function observe() {
    if (panel.open && !document.hidden) load();
    else stop();
  }
  clear();
  panel.ontoggle = observe;
  document.addEventListener('visibilitychange',() => {
    if (document.hidden && panel.open) {
      panel.open = false;
      stop();
    }
  },{signal});
  signal.addEventListener('abort',stop,{once:true});
  return panel;
}

function mqttConnectionInfo(item) {
  const name = item.slot ? 'MQTT 客户端 ' + item.slot : 'MQTT 主客户端';
  const location = item.slot ? '多个 MQTT 客户端 → 客户端 ' + item.slot : 'MQTT 接入';
  const ready = item.state === 'ready';
  const waiting = ['connecting','connected','subscribing'].includes(item.state);
  const condition = ready ? 'running' : waiting ? 'starting' : 'problem';
  const failures = workflowMQTTFailures[item.last_failure];
  const summary = [['建连成功',item.last_connected_ms ? 1 + item.reconnects : 0],['建连失败',item.connect_failures],
    ['断线',item.disconnects],['重连成功',item.reconnects]];
  const prior = item.connect_failures > 0 || item.subscription_failures > 0 || item.disconnects > 0;
  let guide = item.publish_only ? '仅发布客户端。QoS 0 的本机写出结果见工作流执行记录。' : '订阅状态以最近一次订阅确认为准。请结合工作流执行记录核对业务处理。';
  if (item.state === 'subscription_failed') guide = item.last_failure === 'rejected' ?
    '代理拒绝订阅。请核对账号的主题权限和配置中的主题前缀。' : '未取得有效订阅确认。请检查代理响应、网络延迟和订阅权限。';
  if (item.state === 'backoff' || item.state === 'stopped') guide = '检查代理服务、网络、账号和 TLS 配置。恢复后核对订阅及重连计数。';
  const details = [['连接尝试',item.attempts],['订阅异常',item.publish_only ? null : item.subscription_failures],
    ['最近异常',failures],['恢复耗时',item.last_recovered_ms ? item.recovery_duration_ms + ' ms' : null]];
  const times = [['下次重试',item.next_retry_ms],['最近尝试',item.last_attempt_ms],['最近建连',item.last_connected_ms],
    ['最近断线',item.last_disconnect_ms],['最近异常',item.last_failure_ms],['最近恢复',item.last_recovered_ms]];
  return {name,location,condition,prior,summary,guide,details,times,state:workflowMQTTState(item),
    subtitle:item.publish_only ? '仅发布' : '已配置订阅'};
}

function webhookConnectionInfo(item) {
  const name = item.slot ? 'Webhook 附加接收方 ' + item.slot : 'Webhook 主接收方';
  const location = item.slot ? 'Webhook 告警 → 附加接收方 ' + item.slot : 'Webhook 告警';
  const states = {paused:'已暂停',unavailable:'不可用',full:'队列已满',backlog:'待补发',idle:'暂无投递',sent:'最近送达',failed:'最近失败'};
  const condition = item.state === 'sent' ? 'running' : item.state === 'idle' ? 'starting' : 'problem';
  const prior = [item.failed,item.retried,item.dropped,item.expired,item.spool_errors].some(value => Number(value)>0);
  const summary = [['送达',item.sent],['失败',item.failed],['重试',item.retried],['丢弃',item.dropped]];
  const failure = item.last_failure;
  const cause = {transport:'传输失败',request:'请求失败',encode:'编码失败',http_status:'接收方拒绝',unknown:'未知结果'};
  let guide = '按实际投递结果统计。可在运行状态查看最近投递的回执。';
  if (item.state === 'full') guide = '发送队列已满。请核对接收方吞吐和响应耗时，再评估队列容量。';
  if (item.state === 'backlog') guide = '检查接收方是否恢复，核对补发目录剩余空间、权限和过期计数。';
  if (item.state === 'unavailable') guide = '接收方未运行。请检查启动配置与服务日志。';
  if (item.state === 'failed') {
    const status = failure?.http_status;
    if (status === 401 || status === 403) guide = '接收方拒绝授权。请核对签名密钥、接收策略与两端时钟。';
    else if (status === 429 || status >= 500) guide = '请核对接收方限流与可用性。对照重试、丢弃和待补发计数检查积压。';
    else if (status) guide = '请核对接收路径、请求结构与响应状态。';
    else guide = '检查网络、TLS 信任链、响应超时和服务日志。';
  }
  const details = [['排队 / 上限',item.pending+' / '+item.capacity],['最近响应',item.latest?.http_status ? 'HTTP '+item.latest.http_status : null],
    ['最近请求次数',item.latest?.attempts],['最近耗时',item.latest ? item.latest.elapsed_ms+' ms' : null],
    ['近期失败',failure?.http_status ? 'HTTP '+failure.http_status : cause[failure?.outcome]],
    ['待补发',item.spooling ? item.backlog || 0 : '未启用'],['已补发',item.replayed],['过期',item.expired],['存储错误',item.spool_errors]];
  const times = [['最近投递',item.latest?.finished_ms],['近期失败',failure?.finished_ms]];
  return {name,location,condition,prior,summary,guide,details,times,state:states[item.state],
    subtitle:item.workflow_events ? '告警与工作流' : '网关告警'};
}

function workflowConnectionRow({type,item},existing) {
  let line;
  if (type === 'adapter') {
    const guide = '对应部署别名列表的第 ' + item.slot + ' 项。';
    const actions = {degraded:'检查最近错误阶段与重试时间，核对上下游连接和确认记录。',
      stopped:'检查适配器服务的停机记录。',failed:'检查适配器退出原因与部署参数。'};
    line = workflowAdapterRow({...item,alias:'适配器 ' + item.slot},existing,guide+(actions[item.health] || ''));
    line.dataset.condition = ['running','starting'].includes(item.health) ? item.health : 'problem';
    line.dataset.prior = Boolean(item.last_error_ms) || ['failed','rejected','negative_acks','unconfirmed','disconnects','retries','overloaded','write_errors']
      .some(key => Number(item.counts?.[key])>0);
  } else {
    const info = type === 'mqtt' ? mqttConnectionInfo(item) : webhookConnectionInfo(item);
    const paused = item.state === 'paused';
    line = existing || element('details','adapter-line');
    if (!existing) line.append(element('summary'),element('div','adapter-evidence'));
    line.dataset.health = line.dataset.condition = paused ? 'paused' : info.condition;
    line.dataset.prior = info.prior;
    const identity = element('span','adapter-identity');
    identity.append(element('strong','',info.name),element('small','',info.subtitle));
    const metrics = paused ? element('span','adapter-muted','本次启动未启用') : workflowConnectionMetrics(info.summary);
    line.firstElementChild.replaceChildren(identity,element('span','adapter-health',info.state),metrics);
    function expand() {
      const evidence = line.lastElementChild;
      evidence.replaceChildren();
      if (!line.open) return;
      const next = paused ? '如需启用，请调整暂停开关并重启。' : info.guide;
      evidence.append(element('p','connection-guide',next));
      if (!paused) {
        evidence.append(workflowConnectionStats(info.details));
        const times = element('div','adapter-times');
        for (const [label,value] of info.times) {
          if (value) times.append(element('span','',label+' '+workflowClockStamp(value)));
        }
        if (times.childElementCount) evidence.append(times);
      }
      evidence.append(element('small','','配置位置 · 网络与日志 → 消息与告警 → '+info.location+'。更改后需重启。'));
    }
    line.ontoggle = expand;
    expand();
  }
  line.dataset.type = type;
  line.dataset.slot = item.slot;
  return line;
}

function workflowAdapterPanel(signal) {
  const panel = element('details','panel workflow-adapters');
  const summary = element('summary');
  summary.append(element('strong','','外置适配器'),element('span','','本机快照 · 只读'));
  const search = element('input');
  search.type = 'search';
  search.maxLength = 48;
  search.placeholder = '搜索别名或协议';
  search.setAttribute('aria-label',search.placeholder);
  const health = graphSelect([['','全部状态'],['problem','需关注'],['running','运行中'],['starting','启动中'],
    ['degraded','异常'],['stopped','已停止'],['failed','错误退出'],['stale','已过期'],['unavailable','不可用']], '', '筛选适配器状态');
  const reload = button('刷新状态',refresh);
  const controls = element('div','adapter-tools');
  const feedback = element('span','adapter-feedback');
  feedback.setAttribute('role','status');
  controls.append(feedback,search,health,reload);
  const rows = element('div','adapter-list');
  automationScrollRegion(rows,'适配器快照');
  const updateRows = automationRecords(rows, item => item.alias, workflowAdapterRow);
  const empty = element('p','description','没有匹配的适配器。');
  empty.hidden = true;
  const hint = element('p','description','仅编辑账号可见。每 15 秒刷新，计数自各进程启动起累计。对端确认表示已受理，— 表示未上报。');
  panel.append(summary,controls,rows,empty,hint);

  function filter() {
    const needle = search.value.trim().toLowerCase();
    let visible = 0;
    for (const line of rows.children) {
      const match = health.value === 'problem' ? !['starting','running'].includes(line.dataset.health) :
        !health.value || line.dataset.health === health.value;
      line.hidden = !match || !line.dataset.search.includes(needle);
      if (!line.hidden) visible++;
    }
    empty.hidden = !rows.childElementCount || visible > 0;
  }
  search.oninput = health.onchange = filter;

  let timer, request;
  function stop() {
    clearTimeout(timer);
    request?.abort();
    request = undefined;
    updateRows([]);
    empty.hidden = true;
    feedback.textContent = '';
  }
  async function refresh() {
    if (signal.aborted || request || !panel.open || document.hidden) return;
    clearTimeout(timer);
    const current = new AbortController();
    request = current;
    reload.disabled = true;
    if (!rows.childElementCount) feedback.textContent = '正在读取本机快照…';
    const timeout = setTimeout(() => current.abort(), 5000);
    let delay = 15000;
    try {
      const data = await workflowRequest('GET', undefined, current.signal, '/api/workflow/adapters');
      if (request !== current) return;
      updateRows(data.adapters);
      filter();
      const problems = data.adapters.filter(item => !['running','starting'].includes(item.health)).length;
      feedback.classList.remove('danger');
      feedback.textContent = data.adapters.length + ' 路 · ' + problems + ' 路需关注 · ' + workflowClockStamp(data.sampled_at_ms).slice(11);
    } catch (error) {
      if (request !== current) return;
      updateRows([]);
      empty.hidden = true;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      if (error.status === 429) delay = 1500;
      feedback.classList.add('danger');
      feedback.textContent = error.status ? error.message : '本机快照读取失败，请重试。';
    } finally {
      clearTimeout(timeout);
      if (request === current) {
        request = undefined;
        reload.disabled = false;
        timer = setTimeout(refresh,delay);
      }
    }
  }
  function observe() {
    if (panel.open && !document.hidden) refresh();
    else stop();
  }
  panel.ontoggle = observe;
  document.addEventListener('visibilitychange',observe,{signal});
  signal.addEventListener('abort',stop,{once:true});
  return panel;
}

function workflowConnectionMetrics(values) {
  const metrics = element('span','adapter-metrics');
  for (const [label,value] of values) {
    const metric = element('span');
    metric.append(element('small','',label),element('strong','',value));
    metric.title = label + ' ' + value;
    metrics.append(metric);
  }
  return metrics;
}

function workflowConnectionStats(values) {
  const stats = element('dl','adapter-stats');
  for (const [label,value] of values) {
    if (value == null) continue;
    const cell = element('div',String(value).length > 12 ? 'wide' : '');
    cell.append(element('dt','',label),element('dd','',value));
    stats.append(cell);
  }
  return stats;
}

function workflowAdapterRow(item, existing, guide) {
  const names = {relay:'消息桥接',notify:'通知发布',collect:'工业采集',detect:'模型推理'};
  const states = {running:'运行中',starting:'启动中',degraded:'异常',stopped:'已停止',failed:'错误退出',stale:'已过期',unavailable:'不可用'};
  const direction = {input:'入站',output:'出站',asset:'素材',gateway:'网关',inference:'推理'};
  const phases = {connecting:'连接中',ready:'就绪',idle:'空闲',busy:'处理中',backoff:'等待重试'};
  const stages = {connect:'连接',receive:'接收',sample:'采样',model:'推理',gateway:'网关',asset:'素材',publish:'发布',ack:'确认',validate:'校验'};
  const line = existing || element('details','adapter-line');
  line.dataset.health = item.health;
  line.dataset.search = [item.alias,item.protocol,names[item.adapter]].join(' ').toLowerCase();
  if (!existing) line.append(element('summary'),element('div','adapter-evidence'));
  const summary = line.firstElementChild;
  const evidence = line.lastElementChild;
  const title = element('span','adapter-identity');
  title.append(element('strong','',item.alias));
  summary.replaceChildren(title,element('span','adapter-health',states[item.health]));
  if (item.counts) {
    const subtitle = [names[item.adapter],item.protocol.toUpperCase(),direction[item.direction],phases[item.state],stages[item.stage]];
    title.append(element('small','',subtitle.filter(Boolean).join(' · ')));
    const primary = item.direction === 'output' ? ['confirmed','对端确认'] : item.direction === 'input' ? ['ack_sent','已发确认'] : ['received','已接收'];
    const retry = item.direction === 'input' ? ['retries','重试'] : ['reconnects','重连'];
    const values = [primary,retry,['disconnects','异常断开'],['unconfirmed','未确认']].map(([key,label]) => {
      const unsupported = key === 'disconnects' || key === 'reconnects' && !item.counts.connections;
      return [label,item.counts[key] ?? (unsupported ? '—' : '0')];
    });
    summary.append(workflowConnectionMetrics(values));
  } else {
    summary.append(element('span','adapter-muted',item.health === 'stale' ? '检查心跳和时钟' : '检查别名、权限和格式'));
  }
  function expand() {
    evidence.replaceChildren();
    if (!line.open) return;
    if (guide) evidence.append(element('p','connection-guide',guide));
    if (!item.counts) {
      evidence.append(element('p','description',item.health === 'stale' ?
        '心跳超过 45 秒或时间戳超前超过 5 秒，请核对进程状态和系统时钟。' :
        '请核对进程状态别名、文件权限和快照格式。'));
      return;
    }
    const counters = {connections:'连接成功',reconnects:'重连成功',idle_closes:'空闲关闭',received:'收到',retries:'入站重试',unconfirmed:'未确认',
      accepted:'网关受理',pending:'等待执行',duplicate:'重复',applied:'已应用',ack_sent:'已发消费确认',reject_sent:'已发拒收',
      confirmed:'对端确认',negative_acks:'明确拒绝',overloaded:'过载',rejected:'已拒绝',failed:'失败',canceled:'已取消',write_errors:'快照写入失败'};
    evidence.append(workflowConnectionStats([
      ['在途 / 峰值',item.inflight + ' / ' + item.peak],['最近操作耗时',item.last_duration_ms + ' ms'],
      ['最近结果',counters[item.last_result] || (item.last_result === 'idle' ? '空闲' : '暂无')],
      ['异常断开',item.counts.disconnects ?? '未上报'],
      ...Object.entries(counters).map(([key,label]) => [label,item.counts[key]])
    ]));
    if (item.last_error) evidence.append(element('p','','最近错误 · ' + [stages[item.last_error_stage],item.last_error].filter(Boolean).join(' / ')));
    const times = element('div','adapter-times');
    for (const [key,label] of [['updated_ms','快照'],['started_ms','启动'],['last_success_ms','最近成功'],['last_error_ms','最近错误'],['retry_at_ms','预计重试']]) {
      if (item[key]) times.append(element('span','',label + ' ' + (workflowClockStamp(item[key]) || '时间异常')));
    }
    evidence.append(times);
  }
  line.ontoggle = expand;
  expand();
  return line;
}

function updateWorkflowDelivery(summary, receipts) {
  summary.hidden = !receipts || receipts.state === 'memory';
  if (summary.hidden) return;
  const labels = {
    ready:'已启用', draining:'已关闭，原回执到期后清理',
    unavailable:'无法读取，图入站已暂停，请核对文件权限、完整性和实例锁',
    write_failed:'写入失败，请核对执行结果和配置目录可用空间'
  };
  const full = receipts.retained >= receipts.limit;
  const details = ['跨重启入站回执',labels[receipts.state] || '状态未知'];
  if (receipts.state !== 'unavailable') details.push('全局 ' + receipts.retained + ' / ' + receipts.limit + ' 条');
  if (receipts.uncertain) details.push(receipts.uncertain + ' 条结果待人工核对');
  if (full) details.push('已满，请等回执到期后再提交新事件');
  summary.classList.toggle('danger', Boolean(receipts.uncertain || full || receipts.write_failed || receipts.state === 'unavailable'));
  summary.textContent = details.join(' · ');
}

function workflowScheduleRow(schedule, existing) {
  const group = ['completed','cooldown'].includes(schedule.result) ? schedule.result : schedule.result ? 'problem' : 'waiting';
  const blocked = schedule.checkpoint === 'unavailable';
  const finished = ['calendar','calendar_interval'].includes(schedule.kind) && !schedule.next;
  const kind = workflowOrigins[schedule.kind] || schedule.kind;
  const line = existing || element('details','workflow-schedule-status');
  line.dataset.state = blocked || group === 'problem' ? 'problem' : finished ? 'finished' : group;
  line.dataset.search = [schedule.id,kind,schedule.time_zone].join(' ').toLowerCase();
  if (!existing) line.append(element('summary'),element('div','workflow-schedule-statistics'));
  const heading = element('span','workflow-schedule-heading');
  heading.append(element('strong','',schedule.id),element('span','',kind));
  const result = workflowScheduleResults[schedule.result] || (finished ? '已结束' : '等待触发');
  const latest = element('span','workflow-schedule-result',blocked ? '检查点不可写' : result);
  const next = schedule.next ? (schedule.kind === 'alert' ? '下次检查 ' : '下次执行 ') + workflowClockStamp(schedule.next) :
    finished ? '无后续计划' : '等待调度检查';
  const summary = line.firstElementChild;
  const columns = [heading,latest,element('span','workflow-schedule-next',next)];
  if (schedule.quality) columns.push(workflowQualityEvidence(schedule.quality, summary.querySelector('.workflow-quality-status')));
  summary.replaceChildren(...columns);
  const statistics = line.lastElementChild;
  statistics.replaceChildren();
  if (schedule.time_zone) statistics.append(element('span','','规则时区 ' + schedule.time_zone));
  if (schedule.last_scheduled) statistics.append(element('span','','最近计划 ' + workflowClockStamp(schedule.last_scheduled)));
  if (schedule.last) statistics.append(element('span','','最近结果 ' + workflowClockStamp(schedule.last)));
  statistics.append(element('span','','跳过 ' + schedule.skipped + ' 次'));
  if (schedule.checkpoint === 'ready') statistics.append(element('span','','补偿尝试 ' + (schedule.catch_ups || 0) + ' 次'));
  if (blocked) statistics.append(element('span','','检查配置目录权限和空间，写入恢复前跳过触发。'));
  return line;
}

function workflowQualityEvidence(q, existing) {
  const states = {waiting:'等待有效样本', held:'样本中断，保留告警', clear:'分数正常', raised:'连续低分'};
  const meter = existing || element('span','workflow-quality-status');
  meter.dataset.state = q.state;
  meter.replaceChildren(element('strong','',states[q.state]),element('span','',q.source + ' / ' + q.filter));
  if (q.score !== undefined) {
    meter.append(element('span','','' + q.score + ' 分 · 阈值 ' + q.threshold + ' 分'),
      element('span','','采样 ' + new Date(q.sampled_at).toLocaleTimeString('zh-CN',{hour12:false})));
  }
  return meter;
}

function workflowExecutionKey(item) {
  return item.record_id || JSON.stringify([item.node_id, item.event_id, item.started]);
}

function workflowElapsedUS(item) {
  if (Number.isFinite(item.elapsed_us)) return item.elapsed_us;
  const ms = Date.parse(item.finished) - Date.parse(item.started);
  return ms >= 0 ? ms * 1000 : undefined;
}

function workflowTimeLabel(us) {
  return us < 1000 ? us + ' µs' : (us/1000) + ' ms';
}

const workflowMQTTFailures = {connect:'连接失败',subscribe:'订阅失败',timeout:'确认超时',rejected:'订阅被拒绝'};

function workflowMQTTState(client) {
  const states = {
    connecting:client.disconnects ? '正在重连' : '正在连接', connected:'已连接',
    backoff:'等待重试', subscribing:'等待订阅确认', subscription_failed:'订阅异常',
    ready:client.publish_only ? '已连接 · 仅发布' : '已订阅', paused:'已暂停', stopped:'已停止'
  };
  return states[client.state] || '状态未知';
}

function workflowMQTTStatus(client) {
  const {state, slot} = client;
  const row = element('details','workflow-schedule-status workflow-mqtt-status');
  row.dataset.slot = slot;
  row.dataset.state = state === 'ready' ? 'completed' : ['backoff','subscription_failed'].includes(state) ? 'problem' : 'waiting';
  const title = element('summary');
  const heading = element('span','workflow-schedule-heading');
  heading.append(element('strong','',slot ? 'MQTT 客户端 ' + slot : 'MQTT 主客户端'));
  title.append(heading,element('span','workflow-schedule-result',workflowMQTTState(client)));
  const stats = element('div','workflow-schedule-statistics');
  row.append(title,stats);
  if (state === 'paused') {
    stats.append(element('span','','本次启动已暂停。可在网络配置中启用并重启。'));
    return row;
  }
  const retry = client.next_retry_ms;
  if (retry) title.append(element('span','workflow-schedule-next','计划重试 ' + workflowClockStamp(retry)));
  if (state === 'subscription_failed') title.append(element('span','workflow-schedule-next',workflowMQTTFailures[client.last_failure]));
  stats.append(element('span','','连接尝试 ' + client.attempts),element('span','','连接失败 ' + client.connect_failures),
    element('span','','断线 ' + client.disconnects),element('span','','重连成功 ' + client.reconnects));
  if (!client.publish_only) stats.append(element('span','','订阅异常 ' + client.subscription_failures));
  if (client.last_recovered_ms) stats.append(element('span','','恢复耗时 ' + client.recovery_duration_ms + ' ms'));
  const times = element('dl','workflow-mqtt-times');
  const entries = [['恢复',client.last_recovered_ms],['连接',client.last_connected_ms],
    [workflowMQTTFailures[client.last_failure],client.last_failure_ms],['尝试',client.last_attempt_ms],['断线',client.last_disconnect_ms]];
  for (const [label, stamp] of entries.filter(([,ms]) => ms).sort((a,b) => b[1]-a[1])) {
    const valueISO = new Date(stamp).toISOString();
    const when = element('time','',valueISO.slice(0,23).replace('T',' '));
    when.dateTime = valueISO;
    const value = element('dd');
    value.append(when);
    times.append(element('dt','',label),value);
  }
  if (times.childElementCount) row.append(element('small','','最近事件 · UTC'),times);
  return row;
}

function workflowEvidencePanel(root, signal, load, close, refreshOpen) {
  let owner;
  function collapse() {
    owner?.removeEventListener('toggle', closeWithOwner);
    owner = undefined;
    root.open = false;
    close();
  }
  function closeWithOwner() {
    if (!owner.open) collapse();
  }
  root.ontoggle = () => {
    if (!root.open || root.hidden || signal.aborted) return collapse();
    owner = root.parentElement?.closest('details');
    owner?.addEventListener('toggle',closeWithOwner);
    load();
  };
  signal.addEventListener('abort',collapse,{once:true});
  return {root,refresh(scope) {
    root.hidden = scope !== 'live';
    if (root.hidden) collapse();
    else if (refreshOpen && root.open) load();
  }};
}

function workflowMetricsPanel(signal, graphID) {
  const root = element('details','workflow-metrics');
  const summary = element('summary','','分入口运行统计');
  const graph = graphSelect([], '', '统计对象');
  const revision = graphSelect([], '', '统计版本');
  const controls = element('div','workflow-metrics-controls');
  const feedback = element('p','description');
  feedback.setAttribute('role','status');
  const drops = element('p','description workflow-mqtt-drops');
  drops.hidden = true;
  const connections = element('div','workflow-mqtt-connections');
  connections.hidden = true;
  const rows = element('div','workflow-metrics-rows');
  const reload = button('刷新统计',load,'quiet');
  controls.append(graphField('统计对象',graph),graphField('集合版本',revision),reload);
  root.append(summary,controls,feedback,connections,drops,rows);
  let groups = [], request;

  function showRows() {
    const selected = groups.filter(g => g.node_id === graph.value && g.revision === revision.value);
    rows.replaceChildren(...selected.map(workflowMetricRow));
    if (selected.some(g => g.enqueued)) {
      rows.append(element('p','description','消息入队表示网关接受发送任务。实际结果见 Webhook 投递或 MQTT 本机写出记录。'));
    }
  }
  function showVersions() {
    const selected = revision.value;
    const versions = new Set(groups.filter(g => g.node_id === graph.value).map(g => g.revision));
    revision.replaceChildren(...Array.from(versions,id => new Option(id === '0' ? '独立动作' : '版本 ' + id, id)));
    if (versions.has(selected)) revision.value = selected;
    showRows();
  }
  graph.onchange = () => { revision.value = ''; showVersions(); };
  revision.onchange = showRows;

  function cancel() {
    request?.abort();
    request = undefined;
    reload.disabled = false;
    root.removeAttribute('aria-busy');
  }
  async function load() {
    cancel();
    if (!root.open || root.hidden || signal.aborted) return;
    const current = new AbortController();
    request = current;
    root.setAttribute('aria-busy','true');
    reload.disabled = true;
    drops.hidden = true;
    connections.hidden = true;
    feedback.textContent = '正在读取本次运行记录…';
    try {
      const data = await workflowRequest('GET',undefined,current.signal,'/api/workflow?view=metrics');
      if (current.signal.aborted || !root.isConnected) return;
      groups = data.groups.filter(g => !graphID || g.node_id === 'graph.' + graphID);
      const selected = graph.value;
      const ids = new Set(groups.map(g => g.node_id));
      graph.replaceChildren(...Array.from(ids,id => new Option(workflowActionLabels[id] || id,id)));
      if (ids.has(selected)) graph.value = selected;
      graph.disabled = Boolean(graphID) || !ids.size;
      revision.disabled = !ids.size;
      feedback.textContent = ids.size ? '本次运行 · 执行和未运行各取全局最近 ' + data.limit + ' 条。执行耗时含重试，排队单列。' : '本次运行尚无匹配的执行或受限记录。';
      const budget = data.dedup;
      if (!graphID && budget && (budget.scoped || budget.retained === budget.limit)) {
        feedback.textContent += ' 去重窗口 ' + budget.window_ms / 60000 + ' 分钟 · 共享 ' + budget.retained + ' / ' + budget.limit +
          ' 条，其中 MQTT 直写 ' + budget.scoped + ' / ' + budget.scoped_limit + ' 条。';
      }
      if (!graphID && data.mqtt_clients?.length) {
        const opened = new Set(Array.from(connections.querySelectorAll('details[open]'),row => row.dataset.slot));
        const clients = data.mqtt_clients.map(workflowMQTTStatus);
        for (const row of clients) row.open = opened.has(row.dataset.slot);
        connections.replaceChildren(...clients);
        connections.hidden = false;
      }
      if (!graphID && data.mqtt_drops) {
        const reasons = {rate_limited:'限速',retained_or_dup:'保留或 DUP',oversized:'超长',queue_full:'队列满',malformed:'格式错误'};
        const counts = Object.entries(reasons).filter(([key]) => data.mqtt_drops[key]);
        drops.textContent = 'MQTT 入站丢弃 · 启动以来累计 · ' + counts.map(([key,name]) => name + ' ' + data.mqtt_drops[key]).join('、');
        drops.hidden = !counts.length;
      }
      showVersions();
    } catch (error) {
      if (current.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.textContent = '读取失败，请刷新统计。';
      groups = [];
      graph.replaceChildren();
      showVersions();
    } finally {
      if (request === current) cancel();
    }
  }
  return workflowEvidencePanel(root,signal,load,cancel,true);
}

const workflowReasons = {script:'脚本',hysteresis:'滞回',missing_value:'缺少取值',action:'动作',deadline:'超时',canceled:'取消',
  duplicate:'重复',concurrency:'并发已满',capacity:'容量已满',cooldown:'冷却',superseded:'防抖替换'};

function workflowMetricRow(group) {
  const line = element('section','workflow-metric-row');
  const heading = element('div','workflow-metric-heading');
  const name = workflowOrigins[group.origin] || group.origin || '其他';
  heading.append(element('strong','', name),element('span','','执行 ' + group.runs),
    element('span',group.failed ? 'danger' : '', '失败 ' + group.failed),element('span','','重试 ' + group.retries));
  if (group.enqueued) heading.append(element('span','','消息入队 ' + group.enqueued));
  line.append(heading);
  if (group.timing) {
    const times = element('dl');
    for (const [label,key] of [['P50','p50_us'],['P95','p95_us'],['P99','p99_us'],['最长','max_us'],['排队 P95','queue_p95_us']]) {
      const item = element('div');
      item.append(element('dt','',label),element('dd','',workflowTimeLabel(group.timing[key])));
      times.append(item);
    }
    line.append(times);
  }
  for (const [title, counts] of [['失败原因',group.failures],['未运行',group.not_run]]) {
    if (!counts) continue;
    const labels = Object.entries(counts).map(([reason,n]) => (workflowReasons[reason] || '其他') + ' ' + n);
    line.append(element('p', counts === group.failures ? 'danger' : '', title + ' · ' + labels.join('、')));
  }
  return line;
}

const workflowAuditRoles = {
  editor:'编辑员', read_only:'只读', observer:'观察员', viewer:'观看员', integration:'集成账号',
  unknown:'未知绑定', unbound:'未绑定账号'
};
const workflowAuditActions = {
  trigger:'触发工作流', action:'独立动作', graph:'工作流命令', debug:'调试', simulate:'模拟', replay:'隔离回放',
  schedule_preview:'预演调度', save:'保存工作流', delete:'删除工作流', restore:'恢复版本', pause:'暂停工作流',
  resume:'恢复运行', restore_preview:'预览恢复', import_yaml:'导入 YAML', export_yaml:'导出 YAML',
  set_preview:'预检工作流集合', set_apply:'替换工作流集合',
  variable_write:'写入变量', recording_trigger:'触发事件录像'
};
const workflowAuditDecisions = {
  ok:'处理完成', accepted:'已受理', denied:'未授权', busy:'繁忙', conflict:'冲突', interrupted:'中断',
  unavailable:'服务不可用', rejected:'请求未通过', valid:'校验通过', invalid:'校验失败', duplicate:'重复',
  cooldown:'冷却中', paused:'已暂停', revision:'版本变更', receipt_unavailable:'回执未确认'
};
const workflowAuditStates = {succeeded:'执行成功', failed:'执行失败', pending:'等待防抖', not_run:'未运行'};

function workflowAuditActor(item) {
  return item.account ? '集成 · ' + item.account : workflowAuditRoles[item.role] || '未知身份';
}

function workflowAuditResult(item) {
  if (item.state) return item.state;
  if (item.decision === 'valid' || item.decision === 'invalid') return 'check';
  if (item.decision === 'ok' || item.decision === 'accepted') return 'response';
  return 'refused';
}

function workflowAuditRow(item) {
  const line = element('section','workflow-audit-row');
  const heading = element('div','workflow-metric-heading');
  const decision = workflowAuditDecisions[item.decision] || '未知决定';
  const failure = item.state === 'failed' || item.decision === 'invalid' || workflowAuditResult(item) === 'refused';
  const result = item.state ? workflowAuditStates[item.state] : decision;
  const outcome = item.reason ? result + ' · ' + (workflowReasons[item.reason] || '其他') : result;
  const complete = item.state === 'succeeded' || !item.state && ['ok','valid'].includes(item.decision);
  const indicator = element('span',failure ? 'danger' : '',outcome);
  indicator.classList.toggle('complete',complete);
  heading.append(element('strong','',workflowAuditActor(item)),indicator);
  const action = item.action === 'hysteresis' ? '阈值滞回' : workflowActionLabels[item.action];
  const standalone = item.operation === 'trigger' && !item.revision && action;
  const details = [workflowOrigins[item.origin], standalone || workflowAuditActions[item.operation] || '操作'];
  if (item.graph_slot) details.push('图 ' + item.graph_slot);
  if (item.revision) details.push('版本 ' + item.revision);
  if (item.scripts) details.push('脚本 ' + item.scripts + ' 步');
  if (action && !standalone) details.push(item.revision ? '最后动作 ' + action : action);
  if (item.queued) details.push('消息入队 ' + item.queued);
  const when = element('time','',variableDateLabel(item.at));
  when.dateTime = item.at;
  const meta = element('small');
  meta.append(when,' · #'+item.sequence);
  if (item.http_status) meta.append(' · HTTP '+item.http_status);
  if (item.state && ['accepted','receipt_unavailable'].includes(item.decision)) meta.append(' · '+decision);
  const context = element('p');
  context.append(...details.map(value => element('span','',value)));
  line.append(heading,context,meta);
  return line;
}

function workflowAuditPanel(signal, graphID) {
  const root = element('details','workflow-audit');
  const summary = element('summary','','账号与操作审计');
  const actor = graphSelect([], '', '筛选审计身份');
  const result = graphSelect([['','全部结果'],...Object.entries(workflowAuditStates),
    ['refused','拒绝或中断'],['check','隔离校验'],['response','仅有处理结果']], '', '筛选审计结果');
  const controls = element('div','workflow-metrics-controls');
  const feedback = element('p','description');
  feedback.setAttribute('role','status');
  const rows = element('div','workflow-audit-list');
  automationScrollRegion(rows,'操作审计记录');
  const reload = button('刷新审计',load,'quiet');
  const pageSize = 16;
  const more = button('显示更多',() => draw(true),'quiet');
  const endpoint = '/api/workflow?view=audit' + (graphID ? '&graph='+encodeURIComponent(graphID) : '');
  let snapshot, request;
  controls.append(graphField('操作身份',actor),graphField('处理结果',result),reload);
  root.append(summary,controls,feedback,rows,more);

  function draw(append = false) {
    if (!snapshot) return;
    const filtered = snapshot.records.filter(item => (!actor.value || actor.value === workflowAuditActor(item)) &&
      (!result.value || result.value === workflowAuditResult(item)));
    if (!append) {
      rows.replaceChildren();
      rows.scrollTop = 0;
    }
    const first = rows.childElementCount;
    rows.append(...filtered.slice(first,first+pageSize).map(workflowAuditRow));
    more.hidden = rows.childElementCount >= filtered.length;
    rows.hidden = !filtered.length;
    if (append) {
      rows.focus({preventScroll:true});
      rows.scrollTop = rows.children[first].offsetTop;
    }
    const count = filtered.length ? '显示 ' + rows.childElementCount + ' / ' + filtered.length + ' 条' : '没有匹配记录';
    const windowLabel = graphID ? '本图调度记录' : '内存保留 ' + snapshot.ttl_seconds/3600 + ' 小时，最多 ' + snapshot.limit + ' 条';
    const evicted = snapshot.overwritten + snapshot.expired;
    feedback.replaceChildren(element('span','',windowLabel),element('span','',count));
    if (evicted) feedback.append(element('span','','全局已淘汰 ' + evicted + ' 条'));
  }
  actor.onchange = result.onchange = () => draw();

  function clear() {
    snapshot = undefined;
    rows.replaceChildren();
    actor.replaceChildren();
    actor.disabled = result.disabled = rows.hidden = more.hidden = true;
  }
  function close() {
    request?.abort();
    request = undefined;
    reload.disabled = false;
    root.removeAttribute('aria-busy');
    feedback.textContent = result.value = '';
    clear();
  }
  async function load() {
    if (request || signal.aborted || !root.open || root.hidden) return;
    const previous = actor.value;
    clear();
    const current = new AbortController();
    request = current;
    root.setAttribute('aria-busy','true');
    feedback.textContent = '正在读取操作记录…';
    reload.disabled = true;
    try {
      const data = await workflowRequest('GET',undefined,current.signal,endpoint);
      if (current.signal.aborted || !root.isConnected) return;
      snapshot = data;
      const actors = new Set(data.records.map(workflowAuditActor));
      actor.replaceChildren(new Option('全部身份',''),...Array.from(actors,title => new Option(title,title)));
      if (actors.has(previous)) actor.value = previous;
      actor.disabled = result.disabled = !data.records.length;
      draw();
    } catch (error) {
      if (current.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      feedback.textContent = '读取失败，请刷新审计。';
    } finally {
      if (request === current) {
        request = undefined;
        reload.disabled = false;
        root.removeAttribute('aria-busy');
      }
    }
  }
  return workflowEvidencePanel(root,signal,load,close,false);
}

function workflowHistoryScope(signal, statusPanel) {
  const select = graphSelect([['live','本次运行'],['archive','跨重启记录']], 'live', '记录范围');
  const field = graphField('记录范围',select);
  const status = element('div');
  const notice = element('p','description');
  notice.setAttribute('role','status');
  field.hidden = notice.hidden = true;
  status.append(notice);
  let metrics, audit;
  function applyScope() {
    metrics?.refresh(select.value);
    audit?.refresh(select.value);
  }
  select.addEventListener('change',applyScope);
  return {select,field,status,refresh(data,graphID) {
    const state = data.history_persistence;
    const entries = data.retained_history?.filter(item => !graphID || graphID === item.graph) || [];
    field.hidden = !state;
    select.options[1].textContent = '跨重启记录 · ' + entries.length + ' 条';
    const labels = {disabled:'跨重启记录已关闭，可在每个工作流中启用。', unavailable:'跨重启记录不可用，请检查配置目录和文件权限。',
      write_failed:'跨重启记录写入失败，最新记录可能无法在重启后读取。'};
    notice.textContent = labels[state] || '';
    notice.hidden = !notice.textContent;
    if (!state) select.value = 'live';
    if (data.metrics_enabled && !metrics) {
      metrics = workflowMetricsPanel(signal, graphID);
      (statusPanel || status).append(metrics.root);
    }
    if (data.audit_enabled && !audit) {
      audit = workflowAuditPanel(signal, graphID);
      (statusPanel || status).append(audit.root);
    }
    applyScope();
  }};
}

function workflowEvidenceRows(data, scope, graphID) {
  if (scope === 'archive') return (data.retained_history || []).filter(record => !graphID || record.graph === graphID).map(record => ({
    item:{...record, record_id:record.id, node_id:'graph.' + record.graph}, sample:record.replay
  }));
  return (data.history || []).filter(item => !graphID || item.node_id === 'graph.' + graphID).reverse()
    .map(item => ({item, sample:workflowReplaySample(item, data.replays)}));
}

function workflowArchiveLabel(item) {
  return '记录 ' + item.record_id + ' · 到期 ' + variableDateLabel(item.expires_at);
}

function workflowReplaySample(item, replays) {
  return replays?.find(ref => 'graph.'+ref.id === item.node_id && ref.revision === item.revision &&
    ref.event_id === item.event_id && ref.at === (item.received || item.started));
}

function syncReplayControls(entry, sample, signal) {
  const existing = entry.querySelector('.workflow-replay');
  if (sample && !existing) {
    entry.append(workflowReplayControls(sample, signal));
  } else if (existing) {
    existing.dataset.expires = sample?.expires_at || '';
    const replay = existing.querySelector('button');
    replay.disabled = replay.getAttribute('aria-busy') === 'true' || !workflowReplayAvailable(existing);
    existing.querySelector('small').textContent = workflowReplayDeadline(existing);
  }
}

function workflowReplayAvailable(box) {
  return Date.parse(box.dataset.expires) > Date.now();
}

function workflowReplayDeadline(box) {
  return workflowReplayAvailable(box) ? '样本到期 ' + variableDateLabel(box.dataset.expires) : '回放样本已过期或淘汰。';
}

function workflowReplayControls(sample, signal) {
  const box = element('div', 'workflow-replay');
  box.dataset.expires = sample.expires_at;
  const output = element('div');
  output.setAttribute('aria-live', 'polite');
  const deadline = element('small','',workflowReplayDeadline(box));
  const replay = button('隔离回放', async () => {
    if (!workflowReplayAvailable(box)) {
      deadline.textContent = workflowReplayDeadline(box);
      replay.disabled = true;
      return;
    }
    replay.disabled = true;
    replay.setAttribute('aria-busy','true');
    try {
      const key = sample.record_id ? {record_id:sample.record_id} : {event_id:sample.event_id};
      const result = await workflowRequest('POST', {operation:'replay', id:sample.id, revision:sample.revision, ...key}, signal, '/api/workflow/graphs');
      if (signal.aborted) return;
      const title = result.valid ? '回放校验通过' : '回放校验失败';
      output.replaceChildren(element('strong', result.valid ? '' : 'danger', title + ' · 版本 ' + result.replay.revision), renderWorkflowTrace(result.trace));
    } catch (error) {
      if (error.name === 'AbortError') return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      output.replaceChildren(element('p','danger',error.message));
    } finally {
      replay.removeAttribute('aria-busy');
      replay.disabled = !workflowReplayAvailable(box);
    }
  });
  replay.disabled = !workflowReplayAvailable(box);
  box.append(row(replay, deadline), output);
  return box;
}

function renderWorkflowTrace(steps, signal, renderSampleStep) {
  const trace = element('ol');
  const labels = {matched: '条件成立', unmatched: '条件不成立', completed: '已通过', queued: '已入队', failed: '动作失败', missing_value: '缺少事件字段'};
  for (const {id, action, action_source, outcome, line, issue, attempts, receipt} of steps || []) {
    const label = action === 'hysteresis' ? '阈值滞回' : action === 'script' ? '脚本' : workflowActionLabels[action];
    const number = line?.rawJSON ?? line;
    const tries = attempts?.rawJSON ?? attempts;
    const lineLabel = [id, label, action_source && '复用 ' + action_source, labels[outcome] || outcome, receipt && action !== 'snapshot' && '回执 ' + receipt, tries > 1 && '尝试 ' + tries + ' 次', number && '第 ' + number + ' 行', issue].filter(Boolean).join(' · ');
    const item = element('li', outcome === 'failed' ? 'danger' : '', lineLabel);
    if (action === 'mqtt_publish' && receipt && signal) {
      const status = element('span', '', ' · 等待本机写出');
      status.dataset.mqttReceipt = receipt;
      item.append(status);
    }
    if (action === 'snapshot' && receipt && signal) {
      const save = button('下载截图', async () => {
        save.disabled = true;
        try {
          const response = await fetch('/api/workflow/snapshot?' + new URLSearchParams({receipt}), {
            headers:{Authorization:'Bearer ' + editCode}, cache:'no-store', redirect:'error', signal
          });
          if (response.status === 401) return lock('编辑码已失效，请重新登录。');
          if (!response.ok) {
            const result = await response.json().catch(() => ({}));
            throw new Error(result.error || '无法下载截图。');
          }
          const image = await response.blob();
          if (!signal.aborted) download(image, 'streambridge-workflow.jpg');
        } catch (error) {
          if (!signal.aborted) message(error.message, 'error');
        } finally {
          save.disabled = false;
        }
      }, 'quiet');
      item.append(' ', save);
    }
    const sampleDetail = renderSampleStep?.(id, action, outcome);
    if (sampleDetail) item.append(sampleDetail);
    trace.append(item);
  }
  return trace;
}

const workflowOperators = {
  exists: '存在', missing: '缺失', eq: '等于', ne: '同类型且不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于'
};

function graphSelect(values, current, label) {
  const input = element('select');
  input.setAttribute('aria-label', label);
  for (const [id, title, disabled] of values) {
    const option = new Option(title, id);
    if (disabled) option.disabled = true;
    input.add(option);
  }
  input.value = current || '';
  return input;
}

function validWorkflowGBIdentity(id) {
  return typeof id === 'string' && id.length > 0 && id.length <= 128 && !/[^A-Za-z0-9._-]/.test(id);
}

function validWorkflowGBSource(id) {
  if (typeof id !== 'string') return false;
  const parts = id.split('#');
  return parts.length <= 2 && parts.every(part => validWorkflowGBIdentity(part) && part !== '.' && part !== '..');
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

function workflowSampleClock(value, change) {
  const input = element('input');
  input.type = 'datetime-local';
  input.min = '1970-01-01T00:00';
  input.max = '2199-12-31T23:59:59';
  input.step = '1';
  input.value = value || '';
  input.oninput = () => change(input.value);
  const field = graphField('模拟时间（UTC）',input);
  const tools = element('div','workflow-clock');
  const realTime = button('使用当前时间', () => set(''), 'quiet');
  const freeze = button('固定为现在', () => set(new Date().toISOString().slice(0,19)), 'quiet');
  tools.append(field,row(freeze,realTime),element('small','','留空时由网关取当前时间。此时间仅用于隔离调试。'));
  function set(value, keepPreview = false) {
    input.value = value;
    change(input.value, keepPreview);
  }
  return {tools,set,read() {
    if (input.validity.badInput || !input.validity.valid) throw new Error('请选择有效的 UTC 模拟时间。');
    return input.value ? new Date(input.value + 'Z').toISOString() : undefined;
  }};
}

function workflowClockStamp(value) {
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return '';
  return date.toISOString().slice(0,19).replace('T',' ') + ' UTC';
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
  const lineCount = element('small','workflow-code-position');
  const position = () => {
    const before = input.value.slice(0,input.selectionStart);
    const line = before.split('\n').length;
    const column = Array.from(before.slice(before.lastIndexOf('\n') + 1)).length + 1;
    lineCount.textContent = '行 ' + line + ' · 列 ' + column;
  };
  input.addEventListener('selectionchange', position);
  const stats = element('small');
  const refresh = () => {
    const bytes = new TextEncoder().encode(input.value).length;
    stats.textContent = bytes + ' / 2048 B';
    stats.classList.toggle('danger',bytes > 2048);
    // Logical lines wrap together with the textarea. CSS draws the gutter.
    const lines = document.createDocumentFragment();
    const tokens = /("(?:[^"\\\n]|\\.)*"|#[^\n]*|\b(?:read|text|round|choose|exists|fresh)\b|\b(?:true|false|null|\d+(?:\.\d+)?)\b)/g;
    for (const text of input.value.split('\n')) {
      const line = element('span','workflow-code-line');
      for (const [index, token] of text.split(tokens).entries()) {
        if (!token) continue;
        if (index % 2 === 0) line.append(document.createTextNode(token));
        else {
          const kind = token[0] === '#' ? 'comment' : token[0] === '"' ? 'string' : 'keyword';
          line.append(element('span','workflow-code-' + kind,token));
        }
      }
      lines.append(line);
    }
    syntax.replaceChildren(lines);
    position();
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
  box.append(row(templates,apply),row(element('strong','','表达式'),lineCount,stats),editor,help);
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
  for (const key of ['cooldown_seconds','replay_ttl_seconds','history_ttl_seconds','debounce_ms','interval_seconds','catch_up_seconds']) {
    draft[key] = Number(graph[key]?.rawJSON ?? graph[key] ?? 0);
  }
  for (const node of draft.nodes) {
    if (node.script_ref) node.script_ref = {...node.script_ref};
    if (node.action_ref) node.action_ref = {...node.action_ref};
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
    if (node.script_ref && (!node.script_ref.workflow || !node.script_ref.node)) throw new Error('步骤 ' + node.id + ' 需要选择已保存的工作流和脚本。');
    if (node.action_ref && (!node.action_ref.workflow || !node.action_ref.node || !node.action_ref.action || node.action_ref.workflow === draft.id)) {
      throw new Error('步骤 ' + node.id + ' 需要选择另一个工作流的已共享动作。');
    }
    try {
      if (node.when && !['exists', 'missing'].includes(node.when.operator)) {
        copy.when = {...node.when, value: parseWorkflowJSON(operandText)};
      }
      if (node.hysteresis) {
        const {high, low} = node.hysteresis;
        copy.hysteresis = {...node.hysteresis, high:parseWorkflowJSON(high), low:parseWorkflowJSON(low)};
      } else if (!node.when && !node.script && !node.script_ref && !node.action_ref && payloadText.trim()) copy.payload = parseWorkflowJSON(payloadText);
    } catch {
      throw new Error('步骤 ' + node.id + ' 的 JSON 参数无效。');
    }
    body.nodes.push(copy);
  }
  return body;
}

function workflowTriggerMode(draft) {
  if (draft.alert) return 'alert';
  if (draft.schedule) return draft.interval_seconds ? 'calendar_interval' : 'calendar';
  return draft.interval_seconds ? 'interval' : 'http';
}

function workflowRetentionFields(draft, changed) {
  const section = element('fieldset','workflow-retention');
  const fields = element('div','workflow-setup row');
  const samples = element('input');
  samples.type = 'checkbox';
  const deliveries = element('input');
  deliveries.type = 'checkbox';
  deliveries.checked = Boolean(draft.persist_delivery_receipts);
  const notice = element('small','','仅运行中的 Standard 网关接收 HTTP 和已绑定集成账号的 MQTT 事件。每次受理前同步写盘，10 分钟内全局最多 256 条。异常中断后请核对未确认的动作。');
  notice.id = 'workflow-delivery-help';
  notice.hidden = !deliveries.checked;
  deliveries.setAttribute('aria-describedby',notice.id);
  deliveries.onchange = () => {
    draft.persist_delivery_receipts = deliveries.checked;
    notice.hidden = !deliveries.checked;
    changed();
  };
  function sync() {
    samples.disabled = !draft.history_ttl_seconds || !draft.replay_ttl_seconds || (!draft.interval_seconds && !draft.schedule);
    if (samples.disabled && draft.persist_schedule_samples) delete draft.persist_schedule_samples;
    samples.checked = Boolean(draft.persist_schedule_samples);
  }
  function update(key, value) {
    draft[key] = Number(value);
    sync();
    changed();
  }
  samples.onchange = () => {
    draft.persist_schedule_samples = samples.checked;
    changed();
  };
  fields.append(graphText('回放保留（秒）', Number(draft.replay_ttl_seconds || 0), value => update('replay_ttl_seconds',value), {type:'number', min:0, max:600}),
    graphText('跨重启记录（秒）', Number(draft.history_ttl_seconds || 0), value => update('history_ttl_seconds',value), {type:'number', min:0, max:86400}));
  section.append(element('legend','','记录与回放'),fields,graphField('保留内置定时的回放样本',samples),
    element('small','','0 秒关闭。保留定时样本需要开启两种保留时间和固定周期或日历触发。'),
    graphField('跨重启保留入站去重回执',deliveries),notice);
  sync();
  return section;
}

function workflowTriggerFields(draft, automatic, changed, redraw) {
  const box = element('section', 'workflow-trigger');
  const mode = workflowTriggerMode(draft);
  const types = [['http','关闭'], ...['interval','calendar','calendar_interval','alert'].map(kind => [kind,workflowOrigins[kind]])];
  const selector = graphSelect(types, mode, '自动触发');
  const fields = element('div','workflow-setup row');
  fields.append(graphField('自动触发', selector));
  selector.onchange = () => {
    const next = selector.value;
    delete draft.alert;
    if (next === 'calendar' || next === 'calendar_interval') draft.schedule ??= newSchedule();
    else delete draft.schedule;
    if (next === 'interval' || next === 'calendar_interval') draft.interval_seconds ||= 60;
    else delete draft.interval_seconds;
    if (next === 'http' || next === 'alert') {
      delete draft.catch_up_seconds;
      delete draft.persist_schedule_samples;
    }
    if (next === 'alert') draft.alert = {source:config.sources[0]?.id || '', reason:'input_retry', edge:'raised'};
    changed();
    redraw();
  };
  box.append(fields);

  if (mode === 'interval' || draft.schedule) {
    fields.append(graphText('停机补偿窗口（秒）', draft.catch_up_seconds || 0, value => {
      draft.catch_up_seconds = Number(value);
      changed();
    }, {type:'number', min:0, max:86400}));
    const recoveryHint = mode === 'calendar_interval'
      ? '默认 0。开启后最多补一次最近漏跑，可能在时段外触发。当前时段已到期的计划优先。'
      : '默认 0。重启时最多补一次窗口内最近的漏跑，当前日历时段优先。';
    box.append(element('small','',recoveryHint));
  }
  if (mode === 'interval' || mode === 'calendar_interval') {
    fields.append(graphText('周期（秒）', draft.interval_seconds, value => {
      draft.interval_seconds = Number(value);
      changed();
    }, {type:'number', min:5, max:86400}));
    if (mode === 'interval') box.append(element('small','','启用后经过一个完整周期首次触发，范围 5–86400 秒。'));
  }
  if (draft.schedule) {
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
    const calendarHint = mode === 'calendar_interval'
      ? '从时段开始时间对齐周期，结束时间不触发。跨午夜归于开始日。时段内启用时从下一个计划开始。'
      : '每个开始日期触发一次，跨午夜归于开始日。时段内重新启用会再次触发。重启后有有效补偿检查点时，同一天已触发的时段会跳过。';
    box.append(days, dates, element('small','',calendarHint));
  }
  if (mode === 'alert') {
    const alert = draft.alert;
    const reasons = graphSelect(Object.entries(workflowAlertReasons), alert.reason, '告警类型');
    reasons.onchange = () => {
      alert.reason = reasons.value;
      delete alert.target;
      delete alert.filter;
      changed();
      redraw();
    };
    const edge = graphSelect([['raised','出现时'], ['cleared','解除时'], ['both','出现与解除时']],alert.edge,'告警时机');
    edge.onchange = () => { alert.edge = edge.value; changed(); redraw(); };
    fields.append(graphField('告警类型',reasons),graphField('告警时机',edge));
    const sourceIDs = (config.sources || []).flatMap(source => [source.id, ...(source.virtual_channels || []).map(channel => source.id + '#' + channel.id)]);
    const source = graphSelect([...new Set([alert.source,...sourceIDs])].map(id => [id,id]),alert.source,'告警来源');
    source.onchange = () => { alert.source = source.value; delete alert.target; delete alert.filter; changed(); redraw(); };
    fields.append(graphField('告警来源',source));
    if (alert.reason === 'quality_low') {
      const templates = alert.source.includes('#') ? workflowMediaTemplates(alert.source) :
        (config.filters || []).map(template => ({id:template.id,template}));
      const choices = templates.filter(item => item.template.enhancement?.alert_below > 0)
        .map(({id,template}) => [id,id + ' · 低于 ' + template.enhancement.alert_below + ' 分']);
      if (alert.filter && !choices.some(([id]) => id === alert.filter)) choices.push([alert.filter, alert.filter + ' · 阈值未启用或分支缺失']);
      const filter = graphSelect([['','选择滤镜'], ...choices], alert.filter, '告警滤镜');
      filter.onchange = () => { alert.filter = filter.value; changed(); };
      fields.append(graphField('告警滤镜',filter));
      box.append(element('small','', '在「画质增强 → 采样与健康诊断」设置低分提醒阈值。活动分支连续 3 次低分后触发，空闲或样本过期时保持上次告警状态。'));
    }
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

function workflowTriggerSample(draft, now, edge) {
  const event = {at:Math.floor(now.getTime()/1000), trigger:workflowTriggerMode(draft)};
  if (draft.schedule) {
    const {time_zone, start, end} = draft.schedule;
    let date = now.toISOString().slice(0,10);
    try {
      const parts = new Intl.DateTimeFormat('en', {
        timeZone:time_zone, year:'numeric', month:'2-digit', day:'2-digit',
        hour:'2-digit', minute:'2-digit', hourCycle:'h23'
      }).formatToParts(now);
      const local = Object.fromEntries(parts.map(({type,value}) => [type,value]));
      date = [local.year,local.month,local.day].join('-');
      if (start > end && (local.hour + ':' + local.minute) < end) {
        date = new Date(Date.parse(date) - 86400000).toISOString().slice(0,10);
      }
    } catch {
      // An unfinished timezone can still load a sample; save validates it.
    }
    event.date = date;
  }
  if (draft.alert) {
    const selected = draft.alert.edge === 'both' ? edge || 'raised' : draft.alert.edge;
    Object.assign(event, {target:''}, draft.alert, {edge:selected});
  }
  if (draft.alert?.reason === 'quality_low') {
    const template = draft.alert.source.includes('#') ? workflowMediaTemplates(draft.alert.source).find(item => item.id === draft.alert.filter)?.template :
      config.filters?.find(item => item.id === draft.alert.filter);
    event.threshold = template?.enhancement?.alert_below || 65;
    event.score = event.edge === 'raised' ? Math.max(0,event.threshold-5) : Math.min(100,event.threshold+5);
  }
  if (draft.catch_up_seconds || event.trigger === 'calendar_interval') Object.assign(event, {scheduled_at:event.at, catch_up:false});
  return event;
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
  const collection = node.action === 'collect_variable';
  const variable = collection || node.action === 'set_variable';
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
      const fixed = {appearance:'固定出现规则参数（必填）', webhook:'固定接收方与级别（必填）', snapshot:'固定截图来源（必填）', mqtt_publish:'固定客户端、主题别名和级别（必填）', gb_playback:'固定来源、目标 ID、设备 ID 和动作（必填）'};
      const label = collection ? '集合参数（固定操作和目标）' : fixed[node.action] || '固定动作参数（留空使用整个事件）';
      fields.append(graphJSON(label, node.payloadText, text => {
        node.payloadText = text;
        changed();
      }));
      if (variable) fields.append(pointer());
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
        if (key === 'client' && node.action === 'mqtt_publish') delete payload.destination;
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
    if (node.action === 'gb_playback') {
      const configured = (config.sources || []).flatMap(source => {
        if (source.disabled) return [];
        return [source, ...(source.virtual_channels || []).filter(channel => !channel.disabled)
          .map(channel => ({...channel, id: source.id + '#' + channel.id, name: (source.name || source.id) + ' / ' + (channel.name || channel.id)}))];
      }).filter(source => (source.targets || []).some(target => !target.disabled));
      const sources = configured.filter(source => validWorkflowGBSource(source.id));
      const invalidSource = payload.source !== undefined && payload.source !== '' && !validWorkflowGBSource(payload.source);
      const sourceChoices = [['',invalidSource ? '来源标识无效，请重新选择' : '选择视频源'],
        ...sources.map(source => [source.id, source.name || source.id])];
      if (!invalidSource && payload.source && !sources.some(source => source.id === payload.source)) {
        sourceChoices.push([payload.source, payload.source + '（来源不可用）', true]);
      }
      choice('视频源', sourceChoices, invalidSource ? '' : payload.source, value => {
        payload.source = value;
        delete payload.id;
        delete payload.device_id;
        save();
        render();
      });
      const candidates = sources.find(source => source.id === payload.source)?.targets || [];
      const matches = target => target.id === payload.id && target.device_id === payload.device_id;
      const targetPair = (id, device) => JSON.stringify([id ?? '', device ?? '']);
      const validTarget = target => validWorkflowGBIdentity(target.id) && validWorkflowGBIdentity(target.device_id);
      const invalidTarget = [payload.id, payload.device_id].some(id => id !== undefined && id !== '' && !validWorkflowGBIdentity(id));
      const current = !invalidTarget && (payload.id || payload.device_id) ? targetPair(payload.id, payload.device_id) : '';
      const targets = candidates.filter(target => !target.disabled && validTarget(target) &&
        candidates.filter(peer => peer.id === target.id && peer.device_id === target.device_id).length === 1);
      const choices = [['',invalidTarget ? 'GB 目标标识无效，请重新选择' : '选择 GB 目标'], ...targets.map(target => [targetPair(target.id, target.device_id),
        [target.name, target.id, target.device_id].filter(Boolean).join(' · ')])];
      if (current && !targets.some(matches)) choices.push([current, [payload.id, payload.device_id].filter(Boolean).join(' / ') + '（目标不可用）', true]);
      choice('GB 目标', choices, current, value => {
        const target = targets.find(item => targetPair(item.id, item.device_id) === value);
        payload.id = target?.id || '';
        payload.device_id = target?.device_id || '';
        save();
        render();
      });
      select('点播动作', 'action', [['','选择点播动作'],['pause','暂停点播'],['resume','允许新点播'],['reset','恢复配置默认']]);
      fields.append(element('small', '', '作用于单个运行目标。暂停结束当前点播并拒绝新请求；允许点播后由平台重新发起。此动作保留注册与目录。'));
      if (invalidSource || invalidTarget || configured.length > sources.length || candidates.some(target => !target.disabled && !validTarget(target))) {
        fields.append(element('small', 'danger', 'GB 点播工作流的来源 ID、虚拟通道 ID、目标 ID 和设备 ID 各限 1–128 个 ASCII 字符，只允许字母、数字、点、下划线和短横线。来源和虚拟通道 ID 禁用单点和双点。'));
      }
      if (!sources.length) fields.append(element('small', 'danger', '请先在视频源或独立虚拟通道中配置 GB 目标。'));
      else if (payload.source && !targets.length) fields.append(element('small', 'danger', '当前来源没有启用且身份唯一的 GB 目标。'));
      return;
    }
    if (node.action === 'mqtt_publish') {
      const clients = [config.mqtt, ...(config.mqtt_clients || [])].filter(client => client?.client_id && client.workflow_publish?.length && !client.disabled);
      select('发布客户端', 'client', [['','选择客户端'],...clients.map(client => [client.client_id,client.client_id])], true);
      const destinations = clients.find(client => client.client_id === payload.client)?.workflow_publish;
      select('主题别名', 'destination', options(destinations, '选择主题别名'));
      select('通知级别', 'level', [['','选择级别'],['info','信息'],['warning','警告'],['critical','严重']]);
      fields.append(element('small', '', '在「网络与日志」配置发布客户端和主题。QoS 0 回执记录本机写出，无 PUBACK，断线不重放。'));
      if (!clients.length) fields.append(element('small', 'danger', '请先启用至少一个带固定出站主题的 MQTT 客户端。'));
      return;
    }
    if (node.action === 'snapshot') {
      const streams = [['', '选择截图画面']];
      for (const source of config.sources || []) {
        if (source.disabled) continue;
        const name = source.name || source.id;
        streams.push([source.id, name + ' · 原画']);
        if (!source.composite || !config.filter_max_workers) {
          for (const filter of config.filters || []) streams.push([source.id + '/' + filter.id, name + ' · 滤镜 ' + (filter.name || filter.id)]);
        }
        for (const channel of source.virtual_channels || []) {
          if (!channel.disabled) streams.push([source.id + '#' + channel.id, name + ' · 虚拟通道 ' + (channel.name || channel.id)]);
        }
      }
      select('截图画面', 'source', streams);
      fields.append(element('small', '', '选择经过隐私遮罩的画面来保留遮罩。截图从下一可解码关键帧生成，编辑账号可在执行记录中下载，保留最长 2 分钟。'));
      return;
    }
    const inputs = [['fixed','固定参数']];
    if (!collection) inputs.unshift(['event','整个事件']);
    if (variable) inputs.push(['mapping','从事件取值']);
    const source = node.value_path ? 'mapping' : collection || node.payloadText.trim() ? 'fixed' : 'event';
    if (collection && !node.payloadText.trim()) {
      Object.assign(payload, {namespace:'web', operation:'queue_push', type:'string', value:'', capacity:100, ttl_seconds:3600});
    }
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
            payload.value = payload.type === 'number' ? 0 : '';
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
      if (collection) {
        const operations = Object.entries(collectionLabels).filter(([action]) => action !== 'queue_pop');
        choice('集合操作', operations, payload.operation, operation => {
          payload.operation = operation;
          if (operation === 'set_remove') delete payload.capacity;
          else payload.capacity ||= 100;
          if (operation === 'window_add') {
            payload.window_seconds = 300;
            payload.capacity = 300;
            payload.type = 'number';
            if (source === 'fixed' && payload.value === '') payload.value = 0;
          } else delete payload.window_seconds;
          save();
          render();
        });
      }
      select('写入命名空间','namespace',variableScopeOptions(),false,'web');
      textField('写入变量名','key',128);
      if (collection) {
        const limitField = (key, label, max) => fields.append(graphText(label, payload[key]?.rawJSON ?? payload[key], text => {
          payload[key] = Number(text);
          save();
        }, {type:'number', min:1, max}));
        if (payload.operation !== 'set_remove') limitField('capacity', '最大条数', 300);
        if (payload.operation === 'window_add') limitField('window_seconds', '窗口时长（秒）', 86400);
        else {
          const scalar = ['set_add','set_remove'].includes(payload.operation);
          const types = Object.entries(variableTypeLabels).filter(([id]) => !scalar || !['array','object'].includes(id));
          select('单项类型', 'type', types);
        }
      } else select('变量类型','type',Object.entries(variableTypeLabels));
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
      if (collection) fields.append(element('small', '', (collectionHints[payload.operation] || '请选择集合操作。') + ' 外部触发须同时授予此键读写权限。'));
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
  if (node.script_ref) return '引用脚本';
  if (node.action_ref) return node.action_ref.action ? '复用 · ' + workflowActionLabels[node.action_ref.action] : '复用已共享动作';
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
      if (!drag) changed();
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
    handle.onlostpointercapture = () => {
      if (moved) changed();
      drag = null;
    };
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
    const title = workflowNodeTitle(node);
    const caption = (node.action_ref ? [tag,title] : [title,tag]).filter(Boolean).join(' · ');
    heading.title = node.id + ' · ' + caption + ' · 拖动标题移动步骤，方向键微调';
    heading.append(element('strong','ellipsis',node.id),element('span','ellipsis',caption));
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
  automationScrollRegion(resultArea, '工作流调试结果');
  debugArea.append(summary, debugContent);
  const debugResult = element('div','workflow-debug-result');
  debugResult.setAttribute('aria-live','polite');
  resultArea.append(debugResult,feedback);
  const view = {zoom:1, active:'workflow-map'};
  let showView;
  let pendingFocus;
  let viewport;
  let pan;
  let inspector;
  let propertyScroll;
  let state, draft, savedID = '', sample = '{}', sampleAt = '';
  let readClock;
  let changed = false, busy = false, selectedID = '';
  let libraryQuery = '';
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
  const undo = button('撤销', () => restoreEdit(-1), 'quiet');
  const redo = button('重做', () => restoreEdit(1), 'quiet');
  undo.title = '撤销工作流编辑 (Ctrl / ⌘ + Z)';
  redo.title = '重做工作流编辑 (Ctrl / ⌘ + Shift + Z)';
  const edits = [];
  let cursor = -1;
  let typing;
  function editControls() {
    undo.disabled = cursor <= 0;
    redo.disabled = cursor >= edits.length - 1;
  }
  function resetEdits() {
    edits.length = 0;
    cursor = -1;
    typing = undefined;
    if (draft) recordEdit();
  }
  function recordEdit() {
    // Draft payloads and numeric expressions are text, including unfinished edits.
    const text = JSON.stringify(draft);
    if (text === edits[cursor]?.text) return;
    const input = document.activeElement;
    const field = body.contains(input) && input.matches('textarea, input:not([type=checkbox])') ? input : undefined;
    if (cursor > 0 && field && typing === field) cursor--;
    typing = field;
    edits.length = ++cursor;
    edits.push({text,selectedID,changed});
    // Retain twenty edits or 512 Ki UTF-16 code units, whichever comes first.
    let size = edits.reduce((sum,item) => sum + item.text.length,0);
    while (cursor > 0 && (cursor > 20 || size > 512*1024)) {
      size -= edits.shift().text.length;
      cursor--;
    }
    editControls();
  }
  function restoreEdit(delta) {
    if (busy || !edits[cursor+delta]) return;
    const expertIDs = new Set(draft.nodes.filter(node => expert.has(node)).map(node => node.id));
    const hotIDs = new Set(draft.nodes.filter(node => sampleHot.has(node)).map(node => node.id));
    cursor += delta;
    const item = edits[cursor];
    draft = JSON.parse(item.text);
    selectedID = item.selectedID;
    changed = item.changed;
    typing = undefined;
    for (const node of draft.nodes) {
      if (expertIDs.has(node.id) && node.invalidValue === undefined) expert.add(node);
      if (hotIDs.has(node.id) && node.hysteresis) sampleHot.add(node);
    }
    feedback.replaceChildren();
    draw();
    editControls();
    const control = delta < 0 ? undo : redo;
    const fallback = delta < 0 ? redo : undo;
    (control.disabled ? fallback : control).focus({preventScroll:true});
  }
  body.addEventListener('focusout', () => { typing = undefined; });
  body.addEventListener('keydown', event => {
    if (event.isComposing || !(event.ctrlKey || event.metaKey) || event.altKey ||
        event.target.closest('input,textarea,select,[contenteditable]')) return;
    const key = event.key.toLowerCase();
    if (key !== 'z' && key !== 'y') return;
    event.preventDefault();
    restoreEdit(event.shiftKey || key === 'y' ? 1 : -1);
  });
  const revisionNotice = element('div','workflow-revision-notice');
  const revisionMessage = element('p');
  revisionMessage.setAttribute('role','status');
  const reloadCurrent = button('载入当前版本', () => run(async () => {
    if (!await confirmAction('放弃工作流草稿', '载入当前版本会清除未保存的修改。可以先使用「导出 YAML」保存草稿副本。', '放弃并载入')) return;
    await load(savedID);
    showRevision('已载入版本 ' + workflowRevisionText(state.current.revision) + '。');
    pendingFocus = checkCurrent;
  }), 'quiet');
  const checkCurrent = button('核对当前版本', () => run(checkRevision), 'quiet');
  revisionNotice.append(revisionMessage, reloadCurrent);
  showRevision('');
  function showRevision(message, conflict = false) {
    revisionMessage.textContent = message;
    revisionNotice.hidden = !message;
    revisionMessage.classList.toggle('danger', conflict);
    reloadCurrent.hidden = !conflict;
  }
  const markChanged = () => {
    changed = true;
    recordEdit();
    draftStatus.textContent = '有未保存的更改';
    feedback.replaceChildren();
    debugResult.replaceChildren();
    body.querySelector('.workflow-clock-preview')?.replaceChildren();
    for (const item of body.querySelectorAll('.workflow-map [data-result]')) delete item.dataset.result;
  };
  const saved = () => state.current.graphs.find(graph => graph.id === savedID);
  const showError = error => {
    if (error.name === 'AbortError') return;
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    if (error.status === 409 && error.reason === 'revision') {
      if (reloadCurrent.hidden) {
        showRevision(changed ? '当前版本已变更，草稿已保留。请核对当前版本。' : '当前版本已变更。请核对当前版本。');
      }
      checkCurrent.scrollIntoView({block:'nearest'});
      pendingFocus = checkCurrent;
      return;
    }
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
    applyCurrent(await workflowRequest('GET', undefined, signal, path), id);
  }
  function applyCurrent(next, id) {
    state = next;
    state.current.graphs ||= [];
    const nextID = state.current.graphs.some(graph => graph.id === id) ? id : state.current.graphs[0]?.id || '';
    if (savedID !== nextID) {
      selectedID = '';
      pan = undefined;
      viewport = undefined;
      inspector = propertyScroll = undefined;
    }
    savedID = nextID;
    draft = savedID ? graphDraft(saved()) : null;
    if (reference && savedID === reference.graphID) {
      selectedID = reference.nodeID;
      view.active = 'workflow-properties';
    }
    reference = undefined;
    changed = false;
    resetEdits();
    showRevision('');
    feedback.replaceChildren();
    draw();
  }
  async function checkRevision() {
    const latest = await workflowRequest('GET', undefined, signal, path);
    latest.current.graphs ||= [];
    const revision = workflowRevisionText(latest.current.revision);
    if (!changed) {
      applyCurrent(latest, savedID);
      showRevision('已载入版本 ' + revision + '。');
      return;
    }
    const currentGraph = latest.current.graphs.find(graph => graph.id === (savedID || draft.id));
    // Keep the old comparison revision until this draft's original definition has been checked.
    if (JSON.stringify(currentGraph) !== JSON.stringify(saved())) {
      showRevision('版本 ' + revision + ' 已变更此工作流。草稿已保留，可先导出 YAML，再载入当前版本。', true);
      return;
    }
    const changedSource = draft.nodes.find(node => {
      const ref = node.action_ref;
      if (!ref) return false;
      const source = current => current.graphs.find(g => g.id === ref.workflow)?.nodes.find(n => n.id === ref.node);
      return JSON.stringify(source(state.current)) !== JSON.stringify(source(latest.current));
    });
    state = latest;
    draw();
    if (changedSource) {
      showRevision('版本 ' + revision + ' 已更新步骤 ' + changedSource.id + ' 复用的动作。草稿已保留，请核对来源并重新模拟。');
    } else showRevision('已核对版本 ' + revision + '，草稿已保留，可以继续保存。');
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
      region.append(workflowSetChangeList(setPlan));
      if (setPlan.action_changed?.length) region.append(element('p','description','复用的动作将变更 · ' + setPlan.action_changed.join('、')));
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
    if (inspector?.clientHeight) {
      const card = inspector.querySelector('.workflow-card');
      propertyScroll = card && {id:card.dataset.node, top:inspector.scrollTop};
    }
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
      inspector = propertyScroll = undefined;
      view.active = 'workflow-map';
      savedID = picker.value;
      draft = savedID ? graphDraft(saved()) : null;
      changed = false;
      resetEdits();
      showRevision('');
      feedback.replaceChildren();
      draw();
    };
    async function createDraft(preset) {
      if (changed && !await confirmAction('新建工作流', '放弃尚未保存的工作流修改？', '放弃更改')) return;
      selectedID = '';
      pan = undefined;
      viewport = undefined;
      inspector = propertyScroll = undefined;
      view.active = 'workflow-map';
      savedID = '';
      draft = {id:'', name:'', entry:'step-1', paused:true, cooldown_seconds:0, nodes:[{id:'step-1', action:'set_variable', payloadText:''}]};
      sample = '{}';
      showRevision('');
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
      changed = true;
      resetEdits();
      feedback.replaceChildren();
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
      inspector = propertyScroll = undefined;
      view.active = 'workflow-map';
      selectedID = savedID = '';
      sample = '{}';
      showRevision('');
      changed = true;
      resetEdits();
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
    const fileTools = row(checkCurrent, importFile, exportFile, importSet, exportSet);
    fileTools.classList.add('workflow-files');
    debugArea.before(fileTools, revisionNotice, setRegion);
    if (state.deployment) {
      const {file, inline, imported_revision: importedRevision, watch, rejected} = state.deployment;
      const source = (inline ? '主 YAML · workflow_set' : '部署文件 ' + file) + (importedRevision ? ' · 已发布版本 ' + workflowRevisionText(importedRevision) : '');
      const status = rejected ? (inline ? '更新未发布，沿用当前版本' : '文件更新未通过校验，沿用当前版本') : watch ? '正在监视' : inline ? '保存文件后可手动应用' : '启动时读取';
      debugArea.before(element('p', rejected ? 'danger' : 'description', source + ' · ' + status));
    }
    workflowSetControls(setRegion, setUpload, importSet);
    if (state.versions?.length) {
      const version = graphSelect(state.versions.map(item => [workflowRevisionText(item.revision), '版本 ' + workflowRevisionText(item.revision) + ' · ' + new Date(item.saved).toLocaleString()]), workflowRevisionText(state.versions[0].revision), '工作流历史版本');
      const versions = element('details','workflow-versions');
      versions.append(element('summary','','版本历史与恢复'), row(version, button('恢复所选版本', () => run(async () => {
        const archived = state.versions.find(item => workflowRevisionText(item.revision) === version.value);
        const command = await confirmWorkflowRestore(path, signal, state.current.revision, archived.revision, changed, '恢复工作流', '恢复版本');
        if (!command) return;
        await update('restore', command);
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
    inspector = element('div', 'workflow-inspector');
    inspector.id = 'automation-workflow-properties';
    automationScrollRegion(inspector, '步骤属性');
    const back = button('返回执行路径', () => views.show('workflow-map', true), 'quiet workflow-back');
    const selectNode = (id, focus = false) => {
      const node = draft.nodes.find(item => item.id === id);
      if (!node) return;
      const same = inspector.firstElementChild && selectedID === id;
      const top = same && inspector.clientHeight ? inspector.scrollTop : propertyScroll?.id === id ? propertyScroll.top : 0;
      selectedID = id;
      const refreshProperty = control => {
        const label = control.getAttribute('aria-label');
        refreshReuse();
        selectNode(id);
        const replacement = [...inspector.querySelectorAll('select')].find(input => input.getAttribute('aria-label') === label);
        replacement?.focus({preventScroll:true});
        if (replacement && inspector.scrollHeight > inspector.clientHeight) revealCanvasControl(inspector, replacement);
      };
      inspector.replaceChildren(back, drawNode(node, updateOutline, removeNode, refreshProperty));
      if (!same) propertyScroll = undefined;
      inspector.scrollTop = top;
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
      delete node.share_action;
      node.id = id;
      draft.nodes.push(node);
      selectedID = id;
      view.active = 'workflow-properties';
      markChanged();
      draw();
      if (automationCompact.matches) showView('workflow-properties', true);
      else body.querySelector('.workflow-inspector select')?.focus();
    }
    const reuse = button('复用已保存步骤', reuseStep, 'quiet workflow-reuse-step');
    let reusableGraphs;
    let scriptsFull;
    function reuseBlockReason(node) {
      if (node.script_ref?.workflow === draft.id || node.action_ref?.workflow === draft.id) return '引用当前工作流';
      if (scriptsFull && (node.script !== undefined || node.script_ref)) return '当前工作流已有四个脚本步骤';
      return '';
    }
    function refreshReuse() {
      scriptsFull = draft.nodes.filter(node => node.script !== undefined || node.script_ref).length >= 4;
      reusableGraphs = state.current.graphs.filter(graph => graph.id !== draft.id &&
        graph.nodes.some(node => !reuseBlockReason(node)));
      reuse.disabled = draft.nodes.length >= 24 || !reusableGraphs.length;
    }
    refreshReuse();
    async function reuseStep() {
      const target = draft;
      const sources = reusableGraphs;
      const source = graphSelect(sources.map(graph => [graph.id, graph.name ? graph.name + ' · ' + graph.id : graph.id]),
        sources[0].id, '来源工作流');
      const steps = graphSelect([], '', '来源步骤');
      const details = element('div','workflow-reuse-fields');
      const preview = element('small', 'description');
      preview.setAttribute('role', 'status');
      details.append(graphField('来源工作流', source), graphField('来源步骤', steps), preview);
      function selectedStep() {
        return sources.find(graph => graph.id === source.value)?.nodes.find(node => node.id === steps.value);
      }
      function describeStep() {
        const node = selectedStep();
        if (node?.action_ref) {
          preview.textContent = '复用已共享动作 · ' + node.action_ref.workflow + ' / ' + node.action_ref.node;
          return;
        }
        if (node?.share_action) {
          preview.textContent = '复制为独立动作。要跟随来源更新，请在节点库选择「复用已共享动作」。';
          return;
        }
        preview.textContent = node?.script_ref ?
          '保留脚本引用 · ' + node.script_ref.workflow + ' / ' + node.script_ref.node :
          node?.script !== undefined ? '复制此版本的脚本正文。' : '复制步骤类型和参数。';
      }
      function setSteps() {
        const graph = sources.find(item => item.id === source.value);
        steps.replaceChildren(...graph.nodes.map(node => {
          const reason = reuseBlockReason(node);
          const option = new Option(node.id + ' · ' + workflowNodeTitle(node) + (reason ? '（' + reason + '）' : ''), node.id);
          option.disabled = Boolean(reason);
          return option;
        }));
        steps.value = graph.nodes.find(node => !reuseBlockReason(node)).id;
        describeStep();
      }
      source.onchange = setSteps;
      steps.onchange = describeStep;
      setSteps();
      const confirmed = await actionDialog({title:'复用已保存步骤',
        description:'复制步骤参数到当前草稿。请在画布接入新步骤，再模拟或保存。', accept:'复制到草稿', details});
      if (!confirmed || signal.aborted || draft !== target || source.value === draft.id) return;
      const original = selectedStep();
      if (original && !reuseBlockReason(original)) addStep(graphDraft({nodes:[original]}).nodes[0]);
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
        if (target) {
          const rect = target.getBoundingClientRect();
          const top = document.querySelector('.toolbar').getBoundingClientRect().bottom + 8;
          const bottom = innerHeight - 8;
          if (rect.top < top) window.scrollBy(0, rect.top - top);
          else if (rect.bottom > bottom) window.scrollBy(0, rect.bottom - bottom);
        }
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
    const showTrace = (title, trace, valid, sampleSteps) => {
      for (const item of outline.children) {
        item.dataset.result = trace?.find(step => step.id === item.dataset.node)?.outcome || 'skipped';
      }
      const results = new Map((sampleSteps || []).map(step => [step.id, step]));
      const renderSampleStep = sampleSteps && ((id, action, outcome) => {
        const step = results.get(id);
        if (!step) return;
        const detail = element('details', 'workflow-sample-step');
        const label = action === 'script' || action === 'hysteresis' ? '投影后的事件' : action ? '校验参数' : '读取的条件值';
        const summary = element('summary', '', label);
        summary.setAttribute('aria-label', id + ' · ' + label);
        detail.append(summary);
        // Keep the bounded JSON text out of the DOM until this step is expanded.
        detail.addEventListener('toggle', () => {
          if (!detail.open || detail.children.length > 1) return;
          if (step.shared) {
            detail.append(element('p','description','共享参数请在来源步骤中查看。'));
          } else if (step.omitted) {
            detail.append(element('p', 'description', '达到本次模拟的中间值容量上限。可用较小的样本重新模拟。'));
          } else if (step.value !== undefined) {
            detail.append(element('pre', 'workflow-script-output', JSON.stringify(step.value,null,2)));
          } else {
            detail.append(element('p', 'description', action && outcome === 'failed' ? '此步骤未产生值。' : '样本缺少所需字段。'));
          }
          const stopped = outcome === 'failed' || outcome === 'missing_value';
          detail.append(element('small', '', stopped ? '路径在此停止' : '下一步 · ' + (step.next || '结束')));
          const inspect = button('查看步骤属性', () => selectNode(id, true), 'quiet');
          inspect.setAttribute('aria-label', id + ' · 查看步骤属性');
          detail.append(row(inspect));
        });
        return detail;
      });
      feedback.replaceChildren(element('p',valid ? '' : 'danger',title),renderWorkflowTrace(trace, undefined, renderSampleStep));
      revealDebug();
    };
    updateOutline();
    const entry = graphSelect(draft.nodes.map(node => [node.id, node.id]), draft.entry, '入口步骤');
    entry.onchange = () => { draft.entry = entry.value; markChanged(); updateOutline(); };
    const setup = row(
      graphText('工作流 ID', draft.id, value => { draft.id = value; refreshReuse(); markChanged(); }, {readOnly: Boolean(savedID), maxLength:48}),
      graphText('名称', draft.name, value => { draft.name = value; markChanged(); }, {maxLength:40}),
      graphText('冷却时间（秒）', draft.cooldown_seconds || 0, value => { draft.cooldown_seconds = Number(value); markChanged(); }, {type:'number', min:0, max:3600}),
      graphText('输入防抖（毫秒）', draft.debounce_ms || 0, value => { draft.debounce_ms = Number(value); markChanged(); }, {type:'number', min:0, max:60000}),
      graphField('入口步骤', entry));
    setup.classList.add('workflow-setup');
    debugArea.before(setup, workflowTriggerFields(draft,state.automatic,markChanged,draw), workflowRetentionFields(draft,markChanged));
    if (savedID) fileTools.prepend(element('p', 'description', (saved().paused ? '已暂停' : '运行中') + ' · HTTP 输入节点 graph.' + savedID));
    const library = element('div','workflow-library');
    automationScrollRegion(library, '节点库');
    const search = element('input','workflow-library-search');
    search.type = 'search';
    search.setAttribute('aria-label','搜索节点');
    search.placeholder = '搜索节点';
    search.autocomplete = 'off';
    search.value = libraryQuery;
    const empty = element('small','workflow-library-empty','没有匹配的节点。');
    empty.setAttribute('role','status');
    library.append(element('h3','','节点库'), reuse, search);
    const presets = [
      ['条件', 'condition', {when:{operator:'exists',path:'/value'}, operandText:'0',payloadText:''}],
      ['阈值滞回', 'hysteresis', {hysteresis:temperatureThreshold()}],
      ['脚本', 'script', {script:scriptTemplates.temperature.source,payloadText:''}],
      ['引用脚本', 'script_ref', {script_ref:{workflow:'',node:''}}],
      ['复用已共享动作', 'action_ref', {action_ref:{workflow:'',node:'',action:''}}],
      ...Object.entries(workflowActionLabels).map(([action,title]) => [title,action,{action,payloadText:''}])
    ];
    const options = presets.map(([title,key,preset]) => {
      const create = button(title, () => addStep(preset),'quiet');
      create.setAttribute('aria-label','添加' + title);
      create.disabled = draft.nodes.length >= 24;
      library.append(create);
      return [create, (title + ' ' + key).toLowerCase()];
    });
    function filterLibrary() {
      libraryQuery = search.value;
      const terms = libraryQuery.trim().toLowerCase().split(/\s+/u);
      for (const [action, keywords] of options) action.hidden = !terms.every(term => keywords.includes(term));
      empty.hidden = options.some(([action]) => !action.hidden);
    }
    search.oninput = filterLibrary;
    filterLibrary();
    library.append(empty);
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
      const invalid = body.querySelector('input:invalid:not(.workflow-clock input)');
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
    const preview = element('div','workflow-clock-preview');
    preview.setAttribute('aria-live','polite');
    const clock = workflowSampleClock(sampleAt, (value, keepPreview) => {
      sampleAt = value;
      changeSample(sample);
      if (!keepPreview) preview.replaceChildren();
    });
    readClock = clock.read;
    testArea.append(clock.tools);
    if (draft.interval_seconds || draft.schedule || draft.alert) {
      const edge = draft.alert?.edge === 'both' ? graphSelect([['raised','出现'], ['cleared','解除']], 'raised', '模拟告警边沿') : null;
      const example = button('载入自动触发样本', () => run(async () => {
        changeSample(JSON.stringify(workflowTriggerSample(draft, new Date(clock.read() || Date.now()), edge?.value), null, 2));
        sampleBox.querySelector('textarea').value = sample;
      }),'quiet');
      const triggerTools = edge ? row(graphField('模拟告警边沿', edge), example) : row(example);
      if (!draft.alert) triggerTools.append(button('预览触发时间', () => run(async () => {
        preview.replaceChildren();
        const result = await workflowRequest('POST', {operation:'schedule_preview', graph:{
          interval_seconds:draft.interval_seconds, schedule:draft.schedule, catch_up_seconds:draft.catch_up_seconds
        }, sample_at:clock.read()}, signal, path);
        const window = result.window;
        const heading = element('strong','','预览起点 ' + workflowClockStamp(result.sample_at));
        preview.append(heading);
        if (window) preview.append(element('small','',(window.active ? '当前时段 ' : '下一时段 ') +
          workflowClockStamp(window.start) + ' – ' + workflowClockStamp(window.end)));
        if (!result.samples?.length) preview.append(element('small','','没有后续计划。'));
        else {
          const list = element('ol');
          for (const generated of result.samples) {
            const item = element('li');
            const stamp = workflowClockStamp(generated.at);
            const use = button('载入样本', () => {
              clock.set(generated.at.slice(0,19), true);
              changeSample(JSON.stringify(generated.payload,null,2));
              sampleBox.querySelector('textarea').value = sample;
              sampleBox.querySelector('textarea').focus({preventScroll:true});
            },'quiet');
            use.setAttribute('aria-label','载入样本 · ' + stamp);
            item.append(element('time','',stamp),use);
            list.append(item);
          }
          preview.append(list);
        }
      }),'quiet'));
      testArea.append(triggerTools,preview);
    }
    testArea.append(sampleBox);
    const actions = row(undo,redo,button('模拟执行', () => run(async () => {
      const revision = draft.nodes.some(node => node.action_ref) ? state.current.revision : undefined;
      const result = await workflowRequest('POST', {operation:'simulate', revision, inspect:true, graph:graphBody(draft), payload:readSample(), initial_hot:sampleState(draft.nodes), sample_at:clock.read()}, signal, path);
      showTrace(result.valid ? '样本事件通过。' : '样本事件在以下路径校验失败。',result.trace,result.valid,result.steps);
      feedback.append(element('small','','模拟时间 · ' + workflowClockStamp(result.sample_at)));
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
        const step = graphBody({id:draft.id,nodes:[node]}).nodes[0];
        const binding = step.action_ref ? {id:draft.id, revision:state.current.revision} : {};
        const result = await workflowRequest('POST', {operation:'debug', ...binding, step, payload:readSample(), initial_hot:sampleState([node]), sample_at:readClock()}, signal, path);
        const title = result.valid ? '调试通过' : '调试失败';
        debugResult.replaceChildren(element('strong',result.valid ? '' : 'danger',title), renderWorkflowTrace(result.trace));
        if (result.debug.output !== undefined) debugResult.append(element('pre','workflow-script-output',JSON.stringify(result.debug.output,null,2)));
        if (result.valid) debugResult.append(element('small','', '下一步 · ' + (result.debug.next || '结束')));
        debugResult.append(element('small','','模拟时间 · ' + workflowClockStamp(result.sample_at)));
      } catch (error) {
        if (error.name === 'AbortError' || error.status === 401 || error.reason === 'revision') throw error;
        debugResult.replaceChildren(element('p','danger',error.message));
      }
      revealDebug();
    }));
    debug.classList.add('workflow-debug');
    debug.setAttribute('aria-label',node.id + ' 单步调试');
    card.append(row(element('h3', '', '步骤属性 · ' + node.id), debug, remove));
    const current = node.hysteresis ? 'hysteresis' : node.when ? 'condition' : node.script_ref ? 'script_ref' : node.script !== undefined ? 'script' : node.action_ref ? 'action_ref' : node.action;
    const type = graphSelect([['condition', '条件'], ['hysteresis','阈值滞回'], ['script', '脚本'], ['script_ref', '引用脚本'], ['action_ref','复用已共享动作'], ...Object.entries(workflowActionLabels)], current, node.id + ' 类型');
    type.onchange = () => {
      delete node.invalidValue;
      expert.delete(node);
      sampleHot.delete(node);
      delete node.script;
      delete node.script_ref;
      delete node.action_ref;
      delete node.share_action;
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
      } else if (type.value === 'script_ref') {
        node.script_ref = {workflow:'',node:''};
      } else if (type.value === 'action_ref') {
        node.action_ref = {workflow:'',node:'',action:''};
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
      const namespace = graphSelect(variableScopeOptions().map(([value]) => [value,value]), spec.namespace, node.id + ' 状态命名空间');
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
      card.append(element('small','description','保存后可供其他工作流引用。更新此脚本会同时更新引用方的新执行。'));
    } else if (node.script_ref || node.action_ref) {
      card.append(referenceFields(node, refreshProperty, updateOutline), link('next', '下一步'));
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
      card.append(actionFields(node));
      const retries = graphSelect([['0','不重试'], ['1','重试 1 次'], ['2','重试 2 次']],String(node.retries || 0), node.id + ' 临时失败重试');
      retries.onchange = () => { node.retries = Number(retries.value); markChanged(); };
      card.append(graphField('临时失败重试',retries));
      card.append(link('next', '下一步'));
    }
    return card;
  }
  function actionFields(node) {
    const share = element('input');
    share.type = 'checkbox';
    share.checked = Boolean(node.share_action);
    const callers = state.current.graphs.filter(graph => graph.nodes.some(step =>
      step.action_ref?.workflow === savedID && step.action_ref?.node === node.id));
    const help = element('small');
    help.id = 'workflow-sharing-help';
    share.setAttribute('aria-describedby',help.id);
    function sync() {
      let available = Boolean(node.payloadText.trim());
      if (available && node.action === 'director_scene') {
        try { available = JSON.parse(node.payloadText)?.action === 'trigger'; }
        catch { available = false; }
      }
      share.disabled = !share.checked && !available;
      if (callers.length) {
        help.textContent = '已复用 · ' + callers.map(graph => graph.id).join('、') + '。' +
          (share.checked ? '保存参数会更新这些工作流。' : '请先解除这些引用，再停止共享。');
      } else if (available) {
        help.textContent = share.checked ? '来源工作流暂停时，其他工作流仍可复用此动作。' : '';
      } else {
        help.textContent = node.action === 'director_scene' ? '仅可共享固定的场景触发命令。' : '请先配置固定目标，变量值可以取自事件。';
      }
      help.hidden = !help.textContent;
    }
    const changed = () => { sync(); markChanged(); };
    share.onchange = () => {
      if (share.checked) node.share_action = true;
      else delete node.share_action;
      changed();
    };
    const panel = workflowActionFields(node, expert, changed);
    const sharing = element('div','workflow-retention workflow-sharing');
    sharing.append(graphField('允许其他工作流复用此动作',share), help);
    panel.append(sharing);
    sync();
    return panel;
  }
  function referenceFields(node, refreshProperty, updateOutline) {
    const action = Boolean(node.action_ref);
    const ref = node.action_ref || node.script_ref;
    const available = step => action ? step.share_action && step.action : step.script;
    const sources = state.current.graphs.filter(graph => graph.id !== draft.id && graph.nodes.some(available));
    const selected = sources.find(graph => graph.id === ref.workflow);
    const steps = selected?.nodes.filter(available) || [];
    const graphOptions = [['','选择已保存的工作流'], ...sources.map(graph => [graph.id, graph.name ? graph.name + ' · ' + graph.id : graph.id])];
    const nodeOptions = [['',action ? '选择已共享动作' : '选择内联脚本'], ...steps.map(step => [step.id,action ? step.id + ' · ' + workflowActionLabels[step.action] : step.id])];
    const missingGraph = ref.workflow && !selected;
    const source = steps.find(step => step.id === ref.node);
    const missingNode = ref.node && !source;
    const typeChanged = action && source && source.action !== ref.action;
    if (missingGraph) graphOptions.push([ref.workflow, ref.workflow + '（不可用）']);
    if (missingNode) nodeOptions.push([ref.node, ref.node + '（不可用）']);
    const graphLabel = action ? '动作来源工作流' : '脚本来源工作流';
    const stepLabel = action ? '已共享动作' : '来源脚本步骤';
    const workflow = graphSelect(graphOptions,ref.workflow,node.id + ' ' + graphLabel);
    const step = graphSelect(nodeOptions,typeChanged ? '' : ref.node,node.id + ' ' + stepLabel);
    function choose(target, control) {
      ref.node = target?.id || '';
      if (action) ref.action = target?.action || '';
      markChanged();
      updateOutline();
      refreshProperty(control);
    }
    workflow.onchange = () => {
      ref.workflow = workflow.value;
      const options = sources.find(graph => graph.id === ref.workflow)?.nodes.filter(available) || [];
      choose(options.length === 1 ? options[0] : null, workflow);
    };
    step.onchange = () => choose(steps.find(item => item.id === step.value), step);
    step.disabled = !selected;
    const fields = element('div','workflow-parameters workflow-reference');
    fields.append(graphField(graphLabel,workflow),graphField(stepLabel,step));
    if (missingGraph || missingNode || typeChanged) {
      fields.append(element('p','danger',action ? '共享动作不可用或类型已变更，请重新选择。' : '找不到来源脚本，请重新选择。'));
    } else if (!sources.length) {
      fields.append(element('p','description',action ? '请先在另一个工作流的步骤属性勾选「允许其他工作流复用此动作」并保存。' : '请先保存一个含内联脚本的工作流。'));
    } else if (action) {
      if (source) {
        const p = source.payload;
        const target = p.key ? (p.namespace || 'web') + ':' + p.key : [p.source,p.filter,p.scene,p.rule,p.event,p.id,p.client,p.destination,p.receiver,p.action,p.mode,p.level].filter(Boolean).join(' / ');
        const retries = source.retries?.rawJSON ?? source.retries ?? 0;
        const detail = element('div','workflow-action-summary');
        detail.append(element('strong','',source.action === 'collect_variable' ? collectionLabels[p.operation] : workflowActionLabels[source.action]), element('code','',target),
          element('small','',[source.value_path && '取值 ' + source.value_path, '重试 ' + retries + ' 次', '版本 ' + workflowRevisionText(state.current.revision)].filter(Boolean).join(' · ')));
        fields.append(detail);
      }
      fields.append(element('p','description','仅执行所选动作，再走当前连线。来源暂停时仍有效，参数随来源保存更新。'));
    } else fields.append(element('p','description','使用来源脚本计算当前事件并将结果传给下一步。来源工作流可以保持暂停。'));
    const viewSource = action ? '查看来源动作' : '查看来源脚本';
    if (source && !typeChanged) fields.append(button(viewSource, async () => {
      if (changed && !await confirmAction(viewSource, '切换工作流将清除当前草稿。', '放弃草稿并查看')) return;
      reference = {graphID:ref.workflow,nodeID:ref.node};
      applyCurrent(state, ref.workflow);
      if (automationCompact.matches) showView('workflow-properties',true);
      else inspector.querySelector('select')?.focus();
    },'quiet'));
    return fields;
  }
  function readSample() {
    try { return parseWorkflowJSON(sample); }
    catch { throw new Error('事件样本必须是有效 JSON。'); }
  }
  try { await load(reference?.graphID || ''); } catch (error) { panel.append(feedback); showError(error); }
}
