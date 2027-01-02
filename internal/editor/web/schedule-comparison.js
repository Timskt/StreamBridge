'use strict';

const appearanceComparisonStates = {
  waiting: '等待条件或时点', outside_window: '规则时段外', candidate: '画面候选', debounce: '命中，等待防抖',
  layer_window_closed: '所在日历场景未开放', template_gated: '被模板规则挡住',
  playback_finished: '素材已自然结束', covered_by_full_frame: '被后续全屏素材覆盖',
  scene_not_triggered: '所属主场景未入选', scene_suppressed: '主场景竞争落选',
  max_runs: '达到直播时长触发次数上限', selected: '选为主场景', paused: '规则已暂停',
  skipped: '本次候选将跳过', sample_ended: '样本中的活动已结束', cooldown: '等待冷却',
  fault_debounce: '故障防抖中', fault_cooldown: '故障冷却中'
};

const appearancePointLabels = {
  activated:'确认规则已激活', end:'规则活动结束', fault_on:'模拟故障出现', fault_off:'模拟故障解除',
  signal:'触发尝试', paused:'暂停调度', resumed:'恢复调度', skip_armed:'已安排跳过',
  skip_cleared:'已撤销跳过', skipped:'已跳过本次触发'
};
const appearanceEndReasons = ['playback_ended', 'startup_timeout', 'cancelled', 'duration_elapsed', 'trigger_cleared', 'window_ended'];
const maxAppearanceHistoryPoints = 24;

function comparisonInstant(value) {
  const parts = value.match(/^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})(?:\.([0-9]{1,9}))?(Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$/);
  const ms = Date.parse(value);
  if (!parts || Number(parts[4]) > 23 || !Number.isFinite(ms)) return null;
  const [, year, month, day, , , , fraction = ''] = parts;
  const utcYear = new Date(ms).getUTCFullYear();
  if (Number(year) < 1970 || utcYear < 1970 || utcYear > 9997 ||
      Number(day) > new Date(Date.UTC(Number(year), Number(month), 0)).getUTCDate()) return null;
  return {ms, excess:Number(fraction.padEnd(9, '0').slice(3))};
}

function compareAppearanceInstants(a, b) {
  return a.ms - b.ms || a.excess - b.excess;
}

function recordedAppearancePoint(event, rule) {
  const point = {at:event.time, rule:rule.id, kind:event.result};
  switch (event.action) {
    case 'appearance_trigger':
      return ['manual', 'event'].includes(rule.mode) && rule.mode === event.result ? {...point, kind:'signal'} : null;
    case 'appearance_pause':
    case 'appearance_resume':
      return ['paused', 'resumed'].includes(point.kind) ? point : null;
    case 'appearance_skip_next':
    case 'appearance_undo_skip':
      return !['always', 'manual'].includes(rule.mode) && ['skip_armed', 'skip_cleared'].includes(point.kind) ? point : null;
    case 'appearance':
    case 'appearance_cancel':
      if (point.kind === 'skipped' && !['always', 'manual'].includes(rule.mode)) return point;
      if (appearanceEndReasons.includes(point.kind) && rule.mode !== 'always' &&
          (!['playback_ended', 'startup_timeout'].includes(point.kind) || rule.playback === 'once')) {
        return {...point, kind:'end', reason:point.kind};
      }
  }
  return null;
}

