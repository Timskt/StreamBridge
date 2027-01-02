'use strict';

// These are starting points for live tuning. They do not imply recognition
// of weather, people or objects and do not enable extra filter layers.
const enhancementPresets = [
  ['性能', '极简增强', {mode: 'auto', strength: 60, sample_seconds: 5}],
  ['性能', '均衡增强', {mode: 'auto', strength: 65, sample_seconds: 2, saturation: 3, denoise: 12}],
  ['性能', '高画质增强', {mode: 'auto', strength: 70, sample_seconds: 1, denoise: 30, detail: 26, dehaze: 12, highlights: 35}],
  ['环境光', '晴天', {mode: 'auto', strength: 45, highlights: 50}],
  ['环境光', '阴天', {mode: 'auto', strength: 55, contrast: 8, shadows: 10}],
  ['环境光', '逆光', {mode: 'auto', strength: 85, contrast: -4, shadows: 25, highlights: 48}],
  ['环境光', '黄昏', {mode: 'auto', strength: 68, shadows: 12, warmth: 16}],
  ['环境光', '夜间', {mode: 'auto', strength: 88, shadows: 24, highlights: 36, denoise: 32}],
  ['环境光', '红外灰阶', {mode: 'manual', strength: 100, gamma: 1.2, shadows: 12, saturation: -100, denoise: 18}],
  ['环境光', '薄雾', {mode: 'auto', contrast: 8, saturation: 6, strength: 50, dehaze: 55}],
  ['环境光', '雨天', {mode: 'auto', contrast: 5, highlights: 54, strength: 54, denoise: 24, detail: 8}],
  ['环境光', '雪景', {mode: 'auto', gamma: .96, contrast: -5, highlights: 90, saturation: -5, strength: 46}],
  ['环境光', '强灯', {mode: 'auto', contrast: -8, highlights: 85, strength: 58}],
  ['业务', '室内偏黄', {mode: 'manual', gamma: 1.08, warmth: -12, saturation: 4}],
  ['业务', '道路', {mode: 'auto', contrast: 10, shadows: 6, highlights: 70, strength: 63}],
  ['业务', '停车场', {mode: 'auto', contrast: 4, shadows: 24, highlights: 60, strength: 76}],
  ['业务', '工业现场', {mode: 'auto', contrast: 6, highlights: 78, strength: 48}],
  ['业务', '园区', {mode: 'auto', detail: 16, shadows: 8, highlights: 38}],
  ['业务', '仓库', {mode: 'auto', shadows: 28, denoise: 12, detail: 10}],
  ['业务', '门禁出入口', {mode: 'auto', strength: 82, shadows: 32, highlights: 62}],
  ['业务', '仪表', {mode: 'manual', contrast: 12, detail: 40, saturation: -18}],
  ['业务', '水面', {mode: 'auto', contrast: -6, highlights: 82, strength: 55}],
  ['业务', '屏幕', {mode: 'manual', contrast: 8, detail: 12, denoise: 8}],
  ['业务', '低码率', {mode: 'manual', gamma: 1.08, contrast: -2, saturation: -8, strength: 32, deblock: true, detail: 16}],
  ['风格', '自然', {mode: 'manual', contrast: 3, saturation: 5, strength: 36}],
  ['风格', '柔和', {mode: 'manual', gamma: 1.08, contrast: -10, saturation: -5}],
  ['风格', '鲜艳', {mode: 'manual', contrast: 10, saturation: 18, strength: 45}],
  ['风格', '高对比', {mode: 'manual', contrast: 20, strength: 85}],
  ['风格', '冷调', {mode: 'manual', warmth: -18, saturation: -4}],
  ['风格', '暖调', {mode: 'manual', warmth: 20, saturation: 4}],
  ['风格', '低饱和度', {mode: 'manual', saturation: -40, contrast: 4}],
  ['风格', '黑白', {mode: 'manual', strength: 100, saturation: -100}]
];

const enhancementReasons = {analysis: '仅分析', dark: '画面偏暗', bright: '画面偏亮', balanced: '曝光均衡',
  backlit: '逆光保护', flat: '低对比度', manual: '手动调节', override: '临时覆盖', locked: '已锁定', neutral: '强度为零', waiting: '等待测光'};
