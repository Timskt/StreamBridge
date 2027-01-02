"use strict";

const appearanceTypes = new Set(['text', 'clock', 'widget', 'image', 'video', 'box', 'eq', 'sharpen', 'denoise', 'dehaze']);
const appearanceModes = {'': '沿用范围设置', always: '常驻', manual: '手动', once: '单次定时', interval: '固定间隔',
  calendar: '日历时段', random: '随机间隔', variable: '变量条件', event: '事件', live_start: '开播首帧',
  live_duration: '按直播时长', after_playback: '视频播完后'};
const appearanceStates = {waiting: '等待触发', pending: '等待防抖', active: '已激活', cooldown: '冷却中', suppressed: '已取消',
  paused: '已暂停',
  finished: '已结束', idle: '无活动订阅', starting: '正在启动', gated: '等待其他规则或场景', queued: '等待编码配额',
  waiting_keyframe: '等待关键帧', retrying: '正在重试', standby: '断流占位', running: '正在出帧'};
const appearanceReasons = {always: '常驻', manual: '手动触发', event: '事件触发', once: '单次定时', interval: '固定间隔',
  random: '随机间隔', calendar: '进入时段', variable: '变量条件成立', cancelled: '主动取消', extended: '已续期',
  window_ended: '离开时段', trigger_cleared: '触发条件解除', missed: '已跳过过期时点', duration_elapsed: '时限已到',
  playback_ended: '素材播放结束', startup_timeout: '等待首帧超时', cooldown: '仍在冷却期', rejected: '调度未接受',
  live_duration: '有效直播时长已达到阈值', live_start: '首帧已送达', after_playback: '前置视频已播完'};
Object.assign(appearanceReasons, {paused:'暂停调度', resumed:'恢复调度', skip_armed:'已安排跳过', skip_cleared:'已撤销跳过', skipped:'已跳过本次触发'});
const appearanceSignals = {
  live_start: {first_frame: '成功送出首帧', no_live_output: '尚无直播输出'},
  after_playback: {playback_ended: '自然播完', cancelled: '主动取消', startup_timeout: '首帧超时', duration_elapsed: '时限已到'}
};
const appearanceOperators = {exists: '有有效值', eq: '等于', ne: '不等于', gt: '大于', ge: '大于或等于', lt: '小于', le: '小于或等于'};
const liveAppearanceRepeat = {once: '只触发一次', interval: '从每次触发起间隔', after_finish: '每次结束后再间隔'};
const liveAppearancePause = {no_live_output: '没有直播目标正在输出', output_stalled: '等待恢复视频输出',
  waiting_for_video: '等待直播首帧', awaiting_live_frame: '等待重启后的直播画面', active_playback: '等待本次播放结束', max_runs: '已达到触发次数上限', rule_paused:'规则已暂停'};
const liveAppearanceCheckpoint = {pending: '等待保存', ready: '已启用', unavailable: '无法保存，请检查配置目录权限和状态文件'};
const liveAppearanceMaxSeconds = 604800;
let refreshFilterAppearances;

function refreshAppearanceConfigState() {
  refreshFilterAppearances?.();
}

function appearanceOwners(filter) {
  return [filter, ...(filter.director_scenes || []), ...allLayers(filter)];
}

function appearanceIDSequence(filter) {
  const ids = new Set(appearanceOwners(filter).map(item => item.appearance?.id));
  let number = 1;
  return () => {
    while (ids.has('rule-' + number)) number++;
    return 'rule-' + number++;
  };
}

function copyAppearanceRules(filter, copy, ...children) {
  const next = appearanceIDSequence(filter);
  const rules = [copy, ...children].map(item => item.appearance).filter(Boolean);
  const ids = new Map(rules.map(rule => [rule.id, next()]));
  for (const rule of rules) {
    rule.id = ids.get(rule.id);
    if (rule.after_rule && ids.has(rule.after_rule)) rule.after_rule = ids.get(rule.after_rule);
  }
  return copy;
}

function appearanceVideo(layers) {
  return layers.some(layer => !layer.disabled && layer.type === 'video');
}

const liveOutputNames = {gb28181:'GB28181', rtsp:'RTSP', rtsp_publish:'RTSP 发布', srt:'SRT', whip:'WHIP'};

function liveOutputLabel(output) {
  const protocol = liveOutputNames[output.protocol] || '输出';
  return output.id ? protocol + ' · ' + output.id : protocol + ' · 未命名';
}