function renderAppearanceComparison(branch, parentSignal, dismiss) {
  const template = config.filters.find(candidate => candidate.id === branch.template);
  const controller = new AbortController();
  const {signal} = controller;
  const previous = document.activeElement;
  const dialog = element('dialog', 'schedule-simulation schedule-comparison');
  dialog.setAttribute('aria-labelledby', 'schedule-comparison-title');
  const title = element('h2', '', '比较同模板规则');
  title.id = 'schedule-comparison-title';
  const titles = element('div');
  const subtitle = element('p', 'description schedule-comparison-subtitle');
  subtitle.append(element('span', '', branch.source + ' / ' + branch.template), element('span', '', branch.entries.length + ' 条规则'));
  titles.append(title, subtitle);
  const header = element('header');
  header.append(titles, button('关闭', dismiss, 'quiet'));
  const form = element('form', 'schedule-simulation-form');
  const at = element('input', 'schedule-simulation-start');
  Object.assign(at, {value:new Date().toISOString(), required:true, autocomplete:'off', spellcheck:false, maxLength:35});
  const labels = new Map(branch.entries.map(entry => [entry.rule.id, entry]));
  const scenes = new Map((template.director_scenes || []).map(scene => [scene.id, scene.name || scene.id]));
  const variableKeys = new Set(branch.entries.flatMap(({rule}) => rule.variable ? [...appearanceConditionShape(rule.variable).keys] : []));
  const manual = new Map(), events = new Map(), liveDuration = new Map(), variables = new Map();
  const firstFrame = element('input');
  firstFrame.type = 'checkbox';
  const playback = element('select');
  playback.add(new Option('没有素材结束', ''));
  const samples = element('details', 'schedule-comparison-samples');
  samples.append(element('summary', '', '添加模拟信号与变量'));
  const fields = element('div', 'grid schedule-simulation-inputs');
  const clockFields = element('div', 'grid schedule-simulation-inputs');
  const step = stepFields();
  clockFields.append(field('模拟时间（含时区）', at), field('单步时长', step));
  const sampleDetails = element('div', 'schedule-comparison-sample-fields');
  const submit = element('button', 'primary', '计算');
  submit.type = 'submit';
  const stepButton = button('下一步', () => calculate(true));
  const prevPoint = button('上一样本', () => movePoint(false));
  const nextPoint = button('下一样本', () => movePoint(true));
  const actions = row(submit, stepButton);
  const status = element('p', 'schedule-simulation-result', '设定时间和样本后计算。');
  status.setAttribute('role', 'status');
  status.tabIndex = -1;
  const result = element('div', 'schedule-comparison-result');
  const history = renderComparisonHistory({branch, template, at, field, selectPoint, changed() {
    invalidate();
    updatePointControls();
  }});
  let pending;
  at.addEventListener('input', updatePointControls);
  samples.addEventListener('input', invalidate);
  at.addEventListener('input', invalidate);
  dialog.addEventListener('cancel', event => { event.preventDefault(); dismiss(); }, {signal});
  form.onsubmit = event => { event.preventDefault(); void calculate(false); };
  for (const {rule} of branch.entries) {
    if (rule.mode === 'manual') manual.set(rule.id, check('手动触发 · ' + rule.id));
    if (rule.mode === 'event' && !events.has(rule.event)) events.set(rule.event, check('事件 · ' + rule.event));
    if (rule.playback === 'once') playback.add(new Option(rule.id, rule.id));
    if (rule.mode === 'live_duration') {
      const group = element('fieldset', 'schedule-comparison-live');
      group.append(element('legend', '', rule.id + ' · 有效直播'));
      const elapsed = countInput('直播秒数', 604800, group);
      const runs = countInput('已运行次数', 1000000, group);
      liveDuration.set(rule.id, {elapsed, runs});
      sampleDetails.append(group);
    }
  }
  for (const key of [...variableKeys].sort()) {
    const input = element('input');
    Object.assign(input, {placeholder:'例如 30 或 "online"', autocomplete:'off', spellcheck:false, maxLength:4096});
    variables.set(key, input);
    fields.append(field(key + '（JSON）', input));
  }
  if (branch.entries.some(({rule}) => rule.mode === 'live_start')) fields.append(field('有首个可解码画面', firstFrame, 'schedule-checkbox'));
  if (branch.entries.some(({rule}) => rule.mode === 'after_playback')) fields.append(field('播放自然结束', playback));
  fields.append(sampleDetails);
  samples.append(fields);
  samples.hidden = ![...fields.children].some(node => node !== sampleDetails || node.childElementCount);
  const pointSteps = element('div', 'row schedule-comparison-point-steps');
  pointSteps.append(prevPoint, nextPoint);
  form.append(element('p', 'description', '使用当前模板和指定样本。计算主场景仲裁与画面候选，结果不会应用到网关。'),
    clockFields, samples, history.panel, actions, pointSteps, status, result);
  updatePointControls();
  dialog.append(header, form);

  function field(label, input, className = '') {
    const container = element('label', className);
    container.append(element('span', '', label), input);
    return container;
  }
  function check(label) {
    const input = element('input');
    input.type = 'checkbox';
    fields.append(field(label, input, 'schedule-checkbox'));
    return input;
  }
  function countInput(label, max, group) {
    const input = element('input');
    Object.assign(input, {type:'number', min:0, max, step:1, value:'0', required:true});
    group.append(field(label, input));
    return input;
  }
  function stepFields() {
    const select = element('select');
    for (const [label, seconds] of [['1 秒', 1], ['1 分钟', 60], ['30 分钟', 1800], ['1 天', 86400]]) select.add(new Option(label, seconds));
    return select;
  }
  function advanceAt() {
    const instant = comparisonInstant(at.value.trim());
    if (!instant) throw new Error('请输入带时区的模拟时间。');
    const next = new Date(instant.ms + Number(step.value) * 1000);
    if (next.getUTCFullYear() > 9997) throw new Error('下一步超出模拟时间范围。');
    const shifted = next.toISOString();
    at.value = shifted.replace(/Z$/, (instant.excess ? String(instant.excess).padStart(6, '0') : '') + 'Z');
    updatePointControls();
  }
  function invalidate() {
    pending?.abort();
    pending = undefined;
    result.replaceChildren();
    status.textContent = '样本已更改，等待计算。';
    status.classList.remove('danger');
  }
  function neighboringPoints() {
    const instant = comparisonInstant(at.value.trim());
    if (!instant) return {};
    return {
      previous:history.points.findLast(item => compareAppearanceInstants(item.instant, instant) < 0),
      next:history.points.find(item => compareAppearanceInstants(item.instant, instant) > 0)
    };
  }
  function updatePointControls() {
    const points = neighboringPoints();
    pointSteps.hidden = !history.points.length;
    prevPoint.disabled = !points.previous;
    nextPoint.disabled = !points.next;
  }
  function selectPoint(selected, focusResult = true) {
    at.value = selected.point.at;
    updatePointControls();
    void calculate(false, focusResult);
  }
  function movePoint(forward) {
    const points = neighboringPoints();
    const point = forward ? points.next : points.previous;
    if (point) selectPoint(point, false);
  }
  function chosen(choices) {
    return [...choices.entries()].filter(([, input]) => input.checked).map(([id]) => id);
  }
  function payload() {
    if (!comparisonInstant(at.value.trim())) {
      at.focus();
      throw new Error('请输入有效的模拟时间，包含日期、秒和时区。');
    }
    const clock = Object.create(null);
    for (const [id, {elapsed, runs}] of liveDuration) clock[id] = {elapsed_seconds:elapsed.valueAsNumber, runs:runs.valueAsNumber};
    const values = [];
    for (const [key, input] of variables) {
      const value = input.value.trim();
      if (!value) continue;
      try { JSON.parse(value); } catch {
        input.focus();
        throw new Error('请为 ' + key + ' 填写有效 JSON。');
      }
      values.push(JSON.stringify(key) + ':' + value);
    }
    const body = JSON.stringify({filter:template, at:at.value.trim(), manual_rules:chosen(manual),
      events:chosen(events), live_duration:clock, first_frame:firstFrame.checked, playback_ended:playback.value,
      history:history.points.map(item => item.point)});
    return body.slice(0, -1) + ',"variables":{' + values.join(',') + '}}';
  }
  function show(data) {
    const summary = [data.evaluated_at, data.winner ? '主场景候选 ' + scenes.get(data.winner) : '无主场景候选'];
    if (data.winner) summary.push('下层候选 ' + (scenes.get(data.restore_scene) || '基础画面'));
    if (history.points.length) summary.push('采用 ' + (data.applied_samples || 0) + ' / ' + history.points.length + ' 个样本');
    status.textContent = summary.join(' · ');
    const sceneRows = element('ul', 'schedule-comparison-list');
    for (const scene of data.scenes) {
      const item = element('li');
      item.dataset.scene = scene.id;
      const detail = element('div');
      detail.append(element('span', '', (appearanceComparisonStates[scene.state] || scene.state) + ' · 优先级 ' + scene.priority));
      if (scene.fault) detail.append(element('small', '', '模拟故障 · ' + (directorAlertReasons[scene.fault] || scene.fault)));
      if (scene.ready_at) detail.append(element('small', '', '下次评估 ' + appearanceTime(scene.ready_at)));
      item.append(element('strong', '', scenes.get(scene.id) || scene.id), detail);
      sceneRows.append(item);
    }
    const ruleRows = element('ul', 'schedule-comparison-list');
    for (const rule of data.rules) {
      const entry = labels.get(rule.id);
      const item = element('li');
      item.dataset.comparedRule = rule.id;
      const identity = element('div');
      identity.append(element('strong', '', entry?.title || rule.id), element('small', '', rule.id));
      const state = element('div');
      const source = ['template_gated', 'covered_by_full_frame'].includes(rule.state) ? rule.blocked_by : scenes.get(rule.blocked_by) || rule.blocked_by;
      state.append(element('span', '', (appearanceComparisonStates[rule.state] || rule.state) + (source ? ' · ' + source : '')));
      if (rule.reason) state.append(element('small', '', appearanceReasons[rule.reason] ||
        {sampled_activation:'沿用已确认激活', sampled_restart:'按重复策略再次开始', debounce:'再次触发尚待防抖'}[rule.reason] || rule.reason));
      if (rule.active_at) state.append(element('small', '', '激活时点 ' + appearanceTime(rule.active_at)));
      if (rule.until) state.append(element('small', '', '时限 ' + appearanceTime(rule.until)));
      if (rule.cooldown_until) state.append(element('small', '', '冷却截止 ' + appearanceTime(rule.cooldown_until)));
      if (rule.next) state.append(element('small', '', '下次时点 ' + appearanceTime(rule.next)));
      item.append(identity, state);
      ruleRows.append(item);
    }
    result.replaceChildren();
    if (sceneRows.childElementCount) result.append(element('h3', '', '主场景仲裁'), sceneRows);
    result.append(element('h3', '', '规则结果'), ruleRows);
  }
  async function calculate(advance, focusResult = false) {
    if (signal.aborted || !form.reportValidity()) return;
    pending?.abort();
    const read = pending = new AbortController();
    status.classList.remove('danger');
    try {
      if (advance) advanceAt();
      const body = payload();
      status.textContent = '正在计算…';
      const data = await scheduleRequest(read.signal, reader => request('appearance/compare', reader, null, body));
      if (!read.signal.aborted && !signal.aborted) {
        show(data);
        if (focusResult) status.focus();
      }
    } catch (error) {
      if (!read.signal.aborted && !signal.aborted) {
        status.textContent = error.message;
        status.classList.add('danger');
        result.replaceChildren();
      }
    } finally {
      if (pending === read) pending = undefined;
    }
  }
  return {dialog, focus:() => at.focus(), close() {
    pending?.abort();
    controller.abort();
    dialog.close();
    dialog.remove();
    if (!parentSignal.aborted && previous?.isConnected) previous.focus({preventScroll:true});
  }};
}

