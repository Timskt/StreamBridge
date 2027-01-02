'use strict';

// GB numbers commonly contain 20 decimal digits. Preserve the user's prefix,
// leading zeroes and exact suffix even beyond Number.MAX_SAFE_INTEGER.
function channelSerial(first, offset) {
  const match = /^([a-zA-Z0-9._-]*?)(\d+)$/.exec(first);
  if (!match || first.length > 128) throw new Error('起始设备和通道 ID 需要以数字结尾，使用字母、数字、点、下划线或连字符。');
  const next = String(BigInt(match[2]) + BigInt(offset));
  if (next.length > match[2].length) throw new Error('编号超出起始 ID 的位数，请调整起始编号或数量。');
  return match[1] + next.padStart(match[2].length, '0');
}

function channelBatchSources(settings, media, platform, rtsp) {
  const sources = [];
  const shared = settings.mode === 'shared';
  for (let i = 0; i < settings.count; i++) {
    const serial = String(settings.first + i).padStart(2, '0');
    const id = settings.prefix + '-' + serial;
    if (!shared || !i) {
      const channel = {...media};
      if (!shared && settings.offset_ms) channel.start_ms += i * settings.offset_ms;
      if (channel.start_ms > 599999) throw new Error('第 ' + (i + 1) + ' 路入点超出 599999 毫秒，请缩小错开间隔。');
      sources.push(newSource({id:shared ? settings.prefix : id, virtual_source:channel, on_demand:true}));
    }
    const source = sources.at(-1);
    if (settings.protocol === 'rtsp') {
      source.rtsp_outputs.push({...rtsp, path:settings.path_prefix + serial});
    } else {
      source.targets.push(newTarget({...structuredClone(platform), id:'gb-' + id,
        name:settings.name + ' ' + serial, device_id:channelSerial(platform.device_id, i), channel_id:channelSerial(platform.channel_id, i)}));
    }
  }
  return sources;
}

function channelBatchCost(sources) {
  let channels = 0, filters = 0, pixels = 0, bitrate = 0, devices = 0;
  for (const source of sources) {
    const targets = [...source.targets, ...source.rtsp_outputs].filter(target => !target.disabled);
    if (!targets.length) continue;
    const spec = source.virtual_source;
    channels++;
    devices += targets.length;
    filters += new Set(targets.map(target => target.filter).filter(Boolean)).size;
    pixels += spec.width * spec.height * spec.fps;
    bitrate += spec.bitrate_kbps * targets.length;
  }
  const summary = devices + ' 路启用 · ' + channels + ' 个播放实例 · ' + (pixels / 1e6).toFixed(1) + ' 百万像素/秒';
  const network = '每路点播一次，按基础视频码率估算合计 ' + (bitrate / 1000).toFixed(2) + ' Mbit/s，另计音频与协议开销。';
  const extra = filters ? '另有 ' + filters + ' 组滤镜需额外编码，实际带宽按模板调整。' : '';
  const queue = channels > 2 ? '同时点播超过 2 个播放实例时会排队，建议使用共享进度。' : '仅在有订阅时启动播放。';
  return [summary, network + extra + queue];
}