function liveOutputScope(output) {
  return output ? '仅 ' + liveOutputLabel(output) : '全部输出';
}

function liveOutputTargets(live) {
  return live.targets?.length ? live.targets.map(liveOutputLabel).join('，') : '暂无';
}

// Only paths and explicit IDs identify a writer. A publish destination can contain credentials.
function liveOutputIdentity({kind, target}) {
  if (kind === 'RTSP' && Object.hasOwn(target, 'path')) {
    if (typeof target.path !== 'string') return;
    const id = target.path.startsWith('/') ? target.path : '/' + target.path;
    if (id.length <= 128 && id.slice(1).split('/').every(validOutputID)) return {protocol:'rtsp', id};
  } else if (validOutputID(target.id)) {
    return {protocol:kind === 'RTSP' ? 'rtsp_publish' : kind.toLowerCase(), id:target.id};
  }
}

function appearanceBranches(source, templates) {
  const branches = new Map();
  const outputs = digitalViewOutputs(source);
  for (const output of outputs) {
    if (output.target.disabled) continue;
    const template = templates.get(output.target.filter);
    if (!template) continue;
    const key = output.sourceID + '/' + output.filterID;
    if (!branches.has(key)) {
      branches.set(key, {...template, sourceID:output.sourceID, filterID:output.filterID, labels:[], targets:[]});
    }
    const branch = branches.get(key);
    const routes = output.virtual ? digitalViewOutputs(output.target) : [output];
    if (output.virtual) {
      // A virtual channel can also be advertised by its parent's GB Catalog.
      routes.push(...outputs.filter(item => item.kind === 'GB28181' && item.target.virtual_channels?.includes(output.target.id)));
    }
    for (const route of routes) {
      if (route.target.disabled) continue;
      const target = liveOutputIdentity(route);
      if (target) branch.targets.push(target);
      branch.labels.push(target && !['gb28181','rtsp'].includes(target.protocol) ? liveOutputLabel(target) : route.label);
    }
  }
  return branches;
}

function liveGBOutputConflicts(source, filterID, outputIDs) {
  const main = source.targets || [];
  const lists = [[source.id, main.filter(target => target.filter === filterID)]];
  for (const channel of source.virtual_channels || []) {
    if (channel.filter !== filterID) continue;
    lists.push([source.id + '#' + channel.id, [...channel.targets || [],
      ...main.filter(target => target.virtual_channels?.includes(channel.id))]]);
  }
  const conflicts = [];
  for (const [branch, targets] of lists) {
    const seen = new Set();
    for (const {id} of targets) {
      if (!outputIDs.has(id)) continue;
      if (seen.has(id)) conflicts.push({branch, id});
      seen.add(id);
    }
  }
  return conflicts;
}

function validateLiveOutputDraft() {
  const scopes = new Map();
  for (const filter of config.filters) {
    const owners = [filter, ...(filter.director_scenes || []), ...allLayers(filter).filter(layer => !layer.disabled)];
    const ids = new Set(owners.map(owner => owner.appearance?.live_duration?.output)
      .filter(output => output?.protocol === 'gb28181').map(output => output.id));
    if (ids.size) scopes.set(filter.id, ids);
  }
  for (const source of config.sources) {
    for (const [filter, ids] of scopes) {
      const [collision] = liveGBOutputConflicts(source, filter, ids);
      if (collision) return '处理分支「' + collision.branch + '」有多个 GB28181 输出使用 ID「' + collision.id +
        '」。请为其中一个更换 ID，再保存模板「' + filter + '」的直播时长规则。';
    }
  }
  return '';
}

