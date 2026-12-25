'use strict';

let workflowSession;

function closeWorkflow() {
  workflowSession?.abort();
  workflowSession = undefined;
}

async function workflowRequest(method, payload, signal) {
  const options = {method, headers: {Authorization: 'Bearer ' + editCode}, cache: 'no-store', redirect: 'error', signal};
  if (payload !== undefined) {
    options.headers['Content-Type'] = 'application/json';
    options.body = JSON.stringify(payload);
  }
  const response = await fetch('/api/workflow', options);
  const result = await response.json().catch(() => ({}));
  if (!response.ok) {
    const error = new Error(result.error || '工作流请求失败。');
    error.status = response.status;
    throw error;
  }
  return result;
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
  const description = {
    set_variable: '受限写入 web 命名空间变量，值必须是 JSON。',
    recording_trigger: '触发指定来源的事件录像，受录像配置和容量限制。',
    director_scene: '提交场景导演命令。复杂动作请在场景导演页面配置后再触发。'
  }[node.action] || '受控工作流动作。';
  form.append(element('h3', '', node.id), element('p', 'description', description));

  if (node.action === 'set_variable') {
    const key = workflowInput('变量名');
    key.input.pattern = '[A-Za-z0-9_.-]+';
    key.input.placeholder = '例如 sensor.temperature';
    const value = workflowInput('JSON 值');
    value.input.value = '""';
    const ttl = workflowInput('有效期（秒）', 'number');
    ttl.input.min = '1';
    ttl.input.max = '86400';
    ttl.input.value = '3600';
    form.append(key.label, value.label, ttl.label);
    form.onsubmit = async event => {
      event.preventDefault();
      let parsed;
      try { parsed = JSON.parse(value.input.value); } catch { message('变量值不是有效 JSON。', 'error'); return; }
      const type = Array.isArray(parsed) ? 'array' : parsed === null ? 'null' : typeof parsed === 'object' ? 'object' : typeof parsed === 'number' ? 'number' : typeof parsed === 'boolean' ? 'bool' : 'string';
      await runWorkflow(form, node, {namespace: 'web', key: key.input.value, type, value: parsed, ttl_seconds: Number(ttl.input.value)}, signal, refresh);
    };
  } else if (node.action === 'recording_trigger') {
    const source = element('select');
    source.required = true;
    for (const item of config.sources || []) source.add(new Option(item.id, item.id));
    const label = element('label');
    label.append(element('span', '', '摄像机'), source);
    form.append(label);
    form.onsubmit = async event => {
      event.preventDefault();
      await runWorkflow(form, node, {source: source.value}, signal, refresh);
    };
  } else {
    const payload = workflowInput('Director JSON');
    payload.input.value = '{"source":"","filter":"","action":"status"}';
    form.append(payload.label);
    form.onsubmit = async event => {
      event.preventDefault();
      let parsed;
      try { parsed = JSON.parse(payload.input.value); } catch { message('Director JSON 无效。', 'error'); return; }
      await runWorkflow(form, node, parsed, signal, refresh);
    };
  }
  const submit = element('button', 'primary', '触发动作');
  submit.type = 'submit';
  form.append(submit);
  return form;
}

async function runWorkflow(form, node, payload, signal, refresh) {
  const submit = form.querySelector('button[type=submit]');
  submit.disabled = true;
  try {
    const result = await workflowRequest('POST', {operation: 'trigger', event_id: workflowEventID(), node_id: node.id, payload}, signal);
    message(result.execution?.pending ? '工作流已排队，等待防抖窗口结束。' : '工作流动作已应用。', 'success');
    await refresh();
  } catch (error) {
    if (error.status === 401) return lock('编辑码已失效，请重新登录。');
    message(error.message || '工作流动作失败。', 'error');
  } finally {
    submit.disabled = false;
  }
}

async function renderWorkflow() {
  closeWorkflow();
  const controller = new AbortController();
  workflowSession = controller;
  const signal = controller.signal;
  const root = page;
  root.replaceChildren();
  root.append(row(element('h1', '', '自动化'), button('刷新', () => renderWorkflow(), 'quiet')),
    element('p', 'description', '通过同源认证 API 触发少量有界动作。每个事件有去重窗口，历史和载荷容量固定，核心媒体路径不执行脚本。'));
  const statusPanel = panel('工作流运行状态', '工作流服务按需创建，不启动后台定时器。');
  const commands = element('div', 'workflow-commands');
  const historyPanel = panel('最近执行', '只保留动作标识、结果和时间，不保留事件载荷。');
  const history = element('div', 'workflow-history');
  historyPanel.append(history);
  root.append(statusPanel, panel('受控动作', '选择动作并提交参数。外部 MQTT、RabbitMQ 和脚本入口仍需独立配置与权限。', commands), historyPanel);

  async function refresh() {
    try {
      const data = await workflowRequest('GET', undefined, signal);
      if (!root.isConnected) return;
      statusPanel.replaceChildren(element('h2', '', '工作流运行状态'), element('p', 'description', '待处理 ' + (data.pending || 0) + ' · 历史 ' + (data.history?.length || 0) + ' 条 · 事件去重 10 分钟 · 载荷上限 16 KiB'));
      commands.replaceChildren();
      for (const node of data.nodes || []) {
        const card = element('section', 'workflow-card');
        card.append(element('h3', '', node.id), element('p', 'description', node.enabled ? node.action : '当前版本不可用'));
        if (node.enabled) card.append(workflowCommandForm(node, signal, refresh));
        else card.append(element('p', 'hint', '该动作需要 Standard 版。'));
        commands.append(card);
      }
      history.replaceChildren();
      if (!data.history?.length) history.append(element('p', 'description', '尚无执行记录。'));
      for (const item of [...(data.history || [])].reverse()) {
        const state = item.success ? '成功' : '失败';
        history.append(element('p', item.success ? 'workflow-history-item' : 'workflow-history-item danger', item.node_id + ' · ' + state + ' · 尝试 ' + item.attempts + ' · ' + new Date(item.finished).toLocaleString('zh-CN', {hour12: false})));
      }
    } catch (error) {
      if (error.name === 'AbortError') return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      message(error.message || '工作流状态读取失败。', 'error');
    }
  }
  await refresh();
}