function renderComparisonHistory({branch, template, at, field, selectPoint, changed}) {
  const panel = element('details', 'schedule-comparison-samples schedule-comparison-history');
  const points = [];
  const summary = element('summary', '', '历史与模拟故障');
  const list = element('ol', 'schedule-comparison-history-list');
  const editor = element('div', 'grid schedule-simulation-inputs');
  const kind = element('select');
  const target = element('select');
  const reason = element('select');
  const when = element('input');
  Object.assign(when, {placeholder:'留空使用模拟时间', autocomplete:'off', spellcheck:false, maxLength:35});
  const alerts = [...new Set((template.director_scenes || []).flatMap(scene => scene.trigger_alerts || []))];
  const configuredRules = branch.entries.filter(({rule}) => rule.mode !== 'always');
  const labels = new Map(branch.entries.map(entry => [entry.rule.id, entry]));
  for (const mode of ['activated', 'end', 'fault_on', 'fault_off']) {
    if ((mode.startsWith('fault_') ? alerts : configuredRules).length) kind.add(new Option(appearancePointLabels[mode], mode));
  }
  const reasonField = field('结束原因', reason);
  const note = element('p', 'description schedule-comparison-history-note');
  note.setAttribute('role', 'status');
  const append = button('添加样本', addManual);
  function updateTarget() {
    const previous = target.value;
    target.replaceChildren();
    if (kind.value.startsWith('fault_')) {
      for (const alert of alerts) target.add(new Option(directorAlertReasons[alert] || alert, alert));
    } else {
      for (const {rule, title} of configuredRules) target.add(new Option(title + ' · ' + rule.id, rule.id));
    }
    if ([...target.options].some(option => option.value === previous)) target.value = previous;
    updateReason();
  }
  function updateReason() {
    reasonField.hidden = kind.value !== 'end';
    reason.replaceChildren();
    for (const value of appearanceEndReasons) {
      if (['playback_ended', 'startup_timeout'].includes(value) && labels.get(target.value)?.rule.playback !== 'once') continue;
      reason.add(new Option(appearanceReasons[value], value));
    }
  }
  kind.onchange = updateTarget;
  target.onchange = updateReason;
  editor.addEventListener('input', describeCount);
  updateTarget();
  editor.append(field('样本类型', kind), field('规则或告警', target), field('样本时间（含时区）', when), reasonField);
  editor.hidden = append.hidden = !kind.options.length;
  const recent = element('select');
  const snapshots = [];
  const seen = new Set();
  for (const entry of branch.entries) {
    for (const event of recentAppearanceEvents(entry.status, branch.snapshot?.events, entry.rule.id, 10)) {
      const point = recordedAppearancePoint(event, entry.rule);
      const instant = point && comparisonInstant(point.at);
      if (!instant) continue;
      const key = JSON.stringify(point);
      if (seen.has(key)) continue;
      seen.add(key);
      snapshots.push({point, instant, key});
    }
  }
  snapshots.sort((a, b) => compareAppearanceInstants(b.instant, a.instant));
  function explain(point) {
    const detail = point.reason ? ' · ' + appearanceReasons[point.reason] : '';
    const name = point.rule ? point.rule : directorAlertReasons[point.fault] || point.fault;
    return name + ' · ' + appearancePointLabels[point.kind] + detail;
  }
  const importRecord = button('加入选中记录', () => {
    const item = snapshots[Number(recent.value)];
    if (item) add(item);
  });
  for (const [index, {point}] of snapshots.slice(0, maxAppearanceHistoryPoints).entries()) {
    recent.add(new Option(explain(point) + ' · ' + appearanceTime(point.at), index));
  }
  const importFields = element('div', 'schedule-comparison-import');
  if (recent.options.length) {
    const caption = element('p', 'schedule-comparison-record description');
    caption.id = 'schedule-comparison-record-caption';
    recent.setAttribute('aria-describedby', caption.id);
    function describeRecord() {
      const {point} = snapshots[Number(recent.value)];
      caption.textContent = explain(point) + ' · ' + point.at;
    }
    recent.onchange = () => { describeRecord(); describeCount(); };
    describeRecord();
    importFields.append(field('最近可用记录', recent), caption, importRecord);
  } else importFields.append(element('p', 'description', '当前没有可用于计算的近期记录。'));
  panel.append(summary, element('p', 'description', '按实际时间输入激活、结束或告警的起止点。触发尝试只在该时点参与计算。'),
    editor, append, importFields, note, list);
  function renderPoints() {
    list.replaceChildren(...points.map(item => {
      const line = element('li');
      const identity = element('div');
      const time = element('time', '', item.point.at);
      time.dateTime = item.point.at;
      identity.append(element('strong', '', explain(item.point)), time);
      const go = button('查看此时点', () => selectPoint(item), 'quiet');
      const remove = button('移除', () => {
        const index = points.indexOf(item);
        points.splice(index, 1);
        update();
        (list.children[index]?.querySelector('button') || list.lastElementChild?.querySelector('button') || (append.hidden ? summary : append)).focus();
      }, 'quiet');
      line.append(identity, row(go, remove));
      return line;
    }));
  }
  function describeCount() {
    note.textContent = points.length + ' / ' + maxAppearanceHistoryPoints + ' 个样本';
    note.classList.remove('danger');
  }
  function update() {
    changed();
    renderPoints();
    describeCount();
  }
  function reject(message) {
    note.textContent = message;
    note.classList.add('danger');
  }
  function add(item) {
    if (points.length >= maxAppearanceHistoryPoints) return reject('每次比较最多 24 个样本。');
    if (item.key && points.some(point => point.key === item.key)) return reject('这条记录已添加。');
    points.push(item);
    points.sort((a, b) => compareAppearanceInstants(a.instant, b.instant));
    update();
  }
  function addManual() {
    const value = when.value.trim() || at.value.trim();
    const instant = comparisonInstant(value);
    if (!instant) {
      reject('请输入有效的样本时间，包含日期、秒和时区。');
      return when.focus();
    }
    const point = {at:value, kind:kind.value};
    if (kind.value.startsWith('fault_')) point.fault = target.value;
    else point.rule = target.value;
    if (kind.value === 'end') point.reason = reason.value;
    add({point, instant});
  }
  describeCount();
  return {panel, points};
}