function liveOutputField(live, filter) {
  const label = element('label', 'wide appearance-live-output');
  const select = element('select');
  select.dataset.field = 'live_output';
  select.setAttribute('aria-label', '计时输出');
  const hint = element('small');
  label.append(element('span', '', '计时输出'), select, hint);
  const key = target => target.protocol + ':' + target.id;
  const choices = new Map();
  function refresh() {
    choices.clear();
    select.replaceChildren(new Option('全部输出 · 重叠时段只计一次', ''));
    const templates = new Map([[filter.id, {filter}]]);
    for (const source of config.sources) {
      if (source.disabled || !source.id || !filter.id) continue;
      const branches = appearanceBranches(source, templates);
      for (const branch of branches.values()) {
        for (const target of branch.targets) {
          const value = key(target);
          if (!choices.has(value)) choices.set(value, {target, origins:new Set(), conflict:false});
          const choice = choices.get(value);
          choice.origins.add(branch.sourceID);
        }
      }
    }
    const gb = new Set([...choices.values()].filter(choice => choice.target.protocol === 'gb28181').map(choice => choice.target.id));
    for (const source of config.sources) {
      for (const {id} of liveGBOutputConflicts(source, filter.id, gb)) choices.get('gb28181:' + id).conflict = true;
    }
    for (const [value, choice] of choices) {
      const origin = choice.origins.size === 1 ? [...choice.origins][0] : choice.origins.size + ' 条分支';
      select.add(new Option(liveOutputLabel(choice.target) + ' · ' + (choice.conflict ? 'ID 冲突' : origin), value));
    }
    const selected = live.output ? key(live.output) : '';
    const choice = choices.get(selected);
    const unbound = Boolean(selected && !choice);
    if (unbound) select.add(new Option('未绑定 · ' + liveOutputLabel(live.output), selected));
    select.value = selected;
    const advice = choice?.conflict ? '同一分支有多个同名输出，请先修改输出 ID。' :
      unbound ? '此模板没有启用该输出，规则将等待出帧。' :
      choice ? '在 ' + [...choice.origins].join('、') + ' 上分别计时，其他分支不累计。' :
        '各分支按成功送出视频的时段独立计时。主动发布需先填写输出 ID 才能单选。';
    hint.classList.toggle('danger', Boolean(choice?.conflict));
    hint.textContent = advice + '触发后，该分支的全部输出都会生效。';
    if (live.output && (unbound || live.output.id.length > 18)) hint.textContent = liveOutputLabel(live.output) + '。' + hint.textContent;
  }
  select.oninput = () => {
    if (!select.value) delete live.output;
    else if (choices.has(select.value)) live.output = choices.get(select.value).target;
    changed();
    refresh();
  };
  refresh();
  return {label, refresh};
}

function appearanceDefaults(old, mode, id, video) {
  const rule = {id, mode};
  if (mode !== 'always' && old?.persist_history) rule.persist_history = true;
  if (mode === 'live_start') {
    if (video) rule.playback = 'once';
    else rule.duration_seconds = 10;
    return rule;
  }
  if (mode === 'after_playback') return {...rule, duration_seconds: 15};
  if (mode === 'always') {
    if (video && old?.playback === 'loop') rule.playback = 'loop';
    return rule;
  }
  if (['once', 'interval', 'random'].includes(mode)) rule.start_at = old?.start_at || new Date(Date.now() + 60000).toISOString();
  if (mode === 'interval') rule.interval_seconds = old?.interval_seconds || 1800;
  if (mode === 'random') {
    rule.min_interval_seconds = old?.min_interval_seconds || 900;
    rule.max_interval_seconds = old?.max_interval_seconds || 1800;
  }
  if (mode === 'variable') rule.variable = old?.variable || {key: 'business:', operator: 'exists'};
  if (mode === 'event') rule.event = old?.event || 'alarm';
  if (mode === 'calendar' || old?.calendar && !['once', 'live_duration'].includes(mode)) rule.calendar = old?.calendar || newSchedule();
  if (video) rule.playback = old?.playback || 'once';
  const point = ['once', 'interval', 'random', 'event', 'live_duration'].includes(mode);
  rule.duration_seconds = old?.duration_seconds || (point && rule.playback !== 'once' ? 10 : 0);
  if (mode === 'live_duration') {
    rule.live_duration = {after_seconds: 3600, repeat: 'once', continuity: 'cumulative', ...old?.live_duration};
    return rule;
  }
  for (const key of ['cooldown_ms', 'debounce_ms']) if (old?.[key]) rule[key] = old[key];
  if (old?.repeat && (old.repeat !== 'extend' || rule.duration_seconds)) rule.repeat = old.repeat;
  return rule;
}

function appearanceTime(value) {
  return new Date(value).toLocaleString('zh-CN', {hour12: false});
}

function recentAppearanceEvents(entry, branchEvents, ruleID, limit) {
  const events = entry?.history ? entry.history.events || [] : (branchEvents || [])
    .filter(event => event.id === ruleID && event.action.startsWith('appearance'));
  return events.slice(-limit).reverse();
}

function appearanceDuration(seconds) {
  if (seconds < 60) return seconds + ' 秒';
  const parts = [];
  const hours = Math.floor(seconds / 3600);
  const minutes = Math.floor(seconds / 60) % 60;
  if (hours) parts.push(hours + ' 小时');
  if (minutes) parts.push(minutes + ' 分钟');
  if (seconds % 60) parts.push(seconds % 60 + ' 秒');
  return parts.join(' ');
}