const enhancementHints = {image: '画面', fallback: '变量过期或无效，已回退至画面', weather: '画面 + 天气', daylight: '画面 + 日照', lux: '画面 + 照度'};
const enhancementEnvironmentKinds = {lux: '照度', daylight: '日照', weather: '天气'};
const enhancementEnvironmentHelp = {
  lux: 'Lux 数值，范围 0–250000。', daylight: '日照布尔值，true 为白天。',
  weather: '支持 clear、cloudy、fog、rain、snow、night、dusk。'
};
const enhancementHealth = {underexposed: '欠曝', overexposed: '过曝', possible_obstruction: '疑似遮挡，需现场核实',
  unchanged: '连续样本相同，需结合帧时间线排查停帧', lost_detail: '细节低于参考', view_changed: '区域分布变化，请复核视场',
  baseline_deviation: '亮度偏离同小时基线', local_detail_loss: '局部细节持续下降', baseline_detail_deviation: '清晰度持续低于同小时基线'};
const enhancementColor = {warm: '偏暖', cool: '偏冷', balanced: '均衡', insufficient: '中性色不足',
  monochrome: '单色', night_monochrome: '夜间单色'};
const enhancementDetailArea = {nw: '左上', ne: '右上', sw: '左下', se: '右下', full: '大范围'};
const enhancementStorage = {memory: '仅当前会话', loading: '正在读取', ready: '等待首次保存', restored: '已恢复', saved: '已保存', unavailable: '存储不可用，仅内存'};

function enhancementEvidence(data) {
  const lines = [];
  const detail = data.detail;
  if (detail?.state) {
    const withheld = {
      view_changed: '视场分布改变，暂停比较', exposure_changed: '曝光差异过大或剪切过多，暂停比较',
      insufficient: '可比较区域不足，需至少 3 区有清晰的参考纹理', no_trend: '未发现持续的纹理损失'
    };
    let message = withheld[detail.state];
    if (detail.area && detail.samples) {
      const since = new Date(detail.since).toLocaleTimeString('zh-CN', {hour12: false});
      message = enhancementDetailArea[detail.area] + '边缘强度 ' + detail.current + ' / ' + detail.reference +
        '，保留 ' + detail.retained_percent + '%。自 ' + since + ' 起连续 ' + detail.samples + ' / 3 次减弱';
    }
    if (message) {
      const count = ['view_changed', 'exposure_changed'].includes(detail.state) ? '' : ' · ' + (detail.compared || 0) + ' / 4 区可比';
      lines.push(['参考图' + count, message]);
    }
  }
  const base = data.baseline;
  if (base?.sample) {
    let message = base.samples >= 6 ? '本次已纳入基线' : '积累前 6 个样本，之后开始检测偏离';
    if (base.sample === 'exposure_outlier') message = '亮度偏离过大，本次排除';
    if (base.sample === 'detail_outlier') message = '清晰度低于基线一半，连续 ' + base.detail_samples + ' / 3 次，本次排除';
    lines.push([base.hour + ' 时基线', message]);
  }
  return lines.map(([name, message]) => {
    const line = element('div');
    line.append(element('dt', '', name), element('dd', '', message));
    return line;
  });
}

function enhancementEnvironmentStatus(data) {
  const inputs = (data.environment_inputs || []).map(kind => enhancementEnvironmentKinds[kind]).filter(Boolean);
  const label = data.environment === 'combined' ? '画面 + ' + inputs.join('、') : enhancementHints[data.environment] || '画面';
  return data.environment_ignored && data.environment !== 'fallback' ? label + ' · ' + data.environment_ignored + ' 项过期或无效' : label;
}

