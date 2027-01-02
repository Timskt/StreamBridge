'use strict';

let scriptStudioSession;
let scriptStudioDraft;

function closeScriptStudio(clear = false) {
  const source = document.querySelector('.studio-code textarea');
  if (source && scriptStudioDraft && !clear) {
    scriptStudioDraft.cursor = {start:source.selectionStart,end:source.selectionEnd,direction:source.selectionDirection,top:source.scrollTop};
  }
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

// Show the changed block with its real line numbers. Common prefix and suffix
// scans keep even a 2 KiB draft full of blank lines linear in size.
function scriptStudioComparison(revision, archived, draft, load) {
  const box = element('div', 'studio-comparison');
  box.tabIndex = -1;
  const title = '版本 ' + revision + ' 与当前编辑内容';
  box.append(element('h3','',title));
  if (archived === draft) {
    box.append(element('p','description','脚本内容一致。'));
    return box;
  }
  const before = archived.split('\n');
  const after = draft.split('\n');
  const count = Math.min(before.length,after.length);
  let start = 0;
  let end = 0;
  while (start < count && before[start] === after[start]) start++;
  while (end < count - start && before.at(-1-end) === after.at(-1-end)) end++;
  const changes = element('div','studio-diff');
  function change(lines, label, kind) {
    const modified = lines.slice(start, lines.length - end);
    const region = element('section', kind);
    const numbers = modified.length ? ' · 第 ' + (start+1) + (modified.length > 1 ? '–' + (lines.length-end) : '') + ' 行' : '';
    region.append(element('strong','',label + numbers),element('pre','',modified.length ? modified.join('\n') || '（空行）' : '（无内容）'));
    changes.append(region);
  }
  change(before,'版本 ' + revision,'studio-old');
  change(after,'当前编辑','studio-new');
  box.append(changes, button('只载入此脚本到草稿',load));
  return box;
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
  let views;
  let pendingFocus;
  // Replacing the selected script ends the lifetime of its history panels,
  // even when the studio itself stays open.
  let evidenceSession;
  signal.addEventListener('abort',()=>evidenceSession?.abort(),{once:true});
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
      views.show('studio-edit');
      source.focus();
      source.setSelectionRange(start, start + (lines[line - 1]?.length || 0));
      const target = source.previousElementSibling.children[line-1];
      if (target) source.scrollTop = Math.max(0,target.offsetTop - source.clientHeight/3);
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
      const target = pendingFocus || (previous?.isConnected ? previous : content.querySelector('select'));
      pendingFocus = undefined;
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
        scriptStudioDraft.sampleAt = previous.sampleAt;
        if (previous.step.script === selected.node.script) scriptStudioDraft.cursor = previous.cursor;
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
    const consumers = created ? [] : state.current.graphs.filter(item => item.nodes.some(node =>
      node.script_ref?.workflow === graph.id && node.script_ref.node === step.id));
    const active = consumers.filter(item => !item.paused);
    const options = items.map(({graph,node}, index) => [String(index), (graph.name || graph.id) + ' / ' + node.id]);
    if (created || selected < 0) options.unshift(['',created ? '新脚本草稿' : '本地草稿']);
    const picker = graphSelect(options, created || selected < 0 ? '' : String(selected), '选择脚本');
    const original = picker.value;
    async function select(item) {
      if (!item || !await discardChanges() || signal.aborted) { picker.value = original; return; }
      scriptStudioDraft = scriptStudioBuffer(state.current.revision, item.graph, item.node);
      draw();
      source.focus();
    }
    picker.onchange = () => select(items[picker.value]);
    const create = button('新建脚本', async () => {
      if (!await discardChanges() || signal.aborted) return;
      scriptStudioDraft = scriptStudioBuffer(state.current.revision);
      draw();
      content.querySelector('.studio-identity input')?.focus();
    });
    create.disabled = state.current.graphs.length >= 8;
    const revision = element('small','studio-revision');
    const publish = button(created ? '保存为暂停版本' : '发布修改', async () => {
      const affected = active.length ? '引用此脚本的运行中工作流也会更新 · ' + active.map(item => item.id).join('、') + '。' : '';
      if ((!graph.paused || active.length) && !await confirmAction('发布运行中的工作流', affected + '新事件将使用新脚本，正在执行的动作按原版本完成。', '发布修改', false)) return;
      run(async () => {
        validateGraph();
        const message = active.length ? '已发布，' + active.length + ' 个运行中的引用工作流将使用新脚本。' :
          graph.paused ? '已保存，工作流暂停中。' : '已发布，新事件使用新版本。';
        await commit('save', {graph}, message);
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
    const library = element('section','studio-library');
    const edit = element('section', 'studio-code');
    const debug = element('section','studio-debug');
    const records = element('section','studio-records');
    library.id = 'automation-studio-list';
    edit.id = 'automation-studio-edit';
    debug.id = 'automation-studio-debug';
    records.id = 'automation-studio-history';
    automationScrollRegion(library, '脚本库');
    automationScrollRegion(edit, '脚本编辑');
    automationScrollRegion(debug, '脚本隔离调试');
    views = automationViews(content,'脚本工作室视图', [['studio-edit','编辑'],['studio-list','脚本库'],['studio-debug','调试'],['studio-history','历史']],
      (_id,handle) => handle.scrollIntoView({block:'nearest'}));
    const outcome = element('div','studio-outcome');
    outcome.setAttribute('aria-live','polite');
    const comparison = element('div');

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
      comparison.replaceChildren();
      reflect();
    }

    if (created) edit.append(scriptStudioIdentity(graph, step, changed));
    else {
      const next = graph.nodes.find(item => item.id === step.next);
      const target = ['set_variable', 'collect_variable'].includes(next?.action) && next.payload?.key ?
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
    const clock = workflowSampleClock(buffer.sampleAt, value => {
      buffer.sampleAt = value;
      outcome.replaceChildren();
    });
    const editor = workflowScriptEditor(step, changed, template => {
      buffer.sample = sample.value = JSON.stringify(template.example(), null, 2);
    });
    source = editor.querySelector('textarea');
    source.rows = created ? 9 : 12;
    editor.querySelector('.workflow-code').after(scriptStudioCompletions(source));
    edit.append(editor);

    async function replaceDraft(text, title) {
      if (!await confirmAction(title, '只替换当前脚本正文，保留样本、触发方式和下游动作。发布后生效。','替换草稿') || signal.aborted) return;
      views.show('studio-edit');
      source.value = text;
      source.setSelectionRange(0,0);
      source.scrollTop = 0;
      source.oninput();
      pendingFocus = source;
      source.scrollIntoView({block:'nearest'});
    }
    const file = element('input');
    file.type = 'file';
    file.accept = '.txt,text/plain';
    file.hidden = true;
    file.setAttribute('aria-label','脚本文本文件');
    file.onchange = () => run(async () => {
      const chosen = file.files[0];
      file.value = '';
      if (!chosen) return;
      tell('');
      if (chosen.size > 2048) throw new Error('脚本文本最多 2048 字节。');
      let text;
      try { text = new TextDecoder('utf-8',{fatal:true}).decode(await chosen.arrayBuffer()); }
      catch { throw new Error('请选择 UTF-8 编码的脚本文本。'); }
      if (signal.aborted) return;
      if (!text.trim() || text.includes('\0')) throw new Error('请选择有效的脚本文本。');
      await replaceDraft(text,'导入脚本');
    });
    const duplicate = button('复制为新脚本',async () => {
      if (buffer.changed && !await confirmAction('复制为新脚本','新草稿只复制脚本正文和样本。将放弃当前草稿中的其他设置。','复制',false)) return;
      if (signal.aborted) return;
      const copy = scriptStudioBuffer(state.current.revision);
      copy.step.script = step.script;
      copy.graph.name = (graph.name || graph.id) + ' 副本';
      copy.sample = sample.value;
      copy.sampleAt = buffer.sampleAt;
      copy.changed = true;
      scriptStudioDraft = copy;
      draw();
      content.querySelector('.studio-identity input')?.focus();
    },'quiet');
    duplicate.disabled = create.disabled;
    library.append(element('h2','','我的脚本'));
    const list = element('div','studio-script-list');
    for (const [index,item] of items.entries()) {
      const entry = button('', () => select(item),'quiet');
      entry.append(element('strong','',item.graph.name || item.graph.id),element('small','',item.node.id + ' · ' + (item.graph.paused ? '暂停' : '启用')));
      if (!created && selected === index) entry.setAttribute('aria-current','true');
      list.append(entry);
    }
    if (!items.length) list.append(element('small','','保存后可在此切换脚本。'));
    const tools = element('div','studio-files');
    const saveFile = button('导出正文', () => {
      download(new Blob([source.value],{type:'text/plain;charset=utf-8'}), (created ? 'draft' : graph.id + '-' + step.id) + '.txt');
    },'quiet');
    tools.append(duplicate,button('导入正文',() => file.click(),'quiet'),saveFile,file);
    library.append(list,tools);
    if (consumers.length) {
      library.append(element('h3','','引用工作流'));
      for (const item of consumers) library.append(element('small','',item.id + (item.paused ? ' · 暂停' : ' · 启用')));
    }

    const test = mode => run(async () => {
      outcome.replaceChildren();
      if (new TextEncoder().encode(sample.value).length > 16384) throw new Error('样本超过 16 KiB。');
      let payload;
      try { payload = parseWorkflowJSON(sample.value); }
      catch (error) { throw error instanceof SyntaxError ? new Error('请检查样本 JSON 格式。') : error; }
      if (mode === 'simulate') validateGraph();
      const request = mode === 'debug' ? {step} : {graph};
      const result = await post({operation:mode, payload, sample_at:clock.read(), ...request});
      if (signal.aborted) return;
      const title = mode === 'debug' ? '单步调试' : '全图模拟';
      tell(title + (result.valid ? '通过' : '失败') + '，仅校验此次输入。', !result.valid);
      const failure = result.trace?.find(item => item.id === step.id && item.line);
      if (failure) locateLine(Number(workflowRevisionText(failure.line)));
      if (result.debug?.output) outcome.append(element('pre','workflow-script-output',JSON.stringify(result.debug.output,null,2)));
      outcome.append(renderWorkflowTrace(result.trace));
      outcome.append(element('small','','模拟时间 · ' + workflowClockStamp(result.sample_at)));
      if (debug.clientHeight < debug.scrollHeight) revealCanvasControl(debug, outcome.firstElementChild);
      else if (automationCompact.matches) outcome.scrollIntoView({block:'nearest'});
    });
    const scope = element('div','studio-scope');
    const actionNames = graph.nodes.map(node => node.action_ref?.action || node.action).filter(Boolean);
    const actionsInGraph = [...new Set(actionNames.map(name => workflowActionLabels[name] || name))];
    scope.append(element('h2','','执行范围'),
      row(element('small','','自动触发'),element('strong','',workflowTriggerMode(graph) === 'http' ? '关闭' : workflowOrigins[workflowTriggerMode(graph)])),
      element('small','','脚本只计算字段。每段最多 8 个字段、64 个操作、50 ms。'));
    if (!created && actionsInGraph.length) scope.append(element('small','','工作流动作 · ' + actionsInGraph.join('、')));
    debug.append(scope,element('h2','','隔离调试'),clock.tools,graphField('样本事件 JSON',sample),
      row(button('单步调试', () => test('debug')),button('全图模拟', () => test('simulate'))),
      element('small','','单步从当前脚本开始，全图从入口开始。模拟时跳过写入与设备动作。'),outcome);
    const history = element('details','studio-history');
    history.append(element('summary','','工作流版本历史 · ' + state.versions.length),comparison);
    if (!state.versions.length) history.append(element('small','','下一次保存后可查看旧版本。'));
    for (const version of state.versions) {
      const id = workflowRevisionText(version.revision);
      const compare = button('对比版本 ' + id, () => run(async () => {
        comparison.replaceChildren();
        const query = new URLSearchParams({script_revision:id,workflow:graph.id,step:step.id});
        const archived = await workflowRequest('GET', undefined, signal, path + '?' + query);
        if (signal.aborted) return;
        tell('');
        const result = scriptStudioComparison(id, archived.script, source.value, () => run(async () => {
          tell('');
          await replaceDraft(archived.script,'载入版本 ' + id + ' 的脚本');
        }));
        comparison.replaceChildren(result);
        result.scrollIntoView({block:'nearest'});
        pendingFocus = result;
      }));
      const restore = button('恢复版本 ' + id, () => run(async () => {
        const command = await confirmWorkflowRestore(path, signal, buffer.revision, version.revision, scriptStudioDirty(), '恢复全部工作流', '恢复全部工作流');
        if (!command) { tell(''); return; }
        await commit('restore',command,'全部工作流已恢复。');
      }),'quiet');
      restore.disabled = stale;
      const entry = row(element('time','',new Date(version.saved).toLocaleString()));
      if (!created) entry.append(compare);
      entry.append(restore);
      history.append(entry);
    }
    reflect();
    layout.append(library,edit,debug);
    evidenceSession?.abort();
    evidenceSession = undefined;
    if (!created) {
      evidenceSession = new AbortController();
      records.append(scriptStudioEvidence(graph, run, evidenceSession.signal, tell));
    }
    records.append(history);
    content.replaceChildren(toolbar,views.navigation,layout,records);
    if (buffer.cursor) {
      const {start,end,direction,top} = buffer.cursor;
      source.setSelectionRange(start,end,direction);
      source.scrollTop = top;
    }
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
  const binding = graphSelect([['','仅输出计算结果'], ...variableScopeOptions().map(([name]) =>
    [name, variableScopeLabels[name] ? '写入' + variableScopeLabels[name] + '变量 · ' + name : '写入变量 · ' + name])], graph.nodes[1]?.payload.namespace,'输出方式');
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
  identity.append(graphField('输出方式',binding),output,workflowRetentionFields(graph,changed));
  return identity;
}

function scriptStudioEvidence(graph, run, signal, tell) {
  const area = element('details','studio-history studio-evidence');
  const heading = element('summary','','最近执行与隔离回放');
  const body = element('div','studio-evidence-body');
  const scope = workflowHistoryScope(signal);
  automationScrollRegion(body, '脚本执行记录');
  const empty = element('p','description','此工作流暂无执行记录。');
  const updateRows = automationRecords(body, ({item}) => workflowExecutionKey(item), ({item,sample}, existing) => {
    const entry = existing || element('details');
    if (!existing) {
      const labels = [item.event_id || item.record_id, workflowOrigins[item.origin], item.success ? '成功' : '失败',
        '版本 ' + item.revision, new Date(item.finished).toLocaleTimeString()];
      entry.append(element('summary',item.success ? '' : 'danger',labels.filter(Boolean).join(' · ')),renderWorkflowTrace(item.trace));
      if (item.record_id) entry.append(element('small','workflow-history-event'));
    }
    if (item.record_id) entry.querySelector('.workflow-history-event').textContent = workflowArchiveLabel(item);
    syncReplayControls(entry, sample, signal);
    return entry;
  });
  let evidence = {};
  function draw() {
    const entries = workflowEvidenceRows(evidence,scope.select.value,graph.id).slice(0,12);
    if (entries.length) empty.remove();
    updateRows(entries);
    if (!entries.length) body.append(empty);
  }
  scope.select.onchange = draw;
  const refresh = async () => {
    const data = await workflowRequest('GET', undefined, signal);
    if (signal.aborted) return;
    tell('');
    evidence = data;
    scope.refresh(data,graph.id);
    draw();
  };
  area.ontoggle = () => { if (area.open && !body.childElementCount) run(refresh); };
  const reload = button('刷新执行记录', () => run(refresh), 'quiet');
  const controls = element('div','studio-evidence-controls');
  controls.append(scope.field,reload);
  area.append(heading,controls,scope.status,body);
  return area;
}