function appearanceEditor({owner, filter, video, scope, caption, signal, remember, runtime}) {
  const section = element('details', 'appearance-editor wide');
  section.dataset.appearanceScope = scope;
  const modeLabel = element('span', 'appearance-mode');
  const summary = element('summary');
  summary.append(element('strong', '', '出现规则'), modeLabel);
  const body = element('div', 'appearance-body');
  const form = element('div', 'grid appearance-fields');
  const controls = element('div', 'appearance-controls');
  const actions = element('div', 'appearance-actions');
  const status = element('p', 'appearance-status');
  const liveStatus = element('dl', 'appearance-live-status');
  let previousLiveStatus = '';
  let previousHistory = '';
  const feedback = element('p', 'appearance-feedback');
  feedback.setAttribute('role', 'status');
  const history = element('details', 'appearance-history');
  const events = element('ol');
  history.append(element('summary', '', '最近触发'), events);
  section.append(summary, body);
  section.open = Boolean(owner.appearance && owner.appearance.mode !== 'always');
  let current, pending = false, refreshSamples, outputField, revision = 0;
  const simulationValues = new Map();

  function note(text, error = false) {
    feedback.hidden = !text;
    feedback.classList.toggle('danger', error);
    feedback.textContent = text;
  }

  function refreshRuntime(snapshot = runtime?.current()) {
    current = snapshot;
    const rule = owner.appearance;
    const entry = current?.appearances?.find(item => item.id === rule?.id);
    const draft = dirty || savedPendingApply || savedNeedsRestart;
    const labels = draft ? ['编辑内容待应用'] : [];
    if (entry) {
      labels.push(appearanceStates[entry.state] || entry.state);
      if (entry.output) labels.push(appearanceStates[entry.output] || entry.output);
      if (appearanceReasons[entry.reason]) labels.push(appearanceReasons[entry.reason]);
      if (entry.history?.checkpoint === 'unavailable') labels.push('无法保存规则历史');
      if (entry.skip_next) labels.push('下次符合条件时跳过');
      if (entry.next_at) labels.push('下次 ' + appearanceTime(entry.next_at));
      if (entry.expires_at) labels.push('结束 ' + appearanceTime(entry.expires_at));
      if (entry.cooldown_until) labels.push('冷却至 ' + appearanceTime(entry.cooldown_until));
    } else if (rule && !draft) {
      labels.push(runtime?.ready() ? '等待运行状态' : '主分支分配输出并应用后可在此查看。各分支状态见「调度监控」。');
    }
    const statusText = labels.join(' · ');
    if (status.textContent !== statusText) status.textContent = statusText;
    status.hidden = !labels.length;
    const live = entry?.live_duration;
    liveStatus.hidden = rule?.mode !== 'live_duration' || !live;
    const liveItems = [];
    if (!liveStatus.hidden) {
      if (runtime?.sourceID) liveItems.push(['运行分支', runtime.sourceID + ' · 主分支']);
      liveItems.push(['本轮有效直播', appearanceDuration(live.elapsed_seconds ?? 0)]);
      if (live.threshold_seconds) liveItems.push(['本轮阈值', appearanceDuration(live.threshold_seconds)]);
      if (live.remaining_seconds != null) liveItems.push(['下次还需', appearanceDuration(live.remaining_seconds)]);
      liveItems.push(['已触发', (live.runs ?? 0) + ' 次']);
      if (live.checkpoint) liveItems.push(['重启续计', liveAppearanceCheckpoint[live.checkpoint] || '状态未知']);
      if (live.pause_reason) liveItems.push(['计时状态', liveAppearancePause[live.pause_reason] || live.pause_reason]);
      liveItems.push(['已应用计时范围', liveOutputScope(live.output)], ['正在出帧', liveOutputTargets(live)]);
    }
    const liveKey = liveItems.map(pair => pair.join('\t')).join('\n');
    if (liveKey !== previousLiveStatus) {
      previousLiveStatus = liveKey;
      liveStatus.replaceChildren(...liveItems.map(([name, value]) => {
        const item = element('div');
        item.append(element('dt', '', name), element('dd', '', value));
        return item;
      }));
    }
    const blocked = pending || readOnlyMode || draft || !runtime?.ready();
    actions.querySelectorAll('button').forEach(control => {
      const disabled = blocked || !entry || entry.state === 'paused' || control.dataset.appearanceAction === 'cancel' && !['active', 'pending'].includes(entry.state);
      if (control.disabled !== disabled) control.disabled = disabled;
    });
    const items = recentAppearanceEvents(entry, current?.events, rule?.id, 6);
    history.hidden = !items.length;
    const historyKey = JSON.stringify(items);
    if (historyKey !== previousHistory) {
      previousHistory = historyKey;
      events.replaceChildren(...items.map(event => element('li', '',
        appearanceTime(event.time) + ' · ' + (appearanceReasons[event.result] || event.result))));
    }
  }

  function draftChange(update, focus) {
    remember?.();
    update();
    changed();
    draw();
    form.querySelector(focus)?.focus({preventScroll: true});
  }

  async function execute(action) {
    const rule = owner.appearance;
    if (!rule || !runtime?.ready() || pending || dirty || savedPendingApply || savedNeedsRestart) return;
    pending = true;
    refreshRuntime(current);
    try {
      const snapshot = await runtime.perform({action, rule: rule.id,
        ...(action === 'trigger' && rule.mode === 'event' ? {event: rule.event} : {})});
      if (signal.aborted || !snapshot) return;
      refreshRuntime(snapshot);
      note(action === 'cancel' ? '已取消此规则。' : '已提交触发。');
    } catch (error) {
      if (!signal.aborted) note(error.message, true);
    } finally {
      pending = false;
      if (!signal.aborted) refreshRuntime(current);
    }
  }

  function simulation(rule) {
    const panel = element('details', 'appearance-advanced');
    const grid = element('div', 'grid');
    const liveMode = rule.mode === 'live_duration';
    const signals = appearanceSignals[rule.mode];
    const eventSignal = element('select');
    const liveSample = {elapsed_seconds: 0, runs: 0, active: false};
    const at = element('input');
    at.placeholder = '不填则使用当前时间';
    let samples;
    if (signals) {
      for (const [code, title] of Object.entries(signals)) eventSignal.add(new Option(title, code));
      const label = element('label', 'wide');
      label.append(element('span', '', '模拟信号'), eventSignal);
      grid.append(label);
    } else if (liveMode) {
      const integer = (key, name, max) => {
        const label = element('label');
        const input = element('input');
        Object.assign(input, {type: 'number', min: 0, max, step: 1, value: '0', required: true});
        input.oninput = () => { liveSample[key] = input.valueAsNumber; };
        label.append(element('span', '', name), input);
        return label;
      };
      const playback = toggle('本次触发仍在播放', false, enabled => { liveSample.active = enabled; }, false);
      playback.classList.add('wide');
      grid.append(integer('elapsed_seconds', '本轮有效秒数', liveAppearanceMaxSeconds), integer('runs', '已触发次数', 1000000), playback,
        element('small', 'wide', '本轮时长从首次有效出帧、上次触发或上次播完时开始计算。'));
    } else {
      const label = element('label', 'wide');
      label.append(element('span', '', '模拟时间（RFC 3339）'), at);
      grid.append(label);
      if (rule.mode === 'variable') {
        samples = appearanceSampleFields(rule, grid, simulationValues);
        refreshSamples = samples.refresh;
      }
    }
    const run = button('计算规则', async () => {
      for (const input of grid.querySelectorAll('input[type="number"]')) if (!input.reportValidity()) return;
      run.disabled = true;
      const submitted = revision;
      try {
        const result = await simulateAppearanceRule(rule, video, at.value.trim(), samples?.payload() || '', signal,
          liveMode ? liveSample : undefined, signals ? eventSignal.value : undefined);
        if (signal.aborted || owner.appearance !== rule || revision !== submitted) return;
        if (signals) {
          note(result.matches ? '该信号会触发规则' : '该信号不会触发规则');
          return;
        }
        if (result.live_duration) {
          const preview = result.live_duration;
          const lines = [];
          if (preview.state !== 'waiting') lines.push(liveAppearancePause[preview.state] || '已达到触发阈值');
          if (preview.threshold_seconds) lines.push('本轮触发阈值 ' + appearanceDuration(preview.threshold_seconds));
          if (preview.remaining_seconds > 0) lines.push('还需有效直播 ' + appearanceDuration(preview.remaining_seconds));
          note(lines.join('\n'));
          return;
        }
        const lines = [result.in_window ? '在允许时段内' : '当前不在允许时段内'];
        if (result.window_start) lines.push(appearanceTime(result.window_start) + ' 至 ' + appearanceTime(result.window_end));
        if (result.matches != null) lines.push(result.matches ? '变量条件成立' : '变量条件未成立');
        if (result.next?.length) lines.push('后续命中', ...result.next.map(appearanceTime));
        note(lines.join('\n'));
      } catch (error) {
        if (!signal.aborted && owner.appearance === rule && submitted === revision) note(error.message, true);
      } finally {
        run.disabled = false;
      }
    });
    panel.append(element('summary', '', '模拟触发'), grid, run);
    return panel;
  }

  function draw() {
    revision++;
    const rule = owner.appearance;
    if (rule?.mode !== 'variable') simulationValues.clear();
    refreshSamples = undefined;
    outputField = undefined;
    modeLabel.textContent = appearanceModes[rule?.mode || ''];
    form.replaceChildren();
    actions.replaceChildren();
    controls.replaceChildren();
    note('');
    const mode = element('select');
    mode.dataset.field = 'appearance_mode';
    const playbackRules = appearanceOwners(filter).filter(item => item !== owner && !item.disabled && item.appearance?.playback === 'once')
      .map(item => item.appearance.id);
    for (const [value, title] of Object.entries(appearanceModes)) {
      if (video && value === 'after_playback') continue;
      mode.add(new Option(title, value));
    }
    mode.value = rule?.mode || '';
    mode.onchange = () => draftChange(() => {
      if (mode.value) owner.appearance = appearanceDefaults(rule, mode.value, rule?.id || appearanceIDSequence(filter)(), video);
      else delete owner.appearance;
      if (mode.value === 'after_playback') owner.appearance.after_rule = playbackRules[0] || '';
    }, '[data-field="appearance_mode"]');
    const modeField = element('label', 'wide');
    modeField.append(element('span', '', '触发方式'), mode);
    form.append(modeField);
    body.replaceChildren(element('p', 'description', caption), form);
    if (!rule) return;
    const followers = appearanceOwners(filter).map(item => item.appearance).filter(other => other?.mode === 'after_playback' && other.after_rule === rule.id);
    const id = field(rule, 'id', '规则 ID', {required: true, wide: true, hint: '供工作流和 API 引用。',
      rename: () => { for (const other of followers) other.after_rule = rule.id; }});
    id.querySelector('input').maxLength = 48;
    id.querySelector('input').pattern = '[-A-Za-z0-9._]+'.replace('-', '\\-');
    form.append(id);
    if (rule.mode === 'live_start') {
      form.append(element('small', 'wide', '直播目标首次成功送出视频帧时触发一次。仅预览不会触发。'));
    }
    if (rule.mode === 'after_playback') {
      const choices = Object.fromEntries(playbackRules.map(id => [id, id]));
      form.append(field(rule, 'after_rule', '前置视频规则', {choices, required: true, wide: true,
        hint: playbackRules.length ? '只在视频自然播完时触发。' : '请先为同一模板的视频选择「播完后恢复」。'}));
    }
    if (['once', 'interval', 'random'].includes(rule.mode)) {
      form.append(field(rule, 'start_at', '首次时间', {wide: true, required: !rule.calendar,
        placeholder: '2030-01-01T09:00:00+08:00', hint: '使用含时区偏移的日期时间。日历规则可留空，从窗口起点计算。'}));
    }
    if (rule.mode === 'interval') form.append(numberField(rule, 'interval_seconds', '间隔（秒）', 1, 86400));
    if (rule.mode === 'random') form.append(numberField(rule, 'min_interval_seconds', '最短间隔（秒）', 1, 86400),
      numberField(rule, 'max_interval_seconds', '最长间隔（秒）', 1, 86400));
    if (rule.mode === 'live_duration') {
      const live = rule.live_duration;
      const repeat = field(live, 'repeat', '触发频率', {choices: liveAppearanceRepeat, initial: 'once', wide: true});
      const select = repeat.querySelector('select');
      select.dataset.field = 'live_repeat';
      select.oninput = null;
      select.onchange = () => draftChange(() => {
        live.repeat = select.value;
        if (live.repeat === 'once') {
          delete live.interval_seconds;
          delete live.max_runs;
        } else if (!live.interval_seconds) live.interval_seconds = 3600;
      }, '[data-field="live_repeat"]');
      const continuity = field(live, 'continuity', '断流后如何计时', {wide:true,
        choices: {cumulative:'保留已计时长', continuous:'本轮从头计时'}, initial:'cumulative'});
      const restartHint = '从配置文件启动网关才能续接累计时长、触发次数和已跳过的排定次数。暂停与待跳过仅本次运行有效，重启后恢复调度，退出时正在播放的内容不重播。';
      const restart = field(live, 'restart', '网关重启后如何计时', {
        choices:{reset:'本轮与次数从头计', resume:'续接累计时长与次数'}, initial:'reset',
        hint:restartHint, wide:true
      });
      const reboot = restart.querySelector('select');
      function reconcileRestart() {
        const continuous = live.continuity === 'continuous';
        reboot.querySelector('[value=resume]').disabled = continuous;
        reboot.disabled = continuous;
        if (continuous) {
          delete live.restart;
          reboot.value = 'reset';
        }
        restart.querySelector('small').textContent = continuous ? '断流后从头计时的规则也会在网关重启后重新计时。' : restartHint;
      }
      continuity.addEventListener('input', () => { reconcileRestart(); });
      reconcileRestart();
      outputField = liveOutputField(live, filter);
      const first = numberField(live, 'after_seconds', '首次触发所需直播时间（秒）', 1, liveAppearanceMaxSeconds, '例如 3600 秒为 1 小时。');
      first.classList.add('wide');
      form.append(outputField.label, first, continuity, restart, repeat);
      if (select.value !== 'once') form.append(numberField(live, 'interval_seconds', '后续触发间隔（秒）', 1, liveAppearanceMaxSeconds),
        numberField(live, 'max_runs', '最多触发次数', 0, 10000, '含首次触发及跳过的排定次数，填 0 表示不限。'));
    }
    if (rule.mode === 'event') {
      const name = field(rule, 'event', '事件名称', {required: true, wide: true, placeholder: 'alarm'});
      name.querySelector('input').maxLength = 64;
      form.append(name);
    }
    if (rule.mode === 'variable') form.append(appearanceConditionEditor(rule, draftChange));
    const playbackControl = video ? field(rule, 'playback', '视频播放方式', {wide: true, choices: rule.mode === 'always' ?
      {'': '播放一次后恢复', loop: '循环'} : {'': '沿用默认行为', once: '播完后恢复', loop: '循环至结束或取消'}}) : null;
    if (playbackControl) form.append(playbackControl);
    if (rule.mode !== 'always') {
      const liveMode = rule.mode === 'live_duration' || Boolean(appearanceSignals[rule.mode]);
      const minimum = () => liveMode && rule.playback !== 'once' ? 1 : 0;
      const hint = liveMode ? (video ? '选择播完后恢复时可填 0。' : '请输入结束前持续的秒数。') : '填 0 随触发条件、窗口或素材结束。';
      const duration = numberField(rule, 'duration_seconds', '持续时间（秒）', minimum(), 3600, hint);
      if (liveMode && playbackControl) playbackControl.querySelector('select').addEventListener('input', () => {
        duration.querySelector('input').min = minimum();
      });
      form.append(duration);
      const retention = element('div', 'appearance-retention wide');
      const setting = toggle('重启后保留执行记录', Boolean(rule.persist_history), enable => {
        if (enable) rule.persist_history = true;
        else delete rule.persist_history;
      });
      const input = setting.querySelector('input');
      input.dataset.field = 'persist_history';
      input.setAttribute('aria-describedby', scope + '-retention-hint');
      const retentionHint = element('small', '', '保留 7 天内的计数和最近 10 条记录。仅从配置文件启动时生效。');
      retentionHint.id = scope + '-retention-hint';
      retention.append(setting, retentionHint);
      form.append(retention);
    }
    if (rule.mode !== 'always' && rule.mode !== 'live_duration' && !appearanceSignals[rule.mode]) {
      form.append(field(rule, 'repeat', '重复触发', {choices: {'': '忽略', ignore: '忽略（显式）', extend: '续期', restart: '重新开始'}}));
      const advanced = element('details', 'appearance-advanced wide');
      const grid = element('div', 'grid');
      advanced.append(element('summary', '', '冷却与防抖'), grid);
      grid.append(numberField(rule, 'cooldown_ms', '最短触发间距（毫秒）', 0, 600000),
        numberField(rule, 'debounce_ms', '触发等待（毫秒）', 0, 60000));
      form.append(advanced);
      if (rule.mode !== 'once') {
        const calendar = element('fieldset', 'appearance-calendar wide');
        calendar.append(element('legend', '', '日历时段'));
        if (rule.mode !== 'calendar') calendar.append(toggle('仅在指定时段内触发', Boolean(rule.calendar), enable => {
          draftChange(() => {
            if (enable) rule.calendar = newSchedule();
            else delete rule.calendar;
          }, '.appearance-calendar .switch input');
        }, false));
        if (rule.calendar) {
          const fields = element('div', 'grid');
          scheduleFields(fields, rule.calendar, remember);
          calendar.append(fields);
        }
        form.append(calendar);
      }
    }
    for (const [action, title] of [['trigger', rule.mode === 'event' ? '发送事件' : '立即触发'], ['cancel', '取消本次']]) {
      if (action === 'trigger' && !['manual', 'event'].includes(rule.mode) || action === 'cancel' && rule.mode === 'always') continue;
      const control = button(title, () => execute(action), action === 'cancel' ? 'quiet' : '');
      control.dataset.appearanceAction = action;
      actions.append(control);
    }
    controls.append(status, liveStatus, actions, simulation(rule), feedback, history);
    body.append(controls);
    refreshRuntime(current);
  }

  body.addEventListener('input', () => {
    revision++;
    note('');
  });
  form.addEventListener('input', event => {
    if (!['appearance_mode', 'live_repeat', 'condition_join'].includes(event.target.dataset.field) && !event.target.closest('.appearance-calendar')) remember?.();
  }, true);
  form.addEventListener('input', event => {
    if (event.target.dataset.field === 'key' && event.target.closest('.appearance-condition')) refreshSamples?.();
  });
  draw();
  refreshRuntime();
  return {section, refreshRuntime, refreshOutputs:() => outputField?.refresh()};
}