function enhancementEnvironmentFields(current, pickMode) {
  const mode = current.environments ? 'combined' : current.environment?.kind || '';
  const panel = element('details', 'enhancement-details');
  panel.dataset.enhancement = 'environment';
  panel.append(element('summary', '', '辅助变量' + (current.environment || current.environments?.length ? ' · 已绑定' : '')));
  const select = element('select');
  select.setAttribute('aria-label', '辅助数据来源');
  for (const [kind, name] of [['', '只用画面'], ['lux', '照度 · Lux'], ['daylight', '日照 · 布尔值'], ['weather', '天气 · 枚举'], ['combined', '组合变量']]) {
    select.add(new Option(name, kind));
  }
  select.value = mode;
  select.onchange = () => {
    const bindings = current.environments || (current.environment ? [current.environment] : []);
    delete current.environment;
    delete current.environments;
    if (select.value === 'combined') {
      current.environments = bindings.filter(binding => binding.variable.trim());
    } else if (select.value) {
      current.environment = bindings.find(binding => binding.kind === select.value) || {kind: select.value, variable: ''};
    }
    pickMode(select.value);
  };
  panel.append(select);
  if (mode === 'combined') {
    const bindings = Object.fromEntries((current.environments || []).map(({kind, variable}) => [kind, variable]));
    const sync = () => {
      current.environments = Object.entries(bindings).map(([kind, variable]) => ({kind, variable: variable.trim()})).filter(binding => binding.variable);
      panel.querySelector('summary').textContent = '辅助变量' + (current.environments.length ? ' · 已绑定' : '');
      changed();
    };
    const fields = element('div', 'enhancement-group');
    for (const [kind, label] of Object.entries(enhancementEnvironmentKinds)) {
      fields.append(field(bindings, kind, label + '变量', {placeholder: 'business:' + kind, hint: enhancementEnvironmentHelp[kind], notify: sync}));
    }
    panel.append(fields, element('p', 'description', '留空即跳过该来源。按照度、日照、天气 4∶2∶1 加权。各变量独立过期，全部失效后使用画面。'));
  } else if (current.environment) {
    panel.append(field(current.environment, 'variable', '变量引用', {required: true, placeholder: 'business:' + mode,
      hint: enhancementEnvironmentHelp[mode] + '变量到期或类型错误时只使用画面。'}));
  }
  return panel;
}

