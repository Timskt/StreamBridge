'use strict';

let scriptStudioSession;
let scriptStudioDraft;

function closeScriptStudio(clear = false) {
  scriptStudioSession?.abort();
  scriptStudioSession = undefined;
  if (clear) scriptStudioDraft = undefined;
}

function scriptStudioDirty() {
  return Boolean(scriptStudioDraft?.changed);
}

// Retain one draft in memory while navigating within this sign-in. Event
// samples never become part of the saved graph.
function scriptStudioBuffer(revision, graph, node) {
  const template = node ? Object.values(scriptTemplates).find(item => item.source === node.script) : scriptTemplates.temperature;
  const step = node ? {...node} : {id:'calculate', script:template.source};
  const draft = graph ? {...graph, nodes:graph.nodes.map(item => item === node ? step : item)} :
    {id:'', name:'温度看板', paused:true, entry:step.id, nodes:[step]};
  return {revision, graph:draft, step, created:!graph, changed:false, sample:JSON.stringify(template?.example() || {}, null, 2)};
}

function scriptStudioCompletions(input) {
  const panel = element('div', 'studio-completions');
  panel.setAttribute('role', 'group');
  panel.setAttribute('aria-label', '表达式补全');
  const expressions = [
    ['read("/temperature")','读取字段'], ['exists("/value")','字段存在'], ['fresh("/at", 60)','检查时效'],
    ['round(0, 1)','四舍五入'], ['text(0)','转为文字'], ['choose(true, "是", "否")','条件选择']
  ];
  const insert = button('表达式补全', () => {
    if (panel.childElementCount) panel.replaceChildren();
    else suggest(true);
  }, 'quiet');
  function suggest(explicit = false) {
    panel.replaceChildren();
    const before = input.value.slice(0, input.selectionStart);
    const word = before.match(/[a-zA-Z_]+$/)?.[0] || '';
    const lineStart = before.lastIndexOf('\n') + 1;
    if (!explicit && (!word || !before.slice(lineStart).includes('='))) return;
    const fields = Array.from(before.slice(0, lineStart).matchAll(/^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=/gm), match => match[1]);
    const options = [...expressions, ...fields.map(field => [field,'已计算字段'])];
    for (const [value, description] of options.filter(([name]) => name.startsWith(word)).slice(0, 8)) {
      const complete = button('', () => {
        const start = input.selectionStart - word.length;
        if (input.value.length - (input.selectionEnd - start) + value.length > input.maxLength) return;
        input.setRangeText(value, start, input.selectionEnd, 'end');
        input.oninput();
        panel.replaceChildren();
        input.focus();
      }, 'quiet');
      complete.append(element('code','',value),element('small','',description));
      panel.append(complete);
    }
  }
  input.addEventListener('input', event => { if (!event.isComposing) suggest(); });
  input.addEventListener('click', () => panel.replaceChildren());
  input.addEventListener('keydown', event => {
    if (event.isComposing) return;
    if (event.ctrlKey && event.code === 'Space') {
      event.preventDefault();
      suggest(true);
    } else if (event.key === 'ArrowDown' && panel.firstChild) {
      event.preventDefault();
      panel.firstChild.focus();
    } else if (['ArrowLeft','ArrowRight','ArrowUp','Escape','Home','End'].includes(event.key)) panel.replaceChildren();
  });
  panel.onkeydown = event => {
    if (event.key === 'Escape') {
      panel.replaceChildren();
      input.focus();
    }
  };
  const group = element('div', 'studio-insert');
  group.append(insert,panel);
  return group;
}

