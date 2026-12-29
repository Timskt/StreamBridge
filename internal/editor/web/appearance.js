"use strict";

const appearanceTypes = new Set(['text', 'clock', 'image', 'video', 'box', 'eq', 'sharpen', 'denoise', 'dehaze']);
const appearanceModes = {'': '沿用范围设置', always: '常驻', manual: '手动', once: '单次定时', interval: '固定间隔',
  calendar: '日历时段', random: '随机间隔', variable: '变量条件', event: '事件'};
const appearanceStates = {waiting: '等待触发', pending: '等待防抖', active: '已激活', cooldown: '冷却中', suppressed: '已取消',
  finished: '已结束', idle: '无活动订阅', starting: '正在启动', gated: '等待其他规则或场景', queued: '等待编码配额',
  waiting_keyframe: '等待关键帧', retrying: '正在重试', standby: '断流占位', running: '正在出帧'};
const appearanceReasons = {always: '常驻', manual: '手动触发', event: '事件触发', once: '单次定时', interval: '固定间隔',
  random: '随机间隔', calendar: '进入时段', variable: '变量条件成立', cancelled: '主动取消', extended: '已续期',
  window_ended: '离开时段', trigger_cleared: '触发条件解除', missed: '已跳过过期时点', duration_elapsed: '时限已到',
  playback_ended: '素材播放结束', startup_timeout: '等待首帧超时', cooldown: '仍在冷却期', rejected: '调度未接受'};
const appearanceOperators = {exists: '有有效值', eq: '等于', ne: '不等于', gt: '大于', ge: '大于或等于', lt: '小于', le: '小于或等于'};
let refreshFilterAppearances;

function refreshAppearanceConfigState() {
  refreshFilterAppearances?.();
}

function appearanceIDSequence(filter) {
  const items = [filter, ...(filter.director_scenes || []), ...allLayers(filter)];
  const ids = new Set(items.map(item => item.appearance?.id));
  let number = 1;
  return () => {
    while (ids.has('rule-' + number)) number++;
    return 'rule-' + number++;
  };
}

function copyAppearanceRules(filter, copy, ...children) {
  const next = appearanceIDSequence(filter);
  for (const item of [copy, ...children]) if (item.appearance) item.appearance.id = next();
  return copy;
}

function appearanceVideo(layers) {
  return layers.some(layer => !layer.disabled && layer.type === 'video');
}

function appearanceDefaults(old, mode, id, video) {
  const rule = {id, mode};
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
  if (mode === 'calendar' || old?.calendar && mode !== 'once') rule.calendar = old?.calendar || newSchedule();
  if (video) rule.playback = old?.playback || 'once';
  const point = ['once', 'interval', 'random', 'event'].includes(mode);
  rule.duration_seconds = old?.duration_seconds || (point && rule.playback !== 'once' ? 10 : 0);
  for (const key of ['cooldown_ms', 'debounce_ms']) if (old?.[key]) rule[key] = old[key];
  if (old?.repeat && (old.repeat !== 'extend' || rule.duration_seconds)) rule.repeat = old.repeat;
  return rule;
}