function enhancementMeter(filter, source, running, signal) {
  const card = element('section', 'enhancement-meter');
  const summary = element('p', 'description');
  const chart = element('div', 'enhancement-histogram');
  chart.setAttribute('role', 'img');
  chart.setAttribute('aria-label', '当前亮度分布');
  const values = element('dl', 'enhancement-metrics');
  const evidence = element('dl', 'enhancement-evidence');
  evidence.setAttribute('aria-label', '判定依据');
  const health = element('p', 'enhancement-health');
  const performance = element('p', 'description');
  const reason = element('strong');
  const empty = text => {
    reason.textContent = '';
    summary.textContent = text;
    chart.hidden = true;
    values.hidden = true;
    evidence.replaceChildren();
    health.textContent = performance.textContent = '';
  };
  card.append(row(element('h2', '', '已应用分支 · 来源测光'), reason), summary, chart, values, health, evidence, performance);
  empty('打开已应用效果或接收端后显示测光。草稿预览独立运行。');
  if (!running || !source?.id) return card;
  let timer;
  const update = async () => {
    try {
      if (document.hidden) return;
      const response = await request('status', signal);
      if (signal.aborted || !card.isConnected) return;
      const worker = response.processing?.find(item => item.source === source.id && item.filter === filter.id);
      const data = worker?.enhancement;
      if (!data?.samples || worker.state !== 'encoding') {
        const waiting = {queued: '等待编码资源。', waiting_keyframe: '等待可解码的关键帧。', retrying: '正在重试编码。', standby: '等待来源画面。'};
        empty(waiting[worker?.state] || (data ? '正在等待新样本。' : '打开已应用效果或接收端后显示测光。草稿对照独立运行。'));
        return;
      }
      const at = new Date(data.sampled_at).toLocaleTimeString('zh-CN', {hour12: false});
      reason.textContent = (enhancementReasons[data.reason] || '分析中') + (data.held && data.reason !== 'locked' ? ' · 保持参数' : '');
      summary.textContent = at + ' · 第 ' + data.samples + ' 次采样 · 置信度 ' + data.confidence + '% · ' + enhancementEnvironmentStatus(data);
      chart.hidden = values.hidden = false;
      const top = Math.max(...data.distribution, 1);
      chart.replaceChildren(...data.distribution.map((count, index) => {
        const bar = element('span');
        bar.style.height = Math.max(1, count * 100 / top) + '%';
        bar.title = '亮度 ' + index * 16 + '–' + (index * 16 + 15) + ' · ' + count + ' 点';
        return bar;
      }));
      chart.setAttribute('aria-label', '来源亮度分布，P10、P50、P90 分别为 ' + [data.p10, data.p50, data.p90].join('、'));
      values.replaceChildren();
      const metrics = [['画质评分', data.score + ' / 100'], ['平均亮度', data.mean],
        ['亮度 P10 / 50 / 90', [data.p10, data.p50, data.p90].join(' / ')], ['对比跨度', data.contrast],
        ['暗部 · 高光', data.shadows + '% · ' + data.highlights + '%'], ['清晰度 · 噪声估计', data.sharpness + ' · ' + data.noise],
        ['亮度熵 · 区域亮差', data.entropy.toFixed(2) + ' · ' + data.region_span],
        ['应用 Gamma', data.gamma.toFixed(2)], ['对比补偿', data.contrast_gain + '%'], ['测光覆盖', data.coverage + '%']];
      const signed = delta => (delta > 0 ? '+' : '') + delta;
      if (data.color) metrics.push(['色温趋势', enhancementColor[data.color.state] || '采样中'],
        ['中性色占比', data.color.candidates + '%'], ['红蓝差值', signed(data.color.red_blue)], ['自动冷暖补偿', signed(data.color.correction) + '%']);
      if (data.reference) metrics.push(['参考亮度 · 清晰度', data.reference.mean + ' · ' + data.reference.sharpness],
        ['与参考差值', signed(data.mean - data.reference.mean) + ' · ' + signed(data.sharpness - data.reference.sharpness)]);
      if (data.baseline) metrics.push([data.baseline.hour + ' 时亮度基线', data.baseline.samples ? data.baseline.mean + ' (' + signed(data.baseline.mean_delta) + ')' : '建样中'],
        ['时段样本', data.baseline.samples], ['清晰度基线', data.baseline.samples ? data.baseline.sharpness + ' (' + signed(data.baseline.sharpness_delta) + ')' : '建样中'],
        ['基线存储', enhancementStorage[data.baseline_storage] || '仅当前会话']);
      for (const [name, value] of metrics) {
        const metric = element('div');
        metric.append(element('dt', '', name), element('dd', '', String(value)));
        values.append(metric);
      }
      const notices = (data.health || []).map(key => enhancementHealth[key]).filter(Boolean);
      if (data.detail_area) notices.push(enhancementDetailArea[data.detail_area] + '纹理减弱，请对照参考图检查视场、镜头和对焦');
      if (data.alert) notices.unshift('连续 3 次低于评分阈值');
      health.textContent = notices.join(' · ');
      evidence.replaceChildren(...enhancementEvidence(data));
      performance.textContent = '共享编码器 · ' + worker.output_fps + ' fps · 最近延迟 ' + worker.latency_ms + ' ms · 最长间隔 ' + worker.max_gap_ms + ' ms' +
        (worker.cpu_percent != null ? ' · CPU ' + worker.cpu_percent + '%' : '') + (worker.rss_mib ? ' · RSS ' + worker.rss_mib.toFixed(1) + ' MiB' : '');
    } catch (error) {
      if (signal.aborted) return;
      if (error.status === 401) return lock('请重新登录。');
      empty('暂时无法读取测光状态，稍后自动重试。');
    } finally {
      if (!signal.aborted) timer = setTimeout(update, 2200);
    }
  };
  signal.addEventListener('abort', () => clearTimeout(timer), {once: true});
  void update();
  return card;
}

function enhancementRange(setting, key, title, initial, min, max, step = 1) {
  const label = element('label', 'enhancement-range');
  const output = element('output');
  const input = element('input');
  input.type = 'range';
  input.min = min;
  input.max = max;
  input.step = step;
  input.value = key === 'gamma' ? setting[key] || initial : setting[key] ?? initial;
  input.dataset.field = key;
  input.setAttribute('aria-label', title);
  output.textContent = input.value;
  input.oninput = () => {
    setting[key] = Number(input.value);
    output.textContent = input.value;
    changed();
  };
  label.append(element('span', '', title), input, output);
  return label;
}