function renderScriptStudio() {
  const path = '/api/workflow/graphs';
  scriptStudioSession = new AbortController();
  const {signal} = scriptStudioSession;
  const shell = element('div', 'script-studio');
  const content = element('div', 'studio-body');
  const notice = element('div', 'studio-notice');
  notice.setAttribute('role', 'status');
  const reload = button('重新读取', async () => {
    if (!await discardChanges()) return;
    run(() => load(scriptStudioDraft?.graph.id, scriptStudioDraft?.step.id));
  },'quiet');
  shell.append(row(element('h1','','脚本工作室'),reload),notice,content);
  page.append(shell);
  let state;
  let busy = false;
  let source;
  const post = data => workflowRequest('POST', data, signal, path);
  const discardChanges = () => !scriptStudioDirty() || confirmAction('放弃草稿', '这会丢弃当前脚本和样本的编辑。', '放弃草稿');

  function tell(value, failed = false) {
    notice.classList.toggle('danger', failed);
    notice.textContent = value;
  }

  function locateLine(line) {
    if (!line || !source) return;
    notice.append(button('定位第 ' + line + ' 行', () => {
      const lines = source.value.split('\n');
      const start = lines.slice(0, line - 1).reduce((offset, value) => offset + value.length + 1, 0);
      source.focus();
      source.setSelectionRange(start, start + (lines[line - 1]?.length || 0));
    },'quiet'));
  }

  async function run(action) {
    if (busy || signal.aborted) return;
    busy = true;
    const previous = document.activeElement;
    shell.inert = true;
    shell.setAttribute('aria-busy','true');
    tell('正在处理…');
    try {
      await action();
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) { lock('编辑码已失效，请重新登录。'); return; }
      tell(error.status === 409 ? '工作流版本已变化，草稿已保留。请复制修改内容后重新读取。' : error.message, true);
      locateLine(Number(error.message.match(/第 (\d+) 行/)?.[1]));
    } finally {
      busy = false;
      shell.inert = false;
      shell.removeAttribute('aria-busy');
      const target = previous?.isConnected ? previous : content.querySelector('select');
      if (target && document.activeElement === document.body) target.focus({preventScroll:true});
    }
  }

  function scripts() {
    return state.current.graphs.flatMap(graph => graph.nodes.filter(node => node.script).map(node => ({graph,node})));
  }

  async function load(id, stepID, retain = false) {
    state = await workflowRequest('GET', undefined, signal, path);
    if (signal.aborted) return;
    state.current.graphs ||= [];
    if (!retain || !scriptStudioDirty()) {
      const items = scripts();
      const selected = items.find(item => item.graph.id === id && item.node.id === stepID) || items[0];
      const previous = scriptStudioDraft;
      scriptStudioDraft = scriptStudioBuffer(state.current.revision, selected?.graph, selected?.node);
      if (selected && previous?.graph.id === selected.graph.id && previous.step.id === selected.node.id && !previous.changed) {
        scriptStudioDraft.sample = previous.sample;
      }
    }
    draw();
  }

  function draw() {
    const buffer = scriptStudioDraft;
    const {graph,step,created} = buffer;
    const stale = workflowRevisionText(buffer.revision) !== workflowRevisionText(state.current.revision);
    const items = scripts();
    const selected = items.findIndex(item => item.graph.id === graph.id && item.node.id === step.id);
    const options = items.map(({graph,node}, index) => [String(index), (graph.name || graph.id) + ' / ' + node.id]);
    if (created || selected < 0) options.unshift(['',created ? '新脚本草稿' : '本地草稿']);
    const picker = graphSelect(options, created || selected < 0 ? '' : String(selected), '选择脚本');
    const original = picker.value;
    picker.onchange = async () => {
      const item = items[picker.value];
      if (!item || !await discardChanges() || signal.aborted) { picker.value = original; return; }
      scriptStudioDraft = scriptStudioBuffer(state.current.revision, item.graph, item.node);
      draw();
      content.querySelector('select').focus();
    };
    const create = button('新建脚本', async () => {
      if (!await discardChanges() || signal.aborted) return;
      scriptStudioDraft = scriptStudioBuffer(state.current.revision);
      draw();
      content.querySelector('.studio-identity input')?.focus();
    });
    create.disabled = state.current.graphs.length >= 8;
    const revision = element('small','studio-revision');
    const publish = button(created ? '保存为暂停版本' : '发布修改', async () => {
      if (!graph.paused && !await confirmAction('发布运行中的工作流', '新事件将使用新脚本，正在执行的动作按原版本完成。', '发布修改', false)) return;
      run(async () => {
        validateGraph();
        await commit('save', {graph}, graph.paused ? '已保存，工作流暂停中。' : '已发布，新事件使用新版本。');
      });
    },'primary');
    const toggle = button(graph.paused ? '启用工作流' : '暂停工作流', async () => {
      const action = graph.paused ? '启用' : '暂停';
      if (!await confirmAction(action + '工作流', action + '整个工作流 ' + graph.id + '？已开始的动作会继续执行。', action, false)) return;
      run(() => commit(graph.paused ? 'resume' : 'pause', {id:graph.id}, '工作流已' + action + '。'));
    });
    const open = button('打开工作流', () => openWorkflowReference(graph.id,step.id), 'quiet');
    const pickerRow = row(picker,create,revision);
    pickerRow.classList.add('studio-selection');
    const actions = row(publish);
    if (!created) actions.prepend(open,toggle);
    const toolbar = row(pickerRow,actions);
    toolbar.classList.add('studio-toolbar');
    const layout = element('div', 'studio-layout');
    const edit = element('section', 'studio-code');
    const debug = element('section','studio-debug');
    const outcome = element('div','studio-outcome');
    outcome.setAttribute('aria-live','polite');

    function validateGraph() {
      if (!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,47}$/.test(graph.id)) throw new Error('工作流 ID 以字母或数字开头，限 48 个字母、数字、点、短横线和下划线。');
      if (created && state.current.graphs.some(item => item.id === graph.id)) throw new Error('工作流 ID 已存在，请填写另一个 ID。');
    }

    async function commit(operation, command, message) {
      await post({operation, revision:buffer.revision, ...command});
      if (signal.aborted) return;
      buffer.changed = false;
      await load(graph.id, step.id);
      if (!signal.aborted) tell(message);
    }

    function reflect() {
      revision.textContent = [stale ? '版本冲突' : created ? '草稿' : graph.paused ? '已暂停' : '已启用',
        '版本 ' + workflowRevisionText(buffer.revision), buffer.changed && '未保存'].filter(Boolean).join(' · ');
      publish.disabled = stale || (!created && !buffer.changed) || (created && state.current.graphs.length >= 8);
      toggle.disabled = stale || buffer.changed;
      open.disabled = stale;
    }

    function changed() {
      buffer.changed = true;
      notice.replaceChildren();
      outcome.replaceChildren();
      reflect();
    }

    if (created) edit.append(scriptStudioIdentity(graph, step, changed));
    else {
      const next = graph.nodes.find(item => item.id === step.next);
      const target = next?.action === 'set_variable' && next.payload?.key ?
        (next.payload.namespace || 'web') + ':' + next.payload.key : next?.id || '结束';
      edit.append(row(element('h2','',graph.id + ' / ' + step.id), element('small','','下一步 · ' + target)));
    }
    const sample = element('textarea');
    sample.rows = 6;
    sample.maxLength = 16384;
    sample.spellcheck = false;
    sample.autocomplete = 'off';
    sample.value = buffer.sample;
    sample.oninput = () => { buffer.sample = sample.value; outcome.replaceChildren(); };
    const editor = workflowScriptEditor(step, changed, template => {
      buffer.sample = sample.value = JSON.stringify(template.example(), null, 2);
    });
    source = editor.querySelector('textarea');
    source.rows = 9;
    editor.querySelector('.workflow-code').after(scriptStudioCompletions(source));
    edit.append(editor,element('small','studio-limits','每段最多 8 个字段、64 个操作、50 ms。使用 Ctrl + 空格查看补全。'));

    const test = mode => run(async () => {
      outcome.replaceChildren();
      if (new TextEncoder().encode(sample.value).length > 16384) throw new Error('样本超过 16 KiB。');
      let payload;
      try { payload = parseWorkflowJSON(sample.value); }
      catch (error) { throw error instanceof SyntaxError ? new Error('请检查样本 JSON 格式。') : error; }
      if (mode === 'simulate') validateGraph();
      const request = mode === 'debug' ? {step} : {graph};
      const result = await post({operation:mode, payload, ...request});
      if (signal.aborted) return;
      const title = mode === 'debug' ? '单步调试' : '全图模拟';
      tell(title + (result.valid ? '通过' : '失败') + '，仅校验此次输入。', !result.valid);
      const failure = result.trace?.find(item => item.id === step.id && item.line);
      if (failure) locateLine(Number(workflowRevisionText(failure.line)));
      if (result.debug?.output) outcome.append(element('pre','workflow-script-output',JSON.stringify(result.debug.output,null,2)));
      outcome.append(renderWorkflowTrace(result.trace));
      if (matchMedia('(max-width: 850px)').matches) outcome.scrollIntoView({block:'nearest'});
    });
    debug.append(element('h2','','隔离调试'),graphField('样本事件 JSON',sample),
      row(button('单步调试', () => test('debug')),button('全图模拟', () => test('simulate'))),
      element('small','','单步从当前脚本开始，全图从入口开始。模拟时跳过写入与设备动作。'),outcome);
    const history = element('details','studio-history');
    history.append(element('summary','','工作流版本历史 · ' + state.versions.length));
    for (const version of state.versions) {
      const id = workflowRevisionText(version.revision);
      const restore = button('恢复版本 ' + id, async () => {
        const warning = buffer.changed ? '当前脚本草稿会被清除。' : '';
        if (!await confirmAction('恢复全部工作流', '恢复版本 ' + id + ' 的全部工作流和暂停状态，并生成新版本。' + warning,'恢复全部工作流')) return;
        run(() => commit('restore',{restore_revision:version.revision},'全部工作流已恢复。'));
      });
      restore.disabled = stale;
      history.append(row(element('time','',new Date(version.saved).toLocaleString()),restore));
    }
    reflect();
    layout.append(edit, debug);
    content.replaceChildren(toolbar,layout);
    if (!created) content.append(scriptStudioEvidence(graph, run, signal, tell));
    content.append(history);
    if (stale) tell('服务器版本已变化，已保留当前草稿。请复制修改内容后重新读取。', true);
    else if (created && state.current.graphs.length >= 8) tell('已有 8 个工作流。请在工作流页为现有工作流添加脚本。', true);
    else tell('');
  }
  run(() => load(scriptStudioDraft?.graph.id, scriptStudioDraft?.step.id, true));
}

