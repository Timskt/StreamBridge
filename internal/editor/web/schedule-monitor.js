'use strict';

const scheduleMonitorStates = {
  active: '运行中', waiting: '等待', paused: '已暂停', problem: '需关注', finished: '已结束', unknown: '状态未取回'
};
const scheduleMonitorEvents = {
  appearance_trigger: '手动触发', appearance_cancel: '结束当前出现', appearance_pause: '暂停调度',
  appearance_resume: '恢复调度', appearance_skip_next: '跳过下一次', appearance_undo_skip: '撤销跳过'
};
const scheduleMonitorActions = {
  trigger: ['立即执行', '立即触发此规则，仍受时段、防抖和冷却约束。'],
  cancel: ['结束当前出现', '结束本次出现，按导演仲裁恢复底层画面。'],
  pause: ['暂停调度', '立即撤下本规则的画面或待执行动作。暂停期间的时点不补播。'],
  resume: ['恢复调度', '从当前时点重新检查条件和后续时点。暂停期间的时点不补播。'],
  skip_next: ['跳过下一次', '跳过下一次满足条件的触发，不改变当前画面。'],
  undo_skip: ['撤销跳过', '恢复下一次符合条件的触发。']
};
let scheduleMonitorController;
let scheduleMonitorView = {};

function closeScheduleMonitor() {
  scheduleMonitorController?.abort();
  scheduleMonitorController = undefined;
}

function resetScheduleMonitor() {
  closeScheduleMonitor();
  scheduleMonitorView = {};
}

async function scheduleRequest(signal, read) {
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal.aborted) abort();
  else signal.addEventListener('abort', abort, {once:true});
  let expired = false;
  const timer = setTimeout(() => { expired = true; abort(); }, 5000);
  try {
    return await read(controller.signal);
  } catch (error) {
    if (expired) throw new Error('等待网关响应超时，请刷新状态后重试。');
    throw error;
  } finally {
    clearTimeout(timer);
    signal.removeEventListener('abort', abort);
  }
}

function scheduleMonitorRules() {
  const templates = new Map(config.filters.map((filter, index) => [filter.id, {filter, index}]));
  const branches = new Map();
  for (const [sourceIndex, source] of config.sources.entries()) {
    if (source.disabled || !source.id) continue;
    for (const [key, branch] of appearanceBranches(source, templates)) {
      branches.set(key, {source:branch.sourceID, sourceIndex, filter:branch.filterID, template:branch.filter.id,
        outputs:branch.labels, entries:[]});
    }
  }
  for (const [key, branch] of branches) {
    const {filter, index} = templates.get(branch.template);
    branch.hasFaults = filter.director_scenes?.some(scene => scene.trigger_alerts?.length);
    function add(rule, title, scope, video, kind, scene, layerIndex, priority) {
      if (!rule?.id) return;
      branch.entries.push({rule, title, scope, video, priority, branch, key: key + '/' + rule.id,
        open: () => {
          sourceIndex = branch.sourceIndex;
          directorSourceID = config.sources[sourceIndex]?.id || '';
          openAppearanceReference(index, kind, scene, layerIndex, rule.id);
          const editor = [...page.querySelectorAll('.appearance-editor[open]')].find(details =>
            details.querySelector('[data-field=id]')?.value === rule.id);
          editor?.querySelector('summary')?.focus();
        }});
    }
    function layers(items, kind, scene, scope, priority) {
      items?.forEach((layer, layerIndex) => {
        if (!layer.disabled) add(layer.appearance, layer.name || layer.file || layerTypes[layer.type] || layer.type,
          scope, layer.type === 'video', kind, scene, layerIndex, priority);
      });
    }
    add(filter.appearance, filter.id, '模板', appearanceVideo(filter.layers || []) ||
      (filter.scenes || []).some(scene => appearanceVideo(scene.layers || [])), 'base');
    layers(filter.layers, 'base', null, '基础图层');
    filter.scenes?.forEach((scene, i) => {
      if (!scene.disabled) layers(scene.layers, 'schedule', i, scene.name || '定时场景 ' + (i + 1));
    });
    filter.director_scenes?.forEach(scene => {
      const title = scene.name || scene.id;
      add(scene.appearance, title, '场景', appearanceVideo(scene.layers || []), 'director', scene, null, scene.priority || 0);
      layers(scene.layers, 'director', scene, title, scene.priority || 0);
    });
    if (!branch.entries.length) branches.delete(key);
  }
  return [...branches.values()];
}