// A coordinate map is usable offline and on protected templates. A user can
// optionally bring in a frame from the already authorized comparison. Stop
// displaying that local thumbnail as soon as the comparison is closed.
function enhancementMap(region, fields, minimum, signal) {
  const map = element('div', 'enhancement-map');
  const canvas = element('canvas');
  const rect = element('span');
  const status = element('small');
  status.setAttribute('role', 'status');
  map.setAttribute('aria-hidden', 'true');
  map.append(canvas, rect);
  const update = ({x, y, width, height}) => {
    Object.assign(rect.style, {left: x + '%', top: y + '%', width: width + '%', height: height + '%'});
    status.textContent = x + '%, ' + y + '%　' + width + '% × ' + height + '%';
    status.classList.toggle('danger', x + width > 100 || y + height > 100);
  };
  fields.addEventListener('input', () => update(region));
  update(region);
  const point = event => {
    const bounds = map.getBoundingClientRect();
    const fraction = value => Math.min(1000, Math.max(0, Math.round(value * 1000)));
    return [fraction((event.clientX - bounds.left) / bounds.width), fraction((event.clientY - bounds.top) / bounds.height)];
  };
  let start;
  map.onpointerdown = event => {
    if (start || !event.isPrimary || event.button !== 0) return;
    const [x, y] = point(event);
    start = {id: event.pointerId, x, y};
    map.setPointerCapture(event.pointerId);
  };
  map.onpointermove = map.onpointerup = event => {
    if (start?.id !== event.pointerId || !map.hasPointerCapture(event.pointerId)) return;
    const [x, y] = point(event);
    const next = {x: Math.min(x, start.x) / 10, y: Math.min(y, start.y) / 10,
      width: Math.abs(x - start.x) / 10, height: Math.abs(y - start.y) / 10};
    if (event.type === 'pointermove') return update(next);
    start = null;
    if (Math.min(next.width, next.height) < minimum) return update(region);
    Object.assign(region, next);
    for (const node of fields.querySelectorAll('input')) node.value = region[node.dataset.field];
    changed();
    update(region);
  };
  map.onpointercancel = map.onlostpointercapture = event => {
    if (start?.id !== event.pointerId) return;
    start = null;
    update(region);
  };
  const clear = () => {
    canvas.width = canvas.height = 0;
    canvas.hidden = true;
    map.style.removeProperty('aspect-ratio');
  };
  clear();
  signal.addEventListener('abort', clear, {once: true});
  const copy = button('取对照原画', () => {
    const frame = document.querySelector('#video-preview .comparison-side[aria-label="原画"] canvas:not([hidden])');
    if (!frame?.width || !frame.height || !preview?.comparison || preview.controller.signal.aborted) {
      status.textContent = '请先打开原画对比。含隐私层时仅可用网格。';
      return;
    }
    const scale = Math.min(480 / frame.width, 320 / frame.height, 1);
    canvas.width = Math.max(1, Math.round(frame.width * scale));
    canvas.height = Math.max(1, Math.round(frame.height * scale));
    canvas.getContext('2d').drawImage(frame, 0, 0, canvas.width, canvas.height);
    canvas.hidden = false;
    map.style.aspectRatio = canvas.width + '/' + canvas.height;
    preview.controller.signal.addEventListener('abort', clear, {once: true, signal});
    update(region);
  }, 'quiet');
  const box = element('div', 'enhancement-box');
  box.append(map, row(status, copy));
  return box;
}