function scriptStudioIdentity(graph, step, changed) {
  const identity = element('div','studio-identity grid');
  identity.append(graphText('工作流 ID', graph.id, value => { graph.id = value; changed(); }, {maxLength:48, placeholder:'如 meter'}),
    graphText('工作流名称', graph.name, value => { graph.name = value; changed(); }, {maxLength:120}));
  const binding = graphSelect([['','仅输出计算结果'],['web','写入通用变量 · web'],['camera','写入摄像机变量 · camera'],
    ['business','写入业务变量 · business']], graph.nodes[1]?.payload.namespace,'输出方式');
  const output = element('div', 'studio-binding');
  function renderBinding() {
    output.replaceChildren();
    const payload = graph.nodes[1]?.payload;
    if (!payload) return;
    output.append(graphText('变量名',payload.key,value => { payload.key = value; changed(); }),
      graphText('有效期（秒）',payload.ttl_seconds,value => { payload.ttl_seconds = Number(value); changed(); },{type:'number',min:1,max:86400}),
      element('small','','将 /label 输出为字符串。'));
  }
  binding.onchange = () => {
    if (binding.value) {
      step.next = 'write';
      const payload = graph.nodes[1]?.payload || {key:'display.temperature',type:'string',ttl_seconds:60};
      payload.namespace = binding.value;
      graph.nodes[1] = {id:'write', action:'set_variable', value_path:'/label', payload};
    } else {
      graph.nodes.length = 1;
      delete step.next;
    }
    renderBinding();
    changed();
  };
  renderBinding();
  identity.append(graphField('输出方式',binding),
    graphText('回放保留（秒）',graph.replay_ttl_seconds || 0,value => { graph.replay_ttl_seconds = Number(value); changed(); },{type:'number',min:0,max:600}),output);
  return identity;
}

