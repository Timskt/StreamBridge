'use strict';

function channelValidPart(value) {
  return typeof value === 'string' && /^[A-Za-z0-9._-]+$/.test(value) && value !== '.' && value !== '..';
}

function channelValidPath(value) {
  return typeof value === 'string' && value.replace(/^\//, '').split('/').every(channelValidPart);
}

function channelEndpoint(value) {
  const match = /^([A-Za-z0-9._-]*|\[[\da-f:.]+\]):(\d+)$/i.exec(value);
  if (!match || Number(match[2]) < 1 || Number(match[2]) > 65535) return;
  if (match[1].startsWith('[')) {
    try { return {host:new URL('http://' + match[1]).hostname, port:Number(match[2])}; }
    catch { return; }
  }
  return {host:match[1].toLowerCase().replace(/\.$/, ''), port:Number(match[2])};
}

function openChannelWizard(kind) {
  if (readOnlyMode || !filterEnabled || dismissActionDialog) return;
  const previous = document.activeElement;
  const source = newVirtualChannel(kind);
  const channel = source.virtual_source;
  const destinations = {
    pull:{title:'RTSP 拉流路径', items:source.rtsp_outputs, key:'path',
      hint:'每条路径独立鉴权。客户端使用 RTSP 交错 TCP 拉取。'},
    gb:{title:'GB28181 目标', items:source.targets, key:'id',
      hint:'同一服务器下，各目标的设备、通道和注册 ID 需彼此区分。用户名仅用于认证。'},
    push:{title:'RTSP 主动发布', items:source.rtsp_outputs, key:'publish_url',
      hint:'远端需允许 ANNOUNCE 和 RECORD。地址含凭据时，独立账号留空。'},
    srt:{title:'SRT 发布', items:source.srt_outputs, key:'url',
      hint:'8 kHz 单声道 G.711 使用 MPEG-TS 私有映射，接收端需识别 G711 注册描述符和私有 PES。'},
    whip:{title:'WHIP 发布', items:source.whip_outputs, key:'url',
      hint:'接收端 SDP 需接受所选视频编码和可选的 8 kHz 单声道 G.711。使用完整 ICE，无 STUN、TURN 或 trickle ICE。'}
  };
  const routes = [];
  const sip = {...config.sip};
  const rtsp = {rtsp_listen:config.rtsp_listen || ''};
  const existing = config.sources.flatMap(entry => [entry, ...(entry.virtual_channels || [])]);
  const hasGB = existing.some(entry => entry.targets?.length);
  const safeToken = /^[A-Za-z0-9._-]+$/;
  const invalidField = 'input:invalid, select:invalid, textarea:invalid';
  let selected = 0, outputEditor, startedOutputs = false;
  const hasOtherEdits = dirty;
  const candidateRevision = revision;
  const dialog = element('dialog', 'channel-batch channel-wizard');
  const heading = element('h2', '', '新建直播频道');
  heading.id = 'channel-wizard-title';
  heading.tabIndex = -1;
  dialog.setAttribute('aria-labelledby', heading.id);
  const steps = element('ol', 'batch-steps');
  const stages = ['频道内容', '配置输出', '检查与应用'];
  steps.append(...stages.map(name => element('li', '', name)));
  const body = element('div', 'batch-body');
  const feedback = element('p', 'description');
  feedback.id = 'channel-wizard-feedback';
  feedback.setAttribute('role', 'status');
  const footer = element('footer');
  let step, mediaReader, trialReader;
  let committing = false;

  function close() {
    if (dismissActionDialog !== close) return;
    dismissActionDialog = undefined;
    outputEditor?.observer.disconnect();
    trialReader?.abort();
    mediaReader?.abort();
    dialog.close();
    dialog.remove();
    if (previous?.isConnected) previous.focus({preventScroll:true});
  }
  function report(detail = '', failed = false) {
    feedback.textContent = detail;
    feedback.classList.toggle('danger', failed);
  }
  function notify() {
    const error = body.querySelector('[aria-describedby=channel-wizard-feedback]');
    error?.removeAttribute('aria-invalid');
    error?.removeAttribute('aria-describedby');
    report();
  }
  const exit = button('×', () => { if (!committing) close(); }, 'quiet');
  exit.setAttribute('aria-label', '关闭频道向导');

  function content() {
    const left = element('div');
    const grid = panel('频道参数', '线路按需启动。多个观众共享同一条编码流。', null, left);
    const encoding = channelEncodingFields(channel, notify).filter(node => !channel.signal || !node.querySelector('[data-field=fit]'));
    grid.append(field(source, 'id', '频道 ID', {wide:true, required:true, notify}), ...encoding);
    const media = element('section', 'panel channel-media');
    body.append(left, media);
    if (channel.signal) renderChannelSignal(media, channel, true, notify);
    else {
      mediaReader = new AbortController();
      renderChannelPicker(media, channel.playlist?.[0] || channel, mediaReader.signal, {
        detached:true, onlyImage:kind === 'image', videoOnly:kind === 'video', timed:kind === 'playlist',
        titleText:kind === 'playlist' ? '首条节目素材' : '频道素材', onSelect:notify
      });
      media.append(element('small', '', kind === 'playlist' ? '开播后可在「节目编排」添加更多节目。上传的素材会保留在素材库中。' :
        '上传的素材会保留在素材库中。'));
    }
  }

  function addOutput(type) {
    const {items} = destinations[type];
    let output;
    if (type === 'pull') {
      const paths = new Set([...existing, source].flatMap(item => item.rtsp_outputs || [])
        .map(entry => entry.path?.replace(/^\//, '')));
      const base = 'live/' + source.id;
      let path = base;
      for (let suffix = 2; paths.has(path); suffix++) path = base + '-' + suffix;
      output = {path:'/' + path};
    } else if (type === 'gb') {
      let number = 1;
      while (items.some(target => target.id === 'gb-' + number)) number++;
      output = newTarget({id:'gb-' + number});
    } else output = type === 'push' ? {publish_url:''} : {url:''};
    setEnabled(output, routes.length === 0);
    items.push(output);
    selected = routes.push({type, output}) - 1;
  }

  // Route labels never include publish URLs, credentials or unvalidated paths.
  function routeName({type, output}) {
    if (type === 'pull' && channelValidPath(output.path)) return output.path;
    if (type === 'gb' && output.id && safeToken.test(output.id)) return output.id;
    const number = routes.filter(route => route.type === type).findIndex(route => route.output === output) + 1;
    return publishedOutputName(output, destinations[type].title + ' ' + number);
  }

  function format(output) {
    const template = output.filter && config.filters.find(item => item.id === output.filter);
    const audio = template?.mute ? '静音' : channelAudioNames[channel.audio];
    return [output.filter ? 'H.264' : channelCodecName(channel), audio, output.filter].filter(Boolean).join(' · ');
  }

  function optionsGroup(parent, name) {
    const details = element('details', 'channel-wizard-options');
    const grid = element('div', 'grid');
    details.append(element('summary', '', name), grid);
    parent.append(details);
    return grid;
  }

  function platformFields(grid, output, update) {
    const input = (key, label, options) => field(output, key, label, {required:true, notify:update, ...options});
    grid.append(input('id', '目标 ID'), input('server', 'SIP 服务器', {placeholder:'主机地址:端口'}),
      input('server_id', '服务器 ID'), input('domain', 'SIP 域'),
      input('device_id', '设备 ID'), input('channel_id', '通道 ID'));
    credentials(grid, output, 'GB28181', {required:true, notify:update});
    grid.append(input('registration_id', '注册 ID', {placeholder:'默认使用设备 ID', required:false}),
      input('name', '通道名称', {placeholder:'默认使用通道 ID', required:false}));
    const parent = grid.parentElement;
    const advanced = optionsGroup(parent, '媒体地址与注册参数');
    advanced.append(input('media_ips', '独立媒体服务器 IPv4', {list:true, wide:true, required:false,
      hint:'留空仅允许信令服务器。额外授权的地址用逗号或换行分隔。'}),
      input('register_expires_seconds', '注册有效期（秒）', {min:60, max:86400}),
      input('keepalive_seconds', '心跳间隔（秒）', {min:5, max:3600}),
      input('stream_mode', '点播起始方式', {wide:true, choices:{auto:'自动 · 等待下一关键帧', main:'主码流 · 就绪后立即发送'}}));
    const playback = toggle('默认允许点播', !output.playback_paused, allowed => {
      if (allowed) delete output.playback_paused;
      else output.playback_paused = true;
      update();
    }, false);
    const hours = element('div', 'grid channel-calendar');
    const schedule = toggle('按时段注册', !!output.schedule, enabled => {
      if (enabled) output.schedule = newSchedule();
      else delete output.schedule;
      refreshHours();
      update();
    }, false);
    function refreshHours() {
      hours.replaceChildren();
      if (output.schedule) scheduleFields(hours, output.schedule, undefined, update);
    }
    parent.append(row(playback, schedule), hours);
    refreshHours();
  }

  function editOutputs() {
    const menu = element('section', 'panel channel-wizard-menu');
    const list = element('div', 'channel-wizard-list');
    const properties = element('div', 'channel-wizard-outputs');
    const protocol = element('select');
    protocol.setAttribute('aria-label', '新增输出类型');
    for (const [type, value] of Object.entries(destinations)) protocol.add(new Option(value.title, type));
    const add = button('添加输出', () => {
      addOutput(protocol.value);
      draw();
      focusField(selected);
    });
    const count = element('span');
    menu.append(row(element('h2', '', '输出列表'), count), row(protocol, add), list,
      element('small', '', '首条默认启用。停用时仍需填写完整，保存后可单独开启。'));
    const sipFields = optionsGroup(properties, '共享 SIP 与 RTP 设置');
    sipFields.parentElement.open = !hasGB;
    sipFields.append(element('small', 'wide', '所有 GB 目标共用。通配监听时需填写平台可达的通告地址。'),
      field(sip, 'listen_address', 'SIP 监听地址', {required:true, notify}),
      field(sip, 'advertised_ip', '通告 IPv4', {placeholder:'默认随监听地址', notify}),
      field(sip, 'rtp_listen_ip', '媒体监听 IPv4', {wide:true, placeholder:'可选', notify}),
      field(sip, 'rtp_port_min', 'RTP 起始端口', {min:1024, max:65535, notify}),
      field(sip, 'rtp_port_max', 'RTP 结束端口', {min:1024, max:65535, notify}));
    const listener = optionsGroup(properties, '共享 RTSP 服务');
    listener.append(field(rtsp, 'rtsp_listen', '监听地址', {wide:true, placeholder:'127.0.0.1:8554', notify,
      hint:'所有拉流路径共用。留空时仅本机可访问，修改后重启网关生效。'}));
    const cards = [];
    body.append(menu, properties);

    function revealSelection() {
      const target = list.children[selected];
      if (!target) return;
      const top = target.offsetTop - 3;
      const bottom = target.offsetTop + target.offsetHeight + 3;
      if (top < list.scrollTop) list.scrollTop = top;
      else if (bottom > list.scrollTop + list.clientHeight) list.scrollTop = bottom - list.clientHeight;
    }
    function choose(index) {
      selected = index;
      notify();
      cards.forEach((card, i) => {
        card.hidden = i !== selected;
        list.children[i].setAttribute('aria-current', String(i === selected));
      });
      const type = routes[selected]?.type;
      listener.parentElement.hidden = type !== 'pull';
      sipFields.parentElement.hidden = type !== 'gb';
      revealSelection();
    }
    function focusField(index, input) {
      choose(index);
      const node = input || cards[index]?.querySelector('[data-field]') || protocol;
      const details = node.closest('details');
      if (details) details.open = true;
      node.focus();
      node.scrollIntoView({block:'nearest'});
    }
    function append(route, index) {
      const {output, type} = route;
      const gb = type === 'gb';
      const pull = type === 'pull';
      const {title, hint} = destinations[type];
      const entry = button('', () => {
        choose(index);
        cards[index].querySelector('h2').scrollIntoView({block:'nearest'});
      }, 'channel-wizard-entry');
      const name = element('strong'), status = element('span'), detail = element('small');
      entry.append(name, status, detail);
      list.append(entry);
      function update() {
        name.textContent = routeName(route);
        name.title = name.textContent;
        detail.textContent = pull || gb ? [title, output.filter, output.schedule && '定时注册'].filter(Boolean).join(' · ') : format(output);
        status.textContent = output.disabled ? '停用' : '启用';
        entry.classList.toggle('enabled', !output.disabled);
        encoding.textContent = format(output);
        notify();
      }
      const enable = toggle('启用输出', !output.disabled, enabled => {
        setEnabled(output, enabled);
        update();
      }, false);
      const grid = panel(title, '', enable, properties);
      const card = grid.parentElement;
      cards.push(card);
      const encoding = element('strong', 'channel-wizard-format');
      const compatibility = element('p', 'description');
      compatibility.append(encoding, document.createTextNode(hint));
      grid.before(compatibility);
      if (gb) platformFields(grid, output, update);
      else if (pull || type === 'push') {
        grid.append(pull ? field(output, 'path', '路径', {required:true, wide:true, notify:update, placeholder:'/live/channel'}) :
          field(output, 'publish_url', '发布地址', {required:true, secret:true, wide:true, notify:update,
            placeholder:'${RTSP_PUBLISH_URL}', hint:'支持 rtsp:// 和 rtsps://'}));
        credentials(grid, output, 'RTSP', {required:pull, notify:update});
      } else {
        grid.append(field(output, 'url', type === 'srt' ? 'SRT 发布 URL' : 'WHIP 地址', {required:true, secret:true, wide:true,
          notify:update, placeholder:'$' + '{' + type.toUpperCase() + '_OUTPUT_URL}',
          hint:type === 'srt' ? '格式为 srt://主机:端口，可附查询参数。' : '填写完整的 HTTP(S) WHIP 地址。'}));
      }
      if (!gb && !pull) grid.append(publishedOutputIDField(output, {notify:update}));
      const template = filterField(output, '滤镜模板', {source, notify:update});
      template.classList.add('wide');
      grid.append(template);
      const remove = button('移除此输出', () => {
        const {items} = destinations[type];
        items.splice(items.indexOf(output), 1);
        routes.splice(index, 1);
        selected = Math.max(0, Math.min(index, routes.length - 1));
        draw();
        (list.children[selected] || protocol).focus();
      }, 'quiet danger');
      const tools = row(element('small', '', gb || pull ? '账号和密码可引用环境变量。' : '发布地址可引用环境变量。'), remove);
      tools.classList.add('channel-wizard-tools');
      card.append(tools);
      update();
    }
    function draw() {
      add.disabled = routes.length >= 16;
      count.textContent = routes.length + ' / 16';
      list.replaceChildren();
      cards.length = 0;
      properties.replaceChildren();
      routes.forEach(append);
      if (!routes.length) panel('选择一种输出', '从列表选择协议并添加。纯 GB 或主动发布可以独立使用。', null, properties).remove();
      properties.append(sipFields.parentElement, listener.parentElement);
      choose(selected);
    }
    draw();
    const observer = new ResizeObserver(revealSelection);
    observer.observe(list);
    outputEditor = {cards, sipFields, listener, focusField, observer};
  }

  function review() {
    const overview = element('div');
    body.append(overview);
    const info = panel('频道内容', '', null, overview);
    const item = channel.playlist?.[0] || channel;
    const media = item.signal ? channelSignals[item.signal] : item.file;
    info.append(element('strong', 'wide', source.id + ' · ' + media),
      element('p', 'description wide', channelCodecName(channel) + ' · ' + channel.width + ' × ' + channel.height + ' · ' +
        channel.fps + ' fps · ' + channel.bitrate_kbps + ' kbit/s · ' + channelAudioNames[channel.audio]),
      element('p', 'description wide', 'FFmpeg 按需生成一条直播流，所选的输出滤镜可占用额外编码资源。'));
    const network = networkDraft();
    if (network.sip || network.rtsp_listen !== undefined) {
      const shared = panel('全局网络设置', '这些设置也适用于其他频道和摄像机。', null, overview);
      if (network.sip) {
        shared.append(element('p', 'description wide', 'SIP 监听 ' + sip.listen_address + ' · 通告 ' + (sip.advertised_ip || channelEndpoint(sip.listen_address).host)),
          element('p', 'description wide', 'RTP 监听 ' + (sip.rtp_listen_ip || '默认') + ' · 端口 ' + sip.rtp_port_min + '–' + sip.rtp_port_max));
      }
      if (network.rtsp_listen !== undefined) shared.append(element('p', 'description wide', 'RTSP 监听 ' + (network.rtsp_listen || '127.0.0.1:8554')));
    }
    if (hasOtherEdits) info.append(element('p', 'description wide', '保存也会写入工作台中原有的未保存更改。'));
    const active = routes.filter(route => !route.output.disabled).length;
    const list = panel('输出确认', active ? '已启用 ' + active + ' 项，共 ' + routes.length + ' 项。' : '所有输出均已停用，启用后才会出流。', null, body);
    for (const [index, route] of routes.entries()) {
      const {output, type} = route;
      const entry = button('', () => { show(1); outputEditor.focusField(index); }, 'wide channel-wizard-route');
      const description = [type === 'pull' || type === 'gb' ? destinations[type].title : '', format(output)];
      if (output.playback_paused) description.push('暂停点播');
      if (output.schedule) description.push(output.schedule.start + '–' + output.schedule.end + ' ' + output.schedule.time_zone);
      entry.append(element('strong', '', routeName(route)), element('span', '', output.disabled ? '已停用' : '已启用'),
        element('small', '', description.filter(Boolean).join(' · ')));
      entry.classList.toggle('enabled', !output.disabled);
      list.append(entry);
    }
  }

  function ipv4(value, unicast) {
    const parts = value?.split('.');
    if (parts?.length !== 4 || !parts.every(part => /^(0|[1-9]\d{0,2})$/.test(part) && Number(part) <= 255)) return false;
    return !unicast || value !== '0.0.0.0' && value !== '255.255.255.255' && (Number(parts[0]) < 224 || Number(parts[0]) > 239);
  }

  function platformProblem(target) {
    const server = channelEndpoint(target.server);
    if (!server?.host || ['0.0.0.0', '[::]'].includes(server.host)) return ['server', '请填写服务器主机和端口。'];
    for (const key of ['id', 'server_id', 'domain', 'device_id', 'channel_id', 'registration_id', 'username']) {
      const value = key === 'username' ? target[key]?.replace(/\$\{[a-zA-Z_][a-zA-Z0-9_]*\}/g, '1') : target[key];
      if (value && !safeToken.test(value)) {
        return [key, 'SIP 标识限字母、数字、点、下划线和连字符。'];
      }
    }
    if (target.media_ips.some(ip => !ipv4(ip, true))) return ['media_ips', '请逐个填写媒体服务器的单播 IPv4 地址。'];
    if (target.schedule && invalidSchedule(target.schedule)) {
      const key = target.schedule.start === target.schedule.end ? 'end' : 'time_zone';
      return [key, '注册起止时间不能相同。请选择星期或额外日期，排除重复日期。'];
    }
    const earlier = source.targets.slice(0, source.targets.indexOf(target));
    if (earlier.some(other => other.id === target.id)) return ['id', '此频道已有同名目标，请使用不同的目标 ID。'];
    // An INVITE can address any of these identities on the same registrar.
    // A single target can reuse its own identity across those fields.
    for (const entry of [...existing, {targets:earlier}]) {
      for (const other of entry.targets || []) {
        const registrar = channelEndpoint(other.server);
        if (registrar?.host !== server.host || registrar.port !== server.port) continue;
        const ids = [other.device_id, other.channel_id, other.registration_id];
        for (const virtual of entry.virtual_channels || []) {
          if (other.virtual_channels?.includes(virtual.id)) ids.push(virtual.channel_id);
        }
        for (const key of ['device_id', 'channel_id', 'registration_id']) {
          if (target[key] && ids.includes(target[key])) return [key, '此 ID 已用于同一 SIP 服务器上的其他目标。'];
        }
      }
    }
  }

  function outputProblem({output, type}) {
    if (type === 'gb') return platformProblem(output);
    if (type === 'pull') {
      if (!channelValidPath(output.path)) return ['path', '请使用由字母、数字、点、下划线或连字符组成的路径，各段用 / 分隔。'];
      const path = output.path.replace(/^\//, '');
      const previous = source.rtsp_outputs.slice(0, source.rtsp_outputs.indexOf(output));
      const same = other => other.path?.replace(/^\//, '') === path;
      if (previous.some(same) || existing.some(entry => entry.rtsp_outputs?.some(same))) return ['path', '此拉流路径已存在。'];
      return;
    }
    if (output.id) {
      const key = type === 'push' ? 'rtsp_outputs' : type + '_outputs';
      const previous = source[key].slice(0, source[key].indexOf(output));
      const same = other => other.id === output.id;
      if (previous.some(same) || existing.some(entry => entry[key]?.some(same))) return ['id', '此协议的输出 ID 已存在。'];
    }
    if (type === 'push' && Boolean(output.username) !== Boolean(output.password)) {
      return [output.username ? 'password' : 'username', '独立账号需要同时填写用户名和密码。'];
    }
    const key = destinations[type].key;
    const value = output[key];
    if (/^\$\{[a-zA-Z_][a-zA-Z0-9_]*\}$/.test(value)) return;
    const schemes = {push:/^rtsps?:\/\//i, srt:/^srt:\/\//i, whip:/^https?:\/\//i};
    if (!schemes[type].test(value)) return [key, '请检查发布地址的协议和格式。'];
  }

  function outputError(index, field, message) {
    const {cards, focusField} = outputEditor;
    const node = typeof field === 'string' ? cards[index].querySelector('[data-field=' + field + ']') : field;
    focusField(index, node);
    node?.setAttribute('aria-invalid', 'true');
    node?.setAttribute('aria-describedby', feedback.id);
    report((routes[index] ? routeName(routes[index]) + ' · ' : '') + message, true);
    return false;
  }

  function validOutputs() {
    if (!routes.length) return outputError(0, null, '请至少添加一条输出。');
    const {cards, listener, sipFields} = outputEditor;
    const incomplete = (index, node) => outputError(index, node, '请检查' + (node.closest('label')?.querySelector('span')?.textContent || '此项') + '。');
    for (const [index, route] of routes.entries()) {
      const invalid = cards[index].querySelector(invalidField);
      if (invalid) return incomplete(index, invalid);
      const problem = outputProblem(route);
      if (problem) return outputError(index, ...problem);
    }
    const pull = routes.findIndex(route => route.type === 'pull');
    if (pull >= 0 && rtsp.rtsp_listen && !channelEndpoint(rtsp.rtsp_listen)) {
      return outputError(pull, listener.querySelector('input'), '请检查 RTSP 监听地址及端口。');
    }
    const gb = routes.findIndex(route => route.type === 'gb');
    if (gb < 0) return true;
    const invalid = sipFields.querySelector(invalidField);
    if (invalid) return incomplete(gb, invalid);
    const shared = (key, message) => outputError(gb, sipFields.querySelector('[data-field=' + key + ']'), message);
    const address = channelEndpoint(sip.listen_address);
    if (!address) return shared('listen_address', '请检查 SIP 监听地址及端口。');
    if (!ipv4(sip.advertised_ip || address.host, true)) return shared('advertised_ip', '请填写平台可达的单播 IPv4 地址。');
    if (sip.rtp_listen_ip && !ipv4(sip.rtp_listen_ip)) return shared('rtp_listen_ip', '请填写本机媒体监听 IPv4 地址。');
    if (sip.rtp_port_min > sip.rtp_port_max) return shared('rtp_port_max', 'RTP 结束端口不能小于起始端口。');
    return true;
  }

  function next() {
    if (step === 0) {
      const invalid = body.querySelector(invalidField);
      if (invalid) return invalid.reportValidity();
      if (body.querySelector('.channel-media[aria-busy=true]')) return report('请等待素材检查完成。', true);
      if (!channelValidPart(source.id) || config.sources.some(item => item.id === source.id)) {
        body.querySelector('[data-field=id]').focus();
        return report('频道 ID 需唯一，可用字母、数字、点、下划线和连字符，不能为 . 或 ..。', true);
      }
      const problem = channelProblem(channel, source);
      if (problem) {
        body.querySelector(problem[0])?.focus();
        return report(problem[1], true);
      }
      if (!startedOutputs) addOutput('pull');
      startedOutputs = true;
    } else if (!validOutputs()) return;
    show(step + 1);
  }

  function networkDraft() {
    const network = {};
    if (source.targets.length) network.sip = sip;
    if (routes.some(route => route.type === 'pull')) network.rtsp_listen = rtsp.rtsp_listen;
    return network;
  }

  function configCandidate() {
    return {config:{...config, ...networkDraft(), sources:[...config.sources, source]}, revision:candidateRevision};
  }

  function locateTrialError(message) {
    // The validator numbers each protocol across sources. Only remap errors
    // in this appended channel, leaving errors from other drafts untouched.
    const match = /^(RTSP|SRT|WHIP) output (\d+)\b/.exec(message);
    if (match) {
      const key = match[1].toLowerCase() + '_outputs';
      const offset = existing.reduce((sum, item) => sum + (item[key]?.length || 0), 0);
      const output = source[key][Number(match[2]) - offset - 1];
      const index = routes.findIndex(route => route.output === output);
      if (index < 0) return;
      show(1);
      if (routes[index].type !== 'pull' && /(?:unique|duplicate) id/.test(message)) {
        outputError(index, 'id', '请检查输出 ID 的格式和同协议内的唯一性。');
        return;
      }
      const field = message.includes('requires a valid username') ? 'username' : destinations[routes[index].type].key;
      outputError(index, field, message.includes('duplicate') ? '此输出与已有目的地重复。' : '请检查发布地址、认证和协议参数。');
      return;
    }
    const target = routes.findIndex(route => route.type === 'gb' && message.startsWith('source "' + source.id + '" target "' + route.output.id + '" schedule:'));
    if (target >= 0) {
      show(1);
      outputError(target, 'time_zone', '请检查时区名称和注册时段。');
    }
  }
  async function check(button, save) {
    const controller = new AbortController();
    trialReader = controller;
    button.disabled = save.disabled = true;
    report('正在检查配置、编码器和素材…');
    try {
      const candidate = configCandidate();
      await request('trial', controller.signal, candidate);
      const result = await request('preview', controller.signal, candidate);
      if (controller.signal.aborted) return;
      const restart = gatewayRunning && (result.restart || savedNeedsRestart);
      save.textContent = !gatewayRunning ? '保存配置' : restart ? '保存配置 · 需重启' : '保存并应用';
      save.disabled = false;
      report(restart ? '预检通过。监听或全局设置有变化，保存后需重启网关。' :
        '预检通过。保存后可在接收端检查实际出流。');
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.status === 401) return lock('编辑码已失效，请重新登录。');
      report(error.message, true);
      if (error.status === 400) locateTrialError(error.message);
    } finally {
      button.disabled = false;
    }
  }

  async function save(button) {
    if (committing || readOnlyMode) return;
    committing = exit.disabled = button.disabled = true;
    body.inert = true;
    for (const control of footer.querySelectorAll('button')) control.disabled = true;
    report('正在保存配置…');
    await action('save', gatewayRunning, {
      ...configCandidate(),
      saved() {
        close();
        screen = 'source';
        sourceIndex = config.sources.length;
        outputIndex = targetIndex = srtOutputIndex = whipOutputIndex = 0;
        tab = 'check';
      },
      failed(error) { report(error.message, true); }
    });
    committing = exit.disabled = body.inert = false;
    for (const control of footer.querySelectorAll('button')) control.disabled = false;
  }

  function show(nextStep) {
    step = nextStep;
    outputEditor?.observer.disconnect();
    outputEditor = undefined;
    trialReader?.abort();
    mediaReader?.abort();
    body.replaceChildren();
    body.dataset.stage = stages[step];
    steps.querySelector('[aria-current]')?.removeAttribute('aria-current');
    steps.children[step].setAttribute('aria-current', 'step');
    [content, editOutputs, review][step]();
    body.scrollTop = 0;
    report();
    const cancel = button('取消', close, 'quiet');
    const back = step ? button('上一步', () => show(step - 1), 'quiet') :
      button('转到完整编辑', () => {
        close();
        Object.assign(config, networkDraft());
        addChannelDraft(source, kind === 'playlist' ? 'program' : 'input', '[data-field=id], .channel-list [aria-current=true]');
      }, 'quiet');
    const advance = button(step === 0 ? '配置输出' : '检查与应用', next, 'primary');
    if (step === 2) {
      const apply = button(gatewayRunning ? '保存并应用' : '保存配置', () => save(apply), 'primary');
      apply.disabled = true;
      const trial = button('预检', () => check(trial, apply));
      footer.replaceChildren(row(cancel, back), feedback, row(trial, apply));
    } else footer.replaceChildren(row(cancel, back), feedback, advance);
    heading.focus({preventScroll:true});
  }

  dismissActionDialog = close;
  dialog.append(row(heading, exit), steps, body, footer);
  dialog.oncancel = event => {
    event.preventDefault();
    if (!committing) close();
  };
  dialog.onclose = close;
  document.body.append(dialog);
  dialog.showModal();
  show(0);
}