function enhancementRegions(setting, parent, signal, local = false) {
  const key = local ? 'zones' : 'regions';
  const title = local ? '局部增强' : '测光区域';
  const box = element('details', 'enhancement-details');
  const list = element('div', 'enhancement-region-list');
  box.dataset.enhancement = key;
  box.append(element('summary'), element('p', 'description', local ?
    '拖框或填写原画百分比。最多 4 区，总面积限一帧，每边至少 8 像素。按顺序处理后再叠加隐私层。' :
    '拖框或填写原画百分比。最多 8 区，包含取并集，排除优先。仅影响采样，隐私遮挡请使用遮罩图层。'), list);
  let selected = 0;
  let view;
  function focusRegion() {
    // Keep the grid in reach without opening the numeric keyboard or scrolling
    // its top edge behind the sticky toolbar (which wraps on narrow screens).
    const control = list.querySelector('select, button');
    control.focus({preventScroll: true});
    const grid = (list.querySelector('.enhancement-map') || control).getBoundingClientRect();
    const top = toolbar.getBoundingClientRect().bottom + 8;
    const bottom = innerHeight - 8;
    const first = control.getBoundingClientRect().top;
    const start = grid.bottom - first <= bottom - top ? first : grid.top;
    const offset = Math.min(start - top, Math.max(0, grid.bottom - bottom));
    if (offset) window.scrollBy({top: offset, behavior: 'instant'});
  }
  const redraw = () => {
    view?.abort();
    view = new AbortController();
    signal.addEventListener('abort', () => view.abort(), {once: true, signal: view.signal});
    const regions = setting[key] || [];
    box.querySelector('summary').textContent = title + ' · ' + regions.length;
    list.replaceChildren();
    if (regions.length) {
      const choose = element('select');
      choose.setAttribute('aria-label', title + '选区');
      regions.forEach((region, index) => choose.add(new Option('区域 ' + (index + 1), index)));
      choose.selectedIndex = selected;
      choose.onchange = () => {
        selected = choose.selectedIndex;
        redraw();
        focusRegion();
      };
      const region = regions[selected];
      const group = element('div', 'enhancement-region');
      const minimum = local ? 1 : .1;
      const fields = element('div', 'enhancement-coordinates');
      fields.append(numberField(region, 'x', '左 %', 0, 100, '', .1), numberField(region, 'y', '上 %', 0, 100, '', .1),
        numberField(region, 'width', '宽 %', minimum, 100, '', .1), numberField(region, 'height', '高 %', minimum, 100, '', .1));
      group.append(row(choose, button('移除', () => {
        regions.splice(selected, 1);
        selected = Math.max(0, selected - 1);
        if (!regions.length) delete setting[key];
        changed();
        redraw();
        focusRegion();
      }, 'quiet')), enhancementMap(region, fields, minimum, view.signal), fields);
      if (local) {
        group.append(field(region, 'action', '处理方式', {choices: {shadows: '暗部提亮', highlights: '压制高光', detail: '细节增强', original: '混入原始色调'}}),
          enhancementRange(region, 'strength', '区内强度', 80, 1, 100), enhancementRange(region, 'feather', '柔边 %', 0, 0, 50));
      } else group.append(toggle('排除', !!region.exclude, value => {region.exclude = value;}));
      list.append(group);
    }
    const add = button(local ? '添加增强区' : '添加测光区', () => {
      const region = local ? {x: 25, y: 25, width: 50, height: 50, action: 'shadows', strength: 80, feather: 15} :
        {x: 0, y: 0, width: 20, height: 20, exclude: true};
      selected = (setting[key] ||= []).push(region) - 1;
      changed();
      redraw();
      focusRegion();
    });
    add.disabled = regions.length >= (local ? 4 : 8);
    list.append(add);
  };
  redraw();
  parent.append(box);
}

function enhancementReference(setting, parent, signal, redraw) {
  const box = element('details', 'enhancement-details enhancement-reference-file');
  box.dataset.enhancement = 'reference';
  const reference = element('p', 'description', setting.reference_file ? '图片参考 · ' + setting.reference_file :
    setting.reference ? '统计参考 · 下次采样起生效' : '未设置参考。可记录测光统计，或选用本机 PNG/JPEG。');
  const summary = element('summary', '', '参考画面与统计');
  const picker = element('div');
  const capture = button(setting.reference ? '更新统计参考' : '记为统计参考', () => {
    delete setting.reference_file;
    setting.reference = ((setting.reference || 0) % 2147483647) + 1;
    changed();
    redraw();
  });
  capture.title = '应用后记录下一份测光摘要，分支空闲后清除';
  const tools = row(capture);
  if (setting.reference || setting.reference_file) tools.append(button('清除参考', () => {
    delete setting.reference;
    delete setting.reference_file;
    changed();
    redraw();
  }, 'quiet'));
  box.append(summary, reference, tools, picker);
  let session;
  function sync() {
    if (!box.open) {
      session?.abort();
      picker.replaceChildren();
      return;
    }
    if (signal.aborted || picker.childNodes.length) return;
    session = new AbortController();
    signal.addEventListener('abort', () => session.abort(), {once: true, signal: session.signal});
    const image = {type: 'image', file: setting.reference_file};
    renderAssetPicker(picker, image, () => {
      delete setting.reference;
      setting.reference_file = image.file;
      changed();
      redraw();
      parent.querySelector('.enhancement-reference-file summary')?.focus({preventScroll: true});
    }, session.signal, () => {}, item => {
      if (item.width < 64 || item.height < 36 || item.width > 1280 || item.height > 1280 || item.width * item.height > 921600) {
        throw new Error('参考图至少 64×36，单边最多 1280，总像素最多 921600。');
      }
    });
  }
  box.addEventListener('toggle', sync, {signal});
  parent.append(box);
}