function scriptStudioEvidence(graph, run, signal, tell) {
  const area = element('details','studio-history studio-evidence');
  const heading = element('summary','','最近执行与隔离回放');
  const body = element('div','studio-evidence-body');
  body.setAttribute('aria-live','polite');
  const refresh = async () => {
    const data = await workflowRequest('GET', undefined, signal);
    if (signal.aborted) return;
    tell('');
    const entries = (data.history || []).filter(item => item.node_id === 'graph.' + graph.id).slice(-12).reverse();
    body.replaceChildren();
    if (!entries.length) body.append(element('p','description','此工作流暂无执行记录。'));
    for (const item of entries) {
      const entry = element('details');
      const labels = [item.event_id, workflowOrigins[item.origin], item.success ? '成功' : '失败',
        '版本 ' + item.revision, new Date(item.finished).toLocaleTimeString()];
      entry.append(element('summary',item.success ? '' : 'danger',labels.filter(Boolean).join(' · ')),renderWorkflowTrace(item.trace));
      const sample = data.replays?.find(ref => ref.id === graph.id && ref.revision === item.revision && ref.event_id === item.event_id && ref.at === (item.received || item.started));
      if (sample) entry.append(workflowReplayControls(sample,signal));
      body.append(entry);
    }
  };
  area.ontoggle = () => { if (area.open && !body.childElementCount) run(refresh); };
  const reload = button('刷新执行记录', () => run(refresh), 'quiet');
  area.append(heading,reload,body);
  return area;
}