function scheduleClock(seconds) {
  const whole = Math.max(0, Math.ceil(seconds));
  const parts = [Math.floor(whole / 3600), Math.floor(whole / 60) % 60, whole % 60];
  return parts.map(value => String(value).padStart(2, '0')).join(':');
}

function scheduleMonitorGroup(entry) {
  const state = entry.status;
  if (entry.branch.error || state?.live_duration?.checkpoint === 'unavailable' || state?.history?.checkpoint === 'unavailable' ||
      ['retrying', 'standby'].includes(state?.output) || ['rejected','startup_timeout'].includes(state?.reason)) return 'problem';
  if (!state) return 'unknown';
  if (state.state === 'active' && !['gated', 'idle', 'starting', 'waiting_keyframe', 'queued'].includes(state.output)) return 'active';
  if (state.state === 'paused' || state.state === 'finished') return state.state;
  return 'waiting';
}

function scheduleMonitorStatus(entry, at, compact = false) {
  const state = entry.status;
  if (entry.branch.error) return '无法读取状态';
  if (!state) return scheduleMonitorStates.unknown;
  if (state.live_duration?.checkpoint === 'unavailable') return '无法保存续计状态';
  if (state.history?.checkpoint === 'unavailable') return '无法保存规则历史';
  if (state.state === 'active' && state.output) return appearanceStates[state.output] || state.output;
  if (state.state === 'waiting') {
    if (state.window_start && Date.parse(state.window_start) > at) return '时段外';
    if (state.mode === 'variable') return '等待条件';
    if (state.mode === 'live_duration' && state.live_duration?.pause_reason) {
      if (compact && state.live_duration.pause_reason === 'no_live_output') return '暂无直播输出';
      return liveAppearancePause[state.live_duration.pause_reason] || '等待有效出流';
    }
    if (state.mode === 'live_start') return '等待开播首帧';
    if (state.mode === 'after_playback') return '等待视频播完';
    if (state.mode === 'manual') return '等待手动执行';
    if (state.mode === 'event') return '等待事件';
  }
  return appearanceStates[state.state] || state.state;
}

function scheduleMonitorTime(entry, at) {
  const state = entry.status;
  if (!state || entry.branch.error || state.state === 'paused') return ['—',''];
  if (state.expires_at) return ['剩余 ' + scheduleClock((Date.parse(state.expires_at) - at) / 1000), appearanceTime(state.expires_at) + ' 到期'];
  const live = state.live_duration;
  if (live?.remaining_seconds != null) {
    const flow = live.pause_reason ? 0 : Math.min(3, Math.max(0, (at - entry.branch.clock.at) / 1000));
    return ['还需 ' + scheduleClock(live.remaining_seconds - flow), '有效出流'];
  }
  const next = state.next_at || (state.window_start && Date.parse(state.window_start) > at ? state.window_start : state.cooldown_until);
  if (next) return [appearanceTime(next), state.skip_next ? '届时跳过' : scheduleClock((Date.parse(next) - at) / 1000) + ' 后'];
  return ['—',''];
}