function enhancementEffects(setting, parent, filter) {
  const box = element('details', 'enhancement-details');
  box.dataset.enhancement = 'effects';
  const controls = element('div', 'enhancement-group');
  const protectedOutput = allLayers(filter).some(layer => ['mask', 'blur', 'mosaic'].includes(layer.type));
  const stabilization = toggle('轻度防抖', !!setting.stabilize, value => {setting.stabilize = value;});
  stabilization.querySelector('input').disabled = protectedOutput && !setting.stabilize;
  const model = field(setting, 'model', '本机模型', {choices: {'': '关闭', lowlight: 'AI · 低照度', sr2x: 'AI · 2× 超分辨率'}});
  model.querySelector('select').disabled = protectedOutput && !setting.model;
  controls.append(enhancementRange(setting, 'denoise', '时空降噪', 0, 0, 100),
    enhancementRange(setting, 'detail', '细节增强', 0, 0, 100), enhancementRange(setting, 'dehaze', '轻度去雾', 0, 0, 100),
    row(toggle('减轻方块', !!setting.deblock, value => {setting.deblock = value;}), stabilization), model,
    element('p', 'description', protectedOutput ? '防抖和模型改变画面坐标，含隐私层的模板禁用这些选项。' :
      '模型由运维人员安装，限 720p 像素预算。选择模型后先校验再应用。智能恢复可能生成原图中不存在的细节。'));
  box.append(element('summary', '', '降噪、细节与高级算法'), controls);
  parent.append(box);
}