async function simulateAppearanceRule(rule, video, at, sample, signal, liveDuration, eventSignal) {
  const payload = JSON.stringify({rule, video, signal: eventSignal, ...(at ? {at} : {}), ...(liveDuration ? {live_duration: liveDuration} : {})});
  return request('appearance/simulate', signal, undefined, payload.slice(0, -1) + sample + '}');
}

function filterAppearanceRuntime(source, filter, running, signal, assignmentOptions) {
  let current, busy = false, version = 0, timer;
  const editors = new Set();
  assignmentOptions.addEventListener('input', event => {
    if (event.target.dataset.field === 'filter') editors.forEach(editor => editor.refreshOutputs());
  }, {signal});
  const ready = () => Boolean(running && source?.id &&
    [...source.targets, ...source.rtsp_outputs, ...source.srt_outputs, ...source.whip_outputs].some(output => output.filter === filter.id));
  const publish = () => editors.forEach(editor => editor.refreshRuntime(current));
  const refresh = async () => {
    if (busy || signal.aborted || document.hidden || !ready() || ![...editors].some(editor =>
      editor.section.open && editor.section.isConnected && editor.section.querySelector('.appearance-controls'))) return;
    busy = true;
    const generation = version;
    try {
      const query = new URLSearchParams({source: source.id, filter: filter.id});
      const result = await request('appearance?' + query, signal);
      if (!signal.aborted && version === generation && JSON.stringify(result.current) !== JSON.stringify(current)) {
        current = result.current;
        publish();
      }
    } catch (error) {
      if (!signal.aborted && error.status === 401) lock('编辑码已失效，请重新登录。');
    } finally {
      busy = false;
    }
  };
  const runtime = {sourceID:source?.id, current: () => current, ready, async perform(command) {
    version++;
    const result = await request('appearance', signal, {source: source.id, filter: filter.id, ...command});
    if (!signal.aborted) {
      current = result.current;
      publish();
    }
    return current;
  }};
  function schedule() {
    const visible = !document.hidden && [...editors].some(editor => editor.section.open && editor.section.isConnected);
    if (visible && !timer) {
      refresh();
      timer = setInterval(refresh, 3000);
    } else if (!visible && timer) {
      clearInterval(timer);
      timer = undefined;
    }
  }
  refreshFilterAppearances = publish;
  signal.addEventListener('abort', () => {
    clearInterval(timer);
    refreshFilterAppearances = undefined;
  }, {once: true});
  document.addEventListener('visibilitychange', schedule, {signal});
  return settings => {
    const editor = appearanceEditor({...settings, filter, signal, runtime});
    for (const previous of editors) if (!previous.section.isConnected) editors.delete(previous);
    editors.add(editor);
    editor.section.addEventListener('toggle', schedule, {signal});
    queueMicrotask(schedule);
    return editor.section;
  };
}