function renderScheduleMonitor() {
  const controller = scheduleMonitorController = new AbortController();
  const {signal} = controller;
  const view = scheduleMonitorView;
  const branches = scheduleMonitorRules();
  const sources = new Map(branches.map(branch => [branch.source, config.sources[branch.sourceIndex].name || branch.source]));
  const snapshotAt = branch => branch.clock ? branch.clock.at + Math.max(0, performance.now() - branch.clock.received) : Date.now();
  const narrow = matchMedia('(max-width: 1060px)');
  let group = [], entries = [], selected, detailNodes, simulation, reading, busy, timer, ticker, cursor = 0;
  let visible = [], detailOpen = false, listScroll = 0;
  const progress = element('p', 'schedule-message');
  progress.setAttribute('role', 'status');
  const heading = element('div', 'schedule-heading');
  const title = element('div');
  title.append(element('h1', '', '调度监控'), element('p', 'description', '查看图层、模板和场景的出现规则及实际执行结果。'));
  const refresh = button('立即刷新', () => { stopReading(); draw(); void poll(); });
  const topSimulate = button('模拟时间', () => {
    if (simulation) return simulation.focus();
    if (!selected) return;
    simulation = renderScheduleSimulation(selected, signal, closeSimulation);
    document.body.append(simulation.dialog);
    simulation.dialog.showModal();
    simulation.focus();
  }, 'primary');
  const headerActions = row(refresh);
  if (!readOnlyMode) headerActions.append(topSimulate);
  heading.append(title, headerActions);
  page.append(heading);
  if (!branches.length) {
    const empty = element('section', 'panel schedule-empty');
    empty.append(element('h2', '', '当前没有运行调度'),
      element('p', 'description', '将带有出现规则的模板分配给至少一个启用的输出，保存并应用。'));
    if (!readOnlyMode) empty.append(button('打开滤镜模板', () => navigate('filters'), 'quiet'));
    refresh.hidden = topSimulate.hidden = true;
    page.append(empty);
    return;
  }

  const source = element('select');
  for (const [id, name] of sources) source.add(new Option(name === id ? id : name + ' · ' + id, id));
  source.value = sources.has(view.source) ? view.source : sources.has(config.sources[sourceIndex]?.id) ? config.sources[sourceIndex].id : sources.keys().next().value;
  view.source = source.value;
  const state = element('select');
  state.add(new Option('全部状态', ''));
  for (const [id, title] of Object.entries(scheduleMonitorStates)) state.add(new Option(title, id));
  state.value = view.state || '';
  const search = element('input');
  Object.assign(search, {type:'search', placeholder:'规则 ID、图层或模板', value:view.search || '', maxLength:120});
  const labeled = (name, node) => {
    const label = element('label');
    label.append(element('span', '', name), node);
    return label;
  };
  const toolbar = element('div', 'schedule-toolbar');
  toolbar.append(labeled('来源 / 频道', source), labeled('状态', state), labeled('搜索规则', search));
  const summaries = element('div', 'schedule-summaries');
  const counters = new Map();
  for (const id of ['active', 'waiting', 'paused', 'problem']) {
    const label = element('span', '', scheduleMonitorStates[id]);
    const count = element('strong');
    const control = button('', () => { state.value = state.value === id ? '' : id; applyFilters(); });
    control.append(label, count);
    counters.set(id, {control, count});
    summaries.append(control);
  }
  const board = element('div', 'schedule-board');
  const list = element('section', 'panel schedule-list');
  list.setAttribute('aria-label', '规则列表');
  const rows = element('div', 'schedule-rows');
  const columns = element('div', 'schedule-columns');
  columns.setAttribute('aria-hidden', 'true');
  for (const caption of ['规则', '状态', '下次触发 / 剩余', '今日次数']) columns.append(element('span', '', caption));
  const results = element('p', 'schedule-results');
  const more = button('显示更多', () => { view.limit = (view.limit || 40) + 40; draw(); });
  const detail = element('aside', 'panel schedule-detail');
  detail.setAttribute('aria-label', '规则详情');
  const back = button('返回规则列表', () => returnToList(), 'quiet schedule-back');
  back.setAttribute('aria-keyshortcuts', 'Escape');
  const configState = element('p', 'schedule-pending');
  list.append(columns, rows, row(results, more));
  board.append(list, detail);
  page.append(toolbar, summaries, configState, progress, board);

  function closeSimulation() {
    simulation?.close();
    simulation = undefined;
  }

  function note(message, error = false) {
    progress.textContent = message;
    progress.classList.toggle('danger', error);
    progress.hidden = !message;
  }

  function text(node, value) {
    if (node.textContent !== value) node.textContent = value;
  }

  function entryRow(entry) {
    const control = button('', () => {
      choose(entry);
      detailOpen = true;
      if (!narrow.matches) return;
      listScroll = window.scrollY;
      showNarrowView();
      heading.scrollIntoView({block:'start', behavior:'instant'});
      detail.querySelector('h2')?.focus({preventScroll:true});
    });
    control.dataset.rule = entry.rule.id;
    const name = element('span', 'schedule-identity');
    const small = element('small', '', entry.branch.template + ' · ' + entry.rule.id);
    name.append(element('strong', '', entry.title), small);
    const badge = element('span', 'schedule-badge');
    const time = element('span', 'schedule-when');
    const when = element('strong');
    const remaining = element('small');
    time.append(when, remaining);
    const count = element('span', 'schedule-count');
    control.append(name, badge, time, count);
    entry.nodes = {control, badge, when, remaining, count};
    return control;
  }

  function replaceDetail() {
    if (!selected) {
      detail.replaceChildren(back, element('h2', '', '规则详情'), element('p', 'description', '选择一条规则查看原因、覆盖范围和历史。'));
      detailNodes = undefined;
      return;
    }
    const entry = selected;
    const heading = element('h2', '', entry.title);
    heading.tabIndex = -1;
    const subtitle = element('p', 'description', [entry.rule.id, entry.scope, entry.branch.template].join(' · '));
    const facts = element('dl', 'schedule-facts');
    function item(key, value = '') {
      const node = element('dd', '', value);
      facts.append(element('dt', '', key), node);
      return node;
    }
    const mode = appearanceModes[entry.rule.mode] || entry.rule.mode;
    item('触发方式', mode);
    if (entry.priority != null) item('场景优先级', String(entry.priority));
    if (entry.rule.variable) item('条件变量', [...appearanceConditionShape(entry.rule.variable).keys].join('，'));
    if (entry.rule.after_rule) item('前置规则', entry.rule.after_rule);
    const cause = item('当前原因');
    const live = entry.rule.mode === 'live_duration';
    const scope = live && item('计时输出');
    const targets = live && item('正在出帧');
    item('影响输出', entry.branch.outputs.join('，') || '运行分支');
    const restored = item('恢复画面');
    const date = item('统计日');
    const retention = entry.rule.persist_history && item('历史留存');
    const actions = element('div', 'schedule-actions');
    const buttons = {};
    if (!readOnlyMode) {
      for (const [action, [label]] of Object.entries(scheduleMonitorActions)) {
        const control = button(label, () => command(entry, action), action === 'cancel' ? 'danger' : '');
        control.dataset.scheduleAction = action;
        buttons[action] = control;
        actions.append(control);
      }
      actions.append(button('编辑规则', entry.open, 'quiet'));
      if (entry.branch.hasFaults || entry.branch.entries.length > 1) actions.append(button('比较同模板规则', () => {
        simulation = renderAppearanceComparison(entry.branch, signal, closeSimulation);
        document.body.append(simulation.dialog);
        simulation.dialog.showModal();
        simulation.focus();
      }, 'quiet'));
    }
    const historyTitle = element('h3', '', '最近执行记录');
    const history = element('ol', 'schedule-history');
    detail.replaceChildren(back, heading, subtitle, facts, actions, historyTitle, history);
    detailNodes = {cause, scope, targets, restored, date, retention, buttons, history, historyKey: ''};
  }

  function choose(entry) {
    if (selected !== entry || !detail.childElementCount) {
      selected?.nodes?.control.removeAttribute('aria-current');
      closeSimulation();
      selected = entry;
      if (entry) view.selected = entry.key;
      replaceDetail();
    }
    if (entry) entry.nodes?.control.setAttribute('aria-current', 'true');
    topSimulate.disabled = !entry;
    updateDetail();
  }

  function showNarrowView() {
    const showDetail = narrow.matches && detailOpen;
    detail.hidden = narrow.matches && !detailOpen;
    list.hidden = toolbar.hidden = summaries.hidden = showDetail;
  }

  function returnToList() {
    const previous = selected;
    detailOpen = false;
    showNarrowView();
    draw();
    const target = visible.includes(previous) ? previous.nodes.control : search;
    window.scrollTo({top:listScroll, behavior:'instant'});
    target.focus({preventScroll:true});
    const bounds = target.getBoundingClientRect();
    const top = document.querySelector('.toolbar')?.getBoundingClientRect().bottom || 0;
    if (bounds.top < top || bounds.bottom > innerHeight) target.scrollIntoView({block:'center', behavior:'instant'});
  }

  function updateDetail() {
    if (!detailNodes || !selected) return;
    const {branch, rule, status: current} = selected;
    const state = current?.state;
    const disabled = Boolean(!current || branch.error || busy || dirty || savedPendingApply || savedNeedsRestart);
    const causes = current ? [scheduleMonitorStatus(selected, snapshotAt(branch)), appearanceReasons[current.reason],
      current.skip_next && '下一次符合条件时跳过', liveAppearancePause[current.live_duration?.pause_reason]] : ['等待运行状态'];
    const cause = branch.error || [...new Set(causes.filter(Boolean))].join(' · ');
    text(detailNodes.cause, cause);
    if (detailNodes.scope) {
      const live = !branch.error && current?.live_duration;
      text(detailNodes.scope, live ? liveOutputScope(live.output) : '草稿 · ' + liveOutputScope(rule.live_duration?.output));
      text(detailNodes.targets, live ? liveOutputTargets(live) : '等待运行状态');
    }
    text(detailNodes.restored, current ? branch.snapshot?.restore_scene || '底层节目 / 基础图层' : '—');
    text(detailNodes.date, current?.today ? current.today + (rule.calendar?.time_zone ? ' · ' + rule.calendar.time_zone : ' · 网关本地日期') : '—');
    if (detailNodes.retention) {
      const checkpoint = !branch.error && current?.history?.checkpoint;
      text(detailNodes.retention, checkpoint ? liveAppearanceCheckpoint[checkpoint] || '状态未知' : '等待应用或读取运行状态');
    }
    const triggers = ['manual', 'event'].includes(rule.mode);
    const shown = {trigger:triggers, cancel: ['pending','active'].includes(state) && rule.mode !== 'always',
      pause: state !== 'paused', resume:state === 'paused', skip_next: current?.can_skip && !current.skip_next,
      undo_skip:current?.skip_next};
    for (const [action, control] of Object.entries(detailNodes.buttons)) {
      control.hidden = !shown[action];
      control.disabled = disabled || action === 'trigger' && state === 'paused';
    }
    const events = branch.error ? [] : recentAppearanceEvents(current, branch.snapshot?.events, rule.id, 10);
    const key = JSON.stringify(events);
    if (detailNodes.historyKey === key) return;
    detailNodes.historyKey = key;
    detailNodes.history.replaceChildren(...(events.length ? events.map(event => {
      const node = element('li');
      const date = element('time', '', new Date(event.time).toLocaleString('zh-CN', {
        month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit', second:'2-digit', hour12:false
      }));
      date.dateTime = event.time;
      date.title = appearanceTime(event.time);
      const action = scheduleMonitorEvents[event.action];
      const result = appearanceReasons[event.result] || event.result;
      node.append(date, element('span', '', [...new Set([action, result].filter(Boolean))].join(' · ')));
      return node;
    }) : [element('li', 'description', '暂无执行记录。')]));
  }

  function filterRows() {
    const term = search.value.trim().toLowerCase();
    const filtered = entries.filter(entry => (!state.value || scheduleMonitorGroup(entry) === state.value) &&
      (!term || [entry.rule.id, entry.title, entry.scope, entry.branch.template].some(value => value.toLowerCase().includes(term))));
    visible = filtered.slice(0, view.limit || 40);
    const nodes = visible.map(entry => entry.nodes?.control || entryRow(entry));
    if (nodes.length) {
      if (rows.children.length !== nodes.length || nodes.some((node, index) => rows.children[index] !== node)) rows.replaceChildren(...nodes);
    } else if (!rows.querySelector('.schedule-empty')) {
      rows.replaceChildren(element('p', 'description schedule-empty', '没有符合当前筛选条件的规则。'));
    }
    text(results, filtered.length > visible.length ? '已显示 ' + visible.length + ' / ' + filtered.length + ' 条' : filtered.length + ' 条规则');
    more.hidden = visible.length >= filtered.length;
    if (selected && !entries.includes(selected)) choose(undefined);
    if (!selected) choose(visible.find(entry => entry.key === view.selected) || visible[0]);
    if (selected && !visible.includes(selected) && !simulation && !busy && !(narrow.matches && detailOpen)) choose(visible[0]);
  }

  function tick() {
    for (const entry of visible) {
      const {badge, when, remaining, count} = entry.nodes;
      const at = snapshotAt(entry.branch);
      const [main, hint] = scheduleMonitorTime(entry, at);
      badge.dataset.state = scheduleMonitorGroup(entry);
      text(badge, scheduleMonitorStatus(entry, at, true));
      text(when, main);
      text(remaining, hint);
      text(count, entry.status && !entry.branch.error ? String(entry.status.today_runs) : '—');
      count.title = entry.status?.today ? '统计日 ' + entry.status.today : '';
    }
  }

  function draw() {
    const counts = {};
    for (const entry of entries) {
      const id = scheduleMonitorGroup(entry);
      counts[id] = (counts[id] || 0) + 1;
    }
    for (const [id, {control, count}] of counters) {
      text(count, String(counts[id] || 0));
      control.setAttribute('aria-pressed', String(state.value === id));
    }
    const pending = dirty || savedPendingApply || savedNeedsRestart;
    configState.hidden = !pending;
    text(configState, savedNeedsRestart ? '配置需重启。列表中的状态来自当前运行版本。' : '配置待应用。应用后可执行规则操作。');
    filterRows();
    updateDetail();
    tick();
  }

  function applyFilters() {
    view.state = state.value;
    view.search = search.value;
    view.limit = 40;
    draw();
  }

  function commit(branch, result, received) {
    branch.error = '';
    branch.snapshot = result.current;
    branch.clock = {at: Date.parse(result.sampled_at) || Date.now(), received};
    const statuses = new Map((result.current?.appearances || []).map(status => [status.id, status]));
    for (const entry of branch.entries) entry.status = statuses.get(entry.rule.id);
  }

  function stopReading() {
    clearTimeout(timer);
    reading?.abort();
    reading = undefined;
  }

  async function poll() {
    if (signal.aborted || document.hidden || reading || busy || !group.length) return;
    const read = reading = new AbortController();
    const allotment = Math.min(3, group.length);
    const batch = Array.from({length:allotment}, (_, i) => group[(cursor + i) % group.length]);
    cursor = (cursor + allotment) % group.length;
    await Promise.all(batch.map(async branch => {
      const query = new URLSearchParams({source:branch.source, filter:branch.filter});
      try {
        const result = await scheduleRequest(read.signal, signal => request('appearance?' + query, signal));
        if (!read.signal.aborted) commit(branch, result, performance.now());
      } catch (error) {
        if (read.signal.aborted) return;
        if (error.status === 401) return lock('编辑码已失效，请重新登录。');
        branch.error = error.message;
        branch.snapshot = branch.clock = undefined;
        for (const entry of branch.entries) entry.status = undefined;
      }
    }));
    if (read.signal.aborted) return;
    reading = undefined;
    draw();
    timer = setTimeout(poll, group.length > 3 ? 1800 : 3500);
  }

  async function command(entry, action) {
    if (busy || readOnlyMode || dirty || savedPendingApply || savedNeedsRestart) return;
    const [label, advice] = scheduleMonitorActions[action];
    const branch = entry.branch;
    if (!await confirmAction(label, branch.source + ' / ' + branch.template + ' / ' + entry.rule.id + '。' + advice, label, action === 'cancel' || action === 'pause')) return;
    if (signal.aborted || busy || entry !== selected) return;
    stopReading();
    busy = true;
    draw();
    try {
      const command = {source:branch.source, filter:branch.filter, rule:entry.rule.id, action,
        event: action === 'trigger' && entry.rule.mode === 'event' ? entry.rule.event : undefined};
      const result = await scheduleRequest(signal, signal => request('appearance', signal, command));
      if (signal.aborted) return;
      commit(branch, result, performance.now());
      note('已提交 · ' + label);
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      note(error.message, true);
    } finally {
      busy = false;
      if (!signal.aborted) {
        draw();
        void poll();
      }
    }
  }

  function loadSource() {
    stopReading();
    note('');
    view.source = source.value;
    cursor = 0;
    group = branches.filter(branch => branch.source === source.value);
    entries = group.flatMap(branch => branch.entries);
    detailOpen = false;
    showNarrowView();
    draw();
    void poll();
  }

  function visibility() {
    clearInterval(ticker);
    if (document.hidden) return stopReading();
    tick();
    ticker = setInterval(tick, 1000);
    void poll();
  }

  source.onchange = loadSource;
  state.onchange = search.oninput = applyFilters;
  narrow.addEventListener('change', () => {
    const focusedDetail = detail.contains(document.activeElement);
    const focusedList = list.contains(document.activeElement) || toolbar.contains(document.activeElement) || summaries.contains(document.activeElement);
    if (narrow.matches && focusedDetail) {
      listScroll = window.scrollY;
      detailOpen = true;
    } else if (narrow.matches && focusedList) {
      detailOpen = false;
    }
    showNarrowView();
    if (!narrow.matches && document.activeElement === back) detail.querySelector('h2')?.focus();
  }, {signal});
  page.addEventListener('keydown', event => {
    if (event.key !== 'Escape' || event.defaultPrevented || !narrow.matches || !detailOpen || simulation || !detail.contains(event.target)) return;
    event.preventDefault();
    returnToList();
  }, {signal});
  document.addEventListener('visibilitychange', visibility, {signal});
  signal.addEventListener('abort', () => { stopReading(); clearInterval(ticker); closeSimulation(); }, {once:true});
  loadSource();
  visibility();
}