// The wizard owns a detached draft. Credentials are supplied explicitly,
// never cloned from masked targets. Append only after validating the entire
// candidate against the same revision as the rest of the workbench.
function openChannelBatch() {
  if (readOnlyMode || !filterEnabled || dismissActionDialog) return;
  const previous = document.activeElement;
  const dialog = element('dialog', 'channel-batch');
  const heading = element('h2', '', '批量虚拟摄像机');
  heading.id = 'channel-batch-title';
  dialog.setAttribute('aria-labelledby', heading.id);
  const steps = element('ol', 'batch-steps');
  for (const name of ['内容与规格', '输出与鉴权', '逐路检查']) steps.append(element('li', '', name));
  const body = element('div', 'batch-body');
  const feedback = element('p', 'description');
  feedback.setAttribute('role', 'status');
  const footer = element('footer');
  const controller = new AbortController();
  const settings = {prefix:'virtual', name:'虚拟摄像机', first:1, count:2, mode:'shared', offset_ms:0, protocol:'gb', path_prefix:'/live/camera-'};
  const media = {file:'', start_ms:0};
  setChannelDefaults(media);
  const platform = {filter:''};
  const rtsp = {username:'', password:'', filter:''};
  const network = {rtsp_listen:config.rtsp_listen || '127.0.0.1:8554'};
  const candidateRevision = revision;
  const usesRTSP = () => settings.protocol === 'rtsp';
  let mediaReader, selectRoute, active = 0, selected = 0, sources;
  let busy = false;

  function close() {
    if (dismissActionDialog !== close) return;
    dismissActionDialog = undefined;
    controller.abort();
    mediaReader?.abort();
    dialog.close();
    dialog.remove();
    if (previous?.isConnected) previous.focus({preventScroll:true});
  }
  function report(text = '', failed = false) {
    feedback.textContent = text;
    feedback.classList.toggle('danger', failed);
  }
  function notify() {
    if (active !== 2) sources = undefined;
    report();
    if (active === 2) updateReview();
  }
  const input = (data, key, title, options = {}) => field(data, key, title, {required:true, notify, ...options});
  const number = (data, key, title, min, max, step = 1) => input(data, key, title, {min, max, step});
  function specs(grid, channel) {
    const start = number(channel, 'start_ms', '入点（毫秒）', 0, 599999);
    grid.append(channelCodecField(channel, notify),
      number(channel, 'width', '宽度（像素）', 16, 3840, 2), number(channel, 'height', '高度（像素）', 16, 2160, 2),
      number(channel, 'fps', '帧率（fps）', 1, 30), number(channel, 'bitrate_kbps', '码率（kbit/s）', 32, 64000), start,
      input(channel, 'audio', '音轨', {choices:{mute:'静音', g711a:'G.711 A 律', g711u:'G.711 μ 律'}}));
    start.querySelector('input').disabled = !!channel.file && !channelVideoFile(channel.file);
  }
  function content() {
    const left = element('div');
    const setup = panel('播放方式', '', null, left);
    const count = number(settings, 'count', '输出数量', 1, 32);
    const mode = input(settings, 'mode', '播放进度', {choices:{shared:'同一频道 · 共享进度', individual:'逐路独立 · 可错开'}});
    const protocol = input(settings, 'protocol', '输出协议', {choices:{gb:'GB28181', rtsp:'RTSP 拉流'}});
    setup.append(protocol, count, mode);
    const info = element('p', 'description wide');
    setup.append(info);
    const grid = panel('基础画面', '按需编码，循环播放。', null, left);
    specs(grid, media);
    const offset = number(settings, 'offset_ms', '逐路错开（毫秒）', 0, 599999);
    grid.append(offset);
    const right = element('section', 'panel channel-media');
    body.append(left, right);
    function sync() {
      const shared = settings.mode === 'shared';
      const image = !!media.file && !channelVideoFile(media.file);
      offset.hidden = shared || image;
      offset.querySelector('input').disabled = offset.hidden;
      const start = grid.querySelector('[data-field=start_ms]');
      start.disabled = image;
      if (image) {
        media.start_ms = settings.offset_ms = 0;
        start.value = offset.querySelector('input').value = '0';
      }
      info.textContent = shared ? (usesRTSP() ? '多条路径共用一次播放和编码，可分别设置鉴权、滤镜和启停。' :
        '多个设备共用一次播放和编码，可分别设置滤镜、注册时段和启停。') :
        '每路可改素材、入点和规格。超过两个播放实例同时点播时会排队。';
    }
    mode.addEventListener('change', sync);
    protocol.addEventListener('change', sync);
    mediaReader = new AbortController();
    renderChannelPicker(right, media, mediaReader.signal, {detached:true, titleText:'共用素材', onSelect() { sync(); notify(); }});
    right.append(element('small', '', '上传的文件将保留在素材库中。'));
    sync();
  }
  function filterPicker(target) {
    const choices = Object.create(null);
    choices[''] = '沿用频道画面';
    for (const filter of config.filters) if (filter.id) choices[filter.id] = filter.id;
    return input(target, 'filter', '水印与滤镜', {required:false, choices});
  }
  function online(parent, target) {
    const toggleTime = toggle('按时段注册', !!target.schedule, enabled => {
      if (enabled) target.schedule = newSchedule();
      else delete target.schedule;
      notify();
      refresh();
    }, false);
    const grid = panel('在线时段', '', toggleTime, parent);
    function refresh() {
      grid.replaceChildren();
      if (target.schedule) scheduleFields(grid, target.schedule, undefined, notify);
    }
    refresh();
  }
  function identities() {
    const left = element('div'), right = element('div');
    const shared = settings.mode === 'shared';
    if (usesRTSP()) {
      panel('路径规则', '路径前缀末尾追加序号。例如 /live/camera-01。', null, left).append(
        input(settings, 'prefix', shared ? '共享来源 ID' : '来源 ID 前缀'), number(settings, 'first', '起始序号', 1, 999999),
        input(settings, 'path_prefix', '路径前缀', {wide:true}), filterPicker(rtsp));
      const access = panel('RTSP 拉流', '监听地址供所有 RTSP 拉流路径共用。鉴权可在下一步逐路调整。', null, right);
      access.append(input(network, 'rtsp_listen', '监听地址', {wide:true, placeholder:'127.0.0.1:8554'}));
      credentials(access, rtsp, 'RTSP', {required:true, notify});
      body.append(left, right);
      return;
    }
    panel('编号规则', '从末尾数字开始逐路递增，保留前导零。默认使用设备 ID 注册。', null, left).append(
      input(settings, 'prefix', shared ? '共享来源 ID' : '来源 ID 前缀'), number(settings, 'first', '名称与目标起始序号', 1, 999999),
      input(settings, 'name', '通道名称前缀'), filterPicker(platform),
      input(platform, 'device_id', '起始设备 ID', {wide:true}), input(platform, 'channel_id', '起始通道 ID', {wide:true}));
    panel('GB28181 平台', '各设备共用以下平台参数。建议用环境变量引用，加入草稿后可逐路更改。', null, right).append(
      input(platform, 'server', 'SIP 服务器', {wide:true, placeholder:'主机地址:端口'}),
      input(platform, 'server_id', '服务器 ID'), input(platform, 'domain', 'SIP 域'),
      input(platform, 'username', '认证用户名', {secret:true}), input(platform, 'password', '密码', {secret:true}));
    online(right, platform);
    body.append(left, right);
  }
  function entries() {
    return sources.flatMap(source => (usesRTSP() ? source.rtsp_outputs : source.targets).map(target => ({source, target})));
  }
  function updateReview() {
    const all = entries();
    body.querySelectorAll('.batch-device').forEach((node, i) => {
      const {target} = all[i];
      if (usesRTSP()) {
        const path = channelValidPath(target.path) ? target.path : '待配置路径';
        node.replaceChildren(element('strong', '', path), element('small', '', target.disabled ? '停用' : '启用'));
      } else {
        const state = target.disabled ? '停用' : target.schedule ? target.schedule.start + ' – ' + target.schedule.end : '全天';
        node.replaceChildren(element('strong', '', target.name), element('small', '', state), element('span', '', target.channel_id));
      }
      node.setAttribute('aria-current', String(i === selected));
    });
    const [count, detail] = channelBatchCost(sources);
    body.querySelector('.batch-cost').replaceChildren(element('strong', '', count), element('p', 'description', detail));
  }
  function review() {
    const menu = element('section', 'panel batch-summary');
    const buttons = element('div', 'batch-devices');
    const right = element('div', 'batch-fields');
    const all = entries();
    selectRoute = index => {
      mediaReader?.abort();
      selected = index;
      const {source, target} = all[index];
      right.replaceChildren();
      const label = usesRTSP() ? '路径' : '设备';
      const enable = toggle('启用此' + label, !target.disabled, value => {
        if (usesRTSP()) setEnabled(target, value);
        else setTargetEnabled(target, value);
        notify();
      }, false);
      const fields = panel(label + ' ' + (index + 1) + ' / ' + all.length, '', enable, right);
      if (usesRTSP()) {
        fields.append(input(target, 'path', '拉流路径', {wide:true}), filterPicker(target));
        credentials(fields, target, 'RTSP', {required:true, notify});
      } else {
        fields.append(input(target, 'name', '通道名称'), input(target, 'id', '目标 ID'), input(target, 'device_id', '设备 ID'),
          input(target, 'channel_id', '通道 ID'), filterPicker(target));
      }
      if (settings.mode === 'individual') {
        fields.append(input(source, 'id', '来源 ID'));
        const media = source.virtual_source;
        const grid = panel('独立画面', '', null, right);
        specs(grid, media);
        const picker = element('section', 'panel channel-media');
        right.append(picker);
        mediaReader = new AbortController();
        renderChannelPicker(picker, media, mediaReader.signal, {detached:true, titleText:'此路素材', onSelect() {
          const start = grid.querySelector('[data-field=start_ms]');
          start.disabled = !channelVideoFile(media.file);
          if (start.disabled) {
            media.start_ms = 0;
            start.value = '0';
          }
          notify();
        }});
      } else fields.append(element('small', '', '共享来源 · ' + source.id));
      if (!usesRTSP()) online(right, target);
      updateReview();
    };
    all.forEach((entry, i) => buttons.append(button('', () => {
      try {
        if (i !== selected && valid()) selectRoute(i);
      } catch (error) { report(error.message, true); }
    }, 'batch-device')));
    menu.append(element('h3', '', usesRTSP() ? '待添加的路径' : '待添加的设备'), buttons, element('div', 'batch-cost'));
    body.append(menu, right);
    selectRoute(selected);
  }
  function valid() {
    const invalid = body.querySelector('input:invalid, select:invalid');
    if (invalid) { invalid.reportValidity(); return false; }
    if (body.querySelector('.channel-media[aria-busy=true]')) throw new Error('请等待素材检查完成。');
    if (active === 0 && !media.file) throw new Error('请先选用视频或图片素材。');
    if (active === 1 && usesRTSP()) {
      if (!channelEndpoint(network.rtsp_listen)) {
        body.querySelector('[data-field=rtsp_listen]').focus();
        throw new Error('监听地址须为主机:端口，端口范围为 1–65535。');
      }
      if (!channelValidPath(settings.path_prefix + '01')) {
        body.querySelector('[data-field=path_prefix]').focus();
        throw new Error('请使用字母、数字、点、下划线或连字符填写路径，各段用 / 分隔。');
      }
    }
    if (active === 1 && !usesRTSP() && platform.schedule && invalidSchedule(platform.schedule)) throw new Error('请检查注册时段、星期和日期。');
    return true;
  }
  function checkDraft() {
    const ids = new Set(config.sources.map(source => source.id));
    const targets = new Set(), numbers = new Set();
    for (const source of sources) {
      if (!channelValidPart(source.id)) throw new Error('请使用字母、数字、点、下划线或连字符填写来源 ID。');
      if (ids.has(source.id)) throw new Error('来源 ID 已存在 · ' + source.id);
      ids.add(source.id);
      const issue = channelProblem(source.virtual_source);
      if (issue) throw new Error(source.id + ' · ' + issue[1]);
    }
    if (usesRTSP()) {
      const paths = new Set(config.sources.flatMap(source => [source, ...(source.virtual_channels || [])])
        .flatMap(source => (source.rtsp_outputs || []).map(target => target.path?.replace(/^\//, ''))).filter(Boolean));
      for (const [i, {target}] of entries().entries()) {
        const path = target.path?.replace(/^\//, '');
        let problem;
        let key = 'path';
        if (!channelValidPath(target.path)) problem = '请使用字母、数字、点、下划线或连字符填写路径，各段用 / 分隔。';
        else if (paths.has(path)) problem = '此拉流路径已存在。';
        else if (!target.username?.trim() || /[\r\n\x00:"\\]/.test(target.username)) {
          key = 'username';
          problem = '请填写有效的用户名。';
        } else if (!target.password?.trim() || /[\r\n\x00]/.test(target.password)) {
          key = 'password';
          problem = '请填写有效的密码。';
        }
        if (problem) {
          if (i !== selected) selectRoute(i);
          body.querySelector('[data-field=' + key + ']')?.focus();
          throw new Error('路径 ' + (i + 1) + ' · ' + problem);
        }
        paths.add(path);
      }
      return;
    }
    for (const [i, {target}] of entries().entries()) {
      const prefix = '设备 ' + (i + 1) + ' · ';
      if (target.schedule && invalidSchedule(target.schedule)) throw new Error(prefix + '请检查注册时段、星期和日期。');
      if (!target.name?.trim() || !target.id) throw new Error(prefix + '请补齐名称和目标 ID。');
      if (targets.has(target.id)) throw new Error(prefix + '目标 ID 重复。');
      targets.add(target.id);
      for (const number of new Set([target.device_id, target.channel_id])) {
        if (!number || numbers.has(number)) throw new Error(prefix + '设备或通道 ID 为空或重复。');
        numbers.add(number);
      }
    }
  }
  async function check(commit) {
    if (busy || readOnlyMode) return;
    try {
      if (!valid()) return;
      checkDraft();
      busy = body.inert = footer.inert = true;
      report(commit ? '正在校验配置…' : '正在检查配置、环境与素材…');
      const draft = {...config, ...(usesRTSP() ? network : {}), sources:[...config.sources, ...sources]};
      const candidate = {config:draft, revision:candidateRevision};
      await request(commit ? 'validate' : 'trial', controller.signal, candidate);
      if (controller.signal.aborted) return;
      if (!commit) {
        if (!usesRTSP()) return report('预检通过。保存后仍需验证平台连接。');
        const result = await request('preview', controller.signal, candidate);
        if (controller.signal.aborted) return;
        return report(gatewayRunning && (result.restart || savedNeedsRestart) ?
          '预检通过。监听设置有变化，保存后需重启网关。' : '预检通过。保存并应用后，可使用配置的路径和凭据拉流。');
      }
      const first = config.sources.length;
      config.sources.push(...sources);
      if (usesRTSP()) config.rtsp_listen = network.rtsp_listen;
      close();
      changed();
      navigate('source', first, 'check');
      message('已将 ' + settings.count + ' 路' + (usesRTSP() ? ' RTSP 路径' : ' GB 设备') + '加入草稿。');
      page.querySelector('.channel-check button')?.focus({preventScroll:true});
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      report(error.message, true);
    } finally {
      busy = body.inert = footer.inert = false;
    }
  }
  function next() {
    try {
      if (!valid()) return;
      if (active === 1 && !sources) {
        sources = channelBatchSources(settings, media, platform, rtsp);
        selected = 0;
      }
      show(active + 1);
    } catch (error) { report(error.message, true); }
  }
  function show(step) {
    active = step;
    mediaReader?.abort();
    report();
    for (const [i, name] of [...steps.children].entries()) {
      if (i === step) name.setAttribute('aria-current', 'step');
      else name.removeAttribute('aria-current');
    }
    body.replaceChildren();
    body.dataset.stage = step;
    [content, identities, review][step]();
    body.scrollTop = 0;
    const back = button(step ? '上一步' : '取消', step ? () => show(step - 1) : close);
    const actions = step === 2 ? row(button('批量预检', () => check(false)), button('加入草稿', () => check(true), 'primary')) :
      row(button(step ? '生成清单' : '下一步', next, 'primary'));
    footer.replaceChildren(back, feedback, actions);
    if (step === 1 && sources) report('修改统一参数会重新生成清单，替换逐路调整。');
    heading.focus({preventScroll:true});
  }
  dismissActionDialog = close;
  const exit = button('×', close, 'quiet');
  exit.setAttribute('aria-label', '关闭批量向导');
  heading.tabIndex = -1;
  dialog.append(row(heading, exit), steps, body, footer);
  dialog.oncancel = event => { event.preventDefault(); close(); };
  dialog.onclose = close;
  document.body.append(dialog);
  dialog.showModal();
  show(0);
}