function enhancementOptions(filter, source, running, workspace, signal) {
  const area = workspace.querySelector('.filter-canvas-column');
  const tools = workspace.querySelector('.filter-controls-column');
  workspace.classList.add('enhancement-workspace');
  const settings = element('section', 'enhancement-card');
  settings.dataset.filter = filter.id;
  const meter = enhancementMeter(filter, source, running, signal);
  area.append(meter);
  tools.append(settings);
  const state = element('div', 'enhancement-controls');
  let form;
  // A temporary off/on comparison must not erase the editor's regions and
  // reference. Saving while off omits the field and releases the old draft.
  let paused;
  const modes = element('div', 'enhancement-modes');
  modes.setAttribute('role', 'group');
  modes.setAttribute('aria-label', '增强模式');
  const heading = element('h2', '', '画质增强');
  const reset = button('恢复默认', () => {
    filter.enhancement = {mode: 'auto', strength: 65, sample_seconds: 2};
    preset.value = '';
    changed();
    redraw();
  }, 'quiet');
  const preset = element('select');
  preset.setAttribute('aria-label', '画质预设');
  preset.add(new Option('选择预设并微调', ''));
  const groups = new Map();
  enhancementPresets.forEach(([group, name], index) => {
    if (!groups.has(group)) {
      const optgroup = element('optgroup');
      optgroup.label = group;
      preset.append(optgroup);
      groups.set(group, optgroup);
    }
    groups.get(group).append(new Option(name, String(index)));
  });
  preset.onchange = () => {
    if (!preset.value) return;
    const before = filter.enhancement || paused || {};
    paused = undefined;
    const chosen = enhancementPresets[Number(preset.value)][2];
    filter.enhancement = {sample_seconds: before.sample_seconds || 2, ...chosen};
    for (const key of ['regions', 'zones', 'environment', 'environments', 'reference', 'reference_file', 'baseline', 'persist_baseline', 'alert_below', 'auto_color']) {
      if (before[key]) filter.enhancement[key] = before[key];
    }
    changed();
    redraw();
  };
  settings.append(row(heading, reset), modes, preset, state);
  const redraw = () => {
    const open = new Set(Array.from(state.querySelectorAll('details[open]'), node => node.dataset.enhancement));
    form?.abort();
    form = new AbortController();
    signal.addEventListener('abort', () => form.abort(), {once: true, signal: form.signal});
    const current = filter.enhancement;
    reset.disabled = !current;
    modes.replaceChildren();
    for (const [id, name] of [['', '关闭'], ['analyze', '仅分析'], ['auto', '自动'], ['manual', '手动']]) {
      const pick = button(name, () => {
        if ((current?.mode || '') === id) return;
        if (id) {
          const updated = {...(current || paused), mode: id};
          paused = undefined;
          delete updated.locked;
          delete updated.override_until;
          filter.enhancement = updated;
        } else {
          paused = current;
          delete filter.enhancement;
        }
        preset.value = '';
        changed();
        redraw();
        modes.querySelector('[aria-pressed=true]')?.focus({preventScroll: true});
      });
      pick.setAttribute('aria-pressed', String((current?.mode || '') === id));
      modes.append(pick);
    }
    state.replaceChildren();
    if (!current) {
      state.append(element('p', 'description', paused ? '重新选择模式可恢复本次参数。保存关闭状态后，将清除增强设置。' :
        '选择模式或预设启用。增强关闭时不会采样，现有图层与编码参数继续生效。'));
      return;
    }
    if (current.mode === 'auto') {
      const override = button(current.override_until ? '恢复自动' : '手动覆盖 5 分钟', () => {
        if (current.override_until) delete current.override_until;
        else current.override_until = new Date(Date.now() + 300000).toISOString();
        changed();
        redraw();
      }, 'quiet');
      override.disabled = current.locked;
      state.append(row(toggle('锁定参数', !!current.locked, value => {
        current.locked = value;
        if (value) delete current.override_until;
        redraw();
      }), override));
      if (current.override_until) state.append(element('small', '', '覆盖截至 ' + new Date(current.override_until).toLocaleString('zh-CN')));
    }
    if (current.mode !== 'analyze') {
      state.append(enhancementRange(current, 'strength', '强度', 65, 0, 100),
        enhancementRange(current, 'gamma', 'Gamma', 1, .72, 2.28, .01),
        enhancementRange(current, 'contrast', '对比', 0, -24, 24),
        enhancementRange(current, 'shadows', '暗部提亮', 0, -100, 100),
        enhancementRange(current, 'highlights', '高光保护', 0, 0, 100),
        enhancementRange(current, 'saturation', '饱和度', 0, -100, 100),
        enhancementRange(current, 'warmth', '冷暖', 0, -100, 100));
      enhancementEffects(current, state, filter);
      enhancementRegions(current, state, form.signal, true);
    }
    const sample = field(current, 'sample_seconds', '采样间隔（秒）', {min: 1, max: 60, initial: 2});
    if (!current.sample_seconds) sample.querySelector('input').value = 2;
    const diagnostics = element('details', 'enhancement-details');
    diagnostics.dataset.enhancement = 'diagnostics';
    const diagnosisFields = element('div', 'enhancement-group');
    const persist = toggle('重启后恢复基线', !!current.persist_baseline, value => {current.persist_baseline = value;});
    const persistInput = persist.querySelector('input');
    const baseline = toggle('按小时维护基线', !!current.baseline, enabled => {
      current.baseline = enabled;
      if (!enabled) {
        persistInput.checked = false;
        delete current.persist_baseline;
      }
      persistInput.disabled = !enabled;
    });
    persistInput.disabled = !current.baseline;
    diagnosisFields.append(sample, baseline, persist,
      element('p', 'description', '仅保存最近 7 天的分时统计。管理员需设置独立私有目录 STREAMBRIDGE_ENHANCEMENT_STATE。'),
      field(current, 'alert_below', '低分提醒阈值', {min: 0, max: 100, initial: 0,
        hint: '0 关闭。连续 3 次低分后提示，可绑定「工作流 → 网关告警 → 画质连续低分」。'}));
    const color = toggle('色温检测与自动校正', !!current.auto_color, value => {current.auto_color = value;});
    diagnostics.append(element('summary', '', '采样与健康诊断'), diagnosisFields, color,
      element('p', 'description', '自动模式根据中性色缓慢校正偏色，最多 ±8%。手动和仅分析模式只检测。切换此项后等待新关键帧。'));
    state.append(diagnostics);
    enhancementRegions(current, state, form.signal);
    enhancementReference(current, state, form.signal, redraw);
    const hints = enhancementEnvironmentFields(current, () => {
      changed();
      redraw();
      state.querySelector('[data-enhancement=environment] select')?.focus({preventScroll: true});
    });
    state.append(hints, element('p', 'description', 'Gamma、对比、策略和多数测光设置可在播应用。启停、采样间隔、高级算法、分区或图片参考变动时，分支重建并等待关键帧。'));
    for (const section of state.querySelectorAll('details')) section.open = open.has(section.dataset.enhancement);
  };
  redraw();
  if (running) settings.append(button('保存并应用全部配置', () => action('save', true), 'primary enhancement-apply'));
}