function appearanceTime(value) {
  return new Date(value).toLocaleString('zh-CN', {hour12: false});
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
  const feedback = element('p', 'appearance-feedback');
  feedback.setAttribute('role', 'status');
  const history = element('details', 'appearance-history');
  const events = element('ol');
  history.append(element('summary', '', '最近触发'), events);
  section.append(summary, body);
  section.open = Boolean(owner.appearance && owner.appearance.mode !== 'always');
  let current, pending = false;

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
      if (entry.next_at) labels.push('下次 ' + appearanceTime(entry.next_at));
      if (entry.expires_at) labels.push('结束 ' + appearanceTime(entry.expires_at));
      if (entry.cooldown_until) labels.push('冷却至 ' + appearanceTime(entry.cooldown_until));
    } else if (rule && !draft) {
      labels.push(runtime?.ready() ? '等待运行状态' : '分配输出并应用后可查看运行状态');
    }
    status.textContent = labels.join(' · ');
    status.hidden = !labels.length;
    const blocked = pending || readOnlyMode || draft || !runtime?.ready();
    actions.querySelectorAll('button').forEach(control => {
      control.disabled = blocked || !entry || control.dataset.appearanceAction === 'cancel' && !['active', 'pending'].includes(entry.state);
    });
    const items = current?.events?.filter(event => event.id === rule?.id && event.action.startsWith('appearance')).slice(-6).reverse() || [];
    history.hidden = !items.length;
    events.replaceChildren(...items.map(event => element('li', '',
      appearanceTime(event.time) + ' · ' + (appearanceReasons[event.result] || event.result))));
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
    const at = element('input');
    at.placeholder = '不填则使用当前时间';
    const sample = element('input');
    sample.placeholder = '例如 30 或 "online"';
    for (const [title, input] of [['模拟时间（RFC 3339）', at], ['模拟变量 JSON', sample]]) {
      if (input === sample && rule.mode !== 'variable') continue;
      const label = element('label', 'wide');
      label.append(element('span', '', title), input);
      grid.append(label);
    }
    const run = button('计算规则', async () => {
      run.disabled = true;
      try {
        const result = await simulateAppearanceRule(rule, video, at.value.trim(), sample.value.trim(), signal);
        if (signal.aborted || owner.appearance !== rule) return;
        const lines = [result.in_window ? '在允许时段内' : '当前不在允许时段内'];
        if (result.window_start) lines.push(appearanceTime(result.window_start) + ' 至 ' + appearanceTime(result.window_end));
        if (result.matches != null) lines.push(result.matches ? '变量条件成立' : '变量条件未成立');
        if (result.next?.length) lines.push('后续命中', ...result.next.map(appearanceTime));
        note(lines.join('\n'));
      } catch (error) {
        if (!signal.aborted && owner.appearance === rule) note(error.message, true);
      } finally {
        run.disabled = false;
      }
    });
    panel.append(element('summary', '', '模拟触发'), grid, run);
    return panel;
  }

  function draw() {
    const rule = owner.appearance;
    modeLabel.textContent = appearanceModes[rule?.mode || ''];
    form.replaceChildren();
    actions.replaceChildren();
    controls.replaceChildren();
    note('');
    const mode = element('select');
    mode.dataset.field = 'appearance_mode';
    for (const [value, title] of Object.entries(appearanceModes)) mode.add(new Option(title, value));
    mode.value = rule?.mode || '';
    mode.onchange = () => draftChange(() => {
      if (mode.value) owner.appearance = appearanceDefaults(rule, mode.value, rule?.id || appearanceIDSequence(filter)(), video);
      else delete owner.appearance;
    }, '[data-field="appearance_mode"]');
    const modeField = element('label', 'wide');
    modeField.append(element('span', '', '触发方式'), mode);
    form.append(modeField);
    body.replaceChildren(element('p', 'description', caption), form);
    if (!rule) return;
    const id = field(rule, 'id', '规则 ID', {required: true, wide: true, hint: '供工作流和 API 引用。'});
    id.querySelector('input').maxLength = 48;
    id.querySelector('input').pattern = '[-A-Za-z0-9._]+'.replace('-', '\\-');
    form.append(id);
    if (['once', 'interval', 'random'].includes(rule.mode)) {
      form.append(field(rule, 'start_at', '首次时间', {wide: true, required: !rule.calendar,
        placeholder: '2030-01-01T09:00:00+08:00', hint: '使用含时区偏移的日期时间。日历规则可留空，从窗口起点计算。'}));
    }
    if (rule.mode === 'interval') form.append(numberField(rule, 'interval_seconds', '间隔（秒）', 1, 86400));
    if (rule.mode === 'random') form.append(numberField(rule, 'min_interval_seconds', '最短间隔（秒）', 1, 86400),
      numberField(rule, 'max_interval_seconds', '最长间隔（秒）', 1, 86400));
    if (rule.mode === 'event') {
      const name = field(rule, 'event', '事件名称', {required: true, wide: true, placeholder: 'alarm'});
      name.querySelector('input').maxLength = 64;
      form.append(name);
    }
    if (rule.mode === 'variable') {
      const variable = rule.variable;
      const op = field(variable, 'operator', '判断条件', {choices: appearanceOperators, wide: true});
      const value = field(variable, 'value', '比较值', {wide: true, hint: '大小比较使用 JSON 数字。'});
      value.hidden = variable.operator === 'exists';
      op.addEventListener('input', () => {
        value.hidden = variable.operator === 'exists';
        if (value.hidden) {
          delete variable.value;
          value.querySelector('input').value = '';
        }
      });
      form.append(field(variable, 'key', '变量引用', {wide: true, required: true, placeholder: 'business:temperature'}), op, value);
    }
    if (video) form.append(field(rule, 'playback', '视频播放方式', {wide: true, choices: rule.mode === 'always' ?
      {'': '播放一次后恢复', loop: '循环'} : {'': '沿用默认行为', once: '播完后恢复', loop: '循环至结束或取消'}}));
    if (rule.mode !== 'always') {
      form.append(numberField(rule, 'duration_seconds', '持续时间（秒）', 0, 3600, '填 0 随触发条件、窗口或素材结束。'),
        field(rule, 'repeat', '重复触发', {choices: {'': '忽略', ignore: '忽略（显式）', extend: '续期', restart: '重新开始'}}));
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
    controls.append(status, actions, simulation(rule), feedback, history);
    body.append(controls);
    refreshRuntime(current);
  }

  form.addEventListener('input', event => {
    if (event.target.dataset.field !== 'appearance_mode' && !event.target.closest('.appearance-calendar')) remember?.();
  }, true);
  draw();
  refreshRuntime();
  return {section, refreshRuntime};
}

async function simulateAppearanceRule(rule, video, at, sample, signal) {
  // Keep the entered JSON literal intact so long integers retain all digits.
  let variable = '';
  if (sample) {
    try { JSON.parse(sample); } catch { throw new Error('模拟变量必须是有效 JSON。'); }
    variable = ',"variable":' + sample;
  }
  const payload = JSON.stringify({rule, video, ...(at ? {at} : {})});
  return request('appearance/simulate', signal, undefined, payload.slice(0, -1) + variable + '}');
}

function filterAppearanceRuntime(source, filter, running, signal) {
  let current, busy = false, version = 0, timer;
  const editors = new Set();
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
  const runtime = {current: () => current, ready, async perform(command) {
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