function renderScheduleSimulation(entry, parentSignal, dismiss) {
  const {rule, video} = entry;
  const liveMode = rule.mode === 'live_duration';
  const choice = appearanceSignals[rule.mode];
  const clockMode = liveMode || !choice;
  const controller = new AbortController();
  const {signal} = controller;
  const previous = document.activeElement;
  const dialog = element('dialog', 'schedule-simulation');
  dialog.setAttribute('aria-labelledby', 'schedule-simulation-title');
  const header = element('header');
  const titles = element('div');
  const title = element('h2', '', '调度模拟');
  title.id = 'schedule-simulation-title';
  const caption = element('p', 'description', entry.title + ' · ' + (appearanceModes[rule.mode] || rule.mode));
  titles.append(title, caption);
  const closeButton = button('关闭', dismiss, 'quiet');
  header.append(titles, closeButton);
  const form = element('form', 'schedule-simulation-form');
  const fields = element('div', 'grid schedule-simulation-inputs');
  const initialAt = new Date().toISOString();
  const at = element('input');
  Object.assign(at, {value:initialAt, required:true, autocomplete:'off', spellcheck:false});
  at.className = 'schedule-simulation-start';
  const initialLive = {elapsed_seconds:0, runs:0, active:false};
  const liveSample = {...initialLive};
  const sampleSignal = element('select');
  const rate = element('select');
  const step = element('select');
  const resultPanel = element('div', 'schedule-simulation-result');
  resultPanel.setAttribute('role', 'status');
  const points = element('ol', 'schedule-points');
  const motion = element('p', 'schedule-simulation-time');
  motion.setAttribute('aria-live', 'off');
  let samples, timer, requested, cursorAt, cursorLive, running = false, generation = 0;
  resultPanel.textContent = '设定输入后开始计算。';

  function label(name, input, wide = false) {
    const node = element('label', wide ? 'wide' : '');
    node.append(element('span', '', name), input);
    return node;
  }
  function integer(name, key, max) {
    const input = element('input');
    Object.assign(input, {type:'number', min:0, max, step:1, value:'0', required:true});
    input.oninput = () => { liveSample[key] = input.valueAsNumber; };
    return label(name, input);
  }
  if (liveMode) {
    const active = element('input');
    active.type = 'checkbox';
    active.onchange = () => { liveSample.active = active.checked; };
    const playback = label('本次插播仍在播放', active, true);
    playback.classList.add('schedule-checkbox');
    fields.append(integer('有效直播起点（秒）', 'elapsed_seconds', liveAppearanceMaxSeconds), integer('已触发次数', 'runs', 1000000), playback);
  } else if (choice) {
    for (const [value, name] of Object.entries(choice)) sampleSignal.add(new Option(name, value));
    fields.append(label('模拟信号', sampleSignal, true));
  } else {
    fields.append(label('起点（含时区）', at, true));
    if (rule.mode === 'variable' && rule.variable) samples = appearanceSampleFields(rule, fields, new Map());
  }
  if (clockMode) {
    for (const time of [1,60,600,3600]) rate.add(new Option(time + ' ×', String(time)));
    for (const [time, name] of [[1,'1 秒'],[60,'1 分钟'],[1800,'30 分钟'],[86400,'24 小时']]) step.add(new Option(name, String(time)));
    rate.value = '60';
    step.value = '60';
    fields.append(label('时钟倍率', rate), label('单步时长', step));
  }
  const run = button('计算', () => { pause(); resetCursor(); void calculate(); }, 'primary');
  const play = button('播放时钟', () => running ? pause() : start());
  const advance = button('单步', () => {
    pause();
    if (shift(Number(step.value))) void calculate();
  });
  const reset = button('回到起点', () => { pause(); resetCursor(); void calculate(); });
  const actions = row(run);
  if (clockMode) actions.append(play, advance, reset);
  form.append(fields, actions);
  const boundary = element('p', 'description', '隔离模拟 · 只计算当前规则。多个规则之间的冲突、真实故障与实际播放效果请查看运行记录。');
  dialog.append(header, boundary, form, motion, resultPanel, points);
  if (clockMode) form.append(element('p', 'description schedule-simulation-time', '播放时每次计算完成后等待一秒，再按倍率推进时钟。'));
  dialog.addEventListener('cancel', event => { event.preventDefault(); dismiss(); });
  form.onsubmit = event => { event.preventDefault(); run.click(); };
  fields.addEventListener('input', event => {
    if (event.target === rate || event.target === step) return;
    pause();
    resetCursor();
    points.replaceChildren();
    resultPanel.textContent = '输入已更改，等待计算。';
  });

  function resetCursor() {
    cursorAt = undefined;
    cursorLive = undefined;
    motion.textContent = '';
  }

  function hydrate() {
    if (!form.reportValidity()) return false;
    if (liveMode) cursorLive ??= liveSample.elapsed_seconds;
    if (clockMode && !liveMode && cursorAt === undefined) {
      const value = at.value.trim();
      if (!/T.*(Z|[+-]\d\d:\d\d)$/i.test(value) || !Number.isFinite(Date.parse(value))) {
        resultPanel.textContent = '请输入带时区的日期时间，例如 2026-12-31T23:59:30+08:00。';
        at.focus();
        return false;
      }
      cursorAt = Date.parse(value);
    }
    return true;
  }

  function shift(seconds) {
    if (!hydrate()) return false;
    if (liveMode) cursorLive = Math.min(liveAppearanceMaxSeconds, cursorLive + seconds);
    else cursorAt += seconds * 1000;
    return true;
  }

  function pause() {
    clearTimeout(timer);
    generation++;
    requested?.abort();
    running = false;
    play.textContent = '播放时钟';
    play.setAttribute('aria-pressed', 'false');
  }

  async function start() {
    if (!hydrate()) return;
    running = true;
    play.textContent = '暂停时钟';
    play.setAttribute('aria-pressed', 'true');
    await cycle();
  }

  async function cycle() {
    const turn = generation + 1;
    const valid = await calculate();
    if (!running || signal.aborted || turn !== generation) return;
    if (!valid || liveMode && cursorLive === liveAppearanceMaxSeconds) return pause();
    timer = setTimeout(() => {
      if (shift(Number(rate.value))) void cycle();
      else pause();
    }, 1000);
  }

  async function calculate() {
    if (signal.aborted || !hydrate()) return false;
    requested?.abort();
    const read = requested = new AbortController();
    const call = ++generation;
    try {
      const instant = Number.isFinite(cursorAt) ? new Date(cursorAt).toISOString() : '';
      const result = await scheduleRequest(read.signal, signal => simulateAppearanceRule(rule, video, instant,
        samples?.payload() || '', signal, liveMode ? {...liveSample, elapsed_seconds:cursorLive} : undefined,
        choice ? sampleSignal.value : undefined));
      if (read.signal.aborted || signal.aborted || call !== generation) return false;
      const messages = [];
      if (choice) {
        messages.push(result.matches ? '该信号会触发规则。' : '该信号不会触发规则。');
      } else if (result.live_duration) {
        const value = result.live_duration;
        motion.textContent = '模拟直播进度 ' + scheduleClock(cursorLive);
        messages.push({ready:'已满足触发阈值', waiting:'等待达到阈值', active_playback:'当前插播仍在播放', max_runs:'已达到次数限制'}[value.state] || value.state);
        if (value.remaining_seconds != null) messages.push('还需 ' + scheduleClock(value.remaining_seconds));
      } else {
        motion.textContent = '模拟时钟 ' + appearanceTime(result.evaluated_at) + (rule.calendar?.time_zone ? ' · 时段按 ' + rule.calendar.time_zone + ' 判定' : '');
        messages.push(result.in_window ? '在允许时段内' : '时段外');
        if (result.matches != null) messages.push(result.matches ? '变量条件成立' : '变量条件未成立');
        if (result.window_start) messages.push(appearanceTime(result.window_start) + ' 至 ' + appearanceTime(result.window_end));
      }
      resultPanel.textContent = messages.join(' · ');
      resultPanel.classList.remove('danger');
      points.replaceChildren(...(result.next || []).map(value => element('li', '', appearanceTime(value))));
      points.hidden = !points.childElementCount;
      return true;
    } catch (error) {
      if (!read.signal.aborted && !signal.aborted) {
        resultPanel.textContent = error.message;
        resultPanel.classList.add('danger');
        points.replaceChildren();
      }
      return false;
    } finally {
      if (requested === read) requested = undefined;
    }
  }

  function suspend() {
    if (document.hidden) pause();
  }

  document.addEventListener('visibilitychange', suspend, {signal});
  return {dialog, focus: () => (fields.querySelector('input, select') || closeButton).focus(), close() {
    pause();
    controller.abort();
    dialog.close();
    dialog.remove();
    if (!parentSignal.aborted && previous?.isConnected) previous.focus({preventScroll:true});
  }};
}
